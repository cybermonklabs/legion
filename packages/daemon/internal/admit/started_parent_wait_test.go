package admit

import (
	"bytes"
	"cmp"
	"context"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The started parent most cases here drive, the Dispatch child that holds it, and an issue of
// another tree that holds the cap's one slot where a case needs the cap full.
const (
	spParent = "LEGION-300"
	spChild  = "LEGION-301"
	spFiller = "LEGION-390"
)

// spMergeLine is the line that asks the implementer to end its forward-merge comment with the full
// test round it owes, which no task of a parent carries: the return asks for no forward merge
// (dispatch://INFRA-3320 R12).
const spMergeLine = "`children merged: full test round`"

// spPass runs one admission pass over the stored state in a transaction of its own, which settles
// the runs its moves end and whose commit runs the pass's commit hooks, as the pass every fact runs
// does (intake.ApplyFact).
func spPass(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	spPassBeforeRank(t, pool, admission)
	drainRank(t, pool, admission)
}

func spPassBeforeRank(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), countedFixturePool(pool), func(ctx context.Context, tx pgx.Tx) error {
		ctx, settle := intake.OpenSettlers(ctx, admission)
		if _, _, err := (&operation{Admission: admission}).promote(ctx, tx); err != nil {
			return err
		}
		return settle(ctx, tx)
	}); err != nil {
		t.Fatalf("the admission pass: %v", err)
	}
}

// spSeedParent records key as the root of a running tree standing in at, at the status that
// phase shows, holding an admission slot where slotted, with shape for whatever else the record
// carries.
func spSeedParent(t *testing.T, pool *pgxpool.Pool, key string, at phase.Phase, slotted bool, shape func(*record.Issue)) {
	t.Helper()
	status := cmp.Or(workflow.PhaseStatus(at), "in_progress")
	if slotted {
		seedStarted(t, pool, key, at, func(issue *record.Issue) {
			issue.Status = status
			if shape != nil {
				shape(issue)
			}
		})
		return
	}
	issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: key, Tree: key, Phase: at, Generation: 1, Status: status, Rank: key, HandedOver: true}
	if shape != nil {
		shape(&issue)
	}
	putIssue(t, pool, issue)
	seedLifecycle(t, pool, key)
}

// A child's first start records its ancestors' runs if they have none. Preserve the
// parent's existing completion rules so the test does not pick up task attestations.
func spSeedRunBeforeAttestations(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	parent := issue(t, pool, key)
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().MarkRunStarted(t.Context(), tx, key, parent.Generation, parent.Tree, fixedNow.Add(-time.Hour), false); err != nil {
			t.Fatalf("record the existing run of %s: %v", key, err)
		}
	})
}

// spWaiting records key as the root of a running tree waiting in awaiting_children, holding no
// slot, with the start it held, its task and its reason, and the moment the wait began, as the
// move leaves a parent.
func spWaiting(t *testing.T, pool *pgxpool.Pool, key string, start phase.Phase, task, reason string, shape func(*record.Issue)) time.Time {
	t.Helper()
	waited := fixedNow.Add(-2 * time.Hour)
	spSeedParent(t, pool, key, phase.AwaitingChildren, false, func(issue *record.Issue) {
		issue.ChildrenWait = &record.ChildrenWait{Start: start, Task: task, Reason: reason, Since: waited}
		issue.ChildrenWaitedAt = &waited
		if shape != nil {
			shape(issue)
		}
	})
	return waited
}

// spMirror writes what Dispatch says of key now — its status, its parent and the keys it waits
// on — at sequence seq, which a later write must pass to replace it: seedMirrorChild's row at a
// later sequence, for a test that changes what Dispatch shows.
func spMirror(t *testing.T, pool *pgxpool.Pool, key, status, parent string, seq int64, waits ...string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		reading := record.DispatchReading{Key: key, Project: testProject, Seq: seq,
			Status: record.Carry(status), Parent: record.Carry(parent), Blockers: record.Carry(waits)}
		if err := record.NewStore().PutDispatchIssue(context.Background(), tx, reading); err != nil {
			t.Fatalf("write the mirror of %s: %v", key, err)
		}
	})
}

// spSeedPhase records one phases row.
func spSeedPhase(t *testing.T, pool *pgxpool.Pool, row record.PhaseRow) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutPhase(context.Background(), tx, row); err != nil {
			t.Fatalf("record the %s's phases row of %s: %v", row.Role, row.Issue, err)
		}
	})
}

// spNotices is every awaiting-children notice queued for key, in outbox order.
func spNotices(t *testing.T, pool *pgxpool.Pool, key string) []record.Notice {
	t.Helper()
	return gateNotices(t, pool, key, workflow.AwaitingChildrenNoticeKind)
}

func spNoChildStop(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	var count int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1
		and (kind = 'phase_ended' or (kind = 'supervise' and payload->>'op' = 'retire_task'))`, key).Scan(&count); err != nil {
		t.Fatalf("count child-triggered stops of %s: %v", key, err)
	}
	if count != 0 {
		t.Fatalf("child-triggered stops of %s = %d, want none", key, count)
	}
}

// spLine is the project's waiting line as the pass judges it (blockers.JudgeLine over the stored
// state), entry by entry, with the kind and the part each stands in.
func spLine(t *testing.T, pool *pgxpool.Pool) []record.LineEntry {
	t.Helper()
	var line []record.LineEntry
	inTx(t, pool, func(tx pgx.Tx) {
		records, ctx := record.NewStore(), context.Background()
		issues, err := records.LiveIssues(ctx, tx, testProject)
		if err != nil {
			t.Fatalf("list issues: %v", err)
		}
		slots, err := records.Slots(ctx, tx)
		if err != nil {
			t.Fatalf("list slots: %v", err)
		}
		facts, err := record.ReadLineFacts(ctx, tx, records, testProject, issues, nil)
		if err != nil {
			t.Fatalf("read the line facts: %v", err)
		}
		if _, _, line, _, err = blockers.JudgeLine(ctx, tx, records, testProject, issues, slots, facts, nil, fixedNow); err != nil {
			t.Fatalf("judge the waiting line: %v", err)
		}
	})
	return line
}

// spEntry is key's entry of line, nil where it stands in none.
func spEntry(line []record.LineEntry, key string) *record.LineEntry {
	for i := range line {
		if line[i].Issue.Key == key {
			return &line[i]
		}
	}
	return nil
}

func TestOpeningAChildDoesNotInterruptTheParent(t *testing.T) {
	t.Parallel()
	t.Run("accepting remains open for sign-off", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		spSeedParent(t, pool, spParent, phase.Accepting, false, nil)
		seedGate(t, pool, record.DesignGate{Issue: spParent, ArtifactID: "spec-" + spParent, LatestVersion: 1, ApprovedVersion: new(1)})
		spSeedRunBeforeAttestations(t, pool, spParent)
		seedPullRequest(t, pool, spParent, 42, record.PullRequestOpen)

		moveChild(t, pool, admission, "child-opened", spChild, spParent, "todo", 1)

		if got := issue(t, pool, spParent); got.Phase != phase.Accepting || got.Status != "needs_review" || got.ChildrenWait != nil {
			t.Fatalf("the parent = phase %s, status %s, wait %+v; want accepting, needs_review, no wait", got.Phase, got.Status, got.ChildrenWait)
		}
		if told := spNotices(t, pool, spParent); len(told) != 0 {
			t.Fatalf("awaiting-children notices = %+v, want none", told)
		}
		if told := childrenFirstNotices(t, pool, spParent); len(told) != 0 {
			t.Fatalf("children-first notices = %+v, want none for a started parent", told)
		}
		pwStatuses(t, pool, spParent, nil)
		spNoChildStop(t, pool, spParent)

		by, generation, entry := rootArchitectsRead(t, pool, spParent)
		if entry.Starts == 0 {
			t.Fatal("the accepting parent has no open entry to sign off on")
		}
		signOff := intake.SignOff{Issue: spParent, By: by, Generation: generation, Entry: entry}
		refused := pwApply(t, pool, admission, "api", "sign-off-child-open", signOff)
		pwRefused(t, refused, "SIGNOFF_CHILD_IN_WORKFLOW", "the sign-off with a child in the workflow")
		if !strings.Contains(refused.Refusal.Message, spChild) {
			t.Fatalf("the sign-off refusal = %q, want the child", refused.Refusal.Message)
		}
		state := pnState(t, pool, admission)
		if why := state.Issues[spParent].Why; why == nil || !strings.Contains(why.Reason, "Sign-off waits for child work: "+spChild) {
			t.Fatalf("state of the unslotted accepting parent says %+v, want the child that holds sign-off", why)
		}
		if got, after := issue(t, pool, spParent), openStepOf(t, pool, spParent); got.Phase != phase.Accepting ||
			got.ChildrenWait != nil || after != entry {
			t.Fatalf("the refused sign-off left phase %s, wait %+v and entry %+v; want acceptance on %+v", got.Phase, got.ChildrenWait, after, entry)
		}
		if starts := pwWorkerStarts(t, pool, spParent); len(starts) != 0 {
			t.Fatalf("worker starts after the refused sign-off = %+v, want none", starts)
		}

		moveChild(t, pool, admission, "child-closed", spChild, spParent, "done", 2)
		pwApplied(t, pool, admission, "api", "sign-off-child-closed", signOff)
		spPass(t, pool, admission)
		assertRetroStarted(t, pool, spParent, "after signing off on the same entry with the child closed")
		if told := spNotices(t, pool, spParent); len(told) != 0 {
			t.Fatalf("awaiting-children notices = %+v, want none for acceptance that already started", told)
		}
		spNoChildStop(t, pool, spParent)
	})

	t.Run("the same owed retry becomes runnable when its slot frees", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 1)
		seedStarted(t, pool, spFiller, phase.Implementing, nil)
		spSeedParent(t, pool, spParent, phase.Testing, false, nil)
		seedPullRequest(t, pool, spParent, 42, record.PullRequestOpen)
		const retried = "Continue LEGION-300. Issue: LEGION-300. Phase: testing. Reason: retry held phase."
		token := pwRoleToken(t, spParent, claim.RoleTester)
		spSeedPhase(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleTester, Claim: token})
		seedEntryRun(t, pool, spParent, claim.RoleTester, record.RunEntry{Entry: 2,
			Task: "Continue LEGION-300. Issue: LEGION-300. Phase: testing.", Given: retried}, fixedNow.Add(-time.Hour))
		inTx(t, pool, func(tx pgx.Tx) {
			if err := workflow.StartOrOwe(t.Context(), tx, record.NewStore(), spParent, record.SuperviseRequest{Op: "start",
				Tree: spParent, Role: claim.RoleTester, Task: retried, Generation: 1, Phase: phase.Testing, Entry: 2, ResendEntry: true}, fixedNow); err != nil {
				t.Fatalf("owe the tester's start: %v", err)
			}
		})
		want := midPhaseStart{role: claim.RoleTester, task: retried, needsSlot: true}
		if starts := startsOf(t, pool, spParent); !slices.Equal(starts, []midPhaseStart{want}) {
			t.Fatalf("the tester's starts before the child opens = %+v, want %+v", starts, want)
		}
		original, _ := keptWorkerStart(t, pool, spParent, claim.RoleTester)

		moveChild(t, pool, admission, "child-opened", spChild, spParent, "backlog", 1)

		if got := issue(t, pool, spParent); got.Phase != phase.Testing || got.ChildrenWait != nil {
			t.Fatalf("the parent = phase %s, wait %+v; want testing without a child wait", got.Phase, got.ChildrenWait)
		}
		stillOwed, _ := keptWorkerStart(t, pool, spParent, claim.RoleTester)
		if starts := startsOf(t, pool, spParent); !slices.Equal(starts, []midPhaseStart{want}) || stillOwed != original {
			t.Fatalf("the tester's starts with its child open = %+v, want the same owed start %d: %+v", starts, original, want)
		}

		filler := issue(t, pool, spFiller)
		filler.Phase, filler.Status = phase.Accepting, "needs_review"
		putIssue(t, pool, filler)
		spPass(t, pool, admission)

		runnable, _ := keptWorkerStart(t, pool, spParent, claim.RoleTester)
		if starts := startsOf(t, pool, spParent); len(starts) != 1 || !starts[0].claimable ||
			starts[0].role != claim.RoleTester || starts[0].task != retried || runnable != original {
			t.Fatalf("the tester's starts after the slot frees = %+v, want start %d runnable with its original task", starts, original)
		}
		spNoChildStop(t, pool, spParent)
	})

	t.Run("a released worker is not called back to stop", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		token := pwMidPhase(t, pool, spParent, phase.Implementing, supervise.StateSuspended, supervise.SuspendedByReleased)

		moveChild(t, pool, admission, "child-opened", spChild, spParent, "backlog", 1)

		if got := issue(t, pool, spParent); got.Phase != phase.Implementing || got.ChildrenWait != nil {
			t.Fatalf("the parent = phase %s, wait %+v; want its existing implementing entry", got.Phase, got.ChildrenWait)
		}
		if state, by := pwClaimState(t, pool, token); state != supervise.StateSuspended || by != supervise.SuspendedByReleased {
			t.Fatalf("the implementer's claim = %s by %q, want it still suspended by pod release", state, by)
		}
		if starts := pwWorkerStarts(t, pool, spParent); len(starts) != 0 {
			t.Fatalf("worker starts = %+v, want the released worker left alone", starts)
		}
		spNoChildStop(t, pool, spParent)
	})
}

func TestAnAcceptingDefaultParentGivesItsSlotBackWhileItsChildHoldsSignOff(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := pwAdmission(t, 1)
	const parent, child, unstarted = "LEGION-200", "LEGION-201", "LEGION-199"
	kept := reviewedRoot(t, pool, parent, 0)
	spSeedRunBeforeAttestations(t, pool, parent)
	approve(t, pool, admission, parent)
	assertSlots(t, pool, []record.Slot{kept})
	seedArchitectClaim(t, pool, parent, true)
	by, generation, entry := rootArchitectsRead(t, pool, parent)
	if entry.Starts == 0 {
		t.Fatal("the parent has no accepting entry to sign off on")
	}
	signOff := intake.SignOff{Issue: parent, By: by, Generation: generation, Entry: entry}
	architectBefore := architectOps(t, pool, parent)
	workersBefore := pwWorkerStarts(t, pool, parent)
	var logged testlog.Buffer
	admission.log = slog.New(slog.NewJSONHandler(&logged, nil))

	moveChild(t, pool, admission, "child-opened", child, parent, "backlog", 1)
	tick(t, pool, admission, "pass-after-the-child-opened")

	got := issue(t, pool, parent)
	if holdsSlot(t, pool, parent) || got.ReleasedForWaitAt == nil {
		t.Fatalf("%s stands in %s, has slot %t and release mark %v while %s holds its sign-off; want no slot and a release mark",
			parent, got.Phase, holdsSlot(t, pool, parent), got.ReleasedForWaitAt, child)
	}
	releases, _ := passRecords(t, bytes.NewBufferString(logged.String()))
	wantRelease := record.SlotTaken{Issue: parent, Reason: record.TakenChildrenWait}
	if len(releases) != 1 || !slices.Equal(releases[0].Taken, []record.SlotTaken{wantRelease}) {
		t.Fatalf("slot releases = %+v, want one release for waiting on a child", releases)
	}
	binding := *got.LiveSlotBinding()
	binding.Owed = true
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().BindSlot(t.Context(), tx, parent, binding); err != nil {
			t.Fatalf("record the parent's owed slot: %v", err)
		}
	})
	tick(t, pool, admission, "pass-with-an-owed-slot")
	assertSlots(t, pool, nil)
	open := pwApply(t, pool, admission, "api", "sign-off-child-unreleased", signOff)
	pwRefused(t, open, "SIGNOFF_CHILD_OPEN", "the sign-off before the child is released")
	if !strings.Contains(open.Refusal.Message, "releases its admission slot") {
		t.Fatalf("refusal = %q, want it to say the parent releases its admission slot", open.Refusal.Message)
	}
	assertSlots(t, pool, nil)

	releaseChild(t, pool, admission, "release-child", child, parent, 2)
	tick(t, pool, admission, "pass-after-the-child-started")
	assertRowHolders(t, pool, child)
	standsIn(t, pool, child, phase.Planning, "the released child starts using the parent's former slot")
	if start, marked := keptWorkerStart(t, pool, child, claim.RolePlanner); !marked {
		t.Fatalf("the child's planner start %d does not require the slot it just took", start)
	}
	inWorkflow := pwApply(t, pool, admission, "api", "sign-off-child-working", signOff)
	pwRefused(t, inWorkflow, "SIGNOFF_CHILD_IN_WORKFLOW", "the sign-off while the child is working")
	if blocked, found := pnBlocked(pnState(t, pool, admission), parent); !found || !slices.Equal(blocked, []string{child}) {
		t.Fatalf("state lists %s waiting on %v (present: %v), want %s", parent, blocked, found, child)
	}
	if got, after := issue(t, pool, parent), openStepOf(t, pool, parent); got.Phase != phase.Accepting ||
		got.Status != "needs_review" || got.ChildrenWait != nil || after != entry {
		t.Fatalf("while its child works, %s = phase %s, status %s, saved start %+v, entry %+v; want the same accepting entry %+v",
			parent, got.Phase, got.Status, got.ChildrenWait, after, entry)
	}
	if ops, workers := architectOps(t, pool, parent), pwWorkerStarts(t, pool, parent); !slices.Equal(ops, architectBefore) || !slices.Equal(workers, workersBefore) {
		t.Fatalf("the wait changed the parent's architect operations from %v to %v or worker starts from %+v to %+v",
			architectBefore, ops, workersBefore, workers)
	}
	spNoChildStop(t, pool, parent)

	seedWaiting(t, pool, unstarted, "A")
	if queued := spEntry(spLine(t, pool), unstarted); queued == nil || queued.Kind != record.LineQueuedRoot {
		t.Fatalf("%s stands in the line as %+v, want an eligible new root competing for the next free slot", unstarted, queued)
	}
	moveChild(t, pool, admission, "child-closed", child, parent, "done", 3)
	tick(t, pool, admission, "pass-after-the-child-closed")
	assertRowHolders(t, pool, parent)
	if got, after := issue(t, pool, parent), openStepOf(t, pool, parent); got.ReleasedForWaitAt != nil || after != entry {
		t.Fatalf("on taking its slot back, the parent has release mark %v and entry %+v; want no mark and the same entry %+v",
			got.ReleasedForWaitAt, after, entry)
	}
	if blocked, found := pnBlocked(pnState(t, pool, admission), parent); found {
		t.Fatalf("parent still appears blocked by %v after its child closed", blocked)
	}
	if ops, workers := architectOps(t, pool, parent), pwWorkerStarts(t, pool, parent); !slices.Equal(ops, architectBefore) || !slices.Equal(workers, workersBefore) {
		t.Fatalf("reclaiming the slot changed the parent's architect operations from %v to %v or worker starts from %+v to %+v",
			architectBefore, ops, workersBefore, workers)
	}
	spNoChildStop(t, pool, parent)

	if result := pwApply(t, pool, admission, "api", "sign-off-child-closed", signOff); result.Refusal != nil || result.Duplicate || result.Unspent {
		t.Fatalf("sign-off once the child closed = %+v, want an accepted fact", result)
	}
	spPass(t, pool, admission)
	assertRetroStarted(t, pool, parent, "after signing off on the same entry with the child closed")
	if ops, workers := architectOps(t, pool, parent), pwWorkerStarts(t, pool, parent); !slices.Equal(ops, architectBefore) ||
		len(workers) != len(workersBefore)+1 || !slices.Equal(workers[:len(workersBefore)], workersBefore) {
		t.Fatalf("sign-off queued architect operations %v and worker starts %+v; want the same architect operations %v and one retro start after %+v",
			ops, workers, architectBefore, workersBefore)
	}
	assertRowHolders(t, pool, parent)
}

func TestSignOffAndAdmissionUseTheAcceptingRunsPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		pull *int
		wait bool
	}{
		{name: "the run names a different open pull request", pull: new(43), wait: true},
		{name: "the run names no pull request", wait: true},
		{name: "the run names the merged pull request", pull: new(42)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := pwAdmission(t, 1)
			const parent, child = "LEGION-200", "LEGION-201"
			kept := reviewedRoot(t, pool, parent, 0)
			approve(t, pool, admission, parent)
			assertSlots(t, pool, []record.Slot{kept})
			by, generation, entry := rootArchitectsRead(t, pool, parent)
			pwPullRequest(t, pool, parent, record.PullRequestMerged)
			pwPullRequestNumbered(t, pool, parent, 43, record.PullRequestOpen)
			seedMirrorChild(t, pool, child, "backlog", parent)
			spNameRunPullRequest(t, pool, parent, generation, entry, tc.pull)
			inTx(t, pool, func(tx pgx.Tx) {
				ctx := t.Context()
				pr, err := record.NewStore().MergePullRequestRow(ctx, tx, parent)
				if err != nil || !record.IssueMerged(pr) || pr.Number != 42 {
					t.Fatalf("the issue-level pull request = %+v, %v, want merged #42", pr, err)
				}
				refusal, _, err := admission.engine.SignOffRefusal(ctx, tx,
					intake.SignOff{Issue: parent, By: by, Generation: generation, Entry: entry})
				if err != nil || (tc.wait && (refusal == nil || refusal.Code != "SIGNOFF_CHILD_OPEN")) || (!tc.wait && refusal != nil) {
					t.Fatalf("sign-off refusal = %+v, %v, want a child refusal: %t", refusal, err, tc.wait)
				}
			})

			tick(t, pool, admission, "judge-accepting-parent")

			got := issue(t, pool, parent)
			if slotted := holdsSlot(t, pool, parent); slotted == tc.wait || (got.ReleasedForWaitAt != nil) != tc.wait {
				t.Errorf("%s holds a slot: %v, release mark %v; want released for the child: %t", parent, slotted, got.ReleasedForWaitAt, tc.wait)
			}
			if blocked, found := pnBlocked(pnState(t, pool, admission), parent); found != tc.wait || (found && !slices.Equal(blocked, []string{child})) {
				t.Errorf("%s has a blocked row: %v, naming %v; want a wait on %s: %t", parent, found, blocked, child, tc.wait)
			}
		})
	}
}

func TestAnAcceptingParentReleasesItsSlotWhenItsRunNamesALeftBehindMerge(t *testing.T) {
	t.Parallel()
	spCheckSignOffAcrossRepositories(t, false)
}

func TestAnAcceptingParentKeepsItsSlotWhenItsRunNamesARenamePartner(t *testing.T) {
	t.Parallel()
	spCheckSignOffAcrossRepositories(t, true)
}

func spCheckSignOffAcrossRepositories(t *testing.T, rename bool) {
	t.Helper()
	pool := migratedPool(t)
	admission := pwAdmission(t, 1)
	const parent, child, before, after = "LEGION-200", "LEGION-201", "acme/widgets", "sjawhar/legion"
	if rename {
		admission.engine = workflow.New(record.NewStore(), workflow.Config{
			Project: testProject, Repositories: testRepositories, Steps: admission.engine.GatedSteps(),
			RepositoryRenames: ghrepo.MustRenames(ghrepo.MustRename(before, after)),
		}, nil, workflowtest.Core)
	}
	wait := !rename
	kept := reviewedRoot(t, pool, parent, 0)
	approve(t, pool, admission, parent)
	assertSlots(t, pool, []record.Slot{kept})
	by, generation, entry := rootArchitectsRead(t, pool, parent)
	pwPullRequest(t, pool, parent, record.PullRequestMerged)
	spNameRunPullRequest(t, pool, parent, generation, entry, new(42))
	seedMirrorChild(t, pool, child, "backlog", parent)
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := t.Context(), record.NewStore()
		changed, err := records.CorrectIssueRepository(ctx, tx, parent, after, "main", after, fixedNow)
		if err != nil || !changed {
			t.Fatalf("correct %s from %s to %s: changed %t, %v", parent, before, after, changed, err)
		}
		task := storedTaskID(t, tx, records, parent, generation, entry.Place.Task)
		pr, ran, err := records.PullRequestRowOfLatestRun(ctx, tx, task,
			record.TaskPlace{Kind: entry.Place.Kind, Position: entry.Place.Place})
		if err != nil || !ran || !record.IssueMerged(pr) || pr.Repo != before || pr.Number != 42 {
			t.Fatalf("the run names %+v, ran %t, %v; want the merged pull request %s#42", pr, ran, err, before)
		}
		refusal, _, err := admission.engine.SignOffRefusal(ctx, tx,
			intake.SignOff{Issue: parent, By: by, Generation: generation, Entry: entry})
		if err != nil || (wait && (refusal == nil || refusal.Code != "SIGNOFF_CHILD_OPEN" || !strings.Contains(refusal.Message, child))) ||
			(!wait && refusal != nil) {
			t.Fatalf("sign-off refusal = %+v, %v; want the open child %s to hold it: %t", refusal, err, child, wait)
		}
	})

	tick(t, pool, admission, "judge-accepting-parent-after-repository-correction")

	got := issue(t, pool, parent)
	if slotted := holdsSlot(t, pool, parent); got.Phase != phase.Accepting || slotted == wait || (got.ReleasedForWaitAt != nil) != wait {
		t.Errorf("%s = phase %s, holds a slot %t, release mark %v; want accepting and released for its child: %t",
			parent, got.Phase, slotted, got.ReleasedForWaitAt, wait)
	}
	if blocked, found := pnBlocked(pnState(t, pool, admission), parent); found != wait || (found && !slices.Equal(blocked, []string{child})) {
		t.Errorf("%s has a blocked row: %t, naming %v; want a wait on %s: %t", parent, found, blocked, child, wait)
	}
}

func TestAdmissionReleasesASavedRetroWhenItsRunPullRequestMerged(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	const parent, child = "LEGION-830", "LEGION-831"
	spSeedParent(t, pool, parent, phase.Retro, false, nil)
	spSeedRunBeforeAttestations(t, pool, parent)
	pwPullRequest(t, pool, parent, record.PullRequestOpen)
	entry := openStepOf(t, pool, parent)
	waiting := issue(t, pool, parent)
	waiting.Phase, waiting.Status = phase.AwaitingChildren, "in_progress"
	waiting.SetChildrenWait(&record.ChildrenWait{Start: phase.Retro, Since: fixedNow.Add(-time.Minute), Children: []string{child}})
	putIssue(t, pool, waiting)
	seedMirrorChild(t, pool, child, "backlog", parent)
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := t.Context(), record.NewStore()
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{
			Issue: parent, Repo: "acme/widgets", Number: 43, Branch: "earlier-work", Base: "main",
			Generation: int64(waiting.Generation), State: record.PullRequestMerged, HeadSHA: "head-43",
		}); err != nil {
			t.Fatal(err)
		}
		pr, err := records.MergePullRequestRow(ctx, tx, parent)
		if err != nil || pr == nil || pr.Number != 42 || pr.State != record.PullRequestOpen {
			t.Fatalf("the issue-level pull request = %+v, %v, want open #42", pr, err)
		}
	})
	spNameRunPullRequest(t, pool, parent, waiting.Generation, entry, new(43))

	spPass(t, pool, admission)

	if got := issue(t, pool, parent); got.Phase != phase.Retro || got.ChildrenWait != nil {
		t.Fatalf("the parent = %s, wait %+v; want the saved retro released with %s still open", got.Phase, got.ChildrenWait, child)
	}
	assertRetroStarted(t, pool, parent, "with its latest retro run's pull request merged")
}

func spNameRunPullRequest(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, entry record.StepEntry, number *int) {
	t.Helper()
	var repo *string
	if number != nil {
		repo = new("acme/widgets")
	}
	inTx(t, pool, func(tx pgx.Tx) {
		tag, err := tx.Exec(t.Context(), `update step_starts set pr_repo = $7, pr_number = $8
			where issue = $1 and generation = $2 and task = $3 and kind = $4 and place = $5 and starts = $6`,
			key, int64(generation), entry.Place.Task, entry.Place.Kind, entry.Place.Place, entry.Starts, repo, number)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("name the run's pull request at %+v: %v (%d rows)", entry, err, tag.RowsAffected())
		}
	})
}

func TestAnAcceptingParentCanReleaseItsOwnUnreleasedChild(t *testing.T) {
	t.Parallel()
	const parent, child, other = "LEGION-200", "LEGION-201", "OTHR-9"
	issue := record.Issue{Key: parent, Tree: parent, Phase: phase.Accepting}
	line := []record.LineEntry{{Issue: issue, Kind: record.LineWaitingOnIssue, Waits: []string{child, other}}}
	facts := record.LineFacts{StartedParentWaits: map[string]record.ChildWait{
		parent: {Open: []record.OpenChild{{Key: child, Status: "backlog"}, {Key: other, Status: "backlog"}}},
	}}
	if lineHoldsOf(nil, facts, nil, line, nil).waitsOnWorkOutsideItsTree(issue) {
		t.Fatal("sign-off waits on a child the parent can release, not only on work outside its tree")
	}
	line[0].Waits = []string{other}
	if !lineHoldsOf(nil, facts, nil, line, nil).waitsOnWorkOutsideItsTree(issue) {
		t.Fatal("an open child the line does not name does not hold sign-off")
	}
	line[0].Waits, line[0].WaitingOn = nil, "external checks"
	if !lineHoldsOf(nil, facts, nil, line, nil).waitsOnWorkOutsideItsTree(issue) {
		t.Fatal("a declared wait does not become child work the parent must release")
	}
}

// A started parent the pass may not move stays where it stands, an open child or not: a parent
// whose pull request has merged, a queued root whose tree has still to be opened, one held (its
// release is the retry's to read), and one in retro or merging, past its acceptance.
func TestTheAdmissionPassLeavesTheseParentsWhereTheyStand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		at      phase.Phase
		slotted bool
		// queued is a root that waits in the line for its tree to be opened: its record alone,
		// with no tree lifecycle.
		queued bool
		shape  func(*record.Issue)
		pr     record.PullRequestState
	}{
		{name: "a merged pull request", at: phase.Implementing, slotted: true, pr: record.PullRequestMerged},
		{name: "a queued root", at: phase.Implementing, queued: true},
		{name: "held from implementing", at: phase.Held, slotted: true, shape: func(issue *record.Issue) {
			issue.Hold = &record.Hold{From: phase.Implementing}
		}},
		{name: "retro", at: phase.Retro},
		{name: "merging", at: phase.Merging},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			// The cap admits nothing, so the pass makes its moves and starts no queued root.
			admission := quiet(t, 0)
			if tc.queued {
				putIssue(t, pool, record.Issue{Key: spParent, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Project: testProject, Title: spParent, Tree: spParent, Phase: tc.at, Generation: 1, Status: "todo", Rank: spParent,
					HandedOver: true, HandedOverFrom: "LEGION-299"})
			} else {
				spSeedParent(t, pool, spParent, tc.at, tc.slotted, tc.shape)
			}
			seedPullRequest(t, pool, spParent, 42, cmp.Or(tc.pr, record.PullRequestOpen))
			seedMirrorChild(t, pool, spChild, "todo", spParent)

			spPass(t, pool, admission)

			if got := issue(t, pool, spParent); got.Phase != tc.at || got.ChildrenWait != nil {
				t.Fatalf("the parent = phase %s, held start %+v; want it left in %s", got.Phase, got.ChildrenWait, tc.at)
			}
			if told := spNotices(t, pool, spParent); len(told) != 0 {
				t.Fatalf("awaiting-children notices = %+v, want none", told)
			}
			spNoChildStop(t, pool, spParent)
		})
	}
}

// A pass over a start already held at its boundary does not replace the wait or repeat its notice.
func TestASecondPassOverAMovedParentSendsNothingAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission, wait := pnMoveParent(t, pool, phase.Implementing, nil, "api",
		intake.HandoffComplete{Generation: 1, Issue: spParent, Role: claim.RoleImplementer,
			Claim: pwRoleToken(t, spParent, claim.RoleImplementer), Summary: "implemented", Commit: "head-42",
			HandoffRecord: "implement-1", HandoffVersion: 1},
		phase.Testing, "the implementer completed implementing")

	spPass(t, pool, admission)

	again := issue(t, pool, spParent)
	if again.Phase != phase.AwaitingChildren || !sameHeldStart(again.ChildrenWait, &wait) {
		t.Fatalf("the held start after another pass = %+v, want the held boundary %+v", again.ChildrenWait, wait)
	}
	if told := spNotices(t, pool, spParent); len(told) != 1 {
		t.Fatalf("awaiting-children notices = %+v, want still one", told)
	}
	spNoChildStop(t, pool, spParent)
}

// When no open child is left the pass takes the parent back with nobody acting
// (dispatch://INFRA-3320 R12): a held planning or implementing starts that phase with the task it
// held, and a held testing, reviewing or accepting starts testing with a task that names the held
// start and its reason and, since the parent has a Dispatch child, asks for the round on the head
// merged with its base's tip once (pnBaseMerge). No task asks for a forward merge. The start
// raises a new phase entry, marked a move back's, clears the starting role's handoff, counts no
// pass and no round, and reads no design gate (none is registered here). The parent holds no
// slot, so with the cap full its start waits in the line among the issues whose work came back.
// The seeded wait records no children (record.ChildrenWait.Children), so no task names one.
func TestTheReturnStartsTheHeldPhaseOrTesting(t *testing.T) {
	t.Parallel()
	const reason = "the tester completed testing, while these Dispatch children of LEGION-300 were open: LEGION-301 (todo)"
	for _, tc := range []struct {
		held phase.Phase
		to   phase.Phase
	}{
		{held: phase.Planning, to: phase.Planning},
		{held: phase.Implementing, to: phase.Implementing},
		{held: phase.Testing, to: phase.Testing},
		{held: phase.Reviewing, to: phase.Testing},
		{held: phase.Accepting, to: phase.Testing},
	} {
		t.Run(string(tc.held), func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 1)
			seedStarted(t, pool, spFiller, phase.Implementing, nil)
			heldTask := "Continue LEGION-300. Issue: LEGION-300. Phase: " + string(tc.held) + ". Handoff commit: head. Pull request: acme/widgets#42."
			waited := spWaiting(t, pool, spParent, tc.held, heldTask, reason, nil)
			seedPullRequest(t, pool, spParent, 42, record.PullRequestOpen)
			seedMirrorChild(t, pool, spChild, "done", spParent)
			role := recordtest.LineRole(tc.to)
			spSeedPhase(t, pool, record.PhaseRow{Issue: spParent, Role: role, Claim: "worker", HandoffCommit: "before", Summary: "before"})
			// The counts of returns behind the parent, on its task, where the workflow keeps them for
			// an issue with plan rows (record.Store.ReturnCounts).
			pwSeedCounts(t, pool, spParent, record.ReturnCounts{Pass: 3})
			seedEntryRun(t, pool, spParent, role, record.RunEntry{Entry: 2, Task: "before the wait"}, waited.Add(-time.Hour))

			spPass(t, pool, admission)

			got := issue(t, pool, spParent)
			if got.Phase != tc.to || got.ChildrenWait != nil || got.ChildrenWaitedAt == nil || !got.ChildrenWaitedAt.Equal(waited) || got.Status != workflow.PhaseStatus(tc.to) {
				t.Fatalf("the parent = phase %s, held start %+v, waited at %v, status %s; want %s with no held start, the wait's moment kept, %s",
					got.Phase, got.ChildrenWait, got.ChildrenWaitedAt, got.Status, tc.to, workflow.PhaseStatus(tc.to))
			}
			starts := startsOf(t, pool, spParent)
			if len(starts) != 1 || starts[0].role != role || !starts[0].needsSlot || starts[0].claimable {
				t.Fatalf("starts of %s = %+v, want one %s start waiting for a slot", spParent, starts, role)
			}
			work := starts[0].task
			pnAsksNoForwardMerge(t, "the "+string(role)+"'s task", work)
			if tc.to != phase.Testing && work != heldTask {
				t.Fatalf("the %s's task = %q, want the held task %q", role, work, heldTask)
			}
			if tc.to == phase.Testing {
				for _, want := range []string{"Phase: testing.", "start of " + string(tc.held), reason} {
					if !strings.Contains(work, want) {
						t.Fatalf("the tester's task = %q, want it to name %q", work, want)
					}
				}
				pnBaseMergeTimes(t, "the tester's task", work, 1)
			}
			row, run := phaseRow(t, pool, spParent, role), entryRun(t, pool, spParent, role)
			if run.Entry.Entry != 3 || run.Entry.Task != work || !run.Entry.MovedBack || run.Entry.From != phase.AwaitingChildren ||
				row.HandoffCommit != "" || row.Summary != "" {
				t.Fatalf("the %s's run = %+v and phases row = %+v, want entry 3 raised on this task and marked a move back out of awaiting_children, the handoff cleared", role, run.Entry, row)
			}
			if counts := pwCounts(t, pool, spParent); counts.Pass != 3 || len(counts.BackwardMoves) != 0 {
				t.Fatalf("the task's counts after the return = %+v, want pass 3 as it was, no move back counted", counts)
			}
			entry := spEntry(spLine(t, pool), spParent)
			if entry == nil || entry.Kind != record.LineReturning || entry.Part != record.PartReturned {
				t.Fatalf("the parent's place in the line = %+v, want a returning entry among the issues whose work came back", entry)
			}
			if told := spNotices(t, pool, spParent); len(told) != 0 {
				t.Fatalf("awaiting-children notices = %+v, want none: the return tells no move into the wait", told)
			}
		})
	}
}

// A same-tree child's recorded close ends a started parent's wait even while the mirror still
// shows testing: the daemon's own close changes neither the record's Dispatch status nor its
// sequence. The close is the daemon's at the pass of the last step of a task that does not merge,
// a tester's step, which takes the child from testing to done and needs no merge, so the record
// holds no proof that the child's work merged. The active child is the control. A newer mirror
// reading with the same status keeps the parent released. The reopen restores the child's
// record in the next generation without cancelling the start that the parent already owes.
//
// Work that never merged runs again as today, but with no proof of a
// merge a todo on the closed child starts nothing until a person confirms that the work never
// merged, which is a person's backlog, then the todo (the workflow's closedHistoryMove and
// RouteRequest). So a person's backlog of the child stands before the reopen, applied as the
// daemon applies an event, mirror first. A child its record holds closed that Dispatch shows in
// backlog is not open (record.ChildOpen), so the backlog holds the parent no more than the close
// did, and each assertion of the parent and of the reopened child reads as it would without it.
func TestARecordedClosedChildReleasesAStartedParentUntilItReopens(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedStarted(t, pool, spFiller, phase.Implementing, nil)
	const heldTask = "Continue LEGION-300. Issue: LEGION-300. Phase: implementing. Handoff commit: head. Pull request: #42."
	const reason = "the start of implementing waited while LEGION-301 (testing) was open"
	waited := spWaiting(t, pool, spParent, phase.Implementing, heldTask, reason, nil)
	seedPullRequest(t, pool, spParent, 42, record.PullRequestOpen)
	spSeedPhase(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleImplementer, Claim: "implementer", Entry: 1,
		EntryTask: heldTask, EntryRaisedAt: waited.Add(-time.Hour)})
	putIssue(t, pool, record.Issue{Key: spChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: spChild, Tree: spParent, Parent: record.ParentOf(spParent), Phase: phase.Testing,
		Generation: 1, Status: "testing", DispatchStatus: "testing", Rank: spChild, LastDispatchSeq: 1})
	seedMirrorChild(t, pool, spChild, "testing", spParent)

	spPass(t, pool, admission)

	if got := issue(t, pool, spParent); got.Phase != phase.AwaitingChildren || got.ChildrenWait == nil ||
		got.ChildrenWait.Start != phase.Implementing || got.ChildrenWait.Task != heldTask {
		t.Fatalf("the parent while its same-tree child works = phase %s, held start %+v; want awaiting_children holding implementing's task", got.Phase, got.ChildrenWait)
	}
	if got := startsOf(t, pool, spParent); len(got) != 0 {
		t.Fatalf("the parent's starts while its child works = %+v, want none", got)
	}

	closed := issue(t, pool, spChild)
	closed.Phase, closed.Status = phase.Done, "done"
	putIssue(t, pool, closed)
	// The daemon's own close keeps the record's Dispatch status (testing) and sequence (1), and
	// the mirror still shows testing.
	spPass(t, pool, admission)

	if got := issue(t, pool, spParent); got.Phase != phase.Implementing || got.ChildrenWait != nil ||
		got.Status != "in_progress" || got.ChildrenWaitedAt == nil || !got.ChildrenWaitedAt.Equal(waited) {
		t.Fatalf("the parent after its child's recorded close = phase %s, held start %+v, status %s, waited at %v; want implementing, no held start, in_progress and the wait's moment kept",
			got.Phase, got.ChildrenWait, got.Status, got.ChildrenWaitedAt)
	}
	if got := startsOf(t, pool, spParent); len(got) != 1 || got[0].role != claim.RoleImplementer ||
		got[0].task != heldTask || !got[0].needsSlot {
		t.Fatalf("the parent's starts after its child's recorded close = %+v, want implementing's held task waiting for a slot", got)
	}

	// Dispatch moved on with the same status, as a comment moves it.
	spMirror(t, pool, spChild, "testing", spParent, 2)
	spPass(t, pool, admission)

	if got := issue(t, pool, spParent); got.Phase != phase.Implementing || got.ChildrenWait != nil {
		t.Fatalf("the parent after a newer mirror reading of the same status = phase %s, held start %+v; want implementing and no held start",
			got.Phase, got.ChildrenWait)
	}
	if got := startsOf(t, pool, spParent); len(got) != 1 || got[0].role != claim.RoleImplementer ||
		got[0].task != heldTask || !got[0].needsSlot {
		t.Fatalf("the parent's starts after a newer mirror reading of the same status = %+v, want implementing's one held task waiting for a slot", got)
	}

	// A person confirms that the closed child's work never merged: their own backlog, which leaves
	// the child closed and the parent released.
	applyMirrored(t, pool, admission, "child-backlog", intake.DispatchIssue{Key: spChild, ResolvedRepo: "acme/widgets",
		Seq: 3, Type: "issue.updated", Status: "backlog", Title: spChild, Parent: spParent, Rank: spChild, PersonActor: "a-person"}, admission.engine)

	// A mirror read can see the reopen before intake, but it cannot take back a start already owed.
	spMirror(t, pool, spChild, "todo", spParent, 4)
	spPass(t, pool, admission)

	if got := issue(t, pool, spParent); got.Phase != phase.Implementing || got.ChildrenWait != nil {
		t.Fatalf("the parent after the mirror showed its child reopened = phase %s, wait %+v; want implementing with its owed start", got.Phase, got.ChildrenWait)
	}

	apply(t, pool, admission, "child-reopened", intake.DispatchIssue{Key: spChild, ResolvedRepo: "acme/widgets",
		Seq: 4, Type: "issue.updated", Status: "todo", Title: spChild, Parent: spParent, Rank: spChild}, admission.engine)

	if got := issue(t, pool, spChild); got.Tree != spParent || got.Generation != closed.Generation+1 ||
		got.Phase != phase.Admitted || got.Status != "todo" || !record.InWorkflow(got) {
		t.Fatalf("the reopened child = tree %s, generation %d, phase %s, status %s; want generation %d admitted at todo in %s's workflow",
			got.Tree, got.Generation, got.Phase, got.Status, closed.Generation+1, spParent)
	}
	if got := startsOf(t, pool, spParent); len(got) != 1 || got[0].role != claim.RoleImplementer ||
		got[0].task != heldTask || !got[0].needsSlot {
		t.Fatalf("the parent's starts after the reopen = %+v, want its already owed implementing task waiting for a slot", got)
	}
}

// A parent whose pull request merged during the wait goes back to the very start it held, with
// the task it held and no forward merge. A held testing goes back as testing, its tester started
// on the held task, which as the testing task of a parent ends with the base-merge sentence once,
// and its architect is told nothing of the return. A held accepting goes back as accepting, where
// no worker starts, so its architect is told once, under the wait's own notice kind, that the issue
// waits on its sign_off; the notice that moved the issue into accepting was replaced by the wait's.
func TestAParentWhosePullRequestMergedGoesBackToTheStartItHeld(t *testing.T) {
	t.Parallel()
	t.Run("a held testing starts its tester", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		const heldTask = "Continue LEGION-300. Issue: LEGION-300. Phase: testing. Handoff commit: head. Pull request: acme/widgets#42."
		spWaiting(t, pool, spParent, phase.Testing, heldTask, "the implementer completed implementing", nil)
		seedPullRequest(t, pool, spParent, 42, record.PullRequestMerged)
		seedMirrorChild(t, pool, spChild, "done", spParent)

		spPass(t, pool, admission)

		got := issue(t, pool, spParent)
		if got.Phase != phase.Testing || got.ChildrenWait != nil || got.Status != "testing" {
			t.Fatalf("the parent = phase %s, held start %+v, status %s; want testing as it was held", got.Phase, got.ChildrenWait, got.Status)
		}
		starts := startsOf(t, pool, spParent)
		if len(starts) != 1 || starts[0].role != claim.RoleTester || starts[0].task != heldTask+" "+pnBaseMerge {
			t.Fatalf("starts of %s = %+v, want one tester start on the held task ending with the base-merge sentence once: %q", spParent,
				starts, heldTask+" "+pnBaseMerge)
		}
		if told := spNotices(t, pool, spParent); len(told) != 0 {
			t.Fatalf("awaiting-children notices = %+v, want none: the tester's start is what the return gives", told)
		}
	})

	t.Run("a held accepting tells its architect", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		spWaiting(t, pool, spParent, phase.Accepting, "Continue LEGION-300. Issue: LEGION-300. Phase: accepting. Pull request: acme/widgets#42.",
			"a review approved the head", nil)
		seedPullRequest(t, pool, spParent, 42, record.PullRequestMerged)
		seedMirrorChild(t, pool, spChild, "done", spParent)

		spPass(t, pool, admission)

		got := issue(t, pool, spParent)
		if got.Phase != phase.Accepting || got.ChildrenWait != nil || got.Status != "needs_review" {
			t.Fatalf("the parent = phase %s, held start %+v, status %s; want accepting as it was held", got.Phase, got.ChildrenWait, got.Status)
		}
		if starts := startsOf(t, pool, spParent); len(starts) != 0 {
			t.Fatalf("starts of %s = %+v, want none: no worker starts in accepting", spParent, starts)
		}
		want := record.Notice{Kind: workflow.AwaitingChildrenNoticeKind, Role: claim.RoleArchitect, Phase: phase.AwaitingChildren,
			Reason: "LEGION-300 left awaiting_children: no Dispatch child of it is open now, and its pull request merged during the wait, so it is back in accepting with no forward merge. It waits on your sign_off, as an issue in accepting does."}
		if told := spNotices(t, pool, spParent); len(told) != 1 || !reflect.DeepEqual(told[0], want) {
			t.Fatalf("awaiting-children notices = %+v, want the one %+v", told, want)
		}
	})
}

// A parent a blocked_by link still holds when its children are finished goes back to its start
// all the same, and that start waits as an issue waiting on another issue (#3715's
// record.LineWaitingOnIssue), placed by the moment its wait on the children ended: the start's own
// row is written at the return. Two parents whose waits end in two passes stand in the order the
// waits ended, whatever their keys.
func TestABlockedByLinkHoldsAReturnedParentByTheMomentItsWaitEnded(t *testing.T) {
	t.Parallel()
	const (
		blocker    = "LEGION-900"
		early      = "LEGION-360"
		earlyChild = "LEGION-361"
		late       = "LEGION-350"
		lateChild  = "LEGION-351"
	)
	pool := migratedPool(t)
	admission := quiet(t, 2)
	seedMirror(t, pool, blocker, "todo")
	for parent, child := range map[string]string{early: earlyChild, late: lateChild} {
		spWaiting(t, pool, parent, phase.Implementing, "Continue "+parent+". Issue: "+parent+". Phase: implementing.", "a review asked for changes", nil)
		seedMirror(t, pool, parent, "in_progress", blocker)
		seedMirrorChild(t, pool, child, "todo", parent)
	}

	spPass(t, pool, admission)
	for _, key := range []string{early, late} {
		if got := issue(t, pool, key).Phase; got != phase.AwaitingChildren {
			t.Fatalf("%s while its child is open = %s, want awaiting_children", key, got)
		}
	}

	spMirror(t, pool, earlyChild, "done", early, 2)
	spPass(t, pool, admission)
	if entry := spEntry(spLine(t, pool), early); entry == nil || entry.Kind != record.LineWaitingOnIssue || !slices.Equal(entry.Waits, []string{blocker}) {
		t.Fatalf("%s after its return = %+v, want it waiting on %s in the line", early, entry, blocker)
	}

	spMirror(t, pool, lateChild, "done", late, 2)
	spPass(t, pool, admission)

	line := spLine(t, pool)
	var order []string
	for _, entry := range line {
		if entry.Kind != record.LineWaitingOnIssue {
			t.Fatalf("the line = %+v, want every returned parent waiting on %s", line, blocker)
		}
		order = append(order, entry.Issue.Key)
	}
	if want := []string{early, late}; !slices.Equal(order, want) {
		t.Fatalf("the line = %v, want %v: ordered by the moment each wait on the children ended", order, want)
	}
	assertSlots(t, pool, nil)
	for _, key := range []string{early, late} {
		if starts := startsOf(t, pool, key); len(starts) != 1 || starts[0].claimable {
			t.Fatalf("starts of %s = %+v, want one held start that no slot releases while %s is open", key, starts, blocker)
		}
	}
}

// A grandparent's held start cannot return just because its own waiting child has returned.
// The child must finish first.
func TestAGrandparentComesBackAfterItsChildHasComeBackAndClosed(t *testing.T) {
	t.Parallel()
	const (
		grandparent = "LEGION-370"
		parent      = "LEGION-371"
		grandchild  = "LEGION-372"
	)
	pool := migratedPool(t)
	admission := quiet(t, 3)
	const reason = "the start waited on an open child"
	waited := spWaiting(t, pool, grandparent, phase.Implementing, pwTask(grandparent, phase.Implementing), reason, nil)
	putIssue(t, pool, record.Issue{Key: parent, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: parent, Tree: grandparent, Parent: record.ParentOf(grandparent), Phase: phase.AwaitingChildren,
		Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: parent, LastDispatchSeq: 1,
		ChildrenWait: &record.ChildrenWait{Start: phase.Implementing, Task: pwTask(parent, phase.Implementing),
			Reason: reason, Since: waited, Children: []string{grandchild}}, ChildrenWaitedAt: &waited})
	seedMirrorChild(t, pool, parent, "in_progress", grandparent)
	seedMirrorChild(t, pool, grandchild, "todo", parent)

	spPass(t, pool, admission)
	for _, key := range []string{grandparent, parent} {
		if got := issue(t, pool, key).Phase; got != phase.AwaitingChildren {
			t.Fatalf("%s while %s is open = %s, want awaiting_children", key, grandchild, got)
		}
	}

	spMirror(t, pool, grandchild, "done", parent, 2)
	spPass(t, pool, admission)
	if got := issue(t, pool, parent).Phase; got != phase.Implementing {
		t.Fatalf("%s once its child is done = %s, want implementing", parent, got)
	}
	if got := issue(t, pool, grandparent).Phase; got != phase.AwaitingChildren {
		t.Fatalf("%s while %s works after its return = %s, want awaiting_children still", grandparent, parent, got)
	}

	closed := issue(t, pool, parent)
	closed.Phase, closed.Status = phase.Done, "done"
	putIssue(t, pool, closed)
	spMirror(t, pool, parent, "done", grandparent, 2)
	spPass(t, pool, admission)
	if got := issue(t, pool, grandparent).Phase; got != phase.Implementing {
		t.Fatalf("%s once %s closed = %s, want implementing", grandparent, parent, got)
	}
}

// The return takes no slot it does not have: under a full cap the returned parent's start waits
// in the line, among the issues whose work came back and so ahead of a root whose first phase has
// never started, and the first slot that comes free is the parent's.
func TestAReturnedParentWaitsForASlotAheadOfWorkThatNeverStarted(t *testing.T) {
	t.Parallel()
	const unstarted = "LEGION-395"
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedStarted(t, pool, spFiller, phase.Implementing, nil)
	seedWaiting(t, pool, unstarted, "A")
	spWaiting(t, pool, spParent, phase.Implementing, "Continue LEGION-300. Issue: LEGION-300. Phase: implementing.", "a review asked for changes", nil)
	seedPullRequest(t, pool, spParent, 42, record.PullRequestOpen)
	seedMirrorChild(t, pool, spChild, "done", spParent)

	spPass(t, pool, admission)

	assertSlots(t, pool, []record.Slot{{Issue: spFiller, Index: 0, AdmittedAt: fixedNow}})
	if got := waitingLine(t, pool, testProject, nil); !slices.Equal(got, []string{spParent, unstarted}) {
		t.Fatalf("the waiting line = %v, want the returned parent ahead of the root that never started", got)
	}
	if starts := startsOf(t, pool, spParent); len(starts) != 1 || !starts[0].needsSlot || starts[0].claimable {
		t.Fatalf("starts of %s = %+v, want one waiting for a slot", spParent, starts)
	}

	// The filler's work passes its review, so its slot comes free.
	moved := issue(t, pool, spFiller)
	moved.Phase, moved.Status = phase.Accepting, "needs_review"
	putIssue(t, pool, moved)
	spPass(t, pool, admission)

	if got := slots(t, pool); len(got) != 1 || got[0].Issue != spParent {
		t.Fatalf("slots = %+v, want the returned parent's alone", got)
	}
	if starts := startsOf(t, pool, spParent); len(starts) != 1 || !starts[0].claimable {
		t.Fatalf("starts of %s = %+v, want its start released by the slot", spParent, starts)
	}
	if got := issue(t, pool, unstarted); got.Phase != phase.Admitted {
		t.Fatalf("%s = %s, want it still waiting at admitted", unstarted, got.Phase)
	}
}
