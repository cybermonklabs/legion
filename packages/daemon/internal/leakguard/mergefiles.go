package leakguard

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
)

func (g *Guard) mergeLines(ctx context.Context, dir, merge string, parents []string, emit func(Record) error) error {
	listed, err := g.mergeFiles(ctx, dir, merge, parents)
	if err != nil {
		return err
	}
	files := fileReader{g: g, ctx: ctx, dir: dir, kind: "merge", commit: merge, emit: emit}
	for _, kept := range listed {
		if kept.added {
			if err = emit(pathRecord(kept.entry.path)); err != nil {
				break
			}
		}
		if kept.entry.ours == "" {
			continue
		}
		if err = files.read(kept.entry); err != nil {
			break
		}
	}
	return files.end(err)
}

type mergeFile struct {
	entry rawEntry
	diffs int
	added bool
}

func (g *Guard) mergeFiles(ctx context.Context, dir, merge string, parents []string) ([]mergeFile, error) {
	var asked strings.Builder
	asked.Grow(len(parents) * (2*len(merge) + 2))
	for _, parent := range parents {
		asked.WriteString(merge)
		asked.WriteByte(' ')
		asked.WriteString(parent)
		asked.WriteByte('\n')
	}
	index := map[string]int{}
	var listed []mergeFile
	diffs := 0
	var theirs, ours string
	var status byte
	head := false
	_, err := g.gitFed(ctx, child{dir: dir, stdin: strings.NewReader(asked.String())}, func(out io.Reader) error {
		return eachField(out, 0, func(field []byte) error {
			field, ended := bytes.CutSuffix(field, []byte{0})
			switch {
			case !ended || len(field) == 0:
				return rawShape("merge", merge)
			case !head && field[0] != ':':
				if string(field) != merge {
					return fmt.Errorf("git diff-tree of merge %s headed a diff with another commit", short(merge))
				}
				diffs++
				return nil
			case !head:
				var ok bool
				if theirs, ours, status, ok = rawMeta(string(field)); !ok || diffs == 0 {
					return rawShape("merge", merge)
				}
				head = true
				return nil
			}
			head = false
			at, seen := index[string(field)]
			switch {
			case !seen && diffs == 1:
				path := string(field)
				at = len(listed)
				index[path] = at
				listed = append(listed, mergeFile{entry: rawEntry{ours: ours, path: path, from: path}, added: true})
			case !seen || listed[at].diffs != diffs-1:
				return nil
			}
			kept := &listed[at]
			kept.diffs = diffs
			kept.added = kept.added && status == 'A'
			switch {
			case theirs == "", kept.entry.ours == "":
			case theirs == ours:
				kept.entry.ours = ""
				kept.entry.theirs = nil
			case !slices.ContainsFunc(kept.entry.theirs, func(file parentFile) bool { return file.blob == theirs }):
				kept.entry.theirs = append(kept.entry.theirs, parentFile{theirs, parents[min(diffs, len(parents))-1]})
			}
			return nil
		})
	}, "diff-tree", "--stdin", "--always", "-r", "--no-renames", "-z")
	switch {
	case err != nil:
		return nil, err
	case head:
		return nil, rawShape("merge", merge)
	case diffs != len(parents):
		return nil, fmt.Errorf("git diff-tree of merge %s answered %d diffs for its %d parents", short(merge), diffs, len(parents))
	}
	return slices.DeleteFunc(listed, func(file mergeFile) bool { return file.diffs != diffs }), nil
}
