package leakguard

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// fileLines hands emit the lines one commit of at most one parent adds, each as a record of the
// file it is added to and of the line of that file it stands at, read from the commit's blobs. The
// files are the entries of diff-tree's raw listing of the commit against its parent, a root
// commit's against the tree that holds nothing (diffTree's --root), read as git writes them, one
// field at a time (eachField), so that a commit that renames thousands of files holds one entry
// at a time and no git's command line grows with them:
//
//	git diff-tree -r -M --no-commit-id [--root] --raw -z <commit>
//
// Renames are found (-M), so that a file the commit renames is compared with the file it is
// renamed from (rawHead says which file each entry is compared with). A line the commit adds is a
// line of its file, blank ones aside, that the file it is compared with does not hold, each
// compared with its line ending off (lineText): a line that file holds is text the destination
// holds already, wherever the commit puts it, since the rules read a line's text alone. Its
// record carries the commit's path and its line of the commit's file, counted from 1 with blank
// lines among them, and the records come in the order the listing names the files and, within a
// file, in the file's own order.
//
// The files are read as blobs, through one cat-file --batch (blobBatch), which applies no
// attribute, so a file .gitattributes marks -diff or binary is read as any other is, the pushed
// commit's own .gitattributes included, but for one attribute: a file is binary as git's own diff
// tells one, a zero byte in its first 8000 bytes (xdiff-interface.c's buffer_is_binary), unless
// its diff attribute or its driver's config makes it text (diffAttrs.textual). A binary file of the
// commit's adds no line, and a binary file it is compared with holds none; either is passed over
// unkept, whatever its size. A file diff makes text is read as any text file is, bound included.
//
// The read is bounded, since an issue pod's roles share one memory limit. A text file it takes,
// the commit's own or the one it is compared with, is read only where it is at most blobBound
// bytes, and one above that refuses the push as a setup failure naming the file and its size: a
// file passed over would pass every line of it, and a file read in part would pass the rest. The
// commit's file is read whole, and the file it is compared with a line at a time, never whole:
// once it has shown every line of the commit's file, the rest of it is passed over uncompared.
// That file is never asked of cat-file where the commit's file holds no line to take, which is
// every one where the commit's file is binary; so such a file the repository lacks, or that a
// partial clone's fetch of fails, refuses nothing. The batch starts at the first entry that has a
// blob to read, so a commit with none starts no cat-file, and a listing that holds an entry of a
// shape diff-tree does not write fails the read (rawShape).
func (g *Guard) fileLines(ctx context.Context, dir, commit string, parents int, attrs *diffAttrs, emit func(Record) error) error {
	var batch *blobBatch
	// entry is the listing's entry being read, and paths how many of its paths are still to come.
	var entry rawEntry
	paths := 0
	_, err := g.gitWith(ctx, dir, func(out io.Reader) error {
		err := eachField(out, 0, func(field []byte) error {
			field, ended := bytes.CutSuffix(field, []byte{0})
			switch {
			case !ended:
				return rawShape(commit)
			case paths == 0:
				var ok bool
				if entry, paths, ok = rawHead(string(field)); !ok {
					return rawShape(commit)
				}
				return nil
			case len(field) == 0:
				return rawShape(commit)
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
				started, err := g.startGit(ctx, dir, nil, "cat-file", "--batch")
				if err != nil {
					return err
				}
				batch = &blobBatch{gitBatch: started}
			}
			return g.entryLines(batch, attrs, commit, entry, emit)
		})
		if err == nil && paths > 0 {
			err = rawShape(commit)
		}
		return err
	}, diffTree(parents, "--raw", "-z", commit)...)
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

// rawShape is the failure of a listing of commit's files that holds an entry of a shape diff-tree
// does not write: a listing misread would be of other files than the commit's.
func rawShape(commit string) error {
	return fmt.Errorf("git diff-tree of commit %s wrote an entry of a shape it does not write", short(commit))
}

// entryLines hands emit the lines the commit's file of entry adds (Guard.fileLines), its blob and
// the parent's it is compared with read through batch, each asking attrs of its own path. A file
// that could not be read fails naming the commit and the file's path, as a file above the bound
// does. While the parent's file is read, own holds the commit's lines that file has not shown yet,
// and once none is left the rest of the file is passed over uncompared.
func (g *Guard) entryLines(batch *blobBatch, attrs *diffAttrs, commit string, entry rawEntry, emit func(Record) error) error {
	// unread is the failure of the read of the file at path, whose owner whose names: err, and
	// where err is nil the file's size, size bytes, above the bound.
	unread := func(whose, path string, size int64, err error) error {
		if err != nil {
			return fmt.Errorf("%s file %s could not be read: %w", whose, shownText(path), err)
		}
		return fmt.Errorf("%s file %s is %d bytes, more than the %d bytes a commit's file is read up to", whose, shownText(path), size, g.blobBound)
	}
	file, over, err := batch.text(entry.ours, g.blobBound, func() (bool, error) { return attrs.textual(entry.path) })
	if err != nil || over > 0 {
		return unread("commit "+short(commit)+"'s", entry.path, over, err)
	}
	// own is nil where the commit's file is compared with no file.
	var own map[string]bool
	if entry.theirs != "" {
		own = map[string]bool{}
		for line := range strings.Lines(file) {
			if text := lineText(line); strings.TrimSpace(text) != "" {
				own[text] = true
			}
		}
	}
	if len(own) > 0 {
		over, err := batch.eachLine(entry.theirs, g.blobBound, func() (bool, error) { return attrs.textual(entry.from) }, func(line []byte) bool {
			// The lookup reads the line without a copy of it, which delete makes.
			if own[string(line)] {
				delete(own, string(line))
			}
			return len(own) > 0
		})
		if err != nil || over > 0 {
			return unread("the parent of commit "+short(commit)+"'s", entry.from, over, err)
		}
		if len(own) == 0 {
			return nil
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
			return err
		}
	}
	return nil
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
