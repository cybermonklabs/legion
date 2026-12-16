package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/webcaps"
)

// Every row of the route table runs on the context routeContext makes (routeHandler, the one
// place a row's chain is built), and that context says whether its request is an earlier page's
// (webcaps.EarlierPage): one that names its build and not the capability. A page that names the
// capability, and a caller that names no build, are no earlier page.
func TestARowsContextSaysWhetherAnEarlierPageSentIt(t *testing.T) {
	t.Parallel()
	var earlier []bool
	handler := routeContext(func(_ http.ResponseWriter, r *http.Request) {
		earlier = append(earlier, webcaps.EarlierPage(r.Context()))
	})
	for _, capabilities := range []string{"", contracts.WebCapabilityDocumentDelete} {
		request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/CORE-1", nil)
		request.Header.Set(contracts.DispatchWebBuildHeader, "/assets/index-a.js")
		if capabilities != "" {
			request.Header.Set(contracts.DispatchWebCapabilitiesHeader, capabilities)
		}
		handler(httptest.NewRecorder(), request)
	}
	handler(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/issues/CORE-1", nil))
	if want := []bool{true, false, false}; !slices.Equal(earlier, want) {
		t.Fatalf("an earlier page's, a current page's and an agent's request read as earlier pages' %v, want %v", earlier, want)
	}
}

// A write of document text that a page of an earlier build sends to a document deleted since is
// refused by the document service (docs.ErrEarlierPageRefused), and every route answers that
// refusal 409 EARLIER_PAGE_REFUSED, however the route wrapped it, with the words the page shows:
// a refusal of the caller's write, not a fault of the server's.
func TestAnEarlierPagesRefusedWriteIsAnswered409(t *testing.T) {
	t.Parallel()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/artifacts/0193b4c2-7d1e-7a00-8000-000000000001/rebuild", nil)
	response := httptest.NewRecorder()
	(&server{}).writeHandlerError(response, request, fmt.Errorf("rebuild the document: %w", docs.ErrEarlierPageRefused))
	code, text := refusalOf(t, response)
	if response.Code != http.StatusConflict || code != "EARLIER_PAGE_REFUSED" || text != docs.EarlierPageRefusedMessage {
		t.Fatalf("the refusal answered %d %s, want 409 EARLIER_PAGE_REFUSED with the words the page shows", response.Code, response.Body.String())
	}
}
