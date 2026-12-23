package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

// If this test fails because it is brittle, delete it.
// The claim grant finds its claim by one read of the request's issue, tree and session
// (Supervisor.GrantClaim, which reads with the daemon's configured claim project), among the
// fixture's 10,000 retired claims of other issues and trees, poisoned: a grant mints for its own
// claim; a wrong tree, issue, session or secret is refused as on main, 403 INVALID_SESSION_SECRET;
// each request makes exactly one GrantClaim read, naming its own issue, tree and session, and no
// read of every claim of the project; a body whose tree holds a NUL is refused by its decoder,
// 400.
func TestTheGrantFindsItsClaimAmongTenThousandRetiredClaims(t *testing.T) {
	t.Parallel()
	h := newCredentialHarness(t, &tokenSource{})
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	registration := h.registered(boot, "ses_implementer")
	machine, _ := h.supervisor.Machine(token)
	if err := machine.Handle(h.ctx, supervise.RequestReady{Claim: token, Generation: machine.Claim().Generation, Session: "ses_implementer"}); err != nil {
		t.Fatalf("ready: %v", err)
	}
	seedClaims(t, h, pgplan.ClaimsFixture, pgplan.PoisonClaims)
	own := GrantRequest{SessionID: "ses_implementer", Secret: registration.Secret, Tree: "LEGION-208", Issue: "LEGION-208"}
	with := func(change func(*GrantRequest)) GrantRequest {
		req := own
		change(&req)
		return req
	}
	for _, tc := range []struct {
		name   string
		req    GrantRequest
		status int
	}{
		{name: "its own claim", req: own, status: http.StatusOK},
		{name: "a wrong tree", req: with(func(r *GrantRequest) { r.Tree = "LEGION-209" }), status: http.StatusForbidden},
		{name: "a wrong issue", req: with(func(r *GrantRequest) { r.Issue = "LEGION-209" }), status: http.StatusForbidden},
		{name: "a wrong session", req: with(func(r *GrantRequest) { r.SessionID = "ses_other" }), status: http.StatusForbidden},
		{name: "a wrong secret", req: with(func(r *GrantRequest) { r.Secret = "not-the-secret" }), status: http.StatusForbidden},
	} {
		h.supervisor.claimsReads()
		recorder := h.request(http.MethodPost, "/legion/v1/grants", tc.req, nil)
		if recorder.Code != tc.status {
			t.Errorf("%s: the grant = %d, want %d; body %s", tc.name, recorder.Code, tc.status, recorder.Body)
		}
		if tc.status == http.StatusForbidden && !strings.Contains(recorder.Body.String(), "INVALID_SESSION_SECRET") {
			t.Errorf("%s: the refusal %s, want INVALID_SESSION_SECRET as on main", tc.name, recorder.Body)
		}
		want := []string{fmt.Sprintf("GrantClaim(%s, %s, %s)", tc.req.Issue, tc.req.Tree, tc.req.SessionID)}
		if reads := h.supervisor.claimsReads(); !slices.Equal(reads, want) {
			t.Errorf("%s: the grant made the claims reads %q, want %q", tc.name, reads, want)
		}
	}
	nul := with(func(r *GrantRequest) { r.Tree = "LEGION-\x00208" })
	if recorder := h.request(http.MethodPost, "/legion/v1/grants", nul, nil); recorder.Code != http.StatusBadRequest {
		t.Errorf("a grant whose tree holds a NUL = %d, want 400 from its decoder; body %s", recorder.Code, recorder.Body)
	}
}

// claimOfPod is role's claim of issue, its locator naming pod, in state, recording contract.
func claimOfPod(t *testing.T, issue string, role claim.Role, pod string, state supervise.ClaimState, contract int) supervise.Claim {
	t.Helper()
	token, err := claim.NewToken(testProject, issue, role)
	if err != nil {
		t.Fatal(err)
	}
	c := claimInPod(token, pod, contract)
	c.Project, c.Tree, c.Issue, c.Role, c.Generation, c.State = testProject, issue, issue, role, 1, state
	return c
}

// If this test fails because it is brittle, delete it.
// A caller that states no contract is placed by its pod, read from that pod's own claims alone:
// in an issue pod, the claims of the issue its pod names (Supervisor.IssueClaims by that key, a
// key longer than 63 characters included), in any state, so a retired claim that keeps a locator
// naming the pod counts, as on main; in the controller's pod, the controller's claim
// (Supervisor.ReadClaim by its token); and in a repository cache's pod, no claim, so it is served
// the daemon's own body. Over the fixture's 10,000 retired claims of other issues and trees, each
// case makes the one read it names, and its pod's lowest and highest contracts are its own
// claims', not those of another issue's claim recorded in the same pod.
func TestAHeadlessCallerIsPlacedByItsPodsIssue(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	seedClaims(t, h, pgplan.ClaimsFixture)
	long := "LEGION-" + strings.Repeat("7", 70)
	const longPod, controllerPod = "uid-long", "uid-controller"
	controller := claim.ControllerToken(testProject)
	controllerLocator := claimInPod(controller, controllerPod, processReadContract).Locator
	controllerLocator.Sandbox.Container = runtime.ControllerPodContainer
	for _, c := range []supervise.Claim{
		claimOfPod(t, long, claim.RolePlanner, longPod, supervise.StateReady, processReadContract),
		claimOfPod(t, long, claim.RoleImplementer, longPod, supervise.StateRetired, 103),
		// Another issue's claim whose stale locator names the same pod: a read of the pod's issue
		// does not reach it.
		claimOfPod(t, "LEGION-44", claim.RoleImplementer, longPod, supervise.StateRetired, ServingFloor),
		{Token: controller, Project: testProject, Role: claim.RoleController, Generation: 1, State: supervise.StateReady,
			PluginContract: processReadContract, Locator: controllerLocator},
	} {
		if err := h.store.PutClaim(h.ctx, c); err != nil {
			t.Fatalf("put %s: %v", c.Token, err)
		}
	}
	pods := map[string]runtime.CallerPod{
		"10.1.24.7": {UID: longPod, Issue: long},
		"10.1.24.8": {UID: controllerPod, Controller: true},
		"10.1.24.9": {UID: "uid-cache"},
	}
	var logs strings.Builder
	s := &server{log: slog.New(slog.NewTextHandler(&logs, nil)), stopping: context.Background(), supervisor: h.supervisor,
		project: testProject, callerPod: func(addr netip.Addr) (runtime.CallerPod, bool) {
			pod, ok := pods[addr.String()]
			return pod, ok
		}}
	for _, tc := range []struct {
		name, addr      string
		reads           []string
		lowest, highest int
	}{
		{name: "an issue pod whose key is longer than its label", addr: "10.1.24.7", reads: []string{"IssueClaims(" + long + ")"},
			lowest: 103, highest: processReadContract},
		{name: "the controller's pod", addr: "10.1.24.8", reads: []string{"ReadClaim(" + string(controller) + ")"},
			lowest: processReadContract, highest: processReadContract},
		{name: "a repository cache's pod", addr: "10.1.24.9"},
	} {
		request := httptest.NewRequest(http.MethodGet, "/legion/v1/issues/LEGION-208/record", nil)
		request.RemoteAddr = tc.addr + ":41000"
		h.supervisor.claimsReads()
		claims := s.placingClaims(request)
		if logs.Len() > 0 {
			t.Errorf("%s: the placement logged a failure:\n%s", tc.name, logs.String())
			logs.Reset()
		}
		if reads := h.supervisor.claimsReads(); !slices.Equal(reads, tc.reads) {
			t.Errorf("%s: the placement made the claims reads %q, want %q", tc.name, reads, tc.reads)
		}
		lowest, highest, _ := podContracts(claims, pods[tc.addr].UID)
		if lowest != tc.lowest || highest != tc.highest {
			t.Errorf("%s: the pod reads as lowest %d and highest %d, want %d and %d", tc.name, lowest, highest, tc.lowest, tc.highest)
		}
		at := s.contractsFor(request, claims)
		if tc.lowest == 0 {
			if at != ownBody() {
				t.Errorf("%s: the caller is placed at %+v, want the daemon's own body", tc.name, at)
			}
		} else if at.pod != pods[tc.addr].UID || at.contract != tc.highest {
			t.Errorf("%s: the caller is placed at %+v, want its pod %s at its highest contract %d", tc.name, at, pods[tc.addr].UID, tc.highest)
		}
	}
}

// A caller that states no contract, in the pod of an issue of another tree whose only claim
// naming that pod is retired, keeps its locator and records a contract below this daemon's, asks
// for the record of an issue it does not belong to: the answer is shaped to that contract and is
// that issue's entry in the whole state answered to the same caller, and is the entry a caller
// stating that contract is served.
func TestAHeadlessCallerGetsItsRecordShapedAsItsWholeState(t *testing.T) {
	t.Parallel()
	const other = "LEGION-210"
	retired := claimInPod("legion-legion-legion-208-implementer", statePodUID, ServingFloor)
	retired.State = supervise.StateRetired
	handler := stateServer(t, populatedState(t), []supervise.Claim{retired})
	inState := issuesOf(t, stateAsked(t, handler, statePodAddr+":41000"))[other]
	if inState == nil {
		t.Fatalf("the fixture records no %s; this proves nothing", other)
	}
	record := recordOf(t, handler, statePodAddr+":41000", other, 0)
	if string(record) != string(inState) {
		t.Errorf("the record of %s = %s,\nwant its entry in the whole state served to the same caller %s", other, record, inState)
	}
	if stated := issuesOf(t, stateStating(t, handler, "192.0.2.1:41000", ServingFloor))[other]; string(record) != string(stated) {
		t.Errorf("the record of %s = %s,\nwant the entry a caller stating %d is served %s", other, record, ServingFloor, stated)
	}
	if own := issuesOf(t, stateAsked(t, handler, "192.0.2.1:41000"))[other]; string(own) == string(record) {
		t.Errorf("the record of %s is the daemon's own body %s: the shaping it holds proves nothing", other, own)
	}
}
