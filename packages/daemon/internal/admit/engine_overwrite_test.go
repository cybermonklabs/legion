package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// The workflow engine reads an issue under the tree barrier and writes the whole row
// back (Engine.WriteIssue). Admission holds the admission lock and not the barrier. When
// admission commits a change to the row between the engine's read and the engine's
// write, the engine must not write over that change.
func TestAnAdmissionCommitSurvivesAnEngineWriteThatReadBeforeIt(t *testing.T) {
	const root = "LEGION-100"
	pool := migratedPool(t)
	awaitingRoot(t, pool, record.Awaiting{Ask: "ask-old", Since: seqMark(10)})
	seedNoRankRoute(t, pool)
	admission := quiet(t, 2)
	before := issue(t, pool, root)
	read := make(chan string, 1)
	admitted := make(chan struct{})
	var admissionErr error
	engineDone := make(chan error, 1)
	go func() {
		engineDone <- store.TransactScoped(t.Context(), testpg.ForProject(pool), "the test's engine write", treelock.Exclusive(),
			func(ctx context.Context, tx pgx.Tx) error {
				current, err := record.NewStore().Issue(ctx, tx, root)
				if err != nil {
					return err
				}
				read <- current.Title
				select {
				case <-admitted:
				case <-time.After(3 * time.Second):
					t.Log("admission waits behind the engine's transaction")
				}
				answered := *current
				waiting := *current.Awaiting
				waiting.AnsweredAt, waiting.AnsweredBy, waiting.AnsweredDetail = new(fixedNow), record.AnsweredByAsk, waiting.Ask
				answered.Awaiting = &waiting
				return admission.engine.WriteIssue(ctx, tx, answered)
			})
	}()
	t.Logf("the engine read the title %q", <-read)
	summary := intake.DispatchIssue{
		Key: root, Title: "renamed", Status: before.Status, HandedOver: true,
		Rank: before.Rank, Seq: before.LastDispatchSeq + 1,
	}
	go func() {
		defer close(admitted)
		admissionErr = store.TransactAdmission(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := admission.Recover(ctx, tx, []intake.DispatchIssue{summary}, 0, intake.DispatchConsumerPosition{})
			return err
		})
	}()
	select {
	case err := <-engineDone:
		if err != nil {
			t.Fatalf("the engine write: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the engine write did not finish")
	}
	select {
	case <-admitted:
	case <-time.After(30 * time.Second):
		t.Fatal("the admission transaction did not finish")
	}
	if admissionErr != nil {
		t.Fatalf("the admission transaction: %v", admissionErr)
	}
	got := issue(t, pool, root)
	t.Logf("the row ends in phase %s with awaiting %+v", got.Phase, got.Awaiting)
	if got.Title != "renamed" {
		t.Errorf("the engine wrote over admission's commit: title=%q", got.Title)
	}
	// Admission may act on the answer once it reads it (the wait then ends), but it must
	// not write back its copy of the wait from before the answer.
	if got.Awaiting != nil && !got.Answered() {
		t.Errorf("the engine's answer is lost: awaiting=%+v", got.Awaiting)
	}
}
