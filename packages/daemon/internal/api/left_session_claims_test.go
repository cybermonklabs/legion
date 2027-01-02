package api

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

type leftRelease struct {
	issue, session string
}

func queuedLeftReleases(t *testing.T, h *harness) []leftRelease {
	t.Helper()
	rows, err := h.store.Pool().Query(h.ctx, `select id, kind, issue, payload from outbox where kind = $1 order by id`,
		string(record.OutboxKindClaimRelease))
	if err != nil {
		t.Fatalf("read the queued claim releases: %v", err)
	}
	queued, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
		var r record.OutboxRow
		var kind string
		err := row.Scan(&r.ID, &kind, &r.Issue, &r.Payload)
		r.Kind = record.OutboxKind(kind)
		return r, err
	})
	if err != nil {
		t.Fatalf("read the queued claim releases: %v", err)
	}
	released := []leftRelease{}
	for _, row := range queued {
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode the claim release of %s as the claim lane does: %v", row.Issue, err)
		}
		release, ok := payload.(record.ClaimRelease)
		if !ok {
			t.Fatalf("the claim release row of %s decodes to %#v, want a claim release", row.Issue, payload)
		}
		released = append(released, leftRelease{issue: row.Issue, session: release.Session})
	}
	return released
}

type releaseTold struct {
	issue   string
	visible int
}

func releasingLeftSessions(t *testing.T, h *harness) func() []releaseTold {
	t.Helper()
	var mu sync.Mutex
	told := []releaseTold{}
	h.store.ReleaseLeftSessionClaims(func(issue string) {
		var visible int
		if err := h.store.Pool().QueryRow(context.Background(), `select count(*) from outbox where kind = $1 and issue = $2`,
			string(record.OutboxKindClaimRelease), issue).Scan(&visible); err != nil {
			t.Errorf("read the claim releases of %s when the store told it: %v", issue, err)
		}
		mu.Lock()
		defer mu.Unlock()
		told = append(told, releaseTold{issue: issue, visible: visible})
	})
	return func() []releaseTold {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(told)
	}
}

func operatorOn(t *testing.T, h *harness, token claim.Token, action string, body any, want ...int) {
	t.Helper()
	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/"+action, body)
	if !slices.Contains(want, recorder.Code) {
		t.Fatalf("legion claims %s of %s = %d, want one of %v; body %s", action, token, recorder.Code, want, recorder.Body)
	}
}

func controllerOn(t *testing.T, h *harness, route, issue string, role claim.Role, want ...int) {
	t.Helper()
	recorder := h.request(http.MethodPost, route, ClaimRequest{GrantID: controllerGrant(t, h).GrantID, Issue: issue, Role: string(role)}, nil)
	if !slices.Contains(want, recorder.Code) {
		t.Fatalf("the controller's %s of %s's %s = %d, want one of %v; body %s", route, issue, role, recorder.Code, want, recorder.Body)
	}
}

func failedController(t *testing.T, h *harness) claim.Token {
	t.Helper()
	token := claim.ControllerToken(testProject)
	if _, _, _, err := h.supervisor.Create(h.ctx, supervise.Claim{
		Token: token, Project: testProject, Role: claim.RoleController, Generation: 1, State: supervise.StateFailed,
		Session: "ses_controller", SessionFile: "/sessions/ses_controller.jsonl", FailureCause: supervise.CauseProviderError,
		Failure: "a provider error that cannot clear ended this claim's turn",
	}); err != nil {
		t.Fatalf("create the failed controller: %v", err)
	}
	return token
}

func wantLeftBehind(t *testing.T, h *harness, token claim.Token, session string) {
	t.Helper()
	settled(h, token)
	if stored := h.stored(token); stored.Session == session || stored.Abandoned.Session != session {
		t.Fatalf("%s records session %q and abandoned %q after the route, want %s left behind; this proves nothing",
			token, stored.Session, stored.Abandoned.Session, session)
	}
}

type leftSessionRoute struct {
	name  string
	leave func(t *testing.T, h *harness) (token claim.Token, issue, session string)
}

var leftSessionRoutes = []leftSessionRoute{
	{"the operator's legion claims retry --fresh-session, of a ready worker: the machine's one decision", func(t *testing.T, h *harness) (claim.Token, string, string) {
		token := readyImplementer(t, h)
		operatorOn(t, h, token, "retry", RetryRequest{FreshSession: true}, http.StatusOK, http.StatusAccepted)
		return token, "LEGION-209", "ses_implementer"
	}},
	{"the operator's legion claims retry --fresh-session, of an exhausted worker: the asked retry with a fresh session", func(t *testing.T, h *harness) (claim.Token, string, string) {
		token := exhaustedWorkerInPhase(t, h, claim.RoleImplementer, phase.Implementing)
		operatorOn(t, h, token, "retry", RetryRequest{FreshSession: true}, http.StatusOK, http.StatusAccepted)
		return token, "LEGION-209", "ses_implementer"
	}},
	{"the controller's fresh_session, of a ready worker: the machine's one decision", func(t *testing.T, h *harness) (claim.Token, string, string) {
		token := readyImplementer(t, h)
		controllerOn(t, h, "/legion/v1/claims/fresh-session", "LEGION-209", claim.RoleImplementer, http.StatusOK)
		return token, "LEGION-209", "ses_implementer"
	}},
	{"the controller's fresh_session, of an exhausted worker: the asked retry with a fresh session", func(t *testing.T, h *harness) (claim.Token, string, string) {
		token := exhaustedWorkerInPhase(t, h, claim.RoleImplementer, phase.Implementing)
		controllerOn(t, h, "/legion/v1/claims/fresh-session", "LEGION-209", claim.RoleImplementer, http.StatusOK, http.StatusAccepted)
		return token, "LEGION-209", "ses_implementer"
	}},
}

func TestASessionTheDaemonLeavesBehindHasItsClaimReleasedOnEveryRoute(t *testing.T) {
	t.Parallel()
	for _, route := range leftSessionRoutes {
		t.Run(route.name, func(t *testing.T) {
			h := newHarness(t)
			told := releasingLeftSessions(t, h)

			token, issue, left := route.leave(t, h)

			wantLeftBehind(t, h, token, left)
			if got, want := queuedLeftReleases(t, h), []leftRelease{{issue: issue, session: left}}; !slices.Equal(got, want) {
				t.Errorf("the route that left %s behind queued the claim releases %+v, want %+v", left, got, want)
			}
			if got, want := told(), []releaseTold{{issue: issue, visible: 1}}; !slices.Equal(got, want) {
				t.Errorf("the store told its wake %+v, want %+v: %s once, its row committed", got, want, issue)
			}
		})
	}
}
