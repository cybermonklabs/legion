package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestAPauseKeepsItsTaskStartsThroughRepeatedReadsUntilWithdrawalOrResume(t *testing.T) {
	t.Parallel()
	const version = 20270101200110
	const issue = "LEGION-208"
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	// The pause runs this build's Pause, which reads project_releases.cluster, a column a later migration adds.
	applyVersion(t, st, projectReleaseClusterVersion)
	held, _ := pauseLegion(t, st, pausedAt)
	migrateThrough(t, st, version)

	read := func() []PauseTaskStart {
		t.Helper()
		rows, err := ReadOnly(ctx, st.Pool(), "read pause starts", func(ctx context.Context, tx pgx.Tx) ([]PauseTaskStart, error) {
			return PauseTaskStartsTx(ctx, tx, held.ID)
		})
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	record := func(at time.Time, kept []string, starts ...PauseTaskStart) {
		t.Helper()
		if err := st.ReplacePauseTaskStarts(ctx, held.ID, issue, starts, kept, at); err != nil {
			t.Fatal(err)
		}
	}

	start := PauseTaskStart{Task: "build", Attempt: "build-attempt", Claim: "legion-legion-legion-208-implementer"}
	record(pausedAt, nil, start, PauseTaskStart{Task: "check", Attempt: "check-attempt"})
	first := read()
	if len(first) != 2 || first[0].ID <= 0 || first[0].Claim != start.Claim || first[1].ID <= first[0].ID {
		t.Fatalf("the open pause lists %+v, want two distinct rows starting with the named build claim", first)
	}
	record(pausedAt.Add(time.Minute), []string{"build"})
	if rows := read(); len(rows) != 1 || rows[0].ID != first[0].ID || !rows[0].Since.Equal(pausedAt) {
		t.Fatalf("after check withdraws while the check of build fails, the pause lists %+v, want only its original build start %+v", rows, first[0])
	}
	record(pausedAt.Add(time.Minute), nil, start)
	if rows := read(); len(rows) != 1 || rows[0].ID != first[0].ID || !rows[0].Since.Equal(pausedAt) {
		t.Fatalf("after a repeat read of build, the pause lists %+v, want only its original build start %+v", rows, first[0])
	}
	if _, err := st.Resume(ctx, ResumeRequest{Project: "LEGION", By: PauseActor{Kind: PauseByOperator}, At: pausedAt.Add(2 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if rows := read(); len(rows) != 0 {
		t.Fatalf("after resume the ended pause still holds %+v", rows)
	}
	record(pausedAt.Add(3*time.Minute), nil, start)
	if rows := read(); len(rows) != 0 {
		t.Fatalf("a late reconcile put starts back into the ended pause: %+v", rows)
	}
}
