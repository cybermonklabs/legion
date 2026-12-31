//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
)

// WhileSchemasInstall answers what send answers while two block schemas are installed in turn, one
// after the other without a pause. The caller has claimed the block schema
// (pmdoctest.UseBlockSchema).
func WhileSchemasInstall(t *testing.T, send func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	schemas := []pmdoc.BlockSchema{
		pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1),
	}
	sent := make(chan struct{})
	var installing sync.WaitGroup
	installing.Go(func() {
		for at := 0; ; at++ {
			select {
			case <-sent:
				return
			default:
			}
			if err := pmdoc.Install(schemas[at%len(schemas)]); err != nil {
				t.Errorf("install %d during the request: %v", at, err)
				return
			}
		}
	})
	defer installing.Wait()
	defer close(sent)
	return send()
}

// RequireSchemaOvertook requires the retryable answer of a request that two block schema installs
// overtook: 503 DOC_SERVICE_UNAVAILABLE in the words of want.
func RequireSchemaOvertook(t *testing.T, what string, response *httptest.ResponseRecorder, want error) {
	t.Helper()
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("%s two installs overtook answered %d %s, want 503 DOC_SERVICE_UNAVAILABLE", what, response.Code, response.Body.String())
	}
	if refusal := DecodeBody[RefusalAnswer](t, response); refusal.Code != "DOC_SERVICE_UNAVAILABLE" || refusal.Error != want.Error() {
		t.Fatalf("%s two installs overtook is refused %+v, want DOC_SERVICE_UNAVAILABLE %q", what, refusal, want)
	}
}
