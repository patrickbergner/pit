package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/patrickbergner/pit/internal/config"
	"github.com/patrickbergner/pit/internal/git"
	"github.com/patrickbergner/pit/internal/ui"
	"github.com/patrickbergner/pit/internal/workspace"
)

// header starts the block of r's output; ui.End closes it.
func header(r *workspace.Repo) { ui.Header(r.Label(), r.Path) }

// sequence runs git in each target one after the other, attached to the terminal. A failing repo doesn't stop the others; the failures are
// summed up at the end. With blocks, each repo's output comes in a block of its own; without, as for commands that are usually silent, pit
// names the repos that failed.
func sequence(cmd string, targets []workspace.Target, blocks bool, argsFor func(workspace.Target) []string) error {
	return eachInTurn(cmd, targets, func(t workspace.Target) error {
		if blocks {
			header(t.Repo)
			defer ui.End()
		}
		err := git.Pass(t.Repo.Dir, argsFor(t)...)
		if err != nil && !blocks {
			ui.Error("%s: git %s failed", t.Repo.Label(), cmd)
		}
		return err
	})
}

// sequenceListing is sequence for commands that list files with paths relative to their repo: a repo that lists some gets a block. git
// can't ask for anything there.
func sequenceListing(cmd string, targets []workspace.Target, argsFor func(workspace.Target) []string) error {
	return eachInTurn(cmd, targets, func(t workspace.Target) error {
		out, err := git.Combined(t.Repo.Dir, argsFor(t)...)
		if len(out) == 0 && err == nil {
			return nil
		}
		header(t.Repo)
		printOutput(out, err)
		ui.End()
		return err
	})
}

// printOutput prints what git printed in a run that was captured or, if that was nothing, its error.
func printOutput(captured []byte, err error) {
	if out := strings.TrimRight(string(captured), "\n"); out != "" {
		fmt.Println(out)
	} else if err != nil {
		ui.Error("%s", err)
	}
}

// eachInTurn runs f for each target, one after the other. A failure doesn't stop the others; at the end, cmd is said to have failed there.
func eachInTurn(cmd string, targets []workspace.Target, f func(workspace.Target) error) error {
	var failed []string
	for _, t := range targets {
		if err := stopped(); err != nil {
			return err
		}
		if err := f(t); err != nil {
			failed = append(failed, t.Repo.Label())
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("%s failed in %s", cmd, strings.Join(failed, ", "))
	}
	return nil
}

// interactive reports whether git add or restore asks hunk by hunk. Then each repo gets a block, so that it is clear which repo git asks
// about; otherwise these commands are silent.
func interactive(opts []string) bool { return hasOpt(opts, "-p", "--patch", "-i", "--interactive") }

// owned returns the targets of the command's paths for a git command that insists on each pathspec matching something: without the shared
// pathspecs (see [workspace.Target]) for which the repo has nothing, going by has. A pattern without a match in any repo is an error, as in
// git.
func (p *parsed) owned(w *workspace.Workspace, cmd string, has func(*workspace.Repo, string) bool) ([]workspace.Target, error) {
	targets, err := p.targets(w)
	if err != nil {
		return nil, err
	}
	for _, arg := range p.paths {
		if path, excludes, _ := workspace.Exclusion(arg); excludes || !w.IsPattern(path) || hasOpt(p.opts, "--ignore-unmatch") {
			continue
		}
		alone := *p
		alone.paths = []string{arg}
		if ts, err := alone.targets(w); err != nil || len(ownPathspecs(ts, has)) == 0 {
			return nil, fmt.Errorf("%s: %s matches no files", cmd, arg)
		}
	}
	return ownPathspecs(targets, has), nil
}

// ownPathspecs takes the shared pathspecs for which their repo has nothing out of the targets, and the targets that have no other.
func ownPathspecs(targets []workspace.Target, has func(*workspace.Repo, string) bool) []workspace.Target {
	var own []workspace.Target
	for _, t := range targets {
		if len(t.Shared) > 0 {
			t.Pathspecs = slices.DeleteFunc(slices.Clone(t.Pathspecs), func(spec string) bool {
				return slices.Contains(t.Shared, spec) && !has(t.Repo, spec)
			})
			if len(t.Pathspecs) == 0 {
				continue
			}
		}
		own = append(own, t)
	}
	return own
}

// tracks reports whether the repo has tracked files in pathspec, or deleted ones still to restore. If that can't be told, it says yes, and
// git reports what is wrong.
func tracks(r *workspace.Repo, pathspec string) bool {
	if tracked, err := git.Output(r.Dir, "ls-files", "--", pathspec); err != nil || tracked != "" {
		return true
	}
	s, err := workspace.ReadStatus(r, []string{pathspec})
	return err != nil || s.TrackedChanges()
}

// holds is tracks for commands that take untracked files, too.
func holds(r *workspace.Repo, pathspec string) bool {
	others, err := git.Output(r.Dir, "ls-files", "--others", "--exclude-standard", "--", pathspec)
	return err != nil || others != "" || tracks(r, pathspec)
}

// onlyExclusions reports whether the paths, if any, just leave files out (see [workspace.Exclusion]).
func onlyExclusions(paths []string) bool {
	return !slices.ContainsFunc(paths, func(p string) bool {
		_, excludes, _ := workspace.Exclusion(p)
		return !excludes
	})
}

func cmdAdd(w *workspace.Workspace, args []string) error {
	p, err := parseArgs("add", args, spec{passthrough: true, flags: "nvfipeuAN"})
	if err != nil {
		return err
	}
	if len(p.paths) == 0 && !hasOpt(p.opts, "-A", "--all", "-u", "--update") && !interactive(p.opts) {
		return errors.New("add: nothing specified, nothing added (give paths, or -A for everything)")
	}
	has := holds
	if hasOpt(p.opts, "-f", "--force") { // ignored files, too
		has = func(r *workspace.Repo, pathspec string) bool {
			others, err := git.Output(r.Dir, "ls-files", "--others", "--", pathspec)
			return err != nil || others != "" || tracks(r, pathspec)
		}
	}
	targets, err := p.owned(w, "add", has)
	if err != nil {
		return err
	}
	if err := keptOut(w, "add", targets); err != nil {
		return err
	}
	argsFor := func(t workspace.Target) []string { return pathspecArgs(append([]string{"add"}, p.opts...), t) }
	if hasOpt(p.opts, "-n", "--dry-run", "-v", "--verbose") && !interactive(p.opts) && !hasOpt(p.opts, "-e", "--edit") {
		return sequenceListing("add", targets, argsFor)
	}
	return sequence("add", targets, interactive(p.opts), argsFor)
}

// keptOut makes sure that the ignore blocks of the targets' repos are up to date. Without its block, a repo sees the clones of the externals
// inside it, and the root repo pit's .pit, as untracked files, which cmd would pick up.
func keptOut(w *workspace.Workspace, cmd string, targets []workspace.Target) error {
	for _, b := range w.IgnoreBlocks() {
		if b.UpToDate() || !slices.ContainsFunc(targets, func(t workspace.Target) bool { return t.Repo == b.Repo }) {
			continue
		}
		if b.Repo.IsRoot() {
			return fmt.Errorf("%s: .gitignore doesn't list the current externals, so the root repo would pick up their clones; run pit sync first",
				cmd)
		}
		return fmt.Errorf("%s: %s of %s doesn't list the current externals inside it, so the repo would pick up their clones; run pit sync first",
			cmd, b.Name(), b.Repo.Name)
	}
	return nil
}

func cmdRestore(w *workspace.Workspace, args []string) error {
	p, err := parseArgs("restore", args, spec{values: []string{"s|source"}, passthrough: true, flags: "SWpqm23"})
	if err != nil {
		return err
	}
	if onlyExclusions(p.paths) {
		return errors.New("restore: give the paths to restore (\".\" for everything below the current directory)")
	}
	has := tracks
	if len(p.vals["source"]) > 0 {
		source := p.last("source")
		p.opts = append(p.opts, "--source="+source)
		has = func(r *workspace.Repo, pathspec string) bool { // files that only the source has can be restored, too
			files, err := git.Output(r.Dir, "ls-files", "--with-tree="+source, "--", pathspec)
			return err == nil && files != "" || tracks(r, pathspec)
		}
	}
	targets, err := p.owned(w, "restore", has)
	if err != nil {
		return err
	}
	return sequence("restore", targets, interactive(p.opts), func(t workspace.Target) []string {
		return pathspecArgs(append([]string{"restore"}, p.opts...), t)
	})
}

// cmdRm removes files from the work trees and the indexes, each path in the repo that owns it. In one repo, git rm removes nothing when one
// of its paths fails git's checks; pit extends that to all repos by running git rm --dry-run in each first.
func cmdRm(w *workspace.Workspace, args []string) error {
	p, err := parseArgs("rm", args, spec{bools: []string{"recursive"}, passthrough: true, flags: "fnq"})
	if err != nil {
		return err
	}
	// git rm's -r has no long form, so pit's -r <repo> is easily meant as git's: -r build, or -rf, which reads as -r f.
	for _, n := range p.repos {
		if n != workspace.RootName && !slices.ContainsFunc(w.Externals, func(r *workspace.Repo) bool { return r.Name == n }) {
			return fmt.Errorf("rm: unknown repo %q; -r selects repos in pit, so remove a directory with --recursive (git rm -r)", n)
		}
	}
	if onlyExclusions(p.paths) {
		return errors.New("rm: give the paths to remove")
	}
	targets, err := p.owned(w, "rm", tracks)
	if err != nil {
		return err
	}
	// An external's directory, or a directory above it, routes to all of the external, as does "*": removing that would empty the repo.
	var whole []string
	for _, t := range targets {
		if !t.Repo.IsRoot() && slices.ContainsFunc(t.Pathspecs, workspace.Whole) {
			whole = append(whole, t.Repo.Name)
		}
	}
	if len(whole) > 0 {
		return fmt.Errorf("rm: the paths cover all of %s; pit rm removes files, not externals "+
			"(to drop one, remove it from %s and run pit sync)", strings.Join(whole, ", "), config.FileName)
	}
	rmArgs := func(t workspace.Target, extra ...string) []string {
		args := append([]string{"rm"}, p.opts...)
		if p.on("recursive") {
			args = append(args, "-r")
		}
		return pathspecArgs(append(args, extra...), t)
	}

	type result struct {
		out []byte
		err error
	}
	checks := eachTarget(targets, func(t workspace.Target) result {
		out, err := git.Combined(t.Repo.Dir, rmArgs(t, "--dry-run")...)
		return result{out, err}
	})
	var failing []string
	for i, c := range checks {
		if c.err == nil {
			continue
		}
		failing = append(failing, targets[i].Repo.Label())
		header(targets[i].Repo)
		printOutput(c.out, c.err)
		ui.End()
	}
	if len(failing) > 0 {
		return fmt.Errorf("rm: nothing removed, as git rm would fail in %s", strings.Join(failing, ", "))
	}
	// git rm lists what it removes with paths relative to its repo, so each repo gets a block.
	return sequence("rm", targets, !hasOpt(p.opts, "-q", "--quiet"), func(t workspace.Target) []string { return rmArgs(t) })
}

// cmdMv moves or renames files with git mv in the repo that owns them. A move has one destination, so it runs in one repo: git can't move
// files from one repo to another, and git mv checks all its sources before it moves any.
func cmdMv(w *workspace.Workspace, args []string) error {
	p, err := parseArgs("mv", args, spec{passthrough: true, flags: "fknv"})
	if err != nil {
		return err
	}
	if p.narrowed() {
		return errors.New("mv: the paths decide the repo; -r and -g don't apply")
	}
	if len(p.paths) < 2 {
		return errors.New("mv: give the sources and the destination")
	}
	sources, dest := p.paths[:len(p.paths)-1], p.paths[len(p.paths)-1]
	to, err := w.Locate(dest)
	if err != nil {
		return err
	}
	if to.Owner == nil {
		return fmt.Errorf("mv: %s: not inside any repo of %s", dest, w.Root)
	}
	// Into an existing directory, as git moves it, each source keeps its name; its new path may then lie in an external below dest.
	info, err := os.Stat(w.Abs(dest))
	into := err == nil && info.IsDir()
	if !into && os.IsPathSeparator(dest[len(dest)-1]) {
		return fmt.Errorf("mv: %s: no such directory; nothing was moved", dest)
	}

	var problems []string
	specs := make([]string, 0, len(p.paths))
	for _, src := range sources {
		from, err := w.Locate(src)
		if err != nil {
			return err
		}
		newPath, at := dest, to
		if into {
			newPath = filepath.Join(dest, filepath.Base(src))
			if at, err = w.Locate(newPath); err != nil {
				return err
			}
		}
		switch {
		case from.Owner == nil:
			problems = append(problems, fmt.Sprintf("%s: not inside any repo of %s", src, w.Root))
		case !from.Owner.Cloned():
			problems = append(problems, fmt.Sprintf("%s: %s is not cloned yet; run pit sync", src, from.Owner.Name))
		case !from.Owner.IsRoot() && from.Spec == ".":
			problems = append(problems, fmt.Sprintf("%s is the external %s; to move it, change its path in %s, "+
				"move the directory and run pit sync", src, from.Owner.Name, config.FileName))
		case len(from.Below) > 0:
			names := make([]string, len(from.Below))
			for i, r := range from.Below {
				names[i] = r.Name
			}
			problems = append(problems, fmt.Sprintf("%s holds the externals %s, which git mv would move along without updating %s",
				src, strings.Join(names, ", "), config.FileName))
		case to.Owner != from.Owner || at.Owner != from.Owner:
			other := at.Owner
			if to.Owner != from.Owner {
				other = to.Owner
			}
			problems = append(problems, fmt.Sprintf("%s is in %s, its destination in %s, and git can't move files between repos; "+
				"move it yourself, then run pit add %s %s to stage both sides",
				src, from.Owner.Label(), other.Label(), src, filepath.ToSlash(newPath)))
		default:
			specs = append(specs, from.Spec)
		}
	}
	if len(problems) > 0 {
		for _, pr := range problems {
			ui.Error("%s", pr)
		}
		return errors.New("mv: nothing was moved")
	}
	// git mv is silent unless it lists what it moves (or would).
	target := workspace.Target{Repo: to.Owner, Pathspecs: append(specs, to.Spec)}
	listed := hasOpt(p.opts, "-v", "--verbose", "-n", "--dry-run")
	return sequence("mv", []workspace.Target{target}, listed, func(t workspace.Target) []string {
		return pathspecArgs(append([]string{"mv"}, p.opts...), t)
	})
}

// diffSummaries are the git diff options for output that lists files with paths relative to the repo, where a patch has headers.
var diffSummaries = []string{"--stat", "--numstat", "--shortstat", "--dirstat", "--cumulative", "--summary", "--compact-summary",
	"--name-only", "--name-status", "--raw", "--check"}

// listsFiles reports whether the diff options ask for a list of files instead of a patch. The prefixes put a repo's location into the paths
// of a patch only, so such a list gets a block per repo, which makes clear whose files they are.
func listsFiles(opts []string) bool { return hasOpt(opts, diffSummaries...) }

// foundSomething reports whether git diff or show failed only to tell by its exit status that there are differences (--exit-code, --quiet)
// or problems with them (--check).
func foundSomething(err error, opts []string) bool {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return false
	}
	return exit.ExitCode() == 1 || hasOpt(opts, "--check") && (exit.ExitCode() == 2 || exit.ExitCode() == 3)
}

// cmdDiff prints the diffs of all repos as one diff of the whole tree: each repo's paths are prefixed with its path below the root.
func cmdDiff(w *workspace.Workspace, args []string) error {
	p, err := parseArgs("diff", args, spec{passthrough: true})
	if err != nil {
		return err
	}
	targets, err := p.targets(w)
	if err != nil {
		return err
	}
	if err := p.checkPaths(w, "diff", noRevisions("diff")); err != nil {
		return err
	}
	blocks := listsFiles(p.opts)
	differs := false
	var failed []string
	for _, t := range targets {
		if err := stopped(); err != nil {
			return err
		}
		prefix := t.Repo.RootRelative()
		gitArgs := []string{"--no-pager", "diff", "--src-prefix=a/" + prefix, "--dst-prefix=b/" + prefix}
		gitArgs = append(gitArgs, p.opts...)
		if blocks {
			look := gitArgs
			if !hasOpt(p.opts, "--check") { // which tells by its exit status already, and --quiet would keep it from looking
				look = append(slices.Clone(gitArgs), "--quiet")
			}
			if git.OK(t.Repo.Dir, pathspecArgs(slices.Clone(look), t)...) {
				continue // nothing to show, no block
			}
			header(t.Repo)
		}
		err := git.Pass(t.Repo.Dir, pathspecArgs(gitArgs, t)...)
		if blocks {
			ui.End()
		}
		switch {
		case err == nil:
		case foundSomething(err, p.opts):
			differs = true
		default:
			failed = append(failed, t.Repo.Label())
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("diff failed in %s", strings.Join(failed, ", "))
	}
	if differs {
		return errSilent
	}
	return nil
}

// cmdGrep runs git grep in all repos in parallel. As git prints the paths relative to the repo, each repo with matches gets a block.
// Like git grep, it fails if nothing matched anywhere.
func cmdGrep(w *workspace.Workspace, args []string) error {
	p, err := parseArgs("grep", args, spec{values: []string{"e"}, passthrough: true, flags: "aIiwvhHEGPFnlLzocqpW"})
	if err != nil {
		return err
	}
	patterns := p.vals["e"]
	if len(patterns) == 0 {
		if len(p.paths) == 0 {
			return errors.New("grep: give the pattern to search for")
		}
		patterns, p.paths = p.paths[:1], p.paths[1:]
		if len(p.named) > 0 {
			p.named = p.named[1:]
		}
	}
	targets, err := p.targets(w)
	if err != nil {
		return err
	}
	if err := p.checkPaths(w, "grep", noRevisions("grep")); err != nil {
		return err
	}
	gitArgs := []string{"grep"}
	if ui.ColorsOut() {
		gitArgs = append(gitArgs, "--color=always") // git sees a pipe, not pit's terminal
	}
	gitArgs = append(gitArgs, p.opts...)
	for _, pattern := range patterns {
		gitArgs = append(gitArgs, "-e", pattern)
	}

	type result struct {
		out []byte
		err error
	}
	results := eachTarget(targets, func(t workspace.Target) result {
		out, err := git.Combined(t.Repo.Dir, pathspecArgs(slices.Clone(gitArgs), t)...)
		return result{out, err}
	})
	matched := false
	var failed []string
	for i, res := range results {
		var exit *exec.ExitError
		switch {
		case res.err == nil:
			matched = true
		case errors.As(res.err, &exit) && exit.ExitCode() == 1: // no match
			continue
		default:
			failed = append(failed, targets[i].Repo.Label())
		}
		if len(res.out) == 0 && res.err == nil {
			continue // -q
		}
		header(targets[i].Repo)
		printOutput(res.out, res.err)
		ui.End()
	}
	switch {
	case len(failed) > 0:
		return fmt.Errorf("grep failed in %s", strings.Join(failed, ", "))
	case !matched:
		return errSilent
	}
	return nil
}
