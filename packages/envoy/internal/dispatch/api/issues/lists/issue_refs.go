package lists

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"strings"
)

func validateIssueRef(ref string) error {
	ref = strings.TrimSpace(ref)
	if text.IsIssueKey(ref) {
		return nil
	}
	_, _, err := issuekit.ExternalRef(ref)
	return err
}
