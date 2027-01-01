package core

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

const HiddenLinkHolder = "an issue of another project"

func AmbiguousIssueRef(ref string, named []string) error {
	return Errorf(
		apicode.AmbiguousIssueRef,
		"external issue reference %q is linked to multiple Dispatch issues: %s",
		strings.TrimSpace(ref),
		strings.Join(named, ", "),
	)
}
