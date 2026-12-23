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
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// retiredReportBootToken is the boot token of the retired claim's last launch, at generation 1.
const retiredReportBootToken = "retired-report-boot-token"

// retiredReportAnswer is what one agent report route answered a retired claim: the status, the
// body, and how many reads of GitHub it made.
type retiredReportAnswer struct {
	status      int
	body        string
	githubReads int
}

// retiredReportOutcome stores one retired claim (session ses-fixed, last launch at generation 1 on
// retiredReportBootToken), builds its machine from the row as a lookup does, keeps the machine in
// memory where keep holds and evicts it otherwise, and sends body to route.
func retiredReportOutcome(t *testing.T, keep bool, route string, body any) retiredReportAnswer {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(sup, st, keep)
	token := mustClaimToken(t, "LEGION-209", claim.RoleTester)
	c := supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-209", Issue: "LEGION-209", Role: claim.RoleTester,
		State: supervise.StateRetired, Session: "ses-fixed", SessionFile: "/sessions/fixed.jsonl", Generation: 1,
		BootTokenHash: supervise.HashBootToken(retiredReportBootToken)}
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	loadRetiredMachine(t, sup, token)
	requireRetiredMachines(t, sup, keep)
	var answer retiredReportAnswer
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

// Every report route an agent of a retired claim can still call — a pane left running from its
// last launch, by that launch's boot token, or its session, by the secret retirement cleared —
// answers the same whether the daemon still holds the claim's machine or has evicted it: the same
// status, the same body, and the same reads of GitHub. The boot-token routes are asked for the
// launch's own generation and another, registration for the recorded session and another, and the
// owed read for the recorded session and another. A retired claim's current boot token is refused
// the repository's visibility 409 CLAIM_RETIRED with no read of GitHub, held or evicted
// (claimByBootToken).
func TestEveryRetiredReportMatchesBeforeAndAfterEviction(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, "LEGION-209", claim.RoleTester)
	const wrongSecret = "not-the-secret"
	for _, tc := range []struct {
		name, route string
		body        any
	}{
		{"turn outcome, boot token, launch generation", "/legion/v1/claims/turn-outcome",
			claim.TurnOutcomeRequest{BootCaller: claim.BootCaller{BootToken: retiredReportBootToken}, Generation: 1, Sequence: 1, Outcome: claim.TurnClean}},
		{"turn outcome, boot token, other generation", "/legion/v1/claims/turn-outcome",
			claim.TurnOutcomeRequest{BootCaller: claim.BootCaller{BootToken: retiredReportBootToken}, Generation: 2, Sequence: 1, Outcome: claim.TurnClean}},
		{"turn outcome, secret", "/legion/v1/claims/turn-outcome",
			claim.TurnOutcomeRequest{AgentCaller: claim.AgentCaller{ClaimToken: token, SessionID: "ses-fixed", Secret: wrongSecret}, Generation: 1, Sequence: 1, Outcome: claim.TurnClean}},
		{"repository visibility, launch generation", "/legion/v1/repositories/visibility",
			api.RepositoryVisibilityRequest{BootToken: retiredReportBootToken, Generation: 1, Repository: "acme/widgets"}},
		{"repository visibility, other generation", "/legion/v1/repositories/visibility",
			api.RepositoryVisibilityRequest{BootToken: retiredReportBootToken, Generation: 2, Repository: "acme/widgets"}},
		{"register, recorded session", "/legion/v1/claims/register",
			claim.RegisterRequest{BootToken: retiredReportBootToken, SessionID: "ses-fixed", OmpSessionFile: "/sessions/fixed.jsonl", AgentID: "agent", PluginContract: api.DaemonAPIVersion()}},
		{"register, other session", "/legion/v1/claims/register",
			claim.RegisterRequest{BootToken: retiredReportBootToken, SessionID: "ses-other", OmpSessionFile: "/sessions/other.jsonl", AgentID: "agent", PluginContract: api.DaemonAPIVersion()}},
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
		{"wait", "/legion/v1/claims/wait",
			api.WaitRequest{ClaimToken: token, SessionID: "ses-fixed", Secret: wrongSecret, WaitingOn: "ci", WakeAt: "2026-12-18T00:00:00Z"}},
		{"wait news", "/legion/v1/claims/wait-news", api.WaitNewsRequest{ClaimToken: token, SessionID: "ses-fixed", Secret: wrongSecret, WaitID: "w1"}},
		{"release records", "/legion/v1/claims/release-records",
			api.ReleaseRecordsRequest{ClaimToken: token, Secret: wrongSecret, Since: "2026-12-01T00:00:00Z"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			held := retiredReportOutcome(t, true, tc.route, tc.body)
			evicted := retiredReportOutcome(t, false, tc.route, tc.body)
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

// A retired claim's current boot token is refused the repository's visibility for its own launch's
// generation, 409 CLAIM_RETIRED naming the refused read, with no read of GitHub, while the daemon
// still holds the claim's machine as after it evicted the machine.
func TestARetiredClaimsVisibilityReadIsRefusedHeldOrEvicted(t *testing.T) {
	t.Parallel()
	request := api.RepositoryVisibilityRequest{BootToken: retiredReportBootToken, Generation: 1, Repository: "acme/widgets"}
	for _, keep := range []bool{true, false} {
		got := retiredReportOutcome(t, keep, "/legion/v1/repositories/visibility", request)
		if got.status != http.StatusConflict || !strings.Contains(got.body, claim.RetiredClaimCode) ||
			!strings.Contains(got.body, "the read was refused") || got.githubReads != 0 {
			t.Errorf("keep=%t: visibility = %d %s (GitHub reads %d), want 409 %s naming the refused read and no read",
				keep, got.status, got.body, got.githubReads, claim.RetiredClaimCode)
		}
	}
}
