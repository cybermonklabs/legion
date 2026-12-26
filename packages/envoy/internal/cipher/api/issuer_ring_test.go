package api_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestAnUnreadableIssuerRingIsUnavailableNotInactive(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, withProvider(t, nil))
	if _, err := ts.Store.Pool.Exec(t.Context(), `alter table oauth_issuer_generation rename to unreadable_issuer_generation`); err != nil {
		t.Fatal(err)
	}
	scalar := func() answered {
		return send(t, http.DefaultClient, request(t, http.MethodPost, ts.URL+"/v1/oauth/introspect",
			strings.NewReader(url.Values{"token": {"never.issued"}}.Encode()),
			map[string]string{"Authorization": "Bearer " + ts.uiToken, "Content-Type": "application/x-www-form-urlencoded"}))
	}
	if got := scalar(); got.status != http.StatusServiceUnavailable || decode[wireError](t, got.body).Code != "DATABASE_UNAVAILABLE" {
		t.Fatalf("the scalar introspection with an unreadable ring = %d %s, want 503 DATABASE_UNAVAILABLE", got.status, got.body)
	}
	if got := batchCall(t, ts, []string{"never.issued", "also.never.issued"}); got.status != http.StatusServiceUnavailable || decode[wireError](t, got.body).Code != "DATABASE_UNAVAILABLE" {
		t.Fatalf("the batch introspection with an unreadable ring = %d %s, want 503 DATABASE_UNAVAILABLE for the whole call", got.status, got.body)
	}
	if _, err := ts.Store.Pool.Exec(t.Context(), `alter table unreadable_issuer_generation rename to oauth_issuer_generation`); err != nil {
		t.Fatal(err)
	}
	got := scalar()
	if got.status != http.StatusOK || decode[wireIntrospection](t, got.body).Active {
		t.Fatalf("the scalar introspection once the ring reads again = %d %s, want 200 and not live", got.status, got.body)
	}
}
