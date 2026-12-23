// Package workspace is the pit root and its repos: the directory holding pit-externals.json, the externals cloned below it and, if the
// root is a git repo itself, the root repo.
package workspace

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/patrickbergner/pit/internal/config"
)

// RootName is how the root repo is named on the command line (-r .) and in pit's state.
const RootName = "."

// RootLabel is how output names the root repo.
const RootLabel = "(pit root)"

// Label returns how output names the repo called name: by its name, the root repo as RootLabel.
func Label(name string) string {
	if name == RootName {
		return RootLabel
	}
	return name
}

// Repo is one repository of the workspace.
type Repo struct {
	Name string           // external name, or RootName
	Path string           // relative to the root with forward slashes; "" for the root repo
	Dir  string           // absolute directory
	Ext  *config.External // nil for the root repo
	// Parent is the external whose directory holds this external's, the innermost one if several do; nil if no other external does.
	Parent *Repo
}

func (r *Repo) IsRoot() bool { return r.Ext == nil }

// Label is how output names the repo (see Label).
func (r *Repo) Label() string { return Label(r.Name) }

// Cloned reports whether the repo's directory is a git repository.
func (r *Repo) Cloned() bool { return isRepo(r.Dir) }

// GitDir returns the repo's git directory, following a .git file ("gitdir: ...") as worktrees use it.
func (r *Repo) GitDir() string {
	dotgit := filepath.Join(r.Dir, ".git")
	fi, err := os.Stat(dotgit)
	if err != nil || fi.IsDir() {
		return dotgit
	}
	data, err := os.ReadFile(dotgit)
	if err != nil {
		return dotgit
	}
	dir, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
	if !ok {
		return dotgit
	}
	dir = filepath.FromSlash(strings.TrimSpace(dir))
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(r.Dir, dir)
	}
	return dir
}

// CommonDir returns the repo's common git directory: GitDir, or for a linked worktree, the git directory of the main one. That's where the
// files are that all worktrees share, such as info/exclude.
func (r *Repo) CommonDir() string {
	gitDir := r.GitDir()
	data, err := os.ReadFile(filepath.Join(gitDir, "commondir"))
	if err != nil {
		return gitDir
	}
	dir := filepath.FromSlash(strings.TrimSpace(string(data)))
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(gitDir, dir)
	}
	return filepath.Clean(dir)
}

func isRepo(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil
}

// Workspace is an opened pit root.
type Workspace struct {
	Root      string // absolute
	Cwd       string // absolute; where pit was started
	Config    *config.Config
	Externals []*Repo           // in config order
	RootRepo  *Repo             // nil if the root isn't a git repo
	worktrees map[*Repo][]*Repo // see Worktrees; nil if no repo is a linked worktree
}

// ErrNoRoot is returned when no pit-externals.json is found.
var ErrNoRoot = errors.New("no " + config.FileName + " found here or in any parent directory")

// Open finds the nearest pit-externals.json at or above cwd and loads the workspace.
func Open(cwd string) (*Workspace, error) {
	cwd, err := filepath.Abs(cwd)
	if err != nil {
		return nil, err
	}
	root := cwd
	for {
		if _, err := os.Stat(filepath.Join(root, config.FileName)); err == nil {
			break
		}
		parent := filepath.Dir(root)
		if parent == root {
			return nil, ErrNoRoot
		}
		root = parent
	}
	cfg, err := config.Load(filepath.Join(root, config.FileName))
	if err != nil {
		return nil, err
	}
	w := &Workspace{Root: root, Cwd: cwd, Config: cfg}
	for i := range cfg.Externals {
		e := &cfg.Externals[i]
		w.Externals = append(w.Externals, &Repo{Name: e.Name, Path: e.Path, Dir: filepath.Join(root, filepath.FromSlash(e.Path)), Ext: e})
	}
	for _, r := range w.Externals {
		for _, o := range w.Externals {
			if hasPathPrefix(r.Path, o.Path) && (r.Parent == nil || len(o.Path) > len(r.Parent.Path)) {
				r.Parent = o
			}
		}
	}
	if isRepo(root) {
		w.RootRepo = &Repo{Name: RootName, Dir: root}
	}
	w.findWorktrees()
	return w, nil
}

// findWorktrees finds the repos of the workspace that are worktrees of one repository.
func (w *Workspace) findWorktrees() {
	linked := func(r *Repo) bool { // a linked worktree has a .git file
		fi, err := os.Stat(filepath.Join(r.Dir, ".git"))
		return err == nil && !fi.IsDir()
	}
	if !slices.ContainsFunc(w.All(), linked) {
		return
	}
	byDir := map[string][]*Repo{}
	for _, r := range w.Cloned() {
		dir := r.CommonDir()
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			dir = real
		}
		if foldCase {
			dir = strings.ToLower(dir)
		}
		byDir[dir] = append(byDir[dir], r)
	}
	w.worktrees = map[*Repo][]*Repo{}
	for _, repos := range byDir {
		for _, r := range repos {
			w.worktrees[r] = repos
		}
	}
}

// Worktrees returns the repos that are worktrees of the same repository as r, r included, in workspace order. They share its refs, its
// configuration and its info/exclude.
func (w *Workspace) Worktrees(r *Repo) []*Repo {
	if repos, ok := w.worktrees[r]; ok {
		return repos
	}
	return []*Repo{r}
}

// EnclosingRepo returns the directory of the git repo that the root lies inside without being one itself; "" if there is none. pit doesn't
// work with that repo, so nothing keeps the externals' clones out of it.
func (w *Workspace) EnclosingRepo() string {
	if w.RootRepo != nil {
		return ""
	}
	for dir := filepath.Dir(w.Root); ; dir = filepath.Dir(dir) {
		if isRepo(dir) {
			return dir
		}
		if dir == filepath.Dir(dir) {
			return ""
		}
	}
}

// Container returns the repo whose work tree holds the external r's directory: its parent external, otherwise the root repo (nil if the
// root isn't a git repo).
func (w *Workspace) Container(r *Repo) *Repo {
	if r.Parent != nil {
		return r.Parent
	}
	return w.RootRepo
}

// Inside returns the externals whose directories lie directly in the work tree of repo c, the root repo or an external, in config order.
// Externals inside those are not included.
func (w *Workspace) Inside(c *Repo) []*Repo {
	var repos []*Repo
	for _, r := range w.Externals {
		if r.Parent == c || c.IsRoot() && r.Parent == nil {
			repos = append(repos, r)
		}
	}
	return repos
}

// PathIn returns the external r's path relative to the repo c holding it (see Container).
func (r *Repo) PathIn(c *Repo) string {
	if c.IsRoot() {
		return r.Path
	}
	return r.Path[len(c.Path)+1:]
}

// All returns every repo: the externals in config order, then the root repo.
func (w *Workspace) All() []*Repo {
	all := append([]*Repo(nil), w.Externals...)
	if w.RootRepo != nil {
		all = append(all, w.RootRepo)
	}
	return all
}

// Cloned returns All without the externals that aren't cloned yet.
func (w *Workspace) Cloned() []*Repo {
	var repos []*Repo
	for _, r := range w.All() {
		if r.Cloned() {
			repos = append(repos, r)
		}
	}
	return repos
}

// Uncloned returns the externals that aren't cloned yet.
func (w *Workspace) Uncloned() []*Repo {
	var repos []*Repo
	for _, r := range w.Externals {
		if !r.Cloned() {
			repos = append(repos, r)
		}
	}
	return repos
}

// Named resolves repo names from the command line ("." is the root repo). Each must be cloned.
func (w *Workspace) Named(names []string) ([]*Repo, error) {
	want := map[*Repo]bool{}
	for _, n := range names {
		r, err := w.named(n)
		if err != nil {
			return nil, err
		}
		if !r.Cloned() {
			return nil, fmt.Errorf("%s is not cloned yet; run pit sync", n)
		}
		want[r] = true
	}
	return w.ordered(want), nil
}

// Match returns the repos given by name or matched by one of the group expressions (see [Workspace.parseGroups]), in workspace order,
// whether cloned or not. Group expressions only match externals: the root repo belongs to no group; name it as "." to include it.
func (w *Workspace) Match(names, groups []string) ([]*Repo, error) {
	set := map[*Repo]bool{}
	for _, n := range names {
		r, err := w.named(n)
		if err != nil {
			return nil, err
		}
		set[r] = true
	}
	for _, expr := range groups {
		in, out, err := w.parseGroups(expr)
		if err != nil {
			return nil, err
		}
		for _, r := range w.Externals {
			if !set[r] && containsAll(r.Ext.Groups, in) && !containsAny(r.Ext.Groups, out) {
				set[r] = true
			}
		}
	}
	return w.ordered(set), nil
}

// parseGroups parses a group expression, the value of one -g: groups separated by commas, all of which an external must be in, each
// prefixed with "!" for a group it must not be in. It returns the groups to be in and those not to be in.
func (w *Workspace) parseGroups(expr string) (in, out []string, err error) {
	known := w.Config.Groups()
	for _, term := range strings.Split(expr, ",") {
		g, not := strings.CutPrefix(strings.TrimSpace(term), "!")
		g = strings.TrimSpace(g)
		switch {
		case g == "":
			return nil, nil, fmt.Errorf("invalid group expression %q: a group name is missing", expr)
		case !slices.Contains(known, g) && len(known) == 0:
			return nil, nil, fmt.Errorf("unknown group %q: no external in %s has groups", g, config.FileName)
		case !slices.Contains(known, g):
			return nil, nil, fmt.Errorf("unknown group %q (groups: %s)", g, strings.Join(known, ", "))
		case not:
			out = append(out, g)
		default:
			in = append(in, g)
		}
	}
	return in, out, nil
}

// containsAll reports whether s contains every element of sub.
func containsAll(s, sub []string) bool {
	for _, v := range sub {
		if !slices.Contains(s, v) {
			return false
		}
	}
	return true
}

// containsAny reports whether s contains some element of sub.
func containsAny(s, sub []string) bool {
	return slices.ContainsFunc(sub, func(v string) bool { return slices.Contains(s, v) })
}

func (w *Workspace) named(n string) (*Repo, error) {
	if n == RootName {
		if w.RootRepo == nil {
			return nil, fmt.Errorf("%s is not a git repo, so there is no repo %q", w.Root, RootName)
		}
		return w.RootRepo, nil
	}
	for _, r := range w.Externals {
		if r.Name == n {
			return r, nil
		}
	}
	return nil, fmt.Errorf("unknown repo %q (see pit list)", n)
}

// ordered returns the repos in set, in workspace order.
func (w *Workspace) ordered(set map[*Repo]bool) []*Repo {
	var repos []*Repo
	for _, r := range w.All() {
		if set[r] {
			repos = append(repos, r)
		}
	}
	return repos
}

// Target is a repo with the pathspecs that apply to it. No pathspecs means the whole repo.
type Target struct {
	Repo      *Repo
	Pathspecs []string
	// Shared are the pathspecs of paths that reach into several repos: a directory with externals below, or a pattern. The repo needn't
	// have anything of its own in them, and git commands that insist on a pathspec matching something fail for them then.
	Shared []string
	// Except are pathspecs that take files out of Pathspecs again, as ":(exclude)*.md" does.
	Except []string
}

// Args returns the pathspecs as git takes them after a "--"; none for the whole repo.
func (t Target) Args() []string { return slices.Concat(t.Pathspecs, t.Except) }

// Route maps paths given on the command line (relative to the current directory) to the repos owning them. A path belongs to the external
// whose path is its longest prefix, the innermost one if externals are nested, otherwise to the root repo. A directory also covers every
// external below it, so "pit add ." at the root stages in all repos. Patterns work as if all repos were one: "*.go" at the root covers the
// files with that ending in all repos. ":!<path>", also with a pattern, leaves files out: of the other paths or, without any, of everything.
func (w *Workspace) Route(paths []string) ([]Target, error) {
	specs, shared, except := map[*Repo][]string{}, map[*Repo][]string{}, map[*Repo][]string{}
	out := map[*Repo]bool{} // left out altogether
	everything := true
	for _, p := range paths {
		path, excludes, err := Exclusion(p)
		if err != nil {
			return nil, err
		}
		pattern := w.IsPattern(path)
		owner, reached, err := w.reach(path, pattern)
		if err != nil {
			return nil, err
		}
		if excludes {
			for _, t := range reached {
				for _, spec := range t.Pathspecs {
					out[t.Repo] = out[t.Repo] || Whole(spec)
					except[t.Repo] = append(except[t.Repo], ":(exclude)"+spec)
				}
			}
			continue
		}
		everything = false
		if owner != nil && !owner.Cloned() {
			return nil, fmt.Errorf("%s: %s is not cloned yet; run pit sync", p, owner.Name)
		}
		reached = slices.DeleteFunc(reached, func(t Target) bool { return !t.Repo.Cloned() })
		if len(reached) == 0 {
			return nil, fmt.Errorf("%s: not inside any repo of %s", p, w.Root)
		}
		for _, t := range reached {
			specs[t.Repo] = append(specs[t.Repo], t.Pathspecs...)
			if pattern || t.Repo == owner && len(reached) > 1 {
				shared[t.Repo] = append(shared[t.Repo], t.Pathspecs...)
			}
		}
	}
	var targets []Target
	for _, r := range w.Cloned() {
		s := specs[r]
		if everything {
			s = []string{"."}
		}
		if len(s) > 0 && !out[r] {
			targets = append(targets, Target{r, s, shared[r], except[r]})
		}
	}
	if len(targets) == 0 {
		return nil, errors.New("the paths leave out everything they cover")
	}
	return targets, nil
}

// reach returns the repos that a path given on the command line reaches into, or the matches of a pattern may lie in, each with the
// pathspecs for it there: the repo owning it and the externals below. Those needn't be cloned.
func (w *Workspace) reach(p string, pattern bool) (owner *Repo, reached []Target, err error) {
	l, err := w.Locate(p)
	if err != nil {
		return nil, nil, err
	}
	if l.Owner != nil {
		reached = append(reached, Target{Repo: l.Owner, Pathspecs: []string{l.Spec}})
	}
	if !pattern {
		for _, r := range l.Below {
			reached = append(reached, Target{Repo: r, Pathspecs: []string{"."}})
		}
		return l.Owner, reached, nil
	}
	rel, err := w.rootRel(p)
	if err != nil {
		return nil, nil, err
	}
	for _, r := range w.Externals {
		if l.Owner != nil && (r == l.Owner || hasPathPrefix(l.Owner.Path, r.Path)) {
			continue // the pattern starts inside r already
		}
		if rest := within(rel, r.Path); len(rest) > 0 {
			reached = append(reached, Target{Repo: r, Pathspecs: rest})
		}
	}
	return l.Owner, reached, nil
}

// Whole reports whether a pathspec covers all of a repo.
func Whole(spec string) bool { return spec == "." || strings.Trim(spec, "*") == "" }

// Location is where a path lies in the tree.
type Location struct {
	Owner *Repo   // the repo owning it, the innermost external containing it or else the root repo; nil if there is none
	Spec  string  // the path inside Owner, "." for its top directory
	Below []*Repo // the externals strictly below it, cloned or not; all of them for the root
}

// Locate tells where a path given on the command line (relative to the current directory) lies, for one path at a time where Route merges
// them per repo.
func (w *Workspace) Locate(p string) (Location, error) {
	rel, err := w.rootRel(p)
	if err != nil {
		return Location{}, err
	}
	var l Location
	l.Owner, l.Spec = w.owner(rel)
	for _, r := range w.Externals {
		if rel == "." || hasPathPrefix(r.Path, rel) {
			l.Below = append(l.Below, r)
		}
	}
	return l, nil
}

// Abs returns the absolute form of a path given on the command line, relative to the current directory.
func (w *Workspace) Abs(p string) string {
	switch {
	case filepath.IsAbs(p):
		return p
	case p != "" && os.IsPathSeparator(p[0]): // on Windows: from the top of the current drive
		return filepath.VolumeName(w.Cwd) + p
	}
	return filepath.Join(w.Cwd, p)
}

// rootRel turns a command-line path into a slash path relative to the root ("." for the root itself). An empty path is an error, as it is
// for git: it comes from a variable that isn't set, and taking it for the current directory would cover everything.
func (w *Workspace) rootRel(p string) (string, error) {
	if p == "" {
		return "", errors.New(`an empty path is no path; the current directory is "."`)
	}
	rel, err := filepath.Rel(w.Root, w.Abs(p))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%s: outside %s", p, w.Root)
	}
	return filepath.ToSlash(rel), nil
}

// owner returns the repo owning the root-relative path rel and the pathspec for it inside that repo.
func (w *Workspace) owner(rel string) (*Repo, string) {
	var best *Repo
	for _, r := range w.Externals {
		if (pathEqual(rel, r.Path) || hasPathPrefix(rel, r.Path)) && (best == nil || len(r.Path) > len(best.Path)) {
			best = r
		}
	}
	spec := rel
	switch {
	case best != nil:
		if spec = strings.TrimPrefix(rel[len(best.Path):], "/"); spec == "" {
			spec = "."
		}
	case w.RootRepo != nil:
		best = w.RootRepo
	default:
		return nil, ""
	}
	if strings.HasPrefix(spec, ":") {
		spec = "./" + spec // a file name, not pathspec magic
	}
	return best, spec
}

// Display turns a path relative to repo r into one relative to the current directory, as git prints paths.
func (w *Workspace) Display(r *Repo, file string) string {
	abs := filepath.Join(r.Dir, filepath.FromSlash(file))
	rel, err := filepath.Rel(w.Cwd, abs)
	if err != nil {
		return filepath.ToSlash(abs)
	}
	rel = filepath.ToSlash(rel)
	if strings.HasSuffix(file, "/") && !strings.HasSuffix(rel, "/") {
		rel += "/"
	}
	return rel
}

// RootRelative returns the repo's directory relative to the root for use as a path prefix: "" for the root repo, else "<path>/".
func (r *Repo) RootRelative() string {
	if r.IsRoot() {
		return ""
	}
	return r.Path + "/"
}

var foldCase = runtime.GOOS == "windows" || runtime.GOOS == "darwin"

func pathEqual(a, b string) bool {
	if foldCase {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// hasPathPrefix reports whether p lies strictly below dir.
func hasPathPrefix(p, dir string) bool {
	return len(p) > len(dir)+1 && p[len(dir)] == '/' && pathEqual(p[:len(dir)], dir)
}

// Parallel runs f for each repo, a few at a time, and returns the results in the repos' order.
func Parallel[T any](repos []*Repo, f func(*Repo) T) []T {
	results := make([]T, len(repos))
	sem := make(chan struct{}, min(8, max(2, runtime.NumCPU())))
	var wg sync.WaitGroup
	for i, r := range repos {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			results[i] = f(r)
		}()
	}
	wg.Wait()
	return results
}
