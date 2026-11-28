package api_test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// TestOnlyDispatchCountsLiveDevboxTokens checks that only Dispatch can read the count, that
// only live developer-box tokens listing the project count, and that revocation and expiry
// change the count and latest expiry.
func TestOnlyDispatchCountsLiveDevboxTokens(t *testing.T) {
	ts, reviewToken, listenerToken := newGrantLogServer(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	personExpiry := now.Add(time.Hour)
	consentedExpiry := now.Add(2 * time.Hour)
	narrowedExpiry := now.Add(3 * time.Hour)
	ignoredExpiry := now.Add(4 * time.Hour)
	for _, row := range []struct {
		signature, scope, projects string
		active                     bool
		expires                    time.Time
	}{
		{"box-priv", oauthwire.ProjectScopePerson, "PRIV", true, personExpiry},
		{"consented-acme-priv", oauthwire.ProjectScopeConsented, "ACME PRIV", true, consentedExpiry},
		{"named-priv", oauthwire.ProjectScopeNamed, "PRIV", true, ignoredExpiry},
		{"revoked-priv", oauthwire.ProjectScopePerson, "PRIV", false, ignoredExpiry},
		{"expired-priv", oauthwire.ProjectScopePerson, "PRIV", true, now.Add(-time.Hour)},
		{"box-acme", oauthwire.ProjectScopePerson, "ACME", true, ignoredExpiry},
	} {
		if _, err := ts.Store.Pool.Exec(ctx, `insert into oauth_access_tokens (signature, request_id, request, active, expires_at)
			values ($1, $1, jsonb_build_object('session', jsonb_build_object('extra', jsonb_build_object('project_scope', $2::text, 'projects', $3::text))), $4, $5)`,
			row.signature, row.scope, row.projects, row.active, row.expires); err != nil {
			t.Fatalf("insert ordinary token %s: %v", row.signature, err)
		}
	}
	for _, row := range []struct {
		signature string
		subject   *string
		expires   time.Time
	}{
		{"narrowed-priv", nil, narrowedExpiry},
		{"narrowed-revoked-subject", new("revoked-priv"), ignoredExpiry},
	} {
		if _, err := ts.Store.Pool.Exec(ctx, `insert into oauth_narrowed_access_tokens
			(signature, request_id, request, active, expires_at, jwk_thumbprint, subject_signature)
			values ($1, $1, jsonb_build_object('session', jsonb_build_object('extra', jsonb_build_object('project_scope', $2::text, 'projects', 'PRIV'))), true, $3, 'test-thumbprint', $4)`,
			row.signature, oauthwire.ProjectScopeReadPerson, row.expires, row.subject); err != nil {
			t.Fatalf("insert narrowed token %s: %v", row.signature, err)
		}
	}

	count := func(bearer, query string) (int, []byte) {
		t.Helper()
		return ts.req(t, http.MethodGet, "/v1/admin/machine-tokens"+query, map[string]string{"Authorization": "Bearer " + bearer}, nil)
	}
	assertCount := func(project string, wantLive int, wantLast time.Time, why string) {
		t.Helper()
		status, body := count(ts.uiToken, "?project="+project)
		if status != http.StatusOK {
			t.Fatalf("%s: Dispatch's count of %s = %d %s, want 200", why, project, status, body)
		}
		answer := decode[struct {
			Project       string          `json:"project"`
			LiveTokens    *int            `json:"live_tokens"`
			LastExpiresAt json.RawMessage `json:"last_expires_at"`
		}](t, body)
		last := "null"
		if !wantLast.IsZero() {
			last = strconv.Quote(wantLast.Format(time.RFC3339))
		}
		if answer.Project != project || answer.LiveTokens == nil || *answer.LiveTokens != wantLive || string(answer.LastExpiresAt) != last {
			t.Fatalf("%s: Dispatch's count of %s = %s, want project %s, live_tokens %d and last_expires_at %s", why, project, body, project, wantLive, last)
		}
	}

	assertCount("PRIV", 3, narrowedExpiry, "only the live person, consented and read-person tokens that list PRIV count")
	assertCount("NONE", 0, time.Time{}, "no token lists NONE")
	for _, bad := range []struct{ query, why string }{
		{"", "the query omits project"},
		{"?project=", "the project value is empty"},
		{"?project=priv", "the project key is lower-case"},
		{"?project=PRIV+ACME", "the project value lists two keys"},
		{"?project=PRIV&project=ACME", "the query supplies two project values"},
	} {
		status, body := count(ts.uiToken, bad.query)
		if status != http.StatusBadRequest || decode[wireError](t, body).Code != "PROJECT_INPUT" {
			t.Errorf("%s: Dispatch's count with %q = %d %s, want 400 PROJECT_INPUT", bad.why, bad.query, status, body)
		}
	}
	for name, bearer := range map[string]string{"access-review": reviewToken, "listener": listenerToken} {
		status, body := count(bearer, "?project=PRIV")
		if status != http.StatusForbidden || decode[wireError](t, body).Code != "ACCOUNT_LACKS_POWER" {
			t.Errorf("only Dispatch may read the count: %s's count of PRIV = %d %s, want 403 ACCOUNT_LACKS_POWER", name, status, body)
		}
	}

	if _, err := ts.Store.Pool.Exec(ctx, `update oauth_narrowed_access_tokens set active = false where signature = 'narrowed-priv'`); err != nil {
		t.Fatalf("revoke the read-person token: %v", err)
	}
	assertCount("PRIV", 2, consentedExpiry, "revoking the read-person token leaves the person and consented tokens")
	if _, err := ts.Store.Pool.Exec(ctx, `update oauth_access_tokens set active = false where signature = 'consented-acme-priv'`); err != nil {
		t.Fatalf("revoke the consented token: %v", err)
	}
	assertCount("PRIV", 1, personExpiry, "revoking the consented token leaves only the person token")
	if _, err := ts.Store.Pool.Exec(ctx, `update oauth_access_tokens set expires_at = now() - interval '1 second' where signature = 'box-priv'`); err != nil {
		t.Fatalf("expire the person token: %v", err)
	}
	assertCount("PRIV", 0, time.Time{}, "expiring the last live developer-box token leaves no count or expiry")
}
