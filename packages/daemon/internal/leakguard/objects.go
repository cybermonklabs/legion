package leakguard

import (
	"context"
	"fmt"
	"iter"
	"regexp"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
)

func (g *Guard) tagRecords(ctx context.Context, dir, sha string, read map[string]bool, emit func(Record) error) (kind, object string, err error) {
	if read[sha] {
		return "", "", nil
	}
	answer, err := g.batchCheck(ctx, dir, fetchesNothing, "%(objecttype)", []string{sha})
	if err != nil {
		return "", "", err
	}
	switch kind = strings.TrimSuffix(answer, "\n"); kind {
	case "blob", "tree", "commit", "tag":
	default:
		return "", "", fmt.Errorf("git cat-file answered %q for object %s", kind, sha)
	}
	for kind == "tag" && !read[sha] {
		read[sha] = true
		out, err := g.gitFed(ctx, child{dir: dir, env: slices.Concat(fetchesNothing, untranslated)}, nil, "cat-file", "tag", sha)
		if err != nil {
			return "", "", err
		}
		headers, message, _ := strings.Cut(out, "\n\n")
		label := "tag " + short(sha)
		sha, kind = "", ""
		for name, value := range objectHeaders(headers) {
			var record Record
			switch {
			case name == "object" && sha == "":
				sha = value
				continue
			case name == "type" && kind == "":
				kind = value
				continue
			case name == "tag":
				record = Record{Label: label + " name", Text: value}
			default:
				record = headerRecord(label, name, value, tagHeaders)
			}
			if err := emit(record); err != nil {
				return "", "", err
			}
		}
		if !commitid.Valid(sha) {
			return "", "", fmt.Errorf("%s names no object id as the object it is of", label)
		}
		if err := emit(Record{Label: label + " message", Text: message}); err != nil {
			return "", "", err
		}
	}
	if read[sha] {
		return "", "", nil
	}
	return kind, sha, nil
}

func (g *Guard) blobRecords(batch *blobBatch, blob string, emit func(Record) error) error {
	file, zero, over, err := batch.text(blob, g.blobBound, false)
	switch {
	case err != nil:
		return fmt.Errorf("blob %s could not be read: %w", short(blob), err)
	case over > 0:
		return fmt.Errorf("blob %s is %d bytes, more than the %d bytes a blob is read up to", short(blob), over, g.blobBound)
	case zero:
		return nil
	}
	label := "blob " + short(blob)
	at := 0
	for line := range strings.Lines(file) {
		at++
		if text := lineText(line); strings.TrimSpace(text) != "" {
			if err := emit(Record{Label: label, Text: text, FirstLine: at}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (g *Guard) treeRecords(ctx context.Context, dir, tree string, emit func(Record) error) error {
	return g.fileLines(ctx, dir, "tree", tree, 0, emit)
}

func objectHeaders(headers string) iter.Seq2[string, string] {
	return func(yield func(name, value string) bool) {
		for rest := headers; rest != ""; {
			header := rest
			_, rest, _ = strings.Cut(rest, "\n")
			for strings.HasPrefix(rest, " ") {
				_, rest, _ = strings.Cut(rest, "\n")
			}
			name, value, _ := strings.Cut(strings.TrimSuffix(header[:len(header)-len(rest)], "\n"), " ")
			if !yield(name, strings.ReplaceAll(value, "\n ", "\n")) {
				return
			}
		}
	}
}

var (
	commitHeaders = []string{"tree", "parent", "author", "committer", "encoding", "mergetag", "gpgsig", "gpgsig-sha256"}
	tagHeaders    = []string{"object", "type", "tag", "tagger", "gpgsig", "gpgsig-sha256"}
)

func headerRecord(label, name, value string, own []string) Record {
	text := name + " " + value
	if !slices.Contains(own, name) {
		name = "header"
	}
	return Record{Label: label + " " + name, Text: text}
}

var identityDate = regexp.MustCompile(`^ [0-9]+ [+-][0-9]{4}$`)

func identityLine(value, identity string) bool {
	date, ok := strings.CutPrefix(value, identity)
	return ok && identityDate.MatchString(date)
}
