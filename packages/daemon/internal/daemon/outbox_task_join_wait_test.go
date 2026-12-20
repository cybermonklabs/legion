package daemon

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// A join row waits without acting while its previously passed input runs again, then the same
// row joins the input's new passed head. Returning success instead of a wait loses the row.
func TestJoinWaitsForReturnedInputToPassAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "c", needs: []string{"a"}, stepType: stepplan.TypeReview})
	facts := &outboxFactHandler{}
	rig.runner.handlers = append(rig.runner.handlers, facts)
	issue := taskBranchIssue
	place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	oldHead := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "first pass\n"}, "a's first pass")
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := rig.records.MarkRunStarted(ctx, tx, issue.Key, issue.Generation, issue.Key, time.Now(), true); err != nil {
			return err
		}
		a := storedTaskID(t, tx, rig.records, issue.Key, issue.Generation, "a")
		if err := rig.records.MoveTask(ctx, tx, a, place, record.TaskPassed); err != nil {
			return err
		}
		if err := rig.records.SetPassedHead(ctx, tx, issue.Key, issue.Generation, "a", oldHead); err != nil {
			return err
		}
		if err := rig.records.SetJoinedHeads(ctx, tx, issue.Key, issue.Generation, "a", oldHead, nil); err != nil {
			return err
		}
		return rig.records.MoveTask(ctx, tx, a, place, record.TaskRunning)
	}); err != nil {
		t.Fatalf("return a to its implementation: %v", err)
	}
	if a := rig.task(t, "a"); a.State != record.TaskRunning || a.Place != place || a.PassedHead != oldHead {
		t.Fatalf("returned input a = %+v, want it running at its implementation with its old passed head", a)
	}
	c := rig.task(t, "c")
	if c.State != record.TaskRunning || c.StepWait != record.StepWaitJoin || c.JoinAttempt < 1 {
		t.Fatalf("c before its join = %+v, want it waiting for its current join attempt", c)
	}
	rowID, err := rig.queue("c")
	if err != nil {
		t.Fatalf("queue c's join: %v", err)
	}
	before := rig.refs(t)

	if err := rig.execute(rowID); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("c's join while a runs again = %v, want a retryable wait", err)
	}
	if after := rig.refs(t); after != before {
		t.Errorf("refs after c's waiting join:\n%s\nwant unchanged:\n%s", after, before)
	}
	if got := facts.facts(); len(got) != 0 {
		t.Fatalf("c's waiting join applied %#v, want no fact", got)
	}
	if after := rig.task(t, "c"); after.State != record.TaskRunning || after.StepWait != record.StepWaitJoin || after.JoinAttempt != c.JoinAttempt {
		t.Fatalf("c after its waiting join = %+v, want the same join attempt %d", after, c.JoinAttempt)
	}

	newHead := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "second pass\n"}, "a's second pass")
	if newHead == oldHead {
		t.Fatal("a's second pass has the first pass's head")
	}
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		a := storedTaskID(t, tx, rig.records, issue.Key, issue.Generation, "a")
		if err := rig.records.MoveTask(ctx, tx, a, place, record.TaskPassed); err != nil {
			return err
		}
		if err := rig.records.SetPassedHead(ctx, tx, issue.Key, issue.Generation, "a", newHead); err != nil {
			return err
		}
		return rig.records.SetJoinedHeads(ctx, tx, issue.Key, issue.Generation, "a", newHead, nil)
	}); err != nil {
		t.Fatalf("pass a again: %v", err)
	}
	if err := rig.execute(rowID); err != nil {
		t.Fatalf("retry c's same join row after a passes: %v", err)
	}
	got := facts.facts()
	if len(got) != 1 {
		t.Fatalf("c's completed join applied %#v, want one fact", got)
	}
	joined, ok := got[0].(intake.TaskJoined)
	wantInputs := map[string]string{"a": newHead}
	if !ok || joined.Task != "c" || joined.ReadAttestations || joined.Attempt != c.JoinAttempt || !maps.Equal(joined.Inputs, wantInputs) || !maps.Equal(joined.SourceHeads, wantInputs) {
		t.Fatalf("c's join applied %#v, want its join attempt %d at a's new passed head %s", got[0], c.JoinAttempt, newHead)
	}
	if head := rig.github.Head(t, rig.branch(t, "c")); joined.Head != head || head != newHead {
		t.Fatalf("c's joined head = %s, fact head = %s; want a's new passed head %s", head, joined.Head, newHead)
	}
	if after := rig.task(t, "c"); after.StepWait == record.StepWaitJoin || after.JoinAttempt != c.JoinAttempt || after.JoinedHead != joined.Head || !maps.Equal(after.JoinedInputs, wantInputs) {
		t.Fatalf("c after its completed join = %+v, want attempt %d joined at a's new passed head %s", after, c.JoinAttempt, newHead)
	}
}
