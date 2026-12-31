package leakguard

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
)

func (g *Guard) fileLines(ctx context.Context, dir, kind, commit string, parents int, emit func(Record) error) error {
	args := []string{"diff-tree", "-r", "-M", "--no-commit-id", "--raw", "-z"}
	var parent string
	if parents == 0 {
		args = append(args, emptyTree(commit))
	} else {
		parent = commit + "^"
	}
	files := fileReader{g: g, ctx: ctx, dir: dir, kind: kind, commit: commit, emit: emit}
	var entry rawEntry
	var status byte
	paths := 0
	_, err := g.gitFed(ctx, child{dir: dir, env: untranslated}, func(out io.Reader) error {
		err := eachField(out, 0, func(field []byte) error {
			field, ended := bytes.CutSuffix(field, []byte{0})
			switch {
			case !ended:
				return rawShape(kind, commit)
			case paths == 0:
				var ok bool
				if entry, status, ok = rawHead(string(field), parent); !ok {
					return rawShape(kind, commit)
				}
				paths = 1
				if status == 'R' || status == 'C' {
					paths = 2
				}
				return nil
			case len(field) == 0:
				return rawShape(kind, commit)
			}
			paths--
			named := paths == 0 && (status == 'A' || status == 'R')
			switch {
			case entry.ours == "" && !named:
				return nil
			case paths > 0:
				entry.from = string(field)
				return nil
			}
			entry.path = string(field)
			if named {
				if err := emit(pathRecord(entry.path)); err != nil {
					return err
				}
			}
			if entry.ours == "" {
				return nil
			}
			if entry.from == "" {
				entry.from = entry.path
			}
			return files.read(entry)
		})
		if err == nil && paths > 0 {
			err = rawShape(kind, commit)
		}
		return err
	}, append(args, commit)...)
	return files.end(err)
}

type rawEntry struct {
	ours       string
	theirs     []parentFile
	path, from string
}

type parentFile struct {
	blob, parent string
}

type fileKey struct {
	path, blob string
}

func rawHead(field, parent string) (entry rawEntry, status byte, ok bool) {
	theirs, ours, status, ok := rawMeta(field)
	switch {
	case ours == "":
	case status != 'M' && status != 'R':
		entry.ours = ours
	case theirs != ours:
		entry.ours = ours
		if theirs != "" {
			entry.theirs = []parentFile{{theirs, parent}}
		}
	}
	return entry, status, ok
}

func rawMeta(field string) (theirs, ours string, status byte, ok bool) {
	meta, ok := strings.CutPrefix(field, ":")
	fields := strings.Fields(meta)
	if !ok || len(fields) != 5 {
		return "", "", 0, false
	}
	theirBlob, theirMode := blobMode(fields[0])
	ourBlob, ourMode := blobMode(fields[1])
	if theirBlob {
		theirs = fields[2]
	}
	if ourBlob {
		ours = fields[3]
	}
	return theirs, ours, fields[4][0], theirMode && ourMode
}

func blobMode(mode string) (blob, ok bool) {
	bits, err := strconv.ParseUint(mode, 8, 32)
	kind := bits & 0o170000
	return kind == 0o100000 || kind == 0o120000, err == nil
}

func linkMode(mode string) bool {
	bits, err := strconv.ParseUint(mode, 8, 32)
	return err == nil && bits&0o170000 == 0o120000
}

func rawShape(kind, commit string) error {
	return fmt.Errorf("git diff-tree of %s %s wrote an entry of a shape it does not write", kind, short(commit))
}

func pathRecord(path string) Record {
	return Record{Label: path, Text: path, Path: path}
}

type fileReader struct {
	g            *Guard
	ctx          context.Context
	dir          string
	kind, commit string
	emit         func(Record) error
	batch        *blobBatch
	held         []heldEntry
}

func (r *fileReader) read(entry rawEntry) error {
	if r.batch == nil {
		started, err := r.g.startGit(r.ctx, r.dir, "cat-file", "--batch")
		if err != nil {
			return err
		}
		r.batch = &blobBatch{gitBatch: started}
	}
	on, noted, err := r.entryLines(entry, nil, nil)
	if on != holdNone {
		r.held = append(r.held, heldEntry{entry, on, noted})
	}
	return err
}

func (r *fileReader) end(err error) error {
	if err == nil && len(r.held) > 0 {
		err = r.heldLines()
	}
	if r.batch != nil {
		err = r.batch.close(err)
	}
	return err
}

func (r *fileReader) entryLines(entry rawEntry, ours map[string]bool, theirs map[fileKey]bool) (hold, []parentFile, error) {
	unread := func(parent bool, path string, size int64, err error) error {
		whose := r.kind + " " + short(r.commit) + "'s"
		switch {
		case parent && r.kind == "merge":
			whose = "a parent of " + whose
		case parent:
			whose = "the parent of " + whose
		}
		if err != nil {
			return fmt.Errorf("%s file %s could not be read: %w", whose, shownText(path), err)
		}
		return fmt.Errorf("%s file %s is %d bytes, more than the %d bytes a %s's file is read up to", whose, shownText(path), size, r.g.blobBound, r.kind)
	}
	if ours[entry.path] {
		return holdNone, nil, nil
	}
	file, zero, over, err := r.batch.text(entry.ours, r.g.blobBound, ours != nil)
	switch {
	case err != nil || over > 0:
		return holdNone, nil, unread(false, entry.path, over, err)
	case zero:
		return holdOurs, nil, nil
	}
	var own map[string]bool
	var noted []parentFile
	for _, their := range entry.theirs {
		if theirs[fileKey{entry.from, their.blob}] {
			continue
		}
		if own == nil {
			own = map[string]bool{}
			for line := range strings.Lines(file) {
				if text := lineText(line); strings.TrimSpace(text) != "" {
					own[text] = true
				}
			}
		}
		if len(own) == 0 {
			break
		}
		zero, over, err := r.batch.eachLine(their.blob, r.g.blobBound, theirs != nil, func(line []byte) bool {
			if own[string(line)] {
				delete(own, string(line))
			}
			return len(own) > 0
		})
		switch {
		case err != nil || over > 0:
			return holdNone, nil, unread(true, entry.from, over, err)
		case zero:
			noted = append(noted, their)
		}
	}
	switch {
	case own != nil && len(own) == 0:
		return holdNone, nil, nil
	case len(noted) > 0:
		return holdTheirs, noted, nil
	}
	at := 0
	for line := range strings.Lines(file) {
		at++
		text := lineText(line)
		if strings.TrimSpace(text) == "" || (own != nil && !own[text]) {
			continue
		}
		if err := r.emit(Record{Label: entry.path, Text: text, Path: entry.path, FirstLine: at}); err != nil {
			return holdNone, nil, err
		}
	}
	return holdNone, nil, nil
}

type hold int

const (
	holdNone hold = iota
	holdOurs
	holdTheirs
)

type heldEntry struct {
	rawEntry
	on    hold
	noted []parentFile
}

func (r *fileReader) heldLines() error {
	var ours map[string]bool
	var paths []string
	for _, entry := range r.held {
		if entry.on == holdOurs {
			paths = append(paths, entry.path)
		}
	}
	if len(paths) > 0 {
		var err error
		if ours, err = r.g.binaries(r.ctx, r.dir, r.kind, r.commit, emptyTree(r.commit), r.commit, paths); err != nil {
			return err
		}
	}
	var parents []string
	asked := map[string][]fileKey{}
	for i := range r.held {
		held := &r.held[i]
		if held.on == holdOurs {
			var err error
			if held.on, held.noted, err = r.entryLines(held.rawEntry, ours, nil); err != nil {
				return err
			}
		}
		for _, file := range held.noted {
			if _, ok := asked[file.parent]; !ok {
				parents = append(parents, file.parent)
			}
			asked[file.parent] = append(asked[file.parent], fileKey{held.from, file.blob})
		}
	}
	if len(parents) == 0 {
		return nil
	}
	theirs := map[fileKey]bool{}
	for _, parent := range parents {
		paths = paths[:0]
		for _, file := range asked[parent] {
			paths = append(paths, file.path)
		}
		binary, err := r.g.binaries(r.ctx, r.dir, r.kind, r.commit, emptyTree(r.commit), parent, paths)
		if err != nil {
			return err
		}
		for _, file := range asked[parent] {
			theirs[file] = binary[file.path]
		}
	}
	for _, entry := range r.held {
		if entry.on == holdTheirs {
			if _, _, err := r.entryLines(entry.rawEntry, ours, theirs); err != nil {
				return err
			}
		}
	}
	return nil
}

func emptyTree(commit string) string {
	if commitid.FormatName(commit) == commitid.SHA256 {
		return "6ef19b41225c5369f1c104d45d8d85efa9b057b53b14b4b9b939dd74decc5321"
	}
	return "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
}

func (g *Guard) binaries(ctx context.Context, dir, kind, commit, from, to string, paths []string) (map[string]bool, error) {
	threshold := "core.bigFileThreshold=" + strconv.FormatInt(g.blobBound, 10)
	env := []string{"GIT_GLOB_PATHSPECS=0", "GIT_NOGLOB_PATHSPECS=0", "GIT_ICASE_PATHSPECS=0"}
	binary := map[string]bool{}
	for len(paths) > 0 {
		n, size := 0, 0
		for n < len(paths) && (n == 0 || size+len(paths[n])+1 <= g.numstatBound) {
			size += len(paths[n]) + 1
			n++
		}
		var shape error
		_, err := g.gitFed(ctx, child{dir: dir, env: env}, func(out io.Reader) error {
			return eachField(out, 0, func(field []byte) error {
				added, rest, _ := bytes.Cut(field, []byte{'\t'})
				deleted, path, ok := bytes.Cut(rest, []byte{'\t'})
				path, ended := bytes.CutSuffix(path, []byte{0})
				switch {
				case !ok || !ended || len(path) == 0:
				case string(added) == "-" && string(deleted) == "-":
					binary[string(path)] = true
					return nil
				case counted(added) && counted(deleted):
					return nil
				}
				shape = fmt.Errorf("git diff-tree --numstat of %s %s wrote a field of a shape it does not write", kind, short(commit))
				return shape
			})
		}, append([]string{"-c", threshold, "--literal-pathspecs", "diff-tree", "-r", "-z", "--numstat", "--no-renames", from, to, "--"}, paths[:n]...)...)
		switch {
		case err == nil:
		case shape != nil && errors.Is(err, shape):
			return nil, err
		default:
			return nil, fmt.Errorf("git diff-tree --numstat of %s %s: %w", kind, short(commit), err)
		}
		paths = paths[n:]
	}
	return binary, nil
}

func counted(field []byte) bool {
	return len(field) > 0 && len(bytes.TrimLeft(field, "0123456789")) == 0
}

func lineText[T string | []byte](line T) T {
	if n := len(line); n > 0 && line[n-1] == '\n' {
		line = line[:n-1]
	}
	if n := len(line); n > 0 && line[n-1] == '\r' {
		line = line[:n-1]
	}
	return line
}
