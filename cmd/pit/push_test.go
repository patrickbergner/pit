package main

// End-to-end tests of pushes that force, tag or have unusual branches.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// remoteLog returns the subjects of main in the bare repo of the external name, newest first.
func (s *sandbox) remoteLog(name string) string {
	s.t.Helper()
	return s.git(s.dir, "--git-dir="+s.path("remotes/"+name+".git"), "log", "--format=%s", "main")
}

// remoteTags returns the tags in the bare repo of the external name.
func (s *sandbox) remoteTags(name string) string {
	s.t.Helper()
	return s.git(s.dir, "--git-dir="+s.path("remotes/"+name+".git"), "tag")
}

func TestPushForceWithLease(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	a := s.path("forge/a")
	s.write(a, "README.md", "mine\n")
	s.git(a, "commit", "-qam", "Mine")
	s.git(a, "push", "-q")

	// my own commit, reworded since it was pushed: nobody else's work is lost, and the plan tells what goes
	s.git(a, "commit", "-q", "--amend", "-m", "Mine, reworded")
	contains(t, s.pitFails(root, "push", "-y"), "a: main and origin/main have diverged (↑1 ↓1); pit pull first")
	out := s.pit(root, "push", "-y", "--force-with-lease")
	contains(t, out, block("a", "main -> origin/main\n  "+s.git(a, "log", "-1", "--format=%h %s")+"\n  drops 1 commit of origin/main:\n    "),
		" Mine\n", "pushed 1 repo")
	if got := s.remoteLog("a"); got != "Mine, reworded\ninit a" {
		t.Errorf("remote a: %q", got)
	}

	// somebody pushed on top of it: pit fetches that before it pushes, but main here never had it
	s.pushFrom("a", "theirs.txt", "t\n", "Theirs")
	s.git(a, "commit", "-q", "--amend", "-m", "Mine, reworded again")
	for _, option := range []string{"--force-with-lease", "--force-with-l", "--force-with-lease=main"} {
		contains(t, s.pitFails(root, "push", "-y", option), "main -> origin/main  (can't push)", "  drops 2 commits of origin/main:\n", " Theirs\n",
			"a: origin/main has commits that main never had, which --force-with-lease protects", "nothing was pushed")
	}
	if got := s.remoteLog("a"); got != "Theirs\nMine, reworded\ninit a" {
		t.Errorf("remote a: %q", got)
	}
	// --force drops it, as the question says
	out, err := s.pitInput(root, "y\n", nil, "push", "--force")
	if err != nil {
		t.Fatalf("push --force: %v\n%s", err, out)
	}
	contains(t, out, "(1/1) Push a: main -> origin/main, 1 commit, drops 2 commits there?")
	if got := s.remoteLog("a"); got != "Mine, reworded again\ninit a" {
		t.Errorf("remote a: %q", got)
	}
}

func TestPushForceSetBack(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	a := s.path("forge/a")
	s.write(a, "README.md", "mistake\n")
	s.git(a, "commit", "-qam", "Mistake")
	s.git(a, "push", "-q")

	// a was set back from a commit it pushed, b is merely behind: without force, there is nothing to push in either
	s.git(a, "reset", "-q", "--hard", "HEAD~1")
	s.pushFrom("b", "theirs.txt", "t\n", "Theirs")
	contains(t, s.pit(root, "push", "-y"), "nothing to push")
	// forced, a's upstream goes back as well; b's keeps the commits b hasn't pulled
	out := s.pit(root, "push", "-y", "--force")
	contains(t, out, block("a", "main -> origin/main\n  drops 1 commit of origin/main:\n    "), " Mistake\n", "pushed 1 repo")
	lacks(t, out, "─── b")
	if a, b := s.remoteLog("a"), s.remoteLog("b"); a != "init a" || b != "Theirs\ninit b" {
		t.Errorf("remote a: %q, remote b: %q", a, b)
	}
}

func TestPushKeepsNewTags(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	a := s.path("forge/a")
	// with these, a git fetch deletes the tags origin doesn't have, such as the new ones about to be pushed
	s.git(root, "config", "--global", "fetch.prune", "true")
	s.git(root, "config", "--global", "fetch.pruneTags", "true")
	s.git(a, "commit", "-q", "--allow-empty", "-m", "Release")
	s.pit(root, "tag", "-r", "a", "v1.0.0")
	contains(t, s.pit(root, "push", "-y"), "tag v1.0.0 -> origin", "pushed 1 repo")
	s.pit(root, "pushtag", "-y", "-r", "a", "v1.0.1")
	if here, there := s.git(a, "tag"), s.remoteTags("a"); here != "v1.0.0\nv1.0.1" || there != here {
		t.Errorf("tags in a: %q, on its remote: %q", here, there)
	}
}

func TestPushTagOnlyWhatCanBePushed(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	a, b := s.path("forge/a"), s.path("forge/nested/b")
	refused := func(want string) {
		t.Helper()
		contains(t, s.pitFails(root, "pushtag", "-y", "-r", "a", "-r", "b", "v1.0.0"), want, "pushtag: nothing was tagged")
		if s.git(a, "tag") != "" || s.git(b, "tag") != "" {
			t.Error("a or b was tagged")
		}
	}

	// b diverged from commits that nobody has fetched yet
	s.pushFrom("b", "theirs.txt", "t\n", "Theirs")
	s.git(b, "commit", "-q", "--allow-empty", "-m", "Mine")
	refused("b: main and origin/main have diverged (↑1 ↓1); pit pull first")
	s.git(b, "pull", "-q", "--no-edit")
	// no branch to push the tag along with
	s.git(b, "checkout", "-q", "--detach")
	refused("b: HEAD is detached, and pit push pushes tags along with their branch")
	s.git(b, "switch", "-q", "-c", "topic")
	s.git(b, "push", "-q", "-u", "origin", "topic")
	s.git(b, "push", "-q", "origin", "--delete", "topic")
	refused("b: the upstream origin/topic of topic is gone")
	s.git(b, "remote", "remove", "origin")
	refused("b: there is no remote to push the tag to")
}

func TestPushUnusualBranches(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	a, b := s.path("forge/a"), s.path("forge/nested/b")
	// a new branch with the name of a tag, several tags with git's output in columns, and an upstream in the repo itself
	s.git(root, "config", "--global", "column.ui", "always")
	s.git(a, "tag", "1.0")
	s.git(a, "switch", "-q", "-c", "1.0")
	s.git(a, "commit", "-q", "--allow-empty", "-m", "Release")
	s.git(a, "tag", "1.0.1")
	s.git(b, "switch", "-q", "-c", "topic", "--track", "main")
	s.git(b, "commit", "-q", "--allow-empty", "-m", "Topic")

	out := s.pit(root, "push", "-y")
	contains(t, out, block("a", "1.0 -> origin/1.0  (sets upstream)\n  "), "tags 1.0, 1.0.1 -> origin\n", "pushed 1 repo",
		"b: skipped, the upstream main of topic is a branch of the repo itself; git push -u publishes topic")
	s.git(root, "config", "--global", "--unset", "column.ui")
	if got := s.remoteTags("a"); got != "1.0\n1.0.1" {
		t.Errorf("tags on a's remote: %q", got)
	}
	if got := s.git(a, "rev-parse", "--symbolic-full-name", "@{upstream}"); got != "refs/remotes/origin/1.0" {
		t.Errorf("a's upstream = %q", got)
	}
}

func TestWorktreesOfOneRepo(t *testing.T) {
	s := newSandbox(t)
	url := s.remote("a", false)
	root := s.root(true)
	s.write(root, "pit-externals.json", `{"externals": {
		"wt": {"url": "`+url+`", "path": "wt", "branch": "topic"},
		"a": {"url": "`+url+`", "path": "a"},
		"p": {"url": "`+s.remote("p", false)+`", "path": "a/plugins/p"}
	}}`)
	s.pit(root, "sync", "-r", "a", "-r", "p")
	a, wt := s.path("forge/a"), s.path("forge/wt")
	s.git(a, "worktree", "add", "-q", "-b", "topic", wt)
	s.pit(root, "sync")
	s.commitAll(root, "track externals")
	s.git(root, "push", "-q")

	// they share info/exclude, whose block is for both: sync settles, and add works
	contains(t, s.pit(root, "sync"), "all 3 externals already cloned")
	contains(t, s.read(a, ".git/info/exclude"), "/plugins/p/\n")
	if out := s.pit(root, "add", "-A"); out != "" {
		t.Errorf("add -A printed %q", out)
	}
	// and the refs, which two git fetches at once can't both lock
	for _, n := range []string{"1", "2", "3"} {
		s.pushFrom("a", "news.txt", n+"\n", "News "+n)
		s.pit(root, "fetch")
	}
	// and the stashes, which a pop in one renumbers
	s.write(a, "README.md", "a\nchanged in a\n")
	s.write(wt, "README.md", "a\nchanged in wt\n")
	s.pit(root, "stash")
	s.pit(root, "stash", "pop")
	if got, want := s.read(a, "README.md")+s.read(wt, "README.md"), "a\nchanged in a\na\nchanged in wt\n"; got != want {
		t.Errorf("after the pop: %q", got)
	}
}

func TestPullsWhatThereIs(t *testing.T) {
	s := newSandbox(t)
	root := s.root(true, ext{"a", s.remote("a", false), "a"}, ext{"b", s.remote("b", false), "b"}, ext{"e", s.remote("e", true), "e"})
	s.pit(root, "sync")
	s.commitAll(root, "track externals")
	s.git(root, "push", "-q")
	a, b := s.path("forge/a"), s.path("forge/b")

	// a clone of a remote that is still empty: nothing to pull there yet
	out := s.pit(root, "pull")
	contains(t, out, block("e", "pit: warning: skipped, origin/main doesn't exist yet\n"), block("a", "Already up to date."))
	// until somebody pushes
	s.pushFrom("e", "first.txt", "f\n", "First")
	s.pit(root, "pull")
	if !s.exists(root, "e/first.txt") {
		t.Error("pull didn't bring e's first commit")
	}

	// the value of an option isn't the name of something to pull, which would pull a on its other branch, too
	s.git(a, "switch", "-q", "-c", "topic")
	s.git(a, "push", "-q", "-u", "origin", "topic")
	for _, args := range [][]string{{"-X", "theirs"}, {"--strategy-option", "theirs"}, {"-qs", "ort"}} {
		contains(t, s.pit(root, append([]string{"pull"}, args...)...), block("a", "pit: warning: skipped, on topic, not on its reference branch main\n"))
	}

	// a repo that can't be read fails the pull, and doesn't stop the others
	if err := os.Rename(filepath.Join(b, ".git"), filepath.Join(b, "git.bak")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(b, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	contains(t, s.pitFails(root, "pull"), block("b", "pit: git status "), block("(pit root)", "Already up to date."), "pull failed in b")
}

func TestPullSparesExternalsInside(t *testing.T) {
	s := newSandbox(t)
	root := s.root(true, ext{"a", s.remote("a", false), "a"}, ext{"b", s.remote("b", false), "a/sub/b"}, ext{"c", s.remote("c", false), "c"})
	s.pit(root, "sync")
	s.commitAll(root, "track externals")
	s.git(root, "push", "-q")
	a, b := s.path("forge/a"), s.path("forge/a/sub/b")
	s.write(b, "work.txt", "not pushed\n")
	s.commitAll(b, "Not pushed")
	s.write(b, "README.md", "changed\n")
	spared := func() {
		t.Helper()
		if !s.exists(b, "work.txt") || s.read(b, "README.md") != "changed\n" {
			t.Fatal("b's clone was changed")
		}
	}
	refused := func(want string, args ...string) {
		t.Helper()
		head := s.git(a, "rev-parse", "HEAD")
		contains(t, s.pitFails(root, append([]string{"pull"}, args...)...), want, "pit: not pulled, as git would overwrite or delete the clone there",
			"pull failed in a")
		if s.git(a, "rev-parse", "HEAD") != head {
			t.Error("a was pulled")
		}
		spared()
	}

	// git would delete b's clone for a file in place of the directory that holds it, however a is pulled; the others are pulled
	s.pushFrom("a", "sub", "a file\n", "Add a file sub")
	s.pushFrom("c", "news.txt", "n\n", "News")
	refused("pit: origin/main has a file sub, where the external b has its directory sub/b\n")
	if !s.exists(root, "c/news.txt") {
		t.Error("c wasn't pulled")
	}
	refused("pit: origin/main has a file sub", "--rebase", "-r", "a")
	refused("pit: origin main has a file sub", "-r", "a", "origin", "main")
	// and overwrite changed files in it
	other := s.path("other/a")
	s.git(other, "rm", "-q", "sub")
	s.pushFrom("a", "sub/b/README.md", "theirs\n", "Add files in sub/b")
	refused("pit: origin/main has files in sub/b, where the external b is\n")

	// what is next to b does no harm, nor does a clone of b that somebody added by accident; what is fetched is listed once
	s.git(other, "rm", "-q", "-r", "sub")
	s.pushFrom("a", "sub/own.txt", "own\n", "Add own.txt")
	s.git(other, "update-index", "--add", "--cacheinfo", submodule+","+s.git(b, "rev-parse", "HEAD~1")+",sub/b")
	s.git(other, "commit", "-qm", "Add b by accident")
	s.git(other, "push", "-q")
	out := s.pit(root, "pull")
	contains(t, out, block("a", "From file://"), "Fast-forward\n")
	if n := strings.Count(out, " -> origin/main"); n != 1 || !s.exists(a, "sub/own.txt") {
		t.Errorf("a's news are listed %d times:\n%s", n, out)
	}
	spared()

	// the same goes for the root repo, when it takes over an external's files
	s.pushFrom("forge", "x.txt", "x\n", "Something else")
	forge := s.path("other/forge")
	s.write(forge, "c/README.md", "the root repo's\n")
	s.git(forge, "add", "-f", "c/README.md")
	s.git(forge, "commit", "-qm", "Take c over")
	s.git(forge, "push", "-q")
	contains(t, s.pitFails(root, "pull"), block("(pit root)", ""), "pit: origin/main has files in c, where the external c is\n", "pull failed in (pit root)")
	if s.read(root, "c/README.md") != "c\n" || s.exists(root, "x.txt") {
		t.Error("the root repo was pulled")
	}
}
