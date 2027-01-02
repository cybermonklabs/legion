package api

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// overlappingWorkflowReader fails each workflow read once another read is under way beside it, or
// after a wait where none comes, and records whether two reads were under way at once. The read of
// LEGION-1 also waits for the read of LEGION-2 to end, or for a wait where it does not, so the later
// member in key order fails first.
type overlappingWorkflowReader struct {
	dispatch.Client
	beside     chan struct{}
	secondDone chan struct{}
	overlapped atomic.Bool
}

func (r *overlappingWorkflowReader) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	if issue == "LEGION-2" {
		defer close(r.secondDone)
	}
	select {
	case r.beside <- struct{}{}:
		r.overlapped.Store(true)
	case <-r.beside:
		r.overlapped.Store(true)
	case <-time.After(5 * time.Second):
	}
	if issue == "LEGION-1" {
		select {
		case <-r.secondDone:
		case <-time.After(5 * time.Second):
		}
	}
	return dispatch.WorkflowSnapshot{}, fmt.Errorf("dispatch.test did not answer for %s", issue)
}

// TestTheGoalViewReadsTheMembersOfItsTreeFromDispatchAtOnce reads the goal plans of a tree of two
// members whose reads both fail, the later member in key order first. The two reads are under way at
// once, so a tree of many members does not take one read's time for each member, and the refusal
// still names the first member in key order.
func TestTheGoalViewReadsTheMembersOfItsTreeFromDispatchAtOnce(t *testing.T) {
	t.Parallel()
	reader := &overlappingWorkflowReader{beside: make(chan struct{}), secondDone: make(chan struct{})}
	s := &server{dispatch: reader, dispatchProject: "LEGION"}
	failure := s.readNativeGoalPlans(t.Context(), nil, map[string]Issue{"LEGION-2": {}, "LEGION-1": {}})
	if !reader.overlapped.Load() {
		t.Errorf("the goal view read the members of its tree one after another, want the reads under way at once")
	}
	if failure == nil || !strings.Contains(failure.clientReason, "LEGION-1:") {
		t.Fatalf("the goal view answered %+v, want the refusal of LEGION-1, the first member in key order", failure)
	}
}

// stalledWorkflowReader fails the read of LEGION-1 at once and holds every other read until its
// context ends or hold passes, counting the reads it held and those whose context ended.
type stalledWorkflowReader struct {
	dispatch.Client
	hold      time.Duration
	held      atomic.Int32
	cancelled atomic.Int32
}

func (r *stalledWorkflowReader) WorkflowSnapshot(ctx context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	if issue == "LEGION-1" {
		return dispatch.WorkflowSnapshot{}, fmt.Errorf("dispatch.test refused %s", issue)
	}
	r.held.Add(1)
	select {
	case <-ctx.Done():
		r.cancelled.Add(1)
		return dispatch.WorkflowSnapshot{}, ctx.Err()
	case <-time.After(r.hold):
		return dispatch.WorkflowSnapshot{}, fmt.Errorf("dispatch.test did not answer for %s", issue)
	}
}

// TestTheGoalViewAnswersAtTheFirstMemberItCannotReadWithoutWaitingForTheRest reads a tree of twelve
// members where Dispatch refuses the first member in key order at once and does not answer for the
// others. The refusal names that member, and the view answers without waiting for the reads of the
// members after it: those are cancelled or never started, so a Dispatch that does not answer costs
// the view one read's time, not one for each member.
func TestTheGoalViewAnswersAtTheFirstMemberItCannotReadWithoutWaitingForTheRest(t *testing.T) {
	t.Parallel()
	reader := &stalledWorkflowReader{hold: 15 * time.Second}
	s := &server{dispatch: reader, dispatchProject: "LEGION"}
	issues := map[string]Issue{}
	for n := 1; n <= 12; n++ {
		issues[fmt.Sprintf("LEGION-%d", n)] = Issue{}
	}
	started := time.Now()
	failure := s.readNativeGoalPlans(t.Context(), nil, issues)
	took := time.Since(started)
	if failure == nil || !strings.Contains(failure.clientReason, "LEGION-1:") {
		t.Fatalf("the goal view answered %+v, want the refusal of LEGION-1, the first member in key order", failure)
	}
	if took >= 5*time.Second {
		t.Fatalf("the goal view answered after %s, want it within 5s of the refusal of LEGION-1: it waited for the reads of the members after it, held %s each (%d held, %d cancelled)",
			took, reader.hold, reader.held.Load(), reader.cancelled.Load())
	}
	if held, cancelled := reader.held.Load(), reader.cancelled.Load(); held != cancelled {
		t.Fatalf("of the %d reads the goal view started after LEGION-1, %d ended by cancellation, want all of them", held, cancelled)
	}
}

// slowFirstWorkflowReader answers the read of LEGION-1 after a second, or with its context's error
// if that ends first, and refuses the read of LEGION-2 at once.
type slowFirstWorkflowReader struct {
	dispatch.Client
}

func (slowFirstWorkflowReader) WorkflowSnapshot(ctx context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	if issue != "LEGION-1" {
		return dispatch.WorkflowSnapshot{}, fmt.Errorf("dispatch.test refused %s", issue)
	}
	select {
	case <-ctx.Done():
		return dispatch.WorkflowSnapshot{}, ctx.Err()
	case <-time.After(time.Second):
		return dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION"}, nil
	}
}

// TestTheGoalViewReadsTheMembersBeforeTheFirstItCannotReadToTheEnd reads a tree where Dispatch
// refuses LEGION-2 at once and answers LEGION-1, the member before it in key order, a second later.
// The refusal of LEGION-2 ends no read before it: LEGION-1 is read to the end, and the refusal
// names LEGION-2, the first member in key order that cannot be read.
func TestTheGoalViewReadsTheMembersBeforeTheFirstItCannotReadToTheEnd(t *testing.T) {
	t.Parallel()
	s := &server{dispatch: slowFirstWorkflowReader{}, dispatchProject: "LEGION"}
	failure := s.readNativeGoalPlans(t.Context(), nil, map[string]Issue{"LEGION-2": {}, "LEGION-1": {}})
	if failure == nil || !strings.Contains(failure.clientReason, "LEGION-2:") {
		t.Fatalf("the goal view answered %+v, want the refusal of LEGION-2: LEGION-1, before it in key order, answers", failure)
	}
}
