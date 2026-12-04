package leakguard

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// fileLines hands emit the lines one commit of at most one parent adds, or the lines one tree
// holds (kind, "commit" or "tree"), each as a record of the file it is added to and of its line in
// that file, read from its blobs: a tree is read as a root commit's files are. The files are the
// entries of diff-tree's raw listing against the parent, a root commit's and a tree's against the
// tree that holds nothing (listed; --root does nothing beside two trees), read one field at a time
// (eachField), so that a commit that renames thousands of files holds one entry at a time:
//
//	git diff-tree -r -M --no-commit-id [--root] --raw -z <commit>
//	git diff-tree -r -M --no-commit-id --root --raw -z <empty tree> <tree>
//
// A line the commit adds is a line of its file, blank ones aside, that the file it is compared
// with (rawHead) does not hold, compared with its line ending off (lineText): a line that file
// holds the destination holds already. Its record carries the commit's path and its line, counted
// from 1, in the listing's order and the file's own, but for the entries held back (below).
//
// The files are read as blobs through one cat-file --batch (blobBatch), which applies no
// attribute. The guard reads no attribute and no config of its own: a file whose first 8000 bytes
// hold a zero byte is binary or text as git's own diff decides (Guard.binaries), and every other
// file is text. A binary file adds no line and holds none, passed over unkept, whatever its size.
// git is asked once the listing is read, for the commit's held files, then for the parent's files
// of the entries still held, each in as many calls as numstatBound makes (Guard.heldLines): the
// listing holds back each entry, never a blob, whose own file's head holds a zero byte, and each
// whose own file has a line left to compare with a file whose head holds one. Their records come
// last: those held on the commit's file, then on the parent's, each in the listing's order.
//
// A text file, the commit's own or the one it is compared with, is read only where it is at most
// blobBound bytes, and one above that refuses the push: a file passed over, or read in part, would
// pass lines unread. The commit's file is read whole, and the file it is compared with a line at a
// time, passed over once it has shown every line of the commit's, and never asked of cat-file where
// the commit's file has no line to take. A listing of another shape fails the read (rawShape).
// Each failure names the commit or the tree by its kind.
func (g *Guard) fileLines(ctx context.Context, dir, kind, commit string, parents int, emit func(Record) error) error {
	var batch *blobBatch
	// entry is the listing's entry being read, and paths how many of its paths are still to come.
	var entry rawEntry
	paths := 0
	// held are the entries the listing holds back, in its order.
	var held []heldEntry
	_, err := g.gitWith(ctx, dir, func(out io.Reader) error {
		err := eachField(out, 0, func(field []byte) error {
			field, ended := bytes.CutSuffix(field, []byte{0})
			switch {
			case !ended:
				return rawShape(kind, commit)
			case paths == 0:
				var ok bool
				if entry, paths, ok = rawHead(string(field)); !ok {
					return rawShape(kind, commit)
				}
				return nil
			case len(field) == 0:
				return rawShape(kind, commit)
			}
			paths--
			switch {
			case entry.ours == "":
				return nil
			case paths > 0:
				entry.from = string(field)
				return nil
			}
			entry.path = string(field)
			if entry.from == "" {
				entry.from = entry.path
			}
			if batch == nil {
				started, err := g.startGit(ctx, dir, "cat-file", "--batch")
				if err != nil {
					return err
				}
				batch = &blobBatch{gitBatch: started}
			}
			on, err := g.entryLines(batch, kind, commit, entry, nil, nil, emit)
			if on != holdNone {
				held = append(held, heldEntry{entry, on})
			}
			return err
		})
		if err == nil && paths > 0 {
			err = rawShape(kind, commit)
		}
		return err
	}, diffTree(parents, append([]string{"--raw", "-z"}, listed(kind, commit)...)...)...)
	if err == nil && len(held) > 0 {
		err = g.heldLines(ctx, dir, batch, kind, commit, held, emit)
	}
	if batch != nil {
		err = batch.close(err)
	}
	return err
}

// rawEntry is what Guard.fileLines reads of one entry of diff-tree's raw listing, which -z writes
// as ":<parent's mode> <commit's mode> <parent's object> <commit's object> <status>[<score>]", then
// the path, and for a rename or a copy (status R or C) the path the parent has the file at first.
type rawEntry struct {
	// ours is the commit's blob lines are read from, and "" where the entry adds no line.
	ours string
	// theirs is the parent's blob ours is compared with, and "" where it is compared with none.
	theirs string
	// path is where the commit has the file, and from where the parent has it: path but for a
	// rename or a copy.
	path, from string
}

// rawHead is the entry whose first field, ahead of its paths, is field, and how many paths follow
// it: two for a rename or a copy, one else. ok is false for a field of another shape. Of each file
// the commit has as a blob (blobMode):
//
//   - a modification or a rename that leaves the parent's blob as it is, which changes the file's
//     mode or its path alone, adds no line, and nothing of it is read;
//   - any other modification or rename is compared with the parent's file it changes, where that
//     is a blob;
//   - and an added file, the new side of a change of type, and any other change is compared with
//     no file, so that its every line is added.
//
// A file the commit removes, and a submodule, which holds no line of this repository's, add none.
func rawHead(field string) (entry rawEntry, paths int, ok bool) {
	meta, ok := strings.CutPrefix(field, ":")
	fields := strings.Fields(meta)
	if !ok || len(fields) != 5 {
		return rawEntry{}, 0, false
	}
	theirBlob, theirMode := blobMode(fields[0])
	ourBlob, ourMode := blobMode(fields[1])
	theirs, ours, status := fields[2], fields[3], fields[4][0]
	paths = 1
	if status == 'R' || status == 'C' {
		paths = 2
	}
	switch {
	case !ourBlob:
	case status != 'M' && status != 'R':
		entry.ours = ours
	case theirs != ours:
		entry.ours = ours
		if theirBlob {
			entry.theirs = theirs
		}
	}
	return entry, paths, theirMode && ourMode
}

// blobMode is whether mode, a mode of diff-tree's raw listing, is that of a file git holds as a
// blob, which lines are read from: a regular file, or a symbolic link, whose target is its
// content. A gitlink (0o160000) is a submodule's commit, of which this repository holds no line,
// and 000000 is the side of a change that has no file. ok is false where mode is no octal number.
func blobMode(mode string) (blob, ok bool) {
	bits, err := strconv.ParseUint(mode, 8, 32)
	kind := bits & 0o170000
	return kind == 0o100000 || kind == 0o120000, err == nil
}

// rawShape is the failure of a listing of the files of commit, a commit or a tree (kind), that
// holds an entry of a shape diff-tree does not write: a listing misread would be of other files
// than the commit's.
func rawShape(kind, commit string) error {
	return fmt.Errorf("git diff-tree of %s %s wrote an entry of a shape it does not write", kind, short(commit))
}

// entryLines hands emit the lines the commit's file of entry adds (Guard.fileLines). ours and
// theirs are git's answers for the commit's files and the parent's (Guard.binaries): true is a
// binary file, never asked of cat-file, and a nil map is git not yet asked, where a file whose head
// holds a zero byte holds the entry back, its blob passed over, and entryLines answers that file.
// own is the commit's lines the parent's file has not shown yet.
func (g *Guard) entryLines(batch *blobBatch, kind, commit string, entry rawEntry, ours, theirs map[string]bool, emit func(Record) error) (hold, error) {
	// unread is the failure of the read of the file at path, whose owner whose names: err, and
	// where err is nil the file's size, size bytes, above the bound.
	unread := func(whose, path string, size int64, err error) error {
		if err != nil {
			return fmt.Errorf("%s file %s could not be read: %w", whose, shownText(path), err)
		}
		return fmt.Errorf("%s file %s is %d bytes, more than the %d bytes a %s's file is read up to", whose, shownText(path), size, g.blobBound, kind)
	}
	if ours[entry.path] {
		return holdNone, nil
	}
	file, zero, over, err := batch.text(entry.ours, g.blobBound, ours != nil)
	switch {
	case err != nil || over > 0:
		return holdNone, unread(kind+" "+short(commit)+"'s", entry.path, over, err)
	case zero:
		return holdOurs, nil
	}
	// own is nil where the commit's file is compared with no file, or with one git calls binary,
	// which holds no line.
	var own map[string]bool
	if entry.theirs != "" && !theirs[entry.from] {
		own = map[string]bool{}
		for line := range strings.Lines(file) {
			if text := lineText(line); strings.TrimSpace(text) != "" {
				own[text] = true
			}
		}
	}
	if len(own) > 0 {
		zero, over, err := batch.eachLine(entry.theirs, g.blobBound, theirs != nil, func(line []byte) bool {
			// The lookup reads the line without a copy of it, which delete makes.
			if own[string(line)] {
				delete(own, string(line))
			}
			return len(own) > 0
		})
		switch {
		case err != nil || over > 0:
			return holdNone, unread("the parent of commit "+short(commit)+"'s", entry.from, over, err)
		case zero:
			return holdTheirs, nil
		case len(own) == 0:
			return holdNone, nil
		}
	}
	at := 0
	for line := range strings.Lines(file) {
		at++
		text := lineText(line)
		if strings.TrimSpace(text) == "" || (own != nil && !own[text]) {
			continue
		}
		if err := emit(Record{Label: entry.path, Text: text, Path: entry.path, FirstLine: at}); err != nil {
			return holdNone, err
		}
	}
	return holdNone, nil
}

// hold is the file of an entry whose head holds a zero byte git has not been asked about: none,
// the commit's own, or the parent's file it is compared with (Guard.entryLines).
type hold int

const (
	holdNone hold = iota
	holdOurs
	holdTheirs
)

// heldEntry is an entry the listing held back, and the file that holds it (Guard.fileLines).
type heldEntry struct {
	rawEntry
	on hold
}

// heldLines hands emit the lines of held (Guard.fileLines): first those held on the commit's file,
// in the listing's order, with git's answer for those files, then those held on the parent's file,
// some of them by that read, in the listing's order, with both answers.
func (g *Guard) heldLines(ctx context.Context, dir string, batch *blobBatch, kind, commit string, held []heldEntry, emit func(Record) error) error {
	var ours map[string]bool
	var paths []string
	for _, entry := range held {
		if entry.on == holdOurs {
			paths = append(paths, entry.path)
		}
	}
	if len(paths) > 0 {
		var err error
		if ours, err = g.binaries(ctx, dir, kind, commit, emptyTree(commit), commit, paths); err != nil {
			return err
		}
	}
	paths = paths[:0]
	for i := range held {
		if held[i].on == holdOurs {
			var err error
			if held[i].on, err = g.entryLines(batch, kind, commit, held[i].rawEntry, ours, nil, emit); err != nil {
				return err
			}
		}
		if held[i].on == holdTheirs {
			paths = append(paths, held[i].from)
		}
	}
	if len(paths) == 0 {
		return nil
	}
	theirs, err := g.binaries(ctx, dir, kind, commit, emptyTree(commit), commit+"^", paths)
	if err != nil {
		return err
	}
	for _, entry := range held {
		if entry.on == holdTheirs {
			if _, err := g.entryLines(batch, kind, commit, entry.rawEntry, ours, theirs, emit); err != nil {
				return err
			}
		}
	}
	return nil
}

// emptyTree is the tree that holds nothing, in the hash commit's id is of (64 hex digits: SHA-256).
func emptyTree(commit string) string {
	if len(commit) == 64 {
		return "6ef19b41225c5369f1c104d45d8d85efa9b057b53b14b4b9b939dd74decc5321"
	}
	return "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
}

// binaries is which of paths git's own diff calls binary in to, commit or its parent, against the
// tree that holds nothing, so that git decides each blob of to on its own, from its content, its
// diff attribute and its driver's config, and reads no blob of another commit, which a partial
// clone can lack:
//
//	GIT_GLOB_PATHSPECS=0 GIT_NOGLOB_PATHSPECS=0 GIT_ICASE_PATHSPECS=0 \
//	git -c core.bigFileThreshold=<blobBound> --literal-pathspecs \
//		diff-tree -r -z --numstat --no-renames <from> <to> -- <paths>
//
// Each field, "<added>\t<deleted>\t<path>\0", is cut at its first two tabs, a path can hold one,
// and "-" for both counts is binary. A call takes at most numstatBound bytes of paths. A path git
// calls text, or prints nothing for, is read as text. Another shape, or git's failure, fails.
func (g *Guard) binaries(ctx context.Context, dir, kind, commit, from, to string, paths []string) (map[string]bool, error) {
	// The threshold goes on these calls alone: on any other, git would call a text file above the
	// bound binary from its size, and the guard would skip it. Here each file's head holds a zero
	// byte, so where no driver decides, its size gives the answer its content would, unloaded.
	threshold := "core.bigFileThreshold=" + strconv.FormatInt(g.blobBound, 10)
	// git refuses --literal-pathspecs beside a global glob or icase setting, which a hook inherits;
	// GIT_NOGLOB_PATHSPECS, which git accepts beside it and which changes no answer there, is set
	// to 0 so the call's pathspec settings are its command line's. No other git names a pathspec.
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

// counted is whether field is a count of lines as numstat writes one: decimal digits.
func counted(field []byte) bool {
	return len(field) > 0 && len(bytes.TrimLeft(field, "0123456789")) == 0
}

// lineText is line with its line ending off: a trailing "\n", then one trailing "\r". It is the
// text a line of a commit's file and a line of the file it is compared with are compared by, and
// the text of the line's record (Guard.entryLines).
func lineText[T string | []byte](line T) T {
	if n := len(line); n > 0 && line[n-1] == '\n' {
		line = line[:n-1]
	}
	if n := len(line); n > 0 && line[n-1] == '\r' {
		line = line[:n-1]
	}
	return line
}
