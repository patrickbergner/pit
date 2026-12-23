package main

import (
	"errors"
	"fmt"
	"io/fs"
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
	for i, problem := range workspace.Parallel(repos, func(r *workspace.Repo) string { return originMismatch(w, r) }) {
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
	if err := fetchEach(w, repos, refspec, true); err != nil {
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
func originMismatch(w *workspace.Workspace, r *workspace.Repo) string {
	url, configured, err := originOf(w, r)
	switch {
	case err != nil:
		return "no remote 'origin'; git remote add origin " + r.Ext.URL + " adds it"
	case !configured:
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
	if taken := takenPlaces(r, w.Inside(r), "refs/remotes/"+remote, remote); len(taken) > 0 {
		pl.problem = strings.Join(taken, "; ")
		return pl
	}
	for _, n := range w.Inside(r) {
		if stray := strayAround(r, n, "refs/remotes/"+remote); stray != "" {
			pl.problem = fmt.Sprintf("%s is a git repo that is no external, and would be deleted together with the external %s in it; "+
				"make it an external, or move %s elsewhere", stray, n.Name, n.Name)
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
	changed := 0
	for _, e := range st.Entries {
		switch {
		case e.Untracked():
		case e.Sub != "" && e.XY[0] == ' ': // changed inside only, or another commit checked out: git reset doesn't touch it
			pl.actions = append(pl.actions, "leaves the submodule "+e.Path+" as it is")
		default:
			changed++
		}
	}
	if changed > 0 {
		pl.losses = append(pl.losses, "discards the changes to "+ui.Plural(changed, "tracked file"))
	}
	paths, repos, err := cleanPreview(w, r)
	if err != nil {
		pl.problem = "can't tell what would be deleted: " + err.Error()
		return pl
	}
	repos = append(repos, droppedSubmodules(w, r, remote)...)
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

// takenPlaces tells what the commit, called name in the messages, has in the places of the externals inside r: files where one is, or a file
// where a directory on the way to one is. To git, their ignored clones are expendable: checking such a commit out overwrites files in them,
// or deletes them altogether, with commits that were never pushed.
func takenPlaces(r *workspace.Repo, inside []*workspace.Repo, commit, name string) []string {
	type entry struct{ name, kind, object string }
	lists := map[string][]entry{} // the directories read already, by their tree, as externals often share one
	list := func(tree string) ([]entry, error) {
		if l, ok := lists[tree]; ok {
			return l, nil
		}
		out, err := git.Output(r.Dir, "ls-tree", "-z", tree)
		if err != nil {
			return nil, err
		}
		for _, l := range strings.Split(out, "\x00") { // <mode> <kind> <object>\t<name>
			info, name, _ := strings.Cut(l, "\t")
			if f := strings.Fields(info); len(f) == 3 {
				lists[tree] = append(lists[tree], entry{name, f[1], f[2]})
			}
		}
		return lists[tree], nil
	}
	taken := func(n *workspace.Repo) string {
		path := n.PathIn(r)
		names := strings.Split(path, "/")
		trees := []string{commit} // the directories on the way to n; several only if they differ in case
		for i, dir := range names {
			at := strings.Join(names[:i+1], "/")
			var next []string
			for _, tree := range trees {
				entries, err := list(tree)
				if err != nil {
					return err.Error()
				}
				for _, e := range entries {
					switch {
					case e.name != dir && !(foldCase && strings.EqualFold(e.name, dir)):
					case e.kind == "commit": // a submodule, or a clone added by accident: git leaves its directory alone
					case at == path:
						return fmt.Sprintf("%s has files in %s, where the external %s is", name, path, n.Name)
					case e.kind != "tree":
						return fmt.Sprintf("%s has a file %s, where the external %s has its directory %s", name, at, n.Name, path)
					default:
						next = append(next, e.object)
					}
				}
			}
			trees = next
		}
		return ""
	}
	var problems []string
	for _, n := range inside {
		if t := taken(n); t != "" {
			problems = append(problems, t)
		}
	}
	return problems
}

// strayAround returns the directory of a git repo between r and the external n inside it that is no external, "" if there is none. git
// clean deletes such a repo as a whole, unless it is a submodule in the commit.
func strayAround(r, n *workspace.Repo, commit string) string {
	path := n.PathIn(r)
	for i, c := range path {
		if c != '/' {
			continue
		}
		if _, err := os.Lstat(filepath.Join(r.Dir, filepath.FromSlash(path[:i]), ".git")); err != nil {
			continue
		}
		if entry, _ := git.Output(r.Dir, "ls-tree", commit, "--", path[:i]); !strings.HasPrefix(entry, submodule+" ") {
			return path[:i]
		}
	}
	return ""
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

// cleanPreview tells what git clean would delete in r: how many paths, and the git repos among and inside them, which aren't externals.
func cleanPreview(w *workspace.Workspace, r *workspace.Repo) (paths int, repos []string, err error) {
	out, err := git.English(r.Dir, append([]string{"clean", "-ffdx", "-n"}, cleanExcludes(w, r)...)...)
	if err != nil || out == "" {
		return 0, nil, err
	}
	for _, l := range strings.Split(out, "\n") {
		p, ok := strings.CutPrefix(l, "Would remove ")
		if ok && strings.HasPrefix(p, `"`) { // a name with special characters, which git escapes as in C, and so does Go
			p, err = strconv.Unquote(p)
			ok = err == nil
		}
		if !ok {
			return 0, nil, fmt.Errorf("git clean -n says %q", l)
		}
		if !strings.HasSuffix(p, "/") {
			paths++
			continue
		}
		dir := filepath.Join(r.Dir, filepath.FromSlash(p))
		found, err := reposIn(dir)
		if err != nil {
			return 0, nil, err
		}
		if len(found) == 0 || found[0] != dir {
			paths++
		}
		for _, f := range found {
			rel, _ := filepath.Rel(r.Dir, f)
			repos = append(repos, filepath.ToSlash(rel))
		}
	}
	return paths, repos, nil
}

// reposIn returns the top directories of the git repos at or below dir, clones and linked worktrees, but not of those inside of these.
func reposIn(dir string) (repos []string, err error) {
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		switch {
		case errors.Is(err, fs.ErrNotExist): // gone since it was listed
			return nil
		case err != nil:
			return err
		case d.Name() == ".git":
			repos = append(repos, filepath.Dir(path))
		case !d.IsDir() || len(repos) == 0 || !strings.HasPrefix(path, repos[len(repos)-1]+string(filepath.Separator)):
			return nil
		}
		if d.IsDir() {
			return fs.SkipDir
		}
		return nil
	})
	return repos, err
}

// submodule is the mode git gives a submodule in its trees and its index.
const submodule = "160000"

// droppedSubmodules returns the submodules checked out in r that the remote branch doesn't have. Checking the branch out leaves their
// directories behind as untracked git repos, which git clean then deletes, unless they are externals that r once added by accident.
func droppedSubmodules(w *workspace.Workspace, r *workspace.Repo, remote string) []string {
	out, _ := git.Output(r.Dir, "diff-index", "--cached", "--raw", "-z", "refs/remotes/"+remote)
	var dropped []string
	recs := strings.Split(out, "\x00") // :<mode there> <mode here> <object there> <object here> <letter>, path, ...
	for i := 0; i+1 < len(recs); i += 2 {
		f, path := strings.Fields(recs[i]), recs[i+1]
		if len(f) != 5 || f[0] == ":"+submodule || f[1] != submodule ||
			slices.ContainsFunc(w.Inside(r), func(n *workspace.Repo) bool { return n.PathIn(r) == path }) {
			continue
		}
		if _, err := os.Lstat(filepath.Join(r.Dir, filepath.FromSlash(path), ".git")); err == nil {
			dropped = append(dropped, path)
		}
	}
	return dropped
}

// otherWorktree returns the other worktree of r's repository that has branch checked out, if one does, as git would refuse to check it out.
func otherWorktree(r *workspace.Repo, branch string) string {
	out, err := git.Output(r.Dir, "worktree", "list", "--porcelain")
	if err != nil {
		return ""
	}
	here, _ := os.Stat(r.Dir)
	var path string
	var own, notFirst bool
	for _, l := range strings.Split(out, "\n") {
		if p, ok := strings.CutPrefix(l, "worktree "); ok {
			// git lists the main worktree first, and by where its git directory is, which is somewhere else after git clone --separate-git-dir
			fi, err := os.Stat(p)
			path, own = p, err == nil && os.SameFile(fi, here) || !notFirst && r.GitDir() == r.CommonDir()
			notFirst = true
		} else if l == "branch refs/heads/"+branch && !own {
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
	if !git.OK(r.Dir, "rev-parse", "-q", "--verify", "@{upstream}") {
		// a single-branch clone of another branch, which doesn't fetch this one
		return gitDo(r.Dir, "remote", "set-branches", "--add", "origin", ref)
	}
	return nil
}
