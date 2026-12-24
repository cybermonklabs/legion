package filetool

import (
	"errors"
	"fmt"
	"io"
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

// A hunk keeps the context/removal pattern and the original ordered rows.
type hunk struct {
	anchor string
	old    []string
	rows   []hunkLine
	atEOF  bool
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
			case ' ', '-':
				h.old = append(h.old, rest)
			case '+':
			default:
				return nil, i, fmt.Errorf("line %d: a hunk line starts with a space, - or +", i+2)
			}
			h.rows = append(h.rows, hunkLine{mark, rest})
		}
	}
	return hunks, i, nil
}

type plannedFile struct {
	fileChange
	touched bool
}

// Resolve each section against either the input file or a prior section's
// staged result. No file is published until every section and write is ready.
func (rev revisions) applyPatch(text string, out io.Writer) error {
	ops, err := parsePatch(text)
	if err != nil {
		return err
	}
	paths := make(map[string]bool)
	for _, op := range ops {
		paths[op.path] = paths[op.path] || op.kind == 'A'
		if op.moveTo != "" {
			paths[op.moveTo] = true
		}
	}
	targets, unlock, err := rev.lockChanges(paths)
	if err != nil {
		return err
	}
	defer unlock()
	files := make(map[string]*plannedFile)
	load := func(path string, wantText bool) (*plannedFile, error) {
		t := targets[path]
		if already := files[t.name]; already != nil {
			return already, nil
		}
		state, data, err := snapshot(t, wantText)
		if err != nil {
			return nil, err
		}
		f := &plannedFile{fileChange: fileChange{target: t, before: state, mode: state, text: data}}
		files[t.name] = f
		return f, nil
	}
	var report []string
	for _, op := range ops {
		f, err := load(op.path, op.kind == 'U')
		if err != nil {
			return fmt.Errorf("%q: %w", op.path, err)
		}
		move := op.moveTo != "" && targets[op.moveTo].name != f.name
		if targets[op.path].linked && (op.kind == 'D' || move) {
			return fmt.Errorf("%q is a symbolic link: name its target explicitly to delete or move the target", op.path)
		}
		if f.touched && (op.kind != 'U' || f.remove) {
			return fmt.Errorf("%q: an earlier section already changes or removes this path", op.path)
		}
		if f.touched && move && f.before.info != nil {
			if err := rev.check(f.target, f.before, true); err != nil {
				return err
			}
		}
		if !f.touched {
			if op.kind == 'A' && f.before.info != nil {
				return fmt.Errorf("add %q: the file exists", op.path)
			}
			if err := rev.check(f.target, f.before, op.kind != 'U' || move); err != nil {
				return err
			}
			if op.kind != 'A' && f.before.info == nil {
				return fmt.Errorf("%q does not exist", op.path)
			}
		}
		f.touched = true
		switch op.kind {
		case 'A':
			f.whole = true
			if len(op.added) > 0 {
				f.text = strings.Join(op.added, "\n") + "\n"
			}
			report = append(report, "A "+op.path)
		case 'D':
			f.remove = true
			report = append(report, "D "+op.path)
		case 'U':
			f.text, err = applyHunks(f.text, op.hunks)
			if err != nil {
				return fmt.Errorf("update %q: %w", op.path, err)
			}
			if !move {
				if len(op.hunks) == 0 {
					return fmt.Errorf("the update of %q changes nothing", op.path)
				}
				report = append(report, "M "+op.path)
				continue
			}
			dest, err := load(op.moveTo, false)
			if err != nil {
				return fmt.Errorf("move to %q: %w", op.moveTo, err)
			}
			if dest.touched || dest.before.info != nil {
				return fmt.Errorf("move to %q: destination already exists or is changed by this patch", op.moveTo)
			}
			if err := rev.check(dest.target, dest.before, true); err != nil {
				return err
			}
			dest.text, dest.mode, dest.touched = f.text, f.mode, true
			dest.whole = true
			f.remove = true
			report = append(report, "R "+op.path+" -> "+op.moveTo)
		}
	}
	order := sortedKeys(files)
	changes := make([]fileChange, 0, len(files))
	for _, path := range order {
		if f := files[path]; f.touched && !f.remove {
			changes = append(changes, f.fileChange)
		}
	}
	// Publish destinations before removing sources. A failed destination
	// write hence cannot lose the only copy of a moved file.
	for _, path := range order {
		if f := files[path]; f.remove && f.before.info != nil {
			changes = append(changes, f.fileChange)
		}
	}
	if err := rev.publishChanges(changes); err != nil {
		return err
	}
	_, err = io.WriteString(out, strings.Join(report, "\n")+"\n")
	return err
}
