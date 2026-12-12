package admit

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// countReads makes a's store count the reads of the project's live records it makes from here on
// (passReads), so a case asserts the reads of one fact's transaction.
func countReads(a *Admission) *passReads {
	reads := &passReads{Store: a.store}
	a.store = reads
	return reads
}

// returnedInFact fails unless key's row and the processed mark of the Dispatch fact id were written
// by one transaction: the run took its row back in the pass of the fact that ended its wait, not in
// a later pass.
func returnedInFact(t *testing.T, pool *pgxpool.Pool, key, id string) {
	t.Helper()
	var slotTx, factTx string
	if err := pool.QueryRow(t.Context(), `select s.xmin::text, p.xmin::text from slots s cross join processed_events p
		where s.issue = $1 and p.source = 'dispatch' and p.event_id = $2`, key, id).Scan(&slotTx, &factTx); err != nil {
		t.Fatalf("read the transactions of %s's row and of the fact %s: %v", key, id, err)
	}
	if slotTx != factTx {
		t.Fatalf("%s returned in transaction %s, not its wait-ending fact's %s", key, slotTx, factTx)
	}
}

// A wait gives back capacity, not permission. Each return commits its next start without a
// free row or a new rank answer, including above the ceiling, without displacing another run.
func TestAContinuationNeedsNoFreeSlot(t *testing.T) {
	t.Parallel()
	t.Run("a prerequisite ends above a full ceiling", func(t *testing.T) {
		pool := migratedPool(t)
		admission := ruledAdmission(t, 1, record.MainRule, silent())
		const waiter, blocker, fresh = "ACME-801", "ACME-802", "ACME-803"
		acmeRoot(t, pool, waiter, phase.Implementing, "in_progress", "a", []string{blocker}, nil)
		takeSlot(t, pool, waiter)
		oweMemberStart(t, pool, waiter, waiter, phase.Implementing)
		seedMirrorIn(t, pool, acmeProject, blocker, "in_progress")
		tickThrough(t, pool, admission, "wait-begins")
		permit := issue(t, pool, waiter).RunPermit
		if permit == nil || holdsSlot(t, pool, waiter) {
			t.Fatalf("waiter has permit %+v and holds row %t, want permission without capacity", permit, holdsSlot(t, pool, waiter))
		}
		acmeQueuedRoot(t, pool, fresh, "b")
		tickThrough(t, pool, admission, "fresh-takes-freed-row")
		before := slots(t, pool)
		if len(before) != 1 || before[0].Issue != fresh {
			t.Fatalf("rows = %+v, want only the new run using the freed row", before)
		}
		// No seedFixtureRank: the old rank is no permission to delay this continuation.
		// The close's own pass reads the project once: its first read, then the waiter it gave a
		// row back read again by key (refreshWritten). main's pass over the same close, which
		// gives the held waiter its row in the promotion, reads it twice: its first read and the
		// re-read after that return.
		reads := countReads(admission)
		result, err := intake.ApplyFact(t.Context(), pool, "dispatch", "blocker-finishes", intake.DispatchIssue{
			Key: blocker, ResolvedRepo: "acme/widgets", Seq: 2,
			Type: "issue.updated", Status: "done", Title: blocker, Rank: "z",
		}, Handlers(record.NewStore(), acmeProject, admission.engine, admission)...)
		if err != nil || result.Refusal != nil {
			t.Fatalf("finish the prerequisite = %+v, %v", result.Refusal, err)
		}
		if reads.live != 1 {
			t.Fatalf("the prerequisite's close read the project %d times, want 1 (main's pass for the same steps: 2)", reads.live)
		}
		if got := slots(t, pool); len(got) != 2 || !holdsSlot(t, pool, waiter) ||
			!slices.ContainsFunc(got, func(s record.Slot) bool {
				return s.Issue == fresh && s.Index == before[0].Index && s.AdmittedAt.Equal(before[0].AdmittedAt)
			}) {
			t.Fatalf("completion committed with slots %+v, want the continuation above the ceiling and the other run's unchanged row", got)
		}
		if got := issue(t, pool, waiter).RunPermit; got == nil || *got != *permit {
			t.Fatalf("continuation replaced its permit: got %+v, want %+v", got, permit)
		}
		starts := startsOfForProject(t, pool, acmeProject, waiter)
		if len(starts) != 1 || starts[0].role != claim.RoleImplementer || !starts[0].needsSlot || !starts[0].claimable {
			t.Fatalf("next starts = %+v, want the implementer's task claimable in the completion's commit", starts)
		}
		for _, request := range superviseRequests(t, pool, fresh) {
			if request.Op != "start" {
				t.Fatalf("the prerequisite return queued %+v for the unchanged other run", request)
			}
		}
	})
	t.Run("a child's completion returns its parent above a full ceiling", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 1)
		spSeedParent(t, pool, spParent, phase.Implementing, true, nil)
		seedPullRequest(t, pool, spParent, 42, record.PullRequestOpen)
		spSeedPhase(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleImplementer, Claim: "implementer", Entry: 3,
			EntryTask: "Continue LEGION-300. Issue: LEGION-300. Phase: implementing.", EntryRaisedAt: fixedNow.Add(-time.Hour)})
		spPass(t, pool, admission)
		permit := issue(t, pool, spParent).RunPermit
		seedMirrorChild(t, pool, spChild, "backlog", spParent)
		seedWaiting(t, pool, spFiller, "A")
		spPass(t, pool, admission)
		if got := issue(t, pool, spParent); got.Phase != phase.AwaitingChildren || !record.Continues(got) {
			t.Fatalf("parent = phase %s, permit %+v; want a permitted child wait", got.Phase, got.RunPermit)
		}
		assertRowHolders(t, pool, spFiller)
		held := slots(t, pool)[0]
		// The completion's own pass reads the project twice: its first read and the re-read after
		// childrenWaits takes the parent back, then the parent it gave a row back read again by key
		// (refreshWritten). main's pass over the same completion reads it twice at those two
		// steps, and gives the parent its row in a later rank answer's pass.
		reads := countReads(admission)
		result, err := intake.ApplyFact(t.Context(), pool, "dispatch", "child-done", intake.DispatchIssue{
			Key: spChild, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "done",
			Title: spChild, Parent: spParent, Rank: "z",
		}, Handlers(record.NewStore(), testProject, admission.engine, admission)...)
		if err != nil || result.Refusal != nil {
			t.Fatalf("finish the child = %+v, %v", result.Refusal, err)
		}
		if reads.live != 2 {
			t.Fatalf("the child's completion read the project %d times, want 2 (main's pass for the same steps: 2)", reads.live)
		}
		assertRowHolders(t, pool, spParent, spFiller)
		if got := issue(t, pool, spParent); got.Phase != phase.Implementing || got.ChildrenWait != nil ||
			got.RunPermit == nil || permit == nil || *got.RunPermit != *permit {
			t.Fatalf("returned parent = phase %s, wait %+v, permit %+v; want its original run implementing", got.Phase, got.ChildrenWait, got.RunPermit)
		}
		if !slices.ContainsFunc(slots(t, pool), func(s record.Slot) bool {
			return s.Issue == held.Issue && s.Index == held.Index && s.AdmittedAt.Equal(held.AdmittedAt)
		}) {
			t.Fatal("the child return displaced the other run")
		}
		onItsSlot(t, pool, spParent, claim.RoleImplementer, "the child's completion releases the parent's start in this commit")
		for _, request := range superviseRequests(t, pool, spFiller) {
			if request.Op != "start" {
				t.Fatalf("the child return queued %+v for the unchanged other run", request)
			}
		}
	})
	t.Run("a person's answer returns the architect above a full ceiling", func(t *testing.T) {
		pool := migratedPool(t)
		admission := awaitingRig(t, pool, 1)
		tick(t, pool, admission, "person-waits")
		permit := issue(t, pool, "LEGION-208").RunPermit
		assertRowHolders(t, pool, "LEGION-300")
		held := slots(t, pool)[0]
		answerWait(t, pool, "LEGION-208", record.AnsweredByAsk, "ask-q")
		result, err := intake.ApplyFact(t.Context(), pool, "controller", "person-answered", intake.ControllerTick{}, engineStub{}, admission)
		if err != nil || result.Refusal != nil {
			t.Fatalf("apply the answer = %+v, %v", result.Refusal, err)
		}
		assertRowHolders(t, pool, "LEGION-208", "LEGION-300")
		if got := issue(t, pool, "LEGION-208"); got.Awaiting != nil || got.Phase != phase.Admitted ||
			got.RunPermit == nil || permit == nil || *got.RunPermit != *permit {
			t.Fatalf("answered root = phase %s, wait %+v, permit %+v; want the same permitted run resumed", got.Phase, got.Awaiting, got.RunPermit)
		}
		if !slices.ContainsFunc(slots(t, pool), func(s record.Slot) bool {
			return s.Issue == held.Issue && s.Index == held.Index && s.AdmittedAt.Equal(held.AdmittedAt)
		}) {
			t.Fatal("the person's answer displaced the other run")
		}
		if starts := startsOf(t, pool, "LEGION-208"); len(starts) != 1 || starts[0].role != claim.RoleArchitect || !starts[0].claimable {
			t.Fatalf("the architect's resume starts = %+v, want one claimable in the answer's commit", starts)
		}
		for _, request := range superviseRequests(t, pool, "LEGION-300") {
			if request.Op != "start" {
				t.Fatalf("the person's answer queued %+v for the unchanged other run", request)
			}
		}
		if !runQueuedArchitectStarts(t, pool, "LEGION-208") {
			t.Fatal("the live architect's next task was not deliverable in the answer's commit")
		}
	})
	t.Run("acceptance sends work back above the ceiling without another grant", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 1)
		const back, holder = "LEGION-804", "LEGION-805"
		slottedRoot(t, pool, back, phase.Accepting, "needs_review", "b", 0)
		seedSlottedInPhase(t, pool, testProject, holder, "a", phase.Implementing, nil)
		tick(t, pool, admission, "before-send-back")
		before := slots(t, pool)
		permit := issue(t, pool, back).RunPermit
		by, generation, entry := rootArchitectsRead(t, pool, back)
		accepted(t, pool, "send-back", intake.BackwardMove{Issue: back, Requester: claim.RoleArchitect,
			To: phase.Implementing, Reason: "acceptance found more work", By: by, Generation: generation, Entry: entry}, admission.engine)
		assertSlots(t, pool, before)
		if got := issue(t, pool, back); got.Phase != phase.Implementing || got.RunPermit == nil || permit == nil || *got.RunPermit != *permit {
			t.Fatalf("sent-back run = phase %s, permit %+v; want its existing run", got.Phase, got.RunPermit)
		}
		onItsSlot(t, pool, back, claim.RoleImplementer, "the send-back's start is claimable before another admission pass")
		for _, request := range superviseRequests(t, pool, holder) {
			if request.Op != "start" {
				t.Fatalf("the send-back queued %+v for the unchanged other run", request)
			}
		}
	})
	t.Run("a send-back waits on a prerequisite and returns above a full ceiling", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 1)
		const back, holder, blocker = "LEGION-807", "LEGION-808", "LEGION-809"
		slottedRoot(t, pool, back, phase.Accepting, "needs_review", "b", 0)
		seedSlottedInPhase(t, pool, testProject, holder, "a", phase.Implementing, nil)
		seedMirror(t, pool, blocker, "in_progress")
		tick(t, pool, admission, "before-send-back-with-prerequisite")
		permit := issue(t, pool, back).RunPermit
		if permit == nil {
			t.Fatal("the returning root has no run permit before its send-back")
		}
		initialSlots := slots(t, pool)
		holderIndex := slices.IndexFunc(initialSlots, func(slot record.Slot) bool { return slot.Issue == holder })
		if holderIndex < 0 {
			t.Fatalf("slots = %+v, want the other runnable run holding its row", initialSlots)
		}
		holderSlot := initialSlots[holderIndex]
		by, generation, entry := rootArchitectsRead(t, pool, back)
		accepted(t, pool, "send-back-before-prerequisite", intake.BackwardMove{Issue: back, Requester: claim.RoleArchitect,
			To: phase.Implementing, Reason: "acceptance found more work", By: by, Generation: generation, Entry: entry}, admission.engine)
		onItsSlot(t, pool, back, claim.RoleImplementer, "the send-back queued the implementer start on its existing slot")
		originalStartID, _ := keptWorkerStart(t, pool, back, claim.RoleImplementer)

		accepted(t, pool, "add-prerequisite-after-send-back", intake.DispatchIssue{
			Key: back, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "in_progress",
			Title: back, Rank: "b", HandedOver: handed, Blockers: []string{blocker},
		}, Handlers(record.NewStore(), testProject, admission.engine, admission)...)
		waiting := issue(t, pool, back)
		if waiting.Phase != phase.Implementing || waiting.RunPermit == nil || *waiting.RunPermit != *permit {
			t.Fatalf("blocked send-back = phase %s, permit %+v; want its original run implementing", waiting.Phase, waiting.RunPermit)
		}
		if holdsSlot(t, pool, back) || waiting.ReleasedForWaitAt == nil {
			t.Fatalf("blocked send-back holds a slot %t with release mark %v, want its row released for the wait",
				holdsSlot(t, pool, back), waiting.ReleasedForWaitAt)
		}
		blockedSlots := slots(t, pool)
		if len(blockedSlots) != 1 || blockedSlots[0].Issue != holderSlot.Issue ||
			blockedSlots[0].Index != holderSlot.Index || !blockedSlots[0].AdmittedAt.Equal(holderSlot.AdmittedAt) {
			t.Fatalf("slots while blocked = %+v, want only the other run's unchanged row %+v", blockedSlots, holderSlot)
		}
		if got := record.MainRule.CapCounted(record.HoldersOf([]record.Issue{waiting}, blockedSlots)); got != 0 {
			t.Fatalf("the blocked send-back contributes %d to the ceiling, want zero", got)
		}
		if got := record.MainRule.CapCounted(record.HoldersOf([]record.Issue{waiting, issue(t, pool, holder)}, blockedSlots)); got != 1 {
			t.Fatalf("the ceiling count while blocked = %d, want only the other run's one row", got)
		}
		blockedStart := theOneStart(t, pool, back)
		if blockedStart.role != claim.RoleImplementer || blockedStart.task == "" || blockedStart.claimable || !blockedStart.needsSlot {
			t.Fatalf("the blocked implementer start = %+v, want its task present but unclaimable while slotless", blockedStart)
		}
		if got, _ := keptWorkerStart(t, pool, back, claim.RoleImplementer); got != originalStartID {
			t.Fatalf("the blocked implementer start id = %d, want the original start %d", got, originalStartID)
		}

		readRank := func() record.RankState {
			t.Helper()
			state, err := store.ReadOnly(t.Context(), pool, "read the combined continuation's rank", func(ctx context.Context, tx pgx.Tx) (record.RankState, error) {
				return record.NewStore().RankState(ctx, tx, testProject)
			})
			if err != nil {
				t.Fatalf("read the accepted rank state: %v", err)
			}
			return state
		}
		beforeRank := readRank()
		if beforeRank.Decision == nil {
			t.Fatal("the blocked run has no accepted rank decision before its prerequisite closes")
		}
		// The close reads the project once, as the prerequisite's close above does; main's pass
		// for the same steps reads it twice.
		reads := countReads(admission)
		result, err := intake.ApplyFact(t.Context(), pool, "dispatch", "prerequisite-after-send-back-finishes", intake.DispatchIssue{
			Key: blocker, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "done", Title: blocker, Rank: "z",
		}, Handlers(record.NewStore(), testProject, admission.engine, admission)...)
		if err != nil || result.Refusal != nil {
			t.Fatalf("finish the prerequisite after the send-back = %+v, %v", result.Refusal, err)
		}
		if reads.live != 1 {
			t.Fatalf("the prerequisite's close read the project %d times, want 1 (main's pass for the same steps: 2)", reads.live)
		}

		returned := issue(t, pool, back)
		if returned.Phase != phase.Implementing || returned.RunPermit == nil || *returned.RunPermit != *permit || returned.ReleasedForWaitAt != nil {
			t.Fatalf("returned send-back = phase %s, permit %+v, release mark %v; want its original run holding a row",
				returned.Phase, returned.RunPermit, returned.ReleasedForWaitAt)
		}
		afterSlots := slots(t, pool)
		if len(afterSlots) != 2 || !holdsSlot(t, pool, back) {
			t.Fatalf("slots after the prerequisite close = %+v, want the continuation above the full ceiling", afterSlots)
		}
		if !slices.ContainsFunc(afterSlots, func(slot record.Slot) bool {
			return slot.Issue == holderSlot.Issue && slot.Index == holderSlot.Index && slot.AdmittedAt.Equal(holderSlot.AdmittedAt)
		}) {
			t.Fatalf("slots after the prerequisite close = %+v, want the other run's unchanged row %+v", afterSlots, holderSlot)
		}
		resumedStart := theOneStart(t, pool, back)
		if resumedStart.role != claim.RoleImplementer || resumedStart.task == "" || !resumedStart.claimable || !resumedStart.needsSlot {
			t.Fatalf("the resumed implementer start = %+v, want its original task claimable on its slot", resumedStart)
		}
		if got, _ := keptWorkerStart(t, pool, back, claim.RoleImplementer); got != originalStartID {
			t.Fatalf("the resumed implementer start id = %d, want the original start %d", got, originalStartID)
		}
		for _, request := range superviseRequests(t, pool, holder) {
			if request.Op != "start" {
				t.Fatalf("the prerequisite close queued %+v for the unchanged other run", request)
			}
		}
		if afterRank := readRank(); !reflect.DeepEqual(afterRank.Decision, beforeRank.Decision) {
			t.Fatalf("the prerequisite close changed the accepted rank decision: got %+v, want %+v", afterRank.Decision, beforeRank.Decision)
		}
	})
	t.Run("a person's answer returns its run above a full ceiling", func(t *testing.T) {
		pool := migratedPool(t)
		admission := awaitingRig(t, pool, 1)
		tick(t, pool, admission, "person-waits")
		permit := issue(t, pool, "LEGION-208").RunPermit
		if permit == nil || holdsSlot(t, pool, "LEGION-208") {
			t.Fatalf("waiting root has permit %+v and holds a row %t, want permission without capacity", permit, holdsSlot(t, pool, "LEGION-208"))
		}
		assertRowHolders(t, pool, "LEGION-300")
		held := slots(t, pool)[0]
		// The answer's own pass reads the project once: its first read, then the root it resumed on
		// its permit read again by key (refreshWritten). main's pass over the same answer reads it
		// once, its first read, and resumes the root, on the row it kept through the wait, in a
		// later rank answer's pass, which reads it once as well.
		reads := countReads(admission)
		result, err := intake.ApplyFact(t.Context(), pool, "dispatch", "person-answers", intake.DispatchAskClosed{Key: "LEGION-208",
			Ask: "ask-q", Kind: "question", State: "answered", Actor: alice, Mark: seqMark(6)},
			Handlers(record.NewStore(), testProject, admission.engine, admission)...)
		if err != nil || result.Refusal != nil {
			t.Fatalf("apply the answer = %+v, %v", result.Refusal, err)
		}
		answerReads := reads.live
		// A pass the answer owed runs now, as the daemon's timer runs it; the root's row must still
		// be the one the answer's own transaction wrote.
		settleOwedPasses(t, pool, admission)
		returnedInFact(t, pool, "LEGION-208", "person-answers")
		if answerReads != 1 {
			t.Fatalf("the person's answer read the project %d times, want 1 (main's pass for the same steps: 1)", answerReads)
		}
		assertRowHolders(t, pool, "LEGION-208", "LEGION-300")
		if got := issue(t, pool, "LEGION-208"); got.Awaiting != nil || got.Phase != phase.Admitted || got.RunPermit == nil || *got.RunPermit != *permit {
			t.Fatalf("answered root = phase %s, wait %+v, permit %+v; want its original run resumed", got.Phase, got.Awaiting, got.RunPermit)
		}
		if !slices.ContainsFunc(slots(t, pool), func(s record.Slot) bool {
			return s.Issue == held.Issue && s.Index == held.Index && s.AdmittedAt.Equal(held.AdmittedAt)
		}) {
			t.Fatal("the person's answer displaced the other run")
		}
		if starts := startsOf(t, pool, "LEGION-208"); len(starts) != 1 || starts[0].role != claim.RoleArchitect || !starts[0].claimable {
			t.Fatalf("the architect's resume starts = %+v, want one claimable in the answer's commit", starts)
		}
		for _, request := range superviseRequests(t, pool, "LEGION-300") {
			if request.Op != "start" {
				t.Fatalf("the person's answer queued %+v for the unchanged other run", request)
			}
		}
	})
	t.Run("a design approval returns its run above a full ceiling", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 1)
		handBackOnAClosedGate(t, pool, admission)
		permit := issue(t, pool, "LEGION-100").RunPermit
		if permit == nil || holdsSlot(t, pool, "LEGION-100") {
			t.Fatalf("waiting root has permit %+v and holds a row %t, want permission without capacity", permit, holdsSlot(t, pool, "LEGION-100"))
		}
		assertRowHolders(t, pool, "LEGION-755")
		held := slots(t, pool)[0]
		// The approval's own pass reads the project once: its first read, then the root read again
		// by key after its resume and again after the start of its own first phase, which the
		// approval's open gate lets the same pass run (refreshWritten). main's pass over the same
		// approval reads it once, its first read, and resumes the root, on the row it kept through
		// the wait, in a later rank answer's pass, which reads it twice: its first read and the
		// re-read after the resume, for the first phase.
		reads := countReads(admission)
		result, err := intake.ApplyFact(t.Context(), pool, "dispatch", "design-approved", intake.DispatchArtifact{Key: "LEGION-100",
			ArtifactID: "artifact-root", Kind: intake.DispatchArtifactApproved, Version: 4, Mark: seqMark(11), Actor: alice},
			Handlers(record.NewStore(), testProject, admission.engine, admission)...)
		if err != nil || result.Refusal != nil {
			t.Fatalf("apply the approval = %+v, %v", result.Refusal, err)
		}
		approvalReads := reads.live
		// A pass the approval owed runs now, as the daemon's timer runs it; the root's row must
		// still be the one the approval's own transaction wrote.
		settleOwedPasses(t, pool, admission)
		returnedInFact(t, pool, "LEGION-100", "design-approved")
		if approvalReads != 1 {
			t.Fatalf("the design approval read the project %d times, want 1 (main's pass for the same steps: 1)", approvalReads)
		}
		assertRowHolders(t, pool, "LEGION-100", "LEGION-755")
		if got := issue(t, pool, "LEGION-100"); got.Awaiting != nil || got.Phase != phase.Planning || got.RunPermit == nil || *got.RunPermit != *permit {
			t.Fatalf("approved root = phase %s, wait %+v, permit %+v; want its original run resumed into its first phase", got.Phase, got.Awaiting, got.RunPermit)
		}
		if !slices.ContainsFunc(slots(t, pool), func(s record.Slot) bool {
			return s.Issue == held.Issue && s.Index == held.Index && s.AdmittedAt.Equal(held.AdmittedAt)
		}) {
			t.Fatal("the design approval displaced the other run")
		}
		if starts := startsOf(t, pool, "LEGION-100"); len(starts) != 2 || starts[0].role != claim.RoleArchitect || !starts[0].claimable {
			t.Fatalf("the resumed root's starts = %+v, want its architect's resume claimable in the approval's commit, ahead of its planner's", starts)
		}
		// The outbox runs the architect's resume and the root's branch row, which the planner's start
		// waits behind in its lane; what is left is the row this commit gave back.
		if !runQueuedArchitectStarts(t, pool, "LEGION-100") {
			t.Fatal("the architect's resume was not queued in the approval's commit")
		}
		runBranchRows(t, pool, "LEGION-100")
		onItsSlot(t, pool, "LEGION-100", claim.RolePlanner, "the approval's commit releases the planner's start on the row it gave back")
		for _, request := range superviseRequests(t, pool, "LEGION-755") {
			if request.Op != "start" {
				t.Fatalf("the design approval queued %+v for the unchanged other run", request)
			}
		}
	})
}

// Capacity-one transitions exercise releases as well as snapshots: parents reserve nothing for
// their children, answers can restore work above the ceiling, and new work waits until below it.
func TestTheCeilingCountsRunnableRunsOnce(t *testing.T) {
	t.Parallel()
	t.Run("a child uses the capacity its parent gives back", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 1)
		spSeedParent(t, pool, spParent, phase.Implementing, true, nil)
		seedGate(t, pool, record.DesignGate{Issue: spParent, ArtifactID: "spec-parent", LatestVersion: 1, ApprovedVersion: new(1)})
		seedPullRequest(t, pool, spParent, 42, record.PullRequestOpen)
		spSeedPhase(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleImplementer, Claim: "implementer", Entry: 3,
			EntryTask: "Continue LEGION-300. Issue: LEGION-300. Phase: implementing.", EntryRaisedAt: fixedNow.Add(-time.Hour)})
		spPass(t, pool, admission)
		assertRowHolders(t, pool, spParent)
		capMember(t, pool, spParent, spChild, phase.Admitted, "todo", "A")
		seedMirrorChild(t, pool, spChild, "todo", spParent)
		seedWaiting(t, pool, spFiller, "Z")
		spPass(t, pool, admission)
		if got := issue(t, pool, spParent); got.Phase != phase.AwaitingChildren || !record.Continues(got) {
			t.Fatalf("parent = phase %s, permit %+v; want a permitted child wait", got.Phase, got.RunPermit)
		}
		assertRowHolders(t, pool, spChild)
		unstartedAtCeiling(t, pool, spFiller)
		// The completion's own pass reads the project three times: its first read, the re-read
		// after childrenWaits takes the parent back and the re-read after the fence repair ends a
		// start of the closed child (finishFencedStarts), then the parent it gave a row back read
		// again by key (refreshWritten). main's pass over the same completion reads it three times
		// at those steps, and gives the parent its row in a later rank answer's pass.
		reads := countReads(admission)
		result, err := intake.ApplyFact(t.Context(), pool, "dispatch", "child-finishes", intake.DispatchIssue{
			Key: spChild, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "done", Title: spChild,
			Parent: spParent, Rank: "A",
		}, Handlers(record.NewStore(), testProject, admission.engine, admission)...)
		if err != nil || result.Refusal != nil {
			t.Fatalf("finish child = %+v, %v", result.Refusal, err)
		}
		if reads.live != 3 {
			t.Fatalf("the child's completion read the project %d times, want 3 (main's pass for the same steps: 3)", reads.live)
		}
		assertRowHolders(t, pool, spParent)
		onItsSlot(t, pool, spParent, claim.RoleImplementer, "the parent resumes at count one when its child ends")
		unstartedAtCeiling(t, pool, spFiller)
	})
	t.Run("a person frees capacity and its answer exceeds the ceiling without eviction", func(t *testing.T) {
		pool := migratedPool(t)
		admission := awaitingRig(t, pool, 1)
		assertRowHolders(t, pool, "LEGION-208")
		tick(t, pool, admission, "wait-for-person")
		if got := issue(t, pool, "LEGION-208"); !got.AwaitingPerson() || !record.Continues(got) {
			t.Fatalf("root = phase %s, permit %+v; want its permitted person wait", got.Phase, got.RunPermit)
		}
		assertRowHolders(t, pool, "LEGION-300")
		other := slots(t, pool)[0]
		answerWait(t, pool, "LEGION-208", record.AnsweredByAsk, "ask-q")
		result, err := intake.ApplyFact(t.Context(), pool, "controller", "answer", intake.ControllerTick{}, engineStub{}, admission)
		if err != nil || result.Refusal != nil {
			t.Fatalf("answer = %+v, %v", result.Refusal, err)
		}
		assertRowHolders(t, pool, "LEGION-208", "LEGION-300")
		if !slices.ContainsFunc(slots(t, pool), func(s record.Slot) bool {
			return s.Issue == other.Issue && s.Index == other.Index && s.AdmittedAt.Equal(other.AdmittedAt)
		}) {
			t.Fatal("the answer evicted the run using the freed capacity")
		}
		const next = "LEGION-806"
		seedWaiting(t, pool, next, "Z")
		tick(t, pool, admission, "two-is-above-one")
		unstartedAtCeiling(t, pool, next)
		closeTree(t, pool, admission, "other-finishes", "LEGION-300", "V")
		assertRowHolders(t, pool, "LEGION-208")
		unstartedAtCeiling(t, pool, next)
		closeTree(t, pool, admission, "root-finishes", "LEGION-208", "U")
		assertRowHolders(t, pool, next)
		if !record.Continues(issue(t, pool, next)) {
			t.Fatal("the new run was not admitted once the count dropped below one")
		}
	})
	t.Run("a design-approval wait releases its row", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 1)
		handBackOnAClosedGate(t, pool, admission)
		if got := issue(t, pool, "LEGION-100"); !got.AwaitingPerson() || got.Awaiting.GateVersion != 4 || !record.Continues(got) {
			t.Fatalf("root = phase %s, wait %+v, permit %+v; want a permitted design-approval wait", got.Phase, got.Awaiting, got.RunPermit)
		}
		assertRowHolders(t, pool, "LEGION-755")
	})
	t.Run("all working phases count once and a post-review link is no wait", func(t *testing.T) {
		pool := migratedPool(t)
		admission := ruledAdmission(t, 1, record.MainRule, silent())
		const blocker = "ACME-819"
		seedMirrorIn(t, pool, acmeProject, blocker, "in_progress")
		for i, at := range []phase.Phase{phase.Implementing, phase.Accepting, phase.Retro, phase.Merging} {
			key := fmt.Sprintf("ACME-81%d", i)
			var waits []string
			if at != phase.Implementing {
				waits = []string{blocker}
			}
			acmeRoot(t, pool, key, at, statusIn(at), fmt.Sprintf("a%d", i), waits, nil)
			takeSlot(t, pool, key)
		}
		acmeRoot(t, pool, "ACME-820", phase.AwaitingPerson, "in_progress", "b", nil, nil)
		takeSlot(t, pool, "ACME-820")
		acmeRoot(t, pool, "ACME-821", phase.Implementing, "in_progress", "c", []string{blocker}, nil)
		takeSlot(t, pool, "ACME-821")
		acmeRoot(t, pool, "ACME-822", phase.AwaitingChildren, "in_progress", "d", nil, func(issue *record.Issue) {
			issue.ChildrenWait = &record.ChildrenWait{Start: phase.Implementing, Task: "continue", Reason: "open child", Since: fixedNow}
		})
		openChild(t, pool, "ACME-823", "ACME-822")
		takeSlot(t, pool, "ACME-822")
		acmeQueuedRoot(t, pool, "ACME-824", "e")
		tickThrough(t, pool, admission, "count-runnable")
		assertRowHolders(t, pool, "ACME-810", "ACME-811", "ACME-812", "ACME-813")
		for _, slot := range slots(t, pool) {
			if slot.WaitsSince != nil {
				t.Errorf("runnable %s has wait mark %v, want none: a post-review prerequisite holds no work", slot.Issue, slot.WaitsSince)
			}
		}
	})
}

// The migration can already be recorded when a second project upgrades, and remains recorded
// across rollback. The first pass, not every boot, takes that project's legacy runs into the rule.
func TestRunsInFlightAtTheReleaseContinue(t *testing.T) {
	t.Parallel()
	for _, ceiling := range []int{0, 1} {
		for _, catchUp := range []bool{false, true} {
			t.Run(fmt.Sprintf("deferred legacy acceptance/cap=%d/catch-up=%t", ceiling, catchUp), func(t *testing.T) {
				pool := migratedPool(t)
				admission := quiet(t, ceiling)
				p0Tree(t, pool, "LEGION-850", "b", record.P2)
				if ceiling != 0 {
					seedSlotted(t, pool, "LEGION-851", "a")
				}
				p0Queued(t, pool, "LEGION-852", "c", record.P0, nil)
				if catchUp {
					admission.HoldForCatchUp("LEGION-850")
				}
				listed := []dispatch.IssueSummary{
					{Key: "LEGION-850", ResolvedRepo: "acme/widgets", Title: "LEGION-850",
						Status: "needs_review", Rank: "b", HandedOver: handed, LastSeq: 2},
					{Key: "LEGION-852", ResolvedRepo: "acme/widgets", Title: "LEGION-852",
						Status: "todo", Rank: "c", HandedOver: handed},
				}
				if ceiling != 0 {
					listed = append(listed, dispatch.IssueSummary{Key: "LEGION-851", ResolvedRepo: "acme/widgets",
						Title: "LEGION-851", Status: "in_progress", Rank: "a", HandedOver: handed, LastSeq: 1})
				}
				reconcileWithPosition(t, pool, admission, listed, 5, 0, false)
				permit := issue(t, pool, "LEGION-850").RunPermit
				if permit == nil || !admission.held("LEGION-850") || holdsSlot(t, pool, "LEGION-850") {
					t.Fatal("deferred legacy acceptance must have permission, a consumer hold and no row")
				}
				position := intake.DispatchConsumerPosition{AckFloorStream: 5}
				rollback := errors.New("roll back the caught-up release")
				err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
					ctx, settle := intake.OpenSettlers(ctx, admission)
					if _, err := admission.Apply(ctx, tx, position); err != nil {
						return err
					}
					if err := settle(ctx, tx); err != nil {
						return err
					}
					return rollback
				})
				if !errors.Is(err, rollback) || !admission.held("LEGION-850") || holdsSlot(t, pool, "LEGION-850") {
					t.Fatalf("rolled-back release lost its hold or kept its row: %v", err)
				}
				// An unrelated fact must not inherit the rolled-back release's effective holds.
				if _, err := intake.ApplyFact(t.Context(), pool, "dispatch", "still-held", intake.DispatchIssue{
					Key: "LEGION-852", ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated",
					Status: "todo", Title: "A title edit while another root is held", Rank: "c", HandedOver: true,
				}, admission.engine, admission); err != nil {
					t.Fatal(err)
				}
				if holdsSlot(t, pool, "LEGION-850") {
					t.Fatal("a later fact inherited the rolled-back hold release")
				}
				// Use the real fact boundary without answering its rank ask or polling afterwards.
				if _, err := intake.ApplyFact(t.Context(), pool, "dispatch", "caught-up", position, admission); err != nil {
					t.Fatal(err)
				}
				got := issue(t, pool, "LEGION-850")
				if admission.held(got.Key) || !record.Continues(got) || *got.RunPermit != *permit ||
					holdsSlot(t, pool, got.Key) == catchUp {
					t.Fatalf("release committed permit %+v, row %t, consumer hold %t; catch-up hold %t",
						got.RunPermit, holdsSlot(t, pool, got.Key), admission.held(got.Key), catchUp)
				}
				if record.Continues(issue(t, pool, "LEGION-852")) || holdsSlot(t, pool, "LEGION-852") || len(startsOf(t, pool, "LEGION-852")) != 0 {
					t.Fatal("the release admitted new work under its stale rank")
				}
				wantCount := ceiling
				if !catchUp {
					wantCount++
				}
				if held := slots(t, pool); len(held) != wantCount {
					t.Fatalf("release counted %d rows, want %d: %+v", len(held), wantCount, held)
				}
			})
		}
	}
	t.Run("a rolled-back cutover is retried", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 0)
		p0Tree(t, pool, "LEGION-853", "a", record.P2)
		rollback := errors.New("roll back the first cutover")
		err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			ctx, settle := intake.OpenSettlers(ctx, admission)
			if _, err := admission.Apply(ctx, tx, intake.ControllerTick{}); err != nil {
				return err
			}
			if err := settle(ctx, tx); err != nil {
				return err
			}
			return rollback
		})
		if !errors.Is(err, rollback) || record.Continues(issue(t, pool, "LEGION-853")) || holdsSlot(t, pool, "LEGION-853") {
			t.Fatalf("rolled-back first pass left durable permission or capacity: %v", err)
		}
		if _, err := intake.ApplyFact(t.Context(), pool, "controller", "retry-cutover", intake.ControllerTick{}, admission); err != nil {
			t.Fatal(err)
		}
		if got := issue(t, pool, "LEGION-853"); !record.Continues(got) || !holdsSlot(t, pool, got.Key) {
			t.Fatalf("retry skipped the rolled-back cutover: %+v", got.RunPermit)
		}
	})
	pool := migratedPool(t)
	first := ruledAdmission(t, 0, record.MainRule, silent())
	seedSlottedInPhase(t, pool, acmeProject, "ACME-830", "a", phase.Implementing, nil)
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().ClearRunPermit(t.Context(), tx, "ACME-830", 1); err != nil {
			t.Fatal(err)
		}
	})
	tickThrough(t, pool, first, "first-project-upgrade")
	if !record.Continues(issue(t, pool, "ACME-830")) {
		t.Fatal("first project did not take its legacy slot holder into the rule")
	}

	// Another project's old daemon starts these after the shared migration has run.
	seedSlottedInPhase(t, pool, testProject, "LEGION-830", "a", phase.Implementing, nil)
	releaseForWaitAt(t, pool, "LEGION-830", fixedNow.Add(-time.Hour))
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().ClearRunPermit(t.Context(), tx, "LEGION-830", 1); err != nil {
			t.Fatal(err)
		}
	})
	admission := quiet(t, 0)
	oweMemberStart(t, pool, "LEGION-830", "LEGION-830", phase.Implementing)
	p0Queued(t, pool, "LEGION-831", "b", record.P0, nil)
	// The old release kept no row in unbound acceptance, and the run owes no start. It must
	// still count as runnable at upgrade rather than disappearing from the ceiling's count.
	p0Tree(t, pool, "LEGION-832", "c", record.P2)
	p0Queued(t, pool, "LEGION-833", "d", record.P0, func(issue *record.Issue) {
		issue.Phase, issue.Generation, issue.HandedOverFrom = phase.Accepting, 2, "LEGION-OLD"
	})
	tick(t, pool, admission, "later-project-upgrade")
	if got := issue(t, pool, "LEGION-830"); !record.Continues(got) || !holdsSlot(t, pool, got.Key) {
		t.Fatalf("later upgrade left run %+v without its continuation row", got)
	}
	for _, key := range []string{"LEGION-831", "LEGION-833"} {
		if record.Continues(issue(t, pool, key)) || holdsSlot(t, pool, key) {
			t.Fatalf("cutover treated never-admitted %s as a continuation", key)
		}
	}
	if got := issue(t, pool, "LEGION-832"); !record.Continues(got) || !holdsSlot(t, pool, got.Key) {
		t.Fatalf("legacy acceptance without an owed start was not counted: permit %+v", got.RunPermit)
	}

	// A new generation after this project's cutover owes its first start, but phase alone must
	// not grant it permission at a later pass or a daemon reconstruction.
	inTx(t, pool, func(tx pgx.Tx) {
		r := record.NewStore()
		got, err := r.Issue(t.Context(), tx, "LEGION-830")
		if err != nil {
			t.Fatal(err)
		}
		got.Generation++
		if err := r.PutIssue(t.Context(), tx, *got); err != nil {
			t.Fatal(err)
		}
		if err := r.ReleaseSlot(t.Context(), tx, got.Key); err != nil {
			t.Fatal(err)
		}
		if err := workflow.StartOrOwe(t.Context(), tx, r, got.Key, record.SuperviseRequest{Op: "start", Tree: got.Tree,
			Role: claim.RoleImplementer, Phase: phase.Implementing, Generation: got.Generation, Entry: 1, Task: "new generation"}, fixedNow); err != nil {
			t.Fatal(err)
		}
	})
	tick(t, pool, quiet(t, 0), "new-daemon-same-project")
	if got := issue(t, pool, "LEGION-830"); record.Continues(got) || holdsSlot(t, pool, got.Key) {
		t.Fatal("a later boot inferred permission from a new generation's working phase")
	}

	// The approved way back clears both permits and the selected project's cutover row. Its
	// earlier writer may advance a generation, so roll-forward grants fresh admission permission,
	// never the force attribution that existed before rollback.
	inTx(t, pool, func(tx pgx.Tx) {
		if _, err := record.NewStore().GrantRunPermit(t.Context(), tx, "LEGION-830", record.RunPermit{Generation: 2,
			GrantedAt: fixedNow, Source: record.RunPermitForce, Owner: "old-owner"}); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), `update issues set run_permit_generation = null, run_permit_granted_at = null,
			run_permit_source = null, run_permit_owner = null, run_permit_session = null where project = $1`, testProject); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), `delete from run_permit_cutovers where project = $1`, testProject); err != nil {
			t.Fatal(err)
		}
	})
	tick(t, pool, quiet(t, 0), "roll-forward")
	got := issue(t, pool, "LEGION-830")
	if !record.Continues(got) || !holdsSlot(t, pool, got.Key) || got.RunPermit.Source != record.RunPermitAdmission || got.RunPermit.Owner != "" {
		t.Fatalf("roll-forward restored %+v, want fresh admission permission and a row", got.RunPermit)
	}
	if !record.Continues(issue(t, pool, "ACME-830")) {
		t.Fatal("another project's rollback cleared the first project's permit")
	}
}

func TestEndsOfARunEndItsPermit(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"done", "triage", "backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 0)
			seedSlotted(t, pool, "LEGION-840", "a")
			tick(t, pool, admission, "take-permission")
			before := issue(t, pool, "LEGION-840").RunPermit
			if before == nil {
				t.Fatal("fixture has no started run permission")
			}
			apply(t, pool, admission, "remove-label", intake.DispatchIssue{Key: "LEGION-840", ResolvedRepo: "acme/widgets",
				Seq: 2, Type: "issue.updated", Status: "in_progress", Title: "run", Rank: "a", HandedOver: false}, admission.engine)
			if got := issue(t, pool, "LEGION-840"); !record.Continues(got) || got.RunPermit == nil || *got.RunPermit != *before {
				t.Fatalf("removing a started root's label ended permission: %+v", got.RunPermit)
			}
			apply(t, pool, admission, "leave", intake.DispatchIssue{Key: "LEGION-840", ResolvedRepo: "acme/widgets", Seq: 3,
				Type: "issue.updated", Status: status, Title: "run", Rank: "a", HandedOver: false}, admission.engine)
			if got := issue(t, pool, "LEGION-840"); got.RunPermit != nil || record.Continues(got) {
				t.Fatalf("%s left permission %+v", status, got.RunPermit)
			}
		})
	}
	t.Run("label removal preserves a person wait", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 0)
		const root = "LEGION-842"
		seedSlotted(t, pool, root, "a")
		seedArchitectClaim(t, pool, root, true)
		seedHandBack(t, pool, root, "ask-person", 5)
		tick(t, pool, admission, "person-wait")
		before := issue(t, pool, root)
		if !before.AwaitingPerson() || !record.Continues(before) {
			t.Fatalf("fixture did not enter a permitted person wait: %+v", before)
		}
		apply(t, pool, admission, "person-label-off", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 10,
			Type: "issue.updated", Status: "in_progress", Title: root, Rank: "a", HandedOver: false}, admission.engine)
		if got := issue(t, pool, root); !got.AwaitingPerson() || !record.Continues(got) || holdsSlot(t, pool, root) {
			t.Fatalf("label removal changed the permitted person wait: phase %s, permit %+v", got.Phase, got.RunPermit)
		}
	})
	t.Run("new generation ends even force permission", func(t *testing.T) {
		pool := migratedPool(t)
		seedSlotted(t, pool, "LEGION-841", "a")
		inTx(t, pool, func(tx pgx.Tx) {
			r := record.NewStore()
			if err := r.ClearRunPermit(t.Context(), tx, "LEGION-841", 1); err != nil {
				t.Fatal(err)
			}
			if _, err := r.GrantRunPermit(t.Context(), tx, "LEGION-841", record.RunPermit{Generation: 1, GrantedAt: fixedNow,
				Source: record.RunPermitForce, Owner: "owner"}); err != nil {
				t.Fatal(err)
			}
			got, err := r.Issue(t.Context(), tx, "LEGION-841")
			if err != nil {
				t.Fatal(err)
			}
			got.Generation++
			if err := r.PutIssue(t.Context(), tx, *got); err != nil {
				t.Fatal(err)
			}
		})
		if got := issue(t, pool, "LEGION-841"); got.RunPermit != nil || record.Continues(got) {
			t.Fatalf("new generation kept stale permission %+v", got.RunPermit)
		}
	})
	// A row stands only for a permitted run. A counted child re-entered at a new generation gives
	// its old row back, waits at the full ceiling as a new run, and is admitted once room comes.
	t.Run("a counted child's re-entry gives back its row and waits for first admission", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		const root, holder, child = "LEGION-843", "LEGION-844", "LEGION-845"
		slottedRoot(t, pool, root, phase.Accepting, "needs_review", "A", 0)
		seedGate(t, pool, record.DesignGate{Issue: root, ArtifactID: "spec-" + root, LatestVersion: 1, ApprovedVersion: new(1)})
		seedSlottedInPhase(t, pool, testProject, holder, "B", phase.Implementing, nil)
		capMember(t, pool, root, child, phase.Implementing, "in_progress", "C")
		tick(t, pool, admission, "cutover")
		assertRowHolders(t, pool, root, holder, child)

		apply(t, pool, admission, "child-todo", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 30,
			Type: "issue.updated", Status: "todo", Title: child, Rank: "C", Parent: root, HandedOver: true}, admission.engine)
		if got := issue(t, pool, child); got.Phase != phase.Admitted || got.Generation != 2 || record.Continues(got) || holdsSlot(t, pool, child) {
			t.Fatalf("the re-entered child = phase %s, generation %d, permit %+v on slots %+v; want a new run holding no row",
				got.Phase, got.Generation, got.RunPermit, slots(t, pool))
		}
		assertRowHolders(t, pool, root, holder)

		closeTree(t, pool, admission, "holder-ends", holder, "B")
		got := issue(t, pool, child)
		if got.Phase != phase.Planning || !holdsSlot(t, pool, child) || !record.Continues(got) ||
			got.RunPermit.Generation != 2 || got.RunPermit.Source != record.RunPermitAdmission {
			t.Fatalf("the re-entered child once room came = phase %s, permit %+v on slots %+v; want its first admission at generation 2",
				got.Phase, got.RunPermit, slots(t, pool))
		}
		assertRowHolders(t, pool, root, child)
	})
	// A child handed over while its project was paused carries its old tree's row into its new
	// generation. The first pass after the pause gives that row back rather than counting it for
	// the new run, so the new root waits at the full ceiling, and is admitted once room comes.
	t.Run("a hand-over's new generation gives back its carried row and waits for first admission", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 1)
		const holder, oldRoot, carried = "LEGION-846", "LEGION-847", "LEGION-848"
		seedSlotted(t, pool, holder, "A")
		seedSlottedInPhase(t, pool, testProject, oldRoot, "B", phase.Implementing, nil)
		capMember(t, pool, oldRoot, carried, phase.Implementing, "in_progress", "C")
		takeSlot(t, pool, carried)
		tick(t, pool, admission, "cutover")
		assertRowHolders(t, pool, holder, oldRoot, carried)

		pause := pauseTestProject(t, pool, fixedNow)
		until := fixedNow.Add(time.Hour)
		closed := issue(t, pool, oldRoot)
		closed.Phase, closed.Status, closed.DispatchStatus, closed.LingerUntil = phase.Done, "done", "done", &until
		putIssue(t, pool, closed)
		inTx(t, pool, func(tx pgx.Tx) {
			if err := record.NewStore().PutHandover(t.Context(), tx, record.Handover{Issue: carried, Tree: oldRoot, Generation: 1}); err != nil {
				t.Fatal(err)
			}
		})
		apply(t, pool, admission, "handover", intake.DispatchIssue{Key: carried, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated",
			Status: "todo", Title: carried, Parent: oldRoot, Rank: "C", HandedOver: true, DaemonActor: true}, pnLingering())
		got := issue(t, pool, carried)
		if got.Tree != carried || got.Generation != 2 || got.HandedOverFrom != oldRoot || record.Continues(got) || !holdsSlot(t, pool, carried) {
			t.Fatalf("the handed-over child = tree %s, generation %d, from %q, permit %+v on slots %+v; want a new root carrying only its old row",
				got.Tree, got.Generation, got.HandedOverFrom, got.RunPermit, slots(t, pool))
		}

		endTestPause(t, pool, pause, fixedNow)
		tick(t, pool, admission, "resumed")
		got = issue(t, pool, carried)
		if holdsSlot(t, pool, carried) || record.Continues(got) || got.Status != "todo" || got.HandedOverFrom != oldRoot {
			t.Fatalf("the carried root after the pause = status %s, from %q, permit %+v on slots %+v; want its old row given back and its first admission held",
				got.Status, got.HandedOverFrom, got.RunPermit, slots(t, pool))
		}
		assertRowHolders(t, pool, holder)

		closeTree(t, pool, admission, "holder-ends", holder, "A")
		got = issue(t, pool, carried)
		if !holdsSlot(t, pool, carried) || !record.Continues(got) || got.RunPermit.Generation != 2 ||
			got.RunPermit.Source != record.RunPermitAdmission || got.HandedOverFrom != "" {
			t.Fatalf("the carried root once room came = from %q, permit %+v on slots %+v; want its first admission at generation 2",
				got.HandedOverFrom, got.RunPermit, slots(t, pool))
		}
	})
}
