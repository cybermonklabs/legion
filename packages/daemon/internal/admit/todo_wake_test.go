package admit

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// assertTodoWakeRow reads the durable wake itself, held or released. The payload must remain a
// normal controller todo notice that the strict outbox decoder understands.
func assertTodoWakeRow(t *testing.T, pool *pgxpool.Pool, issue string, created, next time.Time) record.OutboxRow {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox
		where kind = 'controller_notice' and payload->>'kind' = 'todo'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("%d todo wake rows, want exactly one for %s", count, issue)
	}
	var row record.OutboxRow
	if err := pool.QueryRow(context.Background(), `select id, kind, issue, payload, created_at, next_at from outbox
		where kind = 'controller_notice' and payload->>'kind' = 'todo'`).
		Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload, &row.CreatedAt, &row.NextAt); err != nil {
		t.Fatal(err)
	}
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		t.Fatalf("decode the todo wake: %v", err)
	}
	if row.Issue != issue || !row.CreatedAt.Equal(created) || !row.NextAt.Equal(next) ||
		!reflect.DeepEqual(payload, record.ControllerNotice{Kind: record.TodoNotice}) {
		t.Fatalf("todo wake = %+v, payload %#v; want %s created %s, next %s, a normal todo notice", row, payload, issue, created, next)
	}
	return row
}

func assertNoTodoWake(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox
		where kind = 'controller_notice' and payload->>'kind' = 'todo'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("%d todo wakes remain, want none", count)
	}
}

// assertTodoWakeDue uses the outbox's real due-row rule, not a next_at comparison in the test.
func assertTodoWakeDue(t *testing.T, pool *pgxpool.Pool, at time.Time, wantID int64) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		rows, err := record.NewStore().DueRows(context.Background(), tx, testProject, "", record.LaneBoard, nil, at)
		if err != nil {
			t.Fatal(err)
		}
		var ids []int64
		for _, row := range rows {
			if row.Kind != record.OutboxKindControllerNotice {
				continue
			}
			payload, err := record.DecodeOutboxPayload(row)
			if err != nil {
				t.Fatal(err)
			}
			if payload.(record.ControllerNotice).Kind == record.TodoNotice {
				ids = append(ids, row.ID)
			}
		}
		if wantID == 0 && len(ids) != 0 || wantID != 0 && (len(ids) != 1 || ids[0] != wantID) {
			t.Fatalf("todo rows due at %s = %v, want only row %d (0 for none)", at, ids, wantID)
		}
	})
}

func finishTodoWake(t *testing.T, pool *pgxpool.Pool, row record.OutboxRow, at time.Time) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		leased, ok, err := records.ClaimRow(context.Background(), tx, row.ID, at, time.Minute)
		if err != nil || !ok {
			t.Fatalf("claim todo wake %d: %t, %v", row.ID, ok, err)
		}
		if err := records.FinishLeasedOutbox(context.Background(), tx, leased.ID, leased.LeaseToken); err != nil {
			t.Fatalf("finish todo wake %d: %v", row.ID, err)
		}
	})
}

// A committed todo event keeps its first issue and original due across a stop before payment.
// Boot and recovery use the same durable intent even with owed=paid=0. Their final slot judgement
// either releases the wake or consumes it; freeing a slot later cannot revive a consumed wake.
func TestAnUnlabelledTodoWakeSurvivesAStopUntilTheBootsPayingPass(t *testing.T) {
	t.Parallel()
	const first, second, running = "LEGION-FIRST", "LEGION-SECOND", "LEGION-RUNNING"
	for _, recovery := range []bool{false, true} {
		for _, tc := range []struct {
			name       string
			full       bool
			controller bool
			paid       bool
		}{
			{name: "a free slot", controller: true},
			{name: "no free slot on the paying pass", full: true, controller: true},
			{name: "no controller on the paying pass"},
			{name: "already paid and delivered", controller: true, paid: true},
		} {
			t.Run(fmt.Sprintf("recovery=%t/%s", recovery, tc.name), func(t *testing.T) {
				t.Parallel()
				pool := migratedPool(t)
				stopped, reads := passCounted(t, 1)
				now := fixedNow
				stopped.now = func() time.Time { return now }
				if tc.controller {
					registerController(t, pool)
				}
				if tc.full {
					seedSlotted(t, pool, running, "A")
				}
				applyUnsettled(t, pool, "dispatch", "first", unlabelledTodo(first), engineStub{}, stopped)
				// Redelivery of the same committed event must not add an intent or an owe.
				applyUnsettled(t, pool, "dispatch", "first", unlabelledTodo(first), engineStub{}, stopped)
				now = fixedNow.Add(5 * time.Second)
				applyUnsettled(t, pool, "dispatch", "second", unlabelledTodo(second), engineStub{}, stopped)
				if reads.live != 0 {
					t.Fatalf("ordinary events read the project %d times, want zero", reads.live)
				}
				if owed, paid := owedCounts(stopped); owed != 2 || paid != 0 {
					t.Fatalf("ordinary events left owed=%d paid=%d, want 2, 0", owed, paid)
				}
				held := assertTodoWakeRow(t, pool, first, fixedNow, record.TodoHeldAt)
				assertTodoWakeDue(t, pool, fixedNow.Add(time.Hour), 0)
				if tc.paid {
					settleAdmission(t, pool, stopped)
					row := assertTodoWakeRow(t, pool, first, fixedNow, fixedNow.Add(todoWakeDelay))
					finishTodoWake(t, pool, row, fixedNow.Add(todoWakeDelay))
				}

				// Discard stopped: the new admission shares only the database with it.
				booted := quiet(t, 1)
				booted.now = func() time.Time { return fixedNow.Add(10 * time.Second) }
				if owed, paid := owedCounts(booted); owed != 0 || paid != 0 {
					t.Fatalf("new admission has owed=%d paid=%d, want 0, 0", owed, paid)
				}
				if recovery {
					if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
						if err := testpg.TakeExclusive(ctx, tx); err != nil {
							return err
						}
						_, err := booted.Recover(ctx, tx, nil, 0, intake.DispatchConsumerPosition{})
						return err
					}); err != nil {
						t.Fatal(err)
					}
				} else {
					reconcile(t, pool, booted, nil)
				}
				settleAdmission(t, pool, booted)
				if !tc.full && tc.controller && !tc.paid {
					row := assertTodoWakeRow(t, pool, first, fixedNow, fixedNow.Add(todoWakeDelay))
					if row.ID != held.ID {
						t.Fatalf("paying pass replaced row %d with %d, want the original intent released", held.ID, row.ID)
					}
					assertControllerNotices(t, pool, []effect{{kind: record.OutboxKindControllerNotice, issue: first,
						payload: record.ControllerNotice{Kind: record.TodoNotice}}})
					assertTodoWakeDue(t, pool, fixedNow.Add(todoWakeDelay-time.Microsecond), 0)
					assertTodoWakeDue(t, pool, fixedNow.Add(todoWakeDelay), row.ID)
				} else {
					assertNoTodoWake(t, pool)
					assertControllerNotices(t, pool, nil)
				}
				if tc.full {
					apply(t, pool, booted, "done", intake.DispatchIssue{Key: running, ResolvedRepo: "acme/widgets", Seq: 2,
						Type: "issue.updated", Status: "in_progress", Title: running, Rank: "A", HandedOver: handed},
						engineStub{store: record.NewStore(), done: running})
					assertControllerNotices(t, pool, []effect{{kind: record.OutboxKindControllerNotice, issue: running,
						payload: record.ControllerNotice{Kind: record.SlotFreeNotice}}})
					assertNoTodoWake(t, pool)
				}
			})
		}
	}
}

// A failure after admission has written its intent or paid it rolls back that effect too. A
// rolled-back payment can neither release an unjudged wake nor lose a held one by consuming it.
func TestATodoWakeIntentAndItsPaymentRollBackWithTheirFacts(t *testing.T) {
	t.Parallel()
	for _, full := range []bool{false, true} {
		t.Run(fmt.Sprintf("full=%t", full), func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission := quiet(t, 1)
			registerController(t, pool)
			if full {
				seedSlotted(t, pool, "LEGION-RUNNING", "A")
			}
			abort := errors.New("abort after admission")
			if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "dispatch", "todo", unlabelledTodo("LEGION-1"),
				engineStub{}, admission, abortTodoFact{abort}); !errors.Is(err, abort) {
				t.Fatalf("aborted event returned %v, want %v", err, abort)
			}
			assertNoTodoWake(t, pool)
			if owed, paid := owedCounts(admission); owed != 0 || paid != 0 {
				t.Fatalf("aborted event left owed=%d paid=%d, want 0, 0", owed, paid)
			}
			applyUnsettled(t, pool, "dispatch", "todo", unlabelledTodo("LEGION-1"), engineStub{}, admission)
			held := assertTodoWakeRow(t, pool, "LEGION-1", fixedNow, record.TodoHeldAt)
			if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "owed-pass", "pay", intake.OwedPass{},
				admission, abortTodoFact{abort}); !errors.Is(err, abort) {
				t.Fatalf("aborted payment returned %v, want %v", err, abort)
			}
			if row := assertTodoWakeRow(t, pool, "LEGION-1", fixedNow, record.TodoHeldAt); row.ID != held.ID {
				t.Fatalf("rollback replaced held row %d with %d", held.ID, row.ID)
			}
			assertTodoWakeDue(t, pool, fixedNow.Add(time.Hour), 0)
			if owed, paid := owedCounts(admission); owed != 1 || paid != 0 {
				t.Fatalf("aborted payment left owed=%d paid=%d, want 1, 0", owed, paid)
			}
			settleAdmission(t, pool, admission)
			if full {
				assertNoTodoWake(t, pool)
			} else {
				assertTodoWakeRow(t, pool, "LEGION-1", fixedNow, fixedNow.Add(todoWakeDelay))
			}
		})
	}
}

type abortTodoFact struct{ err error }

func (h abortTodoFact) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	return intake.Result{}, h.err
}

// The paying transaction releases its wake even when the store cannot yet report its commit.
// After that wake is delivered, a later event's held row survives the older pass's real late
// hooks, both before and after a newer pass pays it. No in-memory deletion decides either row.
func TestTheLateHookOfAPassWhoseOutcomeWasUnknownLeavesANewerTodoWakeOwed(t *testing.T) {
	t.Parallel()
	for _, payBeforeHook := range []bool{false, true} {
		t.Run(fmt.Sprintf("newer payment before late hook=%t", payBeforeHook), func(t *testing.T) {
			t.Parallel()
			r := newOutcomeRig(t)
			r.admission.cap = 2
			registerController(t, r.direct)
			applyUnsettled(t, r.direct, "dispatch", "first-todo", unlabelledTodo("LEGION-FIRST"), engineStub{}, r.admission)
			r.clock.Set(second(1))
			fired := r.fault.Cut(outcomeFactMatch, testdb.CutAfterCommitRefusing)
			payment := applying(r.faulted, "owed-pass", "first-payment", intake.OwedPass{}, r.admission)
			testdb.Met(t, fired)
			if err := testwait.Receive(t, "the payment whose outcome is unknown", payment); !errors.Is(err, pg.ErrCommitOutcomeUnknown) {
				t.Fatalf("payment returned %v, want unknown commit outcome", err)
			}
			first := assertTodoWakeRow(t, r.direct, "LEGION-FIRST", fixedNow, fixedNow.Add(todoWakeDelay))
			finishTodoWake(t, r.direct, first, fixedNow.Add(todoWakeDelay))
			r.clock.Set(second(35))
			applyUnsettled(t, r.shared, "dispatch", "newer-todo", unlabelledTodo("LEGION-NEWER"), engineStub{}, r.admission)
			newer := assertTodoWakeRow(t, r.direct, "LEGION-NEWER", second(35), record.TodoHeldAt)
			if payBeforeHook {
				r.clock.Set(second(36))
				applyOwedPass(t, r.shared, r.admission, second(1))
				assertTodoWakeRow(t, r.direct, "LEGION-NEWER", second(35), second(35).Add(todoWakeDelay))
			}
			r.fault.Refuse(false)
			wantPasses := 1
			if payBeforeHook {
				wantPasses++
			}
			r.waitPasses(t, "all payment reports including the older late hook", wantPasses)
			r.waitLines(t, "all payment log hooks", wantPasses)
			if !payBeforeHook {
				assertTodoWakeRow(t, r.direct, "LEGION-NEWER", second(35), record.TodoHeldAt)
				r.clock.Set(second(37))
				settleAdmission(t, r.direct, r.admission)
			}
			if row := assertTodoWakeRow(t, r.direct, "LEGION-NEWER", second(35), second(35).Add(todoWakeDelay)); row.ID != newer.ID {
				t.Fatalf("late hooks replaced newer wake %d with %d", newer.ID, row.ID)
			}
			assertTodoWakeDue(t, r.direct, second(35).Add(todoWakeDelay), newer.ID)
		})
	}
}

// Only a real paying pass may consume an intent. Facts with no promotion pass leave it held,
// even when they judge the admission block for their own purpose.
func TestAFactWithoutAPayingPassLeavesTheTodoWakeHeld(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission, reads := passCounted(t, 1)
	reconcile(t, pool, admission, nil)
	registerController(t, pool)
	applyUnsettled(t, pool, "dispatch", "todo", unlabelledTodo("LEGION-1"), engineStub{}, admission)
	held := assertTodoWakeRow(t, pool, "LEGION-1", fixedNow, record.TodoHeldAt)
	for _, tc := range []struct {
		name      string
		fact      intake.Fact
		readsNone bool
	}{
		{name: "an unrelated push", readsNone: true, fact: intake.Push{Repo: "acme/widgets", Branch: "unrecorded", Before: "1111111", After: "2222222"}},
		{name: "a stale owed pass", readsNone: true, fact: intake.OwedPass{Since: fixedNow.Add(-time.Second)}},
		{name: "the entry sweep", fact: intake.EntrySweep{}},
		{name: "the linger deadline", fact: intake.LingerDeadline{}},
	} {
		reads.live = 0
		applyUnsettled(t, pool, "no-paying-pass", tc.name, tc.fact, engineStub{}, admission)
		if tc.readsNone && reads.live != 0 {
			t.Fatalf("%s read the project %d times, want zero", tc.name, reads.live)
		}
		if row := assertTodoWakeRow(t, pool, "LEGION-1", fixedNow, record.TodoHeldAt); row.ID != held.ID {
			t.Fatalf("%s replaced held row %d with %d", tc.name, held.ID, row.ID)
		}
		assertTodoWakeDue(t, pool, fixedNow.Add(time.Hour), 0)
	}
	settleAdmission(t, pool, admission)
	assertTodoWakeRow(t, pool, "LEGION-1", fixedNow, fixedNow.Add(todoWakeDelay))
}

// A normal todo notice already awaiting publication supersedes the held intent. Payment consumes
// only the held row and leaves the publishable notice's identity, payload and due time alone.
func TestAPublishableTodoWakeCoversAHeldIntent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	registerController(t, pool)
	applyUnsettled(t, pool, "dispatch", "todo", unlabelledTodo("LEGION-HELD"), engineStub{}, admission)
	publishable, err := record.NewOutboxRow("LEGION-PUBLISHABLE", record.ControllerNotice{Kind: record.TodoNotice}, fixedNow.Add(20*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	publishable.CreatedAt = fixedNow.Add(-10 * time.Second)
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().Enqueue(context.Background(), tx, publishable); err != nil {
			t.Fatal(err)
		}
	})
	settleAdmission(t, pool, admission)
	assertTodoWakeRow(t, pool, publishable.Issue, publishable.CreatedAt, publishable.NextAt)
}

// Two unknown commits can report in reverse order after another event has committed. Both
// payments already changed their own rows durably, so neither late hook may consume that event's
// newer intent, and the next pass must still release it at its own original due time.
func TestTwoLateTodoPaymentHooksCannotConsumeANewerIntent(t *testing.T) {
	t.Parallel()
	r := newOutcomeRig(t)
	r.admission.cap = 2
	registerController(t, r.direct)
	applyUnsettled(t, r.direct, "dispatch", "first-todo", unlabelledTodo("LEGION-FIRST"), engineStub{}, r.admission)
	r.clock.Set(second(1))
	fired := r.fault.Cut(outcomeFactMatch, testdb.CutAfterCommitRefusing)
	firstPayment := applying(r.faulted, "owed-pass", "first-payment", intake.OwedPass{}, r.admission)
	testdb.Met(t, fired)
	if err := testwait.Receive(t, "the first unknown payment", firstPayment); !errors.Is(err, pg.ErrCommitOutcomeUnknown) {
		t.Fatalf("first payment returned %v, want unknown commit outcome", err)
	}
	first := assertTodoWakeRow(t, r.direct, "LEGION-FIRST", fixedNow, fixedNow.Add(todoWakeDelay))
	finishTodoWake(t, r.direct, first, fixedNow.Add(todoWakeDelay))

	r.clock.Set(second(35))
	applyUnsettled(t, r.shared, "dispatch", "second-todo", unlabelledTodo("LEGION-SECOND"), engineStub{}, r.admission)
	proxied, laterFault := testdb.CommitFaults(t, r.direct.Config().ConnString())
	laterPool := testpg.ForProject(openOutcomePool(t, proxied))
	r.clock.Set(second(36))
	laterFired := laterFault.Cut(outcomeFactMatch, testdb.CutAfterCommitRefusing)
	secondPayment := applying(laterPool, "owed-pass", "second-payment", intake.OwedPass{Since: second(1)}, r.admission)
	testdb.Met(t, laterFired)
	if err := testwait.Receive(t, "the second unknown payment", secondPayment); !errors.Is(err, pg.ErrCommitOutcomeUnknown) {
		t.Fatalf("second payment returned %v, want unknown commit outcome", err)
	}
	secondWake := assertTodoWakeRow(t, r.direct, "LEGION-SECOND", second(35), second(35).Add(todoWakeDelay))
	finishTodoWake(t, r.direct, secondWake, second(35).Add(todoWakeDelay))

	r.clock.Set(second(70))
	applyUnsettled(t, r.shared, "dispatch", "newest-todo", unlabelledTodo("LEGION-NEWEST"), engineStub{}, r.admission)
	newest := assertTodoWakeRow(t, r.direct, "LEGION-NEWEST", second(70), record.TodoHeldAt)
	laterFault.Refuse(false)
	r.waitPasses(t, "the second payment's hook before the first", 1)
	r.waitLines(t, "the second payment's log hook", 1)
	assertTodoWakeRow(t, r.direct, "LEGION-NEWEST", second(70), record.TodoHeldAt)
	r.fault.Refuse(false)
	r.waitPasses(t, "the first payment's hook after the second", 2)
	r.waitLines(t, "both late payment log hooks", 2)
	r.wantCounts(t, "after both late hooks", 3, 2)
	assertTodoWakeRow(t, r.direct, "LEGION-NEWEST", second(70), record.TodoHeldAt)
	r.clock.Set(second(71))
	settleAdmission(t, r.direct, r.admission)
	if row := assertTodoWakeRow(t, r.direct, "LEGION-NEWEST", second(70), second(70).Add(todoWakeDelay)); row.ID != newest.ID {
		t.Fatalf("late hooks replaced newest wake %d with %d", newest.ID, row.ID)
	}
	assertTodoWakeDue(t, r.direct, second(70).Add(todoWakeDelay), newest.ID)
}
