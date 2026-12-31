package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func issueListContinuationRefused(w http.ResponseWriter, r *http.Request, filters core.IssueFiltersV2) bool {
	if !filters.Continuation && filters.PageToken == nil {
		return false
	}
	if filters.ChangedAfter != nil {
		core.WriteError(w, r, apicode.InvalidQuery,
			`changed_after reads a cursor of its own and takes neither continuation nor page_token: read the next page from the page's changed_through, which its Link rel="next" names`)
		return true
	}
	if _, sent := core.V2QueryValues(r)["offset"]; sent {
		core.WriteError(w, r, apicode.PageTokenOffset,
			"a continued list's place is its page_token's, so it takes no offset: send continuation=true or page_token without offset, or page by offset without either")
		return true
	}
	return false
}
