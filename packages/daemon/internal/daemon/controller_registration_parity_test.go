package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// endedControllerRegistrationOutcome stores the project's controller claim queued, its session
// ses-fixed kept from its last launch at generation 1 on a boot token, builds its machine from the
// row as a lookup does, with over machines kept where keep holds and evicted otherwise, and
// registers on that boot token as session, to a daemon that launches its own controller where
// launched holds and leaves it to its operator otherwise. The controller's claim names no issue,
// so it is never over, and the supervisor holds its machine before and after the registration
// either way.
func endedControllerRegistrationOutcome(t *testing.T, keep, launched bool, session string) (int, string) {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st := openClaimsStore(t, pool)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(sup, st, keep)
	token := claim.ControllerToken("legion")
	const bootToken = "old-controller-boot-token"
	c := supervise.Claim{Token: token, Project: "legion", Role: claim.RoleController, State: supervise.StateQueued,
		Session: "ses-fixed", Generation: 1, BootTokenHash: supervise.HashBootToken(bootToken)}
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	_, release, found, err := sup.MachineOf(ctx, token)
	if err != nil || !found {
		t.Fatalf("keep=%t: load the controller's claim: found=%t err=%v", keep, found, err)
	}
	release()
	if got := sup.count(); got != 1 {
		t.Fatalf("keep=%t: %d machines once the controller's ended claim was loaded, want its one: a claim of no issue is never over", keep, got)
	}
	server := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: sup, Project: "legion", DispatchProject: "LEGION",
		BootTokens: api.NewBootTokens(st), ControllerLaunched: launched, Pool: pool, Record: record.NewStore(), Trees: st, Log: quietLogger()})
	body, err := json.Marshal(claim.RegisterRequest{BootToken: bootToken, SessionID: session, OmpSessionFile: "/sessions/stale.jsonl",
		AgentID: "agent", PluginContract: api.DaemonAPIVersion()})
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	server.Handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/legion/v1/claims/register", strings.NewReader(string(body))))
	if got := sup.count(); got != 1 {
		t.Fatalf("keep=%t: %d machines after the controller's registration, want its one", keep, got)
	}
	stored, found, err := st.ClaimOfProject(ctx, "legion", token)
	if err != nil || !found || stored.State != supervise.StateQueued || stored.Over || stored.Session != c.Session {
		t.Fatalf("after controller registration: found=%t claim=%+v err=%v; want it queued, not over, with its session", found, stored, err)
	}
	return response.Code, response.Body.String()
}

// The controller's claim names no issue, so it is never over (claims_over): its session ended
// (queued, the session kept), the supervisor keeps its machine whether or not it keeps over
// machines, and that machine answers a registration on its last launch's boot token. A daemon that
// leaves the controller to its operator refuses the launch as the operator's, and one that
// launches its own refuses, as every claim's machine does, another session by the same-agent
// rule and the recorded session by the transition table's refusal of a queued claim's
// registration. The control fails if a claim of no issue is ever marked over or evicted.
func TestAnEndedControllerIsNeverOverSoItsKeptMachineAnswersItsRegistration(t *testing.T) {
	t.Parallel()
	operatorMessage := fmt.Sprintf("%s is a launch of the daemon's own controller, and this daemon leaves the controller to its operator (controller: operator)", claim.ControllerToken("legion"))
	for _, tc := range []struct {
		name, session, message string
		launched               bool
	}{
		{"operator different session", "ses-other", operatorMessage, false},
		{"operator same session", "ses-fixed", operatorMessage, false},
		{"daemon different session", "ses-other", claim.SameAgentRefusal.Message, true},
		{"daemon same session", "ses-fixed", "register refused: the claim is queued (no launch has minted a boot token)", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			retainedStatus, retainedBody := endedControllerRegistrationOutcome(t, true, tc.launched, tc.session)
			unkeptStatus, unkeptBody := endedControllerRegistrationOutcome(t, false, tc.launched, tc.session)
			if retainedStatus != unkeptStatus || retainedBody != unkeptBody {
				t.Fatalf("over machines kept: %d %s; not kept: %d %s", retainedStatus, retainedBody, unkeptStatus, unkeptBody)
			}
			if unkeptStatus != http.StatusConflict || !strings.Contains(unkeptBody, tc.message) {
				t.Fatalf("ended controller's registration = %d %s, want 409 naming %q", unkeptStatus, unkeptBody, tc.message)
			}
		})
	}
}
