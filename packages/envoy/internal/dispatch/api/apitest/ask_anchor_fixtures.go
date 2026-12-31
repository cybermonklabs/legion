//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func OpenAnchoredAsk(t *testing.T, handler http.Handler, issueKey, slug, quote, question string) string {
	t.Helper()
	created := DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/asks", map[string]any{
		"question": question,
		"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
		"anchor":   map[string]any{"artifact": slug, "quote": quote},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the ask anchored on %q: status=%d body=%s", quote, created.Code, created.Body.String())
	}
	return DecodeBody[model.Ask](t, created).ID
}
