//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	subArchitectCap      = 6
	subArchitectClockLag = time.Hour
	subArchitectGate     = "7d2e4f6a-8b1c-4e3d-9a5f-0c2b4d6e8f1a"
	subArchitectPlanTask = "plan"
	subArchitectPlanKey  = "b239b31c-0026-4fd6-8816-c58b7eda3574"
	subArchitectPlanRun  = "93f067a9-c001-43cd-ac0d-7afc390e661f"
	subArchitectHead     = "0123456789abcdef0123456789abcdef01234567"
)

type subArchitectLive struct {
	liveProof
	rt                                                              *subArchitectRuntime
	clock                                                           *hourClock
	built                                                           *built
	logged                                                          *recordingLog
	dispatch                                                        *subArchitectDispatch
	tree, child, sibling, grandchild, todoChild, heldChild, blocker string
	root, childArchitect, todoArchitect                             *subArchitectSession
}

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
func TestEveryChildThatStartsRunsUnderItsOwnArchitectLive(t *testing.T) {
	fixtureenv.Live(t)
	r := newSubArchitectLive(t)
	r.step("release", r.releaseStep)
	r.step("grandchild", r.grandchildStep)
	r.step("ownership", r.ownershipStep)
	r.step("todo", r.todoStep)
	r.step("blocker", r.blockerStep)
	var planner *subArchitectSession
	r.step("failure", func() { planner = r.failureStep() })
	r.step("terminal-retry", func() { r.terminalFailureStep(planner) })
	r.step("rerun", r.rerunStep)
}

func newSubArchitectLive(t *testing.T) *subArchitectLive {
	t.Helper()
	proof := newLiveProof(t, "scripts/e2e/sub-architect.sh")
	proof.cfg.AdmissionCap = subArchitectCap
	dispatchBoard := &subArchitectDispatch{board: proof.board, plannerLaunches: map[string]subArchitectPlannerLaunch{}}
	front := httptest.NewServer(dispatchBoard)
	t.Cleanup(front.Close)
	proof.cfg.DispatchURL = front.URL
	rt := &subArchitectRuntime{Runtime: fake.NewRuntime(), refusals: map[claim.Token]*resumeRefusal{}}
	rt.InPod = true
	key := func(n int) string { return fmt.Sprintf("%s-%d", proof.cfg.Project, n) }
	r := &subArchitectLive{
		liveProof: proof, rt: rt, clock: &hourClock{shift: -subArchitectClockLag}, built: &built{}, dispatch: dispatchBoard,
		tree: key(1), child: key(2), sibling: key(3), grandchild: key(4), todoChild: key(5), heldChild: key(6), blocker: key(7),
	}
	r.dispatch.plannerIssue = r.child
	r.seed()
	o := fakeRuntime(r.rt, r.built)
	o.clock = r.clock
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = childAdoptionGitHub(t)
	r.logged = newRecordingLog(r.log())
	r.d = startDaemonLogging(t, r.cfg, o, slog.New(r.logged))
	r.root = r.register(r.tree, claim.RoleArchitect, "ses_root_architect", 0)
	r.note("registered and readied %s's architect as session %s", r.tree, r.root.session)
	return r
}

func (r *subArchitectLive) seed() {
	t := r.t
	t.Helper()
	ctx := context.Background()
	r.board.show(r.tree, "in_progress")
	r.board.sequence(r.tree, "A", 1)
	r.board.feed(r.tree, 1)
	r.dispatch.selectPlan(r.tree, r.child, r.sibling, r.todoChild, r.heldChild)
	r.dispatch.selectPlan(r.child, r.grandchild)
	approved := 1
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
			Key: r.tree, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: r.tree, Project: r.cfg.Project,
			Title: r.tree, Phase: phase.Planning, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A",
			LastDispatchSeq: 1, HandedOver: true,
		}, phase.Planning); err != nil {
			return err
		}
		if err := r.admit(ctx, tx, r.tree); err != nil {
			return err
		}
		return r.records.PutGate(ctx, tx, record.DesignGate{Issue: r.tree, ArtifactID: subArchitectGate, LatestVersion: 1, ApprovedVersion: &approved})
	}); err != nil {
		t.Fatalf("seed the live tree %s: %v", r.tree, err)
	}
	r.board.approve(subArchitectGate, approved, 1)
	if _, err := r.st.OpenTreeLifecycle(ctx, r.project, r.tree, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", r.tree, err)
	}
	architect := r.token(r.tree, claim.RoleArchitect)
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
		Token: architect, Project: r.project, Tree: r.tree, Issue: r.tree, Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
	}); err != nil {
		t.Fatalf("record the architect's unfinished launch: %v", err)
	}
	writePrompt(t, r.cfg, architect)
	r.note("seeded: %s in planning on its admission slot (cap %d), its design gate approved, its lifecycle open, its architect's launch unfinished",
		r.tree, subArchitectCap)
}

func (r *subArchitectLive) releaseStep() {
	t := r.t
	c, s := r.child, r.sibling
	r.placeChild(c, r.tree, nil)
	r.placeChild(s, r.tree, nil)
	r.note("the Dispatch stand-in shows %s and %s in triage under %s; the daemon records neither", c, s, r.tree)
	for _, key := range []string{c, s} {
		id := r.sessionWrite(r.root, key, "todo")
		r.waitProcessedEvent(fmt.Sprintf("dispatch-%d", id))
		r.startsWithItsArchitect(key)
	}
	r.childArchitect = r.register(c, claim.RoleArchitect, "ses_c_architect", 0)
	r.note("registered and readied %s's architect as session %s on its launch %d", c, r.childArchitect.session, r.childArchitect.launch)
	told := r.waitCatchUp(c, r.childArchitect.launch)
	r.catchUpNames(c, told, c)
	r.catchUpOnItsOwnTopicAlone(c)
	line := r.loggedPublish("catch-up", c, r.token(c, claim.RoleArchitect))
	want := fmt.Sprintf("generation=%d launch=%d issues=1", told.CatchUp.Generation, r.childArchitect.launch)
	if got := fmt.Sprintf("generation=%v launch=%v issues=%v", line.Attrs["generation"], line.Attrs["launch"], line.Attrs["issues"]); got != want {
		t.Fatalf("the daemon's line for %s's catch-up names %s, want %s", c, got, want)
	}
	started := r.waitTold(r.tree, "the child-status notice that "+c+" started", func(n record.Notice) bool {
		return subArchitectAdmissionNotice(n, c, r.tree)
	})
	r.note("read back: a child-status notice on %s's architect topic — %s", r.tree, started.Reason)
}

func subArchitectAdmissionNotice(n record.Notice, child, tree string) bool {
	return n.Kind == "child-status" && n.Role == claim.RoleArchitect && strings.Contains(n.Reason, child) &&
		strings.Contains(n.Reason, tree)
}

func (r *subArchitectLive) grandchildStep() {
	t := r.t
	c, g := r.child, r.grandchild
	r.placeChild(g, c, nil)
	r.note("C's architect files %s: the Dispatch stand-in shows it in triage under %s", g, c)
	id := r.sessionWrite(r.childArchitect, g, "todo")
	r.waitProcessedEvent(fmt.Sprintf("dispatch-%d", id))
	r.startsWithItsArchitect(g)
	if recorded := r.recorded(g); recorded == nil || recorded.Parent == nil || *recorded.Parent != c || recorded.Tree != r.tree {
		t.Fatalf("the daemon records %s as %+v, want it under %s in the tree of %s", g, recorded, c, r.tree)
	}
	r.note("read back: the daemon records %s under %s in the tree of %s", g, c, r.tree)
	startsG := func(n record.Notice) bool {
		return subArchitectAdmissionNotice(n, g, r.tree)
	}
	told := r.waitTold(c, "the child-status notice that "+g+" started", startsG)
	r.note("read back: a child-status notice on %s's architect topic — %s", c, told.Reason)
	if root := slices.IndexFunc(r.told(r.tree), startsG); root >= 0 {
		t.Fatalf("%s's architect topic was also told that %s started; want it told to %s's architect alone", r.tree, g, c)
	}
	r.loggedPublish("child-status", g, r.token(c, claim.RoleArchitect))
	r.note("read back: %s's architect topic holds no child-status of %s", r.tree, g)
}

func (r *subArchitectLive) ownershipStep() {
	t := r.t
	for _, key := range []string{r.sibling, r.grandchild} {
		writes := len(r.board.writes())
		if key == r.sibling {
			r.personWrite(key, "backlog")
			r.note("drove a person's write of %s to backlog", key)
		} else {
			r.sessionWrite(r.childArchitect, key, "backlog")
			r.note("drove %s's managing architect's write of %s to backlog", r.child, key)
		}
		got := r.waitFor(key+" out of the workflow in backlog", key, func(got api.Issue) bool {
			return got.Phase == phase.Done && got.Status == "backlog" && got.Slot == nil
		})
		if wrote := r.board.writes()[writes:]; len(wrote) != 0 {
			t.Fatalf("the backlog of %s wrote %+v to Dispatch, want nothing: Dispatch's status stands", key, wrote)
		}
		r.note("read back: after that write's event %s is %s, status %s, with no slot, and the daemon wrote nothing back", key, got.Phase, got.Status)
	}
}

func (r *subArchitectLive) todoStep() {
	d := r.todoChild
	r.placeChild(d, r.tree, nil)
	r.personWrite(d, "todo")
	r.note("drove a person's move of %s to todo under %s: a notifications.dispatch.issue.%s.issue.updated envelope, actor operator", d, r.tree, d)
	r.startsWithItsArchitect(d)
	r.todoArchitect = r.register(d, claim.RoleArchitect, "ses_d_architect", 0)
	r.note("registered and readied %s's architect as session %s on its launch %d", d, r.todoArchitect.session, r.todoArchitect.launch)
	r.catchUpNames(d, r.waitCatchUp(d, r.todoArchitect.launch), d)
}

func (r *subArchitectLive) blockerStep() {
	t := r.t
	b, e := r.blocker, r.heldChild
	r.board.place(b, "in_progress", "", false)
	r.board.feed(b, 1)
	r.note("Dispatch shows %s in progress with no parent and no Legion label", b)
	r.placeChild(e, r.tree, []string{b})
	r.personWrite(e, "todo")
	r.note("drove a person's move of %s to todo under %s, blocked_by %s: an issue.updated envelope", e, r.tree, b)
	held := r.waitFor(e+" recorded at todo, blocked on "+b, e, func(got api.Issue) bool {
		return got.Phase == phase.Admitted && got.Status == "todo" && got.Slot == nil
	})
	namesB := func(admission api.Admission) bool {
		return slices.ContainsFunc(admission.Blocked, func(row api.BlockedIssue) bool {
			return row.Issue == e && slices.Equal(row.BlockedBy, []string{b}) && row.Cycle == ""
		})
	}
	var admission api.Admission
	if !testwait.Holds(15*time.Second, 100*time.Millisecond, func() bool {
		admission = r.state().Admission
		return slices.Contains(admission.Waiting, e) && namesB(admission)
	}) {
		t.Fatalf("the daemon's state shows waiting %v and blocked %+v; want %s waiting with exactly %s as its blocker", admission.Waiting, admission.Blocked, e, b)
	}
	architect := r.token(e, claim.RoleArchitect)
	var got api.Issue
	if testwait.Holds(liveSettle, 100*time.Millisecond, func() bool {
		state := r.state()
		got, admission = state.Issues[e], state.Admission
		return !slices.Contains(admission.Waiting, e) || !namesB(admission) || got.Phase != phase.Admitted ||
			got.Slot != nil || got.Architect != nil || r.launched(architect)
	}) {
		t.Fatalf("while %s works, %s is %s with slot %+v and architect %+v (launched %v), and the daemon shows blocked %+v; want it waiting on %s without a slot or architect",
			b, e, got.Phase, got.Slot, got.Architect, r.launched(architect), admission.Blocked, b)
	}
	r.note("read back over %s: %s stayed %s in the daemon's admission line without a slot, architect entry or launch, and the daemon's state named %s as its blocker",
		liveSettle, e, held.Phase, b)
	closeID := r.personWrite(b, "done")
	r.waitProcessedEvent(fmt.Sprintf("dispatch-%d", closeID))
	r.publishBlockerWake(e, closeID)
	r.note("drove a person's close of %s: an issue.closed envelope", b)
	r.startsWithItsArchitect(e)
	admission = testwait.Until(t, "the daemon to list "+e+" as holding a slot", func() (api.Admission, bool) {
		now := r.state().Admission
		return now, slices.Contains(now.Active, e)
	})
	if slices.ContainsFunc(admission.Blocked, func(row api.BlockedIssue) bool { return row.Issue == e }) {
		t.Fatalf("after %s closed, the daemon lists %s as holding a slot and still shows it blocked: %+v", b, e, admission.Blocked)
	}
	told := r.waitTold(r.tree, "the child-status notice that "+e+" started", func(n record.Notice) bool {
		return subArchitectAdmissionNotice(n, e, r.tree)
	})
	r.note("read back: a child-status notice on %s's architect topic — %s", r.tree, told.Reason)
}

func (r *subArchitectLive) failureStep() *subArchitectSession {
	t := r.t
	c := r.child
	planner := r.register(c, claim.RolePlanner, "ses_c_planner", 0)
	task := planner.awaitPlanningTask()
	r.note("registered and readied %s's planner as session %s; it took its task: %q", c, planner.session, firstLine(task.Message))

	architect := r.token(c, claim.RoleArchitect)
	booted := r.d.claim(architect)
	if !(claimHeldIn(booted, supervise.StateReady, nil) || claimHeldIn(booted, supervise.StateIdle, nil)) || booted.Locator == nil {
		t.Fatalf("%s is %s (inTurn %t) with locator %v before the failure, want ready on a process", architect, booted.State, booted.InTurn, booted.Locator)
	}
	r.rt.refuseResumes(architect, errors.New("the pod did not start"))
	r.childArchitect.end()
	r.rt.Emit(runtime.Observation{Locator: *booted.Locator, Kind: runtime.Gone, Detail: "the driver ended the process"})
	r.note("drove the end of %s's process: its shim's connection closed and the runtime's report of it gone, with every relaunch of it refused", architect)
	limit := r.cfg.LaunchFailureLimit
	r.waitClaim(architect, fmt.Sprintf("launching after %d launch failures", limit), func(held api.OperatorClaim) bool {
		return claimHeldIn(held, supervise.StateLaunching, nil) && held.Budgets.LaunchFailures == limit
	})
	hold := r.launchHeld(c)
	failing := r.d.claim(architect)
	if failing.Session != booted.Session || failing.SessionFile != booted.SessionFile || failing.Budgets.LaunchFailures != limit {
		t.Fatalf("%s keeps launching as %+v, want its session %s kept with %d launch failures", architect, failing, booted.Session, limit)
	}
	r.rt.allowResumes(architect)
	r.note("read back: %s is launching after %d refused relaunches, %d launch failures of %d, its launch held until %s, session %s kept",
		architect, r.rt.refused(architect), failing.Budgets.LaunchFailures, limit, hold.DueAt.Format(time.RFC3339Nano), failing.Session)
	failingReason := fmt.Sprintf("The last %d launches of the architect of %s failed", limit, c)
	launchesFailing := func(n record.Notice) bool {
		return record.LaunchesFailing(n) && strings.HasPrefix(n.Reason, failingReason) &&
			n.Failure.LaunchFailures == record.FailureBudget{Count: limit, Limit: limit}
	}
	died := r.waitTold(r.tree, "the notice that the launches of "+c+"'s architect keep failing", launchesFailing)
	if slices.ContainsFunc(r.told(c), func(n record.Notice) bool { return n.Kind == "worker-died" && n.Role == claim.RoleArchitect }) {
		t.Fatalf("%s's own topic was told its architect's worker-died, want it told to the architect above", c)
	}
	r.note("read back: a worker-died notice about the architect's failing launches on %s's architect topic, none on %s's — %s", r.tree, c, died.Reason)

	mark := len(r.rt.Calls())
	planner = r.relaunchPlannerWithoutSession(planner, "ses_c_planner_fresh")
	if launches := launchesSince(r.rt.Runtime, architect, mark); len(launches) != 0 {
		t.Fatalf("%s's architect was launched %v while its launch was held, want nothing", c, launches)
	}
	again := r.d.claim(architect)
	if !claimHeldIn(again, supervise.StateLaunching, nil) || again.Budgets.LaunchFailures != limit {
		t.Fatalf("%s is %s with %d launch failures while its launch is held, want still launching with %d", architect, again.State, again.Budgets.LaunchFailures, limit)
	}
	if still := r.launchHeld(c); !still.DueAt.Equal(hold.DueAt) {
		t.Fatalf("%s's launch is held until %s, want still until %s", architect, still.DueAt, hold.DueAt)
	}
	sessionLost := func(n record.Notice) bool { return n.Kind == "session-lost" }
	if slices.ContainsFunc(r.told(r.tree), sessionLost) || slices.ContainsFunc(r.told(c), sessionLost) {
		t.Fatalf("the session-lost of %s's planner was told while %s's own architect, which holds the role, waits for its held launch, want it held for that architect", c, c)
	}
	r.note("read back: no launch of %s since its launches failed; it is still launching, its launch held until %s, and the planner's session-lost waits for it",
		architect, hold.DueAt.Format(time.RFC3339Nano))
	ctx, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t))
	defer cancel()
	r.built.mu.Lock()
	pool := r.built.store.Pool()
	r.built.mu.Unlock()
	release, err := pool.FactGate(ctx, true)
	if err != nil {
		t.Fatalf("take the daemon's fact gate before advancing its clock: %v", err)
	}
	r.clock.pass(hold.DueAt.Add(time.Second).Sub(r.clock.Now()) + time.Millisecond)
	release()
	mark = len(r.rt.Calls())
	r.clock.passTheHold(hold.DueAt)
	r.note("advanced the daemon's clock past %s, the end of the hour of the failed launches, and fired the held launch's timer", hold.DueAt.Format(time.RFC3339Nano))
	relaunch := r.launchSince(architect, mark)
	launches := launchesSince(r.rt.Runtime, architect, mark)
	if len(launches) != 1 || launches[0].Method != "Resume" || relaunch.ResumeSessionFile != booted.SessionFile {
		t.Fatalf("the end of the hold launched %s %+v, want one resume of its session file %s", architect, launches, booted.SessionFile)
	}
	r.note("read back: the fake runtime was asked to resume %s from %s (launch %d)", architect, relaunch.ResumeSessionFile, relaunch.Generation)
	r.childArchitect = r.register(c, claim.RoleArchitect, booted.Session, mark)
	r.waitClaim(architect, "running again on its session with its launch failures cleared", func(held api.OperatorClaim) bool {
		return held.Locator != nil && held.Session == booted.Session && held.SessionFile == booted.SessionFile && held.Budgets.LaunchFailures == 0
	})
	if launches := launchesSince(r.rt.Runtime, architect, mark); len(launches) != 1 {
		t.Fatalf("the end of the hold launched %s %d times, want once: %+v", architect, len(launches), launches)
	}
	if view := r.issue(c).Architect; view == nil || view.Wake != nil {
		t.Fatalf("the state shows %s's architect as %+v after it runs again on its session, want it with no wake waiting", c, view)
	}
	ran := r.d.claim(architect)
	r.note("registered and readied the relaunched %s's architect as its session %s: the claim %s with budgets %+v and no wake waiting",
		c, booted.Session, ran.State, ran.Budgets)
	r.catchUpNames(c, r.waitCatchUp(c, r.childArchitect.launch), c, r.grandchild)
	r.catchUpOnItsOwnTopicAlone(c)
	r.wantPlannerStillInTurn(planner)
	lostReason := fmt.Sprintf("The %s of %s lost the session it recorded", claim.RolePlanner, c)
	lost := r.waitTold(c, "the session-lost notice of "+c+"'s planner", func(n record.Notice) bool {
		return sessionLost(n) && n.Role == claim.RolePlanner && strings.HasPrefix(n.Reason, lostReason)
	})
	if slices.ContainsFunc(r.told(r.tree), sessionLost) {
		t.Fatalf("%s's architect was told the session-lost of %s's planner, want it told to %s's own architect alone", r.tree, c, c)
	}
	r.note("read back: the planner's session-lost notice on %s's architect topic once its architect runs again, none on %s's — %s", c, r.tree, firstLine(lost.Reason))
	if told := slices.DeleteFunc(r.told(r.tree), func(n record.Notice) bool { return !launchesFailing(n) }); len(told) != 1 {
		t.Fatalf("%s's architect topic was told the failing launches of %s's architect %d times, want once: %+v", r.tree, c, len(told), told)
	}
	r.note("read back: %s's architect topic was told once that the launches of %s's architect kept failing", r.tree, c)
	return planner
}

func (r *subArchitectLive) terminalFailureStep(planner *subArchitectSession) {
	t := r.t
	c := r.child
	architect := r.token(c, claim.RoleArchitect)
	booted := r.d.claim(architect)
	if booted.Locator == nil || !(claimHeldIn(booted, supervise.StateReady, nil) || claimHeldIn(booted, supervise.StateIdle, nil)) {
		t.Fatalf("%s before the terminal refusal = %+v, want a running architect", architect, booted)
	}
	refusal := &runtime.PromptTooLarge{Role: claim.RoleArchitect, Bytes: 1 << 22, Frame: 1 << 23}
	r.rt.refuseResumes(architect, refusal)
	r.childArchitect.end()
	r.rt.Emit(runtime.Observation{Locator: *booted.Locator, Kind: runtime.Gone, Detail: "the driver ended the process"})
	r.waitClaim(architect, "failed after a terminal refusal", func(held api.OperatorClaim) bool {
		return claimHeldIn(held, supervise.StateFailed, nil)
	})
	failed := r.d.claim(architect)
	if failed.Session != booted.Session || failed.SessionFile != booted.SessionFile || r.rt.refused(architect) != 1 {
		t.Fatalf("%s failed as %+v after %d refused relaunches, want its session %s kept after one terminal refusal", architect, failed, r.rt.refused(architect), booted.Session)
	}
	r.rt.allowResumes(architect)
	r.note("read back: %s is failed after one terminal launch refusal, session %s kept", architect, failed.Session)
	terminalNotice := func(n record.Notice) bool {
		return n.Kind == "worker-died" && n.Role == claim.RoleArchitect && strings.HasPrefix(n.Reason, c+"'s own architect failed")
	}
	died := r.waitTold(r.tree, "the terminal worker-died of "+c+"'s architect", terminalNotice)
	if died.Failure == nil || !strings.Contains(died.Failure.StartFailure, refusal.Error()) ||
		strings.Contains(strings.ToLower(died.Reason), "phase start") {
		t.Fatalf("the parent heard %+v, want the original terminal failure", died)
	}
	if slices.ContainsFunc(r.told(c), terminalNotice) {
		t.Fatalf("%s's own topic was told its architect's terminal failure, want it told only to the parent", c)
	}
	r.note("read back: the terminal worker-died notice on %s's architect topic, none on %s's", r.tree, c)

	mark := len(r.rt.Calls())
	previousSession := planner.session
	planner = r.relaunchPlannerWithoutSession(planner, "ses_c_planner_after_terminal_failure")
	lostSession := func(n record.Notice) bool {
		return n.Kind == "session-lost" && n.Role == claim.RolePlanner && strings.Contains(n.Reason, previousSession)
	}
	r.waitTold(r.tree, "the session-lost of the planner while its architect is failed", lostSession)
	if slices.ContainsFunc(r.told(c), lostSession) {
		t.Fatalf("%s's failed architect was told its planner's session-lost, want it told only to the parent", c)
	}
	if launches := launchesSince(r.rt.Runtime, architect, mark); len(launches) != 0 {
		t.Fatalf("%s launched before its terminal retry was due: %+v", architect, launches)
	}
	if again := r.d.claim(architect); !claimHeldIn(again, supervise.StateFailed, nil) {
		t.Fatalf("%s is %s before the terminal retry is due, want still failed", architect, again.State)
	}

	ctx, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t))
	defer cancel()
	r.built.mu.Lock()
	pool := r.built.store.Pool()
	r.built.mu.Unlock()
	release, err := pool.FactGate(ctx, true)
	if err != nil {
		t.Fatalf("take the daemon's fact gate before advancing its clock: %v", err)
	}
	r.clock.pass(subArchitectClockLag)
	release()
	relaunch := r.launchSince(architect, mark)
	launches := launchesSince(r.rt.Runtime, architect, mark)
	if len(launches) != 1 || launches[0].Method != "Resume" || relaunch.ResumeSessionFile != booted.SessionFile {
		t.Fatalf("the terminal retry launched %s %+v, want one resume of %s", architect, launches, booted.SessionFile)
	}
	r.waitClaim(architect, "relaunched on its session with fresh budgets", func(held api.OperatorClaim) bool {
		return held.Locator != nil && held.Session == booted.Session && held.SessionFile == booted.SessionFile && held.Budgets == (api.BudgetsView{})
	})
	retried := r.d.claim(architect)
	r.note("read back: the runtime resumed %s from %s at launch %d with budgets %+v", architect, relaunch.ResumeSessionFile, relaunch.Generation, retried.Budgets)
	r.childArchitect = r.register(c, claim.RoleArchitect, booted.Session, mark)
	r.catchUpNames(c, r.waitCatchUp(c, r.childArchitect.launch), c, r.grandchild)
	r.catchUpOnItsOwnTopicAlone(c)
	r.wantPlannerStillInTurn(planner)
}

func (r *subArchitectLive) relaunchPlannerWithoutSession(planner *subArchitectSession, session string) *subArchitectSession {
	r.t.Helper()
	mark := len(r.rt.Calls())
	held := r.d.claim(planner.token)
	if held.Locator == nil {
		r.t.Fatalf("%s records no process", planner.token)
	}
	r.rt.refuseResumes(planner.token, fmt.Errorf("the session store holds no %s: %w", held.SessionFile, runtime.ErrSessionFileMissing))
	planner.end()
	r.rt.Emit(runtime.Observation{Locator: *held.Locator, Kind: runtime.Gone, Detail: "the driver ended the process"})
	fresh := r.launchSince(planner.token, mark)
	if fresh.ResumeSessionFile != "" || fresh.ResumeSessionID != "" {
		r.t.Fatalf("%s relaunched with session %q and file %q, want a fresh process", planner.token, fresh.ResumeSessionID, fresh.ResumeSessionFile)
	}
	r.rt.allowResumes(planner.token)
	planner = r.register(planner.issue, claim.RolePlanner, session, mark)
	task := planner.awaitPlanningTask()
	r.waitClaim(planner.token, "in its task turn", func(held api.OperatorClaim) bool {
		return held.InTurn && held.Generation == fresh.Generation && held.Session == planner.session
	})
	r.note("registered the fresh planner as session %s at launch %d, on its task %q", planner.session, fresh.Generation, firstLine(task.Message))
	return planner
}

func (r *subArchitectLive) wantPlannerStillInTurn(planner *subArchitectSession) {
	r.t.Helper()
	stillPlanning := r.d.claim(planner.token)
	if !stillPlanning.InTurn || stillPlanning.Generation != planner.launch || stillPlanning.Session != planner.session {
		r.t.Fatalf("%s after its architect's recovery = %+v, want the same planner still in its turn", planner.token, stillPlanning)
	}
}

func (r *subArchitectLive) rerunStep() {
	t := r.t
	d := r.todoChild
	architect := r.token(d, claim.RoleArchitect)
	before := r.d.claim(architect)
	if before.Locator == nil {
		t.Fatalf("%s has no process before the backlog", architect)
	}
	started := r.issue(d)
	mark := len(r.rt.Calls())
	r.sessionWrite(r.root, d, "backlog")
	r.note("drove %s's architect's own write of %s to backlog: an issue.updated envelope, actor %s", r.tree, d, r.root.session)
	r.waitFor(d+" out of the workflow in backlog", d, func(got api.Issue) bool {
		return got.Phase == phase.Done && got.Status == "backlog" && got.Slot == nil
	})
	r.waitClaim(architect, "its session ended by the daemon", func(held api.OperatorClaim) bool {
		return claimHeldIn(held, supervise.StateQueued, nil)
	})
	r.todoArchitect.end()
	ended := r.d.claim(architect)
	if ended.Session != before.Session || ended.SessionFile != before.SessionFile {
		t.Fatalf("%s after the backlog = %+v, want its session %s kept", architect, ended, before.Session)
	}
	stops, releases := 0, 0
	for _, call := range r.rt.Calls()[mark:] {
		switch {
		case call.Method == "Stop" && call.Locator.Claim == architect:
			stops++
		case call.Method == "Release" && call.Released.Claim == architect:
			releases++
			if loc := call.Released.Locator; loc == nil || loc.Incarnation != before.Locator.Incarnation {
				t.Fatalf("the backlog released process %+v for %s, want incarnation %s", loc, architect, before.Locator.Incarnation)
			}
		}
	}
	if releases != 1 || stops != 0 {
		t.Fatalf("the backlog made %d release calls and %d stop calls for %s, want one release and zero stops", releases, stops, architect)
	}
	r.note("read back: %s is done; %s is %s with its session %s kept, its process released once",
		d, architect, ended.State, ended.Session)

	mark = len(r.rt.Calls())
	r.sessionWrite(r.root, d, "todo")
	again := r.waitFor(d+" readmitted", d, func(got api.Issue) bool {
		return admittedChild(got) && got.Generation > started.Generation
	})
	resume := r.launchSince(architect, mark)
	launches := launchesSince(r.rt.Runtime, architect, mark)
	if len(launches) != 1 || launches[0].Method != "Resume" || resume.ResumeSessionFile != before.SessionFile {
		t.Fatalf("the rerun launched %s %+v, want one resume of its session file %s", architect, launches, before.SessionFile)
	}
	if resumed := r.d.claim(architect); resumed.Session != before.Session {
		t.Fatalf("%s after the rerun is on session %s, want %s", architect, resumed.Session, before.Session)
	}
	r.note("read back: %s is in %s at generation %d (was %d); the fake runtime was asked to resume %s from %s, and nothing was spawned",
		d, again.Phase, again.Generation, started.Generation, architect, resume.ResumeSessionFile)
	r.todoArchitect = r.register(d, claim.RoleArchitect, before.Session, mark)
	r.note("registered and readied the resumed %s's architect as its session %s", d, before.Session)
	r.catchUpNames(d, r.waitCatchUp(d, r.todoArchitect.launch), d)
}

func (r *subArchitectLive) token(issue string, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, issue, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

func (r *subArchitectLive) launched(token claim.Token) bool {
	return len(launchesSince(r.rt.Runtime, token, 0)) > 0
}

func (r *subArchitectLive) launchSince(token claim.Token, since int) runtime.SpawnSpec {
	r.t.Helper()
	var spec runtime.SpawnSpec
	testwait.Eventually(r.t, "a launch of "+string(token), func() bool {
		launches := launchesSince(r.rt.Runtime, token, since)
		if len(launches) == 0 {
			return false
		}
		spec = launches[len(launches)-1].Spec
		return true
	})
	return spec
}

func (r *subArchitectLive) waitClaim(token claim.Token, what string, want func(api.OperatorClaim) bool) {
	r.t.Helper()
	testwait.Eventually(r.t, string(token)+" "+what, func() bool { return want(r.d.claim(token)) })
}

// launchHeld waits for GET /legion/v1/state to show key's architect with its launch held for its failed
// launches, and returns that wake. The state's own list of waiting wakes leaves held launches out.
func (r *subArchitectLive) launchHeld(key string) api.WakeView {
	r.t.Helper()
	var held api.WakeView
	testwait.Eventually(r.t, key+"'s architect's launch held for its failed launches", func() bool {
		architect := r.issue(key).Architect
		if architect == nil || architect.Wake == nil || architect.Wake.Kind != supervise.WakeLaunchHeld {
			return false
		}
		held = *architect.Wake
		return true
	})
	return held
}

func (r *subArchitectLive) recorded(key string) *record.Issue {
	r.t.Helper()
	var issue *record.Issue
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = r.records.Issue(context.Background(), tx, key)
		return err
	}); err != nil {
		r.t.Fatalf("read the record of %s: %v", key, err)
	}
	return issue
}

func (r *subArchitectLive) state() api.State {
	r.t.Helper()
	replies, cancel := replyContext(r.t)
	defer cancel()
	if deadline, bounded := testwait.BinaryDeadline(); bounded {
		withinProof, stop := context.WithDeadline(replies, deadline)
		defer stop()
		replies = withinProof
	}
	return testwait.Until(r.t, "a read of the state that no change cut short", func() (api.State, bool) {
		if err := replies.Err(); err != nil {
			r.t.Fatalf("read a consistent /legion/v1/state snapshot: %v", err)
		}
		status, body := r.d.requestUnder(replies, http.MethodGet, "/legion/v1/state", nil, true)
		if status == http.StatusServiceUnavailable && strings.TrimSpace(string(body)) == stateChangedWhileReading {
			r.t.Log("GET /legion/v1/state returned 503: state changed while reading; retrying")
			return api.State{}, false
		}
		if status != http.StatusOK {
			r.t.Fatalf("GET the state = %d; body %s", status, body)
		}
		var state api.State
		if err := json.Unmarshal(body, &state); err != nil {
			r.t.Fatalf("decode the state: %v", err)
		}
		return state, true
	})
}

func (r *subArchitectLive) issue(key string) api.Issue {
	r.t.Helper()
	issue, ok := r.state().Issues[key]
	if !ok {
		r.t.Fatalf("the state records no issue %s", key)
	}
	return issue
}

func (r *subArchitectLive) waitFor(what, key string, want func(api.Issue) bool) api.Issue {
	r.t.Helper()
	var last api.State
	held := false
	defer func() {
		if !held {
			issue, ok := last.Issues[key]
			r.t.Logf("%s as last seen (in the state %v): %+v; admission.waiting %v", key, ok, issue, last.Admission.Waiting)
		}
	}()
	testwait.Eventually(r.t, what, func() bool {
		last = r.state()
		issue, ok := last.Issues[key]
		return ok && want(issue)
	})
	held = true
	return last.Issues[key]
}

func (r *subArchitectLive) startsWithItsArchitect(key string) api.Issue {
	r.t.Helper()
	got := r.waitFor(key+" working on a slot of its own with its own architect's claim", key, admittedChild)
	if got.Tree != r.tree {
		r.t.Fatalf("the state shows %s in the tree of %s, want %s", key, got.Tree, r.tree)
	}
	architect := r.token(key, claim.RoleArchitect)
	launch := r.launchSince(architect, 0)
	if launch.Issue != key || launch.Tree != r.tree || launch.Role != claim.RoleArchitect {
		r.t.Fatalf("the fake runtime was asked to launch %s on issue %s in the tree of %s as %s, want issue %s in the tree of %s as %s",
			architect, launch.Issue, launch.Tree, launch.Role, key, r.tree, claim.RoleArchitect)
	}
	r.note("read back: GET /legion/v1/state shows %s in %s at generation %d in the tree of %s on admission slot %d with architect %s; the fake runtime was asked to launch %s on issue %s in the tree of %s as %s",
		key, got.Phase, got.Generation, got.Tree, got.Slot.Index, got.Architect.State, architect, launch.Issue, launch.Tree, launch.Role)
	return got
}

func admittedChild(issue api.Issue) bool {
	return issue.Phase == phase.Admitted && issue.Status == "in_progress" && issue.Architect != nil && issue.Slot != nil
}

func (r *subArchitectLive) told(key string) []record.Notice {
	r.t.Helper()
	var notices []record.Notice
	for _, published := range r.notices.acceptedOn(notify.RoleTopicPrefix + string(r.token(key, claim.RoleArchitect))) {
		var notice record.Notice
		if err := json.Unmarshal([]byte(published.Payload), &notice); err != nil {
			r.t.Fatalf("decode the notice payload %q: %v", published.Payload, err)
		}
		notices = append(notices, notice)
	}
	return notices
}

func (r *subArchitectLive) waitTold(key, what string, want func(record.Notice) bool) record.Notice {
	r.t.Helper()
	var found record.Notice
	testwait.Eventually(r.t, what+" on "+key+"'s architect topic", func() bool {
		at := slices.IndexFunc(r.told(key), want)
		if at < 0 {
			return false
		}
		found = r.told(key)[at]
		return true
	})
	return found
}

func (r *subArchitectLive) waitCatchUp(key string, launch uint64) record.Notice {
	r.t.Helper()
	return r.waitTold(key, fmt.Sprintf("the catch-up of launch %d", launch), func(n record.Notice) bool {
		return n.Kind == "catch-up" && n.CatchUp != nil && n.CatchUp.Launch == launch
	})
}

func (r *subArchitectLive) catchUpNames(key string, told record.Notice, want ...string) record.Notice {
	r.t.Helper()
	keys := make([]string, 0, len(told.CatchUp.Issues))
	for _, listed := range told.CatchUp.Issues {
		keys = append(keys, listed.Key)
	}
	generation := r.issue(key).Generation
	if !slices.Equal(keys, want) || told.CatchUp.Generation != generation || len(told.CatchUp.Gates) != 0 {
		r.t.Fatalf("%s's architect was told a catch-up of %v at generation %d with gates %+v, want %v at %s's generation %d and no gate",
			key, keys, told.CatchUp.Generation, told.CatchUp.Gates, want, key, generation)
	}
	reason, _, _ := strings.Cut(told.Reason, ";")
	r.note("read back: a catch-up on %s's architect topic, launch %d, generation %d, no gate, issues %v — %s",
		key, told.CatchUp.Launch, told.CatchUp.Generation, keys, reason)
	return told
}

func (r *subArchitectLive) catchUpOnItsOwnTopicAlone(key string) {
	r.t.Helper()
	own := notify.RoleTopicPrefix + string(r.token(key, claim.RoleArchitect))
	r.notices.mu.Lock()
	accepted := slices.Clone(r.notices.accepted)
	r.notices.mu.Unlock()
	for _, published := range accepted {
		var notice record.Notice
		if err := json.Unmarshal([]byte(published.Payload), &notice); err != nil || notice.Kind != "catch-up" || notice.CatchUp == nil ||
			len(notice.CatchUp.Issues) == 0 || notice.CatchUp.Issues[0].Key != key {
			continue
		}
		if published.Topic != own {
			r.t.Fatalf("a catch-up of %s was published to %s, want it on %s alone", key, published.Topic, own)
		}
	}
	r.note("read back: no topic but %s holds a catch-up of %s", own, key)
}

func (r *subArchitectLive) loggedPublish(kind, issue string, architect claim.Token) loggedRecord {
	r.t.Helper()
	var line *loggedRecord
	testwait.Eventually(r.t, fmt.Sprintf("the daemon's line for the %s of %s published to %s", kind, issue, architect), func() bool {
		matched := r.logged.matching(func(kept loggedRecord) bool {
			return kept.Message == "outbox notice published" && fmt.Sprint(kept.Attrs["kind"]) == kind &&
				fmt.Sprint(kept.Attrs["issue"]) == issue && fmt.Sprint(kept.Attrs["architect"]) == string(architect)
		})
		if len(matched) == 0 {
			return false
		}
		line = &matched[0]
		return true
	})
	fields := []string{}
	for _, name := range []string{"row", "kind", "issue", "architect", "generation", "launch", "issues"} {
		if value, ok := line.Attrs[name]; ok {
			fields = append(fields, fmt.Sprintf("%s=%v", name, value))
		}
	}
	r.note("read back: the daemon logged %q %s", line.Message, strings.Join(fields, " "))
	return *line
}

func (r *subArchitectLive) waitProcessedEvent(eventID string) {
	r.t.Helper()
	testwait.Eventually(r.t, "the daemon's processed_events row for "+eventID, func() bool {
		var taken bool
		if err := r.st.Pool().QueryRow(context.Background(),
			"select exists(select 1 from processed_events where event_id = $1)", eventID).Scan(&taken); err != nil {
			r.t.Fatalf("read the processed event %s: %v", eventID, err)
		}
		return taken
	})
}

func (r *subArchitectLive) placeChild(key, parent string, blockers []string) {
	r.t.Helper()
	r.board.place(key, "triage", parent, true)
	r.board.feed(key, 1)
	r.board.block(key, blockers)
	if key != r.child {
		r.dispatch.selectPlan(key)
	}
}

func (r *subArchitectLive) sessionWrite(by *subArchitectSession, key, status string) int64 {
	r.t.Helper()
	r.board.mu.Lock()
	issue := r.board.issues[key]
	r.board.mu.Unlock()
	if issue.parent != by.issue || status == "backlog" && !slices.Contains(liveInFlight, issue.status) ||
		status == "todo" && issue.status != "triage" && issue.status != "backlog" {
		r.t.Fatalf("%s's architect cannot move %s from %s to %s in this fixture", by.issue, key, issue.status, status)
	}
	var role string
	if status == "backlog" {
		role = "managing_parent"
	}
	return r.publishIssueBy(map[string]any{"kind": "session", "id": by.session, "proven": true}, key, status, role)
}

func (r *subArchitectLive) personWrite(key, status string) int64 {
	r.t.Helper()
	return r.publishIssueBy(map[string]any{"kind": "user", "id": "operator"}, key, status, "")
}

func (r *subArchitectLive) publishIssueBy(actor map[string]any, key, status, role string) int64 {
	r.t.Helper()
	b := r.board
	b.mu.Lock()
	issue := b.issues[key]
	issue.status = status
	b.issues[key] = issue
	kind := "issue.updated"
	if status == "done" {
		kind = "issue.closed"
	}
	b.appendEvent(key, kind, actor, func() map[string]any {
		payload := b.issueBody(key)
		payload["changed"] = []string{"status"}
		if role != "" {
			payload["status_role"] = role
		}
		return payload
	})
	id, raw := b.numbered, b.events[key][b.numbered]
	b.mu.Unlock()
	if len(raw) == 0 {
		r.t.Fatalf("Dispatch did not log %s moving to %s", key, status)
	}
	subject := "notifications.dispatch.issue." + key + "." + kind
	r.publishDispatchEvent(subject, dispatchEnvelope(subject, id, raw))
	return id
}

func (r *subArchitectLive) publishBlockerWake(key string, closeID int64) {
	r.t.Helper()
	kind := report.TaskDependencyChangedEvent
	payload, err := json.Marshal(report.TaskDependencyWake{ID: closeID, IssueKey: key, Project: r.cfg.Project, Type: kind})
	if err != nil {
		r.t.Fatal(err)
	}
	subject := "notifications.dispatch.issue." + r.cfg.Project + "." + key + "." + kind
	envelope := dispatchEnvelope(subject, closeID, payload)
	envelope["dedupe_key"] = fmt.Sprintf("dispatch-%d:dependency:%s", closeID, key)
	r.publishDispatchEvent(subject, envelope)
}

func (r *subArchitectLive) publishDispatchEvent(subject string, envelope map[string]any) {
	r.t.Helper()
	raw, err := json.Marshal(envelope)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.js.Publish(testwait.Context(r.t), subject, raw); err != nil {
		r.t.Fatalf("publish %s: %v", subject, err)
	}
}

func (r *subArchitectLive) register(issue string, role claim.Role, session string, since int) *subArchitectSession {
	t := r.t
	t.Helper()
	token := r.token(issue, role)
	launch := r.launchSince(token, since)
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	c := &subArchitectSession{r: r, token: token, issue: issue, session: session, launch: launch.Generation, sh: dialShim(t, address, launch.BootToken)}
	r.waitClaim(token, "with its shim connected", func(held api.OperatorClaim) bool {
		return claimHeldIn(held, supervise.StateShimConnected, func() supervise.ClaimState { return storedClaimState(t, r.st.Pool(), token) })
	})
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
		AgentID: session, PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register %s = %d %s, want 200", token, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration of %s: %v", token, err)
	}
	c.sh.serve(c.serve)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: session, Secret: registered.Secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready %s = %d %s, want 204", token, status, body)
	}
	return c
}

type subArchitectSession struct {
	r       *subArchitectLive
	token   claim.Token
	issue   string
	session string
	launch  uint64
	sh      *shim
	writing sync.Mutex
	mu      sync.Mutex
	turn    bool
	prompts []shimwire.Prompt
}

func (c *subArchitectSession) serve() {
	reader := c.sh.lines
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			continue
		}
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			if !c.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true}) {
				return
			}
		case shimwire.GetState:
			c.mu.Lock()
			streaming := c.turn
			c.mu.Unlock()
			data, _ := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
			if !c.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data}) {
				return
			}
		case shimwire.Prompt:
			if !c.send(shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Success: true}) {
				return
			}
			if !c.send(shimwire.AgentStart{DeliveryID: f.DeliveryID}) {
				return
			}
			c.mu.Lock()
			c.turn = true
			c.prompts = append(c.prompts, f)
			c.mu.Unlock()
		}
	}
}

func (c *subArchitectSession) end() {
	_ = c.sh.conn.Close()
}

func (c *subArchitectSession) send(frame shimwire.Frame) bool {
	c.writing.Lock()
	defer c.writing.Unlock()
	return c.sh.writer.WriteFrame(frame) == nil
}

func (c *subArchitectSession) awaitPrompt(n int) shimwire.Prompt {
	c.r.t.Helper()
	var prompt shimwire.Prompt
	testwait.Eventually(c.r.t, fmt.Sprintf("prompt %d of %s", n, c.token), func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		if len(c.prompts) < n {
			return false
		}
		prompt = c.prompts[n-1]
		return true
	})
	return prompt
}

func (c *subArchitectSession) awaitPlanningTask() shimwire.Prompt {
	t := c.r.t
	t.Helper()
	prompt := c.awaitPrompt(1)
	if (supervise.Delivery{ID: prompt.DeliveryID}).Relaunch() {
		c.mu.Lock()
		c.turn = false
		c.mu.Unlock()
		if !c.send(shimwire.AgentEnd{}) || !c.send(shimwire.PromptResult{ID: prompt.ID, AgentInvoked: true, Status: shimwire.PromptStatusCompleted}) {
			t.Fatalf("finish the recovery prompt for %s", c.token)
		}
		prompt = c.awaitPrompt(2)
	}
	if launch := prompt.TaskLaunch; launch == nil || launch.Issue != c.issue || launch.Task != subArchitectPlanKey || launch.Attempt != subArchitectPlanRun {
		t.Fatalf("%s received task launch %+v, want the selected planning task %s in run %s", c.token, launch, subArchitectPlanKey, subArchitectPlanRun)
	}
	return prompt
}

type subArchitectDispatch struct {
	board           *liveDispatch
	plannerIssue    string
	plannerTake     dispatch.TaskTake
	plannerLaunches map[string]subArchitectPlannerLaunch
}

type subArchitectPlannerLaunch struct {
	binding report.Binding
	retired bool
}

func (d *subArchitectDispatch) selectPlan(key string, children ...string) {
	tasks := make([]any, 0, len(children)+1)
	if key == d.plannerIssue {
		tasks = append(tasks, map[string]any{
			"id": subArchitectPlanTask, "block_id": subArchitectPlanKey, "role": "planner", "agent": "planner",
			"type": "planning", "needs": []string{}, "merges": false,
		})
	} else if len(children) == 0 {
		tasks = append(tasks, map[string]any{
			"id": subArchitectPlanTask, "role": "planner", "type": "planning", "needs": []string{}, "merges": false,
		})
	}
	for i, child := range children {
		tasks = append(tasks, map[string]any{
			"id": fmt.Sprintf("child-%d", i+1), "block_id": uuid.NewString(), "child_issue": child,
			"role": "implementer", "type": "implementation", "needs": []string{}, "merges": false,
		})
	}
	id := uuid.NewString()
	d.board.mu.Lock()
	defer d.board.mu.Unlock()
	d.board.plans[id] = map[string]any{"id": id, "issue": key, "generation": 1, "source": "owner", "tasks": tasks,
		"plan_document": map[string]any{"artifact_id": uuid.NewString(), "version": 1},
	}
}

func (d *subArchitectDispatch) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if !d.servePlanner(w, req) {
		d.board.ServeHTTP(w, req)
	}
}

func (d *subArchitectDispatch) servePlanner(w http.ResponseWriter, req *http.Request) bool {
	issue := d.plannerIssue
	path := "/api/v2/issues/" + issue
	launchPrefix := path + "/runs/" + subArchitectPlanRun + "/launches/"
	b := d.board
	b.mu.Lock()
	defer b.mu.Unlock()
	requestPath := req.URL.Path
	placement := report.Placement{Workspace: "issue", PlaceKey: issue, Repository: liveRepo, Revision: subArchitectHead}
	var answer any
	switch {
	case req.Method == http.MethodGet && req.URL.Path == path+"/workflow" && b.issues[issue].status == "in_progress":
		snapshot, _ := b.workflowLocked(issue)
		revision := b.lastSeq(issue)
		slot := dispatch.WorkflowTaskSlot{ID: subArchitectPlanTask, Key: subArchitectPlanKey, Role: "planner", ReadinessRevision: revision}
		if d.plannerTake.TeamRun == "" {
			slot.Ready = true
		} else {
			slot.TeamRun, slot.Attempt, slot.LaunchReady = d.plannerTake.TeamRun, subArchitectPlanRun, true
			launches := make([]dispatch.WorkflowLaunch, 0, len(d.plannerLaunches))
			for number := 1; number <= len(d.plannerLaunches); number++ {
				launch := d.plannerLaunches[fmt.Sprintf("%s%d", launchPrefix, number)]
				launches = append(launches, dispatch.WorkflowLaunch{
					Number: uint64(number), Session: launch.binding.Session, Retired: launch.retired, Agent: launch.binding.AgentKey,
					Placement: &placement, BindingID: launch.binding.BindingID, ReportWriteRoute: report.DurableWriteRoute,
				})
			}
			snapshot["attempts"] = []dispatch.WorkflowAttempt{{
				ID: subArchitectPlanRun, Task: slot.ID, TaskKey: slot.Key, TeamRun: slot.TeamRun, TeamProject: b.project,
				PlanID: b.newestPlanLocked(issue)["id"].(string), Current: true,
				Launches: launches,
				Definition: dispatch.WorkflowTask{
					ID: slot.ID, BlockID: slot.Key, Role: slot.Role, Agent: "planner", Type: "planning", Needs: []string{}, Merges: new(false),
				},
			}}
		}
		snapshot["tasks"] = []dispatch.WorkflowTaskSlot{slot}
		answer = snapshot
	case req.Method == http.MethodPost && req.URL.Path == path+"/tasks/"+subArchitectPlanKey+"/take":
		var take dispatch.TaskTake
		if err := json.NewDecoder(req.Body).Decode(&take); err != nil || take.TeamRun == "" || take.RequestID == "" ||
			b.issues[issue].status != "in_progress" {
			b.t.Errorf("take the planning task of %s: %+v, decode error %v", issue, take, err)
			w.WriteHeader(http.StatusBadRequest)
			return true
		}
		if d.plannerTake.TeamRun == "" {
			if take.ReadinessRevision != b.lastSeq(issue) {
				answerRefusal(w, http.StatusConflict, "ISSUE_CHANGED", "the planning task changed")
				return true
			}
			d.plannerTake = take
			b.appendEvent(issue, report.TaskChangedEvent, dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(issue)}, func() map[string]any {
				return map[string]any{"task": subArchitectPlanKey}
			})
		}
		if take.TeamRun != d.plannerTake.TeamRun || take.RequestID != d.plannerTake.RequestID {
			answerRefusal(w, http.StatusConflict, "ISSUE_CHANGED", "another team took the planning task")
			return true
		}
		answer = dispatch.TaskGrant{Task: subArchitectPlanKey, Attempt: subArchitectPlanRun, TeamRun: take.TeamRun}
	case req.Method == http.MethodPut && strings.HasPrefix(requestPath, launchPrefix) && strings.HasSuffix(requestPath, "/execution"):
		launch, bound := d.plannerLaunches[strings.TrimSuffix(requestPath, "/execution")]
		var execution report.LaunchExecution
		if err := json.NewDecoder(req.Body).Decode(&execution); err != nil || !bound ||
			execution.TeamRun != launch.binding.TeamRun || execution.BindingID != launch.binding.BindingID {
			b.t.Errorf("report the execution of the planning launch %s of %s: %+v (bound %t, binding %+v), decode error %v",
				requestPath, issue, execution, bound, launch.binding, err)
			w.WriteHeader(http.StatusBadRequest)
			return true
		}
		if execution.ScopeEnd == nil {
			w.WriteHeader(http.StatusNoContent)
			return true
		}
		answer = report.LaunchExecutionReceipt{ScopeEnd: execution.ScopeEnd}
	case req.Method == http.MethodPut && strings.HasPrefix(requestPath, launchPrefix):
		number, unnumbered := strconv.ParseUint(strings.TrimPrefix(requestPath, launchPrefix), 10, 64)
		var binding report.Binding
		if err := json.NewDecoder(req.Body).Decode(&binding); err != nil || unnumbered != nil || number == 0 || binding.TeamRun == "" ||
			binding.TeamRun != d.plannerTake.TeamRun || binding.BindingID == "" || binding.Repository != liveRepo ||
			binding.ReadinessRevision != b.lastSeq(issue) || binding.Revision != "" && binding.Revision != subArchitectHead ||
			req.URL.Query().Get("report_write_route") != report.DurableWriteRoute {
			b.t.Errorf("confirm the planning launch %s of %s: %+v, decode error %v", requestPath, issue, binding, errors.Join(err, unnumbered))
			w.WriteHeader(http.StatusBadRequest)
			return true
		}
		latest := uint64(len(d.plannerLaunches))
		held := d.plannerLaunches[fmt.Sprintf("%s%d", launchPrefix, latest)]
		next := number == latest+1 && (latest == 0 || held.retired)
		current := number == latest && !held.retired && held.binding.BindingID == binding.BindingID
		if number > latest && !next {
			b.t.Errorf("confirm the planning launch %d of %s while Dispatch holds launch %d (retired %t): Dispatch binds a new launch only as the next number after a retired one",
				number, issue, latest, held.retired)
		}
		if !next && !current {
			answerRefusal(w, http.StatusConflict, "RUN_REPORT_CONFLICT", "the planning launch is not current")
			return true
		}
		d.plannerLaunches[requestPath] = subArchitectPlannerLaunch{binding: binding}
		answer = report.Confirmation{ReportWriteRoute: report.DurableWriteRoute, Placement: &placement}
	case req.Method == http.MethodGet && strings.HasPrefix(requestPath, launchPrefix):
		launch, ok := d.plannerLaunches[requestPath]
		answer = map[string]bool{"eligible": ok && !launch.retired && launch.binding.Session != "" &&
			b.issues[issue].status == "in_progress" && req.URL.Query().Get("task") == subArchitectPlanKey &&
			req.Header.Get("X-Dispatch-Task-Session") == launch.binding.Session &&
			req.Header.Get("X-Dispatch-Task-Team") == launch.binding.TeamRun &&
			req.Header.Get("X-Dispatch-Task-Binding") == launch.binding.BindingID}
	case req.Method == http.MethodDelete && strings.HasPrefix(requestPath, launchPrefix):
		launch, ok := d.plannerLaunches[requestPath]
		if !ok {
			answerRefusal(w, http.StatusNotFound, "RUN_NOT_FOUND", "the planning launch does not exist")
			return true
		}
		launch.retired = true
		d.plannerLaunches[requestPath] = launch
		answer = report.Retirement{Retired: true}
	default:
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(answer); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the planning task response for %s: %v", issue, err)
	}
	return true
}

type subArchitectRuntime struct {
	*fake.Runtime
	mu       sync.Mutex
	refusals map[claim.Token]*resumeRefusal
}

type resumeRefusal struct {
	err     error
	armed   bool
	refused int
}

var _ runtime.Runtime = (*subArchitectRuntime)(nil)

func (r *subArchitectRuntime) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	r.mu.Lock()
	refusal := r.refusals[spec.Claim]
	if refusal != nil && refusal.armed {
		refusal.refused++
		r.mu.Unlock()
		return runtime.Locator{}, refusal.err
	}
	r.mu.Unlock()
	return r.Runtime.Resume(ctx, prev, spec)
}

func (r *subArchitectRuntime) refuseResumes(token claim.Token, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refusals[token] = &resumeRefusal{err: err, armed: true}
}

func (r *subArchitectRuntime) allowResumes(token claim.Token) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if refusal := r.refusals[token]; refusal != nil {
		refusal.armed = false
	}
}

func (r *subArchitectRuntime) refused(token claim.Token) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if refusal := r.refusals[token]; refusal != nil {
		return refusal.refused
	}
	return 0
}
