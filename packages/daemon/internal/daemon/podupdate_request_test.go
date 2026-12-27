package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/sqlcheck"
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

func TestPodUpdateTheControllerAsksForOpensTheRoundAndItsAskReachesEachReadyRole(t *testing.T) {
	t.Parallel()
	asked := []claim.Role{claim.RoleArchitect, claim.RoleImplementer, claim.RoleTester}
	rig := newPodUpdateRig(t,
		readyWorker(claim.RoleArchitect),
		readyWorker(claim.RoleImplementer),
		readyWorker(claim.RoleTester),
		podUpdateRole{role: claim.RolePlanner, state: supervise.StateQueued},
	)
	route := newPodUpdateRoute(t, rig.s, rig.sup, rig.log)

	route.answered(podUpdateIssue, requestedRound)

	for _, role := range asked {
		if c := rig.awaitRound(role, podUpdateRound); c.UpdateReasons != requestedPodUpdateReasons {
			t.Errorf("the %s records the reasons %q, want %q", role, c.UpdateReasons, requestedPodUpdateReasons)
		}
	}
	if c := rig.claimOf(claim.RolePlanner); c.UpdateRound != "" {
		t.Errorf("the planner, which never had a worker, is in round %q; want none", c.UpdateRound)
	}
	for _, role := range asked {
		rig.awaitAsked(role, podUpdateRound)
	}
	rows := map[claim.Role]int{}
	for _, ask := range rig.asks() {
		rows[ask.Role]++
		text := supervise.UpdateTask(podUpdateRound, requestedPodUpdateReasons, podUpdateStart.Add(podUpdateGrace))
		if ask.Round != podUpdateRound || ask.Pod != podUpdatePod || ask.Text != text {
			t.Errorf("the ask to the %s = %+v, want round %s of pod %s with the text:\n%s", ask.Role, ask, podUpdateRound, podUpdatePod, text)
		}
	}
	_, published := rig.listener.snapshot()
	topics := map[string]int{}
	for _, publish := range published {
		topics[publish.topic]++
	}
	for _, role := range asked {
		if rows[role] != 1 || topics[rig.roleTopic(role)] != 1 {
			t.Errorf("the %s was asked %d times and its topic delivered %d asks, want one of each", role, rows[role], topics[rig.roleTopic(role)])
		}
	}
	if len(rows) != len(asked) {
		t.Errorf("asks went to %v, want the %v alone", rows, asked)
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times before any role answered", len(calls))
	}
	lines := loggedLines(t, rig.logs.String(), `"msg":"`+podUpdateLogLine+`"`)
	if len(lines) != 1 || lines[0]["issue"] != podUpdateIssue || lines[0]["round"] != podUpdateRound || lines[0]["opened"] != true {
		t.Fatalf("lines %q = %v, want one naming %s and round %s opened", podUpdateLogLine, lines, podUpdateIssue, podUpdateRound)
	}
}

func TestPodUpdateTheControllerAsksForIsCarriedToThePodsReplacementWithNoDrift(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())

	route.answered(podUpdateIssue, requestedRound)
	for _, role := range roles {
		rig.awaitAsked(role, podUpdateRound)
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times before any role answered", len(calls))
	}
	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.tick()
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times while the tester had not answered", len(calls))
	}
	rig.signal(claim.RoleTester, "")

	calls := rig.awaitReplacement(1, "once every role answered the round the controller asked for over a pod that never drifted")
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

	if refusal := route.refused(asked, http.StatusConflict, "POD_UPDATE_LIMITED"); !strings.Contains(refusal, "pod_update_max_open_rounds (1)") {
		t.Errorf("the refusal under the cap on open rounds says %q, want it to name pod_update_max_open_rounds (1)", refusal)
	}
	rig.s.cfg.PodUpdateMaxOpenRounds = nil
	rig.s.cfg.PodUpdateRoundsPerMinute = new(1)
	if refusal := route.refused(asked, http.StatusConflict, "POD_UPDATE_LIMITED"); !strings.Contains(refusal, "pod_update_rounds_per_minute (1)") {
		t.Errorf("the refusal under the rounds a minute says %q, want it to name pod_update_rounds_per_minute (1)", refusal)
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

type heldActRuntime struct {
	*fake.Runtime
	issue   string
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	letOnce sync.Once
}

func (r *heldActRuntime) ReadAct(ctx context.Context, issue string, act runtime.RecordedAct, decide func(context.Context, runtime.ActState) error) error {
	if issue != r.issue {
		return r.Runtime.ReadAct(ctx, issue, act, decide)
	}
	r.once.Do(func() { close(r.entered) })
	select {
	case <-r.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	return decide(ctx, runtime.ActNotMade)
}

func (r *heldActRuntime) letGo() { r.letOnce.Do(func() { close(r.release) }) }

func heldStandingFinish(t *testing.T, bound time.Duration) (*podUpdateRig, *heldActRuntime, *podUpdateRoute) {
	t.Helper()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	if err := rig.s.recordLaunchTakes(rig.ctx, volumeResetTaken(rig, "launch-reset-1", podUpdatePod)); err != nil {
		t.Fatalf("record the launch's replacement of the Sandbox and its volume: %v", err)
	}
	held := &heldActRuntime{Runtime: rig.rt, issue: podUpdateIssue, entered: make(chan struct{}), release: make(chan struct{})}
	rig.s.runtime = held
	rig.s.plan.orphanSweep = time.Second
	rig.s.plan.release = &projectRelease{}
	rig.s.podRoundRecordBound = bound
	ctx, cancel := context.WithCancel(context.Background())
	rig.s.wg.Add(1)
	go func() { defer rig.s.wg.Done(); rig.s.schedulePodUpdates(pg.Worker(ctx, pg.ClassSupervise)) }()
	t.Cleanup(func() { cancel(); held.letGo(); rig.s.wg.Wait() })
	testwait.Receive(t, "the scheduler's finish of the launch's record to read its act", held.entered)
	return rig, held, newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())
}

const podUpdateWaitLine = "supervise: the project's controller asked for the replacement of this issue's pod while an operation on it is in flight; the request waits for that operation's end"

func TestPodUpdateTheControllerAsksForWaitsForTheIssuesStandingRecordsFinish(t *testing.T) {
	t.Parallel()
	waitingRequest := func(t *testing.T, rig *podUpdateRig, route *podUpdateRoute) <-chan podUpdateAnswer {
		t.Helper()
		answered := make(chan podUpdateAnswer, 1)
		go func() {
			status, body := route.ask(podUpdateIssue)
			answered <- podUpdateAnswer{status, body}
		}()
		awaitWait(t, rig, answered, 1)
		return answered
	}
	opened := func(t *testing.T, rig *podUpdateRig, answered <-chan podUpdateAnswer) {
		t.Helper()
		got := testwait.Receive(t, "the waiting request's answer once the issue's operations end", answered)
		var round api.PodUpdateResponse
		if err := json.Unmarshal(got.body, &round); got.status != http.StatusOK || err != nil || round != requestedRound {
			t.Fatalf("the request answered %d %s once the issue's operations ended, want 200 %+v", got.status, got.body, requestedRound)
		}
		rig.awaitRound(claim.RoleImplementer, podUpdateRound)
		if posted := loggedLines(t, rig.logs.String(), `"msg":"`+podUpdatePostedLine+`"`); len(posted) != 1 {
			t.Errorf("lines %q = %d, want one: the round opens once", podUpdatePostedLine, len(posted))
		}
	}
	noRound := func(t *testing.T, rig *podUpdateRig, answered <-chan podUpdateAnswer, while string) {
		t.Helper()
		select {
		case got := <-answered:
			t.Fatalf("the request answered %d %s while %s, want it to wait", got.status, got.body, while)
		default:
		}
		rig.settle(claim.RoleImplementer)
		if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" {
			t.Fatalf("the implementer records round %q while %s, want none", c.UpdateRound, while)
		}
	}
	t.Run("the finish ends within the bound", func(t *testing.T) {
		t.Parallel()
		rig, held, route := heldStandingFinish(t, 0)
		answered := waitingRequest(t, rig, route)
		noRound(t, rig, answered, "the issue's record is being finished")
		held.letGo()
		opened(t, rig, answered)
	})
	t.Run("another operation starts before the request's next turn", func(t *testing.T) {
		t.Parallel()
		rig, held, route := heldStandingFinish(t, 0)
		answered := waitingRequest(t, rig, route)
		turn := rig.s.podUpdateWalkTurn()
		turn <- struct{}{}
		held.letGo()
		testwait.Eventually(t, "the finish of the launch's record to end", func() bool {
			_, active := rig.s.podOperationEnd(podUpdateIssue)
			return !active
		})
		if registered := rig.s.beginPodOperations([]podOperation{{issue: podUpdateIssue}}, nil); len(registered) != 1 {
			t.Fatalf("registered %d operations of %s, want the second one", len(registered), podUpdateIssue)
		}
		<-turn
		awaitWait(t, rig, answered, 2)
		noRound(t, rig, answered, "a second operation of the issue is in flight")
		rig.s.endPodOperation(podUpdateIssue, false)
		opened(t, rig, answered)
	})
	t.Run("the finish outlasts the bound", func(t *testing.T) {
		t.Parallel()
		rig, _, route := heldStandingFinish(t, 2*time.Second)
		if refusal := route.refused(podUpdateIssue, http.StatusServiceUnavailable, "POD_UPDATE_BUSY"); !strings.Contains(refusal, "was in flight") {
			t.Errorf("the refusal says %q, want it to name the operation in flight", refusal)
		}
		rig.settle(claim.RoleImplementer)
		if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" {
			t.Fatalf("the implementer records round %q after the refusal, want none", c.UpdateRound)
		}
		if _, active := rig.s.podOperationEnd(podUpdateIssue); !active {
			t.Fatal("the finish of the issue's record ended before the refusal, want it in flight past the bound")
		}
	})
	t.Run("the project release sets its mark while the request waits", func(t *testing.T) {
		t.Parallel()
		rig, held, route := heldStandingFinish(t, 0)
		answered := waitingRequest(t, rig, route)
		rig.s.plan.release.mark()
		waited := make(chan error, 1)
		go func() { waited <- rig.s.awaitPodUpdates(context.Background()) }()
		if testwait.Holds(inFlightWindow, testwait.Poll, func() bool { return len(waited) > 0 || len(answered) > 0 }) {
			t.Fatal("the release's wait or the request answered while the finish was held, want both to wait for it")
		}
		held.letGo()
		if err := testwait.Receive(t, "the release's wait for the finish to end", waited); err != nil {
			t.Fatalf("awaitPodUpdates = %v, want nil once the finish ended", err)
		}
		got := testwait.Receive(t, "the waiting request's answer once the finish ends", answered)
		var failure api.Failure
		if err := json.Unmarshal(got.body, &failure); got.status != http.StatusConflict || err != nil || failure.Code != "PROJECT_RELEASED" ||
			!strings.Contains(failure.Error, api.ProjectReleaseHeldSentence) {
			t.Fatalf("the request answered %d %s once the finish ended, want 409 PROJECT_RELEASED with the release's sentence", got.status, got.body)
		}
		rig.settle(claim.RoleImplementer)
		if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" {
			t.Fatalf("the implementer records round %q while the project release holds, want none", c.UpdateRound)
		}
	})
}

type podUpdateAnswer struct {
	status int
	body   []byte
}

func awaitWait(t *testing.T, rig *podUpdateRig, answered <-chan podUpdateAnswer, waits int) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("the request to wait for the issue's operation %d times, or to answer", waits), func() bool {
		return len(answered) > 0 || len(loggedLines(t, rig.logs.String(), `"msg":"`+podUpdateWaitLine+`"`)) >= waits
	})
	if len(answered) > 0 {
		t.Fatalf("the request answered before its wait %d for the issue's operation, want it to wait", waits)
	}
}

func TestPodUpdateTheControllerAsksForOverAnOpenRoundIsAnsweredAtOnceWhileItsReplacementIsInFlight(t *testing.T) {
	t.Parallel()
	rig := newLimitRig(t, fleetIssueA, fleetIssueB)
	rig.tick()
	rig.awaitRounds("the initial walk", fleetIssueA, fleetIssueB)
	rig.answer(fleetIssueA)
	blocked := &blockedSchedulingRuntime{Runtime: rig.rt, held: rig.tokens[fleetClaim{fleetIssueA, claim.RoleArchitect}],
		orphanEntered: make(chan struct{}), callEntered: make(chan struct{}), release: make(chan struct{})}
	rig.s.runtime = blocked
	rig.s.plan.orphanSweep = time.Second
	rig.s.podRoundRecordBound = 10 * time.Second
	rig.s.refreshGate = supervise.NewRefreshGate(0)
	ctx, cancel := context.WithCancel(context.Background())
	rig.s.wg.Add(1)
	go func() { defer rig.s.wg.Done(); rig.s.schedulePodUpdates(pg.Worker(ctx, pg.ClassSupervise)) }()
	t.Cleanup(func() { cancel(); close(blocked.release); rig.s.wg.Wait() })
	testwait.Receive(t, "the replacement of A's pod to hold its runtime call", blocked.callEntered)
	if _, active := rig.s.podOperationEnd(fleetIssueA); !active {
		t.Fatal("A's replacement is not registered in flight")
	}
	round := rig.round(fleetIssueA)
	if c := rig.claimOf(fleetIssueA, claim.RoleArchitect); c.UpdateRound != round {
		t.Fatalf("A's architect records round %q, want the open round %q", c.UpdateRound, round)
	}

	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())
	status, body := route.ask(fleetIssueA)
	var got api.PodUpdateResponse
	if err := json.Unmarshal(body, &got); status != http.StatusOK || err != nil || got.Round != round || got.Opened {
		t.Fatalf("the request answered %d %s, want 200 with the open round %q, not opened", status, body, round)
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
	rig.s.podUpdateEndedMu.Lock()
	ended := rig.s.podUpdateEnded[podUpdateIssue]
	rig.s.podUpdateEndedMu.Unlock()
	if ended != podUpdateRound {
		t.Fatalf("this daemon keeps %q as the ended round of %s, want %s", ended, podUpdateIssue, podUpdateRound)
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

func TestPodUpdateTheControllerAsksForBetweenAWalksReadAndItsTurnWritesNoSecondLostWorkMessage(t *testing.T) {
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
	messages := rig.messages()
	if len(messages) != 1 {
		t.Fatalf("the sweep that ended the round wrote on the issue %d times, want once for the pod that went: %q", len(messages), messages)
	}
	if !strings.Contains(messages[0], string(claim.RoleImplementer)) || strings.Contains(messages[0], string(claim.RoleTester)) {
		t.Errorf("the message does not name the implementer alone, the one member that had not answered: %s", messages[0])
	}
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

	rig.s.walkNow(rig.ctx, snapshot)

	if messages := rig.messages(); len(messages) != 1 {
		t.Fatalf("the issue was written on %d times, want once for the pod that went: the walk after the request ended again the round this daemon had ended: %q", len(messages), messages)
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
	rig.s.podRoundRecordBound = 2 * time.Second
	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())

	architect := rig.token(issue, claim.RoleArchitect)
	died := *rig.claimOf(issue, claim.RoleArchitect).Locator
	rig.rt.ScriptResume(fake.SpawnResult{Locator: *podUpdateLocator(architect, issue, rig.pods[issue])})
	entered, release := make(chan struct{}), make(chan struct{})
	releaseMachine := sync.OnceFunc(func() { close(release) })
	rig.rt.HoldResume(func() {
		rig.rt.HoldResume(nil)
		close(entered)
		<-release
	})
	defer releaseMachine()
	go func() {
		m, _ := rig.sup.Machine(architect)
		_ = m.Handle(rig.ctx, supervise.RuntimeObservation{
			Observation: runtime.Observation{Locator: died, Kind: runtime.Gone, Detail: "the process ended"},
		})
	}()
	select {
	case <-entered:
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

	<-walk
	claims := holdLock(t, rig.pool.Config(), "the claims", "lock table claims in access exclusive mode")
	letGo := sync.OnceFunc(func() { _ = claims.tx.Rollback(context.Background()) })
	t.Cleanup(letGo)
	answers = serve(context.Background())
	select {
	case recorder = <-answers:
	case <-time.After(10 * time.Second):
		t.Fatalf("a live request never answered within %s while its read of the claims waited, though its bound is %s", 10*time.Second, rig.s.podRoundRecordBound)
	}
	busy(recorder)
	select {
	case walk <- struct{}{}:
		<-walk
	default:
		t.Error("the request whose read of the claims passed its bound still holds the walk's turn")
	}
	testwait.Eventually(t, "the expired claim census to release its table-lock wait", func() bool {
		_, waiting, err := waiterOn(rig.ctx, rig.pool, "%select c.token%", claims)
		return err == nil && !waiting
	})
	rig.s.podRoundRecordBound = 0
	parent, cancelParent := context.WithCancel(context.Background())
	defer cancelParent()
	cancelled := make(chan error, 1)
	go func() {
		_, _, err := rig.s.postRequestedPodUpdate(parent, podUpdateIssue)
		cancelled <- err
	}()
	testwait.Eventually(t, "the request's new claim census to wait for the table lock", func() bool {
		_, waiting, err := waiterOn(rig.ctx, rig.pool, "%select c.token%", claims)
		return err == nil && waiting
	})
	cancelParent()
	if err := testwait.Receive(t, "the blocked census to answer after parent cancellation", cancelled); !errors.Is(err, context.Canceled) {
		t.Errorf("the cancelled census answered %v, want context.Canceled", err)
	}
	select {
	case walk <- struct{}{}:
		<-walk
	default:
		t.Error("the cancelled census still holds the walk's turn")
	}
	letGo()
	for _, role := range roles {
		rig.settle(role)
		if c := rig.claimOf(role); c.UpdateRound != "" {
			t.Errorf("the %s records round %q after a blocked census expired or was cancelled, want none", role, c.UpdateRound)
		}
	}
	if opened, inFlight := charged(rig.s); !opened.IsZero() || len(inFlight) != 0 {
		t.Errorf("the blocked census charged an opening at %v, in flight %v, want nothing charged", opened, inFlight)
	}
	if asks := rig.asks(); len(asks) != 0 {
		t.Errorf("the blocked census left %d asks, want none: %+v", len(asks), asks)
	}

	route.answered(podUpdateIssue, requestedRound)
	for _, role := range roles {
		rig.awaitRound(role, podUpdateRound)
	}
}

func TestPodUpdateTheControllerAsksForOverAKeptPodOpensARoundThatKeepsItAgain(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)

	rig.answerControllersRound(roles...)
	rig.roundEndsKept("over a workspace that holds an unpushed commit", roles...)
	if reason, pod := rig.keptReason(); reason != pods.DeclineUnpushedWork || pod != podUpdatePod {
		t.Fatalf("the decline row reads %q of pod %q, want unpushed_work of the round's pod %s", reason, pod, podUpdatePod)
	}
	rig.driftsBy(runtime.DriftReason{Kind: runtime.DriftImage, Text: imageDrift})
	rig.noRoundOver("by the walk over the kept pod, whose drift only drains", roles...)

	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())
	route.answered(podUpdateIssue, requestedRound)
	for _, role := range roles {
		if c := rig.awaitAsked(role, podUpdateRound); c.UpdateReasons != requestedPodUpdateReasons {
			t.Fatalf("the %s records the reasons %q, want %q", role, c.UpdateReasons, requestedPodUpdateReasons)
		}
	}
	for _, role := range roles {
		rig.signal(role, "a1b2c3d")
	}
	rig.settleAll()

	rig.roundEndsKept("over a kept pod whose workspace still holds the unpushed commit", roles...)
	if reads := rig.workspaceReads(); reads != 2 {
		t.Fatalf("the workspace was read %d times, want once before each round's replacement", reads)
	}
	if reason, pod := rig.keptReason(); reason != pods.DeclineUnpushedWork || pod != podUpdatePod {
		t.Fatalf("the decline row reads %q of pod %q after the requested round, want unpushed_work of the kept pod %s", reason, pod, podUpdatePod)
	}
}

func TestPodUpdateTheControllerAsksForOverAKeptPodBeforeTheNextWalkAsksEachRoleAgain(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
	rig.answerControllersRound(roles...)
	for range roundSweeps {
		if rig.s.sweepEnded(podUpdateIssue, podUpdateRound) {
			break
		}
		rig.tick()
	}
	rig.settleAll()
	for _, role := range roles {
		if c := rig.claimOf(role); c.UpdateRound != "" {
			t.Fatalf("the %s records the round %q, want none: the pod was kept and its round ended", role, c.UpdateRound)
		}
	}
	first, reads := len(rig.asks()), rig.workspaceReads()

	rig.clock.advance(time.Second)
	newPodUpdateRoute(t, rig.s, rig.sup, quietLogger()).answered(podUpdateIssue, requestedRound)
	for range roundSweeps {
		rig.tick()
		rig.runLane()
		rig.settleAll()
	}
	for _, role := range roles {
		if c := rig.claimOf(role); c.UpdateRound != podUpdateRound || c.UpdateTaskedAt == nil {
			t.Errorf("after %d walks the %s records the round %q asked at %v, want %s with its ask delivered", roundSweeps, role, c.UpdateRound, c.UpdateTaskedAt, podUpdateRound)
		}
	}
	if asks := len(rig.asks()) - first; asks != len(roles) {
		t.Errorf("the new opening queued %d asks, want one for each of the %d roles", asks, len(roles))
	}
	if after := rig.workspaceReads(); after != reads {
		t.Errorf("the workspace was read %d times before the new opening's bound, want no read: neither role answered", after-reads)
	}

	rig.clock.advance(podUpdateGrace + time.Minute)
	for range roundSweeps {
		rig.tick()
		rig.settleAll()
	}
	if after := rig.workspaceReads(); after != reads+1 {
		t.Errorf("the workspace was read %d times once the new opening's bound passed, want one read for its decision", after-reads)
	}
	for _, role := range roles {
		if c := rig.claimOf(role); c.UpdateRound != "" {
			t.Errorf("the %s still records the round %q past the new opening's bound, want it decided and ended", role, c.UpdateRound)
		}
	}
}

func TestPodUpdateTheControllerAsksForAfterALaunchEndedItsRoundAsksTheRoleAndDecides(t *testing.T) {
	t.Parallel()
	const worker = claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(worker))
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())
	route.answered(podUpdateIssue, requestedRound)
	rig.awaitRound(worker, podUpdateRound)
	rig.settleAll()

	ended := rig.claimOf(worker).Locator
	rig.intoRoundPod(worker)
	rig.handle(worker, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *ended, Kind: runtime.Gone, At: rig.clock.Now(), Detail: "the process ended",
	}})
	rig.registerInto(worker, podUpdatePod)
	rig.settleAll()
	rig.awaitClaim(worker, "the launch to end the round over the pod it kept", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	if reads := rig.workspaceReads(); reads != 1 || !rig.s.sweepEnded(podUpdateIssue, podUpdateRound) {
		t.Fatalf("the workspace was read %d times and the round's end is kept %t, want the launch's one read to have ended it", reads, rig.s.sweepEnded(podUpdateIssue, podUpdateRound))
	}
	if asked := rig.askedOf(worker); asked != 0 {
		t.Fatalf("the worker was asked %d times before the launch, want none: no walk has run", asked)
	}

	rig.clock.advance(time.Second)
	route.answered(podUpdateIssue, requestedRound)
	opened := rig.awaitRound(worker, podUpdateRound).UpdateOpenedAt
	for range roundSweeps {
		rig.tick()
		rig.runLane()
		rig.settleAll()
	}
	if c := rig.claimOf(worker); c.UpdateTaskedAt == nil || rig.askedOf(worker) != 1 || rig.deliveredTo(worker) != 1 {
		t.Errorf("%d walks after the opening at %v the worker is asked %d times, reached %d times and marked %v, want one ask that reached it",
			roundSweeps, opened, rig.askedOf(worker), rig.deliveredTo(worker), c.UpdateTaskedAt)
	}

	rig.clock.advance(podUpdateGrace + time.Minute)
	for range roundSweeps {
		rig.tick()
		rig.settleAll()
	}
	if c, reads := rig.claimOf(worker), rig.workspaceReads(); c.UpdateRound != "" || reads != 2 {
		t.Errorf("past the bound the worker records the round %q after %d reads of the workspace, want the round decided by its own read and ended", c.UpdateRound, reads)
	}
}

func TestPodUpdateARepostReadBeforeTheRoundsEndOpensNothingAfterIt(t *testing.T) {
	t.Parallel()
	const worker = claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(worker))
	newPodUpdateRoute(t, rig.s, rig.sup, quietLogger()).answered(podUpdateIssue, requestedRound)
	rig.awaitRound(worker, podUpdateRound)
	group := rig.snapshot()
	for i := range group {
		group[i].UpdateRound, group[i].UpdateOpenedAt = "", nil
	}
	sweep := rig.s.readPodUpdateSweep(rig.clock.Now(), map[string][]supervise.Claim{podUpdateIssue: group})
	rig.s.endPodUpdates(podUpdateIssue, podUpdateRound)
	rig.awaitClaim(worker, "the end of the round", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.settleAll()
	if _, again := sweep.reposts(podUpdateIssue, podUpdateRound); !again {
		t.Fatal("the sweep read no opening in flight, want the first one, whose record its claims do not show yet")
	}
	rig.s.openPodUpdateUnderLimits(rig.ctx, &sweep, podUpdateIssue, group, group, podUpdatePod, requestedPodUpdateReasons, ghrepo.MustParse(podUpdateRepo), rig.s.roundClockNow())
	rig.settleAll()
	if c := rig.claimOf(worker); c.UpdateRound != "" {
		t.Fatalf("a repost after the end put the worker back in round %q", c.UpdateRound)
	}
}

func TestPodUpdateAnOpeningIsRecordedBeforeAnyRoleHearsOfIt(t *testing.T) {
	t.Parallel()
	const worker = claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(worker))
	rig.settleAll()
	group := rig.snapshot()
	sweep := rig.s.readPodUpdateSweep(rig.clock.Now(), map[string][]supervise.Claim{podUpdateIssue: group})
	recorded := func() bool {
		rig.s.podUpdateMu.Lock()
		defer rig.s.podUpdateMu.Unlock()
		return rig.s.podUpdateOpened[podUpdateIssue].round == podUpdateRound
	}

	rig.sup.mu.Lock()
	tell := sync.OnceFunc(rig.sup.mu.Unlock)
	t.Cleanup(tell)
	opened := make(chan struct{})
	go func() {
		defer close(opened)
		rig.s.openPodUpdateUnderLimits(rig.ctx, &sweep, podUpdateIssue, group, group, podUpdatePod, requestedPodUpdateReasons, ghrepo.MustParse(podUpdateRepo), rig.s.roundClockNow())
	}()
	var held time.Time
	testwait.Eventually(t, "the opening to stand at its first post", func() bool {
		if rig.s.podUpdateEndedMu.TryLock() {
			rig.s.podUpdateEndedMu.Unlock()
			held = time.Time{}
			return false
		}
		if held.IsZero() {
			held = time.Now()
		}
		return time.Since(held) > 200*time.Millisecond
	})
	if !recorded() {
		t.Error("the opening has no record while its opens are being posted, so an end that follows them at once would leave one behind")
	}
	tell()
	testwait.Receive(t, "the opening to be posted", opened)
	rig.awaitRound(worker, podUpdateRound)
	rig.s.endPodUpdates(podUpdateIssue, podUpdateRound)
	rig.awaitClaim(worker, "the end of the round", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.settleAll()
	if recorded() {
		t.Error("the ended round left the record of its opening behind")
	}
	newPodUpdateRoute(t, rig.s, rig.sup, quietLogger()).answered(podUpdateIssue, requestedRound)
}

type expiredCensusCommit struct {
	pgx.QueryTracer
	read      context.Context
	committed bool
}

func (c *expiredCensusCommit) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ctx = c.QueryTracer.TraceQueryStart(ctx, conn, data)
	if strings.HasPrefix(data.SQL, "select c.token") {
		c.read = ctx
	}
	if strings.EqualFold(data.SQL, "commit") && c.read != nil {
		<-c.read.Done()
	}
	return ctx
}

func (c *expiredCensusCommit) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	c.QueryTracer.TraceQueryEnd(ctx, conn, data)
	if data.CommandTag.String() == "COMMIT" && data.Err == nil && c.read != nil {
		c.committed = true
	}
}

func TestPodUpdateTheControllerAsksForRefusesASuccessfulCensusPastItsRequestBound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, issue string
		roles       []podUpdateRole
	}{
		{"no claim", "LEGION-999", []podUpdateRole{readyWorker(claim.RoleImplementer)}},
		{"open round", podUpdateIssue, []podUpdateRole{onRecord(readyWorker(claim.RoleImplementer))}},
		{"two pods", podUpdateIssue, []podUpdateRole{readyWorker(claim.RoleImplementer),
			{role: claim.RoleTester, state: supervise.StateReady, session: true, pod: podUpdatePreviousPod}}},
		{"no pod", podUpdateIssue, []podUpdateRole{{role: claim.RoleImplementer, state: supervise.StateQueued}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, tc.roles...)
			rig.settleAll()
			trace := &expiredCensusCommit{QueryTracer: sqlcheck.Process}
			st, err := store.OpenGated(rig.ctx, rig.pool.Config().ConnString(), pg.Gate{}, trace)
			if err != nil {
				t.Fatalf("open the store whose census commits after expiry: %v", err)
			}
			t.Cleanup(st.Close)
			st.Pool().UseProject(podUpdateProject)
			rig.sup.store = st
			rig.s.podRoundRecordBound = 300 * time.Millisecond
			route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())
			recorder := httptest.NewRecorder()
			route.handler.ServeHTTP(recorder, route.request(context.Background(), tc.issue))
			if trace.read == nil || !errors.Is(trace.read.Err(), context.DeadlineExceeded) || !trace.committed {
				t.Fatalf("the claim census must commit successfully after expiry: read=%v committed=%t", trace.read, trace.committed)
			}
			var failure api.Failure
			if err := json.Unmarshal(recorder.Body.Bytes(), &failure); err != nil {
				t.Fatalf("decode the request's answer: %v; body %s", err, recorder.Body)
			}
			if recorder.Code != http.StatusServiceUnavailable || failure.Code != "POD_UPDATE_BUSY" ||
				recorder.Header().Get("Retry-After") != strconv.Itoa(int(orphanSweepInterval/time.Second)) {
				t.Fatalf("the successful expired census answered %d %s, want 503 POD_UPDATE_BUSY with the sweep retry: %s",
					recorder.Code, failure.Code, recorder.Body)
			}
			if opened, inFlight := charged(rig.s); !opened.IsZero() || len(inFlight) != 0 || len(rig.asks()) != 0 {
				t.Fatalf("the expired census charged an opening at %v, in flight %v, asks %+v", opened, inFlight, rig.asks())
			}
		})
	}
}
