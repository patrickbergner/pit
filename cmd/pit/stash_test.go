package main

// End-to-end tests of pit stash with pit's own files, and with repos that have nothing to stash or can't be reached.

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStashLeavesPitWorking(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	s.write(root, "notes.md", "changed\n")
	untouched := func() {
		t.Helper()
		if s.read(root, "notes.md") != "changed\n" || !s.exists(root, "pit-externals.json") || s.git(root, "stash", "list") != "" {
			t.Error("something was stashed")
		}
	}

	// without its block in .gitignore, the root repo would stash pit's .pit and lock along
	ignore := s.read(root, ".gitignore")
	s.write(root, ".gitignore", "")
	contains(t, s.pitFails(root, "stash", "-u"), "stash: .gitignore doesn't list the current externals, so the root repo would pick up their clones")
	untouched()
	s.write(root, ".gitignore", ignore)
	// and without the config, pit has no root to pop the stash in
	s.git(root, "rm", "-q", "--cached", "pit-externals.json")
	s.git(root, "commit", "-qm", "Untrack the config")
	contains(t, s.pitFails(root, "stash", "-u"), "(pit root): pit-externals.json isn't committed yet, so the stash would take it away", "nothing was stashed")
	s.git(root, "add", "pit-externals.json")
	contains(t, s.pitFails(root, "stash"), "pit-externals.json isn't committed yet")
	untouched()
	// it can be left out
	s.pit(root, "stash", "-u", "--", ".", ":!pit-externals.json")
	s.pit(root, "stash", "pop")
	untouched()
}

func TestStashWithNewExternal(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	n := s.path("forge/n")
	config := []ext{{"a", fileURL(s.path("remotes/a.git")), "a"}, {"b", fileURL(s.path("remotes/b.git")), "nested/b"}}
	s.config(root, append(config, ext{"n", s.remote("n", false), "n"})...)
	s.pit(root, "sync")
	for _, d := range []string{"a", "nested/b", "n"} {
		s.write(root, d+"/README.md", "work\n")
	}

	// the root repo's stash takes the change that added n to the config away; pop finds n where it is all the same
	s.pit(root, "stash")
	lacks(t, s.read(root, "pit-externals.json"), `"n"`)
	contains(t, s.pit(root, "stash", "list"), "[a, b, n, (pit root)]")
	s.pit(root, "stash", "pop")
	contains(t, s.read(root, "pit-externals.json"), `"n"`)
	for _, d := range []string{"a", "nested/b", "n"} {
		if got := s.read(root, d+"/README.md"); got != "work\n" {
			t.Errorf("%s/README.md = %q", d, got)
		}
	}

	// a repo that isn't there keeps its part of the pit stash for later
	s.pit(root, "stash", "-r", "a", "-r", "n")
	away := s.path("n-away")
	if err := os.Rename(n, away); err != nil {
		t.Fatal(err)
	}
	contains(t, s.pitFails(root, "stash", "apply"), "leaving its stash ", "stash apply: not done in n; the pit stash keeps that part")
	s.git(s.path("forge/a"), "restore", ".")
	s.pitFails(root, "stash", "pop")
	contains(t, s.pit(root, "stash", "list"), "[n (gone)]")
	if err := os.Rename(away, n); err != nil {
		t.Fatal(err)
	}
	s.pit(root, "stash", "pop")
	if got := s.read(n, "README.md"); got != "work\n" {
		t.Errorf("n/README.md = %q", got)
	}
}

func TestStashSkipsReposWithNothing(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	a, b := s.path("forge/a"), s.path("forge/nested/b")
	s.write(a, "README.md", "changed\n")
	s.write(b, "README.md", "changed\n")

	// no hunk chosen in a: git calls that a failure, but b still gets its turn
	out := s.pit(root, "stash", "-p")
	contains(t, out, block("a", "diff --git "), block("b (nested/b)", "diff --git "))
	if got := s.pit(root, "stash", "list"); got != "" {
		t.Errorf("stash list = %q", got)
	}
	out, err := s.pitInput(root, "y\n", nil, "stash", "-p") // for a; b's git finds no answer left
	if err != nil {
		t.Fatalf("stash -p: %v\n%s", err, out)
	}
	contains(t, s.pit(root, "stash", "list"), "[a]")
	s.pit(root, "stash", "pop")
	// a real failure stops it, although git's exit status is the same: here another git has a's index locked
	s.write(a, ".git/index.lock", "")
	out = s.pitFails(root, "stash", "-p")
	contains(t, out, "pit: a: git stash failed", "pit: not stashed: b")
	if err := os.Remove(filepath.Join(a, ".git", "index.lock")); err != nil {
		t.Fatal(err)
	}
	contains(t, s.pitFails(root, "stash", "-p", "-u"), "stash: -p and -u exclude each other")
	// nothing staged in a
	s.git(b, "add", "README.md")
	out = s.pit(root, "stash", "--staged")
	contains(t, out, block("b (nested/b)", "Saved working directory"))
	lacks(t, out, "─── a")

	// an untracked file of the root repo in a directory that otherwise holds an external
	s.write(root, "nested/own.txt", "own\n")
	s.pit(root, "stash", "-u", "nested")
	if s.exists(root, "nested/own.txt") {
		t.Error("stash -u nested left nested/own.txt")
	}
	s.pit(root, "stash", "pop")
	if got := s.read(filepath.Join(root, "nested"), "own.txt"); got != "own\n" {
		t.Errorf("own.txt = %q", got)
	}
}
