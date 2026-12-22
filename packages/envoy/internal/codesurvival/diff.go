package codesurvival

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
)

// The statuses of a FileDiff, the words GitHub's files[] entries use.
const (
	StatusAdded    = "added"
	StatusRemoved  = "removed"
	StatusModified = "modified"
	StatusRenamed  = "renamed"
	StatusCopied   = "copied"
)

// Hunk is one run of removed and added lines with no context line inside it. OldStart is the
// 1-based old line the run starts at or, where it removes nothing, the old line it inserts before;
// NewStart is the same in the new file. A hunk of GitHub's three-line context that context lines
// split is several of these, so git's -U0 patch and GitHub's patch of one commit reduce to the
// same hunks.
type Hunk struct {
	OldStart int
	Removed  int
	NewStart int
	Added    int
}

// FileDiff is one file's change. OldPath is "" for a file the change adds and NewPath "" for one
// it deletes; Submodule marks a mode 160000 entry. A mode change alone, a rename with no edit and
// an empty file added have no hunk. A symbolic link is a file whose one line is its target.
type FileDiff struct {
	OldPath   string
	NewPath   string
	Status    string
	Binary    bool
	Submodule bool
	Hunks     []Hunk
}

var (
	diffGitPrefix = []byte("diff --git ")
	hunkPrefix    = []byte("@@")
)

// LogArgs is the git command, its revision range left off, whose output the code-survival job
// splits into the patches ParseDiff reads: each first-parent commit's patch with no context line,
// renames found, and paths as git stores them, each opened by a line of \x01 and the commit's SHA.
// This package's tests read their patches through it too, so what they hold holds for the job.
var LogArgs = []string{"-c", "core.quotePath=false", "log", "--reverse", "--first-parent", "-p", "-U0", "-M",
	"--no-color", "--format=%x01%H"}

// ParseDiff reads every file of one commit's patch: its part of `git log -p -U0 -M`, or the text
// GitHub's diff media type serves for the commit or compare route. It refuses a hunk header it
// cannot read and a hunk whose lines its counts do not hold. No path it answers shares memory with
// text, so a caller can drop text once it has the files. It is a DiffStream fed text's lines.
func ParseDiff(text []byte) ([]FileDiff, error) {
	var stream DiffStream
	// The text after the last newline is no line: a text that ends with one ends there.
	for len(text) > 0 {
		line, rest, _ := bytes.Cut(text, []byte{'\n'})
		if err := stream.Line(line); err != nil {
			return nil, err
		}
		text = rest
	}
	return stream.Files()
}

// DiffStream reads one commit's patch as ParseDiff does, a line at a time, so its caller holds no
// more of the patch than the line it hands over. Its zero value is ready to read a patch.
type DiffStream struct {
	reader diffReader
	lines  int
}

// Line reads the patch's next line, its newline left off. It keeps nothing of line, so the caller
// may reuse line's memory once Line returns. Of a line too long to hold, the caller may hand its
// first part alone: the first byte of a hunk's line tells what the line is, and a header line's
// path or mode is far shorter than any buffer that part fills.
func (s *DiffStream) Line(line []byte) error {
	s.lines++
	if err := s.reader.line(line); err != nil {
		return fmt.Errorf("codesurvival: line %d of the patch: %w", s.lines, err)
	}
	return nil
}

// Files ends the patch and answers its files. The stream reads no line after it.
func (s *DiffStream) Files() ([]FileDiff, error) {
	if err := s.reader.flush(); err != nil {
		return nil, fmt.Errorf("codesurvival: the end of the patch: %w", err)
	}
	return s.reader.files, nil
}

type diffReader struct {
	files    []FileDiff
	open     bool
	inHeader bool
	file     FileDiff
	hunks    hunkReader
}

func (r *diffReader) line(line []byte) error {
	if bytes.HasPrefix(line, diffGitPrefix) {
		if err := r.flush(); err != nil {
			return err
		}
		r.open, r.inHeader = true, true
		r.file = FileDiff{Status: StatusModified}
		r.file.OldPath, r.file.NewPath = gitLinePaths(line[len(diffGitPrefix):])
		return nil
	}
	// Header lines are read only before a file's first hunk, so a removed line whose own text
	// starts "-- " is never read as a --- header.
	switch {
	case !r.open:
		return nil
	case bytes.HasPrefix(line, hunkPrefix):
		r.inHeader = false
		return r.hunks.line(line)
	case !r.inHeader:
		return r.hunks.line(line)
	}
	r.header(line)
	return nil
}

func (r *diffReader) header(line []byte) {
	is := func(prefix string) bool { return bytes.HasPrefix(line, []byte(prefix)) }
	after := func(prefix string) []byte { return line[len(prefix):] }
	switch {
	case is("--- "):
		r.file.OldPath = headerPath(after("--- "))
	case is("+++ "):
		r.file.NewPath = headerPath(after("+++ "))
	case is("rename from "):
		r.file.OldPath, r.file.Status = namePath(after("rename from ")), StatusRenamed
	case is("rename to "):
		r.file.NewPath, r.file.Status = namePath(after("rename to ")), StatusRenamed
	case is("copy from "):
		r.file.OldPath, r.file.Status = namePath(after("copy from ")), StatusCopied
	case is("copy to "):
		r.file.NewPath, r.file.Status = namePath(after("copy to ")), StatusCopied
	case is("Binary files"), is("GIT binary patch"):
		r.file.Binary = true
	case is("new file mode"):
		r.file.Status, r.file.OldPath = StatusAdded, ""
	case is("deleted file mode"):
		r.file.Status, r.file.NewPath = StatusRemoved, ""
	}
	// git writes a submodule's mode on whichever of these lines the change has, and its body is a
	// `Subproject commit` line that is no line of a file.
	if bytes.HasSuffix(line, []byte(" 160000")) && (is("new file mode") || is("deleted file mode") ||
		is("old mode") || is("new mode") || is("index ")) {
		r.file.Submodule = true
	}
}

func (r *diffReader) flush() error {
	if !r.open {
		return nil
	}
	hunks, err := r.hunks.end()
	if err != nil {
		return err
	}
	// The file keeps its hunks at their exact size, and the reader reuses its own buffer for the
	// next file's: a commit of a few hundred thousand files holds no spare capacity in each.
	if len(hunks) > 0 {
		r.file.Hunks = make([]Hunk, len(hunks))
		copy(r.file.Hunks, hunks)
	}
	r.files = append(r.files, r.file)
	r.open, r.hunks = false, hunkReader{hunks: hunks[:0]}
	return nil
}

// hunkReader reads one file's body a line at a time: a run of removed and added lines is a Hunk,
// and a context line ends a run. It counts each hunk's lines against its header's counts.
type hunkReader struct {
	hunks            []Hunk
	started          bool
	oldLine, newLine int
	oldLeft, newLeft int
	run              Hunk
}

func (h *hunkReader) line(line []byte) error {
	if bytes.HasPrefix(line, hunkPrefix) {
		if err := h.whole(); err != nil {
			return err
		}
		h.emit()
		oldStart, oldCount, newStart, newCount, err := hunkHeader(line)
		if err != nil {
			return err
		}
		h.started = true
		h.oldLine, h.oldLeft, h.newLine, h.newLeft = oldStart, oldCount, newStart, newCount
		return nil
	}
	if !h.started {
		return errors.New("a line of a hunk before its header")
	}
	if len(line) > 0 && line[0] == '\\' { // \ No newline at end of file
		return nil
	}
	switch {
	case len(line) > 0 && line[0] == '-':
		if h.oldLeft == 0 {
			return errors.New("a removed line past its hunk's counts")
		}
		h.oldLeft--
		h.begin()
		h.run.Removed++
		h.oldLine++
	case len(line) > 0 && line[0] == '+':
		if h.newLeft == 0 {
			return errors.New("an added line past its hunk's counts")
		}
		h.newLeft--
		h.begin()
		h.run.Added++
		h.newLine++
	case h.oldLeft == 0 && h.newLeft == 0 && len(line) == 0:
		// An empty line after a hunk's last line, before the next header: the end of a file's
		// body, not a line of it.
		h.emit()
	case h.oldLeft == 0 || h.newLeft == 0:
		return errors.New("a context line past its hunk's counts")
	default:
		// A context line, or the bare empty line some writers give a blank context line.
		h.oldLeft--
		h.newLeft--
		h.emit()
		h.oldLine++
		h.newLine++
	}
	return nil
}

func (h *hunkReader) begin() {
	if h.run.Removed == 0 && h.run.Added == 0 {
		h.run.OldStart, h.run.NewStart = h.oldLine, h.newLine
	}
}

func (h *hunkReader) emit() {
	if h.run.Removed > 0 || h.run.Added > 0 {
		h.hunks = append(h.hunks, h.run)
	}
	h.run = Hunk{}
}

func (h *hunkReader) whole() error {
	if h.oldLeft > 0 || h.newLeft > 0 {
		return fmt.Errorf("a hunk cut short, %d old and %d new lines short of its counts", h.oldLeft, h.newLeft)
	}
	return nil
}

func (h *hunkReader) end() ([]Hunk, error) {
	if err := h.whole(); err != nil {
		return nil, err
	}
	h.emit()
	return h.hunks, nil
}

// hunkHeader reads `@@ -a,b +c,d @@`; a count left out is 1.
func hunkHeader(line []byte) (oldStart, oldCount, newStart, newCount int, err error) {
	part := line[len(hunkPrefix):]
	if end := bytes.Index(part, hunkPrefix); end >= 0 {
		part = part[:end]
	}
	old, added, found := bytes.Cut(part, []byte(" +"))
	if !found {
		return 0, 0, 0, 0, fmt.Errorf("the hunk header %q has no new side", line)
	}
	oldStart, oldCount, err = hunkSide(bytes.TrimLeft(bytes.TrimSpace(old), "-"))
	if err != nil {
		return 0, 0, 0, 0, fmt.Errorf("the old side of the hunk header %q: %w", line, err)
	}
	newStart, newCount, err = hunkSide(bytes.TrimSpace(added))
	if err != nil {
		return 0, 0, 0, 0, fmt.Errorf("the new side of the hunk header %q: %w", line, err)
	}
	return oldStart, oldCount, newStart, newCount, nil
}

// hunkSide reads `start,count` or `start`. git writes an empty side's start as the line before
// the run, where the same change inside a GitHub hunk leaves it on the line after, so an empty
// side is shifted by one and both sources name the line the run inserts before.
func hunkSide(side []byte) (start, count int, err error) {
	first, second, hasCount := bytes.Cut(side, []byte{','})
	if start, err = strconv.Atoi(string(first)); err != nil {
		return 0, 0, err
	}
	count = 1
	if hasCount {
		if count, err = strconv.Atoi(string(second)); err != nil {
			return 0, 0, err
		}
		if string(second) == "0" {
			start++
		}
	}
	if start < 0 || count < 0 {
		return 0, 0, fmt.Errorf("a negative line or count in %q", side)
	}
	return start, count, nil
}

// gitLinePaths is the two paths of a `diff --git` line, after its "diff --git ", each stripped
// of its a/ or b/ prefix. An unquoted pair is cut at its one " b/", or at the middle where both
// halves are one path; it is "" where it cannot tell, and a later header line names the path.
func gitLinePaths(rest []byte) (oldPath, newPath string) {
	if len(rest) > 0 && rest[0] == '"' {
		first, after, ok := cQuoted(rest)
		if !ok || len(after) < 2 || after[0] != ' ' {
			return "", ""
		}
		second := string(after[1:])
		if after[1] == '"' {
			unquoted, tail, ok := cQuoted(after[1:])
			if !ok || len(tail) > 0 {
				return "", ""
			}
			second = unquoted
		}
		return stripPrefix(first), stripPrefix(second)
	}
	separator := []byte(" b/")
	switch bytes.Count(rest, separator) {
	case 0:
		return "", ""
	case 1:
		old, added, _ := bytes.Cut(rest, separator)
		return stripPrefix(string(old)), string(added)
	}
	half := (len(rest) - len("a/") - len(separator)) / 2
	if bytes.HasPrefix(rest, []byte("a/")) && len(rest) == 2*half+len("a/")+len(separator) &&
		bytes.Equal(rest[len("a/")+half:len("a/")+half+len(separator)], separator) &&
		bytes.Equal(rest[len("a/"):len("a/")+half], rest[len(rest)-half:]) {
		path := string(rest[len(rest)-half:])
		return path, path
	}
	return "", ""
}

// headerPath is the path of a --- or +++ line: "" for /dev/null, and otherwise unquoted before its
// prefix is stripped, since git quotes the prefix with the path. git writes a TAB after a path
// that holds a space.
func headerPath(raw []byte) string {
	raw = bytes.TrimSuffix(raw, []byte{'\t'})
	if string(raw) == "/dev/null" {
		return ""
	}
	return stripPrefix(namePath(raw))
}

// namePath is a path git writes alone on a line, as a rename's or a copy's.
func namePath(raw []byte) string {
	if len(raw) > 0 && raw[0] == '"' {
		if path, rest, ok := cQuoted(raw); ok && len(rest) == 0 {
			return path
		}
	}
	return string(raw)
}

func stripPrefix(path string) string {
	if len(path) >= 2 && (path[:2] == "a/" || path[:2] == "b/") {
		return path[2:]
	}
	return path
}

// cQuoted reads the C-style quoted string git writes for a path that holds a quote, a backslash,
// a control character or (unless core.quotePath is off) a byte above 0x7f, with git's escapes
// (\a \b \t \n \v \f \r \" \\ and three octal digits). It answers the path, what follows the
// closing quote, and whether raw starts with such a string.
func cQuoted(raw []byte) (string, []byte, bool) {
	out := make([]byte, 0, len(raw))
	for index := 1; index < len(raw); index++ {
		switch c := raw[index]; c {
		case '"':
			return string(out), raw[index+1:], true
		case '\\':
			index++
			if index >= len(raw) {
				return "", nil, false
			}
			switch escaped := raw[index]; escaped {
			case 'a':
				out = append(out, '\a')
			case 'b':
				out = append(out, '\b')
			case 't':
				out = append(out, '\t')
			case 'n':
				out = append(out, '\n')
			case 'v':
				out = append(out, '\v')
			case 'f':
				out = append(out, '\f')
			case 'r':
				out = append(out, '\r')
			case '"', '\\':
				out = append(out, escaped)
			case '0', '1', '2', '3':
				if index+2 >= len(raw) || !isOctal(raw[index+1]) || !isOctal(raw[index+2]) {
					return "", nil, false
				}
				out = append(out, (escaped-'0')<<6|(raw[index+1]-'0')<<3|(raw[index+2]-'0'))
				index += 2
			default:
				return "", nil, false
			}
		default:
			out = append(out, c)
		}
	}
	return "", nil, false
}

func isOctal(c byte) bool { return c >= '0' && c <= '7' }
