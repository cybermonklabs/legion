//go:build testhooks

package api

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/issues/lists"
)

// V2IssueListTexts returns every statement text the /api/v2 issue-list builder wrote, keyed by its
// inventory name (v2IssueListTextKey.Name), so tests can hold every generated text to the access
// rule.
func (s *server) V2IssueListTexts() map[string]string {
	texts := make(map[string]string, len(lists.V2IssueListBuiltByKey))
	for key, text := range lists.V2IssueListBuiltByKey {
		texts[key.Name()] = text
	}
	return texts
}
