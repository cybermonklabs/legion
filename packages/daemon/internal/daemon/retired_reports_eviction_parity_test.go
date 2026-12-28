package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const overReportBootToken = "over-report-boot-token"

type overReportAnswer struct {
	status      int
	body        string
	githubReads int
}

func overReportOutcome(t *testing.T, keep bool, route string, body any) overReportAnswer {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	putOutboxIssue(t, pool, record.NewStore(), runningRoot("LEGION-209", phase.Testing))
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(sup, st, keep)
	token := mustClaimToken(t, "LEGION-209", claim.RoleTester)
	putOverClaim(t, st, pool, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-209", Issue: "LEGION-209", Role: claim.RoleTester,
		Session: "ses-fixed", SessionFile: "/sessions/fixed.jsonl", Generation: 1,
		BootTokenHash: supervise.HashBootToken(overReportBootToken)})
	loadOverMachine(t, sup, token)
	requireOverMachines(t, sup, keep)
	var answer overReportAnswer
	server := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: sup, Project: "legion", DispatchProject: "LEGION",
		BootTokens: api.NewBootTokens(st), Pool: pool, Record: record.NewStore(), Trees: st, Log: quietLogger(),
		Served: func(ghrepo.Repository) bool { return true },
		RepositoryVisibility: func(context.Context, ghrepo.Repository) (string, time.Time, error) {
			answer.githubReads++
			return "public", time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC), nil
		},
	})
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	server.Handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, route, strings.NewReader(string(raw))))
	answer.status, answer.body = response.Code, strings.TrimSpace(response.Body.String())
	return answer
}

func TestEveryOverClaimsReportMatchesBeforeAndAfterEviction(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, "LEGION-209", claim.RoleTester)
	const wrongSecret = "not-the-secret"
	for _, tc := range []struct {
		name, route string
		body        any
	}{
		{"turn outcome, boot token, launch generation", "/legion/v1/claims/turn-outcome",
			claim.TurnOutcomeRequest{BootCaller: claim.BootCaller{BootToken: overReportBootToken}, Generation: 1, Sequence: 1, Outcome: claim.TurnClean}},
		{"turn outcome, boot token, other generation", "/legion/v1/claims/turn-outcome",
			claim.TurnOutcomeRequest{BootCaller: claim.BootCaller{BootToken: overReportBootToken}, Generation: 2, Sequence: 1, Outcome: claim.TurnClean}},
		{"turn outcome, secret", "/legion/v1/claims/turn-outcome",
			claim.TurnOutcomeRequest{AgentCaller: claim.AgentCaller{ClaimToken: token, SessionID: "ses-fixed", Secret: wrongSecret}, Generation: 1, Sequence: 1, Outcome: claim.TurnClean}},
		{"repository visibility, launch generation", "/legion/v1/repositories/visibility",
			api.RepositoryVisibilityRequest{BootToken: overReportBootToken, Generation: 1, Repository: "acme/widgets"}},
		{"repository visibility, other generation", "/legion/v1/repositories/visibility",
			api.RepositoryVisibilityRequest{BootToken: overReportBootToken, Generation: 2, Repository: "acme/widgets"}},
		{"register, recorded session", "/legion/v1/claims/register",
			claim.RegisterRequest{BootToken: overReportBootToken, SessionID: "ses-fixed", OmpSessionFile: "/sessions/fixed.jsonl", AgentID: "agent", PluginContract: api.DaemonAPIVersion()}},
		{"register, other session", "/legion/v1/claims/register",
			claim.RegisterRequest{BootToken: overReportBootToken, SessionID: "ses-other", OmpSessionFile: "/sessions/other.jsonl", AgentID: "agent", PluginContract: api.DaemonAPIVersion()}},
		{"ready", "/legion/v1/claims/ready", claim.ReadyRequest{ClaimToken: token, SessionID: "ses-fixed", Secret: wrongSecret, Generation: 1}},
		{"ready for update", "/legion/v1/claims/ready-for-update",
			claim.ReadyForUpdateRequest{ClaimToken: token, SessionID: "ses-fixed", Secret: wrongSecret, Generation: 1, Round: "r1"}},
		{"exit", "/legion/v1/claims/exit", claim.ExitRequest{ClaimToken: token, SessionID: "ses-fixed", Secret: wrongSecret, Generation: 1, Reason: "done"}},
		{"activity", "/legion/v1/claims/activity",
			claim.ActivityRequest{ClaimToken: token, SessionID: "ses-fixed", Secret: wrongSecret, Activity: claim.SessionActivity{At: time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)}}},
		{"owed, recorded session", "/legion/v1/claims/owed", api.OwedRequest{ClaimToken: token, SessionID: "ses-fixed", Secret: wrongSecret}},
		{"owed, other session", "/legion/v1/claims/owed", api.OwedRequest{ClaimToken: token, SessionID: "ses-other", Secret: wrongSecret}},
		{"task, recorded session", "/legion/v1/claims/task", api.ClaimTaskRequest{ClaimToken: token, SessionID: "ses-fixed", Secret: wrongSecret}},
		{"task, other session", "/legion/v1/claims/task", api.ClaimTaskRequest{ClaimToken: token, SessionID: "ses-other", Secret: wrongSecret}},
		{"turn ask, recorded session", "/legion/v1/claims/turn-ask", api.TurnAskRequest{ClaimToken: token, SessionID: "ses-fixed", Secret: wrongSecret, Ask: "turn"}},
		{"turn ask, other session", "/legion/v1/claims/turn-ask", api.TurnAskRequest{ClaimToken: token, SessionID: "ses-other", Secret: wrongSecret, Ask: "turn"}},
		{"wait", "/legion/v1/claims/wait",
			api.WaitRequest{ClaimToken: token, SessionID: "ses-fixed", Secret: wrongSecret, WaitingOn: "ci", WakeAt: "2026-12-18T00:00:00Z"}},
		{"wait news", "/legion/v1/claims/wait-news", api.WaitNewsRequest{ClaimToken: token, SessionID: "ses-fixed", Secret: wrongSecret, WaitID: "w1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			held := overReportOutcome(t, true, tc.route, tc.body)
			evicted := overReportOutcome(t, false, tc.route, tc.body)
			if held != evicted {
				t.Fatalf("held and evicted differ:\nheld:    %d %s (GitHub reads %d)\nevicted: %d %s (GitHub reads %d)",
					held.status, held.body, held.githubReads, evicted.status, evicted.body, evicted.githubReads)
			}
			if held.status == http.StatusBadRequest || held.status >= http.StatusInternalServerError {
				t.Fatalf("the request did not reach the claim: %d %s", held.status, held.body)
			}
		})
	}
}

func TestAnOverClaimsVisibilityReadIsRefusedHeldOrEvicted(t *testing.T) {
	t.Parallel()
	request := api.RepositoryVisibilityRequest{BootToken: overReportBootToken, Generation: 1, Repository: "acme/widgets"}
	for _, keep := range []bool{true, false} {
		got := overReportOutcome(t, keep, "/legion/v1/repositories/visibility", request)
		if got.status != http.StatusConflict || !strings.Contains(got.body, claim.RetiredClaimCode) ||
			!strings.Contains(got.body, "the read was refused") || got.githubReads != 0 {
			t.Errorf("keep=%t: visibility = %d %s (GitHub reads %d), want 409 %s naming the refused read and no read",
				keep, got.status, got.body, got.githubReads, claim.RetiredClaimCode)
		}
	}
}
