package main

// End-to-end tests of the edges: what pit does when the environment, a repo or a file isn't as it expects.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCommitUnreadableRepo(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	a, b := s.path("forge/a"), s.path("forge/nested/b")
	s.write(root, "a/x.txt", "x\n")
	s.write(root, "nested/b/y.txt", "y\n")
	s.pit(root, "add", "-A")
	before := s.git(a, "rev-parse", "HEAD")

	// a repo whose status can't be read may have something to commit: nothing is committed anywhere
	index := s.read(b, ".git/index")
	s.write(b, ".git/index", "garbage\n")
	contains(t, s.pitFails(root, "commit", "-m", "Both"), "pit: b: ", "nothing was committed")
	if got := s.git(a, "rev-parse", "HEAD"); got != before {
		t.Error("a was committed although b can't be read")
	}
	s.write(b, ".git/index", index)
	s.pit(root, "commit", "-m", "Both")
}

func TestCommitCommentChar(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	s.git(root, "config", "core.commentChar", ";")
	s.write(root, "a/x.txt", "x\n")
	s.pit(root, "add", "-A")

	// the template's comments start with '#' and are stripped, whatever git is configured to take for comments
	s.write(s.dir, "ed.sh", "{ printf 'From the editor\\n'; cat \"$1\"; } > \"$1.new\" && mv \"$1.new\" \"$1\"\n")
	if out, err := s.pitEnv(root, []string{"GIT_EDITOR=sh '" + filepath.ToSlash(s.path("ed.sh")) + "'"}, "commit"); err != nil {
		t.Fatalf("commit: %v\n%s", err, out)
	}
	if got := s.git(s.path("forge/a"), "log", "-1", "--format=%B"); got != "From the editor" {
		t.Errorf("message %q", got)
	}
}

func TestPushUpstreamGone(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	a := s.path("forge/a")
	heads := func() string {
		return s.git(s.dir, "--git-dir="+s.path("remotes/a.git"), "branch", "--format=%(refname:short)")
	}

	// a branch that was published, merged and deleted on the remote isn't published again
	s.git(a, "switch", "-q", "-c", "topic")
	s.git(a, "push", "-q", "-u", "origin", "topic")
	s.git(a, "push", "-q", "origin", "--delete", "topic")
	s.git(a, "fetch", "-q", "--prune")
	contains(t, s.pit(root, "push", "-y"), "a: skipped, the upstream origin/topic of topic is gone", "nothing to push")
	if heads() != "main" {
		t.Errorf("remote branches = %q", heads())
	}

	// with commits of its own it can't be pushed, and pit says so
	s.write(root, "a/x.txt", "x\n")
	s.pit(root, "add", "a")
	s.pit(root, "commit", "-m", "On the deleted branch")
	contains(t, s.pitFails(root, "push", "-y"), "(can't push)", "the upstream origin/topic of topic is gone", "nothing was pushed")
	if heads() != "main" {
		t.Errorf("remote branches = %q", heads())
	}
}

func TestPushToUpstreamByName(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	a := s.path("forge/a")

	// the branch goes where the plan says, to its upstream, also where a plain git push would refuse or pick another branch
	s.git(a, "switch", "-q", "-c", "local", "--track", "origin/main")
	s.write(root, "a/x.txt", "x\n")
	s.pit(root, "add", "a")
	s.pit(root, "commit", "-m", "For main")
	contains(t, s.pit(root, "push", "-y"), "local -> origin/main", "pushed 1 repo")
	if got := s.git(s.dir, "--git-dir="+s.path("remotes/a.git"), "log", "-1", "--format=%s", "main"); got != "For main" {
		t.Errorf("remote main is at %q", got)
	}
}

func TestInheritedGitEnvironment(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	s.write(root, "a/x.txt", "x\n")

	// as from a hook of the root repo: each repo is still the one in its directory
	env := []string{"GIT_DIR=" + filepath.Join(root, ".git"), "GIT_WORK_TREE=" + root, "GIT_INDEX_FILE=" + filepath.Join(root, ".git", "index")}
	out, err := s.pitEnv(root, env, "status")
	if err != nil {
		t.Fatalf("status: %v\n%s", err, out)
	}
	contains(t, out, block("a", "main\n  ?? a/x.txt\n"), "2 more repos clean and up to date")
}

func TestBrokenClone(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	b := s.path("forge/nested/b")
	s.write(root, "notes.md", "changed\n")
	s.git(root, "add", "-A")

	// a .git that isn't a repository: b fails, and is not taken for the root repo around it
	if err := os.Rename(filepath.Join(b, ".git"), filepath.Join(b, "git.bak")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(b, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	out := s.pitFails(root, "status")
	contains(t, out, "pit: b: ", block("(pit root)", "main\n  M  notes.md\n"))
	lacks(t, out, block("b (nested/b)", ""))
	contains(t, s.pitFails(root, "commit", "-m", "Not in b's name"), "pit: b: ", "nothing was committed")
	if got := s.git(root, "log", "-1", "--format=%s"); got != "track externals" {
		t.Errorf("the root repo got the commit %q", got)
	}
}

func TestRestoreDirectoryOfExternals(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	b := s.path("forge/nested/b")

	// nested/ holds b and nothing of the root repo, which has nothing to restore there
	s.write(b, "README.md", "changed\n")
	s.pit(root, "add", "nested")
	if out := s.pit(root, "restore", "--staged", "nested"); out != "" {
		t.Errorf("restore --staged printed %q", out)
	}
	if got := s.git(b, "status", "--porcelain"); got != "M README.md" {
		t.Errorf("after restore --staged: %q", got)
	}
	s.pit(root, "restore", "nested")
	if got := s.read(b, "README.md"); got != "b\n" {
		t.Errorf("README.md = %q", got)
	}

	// a file of the root repo in there is restored along
	s.write(root, "nested/own.txt", "own\n")
	s.commitAll(root, "own file")
	s.write(root, "nested/own.txt", "changed\n")
	s.write(b, "README.md", "changed\n")
	s.pit(root, "restore", "nested")
	if s.read(root, "nested/own.txt") != "own\n" || s.read(b, "README.md") != "b\n" {
		t.Error("not everything in nested/ was restored")
	}
}

func TestDiffSummaries(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	s.write(root, "a/README.md", "changed\n")
	s.write(root, "nested/b/README.md", "changed\n")

	// a list of files gets a block per repo with differences, as its paths don't tell the repos apart
	out := s.pit(root, "diff", "--stat")
	contains(t, out, block("a", " README.md | 2 +-\n"), block("b (nested/b)", " README.md | 2 +-\n"))
	lacks(t, out, "(pit root)")
	contains(t, s.pit(root, "diff", "--name-only"), block("a", "README.md\n\n"))
	// a patch stays one diff
	out = s.pit(root, "diff")
	contains(t, out, "+++ b/nested/b/README.md")
	lacks(t, out, "───")
}

func TestPushTagChecksFirst(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	contains(t, s.pitFails(root, "pushtag", "-i", "-y", "-r", "a", "v1.0.0"), "-i (ask) and -y (don't ask) exclude each other")
	if got := s.git(s.path("forge/a"), "tag"); got != "" {
		t.Errorf("a was tagged %q although the options were wrong", got)
	}
}

func TestSyncRelativeURL(t *testing.T) {
	s := newSandbox(t)
	s.remote("a", false)
	root := s.root(false, ext{"a", "../remotes/a.git", "a"})
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	// relative to the root, wherever pit runs
	s.pit(filepath.Join(root, "sub"), "sync")
	if !s.exists(root, "a/README.md") {
		t.Error("a was not cloned")
	}
}

func TestSyncInsideAnotherRepo(t *testing.T) {
	s := newSandbox(t)
	outer := s.path("outer")
	s.git(s.dir, "init", "-q", outer)
	root := filepath.Join(outer, "forge")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	s.config(root, ext{"a", s.remote("a", false), "a"})
	contains(t, s.pit(root, "sync"), "lies inside the git repo "+outer+" without being a repo itself")
	// and that repo is not taken for the root repo
	lacks(t, s.pit(root, "status"), "(pit root)")
}

func TestHelpOption(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	for _, args := range [][]string{{"commit", "--help"}, {"diff", "-h"}, {"push", "--help"}} {
		if out := s.pit(root, args...); !strings.HasPrefix(out, "Usage: pit <command>") {
			t.Errorf("pit %s printed %q", strings.Join(args, " "), out)
		}
	}
	// each's arguments are git's
	out, _ := s.pitEnv(root, nil, "each", "-r", "a", "--", "log", "-h")
	contains(t, out, "usage: git log")
	lacks(t, out, "Usage: pit")
}

func TestEditorFails(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	a := s.path("forge/a")
	s.write(a, "README.md", "first\n")
	s.pit(root, "commit", "-am", "First")
	head := s.git(a, "rev-parse", "HEAD")
	s.write(a, "README.md", "second\n")

	// the editor is left with an error, as with :cq in vim, to call the commit off: the template already holds a message
	want := "the editor 'false' failed (exit status 1); nothing was committed" // GIT_EDITOR=false, see newSandbox
	contains(t, s.pitFails(root, "commit", "--amend", "-a"), want)
	contains(t, s.pitFails(root, "commit", "-a"), want)
	s.git(a, "restore", ".")
	contains(t, s.pitFails(root, "revert", head), want)
	if got := s.git(a, "rev-parse", "HEAD"); got != head || s.exists(root, ".pit/commit-in-progress.json") {
		t.Error("something was committed")
	}
	// with one that succeeds, the message can stay as it is
	if out, err := s.pitEnv(root, []string{"GIT_EDITOR=:"}, "revert", head); err != nil {
		t.Fatalf("revert: %v\n%s", err, out)
	}
	if got := s.git(a, "log", "-1", "--format=%s"); got != `Revert "First"` {
		t.Errorf("last commit in a: %q", got)
	}
}

func TestRevertAlreadyReverted(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	a, b := s.path("forge/a"), s.path("forge/nested/b")
	change := func(content, message string) string {
		t.Helper()
		s.write(a, "README.md", content)
		s.write(b, "README.md", content)
		s.pit(root, "commit", "-am", message)
		return s.git(b, "rev-parse", "HEAD")
	}
	reverted := func(subject string) {
		t.Helper()
		if s.git(b, "log", "-1", "--format=%s") != subject || s.exists(root, ".pit/commit-in-progress.json") ||
			s.exists(a, ".git/REVERT_HEAD") {
			t.Error("the revert wasn't finished")
		}
	}

	// a was reverted with git before: nothing is left to do there
	first := change("first\n", "First")
	s.git(a, "revert", "--no-edit", "HEAD")
	contains(t, s.pit(root, "revert", "--no-edit", first), block("a", "pit: nothing to revert anymore, skipped\n"), block("b (nested/b)", "[main "))
	reverted(`Revert "First"`)

	// a conflicts. git says to finish that with git revert --continue, which makes the commit; the rest is still pit's
	second := change("second\n", "Second")
	s.write(a, "README.md", "third\n")
	s.git(a, "commit", "-qam", "Third")
	s.pitFails(root, "revert", "--no-edit", second)
	s.write(a, "README.md", "resolved\n")
	s.git(a, "add", "README.md")
	s.git(a, "-c", "core.editor=true", "-c", "core.commentChar=#", "revert", "--continue")
	head := s.git(a, "rev-parse", "HEAD")
	contains(t, s.pit(root, "commit", "--continue"), block("a", "pit: "+head[:7]+" reverts it already\n"), block("b (nested/b)", "[main "))
	reverted(`Revert "Second"`)
	if got := s.git(a, "rev-parse", "HEAD"); got != head {
		t.Error("a got another commit")
	}

	// resolved by leaving everything as it is
	fourth := change("fourth\n", "Fourth")
	s.write(a, "README.md", "fifth\n")
	s.git(a, "commit", "-qam", "Fifth")
	s.pitFails(root, "revert", "--no-edit", fourth)
	s.write(a, "README.md", "fifth\n")
	s.git(a, "add", "README.md")
	contains(t, s.pit(root, "commit", "--continue"), block("a", "pit: nothing to revert anymore, skipped\n"), block("b (nested/b)", "[main "))
	reverted(`Revert "Fourth"`)
}

func TestCommitDirtySubmodule(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	a, b := s.path("forge/a"), s.path("forge/nested/b")
	s.git(a, "submodule", "--quiet", "add", s.remote("mod", false), "mod")
	s.git(a, "commit", "-qm", "Add a submodule")
	s.write(a, "mod/README.md", "changed\n")
	s.write(b, "README.md", "changed\n")

	// changed files in a submodule are nothing a could commit or stash, so it takes no part
	contains(t, s.pit(root, "status"), " M a/mod\n")
	contains(t, s.pit(root, "stash"), block("b (nested/b)", "Saved working directory"))
	s.pit(root, "stash", "pop")
	out := s.pit(root, "commit", "-am", "Change b")
	contains(t, out, block("b (nested/b)", "[main "))
	lacks(t, out, "─── a")
	contains(t, s.pitFails(root, "commit", "-am", "Again"), "nothing to commit; in a, only files inside a submodule changed")
	// another commit checked out there is
	s.git(s.path("forge/a/mod"), "commit", "-qam", "Change mod")
	contains(t, s.pit(root, "commit", "-am", "Update mod"), block("a", "[main "))
}

func TestCommitOptionsThatExclude(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	a := s.path("forge/a")
	s.write(a, ".git/hooks/pre-commit", "#!/bin/sh\nexit 1\n")
	if err := os.Chmod(filepath.Join(a, ".git/hooks/pre-commit"), 0o755); err != nil {
		t.Fatal(err)
	}
	s.write(a, "README.md", "changed\n")
	s.write(s.dir, "msg.txt", "From the file\n")

	contains(t, s.pitFails(root, "commit", "-am", "x", "-F", "../msg.txt"), "commit: -m and -F exclude each other")
	contains(t, s.pitFails(root, "revert", "-m", "x", "-F", "../msg.txt", "HEAD"), "revert: -m and -F exclude each other")
	s.pitFails(root, "commit", "-a", "-F", "../msg.txt")
	for _, args := range [][]string{{"--continue", "--no-edit"}, {"--continue", "-m", "x"}, {"--abort", "-n"}} {
		contains(t, s.pitFails(root, append([]string{"commit"}, args...)...), "commit: --continue and --abort take no other options")
	}
	// the hook still fails; -n skips it
	s.pitFails(root, "commit", "--continue")
	contains(t, s.pit(root, "commit", "--continue", "-n"), block("a", "[main "))
	if got := s.git(a, "log", "-1", "--format=%s"); got != "From the file" {
		t.Errorf("last commit in a: %q", got)
	}
}

func TestShowSignature(t *testing.T) {
	keygen, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("ssh-keygen not installed")
	}
	s := newSandbox(t)
	root := s.standard()
	a := s.path("forge/a")
	key := s.path("key")
	if out, err := s.exec(s.dir, "", nil, keygen, "-q", "-t", "ed25519", "-N", "", "-f", key); err != nil {
		t.Fatalf("ssh-keygen: %v\n%s", err, out)
	}
	s.write(s.dir, "signers", "pit@example.com "+s.read(s.dir, "key.pub"))
	for _, kv := range [][2]string{{"gpg.format", "ssh"}, {"user.signingKey", filepath.ToSlash(key) + ".pub"},
		{"gpg.ssh.allowedSignersFile", filepath.ToSlash(s.path("signers"))}, {"commit.gpgSign", "true"}, {"tag.gpgSign", "true"},
		{"log.showSignature", "true"}} {
		s.git(root, "config", "--global", kv[0], kv[1])
	}
	s.write(a, "README.md", "changed\n")
	s.write(root, "notes.md", "changed\n")
	s.pit(root, "commit", "-am", "Signed")

	// git then adds how the signature was verified to each commit it shows, but pit still reads it, and shows a pit commit as always
	head := s.git(a, "-c", "log.showSignature=false", "rev-parse", "--short", "HEAD")
	contains(t, s.pit(root, "log", "--oneline", "-1"), "Signed  [a "+head+", (pit root) ")
	out := s.pit(root, "show", head)
	contains(t, out, "    Signed\n\ndiff --git a/a/README.md b/a/README.md\n")
	lacks(t, out, "ignature")
	contains(t, s.pit(root, "push", "-n"), block("a", "main -> origin/main\n  "+head+" Signed\n\n"))
	s.write(a, "README.md", "amended\n")
	s.pit(root, "commit", "--amend", "-a", "--no-edit")
	if got := s.git(a, "-c", "log.showSignature=false", "log", "-1", "--format=%B"); got != "Signed" {
		t.Errorf("message after --amend --no-edit: %q", got)
	}
	// tag.gpgSign would have git ask for the message of a signed tag; pit's tags are lightweight
	s.pit(root, "tag", "-r", "a", "v1.0.0")
	if got := s.git(a, "cat-file", "-t", "v1.0.0"); got != "commit" {
		t.Errorf("v1.0.0 is a %s", got)
	}
}

func TestReftable(t *testing.T) {
	s := newSandbox(t)
	if _, err := s.exec(s.dir, "", nil, "git", "init", "-q", "--ref-format=reftable", "probe"); err != nil {
		t.Skip("this git has no reftables")
	}
	s.git(s.dir, "config", "--global", "init.defaultRefFormat", "reftable")
	root := s.standard()
	a := s.path("forge/a")
	s.git(a, "switch", "-q", "-c", "side")
	s.write(a, "README.md", "side\n")
	s.git(a, "commit", "-qam", "Side")
	s.git(a, "switch", "-q", "main")
	s.write(a, "README.md", "main\n")
	s.git(a, "commit", "-qam", "Main")

	// CHERRY_PICK_HEAD and REVERT_HEAD aren't files there
	if _, err := s.exec(a, "", nil, "git", "cherry-pick", "side"); err == nil {
		t.Fatal("cherry-pick didn't stop")
	}
	contains(t, s.pit(root, "status"), block("a", "main  ↑1  (cherry-picking)\n"))
	s.write(a, "README.md", "resolved\n")
	s.git(a, "add", "README.md")
	contains(t, s.pitFails(root, "commit", "-m", "Not this"), "a: is in the middle of cherry-picking")
	s.git(a, "cherry-pick", "--abort")
	s.git(a, "revert", "--no-commit", "HEAD")
	contains(t, s.pit(root, "status"), block("a", "main  ↑1  (reverting)\n"))
}

func TestOriginSpellings(t *testing.T) {
	s := newSandbox(t)
	s.remote("a", false)
	s.remote("b", false)
	root := s.root(true, ext{"a", "short:a.git", "a"}, ext{"b", "../remotes/b.git", "b"})
	s.git(root, "config", "--global", "url."+fileURL(s.path("remotes"))+"/.insteadOf", "short:")
	s.git(root, "config", "--global", "clone.defaultRemoteName", "upstream")

	// however the URL is written, and whatever git calls the remote of a clone, a clone made by sync has the configured origin
	s.pit(root, "sync")
	contains(t, s.pit(root, "sync"), "all 2 externals already cloned")
	contains(t, s.pit(root, "refreset", "-y"), "all 2 externals already like a fresh checkout")
	s.git(s.path("forge/b"), "remote", "set-url", "origin", fileURL(s.path("remotes/b.git")))
	contains(t, s.pit(root, "sync"), "all 2 externals already cloned")
	s.git(s.path("forge/b"), "remote", "set-url", "origin", "short:a.git")
	contains(t, s.pit(root, "sync"),
		block("b", "pit: warning: origin is "+fileURL(s.path("remotes"))+"/a.git, but ../remotes/b.git is configured"))
}

func TestReorderedExternals(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	s.config(root, ext{"b", fileURL(s.path("remotes/b.git")), "nested/b"}, ext{"a", fileURL(s.path("remotes/a.git")), "a"})
	if out := s.pit(root, "add", "-A"); out != "" { // .gitignore still lists them all
		t.Errorf("add -A printed %q", out)
	}
	contains(t, s.pit(root, "sync"), "updated .gitignore")
}

func TestLogGroupsAlike(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	a, b := s.path("forge/a"), s.path("forge/nested/b")
	now := time.Now().Unix()
	commit := func(dir string, at int64) string {
		t.Helper()
		if out, err := s.exec(dir, "", []string{"GIT_COMMITTER_DATE=@" + strconv.FormatInt(at, 10) + " +0000"}, "git", "commit", "-q",
			"--allow-empty", "-m", "WIP"); err != nil {
			t.Fatalf("git commit: %v\n%s", err, out)
		}
		return s.git(dir, "rev-parse", "--short", "HEAD")
	}
	// a and b together, then a again with the same message
	first, inB := commit(a, now+100), commit(b, now+100)
	for i := int64(1); i <= 30; i++ {
		commit(a, now+100+i)
	}
	last := commit(a, now+220)

	// which commits belong together doesn't depend on how many are shown
	if got := s.pit(root, "log", "--oneline", "-1"); !strings.HasSuffix(got, "  WIP  [a "+last+"]\n") {
		t.Errorf("log -1 = %q, want a's last commit alone", got)
	}
	contains(t, s.pit(root, "log", "--oneline", "-n", "32"), "  WIP  [a "+first+", b "+inB+"]\n")
	contains(t, s.pit(root, "show", "--stat", last), "commit a "+last+"\n")
}

func TestLatestTag(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	a := s.path("forge/a")
	for _, tag := range []string{"v1.0.0", "v1.9.0", "v1.10.0-rc1", "v1.10.0"} {
		s.git(a, "tag", tag)
	}
	// lightweight tags have no date, so of several on one commit, the highest version is the latest
	contains(t, s.pit(root, "tag"), block("a", "v1.10.0\n"))
	// an annotated one has, and git describe goes by that
	s.git(a, "tag", "-a", "-m", "Out", "v1.3.0")
	contains(t, s.pit(root, "tag"), block("a", "v1.3.0\n"))
}

func TestClosedOutput(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// as in pit each -- version | head -0: nobody reads what pit prints. Outside of Windows, that brings a SIGPIPE, which must not end pit
	// on the spot, with its lock left behind
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
	cmd := exec.Command(exe, "each", "--", "version")
	cmd.Dir, cmd.Env, cmd.Stdout = root, s.env, w
	err = cmd.Run()
	w.Close()
	if s.exists(root, ".pit/lock") {
		t.Errorf("pit left its lock behind (%v)", err)
	}
}

func TestEachPassesNoPager(t *testing.T) {
	s := newSandbox(t)
	root := s.standard()
	s.git(root, "config", "--global", "alias.pager", "!echo pager=$GIT_PAGER")
	// for each, --no-pager is git's: git pages there by itself
	contains(t, s.pit(root, "each", "-r", "a", "--no-pager", "pager"), block("a", "pager=cat\n"))
	contains(t, s.pit(root, "--no-pager", "each", "-r", "a", "pager"), block("a", "pager=\n"))
}
