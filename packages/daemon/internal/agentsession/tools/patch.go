package tools

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// The apply_patch format, as OpenAI's Codex models write it:
//
//	*** Begin Patch
//	*** Add File: <path>
//	+<line>
//	*** Delete File: <path>
//	*** Update File: <path>
//	*** Move to: <new path>
//	@@ <a line to find first>
//	 <context>
//	-<removed>
//	+<added>
//	*** End of File
//	*** End Patch
const (
	patchBegin  = "*** Begin Patch"
	patchEnd    = "*** End Patch"
	patchAdd    = "*** Add File: "
	patchDelete = "*** Delete File: "
	patchUpdate = "*** Update File: "
	patchMove   = "*** Move to: "
	patchEOF    = "*** End of File"
)

type patchOp struct {
	kind   byte // 'A', 'D' or 'U'
	path   string
	moveTo string
	added  []string
	hunks  []hunk
}

// hunk is one change of an update: the line to find before it (after @@), its old lines (context
// and removed) and its new lines (context and added), and whether it ends at the file's end.
type hunk struct {
	anchor   string
	old, new []string
	atEOF    bool
}

func parsePatch(text string) ([]patchOp, error) {
	lines := strings.Split(strings.ReplaceAll(strings.TrimSpace(text), "\r\n", "\n"), "\n")
	if len(lines) < 2 || strings.TrimSpace(lines[0]) != patchBegin || strings.TrimSpace(lines[len(lines)-1]) != patchEnd {
		return nil, fmt.Errorf("a patch starts with %q and ends with %q", patchBegin, patchEnd)
	}
	lines = lines[1 : len(lines)-1]
	var ops []patchOp
	for i := 0; i < len(lines); {
		line := lines[i]
		switch {
		case strings.HasPrefix(line, patchAdd):
			op := patchOp{kind: 'A', path: strings.TrimSpace(strings.TrimPrefix(line, patchAdd))}
			for i++; i < len(lines) && !strings.HasPrefix(lines[i], "*** "); i++ {
				added, ok := strings.CutPrefix(lines[i], "+")
				if !ok {
					return nil, fmt.Errorf("line %d: a line of an added file starts with +", i+2)
				}
				op.added = append(op.added, added)
			}
			ops = append(ops, op)
		case strings.HasPrefix(line, patchDelete):
			ops = append(ops, patchOp{kind: 'D', path: strings.TrimSpace(strings.TrimPrefix(line, patchDelete))})
			i++
		case strings.HasPrefix(line, patchUpdate):
			op := patchOp{kind: 'U', path: strings.TrimSpace(strings.TrimPrefix(line, patchUpdate))}
			i++
			if i < len(lines) && strings.HasPrefix(lines[i], patchMove) {
				op.moveTo = strings.TrimSpace(strings.TrimPrefix(lines[i], patchMove))
				i++
			}
			var err error
			if op.hunks, i, err = parseHunks(lines, i); err != nil {
				return nil, err
			}
			if len(op.hunks) == 0 && op.moveTo == "" {
				return nil, fmt.Errorf("the update of %s changes nothing", op.path)
			}
			ops = append(ops, op)
		case strings.TrimSpace(line) == "":
			i++
		default:
			return nil, fmt.Errorf("line %d: %q is no file section of a patch", i+2, line)
		}
	}
	if len(ops) == 0 {
		return nil, errors.New("the patch changes no file")
	}
	// One file can be named in more than one way (a/b, a/./b), and a section's checks against the
	// others compare names, so each is cleaned; a move onto its own path is no move.
	for i := range ops {
		op := &ops[i]
		if op.path == "" {
			return nil, errors.New("a file section names no path")
		}
		op.path = filepath.Clean(op.path)
		if op.moveTo != "" {
			if op.moveTo = filepath.Clean(op.moveTo); op.moveTo == op.path {
				op.moveTo = ""
			}
		}
		if op.kind == 'U' && len(op.hunks) == 0 && op.moveTo == "" {
			return nil, fmt.Errorf("the update of %s changes nothing", op.path)
		}
	}
	return ops, nil
}

func parseHunks(lines []string, i int) ([]hunk, int, error) {
	var hunks []hunk
	var h *hunk
	for ; i < len(lines); i++ {
		line := lines[i]
		switch {
		case strings.HasPrefix(line, "*** ") && line != patchEOF:
			return hunks, i, nil
		case line == patchEOF:
			if h == nil {
				return nil, i, fmt.Errorf("line %d: %s outside a hunk", i+2, patchEOF)
			}
			h.atEOF = true
		case strings.HasPrefix(line, "@@"):
			hunks = append(hunks, hunk{anchor: strings.TrimSpace(strings.TrimPrefix(line, "@@"))})
			h = &hunks[len(hunks)-1]
		default:
			if h == nil {
				hunks = append(hunks, hunk{})
				h = &hunks[len(hunks)-1]
			}
			mark, rest := byte(' '), ""
			if line != "" {
				mark, rest = line[0], line[1:]
			}
			switch mark {
			case ' ':
				h.old, h.new = append(h.old, rest), append(h.new, rest)
			case '-':
				h.old = append(h.old, rest)
			case '+':
				h.new = append(h.new, rest)
			default:
				return nil, i, fmt.Errorf("line %d: a hunk line starts with a space, - or +", i+2)
			}
		}
	}
	return hunks, i, nil
}

// applyPatch works out every file section's result before it writes any file, each section of a
// path after the one before it, so a section that does not apply writes nothing. A section that
// adds or deletes a path an earlier section changed is refused. A write that fails part way, such
// as on a full disk, leaves the files written before it.
func applyPatch(text string, out io.Writer) error {
	ops, err := parsePatch(text)
	if err != nil {
		return err
	}
	writes := map[string]string{}
	gone := map[string]bool{}
	var removes []string
	var report []string
	touched := func(path string) bool { _, written := writes[path]; return written || gone[path] }
	for _, op := range ops {
		switch op.kind {
		case 'A':
			if touched(op.path) {
				return fmt.Errorf("add %s: an earlier section of the patch already changes it", op.path)
			}
			if _, err := os.Stat(op.path); err == nil {
				return fmt.Errorf("add %s: the file exists", op.path)
			}
			writes[op.path] = strings.Join(op.added, "\n") + "\n"
			report = append(report, "A "+op.path)
		case 'D':
			if touched(op.path) {
				return fmt.Errorf("delete %s: an earlier section of the patch already changes it", op.path)
			}
			if _, err := os.Stat(op.path); err != nil {
				return fmt.Errorf("delete %s: %w", op.path, err)
			}
			gone[op.path] = true
			removes = append(removes, op.path)
			report = append(report, "D "+op.path)
		case 'U':
			if gone[op.path] {
				return fmt.Errorf("update %s: an earlier section of the patch deletes or moves it", op.path)
			}
			text, pending := writes[op.path]
			if !pending {
				data, err := os.ReadFile(op.path)
				if err != nil {
					return fmt.Errorf("update %s: %w", op.path, err)
				}
				text = string(data)
			}
			changed, err := applyHunks(text, op.hunks)
			if err != nil {
				return fmt.Errorf("update %s: %w", op.path, err)
			}
			dest := op.path
			if op.moveTo != "" {
				if touched(op.moveTo) {
					return fmt.Errorf("move %s to %s: an earlier section of the patch already changes it", op.path, op.moveTo)
				}
				dest = op.moveTo
				delete(writes, op.path)
				gone[op.path] = true
				removes = append(removes, op.path)
				report = append(report, "R "+op.path+" -> "+dest)
			} else {
				report = append(report, "M "+op.path)
			}
			writes[dest] = changed
		}
	}
	for _, path := range sortedKeys(writes) {
		if err := writeFile(path, []byte(writes[path])); err != nil {
			return err
		}
	}
	for _, path := range removes {
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	_, err = io.WriteString(out, strings.Join(report, "\n")+"\n")
	return err
}

// applyHunks applies each hunk in order, each found at or after where the one before it ended:
// first its anchor line, then its old lines, matched exactly, then ignoring trailing spaces, then
// ignoring spaces at both ends.
func applyHunks(text string, hunks []hunk) (string, error) {
	trailing := strings.HasSuffix(text, "\n")
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	if text == "" {
		lines = nil
	}
	cursor := 0
	for n, h := range hunks {
		if h.anchor != "" {
			at := find(lines, []string{h.anchor}, cursor, false)
			if at < 0 {
				return "", fmt.Errorf("hunk %d: no line %q", n+1, h.anchor)
			}
			cursor = at + 1
		}
		at := len(lines)
		if len(h.old) > 0 {
			if at = find(lines, h.old, cursor, h.atEOF); at < 0 {
				return "", fmt.Errorf("hunk %d: its lines are not in the file:\n%s", n+1, strings.Join(h.old, "\n"))
			}
		} else if h.anchor != "" {
			at = cursor
		}
		lines = append(lines[:at], append(append([]string{}, h.new...), lines[at+len(h.old):]...)...)
		cursor = at + len(h.new)
	}
	result := strings.Join(lines, "\n")
	if trailing || text == "" {
		result += "\n"
	}
	return result, nil
}

func find(lines, want []string, from int, atEOF bool) int {
	for _, same := range []func(a, b string) bool{
		func(a, b string) bool { return a == b },
		func(a, b string) bool { return strings.TrimRight(a, " \t") == strings.TrimRight(b, " \t") },
		func(a, b string) bool { return strings.TrimSpace(a) == strings.TrimSpace(b) },
	} {
		start := from
		if atEOF {
			start = max(len(lines)-len(want), from)
		}
	search:
		for i := start; i+len(want) <= len(lines); i++ {
			for j, w := range want {
				if !same(lines[i+j], w) {
					continue search
				}
			}
			return i
		}
	}
	return -1
}
