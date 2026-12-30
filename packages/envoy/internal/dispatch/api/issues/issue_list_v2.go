package issues

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// V2IssueListTexts returns every statement text the /api/v2 issue-list builder wrote, keyed by its
// inventory name (v2IssueListTextKey.name), so tests can hold every generated text to the access
// rule.
func (s *Server) V2IssueListTexts() map[string]string {
	texts := make(map[string]string, len(core.V2IssueListBuiltByKey))
	for key, text := range core.V2IssueListBuiltByKey {
		texts[key.Name()] = text
	}
	return texts
}
