package workspace

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// fixture creates a root with externals a (cloned), lib/b (cloned), lib/c (not cloned) and, if rootRepo, a root repo.
func fixture(t *testing.T, rootRepo bool) string {
	t.Helper()
	root := t.TempDir()
	cfg := `{"externals": {"a": {"url": "u", "path": "a"}, "b": {"url": "u", "path": "lib/b"}, "c": {"url": "u", "path": "lib/c"}}}`
	must(t, os.WriteFile(filepath.Join(root, "pit-externals.json"), []byte(cfg), 0o644))
	for _, d := range []string{"a/.git", "lib/b/.git", "lib/b/src", "docs"} {
		must(t, os.MkdirAll(filepath.Join(root, filepath.FromSlash(d)), 0o755))
	}
	if rootRepo {
		must(t, os.MkdirAll(filepath.Join(root, ".git"), 0o755))
	}
	return root
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func names(repos []*Repo) []string {
	var n []string
	for _, r := range repos {
		n = append(n, r.Name)
	}
	return n
}

func TestOpenFindsRootFromBelow(t *testing.T) {
	root := fixture(t, true)
	w, err := Open(filepath.Join(root, "lib", "b", "src"))
	must(t, err)
	if w.Root != root {
		t.Errorf("Root = %s, want %s", w.Root, root)
	}
	if got := names(w.All()); !slices.Equal(got, []string{"a", "b", "c", "."}) {
		t.Errorf("All = %v", got)
	}
	if got := names(w.Cloned()); !slices.Equal(got, []string{"a", "b", "."}) {
		t.Errorf("Cloned = %v", got)
	}
	if got := names(w.Uncloned()); !slices.Equal(got, []string{"c"}) {
		t.Errorf("Uncloned = %v", got)
	}

	if _, err := Open(t.TempDir()); err != ErrNoRoot {
		t.Errorf("Open without config = %v", err)
	}
}

func TestNamed(t *testing.T) {
	w, err := Open(fixture(t, false))
	must(t, err)
	got, err := w.Named([]string{"b", "a"})
	must(t, err)
	if !slices.Equal(names(got), []string{"a", "b"}) {
		t.Errorf("Named = %v", names(got))
	}
	for name, want := range map[string]string{".": "not a git repo", "c": "not cloned", "x": "unknown repo"} {
		if _, err := w.Named([]string{name}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Named(%s) = %v, want %q", name, err, want)
		}
	}
}

func TestMatch(t *testing.T) {
	root := t.TempDir()
	cfg := `{"externals": {"a": {"url": "u", "path": "a", "groups": ["x"]}, "b": {"url": "u", "path": "b", "groups": ["x", "y"]},
		"c": {"url": "u", "path": "c"}}}`
	must(t, os.WriteFile(filepath.Join(root, "pit-externals.json"), []byte(cfg), 0o644))
	must(t, os.MkdirAll(filepath.Join(root, ".git"), 0o755))
	w, err := Open(root)
	must(t, err)
	for _, tc := range []struct {
		names, groups []string
		want          string
	}{
		{nil, []string{"x"}, "a b"},
		{nil, []string{"y"}, "b"},
		{nil, []string{"y", "x"}, "a b"},
		{[]string{"."}, []string{"y"}, "b ."},
		{[]string{"c"}, []string{"y"}, "b c"},
		// a comma means and, "!" not, several -g or
		{nil, []string{"x,y"}, "b"},
		{nil, []string{"y,x"}, "b"},
		{nil, []string{"x,!y"}, "a"},
		{nil, []string{"!y"}, "a c"},
		{nil, []string{"!x,!y"}, "c"},
		{nil, []string{"x,!x"}, ""},
		{nil, []string{"x,!y", "y"}, "a b"},
		{nil, []string{" x , ! y "}, "a"},
		{[]string{"."}, []string{"!x"}, "c ."},
	} {
		got, err := w.Match(tc.names, tc.groups)
		must(t, err)
		if strings.Join(names(got), " ") != tc.want {
			t.Errorf("Match(%v, %v) = %v, want %s", tc.names, tc.groups, names(got), tc.want)
		}
	}
	for expr, want := range map[string]string{
		"nope":    `unknown group "nope" (groups: x, y)`,
		"x,!nope": `unknown group "nope" (groups: x, y)`,
		"!!x":     `unknown group "!x" (groups: x, y)`,
		"x,,y":    `invalid group expression "x,,y": a group name is missing`,
		"x,!":     `invalid group expression "x,!": a group name is missing`,
		"":        `invalid group expression "": a group name is missing`,
	} {
		if _, err := w.Match(nil, []string{expr}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Match(%q) = %v, want %q", expr, err, want)
		}
	}
}

func TestRoute(t *testing.T) {
	root := fixture(t, true)
	route := func(cwd string, paths ...string) string {
		t.Helper()
		w, err := Open(filepath.Join(root, filepath.FromSlash(cwd)))
		must(t, err)
		targets, err := w.Route(paths)
		if err != nil {
			return "error: " + err.Error()
		}
		var parts []string
		for _, tg := range targets {
			parts = append(parts, tg.Repo.Name+"="+strings.Join(tg.Args(), ","))
		}
		return strings.Join(parts, " ")
	}
	for _, tc := range []struct{ cwd, paths, want string }{
		{"", "a/x.go", "a=x.go"},
		{"", "a", "a=."},
		{"", "docs/readme.md", ".=docs/readme.md"},
		{"", ".", "a=. b=. .=."},
		{"", "lib", "b=. .=lib"},
		{"lib/b/src", "main.go ../../../a", "a=. b=src/main.go"},
		{"lib/b/src", "../..", "b=. .=lib"},
		{"", "lib/c/x", "error: lib/c/x: c is not cloned yet; run pit sync"},
		{"", "../outside", "error: ../outside: outside"},
	} {
		got := route(tc.cwd, strings.Fields(tc.paths)...)
		if !strings.HasPrefix(got, tc.want) {
			t.Errorf("cwd %q: Route(%s) = %q, want %q", tc.cwd, tc.paths, got, tc.want)
		}
	}

	for _, tc := range []struct{ cwd, path, want string }{
		// an empty path, as from a variable that isn't set, is no path, not the current directory
		{"", "", "error: an empty path is no path"},
		// patterns reach into the externals below, as if all repos were one
		{"", "*.go", "a=*.go b=*.go .=*.go"},
		{"", "l*", "b=* .=l*"},
		{"", "a/*.go", "a=*.go"},
		{"", "docs/*", ".=docs/*"},
		{"lib", "b/*.go", "b=*.go"},
		{"lib/b/src", "../*.go", "b=*.go"},
		{"", "lib/c/*", "error: lib/c/*: c is not cloned yet"},
		// exclusions leave files out of everything, or of the other paths, in the repos that have them
		{"", ":!*.md", "a=.,:(exclude)*.md b=.,:(exclude)*.md .=.,:(exclude)*.md"},
		{"a", ":^x.txt", "a=.,:(exclude)x.txt b=. .=."},
		{"", ":(exclude)lib", "a=. .=.,:(exclude)lib"},
		{"", ":!a/x.txt", "a=.,:(exclude)x.txt b=. .=."},
		{"", ":!:a", "b=. .=.,"},
		// git's other pathspec magic
		{"", ":/", "error: :/: of git's pathspec magic, pit knows only \":!<path>\""},
		{"", ":!/x", "error: :!/x: of git's pathspec magic"},
		{"", ":(icase)readme.md", "error: :(icase)readme.md: of git's pathspec magic"},
		{"", "./:x", ".=./:x"},
	} {
		if got := route(tc.cwd, tc.path); !strings.HasPrefix(got+",", tc.want) {
			t.Errorf("cwd %q: Route(%q) = %q, want %q", tc.cwd, tc.path, got, tc.want)
		}
	}
	if got := route("", "a", "lib/b/x", ":!a/*.md", ":!lib"); got != "a=.,:(exclude)*.md" {
		t.Errorf("Route with exclusions = %q", got)
	}
	if got := route("", "a", ":!a"); got != "error: the paths leave out everything they cover" {
		t.Errorf("Route with nothing left = %q", got)
	}
	// a file whose name has wildcards is itself
	must(t, os.WriteFile(filepath.Join(root, "[x].go"), nil, 0o644))
	if got := route("", "[x].go"); got != ".=[x].go" {
		t.Errorf("Route([x].go) = %q", got)
	}
	if runtime.GOOS == "windows" {
		// from the top of the drive, not of the current directory; a drive letter in another case is the same
		for _, p := range []string{"/", `\`, "/x"} {
			if got := route("", p); got != "error: "+p+": outside "+root {
				t.Errorf("Route(%s) = %q", p, got)
			}
		}
		if got := route("", strings.ToLower(root[:1])+root[1:]+`\a\x`); got != "a=x" {
			t.Errorf("Route with a lower-case drive = %q", got)
		}
	}

	// without a root repo, a path outside every external is an error, but a directory holding externals is fine
	root = fixture(t, false)
	w, err := Open(root)
	must(t, err)
	if _, err := w.Route([]string{"docs"}); err == nil || !strings.Contains(err.Error(), "not inside any repo") {
		t.Errorf("Route(docs) = %v", err)
	}
	targets, err := w.Route([]string{"lib"})
	must(t, err)
	if len(targets) != 1 || targets[0].Repo.Name != "b" {
		t.Errorf("Route(lib) = %+v", targets)
	}
}

func TestWithin(t *testing.T) {
	for _, tc := range []struct{ pattern, dir, want string }{
		{"*", "a", "*"},
		{"*.go", "a/b", "*.go"},
		{"a/*.go", "a", "*.go"},
		{"b/*.go", "a", ""},
		{"a*", "a", "*"},
		{"a*/x", "a", "*/x x"},
		{"*/x", "a", "*/x x"},
		{"**/x", "a/b", "**/x x"},
		{"a?b/x", "a/b", "x"}, // "?" matches a "/", as in git
		{"?", "a", ""},
		{"[ab]/x", "a", "x"},
		{"[!ab]/x", "a", ""},
		{"[^b-z]/x", "a", "x"},
		{"[]a]/x", "a", "x"},
		{"[[:alpha:]]/x", "a", "x"},
		{"[[:digit:]]/x", "a", ""},
		{"[a/x", "a", ""}, // no bracket expression
		{`\*/x`, "*", "x"},
		{`\*/x`, "a", ""},
		{"a", "a", ""}, // a file of that name isn't in the directory
		{"a/", "a", ""},
	} {
		if got := strings.Join(within(tc.pattern, tc.dir), " "); got != tc.want {
			t.Errorf("within(%q, %q) = %q, want %q", tc.pattern, tc.dir, got, tc.want)
		}
	}
}

func TestDisplay(t *testing.T) {
	root := fixture(t, true)
	w, err := Open(filepath.Join(root, "lib"))
	must(t, err)
	b := w.Externals[1]
	if got := w.Display(b, "src/x.go"); got != "b/src/x.go" {
		t.Errorf("Display = %s", got)
	}
	if got := w.Display(w.RootRepo, "docs/"); got != "../docs/" {
		t.Errorf("Display = %s", got)
	}
}

func TestIgnoreBlock(t *testing.T) {
	root := fixture(t, true)
	w, err := Open(root)
	must(t, err)
	rb := w.IgnoreBlock(w.RootRepo)
	entries := rb.Entries
	if !slices.Equal(entries, []string{"/.pit/", "/a/", "/lib/b/", "/lib/c/"}) {
		t.Errorf("entries = %v", entries)
	}
	if got := ignorePattern("we*ird [x]"); got != `/we\*ird \[x]/` {
		t.Errorf("ignorePattern = %s", got)
	}

	// appended to an existing file, then replaced in place
	content := UpdateIgnoreBlock("*.log", entries)
	want := "*.log\n\n" + IgnoreBegin + "\n/.pit/\n/a/\n/lib/b/\n/lib/c/\n" + IgnoreEnd + "\n"
	if content != want {
		t.Errorf("appended:\n%q\nwant\n%q", content, want)
	}
	content += "tmp/\n"
	updated := UpdateIgnoreBlock(content, []string{"/.pit/", "/x/"})
	if want := "*.log\n\n" + IgnoreBegin + "\n/.pit/\n/x/\n" + IgnoreEnd + "\ntmp/\n"; updated != want {
		t.Errorf("replaced:\n%q\nwant\n%q", updated, want)
	}
	got, found := ParseIgnoreBlock(updated)
	if !found || !slices.Equal(got, []string{"/.pit/", "/x/"}) {
		t.Errorf("ParseIgnoreBlock = %v, %v", got, found)
	}

	// a block that lost its end marker ends before the first line that isn't an entry; what follows is kept
	cut := "*.log\n" + IgnoreBegin + "\n/.pit/\n/a/\ntmp/\n\nbuild/\n"
	if got, found := ParseIgnoreBlock(cut); !found || !slices.Equal(got, []string{"/.pit/", "/a/"}) {
		t.Errorf("ParseIgnoreBlock without end marker = %v, %v", got, found)
	}
	if got, want := UpdateIgnoreBlock(cut, []string{"/.pit/", "/x/"}), "*.log\n"+IgnoreBegin+"\n/.pit/\n/x/\n"+IgnoreEnd+"\ntmp/\n\nbuild/\n"; got != want {
		t.Errorf("without end marker:\n%q\nwant\n%q", got, want)
	}
	// lines someone put into the block stay too, after it, and the entries below them are still the block's
	edited := IgnoreBegin + "\n/a/\nmine/\n/b/\n" + IgnoreEnd + "\nlast\n"
	if got, want := UpdateIgnoreBlock(edited, []string{"/a/"}), IgnoreBegin+"\n/a/\n"+IgnoreEnd+"\nmine/\nlast\n"; got != want {
		t.Errorf("edited block:\n%q\nwant\n%q", got, want)
	}
	if got, found := ParseIgnoreBlock(edited); !found || !slices.Equal(got, []string{"/a/", "/b/"}) {
		t.Errorf("ParseIgnoreBlock of an edited block = %v, %v", got, found)
	}

	// CRLF files stay CRLF
	crlf := UpdateIgnoreBlock("*.log\r\n", []string{"/a/"})
	if want := "*.log\r\n\r\n" + IgnoreBegin + "\r\n/a/\r\n" + IgnoreEnd + "\r\n"; crlf != want {
		t.Errorf("CRLF:\n%q", crlf)
	}
	if UpdateIgnoreBlock("", []string{"/a/"}) != IgnoreBegin+"\n/a/\n"+IgnoreEnd+"\n" {
		t.Error("new file")
	}

	// without entries, the block goes; at the end of the file, together with the empty line that set it apart
	if got := UpdateIgnoreBlock(content, nil); got != "*.log\n\ntmp/\n" {
		t.Errorf("removed in the middle:\n%q", got)
	}
	if got := UpdateIgnoreBlock(UpdateIgnoreBlock("*.log\r\n", []string{"/a/"}), nil); got != "*.log\r\n" {
		t.Errorf("removed at the end:\n%q", got)
	}
	if got := UpdateIgnoreBlock("*.log\n", nil); got != "*.log\n" {
		t.Errorf("nothing to remove:\n%q", got)
	}

	if rb.UpToDate() {
		t.Error("UpToDate without a .gitignore")
	}
	must(t, os.WriteFile(rb.File, []byte(UpdateIgnoreBlock("", entries)), 0o644))
	if !rb.UpToDate() {
		t.Error("UpToDate after writing the block")
	}
	// the order of the entries, which follows the config, doesn't matter to git
	must(t, os.WriteFile(rb.File, []byte(UpdateIgnoreBlock("", []string{"/lib/c/", "/a/", "/.pit/", "/lib/b/"})), 0o644))
	if !rb.UpToDate() {
		t.Error("UpToDate with the entries in another order")
	}
	must(t, os.WriteFile(rb.File, []byte(UpdateIgnoreBlock("", append(slices.Clone(entries), "/old/"))), 0o644))
	if rb.UpToDate() {
		t.Error("UpToDate with an entry too many")
	}
	// the externals without externals inside them have empty blocks, which are up to date without a file
	blocks := w.IgnoreBlocks()
	if len(blocks) != 3 || blocks[0].Repo.Name != "a" || blocks[1].Repo.Name != "b" || blocks[2].Repo != w.RootRepo {
		t.Fatalf("IgnoreBlocks = %v", blocks)
	}
	if len(blocks[0].Entries) != 0 || !blocks[0].UpToDate() || blocks[0].Name() != ".git/info/exclude" {
		t.Errorf("a's block = %+v", blocks[0])
	}
}

func TestNested(t *testing.T) {
	root := t.TempDir()
	// listed before the external it lies inside; d inside c inside p
	cfg := `{"externals": {"c": {"url": "u", "path": "p/x/c"}, "p": {"url": "u", "path": "p"}, "d": {"url": "u", "path": "p/x/c/d"},
		"e": {"url": "u", "path": "e"}}}`
	must(t, os.WriteFile(filepath.Join(root, "pit-externals.json"), []byte(cfg), 0o644))
	for _, d := range []string{".git", "p/.git", "p/x/c/.git"} {
		must(t, os.MkdirAll(filepath.Join(root, filepath.FromSlash(d)), 0o755))
	}
	w, err := Open(root)
	must(t, err)
	byName := map[string]*Repo{}
	for _, r := range w.Externals {
		byName[r.Name] = r
	}
	p, c, d, e := byName["p"], byName["c"], byName["d"], byName["e"]
	if c.Parent != p || d.Parent != c || p.Parent != nil || e.Parent != nil {
		t.Errorf("parents: c %v, d %v, p %v, e %v", c.Parent, d.Parent, p.Parent, e.Parent)
	}
	if w.Container(c) != p || w.Container(p) != w.RootRepo {
		t.Error("Container")
	}
	if got := names(w.Inside(w.RootRepo)); !slices.Equal(got, []string{"p", "e"}) {
		t.Errorf("Inside(root) = %v", got)
	}
	if got := names(w.Inside(p)); !slices.Equal(got, []string{"c"}) {
		t.Errorf("Inside(p) = %v", got)
	}
	if c.PathIn(p) != "x/c" || p.PathIn(w.RootRepo) != "p" {
		t.Error("PathIn")
	}

	// each repo's block lists the externals directly inside it
	for _, tc := range []struct {
		repo    *Repo
		file    string
		entries []string
	}{
		{w.RootRepo, filepath.Join(root, ".gitignore"), []string{"/.pit/", "/p/", "/e/"}},
		{p, filepath.Join(root, "p", ".git", "info", "exclude"), []string{"/x/c/"}},
		{c, filepath.Join(root, "p", "x", "c", ".git", "info", "exclude"), []string{"/d/"}},
	} {
		b := w.IgnoreBlock(tc.repo)
		if b.File != tc.file || !slices.Equal(b.Entries, tc.entries) {
			t.Errorf("block of %s = %s %v", tc.repo.Name, b.File, b.Entries)
		}
	}

	// a path goes to the innermost external holding it; a directory covers the externals inside, too
	w.Cwd = root
	targets, err := w.Route([]string{"p/x/c/f", "p/x/g", "p/x"})
	must(t, err)
	var got []string
	for _, tg := range targets {
		got = append(got, tg.Repo.Name+":"+strings.Join(tg.Pathspecs, ","))
	}
	if !slices.Equal(got, []string{"c:f,.", "p:x/g,x"}) {
		t.Errorf("Route = %v", got)
	}
}

func TestCommonDir(t *testing.T) {
	root := t.TempDir()
	main := filepath.Join(root, "main")
	must(t, os.MkdirAll(filepath.Join(main, ".git", "worktrees", "wt"), 0o755))
	must(t, os.WriteFile(filepath.Join(main, ".git", "worktrees", "wt", "commondir"), []byte("../..\n"), 0o644))
	wt := filepath.Join(root, "wt")
	must(t, os.MkdirAll(wt, 0o755))
	must(t, os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: "+filepath.ToSlash(filepath.Join(main, ".git", "worktrees", "wt"))+"\n"), 0o644))
	if got := (&Repo{Dir: wt}).CommonDir(); got != filepath.Join(main, ".git") {
		t.Errorf("CommonDir of a worktree = %s", got)
	}
	if got := (&Repo{Dir: main}).CommonDir(); got != filepath.Join(main, ".git") {
		t.Errorf("CommonDir = %s", got)
	}
}

// Externals that are worktrees of one repository share its info/exclude: the block in there is for all of them.
func TestWorktrees(t *testing.T) {
	root := t.TempDir()
	cfg := `{"externals": {"wt": {"url": "u", "path": "wt"}, "main": {"url": "u", "path": "main"}, "p": {"url": "u", "path": "main/x/p"},
		"other": {"url": "u", "path": "other"}}}`
	must(t, os.WriteFile(filepath.Join(root, "pit-externals.json"), []byte(cfg), 0o644))
	for _, d := range []string{"main/.git/worktrees/wt", "main/x/p/.git", "other/.git", "wt"} {
		must(t, os.MkdirAll(filepath.Join(root, filepath.FromSlash(d)), 0o755))
	}
	gitDir := filepath.Join(root, "main", ".git", "worktrees", "wt")
	must(t, os.WriteFile(filepath.Join(gitDir, "commondir"), []byte("../..\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(root, "wt", ".git"), []byte("gitdir: "+filepath.ToSlash(gitDir)+"\n"), 0o644))
	w, err := Open(root)
	must(t, err)
	wt, main, p, other := w.Externals[0], w.Externals[1], w.Externals[2], w.Externals[3]
	if got := names(w.Worktrees(main)); !slices.Equal(got, []string{"wt", "main"}) || !slices.Equal(names(w.Worktrees(wt)), got) {
		t.Errorf("Worktrees of main and wt = %v, %v", got, names(w.Worktrees(wt)))
	}
	if got := names(w.Worktrees(other)); !slices.Equal(got, []string{"other"}) {
		t.Errorf("Worktrees of other = %v", got)
	}
	for _, r := range []*Repo{wt, main} {
		b := w.IgnoreBlock(r)
		if b.File != filepath.Join(root, "main", ".git", "info", "exclude") || !slices.Equal(b.Entries, []string{"/x/p/"}) ||
			!slices.Equal(b.Paths, []string{"x/p"}) {
			t.Errorf("block of %s = %+v", r.Name, b)
		}
	}
	if b := w.IgnoreBlock(p); len(b.Entries) != 0 {
		t.Errorf("block of p = %+v", b)
	}
}

func TestParseStatus(t *testing.T) {
	out := strings.Join([]string{
		"# branch.oid 1234",
		"# branch.head main",
		"# branch.upstream origin/main",
		"# branch.ab +2 -1",
		"1 .M N... 100644 100644 100644 aaaa bbbb file with spaces.txt",
		"1 A. N... 000000 100644 100644 0000 cccc new.txt",
		"2 R. N... 100644 100644 100644 dddd dddd R100 renamed.txt", "old.txt",
		"u UU N... 100644 100644 100644 100644 e f g conflict.txt",
		"1 .M S.MU 160000 160000 160000 aaaa aaaa sub",
		"? untracked.txt",
		"",
	}, "\x00")
	s := parseStatus(out)
	if s.Branch != "main" || s.Upstream != "origin/main" || s.Ahead != 2 || s.Behind != 1 || s.UpstreamGone || s.Detached {
		t.Errorf("branch info = %+v", s)
	}
	want := []Entry{{" M", "file with spaces.txt", "", ""}, {"A ", "new.txt", "", ""}, {"R ", "renamed.txt", "old.txt", ""},
		{"UU", "conflict.txt", "", ""}, {" M", "sub", "", "S.MU"}, {"??", "untracked.txt", "", ""}}
	if !slices.Equal(s.Entries, want) {
		t.Errorf("entries = %q", s.Entries)
	}
	if !s.Staged() || !s.TrackedChanges() || !s.Conflicts() || s.Clean() {
		t.Error("predicates")
	}

	s = parseStatus("# branch.oid 1234\x00# branch.head (detached)\x00? x\x00")
	if !s.Detached || s.Staged() || s.TrackedChanges() {
		t.Errorf("detached, untracked only: %+v", s)
	}
	// changes to the files of a submodule are none of the repo's; another commit checked out there is
	for state, want := range map[string]bool{".M S.M.": false, ".M S..U": false, ".M SC..": true, ".M SCMU": true, "M. S...": true, "MM S.M.": true} {
		if got := parseStatus("1 " + state + " 160000 160000 160000 aaaa aaaa sub\x00").TrackedChanges(); got != want {
			t.Errorf("TrackedChanges with a submodule %q = %v, want %v", state, got, want)
		}
	}
	s = parseStatus("# branch.oid 1234\x00# branch.head topic\x00# branch.upstream origin/topic\x00")
	if !s.UpstreamGone {
		t.Error("upstream without ahead/behind should be gone")
	}
	s = parseStatus("# branch.oid (initial)\x00# branch.head main\x00")
	if !s.Unborn || s.UpstreamGone {
		t.Errorf("unborn: %+v", s)
	}
}
