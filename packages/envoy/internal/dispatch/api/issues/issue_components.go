package issues

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

func issueComponentsTermsAtCutOn(chain string) string {
	return core.IssueComponentsTermsAtCutOver(refs.IssueComponentOwnerTermsByKey(refs.IssueComponentChainOn(chain)))
}
