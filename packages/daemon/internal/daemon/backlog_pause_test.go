package daemon

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planmodel "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// pausedChild is the rig's child started (startedChild), each worker its phase launched booted
// and given its task, then moved to backlog by a person (childToBacklog), with each worker's turn
// ended and the rows that waited for its stops run again: where the save succeeds, the close of
// its pod then gives its slot back.
func pausedChild(t *testing.T, rig *childArchitectRig) (before record.Issue, architect supervise.Claim) {
	t.Helper()
	before, architect = startedChild(t, rig)
	var workers []*supervise.Machine
	for _, role := range []claim.Role{claim.RolePlanner, claim.RoleImplementer} {
		if m, found := rig.sup.Machine(mustClaimToken(t, doorChild, role)); found && m.Claim().State == supervise.StateLaunching {
			workers = append(workers, rig.boot(doorChild, role, "ses-child-"+string(role)))
		}
	}
	rig.drain()
	childToBacklog(rig)
	for _, worker := range workers {
		handleAll(t, worker, supervise.StreamTurnEnd{Claim: worker.Claim().Token})
	}
	if _, err := rig.pool.Exec(rig.ctx, `update outbox set next_at = now() where issue = $1`, doorChild); err != nil {
		t.Fatal(err)
	}
	rig.drain()
	return before, architect
}

// startedChild is the rig's child released and its architect booted on ses-child-architect.
func startedChild(t *testing.T, rig *childArchitectRig) (before record.Issue, architect supervise.Claim) {
	t.Helper()
	rig.written("release", childAt("todo", 2))
	rig.drain()
	machine := rig.boot(doorChild, claim.RoleArchitect, "ses-child-architect")
	rig.drain()
	return *readIssue(t, rig.pool, doorChild), machine.Claim()
}

// childToBacklog is a person's move of the rig's child to backlog, with the outbox run once the
// move applied.
func childToBacklog(rig *childArchitectRig) {
	rig.t.Helper()
	rig.dispatch.issue = childAt("backlog", 3)
	rig.apply("person-backlog", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated",
		Status: "backlog", Title: doorChild, Parent: doorRoot, Rank: "V"})
	rig.drain()
}

func calls(rig *childArchitectRig, method string) int {
	return len(slices.DeleteFunc(rig.rt.Calls(), func(c fake.Call) bool { return c.Method != method }))
}

// podEndingRuntime is the rig's runtime with a Kubernetes runtime's issue close: it asks the
// store under its pod lock and records each issue whose pod the store let it end.
type podEndingRuntime struct {
	*fake.Runtime
	mu         sync.Mutex
	ended      []string
	gone, kept bool
}

func (r *podEndingRuntime) SuspendIssue(ctx context.Context, issue, _ string, authorize func(context.Context) (bool, error)) error {
	act, err := authorize(ctx)
	if err == nil && act {
		r.mu.Lock()
		r.ended = append(r.ended, issue)
		r.mu.Unlock()
	}
	return err
}

func (r *podEndingRuntime) endedPods() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.ended)
}

// IssuePod answers, as a Kubernetes runtime does, no pod for an issue once gone is set, and
// otherwise that it cannot say.
func (r *podEndingRuntime) IssuePod(string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return "", r.gone
}

// IssueKeepsVolume answers kept, as a runtime whose issue's Sandbox keeps its volume across its
// pods does.
func (r *podEndingRuntime) IssueKeepsVolume(string, time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.kept
}

// (a) A child in its run moved to backlog by a person is paused, not taken out: its generation,
// phase and claims stay, and the move is a person saying stop now (row 30 of the 2026-12-15
// design, option (a) by Main's ruling of 2026-12-17): every running turn is cut off at once — a
// move to backlog freezes every writer of its issue (RequestEnd.CutsTurn) — its agents' sessions
// end with their sessions kept, its pod goes and its slot is given back. Nothing is saved: every
// turn's end pushes, so what the cut turn had not pushed is the most a backlog move loses.
func TestABacklogMoveCutsTheTurnsEndsTheSessionsAndGivesBackItsSlot(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	pods := &podEndingRuntime{Runtime: rig.rt}
	rig.sup.deps.Runtime = pods
	before, architect := startedChild(t, rig)
	planner := rig.boot(doorChild, claim.RolePlanner, "ses-child-planner")
	rig.drain()
	working := planner.Claim()
	handleAll(t, planner, supervise.StreamTurnStart{Claim: working.Token})
	const waiting = "LEGION-8"
	for _, key := range []string{"LEGION-5", "LEGION-6"} {
		rig.put(rig.member(key, doorRoot, phase.Implementing, "in_progress", "T"))
		if _, err := rig.pool.Exec(rig.ctx, `insert into slots (issue, index, admitted_at) select $1, coalesce(max(index), -1) + 1, now() from slots`, key); err != nil {
			t.Fatalf("give %s its working slot: %v", key, err)
		}
		rig.apply("busy-"+key, intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
			Status: "in_progress", Title: key, Parent: doorRoot, Rank: "T"})
	}
	rig.apply("waiting-child", intake.DispatchIssue{Key: waiting, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated",
		Status: "todo", Title: waiting, Parent: doorRoot, Rank: "W"})
	rig.drain()
	var line []record.LineEntry
	var slots []record.Slot
	var rankCurrent bool
	var mirrored bool
	var waitingOn []string
	if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		issues, err := rig.records.Issues(ctx, tx)
		if err != nil {
			return err
		}
		slots, err = rig.records.Slots(ctx, tx)
		if err != nil {
			return err
		}
		facts, err := record.ReadLineFacts(ctx, tx, rig.records, "LEGION", issues, nil)
		if err != nil {
			return err
		}
		rows, judged, ordered, _, err := blockers.JudgeLine(ctx, tx, rig.records, "LEGION", issues, slots, facts, nil, time.Now())
		if err != nil {
			return err
		}
		line, rankCurrent = ordered, judged.RankCurrent
		row, found := rows[waiting]
		mirrored = found && row.Status == "todo"
		for _, entry := range line {
			if entry.Issue.Key == waiting {
				waitingOn = blockers.LineWaitsOn(rows, entry)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("read the admission line: %v", err)
	}
	if len(slots) != 3 || !slotHeld(t, rig.pool, doorChild) || slotHeld(t, rig.pool, waiting) || !rankCurrent || !mirrored ||
		len(waitingOn) != 0 || !slices.ContainsFunc(line, func(entry record.LineEntry) bool {
		return entry.Issue.Key == waiting && entry.Kind == record.LineFirstPhase
	}) {
		t.Fatalf("before the backlog, slots = %+v, line = %+v, rank current = %t, mirrored todo = %t, blockers = %v; want the child holding one of three slots and %s waiting without one", slots, line, rankCurrent, mirrored, waitingOn, waiting)
	}
	childToBacklog(rig)
	// The phase task the cut turn held is retired with the session's end, so the start that
	// brings the child back hands over its step's task; the record keeps the turn it cut off.
	if cut := rig.machine(doorChild, claim.RolePlanner).Claim(); !cut.EndedWork.Turn || cut.Pending != nil {
		t.Fatalf("the planner after the backlog = %+v, want its running turn recorded cut off and its phase task retired", cut)
	}

	got := readIssue(t, rig.pool, doorChild)
	if got.Phase != before.Phase || got.Generation != before.Generation || got.Status != record.BacklogStatus || got.Backlog == nil {
		t.Fatalf("the child after the backlog = %s at generation %d, %s, pause %+v; want %s at %d in backlog, paused",
			got.Phase, got.Generation, got.Status, got.Backlog, before.Phase, before.Generation)
	}
	for _, agent := range []supervise.Claim{architect, working} {
		stopped := rig.machine(doorChild, agent.Role).Claim()
		if stopped.State != supervise.StateQueued || stopped.Session != agent.Session {
			t.Fatalf("the child's %s after the backlog = %+v, want its session ended and kept (%s) and the claim queued", agent.Role, stopped, agent.Session)
		}
	}
	if ended := pods.endedPods(); !slices.Equal(ended, []string{doorChild}) {
		t.Fatalf("the pods ended = %v, want the paused child's alone", ended)
	}
	if !slotHeld(t, rig.pool, waiting) {
		t.Fatalf("%s did not receive the slot returned by the paused child's close", waiting)
	}
	if slotHeld(t, rig.pool, doorChild) {
		t.Fatal("the paused child still holds its admission slot after its save")
	}
	for _, key := range []string{"LEGION-5", "LEGION-6"} {
		if !slotHeld(t, rig.pool, key) {
			t.Fatalf("the working issue %s lost its slot before %s was promoted", key, waiting)
		}
	}
}

// A second pause at the same generation as the first — the todo resumed the child, and a person
// moved it to backlog again — gives its slot back too, and ends the sessions the todo resumed.
func TestASecondPauseAtTheSameGenerationGivesItsSlotBack(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	before, _ := pausedChild(t, rig)
	if slotHeld(t, rig.pool, doorChild) {
		t.Fatal("the first pause did not give back its slot")
	}
	rig.dispatch.issue = childAt("todo", 4)
	rig.apply("person-todo", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated",
		Status: "todo", Title: doorChild, Parent: doorRoot, Rank: "V"})
	rig.drain()
	if got := readIssue(t, rig.pool, doorChild); got.Backlog != nil || got.Generation != before.Generation || !slotHeld(t, rig.pool, doorChild) {
		t.Fatalf("the child after its todo = pause %+v, generation %d, slot held %t; want it resumed at generation %d on a slot", got.Backlog, got.Generation, slotHeld(t, rig.pool, doorChild), before.Generation)
	}
	var resumed []*supervise.Machine
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RolePlanner, claim.RoleImplementer} {
		if m, found := rig.sup.Machine(mustClaimToken(t, doorChild, role)); found && m.Claim().State == supervise.StateLaunching {
			resumed = append(resumed, rig.boot(doorChild, role, "ses-child-"+string(role)))
		}
	}
	rig.drain()

	rig.dispatch.issue = childAt("backlog", 5)
	rig.apply("person-backlog-again", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 5, Type: "issue.updated",
		Status: "backlog", Title: doorChild, Parent: doorRoot, Rank: "V"})
	rig.drain()

	if got := readIssue(t, rig.pool, doorChild); got.Backlog == nil || slotHeld(t, rig.pool, doorChild) {
		t.Fatalf("the child after its second pause = pause %+v, slot held %t; want it paused with its slot given back", got.Backlog, slotHeld(t, rig.pool, doorChild))
	}
	for _, m := range resumed {
		if c := m.Claim(); c.State != supervise.StateQueued {
			t.Fatalf("the child's %s after its second pause is %s, want its session ended", c.Role, c.State)
		}
	}
}

// A todo can wait for Dispatch's rank decision before admission promotes it. The pending close
// must survive that interval: another backlog can arrive first, and then that same close must
// release the pod and the slot.
func TestBacklogAgainBeforeHeldTodoPromotionStillClosesPod(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	pods := &podEndingRuntime{Runtime: rig.rt}
	rig.sup.deps.Runtime = pods
	startedChild(t, rig)
	planner := rig.boot(doorChild, claim.RolePlanner, "ses-child-planner")
	rig.drain()
	handleAll(t, planner, supervise.StreamTurnStart{Claim: planner.Claim().Token})
	// The move is applied and its admission pass settled, but the outbox has not run its rows yet,
	// so the pod's close is still pending when the todo comes.
	rig.dispatch.issue = childAt("backlog", 3)
	rig.apply("person-backlog", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated",
		Status: "backlog", Title: doorChild, Parent: doorRoot, Rank: "V"})
	settleOwedPasses(t, rig.pool, rig.handlers...)
	if got := readIssue(t, rig.pool, doorChild); got.Backlog == nil || slotHeld(t, rig.pool, doorChild) {
		t.Fatalf("after the backlog: pause %+v, slot held %t; want a pause that gave its slot back", got.Backlog, slotHeld(t, rig.pool, doorChild))
	}
	var closeID int64
	if err := rig.pool.QueryRow(rig.ctx, `select id from outbox where issue = $1 and kind = $2`, doorChild, string(record.OutboxKindIssueSuspend)).Scan(&closeID); err != nil {
		t.Fatalf("read the pending close: %v", err)
	}
	admission := rig.handlers[2].(*admit.Admission)
	// The todo changes the returned line, so admission asks Dispatch for a new rank decision.
	// Do not answer that ask until after the close has had a chance to run.
	rig.dispatch.issue = childAt("todo", 4)
	result, err := intake.ApplyFact(rig.ctx, rig.pool, "test", "held-todo", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated",
		Status: "todo", Title: doorChild, Parent: doorRoot, Rank: "V"}, rig.handlers...)
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply the todo = %+v, %v; want it accepted", result.Refusal, err)
	}
	settleOwedPasses(t, rig.pool, rig.handlers...)
	ask, asked := admission.TakeRankAsk()
	if !asked || !slices.Contains(ask.Returned, doorChild) {
		got := readIssue(t, rig.pool, doorChild)
		t.Fatalf("rank ask after the todo = %+v, asked %t, child %+v; want Dispatch asked to rank the returning child", ask, asked, got)
	}
	handleAll(t, planner, supervise.StreamTurnEnd{Claim: planner.Claim().Token})
	if _, err := rig.pool.Exec(rig.ctx, `update outbox set next_at = now() where issue = $1`, doorChild); err != nil {
		t.Fatal(err)
	}
	settleOwedPasses(t, rig.pool, rig.handlers...)
	for range 3 {
		if err := rig.runner.RunOnce(rig.ctx); err != nil {
			t.Fatalf("run the outbox while the rank read waits: %v", err)
		}
		for _, m := range rig.sup.supervised() {
			m.Wait()
		}
	}
	if got := readIssue(t, rig.pool, doorChild); got.Status != "todo" || got.Backlog == nil || slotHeld(t, rig.pool, doorChild) {
		t.Fatalf("held todo: status %s, pause %+v, slot held %t; want the pause waiting in the line with no slot", got.Status, got.Backlog, slotHeld(t, rig.pool, doorChild))
	}
	var waited string
	if err := rig.pool.QueryRow(rig.ctx, `select coalesce(last_error, '') from outbox where id = $1`, closeID).Scan(&waited); err != nil || !strings.Contains(waited, "waits for its todo to resume it") {
		t.Errorf("close %d after the todo: last error %q, %v; want it pending on the todo", closeID, waited, err)
	}
	rig.dispatch.issue = childAt("backlog", 5)
	rig.apply("backlog-again-before-promotion", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 5, Type: "issue.updated",
		Status: "backlog", Title: doorChild, Parent: doorRoot, Rank: "V"})
	var closes []int64
	if err := rig.pool.QueryRow(rig.ctx, `select coalesce(array_agg(id), '{}') from outbox where issue = $1 and kind = $2`, doorChild, string(record.OutboxKindIssueSuspend)).Scan(&closes); err != nil || !slices.Equal(closes, []int64{closeID}) {
		t.Errorf("closes after the second backlog = %v, %v; want only the original close %d", closes, err, closeID)
	}
	if _, err := rig.pool.Exec(rig.ctx, `update outbox set next_at = now() where issue = $1`, doorChild); err != nil {
		t.Fatal(err)
	}
	// One pass can run the original close, but not a new row that this pass enqueues.
	if err := rig.runner.RunOnce(rig.ctx); err != nil {
		t.Fatalf("run the original close after the second backlog: %v", err)
	}
	for _, m := range rig.sup.supervised() {
		m.Wait()
	}
	settleOwedPasses(t, rig.pool, rig.handlers...)
	var stillPending bool
	if err := rig.pool.QueryRow(rig.ctx, `select exists(select 1 from outbox where id = $1)`, closeID).Scan(&stillPending); err != nil || stillPending {
		t.Errorf("original close %d after its pass: pending %t, %v; want it finished", closeID, stillPending, err)
	}
	if ended := pods.endedPods(); !slices.Equal(ended, []string{doorChild}) || slotHeld(t, rig.pool, doorChild) {
		t.Fatalf("after the second backlog: pods ended %v, slot held %t; want the pod closed and the slot returned", ended, slotHeld(t, rig.pool, doorChild))
	}
}

// A production check's look of an issue a backlog stopped waits for the pause to end rather than
// launching its checker in a pod the pause gave back: no promotion queues a look again.
func TestALookOfAPausedIssueWaitsForThePauseToEnd(t *testing.T) {
	t.Parallel()
	pool, records, root := isolatedOutboxPool(t), record.NewStore(), checkRoot()
	putOutboxIssue(t, pool, records, root)
	check := openCheck(root, "first")
	check.Generation = root.Generation
	putProductionCheck(t, pool, records, check)
	if _, err := pool.Exec(t.Context(), `update issues set backlog_paused_at = now() where key = $1`, root.Key); err != nil {
		t.Fatal(err)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	queuedImplementer(t, sup, root)
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		handlers: []intake.Handler{&outboxFactHandler{}}, log: quietLogger(), now: time.Now}
	look := mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: check.Role, Generation: root.Generation,
		CheckLook: 1, CheckOpenedAt: check.OpenedAt, LookID: check.CurrentLookID(), Task: "Production check of " + root.Key}, time.Now())

	if err := runner.execute(t.Context(), look); !routineWait(err) {
		t.Fatalf("the look of the paused issue = %v, want it waiting for the pause to end", err)
	}
	if resumes := rt.CallsOf("Resume"); len(resumes) != 0 {
		t.Fatalf("the look of the paused issue resumed %+v, want nothing launched", resumes)
	}
}

// (c) A todo brings the paused child back at the same generation and phase once admission gives it
// a slot: its architect resumes on its session.
func TestATodoBringsThePausedChildBackAtTheSameGenerationAndResumesItsClaims(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	rig.sup.deps.Specs = specs{stateDir: t.TempDir(), project: "legion", prompts: composer, appOwners: noAppOwners,
		repository: launchReadRuntime(rig.pool, rig.records, quietLogger(), "acme/widgets").issueLaunchRepository}
	before, architect := pausedChild(t, rig)
	called := len(rig.rt.Calls())

	rig.dispatch.issue = childAt("todo", 4)
	rig.apply("person-todo", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated",
		Status: "todo", Title: doorChild, Parent: doorRoot, Rank: "V"})
	rig.drain()

	got := readIssue(t, rig.pool, doorChild)
	if got.Generation != before.Generation || got.Phase != before.Phase || got.Backlog != nil {
		t.Fatalf("the child after the todo = %s at generation %d, pause %+v; want %s at %d with no pause", got.Phase, got.Generation, got.Backlog, before.Phase, before.Generation)
	}
	if !slotHeld(t, rig.pool, doorChild) {
		t.Fatal("the returned child holds no slot")
	}
	launches := launchesSince(rig.rt, architect.Token, called)
	if len(launches) != 1 || launches[0].Method != "Resume" || launches[0].Spec.ResumeSessionFile != architect.SessionFile {
		t.Fatalf("the todo launched the child's architect %+v, want one resume of %s", launches, architect.SessionFile)
	}
}

// (d) A root moved to backlog takes the same path: it is paused at its generation, and its tree
// does not linger.
func TestARootMovedToBacklogIsPausedAndItsTreeDoesNotLinger(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	before := readIssue(t, rig.pool, doorRoot)
	rig.apply("root-backlog", intake.DispatchIssue{Key: doorRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "backlog", Title: "root", Rank: "U", HandedOver: true})
	rig.drain()

	got := readIssue(t, rig.pool, doorRoot)
	if got.Lingers() || got.Phase != before.Phase || got.Generation != before.Generation || got.Backlog == nil {
		t.Fatalf("the root after its backlog = %s at %d, linger %v, pause %+v; want it paused at %s and %d with no linger",
			got.Phase, got.Generation, got.LingerUntil, got.Backlog, before.Phase, before.Generation)
	}
}

// A pause's end of a claim that runs only after the pause has ended stops nothing: a person moved
// the root back to todo before the outbox ran the rows the move to backlog queued, so the return
// resumed the root, and its architect, which the pause never reached, stays at work. Ended there,
// it would be left queued with no start to bring it back while its root holds a slot.
func TestAPausesEndThatRunsAfterItsReturnStopsNothing(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	architect := superviseRunningRoot(t, rig)
	machine := rig.machine(doorRoot, claim.RoleArchitect)
	handleAll(t, machine, supervise.StreamTurnEnd{Claim: architect.Token})
	ends := func() int {
		var n int
		if err := rig.pool.QueryRow(rig.ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
			and payload->>'op' = 'end_session' and payload->>'role' = 'architect'`, doorRoot).Scan(&n); err != nil {
			t.Fatalf("count the architect's ends of %s: %v", doorRoot, err)
		}
		return n
	}

	rig.apply("pause", rootMoved(2, record.BacklogStatus, dispatch.LegionLabel))
	if got := readIssue(t, rig.pool, doorRoot); got.Backlog == nil || ends() == 0 {
		t.Fatalf("the root after its move to backlog = pause %+v with %d ends of its architect queued; want it paused and its architect's end queued", got.Backlog, ends())
	}
	rig.apply("back", rootMoved(3, "todo", dispatch.LegionLabel))
	rig.drain()

	if got := readIssue(t, rig.pool, doorRoot); got.Backlog != nil || !slotHeld(t, rig.pool, doorRoot) {
		t.Fatalf("the root after its todo = pause %+v, slot held %t; want it back on a slot with no pause", got.Backlog, slotHeld(t, rig.pool, doorRoot))
	}
	if n := ends(); n != 0 {
		t.Fatalf("%d ends of the root's architect are still queued after the drain, want each run", n)
	}
	if state := machine.Claim().State; !slices.Contains(supervise.LiveStates(), state) {
		t.Fatalf("the root's architect is %s after the pause's end ran past its return, want it still at work", state)
	}
}

// pausedPlannedChild is pausedChild of a child that runs its owner's plan of one task a, given
// before its release, so it stands in implementing, its implementer launched beside its architect.
// GitHub holds the branch of a task b a later version adds (laterVersion), so that version moves b
// into its first step.
func pausedPlannedChild(t *testing.T, rig *childArchitectRig) (paused record.Issue, architect supervise.Claim) {
	t.Helper()
	github := (&branchGitHub{answer: branchExists, defaultBranch: "main"}).handle(t, nil)
	taskB := "/repos/acme/widgets/git/ref/heads/legion/" + doorChild + ".b"
	rig.runner.githubAPI = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == taskB {
			_, _ = io.WriteString(w, `{"ref":"refs/heads/legion/`+doorChild+`.b","object":{"sha":"`+branchBaseCommit+`","type":"commit"}}`)
			return
		}
		github(w, r)
	}})
	rig.apply("plan-v1", intake.PlanGiven{Issue: doorChild, Generation: 0, GivenBy: mustClaimToken(t, doorRoot, claim.RoleArchitect), Plan: firstVersion})
	_, architect = pausedChild(t, rig)
	paused = *readIssue(t, rig.pool, doorChild)
	if paused.Phase != phase.Implementing {
		t.Fatalf("the paused child stands at %s, want implementing, where its plan's task a runs", paused.Phase)
	}
	return paused, architect
}

// firstVersion is the owner's plan of pausedPlannedChild: task a, of one implementer's step.
var firstVersion = planmodel.Plan{ArtifactID: "plan-artifact", Version: 1, Tasks: []planmodel.Task{
	{ID: "a", Text: "Do a.", Steps: []planmodel.Step{{Role: "implementer"}}}}}

// laterVersion is register_plan's fact of version 2 of firstVersion, given by the child's owner at
// generation: task a as it was, and a task b of an implementer's step of its own.
func laterVersion(t *testing.T, generation uint64) intake.PlanGiven {
	second := firstVersion
	second.Version = 2
	second.Tasks = append(slices.Clone(firstVersion.Tasks), planmodel.Task{ID: "b", Text: "Do b.", Steps: []planmodel.Step{{Role: "implementer", Key: "b"}}})
	return intake.PlanGiven{Issue: doorChild, Generation: generation, GivenBy: mustClaimToken(t, doorRoot, claim.RoleArchitect), Plan: second,
		Held: intake.HeldPlanOf(firstVersion)}
}

// (e) Nothing starts a paused child: not the controller's tick, a boot's resume by rule, a
// project's resume, a later version of its plan nor a message to one of its roles. The version is
// taken and moves its task b into its first step, which starts no agent of a paused issue and
// writes the child no status of its phase.
func TestNothingStartsAPausedChild(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	paused, architect := pausedPlannedChild(t, rig)
	called, wrote := len(rig.rt.Calls()), len(rig.dispatch.statuses)

	rig.apply("tick", intake.ControllerTick{})
	rig.apply("boot", intake.DaemonBooted{})
	rig.apply("resumed", intake.ProjectResumed{})
	rig.apply("plan-v2", laterVersion(t, paused.Generation))
	messageRole(t, rig, architect.Token)
	rig.drain()

	if version := planVersionOf(t, rig, doorChild, paused.Generation); version != 2 {
		t.Fatalf("the paused child's plan in force is version %d, want version 2 taken", version)
	}
	if launches := launchesOfIssueSince(rig.rt, doorChild, called); len(launches) != 0 {
		t.Fatalf("the paused child's roles were launched %+v, want nothing started", launches)
	}
	if got := readIssue(t, rig.pool, doorChild); got.Backlog == nil || got.Status != record.BacklogStatus || len(rig.dispatch.statuses) != wrote {
		t.Fatalf("the child = %+v, with the statuses %v written; want it still paused in backlog and no status written", got, rig.dispatch.statuses[wrote:])
	}
}

// (e) A todo on a paused child brings it back through admission alone: while every slot is taken,
// neither a later version of its plan, a boot's resume by rule, a project's resume, the
// controller's tick nor a message to one of its roles starts any of its agents or writes it a
// status of its phase, and the slot that frees then resumes its claims.
func TestAPausedChildBackInTodoWaitsForASlotWhateverComes(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	paused, architect := pausedPlannedChild(t, rig)
	// Three members at work fill the rig's three slots whatever the root does with its own: it
	// gives it back while it waits for its open children.
	busy := []string{"LEGION-5", "LEGION-6", "LEGION-7"}
	for _, key := range busy {
		rig.put(rig.member(key, doorRoot, phase.Implementing, "in_progress", "T"))
		if _, err := rig.pool.Exec(rig.ctx, `insert into slots (issue, index, admitted_at) select $1, coalesce(max(index), -1) + 1, now() from slots`, key); err != nil {
			t.Fatalf("give %s a slot: %v", key, err)
		}
	}
	called, wrote := len(rig.rt.Calls()), len(rig.dispatch.statuses)

	rig.dispatch.issue = childAt("todo", 4)
	rig.apply("person-todo", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated",
		Status: "todo", Title: doorChild, Parent: doorRoot, Rank: "V"})
	rig.apply("plan-v2", laterVersion(t, paused.Generation))
	rig.apply("boot", intake.DaemonBooted{})
	rig.apply("resumed", intake.ProjectResumed{})
	rig.apply("tick", intake.ControllerTick{})
	messageRole(t, rig, architect.Token)
	rig.drain()
	// A start that waits for no slot runs as soon as it is due, as an architect's start does and the
	// starts of accepting, retro and merging do (workflow's startOrOwe): only the pause holds it.
	unslotted, err := record.NewOutboxRow(doorChild, record.SuperviseRequest{Op: "start", Tree: doorRoot, Role: claim.RoleArchitect,
		Generation: architect.Generation}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.runner.execute(rig.ctx, unslotted); err != nil {
		t.Fatalf("the start of the waiting child's architect = %v, want it finished without acting", err)
	}

	if got := readIssue(t, rig.pool, doorChild); got.Backlog == nil || got.Status != "todo" || slotHeld(t, rig.pool, doorChild) {
		t.Fatalf("the child back in todo with every slot taken = %+v, slot held %t; want it paused at todo with no slot", got, slotHeld(t, rig.pool, doorChild))
	}
	if launches := launchesOfIssueSince(rig.rt, doorChild, called); len(launches) != 0 || len(rig.dispatch.statuses) != wrote {
		t.Fatalf("the child waiting for a slot had its roles launched %+v and the statuses %v written, want nothing started or written",
			launches, rig.dispatch.statuses[wrote:])
	}

	if _, err := rig.pool.Exec(rig.ctx, `delete from slots where issue = $1`, busy[0]); err != nil {
		t.Fatal(err)
	}
	rig.put(rig.member(busy[0], doorRoot, phase.Done, "done", "T"))
	rig.apply("slot-freed", intake.ControllerTick{})
	rig.drain()
	if got := readIssue(t, rig.pool, doorChild); got.Backlog != nil || !slotHeld(t, rig.pool, doorChild) {
		t.Fatalf("the child after a slot freed = %+v, want it back with a slot", got)
	}
	if launches := launchesSince(rig.rt, architect.Token, called); len(launches) != 1 || launches[0].Method != "Resume" {
		t.Fatalf("the slot that freed launched the child's architect %+v, want one resume", launches)
	}
}

// messageRole applies a listener's report of a message to token's role through an engine that
// reads the claims, as the daemon's does (workflow.Config.Pods): the rig's own engine has none, and
// without them the report wakes nothing.
func messageRole(t *testing.T, rig *childArchitectRig, token claim.Token) {
	t.Helper()
	pods, err := rig.sup.deps.Store.(*store.Store).PodRecordsOf("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	listening := workflow.New(rig.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Linger: time.Hour, Pods: pods}, quietLogger())
	applyFact(t, rig.pool, "listener", "role-message", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(token),
		At: time.Now(), Report: "role-message"}, listening)
}

// planVersionOf is the version of issue's plan in force at generation, 0 for none.
func planVersionOf(t *testing.T, rig *childArchitectRig, issue string, generation uint64) int {
	t.Helper()
	var stored *record.StoredPlan
	if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stored, err = rig.records.Plan(ctx, tx, issue, generation)
		return err
	}); err != nil {
		t.Fatalf("read the plan of %s: %v", issue, err)
	}
	if stored == nil {
		return 0
	}
	return stored.Version.Version
}

// launchesSince is every launch the runtime was asked for of token's process, in order, among the
// calls rt recorded after its first after: each a Spawn, which starts a fresh session, or a
// Resume, which continues the session its spec names (launchesOf reads the two apart).
func launchesSince(rt *fake.Runtime, token claim.Token, after int) []fake.Call {
	return launchesWhere(rt, after, func(spec runtime.SpawnSpec) bool { return spec.Claim == token })
}

// launchesOfIssueSince is launchesSince of every claim of issue.
func launchesOfIssueSince(rt *fake.Runtime, issue string, after int) []fake.Call {
	return launchesWhere(rt, after, func(spec runtime.SpawnSpec) bool { return spec.Issue == issue })
}

func launchesWhere(rt *fake.Runtime, after int, of func(runtime.SpawnSpec) bool) []fake.Call {
	var launches []fake.Call
	for _, call := range rt.Calls()[after:] {
		if (call.Method == "Spawn" || call.Method == "Resume") && of(call.Spec) {
			launches = append(launches, call)
		}
	}
	return launches
}

// (f) The owning architect's backlog on its child is set back: only a person or the project
// controller pauses work.
func TestTheOwningArchitectsBacklogOnItsChildIsSetBack(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	rig.written("release", childAt("todo", 2))
	rig.drain()
	rig.boot(doorChild, claim.RoleArchitect, "ses-child-architect")
	rig.drain()
	before := readIssue(t, rig.pool, doorChild)

	rig.dispatch.issue = childAt("backlog", 3)
	rig.apply("owner-backlog", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "backlog",
		Title: doorChild, Parent: doorRoot, Rank: "V", ActorSession: "ses-root-architect"})
	rig.drain()

	got := readIssue(t, rig.pool, doorChild)
	if got.Backlog != nil || got.Phase != before.Phase || got.Status != before.Status {
		t.Fatalf("the child after its owning architect's backlog = %s, %s, pause %+v; want it running as %s, %s", got.Phase, got.Status, got.Backlog, before.Phase, before.Status)
	}
	if state := rig.machine(doorChild, claim.RoleArchitect).Claim().State; state == supervise.StateQueued {
		t.Fatal("the owning architect's backlog stopped the child's architect")
	}
	told := append(rig.noticesTo(doorChild), rig.noticesTo(doorRoot)...)
	if !slices.ContainsFunc(told, func(n record.Notice) bool {
		return strings.Contains(n.Reason, "only a person or the project controller pauses work")
	}) {
		t.Fatalf("the notices published = %+v, want the architect told that only a person or the controller pauses work", told)
	}
}
