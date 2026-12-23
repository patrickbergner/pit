package workspace

import (
	"fmt"
	"os"
	"regexp"
	"strings"
)

// Git reads a path on its command line as a pathspec, which can be a pattern or leave files out. pit applies them as if all its repos were
// one: a pattern reaches into the externals below, too, where what is left of it goes to git.

// IsPattern reports whether git would take a path given on the command line for a pattern: it has wildcards, and no such file is there.
func (w *Workspace) IsPattern(p string) bool {
	if !strings.ContainsAny(p, "*?[") {
		return false
	}
	_, err := os.Lstat(w.Abs(p))
	return err != nil
}

// Exclusion takes a pathspec that leaves files out, ":!<path>", ":^<path>" or ":(exclude)<path>", apart and returns its path; any other
// path it returns as it is. Git's other pathspec magic is an error, as it is about one repo, such as ":/", its top directory.
func Exclusion(p string) (path string, excludes bool, err error) {
	switch {
	case !strings.HasPrefix(p, ":"):
		return p, false, nil
	case strings.HasPrefix(p, ":(exclude)"):
		return strings.TrimPrefix(p, ":(exclude)"), true, nil
	case (strings.HasPrefix(p, ":!") || strings.HasPrefix(p, ":^")) && !strings.ContainsAny(p[2:min(3, len(p))], "/!^"):
		return strings.TrimPrefix(p[2:], ":"), true, nil
	}
	return "", false, fmt.Errorf("%s: of git's pathspec magic, pit knows only \":!<path>\", which leaves files out "+
		"(a file with that name is ./%s)", p, p)
}

// within returns what is left of pattern for the files in the directory dir: patterns that match a path in there exactly when pattern
// matches dir/ followed by that path. There can be several, as "a*/x" leaves both "x" and "*/x" for dir a, and there are none if pattern
// matches nothing in dir. As in git's pathspecs, "*" and "?" match a "/" too.
func within(pattern, dir string) []string {
	var rest []string
	seen := map[[2]int]bool{} // what was looked at already, by the lengths of p and s
	var match func(p, s string)
	match = func(p, s string) {
		at := [2]int{len(p), len(s)}
		if p == "" || seen[at] {
			return
		}
		seen[at] = true
		switch {
		case s == "":
			rest = append(rest, p)
		case p[0] == '*':
			match(p, s[1:])                    // takes a character, and goes on
			match(strings.TrimLeft(p, "*"), s) // or is done
		default:
			if n := matchOne(p, s[0]); n > 0 {
				match(p[n:], s[1:])
			}
		}
	}
	match(pattern, dir+"/")
	return rest
}

// bracket matches a bracket expression, such as [a-z] or [!0-9], at the start of a pattern.
var bracket = regexp.MustCompile(`^\[[!^]?\]?(?:\[:[a-z]+:\]|\\.|[^\]\\])*\]`)

// matchOne matches the first element of pattern, which isn't a "*", with the character c and returns its length; 0 if it doesn't match.
func matchOne(pattern string, c byte) int {
	switch pattern[0] {
	case '?':
		return 1
	case '[':
		expr := bracket.FindString(pattern)
		// a character class in Go's syntax, too, but for the negation
		class, err := regexp.Compile("^" + strings.Replace(expr, "[!", "[^", 1) + "$")
		if expr == "" || err != nil || !class.MatchString(string(rune(c))) {
			return 0
		}
		return len(expr)
	case '\\':
		if len(pattern) > 1 && pattern[1] == c {
			return 2
		}
		return 0
	}
	if pattern[0] == c {
		return 1
	}
	return 0
}
