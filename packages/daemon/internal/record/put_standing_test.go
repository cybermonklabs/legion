package record_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The copy of where an issue stands (issues.phase, held_from and hold_reason, the Phase and Hold a
// read of the issue gives) has one writer, PutStanding, which writes it from the standing it is
// handed and never from the issue's own Phase and Hold. So a write of an issue whose Phase names
// another phase than the standing it is handed, as a copy read for one of its tasks would, writes
// the standing: a new record written at admitted stands at admitted with no hold, though the issue
// names a hold, and an update at testing stands at testing, though the issue names reviewing.
// PutStanding refuses a standing that names no phase, naming the issue, and writes nothing.
//
// The fault it catches is a write of the copy from the issue handed in (its control: PutStanding
// writes PhaseCopy{Phase: issue.Phase, Hold: issue.Hold}, under which the new record reads back
// held, and the update reads back at reviewing).
func TestOnlyPutStandingWritesWhereAnIssueStands(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	issue := issueFixture("LEGION-208")
	issue.Phase, issue.Hold = phase.Held, &Hold{From: phase.Implementing, Reason: HoldEscalated}
	stands := func(want phase.Phase, why string) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			got, err := records.Issue(ctx, tx, issue.Key)
			must(t, err)
			if got == nil || got.Phase != want || got.Hold != nil {
				t.Fatalf("%s: %s reads %+v, want it at %s with no hold", why, issue.Key, got, want)
			}
		})
	}
	inTx(t, st, func(tx pgx.Tx) { must(t, records.PutStanding(ctx, tx, issue, PhaseCopy{Phase: phase.Admitted})) })
	stands(phase.Admitted, "a new record written at admitted of an issue that names a hold")

	inTx(t, st, func(tx pgx.Tx) {
		if written := seedAt(t, tx, issue, phase.Testing); written.Phase != phase.Testing || written.Hold != nil {
			t.Fatalf("seedAt of %s at testing answers %s with the hold %+v, want testing with none", issue.Key, written.Phase, written.Hold)
		}
	})
	stands(phase.Testing, "PutStanding's write at testing of an issue that names a hold")

	view := issue
	view.Phase, view.Hold = phase.Reviewing, nil
	inTx(t, st, func(tx pgx.Tx) { must(t, records.PutStanding(ctx, tx, view, PhaseCopy{Phase: phase.Testing})) })
	stands(phase.Testing, "an update written at testing of the issue at reviewing")

	err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return records.PutStanding(ctx, tx, view, PhaseCopy{})
	})
	if err == nil || !strings.Contains(err.Error(), issue.Key) {
		t.Fatalf("PutStanding of %s at no phase = %v, want it refused, naming the issue", issue.Key, err)
	}
	stands(phase.Testing, "a refused PutStanding")
}

// Both public issue writers refuse a standing that names no phase and every generation that cannot
// fit a bigint before touching the transaction. A nil transaction makes a missing guard fail at its
// first use.
func TestBothIssueWritersRefuseNoPhaseAndGenerationOverflow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	records := NewStore()
	writers := map[string]func(Issue, PhaseCopy) (string, error){
		"PutStanding": func(issue Issue, stands PhaseCopy) (string, error) {
			return "", records.PutStanding(ctx, nil, issue, stands)
		},
		"PutStandingNotingGatewayClass": func(issue Issue, stands PhaseCopy) (string, error) {
			written, err := records.PutStandingNotingGatewayClass(ctx, nil, issue, stands)
			return written.GatewayKey, err
		},
	}
	for writer, write := range writers {
		t.Run(writer, func(t *testing.T) {
			for name, tc := range map[string]struct {
				edit   func(*Issue)
				stands PhaseCopy
				want   string
			}{
				"no phase":        {func(*Issue) {}, PhaseCopy{}, "names no phase"},
				"generation":      {func(issue *Issue) { issue.Generation = 1 << 63 }, PhaseCopy{Phase: phase.Admitted}, "generation"},
				"next change":     {func(issue *Issue) { issue.NextChange = 1 << 63 }, PhaseCopy{Phase: phase.Admitted}, "next change"},
				"tree generation": {func(issue *Issue) { issue.TreeGeneration = 1 << 63 }, PhaseCopy{Phase: phase.Admitted}, "tree generation"},
			} {
				t.Run(name, func(t *testing.T) {
					issue := issueFixture("LEGION-208")
					tc.edit(&issue)
					key, err := write(issue, tc.stands)
					if key != "" || err == nil || !strings.Contains(err.Error(), issue.Key) || !strings.Contains(err.Error(), tc.want) {
						t.Fatalf("%s with %s = (%q, %v), want no queued key and an error naming %s and %q", writer, name, key, err, issue.Key, tc.want)
					}
				})
			}
		})
	}
}
