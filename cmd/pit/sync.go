package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/patrickbergner/pit/internal/git"
	"github.com/patrickbergner/pit/internal/ui"
	"github.com/patrickbergner/pit/internal/workspace"
)

// cmdSync clones missing externals, checks the cloned ones and updates the ignore blocks that keep the externals out of the repos holding
// them. It never changes or deletes an existing directory. Each repo with something to report gets a block; the externals cloned before,
// as configured, are summed up.
func cmdSync(w *workspace.Workspace, args []string) error {
	p, err := parseArgs("sync", args, spec{noPaths: true})
	if err != nil {
		return err
	}
	exts := w.Externals
	if p.narrowed() {
		matched, err := w.Match(p.repos, p.groups)
		if err != nil {
			return err
		}
		exts = nil
		for _, r := range matched {
			if !r.IsRoot() {
				exts = append(exts, r)
			}
		}
	}
	exts = parentsFirst(exts)

	if dir := w.EnclosingRepo(); dir != "" {
		ui.Warn("%s lies inside the git repo %s without being a repo itself; nothing keeps the externals' clones out of that repo", w.Root, dir)
	}
	var failed []string
	shown, quiet := 0, 0
	// The ignore blocks of the externals not selected come first, as the selected ones may lie inside them.
	for _, b := range w.IgnoreBlocks() {
		if !b.Repo.IsRoot() && !slices.Contains(exts, b.Repo) && syncBlock(w, b, false, &failed) {
			ui.End()
			shown++
		}
	}
	for _, r := range exts {
		if err := stopped(); err != nil {
			return err
		}
		open := false
		if !r.Cloned() {
			header(r)
			open = true
			if err := clone(w, r); err != nil {
				ui.Error("%s", err)
				failed = append(failed, r.Label())
			}
		} else if problem := originProblem(w, r); problem != "" {
			header(r)
			open = true
			ui.Warn("%s", problem)
		}
		// right away, before the externals inside it are cloned
		if r.Cloned() {
			open = syncBlock(w, w.IgnoreBlock(r), open, &failed)
		}
		if open {
			ui.End()
			shown++
		} else {
			quiet++
		}
	}
	if w.RootRepo != nil && syncBlock(w, w.IgnoreBlock(w.RootRepo), false, &failed) {
		ui.End()
		shown++
	}
	switch {
	case quiet > 0 && shown == 0:
		fmt.Printf("%s already cloned\n", all(quiet, "external"))
	case quiet > 0:
		fmt.Printf("%s already cloned\n", ui.Plural(quiet, "more external"))
	}
	if len(failed) > 0 {
		return fmt.Errorf("sync failed in %s", strings.Join(failed, ", "))
	}
	return nil
}

// parentsFirst orders the externals for sync: in config order, except that an external listed before an external it lies inside waits
// until right after that one, as it is cloned into that one's work tree.
func parentsFirst(exts []*workspace.Repo) []*workspace.Repo {
	done := map[*workspace.Repo]bool{}
	ready := func(r *workspace.Repo) bool {
		for p := r.Parent; p != nil; p = p.Parent {
			if !done[p] && slices.Contains(exts, p) {
				return false
			}
		}
		return true
	}
	var order, waiting []*workspace.Repo
	for _, r := range exts {
		if !ready(r) {
			waiting = append(waiting, r)
			continue
		}
		order = append(order, r)
		done[r] = true
		// the waiting externals r has made ready, in config order, and in turn those they make ready
		for i := 0; i < len(waiting); {
			if w := waiting[i]; ready(w) {
				order = append(order, w)
				done[w] = true
				waiting = slices.Delete(waiting, i, i+1)
				i = 0
			} else {
				i++
			}
		}
	}
	return order
}

// originProblem tells what is wrong with the origin of a cloned external, if anything.
func originProblem(w *workspace.Workspace, r *workspace.Repo) string {
	url, configured, err := originOf(w, r)
	switch {
	case err != nil:
		return "no remote 'origin'; expected " + r.Ext.URL
	case !configured:
		return fmt.Sprintf("origin is %s, but %s is configured; pit leaves it as it is", url, r.Ext.URL)
	}
	return ""
}

// originOf returns the URL of the external's origin, and whether that is the configured repo.
func originOf(w *workspace.Workspace, r *workspace.Repo) (url string, configured bool, err error) {
	if url, err = git.Output(r.Dir, "remote", "get-url", "origin"); err != nil {
		return "", false, err
	}
	if sameURL(w.Root, url, r.Ext.URL) {
		return url, true, nil
	}
	// git shows the URL that its url.<base>.insteadOf settings make of origin's; the configured one may be the short form.
	full, err := git.Output(r.Dir, "ls-remote", "--get-url", "--", r.Ext.URL)
	return url, err == nil && sameURL(w.Root, url, full), nil
}

// clone clones an external that isn't cloned yet, unless something else is in its way: the external it lies inside isn't cloned, the repo
// holding its directory tracks files in it, or the directory has other content.
func clone(w *workspace.Workspace, r *workspace.Repo) error {
	if r.Parent != nil && !r.Parent.Cloned() {
		return fmt.Errorf("%s lies inside %s, which isn't cloned yet", r.Path, r.Parent.Name)
	}
	if c := w.Container(r); c != nil {
		rel := r.PathIn(c)
		tracked, err := git.Output(c.Dir, "ls-files", "--", rel)
		if err != nil {
			return err
		}
		switch {
		case tracked != "" && c.IsRoot():
			return fmt.Errorf("the root repo tracks files in %s; untrack them first (git rm -r --cached %s, then commit)", rel, rel)
		case tracked != "":
			return fmt.Errorf("%s tracks files in %s; an external can only go where the repo holding it has no files", c.Name, rel)
		}
	}
	entries, err := os.ReadDir(r.Dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if len(entries) > 0 {
		return fmt.Errorf("%s exists and is not empty, but is not a git repo; pit doesn't touch it", r.Path)
	}

	// In the root, as the clone: a relative URL means the same for both. With the terminal, like the clone, so that git can ask for
	// credentials where they can be entered.
	refs, err := git.Prompting(w.Root, "ls-remote", "--heads", "--", r.Ext.URL)
	if err != nil {
		return fmt.Errorf("git ls-remote %s failed", r.Ext.URL)
	}
	if refs == "" { // empty repo: clone it and start the configured branch
		if err := git.Pass(w.Root, "clone", "--origin", "origin", "--", r.Ext.URL, r.Path); err != nil {
			return err
		}
		return gitDo(r.Dir, "symbolic-ref", "HEAD", "refs/heads/"+r.Ext.Branch)
	}
	if !slices.ContainsFunc(strings.Split(refs, "\n"), func(l string) bool { return strings.HasSuffix(l, "\trefs/heads/"+r.Ext.Branch) }) {
		return fmt.Errorf("%s has no branch %q", r.Ext.URL, r.Ext.Branch)
	}
	return git.Pass(w.Root, "clone", "--origin", "origin", "--branch", r.Ext.Branch, "--", r.Ext.URL, r.Path)
}

// gitDo runs a git command whose output doesn't matter.
func gitDo(dir string, args ...string) error {
	_, err := git.Output(dir, args...)
	return err
}

// syncBlock updates an ignore block and tells about it in its repo's output block, starting that unless it is open already. It returns
// whether the repo's block is open now. A failure is added to failed.
func syncBlock(w *workspace.Workspace, b workspace.IgnoreBlock, open bool, failed *[]string) bool {
	notes, err := syncIgnore(w, b)
	if len(notes) == 0 && err == nil {
		return open
	}
	if !open {
		header(b.Repo)
	}
	for _, n := range notes {
		ui.Note("%s", n)
	}
	if err != nil {
		ui.Error("%s: %s", b.Name(), err)
		*failed = append(*failed, b.Repo.Label())
	}
	return true
}

// syncIgnore writes an ignore block. The notes tell what changed, and which externals were dropped from the config.
func syncIgnore(w *workspace.Workspace, b workspace.IgnoreBlock) (notes []string, err error) {
	content, err := b.Read()
	if err != nil {
		return nil, err
	}
	old, _ := workspace.ParseIgnoreBlock(content)
	for _, e := range old {
		dir := b.Repo.RootRelative() + strings.Trim(e, "/")
		if !slices.Contains(b.Entries, e) && !slices.ContainsFunc(w.Externals, func(r *workspace.Repo) bool { return strings.EqualFold(r.Path, dir) }) {
			notes = append(notes, dir+" is no longer an external and no longer ignored; its directory was left as it is")
		}
	}
	updated := workspace.UpdateIgnoreBlock(content, b.Entries)
	if updated == content {
		return notes, nil
	}
	if err := os.MkdirAll(filepath.Dir(b.File), 0o755); err != nil {
		return notes, err
	}
	if err := os.WriteFile(b.File, []byte(updated), 0o644); err != nil {
		return notes, err
	}
	switch {
	case b.Repo.IsRoot():
		return append(notes, "updated .gitignore; commit it together with pit-externals.json"), nil
	case len(b.Entries) == 0:
		return append(notes, "removed pit's block from "+b.Name()), nil
	}
	return append(notes, fmt.Sprintf("updated %s, which keeps %s out of this repo", b.Name(), strings.Join(b.Paths, ", "))), nil
}

// sameURL reports whether two repo URLs lead to the same repo. A relative path starts at root, where pit clones.
func sameURL(root, a, b string) bool {
	absolute := func(u string) string {
		host, _, colon := strings.Cut(u, ":")
		local := !colon || strings.ContainsAny(host, `/\`) || len(host) == 1 // no scheme, no host as in git@host:path, but maybe a drive
		if !local || filepath.IsAbs(u) || strings.HasPrefix(u, "/") {
			return u
		}
		return filepath.Join(root, u)
	}
	return normalizeURL(absolute(a)) == normalizeURL(absolute(b))
}

// defaultPorts are the ports that a URL needn't give, by scheme.
var defaultPorts = map[string]string{"ssh": ":22", "http": ":80", "https": ":443", "git": ":9418"}

// normalizeURL makes the spellings of one repo URL comparable: scheme and its default port, user, scp-like syntax, a local path or a file
// URL, trailing slash and .git, case.
func normalizeURL(u string) string {
	u = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(u), `\`, "/"))
	scheme, rest, ok := strings.Cut(u, "://")
	if !ok {
		scheme, rest = "file", u
		if host, dir, ok := strings.Cut(u, ":"); ok && !strings.Contains(host, "/") && len(host) > 1 { // git@host:path
			scheme, rest = "ssh", host+"/"+dir
		}
	}
	if scheme == "file" {
		rest = path.Clean(rest) // git keeps the ".." of a relative path it was given
	} else {
		host, dir, _ := strings.Cut(rest, "/")
		host = strings.TrimSuffix(host[strings.LastIndex(host, "@")+1:], defaultPorts[scheme])
		rest = host + "/" + strings.TrimLeft(dir, "/")
	}
	return strings.TrimRight(strings.TrimSuffix(strings.Trim(rest, "/"), ".git"), "/")
}

// selection reads the arguments of list and tree, which take -r and -g but no paths, and returns the selected repos: all by default.
func selection(w *workspace.Workspace, cmd string, args []string) ([]*workspace.Repo, error) {
	p, err := parseArgs(cmd, args, spec{noPaths: true})
	if err != nil {
		return nil, err
	}
	if p.narrowed() {
		return w.Match(p.repos, p.groups)
	}
	return w.All(), nil
}

// cloneState shows whether an external is cloned.
func cloneState(r *workspace.Repo) string {
	if r.Cloned() {
		return ui.Green("cloned")
	}
	return ui.Yellow("not cloned")
}

// externalsSummary sums up the externals list and tree showed: how many, how many of them aren't cloned, and their groups.
func externalsSummary(exts []*workspace.Repo) string {
	uncloned := 0
	var groups []string
	for _, r := range exts {
		if !r.Cloned() {
			uncloned++
		}
		for _, g := range r.Ext.Groups {
			if !slices.Contains(groups, g) {
				groups = append(groups, g)
			}
		}
	}
	summary := ui.Plural(len(exts), "external")
	if uncloned > 0 {
		summary += fmt.Sprintf(", %d not cloned (pit sync)", uncloned)
	}
	if len(groups) > 0 {
		summary += "; groups: " + strings.Join(groups, ", ")
	}
	return summary
}

// cmdList shows the root directory, the selected externals in a table with path, reference branch, HEAD, groups, whether they are cloned
// and URL, and a summary.
func cmdList(w *workspace.Workspace, args []string) error {
	repos, err := selection(w, "list", args)
	if err != nil {
		return err
	}
	if len(w.Externals) == 0 {
		fmt.Println("no externals configured in", w.Root)
		return nil
	}
	// the path and groups columns only when there is something to show in them
	showPath, showGroups := false, false
	for _, r := range repos {
		if !r.IsRoot() {
			showPath = showPath || r.Path != r.Name
			showGroups = showGroups || len(r.Ext.Groups) > 0
		}
	}
	titles := []string{"Name"}
	if showPath {
		titles = append(titles, "Path")
	}
	titles = append(titles, "Reference", "HEAD")
	if showGroups {
		titles = append(titles, "Groups")
	}
	titles = append(titles, "State", "URL")

	heads := workspace.Parallel(repos, headLabel)
	var exts []*workspace.Repo
	var rows [][]string
	for i, r := range repos {
		if r.IsRoot() {
			fmt.Println(ui.BoldCyan(r.Label()) + " " + w.Root)
			continue
		}
		row := []string{ui.BoldCyan(r.Label())}
		if showPath {
			row = append(row, r.Path)
		}
		row = append(row, ui.Green(r.Ext.Branch), heads[i])
		if showGroups {
			row = append(row, ui.Cyan(strings.Join(r.Ext.Groups, ", ")))
		}
		rows = append(rows, append(row, cloneState(r), middleEllipsis(r.Ext.URL, maxURLWidth)))
		exts = append(exts, r)
	}
	if len(exts) == 0 {
		return nil
	}
	ui.Table(titles, rows)
	fmt.Println(externalsSummary(exts))
	return nil
}

// headLabel shows what an external's clone has checked out: its branch, green if it is the reference branch, else yellow; or, for a
// detached HEAD, the tag or else the commit there, in red. It is empty for an external that isn't cloned.
func headLabel(r *workspace.Repo) string {
	if r.IsRoot() || !r.Cloned() {
		return ""
	}
	if branch, err := git.Output(r.Dir, "symbolic-ref", "-q", "--short", "HEAD"); err == nil {
		if branch == r.Ext.Branch {
			return ui.Green(branch)
		}
		return ui.Yellow(branch)
	}
	at, err := git.Output(r.Dir, "describe", "--tags", "--exact-match", "HEAD")
	if err != nil {
		if at, err = git.Output(r.Dir, "rev-parse", "--short", "HEAD"); err != nil {
			return ui.Red("(unreadable)")
		}
	}
	return ui.Red(at + " (detached)")
}

// maxURLWidth is how many characters of a URL pit list shows.
const maxURLWidth = 60

// middleEllipsis shortens s to n characters by replacing its middle with "…", so that both the host and the repo name stay visible.
func middleEllipsis(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	head := n / 2
	return string(runes[:head]) + "…" + string(runes[len(runes)-(n-1-head):])
}
