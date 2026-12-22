package record

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/lockwaittest"

	"github.com/sjawhar/legion/daemon/internal/store"
)

// A recording that deletes its message's open failure, whose hold names a kept review, and then
// takes that review, as the fact's transaction does (intake's recordStreamPosition, then
// replayRecorded), commits beside a delete of the review at the same time (the expiry pass, a gone
// give-up). The delete takes the review's row and then, through the hold's on delete set null, the
// failure's; ClearIntakeFailure takes the hold's review row first, so the two take them in one
// order. The test plays the delete: it takes the review's row and holds it while the recording
// runs; once the recording waits, the delete runs and commits. Both commit, the failure is gone and
// the recording takes nothing.
//
// Control: delete the failure with no lock of its hold's review first, and PostgreSQL aborts one of
// the two as a deadlock (40P01): the recording waits on the review at its take while it holds the
// failure's row, which the delete's set null waits on.
func TestARecordingThatClearsAHeldFailureAndADeleteOfItsReviewBothCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	at := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	message := failingMessage("LEGION", 100)
	var failureID, reviewID int64
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, NewStore(), issueFixture("LEGION-1")))
		must(t, NewStore().PutPullRequest(ctx, tx, PullRequest{Issue: "LEGION-1", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-1",
			HeadSHA: "b1", State: PullRequestOpen, Failing: []string{}, Cancelled: []string{}}, PullRequestWritePut))
		must(t, KeepPullRequestFact(ctx, tx, KeptPullRequestFact{Project: "LEGION", Repo: "sjawhar/legion", Number: 42, Kind: "review", Source: "github",
			EventID: "kept-review", StreamCreated: at.Add(-time.Hour), StreamSeq: 1, Fact: []byte(`{}`), KeptAt: at}, message))
		must(t, tx.QueryRow(ctx, `select id from kept_pull_request_facts where event_id = 'kept-review'`).Scan(&reviewID))
		failure, err := NewStore().NoteFailure(ctx, tx, message, 29, "GitHub answered 502", at)
		must(t, err)
		failureID = failure.ID
		must(t, LockHeldReview(ctx, tx, reviewID, "LEGION"))
		must(t, SetIntakeHeldReview(ctx, tx, failureID, reviewID, "LEGION"))
	})
	deleter, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = deleter.Rollback(ctx) }()
	if _, err := deleter.Exec(ctx, `select 1 from kept_pull_request_facts where id = $1 for update`, reviewID); err != nil {
		t.Fatalf("take the review's row as its delete does: %v", err)
	}
	recorded := make(chan error, 1)
	go func() {
		recorded <- store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if _, err := NewStore().ClearIntakeFailure(ctx, tx, message.Project, message.Consumer, IntakeOriginStream, message.StreamSeq, message.StoredAt); err != nil {
				return err
			}
			_, err := TakeKeptPullRequestFacts(ctx, tx, []string{"sjawhar/legion"}, 42)
			return err
		})
	}()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var waiting int
		if err := st.Pool().QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database() and `+lockwaittest.Waiting).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the recording never waited on the review's row")
		}
	}
	if _, err := deleter.Exec(ctx, `delete from kept_pull_request_facts where id = $1`, reviewID); err != nil {
		t.Fatalf("the review's delete while the recording waits: %v; want it run", err)
	}
	if err := deleter.Commit(ctx); err != nil {
		t.Fatalf("commit the review's delete: %v", err)
	}
	select {
	case err := <-recorded:
		if err != nil {
			t.Fatalf("the recording: %v; want it committed", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the recording did not end")
	}
	if _, found := failureOf(t, st, failureID); found {
		t.Fatal("the open failure is still there; want it deleted by the recording")
	}
}
