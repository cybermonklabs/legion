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
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func retiredControllerRegistrationOutcome(t *testing.T, keep, launched bool, session string) (int, string) {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	trace := &claimsTrace{}
	st, err := store.OpenTraced(ctx, pool.Config().ConnString(), trace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.store, sup.deps.Store = st, st
	sup.keepRetiredMachines = keep
	token := claim.ControllerToken("legion")
	const bootToken = "old-controller-boot-token"
	c := supervise.Claim{Token: token, Project: "legion", Role: claim.RoleController, State: supervise.StateRetired,
		Session: "ses-fixed", Generation: 1, BootTokenHash: supervise.HashBootToken(bootToken)}
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	_, release, found, err := sup.MachineOf(ctx, token)
	if err != nil || !found || release == nil {
		t.Fatalf("load retired controller: found=%t err=%v", found, err)
	}
	release()
	want := 0
	if keep {
		want = 1
	}
	if got := sup.count(); got != want {
		t.Fatalf("keep=%t: got %d machines, want %d", keep, got, want)
	}
	server := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: sup, Project: "legion", DispatchProject: "LEGION",
		BootTokens: api.NewBootTokens(st), ControllerLaunched: launched, Pool: pool, Record: record.NewStore(), Trees: st, Log: quietLogger()})
	body, err := json.Marshal(claim.RegisterRequest{BootToken: bootToken, SessionID: session, OmpSessionFile: "/sessions/stale.jsonl",
		AgentID: "agent", PluginContract: api.DaemonAPIVersion()})
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	mark := trace.mark()
	server.Handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/legion/v1/claims/register", strings.NewReader(string(body))))
	sent := trace.since(mark)
	if !keep {
		if got := sup.count(); got != 0 {
			t.Fatalf("registration retained %d machines, want none", got)
		}
		reads := claimsReads(t, sent)
		if n := countReads(reads, "internal/store Store.ClaimOfProjectTx 1"); n != 1 {
			t.Errorf("evicted controller registration made %d token-scoped reads, want one: %v", n, reads)
		}
	}
	stored, found, err := st.ClaimOfProject(ctx, "legion", token)
	if err != nil || !found || stored.State != supervise.StateRetired || stored.Session != c.Session {
		t.Fatalf("after controller registration: found=%t claim=%+v err=%v", found, stored, err)
	}
	return response.Code, response.Body.String()
}

func TestRetiredControllerRegistrationMatchesBeforeAndAfterEviction(t *testing.T) {
	t.Parallel()
	operatorMessage := fmt.Sprintf("%s is a launch of the daemon's own controller, and this daemon leaves the controller to its operator (controller: operator)", claim.ControllerToken("legion"))
	for _, tc := range []struct {
		name, session, message string
		launched               bool
	}{
		{"operator different session", "ses-other", operatorMessage, false},
		{"operator same session", "ses-fixed", operatorMessage, false},
		{"daemon different session", "ses-other", claim.SameAgentRefusal.Message, true},
		{"daemon same session", "ses-fixed", "register refused: the claim is retired (the claim is retired)", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			retainedStatus, retainedBody := retiredControllerRegistrationOutcome(t, true, tc.launched, tc.session)
			evictedStatus, evictedBody := retiredControllerRegistrationOutcome(t, false, tc.launched, tc.session)
			if retainedStatus != evictedStatus || retainedBody != evictedBody {
				t.Fatalf("retained: %d %s; evicted: %d %s", retainedStatus, retainedBody, evictedStatus, evictedBody)
			}
			if evictedStatus != http.StatusConflict || !strings.Contains(evictedBody, tc.message) {
				t.Fatalf("retired controller registration = %d %s, want 409 naming %q", evictedStatus, evictedBody, tc.message)
			}
		})
	}
}
