package api

import (
	"context"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var relationshipIssueKeyPattern = regexp.MustCompile(`\b` + text.IssueKeyShape + `\b`)

// projectRelationshipText blanks every issue key that the request viewer cannot read from each
// non-nil text pointer, using one visibility lookup per call. Unrelated tokens that do not name a
// hidden issue or hidden project stay unchanged.
func projectRelationshipText(ctx context.Context, q store.Queryer, texts ...*string) error {
	if !viewerHidesRows(ctx) || len(texts) == 0 {
		return nil
	}
	var keys []string
	for _, field := range texts {
		if field == nil || *field == "" {
			continue
		}
		keys = append(keys, relationshipIssueKeyPattern.FindAllString(*field, -1)...)
	}
	if len(keys) == 0 {
		return nil
	}
	hidden, err := hiddenIssueKeys(ctx, q, keys)
	if err != nil {
		return err
	}
	if len(hidden) == 0 {
		return nil
	}
	for _, field := range texts {
		if field == nil || *field == "" || !containsHiddenIssueKey(*field, hidden) {
			continue
		}
		*field = blankHiddenIssueReferences(*field, hidden)
	}
	return nil
}

func blankHiddenIssueReferences(value string, hidden map[string]bool) string {
	spans := text.ReferenceSpans(value)
	if len(spans) > 0 {
		var out strings.Builder
		last := 0
		for _, span := range spans {
			if span[0] < last {
				continue
			}
			out.WriteString(blankHiddenIssueKeys(value[last:span[0]], hidden))
			part := value[span[0]:span[1]]
			if !containsHiddenIssueKey(part, hidden) {
				out.WriteString(part)
			}
			last = span[1]
		}
		out.WriteString(blankHiddenIssueKeys(value[last:], hidden))
		value = out.String()
	} else {
		value = blankHiddenIssueKeys(value, hidden)
	}
	return strings.TrimSpace(collapseRedactedSpaces(value))
}

func containsHiddenIssueKey(value string, hidden map[string]bool) bool {
	return slices.ContainsFunc(relationshipIssueKeyPattern.FindAllString(value, -1), func(key string) bool {
		return hidden[key]
	})
}

func blankHiddenIssueKeys(value string, hidden map[string]bool) string {
	return relationshipIssueKeyPattern.ReplaceAllStringFunc(value, func(key string) string {
		if hidden[key] {
			return ""
		}
		return key
	})
}

func collapseRedactedSpaces(value string) string {
	var out strings.Builder
	out.Grow(len(value))
	prevSpace := false
	for i := range len(value) {
		ch := value[i]
		if ch == ' ' {
			if prevSpace {
				continue
			}
			prevSpace = true
		} else {
			prevSpace = false
		}
		out.WriteByte(ch)
	}
	return out.String()
}
