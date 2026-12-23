// Command pit (Polyrepo Integration Tool) works with a directory tree made of several git repositories as if it were one: the externals
// listed in pit-externals.json are plain clones in subdirectories, and pit runs the everyday git operations across all of them at once.
package main

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"runtime/debug"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/patrickbergner/pit/internal/git"
	"github.com/patrickbergner/pit/internal/ui"
	"github.com/patrickbergner/pit/internal/workspace"
)

// version is set from the VERSION file at build time (see build.sh).
var version = "dev"

// pitVersion returns the version: as built in, or else the module's version that go install fetched. A build from a working copy stays
// "dev": what Go derives for it from the repo's tags and state says little.
func pitVersion() string {
	info, ok := debug.ReadBuildInfo()
	if version != "dev" || !ok || info.Main.Version == "" || info.Main.Version == "(devel)" {
		return version
	}
	if slices.ContainsFunc(info.Settings, func(s debug.BuildSetting) bool { return strings.HasPrefix(s.Key, "vcs") }) {
		return version
	}
	return strings.TrimSuffix(strings.TrimPrefix(info.Main.Version, "v"), "+incompatible")
}

const usage = `Usage: pit <command> [-r <repo>]... [-g <group>]... [options] [<path>...]

Runs git in all repos of a pit root: the externals in pit-externals.json
(found here or above) and the root directory, if it is a git repo.

Selecting repos (default: all, wherever you run pit):
  -r <repo>                 A repo by name; "." is the root repo
  -g <group>                The externals in a group; -g 'a,b' those in
                            both a and b, -g 'a,!b' those in a but not b
  <path>...                 The repos owning these paths, for a directory also
                            the externals below; '*.go' matches in all repos
                            below, ':!<path>' leaves files out
  -r and -g can be repeated and combined: a repo matching any of them is
  selected.

Colors (default: on in a terminal, off if NO_COLOR is set):
  --color[=<when>]          always, never or auto; also for git's output
  --no-color                Same as --color=never

Paging (diff, grep, log, show, graph, changes; default: in a terminal, with
git's pager):
  --no-pager                Print straight to the terminal

Setup:
  sync                      Clone missing externals, check the others, and
                            keep them out of the repos holding them (the
                            root's .gitignore, an external's
                            .git/info/exclude)
  list                      Show the externals: reference branch, HEAD,
                            whether they are cloned
  tree                      Show the externals in the directory tree

Changes:
  status [--fetch]          Branch, ahead/behind and changed files per repo
  diff [<git diff options>] Diffs of all repos, paths relative to the root
  grep [<git grep options>] <pattern> [<path>...]
                            Search the tracked files of all repos
  add <path>... | -A | -u   Stage, each path in the repo that owns it
  restore [--staged] <path>...
                            Unstage or discard, routed the same way
  rm [--recursive] [--cached] <path>...
                            Remove files, routed the same way, once all
                            repos pass git's checks (--recursive is git
                            rm's -r, as -r selects repos)
  mv <source>... <destination>
                            Move or rename files in the repo that owns them;
                            between repos, move them yourself and pit add
                            both paths
  commit [-a] [-m <msg>]... [-F <file>] [-n] [<path>...]
                            Commit in every repo with staged changes (-a:
                            with tracked changes; paths: just those), all
                            with the same message
  commit --continue [-n] | --abort
                            Finish or forget a pit commit that stopped halfway
  commit --amend [-a] [-m <msg>]
                            Amend the last pit commit in all its repos
  revert [-m <msg>] [--no-edit] <commit>
                            Revert the pit commit that <commit> is part of,
                            as one new pit commit
  stash [push] [-m <msg>] [-u] [<path>...]
                            Stash in every repo with changes, as one pit stash
  stash pop | apply | drop [<n>]
                            Use the pit stash <n> (default 0, the newest) in
                            exactly the repos it stashed in
  stash list                The pit stashes, newest first
  log [-n <count>] [--oneline] [--author=<who>] [--since=<when>] ...
                            One log across all repos; a pit commit is one entry
  show [<git diff options>] [<commit>]
                            The pit commit that <commit> is part of (default:
                            the newest), as one diff of all its repos

History of the repo you are in (or the ones -r and -g select):
  graph [<git log options>] [<revision>...] [-- <path>...]
                            The history as git log --graph draws it
  changes [<options>] <commit> [<revision>] [-- <path>...]
                            The files <commit> changed, or that differ between
                            <commit> and <revision> (HEAD, a branch, ...)

Remotes:
  fetch [<git fetch options>]
                            Fetch all repos
  pull [<git pull options>] Pull every repo that has an upstream, except for
                            externals off their reference branch and what
                            would overwrite the clone of an external inside
  push [-n] [-i | -y] [<git push options>]
                            Show what each repo would push, and what a forced
                            push would drop, ask, then push; new tags on the
                            pushed branch go along
                            -n: only show; -i: ask; -y: don't ask
                            (default: confirmPush, confirmPushGroups)
  refreset [-n | -y]        Make the externals' clones fresh checkouts of
                            their reference branch as origin has it: ends
                            merges and rebases, discards changes, drops
                            commits origin lacks, deletes untracked and
                            ignored files (externals inside stay); shows
                            what is lost and asks (-n: only show; -y:
                            don't ask)

Tags:
  tag                       Latest tag and commits since, per repo
  tag -r <repo> <name>      Tag HEAD of the selected repos (-r or -g)
  pushtag [-i | -y] -r <repo> <name>
                            Tag, then push them as pit push does, unless
                            something would keep a repo from being pushed

Anything else:
  each [--] <git args>      Run a git command in each repo
  completion bash | powershell
                            Print the script for completion in that shell
  version                   Show the pit version

Options pit doesn't know go to git, e.g. pit diff --staged,
pit pull --rebase, pit push --force-with-lease.
`

// errSilent makes pit exit with status 1 without printing anything more.
var errSilent = errors.New("")

// interrupted is set on Ctrl-C, and when pit is asked to end or its terminal closes. The git process running at that moment gets the signal
// too and stops; pit then stops before the next repo and gives its lock back. A git that doesn't stop, such as one waiting for credentials
// that are asked for where nobody sees it, is ended by the second Ctrl-C, together with what it started.
var interrupted atomic.Bool

// interruptCh is closed on the first such signal, ending a pending question.
var interruptCh = make(chan struct{})

// outputClosed is set when nobody reads pit's output any more, as in pit pull | head -1. Outside of Windows, writing it then brings a
// SIGPIPE, which would end pit on the spot, in the middle of its work and with its lock left behind. Caught, it makes pit stop before the
// next repo instead. The git processes don't inherit that and end as usual.
var outputClosed atomic.Bool

// errOutputClosed is why pit stops then.
var errOutputClosed = errors.New("stopped, as nobody reads the output any more")

func main() {
	code := run(os.Args[1:])
	ui.Reset()
	os.Exit(code)
}

// catchSignals takes over Ctrl-C and the signals that ask pit to end, as interrupted describes.
func catchSignals() {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		for range sig {
			if interrupted.Swap(true) {
				git.Abort()
				continue
			}
			close(interruptCh)
			time.AfterFunc(time.Second, func() {
				if git.Running() {
					ui.Note("git is still running; if it waits for something, such as credentials, Ctrl-C again stops it")
				}
			})
		}
	}()
	pipe := make(chan os.Signal, 1)
	signal.Notify(pipe, syscall.SIGPIPE)
	go func() {
		for range pipe {
			outputClosed.Store(true)
		}
	}()
}

type command struct {
	run func(*workspace.Workspace, []string) error
	// checks: warn about externals that aren't cloned (unless the command lists them itself) and an outdated ignore block
	checks bool
	// locks: the command changes something and takes pit's lock
	locks bool
	// listsMissing: the command shows the externals that aren't cloned itself
	listsMissing bool
	// pages: the command's output goes through a pager when stdout is a terminal
	pages bool
}

var commands = map[string]command{
	"sync":     {run: cmdSync, locks: true},
	"list":     {run: cmdList},
	"tree":     {run: cmdTree},
	"status":   {run: cmdStatus, checks: true, listsMissing: true},
	"diff":     {run: cmdDiff, checks: true, pages: true},
	"grep":     {run: cmdGrep, checks: true, pages: true},
	"add":      {run: cmdAdd, checks: true, locks: true},
	"restore":  {run: cmdRestore, checks: true, locks: true},
	"rm":       {run: cmdRm, checks: true, locks: true},
	"mv":       {run: cmdMv, checks: true, locks: true},
	"commit":   {run: cmdCommit, checks: true, locks: true},
	"revert":   {run: cmdRevert, checks: true, locks: true},
	"stash":    {run: cmdStash, checks: true, locks: true},
	"log":      {run: cmdLog, checks: true, pages: true},
	"show":     {run: cmdShow, checks: true, pages: true},
	"graph":    {run: cmdGraph, checks: true, pages: true},
	"changes":  {run: cmdChanges, checks: true, pages: true},
	"fetch":    {run: cmdFetch, checks: true},
	"pull":     {run: cmdPull, checks: true, locks: true},
	"refreset": {run: cmdRefreset, checks: true, locks: true},
	"push":     {run: cmdPush, checks: true, locks: true},
	"tag":      {run: cmdTag, checks: true}, // locks itself when it tags
	"pushtag":  {run: cmdPushTag, checks: true, locks: true},
	"each":     {run: cmdEach, checks: true, locks: true},
}

// run is pit's entry point, also for the tests, which run the test binary as pit.
func run(args []string) int {
	if git.Askpass(args) {
		return 1
	}
	catchSignals()
	args, color, err := colorOptions(args)
	git.SetColor(ui.SetColor(color))
	if err != nil {
		ui.Error("%s", err)
		return 1
	}
	args, noPager := pagerOption(args)
	name := "help"
	if len(args) > 0 {
		name, args = args[0], args[1:]
	}
	switch name {
	case "help", "-h", "--help":
		fmt.Print(usage)
		return 0
	case "version", "--version":
		fmt.Println("pit", pitVersion())
		return 0
	case "completion":
		if err := cmdCompletion(args); err != nil {
			ui.Error("%s", err)
			return 1
		}
		return 0
	case "__complete":
		complete(args)
		return 0
	}
	if name != "each" && wantsHelp(args) { // each's arguments are git's
		fmt.Print(usage)
		return 0
	}
	c, ok := commands[name]
	if !ok {
		ui.Error("unknown command %q", name)
		fmt.Fprint(os.Stderr, "\n"+usage)
		return 1
	}
	c.pages = c.pages && !noPager
	err = runCommand(c, args)
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errSilent):
	case errors.Is(err, errOutputClosed) && !c.locks: // it only shows something, to nobody
	default:
		ui.Error("%s", err)
	}
	return 1
}

// wantsHelp reports whether -h or --help is among a command's options. pit has one help text for all commands; passed on to git, the
// option would open git's manual once per repo.
func wantsHelp(args []string) bool {
	if i := slices.Index(args, "--"); i >= 0 {
		args = args[:i]
	}
	return slices.Contains(args, "-h") || slices.Contains(args, "--help")
}

// colorOptions takes --color[=<when>] and --no-color out of args, wherever they come before a "--": before the command or among its
// options. The last one counts; color is "" if there is none.
func colorOptions(args []string) (rest []string, color string, err error) {
	for i, a := range args {
		switch {
		case a == "--":
			return append(rest, args[i:]...), color, nil
		case a == "--no-color":
			color = ui.ColorNever
		case a == "--color":
			color = ui.ColorAlways
		case strings.HasPrefix(a, "--color="):
			switch color = strings.TrimPrefix(a, "--color="); color {
			case ui.ColorAlways, ui.ColorNever, ui.ColorAuto:
			default:
				return nil, "", fmt.Errorf("invalid value %q for --color (always, never or auto)", color)
			}
		default:
			rest = append(rest, a)
		}
	}
	return rest, color, nil
}

// pagerOption takes --no-pager out of args, wherever it comes before a "--", as colorOptions does with the color options. After each, it is
// git's, which pages by itself there.
func pagerOption(args []string) (rest []string, noPager bool) {
	for i, a := range args {
		switch {
		case a == "--" || a == "each" && len(rest) == 0:
			return append(rest, args[i:]...), noPager
		case a == "--no-pager":
			noPager = true
		default:
			rest = append(rest, a)
		}
	}
	return rest, noPager
}

func runCommand(c command, args []string) (err error) {
	if _, err := git.Path(); err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	w, err := workspace.Open(cwd)
	if err != nil {
		return err
	}
	if c.pages {
		if p := startPager(w.Root); p != nil {
			// The checks' warnings go to the pager too, like everything else. Quitting it early is no failure, as with git.
			defer func() {
				quitEarly, failure := p.stop()
				switch {
				case failure != nil && !interrupted.Load():
					err = failure
				case quitEarly || errors.Is(err, errOutputClosed): // a write may notice it first
					err = nil
				}
			}()
		}
	}
	if c.checks {
		check(w, !c.listsMissing)
	}
	if c.locks {
		unlock, err := w.Lock()
		if err != nil {
			return err
		}
		defer unlock()
	}
	return c.run(w, args)
}

// check warns about what pit sync would fix.
func check(w *workspace.Workspace, uncloned bool) {
	if missing := w.Uncloned(); uncloned && len(missing) > 0 {
		names := make([]string, len(missing))
		for i, r := range missing {
			names[i] = r.Name
		}
		ui.Warn("not cloned yet: %s; run pit sync", strings.Join(names, ", "))
	}
	for _, b := range w.IgnoreBlocks() {
		switch {
		case b.UpToDate():
		case b.Repo.IsRoot():
			ui.Warn(".gitignore doesn't list the current externals; run pit sync")
		default:
			ui.Warn("%s of %s doesn't list the current externals inside it; run pit sync", b.Name(), b.Repo.Name)
		}
	}
}

// stopped reports a Ctrl-C, or that nobody reads the output any more, such as when the pager was quit, for loops over repos.
func stopped() error {
	switch {
	case interrupted.Load() || pagerQuit.Load():
		return errors.New("interrupted")
	case outputClosed.Load():
		return errOutputClosed
	}
	return nil
}
