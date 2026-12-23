package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/patrickbergner/pit/internal/config"
	"github.com/patrickbergner/pit/internal/git"
	"github.com/patrickbergner/pit/internal/ui"
	"github.com/patrickbergner/pit/internal/workspace"
)

// noteCredentials tells where git can ask for the credentials it wanted in r but couldn't ask for, as it ran in parallel with others.
func noteCredentials(r *workspace.Repo) {
	ui.Note("%s: git needs credentials there, which it can't ask for while pit runs it in parallel; git fetch in %s asks for them",
		r.Label(), r.Dir)
}

// canAsk reports whether someone can answer what git asks: pit's messages go to a terminal. Tests replace it.
var canAsk = func() bool { return ui.Terminal(os.Stderr) }

// inTurns runs f for the repos in parallel, where git can't ask for anything (see git.Combined), and returns the results in the repos'
// order. A repo whose run needed credentials then gets a turn of its own, in which f runs with asking set: git, or the ssh it connects
// through, may ask for them on the terminal, if someone can answer there (canAsk); otherwise the result stays, and the caller says where
// to enter them. One answer often does for the other repos too, as a key that ssh now has in its agent or a password that a credential
// helper keeps, so after each turn the repos still waiting run in parallel again, and only those that still lack credentials get turns.
// doing says what git needs them for, as in "to fetch".
func inTurns[T any](repos []*workspace.Repo, doing string, f func(r *workspace.Repo, asking bool) T, needsCredentials func(T) bool) []T {
	results := workspace.Parallel(repos, func(r *workspace.Repo) T { return f(r, false) })
	var waiting []int // indexes of the repos still lacking credentials, in config order
	for i, res := range results {
		if needsCredentials(res) {
			waiting = append(waiting, i)
		}
	}
	for len(waiting) > 0 && canAsk() && stopped() == nil {
		i := waiting[0]
		waiting = waiting[1:]
		ui.Note("%s: git needs credentials %s, so it runs there on its own, where it can ask for them", repos[i].Label(), doing)
		results[i] = f(repos[i], true)
		if len(waiting) == 0 {
			break
		}
		rest := make([]*workspace.Repo, len(waiting))
		for k, j := range waiting {
			rest[k] = repos[j]
		}
		var still []int
		for k, res := range workspace.Parallel(rest, func(r *workspace.Repo) T { return f(r, false) }) {
			results[waiting[k]] = res
			if needsCredentials(res) {
				still = append(still, waiting[k])
			}
		}
		waiting = still
	}
	return results
}

// fetchAll fetches the repos in parallel, with turns for those that need credentials (see inTurns). Afterwards, each repo that printed
// something gets a block with it; quiet shows only failures.
func fetchAll(w *workspace.Workspace, repos []*workspace.Repo, opts []string, quiet bool) error {
	return fetchEach(w, repos, func(*workspace.Repo) []string { return opts }, quiet)
}

// keepTags are the options for a git fetch that comes before a push: with fetch.pruneTags, it would delete the new tags, as the remote
// doesn't have them yet.
var keepTags = []string{"--no-prune-tags"}

// fetchEach is fetchAll with arguments for git fetch per repo.
func fetchEach(w *workspace.Workspace, repos []*workspace.Repo, optsFor func(*workspace.Repo) []string, quiet bool) error {
	type result struct {
		out []byte
		err error
	}
	// Worktrees of one repository share its refs, which one git fetch at a time can lock: they take turns.
	turns := map[*workspace.Repo]*sync.Mutex{}
	for _, r := range repos {
		turns[w.Worktrees(r)[0]] = &sync.Mutex{}
	}
	fetch := func(r *workspace.Repo, asking bool) result {
		if !r.HasRemotes() {
			return result{}
		}
		turn := turns[w.Worktrees(r)[0]]
		turn.Lock()
		defer turn.Unlock()
		run := git.Combined
		if asking {
			run = git.Asking
		}
		out, err := run(r.Dir, append([]string{"fetch"}, optsFor(r)...)...)
		return result{out, err}
	}
	needsCredentials := func(res result) bool { return res.err != nil && git.NeedsCredentials(string(res.out)) }
	results := inTurns(repos, "to fetch", fetch, needsCredentials)
	var failed []string
	for i, res := range results {
		if res.err != nil {
			failed = append(failed, repos[i].Label())
		} else if quiet || len(res.out) == 0 {
			continue
		}
		header(repos[i])
		printOutput(res.out, res.err)
		if git.NeedsCredentials(string(res.out)) {
			noteCredentials(repos[i])
		}
		ui.End()
	}
	if len(failed) > 0 {
		return fmt.Errorf("fetch failed in %s", strings.Join(failed, ", "))
	}
	return nil
}

func cmdFetch(w *workspace.Workspace, args []string) error {
	p, err := parseArgs("fetch", args, spec{passthrough: true, gitArgs: true})
	if err != nil {
		return err
	}
	repos, err := p.selected(w)
	if err != nil {
		return err
	}
	return fetchAll(w, repos, p.opts, false)
}

// pullValues are the git pull options whose value can be an argument of its own.
var pullValues = []string{"-s", "--strategy", "-X", "--strategy-option", "--cleanup", "--upload-pack", "--depth", "--deepen",
	"--shallow-since", "--shallow-exclude", "--refmap", "-o", "--server-option", "--negotiation-tip"}

// pullSource returns the arguments for git pull that name what to pull: a remote, and maybe branches.
func pullSource(args []string) []string {
	var source []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--":
			return append(source, args[i+1:]...)
		case !strings.HasPrefix(a, "-"):
			source = append(source, a)
		case !strings.Contains(a, "=") && hasOpt([]string{a}, pullValues...):
			i++
		}
	}
	return source
}

func cmdPull(w *workspace.Workspace, args []string) error {
	p, err := parseArgs("pull", args, spec{passthrough: true, flags: "qvnkfatp46", gitArgs: true})
	if err != nil {
		return err
	}
	repos, err := p.selected(w)
	if err != nil {
		return err
	}
	source := pullSource(p.opts)
	statuses := map[*workspace.Repo]repoStatus{}
	var targets []workspace.Target
	for _, s := range readStatuses(targetsOf(repos)) {
		statuses[s.repo] = s
		switch {
		case s.err != nil || len(source) > 0:
		case s.Detached:
			ui.Note("%s: skipped, HEAD is detached", s.repo.Label())
			continue
		case s.offReference(): // skipped in its turn
		case s.Upstream == "" || s.UpstreamGone:
			if s.repo.HasRemotes() {
				ui.Note("%s: skipped, %s has no upstream", s.repo.Label(), s.Branch)
			}
			continue
		}
		targets = append(targets, workspace.Target{Repo: s.repo})
	}
	return eachInTurn("pull", targets, func(t workspace.Target) error {
		r, s := t.Repo, statuses[t.Repo]
		header(r)
		defer ui.End()
		if s.err != nil {
			ui.Error("%s", s.err)
			return s.err
		}
		if len(source) == 0 && s.offReference() {
			ui.Warn("skipped, on %s, not on its reference branch %s", s.Branch, r.Ext.Branch)
			return nil
		}
		pull := append([]string{"pull"}, p.opts...)

		// Two things show only once the repo is fetched, so that comes first where they matter: whether a remote that was empty when it was
		// cloned has the branch by now, and whether what comes would destroy the clone of an external inside.
		unpublished := func() bool {
			return len(source) == 0 && s.Unborn && !git.OK(r.Dir, "rev-parse", "-q", "--verify", "refs/remotes/"+s.Upstream)
		}
		empty := unpublished()
		clones := slices.DeleteFunc(w.Inside(r), func(n *workspace.Repo) bool { return !n.Cloned() })
		if !empty && (len(clones) == 0 || hasOpt(p.opts, "--dry-run")) {
			return git.Pass(r.Dir, pull...)
		}
		fetch := []string{"fetch"}
		if empty || len(source) > 0 || hasOpt(p.opts, "-q", "--quiet") { // with a source, git pull lists what it fetched once more
			fetch = append(fetch, "--quiet")
		}
		if err := git.Pass(r.Dir, append(fetch, source...)...); err != nil {
			return err
		}
		if unpublished() {
			ui.Warn("skipped, %s doesn't exist yet", s.Upstream)
			return nil
		}
		name := s.Upstream
		if len(source) > 0 {
			name = strings.Join(source, " ")
		}
		var taken []string
		for _, commit := range fetchedToMerge(r) {
			taken = append(taken, takenPlaces(r, clones, commit, name)...)
		}
		if len(taken) > 0 {
			for _, t := range taken {
				ui.Error("%s", t)
			}
			err := errors.New("not pulled, as git would overwrite or delete the clone there; move it elsewhere first, or delete it if " +
				"everything in it is pushed")
			ui.Error("%s", err)
			return err
		}
		return git.Pass(r.Dir, pull...)
	})
}

// fetchedToMerge returns the commits that the last git fetch in r left for git pull to merge or to rebase onto.
func fetchedToMerge(r *workspace.Repo) []string {
	data, _ := os.ReadFile(filepath.Join(r.GitDir(), "FETCH_HEAD"))
	var commits []string
	for _, l := range strings.Split(string(data), "\n") { // <commit>\t<"not-for-merge" or nothing>\t<where it is from>
		if f := strings.SplitN(l, "\t", 3); len(f) == 3 && f[1] == "" {
			commits = append(commits, f[0])
		}
	}
	return commits
}

// pushStep is what pit push does in one repo: push the branch, its new tags, or both.
type pushStep struct {
	repo    *workspace.Repo
	branch  string
	dest    string   // e.g. origin/main; "" if only tags are pushed
	setUp   bool     // no upstream yet: push -u
	commits []string // "<hash> <subject>"
	drops   []string // the commits that a forced push takes off dest, in the same form
	remote  string   // where branch and tags go
	ref     string   // the branch on the remote, e.g. refs/heads/main
	tags    []string // new tags on the branch
	blocked string   // why the repo can't be pushed, e.g. it diverged from its upstream
}

// pushesBranch reports whether the step pushes the branch; otherwise it pushes only tags.
func (st pushStep) pushesBranch() bool { return st.dest != "" }

// what tells what the step pushes: "main -> origin/main, 2 commits, tag v1.4.1", or "tag v1.4.1 -> origin".
func (st pushStep) what() string {
	var parts []string
	if st.pushesBranch() {
		parts = append(parts, st.branch+" -> "+st.dest)
		if len(st.commits) > 0 || len(st.drops) == 0 {
			parts = append(parts, ui.Plural(len(st.commits), "commit"))
		}
		if len(st.drops) > 0 {
			parts = append(parts, "drops "+ui.Plural(len(st.drops), "commit")+" there")
		}
	}
	if len(st.tags) > 0 {
		t := tagList(st.tags, func(s string) string { return s })
		if !st.pushesBranch() {
			t += " -> " + st.remote
		}
		parts = append(parts, t)
	}
	return strings.Join(parts, ", ")
}

// args returns the arguments of the step's git push. The branch goes to its upstream branch by name, as the plan said, whatever
// push.default and the like would make of a plain git push, and with full ref names, as a tag may have the same one. With tags, branch and
// tags go in one atomic push, so that a tag never gets to the remote without the commits it is on.
func (st pushStep) args(opts []string) []string {
	args := []string{"push"}
	if st.pushesBranch() && len(st.tags) > 0 {
		args = append(args, "--atomic")
	}
	if st.setUp {
		args = append(args, "-u")
	}
	args = append(args, st.remote)
	if st.pushesBranch() {
		args = append(args, "refs/heads/"+st.branch+":"+st.ref)
	}
	for _, t := range st.tags {
		args = append(args, "refs/tags/"+t)
	}
	return append(args, opts...)
}

// tagList returns "tag v1" or "tags v1, v2", the names passed through paint.
func tagList(tags []string, paint func(string) string) string {
	names := make([]string, len(tags))
	for i, t := range tags {
		names[i] = paint(t)
	}
	if len(tags) == 1 {
		return "tag " + names[0]
	}
	return "tags " + strings.Join(names, ", ")
}

func cmdPush(w *workspace.Workspace, args []string) error {
	p, err := parseArgs("push", args, spec{bools: []string{"n|dry-run", "i|interactive", "y|yes"}, passthrough: true, flags: "fuqvd46",
		noPaths: true})
	if err != nil {
		return err
	}
	repos, err := p.selected(w)
	if err != nil {
		return err
	}
	if err := pushOptions(p); err != nil {
		return err
	}
	if err := fetchAll(w, repos, keepTags, true); err != nil {
		return err
	}
	_, err = pushRepos(w, p, repos)
	return err
}

// pushOptions checks the options of pit push.
func pushOptions(p *parsed) error {
	if p.on("interactive") && p.on("yes") {
		return errors.New("push: -i (ask) and -y (don't ask) exclude each other")
	}
	for _, o := range []string{"--tags", "--follow-tags"} {
		if hasOpt(p.opts, o) {
			return fmt.Errorf("push: pit pushes the new tags on each branch it pushes by itself; leave out %s", o)
		}
	}
	return nil
}

// How a push may drop commits that its upstream branch has: not at all, only commits that the branch once had here, too, or any.
const (
	noForce = iota
	forceOwn
	forceAny
)

// forcing tells how the options for git push force it. --force-with-lease protects commits nobody here has seen: git goes by what was
// fetched last, which after pit's own fetch is everything, so pit looks itself (see hadUpstream). With an expected value given, git compares
// that.
func forcing(opts []string) int {
	force, lease := false, noForce
	for _, o := range opts {
		switch {
		case o == "-f" || o == "--force":
			force = true
		case o == "--no-force":
			force = false
		case o == "--no-force-with-lease":
			lease = noForce
		case hasOpt([]string{o}, "--force-with-lease") && strings.Contains(o, ":"):
			lease = forceAny
		case hasOpt([]string{o}, "--force-with-lease"):
			lease = max(lease, forceOwn)
		}
	}
	if force {
		return forceAny
	}
	return lease
}

// hadUpstream reports whether the branch once had the commit that its upstream is at, going by the branch's reflog; if not, that commit is
// somebody else's. It is what git's --force-if-includes checks, but that looks for the upstream's branch name here.
func hadUpstream(r *workspace.Repo, branch string) bool {
	was, err := git.Output(r.Dir, "reflog", "show", "--format=%H", "refs/heads/"+branch, "--")
	if err != nil || was == "" {
		return false
	}
	revs := "@{upstream}\n^" + strings.ReplaceAll(was, "\n", "\n^") + "\n"
	foreign, err := git.Input(r.Dir, revs, "rev-list", "--ignore-missing", "-n", "1", "--stdin")
	return err == nil && foreign == ""
}

// pushRepos is pit push in the repos, once the options are checked (pushOptions) and the repos fetched: the plan, the questions, the
// pushes. It returns the steps pushed.
func pushRepos(w *workspace.Workspace, p *parsed, repos []*workspace.Repo) ([]pushStep, error) {
	// asks reports whether pit asks before pushing r: -y and -i decide for all repos, otherwise the settings for r's groups
	asks := func(r *workspace.Repo) bool {
		switch {
		case p.on("yes"):
			return false
		case p.on("interactive"):
			return true
		case r.IsRoot():
			return w.Config.Settings.AskBeforePush([]string{config.RootKey})
		}
		return w.Config.Settings.AskBeforePush(r.Ext.Groups)
	}
	force := forcing(p.opts)
	statuses := readStatuses(targetsOf(repos))
	tags := findNewTags(statuses)

	var steps []pushStep
	var problems []string
	var unpushable []string // repos left out because of a problem
	for _, s := range statuses {
		r := s.repo
		nt := tags[r]
		if nt.err != nil {
			ui.Warn("%s: can't tell which tags %s lacks, so none are pushed: %s", r.Label(), nt.remote, nt.err)
			if git.NeedsCredentials(nt.err.Error()) {
				noteCredentials(r)
			}
		}
		if len(nt.elsewhere) > 0 {
			ui.Note("%s: not pushing %s, not on %s", r.Label(), tagList(nt.elsewhere, func(s string) string { return s }), s.Branch)
		}
		switch {
		case s.err != nil:
			problems = append(problems, fmt.Sprintf("%s: %s", r.Label(), s.err))
			unpushable = append(unpushable, r.Label())
			continue
		case s.Unborn:
			continue
		case s.Upstream != "" && !s.UpstreamGone:
			// Without commits of its own, a branch is just behind, unless it was set back from where the upstream is. Forcing that push takes
			// the upstream back as well.
			had := s.Behind > 0 && force != noForce && hadUpstream(r, s.Branch)
			if s.Ahead == 0 && !had && len(nt.onBranch) == 0 {
				continue
			}
			remote, ref := upstreamOf(s)
			if remote == "." {
				if r.HasRemotes() {
					ui.Note("%s: skipped, the upstream %s of %s is a branch of the repo itself; git push -u publishes %s", r.Label(),
						s.Upstream, s.Branch, s.Branch)
				}
				continue
			}
			st := pushStep{repo: r, branch: s.Branch, remote: remote, ref: ref, tags: nt.onBranch}
			if s.Ahead > 0 || had {
				st.dest, st.commits = s.Upstream, logLines(r, "@{upstream}..HEAD")
			}
			switch {
			case !st.pushesBranch() || s.Behind == 0:
			case force == noForce:
				st.blocked = fmt.Sprintf("%s and %s have diverged (↑%d ↓%d); pit pull first", s.Branch, s.Upstream, s.Ahead, s.Behind)
			case force == forceOwn && !had:
				st.blocked = fmt.Sprintf("%s has commits that %s never had, which --force-with-lease protects; pit pull brings them here, "+
					"pit push --force drops them", s.Upstream, s.Branch)
			}
			if st.pushesBranch() && force != noForce {
				st.drops = logLines(r, "HEAD..@{upstream}")
			}
			steps = append(steps, st)
			continue
		}
		// no upstream (or it is gone)
		if !s.repo.HasRemotes() {
			continue
		}
		if s.Detached {
			ui.Note("%s: skipped, HEAD is detached", r.Label())
			continue
		}
		if s.UpstreamGone {
			// The branch was published and then deleted on the remote, typically once it was merged. Pushing it would bring it back.
			commits := logLines(r, "HEAD", "--not", "--remotes")
			if len(commits) == 0 {
				ui.Note("%s: skipped, the upstream %s of %s is gone and there are no new commits", r.Label(), s.Upstream, s.Branch)
				continue
			}
			steps = append(steps, pushStep{repo: r, branch: s.Branch, dest: s.Upstream, commits: commits, blocked: fmt.Sprintf(
				"the upstream %s of %s is gone; publish the branch again with git push -u, or move its commits elsewhere", s.Upstream, s.Branch)})
			continue
		}
		if !git.OK(r.Dir, "remote", "get-url", "origin") {
			ui.Note("%s: skipped, %s has no upstream and there is no remote 'origin'", r.Label(), s.Branch)
			continue
		}
		st := pushStep{repo: r, branch: s.Branch, remote: "origin", ref: "refs/heads/" + s.Branch, tags: nt.onBranch}
		commits := logLines(r, "HEAD", "--not", "--remotes=origin")
		if len(commits) > 0 || !git.OK(r.Dir, "rev-parse", "-q", "--verify", "refs/remotes/origin/"+s.Branch) {
			st.dest, st.setUp, st.commits = "origin/"+s.Branch, true, commits
		} else if len(st.tags) == 0 {
			continue
		}
		steps = append(steps, st)
	}

	if len(steps) == 0 && len(problems) == 0 {
		fmt.Println("nothing to push")
		return nil, nil
	}
	// the plan: a block per repo with where it goes, the commits and the tags
	var pushable []pushStep
	for _, st := range steps {
		if st.blocked != "" {
			problems = append(problems, st.repo.Label()+": "+st.blocked)
			unpushable = append(unpushable, st.repo.Label())
		} else {
			pushable = append(pushable, st)
		}
		header(st.repo)
		if st.pushesBranch() {
			line := ui.Green(st.branch) + " -> " + st.dest
			if st.setUp {
				line += "  (sets upstream)"
			}
			if st.blocked != "" {
				line += "  " + ui.Red("(can't push)")
			}
			fmt.Println(line)
			list := func(indent string, commits []string) {
				for _, c := range commits {
					hash, subject, _ := strings.Cut(c, " ")
					fmt.Println(indent + ui.Yellow(hash) + " " + subject)
				}
			}
			list("  ", st.commits)
			if len(st.drops) > 0 {
				fmt.Println("  " + ui.Red("drops "+ui.Plural(len(st.drops), "commit")+" of "+st.dest+":"))
				list("    ", st.drops)
			}
		}
		if len(st.tags) > 0 {
			fmt.Println(tagList(st.tags, ui.Yellow) + " -> " + st.remote)
		}
		ui.End()
	}
	for _, pr := range problems {
		ui.Error("%s", pr)
	}
	var asked, unasked []pushStep
	for _, st := range pushable {
		if asks(st.repo) {
			asked = append(asked, st)
		} else {
			unasked = append(unasked, st)
		}
	}
	switch {
	case p.on("dry-run"):
		if len(problems) > 0 {
			return nil, errSilent
		}
		return nil, nil
	case len(problems) > 0 && len(asked) == 0:
		// Without questions nobody chose to leave these repos behind, so related commits elsewhere aren't pushed either.
		return nil, errors.New("push: nothing was pushed (pit push -i asks repo by repo and pushes the others)")
	case len(pushable) == 0:
		return nil, errors.New("push: nothing was pushed")
	}
	if len(unpushable) > 0 {
		ui.Note("skipping %s; asking about the other repos", strings.Join(unpushable, ", "))
	}
	steps = pushable
	if len(asked) > 0 {
		if len(unasked) > 0 {
			names := make([]string, len(unasked))
			for i, st := range unasked {
				names[i] = st.repo.Label()
			}
			ui.Note("pushing %s without asking, as configured", strings.Join(names, ", "))
		}
		chosen, err := askPush(asked)
		if err != nil {
			return nil, err
		}
		yes := map[*workspace.Repo]bool{}
		for _, st := range chosen {
			yes[st.repo] = true
		}
		steps = slices.DeleteFunc(steps, func(st pushStep) bool { return asks(st.repo) && !yes[st.repo] })
		if len(steps) == 0 {
			ui.Note("nothing pushed")
			return nil, notPushed(unpushable)
		}
		fmt.Fprintln(os.Stderr) // the questions end, the pushes begin
	}

	// progress tells where the pushes stand when they end early: steps[:done] are pushed, steps[next:] are still to do
	progress := func(done, next int) {
		var pushed, rest []string
		for _, d := range steps[:done] {
			pushed = append(pushed, d.repo.Label())
		}
		for _, d := range steps[next:] {
			rest = append(rest, d.repo.Label())
		}
		if len(pushed) > 0 {
			ui.Note("pushed: %s", strings.Join(pushed, ", "))
		}
		if len(rest) > 0 {
			ui.Note("not pushed yet: %s", strings.Join(rest, ", "))
		}
		if len(unpushable) > 0 {
			ui.Note("can't push: %s", strings.Join(unpushable, ", "))
		}
	}
	for i, st := range steps {
		if err := stopped(); err != nil {
			progress(i, i)
			return steps[:i], err
		}
		header(st.repo)
		err := git.Pass(st.repo.Dir, st.args(p.opts)...)
		ui.End()
		if err != nil {
			progress(i, i+1)
			return steps[:i], fmt.Errorf("push failed in %s", st.repo.Label())
		}
	}
	ui.Note("pushed %s", ui.Plural(len(steps), "repo"))
	return steps, notPushed(unpushable)
}

// newTags are the tags of a repo that its push remote lacks: those on the current branch, which pit push pushes along with it, and the
// others, which it leaves alone.
type newTags struct {
	remote    string
	onBranch  []string
	elsewhere []string
	err       error
}

// upstreamOf returns the remote and the branch there that a repo's current branch has as its upstream, e.g. origin and refs/heads/main. The
// remote is "." for a branch of the repo itself.
func upstreamOf(s repoStatus) (remote, ref string) {
	out, _ := git.Output(s.repo.Dir, "for-each-ref", "--format=%(upstream:remotename)%00%(upstream:remoteref)", "refs/heads/"+s.Branch)
	remote, ref, _ = strings.Cut(out, "\x00")
	return remote, ref
}

// tagRemote returns the remote pit push sends a repo's tags to, along with its branch: the upstream's remote, or origin if the branch has
// no upstream; "" if there is no such remote (or the upstream is in the repo itself).
func tagRemote(s repoStatus) string {
	remote := "origin"
	if s.Upstream != "" && !s.UpstreamGone {
		remote, _ = upstreamOf(s)
	}
	if remote == "" || !git.OK(s.repo.Dir, "remote", "get-url", remote) {
		return ""
	}
	return remote
}

// findNewTags asks the remotes, in parallel, which tags they lack. Repos without tags don't need to ask.
func findNewTags(statuses []repoStatus) map[*workspace.Repo]newTags {
	var rs []*workspace.Repo
	byRepo := map[*workspace.Repo]repoStatus{}
	for _, s := range statuses {
		rs, byRepo[s.repo] = append(rs, s.repo), s
	}
	found := map[*workspace.Repo]newTags{}
	for i, nt := range workspace.Parallel(rs, func(r *workspace.Repo) newTags { return lookupNewTags(byRepo[r]) }) {
		found[rs[i]] = nt
	}
	return found
}

func lookupNewTags(s repoStatus) newTags {
	r := s.repo
	if s.err != nil || s.Detached || s.Unborn || !r.HasRemotes() {
		return newTags{}
	}
	local, err := tagNames(r, "--sort=version:refname")
	if err != nil || len(local) == 0 {
		return newTags{err: err}
	}
	nt := newTags{remote: tagRemote(s)}
	if nt.remote == "" {
		return newTags{}
	}
	out, err := git.Output(r.Dir, "ls-remote", "--tags", "--refs", nt.remote)
	if err != nil {
		nt.err = err
		return nt
	}
	onRemote := map[string]bool{}
	for _, l := range strings.Split(out, "\n") {
		if _, ref, ok := strings.Cut(l, "\t"); ok {
			onRemote[strings.TrimPrefix(ref, "refs/tags/")] = true
		}
	}
	onBranch, err := tagNames(r, "--merged=HEAD")
	if err != nil {
		nt.err = err
		return nt
	}
	for _, t := range local {
		switch {
		case onRemote[t]:
		case slices.Contains(onBranch, t):
			nt.onBranch = append(nt.onBranch, t)
		default:
			nt.elsewhere = append(nt.elsewhere, t)
		}
	}
	return nt
}

// tagNames returns the names of the repo's tags that git for-each-ref lists with the options. Unlike git tag, that has no output for people,
// such as columns.
func tagNames(r *workspace.Repo, opts ...string) ([]string, error) {
	// sorted by version, v1.0.0-rc1 comes before v1.0.0
	args := []string{"-c", "versionsort.suffix=-", "for-each-ref", "--format=%(refname:strip=2)"}
	out, err := git.Output(r.Dir, append(append(args, opts...), "refs/tags")...)
	if err != nil || out == "" {
		return nil, err
	}
	return strings.Split(out, "\n"), nil
}

// notPushed makes pit exit with an error when repos were left out because of a problem, so the push doesn't look complete.
func notPushed(repos []string) error {
	if len(repos) == 0 {
		return nil
	}
	return fmt.Errorf("push: not pushed because of the problems above: %s", strings.Join(repos, ", "))
}

const pushHelp = `y - push this repo
n - don't push this repo
a - push this repo and all remaining ones
s - skip this repo and all remaining ones
? - show this help`

// askPush asks repo by repo whether to push and returns the steps to do. All questions come before the first push, so a no costs nothing
// and the pushes then run without interruption.
func askPush(steps []pushStep) ([]pushStep, error) {
	var chosen []pushStep
	for i, st := range steps {
		prompt := fmt.Sprintf("(%d/%d) Push %s: %s? [y,n,a,s,?]", i+1, len(steps), st.repo.Label(), st.what())
		for {
			answer, err := ui.Ask(prompt, interruptCh)
			if errors.Is(err, ui.ErrNoAnswer) {
				return nil, errors.New("push: no answer on stdin, nothing was pushed (pit push -y pushes without asking)")
			} else if err != nil {
				return nil, fmt.Errorf("push: %w, nothing was pushed", err)
			}
			switch answer {
			case "y", "yes":
				chosen = append(chosen, st)
			case "n", "no":
			case "a", "all":
				return append(chosen, steps[i:]...), nil
			case "s", "skip":
				return chosen, nil
			default:
				fmt.Fprintln(os.Stderr, pushHelp)
				continue
			}
			break
		}
	}
	return chosen, nil
}

// logLines lists commits as "<hash> <subject>".
func logLines(r *workspace.Repo, revs ...string) []string {
	out, err := git.Output(r.Dir, append([]string{"log", "--format=%h %s"}, revs...)...)
	if err != nil || out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

func cmdEach(w *workspace.Workspace, args []string) error {
	// pit's own options (-r, -g) come first; everything from the first other argument (or after "--") is git's
	var own []string
	for len(args) > 0 {
		a := args[0]
		if a == "--" {
			args = args[1:]
			break
		}
		if a == "-r" || a == "--repo" || a == "-g" || a == "--group" {
			if len(args) < 2 {
				return errors.New("each: option " + a + " needs a value")
			}
			own, args = append(own, args[:2]...), args[2:]
			continue
		}
		if strings.HasPrefix(a, "-r") || strings.HasPrefix(a, "--repo=") || strings.HasPrefix(a, "-g") || strings.HasPrefix(a, "--group=") {
			own, args = append(own, a), args[1:]
			continue
		}
		break
	}
	if len(args) == 0 {
		return errors.New("each: give the git command to run, e.g. pit each -- switch -c feature/x")
	}
	p, err := parseArgs("each", own, spec{noPaths: true})
	if err != nil {
		return err
	}
	repos, err := p.selected(w)
	if err != nil {
		return err
	}
	return sequence("git "+args[0], targetsOf(repos), true, func(workspace.Target) []string { return args })
}
