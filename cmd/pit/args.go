package main

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/patrickbergner/pit/internal/git"
	"github.com/patrickbergner/pit/internal/workspace"
)

// spec describes a command's options. Every command accepts -r/--repo and -g/--group.
type spec struct {
	bools       []string // e.g. "a|all"
	values      []string // e.g. "m|message"
	passthrough bool     // unknown options are handed to git instead of rejected
	flags       string   // the letters of git's short options without a value: a bundle, as in -nf, is taken apart so that pit sees each
	noPaths     bool     // no positional arguments
	gitArgs     bool     // positional arguments are git's too (remotes, refspecs) and stay in order with the options
}

type parsed struct {
	bools  map[string]bool     // by long name (or short, if there is none)
	vals   map[string][]string // ditto
	repos  []string            // -r
	groups []string            // -g
	opts   []string            // options for git
	paths  []string
	named  []string // those of the paths that came before a "--" (see checkPaths)
}

func (p *parsed) on(name string) bool { return p.bools[name] }

func (p *parsed) last(name string) string {
	if v := p.vals[name]; len(v) > 0 {
		return v[len(v)-1]
	}
	return ""
}

// lookup maps every spelling of an option ("a", "all") to its canonical name.
func lookup(defs []string) map[string]string {
	m := map[string]string{}
	for _, d := range defs {
		names := strings.Split(d, "|")
		canon := names[len(names)-1]
		for _, n := range names {
			m[n] = canon
		}
	}
	return m
}

func parseArgs(cmd string, args []string, s spec) (*parsed, error) {
	bools := lookup(s.bools)
	values := lookup(append([]string{"r|repo", "g|group"}, s.values...))
	p := &parsed{bools: map[string]bool{}, vals: map[string][]string{}}
	setValue := func(name, v string) {
		switch name {
		case "repo":
			p.repos = append(p.repos, v)
		case "group":
			p.groups = append(p.groups, v)
		default:
			p.vals[name] = append(p.vals[name], v)
		}
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		next := func(opt string) (string, error) {
			if i+1 >= len(args) {
				return "", fmt.Errorf("%s: option %s needs a value", cmd, opt)
			}
			i++
			return args[i], nil
		}
		switch {
		case a == "--" && s.gitArgs:
			p.opts = append(p.opts, args[i:]...)
			i = len(args)
		case a == "--":
			p.paths = append(p.paths, args[i+1:]...)
			i = len(args)
		case strings.HasPrefix(a, "--"):
			name, val, hasVal := strings.Cut(a[2:], "=")
			if s.passthrough {
				name = unabbreviated(name, slices.Concat(s.bools, s.values))
			}
			if c, ok := bools[name]; ok && !hasVal {
				p.bools[c] = true
			} else if c, ok := values[name]; ok {
				if !hasVal {
					v, err := next(a)
					if err != nil {
						return nil, err
					}
					val = v
				}
				setValue(c, val)
			} else if s.passthrough {
				p.opts = append(p.opts, a)
			} else {
				return nil, fmt.Errorf("%s: unknown option %s", cmd, a)
			}
		case strings.HasPrefix(a, "-") && len(a) > 1:
			// short options, possibly bundled as in -am "message"
			for j := 1; j < len(a); j++ {
				o := a[j : j+1]
				if c, ok := bools[o]; ok {
					p.bools[c] = true
				} else if c, ok := values[o]; ok {
					val := a[j+1:]
					if val == "" {
						v, err := next("-" + o)
						if err != nil {
							return nil, err
						}
						val = v
					}
					setValue(c, val)
					break
				} else if strings.Contains(s.flags, o) {
					p.opts = append(p.opts, "-"+o)
				} else if s.passthrough { // may have a value, as in -U5
					p.opts = append(p.opts, "-"+a[j:])
					break
				} else {
					return nil, fmt.Errorf("%s: unknown option -%s", cmd, o)
				}
			}
		case s.gitArgs:
			p.opts = append(p.opts, a)
		default:
			p.paths = append(p.paths, a)
			p.named = append(p.named, a)
		}
	}
	if s.noPaths && len(p.paths) > 0 {
		return nil, fmt.Errorf("%s: unexpected argument %q", cmd, p.paths[0])
	}
	return p, nil
}

// unabbreviated returns the long option in defs that name stands for: itself, or the only one that starts with it, as git allows long
// options to be abbreviated; name if there is none.
func unabbreviated(name string, defs []string) string {
	full := name
	for _, d := range defs {
		long := d[strings.LastIndex(d, "|")+1:]
		if long == name {
			return name
		}
		if len(long) > 1 && name != "" && strings.HasPrefix(long, name) {
			if full != name {
				return name // ambiguous
			}
			full = long
		}
	}
	return full
}

// hasOpt reports whether one of the options is among opts: also one with a value ("--stat=80"), or a long one that is abbreviated as git
// allows ("--tag" for "--tags").
func hasOpt(opts []string, options ...string) bool {
	return slices.ContainsFunc(opts, func(o string) bool {
		name, _, _ := strings.Cut(o, "=")
		return slices.ContainsFunc(options, func(option string) bool {
			return name == option || len(name) > 2 && strings.HasPrefix(name, "--") && strings.HasPrefix(option, name)
		})
	})
}

// narrowed reports whether -r or -g select repos.
func (p *parsed) narrowed() bool { return len(p.repos) > 0 || len(p.groups) > 0 }

// selected returns the repos selected with -r and -g (together: the repos matching either), or all cloned repos. A repo named with -r must
// be cloned; a group's members that aren't cloned yet are left out.
func (p *parsed) selected(w *workspace.Workspace) ([]*workspace.Repo, error) {
	if !p.narrowed() {
		return w.Cloned(), nil
	}
	if _, err := w.Named(p.repos); err != nil {
		return nil, err
	}
	matched, err := w.Match(p.repos, p.groups)
	if err != nil {
		return nil, err
	}
	var repos []*workspace.Repo
	for _, r := range matched {
		if r.Cloned() {
			repos = append(repos, r)
		}
	}
	return repos, nil
}

// targets returns the selected repos, narrowed to the ones owning the paths if any are given.
func (p *parsed) targets(w *workspace.Workspace) ([]workspace.Target, error) {
	repos, err := p.selected(w)
	if err != nil || len(p.paths) == 0 {
		return targetsOf(repos), err
	}
	routed, err := w.Route(p.paths)
	if err != nil || !p.narrowed() {
		return routed, err
	}
	return onlyIn(routed, repos)
}

// onlyIn keeps the targets in repos. Paths that none of the repos owns are an error.
func onlyIn(targets []workspace.Target, repos []*workspace.Repo) ([]workspace.Target, error) {
	if len(repos) == 0 {
		return nil, errors.New("none of the selected repos is cloned")
	}
	var in []workspace.Target
	for _, t := range targets {
		if slices.Contains(repos, t.Repo) {
			in = append(in, t)
		}
	}
	if len(in) == 0 {
		return nil, fmt.Errorf("the paths lie outside %s", strings.Join(labels(targetsOf(repos)), ", "))
	}
	return in, nil
}

func targetsOf(repos []*workspace.Repo) []workspace.Target {
	t := make([]workspace.Target, len(repos))
	for i, r := range repos {
		t[i] = workspace.Target{Repo: r}
	}
	return t
}

func labels(targets []workspace.Target) []string {
	l := make([]string, len(targets))
	for i, t := range targets {
		l[i] = t.Repo.Label()
	}
	return l
}

// checkPaths makes sure that the paths given before a "--" are there, on disk or for git: anything else, such as a mistyped name or a
// revision, would quietly match nothing. git insists on that as well. hint is added to the message.
func (p *parsed) checkPaths(w *workspace.Workspace, cmd, hint string) error {
	for _, arg := range p.named {
		path, excludes, err := workspace.Exclusion(arg)
		if err != nil {
			return err
		}
		if excludes || w.IsPattern(path) {
			continue
		}
		if _, err := os.Lstat(w.Abs(path)); err == nil {
			continue
		}
		l, err := w.Locate(path)
		if err != nil {
			return err
		}
		if l.Owner == nil || unknownTo(l.Owner, l.Spec) != nil {
			return fmt.Errorf("%s: %s: no such file or directory%s", cmd, arg, hint)
		}
	}
	return nil
}

// noRevisions is checkPaths' hint for the commands whose git counterparts take revisions, too.
func noRevisions(cmd string) string {
	return "; for a revision, use pit each -- " + cmd + "; a path that is gone goes after \"--\""
}

// unknownTo returns git's error if one of the pathspecs matches no file that the repo knows, in the index or in HEAD.
func unknownTo(r *workspace.Repo, pathspecs ...string) error {
	args := []string{"ls-files", "--error-unmatch"}
	if git.OK(r.Dir, "rev-parse", "-q", "--verify", "HEAD") {
		args = append(args, "--with-tree=HEAD")
	}
	_, err := git.English(r.Dir, append(append(args, "--"), pathspecs...)...)
	return err
}

// pathspecArgs appends "--" and the pathspecs, if any.
func pathspecArgs(args []string, t workspace.Target) []string {
	if specs := t.Args(); len(specs) > 0 {
		return append(append(args, "--"), specs...)
	}
	return args
}
