package daemon

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const backstopBound = 4 * time.Hour

type backstopRig struct {
	t        *testing.T
	s        *supervision
	sup      *supervisor
	rt       *fake.Runtime
	mu       sync.Mutex
	rows     map[string][]record.OutboxPayload
	attempts int
	reports  int
	refuse   error
}

func newBackstopRig(t *testing.T) *backstopRig {
	t.Helper()
	sup, rt := newPluginSupervisor(t, api.DaemonAPIVersion(), true)
	rig := &backstopRig{t: t, sup: sup, rt: rt, rows: map[string][]record.OutboxPayload{}}
	cfg := config.Config{
		Project: "legion",
		WorkerStallBackstops: map[claim.Role]time.Duration{
			claim.RoleImplementer: backstopBound,
			claim.RoleTester:      backstopBound,
			claim.RolePlanner:     backstopBound,
			claim.RoleController:  backstopBound,
			claim.RoleMerger:      0,
		},
	}
	rig.s = &supervision{
		cfg: cfg, log: quietLogger(), supervisor: sup, plan: plan{clock: stillClock{}, enqueue: func(_ context.Context, issue string, payloads ...record.OutboxPayload) (bool, error) {
			rig.mu.Lock()
			defer rig.mu.Unlock()
			rig.attempts++
			if rig.refuse != nil {
				return false, rig.refuse
			}
			rig.rows[issue] = append(rig.rows[issue], payloads...)
			return true, nil
		}},
		refreshGate: supervise.NewRefreshGate(0),
	}
	sup.deps.StallBackstopped = func(c supervise.Claim, stop supervise.StallBackstopStop) {
		rig.mu.Lock()
		rig.reports++
		rig.mu.Unlock()
		rig.s.stallBackstopped(c, stop)
	}
	return rig
}

func (r *backstopRig) reported() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reports
}

func (r *backstopRig) claimStore() *outboxClaimStore {
	r.t.Helper()
	store, ok := r.sup.deps.Store.(*outboxClaimStore)
	if !ok {
		r.t.Fatalf("the rig's store is %T, want the claims fake the supervisor is built with", r.sup.deps.Store)
	}
	return store
}

func (r *backstopRig) refusing(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refuse = err
}

func (r *backstopRig) awaitOwed(token claim.Token) {
	r.t.Helper()
	testwait.Eventually(r.t, "supervision to keep the refused notice for the next sweep", func() bool {
		r.s.backstopMu.Lock()
		defer r.s.backstopMu.Unlock()
		_, owed := r.s.backstopOwed[token]
		return owed
	})
}

func (r *backstopRig) attemptsMade() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.attempts
}

func (r *backstopRig) claim(role claim.Role, issue string, silent time.Duration, call bool) supervise.Claim {
	r.t.Helper()
	project, err := claim.ProjectToken("legion")
	if err != nil {
		r.t.Fatal(err)
	}
	token, err := claim.NewToken(project, issue, role)
	if err != nil {
		r.t.Fatal(err)
	}
	now := time.Now()
	at := now.Add(-silent)
	c := supervise.Claim{
		Token: token, Project: project, Tree: issue, Issue: issue, Role: role, Generation: 1,
		State: supervise.StateWorking, Session: "ses_" + string(role), SessionFile: "/sessions/" + string(role) + ".jsonl",
		PluginContract: api.DaemonAPIVersion(), Locator: pluginTestLocator(token),
		Pending: &supervise.Delivery{ID: "delivery-" + string(role), Task: "work the phase",
			QueuedAt: at.Add(-time.Hour), DeliveredAt: at.Add(-time.Hour), ConfirmedAt: at.Add(-time.Hour)},
		Step: supervise.StepRecord{TurnStartedAt: at},
	}
	if call {
		c.Step.At, c.Step.StartedAt = at, at
		c.Step.TurnStartedAt = at.Add(-time.Hour)
		c.Step.Tool, c.Step.CallID, c.Step.ArgsBytes, c.Step.ArgsHash = "bash", "toolu_impl_11", 128, "9f2b7c0d1e3a4b5c"
	}
	return c
}

func (r *backstopRig) supervising(claims ...supervise.Claim) []supervise.Claim {
	r.t.Helper()
	if _, err := r.sup.restore(context.Background(), claims); err != nil {
		r.t.Fatalf("restore: %v", err)
	}
	return claims
}

func (r *backstopRig) sweep(claims []supervise.Claim) {
	r.t.Helper()
	r.s.backstopStalledTurns(context.Background(), claims)
}

func (r *backstopRig) settled(c supervise.Claim) {
	r.t.Helper()
	if !r.sup.post(c.Token, supervise.RequestTreeClose{Claim: c.Token}) {
		r.t.Fatalf("no machine of %s took the close posted behind the sweep's own events", c.Token)
	}
	testwait.Eventually(r.t, "the claim to answer a close posted behind the sweep's own events", func() bool {
		m, ok := r.sup.Machine(c.Token)
		return !ok || m.Claim().State == supervise.StateRetired
	})
}

func (r *backstopRig) awaitResumed(token claim.Token, want int) {
	r.t.Helper()
	testwait.Eventually(r.t, "the stalled claim's session to be brought back", func() bool {
		return len(r.resumes(token)) == want
	})
}

func (r *backstopRig) notices(issue string) []record.Notice {
	r.t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	var notices []record.Notice
	for _, payload := range r.rows[issue] {
		if notice, ok := payload.(record.Notice); ok {
			notices = append(notices, notice)
		}
	}
	return notices
}

func (r *backstopRig) written(issue string) []record.OutboxPayload {
	r.t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.rows[issue])
}

func (r *backstopRig) awaitNotices(issue string, want int) []record.Notice {
	r.t.Helper()
	testwait.Eventually(r.t, fmt.Sprintf("%d notice rows on %s", want, issue), func() bool {
		return len(r.notices(issue)) == want
	})
	return r.notices(issue)
}

func (r *backstopRig) resumes(token claim.Token) []fake.Call {
	r.t.Helper()
	var made []fake.Call
	for _, call := range r.rt.CallsOf("Resume") {
		if call.Spec.Claim == token {
			made = append(made, call)
		}
	}
	return made
}

func TestTheStallBackstopEndsAStalledTurnAndTellsTheOwnerOnce(t *testing.T) {
	t.Parallel()
	rig := newBackstopRig(t)
	stalled := rig.claim(claim.RoleImplementer, "LEGION-209", backstopBound+30*time.Minute, true)
	claims := rig.supervising(stalled)

	rig.sweep(claims)

	rig.awaitResumed(stalled.Token, 1)
	m, ok := rig.sup.Machine(stalled.Token)
	if !ok {
		t.Fatal("the stalled claim is not supervised")
	}
	if held := m.Claim(); held.Pending == nil || !held.Pending.Interrupted {
		t.Fatalf("the claim's pending task after the backstop = %+v, want the task it was serving still owed", held.Pending)
	}
	if held := m.Claim(); held.Session != "ses_implementer" || held.Budgets != (supervise.Budgets{}) {
		t.Fatalf("the claim after the backstop = %+v, want the same session and nothing charged", held)
	}
	notices := rig.awaitNotices("LEGION-209", 1)
	notice := notices[0]
	if notice.Kind != "worker-stalled" || notice.Role != claim.RoleImplementer {
		t.Fatalf("the notice = %+v, want a worker-stalled of the implementer", notice)
	}
	for _, want := range []string{
		"the daemon ended the implementer's turn and started a replacement in its place",
		"4h30m0s ago",
		"past the 4h0m0s this deployment gives the role",
		"bash (toolu_impl_11)",
		"has not ended",
		"still owed",
		"its session was brought back on the replacement the daemon started",
	} {
		if !strings.Contains(notice.Reason, want) {
			t.Errorf("the notice says %q, which does not carry %q", notice.Reason, want)
		}
	}
	if strings.Contains(notice.Reason, "9f2b7c0d1e3a4b5c") {
		t.Errorf("the notice carries the call's fingerprint: %q", notice.Reason)
	}

	rig.sweep(claims)
	rig.settled(stalled)
	if told := rig.reported(); told != 1 {
		t.Fatalf("the machines' reports = %d, want the owner told once per stall: the second sweep ended nothing", told)
	}
	if notices := rig.notices("LEGION-209"); len(notices) != 1 {
		t.Fatalf("notices after the second sweep = %+v, want the owner told once per stall", notices)
	}
}

func TestTheStallBackstopJudgesAClaimWithNoCallFromItsTurnsStart(t *testing.T) {
	t.Parallel()
	rig := newBackstopRig(t)
	stalled := rig.claim(claim.RoleTester, "LEGION-210", backstopBound+time.Minute, false)
	claims := rig.supervising(stalled)

	rig.sweep(claims)

	rig.awaitResumed(stalled.Token, 1)
	notices := rig.awaitNotices("LEGION-210", 1)
	if !strings.Contains(notices[0].Reason, "the daemon saw no call of this turn") {
		t.Fatalf("notices = %+v, want one naming a turn with no call the daemon saw", notices)
	}
}

func TestTheStallBackstopLeavesTheseClaimsAlone(t *testing.T) {
	t.Parallel()
	for name, build := range map[string]func(*backstopRig) supervise.Claim{
		"an agent still stepping inside its bound": func(r *backstopRig) supervise.Claim {
			return r.claim(claim.RoleImplementer, "LEGION-211", backstopBound-time.Minute, true)
		},
		"a role whose bound is 0, however long its agent is silent": func(r *backstopRig) supervise.Claim {
			return r.claim(claim.RoleMerger, "LEGION-212", 50*backstopBound, true)
		},
		"a role whose bound is 0 and whose turn made no call at all": func(r *backstopRig) supervise.Claim {
			return r.claim(claim.RoleMerger, "LEGION-213", 50*backstopBound, false)
		},
		"a claim in no turn": func(r *backstopRig) supervise.Claim {
			c := r.claim(claim.RoleImplementer, "LEGION-214", backstopBound+time.Hour, true)
			c.State = supervise.StateIdle
			return c
		},
		"a claim an update round is carrying": func(r *backstopRig) supervise.Claim {
			c := r.claim(claim.RoleImplementer, "LEGION-215", backstopBound+time.Hour, true)
			c.UpdateRound, c.UpdateReasons = supervise.PodRound("9d3f0c7a"), "image moved"
			return c
		},
		"a claim whose record holds nothing at all": func(r *backstopRig) supervise.Claim {
			c := r.claim(claim.RoleImplementer, "LEGION-216", backstopBound+time.Hour, true)
			c.Step = supervise.StepRecord{}
			return c
		},
		"a role the configuration names no bound for, inside the ladder it defaults to": func(r *backstopRig) supervise.Claim {
			return r.claim(claim.RoleReviewer, "LEGION-217", 3*time.Hour, true)
		},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newBackstopRig(t)
			left := build(rig)
			claims := rig.supervising(left)

			rig.sweep(claims)
			rig.settled(left)

			if resumes := rig.resumes(left.Token); len(resumes) != 0 {
				t.Fatalf("resumes = %d, want the claim left alone", len(resumes))
			}
			if told := rig.reported(); told != 0 {
				t.Fatalf("the machines' reports = %d, want nobody told: this claim's turn is not the backstop's to end", told)
			}
			if notices := rig.notices(left.Issue); len(notices) != 0 {
				t.Fatalf("notices = %+v, want nobody told", notices)
			}
		})
	}
}

func TestTheStallBackstopEndsAStalledControllerAndWritesOnNoIssue(t *testing.T) {
	t.Parallel()
	rig := newBackstopRig(t)
	project, err := claim.ProjectToken("legion")
	if err != nil {
		t.Fatal(err)
	}
	controller := rig.claim(claim.RolePlanner, "LEGION-218", backstopBound+time.Hour, true)
	controller.Token = claim.ControllerToken(project)
	controller.Role, controller.Issue, controller.Tree = claim.RoleController, "", ""
	controller.Locator = pluginTestLocator(controller.Token)
	claims := rig.supervising(controller)

	rig.sweep(claims)

	rig.awaitResumed(controller.Token, 1)
	rig.settled(controller)
	if rows := rig.written(""); len(rows) != 0 {
		t.Fatalf("rows written on no issue = %+v, want none: a controller's claim has no owner to tell", rows)
	}
	if told := rig.reported(); told != 1 {
		t.Fatalf("the machines' reports = %d, want the one end the backstop made: the controller's turn is ended like any other", told)
	}
}

func TestTheStallBackstopWritesNothingForAClaimOnNoIssue(t *testing.T) {
	t.Parallel()
	rig := newBackstopRig(t)
	project, err := claim.ProjectToken("legion")
	if err != nil {
		t.Fatal(err)
	}
	controller := rig.claim(claim.RolePlanner, "LEGION-218", backstopBound+time.Hour, true)
	controller.Token = claim.ControllerToken(project)
	controller.Role, controller.Issue, controller.Tree = claim.RoleController, "", ""
	stop := supervise.StallBackstopStop{Step: controller.Step, LastStep: controller.Step.LastStep(),
		Bound: backstopBound, End: supervise.EndRelaunched}

	if told := rig.s.tellStallBackstopped(context.Background(), controller, stop); !told {
		t.Fatal("the notice of a claim on no issue reports the owner untold, want it told: there is nobody to tell, and keeping it would retry it at every sweep")
	}

	if tried := rig.attemptsMade(); tried != 0 {
		t.Fatalf("supervision tried %d writes, want none: a controller's claim is on no issue", tried)
	}
	if rows := rig.written(""); len(rows) != 0 {
		t.Fatalf("rows written on no issue = %+v, want none", rows)
	}
}

func TestTheStallBackstopTellsTheOwnerAgainWhenTheRowIsRefused(t *testing.T) {
	t.Parallel()
	rig := newBackstopRig(t)
	rig.refusing(errors.New("the store is down"))
	stalled := rig.claim(claim.RolePlanner, "LEGION-219", backstopBound+time.Hour, true)
	claims := rig.supervising(stalled)

	rig.sweep(claims)
	rig.awaitResumed(stalled.Token, 1)
	rig.awaitOwed(stalled.Token)
	if notices := rig.notices("LEGION-219"); len(notices) != 0 {
		t.Fatalf("notices = %+v, want none taken", notices)
	}

	rig.refusing(nil)
	rig.sweep(claims)
	rig.settled(stalled)

	if told := rig.reported(); told != 1 {
		t.Fatalf("the machines' reports = %d, want the one end told however often its row is written", told)
	}
	if notices := rig.notices("LEGION-219"); len(notices) != 1 {
		t.Fatalf("notices after the refusal cleared = %+v, want the owner told then", notices)
	}
}

func TestTheStallBackstopKeepsTheNewerNoticeOwedWhileTheSweepRetriedTheOlder(t *testing.T) {
	t.Parallel()
	stopAt := func(call string, at time.Time) supervise.StallBackstopStop {
		step := supervise.StepRecord{TurnStartedAt: at.Add(-time.Hour), At: at, StartedAt: at, Tool: "bash", CallID: call}
		return supervise.StallBackstopStop{Step: step, LastStep: step.LastStep(), Bound: backstopBound, End: supervise.EndRelaunched}
	}
	older := stopAt("toolu_older", time.Now().Add(-3*backstopBound))
	newer := stopAt("toolu_newer", time.Now().Add(-backstopBound-time.Hour))
	for _, tc := range []struct {
		name      string
		newerOwed string
		told      supervise.StallBackstopStop
		untold    supervise.StallBackstopStop
	}{
		{name: "a newer notice owed during the refused retry", newerOwed: "during", told: newer, untold: older},
		{name: "a newer notice owed after the refused retry", newerOwed: "after", told: newer, untold: older},
		{name: "no newer notice owed", newerOwed: "never", told: older, untold: newer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := rigClaim()
			var (
				mu      sync.Mutex
				refused = true
				during  func()
				notices []record.Notice
			)
			s := &supervision{log: quietLogger(), plan: plan{clock: stillClock{}}}
			s.plan.enqueue = func(_ context.Context, _ string, payloads ...record.OutboxPayload) (bool, error) {
				mu.Lock()
				refusing, inside := refused, during
				during = nil
				if !refusing {
					for _, payload := range payloads {
						if notice, ok := payload.(record.Notice); ok {
							notices = append(notices, notice)
						}
					}
				}
				mu.Unlock()
				if !refusing {
					return true, nil
				}
				if inside != nil {
					inside()
				}
				return false, errors.New("the store is down")
			}
			s.oweStallNotice(c, older)
			if tc.newerOwed == "during" {
				during = func() { s.oweStallNotice(c, newer) }
			}

			s.backstopStalledTurns(context.Background(), nil)
			if tc.newerOwed == "after" {
				s.oweStallNotice(c, newer)
			}
			mu.Lock()
			refused = false
			mu.Unlock()
			s.backstopStalledTurns(context.Background(), nil)

			mu.Lock()
			defer mu.Unlock()
			if len(notices) != 1 {
				t.Fatalf("notices after the refusal cleared = %+v, want one", notices)
			}
			if reason := notices[0].Reason; !strings.Contains(reason, tc.told.Step.CallID) || strings.Contains(reason, tc.untold.Step.CallID) {
				t.Fatalf("the owner was told %q, want the record that names %s and not %s", reason, tc.told.Step.CallID, tc.untold.Step.CallID)
			}
		})
	}
}

func TestTheStallBackstopTellsTheControllerOfATreeArchitectsStallOnlyWhenItFailedTheClaimOverAnUnconfirmedStop(t *testing.T) {
	t.Parallel()
	rig := newBackstopRig(t)
	root := rig.claim(claim.RolePlanner, "LEGION-220", backstopBound+time.Hour, true)
	root.Role = claim.RoleArchitect
	rig.s.cfg.WorkerStallBackstops[claim.RoleArchitect] = backstopBound
	claims := rig.supervising(root)

	rig.sweep(claims)

	rig.awaitResumed(root.Token, 1)
	rig.awaitNotices("LEGION-220", 1)
	rows := rig.written("LEGION-220")
	if len(rows) != 1 {
		t.Fatalf("rows on the root issue = %+v, want the architect's notice alone: a relaunched stall fails nothing", rows)
	}
	if notice, isNotice := rows[0].(record.Notice); !isNotice || notice.Kind != "worker-stalled" {
		t.Fatalf("rows = %+v, want a worker-stalled notice to the architect", rows)
	}

	failed := supervise.StallBackstopStop{Step: root.Step, LastStep: root.Step.LastStep(), Bound: backstopBound,
		End: supervise.EndFailed, LaunchFailures: 3, StopUnconfirmed: true}
	if told := rig.s.tellStallBackstopped(context.Background(), root, failed); !told {
		t.Fatal("the failed end of the architect's stall reports its owner untold, want it told")
	}
	rows = rig.written("LEGION-220")
	if len(rows) != 3 {
		t.Fatalf("rows after the failed end = %+v, want two more: the architect's notice and the controller's", rows)
	}
	notice, isNotice := rows[1].(record.Notice)
	controllers, isController := rows[2].(record.ControllerNotice)
	if !isNotice || !isController || notice.Kind != "worker-stalled" {
		t.Fatalf("rows = %+v, want a worker-stalled notice and the controller's copy of it", rows[1:])
	}
	if !reflect.DeepEqual(record.Notice(controllers), notice) {
		t.Fatalf("the controller's copy = %+v, want the architect's own %+v", controllers, notice)
	}

	worker := rig.claim(claim.RoleTester, "LEGION-220", backstopBound+time.Hour, true)
	rig.sweep(rig.supervising(worker))
	rig.settled(worker)
	rig.awaitNotices("LEGION-220", 3)
	if rows := rig.written("LEGION-220"); len(rows) != 4 {
		t.Fatalf("rows after the worker's stall = %+v, want one more, the architect's alone", rows)
	}
}

func failedArchitectStall(t *testing.T, unconfirmed bool) (record.Notice, []record.OutboxPayload) {
	t.Helper()
	rig := newBackstopRig(t)
	root := rig.claim(claim.RoleArchitect, "LEGION-233", backstopBound+time.Hour, true)
	failed := supervise.StallBackstopStop{Step: root.Step, LastStep: root.Step.LastStep(), Bound: backstopBound,
		End: supervise.EndFailed, LaunchFailures: 3, StopUnconfirmed: unconfirmed}
	if told := rig.s.tellStallBackstopped(context.Background(), root, failed); !told {
		t.Fatal("the failed end of the architect's stall reports its owner untold, want it told")
	}
	rows := rig.written("LEGION-233")
	if len(rows) == 0 {
		t.Fatal("no rows on the architect's issue, want the architect's notice at least")
	}
	notice, isNotice := rows[0].(record.Notice)
	if !isNotice || notice.Kind != stallBackstopNotice || notice.Role != claim.RoleArchitect {
		t.Fatalf("rows = %+v, want a worker-stalled notice of the architect first", rows)
	}
	return notice, rows
}

func TestATreeArchitectsFailedStallOverAnUnconfirmedStopIsCopiedToTheController(t *testing.T) {
	t.Parallel()
	notice, rows := failedArchitectStall(t, true)
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want two: the architect's notice and the controller's copy of a claim that failed over a stop the runtime did not confirm", rows)
	}
	if controllers, isController := rows[1].(record.ControllerNotice); !isController || !reflect.DeepEqual(record.Notice(controllers), notice) {
		t.Fatalf("rows = %+v, want the controller's copy of the architect's notice second", rows)
	}
}

func TestATreeArchitectsFailedStallOverAConfirmedStopIsNotCopiedToTheController(t *testing.T) {
	t.Parallel()
	if _, rows := failedArchitectStall(t, false); len(rows) != 1 {
		t.Fatalf("rows = %+v, want the architect's notice alone: the controller answers the worker-died of a claim that failed over a stop the runtime confirmed", rows)
	}
}

func TestTheStallBackstopTellsTheControllerNothingOfAWorkersStall(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, issue string
	}{
		{"a worker on the tree's root issue", "LEGION-230"},
		{"a worker on a child issue", "LEGION-231"},
	} {
		for _, end := range supervise.ProcessEnds() {
			if !end.TellsOwner() {
				continue
			}
			for _, unconfirmed := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, %s, stop unconfirmed %t", tc.name, end, unconfirmed), func(t *testing.T) {
					rig := newBackstopRig(t)
					worker := rig.claim(claim.RoleTester, tc.issue, backstopBound+time.Hour, true)
					worker.Tree = "LEGION-230"
					stop := supervise.StallBackstopStop{Step: worker.Step, LastStep: worker.Step.LastStep(), Bound: backstopBound,
						End: end, StopUnconfirmed: unconfirmed}
					if end == supervise.EndFailed {
						stop.LaunchFailures = 3
					}
					if told := rig.s.tellStallBackstopped(context.Background(), worker, stop); !told {
						t.Fatal("the worker's stall reports its owner untold, want it told")
					}
					rows := rig.written(tc.issue)
					if len(rows) != 1 {
						t.Fatalf("rows = %+v, want the architect's notice alone: a worker's stall is its architect's whatever its end", rows)
					}
					if notice, isNotice := rows[0].(record.Notice); !isNotice || notice.Kind != stallBackstopNotice || notice.Role != claim.RoleTester {
						t.Fatalf("rows = %+v, want a worker-stalled notice of the tester to its architect", rows)
					}
				})
			}
		}
	}
}

func TestARetriedStallNoticeOfATreeArchitectCopiesTheControllerOnlyWhenItFailedTheClaimOverAnUnconfirmedStop(t *testing.T) {
	t.Parallel()
	for _, end := range supervise.ProcessEnds() {
		if !end.TellsOwner() {
			continue
		}
		for _, unconfirmed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, stop unconfirmed %t", end, unconfirmed), func(t *testing.T) {
				rig := newBackstopRig(t)
				root := rig.claim(claim.RoleArchitect, "LEGION-232", backstopBound+time.Hour, true)
				stop := supervise.StallBackstopStop{Step: root.Step, LastStep: root.Step.LastStep(), Bound: backstopBound,
					End: end, StopUnconfirmed: unconfirmed}
				if end == supervise.EndFailed {
					stop.LaunchFailures = 3
				}
				rig.refusing(errors.New("the store is down"))
				rig.s.stallBackstopped(root, stop)
				rig.awaitOwed(root.Token)
				if rows := rig.written("LEGION-232"); len(rows) != 0 {
					t.Fatalf("rows while the store refused = %+v, want none", rows)
				}

				rig.refusing(nil)
				rig.sweep(nil)
				rig.sweep(nil)

				if tried := rig.attemptsMade(); tried != 2 {
					t.Fatalf("supervision tried %d writes, want 2: the refused one and the next sweep's", tried)
				}
				rows := rig.written("LEGION-232")
				copied := end == supervise.EndFailed && unconfirmed
				want := 1
				if copied {
					want = 2
				}
				if len(rows) != want {
					t.Fatalf("rows after the retry = %+v, want %d: the architect's notice, and the controller's copy only for an end that failed the claim over a stop the runtime did not confirm", rows, want)
				}
				notice, isNotice := rows[0].(record.Notice)
				if !isNotice || notice.Kind != stallBackstopNotice {
					t.Fatalf("rows = %+v, want a worker-stalled notice to the architect first", rows)
				}
				if copied {
					if controllers, isController := rows[1].(record.ControllerNotice); !isController || !reflect.DeepEqual(record.Notice(controllers), notice) {
						t.Fatalf("rows = %+v, want the controller's copy of the architect's notice second", rows)
					}
				}
			})
		}
	}
}

func TestTheStallBackstopTellsNobodyOfATurnItDidNotEnd(t *testing.T) {
	t.Parallel()
	rig := newBackstopRig(t)
	moving := rig.claim(claim.RoleImplementer, "LEGION-221", time.Minute, true)
	rig.supervising(moving)

	swept := moving
	swept.Step.At = swept.Step.At.Add(-backstopBound - time.Hour)
	swept.Step.TurnStartedAt = swept.Step.TurnStartedAt.Add(-backstopBound - time.Hour)
	rig.sweep([]supervise.Claim{swept})
	rig.settled(moving)

	if resumes := rig.resumes(moving.Token); len(resumes) != 0 {
		t.Fatalf("resumes = %d, want the turn left alone: the claim's own record is inside its bound", len(resumes))
	}
	if told := rig.reported(); told != 0 {
		t.Fatalf("the machines' reports = %d, want none: no turn was ended", told)
	}
	if notices := rig.notices("LEGION-221"); len(notices) != 0 {
		t.Fatalf("notices = %+v, want nobody told of a turn that was not ended", notices)
	}
}

func TestTheStallBackstopTellsASuspendedEndAsSuspended(t *testing.T) {
	t.Parallel()
	rig := newBackstopRig(t)
	stalled := rig.claim(claim.RoleImplementer, "LEGION-222", backstopBound+time.Hour, true)
	claims := rig.supervising(stalled)
	m, ok := rig.sup.Machine(stalled.Token)
	if !ok {
		t.Fatal("the stalled claim is not supervised")
	}
	if err := m.Handle(context.Background(), supervise.RequestSuspend{Claim: stalled.Token,
		By: supervise.SuspendedByOperator}); !errors.Is(err, supervise.ErrSuspendHeld) {
		t.Fatalf("a suspension mid-turn = %v, want it held for the turn", err)
	}

	rig.sweep(claims)

	testwait.Eventually(t, "the held suspension to end the stalled turn", func() bool {
		return m.Claim().State == supervise.StateSuspended
	})
	notices := rig.awaitNotices("LEGION-222", 1)
	if resumes := rig.resumes(stalled.Token); len(resumes) != 0 {
		t.Fatalf("resumes = %d, want none: the held suspension ended the process rather than replacing it", len(resumes))
	}
	for _, want := range []string{"still owed", "a suspension that was already waiting for this claim ran instead of a replacement",
		"the claim is suspended with nothing queued for it", "what it waits on is a resume, or a close that retires it (its tree's, or, for a claim of a child, that child's close as done)",
		stallProcessStopped} {
		if !strings.Contains(notices[0].Reason, want) {
			t.Errorf("the notice says %q, which does not carry %q", notices[0].Reason, want)
		}
	}
	if strings.Contains(notices[0].Reason, "brought back") {
		t.Errorf("the notice says the session was brought back, and none was: %q", notices[0].Reason)
	}
}

func TestTheStallBackstopTellsTheOwnerOfAnEndTheStoreWouldNotWrite(t *testing.T) {
	t.Parallel()
	rig := newBackstopRig(t)
	stalled := rig.claim(claim.RoleImplementer, "LEGION-223", backstopBound+time.Hour, true)
	claims := rig.supervising(stalled)
	rig.claimStore().refuse(errors.New("the store is down"))

	rig.sweep(claims)

	notices := rig.awaitNotices("LEGION-223", 1)
	if told := rig.reported(); told != 1 {
		t.Fatalf("the machines' reports = %d, want the one end the backstop made", told)
	}
	if resumes := rig.resumes(stalled.Token); len(resumes) != 0 {
		t.Fatalf("resumes = %d, want none: the launch that replaces the stopped process was never written", len(resumes))
	}
	m, ok := rig.sup.Machine(stalled.Token)
	if !ok {
		t.Fatal("the stalled claim is not supervised")
	}
	if c := m.Claim(); c.State != supervise.StateLaunching || c.Locator != nil {
		t.Fatalf("the claim is %s with locator %+v, want it launching with the stalled process let go", c.State, c.Locator)
	}
	for _, want := range []string{"still owed", "the daemon ended the implementer's turn and did not get a replacement started in its place",
		"the launch that replaces it has not started",
		"either its write was refused, which the daemon tries again at its probe interval",
		"or the daemon's own shutdown cut the launch short, which the daemon's next start takes up",
		"leaves it suspended or failed with nothing started for it instead", "nothing was charged to the claim",
		stallProcessStopped} {
		if !strings.Contains(notices[0].Reason, want) {
			t.Errorf("the notice says %q, which does not carry %q", notices[0].Reason, want)
		}
	}
	for _, never := range []string{"brought back", "nothing runs for the claim", "could not be written"} {
		if strings.Contains(notices[0].Reason, never) {
			t.Errorf("the notice says %q, which claims %q: what this case drives is the store refusing the launch's write, which the daemon tries again at its probe interval — a shutdown cutting the launch short is the other way into the same end, which the row names beside it — and the sentence about the process is the stop clause's", notices[0].Reason, never)
		}
	}
}

func TestTheStallBackstopTellsAStopTheRuntimeWouldNotMake(t *testing.T) {
	t.Parallel()
	rig := newBackstopRig(t)
	stalled := rig.claim(claim.RoleImplementer, "LEGION-227", backstopBound+time.Hour, true)
	claims := rig.supervising(stalled)
	m, ok := rig.sup.Machine(stalled.Token)
	if !ok {
		t.Fatal("the stalled claim is not supervised")
	}
	if err := m.Handle(context.Background(), supervise.RequestSuspend{Claim: stalled.Token,
		By: supervise.SuspendedByOperator}); !errors.Is(err, supervise.ErrSuspendHeld) {
		t.Fatalf("a suspension mid-turn = %v, want it held for the turn", err)
	}
	rig.rt.FailSuspend(errors.New("the pod would not stop"))

	rig.sweep(claims)

	testwait.Eventually(t, "the held suspension to end the stalled turn", func() bool {
		return m.Claim().State == supervise.StateSuspended
	})
	notices := rig.awaitNotices("LEGION-227", 1)
	if !strings.Contains(notices[0].Reason, stallStopRefused) {
		t.Errorf("the notice says %q, which does not carry %q", notices[0].Reason, stallStopRefused)
	}
	if strings.Contains(notices[0].Reason, stallProcessStopped) {
		t.Errorf("the notice says %q, and the runtime refused that stop: the process may be running still", notices[0].Reason)
	}
}

func TestTheStallBackstopTellsTheOwnerOfAnEndThatFailedTheClaim(t *testing.T) {
	t.Parallel()
	rig := newBackstopRig(t)
	stalled := rig.claim(claim.RoleTester, "LEGION-224", backstopBound+time.Hour, true)
	claims := rig.supervising(stalled)
	refused := errors.New("the pod did not start")
	for range rig.sup.deps.Limits.LaunchFailures {
		rig.rt.ScriptResume(fake.SpawnResult{Err: refused})
	}

	rig.sweep(claims)

	notices := rig.awaitNotices("LEGION-224", 1)
	if told := rig.reported(); told != 1 {
		t.Fatalf("the machines' reports = %d, want the one end the backstop made", told)
	}
	m, ok := rig.sup.Machine(stalled.Token)
	if !ok {
		t.Fatal("the stalled claim is not supervised")
	}
	if c := m.Claim(); c.State != supervise.StateFailed {
		t.Fatalf("the claim is %s, want it failed: every try at the replacement was refused", c.State)
	}
	for _, want := range []string{"still owed", "every try at the replacement was refused",
		"the claim is failed and nothing is queued for it",
		"what it waits on is a retry, a later start of its role (a child's next phase start starts that child's failed architect again), " +
			"or a close that retires it (its tree's, or, for a claim of a child, that child's close as done)",
		fmt.Sprintf("the %d launch failures the replacement charged are what it was charged", rig.sup.deps.Limits.LaunchFailures),
		stallProcessStopped} {
		if !strings.Contains(notices[0].Reason, want) {
			t.Errorf("the notice says %q, which does not carry %q", notices[0].Reason, want)
		}
	}
	if strings.Contains(notices[0].Reason, "nothing was charged to the claim") {
		t.Errorf("the notice says nothing was charged, and the launch failures were: %q", notices[0].Reason)
	}
}

func TestTheStallBackstopCountsALaunchFailureChargedOnTheWayToARelaunch(t *testing.T) {
	t.Parallel()
	rig := newBackstopRig(t)
	stalled := rig.claim(claim.RoleImplementer, "LEGION-228", backstopBound+time.Hour, true)
	claims := rig.supervising(stalled)
	rig.rt.ScriptResume(fake.SpawnResult{Err: errors.New("the pod did not start")})

	rig.sweep(claims)

	rig.awaitResumed(stalled.Token, 2)
	notices := rig.awaitNotices("LEGION-228", 1)
	m, ok := rig.sup.Machine(stalled.Token)
	if !ok {
		t.Fatal("the stalled claim is not supervised")
	}
	if c := m.Claim(); c.Locator == nil || c.Budgets.LaunchFailures != 1 {
		t.Fatalf("the claim after the backstop = %+v, want it recording the process the second try started with the one refusal charged", c)
	}
	for _, want := range []string{
		"the daemon ended the implementer's turn and started a replacement in its place",
		"its session was brought back on the replacement the daemon started",
		"the stall itself charged the claim nothing; the one launch failure the replacement charged is what it was charged",
		stallProcessStopped} {
		if !strings.Contains(notices[0].Reason, want) {
			t.Errorf("the notice says %q, which does not carry %q", notices[0].Reason, want)
		}
	}
	if strings.Contains(notices[0].Reason, stallNothingCharged) {
		t.Errorf("the notice says %q, which says nothing was charged to the claim: the claim's budget records the launch failure this replacement charged, and the owner reads the two together", notices[0].Reason)
	}
}

func TestTheStallBackstopCountsALaunchFailureChargedBeforeAPendingRelaunch(t *testing.T) {
	t.Parallel()
	rig := newBackstopRig(t)
	stalled := rig.claim(claim.RoleTester, "LEGION-229", backstopBound+time.Hour, true)
	claims := rig.supervising(stalled)
	rig.rt.ScriptResume(fake.SpawnResult{Err: errors.New("the pod did not start")})
	rig.rt.HoldResume(func() { rig.claimStore().refuse(errors.New("the store is down")) })

	rig.sweep(claims)

	notices := rig.awaitNotices("LEGION-229", 1)
	m, ok := rig.sup.Machine(stalled.Token)
	if !ok {
		t.Fatal("the stalled claim is not supervised")
	}
	if c := m.Claim(); c.State != supervise.StateLaunching || c.Locator != nil || c.Budgets.LaunchFailures != 1 {
		t.Fatalf("the claim after the backstop = %+v, want it launching with nothing started and the one refusal charged", c)
	}
	for _, want := range []string{
		"the daemon ended the tester's turn and did not get a replacement started in its place",
		"the launch that replaces it has not started",
		"the stall itself charged the claim nothing; the one launch failure the replacement charged is what it was charged",
		stallProcessStopped} {
		if !strings.Contains(notices[0].Reason, want) {
			t.Errorf("the notice says %q, which does not carry %q", notices[0].Reason, want)
		}
	}
	if strings.Contains(notices[0].Reason, stallNothingCharged) {
		t.Errorf("the notice says %q, which says nothing was charged to the claim: the claim's budget records the launch failure this replacement charged before its write was refused", notices[0].Reason)
	}
}

func TestTheStallBackstopTellsAParkedRelaunchAsWhatParkTimeSettles(t *testing.T) {
	t.Parallel()
	rig := newBackstopRig(t)
	limiter := pacedWakes()
	rig.sup.deps.WakePace = wakePaceOf(limiter, rig.sup.deps.Clock)
	for range testWakeBurst {
		limiter.Reserve(time.Now())
	}
	stalled := rig.claim(claim.RoleImplementer, "LEGION-226", backstopBound+time.Hour, true)
	claims := rig.supervising(stalled)

	rig.sweep(claims)

	notices := rig.awaitNotices("LEGION-226", 1)
	if told := rig.reported(); told != 1 {
		t.Fatalf("the machines' reports = %d, want the one end the backstop made", told)
	}
	if resumes := rig.resumes(stalled.Token); len(resumes) != 0 {
		t.Fatalf("resumes = %d, want none: the launch that replaces the stalled process waits its turn", len(resumes))
	}
	m, ok := rig.sup.Machine(stalled.Token)
	if !ok {
		t.Fatal("the stalled claim is not supervised")
	}
	if c := m.Claim(); c.State != supervise.StateWorking || c.Locator == nil {
		t.Fatalf("the claim is %s with locator %+v, want it still running the stalled process until the launch's turn", c.State, c.Locator)
	}
	parked := m.View().WakeWaiting
	if parked == nil || parked.Kind != supervise.WakeLaunch {
		t.Fatalf("the claim holds wake %+v, want the backstop's launch waiting its turn", parked)
	}
	for _, want := range []string{
		"the daemon took back the implementer's task without ending its turn and queued the replacement launch",
		"still owed",
		"the launch that replaces it is queued in the daemon's wake pacing, which estimated, when the daemon read it for this notice, that it lets the launch out at " + stallInstant(parked.At),
		"a change to the pacing's queues or to its pace can move that moment earlier or later",
		"for example a wake ahead of it in its own queue that leaves moves it earlier, and a wake that joins and is let out ahead of it moves it later",
		"What the park settled is that launch queued and the claim waiting on it until the pacing lets it out",
		"What the pacing lets out then may be nothing at all, or not the launch the park queued",
		"a suspension waiting for this claim",
		"the lifecycle recheck every launch makes refusing this one",
		"the tree's close dropping the queued launch",
		"a take-back the store refuses when that launch comes due",
		"a launch whose own write or start the daemon cannot make",
		"an operator's task that runs this launch before it is due are among the things that can change it",
		"nothing was charged to the claim",
		stallProcessNotStopped,
	} {
		if !strings.Contains(notices[0].Reason, want) {
			t.Errorf("the notice says %q, which does not carry %q", notices[0].Reason, want)
		}
	}
	for _, never := range []string{
		"the daemon ended the implementer's turn",
		"starts nothing at all if",
		"is stopped and replaced there",
		"tens of minutes",
		"brought back",
	} {
		if strings.Contains(notices[0].Reason, never) {
			t.Errorf("the notice says %q, which claims %q: the turn runs on, nothing is promised of the launch's turn, and the things that can change it are named as some of them rather than all", notices[0].Reason, never)
		}
	}
}

func TestTheStallBackstopTellsAReplacementWaitingForItsIssuePod(t *testing.T) {
	t.Parallel()
	rig := newBackstopRig(t)
	podGated(rig.sup)
	const issue = "LEGION-227"
	stalled := rig.claim(claim.RoleImplementer, issue, backstopBound+time.Hour, true)
	claims := rig.supervising(stalled)
	ctx := context.Background()
	tester := mustClaimToken(t, issue, claim.RoleTester)
	loading, _, err := createPinnedForTest(t, rig.sup, ctx, supervise.Claim{Token: tester, Project: "legion", Tree: issue, Issue: issue,
		Role: claim.RoleTester, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatalf("create the tester: %v", err)
	}
	if err := loading.Handle(ctx, supervise.RequestSpawn{Claim: tester}); err != nil {
		t.Fatalf("start the tester: %v", err)
	}

	rig.sweep(claims)

	notices := rig.awaitNotices(issue, 1)
	if told := rig.reported(); told != 1 {
		t.Fatalf("the machines' reports = %d, want the one end the backstop made", told)
	}
	if resumes := rig.resumes(stalled.Token); len(resumes) != 0 {
		t.Fatalf("resumes = %d, want none: the replacement waits for the tester's load", len(resumes))
	}
	m, ok := rig.sup.Machine(stalled.Token)
	if !ok {
		t.Fatal("the stalled claim is not supervised")
	}
	if c := m.Claim(); c.State != supervise.StateLaunching || c.Locator != nil {
		t.Fatalf("the claim is %s with locator %+v, want it launching with no process while its replacement waits at the gate", c.State, c.Locator)
	}
	var stopped bool
	for _, call := range rig.rt.CallsOf("Suspend") {
		stopped = stopped || call.Locator == *stalled.Locator
	}
	if !stopped {
		t.Fatalf("the runtime's stops = %+v, want the stalled process stopped where its replacement parked", rig.rt.CallsOf("Suspend"))
	}
	for _, want := range []string{
		"the daemon ended the implementer's turn and queued the replacement launch at its issue's start gate",
		"still owed",
		"the launch that replaces it waits at its issue's start gate behind the roles of the issue that start or load their sessions before it, one load at a time",
		"the replacement starts when the gate grants it its start",
		"nothing was charged to the claim",
		stallProcessStopped,
	} {
		if !strings.Contains(notices[0].Reason, want) {
			t.Errorf("the notice says %q, which does not carry %q", notices[0].Reason, want)
		}
	}
	for _, never := range []string{
		"did not get a replacement started",
		"has not started",
		"brought back",
		stallProcessNotStopped,
	} {
		if strings.Contains(notices[0].Reason, never) {
			t.Errorf("the notice says %q, which claims %q: the replacement is queued at the gate and the stalled process was stopped", notices[0].Reason, never)
		}
	}
}

func TestTheNoticeHasWordsForEveryEndThatTellsItsOwner(t *testing.T) {
	t.Parallel()
	const relaunched = "its session was brought back on the replacement the daemon started"
	worded := map[supervise.ProcessEnd]bool{}
	for end := range stallBackstopEnds {
		worded[end] = true
	}
	for _, end := range supervise.ProcessEnds() {
		words, has := stallBackstopEnds[end]
		delete(worded, end)
		if !end.TellsOwner() {
			if has {
				t.Errorf("the notice has a sentence for %q, an end told to nobody: drop the row, or make the end tell its owner", end)
			}
			continue
		}
		if !has {
			t.Errorf("the notice has no sentence for the end %q: add a row to stallBackstopEnds saying what is running for the claim now and what its owner is waiting on", end)
			continue
		}
		if words.did == "" {
			t.Errorf("the notice's row for %q is %+v, want the end's own half of the opening: add a did to stallBackstopEnds saying what the daemon did to this claim beside what it did to the turn, which the notice derives (stallTurnClause)", end, words)
		}
		if words.end == "" {
			t.Errorf("the notice's row for %q is %+v, want the clause that says what became of the worker", end, words)
		}
		if claimed := strings.Contains(words.end, relaunched); claimed != (end == supervise.EndRelaunched) {
			t.Errorf("the sentence for %q is %q, which says %q: only %q brought a session back, and a notice that claims a relaunch nobody made sends an architect looking for a process that is not there",
				end, words.end, relaunched, supervise.EndRelaunched)
		}
		if words.process == stallFateUnsaid {
			t.Errorf("the notice's row for %q is %+v, want it to say what the end did with the claim's process: set process to stallProcessLetGo or stallProcessKept, since the sentence about that process is written from it and an end that lets one go must not reach its owner with nothing said about it", end, words)
		}
		stop := supervise.StallBackstopStop{Bound: backstopBound, End: end, WakeDue: time.Now()}
		refusedStop := supervise.StallBackstopStop{Bound: backstopBound, End: end, WakeDue: time.Now(), StopUnconfirmed: true}
		fill := stallFill(rigClaim(), stop)
		told := stallBackstopRecord(rigClaim(), stop, time.Hour)
		refused := stallBackstopRecord(rigClaim(), refusedStop, time.Hour)
		for clause, text := range map[string]string{"opening": words.opening(stop), "sentence": words.end} {
			if !strings.Contains(told, fill.Replace(text)) {
				t.Errorf("the notice of %q reads %q, which does not carry its own %s", end, told, clause)
			}
		}
		if !strings.Contains(refused, fill.Replace(words.opening(refusedStop))) {
			t.Errorf("the notice of %q over a stop the runtime refused reads %q, which does not open with %q", end, refused, fill.Replace(words.opening(refusedStop)))
		}
		if strings.Contains(told, stallRoleWord) || strings.Contains(told, stallDueWord) {
			t.Errorf("the notice of %q reads %q, which still holds %s or %s: every value a clause names is filled in by stallFill", end, told, stallRoleWord, stallDueWord)
		}
		turnEnded := fill.Replace(stallTurnEnded)
		switch words.process {
		case stallProcessLetGo:
			if !strings.Contains(told, stallProcessStopped) {
				t.Errorf("the notice of %q reads %q, which does not say %q: this end let the claim's process go and the runtime confirmed the stop of it", end, told, stallProcessStopped)
			}
			if !strings.Contains(told, turnEnded) {
				t.Errorf("the notice of %q over a stop the runtime made reads %q, which says nowhere that the turn was ended (%q): this end let the claim's process go and the runtime confirmed the stop of it, so the turn is over", end, told, turnEnded)
			}
			if !strings.Contains(refused, stallStopRefused) {
				t.Errorf("the notice of %q over a stop the runtime refused reads %q, which does not say %q: an owner told the process was stopped would leave a pod running", end, refused, stallStopRefused)
			}
			if strings.Contains(refused, stallProcessStopped) {
				t.Errorf("the notice of %q over a stop the runtime refused reads %q, which says %q all the same: nobody saw that process stop, and an owner who reads that leaves a pod running (stallStopClause)", end, refused, stallProcessStopped)
			}
			if strings.Contains(refused, turnEnded) {
				t.Errorf("the notice of %q over a stop the runtime refused reads %q, which says %q: nobody saw that process stop, so it may be running that turn still (stallTurnClause)", end, refused, turnEnded)
			}
		case stallProcessKept:
			for reading, text := range map[string]string{"a stop the runtime made": told, "a stop the runtime refused": refused} {
				if !strings.Contains(text, stallProcessNotStopped) {
					t.Errorf("the notice of %q over %s reads %q, which does not say %q: this end let no process go, and what nothing of the daemon's has given back is what that owner acts on (stallStopClause)", end, reading, text, stallProcessNotStopped)
				}
				if strings.Contains(text, stallProcessStopped) || strings.Contains(text, stallStopRefused) {
					t.Errorf("the notice of %q over %s reads %q, which carries a sentence about a process that was let go: this end asked for no stop of the process its claim goes on recording", end, reading, text)
				}
				if strings.Contains(text, turnEnded) {
					t.Errorf("the notice of %q over %s reads %q, which says %q: this end kept the claim's process and the turn that process was running", end, reading, text, turnEnded)
				}
			}
		}
		for charged, reading := range map[int]string{1: "the one launch failure the replacement charged", 3: "the 3 launch failures the replacement charged"} {
			chargedStop := supervise.StallBackstopStop{Bound: backstopBound, End: end, WakeDue: time.Now(), LaunchFailures: charged}
			withCharge := stallBackstopRecord(rigClaim(), chargedStop, time.Hour)
			if !strings.Contains(withCharge, reading) {
				t.Errorf("the notice of %q over a replacement that charged %d reads %q, which does not say %q: a launch failure charged on the way to this end is charged to the claim like any other (supervise's launchTries)", end, charged, withCharge, reading)
			}
			if strings.Contains(withCharge, stallNothingCharged) {
				t.Errorf("the notice of %q over a replacement that charged %d reads %q, which says %q all the same: the claim's own budgets say otherwise, and this is the notice its owner acts on", end, charged, withCharge, stallNothingCharged)
			}
		}
		if !strings.Contains(told, stallNothingCharged) {
			t.Errorf("the notice of %q over a replacement that charged nothing reads %q, which does not say %q", end, told, stallNothingCharged)
		}
		if strings.Contains(told, "launch failure") {
			t.Errorf("the notice of %q over a replacement that charged nothing reads %q, which speaks of a launch failure: nothing of this replacement was charged (stallChargeClause)", end, told)
		}
	}
	for end := range worded {
		t.Errorf("the notice has a sentence for %q, which is no end the machine can reach: drop the row, or add the end to supervise.ProcessEnds", end)
	}
}

func rigClaim() supervise.Claim {
	return supervise.Claim{Token: "legion-legion-legion-225-implementer", Project: "legion", Tree: "LEGION-225",
		Issue: "LEGION-225", Role: claim.RoleImplementer, State: supervise.StateWorking}
}

func TestATaskThatKeepsFailingWithAnAnswerIsToldAsAWorkerStalledNotice(t *testing.T) {
	t.Parallel()
	rig := newBackstopRig(t)
	c := rig.claim(claim.RoleImplementer, "LEGION-219", time.Minute, false)
	const reason = "The implementer claim did not get its task: 3 sends of this task have failed with an answer since it was queued."

	told, err := rig.s.promptAnswersReached(context.Background(), c, reason)
	if err != nil || !told {
		t.Fatalf("promptAnswersReached = %t, %v; want the notice told", told, err)
	}

	notices := rig.awaitNotices("LEGION-219", 1)
	if n := notices[0]; n.Kind != stallBackstopNotice || n.Role != claim.RoleImplementer || n.Reason != reason {
		t.Fatalf("notice = %+v, want one %s notice of the implementer carrying the machine's reason", n, stallBackstopNotice)
	}
	if rows := rig.written("LEGION-219"); len(rows) != 1 {
		t.Fatalf("rows = %+v, want the one notice for the issue's architect", rows)
	}
}

func TestTheDaemonsSupervisionTellsTheArchitectOfAnsweredSends(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, isolatedOutboxPool(t).Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	cfg := config.Config{Project: "T" + randomSuffix(t)[:9], StateDir: shortTempDir(t), Runtime: config.Runtime{Name: "tmux"},
		WorkerRPCTimeout: 5 * time.Second}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	issue := strings.ToUpper(cfg.Project) + "-219"
	token, err := claim.NewToken(project, issue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	rows := map[string][]record.OutboxPayload{}
	var refuse error
	s, err := openSupervision(ctx, cfg, quietLogger(), plan{
		project: project, stream: "unix://" + filepath.Join(cfg.StateDir, streamSocket),
		newRuntime: fakeRuntime(fake.NewRuntime(), &built{}).runtime, clock: stillClock{}, release: &projectRelease{},
		enqueue: func(_ context.Context, key string, payloads ...record.OutboxPayload) (bool, error) {
			mu.Lock()
			defer mu.Unlock()
			if refuse != nil {
				return false, refuse
			}
			rows[key] = append(rows[key], payloads...)
			return true, nil
		},
	}, st, nil, appauth.RoleApps{}, nil, nil, 0, supervise.NewRefreshGate(0), nil)
	if err != nil {
		t.Fatalf("openSupervision: %v", err)
	}
	t.Cleanup(s.stop)

	answered := s.supervisor.deps.PromptAnswersReached
	if answered == nil {
		t.Fatalf("openSupervision leaves the machines' Deps.PromptAnswersReached nil: a pending task whose sends keep failing with an answer is told to nobody")
	}
	implementer := supervise.Claim{Token: token, Project: project, Tree: issue, Issue: issue, Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateQueued}
	d := supervise.Delivery{ID: "outbox:7", Task: "Implement " + issue + ".", Generation: 1, QueuedAt: time.Now().UTC(), AnsweredFailures: 3}
	if err := st.PutClaim(ctx, implementer); err != nil {
		t.Fatalf("put the claim: %v", err)
	}
	if err := st.PutDelivery(ctx, token, d); err != nil {
		t.Fatalf("put its pending task: %v", err)
	}
	storedTold := func() bool {
		t.Helper()
		c, found, err := st.ReadClaim(ctx, token)
		if err != nil || !found || c.Pending == nil || c.Pending.ID != d.ID {
			t.Fatalf("read the claim = %+v, %t, %v; want it holding %s", c, found, err, d.ID)
		}
		return c.Pending.AnsweredTold
	}
	written := func() []record.OutboxPayload {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(rows[issue])
	}
	const reason = "The implementer claim did not get its task: 3 sends of this task have failed with an answer since it was queued."
	told := false
	tell := func() (bool, error) {
		return s.supervisor.deps.Store.TellAnsweredFailures(ctx, token, d, func(ctx context.Context) error {
			var err error
			told, err = answered(ctx, implementer, reason)
			return err
		})
	}

	refused := errors.New("the notice row was refused")
	mu.Lock()
	refuse = refused
	mu.Unlock()
	if marked, err := tell(); !errors.Is(err, refused) || marked {
		t.Fatalf("the tell over a refused notice row = %t, %v; want the refusal", marked, err)
	}
	if storedTold() {
		t.Fatal("the delivery is marked told though its notice row was refused: the notice would never be told again")
	}
	mu.Lock()
	refuse = nil
	mu.Unlock()

	for i := range 3 {
		told = false
		if marked, err := tell(); err != nil || marked != (i == 0) || told != (i == 0) {
			t.Fatalf("tell %d = marked %t, told %t, %v; want the first marked and told and none after it", i+1, marked, told, err)
		}
	}
	got := written()
	if len(got) != 1 {
		t.Fatalf("rows on %s = %+v, want exactly one notice for the life of the task", issue, got)
	}
	if n, ok := got[0].(record.Notice); !ok || n.Kind != stallBackstopNotice || n.Role != claim.RoleImplementer || n.Reason != reason {
		t.Fatalf("row = %+v, want a %s notice of the implementer carrying the machine's reason", got[0], stallBackstopNotice)
	}
	if !storedTold() {
		t.Fatal("the delivery is not marked told after its notice row was written")
	}
}
