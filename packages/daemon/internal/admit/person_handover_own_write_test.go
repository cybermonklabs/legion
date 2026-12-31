package admit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

// The outbox writes a person's handover through the daemon's own-write record and finishes its
// row before the daemon applies the event of that write. A listing read before the write still
// shows the issue in triage with the person's label, and the recovery pass applies it in that
// window: the issue is unrecorded and no handover row is pending.
func TestAListingReadBeforeTheDaemonsOwnHandoverWriteQueuesNoSecondHandover(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	var logged bytes.Buffer
	admission := newAdmission(t, 1, slog.New(slog.NewJSONHandler(&logged, nil)))

	written := labelledByAPerson("LEGION-320", "labelled by a person before the boot")
	listPersonLabels(t, pool, admission, false, written)
	assertEffects(t, pool, []effect{
		{kind: record.OutboxKindDispatchStatus, issue: written.Key, payload: record.PersonHandoverStatusWrite("todo", "triage")},
	})
	row := personHandoverRow(t, pool, written.Key)
	writeOwnHandover(t, pool, written, row)
	finishHandoverRow(t, pool, written.Key, row)
	assertEffects(t, pool, nil)

	labelled := labelledByAPerson("LEGION-321", "labelled by a person while the daemon runs")
	listPersonLabels(t, pool, admission, true, written, labelled)
	assertEffects(t, pool, []effect{
		{kind: record.OutboxKindDispatchStatus, issue: labelled.Key, payload: record.PersonHandoverStatusWrite("todo", "triage")},
	})
	assertPersonHandoverLines(t, &logged, written.Key, "listing", 1)
	assertPersonHandoverLines(t, &logged, labelled.Key, "listing", 1)
}

// The listing queues the handover while the person's label event is still on its way. The outbox
// writes todo over a reading at that event's sequence and finishes its row, and the label event
// then applies before the event of the write: the issue is unrecorded and no handover row is pending.
func TestAPersonsLabelEventDelayedPastTheDaemonsOwnHandoverWriteQueuesNoSecondHandover(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	var logged bytes.Buffer
	admission := newAdmission(t, 1, slog.New(slog.NewJSONHandler(&logged, nil)))

	written := labelledByAPerson("LEGION-322", "labelled by a person; its label event comes late")
	listPersonLabels(t, pool, admission, false, written)
	row := personHandoverRow(t, pool, written.Key)
	writeOwnHandover(t, pool, written, row)
	finishHandoverRow(t, pool, written.Key, row)
	assertEffects(t, pool, nil)

	labelled := labelledByAPerson("LEGION-323", "labelled by a person; only its event is read")
	for _, listed := range []intake.DispatchIssue{written, labelled} {
		apply(t, pool, admission, "labelled-by-a-person-"+listed.Key, labelEvent(listed), engineStub{})
	}
	assertEffects(t, pool, []effect{
		{kind: record.OutboxKindDispatchStatus, issue: labelled.Key, payload: record.PersonHandoverStatusWrite("todo", "triage")},
	})
	assertPersonHandoverLines(t, &logged, written.Key, "event", 0)
	assertPersonHandoverLines(t, &logged, labelled.Key, "event", 1)
}

// The outbox records its write and finishes its row in transactions of its own, which can commit
// between two reads of the listing's transaction. The handover decision reads the pending row
// before the own-write record: the record is committed before the row is finished, so a read that
// finds the row gone then finds the record.
func TestAHandoverWriteThatSettlesBetweenTheListingsReadsQueuesNoSecondHandover(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	var logged bytes.Buffer
	admission := newAdmission(t, 1, slog.New(slog.NewJSONHandler(&logged, nil)))

	outbox := outboxPool(t, pool)
	written := labelledByAPerson("LEGION-324", "labelled by a person; its write settles during the listing")
	listPersonLabels(t, pool, admission, false, written)
	row := personHandoverRow(t, pool, written.Key)
	settled := false
	admission.store = &handoverReadBarrier{Store: admission.store, issue: written.Key, afterRead: func() {
		settled = true
		writeOwnHandover(t, outbox, written, row)
		finishHandoverRow(t, outbox, written.Key, row)
	}}

	labelled := labelledByAPerson("LEGION-325", "labelled by a person while the daemon runs")
	listPersonLabels(t, pool, admission, true, written, labelled)
	if !settled {
		t.Fatalf("the listing read neither the pending handover nor the own writes of %s", written.Key)
	}
	assertEffects(t, pool, []effect{
		{kind: record.OutboxKindDispatchStatus, issue: labelled.Key, payload: record.PersonHandoverStatusWrite("todo", "triage")},
	})
	assertPersonHandoverLines(t, &logged, written.Key, "listing", 1)
	assertPersonHandoverLines(t, &logged, labelled.Key, "listing", 1)
}

// The outbox drops the own-write record of a write Dispatch refused only when that attempt is the one
// that recorded it: a refused retry of an earlier attempt, which may still land, leaves the record, and
// the outbox finishes the row. A record Dispatch did not take stands for no todo the daemon wrote, so a
// listing and a late label event queue the handover again, and that handover fences the earlier attempt.
func TestAHandoverWriteDispatchDidNotTakeLeavesTheHandoverFreeToQueueAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	var logged bytes.Buffer
	admission := newAdmission(t, 1, slog.New(slog.NewJSONHandler(&logged, nil)))

	listed := labelledByAPerson("LEGION-326", "labelled by a person; Dispatch refused the write")
	late := labelledByAPerson("LEGION-327", "labelled by a person; Dispatch refused the write and its label event comes late")
	listPersonLabels(t, pool, admission, false, listed, late)
	for _, refused := range []intake.DispatchIssue{listed, late} {
		row := personHandoverRow(t, pool, refused.Key)
		refuseOwnHandover(t, pool, refused, row)
		finishHandoverRow(t, pool, refused.Key, row)
	}
	assertEffects(t, pool, nil)

	listPersonLabels(t, pool, admission, true, listed)
	apply(t, pool, admission, "labelled-by-a-person-"+late.Key, labelEvent(late), engineStub{})
	assertEffects(t, pool, []effect{
		{kind: record.OutboxKindDispatchStatus, issue: listed.Key, payload: record.PersonHandoverStatusWrite("todo", "triage")},
		{kind: record.OutboxKindDispatchStatus, issue: late.Key, payload: record.PersonHandoverStatusWrite("todo", "triage")},
	})
	assertPersonHandoverLines(t, &logged, listed.Key, "listing", 2)
	assertPersonHandoverLines(t, &logged, late.Key, "listing", 1)
	assertPersonHandoverLines(t, &logged, late.Key, "event", 1)
}

type handoverReadBarrier struct {
	record.Store
	issue     string
	once      sync.Once
	afterRead func()
}

func (s *handoverReadBarrier) PersonHandoverPending(ctx context.Context, tx pgx.Tx, issue string) (bool, error) {
	pending, err := s.Store.PersonHandoverPending(ctx, tx, issue)
	s.after(issue, err)
	return pending, err
}

func (s *handoverReadBarrier) OwnWriteAskersBelow(ctx context.Context, tx pgx.Tx, issue string, seq int64) ([]record.OwnWriteAsker, error) {
	askers, err := s.Store.OwnWriteAskersBelow(ctx, tx, issue, seq)
	s.after(issue, err)
	return askers, err
}

func (s *handoverReadBarrier) after(issue string, err error) {
	if err == nil && issue == s.issue {
		s.once.Do(s.afterRead)
	}
}

func labelledByAPerson(key, title string) intake.DispatchIssue {
	listed := intake.ListedIssue(dispatch.IssueSummary{Key: key, ResolvedRepo: "acme/widgets", Title: title, Status: "triage", Rank: "A", HandedOver: true, LastSeq: 2})
	listed.LabelSetter = "user"
	return listed
}

func labelEvent(listed intake.DispatchIssue) intake.DispatchIssue {
	return intake.DispatchIssue{Key: listed.Key, ResolvedRepo: listed.ResolvedRepo, Seq: listed.Seq, Type: "issue.updated", Status: "triage",
		Title: listed.Title, Rank: listed.Rank, HandedOver: handed, LabelSetter: listed.LabelSetter}
}

func listPersonLabels(t *testing.T, pool *pgxpool.Pool, admission *Admission, recovery bool, listed ...intake.DispatchIssue) {
	t.Helper()
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		ctx, settle := intake.OpenSettlers(ctx, admission)
		pass := admission.Reconcile
		if recovery {
			pass = admission.Recover
		}
		if _, err := pass(ctx, tx, listed, intake.BarrierAt(heldSource, 2), consumerAt(admission, 2, true)); err != nil {
			return err
		}
		return settle(ctx, tx)
	}); err != nil {
		t.Fatalf("listing (recovery %t): %v", recovery, err)
	}
	drainRank(t, pool, admission)
}

func personHandoverRow(t *testing.T, pool *pgxpool.Pool, key string) int64 {
	t.Helper()
	var row int64
	if err := pool.QueryRow(context.Background(), `select id from outbox where kind = $1 and issue = $2 and payload->>'kind' = $3`,
		string(record.OutboxKindDispatchStatus), key, string(record.PersonHandoverStatusRow)).Scan(&row); err != nil {
		t.Fatalf("read the handover row of %s: %v", key, err)
	}
	return row
}

func writeOwnHandover(t *testing.T, pool *pgxpool.Pool, written intake.DispatchIssue, row int64) {
	t.Helper()
	counted := projectPool(t, pool)
	ctx := t.Context()
	if err := intake.WriteOwnStatus(ctx, counted, record.NewStore(), intake.OwnWrite{
		Asker:            ownHandoverAsker(written, row),
		RetakesSameWrite: true,
		Send: func(held record.OwnWriteAsker, _ bool) (bool, error) {
			return false, store.Transact(ctx, counted, func(ctx context.Context, tx pgx.Tx) error {
				return record.NewStore().LandOwnWriteAsker(ctx, tx, held, held.ReadingSeq+1)
			})
		},
	}); err != nil {
		t.Fatalf("write the handover of %s at sequence %d: %v", written.Key, written.Seq, err)
	}
}

func refuseOwnHandover(t *testing.T, pool *pgxpool.Pool, written intake.DispatchIssue, row int64) {
	t.Helper()
	refused := errors.New("Dispatch refused the status write")
	if err := intake.WriteOwnStatus(t.Context(), projectPool(t, pool), record.NewStore(), intake.OwnWrite{
		Asker:            ownHandoverAsker(written, row),
		RetakesSameWrite: true,
		Send:             func(record.OwnWriteAsker, bool) (bool, error) { return false, refused },
	}); !errors.Is(err, refused) {
		t.Fatalf("write the handover of %s at sequence %d returned %v, want Dispatch's refusal", written.Key, written.Seq, err)
	}
}

func ownHandoverAsker(written intake.DispatchIssue, row int64) record.OwnWriteAsker {
	return record.OwnWriteAsker{Issue: written.Key, ReadingSeq: written.Seq, Status: "todo", Operation: fmt.Sprintf("legion:outbox:%d", row)}
}

func projectPool(t *testing.T, pool *pgxpool.Pool) *store.Pool {
	t.Helper()
	counted, ok := testpg.ForProject(pool).(*store.Pool)
	if !ok {
		t.Fatalf("the project pool is %T, want *store.Pool", testpg.ForProject(pool))
	}
	return counted
}

func finishHandoverRow(t *testing.T, pool *pgxpool.Pool, key string, row int64) {
	t.Helper()
	if err := store.Transact(t.Context(), projectPool(t, pool), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().FinishOutbox(ctx, tx, row, "")
	}); err != nil {
		t.Fatalf("finish the handover row of %s: %v", key, err)
	}
}

func outboxPool(t *testing.T, pool *pgxpool.Pool) *pgxpool.Pool {
	t.Helper()
	outbox, err := pgxpool.NewWithConfig(context.Background(), pool.Config().Copy())
	if err != nil {
		t.Fatalf("open the outbox's pool: %v", err)
	}
	t.Cleanup(outbox.Close)
	return outbox
}

func assertPersonHandoverLines(t *testing.T, logged *bytes.Buffer, key, source string, want int) {
	t.Helper()
	if lines := personHandoverLines(t, logged, key, source); lines != want {
		t.Fatalf("queued-a-person's-handover lines of %s with source %s = %d, want %d; admission logged:\n%s", key, source, lines, want, logged.String())
	}
}
