package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/patrickbergner/pit/internal/workspace"
)

func TestParseArgs(t *testing.T) {
	commit := spec{bools: []string{"a|all", "amend"}, values: []string{"m|message"}, noPaths: true}
	p, err := parseArgs("commit", []string{"-am", "msg", "--message=two", "-r", "x", "--repo=y", "--amend", "-g", "g1", "--group=g2"}, commit)
	if err != nil {
		t.Fatal(err)
	}
	if !p.on("all") || !p.on("amend") || !slices.Equal(p.vals["message"], []string{"msg", "two"}) || !slices.Equal(p.repos, []string{"x", "y"}) ||
		!slices.Equal(p.groups, []string{"g1", "g2"}) {
		t.Errorf("parsed = %+v", p)
	}
	p, err = parseArgs("commit", []string{"-mvalue"}, commit)
	if err != nil || p.last("message") != "value" {
		t.Errorf("-mvalue: %+v, %v", p, err)
	}
	for _, bad := range [][]string{{"--nope"}, {"-x"}, {"-m"}, {"path"}} {
		if _, err := parseArgs("commit", bad, commit); err == nil {
			t.Errorf("parseArgs(%q) succeeded", bad)
		}
	}

	// passthrough: unknown options go to git, paths stay paths, "--" ends options
	diff := spec{passthrough: true}
	p, err = parseArgs("diff", []string{"--staged", "-U5", "-r", "a", "x.go", "--", "-weird"}, diff)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(p.opts, []string{"--staged", "-U5"}) || !slices.Equal(p.paths, []string{"x.go", "-weird"}) || !slices.Equal(p.repos, []string{"a"}) {
		t.Errorf("diff parsed = %+v", p)
	}

	// bundles are taken apart where git's flags are known, so that pit's options in them count, up to one that may have a value
	push := spec{bools: []string{"n|dry-run", "y|yes"}, values: []string{"m|message"}, passthrough: true, flags: "fuv"}
	p, err = parseArgs("push", []string{"-nfy", "-vo", "-U5n", "-um", "msg", "-fmx", "--dry", "--mess=y", "--force"}, push)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"-f", "-v", "-o", "-U5n", "-u", "-f", "--force"}; !p.on("dry-run") || !p.on("yes") || !slices.Equal(p.opts, want) ||
		!slices.Equal(p.vals["message"], []string{"msg", "x", "y"}) {
		t.Errorf("push parsed = %+v", p)
	}
	if !slices.Equal(p.paths, nil) || !slices.Equal(p.named, nil) {
		t.Errorf("push paths = %q, %q", p.paths, p.named)
	}
	p, err = parseArgs("log", []string{"a", "--", "b", "-c"}, diff)
	if err != nil || !slices.Equal(p.paths, []string{"a", "b", "-c"}) || !slices.Equal(p.named, []string{"a"}) {
		t.Errorf("log parsed = %+v, %v", p, err)
	}

	// gitArgs: positionals stay in order with the options
	pull := spec{passthrough: true, gitArgs: true}
	p, err = parseArgs("pull", []string{"-X", "theirs", "--rebase", "origin"}, pull)
	if err != nil || !slices.Equal(p.opts, []string{"-X", "theirs", "--rebase", "origin"}) {
		t.Errorf("pull parsed = %+v, %v", p, err)
	}
}

func TestHasOpt(t *testing.T) {
	for _, tc := range []struct {
		opt  string
		want bool
	}{
		{"--tags", true}, {"--tag", true}, {"--t", true}, {"--tags=x", true}, {"-t", true},
		{"--tagsx", false}, {"--", false}, {"-", false}, {"-tx", false}, {"--no-tags", false}, {"tags", false},
	} {
		if got := hasOpt([]string{"--other", tc.opt}, "--tags", "-t"); got != tc.want {
			t.Errorf("hasOpt(%q) = %v", tc.opt, got)
		}
	}
}

func TestForcing(t *testing.T) {
	for _, tc := range []struct {
		opts []string
		want int
	}{
		{nil, noForce},
		{[]string{"--atomic"}, noForce},
		{[]string{"-f"}, forceAny},
		{[]string{"--force"}, forceAny},
		{[]string{"--force", "--no-force"}, noForce},
		{[]string{"--force-with-lease"}, forceOwn},
		{[]string{"--force-with-lease=main"}, forceOwn},
		{[]string{"--force-with-lease=main:1a2b3c4"}, forceAny}, // git compares with that
		{[]string{"--force-with-lease", "--no-force-with-lease"}, noForce},
		{[]string{"--force-with-lease", "--force"}, forceAny},
		{[]string{"--force-if-includes"}, noForce}, // nothing by itself, as in git
	} {
		if got := forcing(tc.opts); got != tc.want {
			t.Errorf("forcing(%q) = %d, want %d", tc.opts, got, tc.want)
		}
	}
}

func TestPullSource(t *testing.T) {
	for _, tc := range []struct{ args, want string }{
		{"", ""}, {"--rebase", ""}, {"origin", "origin"}, {"--rebase origin main", "origin main"}, {"-X theirs", ""}, {"-Xtheirs", ""},
		{"-X theirs origin", "origin"}, {"--strategy-option theirs", ""}, {"origin --strategy-option=theirs x", "origin x"}, {"-s ort -q", ""},
		{"--depth 1", ""}, {"--", ""}, {"-q -- origin main", "origin main"},
	} {
		if got := strings.Join(pullSource(strings.Fields(tc.args)), " "); got != tc.want {
			t.Errorf("pullSource(%s) = %q, want %q", tc.args, got, tc.want)
		}
	}
}

func TestNormalizeURL(t *testing.T) {
	same := [][]string{
		{"https://github.com/you/repo.git", "https://github.com/you/repo", "ssh://git@github.com/you/repo.git", "git@github.com:you/repo",
			"HTTPS://GitHub.com/you/repo/", "https://me:token@github.com:443/you/repo", "ssh://git@github.com:22/you/repo", "git@github.com:/you/repo"},
		{"file:///C:/x/repo.git", "file:///c:/x/repo", "C:/x/repo.git", `C:\x\repo`, "C:/x/y/../repo"},
		{"/srv/git/repo.git", "file:///srv/git/repo.git", "/srv/git/other/../repo/"},
		{"//server/share/repo.git", `\\server\share\repo.git`, "file://server/share/repo.git"},
	}
	for _, group := range same {
		for _, u := range group {
			if normalizeURL(u) != normalizeURL(group[0]) {
				t.Errorf("normalizeURL(%s) = %s, want %s", u, normalizeURL(u), normalizeURL(group[0]))
			}
		}
	}
	for _, u := range []string{"https://github.com/you/other", "https://github.com:8443/you/repo", "ssh://git@github.com:443/you/repo",
		"https://github.com/you", "file:///github.com/you/other"} {
		if normalizeURL("https://github.com/you/repo") == normalizeURL(u) {
			t.Errorf("https://github.com/you/repo and %s compare equal", u)
		}
	}
}

func TestSameURL(t *testing.T) {
	root, _ := filepath.Abs("root")
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		// a relative path starts at the root, where pit clones; git makes it absolute
		{"../remotes/a.git", filepath.Join(root, "..", "remotes", "a.git"), true},
		{"../remotes/a.git", root + "/../remotes/a.git", true},
		{"../remotes/a.git", "../remotes/b.git", false},
		{"remotes/a.git", "../remotes/a.git", false},
		{"git@github.com:you/a.git", "https://github.com/you/a", true},
		{"git@github.com:you/a.git", "github.com/you/a.git", false}, // the latter is a path
	} {
		if got := sameURL(root, tc.a, tc.b); got != tc.want {
			t.Errorf("sameURL(%s, %s) = %v", tc.a, tc.b, got)
		}
	}
}

func TestGroupLog(t *testing.T) {
	a, b, c := &workspace.Repo{Name: "a"}, &workspace.Repo{Name: "b"}, &workspace.Repo{Name: "c"}
	t0 := time.Unix(1_000_000, 0)
	commit := func(r *workspace.Repo, secs int, msg string) logCommit {
		return logCommit{repo: r, short: r.Name + msg, committed: t0.Add(time.Duration(secs) * time.Second), email: "me", message: msg}
	}
	merged := []logCommit{
		commit(a, 100, "X"),
		commit(b, 100, "Y"), // same second, but another message
		commit(c, 99, "X"),  // joins a's X despite b's commit in between
		commit(a, 90, "X"),  // same repo: a new entry
		commit(b, -1000, "X"),
	}
	entries := groupLog(merged, 10, []*workspace.Repo{a, b, c})
	var got []string
	for _, e := range entries {
		got = append(got, e.repoList())
	}
	// b's old X is too far from both earlier X entries to join them
	want := []string{"a aX, c cX", "b bY", "a aX", "b bX"}
	if !slices.Equal(got, want) {
		t.Errorf("groups = %q, want %q", got, want)
	}
	if n := len(groupLog(merged, 2, []*workspace.Repo{a, b, c})); n != 2 {
		t.Errorf("count 2 gave %d entries", n)
	}
	// a message used again in b shortly afterwards doesn't take the place of b's commit made together with a's
	again := []logCommit{commit(b, 220, "W"), commit(a, 100, "W"), commit(b, 100, "W")}
	got = nil
	for _, e := range groupLog(again, 10, []*workspace.Repo{a, b, c}) {
		got = append(got, e.repoList())
	}
	if want := []string{"b bW", "a aW, b bW"}; !slices.Equal(got, want) {
		t.Errorf("groups = %q, want %q", got, want)
	}
	// a clock that was wrong: a's log has a later commit below an earlier one, too far from b's to be made together with it
	skewed := []logCommit{commit(b, 100, "S"), commit(a, 90, "T"), commit(a, 5000, "S")}
	got = nil
	for _, e := range groupLog(skewed, 10, []*workspace.Repo{a, b, c}) {
		got = append(got, e.repoList())
	}
	if want := []string{"b bS", "a aT", "a aS"}; !slices.Equal(got, want) {
		t.Errorf("groups = %q, want %q", got, want)
	}
	// within an entry, repos follow the workspace order, not the merge order
	if got := groupLog(merged, 1, []*workspace.Repo{c, b, a})[0].repoList(); got != "c cX, a aX" {
		t.Errorf("entry in workspace order c, b, a = %q", got)
	}
}

func TestColorOptions(t *testing.T) {
	rest, color, err := colorOptions([]string{"--no-color", "status", "--color=always", "-r", "a", "--", "--no-color"})
	if err != nil || color != "always" || !slices.Equal(rest, []string{"status", "-r", "a", "--", "--no-color"}) {
		t.Errorf("colorOptions = %q, %q, %v", rest, color, err)
	}
	if _, color, _ := colorOptions([]string{"diff", "--color"}); color != "always" {
		t.Errorf("--color = %q", color)
	}
	if _, color, _ := colorOptions([]string{"diff"}); color != "" {
		t.Errorf("no option = %q", color)
	}
	if _, _, err := colorOptions([]string{"--color=sometimes"}); err == nil {
		t.Error("--color=sometimes accepted")
	}
}

func TestPushArgs(t *testing.T) {
	opts := []string{"--force-with-lease"}
	for _, tc := range []struct {
		step pushStep
		want []string
	}{
		// by full names, as a tag may be called the same
		{pushStep{branch: "x", dest: "origin/x", setUp: true, remote: "origin", ref: "refs/heads/x"},
			[]string{"push", "-u", "origin", "refs/heads/x:refs/heads/x", "--force-with-lease"}},
		// the branch to its upstream branch by name, not as push.default would have it
		{pushStep{branch: "main", dest: "up/master", remote: "up", ref: "refs/heads/master"},
			[]string{"push", "up", "refs/heads/main:refs/heads/master", "--force-with-lease"}},
		// with tags: one atomic push, the branch to its upstream branch by name
		{pushStep{branch: "main", dest: "up/master", remote: "up", ref: "refs/heads/master", tags: []string{"v1"}},
			[]string{"push", "--atomic", "up", "refs/heads/main:refs/heads/master", "refs/tags/v1", "--force-with-lease"}},
		{pushStep{branch: "x", dest: "origin/x", setUp: true, remote: "origin", ref: "refs/heads/x", tags: []string{"v1"}},
			[]string{"push", "--atomic", "-u", "origin", "refs/heads/x:refs/heads/x", "refs/tags/v1", "--force-with-lease"}},
		// only tags
		{pushStep{branch: "main", remote: "origin", tags: []string{"v1", "v2"}}, []string{"push", "origin", "refs/tags/v1", "refs/tags/v2", "--force-with-lease"}},
	} {
		if got := tc.step.args(opts); !slices.Equal(got, tc.want) {
			t.Errorf("args(%+v) = %q, want %q", tc.step, got, tc.want)
		}
	}
	st := pushStep{branch: "main", dest: "origin/main", commits: []string{"a x"}, remote: "origin", tags: []string{"v1"}}
	if got := st.what(); got != "main -> origin/main, 1 commit, tag v1" {
		t.Errorf("what = %q", got)
	}
	st = pushStep{branch: "main", remote: "origin", tags: []string{"v1", "v2"}}
	if got := st.what(); got != "tags v1, v2 -> origin" {
		t.Errorf("what = %q", got)
	}
	// a forced push tells what the remote loses
	st = pushStep{branch: "main", dest: "origin/main", commits: []string{"a x"}, drops: []string{"b y", "c z"}}
	if got := st.what(); got != "main -> origin/main, 1 commit, drops 2 commits there" {
		t.Errorf("what = %q", got)
	}
	st.commits = nil
	if got := st.what(); got != "main -> origin/main, drops 2 commits there" {
		t.Errorf("what = %q", got)
	}
}

func TestParentsFirst(t *testing.T) {
	names := func(rs []*workspace.Repo) []string {
		var n []string
		for _, r := range rs {
			n = append(n, r.Name)
		}
		return n
	}
	a := &workspace.Repo{Name: "a"}
	b := &workspace.Repo{Name: "b", Parent: a}
	c := &workspace.Repo{Name: "c", Parent: b}
	x := &workspace.Repo{Name: "x"}
	z := &workspace.Repo{Name: "z"}
	for _, tc := range []struct {
		in   []*workspace.Repo
		want []string
	}{
		{[]*workspace.Repo{a, b, z}, []string{"a", "b", "z"}},         // config order where it works
		{[]*workspace.Repo{a, z, b}, []string{"a", "z", "b"}},         // nested externals aren't moved up
		{[]*workspace.Repo{b, x, a, z}, []string{"x", "a", "b", "z"}}, // b right after a
		{[]*workspace.Repo{c, b, x, a}, []string{"x", "a", "b", "c"}}, // deeper nesting, in turn
		{[]*workspace.Repo{c, x, a}, []string{"x", "a", "c"}},         // b not selected: c still after a
		{[]*workspace.Repo{c, x}, []string{"c", "x"}},                 // parents not selected: no constraint
	} {
		if got := names(parentsFirst(tc.in)); !slices.Equal(got, tc.want) {
			t.Errorf("parentsFirst(%v) = %v, want %v", names(tc.in), got, tc.want)
		}
	}
}

func TestCompletions(t *testing.T) {
	names, groups := []string{"a", "b", "."}, []string{"libs", "go"}
	for _, c := range []struct {
		cur    string
		before []string
		want   []string
	}{
		{"st", nil, []string{"stash", "status"}},
		{"--no-c", nil, []string{"--no-color"}},
		{"", []string{"status", "-r"}, []string{".", "a", "b"}},
		{"l", []string{"log", "--group"}, []string{"libs"}},
		{"", []string{"log", "-g"}, []string{"go", "libs"}},
		{"libs,", []string{"log", "-g"}, []string{"libs,go"}},
		{"libs,!g", []string{"log", "-g"}, []string{"libs,!go"}},
		{"!l", []string{"log", "-g"}, []string{"!libs"}},
		{"--a", []string{"commit"}, []string{"--abort", "--all", "--amend"}},
		{"", []string{"stash"}, []string{"apply", "drop", "list", "pop", "push"}},
		{"", []string{"completion"}, []string{"bash", "powershell"}},
		{"--no-p", []string{"log"}, []string{"--no-pager"}},
		{"--no-p", []string{"status"}, nil},
		{"", []string{"add"}, nil}, // file names, from the shell
		{"x", []string{"each", "--"}, nil},
	} {
		if got := completions(c.cur, c.before, names, groups); !slices.Equal(got, c.want) {
			t.Errorf("completions(%q, %q) = %q, want %q", c.cur, c.before, got, c.want)
		}
	}
	for name := range commands {
		if _, ok := commandOptions[name]; !ok {
			t.Errorf("commandOptions lacks %s", name)
		}
	}
}

func TestMiddleEllipsis(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"short", "short"},
		{"0123456789", "0123456789"},
		{"0123456789abc", "01234…9abc"},
		{"äääääöööööü", "äääää…öööü"},
	} {
		if got := middleEllipsis(c.in, 10); got != c.want {
			t.Errorf("middleEllipsis(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
