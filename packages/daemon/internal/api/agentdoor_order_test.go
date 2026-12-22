package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// agentDoor refuses every grant an action does not take before the claim is looked up, so nothing
// of any claim is read for it (agentDoor's comment), and a claim the body names is judged by its
// form alone before that. The test serves the door from a daemon that cannot read the record,
// where the lookup (workerToken) fails: an architect's grant is still refused 403
// CONTROLLER_REQUIRED at each of the five actions other than the resume, with a claim named or
// not. The resume takes the grant of the architect that owns the issue, and judges that owner
// before the lookup too: on this daemon the owner read fails, 500 RECORD_UNAVAILABLE, and the
// lookup is never reached. The controller's grant is the control: it passes the grant check,
// reaches the lookup on the same daemon and is refused 500 CLAIM_TOKEN_FAILED, so the architect's
// answers come from the order of the checks, not from a lookup that happened to succeed.
func TestAnArchitectsGrantIsRefusedBeforeTheClaimIsLookedUp(t *testing.T) {
	h := newHarness(t)
	grants := credential.New(nil)
	server := func(withRecord bool) http.Handler {
		opts := Options{Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
			Controller: h.store, Grants: grants, Releaser: h.runtime, Trees: h.store}
		if withRecord {
			opts.Pool, opts.Record = h.store.Pool(), record.NewStore()
		}
		return NewServer("127.0.0.1", 8437, opts).Handler
	}
	withRecord, withoutRecord := server(true), server(false)
	h.handler = withRecord
	architect := treeArchitect(t, h)
	for _, op := range agentDoorActions {
		for _, named := range []string{"", "legion-legion-legion-209-tester"} {
			t.Run(op.name+"/claim "+named, func(t *testing.T) {
				h.handler = withRecord
				architectGrant, controllerGrantID := architect.grant(t), controllerGrant(t, h).GrantID
				h.handler = withoutRecord
				ask := func(grant string) ClaimRequest {
					return ClaimRequest{GrantID: grant, Issue: "LEGION-209", Role: string(claim.RoleImplementer), Claim: named}
				}
				if op.name == "resume" {
					refusedSaying(t, h.request(http.MethodPost, op.route, ask(architectGrant), nil),
						http.StatusInternalServerError, "RECORD_UNAVAILABLE", "The daemon could not read the architect that owns LEGION-209. Nothing of the claim changed.")
				} else {
					refusedSaying(t, h.request(http.MethodPost, op.route, ask(architectGrant), nil),
						http.StatusForbidden, "CONTROLLER_REQUIRED", op.as.name+" requires a controller grant")
				}
				recorder := h.request(http.MethodPost, op.route, ask(controllerGrantID), nil)
				if recorder.Code != http.StatusInternalServerError || !strings.Contains(recorder.Body.String(), "CLAIM_TOKEN_FAILED") {
					t.Fatalf("the controller's %s on a daemon that cannot read the record = %d %s, want 500 CLAIM_TOKEN_FAILED: the lookup runs once the grant passes",
						op.name, recorder.Code, recorder.Body)
				}
			})
		}
	}
}

func TestAControllersNamedClaimSuspensionCancelsItsStart(t *testing.T) {
	h := newHarness(t)
	const issue = "LEGION-208"
	role := claim.RoleImplementer
	token := freshSessionToken(t, issue, role)
	if _, err := h.store.OpenTreeLifecycle(h.ctx, testProject, issue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the tree: %v", err)
	}
	m, _, _, err := h.supervisor.Create(h.ctx, supervise.Claim{
		Token: token, Project: testProject, Tree: issue, Issue: issue, Role: role, State: supervise.StateQueued,
	}, "role prompt")
	if err != nil {
		t.Fatalf("create %s: %v", token, err)
	}
	req := ClaimRequest{GrantID: controllerGrant(t, h).GrantID, Issue: issue, Role: string(role), Claim: string(token)}

	started, release, cut := make(chan struct{}), make(chan struct{}), make(chan struct{})
	h.runtime.OnSpawn = func(ctx context.Context) error {
		close(started)
		select {
		case <-ctx.Done():
			close(cut)
			return ctx.Err()
		case <-release:
			return nil
		}
	}
	_, launchDone := m.HandleStart(h.ctx, supervise.RequestSpawn{Claim: token})
	bound := func() time.Duration { return testwait.Bounded(t, 30*time.Second, time.Second) }
	var suspensionDone chan struct{}
	t.Cleanup(func() {
		close(release)
		_ = testwait.ReceiveWithin(t, bound(), "the launch decision", "cleanup released the runtime", launchDone)
		if suspensionDone != nil {
			testwait.ReceiveWithin(t, bound(), "the suspension decision", "cleanup released the runtime", suspensionDone)
		}
	})
	testwait.ReceiveWithin(t, bound(), "the launch at the runtime", "the launch must hold the machine's lock", started)

	answer := make(chan *httptest.ResponseRecorder, 1)
	suspensionDone = make(chan struct{})
	go func() {
		defer close(suspensionDone)
		answer <- h.request(http.MethodPost, "/legion/v1/agents/suspend", req, nil)
	}()
	got := testwait.ReceiveWithin(t, bound(), "the named suspension's answer", "it must cancel the blocked launch", answer)
	if got.Code != http.StatusOK {
		t.Fatalf("the named suspension = %d %s, want 200", got.Code, got.Body)
	}
	select {
	case <-cut:
	default:
		t.Fatal("the suspension answered without cancelling the launch")
	}
	if c := h.stored(token); c.State != supervise.StateSuspended || c.SuspendedBy != supervise.SuspendedByController || c.Locator != nil {
		t.Fatalf("the claim is %s by %q with locator %+v, want suspended by the controller without a locator", c.State, c.SuspendedBy, c.Locator)
	}
}
