package admit

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// passReads counts the reads of the project's live records admission makes through the store it
// is given: each pass reads them once at its start (adoptQueuedRoots) and again only after a write
// of its own makes them stale (reread), so a fact that runs no pass reads them not at all. Every
// other read and write is the real store's.
type passReads struct {
	record.Store
	live int
}

func (s *passReads) LiveIssues(ctx context.Context, tx pgx.Tx, project string) ([]record.Issue, error) {
	s.live++
	return s.Store.LiveIssues(ctx, tx, project)
}

// passCounted is an admission of cap slots whose store counts the reads of a pass (passReads), on
// an engine of its own under the design gate newAdmission's engine runs, as the daemon gives it
// one.
func passCounted(t *testing.T, cap int) (*Admission, *passReads) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGate("").Steps(), Clock: func() time.Time { return fixedNow }}, log, workflowtest.Core)
	reads := &passReads{Store: record.NewStore()}
	admission := New(reads, engine, cap, testProject, log)
	admission.now = func() time.Time { return fixedNow }
	return admission, reads
}

// A fact whose transaction writes no record of the project runs no admission pass and judges no
// admission block, though the state events are on (publishingStore): a push to an issue branch no
// pull request records, a push to a base no recorded pull request is on, and the Envoy listener's
// report of a message published to a working claim's role topic, which marks that claim for the
// message in the fact's own transaction (workflow's listenerWake) and writes nothing else, since a
// claim is no such record (record.RecordsWritten). A root waits in the line with a slot free, so
// any pass would admit it and any judgement would queue the project's first block; after the fact
// no read of a pass has run, no state_admission row is queued and the slot is still free. Before,
// every fact ran the whole pass under the one fact lock, so a repository's pushes and workflow runs
// queued every consumer's facts behind passes that decided nothing new.
func TestAFactThatWritesNoRecordRunsNoAdmissionPass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// apply writes what the case's fact needs and applies the fact as the daemon applies it.
		apply func(t *testing.T, pool *pgxpool.Pool, admission *Admission)
	}{
		{name: "a push to a branch no issue records", apply: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			applyAsTheDaemon(t, pool, admission, "github", "push", intake.Push{Repo: "acme/widgets", Branch: "legion/LEGION-UNRECORDED",
				Before: "1111111", After: "2222222", Pusher: "someone", Sender: "someone"}, admission.engine)
		}},
		{name: "a push to a base no recorded pull request is on", apply: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			applyAsTheDaemon(t, pool, admission, "github", "push", intake.BasePush{Repo: "acme/widgets", Branch: "main",
				After: "3333333"}, admission.engine)
		}},
		{name: "the listener's report of a message to a working claim's role", apply: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			const worker = "LEGION-103"
			token := putWorkerClaim(t, pool, worker, worker, claim.RoleImplementer, 1, supervise.StateWorking, "")
			// The report is applied by an engine that holds the daemon's pod tables
			// (workflow.Config.Pods), as the daemon's engine does: an engine with no pod tables
			// applies no listener report at all.
			claims := claimStore(t, pool)
			pods, err := claims.PodRecordsOf(testProject)
			if err != nil {
				t.Fatalf("the pod records of %s: %v", testProject, err)
			}
			listener := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
				Steps: config.DesignGate("").Steps(), Clock: func() time.Time { return fixedNow }, Pods: pods},
				slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
			applyAsTheDaemon(t, pool, admission, "wake", "role-message", intake.ListenerWake{Kind: intake.ListenerWakeRole,
				Role: string(token), At: fixedNow, Report: "role-message"}, listener)

			stored, found, err := claims.ClaimOfProject(t.Context(), testProject, token)
			if err != nil || !found {
				t.Fatalf("read the claim %s: found %t, %v", token, found, err)
			}
			if !stored.MessageMarkAt.Equal(fixedNow) {
				t.Fatalf("the claim %s holds the message mark %s after the listener's report, want %s: the report marks the claim it names",
					token, stored.MessageMarkAt, fixedNow)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission, reads := passCounted(t, 1)
			reads.Store = publishingStore()
			seedWaiting(t, pool, "LEGION-ROOT", "A")

			tc.apply(t, pool, admission)

			if reads.live != 0 {
				t.Fatalf("the fact read the project's live records %d times, want 0: a fact that writes no record runs no pass", reads.live)
			}
			if events := admissionEvents(t, pool); len(events) != 0 {
				t.Fatalf("the fact queued %d admission events, want none: a fact that writes no record judges no block", len(events))
			}
			assertSlots(t, pool, nil)
			assertWaiting(t, pool, []string{"LEGION-ROOT"})
		})
	}
}

// A fact whose transaction writes an issue record owes one pass, and that pass promotes the
// waiting line: a push to the branch a recorded pull request names, which the workflow records on
// that pull request's record as a push waiting for its head to arrive, reads nothing of the
// project itself, and the owed pass after it admits the root waiting for the free slot. The owed
// pass reads the project's live records once, since promoting that root writes nothing that makes
// them stale.
func TestAFactThatWritesAnIssueRecordOwesOnePassThatPromotesTheLine(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission, reads := passCounted(t, 2)
	seedSlottedInPhase(t, pool, testProject, "LEGION-PR", "A", phase.Implementing, nil)
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutPullRequest(context.Background(), tx, record.PullRequest{State: record.PullRequestOpen,
			Issue: "LEGION-PR", Repo: "acme/widgets", Number: 12, Branch: "legion/LEGION-PR", HeadSHA: "1111111", Base: "main",
			Failing: []string{}}); err != nil {
			t.Fatalf("seed the pull request of LEGION-PR: %v", err)
		}
	})
	seedWaiting(t, pool, "LEGION-ROOT", "B")
	// Take the rank without granting a slot, before counting the push's reads.
	tick(t, pool, quiet(t, 0), "rank")

	applyUnsettled(t, pool, "github", "push", intake.Push{Repo: "acme/widgets", Branch: "legion/LEGION-PR",
		Before: "1111111", After: "2222222", Pusher: "someone", Sender: "someone"},
		Handlers(record.NewStore(), testProject, admission.engine, admission)...)

	if !pushRecorded(t, pool, "LEGION-PR", "2222222") {
		t.Fatal("the pull request's record holds no push to 2222222, want the push the workflow writes into it")
	}
	if reads.live != 0 {
		t.Fatalf("the push read the project's live records %d times, want none: it owes its pass", reads.live)
	}
	assertWaiting(t, pool, []string{"LEGION-ROOT"})

	if applied := settleOwedPasses(t, pool, admission); applied != 1 {
		t.Fatalf("%d owed passes settled the push, want one", applied)
	}
	if reads.live != 1 {
		t.Fatalf("the owed pass read the project's live records %d times, want 1: one pass", reads.live)
	}
	assertSlots(t, pool, []record.Slot{
		{Issue: "LEGION-PR", Index: 0, AdmittedAt: fixedNow},
		{Issue: "LEGION-ROOT", Index: 1, AdmittedAt: fixedNow},
	})
	assertWaiting(t, pool, nil)
}

// The Dispatch consumer's position that reaches the stream position a held root waits on runs
// the pass that releases the hold, though the fact writes no record of its own: the boot's listing
// found the root behind the stream and held it, and the position fact the daemon's poll applies
// once the consumer gets there admits it into the free slot.
func TestADispatchPositionAtAHeldRootsTargetRunsThePassThatReleasesIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission, reads := passCounted(t, 1)
	putIssue(t, pool, record.Issue{Key: "LEGION-HELD", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: "LEGION-HELD", Tree: "LEGION-HELD", Phase: phase.Admitted, Generation: 1, Status: "todo",
		Rank: "A", HandedOver: true, LastDispatchSeq: 1})
	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-HELD", ResolvedRepo: "acme/widgets", Title: "LEGION-HELD", Status: "todo", Rank: "A", HandedOver: handed, LastSeq: 2},
	}, 3, 1, false)
	if !admission.Held() {
		t.Fatal("Held() = false after the listing found LEGION-HELD behind the stream, want it held")
	}
	assertSlots(t, pool, nil)
	reads.live = 0

	applyAsTheDaemon(t, pool, admission, "dispatch", "position-reached", intake.DispatchConsumerPosition{AckFloorStream: 3}, admission.engine)

	if reads.live == 0 {
		t.Fatal("the position that reached the hold's target read no live records, want the pass that releases the hold")
	}
	if admission.Held() {
		t.Fatal("Held() = true after the position reached the hold's target, want the hold released")
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-HELD", Index: 0, AdmittedAt: fixedNow}})
	assertWaiting(t, pool, nil)
}

// A completion that writes its phase row and the issue's movement, and no other record, owes the
// pass: the tester records its phase's handoff and reports no verdict, which moves the issue no
// further than that row, as a handoff landing after its issue left the phase moves it no further.
// The owed pass reads the phase rows and the movement (resumeSlottedWorkers, tellStalledTrees),
// and it promotes the root waiting for the free slot.
func TestACompletionThatWritesItsPhaseRowAloneOwesThePass(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission, reads := passCounted(t, 2)
	seedSlottedInPhase(t, pool, testProject, "LEGION-208", "A", phase.Testing, nil)
	seedWaiting(t, pool, "LEGION-ROOT", "B")
	tick(t, pool, quiet(t, 0), "rank")

	applyUnsettled(t, pool, "api", "tester-handoff", intake.HandoffComplete{Issue: "LEGION-208",
		Role: claim.RoleTester, Claim: roleToken(t, "LEGION-208", claim.RoleTester), Generation: 1, HandoffRecord: "handoff-test"},
		Handlers(record.NewStore(), testProject, admission.engine, admission)...)

	if got := issue(t, pool, "LEGION-208"); got.Phase != phase.Testing {
		t.Fatalf("LEGION-208 stands in %s after the tester's handoff, want testing: the completion records its row and moves nothing", got.Phase)
	}
	if reads.live != 0 {
		t.Fatalf("the completion read the project's live records %d times, want none: it owes its pass", reads.live)
	}
	assertWaiting(t, pool, []string{"LEGION-ROOT"})

	if applied := settleOwedPasses(t, pool, admission); applied != 1 {
		t.Fatalf("%d owed passes settled the completion, want one", applied)
	}
	if reads.live != 1 {
		t.Fatalf("the owed pass read the project's live records %d times, want 1: one pass", reads.live)
	}
	assertSlots(t, pool, []record.Slot{
		{Issue: "LEGION-208", Index: 0, AdmittedAt: fixedNow},
		{Issue: "LEGION-ROOT", Index: 1, AdmittedAt: fixedNow},
	})
}

// A catch-up hold released while the project is paused owes its pass by itself, and the owed pass
// the release wakes stops at the pause and admits nothing: a pass a pause stops pays the owed count
// but no catch-up release's debt. So once the pause ends, the next fact, though it writes nothing,
// finds that debt standing and owes the pass again, and the pass after the resume admits the root
// the hold kept out into the free slot. The resume's own pass is not applied here, as where it
// failed.
func TestACatchUpReleaseAPauseHeldBackIsOwedThePassAfterTheResume(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedWaiting(t, pool, "LEGION-HELD", "A")
	admission.HoldForCatchUp("LEGION-HELD")
	pause := pauseTestProject(t, pool, fixedNow)

	admission.ReleaseCatchUp("LEGION-HELD")
	settleAdmission(t, pool, admission)
	assertSlots(t, pool, nil)

	endTestPause(t, pool, pause, fixedNow)
	applyAsTheDaemon(t, pool, admission, "timer", "resumed-linger", intake.LingerExpired{Issue: "LEGION-UNRELATED", Generation: 1}, engineStub{})
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-HELD", Index: 0, AdmittedAt: fixedNow}})
	assertWaiting(t, pool, nil)
}

// pushRecorded says whether the record of issue's pull request holds a push that left its branch
// at sha.
func pushRecorded(t *testing.T, pool *pgxpool.Pool, issue, sha string) bool {
	t.Helper()
	var recorded bool
	if err := pool.QueryRow(context.Background(), `select exists (select 1 from pull_requests,
		jsonb_array_elements(coalesce(pull_requests.pushes::jsonb, '[]')) as push where issue = $1 and push->>'sha' = $2)`,
		issue, sha).Scan(&recorded); err != nil {
		t.Fatalf("read the pushes of %s's pull request: %v", issue, err)
	}
	return recorded
}
