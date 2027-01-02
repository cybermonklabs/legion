//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/workflowstore"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

// TakeReturned takes a task again after its report original failed, as the daemon does, and gives the new attempt.
func (rig TaskWorkflowRig) TakeReturned(t *testing.T, task, architect string, original report.Receipt, findings []string, checks ...string) string {
	t.Helper()
	return rig.TakeReturnedAs(t, rig.Daemon, task, architect, original, findings, checks...)
}

// TakeReturnedAs is TakeReturned for a daemon that holds the team.
func (rig TaskWorkflowRig) TakeReturnedAs(t *testing.T, holder TourCaller, task, architect string, original report.Receipt, findings []string, checks ...string) string {
	t.Helper()
	slotKey, input := rig.ReadTaskRetry(t, task, architect, original, findings, checks...)
	grant := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "return "+slotKey,
		rig.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(slotKey)+"/take?return=true", holder, input), http.StatusOK))
	if grant.Task != slotKey || grant.TeamRun != input.TeamRun || grant.Attempt == "" || grant.Attempt == original.Run {
		t.Fatalf("return of %s for %s gave %+v, want a new attempt for the same slot and team", task, original.Run, grant)
	}
	return grant.Attempt
}

// ReadTaskRetry gives the slot and the request with which the daemon returns a task after its report original failed.
func (rig TaskWorkflowRig) ReadTaskRetry(t *testing.T, task, architect string, original report.Receipt, findings []string, checks ...string) (string, report.TaskTake) {
	t.Helper()
	view := apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read the daemon's return evidence",
		rig.Call(t, http.MethodGet, "/workflow", rig.Daemon, nil), http.StatusOK))
	slot := apitest.TaskSlotIn(t, view, task)
	source := apitest.TaskAttemptIn(t, view, original.Run)
	if slot.Attempt != source.ID || slot.TeamRun == "" || slot.TeamRun != source.TeamRun ||
		!source.Current || source.Report == nil || source.Report.ID != original.ID {
		t.Fatalf("before retry, %s must still hold attempt %s and receipt %s: slot=%+v source=%+v", task, original.Run, original.ID, slot, source)
	}
	if state := source.RoundState; state == nil || state.Selected != source.ID || state.InputsChanged {
		t.Fatalf("the daemon cannot return the exact selected attempt %s: %+v", source.ID, state)
	}
	i := slices.IndexFunc(view.FailureRounds, func(round report.TaskFailureRound) bool {
		return !round.Superseded && slices.Contains(round.Failed, source.ID)
	})
	if i < 0 {
		t.Fatalf("no current round names %s as failed: %+v", source.ID, view.FailureRounds)
	}
	round := view.FailureRounds[i]
	for _, finding := range findings {
		if !slices.Contains(round.Reports, finding) {
			t.Fatalf("round %s omitted the exact finding receipt %s: %+v", round.ID, finding, round)
		}
	}
	var ci []report.TaskCIResult
	for _, failure := range view.CIFailures {
		if failure.Source != source.ID || failure.Round != round.ID {
			continue
		}
		if failure.Fix != "" {
			t.Fatalf("CI assigned a fix before the daemon requested one: %+v", failure)
		}
		if failure.Current != nil {
			ci = append(ci, *failure.Current)
		}
	}
	slices.SortFunc(ci, func(a, b report.TaskCIResult) int { return strings.Compare(a.Check, b.Check) })
	if !slices.EqualFunc(ci, checks, func(got report.TaskCIResult, want string) bool {
		return got.Check == want && got.Head == original.Commit && got.Serial > 0 && got.Cursor > 0
	}) {
		t.Fatalf("daemon evidence for %s has current CI %+v, want checks %v at %s", source.ID, ci, checks, original.Commit)
	}
	input := report.TaskTake{
		TeamRun: slot.TeamRun, RequestID: uuid.NewString(), ReadinessRevision: slot.ReadinessRevision,
		TeamIssue: source.TeamIssue, ArchitectSession: architect, DependencyInputs: slot.DependencyInputs,
		Retry: &report.TaskRetry{Attempt: source.ID, Receipt: original.ID, Round: &round, CI: ci,
			Inputs: append([]report.AttemptInput{}, source.Inputs...), Findings: append([]string{}, findings...)},
	}
	return slot.Key, input
}
