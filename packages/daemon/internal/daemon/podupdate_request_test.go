package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const podUpdateLogLine = "api: the controller asked for the replacement of an issue's pod"

type podUpdateRoute struct {
	t       *testing.T
	handler http.Handler
	grant   string
}

func newPodUpdateRoute(t *testing.T, s *supervision, sup *supervisor, log *slog.Logger) *podUpdateRoute {
	t.Helper()
	grants := credential.New(nil)
	grant, err := grants.MintController("ses_controller", 1)
	if err != nil {
		t.Fatalf("mint a controller grant: %v", err)
	}
	return &podUpdateRoute{t: t, grant: grant.ID, handler: api.NewServer("127.0.0.1", 0, api.Options{
		Supervisor: sup, Project: podUpdateProject, DispatchProject: "LEGION", Grants: grants, Log: log,
		RequestPodUpdate: s.requestPodUpdate,
	}).Handler}
}

func (r *podUpdateRoute) request(ctx context.Context, issue string) *http.Request {
	r.t.Helper()
	body, err := json.Marshal(api.PodUpdateRequest{GrantID: r.grant, Issue: issue})
	if err != nil {
		r.t.Fatal(err)
	}
	return httptest.NewRequestWithContext(ctx, http.MethodPost, "/legion/v1/issues/pod-update", bytes.NewReader(body))
}

func (r *podUpdateRoute) ask(issue string) (int, []byte) {
	r.t.Helper()
	recorder := httptest.NewRecorder()
	r.handler.ServeHTTP(recorder, r.request(context.Background(), issue))
	return recorder.Code, recorder.Body.Bytes()
}

func (r *podUpdateRoute) answered(issue string, want api.PodUpdateResponse) {
	r.t.Helper()
	status, body := r.ask(issue)
	if status != http.StatusOK {
		r.t.Fatalf("the pod update of %s = %d, want 200; body %s", issue, status, body)
	}
	var got api.PodUpdateResponse
	if err := json.Unmarshal(body, &got); err != nil {
		r.t.Fatalf("decode the answer %s: %v", body, err)
	}
	if got != want {
		r.t.Fatalf("the pod update of %s answered %+v, want %+v", issue, got, want)
	}
}

func (r *podUpdateRoute) refused(issue string, status int, code string) string {
	r.t.Helper()
	got, body := r.ask(issue)
	var failure api.Failure
	if err := json.Unmarshal(body, &failure); err != nil {
		r.t.Fatalf("decode the refusal %s: %v", body, err)
	}
	if got != status || failure.Code != code {
		r.t.Fatalf("the pod update of %s = %d %s, want %d %s; body %s", issue, got, failure.Code, status, code, body)
	}
	return failure.Error
}

var requestedRound = api.PodUpdateResponse{Round: podUpdateRound, Reasons: requestedPodUpdateReasons, Opened: true}

func TestPodUpdateTheControllerAsksForOpensTheRoundOverEachReadyRole(t *testing.T) {
	t.Parallel()
	inRound := []claim.Role{claim.RoleArchitect, claim.RoleImplementer, claim.RoleTester}
	rig := newPodUpdateRig(t,
		readyWorker(claim.RoleArchitect),
		readyWorker(claim.RoleImplementer),
		readyWorker(claim.RoleTester),
		podUpdateRole{role: claim.RolePlanner, state: supervise.StateQueued},
	)
	route := newPodUpdateRoute(t, rig.s, rig.sup, rig.log)

	route.answered(podUpdateIssue, requestedRound)

	for _, role := range inRound {
		if c := rig.awaitRound(role, podUpdateRound); c.UpdateReasons != requestedPodUpdateReasons {
			t.Errorf("the %s records the reasons %q, want %q", role, c.UpdateReasons, requestedPodUpdateReasons)
		}
	}
	if c := rig.claimOf(claim.RolePlanner); c.UpdateRound != "" {
		t.Errorf("the planner, which never had a worker, is in round %q; want none", c.UpdateRound)
	}
	if asks := rig.asks(); len(asks) != 0 {
		t.Errorf("the round queued update asks %+v, want none", asks)
	}
	lines := loggedLines(t, rig.logs.String(), `"msg":"`+podUpdateLogLine+`"`)
	if len(lines) != 1 || lines[0]["issue"] != podUpdateIssue || lines[0]["round"] != podUpdateRound || lines[0]["opened"] != true {
		t.Fatalf("lines %q = %v, want one naming %s and round %s opened", podUpdateLogLine, lines, podUpdateIssue, podUpdateRound)
	}
}

func TestReplacePodAndStateNameTheSameReopenedRound(t *testing.T) {
	t.Parallel()
	const role = claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(role))
	clusterRoomFor(rig, new(atomic.Int64))
	route := newPodUpdateRoute(t, rig.s, rig.sup, rig.log)
	operator := api.NewServer("127.0.0.1", 0, api.Options{
		Supervisor: rig.sup, Project: podUpdateProject, DispatchProject: "LEGION", OperatorToken: testOperatorToken, Log: rig.log,
	}).Handler
	if err := rig.st.AdvancePodUpdateRoomEpoch(rig.ctx, podUpdateProject, podUpdateIssue, podUpdatePod, 0, false); err != nil {
		t.Fatal(err)
	}
	want := podUpdateRound + "/2"
	for _, opened := range []bool{true, false} {
		status, body := route.ask(podUpdateIssue)
		var answer api.PodUpdateResponse
		if err := json.Unmarshal(body, &answer); err != nil || status != http.StatusOK {
			t.Fatalf("replace_pod = HTTP %d, %s: %v", status, body, err)
		}
		c := rig.awaitRound(role, podUpdateRound)
		state := api.ClaimViewOf(c)
		if answer.Round != want || state.UpdateRound != want || answer.Opened != opened {
			t.Errorf("replace_pod answered round %q opened=%t, read_state names %q; want %q opened=%t", answer.Round, answer.Opened, state.UpdateRound, want, opened)
		}
		res := httptest.NewRecorder()
		operator.ServeHTTP(res, operatorStateRequest("/legion/v1/operator/claims?issue="+podUpdateIssue))
		var claims api.OperatorClaims
		if err := json.Unmarshal(res.Body.Bytes(), &claims); err != nil || res.Code != http.StatusOK || len(claims.Claims) != 1 {
			t.Fatalf("claims = HTTP %d, %s: %v", res.Code, res.Body, err)
		}
		if claims.Claims[0].UpdateRound != want {
			t.Errorf("claims names round %q, want %q", claims.Claims[0].UpdateRound, want)
		}
	}
	for round, want := range map[string]bool{podUpdateRound: false, want: true} {
		if got, err := rig.s.podRoundRecorded(rig.ctx, podUpdateIssue, round); err != nil || got != want {
			t.Errorf("round %s recorded = %t, %v; want %t", round, got, err, want)
		}
	}
}

func TestPodUpdateTheControllerAsksForIsCarriedToThePodsReplacementWithNoDrift(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	for _, role := range roles {
		rig.reportsBackgroundWork(role, "subagent")
	}
	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())

	route.answered(podUpdateIssue, requestedRound)
	for _, role := range roles {
		rig.awaitInRound(role, podUpdateRound)
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times while both roles' subagents ran", len(calls))
	}
	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.tick()
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times while the tester's subagent ran", len(calls))
	}
	rig.signal(claim.RoleTester, "")

	calls := rig.awaitReplacement(1, "once nothing held the round the controller asked for over a pod that never drifted")
	if calls[0].Pod.Locator == nil || calls[0].Pod.Locator.Sandbox.PodUID != podUpdatePod {
		t.Fatalf("ReplacePod called with %+v, want a process of pod %s", calls[0].Pod, podUpdatePod)
	}
	for _, role := range roles {
		rig.awaitClaim(role, "its round to end with the replacement", func(c supervise.Claim) bool {
			return c.UpdateRound == "" && c.UpdateSignalledAt == nil
		})
	}
}

func charged(s *supervision) (time.Time, map[string]podUpdateOpening) {
	s.podUpdateMu.Lock()
	defer s.podUpdateMu.Unlock()
	return s.podUpdateOpenedAt, maps.Clone(s.podUpdateOpened)
}

func TestPodUpdateTheControllerAsksForOverAnOpenRoundOpensNoSecond(t *testing.T) {
	t.Parallel()
	t.Run("a drift's round the claims record", func(t *testing.T) {
		rig := newPodUpdateRig(t,
			podUpdateRole{role: claim.RoleImplementer, state: supervise.StateReady, session: true, inPod: true,
				contract: api.DaemonAPIVersion(), round: podUpdateRound, reasons: podUpdateDrift},
			podUpdateRole{role: claim.RoleTester, state: supervise.StateReady, session: true, inPod: true,
				contract: api.DaemonAPIVersion(), round: podUpdateRound, reasons: podUpdateDrift},
		)
		route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())

		route.answered(podUpdateIssue, api.PodUpdateResponse{Round: podUpdateRound, Reasons: podUpdateDrift})

		if opened, inFlight := charged(rig.s); !opened.IsZero() || len(inFlight) != 0 {
			t.Fatalf("the request charged an opening at %v, in flight %v, want nothing charged", opened, inFlight)
		}
		for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
			rig.settle(role)
			if c := rig.claimOf(role); c.UpdateReasons != podUpdateDrift || !c.UpdateOpenedAt.Equal(podUpdateStart) {
				t.Errorf("the %s records reasons %q opened at %v, want the drift's round as it stood: %q at %s",
					role, c.UpdateReasons, c.UpdateOpenedAt, podUpdateDrift, podUpdateStart)
			}
		}
	})
	t.Run("an opening still in flight", func(t *testing.T) {
		rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
		route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())
		rig.s.recordPodUpdateOpening(&podUpdateSweep{}, podUpdateIssue, podUpdateRound, podUpdateDrift, podUpdateStart)
		rig.clock.advance(time.Minute)

		route.answered(podUpdateIssue, api.PodUpdateResponse{Round: podUpdateRound, Reasons: podUpdateDrift})

		if opened, inFlight := charged(rig.s); !opened.Equal(podUpdateStart) || len(inFlight) != 1 {
			t.Fatalf("this daemon's record holds an opening at %v, in flight %v, want the sweep's one at %s alone", opened, inFlight, podUpdateStart)
		}
	})
	t.Run("the controller's own earlier request", func(t *testing.T) {
		rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
		route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())

		route.answered(podUpdateIssue, requestedRound)
		for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
			rig.awaitRound(role, podUpdateRound)
		}
		rig.clock.advance(time.Minute)
		route.answered(podUpdateIssue, api.PodUpdateResponse{Round: podUpdateRound, Reasons: requestedPodUpdateReasons})

		if opened, _ := charged(rig.s); !opened.Equal(podUpdateStart) {
			t.Fatalf("this daemon's last opening is at %v, want the first request's %s: the second charged one", opened, podUpdateStart)
		}
	})
}

func TestPodUpdateTheControllerAsksForIsHeldByTheProjectsLimits(t *testing.T) {
	t.Parallel()
	drifted, asked := "LEGION-501", "LEGION-502"
	rig := newLimitRig(t, drifted, asked)
	rig.drifts(asked)
	rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())

	rig.tick()
	rig.awaitRounds("the sweep opened the drifted issue's round", drifted)

	if refusal := route.refused(asked, http.StatusConflict, "POD_UPDATE_LIMITED"); !strings.Contains(refusal, "pod_update_max_open_rounds (1)") ||
		!strings.Contains(refusal, "None can open before the round of one of these issues ends: "+drifted) {
		t.Errorf("the refusal under the cap on open rounds says %q, want it to name pod_update_max_open_rounds (1) and the issue whose round is open, %s", refusal, drifted)
	}
	rig.s.cfg.PodUpdateMaxOpenRounds = nil
	rig.s.cfg.PodUpdateRoundsPerMinute = new(1)
	rig.clock.advance(20 * time.Second)
	if refusal := route.refused(asked, http.StatusConflict, "POD_UPDATE_LIMITED"); !strings.Contains(refusal, "pod_update_rounds_per_minute (1)") ||
		!strings.Contains(refusal, "None can open before 2026-10-30T09:00:50Z") {
		t.Errorf("the refusal under the rounds a minute says %q, want it to name pod_update_rounds_per_minute (1) and 2026-10-30T09:00:50Z, 50 seconds after the last opening", refusal)
	}
	rig.awaitRounds("two refused requests", drifted)

	rig.clock.advance(time.Minute)
	route.answered(asked, api.PodUpdateResponse{Round: rig.round(asked), Reasons: requestedPodUpdateReasons, Opened: true})
	rig.awaitRounds("the request a minute later", drifted, asked)
}

func TestPodUpdateTheControllerAsksForIsRefusedWhereNoRoundCanOpen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		roles  []podUpdateRole
		status int
		code   string
		says   string
	}{
		{name: "no claim records a pod", status: http.StatusNotFound, code: "NO_POD", says: "no claim of " + podUpdateIssue + " records a process in a pod",
			roles: []podUpdateRole{
				{role: claim.RoleImplementer, state: supervise.StateQueued, session: true, contract: api.DaemonAPIVersion()},
			}},
		{name: "no claim runs a worker in the pod", status: http.StatusNotFound, code: "NO_POD", says: "no claim of " + podUpdateIssue + " runs a worker in its pod " + podUpdatePod,
			roles: []podUpdateRole{
				{role: claim.RoleImplementer, state: supervise.StateLaunching, inPod: true},
			}},
		{name: "the claims record two pods", status: http.StatusConflict, code: "POD_CHANGING", says: "the claims of " + podUpdateIssue + " record two pods",
			roles: []podUpdateRole{
				readyWorker(claim.RoleImplementer),
				{role: claim.RoleTester, state: supervise.StateReady, session: true, contract: api.DaemonAPIVersion(), pod: podUpdateReplacementPod},
			}},
		{name: "a round over the pod before this one is ending", status: http.StatusConflict, code: "POD_CHANGING", says: "is over a pod its claims no longer record",
			roles: []podUpdateRole{
				{role: claim.RoleImplementer, state: supervise.StateReady, session: true, inPod: true, contract: api.DaemonAPIVersion(),
					round: supervise.PodRound(podUpdatePreviousPod), reasons: podUpdateDrift},
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newPodUpdateRig(t, tc.roles...)
			route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())

			if refusal := route.refused(podUpdateIssue, tc.status, tc.code); !strings.Contains(refusal, tc.says) {
				t.Errorf("the refusal says %q, want it to say %q", refusal, tc.says)
			}
			route.refused("LEGION-999", http.StatusNotFound, "NO_CLAIM")

			for _, role := range tc.roles {
				rig.settle(role.role)
				if c := rig.claimOf(role.role); c.UpdateRound != role.round {
					t.Errorf("the %s records round %q after a refused request, want %q as it was seeded", role.role, c.UpdateRound, role.round)
				}
			}
			if opened, inFlight := charged(rig.s); !opened.IsZero() || len(inFlight) != 0 {
				t.Fatalf("the refused request charged an opening at %v, in flight %v, want nothing charged", opened, inFlight)
			}
		})
	}
}

func keepPodUpdateCodexAdmission(t *testing.T, s *supervision, issue string) {
	t.Helper()
	ctx := t.Context()
	if err := store.Transact(ctx, s.supervisor.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.NewStore().MarkProcessed(ctx, tx, CodexAdmissionSource(s.cfg.Project), issue)
		return err
	}); err != nil {
		t.Fatalf("record scoped Codex admission for %s: %v", issue, err)
	}
}

func setPodUpdateCodexIssues(t *testing.T, s *supervision, issues ...string) {
	t.Helper()
	s.cfg.CodexIssues = issues
	policy, err := readCodexIssuePolicy(t.Context(), s.cfg, s.supervisor.store.Pool())
	if err != nil {
		t.Fatalf("read scoped Codex admissions: %v", err)
	}
	s.plan.codexIssues = policy
}

func TestPodUpdateControllerListedIssueWithoutAClaim(t *testing.T) {
	t.Parallel()
	const listed = "LEGION-599"
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return rig.records.PutDispatchIssue(ctx, tx, record.DispatchReading{
			Key: listed, Project: rig.s.cfg.Project, Seq: 1, Status: record.Carry("triage"),
		})
	}); err != nil {
		t.Fatalf("record the Dispatch issue in triage: %v", err)
	}
	setPodUpdateCodexIssues(t, rig.s, listed)
	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())

	route.refused("LEGION-598", http.StatusNotFound, "NO_CLAIM")
	route.refused(listed, http.StatusNotFound, "NO_CLAIM")
	rig.wantNoRequestedPodUpdate()
}

func TestPodUpdateControllerScopedIssueWithoutAPod(t *testing.T) {
	t.Parallel()
	role := readyWorker(claim.RoleImplementer)
	role.inPod = false
	role.state = supervise.StateQueued
	rig := newPodUpdateRig(t, role)
	keepPodUpdateCodexAdmission(t, rig.s, podUpdateIssue)
	setPodUpdateCodexIssues(t, rig.s, podUpdateIssue)
	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())

	route.refused(podUpdateIssue, http.StatusNotFound, "NO_POD")
	rig.wantNoRequestedPodUpdate()
}

func TestPodUpdateControllerScopedAdmissionConflict(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		admitted bool
		guidance string
	}{
		{name: "listed after admission", guidance: "remove its key"},
		{name: "removed after scoped admission", admitted: true, guidance: "restore its key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
			if tc.admitted {
				keepPodUpdateCodexAdmission(t, rig.s, podUpdateIssue)
				setPodUpdateCodexIssues(t, rig.s)
			} else {
				setPodUpdateCodexIssues(t, rig.s, podUpdateIssue)
			}
			route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())

			detail := route.refused(podUpdateIssue, http.StatusConflict, "POD_UPDATE_ADMISSION_CONFLICT")
			if !strings.Contains(detail, "codex_issues") || !strings.Contains(detail, tc.guidance) {
				t.Errorf("the scoped admission refusal says %q, want it to say to %s in codex_issues", detail, tc.guidance)
			}
			rig.wantNoRequestedPodUpdate()
		})
	}
}

func TestPodUpdateControllerScopedReadFailure(t *testing.T) {
	t.Parallel()
	for _, table := range []string{"processed_events", "claims"} {
		t.Run(table, func(t *testing.T) {
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
			setPodUpdateCodexIssues(t, rig.s, podUpdateIssue)
			keepPodUpdateCodexAdmission(t, rig.s, podUpdateIssue)
			t.Run("unreadable", func(t *testing.T) {
				if _, err := rig.pool.Exec(rig.ctx, "alter table "+table+" rename to "+table+"_unreadable"); err != nil {
					t.Fatalf("hide the test's %s table: %v", table, err)
				}
				t.Cleanup(func() {
					if _, err := rig.pool.Exec(rig.ctx, "alter table "+table+"_unreadable rename to "+table); err != nil {
						t.Fatalf("restore the test's %s table: %v", table, err)
					}
				})
				route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())
				if detail := route.refused(podUpdateIssue, http.StatusInternalServerError, "POD_UPDATE_FAILED"); !strings.Contains(detail, `"`+table+`"`) {
					t.Errorf("the server failure says %q, want a read error naming %s", detail, table)
				}
			})
			rig.wantNoRequestedPodUpdate()

			route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())
			route.answered(podUpdateIssue, requestedRound)
		})
	}
}

func (r *podUpdateRig) wantNoRequestedPodUpdate() {
	r.t.Helper()
	if opened, inFlight := charged(r.s); !opened.IsZero() || len(inFlight) != 0 {
		r.t.Errorf("the failed request charged an opening at %v, in flight %v, want nothing charged", opened, inFlight)
	}
	for _, c := range r.snapshot() {
		if c.UpdateRound != "" {
			r.t.Errorf("the failed request left claim %s in round %s, want no round", c.Token, c.UpdateRound)
		}
	}
}

const podUpdatePostedLine = "supervise: the project's controller asked for the replacement of this issue's pod; its update round is posted"

func TestPodUpdateTheControllerAsksForOpensTheRoundOverThePodItsOnlyClaimsLaunchWaitsOn(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, podUpdateRole{role: claim.RoleImplementer, state: supervise.StateQueued})
	refusals := rig.refuseLaunches()
	refusals.refuse(claim.RoleImplementer, podUpdatePod)
	rig.refusedFirstLaunch(claim.RoleImplementer)
	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())

	route.answered(podUpdateIssue, requestedRound)

	if c := rig.awaitRound(claim.RoleImplementer, podUpdateRound); c.UpdateReasons != requestedPodUpdateReasons {
		t.Errorf("the implementer records the reasons %q, want %q", c.UpdateReasons, requestedPodUpdateReasons)
	}
	lines := loggedLines(t, rig.logs.String(), `"msg":"`+podUpdatePostedLine+`"`)
	if len(lines) != 1 || lines[0]["issue"] != podUpdateIssue || lines[0]["round"] != podUpdateRound {
		t.Fatalf("lines %q = %v, want one naming %s and round %s", podUpdatePostedLine, lines, podUpdateIssue, podUpdateRound)
	}
	wantField(t, lines[0], "roles", claim.RoleImplementer)
}

func TestPodUpdateTheControllerAsksForIsRefusedWhileARoundThisDaemonEndedIsStillRecorded(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.signal(claim.RoleTester, "a1b2c3d")
	rig.settleAll()

	release := rig.holdRelaunch(claim.RoleImplementer, false, podUpdateReplacementPod)
	rig.podGone()
	rig.awaitSwept(claim.RoleTester, "the end of the round over the gone pod to reach the tester",
		func(c supervise.Claim) bool { return c.UpdateRound == "" })
	if round := rig.storedRound(claim.RoleImplementer); round != podUpdateRound {
		t.Fatalf("the implementer's claim records round %q, want %s: its machine is relaunching and has not taken the end", round, podUpdateRound)
	}
	if !rig.s.sweepEnded(podUpdateIssue, podUpdateRound) {
		t.Fatalf("this daemon did not keep ended round %q for %s", podUpdateRound, podUpdateIssue)
	}
	openedBefore, _ := charged(rig.s)

	refusal := route.refused(podUpdateIssue, http.StatusConflict, "POD_CHANGING")
	if want := "the update round " + podUpdateRound + " of " + podUpdateIssue + " has ended"; !strings.Contains(refusal, want) {
		t.Errorf("the refusal says %q, want it to say %q", refusal, want)
	}
	if opened, inFlight := charged(rig.s); !opened.Equal(openedBefore) || len(inFlight) != 0 {
		t.Fatalf("the refused request charged an opening at %v, in flight %v, want this daemon's last opening at %v and nothing in flight",
			opened, inFlight, openedBefore)
	}
	rig.awaitPosted(claim.RoleTester)
	if c := rig.claimOf(claim.RoleTester); c.UpdateRound != "" {
		t.Fatalf("the tester records round %q after the refused request, want none: the request posted nothing", c.UpdateRound)
	}

	release()
	rig.awaitPosted(claim.RoleImplementer)
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" {
		t.Fatalf("the implementer records round %q once its machine took what was posted to it, want none", c.UpdateRound)
	}
	rig.displacedInto(claim.RoleTester, podUpdateReplacementPod)

	next := supervise.PodRound(podUpdateReplacementPod)
	route.answered(podUpdateIssue, api.PodUpdateResponse{Round: next, Reasons: requestedPodUpdateReasons, Opened: true})
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		if c := rig.awaitRound(role, next); c.UpdateReasons != requestedPodUpdateReasons {
			t.Errorf("the %s records the reasons %q, want %q", role, c.UpdateReasons, requestedPodUpdateReasons)
		}
	}
}

func TestPodUpdateTheControllerAsksForBetweenAWalksReadAndItsTurnDoesNotEndTheOldRoundTwice(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.signal(claim.RoleTester, "a1b2c3d")
	rig.settleAll()

	rig.displacedInto(claim.RoleTester, podUpdateReplacementPod)
	release := rig.holdRelaunch(claim.RoleImplementer, false, podUpdateReplacementPod)
	rig.tick()
	rig.wantRoundGone(podWentOverLine, podUpdateRound, podUpdatePod, claim.RoleImplementer)
	rig.awaitClaim(claim.RoleTester, "the end of the round to reach the tester",
		func(c supervise.Claim) bool { return c.UpdateRound == "" })

	snapshot := rig.snapshot()
	recorded := ""
	for _, c := range snapshot {
		if c.Token == rig.tokens[claim.RoleImplementer] {
			recorded = c.UpdateRound
		}
	}
	if recorded != podUpdateRound {
		t.Fatalf("the implementer's claim records round %q in the walk's read, want %s: its machine is relaunching and has not taken the end", recorded, podUpdateRound)
	}

	release()
	rig.awaitPosted(claim.RoleImplementer)
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" {
		t.Fatalf("the implementer records round %q once its machine took what was posted to it, want none", c.UpdateRound)
	}
	next := supervise.PodRound(podUpdateReplacementPod)
	route.answered(podUpdateIssue, api.PodUpdateResponse{Round: next, Reasons: requestedPodUpdateReasons, Opened: true})

	rig.s.reconcilePodUpdates(rig.ctx, snapshot)

	rig.wantRoundGone(podWentOverLine, podUpdateRound, podUpdatePod, claim.RoleImplementer)
	if c := rig.claimOf(claim.RoleTester); c.UpdateRound != next {
		t.Fatalf("the stale sweep left the tester in round %q, want %q", c.UpdateRound, next)
	}
}

func (r *fleetRig) storedRound(issue string) map[claim.Role]string {
	r.t.Helper()
	claims, err := r.sup.IssueClaims(r.ctx, issue)
	if err != nil {
		r.t.Fatalf("read the stored claims: %v", err)
	}
	rounds := map[claim.Role]string{}
	for _, c := range claims {
		if c.Issue == issue {
			rounds[c.Role] = c.UpdateRound
		}
	}
	return rounds
}

func TestPodUpdateTheControllerAsksForIsAnsweredOnlyOnceAClaimRecordsItsRound(t *testing.T) {
	t.Parallel()
	issue := "LEGION-503"
	held := limitIssue(1, issue)
	held.roles = []claim.Role{claim.RoleArchitect, claim.RoleImplementer}
	held.unregistered = []claim.Role{claim.RoleImplementer}
	rig := newFleetRig(t, held)
	rig.s.podRoundRecordBound = 300 * time.Millisecond
	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())

	architect := rig.token(issue, claim.RoleArchitect)
	previous := rig.claimOf(issue, claim.RoleArchitect)
	died := *previous.Locator
	if err := rig.rt.Stop(rig.ctx, died); err != nil {
		t.Fatal(err)
	}
	next := podUpdateLocator(architect, issue, rig.pods[issue])
	next.Sandbox.Generation = previous.Generation + 1
	next.Incarnation = runtime.SandboxIncarnation(next.Sandbox.PodUID, next.Sandbox.Generation)
	rig.rt.ScriptResume(fake.SpawnResult{Locator: *next})
	entered, release := make(chan struct{}), make(chan struct{})
	releaseMachine := sync.OnceFunc(func() { close(release) })
	rig.rt.HoldResume(func() {
		rig.rt.HoldResume(nil)
		close(entered)
		<-release
	})
	defer releaseMachine()
	resumed := make(chan error, 1)
	go func() {
		m, _ := rig.sup.Machine(architect)
		resumed <- m.Handle(rig.ctx, supervise.RuntimeObservation{
			Observation: runtime.Observation{Locator: died, Kind: runtime.Gone, At: rig.clock.Now(), Detail: "the process ended"},
		})
	}()
	select {
	case <-entered:
	case err := <-resumed:
		t.Fatalf("the architect's machine returned %v before reaching Resume", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the architect's machine never reached the Resume this test holds it in")
	}

	if refusal := route.refused(issue, http.StatusServiceUnavailable, "POD_UPDATE_NOT_RECORDED"); !strings.Contains(refusal, "no claim recorded it") {
		t.Errorf("the refusal says %q, want it to say no claim recorded the round", refusal)
	}
	for role, round := range rig.storedRound(issue) {
		if round != "" {
			t.Fatalf("the %s's stored claim records round %q after a refused request", role, round)
		}
	}

	releaseMachine()
	rig.awaitRound(issue, claim.RoleArchitect)
	route.answered(issue, api.PodUpdateResponse{Round: rig.round(issue), Reasons: requestedPodUpdateReasons})
}

func TestPodUpdateTheControllerAsksForSurvivesARestartAndIsCarriedWithNoDrift(t *testing.T) {
	t.Parallel()
	issue := "LEGION-504"
	rig := newFleetRig(t, limitIssue(1, issue))
	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())

	route.answered(issue, api.PodUpdateResponse{Round: rig.round(issue), Reasons: requestedPodUpdateReasons, Opened: true})
	if stored := rig.storedRound(issue)[claim.RoleArchitect]; stored != rig.round(issue) {
		t.Fatalf("the architect's stored claim records round %q when the request answered, want %s", stored, rig.round(issue))
	}

	next := rig.restart()
	if opened, inFlight := charged(next.s); !opened.IsZero() || len(inFlight) != 0 {
		t.Fatalf("the restarted daemon holds an opening at %v, in flight %v, want none of the first one's memory", opened, inFlight)
	}
	next.awaitRound(issue, claim.RoleArchitect)
	next.answer(issue)
	next.sweepUntilReplaced(issue)
	next.awaitRoundEnded(issue)
	next.replacedOnce(issue)
}

func TestPodUpdateTheControllerAsksForWaitsForASweepsWalkWhileItsRequestLivesAndAtMostItsBound(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())

	walk := rig.s.podUpdateWalkTurn()
	walk <- struct{}{}
	serve := func(ctx context.Context) <-chan *httptest.ResponseRecorder {
		request := route.request(ctx, podUpdateIssue)
		answers := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			recorder := httptest.NewRecorder()
			route.handler.ServeHTTP(recorder, request)
			answers <- recorder
		}()
		return answers
	}
	busy := func(recorder *httptest.ResponseRecorder) string {
		t.Helper()
		var failure api.Failure
		if err := json.Unmarshal(recorder.Body.Bytes(), &failure); err != nil {
			t.Fatalf("decode the refusal %s: %v", recorder.Body, err)
		}
		if recorder.Code != http.StatusServiceUnavailable || failure.Code != "POD_UPDATE_BUSY" {
			t.Fatalf("the request = %d %s, want 503 POD_UPDATE_BUSY; body %s", recorder.Code, failure.Code, recorder.Body)
		}
		if got, want := recorder.Header().Get("Retry-After"), strconv.Itoa(int(orphanSweepInterval/time.Second)); got != want {
			t.Errorf("Retry-After = %q, want %q, the sweep's interval in seconds", got, want)
		}
		return failure.Error
	}

	ctx, end := context.WithCancel(context.Background())
	defer end()
	answers := serve(ctx)
	select {
	case recorder := <-answers:
		t.Fatalf("the request answered %d while its context lived and the walk held the turn; body %s", recorder.Code, recorder.Body)
	case <-time.After(200 * time.Millisecond):
	}
	end()
	var recorder *httptest.ResponseRecorder
	select {
	case recorder = <-answers:
	case <-time.After(10 * time.Second):
		t.Fatal("the request never answered once its context ended, while the walk held the turn")
	}
	if refusal := busy(recorder); !strings.Contains(refusal, "the request ended (context canceled)") || !strings.Contains(refusal, defaultPodRoundRecordBound.String()) {
		t.Errorf("the refusal says %q, want it to say the request ended, and to name the bound %s", refusal, defaultPodRoundRecordBound)
	}

	rig.s.podRoundRecordBound = 300 * time.Millisecond
	asked := time.Now()
	answers = serve(context.Background())
	select {
	case recorder = <-answers:
	case <-time.After(10 * time.Second):
		t.Fatalf("a live request never answered within %s while the walk held the turn, though its bound is %s", 10*time.Second, rig.s.podRoundRecordBound)
	}
	if waited := time.Since(asked); waited < rig.s.podRoundRecordBound {
		t.Errorf("the live request answered after %s, want it to wait out its bound of %s", waited, rig.s.podRoundRecordBound)
	}
	if refusal := busy(recorder); !strings.Contains(refusal, "the request's wait for it passed its bound") || !strings.Contains(refusal, rig.s.podRoundRecordBound.String()) {
		t.Errorf("the refusal says %q, want it to say the request's wait passed its bound, and to name the bound %s", refusal, rig.s.podRoundRecordBound)
	}

	for _, role := range roles {
		handled := make(chan struct{})
		rig.sup.drained(rig.tokens[role], handled)
		testwait.Receive(t, "the "+string(role)+"'s machine to handle the events posted before", handled)
		if c := rig.claimOf(role); c.UpdateRound != "" {
			t.Errorf("the %s records round %q after the refused requests, want none", role, c.UpdateRound)
		}
	}
	if opened, inFlight := charged(rig.s); !opened.IsZero() || len(inFlight) != 0 {
		t.Errorf("the refused requests charged an opening at %v, in flight %v, want nothing charged", opened, inFlight)
	}
	if asks := rig.asks(); len(asks) != 0 {
		t.Errorf("the refused requests left %d asks, want none: %+v", len(asks), asks)
	}

	rig.s.podRoundRecordBound = 0
	<-walk
	route.answered(podUpdateIssue, requestedRound)
	for _, role := range roles {
		rig.awaitRound(role, podUpdateRound)
	}
}

func TestAnExplicitUpdateRequestReplacesAPodWhoseDriftAloneOpensNoRound(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.driftsBy(runtime.DriftReason{Kind: runtime.DriftImage, Text: imageDrift})
	rig.noRoundOver("with only image drift", roles...)

	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())
	route.answered(podUpdateIssue, requestedRound)
	for _, role := range roles {
		if c := rig.awaitInRound(role, podUpdateRound); c.UpdateReasons != requestedPodUpdateReasons {
			t.Fatalf("the %s records the reasons %q, want %q", role, c.UpdateReasons, requestedPodUpdateReasons)
		}
	}
	for _, role := range roles {
		rig.signal(role, "a1b2c3d")
	}
	rig.settleAll()

	replaced := rig.awaitReplacement(1, "of the explicitly requested pod")
	if got := podOf(replaced[0].Pod.Locator); len(replaced) != 1 || got != podUpdatePod {
		t.Fatalf("replacement calls = %+v, want one for pod %s", replaced, podUpdatePod)
	}
	rig.wantRoundEnded()
}
