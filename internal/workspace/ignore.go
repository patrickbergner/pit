package workspace

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/patrickbergner/pit/internal/config"
)

// The markers of the block pit maintains in an ignore file.
const (
	IgnoreBegin = "# >>> pit externals - managed by pit, do not edit"
	IgnoreEnd   = "# <<< pit externals"
)

// IgnoreBlock is the block in an ignore file that keeps the externals out of the repo containing them: in the root repo's .gitignore, and
// in the .git/info/exclude of an external, for the externals inside it. The root repo's is versioned and works in every clone of it; an
// external's is local to the clone and leaves the external's history alone.
type IgnoreBlock struct {
	Repo    *Repo    // the repo whose ignore file it is
	File    string   // absolute
	Paths   []string // the directories it keeps out, relative to the repo's top directory
	Entries []string // the lines the block should have, one per path; none means there should be no block
}

// IgnoreBlocks returns the ignore blocks of the cloned externals and of the root repo, if the root is a git repo, in workspace order. A
// cloned external without externals inside gets one too, without entries, so a block left over from earlier is noticed and removed.
func (w *Workspace) IgnoreBlocks() []IgnoreBlock {
	var blocks []IgnoreBlock
	for _, r := range w.Cloned() {
		blocks = append(blocks, w.IgnoreBlock(r))
	}
	return blocks
}

// IgnoreBlock returns the ignore block of repo c. The root repo's lists pit's state directory and the externals directly below the root,
// an external's the externals directly inside it, each anchored to the repo's top directory. Externals further inside are kept out by the
// block of the external holding them. Worktrees of one repository share their info/exclude, so its block is for all of them.
func (w *Workspace) IgnoreBlock(c *Repo) IgnoreBlock {
	b := IgnoreBlock{Repo: c}
	sharing := []*Repo{c}
	if c.IsRoot() {
		b.File = filepath.Join(w.Root, ".gitignore")
		b.Paths = []string{config.StateDir}
	} else {
		b.File = filepath.Join(c.CommonDir(), "info", "exclude")
		sharing = w.Worktrees(c)
	}
	for _, o := range sharing {
		if o.IsRoot() != c.IsRoot() {
			continue // the root repo's block is in its .gitignore
		}
		for _, r := range w.Inside(o) {
			if p := r.PathIn(o); !slices.Contains(b.Paths, p) {
				b.Paths = append(b.Paths, p)
			}
		}
	}
	for _, p := range b.Paths {
		b.Entries = append(b.Entries, ignorePattern(p))
	}
	return b
}

// Name is how messages name the block's file: ".gitignore", or ".git/info/exclude" (an absolute path if it's not below the repo's
// directory, as for a linked worktree).
func (b IgnoreBlock) Name() string {
	rel, err := filepath.Rel(b.Repo.Dir, b.File)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return b.File
	}
	return filepath.ToSlash(rel)
}

// Read returns the content of the block's file ("" if it doesn't exist).
func (b IgnoreBlock) Read() (string, error) {
	data, err := os.ReadFile(b.File)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return string(data), err
}

// UpToDate reports whether the file has the block with exactly the entries, in whatever order, or, if there are none, has no block.
func (b IgnoreBlock) UpToDate() bool {
	content, err := b.Read()
	if err != nil {
		return false
	}
	current, found := ParseIgnoreBlock(content)
	if len(b.Entries) == 0 {
		return !found
	}
	return found && slices.Equal(slices.Sorted(slices.Values(current)), slices.Sorted(slices.Values(b.Entries)))
}

// ignorePattern matches exactly the directory p (relative to the repo's top directory) and nothing else. The leading and trailing slash
// keep '#', '!' and trailing spaces from having their special meaning; glob characters are escaped.
func ignorePattern(p string) string {
	var b strings.Builder
	b.WriteByte('/')
	for _, c := range p {
		if strings.ContainsRune(`\*?[`, c) {
			b.WriteByte('\\')
		}
		b.WriteRune(c)
	}
	b.WriteByte('/')
	return b.String()
}

// isIgnoreEntry reports whether a line looks like one ignorePattern wrote. pit writes nothing else into the block; any other line in there
// is someone's own.
func isIgnoreEntry(line string) bool {
	return len(line) >= 2 && line[0] == '/' && line[len(line)-1] == '/'
}

// blockEnd returns the index after the managed block that starts at lines[begin]: after its end marker or, if that is missing, before the
// first line that isn't an entry, as what follows a damaged block isn't pit's to rewrite.
func blockEnd(lines []string, begin int) int {
	for i := begin + 1; i < len(lines) && lines[i] != IgnoreBegin; i++ {
		if lines[i] == IgnoreEnd {
			return i + 1
		}
	}
	end := begin + 1
	for end < len(lines) && isIgnoreEntry(lines[end]) {
		end++
	}
	return end
}

// ParseIgnoreBlock returns the entries of the managed block in an ignore file.
func ParseIgnoreBlock(content string) (entries []string, found bool) {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		if lines[i] != IgnoreBegin {
			continue
		}
		found = true
		end := blockEnd(lines, i)
		for _, l := range lines[i+1 : end] {
			if isIgnoreEntry(l) {
				entries = append(entries, l)
			}
		}
		i = end - 1
	}
	return entries, found
}

// UpdateIgnoreBlock returns content with the managed block replaced by entries, or appended if there is none. Without entries, the block
// is removed instead, together with the empty line that set it apart if it was at the end. The rest of the file and its line endings are
// kept, as are lines of someone's own in the block, which move below it.
func UpdateIgnoreBlock(content string, entries []string) string {
	nl := "\n"
	if strings.Contains(content, "\r\n") {
		nl = "\r\n"
	}
	block := ""
	if len(entries) > 0 {
		block = IgnoreBegin + nl + strings.Join(entries, nl) + nl + IgnoreEnd + nl
	}

	lines := strings.SplitAfter(content, "\n")
	bare := make([]string, len(lines)) // without their line ends
	for i, l := range lines {
		bare[i] = strings.TrimRight(l, "\r\n")
	}
	var out strings.Builder
	replaced := false
	for i := 0; i < len(lines); i++ {
		switch bare[i] {
		case IgnoreBegin:
			if !replaced {
				out.WriteString(block)
				replaced = true
			}
			end := blockEnd(bare, i)
			for j := i + 1; j < end; j++ {
				if !isIgnoreEntry(bare[j]) && bare[j] != IgnoreEnd {
					out.WriteString(lines[j])
				}
			}
			i = end - 1
		case IgnoreEnd: // left over from a block that was cut short
		default:
			out.WriteString(lines[i])
		}
	}
	s := out.String()
	if block == "" {
		if replaced && strings.HasSuffix(s, nl+nl) {
			s = strings.TrimSuffix(s, nl)
		}
		return s
	}
	if replaced {
		return s
	}
	if s != "" && !strings.HasSuffix(s, "\n") {
		s += nl
	}
	if s != "" {
		s += nl
	}
	return s + block
}
