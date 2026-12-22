package api_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// TestAnUnreadableIssuerRingIsUnavailableNotInactive: a broker that cannot read its issuer key
// ring from the primary checks no token at all, so both introspection routes refuse 503
// DATABASE_UNAVAILABLE, the scalar route for its one token and the batch route for the whole call,
// and neither answers a token not live, which the OAuth library answers for a token whose key
// getter fails. Once the ring reads again, the same string is answered not live, 200. Control: an
// introspection that reached the library with no ring answers 200 and active false.
func TestAnUnreadableIssuerRingIsUnavailableNotInactive(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, withProvider(t, nil))
	// The provider's store has read no ring yet, and with the generation table away its read fails.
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
