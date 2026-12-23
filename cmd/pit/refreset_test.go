package main

// End-to-end tests of what pit refreset sees before it deletes anything, and that it gets done.

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRefresetSparesExternalsInside(t *testing.T) {
	s := newSandbox(t)
	root := s.root(true, ext{"a", s.remote("a", false), "a"}, ext{"b", s.remote("b", false), "a/sub/b"})
	s.pit(root, "sync")
	a, b := s.path("forge/a"), s.path("forge/a/sub/b")
	s.write(b, "work.txt", "not pushed\n")
	s.commitAll(b, "Not pushed")
	refused := func(want string) {
		t.Helper()
		contains(t, s.pitFails(root, "refreset", "-y", "-r", "a"), want, "refreset: nothing was reset")
		if !s.exists(b, "work.txt") {
			t.Fatal("b's clone is gone")
		}
	}

	// git would make way for a file in place of the directory that holds b, and for files in place of b
	s.pushFrom("a", "sub", "a file\n", "Add a file sub")
	refused("a: origin/main has a file sub, where the external b has its directory sub/b")
	other := s.path("other/a")
	s.git(other, "rm", "-q", "sub")
	s.pushFrom("a", "sub/b/x.txt", "x\n", "Add files in sub/b")
	refused("a: origin/main has files in sub/b, where the external b is")
	s.git(other, "rm", "-q", "-r", "sub")
	s.pushFrom("a", "y.txt", "y\n", "Remove sub again")
	// git clean deletes a repo that is no external as a whole
	s.git(a, "init", "-q", "sub")
	refused("a: sub is a git repo that is no external, and would be deleted together with the external b in it; make it an external, or move b")

	// with nothing in the way, a is reset around b
	if err := os.RemoveAll(filepath.Join(a, "sub", ".git")); err != nil {
		t.Fatal(err)
	}
	s.pit(root, "refreset", "-y", "-r", "a")
	if !s.exists(a, "y.txt") || !s.exists(b, "work.txt") {
		t.Error("refreset didn't reset a around b")
	}

	// a clone of b that somebody added to a by accident does no harm, neither when it comes nor when it goes again
	s.git(other, "update-index", "--add", "--cacheinfo", submodule+","+s.git(b, "rev-parse", "HEAD~1")+",sub/b")
	s.git(other, "commit", "-qm", "Add b by accident")
	s.git(other, "push", "-q")
	contains(t, s.pit(root, "refreset", "-y", "-r", "a"), "nothing is lost")
	s.git(other, "rm", "-q", "--cached", "sub/b")
	s.pushFrom("a", "z.txt", "z\n", "Remove b again")
	contains(t, s.pit(root, "refreset", "-y", "-r", "a"), "nothing is lost")
	if !s.exists(a, "z.txt") || !s.exists(b, "work.txt") {
		t.Error("refreset didn't reset a around b")
	}
}

func TestRefresetNamesReposItDeletes(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	a := s.path("forge/a")
	// repos inside untracked and ignored directories, one with a name git escapes, a linked worktree, and a submodule origin doesn't have
	s.git(a, "init", "-q", "vendor/stray")
	s.git(a, "init", "-q", "käse")
	s.write(a, ".git/info/exclude", "/.worktrees/\n")
	s.git(a, "worktree", "add", "-q", "-b", "topic", ".worktrees/topic")
	s.git(a, "submodule", "--quiet", "add", s.remote("mod", false), "mod")
	s.git(a, "commit", "-q", "-m", "Add a submodule")
	s.write(a, "x y.txt", "x\n")

	contains(t, s.pit(root, "refreset", "-n", "-r", "a"), "  deletes 3 untracked or ignored paths\n"+
		"  deletes the git repo .worktrees/topic, which is no external\n"+
		"  deletes the git repo käse, which is no external\n"+
		"  deletes the git repo vendor/stray, which is no external\n"+
		"  deletes the git repo mod, which is no external\n"+
		"  drops 1 commit of main that origin/main doesn't have:\n")
	s.pit(root, "refreset", "-y", "-r", "a")
	for _, d := range []string{".worktrees", "käse", "mod", "vendor", "x y.txt"} {
		if s.exists(a, d) {
			t.Errorf("%s is still there", d)
		}
	}
}

func TestRefresetReadsAnyGit(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	a := s.path("forge/a")
	s.write(a, "only-copy.txt", "x\n")
	german := s.germanGitEnv()

	// a git with German messages: pit asks it for English ones where it reads them
	out, err := s.pitEnv(root, german, "refreset", "-n", "-r", "a")
	if err != nil {
		t.Fatalf("refreset -n: %v\n%s", err, out)
	}
	contains(t, out, block("a", "main\n  deletes 1 untracked or ignored path\n"))
	// and where pit doesn't understand git, it can't tell what is lost, so it resets nothing
	out, err = s.pitEnv(root, append(german, "PIT_TEST_ALWAYS_GERMAN=1"), "refreset", "-y", "-r", "a")
	if err == nil || !s.exists(a, "only-copy.txt") {
		t.Errorf("refreset went ahead:\n%s", out)
	}
	contains(t, out, `a: can't tell what would be deleted: git clean -n says "Würde only-copy.txt löschen"`, "nothing was reset")
}

func TestRefresetLeavesSubmodules(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	a := s.path("forge/a")
	s.git(a, "submodule", "--quiet", "add", s.remote("mod", false), "mod")
	s.git(a, "commit", "-q", "-m", "Add a submodule")
	s.git(a, "push", "-q")
	s.write(a, "mod/README.md", "changed\n")
	s.write(a, "x.txt", "x\n")

	// git reset doesn't touch what is in a submodule, so pit says so, and is done once the rest is reset
	contains(t, s.pit(root, "refreset", "-y", "-r", "a"), block("a", "main\n  leaves the submodule mod as it is\n  deletes 1 untracked or ignored path\n\n"))
	contains(t, s.pit(root, "refreset", "-y", "-r", "a"), "1 external already like a fresh checkout")
	if got := s.read(a, "mod/README.md"); got != "changed\n" {
		t.Errorf("mod/README.md = %q", got)
	}
}

func TestRefresetOtherClones(t *testing.T) {
	s := newSandbox(t)
	root := s.root(true, ext{"a", s.remote("a", false), "a"}, ext{"b", s.remote("b", false), "b"})
	seed := s.path("seed/a")
	s.git(seed, "switch", "-q", "-c", "other")
	s.git(seed, "push", "-q", "origin", "other")
	// a: a clone of another branch only, which doesn't fetch the reference branch; b: a clone whose git directory is elsewhere
	s.git(root, "clone", "-q", "--single-branch", "--branch", "other", fileURL(s.path("remotes/a.git")), "a")
	if err := os.Mkdir(s.path("gitdirs"), 0o755); err != nil {
		t.Fatal(err)
	}
	s.git(root, "clone", "-q", "--separate-git-dir", s.path("gitdirs/b"), fileURL(s.path("remotes/b.git")), "b")
	s.pit(root, "sync")
	s.write(s.path("forge/b"), "x.txt", "x\n")

	out := s.pit(root, "refreset", "-y")
	contains(t, out, block("a", "other\n  switches to main at origin/main; other stays as it is\n"), block("b", "main\n  deletes 1 untracked or ignored path\n"))
	contains(t, s.pit(root, "refreset", "-y"), "all 2 externals already like a fresh checkout")
	// from then on, a fetches the reference branch as well
	s.pushFrom("a", "news.txt", "n\n", "News")
	contains(t, s.pit(root, "status", "--fetch", "-r", "a"), block("a", "main  ↓1\n"))
}
