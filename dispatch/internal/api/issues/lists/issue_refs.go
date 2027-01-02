package lists

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/issues/issuekit"
	"github.com/cybermonklabs/legion/dispatch/internal/text"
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
