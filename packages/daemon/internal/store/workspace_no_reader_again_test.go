package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// A later read of a pod an observation names tells the issue's architect again only where it shows
// something new: its evidence differs from the newest on record, and the notice of the read before
// it has ended (recordNoReader). The observation then names the new row, with no outcome, so the
// record holds the newest telling; its first read's moment, act and evidence stay, and its last
// read is the later read's.
//
// A later read with the same evidence tells nobody, and so does one with new evidence while the
// notice before it waits: that row carries the words of a read of the same pod. Each is a control
// of the one rule, and each would queue a second notice if the rule read only "a later read".
func TestALaterNoReaderReadTellsTheArchitectAgainOnlyOnNewEvidence(t *testing.T) {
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

	// A later read with new evidence while the first notice waits tells nobody: the queued row
	// carries the words of a read of the same pod.
	waiting := noReaderDecline(t, "pod-a", at.Add(time.Hour), PodReleaseUpdateRound)
	waiting.NoReader.Evidence = refused
	if told, err := st.DeclinePodReplacement(ctx, "legion", rootIssue, waiting); err != nil || told {
		t.Fatalf("a later read while the notice waits = %t, %v; want nothing queued", told, err)
	}
	if got := noReaderNotices(t, st); !slices.Equal(got, notice) {
		t.Fatalf("the notices after a later read while the first waits = %v, want the first alone", got)
	}
	if got := releaseRecordsOf(t, st).Observations[0]; got.Architect.OutboxID != first.Architect.OutboxID {
		t.Fatalf("the observation names row %d, want the first row %d while its notice waits", got.Architect.OutboxID, first.Architect.OutboxID)
	}

	endNoReaderNotice(t, st, first.Architect.OutboxID, NoReaderDelivered, at.Add(time.Minute))

	// A later read whose evidence is the newest on record tells nobody.
	same := noReaderDecline(t, "pod-a", at.Add(2*time.Hour), PodReleaseUpdateRound)
	same.NoReader.Evidence = refused
	if told, err := st.DeclinePodReplacement(ctx, "legion", rootIssue, same); err != nil || told {
		t.Fatalf("a later read of the same evidence = %t, %v; want nothing queued", told, err)
	}
	if got := noReaderNotices(t, st); !slices.Equal(got, notice) {
		t.Fatalf("the notices after a later read of the same evidence = %v, want the first alone", got)
	}

	// A later read that shows something new tells the architect again.
	newer := noReaderDecline(t, "pod-a", at.Add(3*time.Hour), PodReleaseIdleRelease)
	newer.NoReader.Evidence = []string{"implementer: the shim refused workspace-work in a response frame", "launcher: it states no readsWorkspace"}
	if told, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, newer); err != nil || !told {
		t.Fatalf("a later read of new evidence = %t, %v; want its notice queued", told, err)
	}
	if got, want := noReaderNotices(t, st), append(slices.Clone(notice), notice...); !slices.Equal(got, want) {
		t.Fatalf("the notices after a later read of new evidence = %v, want %v", got, want)
	}
	again := releaseRecordsOf(t, st).Observations[0]
	if again.Architect.OutboxID == first.Architect.OutboxID || !again.Architect.Queued || again.Architect.Outcome != "" ||
		!again.Architect.DeliveredAt.IsZero() {
		t.Fatalf("the record after the later read = %+v, want the new row queued with no outcome and no moment", again.Architect)
	}
	if !again.ObservedAt.Equal(at) || again.Operation != PodReleaseLeftPodClose || len(again.Evidence) != 2 ||
		!again.LastReadAt.Equal(at.Add(3*time.Hour)) || !slices.Equal(again.LastEvidence, newer.NoReader.Evidence) {
		t.Fatalf("the observation after the later read = %+v, want its first read kept and its last read the newest", again)
	}

	// The second notice's end is recorded on the same observation, by its own row.
	endNoReaderNotice(t, st, again.Architect.OutboxID, "not delivered: its architect will not hold its role again", time.Time{})
	if got := releaseRecordsOf(t, st).Observations[0].Architect; got.Outcome != "not delivered: its architect will not hold its role again" {
		t.Fatalf("the record after the second notice ended = %+v, want its outcome", got)
	}
}

// endNoReaderNotice records how the notice row row ended, as the outbox records it
// (EndNoReaderNoticeTx).
func endNoReaderNotice(t *testing.T, st *Store, row int64, outcome string, at time.Time) {
	t.Helper()
	if err := Transact(context.Background(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		recorded, err := EndNoReaderNoticeTx(ctx, tx, NoReaderArchitect, row, outcome, at)
		if err == nil && !recorded {
			t.Fatalf("the end of row %d was recorded on no observation", row)
		}
		return err
	}); err != nil {
		t.Fatalf("record how row %d ended: %v", row, err)
	}
}
