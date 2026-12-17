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

// A write of document text made before a delete is refused by the document service, and every
// route answers that refusal 409, however the route wrapped it, with the words its caller shows:
// a refusal of the caller's write, not a fault of the server's. A page of an earlier build is
// answered EARLIER_PAGE_REFUSED (docs.ErrEarlierPageRefused), and any other caller whose write
// names a count of deletes other than the document's DOCUMENT_DELETED_SINCE_READ
// (docs.ErrDocumentDeletedSinceRead).
func TestAWriteRefusedForADeleteSinceItsReadIsAnswered409(t *testing.T) {
	t.Parallel()
	for _, refusal := range []struct {
		err   error
		code  string
		words string
	}{
		{err: docs.ErrEarlierPageRefused, code: "EARLIER_PAGE_REFUSED", words: docs.EarlierPageRefusedMessage},
		{err: docs.ErrDocumentDeletedSinceRead, code: "DOCUMENT_DELETED_SINCE_READ", words: docs.DocumentDeletedSinceReadMessage},
	} {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/artifacts/0193b4c2-7d1e-7a00-8000-000000000001/rebuild", nil)
		response := httptest.NewRecorder()
		(&server{}).writeHandlerError(response, request, fmt.Errorf("rebuild the document: %w", refusal.err))
		code, text := refusalOf(t, response)
		if response.Code != http.StatusConflict || code != refusal.code || text != refusal.words {
			t.Errorf("%v answered %d %s, want 409 %s with the words its caller shows", refusal.err, response.Code, response.Body.String(), refusal.code)
		}
	}
}
