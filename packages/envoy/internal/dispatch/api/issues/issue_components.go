package issues

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func issueComponentsTermsAtCutOn(chain string) string {
	return issuekit.IssueComponentsTermsAtCutOver(refs.IssueComponentOwnerTermsByKey(refs.IssueComponentChainOn(chain)))
}
