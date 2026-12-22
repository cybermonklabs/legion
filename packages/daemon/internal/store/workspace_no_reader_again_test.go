package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// A later read of a pod an observation names tells the issue's architect again where it shows
// something new: its evidence differs from the evidence the last queued notice carried, which is
// the newest evidence on record, since every read that changes it queues a notice
// (recordNoReader). That holds while the notice before it still waits, so evidence a read finds in
// that window reaches the architect too. The observation then names the new row, with no outcome,
// so the record holds the newest telling; its first read's moment, act and evidence stay, and its
// last read is the later read's. The end of the row it no longer names writes nothing on it.
//
// A later read with the evidence the last notice carried tells nobody: the architect was told what
// it says. That read is the control of the one rule, and would queue a third notice if the rule read
// only "a later read".
func TestALaterNoReaderReadTellsTheArchitectAgainOnNewEvidence(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	at := time.Now().UTC().Truncate(time.Microsecond)
	notice := []string{"notice architect"}
	refused := []string{"implementer: the shim refused workspace-work in a response frame"}

	if told, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, noReaderDecline(t, "pod-a", at, PodReleaseLeftPodClose)); err != nil || !told {
		t.Fatalf("the first read of pod-a = %t, %v; want its notice queued", told, err)
	}
	first := releaseRecordsOf(t, st).Observations[0]

	// A later read with new evidence while the first notice waits tells the architect of it: the
	// queued row carries the first read's evidence, not this read's.
	waiting := noReaderDecline(t, "pod-a", at.Add(time.Hour), PodReleaseUpdateRound)
	waiting.NoReader.Evidence = refused
	if told, err := st.DeclinePodReplacement(ctx, "legion", rootIssue, waiting); err != nil || !told {
		t.Fatalf("a later read of new evidence while the first notice waits = %t, %v; want its notice queued", told, err)
	}
	two := append(slices.Clone(notice), notice...)
	if got := noReaderNotices(t, st); !slices.Equal(got, two) {
		t.Fatalf("the notices after a later read of new evidence while the first waits = %v, want %v", got, two)
	}
	second := releaseRecordsOf(t, st).Observations[0]
	if second.Architect.OutboxID == first.Architect.OutboxID || !second.Architect.Queued || second.Architect.Outcome != "" {
		t.Fatalf("the record after the later read = %+v, want the new row queued with no outcome", second.Architect)
	}

	// The first row, which the observation no longer names, ends and writes nothing on it.
	if err := TransactScoped(ctx, st.Pool(), "end the earlier architect notice", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		recorded, err := EndNoReaderNoticeTx(ctx, tx, NoReaderArchitect, first.Architect.OutboxID, NoReaderDelivered, at.Add(time.Minute))
		if err == nil && recorded {
			t.Errorf("the end of the first row %d was recorded, want it on no observation: the observation names row %d", first.Architect.OutboxID, second.Architect.OutboxID)
		}
		return err
	}); err != nil {
		t.Fatalf("record how the first row ended: %v", err)
	}
	if got := releaseRecordsOf(t, st).Observations[0].Architect; got.OutboxID != second.Architect.OutboxID || got.Outcome != "" {
		t.Fatalf("the record after the first row ended = %+v, want the second row with no outcome", got)
	}

	// A later read whose evidence the last notice carried tells nobody.
	same := noReaderDecline(t, "pod-a", at.Add(2*time.Hour), PodReleaseUpdateRound)
	same.NoReader.Evidence = refused
	if told, err := st.DeclinePodReplacement(ctx, "legion", rootIssue, same); err != nil || told {
		t.Fatalf("a later read of the evidence the last notice carried = %t, %v; want nothing queued", told, err)
	}
	if got := noReaderNotices(t, st); !slices.Equal(got, two) {
		t.Fatalf("the notices after a later read of the evidence the last notice carried = %v, want %v", got, two)
	}

	// A later read that shows something new again tells the architect again.
	newer := noReaderDecline(t, "pod-a", at.Add(3*time.Hour), PodReleaseIdleRelease)
	newer.NoReader.Evidence = []string{"implementer: the shim refused workspace-work in a response frame", "launcher: it states no readsWorkspace"}
	if told, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, newer); err != nil || !told {
		t.Fatalf("a later read of new evidence = %t, %v; want its notice queued", told, err)
	}
	if got, want := noReaderNotices(t, st), append(slices.Clone(two), notice...); !slices.Equal(got, want) {
		t.Fatalf("the notices after a later read of new evidence = %v, want %v", got, want)
	}
	again := releaseRecordsOf(t, st).Observations[0]
	if again.Architect.OutboxID == second.Architect.OutboxID || !again.Architect.Queued || again.Architect.Outcome != "" ||
		!again.Architect.DeliveredAt.IsZero() {
		t.Fatalf("the record after the later read = %+v, want the new row queued with no outcome and no moment", again.Architect)
	}
	if !again.ObservedAt.Equal(at) || again.Operation != PodReleaseLeftPodClose || len(again.Evidence) != 2 ||
		!again.LastReadAt.Equal(at.Add(3*time.Hour)) || !slices.Equal(again.LastEvidence, newer.NoReader.Evidence) {
		t.Fatalf("the observation after the later read = %+v, want its first read kept and its last read the newest", again)
	}

	// The newest notice's end is recorded on the same observation, by its own row.
	endNoReaderNotice(t, st, again.Architect.OutboxID, "not delivered: its architect will not hold its role again", time.Time{})
	if got := releaseRecordsOf(t, st).Observations[0].Architect; got.Outcome != "not delivered: its architect will not hold its role again" {
		t.Fatalf("the record after the newest notice ended = %+v, want its outcome", got)
	}
}

// endNoReaderNotice records how the notice row row ended, as the outbox records it
// (EndNoReaderNoticeTx).
func endNoReaderNotice(t *testing.T, st *Store, row int64, outcome string, at time.Time) {
	t.Helper()
	if err := TransactScoped(context.Background(), st.Pool(), "end the architect notice", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		recorded, err := EndNoReaderNoticeTx(ctx, tx, NoReaderArchitect, row, outcome, at)
		if err == nil && !recorded {
			t.Fatalf("the end of row %d was recorded on no observation", row)
		}
		return err
	}); err != nil {
		t.Fatalf("record how row %d ended: %v", row, err)
	}
}
