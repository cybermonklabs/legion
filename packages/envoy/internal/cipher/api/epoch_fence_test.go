// epoch_fence_test.go drives the Legion epoch fence on the real broker api_test.go mounts: the
// raise route, POST /v1/legion-epoch/raise, which a daemon's ServiceAccount calls with the epoch it
// leads at, and which revokes the older epochs' grants of that account and project.
package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/api"
)

// wireLegionEpochRaised is POST /v1/legion-epoch/raise's answer as a daemon reads it.
type wireLegionEpochRaised struct {
	Project       string   `json:"project"`
	Epoch         int64    `json:"epoch"`
	GrantsRevoked []string `json:"grants_revoked"`
	RequestsEnded []string `json:"requests_ended"`
	WaitedFor     []string `json:"waited_for"`
}

// raiseLegionEpoch posts a raise with bearer as the calling service's own ServiceAccount token
// and epoch as its one Legion-Epoch field line, none when epoch is "".
func (ts *testServer) raiseLegionEpoch(t *testing.T, bearer, epoch string) (int, []byte) {
	t.Helper()
	headers := map[string]string{"Authorization": "Bearer " + bearer}
	if epoch != "" {
		headers["Legion-Epoch"] = epoch
	}
	return ts.req(t, http.MethodPost, "/v1/legion-epoch/raise", headers, nil)
}

// epochGrant writes a granted request of a session under the launcher login of subject, stamped
// with project and epoch as a request made with a Legion-Epoch header stores them, and its live
// grant, and answers the grant's id. It writes the rows directly, since the writes that store an
// epoch are not this test's.
func (ts *testServer) epochGrant(t *testing.T, subject, project string, epoch int64) string {
	t.Helper()
	ctx := context.Background()
	login, enrollment, request, grant := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	steps := []struct {
		what string
		sql  string
		args []any
	}{
		{"the launcher login of " + subject, `insert into launcher_credentials (id, service, subject, host, key_thumbprint, public_jwk, expires_at)
			values ($1, 'legion-daemon', $2, 'test-host', $3, '{}'::jsonb, now() + interval '30 days')`, []any{login, subject, "thumbprint-" + login.String()}},
		{"a pod enrollment under it", `insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at)
			values ($1, 'pod', $2, $3, $4, now() + interval '1 hour')`, []any{enrollment, "pod-" + enrollment.String(), "thumbprint-" + enrollment.String(), login}},
		{"its granted request", `insert into requests (id, enrollment_id, reason, state, rules_version, lifetime_seconds, legion_project, legion_epoch)
			values ($1, $2, 'test fixture', 'granted', 'v1', 3600, $3, $4)`, []any{request, enrollment, project, epoch}},
		{"its grant", `insert into grants (id, request_id, enrollment_id, expires_at) values ($1, $2, $3, now() + interval '1 hour')`, []any{grant, request, enrollment}},
	}
	for _, step := range steps {
		if _, err := ts.Store.Pool.Exec(ctx, step.sql, step.args...); err != nil {
			t.Fatalf("insert %s: %v", step.what, err)
		}
	}
	return grant.String()
}

// TestTheRaiseRouteRefusesAPersonAndAMalformedEpoch: POST /v1/legion-epoch/raise is a service's
// route (serviceAuth), so an account BROKER_POD_OPERATORS maps to a person is refused 403
// PERSON_ACCOUNT; a raise names its epoch in one Legion-Epoch field line of <project>/<epoch>, so
// one with none, or a malformed one, is 400 EPOCH_INPUT; and none of those moves a fence. A raise
// to 5 answers 200 with its project, its epoch, the ids of the grants it revoked (an epoch-4 grant
// of the daemon's, and not another daemon's) and the writes it waited for, and a raise below the
// fence then is 409 STALE_EPOCH naming the project, the sent epoch and the fence's.
func TestTheRaiseRouteRefusesAPersonAndAMalformedEpoch(t *testing.T) {
	t.Parallel()
	const (
		personAccount = "system:serviceaccount:people:raiser"
		personService = "person-raiser"
		personLogin   = "raiser@example.com"
	)
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.Enroll.ServiceLogins[personAccount] = personService
		d.Enroll.PodOperators = map[string]string{personAccount: personLogin}
	})
	daemon := ts.accountToken(t, daemonAccount, "", time.Hour)
	fences := func() int {
		t.Helper()
		var n int
		if err := ts.Store.Pool.QueryRow(context.Background(), `select count(*) from legion_epoch_fences`).Scan(&n); err != nil {
			t.Fatalf("count the fence rows: %v", err)
		}
		return n
	}

	if status, body := ts.raiseLegionEpoch(t, ts.accountToken(t, personAccount, "", time.Hour), "INFRA/5"); status != http.StatusForbidden || decode[wireError](t, body).Code != "PERSON_ACCOUNT" {
		t.Errorf("a raise by %s, which BROKER_POD_OPERATORS maps to a person = %d %s; want 403 PERSON_ACCOUNT", personAccount, status, body)
	}
	for name, epoch := range map[string]string{"no Legion-Epoch header": "", "INFRA/x": "INFRA/x", "INFRA/0": "INFRA/0"} {
		if status, body := ts.raiseLegionEpoch(t, daemon, epoch); status != http.StatusBadRequest || decode[wireError](t, body).Code != "EPOCH_INPUT" {
			t.Errorf("a raise with %s = %d %s; want 400 EPOCH_INPUT", name, status, body)
		}
	}
	if n := fences(); n != 0 {
		t.Fatalf("the refused raises wrote %d fence rows; want none", n)
	}

	older := ts.epochGrant(t, daemonAccount, "INFRA", 4)
	another := ts.epochGrant(t, otherDaemonAccount, "INFRA", 4)
	status, body := ts.raiseLegionEpoch(t, daemon, "INFRA/5")
	if status != http.StatusOK {
		t.Fatalf("the daemon's raise to INFRA/5 = %d %s; want 200", status, body)
	}
	raised := decode[wireLegionEpochRaised](t, body)
	if raised.Project != "INFRA" || raised.Epoch != 5 || !slices.Equal(raised.GrantsRevoked, []string{older}) || raised.RequestsEnded == nil || len(raised.RequestsEnded) != 0 {
		t.Errorf("the raise's answer = %+v; want project INFRA, epoch 5, the epoch-4 grant %s revoked and no request ended", raised, older)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || string(fields["waited_for"]) != "[]" {
		t.Errorf("the raise's answer names waited_for %s (%v); want [], the drain's list of the writes it waited for", fields["waited_for"], err)
	}
	for grant, want := range map[string]bool{older: true, another: false} {
		var revoked bool
		if err := ts.Store.Pool.QueryRow(context.Background(), `select revoked_at is not null from grants where id=$1`, grant).Scan(&revoked); err != nil {
			t.Fatalf("read grant %s: %v", grant, err)
		}
		if revoked != want {
			t.Errorf("grant %s revoked = %t after the daemon's raise; want %t", grant, revoked, want)
		}
	}

	status, body = ts.raiseLegionEpoch(t, daemon, "INFRA/4")
	if refusal := decode[wireError](t, body); status != http.StatusConflict || refusal.Code != "STALE_EPOCH" ||
		!strings.Contains(refusal.Error, "INFRA/4") || !strings.Contains(refusal.Error, "epoch 5") {
		t.Errorf("a raise to INFRA/4 over the fence at 5 = %d %s; want 409 STALE_EPOCH naming INFRA/4 and the fence's epoch 5", status, body)
	}
}
