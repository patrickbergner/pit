package main

// End-to-end tests of what pit takes the paths and options on its command line for.

import (
	"runtime"
	"testing"
)

func TestEmptyPath(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	a := s.path("forge/a")
	for _, dir := range []string{a, s.path("forge/nested/b")} {
		s.write(dir, "README.md", "work\n")
	}
	paths := []string{""} // as from a variable that isn't set: not the current directory
	if runtime.GOOS == "windows" {
		paths = append(paths, "/") // the top of the drive, which isn't the current directory either
	}
	for _, p := range paths {
		want := "an empty path is no path; the current directory is \".\""
		if p != "" {
			want = p + ": outside " + root
		}
		for _, args := range [][]string{{"restore", p}, {"rm", "--recursive", p}, {"commit", "-m", "x", p}, {"add", p}, {"mv", p, "x"}, {"status", p}} {
			contains(t, s.pitFails(root, args...), want)
		}
	}
	if s.read(a, "README.md") != "work\n" || s.git(a, "status", "--porcelain") != "M README.md" || s.git(a, "log", "--format=%s") != "init a" {
		t.Error("something was done to a")
	}
}

func TestPatterns(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	a, b := s.path("forge/a"), s.path("forge/nested/b")
	dirs := []string{a, b, root}
	for _, dir := range dirs {
		s.write(dir, "keep.txt", "needle\n")
		s.write(dir, "notes.md", "needle\n")
		s.commitAll(dir, "Add files")
	}
	// a pattern that the shell left alone works as if all repos were one
	for _, dir := range dirs {
		s.write(dir, "keep.txt", "work\n")
		s.write(dir, "notes.md", "work\n")
		s.write(dir, "new.txt", "new\n")
	}
	s.pit(root, "add", "*.txt")
	for _, dir := range dirs {
		if got := s.git(dir, "diff", "--cached", "--name-only"); got != "keep.txt\nnew.txt" {
			t.Errorf("%s: staged %q", dir, got)
		}
	}
	s.pit(root, "restore", "--staged", "nested/*")
	if got := s.git(b, "diff", "--cached", "--name-only"); got != "" {
		t.Errorf("b: still staged %q", got)
	}
	if got := s.git(a, "diff", "--cached", "--name-only"); got != "keep.txt\nnew.txt" {
		t.Errorf("a: staged %q", got)
	}
	// ":!" leaves files out, in the repo that has them
	s.pit(root, "restore", "--staged", "--worktree", "a", "nested", "keep.txt", "notes.md", ":!a/keep.txt", ":!nested/b/*.md")
	if s.read(a, "keep.txt") != "work\n" || s.read(b, "notes.md") != "work\n" {
		t.Error("restore discarded the files left out")
	}
	if s.read(a, "notes.md") != "needle\n" || s.read(b, "keep.txt") != "needle\n" || s.read(root, "notes.md") != "needle\n" {
		t.Error("restore left out too much")
	}
	s.pit(root, "restore", "--staged", "--worktree", ".")

	out := s.pit(root, "grep", "needle", ":!*.md")
	contains(t, out, block("a", "keep.txt:needle\n\n"), block("b (nested/b)", "keep.txt:needle\n\n"), block("(pit root)", "keep.txt:needle\n\n"))
	lacks(t, s.pit(root, "grep", "needle", "*.md", ":!a"), "─── a", "keep.txt")
	contains(t, s.pit(root, "log", "--oneline", "nest*/keep.txt"), "Add files  [b ")
	for _, dir := range dirs {
		s.write(dir, "keep.txt", "changed\n")
	}
	out = s.pit(root, "commit", "-m", "Only one", "--", "*.txt", ":!keep.txt", ":!nested")
	contains(t, out, block("a", "[main "))
	lacks(t, out, "─── b", "(pit root)")

	// what a pattern covers must be there, and no external is emptied; nothing but patterns and ":!" is understood
	for _, args := range [][]string{{"add", "*.nope"}, {"restore", "*.nope"}, {"rm", "*.nope"}, {"commit", "-m", "x", "*.nope"}, {"stash", "*.nope"}} {
		contains(t, s.pitFails(root, args...), args[0]+": *.nope matches no files")
	}
	contains(t, s.pitFails(root, "rm", "*"), "rm: the paths cover all of a, b; pit rm removes files, not externals")
	contains(t, s.pitFails(root, "restore", ":!keep.txt"), "restore: give the paths to restore")
	contains(t, s.pitFails(root, "rm", ":!keep.txt"), "rm: give the paths to remove")
	contains(t, s.pitFails(root, "add", ":(icase)README.MD"), "of git's pathspec magic, pit knows only \":!<path>\"")
	contains(t, s.pit(root, "rm", "-n", "n*/b/note?.*"), block("b (nested/b)", "rm 'notes.md'\n\n"))
	for _, dir := range dirs {
		if got := s.git(dir, "ls-files", "keep.txt", "notes.md"); got != "keep.txt\nnotes.md" {
			t.Errorf("%s: left with %q", dir, got)
		}
	}
}

func TestBundledOptions(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	a := s.path("forge/a")
	s.git(a, "commit", "-q", "--allow-empty", "-m", "Mine")
	s.git(a, "tag", "elsewhere", "HEAD~1")

	// git's short options in a bundle with pit's, and abbreviated long ones: pit sees them all
	for _, args := range [][]string{{"push", "-y", "-nf"}, {"push", "-y", "-fn"}, {"push", "-y", "--dry"}} {
		contains(t, s.pit(root, args...), block("a", "main -> origin/main\n"))
	}
	contains(t, s.pitFails(root, "push", "-y", "--tag"), "leave out --tags")
	if got := s.remoteLog("a"); got != "init a" {
		t.Errorf("remote a: %q", got)
	}
	s.write(a, "README.md", "changed\n")
	s.write(a, "new.txt", "new\n")
	for _, all := range []string{"-ua", "-ka", "--al"} {
		contains(t, s.pitFails(root, "stash", all), "stash: --all would stash ignored files too")
	}
	contains(t, s.pit(root, "stash", "-um", "wip"), block("a", "Saved working directory and index state On main: wip\n"))
	if s.exists(a, "new.txt") {
		t.Error("stash -um left new.txt")
	}
	s.pit(root, "stash", "pop", "-q")
	contains(t, s.pit(root, "add", "-Av"), block("a", "add 'README.md'\nadd 'new.txt'\n\n"))
	out, err := s.pitInput(root, "y\n", nil, "restore", "-Sp", "a/README.md")
	if err != nil {
		t.Fatalf("restore -Sp: %v\n%s", err, out)
	}
	contains(t, out, block("a", "diff --git a/README.md b/README.md\n"))
	contains(t, s.pit(root, "grep", "-ie", "CHANGED"), block("a", "README.md:changed\n"))
}

func TestPathsMustBeThere(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	a := s.path("forge/a")
	s.write(a, "gone.txt", "g\n")
	s.write(a, "README.md", "a needle\n")
	s.commitAll(a, "Add gone.txt")
	s.write(root, "notes.md", "changed\n")

	// a revision, or a mistyped name, isn't a path that has no changes
	for _, args := range [][]string{{"diff", "HEAD"}, {"diff", "--stat", "main"}, {"log", "main"}, {"log", "a/nope"}, {"grep", "needle", "nope"}} {
		contains(t, s.pitFails(root, args...), args[0]+": "+args[len(args)-1]+": no such file or directory; for a revision, use pit each -- "+args[0])
	}
	contains(t, s.pitFails(root, "status", "nope"), "status: nope: no such file or directory")
	contains(t, s.pitFails(root, "stash", "nope"), "stash: nope: no such file or directory")
	for _, sub := range []string{"save", "clear", "show"} {
		contains(t, s.pitFails(root, "stash", sub), "stash: pit has no stash "+sub+"; it has push, pop, apply, drop and list")
	}
	// a deleted file is still known to git, and "--" says that something is a path
	s.git(a, "rm", "-q", "gone.txt")
	contains(t, s.pit(root, "diff", "--staged", "a/gone.txt"), "-g\n")
	contains(t, s.pit(root, "status", "a/gone.txt"), "D  a/gone.txt")
	s.git(a, "commit", "-qm", "Remove gone.txt")
	contains(t, s.pit(root, "log", "--oneline", "--", "a/gone.txt"), "Remove gone.txt", "Add gone.txt")

	// paths outside the selected repos
	for _, cmd := range []string{"add", "restore", "status", "diff"} {
		contains(t, s.pitFails(root, cmd, "-r", "a", "notes.md"), "the paths lie outside a")
	}
	contains(t, s.pit(root, "status", "-r", "a", "-r", ".", "notes.md"), " M notes.md")
}

func TestMvIntoMissingDirectory(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	contains(t, s.pitFails(root, "mv", "a/README.md", "a/docs/"), "mv: a/docs/: no such directory; nothing was moved")
	if !s.exists(root, "a/README.md") || s.exists(root, "a/docs") {
		t.Error("mv moved the file")
	}
	if s.pit(root, "mv", "a/README.md", "a/docs"); !s.exists(root, "a/docs") {
		t.Error("mv didn't rename the file")
	}
}

func TestRestoreFromSource(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	b := s.path("forge/nested/b")
	for _, dir := range []string{b, root} { // root's files in nested/ are gone since, b's changed
		s.git(dir, "commit", "-q", "--allow-empty", "-m", "Empty")
	}
	s.write(b, "README.md", "newer\n")
	s.commitAll(b, "Newer")
	s.write(root, "nested/old.txt", "old\n")
	s.commitAll(root, "Add old.txt")
	s.git(root, "rm", "-q", "nested/old.txt")
	s.git(root, "commit", "-qm", "Remove old.txt")

	for _, source := range [][]string{{"--source=HEAD~1"}, {"-s", "HEAD~1"}, {"-sHEAD~1"}} {
		s.pit(root, append(append([]string{"restore"}, source...), "nested")...)
		if !s.exists(root, "nested/old.txt") || s.read(b, "README.md") != "b\n" {
			t.Errorf("restore %q didn't restore nested/", source)
		}
		s.git(root, "clean", "-qf", "nested")
	}
	contains(t, s.pitFails(root, "restore", "--source=", "nested"), "fatal: could not resolve")
}

func TestListingsNameRepos(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	a, b := s.path("forge/a"), s.path("forge/nested/b")
	s.write(a, "README.md", "trailing \n")
	s.write(b, "README.md", "fine\n")

	// git's lists have paths relative to the repo, so each repo that lists something gets a block
	out := s.pit(root, "add", "-n", "-A")
	contains(t, out, block("a", "add 'README.md'\n\n"), block("b (nested/b)", "add 'README.md'\n\n"))
	lacks(t, out, "(pit root)")
	// problems found by --check fail the command, as in git, but the diff didn't fail
	out = s.pitFails(root, "diff", "--check")
	contains(t, out, block("a", "README.md:1: trailing whitespace.\n"))
	lacks(t, out, "─── b", "failed")
	s.pit(root, "commit", "-am", "Change both")
	out = s.pitFails(root, "show", "--check")
	contains(t, out, block("a", "README.md:1: trailing whitespace.\n"))
	lacks(t, out, "failed")
}
