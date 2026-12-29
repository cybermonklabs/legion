package daemon

import (
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestTaskLaunchUsesJoinedRevisionAcrossAttemptOrdering(t *testing.T) {
	const (
		headA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		headB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		headJ = "cccccccccccccccccccccccccccccccccccccccc"
		repo  = "example/change"
	)
	for _, tc := range []struct {
		name     string
		a, b, j  string
		attestsJ bool
	}{
		{name: "join-sorts-last", a: "01", b: "02", j: "03", attestsJ: true},
		{name: "join-sorts-first", a: "03", b: "02", j: "01", attestsJ: true},
		{name: "join-is-prerequisite-only", a: "03", b: "02", j: "01"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			producer := func(id, task, role, commit string) dispatch.WorkflowAttempt {
				return dispatch.WorkflowAttempt{ID: id, Task: task, Definition: dispatch.WorkflowTask{ID: task, Role: role},
					Report: &report.Receipt{Facts: report.Facts{Commit: commit}}}
			}
			a := producer(tc.a, "a", "implementer", headA)
			b := producer(tc.b, "b", "implementer", headB)
			j := producer(tc.j, "j", "joiner", headJ)
			j.Inputs = []dispatch.WorkflowInput{{Attempt: tc.a}, {Attempt: tc.b}}
			snapshot := dispatch.WorkflowSnapshot{Repository: new(repo), Attempts: []dispatch.WorkflowAttempt{a, b, j}}
			inputs := make([]dispatch.WorkflowInput, 3)
			for index, id := range []string{"01", "02", "03"} {
				inputs[index] = dispatch.WorkflowInput{Attempt: id, Attests: id != tc.j || tc.attestsJ}
			}
			for _, role := range []string{"tester", "reviewer"} {
				checker := dispatch.WorkflowAttempt{Definition: dispatch.WorkflowTask{Role: role}, Inputs: inputs}
				got := taskLaunchBinding(snapshot, checker, dispatch.WorkflowTaskSlot{}, store.SavedTaskLaunch{}, role)
				if got.Revision != headJ || got.Repository != repo {
					t.Errorf("%s checkout = %s@%s, want %s@%s from J; inputs %+v", role, got.Repository, got.Revision, repo, headJ, inputs)
				}
			}
		})
	}
}
