package admit

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// passReads counts the reads of the project's live records admission makes through the store it
// is given: each pass reads them once at its start (adoptQueuedRoots) and again only after a write
// of its own makes them stale (readPass, which reads them through readLive), so a fact that runs
// no pass reads them not at all. Every other read and write is the real store's.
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

// countReads makes a's store count the reads of the project's live records it makes from here on
// (passReads), so a case asserts the reads of one fact's transaction.
func countReads(a *Admission) *passReads {
	reads := &passReads{Store: a.store}
	a.store = reads
	return reads
}

// A GitHub fact whose transaction writes no record of the project runs no admission pass: a push
// to an issue branch no pull request records, and a push to a base no recorded pull request is
// on. A root waits in the line with a slot free, so any pass would admit it; after the push no
// read of a pass has run and the slot is still free. Before, every fact ran the whole pass under
// the one fact lock, so a repository's pushes and workflow runs queued every consumer's facts
// behind passes that decided nothing new.
func TestAGitHubFactThatWritesNoRecordRunsNoAdmissionPass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		fact intake.Fact
	}{
		{name: "a push to a branch no issue records", fact: intake.Push{Repo: "acme/widgets", Branch: "legion/LEGION-UNRECORDED",
			Before: "1111111", After: "2222222", Pusher: "someone", Sender: "someone"}},
		{name: "a push to a base no recorded pull request is on", fact: intake.BasePush{Repo: "acme/widgets", Branch: "main",
			After: "3333333"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission, reads := passCounted(t, 1)
			seedWaiting(t, pool, "LEGION-ROOT", "A")

			applyAsTheDaemon(t, pool, admission, "github", "push", tc.fact, admission.engine)

			if reads.live != 0 {
				t.Fatalf("the push read the project's live records %d times, want 0: a fact that writes no record runs no pass", reads.live)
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

// freshPass reads the reference snapshot through the real store, not the counted admission
// wrapper. Comparing it inside the same transaction detects stale permits, handouts, slots,
// derived issue fields and line facts without charging the oracle to the pass's read budget.
func freshPass(t *testing.T, ctx context.Context, tx pgx.Tx, a *Admission) *passJudgement {
	t.Helper()
	records := record.NewStore()
	issues, err := records.LiveIssues(ctx, tx, a.project)
	if err != nil {
		t.Fatal(err)
	}
	slots, err := records.Slots(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	facts, err := a.lineFacts(ctx, tx, issues)
	if err != nil {
		t.Fatal(err)
	}
	rows, judgedFacts, line, dropped, err := blockers.JudgeLine(ctx, tx, a.store, a.project,
		issues, record.OwnSlots(issues, slots), facts, nil, a.now())
	if err != nil {
		t.Fatal(err)
	}
	return &passJudgement{passRead: passRead{issues: issues, slots: slots, facts: facts},
		judged: true, rows: rows, judgedFacts: judgedFacts, line: line, dropped: dropped}
}

func assertFreshPass(t *testing.T, ctx context.Context, tx pgx.Tx, a *Admission, got *passJudgement) {
	t.Helper()
	want := freshPass(t, ctx, tx, a)
	// LineFacts has private, lazily filled parent-chain memoization. Compare every exported
	// input and judgement field, not whether the two readers filled those private maps alike.
	factsOf := func(j *passJudgement) []byte {
		t.Helper()
		encoded, err := json.Marshal(struct{ Read, Judged record.LineFacts }{j.facts, j.judgedFacts})
		if err != nil {
			t.Fatal(err)
		}
		return encoded
	}
	if !reflect.DeepEqual(got.issues, want.issues) || !reflect.DeepEqual(got.slots, want.slots) ||
		!reflect.DeepEqual(factsOf(got), factsOf(want)) {
		t.Fatalf("the pass retained a stale snapshot:\nissues: %+v\nwant: %+v\nslots: %+v\nwant: %+v\nfacts: %+v\nwant: %+v",
			got.issues, want.issues, got.slots, want.slots, got.facts, want.facts)
	}
	if actual, expected := got.admission(a.cap).Block, want.admission(a.cap).Block; !reflect.DeepEqual(actual, expected) {
		t.Fatalf("the pass serves %+v, want the fresh block %+v", actual, expected)
	}
	if actual, expected := rankAskOf(a.project, got), rankAskOf(a.project, want); !reflect.DeepEqual(actual, expected) {
		t.Fatalf("the pass asks for %+v, want the fresh rank inputs %+v", actual, expected)
	}
}

// factToTheFinalJudgement applies fact through a's handlers (Handlers, over reads) in one
// serialized transaction that keeps its writes (record.WithIssueWrites) and settles them, as the
// daemon applies a fact, with before, where not nil, run in that transaction ahead of the fact. It
// answers the final judgement after settlement (finalJudgement) of the fact attempt's operation
// (factAttempt), which it holds to a fresh read of the transaction (assertFreshPass).
func factToTheFinalJudgement(t *testing.T, pool *pgxpool.Pool, a *Admission, reads *passReads, fact intake.Fact, before func(context.Context, pgx.Tx)) *passJudgement {
	t.Helper()
	var final *passJudgement
	if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), countedFixturePool(pool), func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return err
		}
		ctx = record.WithIssueWrites(ctx)
		handlers := Handlers(reads, testProject, a.engine, a)
		ctx, settle := intake.OpenSettlers(ctx, handlers...)
		if before != nil {
			before(ctx, tx)
		}
		if _, err := intake.ApplyHandlers(ctx, tx, fact, handlers); err != nil {
			return err
		}
		if err := settle(ctx, tx); err != nil {
			return err
		}
		op := ctx.Value(factAttemptKey{a}).(*factAttempt).op
		var err error
		if final, err = op.finalJudgement(ctx, tx); err != nil {
			return err
		}
		assertFreshPass(t, ctx, tx, a, final)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return final
}

// Each transaction reads the project once, including a matched answer's validation and
// ensuing promotion. The original aggregate assertions above and in admission_block_test.go
// remain separate: independent answer commits must not be hidden inside this measurement.
func TestAdmissionFactReadBudgetsWithAndWithoutPublication(t *testing.T) {
	t.Parallel()
	for _, publishing := range []bool{false, true} {
		t.Run(fmt.Sprintf("publishing=%t", publishing), func(t *testing.T) {
			pool := migratedPool(t)
			a, reads := passCounted(t, 1)
			if publishing {
				reads.Store = publishingStore()
			}
			firstAdmissionProject(t, pool, testProject)
			seedWaiting(t, pool, rankFirst, "A")
			registerController(t, pool)
			apply := func(id string, fact intake.Fact) {
				t.Helper()
				beforeReads, beforeEvents := reads.live, len(admissionEvents(t, pool))
				if result, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "pass-budget", id, fact,
					Handlers(reads, testProject, a.engine, a)...); err != nil || result.Refusal != nil {
					t.Fatalf("apply %s: %+v, %v", id, result, err)
				}
				if got := reads.live - beforeReads; got != 1 {
					t.Fatalf("%s read the project %d times, want one same-transaction snapshot", id, got)
				}
				wantEvents := 0
				if publishing {
					wantEvents = 1
				}
				if got := len(admissionEvents(t, pool)) - beforeEvents; got != wantEvents {
					t.Fatalf("%s published %d admission events, want %d", id, got, wantEvents)
				}
			}

			apply("unread", intake.ControllerTick{})
			assertSlots(t, pool, nil)
			ask := rankAsk(t, a)
			answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
			apply("promotion", intake.RankDecisionRead{Ask: ask, Answer: &answer})
			assertSlots(t, pool, []record.Slot{{Issue: rankFirst, Index: 0, AdmittedAt: fixedNow}})

			// The promotion changed both the line and its holders. Its replacement ask must
			// describe that committed snapshot, not the line the accepted answer promoted. With the
			// state events on, the promotion's own pass asks once its block's reader judged the
			// records it left (endPass); with them off, no reader judged them, and the next pass asks.
			if !publishing {
				apply("next-pass", intake.ControllerTick{})
			}
			finalAsk := rankAsk(t, a)
			if len(finalAsk.Starting) != 0 || len(finalAsk.Returned) != 0 || len(finalAsk.Waiting) != 0 ||
				!slices.Equal(finalAsk.Holding, []string{rankFirst}) {
				t.Fatalf("post-promotion ask = %+v, want only %s holding", finalAsk, rankFirst)
			}
			finalAnswer := buildTestRank(t, pool, a, finalAsk, record.PriorityFirst)
			apply("final-rank", intake.RankDecisionRead{Ask: finalAsk, Answer: &finalAnswer})
			if next, ok := a.TakeRankAsk(); ok {
				t.Fatalf("the stable final answer caused another read: %+v", next)
			}
			if accepted, _ := a.RankDecision(); accepted != finalAsk.ID {
				t.Fatalf("accepted rank = %d, want final answer %d", accepted, finalAsk.ID)
			}
			if publishing {
				events := admissionEvents(t, pool)
				last := events[len(events)-1].Admission
				if want := servedBlock(t, pool, a); !sameServedBlock(t, decodedBlock(t, last), want) {
					t.Fatalf("final publication = %s, want served block %v", last, want)
				}
			}
		})
	}
}

// A promotion of each kind of the line, and a permitted run's row given back after its wait
// (restoreContinuations), reads the project once: the promotion or the restore writes only the
// records of the issues it names, so the read after it is the read the line was judged from with
// those issues read again by key (refreshWritten), and the pass's final judgement is the judgement
// of a fresh read of the transaction.
func TestPromotionRefreshMatchesTheFinalSnapshot(t *testing.T) {
	t.Parallel()
	const root = "LEGION-100"
	for _, row := range []struct {
		kind      record.LineKind
		permitted bool
	}{
		{kind: record.LineReturning}, {kind: record.LineWaitingOnIssue}, {kind: record.LineWaitingOnIssue, permitted: true},
		{kind: record.LineAnswered}, {kind: record.LineQueuedRoot},
	} {
		kind, name := row.kind, fmt.Sprint(row.kind)
		if row.permitted {
			name += " with a run permit"
		}
		t.Run(name, func(t *testing.T) {
			pool := migratedPool(t)
			a, reads := passCounted(t, 1)
			reads.Store = publishingStore()
			firstAdmissionProject(t, pool, testProject)
			switch kind {
			case record.LineQueuedRoot:
				seedWaiting(t, pool, root, "A")
			case record.LineAnswered:
				waiting := quietRootRecord(root, "A", phase.AwaitingPerson)
				waiting.Awaiting = &record.Awaiting{Ask: "question", Since: record.EventMark{Seq: 1, At: fixedNow},
					AnsweredAt: new(fixedNow), AnsweredBy: record.AnsweredByAsk}
				putIssue(t, pool, waiting)
				seedLifecycle(t, pool, root)
			default:
				putIssue(t, pool, quietRootRecord(root, "A", phase.Implementing))
				seedLifecycle(t, pool, root)
				if kind == record.LineReturning {
					oweStart(t, pool, root, root, phase.Implementing)
				} else {
					inTx(t, pool, func(tx pgx.Tx) {
						if row.permitted {
							if _, err := record.NewStore().GrantRunPermit(t.Context(), tx, root, record.RunPermit{Generation: 1, GrantedAt: fixedNow,
								Source: record.RunPermitAdmission}); err != nil {
								t.Fatal(err)
							}
						}
						if _, err := tx.Exec(t.Context(), `update issues set released_for_wait_at = $1 where key = $2`, fixedNow, root); err != nil {
							t.Fatal(err)
						}
					})
				}
			}
			seedFixtureRank(t, pool, a)
			reads.live = 0
			factToTheFinalJudgement(t, pool, a, reads, intake.ControllerTick{}, func(ctx context.Context, tx pgx.Tx) {
				// Establish the fixture's real line kind before running its consumer.
				before := freshPass(t, ctx, tx, a)
				if len(before.line) != 1 || before.line[0].Kind != kind {
					t.Fatalf("fixture line = %+v, want one %v", before.line, kind)
				}
			})
			if reads.live != 1 {
				t.Fatalf("%s read the project %d times, want one read and a keyed refresh", name, reads.live)
			}
			assertSlots(t, pool, []record.Slot{{Issue: root, Index: 0, AdmittedAt: fixedNow}})
			got := issue(t, pool, root)
			if got.RunPermit == nil {
				t.Fatal("the promoted snapshot has no run permit")
			}
			if row.permitted && got.ReleasedForWaitAt != nil {
				t.Fatalf("the restored run keeps its release mark %v, want it cleared with its row's return", got.ReleasedForWaitAt)
			}
		})
	}
}

func TestAdmissionOutputsKeepOnlyAStandingJudgement(t *testing.T) {
	t.Parallel()
	const root = "LEGION-100"
	for _, startAt := range []string{"none", "before the notice", "after the notice"} {
		t.Run(startAt, func(t *testing.T) {
			pool := migratedPool(t)
			a, reads := passCounted(t, 1)
			reads.Store = publishingStore()
			firstAdmissionProject(t, pool, testProject)
			putIssue(t, pool, quietRootRecord(root, "A", phase.Implementing))
			seedLifecycle(t, pool, root)
			registerController(t, pool)
			if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), countedFixturePool(pool), func(ctx context.Context, tx pgx.Tx) error {
				if err := intake.SerializeFacts(ctx, tx); err != nil {
					return err
				}
				ctx = record.WithIssueWrites(ctx)
				op := &operation{Admission: a}
				if _, err := op.finalJudgement(ctx, tx); err != nil {
					return err
				}
				start := func() error {
					return workflow.StartOrOwe(ctx, tx, a.store, root, record.SuperviseRequest{Op: "start", Tree: root,
						Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing, Task: "Continue the implementation.", Entry: 1}, fixedNow)
				}
				if startAt == "before the notice" {
					if err := start(); err != nil {
						return err
					}
				}
				if queued, err := op.wakePassController(ctx, tx, record.ControllerNotice{Kind: record.TickNotice}, a.project, fixedNow); err != nil || !queued {
					t.Fatalf("queue the controller notice = %t, %v", queued, err)
				}
				if startAt == "after the notice" {
					if err := start(); err != nil {
						return err
					}
				}
				final, err := op.finalJudgement(ctx, tx)
				if err != nil {
					return err
				}
				returned := rankAskOf(a.project, final).Returned
				if startAt == "none" && len(returned) != 0 || startAt != "none" && !slices.Equal(returned, []string{root}) {
					t.Fatalf("the rank ask's returned issues = %v after a start %s", returned, startAt)
				}
				if err := op.queueAdmissionBlock(ctx, tx, func() (*passJudgement, error) { return final, nil }); err != nil {
					return err
				}
				final, err = op.finalJudgement(ctx, tx)
				if err != nil {
					return err
				}
				assertFreshPass(t, ctx, tx, a, final)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			wantReads := 1
			if startAt != "none" {
				wantReads = 2
			}
			if reads.live != wantReads {
				t.Fatalf("read the project %d times, want %d: output adds none; a start invalidates the read", reads.live, wantReads)
			}
			if got := len(admissionEvents(t, pool)); got != 1 {
				t.Fatalf("published %d admission events, want one final block", got)
			}
		})
	}
}

// A pass that pays the project's held todo wake (wakeForOwedTodo) writes that outbox row alone, an
// output no judgement reads, so the pass's read stands across the payment (keepLastAcross): the
// wake is made due where a controller is registered and a slot is free, and consumed where no
// controller is registered. The tick's pass reads the project once, and its final judgement is the
// judgement of a fresh read of the transaction.
func TestAPassThatPaysTheHeldTodoWakeKeepsItsRead(t *testing.T) {
	t.Parallel()
	const held = "LEGION-1"
	for _, payment := range []string{"made due", "consumed"} {
		t.Run(payment, func(t *testing.T) {
			pool := migratedPool(t)
			a, reads := passCounted(t, 1)
			firstAdmissionProject(t, pool, testProject)
			if payment == "made due" {
				registerController(t, pool)
			}
			inTx(t, pool, func(tx pgx.Tx) {
				if err := a.holdTodoWake(t.Context(), tx, held, fixedNow); err != nil {
					t.Fatal(err)
				}
			})
			assertTodoWakeRow(t, pool, held, fixedNow, record.TodoHeldAt)
			seedFixtureRank(t, pool, a)
			reads.live = 0
			factToTheFinalJudgement(t, pool, a, reads, intake.ControllerTick{}, nil)
			if reads.live != 1 {
				t.Fatalf("the pass that paid the todo wake read the project %d times, want one read kept across the payment", reads.live)
			}
			if payment == "made due" {
				assertTodoWakeRow(t, pool, held, fixedNow, fixedNow.Add(todoWakeDelay))
			} else {
				assertNoTodoWake(t, pool)
			}
		})
	}
}

// A promotion of each of these kinds refreshes by key: a first phase's start, a queued root with
// another member of its tree, and a queued root past admitted. Every write of an issue's record
// names its issue (record.IssueRecordsSince), so the read after the round is the round's first read
// with the promoted issues and every issue its writes named read again by key (refreshWritten), and
// the pass's final judgement is the judgement of a fresh read of the transaction. A holder's slot
// wait marked before the round (markSlotWaits) is a write after the pass's read, so that read no
// longer stands when the round begins, and that pass reads the project in full after its round.
func TestAPromotionRefreshesByKeyUnlessItsReadNoLongerStands(t *testing.T) {
	t.Parallel()
	const root = "LEGION-100"
	for _, boundary := range []string{"first phase", "queued root with a member", "queued root past admitted", "slot wait mark"} {
		t.Run(boundary, func(t *testing.T) {
			pool := migratedPool(t)
			a, reads := passCounted(t, 3)
			firstAdmissionProject(t, pool, testProject)
			expectedKind := record.LineQueuedRoot
			switch boundary {
			case "first phase":
				seedSlotted(t, pool, root, "A")
				seedGate(t, pool, record.DesignGate{Issue: root, ArtifactID: "artifact-root", LatestVersion: 1, ApprovedVersion: new(1)})
				expectedKind = record.LineFirstPhase
			case "queued root past admitted":
				carriedRoot(t, pool, root, phase.Accepting, "A")
			default:
				seedWaiting(t, pool, root, "A")
			}
			if boundary == "queued root with a member" {
				capMember(t, pool, root, "LEGION-101", phase.Admitted, "todo", "B")
			}
			if boundary == "slot wait mark" {
				// This root's architect is writing its unopened design gate. MainRule keeps
				// its slot through the link wait, which markSlotWaits must date before promotion.
				seedSlottedInPhase(t, pool, testProject, "LEGION-102", "B", phase.Admitted, nil)
				seedMirror(t, pool, "LEGION-102", "in_progress", "LEGION-199")
				seedMirror(t, pool, "LEGION-199", "in_progress")
			}
			seedFixtureRank(t, pool, a)
			reads.live = 0
			final := factToTheFinalJudgement(t, pool, a, reads, intake.ControllerTick{}, func(ctx context.Context, tx pgx.Tx) {
				before := freshPass(t, ctx, tx, a)
				if !slices.ContainsFunc(before.line, func(entry record.LineEntry) bool {
					return entry.Issue.Key == root && entry.Kind == expectedKind
				}) {
					t.Fatalf("fixture line = %+v, want %s as %v", before.line, root, expectedKind)
				}
			})
			if boundary == "slot wait mark" {
				found := false
				for _, slot := range final.slots {
					found = found || slot.Issue == "LEGION-102" && slot.WaitsSince != nil
				}
				if !found {
					t.Fatal("the pre-loop holder's slot wait was not marked; the fallback premise is missing")
				}
			}
			want, why := 1, "the initial snapshot and a refresh by key"
			if boundary == "slot wait mark" {
				want, why = 2, "the initial snapshot and one full refresh"
			}
			if reads.live != want {
				t.Fatalf("%s read the project %d times, want %d: %s", boundary, reads.live, want, why)
			}
			if !holdsSlot(t, pool, root) {
				t.Fatal("the refresh prevented the root's promotion")
			}
			if boundary == "first phase" && issue(t, pool, root).Phase == phase.Admitted {
				t.Fatal("the first phase never started")
			}
		})
	}
}

// A queued root of a re-admitted tree brings its members back in its promotion (returnOwedMembers),
// so the promotion writes the records of issues other than the one it promotes: the member a person
// reopened at done re-enters at admitted on a new generation. Each of those writes names its issue
// (record.IssueRecordsSince), so the read after the round reads those issues again by key with the
// root (refreshWritten): the pass reads the project once, and its final judgement is the judgement
// of a fresh read of the transaction.
func TestARefreshAfterAReadmittedTreesPromotionReadsItsMembersByKey(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	a, reads := passCounted(t, 1)
	readmittedTree(t, pool, a, false)
	reopened := issue(t, pool, rmReopened)
	// The run that holds the cap's one slot ends before the pass under test reads the project, so
	// the pass finds the slot free and promotes the re-admitted root with nothing written before
	// its round.
	active := issue(t, pool, rmActive)
	active.Phase, active.Status, active.DispatchStatus = phase.Done, "done", "done"
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		if err := seedPut(t.Context(), tx, records, active); err != nil {
			t.Fatal(err)
		}
		if err := records.ReleaseSlot(t.Context(), tx, rmActive); err != nil {
			t.Fatal(err)
		}
	})
	seedFixtureRank(t, pool, a)
	reads.live = 0
	factToTheFinalJudgement(t, pool, a, reads, intake.ControllerTick{}, func(ctx context.Context, tx pgx.Tx) {
		before := freshPass(t, ctx, tx, a)
		if !slices.ContainsFunc(before.line, func(entry record.LineEntry) bool {
			return entry.Issue.Key == rmRoot && entry.Kind == record.LineQueuedRoot
		}) {
			t.Fatalf("fixture line = %+v, want %s as a queued root", before.line, rmRoot)
		}
	})
	if reads.live != 1 {
		t.Fatalf("the re-admitted root's promotion read the project %d times, want the initial snapshot and a refresh by key", reads.live)
	}
	if !holdsSlot(t, pool, rmRoot) {
		t.Fatalf("the slots = %#v, want the re-admitted %s promoted onto the free one", slots(t, pool), rmRoot)
	}
	if got := issue(t, pool, rmReopened); got.Phase != phase.Admitted || got.Generation <= reopened.Generation {
		t.Fatalf("the reopened %s = phase %s at generation %d, want it re-entered at admitted on a generation after %d: the premise that the promotion writes another issue's record",
			rmReopened, got.Phase, got.Generation, reopened.Generation)
	}
}

// uncountedPassStore models Postgres with transaction write counts unavailable. All reads and
// writes still use the real store, so freshness and the conservative full-read fallback remain
// observable rather than being answered by the fixture.
type uncountedPassStore struct{ record.Store }

func (s uncountedPassStore) JudgedWrites(context.Context, pgx.Tx) (int64, bool, error) {
	return 0, false, nil
}

func TestPromotionRefreshRejectsAnIncompleteSnapshot(t *testing.T) {
	t.Parallel()
	const root = "LEGION-100"
	for _, boundary := range []string{"not stood", "counts unavailable", "new issue", "missing issue", "done issue", "unknown key"} {
		t.Run(boundary, func(t *testing.T) {
			pool := migratedPool(t)
			a, reads := passCounted(t, 1)
			seedWaiting(t, pool, root, "A")
			if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), countedFixturePool(pool), func(ctx context.Context, tx pgx.Tx) error {
				if err := intake.SerializeFacts(ctx, tx); err != nil {
					return err
				}
				ctx = record.WithIssueWrites(ctx)
				op := &operation{Admission: a}
				if _, err := op.finalJudgement(ctx, tx); err != nil {
					return err
				}
				read, err := op.standingLast(ctx, tx)
				if err != nil || read == nil {
					t.Fatalf("the first read stands = %+v, %v; want it standing before any write", read, err)
				}
				keys := []string{root}
				// A handout writes the root's record after the read, so the read no longer stands,
				// and the fallback reads the project again.
				if err := a.store.StartHandout(ctx, tx, root); err != nil {
					return err
				}
				switch boundary {
				case "not stood":
					read = nil
				case "counts unavailable":
					reads.Store = uncountedPassStore{Store: reads.Store}
				case "new issue":
					created := quietRootRecord("LEGION-101", "B", phase.Admitted)
					if err := seedPut(ctx, tx, a.store, created); err != nil {
						return err
					}
				case "missing issue":
					if _, err := tx.Exec(ctx, `delete from issues where key = $1`, root); err != nil {
						return err
					}
				case "done issue":
					done := read.issues[0]
					done.Phase, done.Status = phase.Done, "done"
					if err := seedPut(ctx, tx, a.store, done); err != nil {
						return err
					}
				case "unknown key":
					keys = append(keys, "LEGION-199")
				}
				refreshed, err := op.refreshWritten(ctx, tx, read, keys)
				if err != nil {
					return err
				}
				final, err := op.judge(ctx, tx, refreshed)
				if err != nil {
					return err
				}
				assertFreshPass(t, ctx, tx, a, final)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if reads.live != 2 {
				t.Fatalf("%s read the project %d times, want the initial read and conservative full refresh", boundary, reads.live)
			}
		})
	}
}
