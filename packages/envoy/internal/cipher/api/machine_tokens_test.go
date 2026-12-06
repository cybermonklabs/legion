package api_test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// TestOnlyDispatchCountsLiveOutsideTokens checks that only Dispatch can read the count, that
// only live tokens listing the project count, the operator entry's among them, while a token whose
// identity is the project's own (own_project) does not, that revocation and expiry change the count
// and latest expiry, and that every answer says it counted outside tokens and whether the broker
// lists the project's Legion daemon.
func TestOnlyDispatchCountsLiveOutsideTokens(t *testing.T) {
	t.Parallel()

	ts, reviewToken, listenerToken := newGrantLogServer(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	personExpiry := now.Add(time.Hour)
	operatorEntryExpiry := now.Add(90 * time.Minute)
	restrictedExpiry := now.Add(2 * time.Hour)
	consentedExpiry := now.Add(3 * time.Hour)
	narrowedExpiry := now.Add(4 * time.Hour)
	ignoredExpiry := now.Add(5 * time.Hour)
	for _, row := range []struct {
		signature, scope, projects, own string
		active, developerBox            bool
		expires                         time.Time
	}{
		{"box-priv", oauthwire.ProjectScopePerson, "PRIV", "", true, true, personExpiry},
		{"restricted-box-priv", oauthwire.ProjectScopePerson, "PRIV", "", true, true, restrictedExpiry},
		{"consented-acme-priv", oauthwire.ProjectScopeConsented, "ACME PRIV", "", true, true, consentedExpiry},
		{"operator-entry-priv", oauthwire.ProjectScopeNamed, "PRIV", "", true, false, operatorEntryExpiry},
		{"daemon-priv", oauthwire.ProjectScopeNamed, "PRIV", "PRIV", true, false, ignoredExpiry},
		{"revoked-priv", oauthwire.ProjectScopePerson, "PRIV", "", false, true, ignoredExpiry},
		{"expired-priv", oauthwire.ProjectScopePerson, "PRIV", "", true, true, now.Add(-time.Hour)},
		{"box-acme", oauthwire.ProjectScopePerson, "ACME", "", true, true, ignoredExpiry},
	} {
		if _, err := ts.Store.Pool.Exec(ctx, `insert into oauth_access_tokens (signature, request_id, request, active, expires_at)
			values ($1, $1, jsonb_build_object('session', jsonb_build_object('extra',
				jsonb_strip_nulls(jsonb_build_object('project_scope', $2::text, 'projects', $3::text, $6::text, case when $7::boolean then true end,
					$8::text, nullif($9::text, ''))))), $4, $5)`,
			row.signature, row.scope, row.projects, row.active, row.expires, oauthwire.ClaimDeveloperBox, row.developerBox, oauthwire.ClaimOwnProject, row.own); err != nil {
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
			values ($1, $1, jsonb_build_object('session', jsonb_build_object('extra',
				jsonb_build_object('project_scope', $2::text, 'projects', 'PRIV', $5::text, true))), true, $3, 'test-thumbprint', $4)`,
			row.signature, oauthwire.ProjectScopeReadPerson, row.expires, row.subject, oauthwire.ClaimDeveloperBox); err != nil {
			t.Fatalf("insert narrowed token %s: %v", row.signature, err)
		}
	}

	count := func(bearer, query string) (int, []byte) {
		t.Helper()
		return ts.req(t, http.MethodGet, "/v1/admin/machine-tokens"+query, map[string]string{"Authorization": "Bearer " + bearer}, nil)
	}
	assertCount := func(project string, wantLive int, wantLast time.Time, wantDaemon bool, why string) {
		t.Helper()
		status, body := count(ts.uiToken, "?project="+project)
		if status != http.StatusOK {
			t.Fatalf("%s: Dispatch's count of %s = %d %s, want 200", why, project, status, body)
		}
		answer := decode[struct {
			Project       string          `json:"project"`
			LiveTokens    *int            `json:"live_tokens"`
			LastExpiresAt json.RawMessage `json:"last_expires_at"`
			Counted       string          `json:"counted"`
			DaemonListed  *bool           `json:"daemon_listed"`
		}](t, body)
		last := "null"
		if !wantLast.IsZero() {
			last = strconv.Quote(wantLast.Format(time.RFC3339))
		}
		if answer.Project != project || answer.LiveTokens == nil || *answer.LiveTokens != wantLive || string(answer.LastExpiresAt) != last ||
			answer.Counted != "outside" || answer.DaemonListed == nil || *answer.DaemonListed != wantDaemon {
			t.Fatalf("%s: Dispatch's count of %s = %s, want project %s, live_tokens %d, last_expires_at %s, counted outside and daemon_listed %t",
				why, project, body, project, wantLive, last, wantDaemon)
		}
	}

	assertCount("PRIV", 5, narrowedExpiry, false, "only the live outside tokens that list PRIV count: the restricted member's and the operator entry's, and not the token of PRIV's own identity")
	assertCount("NONE", 0, time.Time{}, false, "no token lists NONE")
	assertCount(ciphertest.ExchangeProject, 0, time.Time{}, true, "no token lists "+ciphertest.ExchangeProject+", whose daemon an account entry lists")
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
	assertCount("PRIV", 4, consentedExpiry, false, "revoking the read-person token leaves the three ordinary developer-box tokens and the operator entry's")
	if _, err := ts.Store.Pool.Exec(ctx, `update oauth_access_tokens set active = false where signature = 'consented-acme-priv'`); err != nil {
		t.Fatalf("revoke the consented token: %v", err)
	}
	assertCount("PRIV", 3, restrictedExpiry, false, "revoking the consented token leaves the two machine-login tokens and the operator entry's")
	if _, err := ts.Store.Pool.Exec(ctx, `update oauth_access_tokens set expires_at = now() - interval '1 second' where signature = 'box-priv'`); err != nil {
		t.Fatalf("expire the person token: %v", err)
	}
	assertCount("PRIV", 2, restrictedExpiry, false, "expiring the person token leaves the restricted member's token and the operator entry's")
	if _, err := ts.Store.Pool.Exec(ctx, `update oauth_access_tokens set expires_at = now() - interval '1 second' where signature = 'restricted-box-priv'`); err != nil {
		t.Fatalf("expire the restricted member's token: %v", err)
	}
	assertCount("PRIV", 1, operatorEntryExpiry, false, "expiring the restricted member's token leaves the operator entry's")
	if _, err := ts.Store.Pool.Exec(ctx, `update oauth_access_tokens set expires_at = now() - interval '1 second' where signature = 'operator-entry-priv'`); err != nil {
		t.Fatalf("expire the operator entry's token: %v", err)
	}
	assertCount("PRIV", 0, time.Time{}, false, "expiring the last live outside token leaves no count or expiry, whatever PRIV's own identity holds")
}
