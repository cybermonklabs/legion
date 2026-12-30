package core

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

// No issue is numbered 0, so HiddenIssueKeys judges a key that ends so by its project alone.
const projectAloneSuffix = "-0"

// ProjectRelationshipText takes out of each of texts and names the keys of the issues that the caller may not read, and
// keeps the rest of the text. A name is the name of a test, a file or a job, in which a key in small letters counts too.
func (s *Server) ProjectRelationshipText(ctx context.Context, q store.Queryer, texts, names []*string) error {
	return s.rewriteRelationshipText(ctx, q, relationshipText.without, texts, names)
}

// WithholdRelationshipText empties each of texts and names that names an issue the caller may not read. It is for a text
// that says more of an issue than its key, as a line of the merge window does with its board rank. It reads names as
// ProjectRelationshipText does.
func (s *Server) WithholdRelationshipText(ctx context.Context, q store.Queryer, texts, names []*string) error {
	return s.rewriteRelationshipText(ctx, q, relationshipText.unlessNaming, texts, names)
}

func (s *Server) rewriteRelationshipText(ctx context.Context, q store.Queryer, rewrite func(relationshipText, map[string]bool) string, texts, names []*string) error {
	if !ViewerHidesRows(ctx) {
		return nil
	}
	fields := slices.Concat(texts, names)
	read := make([]relationshipText, len(fields))
	var keys []string
	for index, field := range fields {
		if field == nil {
			continue
		}
		read[index] = readRelationshipText(*field, s.Deps.Origins, index >= len(texts))
		for _, name := range read[index].names {
			keys = append(keys, name.key)
		}
	}
	hidden, err := HiddenIssueKeys(ctx, q, keys)
	if err != nil || len(hidden) == 0 {
		return err
	}
	for index, field := range fields {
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

type relationshipName struct {
	start, end int
	key        string
}

func readRelationshipText(value string, origins text.Origins, smallLetters bool) relationshipText {
	read := relationshipText{value: value}
	spelled := value
	if smallLetters {
		spelled = capitalsInPlace(value)
	}
	at := 0
	for _, span := range text.ReferenceSpans(value) {
		read.names = append(read.names, issueKeysWithin(spelled, at, span[0])...)
		start := span[0]
		at = start + len(text.SpanReference(value, start, span[1]))
		for _, name := range issueKeysWithin(spelled, start, at) {
			read.names = append(read.names, relationshipName{start: start, end: at, key: name.key})
		}
		if ref, ok := text.LocateSpan(value[start:at], origins, false); ok && ref.Project != "" {
			read.names = append(read.names, relationshipName{start: start, end: at, key: ref.Project + projectAloneSuffix})
		}
	}
	read.names = append(read.names, issueKeysWithin(spelled, at, len(value))...)
	return read
}

// The positions of the keys must hold in the text itself, and strings.ToUpper can change the length of a letter.
func capitalsInPlace(value string) string {
	capitals := []byte(value)
	for i, letter := range capitals {
		if 'a' <= letter && letter <= 'z' {
			capitals[i] = letter - 'a' + 'A'
		}
	}
	return string(capitals)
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
