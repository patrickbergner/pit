package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/patrickbergner/pit/internal/git"
	"github.com/patrickbergner/pit/internal/ui"
	"github.com/patrickbergner/pit/internal/workspace"
)

// resetPlan is what pit refreset does in an external to make its clone a fresh checkout of the reference branch: what it ends, discards
// and deletes on the way, or the problem that keeps it from doing so.
type resetPlan struct {
	repo    *workspace.Repo
	from    string     // what is checked out, painted: the branch (with ↑↓ against origin for the reference branch) or the detached HEAD
	actions []string   // how HEAD gets to origin's reference branch, a line each
	losses  []string   // what goes, a line each
	commits []string   // commits of the reference branch that origin doesn't have, "<hash> <subject>"; listed under the last loss
	quits   [][]string // the git commands that end the operations in progress
	done    bool       // the clone is like a fresh checkout already
	problem string
}

func cmdRefreset(w *workspace.Workspace, args []string) error {
	p, err := parseArgs("refreset", args, spec{bools: []string{"n|dry-run", "y|yes"}, noPaths: true})
	if err != nil {
		return err
	}
	if p.on("dry-run") && p.on("yes") {
		return errors.New("refreset: -n (only show) and -y (don't ask) exclude each other")
	}
	selected, err := p.selected(w)
	if err != nil {
		return err
	}
	var repos []*workspace.Repo
	for _, r := range selected {
		if !r.IsRoot() {
			repos = append(repos, r)
		} else if p.narrowed() {
			return errors.New("refreset: the root repo has no reference branch; refreset resets externals")
		}
	}
	if len(repos) == 0 {
		fmt.Println("no cloned externals")
		return nil
	}

	// origin first, so that nothing is fetched from, or reset to, another repo than the configured one
	failed := 0
	for i, problem := range workspace.Parallel(repos, originMismatch) {
		if problem != "" {
			ui.Error("%s: %s", repos[i].Label(), problem)
			failed++
		}
	}
	if failed > 0 {
		return errors.New("refreset: nothing was reset")
	}
	// The reference branch only, whatever the clone's fetch refspec says (a single-branch clone of another branch has none for it).
	refspec := func(r *workspace.Repo) []string {
		return []string{"origin", "+refs/heads/" + r.Ext.Branch + ":refs/remotes/origin/" + r.Ext.Branch}
	}
	if err := fetchEach(repos, refspec, true); err != nil {
		return fmt.Errorf("refreset: %w; nothing was reset", err)
	}

	var todo []resetPlan
	done := 0
	for _, pl := range workspace.Parallel(repos, func(r *workspace.Repo) resetPlan { return planReset(w, r) }) {
		switch {
		case pl.problem != "":
			ui.Error("%s: %s", pl.repo.Label(), pl.problem)
			failed++
		case pl.done:
			done++
		default:
			todo = append(todo, pl)
		}
	}
	if failed > 0 {
		return errors.New("refreset: nothing was reset")
	}
	for _, pl := range todo {
		header(pl.repo)
		pl.print()
		ui.End()
	}
	switch {
	case done > 0 && len(todo) == 0:
		fmt.Printf("%s already like a fresh checkout\n", all(done, "external"))
	case done > 0:
		fmt.Printf("%s already like a fresh checkout\n", ui.Plural(done, "more external"))
	}
	if len(todo) == 0 || p.on("dry-run") {
		return nil
	}
	if !p.on("yes") {
		answer, err := ui.Ask(fmt.Sprintf("Reset %s as shown? [y,N]", ui.Plural(len(todo), "external")), interruptCh)
		if errors.Is(err, ui.ErrNoAnswer) {
			return errors.New("refreset: no answer on stdin, nothing was reset (pit refreset -y resets without asking)")
		} else if err != nil {
			return fmt.Errorf("refreset: %w, nothing was reset", err)
		}
		if answer != "y" && answer != "yes" {
			ui.Note("nothing was reset")
			return nil
		}
	}

	var resetFailed []string
	for i, pl := range todo {
		if stopped() != nil {
			var rest []string
			for _, pl := range todo[i:] {
				rest = append(rest, pl.repo.Label())
			}
			return fmt.Errorf("refreset: interrupted; not reset: %s", strings.Join(rest, ", "))
		}
		header(pl.repo)
		if err := pl.run(w); err != nil {
			ui.Error("%s", err)
			resetFailed = append(resetFailed, pl.repo.Label())
		} else {
			fmt.Println(ui.Green(pl.repo.Ext.Branch) + " = origin/" + pl.repo.Ext.Branch + ": " + strings.Join(logLines(pl.repo, "-1", "HEAD"), ""))
		}
		ui.End()
	}
	if len(resetFailed) > 0 {
		return fmt.Errorf("refreset failed in %s", strings.Join(resetFailed, ", "))
	}
	return nil
}

// originMismatch tells why the external's origin isn't the configured repo, if it isn't.
func originMismatch(r *workspace.Repo) string {
	url, err := git.Output(r.Dir, "remote", "get-url", "origin")
	switch {
	case err != nil:
		return "no remote 'origin'; git remote add origin " + r.Ext.URL + " adds it"
	case normalizeURL(url) != normalizeURL(r.Ext.URL):
		return fmt.Sprintf("origin is %s, but %s is configured; git remote set-url origin %s makes it the configured one", url, r.Ext.URL,
			r.Ext.URL)
	}
	return ""
}

// planReset looks at a fetched external: what resetting it would end, discard and delete, or what keeps it from being reset.
func planReset(w *workspace.Workspace, r *workspace.Repo) resetPlan {
	pl := resetPlan{repo: r}
	ref, remote := r.Ext.Branch, "origin/"+r.Ext.Branch
	gitDir := r.GitDir()
	exists := func(name string) bool {
		_, err := os.Stat(filepath.Join(gitDir, filepath.FromSlash(name)))
		return err == nil
	}
	if exists("index.lock") {
		pl.problem = "git runs there, or crashed and left " + filepath.Join(gitDir, "index.lock") + " behind; delete it if no git runs"
		return pl
	}
	target, err := git.Output(r.Dir, "rev-parse", "-q", "--verify", "refs/remotes/"+remote+"^{commit}")
	if err != nil {
		pl.problem = "origin has no branch " + ref
		return pl
	}
	if other := otherWorktree(r, ref); other != "" {
		pl.problem = fmt.Sprintf("%s is checked out in the worktree %s; switch that one to another branch first", ref, other)
		return pl
	}
	for _, n := range w.Inside(r) {
		if tracked, _ := git.Output(r.Dir, "ls-tree", "-r", "--name-only", "refs/remotes/"+remote, "--", n.PathIn(r)); tracked != "" {
			pl.problem = fmt.Sprintf("%s has files in %s, where the external %s is", remote, n.PathIn(r), n.Name)
			return pl
		}
	}
	st, err := workspace.ReadStatus(r, nil)
	if err != nil {
		pl.problem = err.Error()
		return pl
	}
	head, _ := git.Output(r.Dir, "rev-parse", "-q", "--verify", "HEAD")
	switch {
	case st.Detached:
		short, _ := git.Output(r.Dir, "rev-parse", "--short", "HEAD")
		pl.from = ui.Red(short + " (detached)")
		pl.actions = append(pl.actions, fmt.Sprintf("switches to %s at %s", ref, remote))
	case st.Branch == ref:
		pl.from = ui.Green(st.Branch)
		ahead, behind := 0, 0
		if counts, err := git.Output(r.Dir, "rev-list", "--left-right", "--count", "HEAD...refs/remotes/"+remote); err == nil {
			fmt.Sscanf(counts, "%d %d", &ahead, &behind)
		}
		var ab []string
		if ahead > 0 {
			ab = append(ab, fmt.Sprintf("↑%d", ahead))
		}
		if behind > 0 {
			ab = append(ab, fmt.Sprintf("↓%d", behind))
		}
		if len(ab) > 0 {
			pl.from += "  " + strings.Join(ab, " ")
		}
		news := ""
		if behind > 0 {
			news = " (" + ui.Plural(behind, "new commit") + ")"
		}
		switch {
		case ahead > 0:
			pl.actions = append(pl.actions, "resets to "+remote+news)
		case behind > 0:
			pl.actions = append(pl.actions, "fast-forwards to "+remote+news)
		case head != target: // unborn
			pl.actions = append(pl.actions, "starts at "+remote)
		}
		if st.Upstream != remote {
			pl.actions = append(pl.actions, "makes "+remote+" its upstream")
		}
	default:
		pl.from = ui.Yellow(st.Branch)
		pl.actions = append(pl.actions, fmt.Sprintf("switches to %s at %s; %s stays as it is", ref, remote, st.Branch))
	}

	switch {
	case exists("rebase-apply/applying"):
		pl.quits = append(pl.quits, []string{"am", "--quit"})
	case exists("rebase-merge"), exists("rebase-apply"):
		pl.quits = append(pl.quits, []string{"rebase", "--quit"})
	}
	if exists("sequencer") {
		pl.quits = append(pl.quits, []string{"cherry-pick", "--quit"})
	}
	if exists("BISECT_LOG") {
		pl.quits = append(pl.quits, []string{"bisect", "reset", "HEAD"})
	}
	if st.Operation != "" {
		pl.losses = append(pl.losses, "stops "+st.Operation)
	}
	if n := len(st.Entries) - untracked(st); n > 0 {
		pl.losses = append(pl.losses, "discards the changes to "+ui.Plural(n, "tracked file"))
	}
	paths, repos := cleanPreview(w, r)
	if paths > 0 {
		pl.losses = append(pl.losses, "deletes "+ui.Plural(paths, "untracked or ignored path"))
	}
	for _, nested := range repos {
		pl.losses = append(pl.losses, "deletes the git repo "+nested+", which is no external")
	}
	if st.Detached {
		if n, _ := git.Output(r.Dir, "rev-list", "--count", "HEAD", "--not", "--branches", "--tags", "--remotes"); n != "" && n != "0" {
			count, _ := strconv.Atoi(n)
			pl.losses = append(pl.losses, "leaves "+ui.Plural(count, "commit")+" of the detached HEAD on no branch")
		}
	}
	if git.OK(r.Dir, "rev-parse", "-q", "--verify", "refs/heads/"+ref) {
		if pl.commits = logLines(r, "refs/remotes/"+remote+"..refs/heads/"+ref); len(pl.commits) > 0 {
			pl.losses = append(pl.losses, fmt.Sprintf("drops %s of %s that %s doesn't have:", ui.Plural(len(pl.commits), "commit"), ref, remote))
		}
	}
	pl.done = st.Branch == ref && !st.Detached && head == target && st.Upstream == remote && len(pl.losses) == 0 && len(pl.quits) == 0
	return pl
}

func untracked(st *workspace.Status) int {
	n := 0
	for _, e := range st.Entries {
		if e.Untracked() {
			n++
		}
	}
	return n
}

// cleanExcludes are the options that keep git clean away from the externals inside r: it removes ignored files too, which they are.
func cleanExcludes(w *workspace.Workspace, r *workspace.Repo) []string {
	escape := strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`)
	var args []string
	for _, n := range w.Inside(r) {
		args = append(args, "-e", "/"+escape.Replace(n.PathIn(r))+"/")
	}
	return args
}

// cleanPreview tells what git clean would delete in r: how many paths, and the git repos among them, which aren't externals.
func cleanPreview(w *workspace.Workspace, r *workspace.Repo) (paths int, repos []string) {
	out, err := git.Output(r.Dir, append([]string{"clean", "-ffdx", "-n"}, cleanExcludes(w, r)...)...)
	if err != nil || out == "" {
		return 0, nil
	}
	for _, l := range strings.Split(out, "\n") {
		p, ok := strings.CutPrefix(l, "Would remove ")
		if !ok {
			continue
		}
		if _, err := os.Stat(filepath.Join(r.Dir, filepath.FromSlash(p), ".git")); err == nil && strings.HasSuffix(p, "/") {
			repos = append(repos, strings.TrimSuffix(p, "/"))
		} else {
			paths++
		}
	}
	return paths, repos
}

// otherWorktree returns the linked worktree of r's repo that has branch checked out, if one does, as git would refuse to check it out.
func otherWorktree(r *workspace.Repo, branch string) string {
	top, err := git.Output(r.Dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return ""
	}
	out, err := git.Output(r.Dir, "worktree", "list", "--porcelain")
	if err != nil {
		return ""
	}
	var path string
	for _, l := range strings.Split(out, "\n") {
		if p, ok := strings.CutPrefix(l, "worktree "); ok {
			path = p
		} else if l == "branch refs/heads/"+branch && path != top {
			return path
		}
	}
	return ""
}

// print shows the plan in the external's block: what is checked out, how it gets to origin's reference branch, and what is lost.
func (pl resetPlan) print() {
	fmt.Println(pl.from)
	for _, a := range pl.actions {
		fmt.Println("  " + a)
	}
	for _, l := range pl.losses {
		fmt.Println("  " + ui.Yellow(l))
	}
	for _, c := range pl.commits {
		fmt.Println("    " + c)
	}
	if len(pl.losses) == 0 {
		fmt.Println("  nothing is lost")
	}
}

// run resets the external: it ends what is in progress, checks out the reference branch, forced, as origin has it, with origin as its
// upstream, and deletes everything git doesn't track there except the externals inside.
func (pl resetPlan) run(w *workspace.Workspace) error {
	r, ref := pl.repo, pl.repo.Ext.Branch
	remote := "refs/remotes/origin/" + ref
	steps := append(slices.Clone(pl.quits),
		[]string{"checkout", "-q", "-f", "-B", ref, remote},
		[]string{"reset", "-q", "--hard", remote}, // also ends a merge, cherry-pick or revert that checkout leaves
		[]string{"config", "branch." + ref + ".remote", "origin"},
		[]string{"config", "branch." + ref + ".merge", "refs/heads/" + ref},
		append([]string{"clean", "-q", "-ffdx"}, cleanExcludes(w, r)...),
	)
	for _, s := range steps {
		if err := gitDo(r.Dir, s...); err != nil {
			return err
		}
	}
	return nil
}
