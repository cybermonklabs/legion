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
// after a wait where none comes, and records whether two reads were under way at once.
type overlappingWorkflowReader struct {
	dispatch.Client
	beside     chan struct{}
	overlapped atomic.Bool
}

func (r *overlappingWorkflowReader) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	select {
	case r.beside <- struct{}{}:
		r.overlapped.Store(true)
	case <-r.beside:
		r.overlapped.Store(true)
	case <-time.After(2 * time.Second):
	}
	return dispatch.WorkflowSnapshot{}, fmt.Errorf("dispatch.test did not answer for %s", issue)
}

// TestTheGoalViewReadsTheMembersOfItsTreeFromDispatchAtOnce reads the goal plans of a tree of two
// members whose reads both fail. The two reads are under way at once, so a tree of many members does
// not take one read's time for each member, and the refusal still names the first member in key
// order, whichever read ends first.
func TestTheGoalViewReadsTheMembersOfItsTreeFromDispatchAtOnce(t *testing.T) {
	t.Parallel()
	reader := &overlappingWorkflowReader{beside: make(chan struct{})}
	s := &server{dispatch: reader, dispatchProject: "LEGION"}
	failure := s.readNativeGoalPlans(t.Context(), map[string]Issue{"LEGION-2": {}, "LEGION-1": {}})
	if !reader.overlapped.Load() {
		t.Errorf("the goal view read the members of its tree one after another, want the reads under way at once")
	}
	if failure == nil || !strings.Contains(failure.clientReason, "LEGION-1:") {
		t.Fatalf("the goal view answered %+v, want the refusal of LEGION-1, the first member in key order", failure)
	}
}
