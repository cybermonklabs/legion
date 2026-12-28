package api

import (
	"context"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// An underscore beside a key is emphasis, though \b reads it as more of the word. The last group
// is empty where the key ends.
var relationshipIssueKeyPattern = regexp.MustCompile(`(?:\b|_)(` + text.IssueKeyShape + `)([0-9A-Za-z]?)`)

// No issue is numbered 0, so hiddenIssueKeys judges a key that ends so by its project alone.
const projectAloneSuffix = "-0"

func (s *server) projectRelationshipText(ctx context.Context, q store.Queryer, texts ...*string) error {
	return s.rewriteRelationshipText(ctx, q, relationshipText.without, texts)
}

// withholdRelationshipText empties each of texts that names an issue hidden from the caller. It is for a text that says
// more of an issue than its key, as a line of the merge window does with its board rank.
func (s *server) withholdRelationshipText(ctx context.Context, q store.Queryer, texts ...*string) error {
	return s.rewriteRelationshipText(ctx, q, relationshipText.unlessNaming, texts)
}

func (s *server) rewriteRelationshipText(ctx context.Context, q store.Queryer, rewrite func(relationshipText, map[string]bool) string, texts []*string) error {
	if !viewerHidesRows(ctx) {
		return nil
	}
	read := make([]relationshipText, len(texts))
	var keys []string
	for index, field := range texts {
		if field == nil {
			continue
		}
		read[index] = readRelationshipText(*field, s.deps.Origins)
		for _, name := range read[index].names {
			keys = append(keys, name.key)
		}
	}
	hidden, err := hiddenIssueKeys(ctx, q, keys)
	if err != nil || len(hidden) == 0 {
		return err
	}
	for index, field := range texts {
		if field != nil {
			*field = rewrite(read[index], hidden)
		}
	}
	return nil
}

type relationshipText struct {
	value string
	names []relationshipName
}

// relationshipName is a key and the span that goes where the key is hidden: the key's own where the
// text writes it bare, the whole reference's where a reference names it.
type relationshipName struct {
	start, end int
	key        string
}

func readRelationshipText(value string, origins text.Origins) relationshipText {
	read := relationshipText{value: value}
	at := 0
	for _, span := range text.ReferenceSpans(value) {
		read.names = append(read.names, issueKeysWithin(value, at, span[0])...)
		start := span[0]
		at = start + len(text.SpanReference(value, start, span[1]))
		for _, name := range issueKeysWithin(value, start, at) {
			read.names = append(read.names, relationshipName{start: start, end: at, key: name.key})
		}
		if ref, ok := text.LocateSpan(value[start:at], origins, false); ok && ref.Project != "" {
			read.names = append(read.names, relationshipName{start: start, end: at, key: ref.Project + projectAloneSuffix})
		}
	}
	read.names = append(read.names, issueKeysWithin(value, at, len(value))...)
	return read
}

func issueKeysWithin(value string, from, to int) []relationshipName {
	var names []relationshipName
	for _, match := range relationshipIssueKeyPattern.FindAllStringSubmatchIndex(value[from:to], -1) {
		if match[4] == match[5] {
			start, end := from+match[2], from+match[3]
			names = append(names, relationshipName{start: start, end: end, key: value[start:end]})
		}
	}
	return names
}

func (t relationshipText) namesAny(hidden map[string]bool) bool {
	return slices.ContainsFunc(t.names, func(name relationshipName) bool { return hidden[name.key] })
}

func (t relationshipText) unlessNaming(hidden map[string]bool) string {
	if t.namesAny(hidden) {
		return ""
	}
	return t.value
}

func (t relationshipText) without(hidden map[string]bool) string {
	if !t.namesAny(hidden) {
		return t.value
	}
	out := make([]byte, 0, len(t.value))
	kept := 0
	for _, name := range t.names {
		if !hidden[name.key] || name.start < kept {
			continue
		}
		out = append(out, t.value[kept:name.start]...)
		kept = name.end
		rest := t.value[kept:]
		switch {
		case (len(out) == 0 || out[len(out)-1] == ' ' || out[len(out)-1] == '\n') && strings.HasPrefix(rest, " "):
			kept++
		case (rest == "" || rest[0] == '\n') && len(out) > 0 && out[len(out)-1] == ' ' &&
			(len(out) == 1 || out[len(out)-2] != ' ' && out[len(out)-2] != '\n'):
			out = out[:len(out)-1]
		}
	}
	return string(append(out, t.value[kept:]...))
}
