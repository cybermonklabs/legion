package daemon

// The daemon's half of the stall backstop: the pass over the claims the orphan sweep already
// read, which ends the turn of every claim whose recorded last step is older than its role's
// bound and tells the owner once per stall. It is driven directly over a bare supervisor (no
// store, no HTTP), the construction plugin_test.go's boot cases use, because what it decides is
// decided from the claims it is handed and the configuration it holds. One case alone builds the
// supervision as the boot does, over a store and the worker stream (openSupervision), because
// what it holds is that build's own wiring of the machines' hooks.

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// backstopBound is the bound the rig gives every role it tests, short enough to write out and
// long enough that no claim of the rig is stalled by accident.
const backstopBound = 4 * time.Hour

// backstopRig is a bare supervisor over the fake runtime, the supervision that sweeps it, and
// the outbox rows that supervision wrote. The rows are written from the machine's own report of
// the turn it ended, on a goroutine of its own (supervision.stallBackstopped), so everything a
// case reads of them is read under mu and waited for rather than assumed.
type backstopRig struct {
	t   *testing.T
	s   *supervision
	sup *supervisor
	rt  *fake.Runtime
	mu  sync.Mutex
	// rows are the outbox payloads supervision wrote, by issue; attempts how many writes it
	// tried, refused ones included, which a case reads to see that none was tried; refuse the
	// error the store answers while it is set. reports is how many ends the machines told
	// supervision of, counted inside the decision that made each: the row is written on a
	// goroutine of supervision's own (stallBackstopped), so a case that read rows alone would
	// read "nobody was told" of a machine that told and whose goroutine has not run yet, and
	// that assertion could never fail.
	rows     map[string][]record.OutboxPayload
	attempts int
	reports  int
	refuse   error
}

// newBackstopRig builds the rig with a bound for every role it drives but the merger, whose 0 is
// the deployment switching the backstop off for that role.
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
	// The machines tell supervision what each stall backstop ended, as the daemon's own boot
	// wires them (openSupervision): nothing else writes the owner's notice. The rig counts each
	// report where the machine makes it, before passing it on, so a case that has waited for the
	// events it posted to be decided (settled, awaitResumed) has every report those events will
	// ever make.
	sup.deps.StallBackstopped = func(c supervise.Claim, stop supervise.StallBackstopStop) {
		rig.mu.Lock()
		rig.reports++
		rig.mu.Unlock()
		rig.s.stallBackstopped(c, stop)
	}
	return rig
}

// reported is how many ends the rig's machines have told supervision of, counted inside each
// machine's own decision rather than through the row it leads to.
func (r *backstopRig) reported() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reports
}

// claimStore is the claims store the rig's machines write through, for a case that drives a
// decision the store would not take. It is the rig's own fake, built with the supervisor
// (newPluginSupervisor).
func (r *backstopRig) claimStore() *outboxClaimStore {
	r.t.Helper()
	store, ok := r.sup.deps.Store.(*outboxClaimStore)
	if !ok {
		r.t.Fatalf("the rig's store is %T, want the claims fake the supervisor is built with", r.sup.deps.Store)
	}
	return store
}

// refusing sets, or clears, the error the rig's store answers every write with.
func (r *backstopRig) refusing(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refuse = err
}

// awaitOwed waits for supervision to keep token's refused notice for the next sweep
// (oweStallNotice). That is what a case that sweeps again to see the notice told waits on, and
// not the refused write itself: the write is counted inside the store's call, and the notice is
// kept only after that call has returned, on the machine's goroutine (stallBackstopped), so a
// sweep made between the two finds nothing owed and the owner is told at the sweep after it.
func (r *backstopRig) awaitOwed(token claim.Token) {
	r.t.Helper()
	testwait.Eventually(r.t, "supervision to keep the refused notice for the next sweep", func() bool {
		r.s.backstopMu.Lock()
		defer r.s.backstopMu.Unlock()
		_, owed := r.s.backstopOwed[token]
		return owed
	})
}

// attemptsMade is how many notice writes supervision has tried, taken or refused.
func (r *backstopRig) attemptsMade() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.attempts
}

// claim builds a claim of role, working a task, whose record says its agent last stepped silent
// ago; call says whether that record names a call the agent is in, a claim with none carrying
// its turn's start alone. It is handed to the supervisor as the boot's restore hands it.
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

// supervising hands the claims to the supervisor, as the boot's restore does, and returns them
// for the sweep to read.
func (r *backstopRig) supervising(claims ...supervise.Claim) []supervise.Claim {
	r.t.Helper()
	if _, err := r.sup.restore(context.Background(), claims); err != nil {
		r.t.Fatalf("restore: %v", err)
	}
	return claims
}

// sweep runs one orphan-sweep pass of the backstop. What it posts is decided by each claim's own
// machine, on its own goroutine, so a case reads the outcome through awaitResumed or settled.
func (r *backstopRig) sweep(claims []supervise.Claim) {
	r.t.Helper()
	r.s.backstopStalledTurns(context.Background(), claims)
}

// settled waits for every event the sweep posted for c to have been decided: a tree close of its
// own, posted through the same inbox and so behind whatever the sweep put there, which the
// machine answers by retiring the claim. A case that must see nothing happen reads its
// assertions after this.
func (r *backstopRig) settled(c supervise.Claim) {
	r.t.Helper()
	r.sup.post(c.Token, supervise.RequestTreeClose{Claim: c.Token})
	testwait.Eventually(r.t, "the claim to answer a close posted behind the sweep's own events", func() bool {
		m, ok := r.sup.Machine(c.Token)
		return ok && m.Claim().State == supervise.StateRetired
	})
}

// awaitResumed waits for the backstop's relaunch of token's session.
func (r *backstopRig) awaitResumed(token claim.Token, want int) {
	r.t.Helper()
	testwait.Eventually(r.t, "the stalled claim's session to be brought back", func() bool {
		return len(r.resumes(token)) == want
	})
}

// notices are the notice rows supervision wrote on issue.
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

// written are the rows of every kind supervision wrote on issue.
func (r *backstopRig) written(issue string) []record.OutboxPayload {
	r.t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.rows[issue])
}

// awaitNotices waits for want notice rows on issue, which the machine's report writes off the
// sweep (supervision.stallBackstopped).
func (r *backstopRig) awaitNotices(issue string, want int) []record.Notice {
	r.t.Helper()
	testwait.Eventually(r.t, fmt.Sprintf("%d notice rows on %s", want, issue), func() bool {
		return len(r.notices(issue)) == want
	})
	return r.notices(issue)
}

// resumes are the relaunches the runtime was asked to make for token.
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

// A claim whose recorded last step is older than its role's bound has its turn ended by the
// daemon — its session resumed on a new process, with the task it was serving still owed — and
// its owner is told once, with the record in the notice: how long the agent was silent, the
// bound it passed, when the turn began and the call the record names. The arguments of that call
// are in no part of the notice, as they are in no column.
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

	// The next sweep reads the same stall — this snapshot is what a stop that changed nothing
	// would leave — and posts the backstop again. The claim is no longer in that turn, so
	// nothing ends and nobody is told again: the owner hears of a stall once, because only the
	// end a machine made is told at all.
	rig.sweep(claims)
	rig.settled(stalled)
	if told := rig.reported(); told != 1 {
		t.Fatalf("the machines' reports = %d, want the owner told once per stall: the second sweep ended nothing", told)
	}
	if notices := rig.notices("LEGION-209"); len(notices) != 1 {
		t.Fatalf("notices after the second sweep = %+v, want the owner told once per stall", notices)
	}
}

// A role the plan in force of its issue defines is the plan's role, even where the deployment
// defines a role of that name, and it takes none of that role's own settings: the deployment
// switches the backstop of its prober off (`worker_stall_backstop_hours` names 0 for it), and
// LEGION-43's plan defines prober. LEGION-43's prober runs under the bound of a role the file
// names no bound for, so its turn, silent past that bound, is ended and its session brought back.
// LEGION-44's prober is the deployment's, whose backstop is off, and is left alone. The plan is
// read for the name the file gives a bound of its own and for no role of Legion's.
func TestARoleOfAPlanRunsUnderTheBackstopOfARoleTheFileNamesNoBoundFor(t *testing.T) {
	t.Parallel()
	rig := newBackstopRig(t)
	rig.s.cfg.WorkerStallBackstops["prober"] = 0
	silent := 3 * time.Hour
	if bound := rig.s.cfg.StallBackstopFor("ghost"); bound <= 0 || bound >= silent {
		t.Fatalf("the bound of a role the file names none for = %s, want one above 0 and below the %s the claims are silent", bound, silent)
	}
	var asked []string
	rig.s.planRole = func(_ context.Context, issue string, role claim.Role) (record.PlanRole, bool, error) {
		asked = append(asked, issue+"/"+string(role))
		return record.PlanRole{}, issue == "LEGION-43" && role == "prober", nil
	}
	planned := rig.claim("prober", "LEGION-43", silent, true)
	deployed := rig.claim("prober", "LEGION-44", silent, true)
	working := rig.claim(claim.RoleTester, "LEGION-45", time.Minute, true)
	claims := rig.supervising(planned, deployed, working)

	rig.sweep(claims)

	rig.awaitResumed(planned.Token, 1)
	rig.settled(deployed)
	if resumed := rig.resumes(deployed.Token); len(resumed) != 0 {
		t.Errorf("the deployment's prober, whose backstop is off, was brought back %d times, want none", len(resumed))
	}
	if want := []string{"LEGION-43/prober", "LEGION-44/prober"}; !slices.Equal(asked, want) {
		t.Errorf("the sweep read the plans of %v, want %v", asked, want)
	}
}

// A fresh step and a missing step cannot be stalled under either possible role definition.
// Such claims must not pay for a plan transaction, including when the deployment bound is off.
func TestTheStallBackstopReadsNoPlanBeforeEitherBoundCanApply(t *testing.T) {
	t.Parallel()
	for _, off := range []bool{false, true} {
		t.Run(fmt.Sprintf("named bound disabled=%t", off), func(t *testing.T) {
			t.Parallel()
			rig := newBackstopRig(t)
			unnamed := rig.s.cfg.UnnamedStallBackstopFor("prober")
			if unnamed <= 0 {
				t.Fatal("the rig has no positive unnamed backstop")
			}
			rig.s.cfg.WorkerStallBackstops["prober"] = 2 * unnamed
			if off {
				rig.s.cfg.WorkerStallBackstops["prober"] = 0
			}
			reads := 0
			rig.s.planRole = func(context.Context, string, claim.Role) (record.PlanRole, bool, error) {
				reads++
				return record.PlanRole{}, false, errors.New("this read is unnecessary")
			}
			fresh := rig.claim("prober", "LEGION-43", unnamed/2, true)
			missing := rig.claim("prober", "LEGION-44", 3*unnamed, true)
			missing.Step = supervise.StepRecord{}
			rig.sweep(rig.supervising(fresh, missing))
			if reads != 0 {
				t.Fatalf("the backstop read a plan %d times for claims no bound can judge", reads)
			}
		})
	}
}

// A read of the plan the stall backstop makes that fails while the daemon runs is the store's
// fault, and one line names it. A read that fails because the sweep's context ended, the daemon
// stopping, says nothing of the store, and the backstop writes no line for it, as no other reader
// of that read does (refreshStalePlugins, supervise's staleRegistration, internal/api's
// staleClaim). The stop comes during the read, so the backstop reads the plan and the read fails
// for the stop.
func TestTheStallBackstopLogsAFailedPlanReadOnlyWhileTheDaemonRuns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		stopping bool
		lines    int
	}{
		{"while the daemon runs", false, 1},
		{"once the daemon is stopping", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newBackstopRig(t)
			rig.s.cfg.WorkerStallBackstops["prober"] = 0
			logs := &syncBuffer{}
			rig.s.log = jsonLogger(logs)
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			reads := 0
			rig.s.planRole = func(ctx context.Context, issue string, role claim.Role) (record.PlanRole, bool, error) {
				reads++
				if tc.stopping {
					stop()
				}
				if err := ctx.Err(); err != nil {
					return record.PlanRole{}, false, fmt.Errorf("the role %s of the plan of %s: %w", role, issue, err)
				}
				return record.PlanRole{}, false, errors.New("the role " + string(role) + " of the plan of " + issue + ": connection refused")
			}
			prober := rig.claim("prober", "LEGION-43", 3*time.Hour, true)

			rig.s.backstopStalledTurns(ctx, rig.supervising(prober))

			if reads != 1 {
				t.Fatalf("the backstop read the plan %d times, want once", reads)
			}
			if lines := loggedLines(t, logs.String(), "supervision: the stall backstop could not read the plan of the claim's issue"); len(lines) != tc.lines {
				t.Fatalf("the backstop wrote %d lines of a failed read, want %d; it logged:\n%s", len(lines), tc.lines, logs.String())
			}
		})
	}
}

// A claim whose agent has sent nothing since its turn began is judged from that turn's start,
// which is the only moment its record holds.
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

// What the pass never touches, each for its own reason. The negative control of the whole rule
// is the first two: an agent that is sending frames is never touched however long its turn runs,
// and a role whose bound is 0 is never touched by this rule at all.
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

// The project controller's claim is on no issue, so there is no owner to tell: its turn is ended
// like any other, and the record is in the line the daemon logs.
//
// What this case reads of the telling is the machine's own report, counted inside the decision
// that made it (reported): the write runs on a goroutine of supervision's own, so a check that
// no write was tried, read straight after the claim settled, would pass over a supervision that
// writes one a moment later. The rule that no write is tried at all is read where it is
// decided, in the call itself (TestTheStallBackstopWritesNothingForAClaimOnNoIssue).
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

// The no-issue rule itself, read where it is decided rather than through a goroutine: a claim
// with no issue has no owner to tell, so the call writes nothing and reports the owner told —
// a notice nobody is owed is not one to keep and try again at the next sweep (oweStallNotice).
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

// A notice the store refuses is told again at the next sweep, as a stalled update round's is:
// the row is kept until one is taken, and the machine's end is reported once however often it
// is written. The case sweeps again only once the refused notice is kept (awaitOwed): a sweep
// made before then finds nothing owed to tell.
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

// A notice the sweep tells again and the store refuses once more is kept for the next sweep,
// unless a newer stall of the same claim was owed while the sweep had the older one in its hand:
// one claim owes one notice, and the newer record is the one its owner wants (oweStallNotice,
// oweStallNoticeAgain). The newer notice here is owed from inside the refused write, which is
// the moment the machine's own report can owe it (stallBackstopped). The other two cases are the
// controls: a newer notice owed after the sweep's write replaces the older one in every order,
// and a refused retry with nothing newer owed is still kept and told at the next sweep.
//
// It drives a bare supervision, with no machine, because what it reads is the owed set's own
// rule: the two notices are told apart by the call each record names.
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

// A tree architect's own stall is told to the controller as well, in a row of its own, only when
// the stall's replacement failed the architect's claim over a stop the runtime did not confirm:
// every notice of the tree that no child's own architect takes reaches that architect, whose claim
// has failed, so nobody else would open the finding for a process that may still be running. Every
// other end leaves the task owed to the architect and fails nothing, and the architect's own skill
// opens the finding for a stop the runtime did not confirm and for a stall that repeats, so that
// stall is the architect's alone (#4065). A worker's stall is its architect's alone whatever its
// end.
func TestTheStallBackstopTellsTheControllerOfATreeArchitectsStallOnlyWhenItFailedTheClaimOverAnUnconfirmedStop(t *testing.T) {
	t.Parallel()
	rig := newBackstopRig(t)
	root := rig.claim(claim.RolePlanner, "LEGION-220", backstopBound+time.Hour, true)
	root.Role = claim.RoleArchitect
	rig.s.cfg.WorkerStallBackstops[claim.RoleArchitect] = backstopBound
	claims := rig.supervising(root)

	// The backstop relaunches the stalled architect: the task is still owed to it, and the
	// controller gets no copy.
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

	// The end that failed the claim, over a stop the runtime did not confirm, is told to the
	// controller as well, as the same notice.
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

	// A worker of the same tree tells the architect alone.
	worker := rig.claim(claim.RoleTester, "LEGION-220", backstopBound+time.Hour, true)
	rig.sweep(rig.supervising(worker))
	rig.settled(worker)
	rig.awaitNotices("LEGION-220", 3)
	if rows := rig.written("LEGION-220"); len(rows) != 4 {
		t.Fatalf("rows after the worker's stall = %+v, want one more, the architect's alone", rows)
	}
}

// failedArchitectStall tells the owner of a tree architect's own stall whose replacement failed
// its claim, over a stop the runtime did or did not confirm (unconfirmed), and answers the
// architect's notice and every row written on the architect's issue, that notice first.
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

// A tree architect's own stall whose replacement failed its claim over a stop the runtime did not
// confirm is copied to the controller, as the same notice: the architect's claim has failed, so
// its own row cannot open the finding for a process that may still be running, and nobody else
// inside the tree would (enqueueStallNotice).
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

// A tree architect's own stall whose replacement failed its claim over a stop the runtime
// confirmed is the architect's alone: the controller answers the `worker-died` the failure sends
// it (workflow's claimFailed) and does
// nothing on the stall's copy, so the copy would wake it for nothing (enqueueStallNotice).
func TestATreeArchitectsFailedStallOverAConfirmedStopIsNotCopiedToTheController(t *testing.T) {
	t.Parallel()
	if _, rows := failedArchitectStall(t, false); len(rows) != 1 {
		t.Fatalf("rows = %+v, want the architect's notice alone: the controller answers the worker-died of a claim that failed over a stop the runtime confirmed", rows)
	}
}

// A worker's stall is its issue's architect's alone, whatever its end and whatever the runtime
// said of the stop: the controller is copied on a tree architect's own stall that failed its claim
// over a stop the runtime did not confirm, since nobody inside the tree is left to act on that one
// (enqueueStallNotice), and a worker's architect is there to act on the worker's. So every end that
// tells an owner writes the architect's notice and nothing for the controller, the ends that left
// the claim working and the one that failed it alike, the stop confirmed or not, for a worker on
// the tree's root issue and for one on a child.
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

// The same rule holds on the retried path: a tree architect's stall notice whose first write the
// store refuses is kept and written by the next sweep (oweStallNotice, tellStallsOwed), and that
// write is the one enqueueStallNotice makes, so the controller is copied when the end failed the
// claim over a stop the runtime did not confirm and for no other end. The copy is written once:
// the sweep after the one that wrote it finds nothing owed and tries no write.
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

// The owner is told what happened, never what the sweep asked for. The sweep reads the claims
// before any machine decides, so a claim whose agent moved in between is one whose turn the
// machine's own fence leaves alone (supervise's backstopStalledTurn): nothing was ended, and a
// notice saying the turn was ended and the session brought back would send its architect
// looking for a recovery that never happened.
func TestTheStallBackstopTellsNobodyOfATurnItDidNotEnd(t *testing.T) {
	t.Parallel()
	rig := newBackstopRig(t)
	moving := rig.claim(claim.RoleImplementer, "LEGION-221", time.Minute, true)
	rig.supervising(moving)

	// What the sweep read, one tick out of date: the record as it stood before the agent's
	// steps of the last few hours reached the daemon.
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

// A turn a held suspension ended is told as that. The machine ends such a turn in a suspension
// rather than a relaunch (replaceProcess, endHeld), so the notice names the suspension, says
// the claim is suspended with nothing queued for it, and names what it waits on — a resume, or
// a close that retires it — rather than promising a resume nobody has asked for.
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

// A turn the daemon ended whose replacement the store would not write reaches its owner all the
// same, and the notice says what is true of it: the worker's process was stopped, the launch
// that replaces it was not written, and the daemon tries that launch again at its probe
// interval (supervise's launchTries, relaunchLater) — with the ends that can come instead named,
// since a retry can be refused for a reserved cleanup, meet a suspension that arrived
// meanwhile, or run the claim's launch budget out (relaunchRefused, relaunchAgain, fail). It is
// the store's transient refusal that this exists for — the one a sweep sees often enough to
// have been measured — so a stall that falls in it is a worker stopped and an owner who would
// otherwise hear nothing at all.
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

// And the same end over a runtime that would not stop the process. The claim is suspended all
// the same (supervise's endHeld), so the machine goes on with a process nobody has seen end,
// and the owner is told that rather than that it was stopped: a pod the runtime still runs goes
// on holding its node's room and its disk, which is the half of this the owner acts on.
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

// And a turn whose replacement the runtime refused until the claim's launch budget was gone:
// the claim has failed, nothing is queued to relaunch it, and the notice says so and names what
// can, rather than leaving its owner waiting for a relaunch that nothing has queued. The launch
// failures that end is made of are the one thing a stall does charge, and the notice counts them:
// the clause is the same derived one every end carries, read from what the machine says this
// replacement charged (stallChargeClause), so the end that failed the claim says how many rather
// than keeping a sentence of its own.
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

// The charge clause over the common shape of all: one start the runtime refused inside the
// replacement, and the next one taken. The end is the relaunch that worked — the session is
// back, the task is owed to it, and nothing about that end says a budget was spent — and the
// claim was charged the launch failure all the same (supervise's launchTries). An owner reading
// that nothing was charged has a sentence the claim's own budgets contradict, which is why
// the clause is read from what the machine says this replacement charged and not from the row
// (stallChargeClause).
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

// The same charge where the replacement never started: one start the runtime refused, and then
// a write the store would not take, which leaves the launch still to make (supervise's
// launchTries, relaunchLater). The end is the relaunch pending, and the failure charged on the
// way to it is charged whatever the end was.
func TestTheStallBackstopCountsALaunchFailureChargedBeforeAPendingRelaunch(t *testing.T) {
	t.Parallel()
	rig := newBackstopRig(t)
	stalled := rig.claim(claim.RoleTester, "LEGION-229", backstopBound+time.Hour, true)
	claims := rig.supervising(stalled)
	rig.rt.ScriptResume(fake.SpawnResult{Err: errors.New("the pod did not start")})
	// The store takes the first try's write and refuses what follows it, which is the window
	// the second try's own write falls in: the refusal is set where the first start is made,
	// after that write landed and before the retry writes again.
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

// A replacement the wake pacing parked is the one end whose turn was not ended: the take-back
// has run, so the task is owed again, and the claim goes on recording the stalled process
// until the launch comes due (supervise's reserveWake, waitOnMachine). The notice says exactly that
// much and no more. Its opening never says the turn was ended, because it was not — the
// opening cannot say it, since the daemon derives that clause from the end's own record of the
// process (stallTurnClause), and the kept process is the daemon's own sentence too, which says
// that the daemon made no stop of it and says nothing of whether it is alive, which the daemon
// has not looked at (stallStopClause). The row's own clause says what the park settled and
// then names what can change it, as an open list rather than a closed one: a suspension that
// arrived while the launch waited ends the turn in a stop
// (supervise's wakeNow, endHeld), a lifecycle recheck refuses the launch when it comes due and
// keeps the process (runWake, relaunchRefused), a tree close drops the wake with the process
// (letGo), the take-back the launch itself makes can be refused by the store (runWake), the
// launch can fail its own write or its start (launchTries, relaunchLater, fail), and an
// operator's task can run the launch before it is due (runParkedLaunchNow). None of them
// writes this owner a second notice. And the moment it names is the pacer's estimate for the
// wake's place when the stop was built, which the machine carries on its report
// (supervise.StallBackstopStop.WakeDue), not a guess at how long a wave takes; the notice says
// it is an estimate, which a change to the pacing's queues or to its pace can move earlier or
// later, and so says the claim waits until the pacing lets the launch out rather than until that
// moment.
func TestTheStallBackstopTellsAParkedRelaunchAsWhatParkTimeSettles(t *testing.T) {
	t.Parallel()
	rig := newBackstopRig(t)
	limiter := pacedWakes()
	rig.sup.deps.WakePace = wakePaceOf(limiter, rig.sup.deps.Clock)
	// The burst's one token is spent before the sweep, so the backstop's own relaunch waits in the
	// pacer's queue rather than run where it is raised (supervise's reserveWake).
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

// A replacement whose launch waits at its issue pod's gate, while another role of the issue's
// pod loads its session, is told as that (supervise.EndRelaunchWaitsForPod): the stalled turn
// ended and its process stopped where the launch parked (supervise's askPod), the task still
// owed, and the replacement starting when the gate grants it its start, behind whichever roles
// of the issue start or load before it, one load at a time. The claim alone —
// launching, with no process — reads as the relaunch still to make, and an owner told that no
// replacement was started would wait for a retry nobody makes.
func TestTheStallBackstopTellsAReplacementWaitingForItsIssuePod(t *testing.T) {
	t.Parallel()
	rig := newBackstopRig(t)
	podGated(rig.sup)
	const issue = "LEGION-227"
	stalled := rig.claim(claim.RoleImplementer, issue, backstopBound+time.Hour, true)
	claims := rig.supervising(stalled)
	// The issue's tester starts its process and loads its session, which holds the pod's start
	// for as long as the test runs: the rig's clock fires no timer, so that load ends neither at
	// its settle nor at its bound.
	ctx := context.Background()
	tester := mustClaimToken(t, issue, claim.RoleTester)
	loading, _, err := rig.sup.Create(ctx, supervise.Claim{Token: tester, Project: "legion", Tree: issue, Issue: issue,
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

// The notice's wording walked by the machine's own classification rather than by the ends
// anyone remembered (supervise.ProcessEnds): every end that tells its owner has an opening and
// a sentence of its own, no end that tells nobody has either, and the relaunch is claimed by
// the one end that made it. A notice claiming a relaunch that did not happen is the defect this
// table's default clause had, and an opening claiming a turn that was not ended is the defect
// one opening shared by every end had, so all three clauses are total over the type and the
// default is unreachable for every end this daemon declares (stallBackstopEnds,
// stallBackstopEnd).
//
// Every end is rendered under both values of the fact the machine records about the stop
// (supervise.StallBackstopStop.StopUnconfirmed) and under the relevant values of what it
// records about the charge (supervise.StallBackstopStop.LaunchFailures) — none charged, one
// charged, several — and both directions of three properties are held over those renderings,
// so none is satisfied by a row that says nothing:
//
//   - an end that let the claim's process go says that the process was stopped under a
//     confirmed stop, and under an unconfirmed one says instead that it may be running still
//     and nowhere that it was stopped; an end that kept the process says under either value
//     that the daemon made no stop of it, and neither of the sentences a let-go end carries;
//   - an end that let the process go says the turn was ended under a confirmed stop and says
//     so nowhere under an unconfirmed one; an end that kept the process never says it at all;
//   - every end says the claim was charged nothing where the replacement charged nothing and
//     speaks of no launch failure there, and names the failures where it charged some and
//     says nowhere that nothing was charged. Every end is read both ways because every end is
//     reachable both ways: a start the runtime refuses inside the replacement is charged and
//     the loop tries again, so the relaunch that worked and the relaunch still pending carry
//     charges as readily as the claim that failed (supervise's launchTries).
//
// Each is read against the clauses themselves rather than against phrasings of them. That is
// what it buys to have those clauses be every statement the notice makes about those subjects:
// the two lists of phrasings this walk carried, one for the turn and one for the stop, are
// gone, and what keeps a row from writing such a statement in its own words is the residue
// property, which reads the row's words out of the rendered notice by taking the daemon's away
// (stallTurnClause, stallStopClause, stallChargeClause,
// TestTheRowsOwnWordsSayNothingOfTheSubjectsTheDaemonDerives).
//
// It catches an end added with no opening or no sentence, an end whose sentence claims the
// wrong thing, a clause whose values nothing fills in (stallFill), and a row left behind for an
// end that no longer exists. It cannot catch a sentence that is merely wrong about what the
// machine did: the cases above read each end's own notice for that.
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
		// The sentence about the stalled process and the opening's claim about the turn are
		// both written from the machine's record of the stop, so every end is read both ways:
		// the stop the runtime made, and the stop it refused, which leaves a process that may
		// be running the turn still.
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
		// Every statement this notice makes about the turn and about the stalled process is one
		// of the clauses the daemon derives, so each rendering is read for the clause its facts
		// pick and against the ones they do not.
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
		// And the third derived clause: what the claim was charged, read from the launch
		// failures the replacement charged on its way to this end rather than from the row
		// (stallChargeClause). Every end is rendered with none charged and with some, because
		// every end a replacement reaches can be reached after a start the runtime refused:
		// one refused start and then a good one is the relaunch that worked, one refused start
		// and then a refused write is the relaunch still pending, and the claim's own budget
		// is what the owner would otherwise read the notice against.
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

// What the notice says about the claim's stalled process, about its stalled turn and about
// what that claim was charged is the daemon's own, derived from the machine's record of the
// stop at the moment of the stall (stallTurnClause, stallStopClause, stallChargeClause), and a
// row of the table says nothing of any of those subjects at all — however that row is worded
// and whoever adds it.
//
// The rounds before this one answered that with phrasings: a list of the ways a row could say
// the turn was ended, another of the ways it could say the process was stopped, both read over
// the rendered notice. A list of phrasings is indexed by predication — this subject, that verb
// — and that product is open, so each list let through the next verb nobody had thought of: a
// row that said it had shut the stalled process down walked through a list holding "stopped
// the stalled process". This is indexed by reference instead. To say anything whatever of one
// of those subjects a row must refer to it, and this notice's prose refers to each of them by
// name, so the row's own words are read out of the rendered notice and must name none of them
// — whatever they would have gone on to predicate of it.
//
// The row's words are read out by subtraction rather than taken from the table on trust: the
// notice is written twice, once from the end's row and once from no words at all
// (stallRecordInWords), and the row's two clauses are taken out of the first. What is left
// must be the second, exactly. That equality is what makes the residue total — a word of the
// row the subtraction could not find, or a word of the daemon's it took away, leaves the two
// unequal and fails here rather than going unread — and it is why a clause added to the notice
// later needs nothing added here: whatever the daemon writes is on one side of it and whatever
// a row writes is on the other. The charge clause is on the daemon's side of it now
// (stallChargeClause), which is why no row has one to subtract, and the renderings below run
// over a replacement that charged nothing and one that charged two launch failures so that
// side is read in both of its shapes. Being on the daemon's side is not enough on its own: a
// row that wrote a charge sentence of its own would leave that sentence in the residue beside
// the derived one, and the notice would carry both, so the charge is a subject of
// stallSubjectNames like the other two and a row that names it fails here.
//
// What this cannot catch is a row that refers to a subject without naming it: a pronoun bound
// to the derived clause its words are appended to ("and shut it down"), or some name for a
// running worker that stallSubjectNames does not hold. That hole is real, and it is a
// different shape from the lists' — it needs a row that talks about the stalled process while
// avoiding every word for the thing it is talking about, where a list needed only a verb
// nobody had listed.
func TestTheRowsOwnWordsSayNothingOfTheSubjectsTheDaemonDerives(t *testing.T) {
	t.Parallel()
	c := rigClaim()
	for _, end := range supervise.ProcessEnds() {
		for _, charged := range []int{0, 2} {
			for _, unconfirmed := range []bool{false, true} {
				renderTheRowsOwnWords(t, c, end, charged, unconfirmed)
			}
		}
	}
}

// renderTheRowsOwnWords is one rendering of that property: the notice of this end under this
// record of the stop and of the charge, taken apart into the row's own words and the daemon's.
func renderTheRowsOwnWords(t *testing.T, c supervise.Claim, end supervise.ProcessEnd, charged int, unconfirmed bool) {
	t.Helper()
	stop := supervise.StallBackstopStop{Bound: backstopBound, End: end, WakeDue: time.Now(),
		StopUnconfirmed: unconfirmed, LaunchFailures: charged}
	words := stallBackstopEnd(end)
	fill := stallFill(c, stop)
	told := stallBackstopRecord(c, stop, time.Hour)
	// The opening is the derived clause and the row's own half with a space between them
	// (stallEndWords.opening), so the row's half comes away with that space; the other clause
	// stands on its own.
	left, residue := told, []string{}
	for _, own := range []struct{ clause, words, span string }{
		{"did", fill.Replace(words.did), " " + fill.Replace(words.did)},
		{"end", fill.Replace(words.end), fill.Replace(words.end)},
	} {
		if own.words == "" {
			continue
		}
		cut := strings.Replace(left, own.span, "", 1)
		if cut == left {
			t.Errorf("the notice of %q reads %q, which does not carry its own %s, %q", end, told, own.clause, own.words)
			continue
		}
		left, residue = cut, append(residue, own.words)
	}
	bare := stallRecordInWords(c, stop, time.Hour, stallEndWords{process: words.process})
	if left != bare {
		t.Errorf("the notice of %q does not come apart into the daemon's own words and the row's: taking the row's clauses out of %q left %q, and the same notice written from no words at all is %q. This property reads what a row wrote by taking the daemon's words away, so the two must differ by the row's words and nothing else",
			end, told, left, bare)
		return
	}
	if named, _ := stallNamesASubject(bare); named == "" {
		t.Errorf("the daemon's own words in the notice of %q are %q, and no word of stallSubjectNames is in them: those names are how this property finds a row talking about the stalled process, the stalled turn or the charge, and names the daemon's own sentences do not use are names that catch nothing", end, bare)
	}
	for _, said := range residue {
		named, subject := stallNamesASubject(said)
		if named == "" {
			continue
		}
		t.Errorf("the row for %q writes %q, and the word %q in it names %s: every statement this notice makes about the claim's stalled process, about its stalled turn and about what that claim was charged is derived from the machine's own record of the stop and of the replacement, read at the stall (stallTurnClause, stallStopClause, stallChargeClause), and a row is written once and knows none of them — so a row may say nothing of them, not even something true. Say what the daemon did to the launch, the session, the claim or the task, and leave %s to the daemon's own sentences",
			end, said, named, subject, subject)
	}
}

// The four subjects the derived clauses answer for, which a row may not speak of, as this
// notice's own prose names them.
const (
	stallTurnSubject    = "the stalled turn"
	stallProcessSubject = "the claim's stalled process"
	stallStopSubject    = "the stop of that process"
	stallChargeSubject  = "what the claim was charged"
)

// stallSubjectNames is what this notice's own prose can name those four by. The names of the
// running thing are what a deployment of this daemon calls it, since a row that called the pod
// or the worker stopped would be read by an owner as the stalled process stopped; "session" is
// not among them, because a session is what outlives the stop and is brought back on a process
// of its own, which is a row's own to tell.
//
// Those names are written out, runtime by runtime and plural by plural. An earlier round read
// them off runtime.Locator instead — each pointer member of a zero locator set in turn, and
// the first word of Locator.Label taken for that runtime's noun — which made the residue a
// function of a log label's formatting: reword Label and the residue changes with it, and
// nothing fails. A guard that rests on the shape of a log string is a coincidence rather than
// a derivation, so the words stand here where a reader can see them, and the price is named
// below.
//
// What is written out is every name a row could call the running thing by. Each runtime's own
// are the member of runtime.Locator that carries its address, which is the word this daemon's
// own code uses, and the noun Locator.Label writes in front of that address, which is the word
// its log lines and its capability rows name that process by: "tmux" and "pane", "sandbox" and
// "pod". Beside them is what belongs to no runtime in particular — the turn, the process
// itself, the worker and the agent that is in it, the container it runs in, the incarnation
// that is its address (runtime.Locator's own word for a process rather than a slot), the stop
// this notice answers for, and the charge: the charge itself, and the launch failure that is
// the only thing this replacement can charge (the daemon's stallChargeClause). The claim's
// launch budget is not among them, since the budget is the claim's standing allowance and
// holds every failure of its life, where the charge is what this one replacement took out of
// it — and the rows name that budget to say what can end the claim while it waits.
//
// The price: a runtime added to runtime.Locator brings names this list does not hold, and
// nothing here fails when nobody adds them. Whoever gives Locator a third backend member and
// Locator.Label its case adds that member's name and that case's noun here, singular and
// plural, in the same change. The list is as complete as the last person to read it made it.
//
// It is a list of words, and that is worth saying plainly: what the residue cannot do is judge
// what it finds without one. What it is not is a list of phrasings. A new verb buys nothing
// here — "shut down the stalled process", "terminated the stalled process" and "reaped the
// stalled process" are one word to it — and that is the whole of the difference, since every
// round this notice lost was lost to a verb nobody had listed.
var stallSubjectNames = stallNamesOfTheSubjects()

// stallNamesOfTheSubjects is that map: each subject's names with their plurals, and every
// runtime's own two names for the process it runs beside them.
func stallNamesOfTheSubjects() map[string]string {
	return map[string]string{
		// The stop and the charge are named by their verbs as well, which have no plural of
		// their own.
		"stopped": stallStopSubject, "stopping": stallStopSubject,
		"charged": stallChargeSubject, "charging": stallChargeSubject,

		"turn": stallTurnSubject, "turns": stallTurnSubject,
		"stop": stallStopSubject, "stops": stallStopSubject,

		"process": stallProcessSubject, "processes": stallProcessSubject,
		"worker": stallProcessSubject, "workers": stallProcessSubject,
		"agent": stallProcessSubject, "agents": stallProcessSubject,
		"container": stallProcessSubject, "containers": stallProcessSubject,
		"incarnation": stallProcessSubject, "incarnations": stallProcessSubject,

		// The runtimes: each one's member of runtime.Locator and the noun its Label writes.
		"tmux": stallProcessSubject, "tmuxes": stallProcessSubject,
		"pane": stallProcessSubject, "panes": stallProcessSubject,
		"sandbox": stallProcessSubject, "sandboxes": stallProcessSubject,
		"pod": stallProcessSubject, "pods": stallProcessSubject,

		"charge": stallChargeSubject, "charges": stallChargeSubject,
		"failure": stallChargeSubject, "failures": stallChargeSubject,
	}
}

// stallSubjectNamed matches any of those names, whole words and whatever their case, so that a
// name inside a longer word ("stopgap", "turnaround") is not one.
var stallSubjectNamed = regexp.MustCompile(`(?i)\b(` + strings.Join(slices.Sorted(maps.Keys(stallSubjectNames)), "|") + `)\b`)

// stallNamesASubject is the first name of a derived subject that text carries and the subject
// that name names, and two empty strings for text that names neither.
func stallNamesASubject(text string) (string, string) {
	named := stallSubjectNamed.FindString(text)
	if named == "" {
		return "", ""
	}
	return named, stallSubjectNames[strings.ToLower(named)]
}

// rigClaim is a claim of the rig's shape for a case that writes a notice from it directly,
// without a machine to end a turn on.
func rigClaim() supervise.Claim {
	return supervise.Claim{Token: "legion-legion-legion-225-implementer", Project: "legion", Tree: "LEGION-225",
		Issue: "LEGION-225", Role: claim.RoleImplementer, State: supervise.StateWorking}
}

// A pending task whose sends keep failing with an answer is told to the architect that owns the
// claim's notices as a `worker-stalled` notice carrying the machine's reason, through the stall
// notice's own rows (promptAnswersReached, enqueueStallNotice).
func TestATaskThatKeepsFailingWithAnAnswerIsToldAsAWorkerStalledNotice(t *testing.T) {
	t.Parallel()
	rig := newBackstopRig(t)
	c := rig.claim(claim.RoleImplementer, "LEGION-219", time.Minute, false)
	const reason = "The implementer claim did not get its task: 3 sends of this task have failed with an answer since it was queued or a turn last took it."

	rig.s.promptAnswersReached(c, reason)

	notices := rig.awaitNotices("LEGION-219", 1)
	if n := notices[0]; n.Kind != stallBackstopNotice || n.Role != claim.RoleImplementer || n.Reason != reason {
		t.Fatalf("notice = %+v, want one %s notice of the implementer carrying the machine's reason", n, stallBackstopNotice)
	}
}

// A phase task held past supervise's bound behind another claim of its issue in a turn is told to
// the architect that owns the held claim's notices as one `worker-stalled` notice, whose reason
// names the held claim, its task, the claim that holds it and that claim's turn
// (issueHoldReached, issueHoldReason, enqueueStallNotice). Where the claim that holds the task is
// the issue's architect, the notice goes to it all the same, naming its own claim, since its send
// is what holds the task.
func TestAHoldOverTenMinutesIsToldAsAWorkerStalledNotice(t *testing.T) {
	t.Parallel()
	for _, hold := range []struct {
		name  string
		kind  supervise.IssueHoldKind
		words string
	}{
		{"in a turn", supervise.IssueHoldTurn, "behind another claim of its issue in a turn"},
	} {
		for _, holder := range []claim.Role{claim.RoleImplementer, claim.RoleArchitect} {
			t.Run(hold.name+": the "+string(holder), func(t *testing.T) {
				t.Parallel()
				rig := newBackstopRig(t)
				tester := rig.claim(claim.RoleTester, "LEGION-219", time.Minute, false)
				tester.State = supervise.StateReady
				tester.Pending = &supervise.Delivery{ID: "outbox:31", Task: "test the branch", Phase: phase.Testing, Generation: 5}
				holding := rig.claim(holder, "LEGION-219", time.Minute, false)

				rig.s.issueHoldReached(tester, holding.Token, hold.kind, 10*time.Minute+time.Second)

				notices := rig.awaitNotices("LEGION-219", 1)
				if rows := rig.written("LEGION-219"); len(rows) != 1 {
					t.Fatalf("rows = %+v, want the one notice for the issue's architect", rows)
				}
				n := notices[0]
				if n.Kind != stallBackstopNotice || n.Role != claim.RoleTester {
					t.Fatalf("notice = %+v, want one %s notice of the tester", n, stallBackstopNotice)
				}
				for _, want := range []string{string(tester.Token), "testing task outbox:31", string(holding.Token), "10m1s", hold.words} {
					if !strings.Contains(n.Reason, want) {
						t.Errorf("the notice's reason %q does not name %q", n.Reason, want)
					}
				}
			})
		}
	}
}

// The daemon's own build of its supervision (openSupervision) tells the architect that owns a
// claim's notices of a phase task held long behind another claim of its issue, and of a pending
// task whose sends keep failing with an answer, each as one `worker-stalled` notice: it hands the
// machines supervision's issueHoldReached and promptAnswersReached as their Deps.IssueHoldReached
// and Deps.PromptAnswersReached once their deps are built, and nothing else writes either notice,
// so a build that dropped either line would tell that news to nobody. The two cases above call
// those methods directly and so cannot see that wiring; this one builds the supervision as the
// daemon does, over a store, the worker stream and the fake runtime, and calls each hook the
// machines were handed, as a machine would.
func TestTheDaemonsSupervisionTellsTheArchitectOfALongHoldAndOfAnsweredSends(t *testing.T) {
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
	tokenOf := func(role claim.Role) claim.Token {
		t.Helper()
		token, err := claim.NewToken(project, issue, role)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	// rows are the outbox payloads supervision wrote, by issue, each on the goroutine tellOwner
	// starts for it, so they are read under mu and waited for.
	var mu sync.Mutex
	rows := map[string][]record.OutboxPayload{}
	s, err := openSupervision(ctx, cfg, quietLogger(), plan{
		project: project, stream: "unix://" + filepath.Join(cfg.StateDir, streamSocket),
		newRuntime: fakeRuntime(fake.NewRuntime(), &built{}).runtime, clock: stillClock{},
		enqueue: func(_ context.Context, key string, payloads ...record.OutboxPayload) (bool, error) {
			mu.Lock()
			defer mu.Unlock()
			rows[key] = append(rows[key], payloads...)
			return true, nil
		},
	}, st, nil, appauth.RoleApps{}, nil, nil, 0, supervise.NewRefreshGate(0), nil)
	if err != nil {
		t.Fatalf("openSupervision: %v", err)
	}
	t.Cleanup(s.stop)
	notices := func(want int) []record.Notice {
		t.Helper()
		return testwait.Until(t, fmt.Sprintf("%d notice rows on %s", want, issue), func() ([]record.Notice, bool) {
			mu.Lock()
			defer mu.Unlock()
			var told []record.Notice
			for _, payload := range rows[issue] {
				if notice, ok := payload.(record.Notice); ok {
					told = append(told, notice)
				}
			}
			return told, len(told) == want
		})
	}

	held := s.supervisor.deps.IssueHoldReached
	if held == nil {
		t.Fatalf("openSupervision leaves the machines' Deps.IssueHoldReached nil: a phase task held long behind another claim of its issue is told to nobody")
	}
	tester := supervise.Claim{Token: tokenOf(claim.RoleTester), Project: project, Tree: issue, Issue: issue, Role: claim.RoleTester,
		Generation: 1, State: supervise.StateReady,
		Pending: &supervise.Delivery{ID: "outbox:31", Task: "test the branch", Phase: phase.Testing, Generation: 5}}
	holder := tokenOf(claim.RoleImplementer)
	held(tester, holder, supervise.IssueHoldTurn, 10*time.Minute+time.Second)

	n := notices(1)[0]
	if n.Kind != stallBackstopNotice || n.Role != claim.RoleTester {
		t.Fatalf("notice = %+v, want one %s notice of the tester", n, stallBackstopNotice)
	}
	for _, want := range []string{string(tester.Token), "testing task outbox:31", string(holder), "10m1s"} {
		if !strings.Contains(n.Reason, want) {
			t.Errorf("the hold's notice reason %q does not name %q", n.Reason, want)
		}
	}

	answered := s.supervisor.deps.PromptAnswersReached
	if answered == nil {
		t.Fatalf("openSupervision leaves the machines' Deps.PromptAnswersReached nil: a pending task whose sends keep failing with an answer is told to nobody")
	}
	implementer := supervise.Claim{Token: holder, Project: project, Tree: issue, Issue: issue, Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateWorking}
	const reason = "The implementer claim did not get its task: 3 sends of this task have failed with an answer since it was queued or a turn last took it."
	answered(implementer, reason)

	if n := notices(2)[1]; n.Kind != stallBackstopNotice || n.Role != claim.RoleImplementer || n.Reason != reason {
		t.Fatalf("notice = %+v, want a second %s notice of the implementer carrying the machine's reason", n, stallBackstopNotice)
	}
}
