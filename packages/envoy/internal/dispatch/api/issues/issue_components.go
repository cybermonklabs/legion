package issues

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func issueComponentsTermsAtCutOn(chain string) string {
	return core.IssueComponentsTermsAtCutOver(refs.IssueComponentOwnerTermsByKey(refs.IssueComponentChainOn(chain), true))
}
