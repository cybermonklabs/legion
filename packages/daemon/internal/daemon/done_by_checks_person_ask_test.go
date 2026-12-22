package daemon

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestALateFailedCheckAsksThePersonOnTheClosedIssue(t *testing.T) {
	t.Parallel()
	r := newDoneByChecksRigWith(t, doneByChecksOptions{noController: true, issues: []doneByChecksIssueSpec{{
		title: doneByChecksTitle, verification: doneByChecksVerification, number: doneByChecksPull, head: stepRecordsHead,
	}}})
	issue := r.key
	r.walkToMerging(doneByChecksPull, stepRecordsHead)
	r.mergeOf(issue, doneByChecksPull, doneByChecksMergeCommit)
	r.awaitIssue(issue, "the merge before the check passes", inVerifying)
	r.awaitResultFact(r.record("pass", r.standIn.commitOnMain(doneByChecksPassCommit)))
	r.awaitIssue(issue, "the issue closed on its passing check", inPhase(phase.Done))
	if r.controllerSession != "" || r.issueRow(issue).ClosedOnChecksAt == nil {
		t.Fatal("fixture needs a close on checks and no registered controller")
	}

	path := "/api/v1/issues/" + issue + "/asks?state=all"
	type ask struct {
		ID              string `json:"id"`
		State           string `json:"state"`
		Question        string `json:"question"`
		WaitingOnPerson string `json:"waiting_on_person"`
		Options         []struct {
			Label string `json:"label"`
		} `json:"options"`
	}
	var asks []ask
	r.person(http.MethodGet, path, nil, http.StatusOK, &asks)
	if len(asks) != 0 {
		t.Fatalf("the passing check left %d asks, want none", len(asks))
	}
	result := r.record("fail", r.standIn.commitOnMain(doneByChecksLateFailCommit))
	r.awaitResultFact(result)
	testwait.Eventually(t, "Dispatch to hold an ask for the late failed check", func() bool {
		asks = nil
		return r.personRead(path, &asks) == nil && len(asks) != 0
	})
	if len(asks) != 1 {
		t.Fatalf("Dispatch holds %d asks after one result, want one", len(asks))
	}
	got := asks[0]
	if got.ID == "" || got.State != "open" || got.WaitingOnPerson == "" ||
		!strings.Contains(got.Question, doneByChecksCheck) || !strings.Contains(got.Question, result) ||
		len(got.Options) != 2 || got.Options[0].Label != "Fix it in a new issue" || got.Options[1].Label != "Not a defect" {
		t.Fatalf("Dispatch ask for %s = %+v; want an open ask with a recipient, the check, the result and both choices", issue, got)
	}
	r.person(http.MethodPost, "/api/v1/asks/"+got.ID+"/answer", map[string]any{
		"selected": []string{"Not a defect"}, "expected_edited_at": nil,
	}, http.StatusOK, nil)
	asks = nil
	r.person(http.MethodGet, path, nil, http.StatusOK, &asks)
	if len(asks) != 1 || asks[0].ID != got.ID || asks[0].State != "answered" {
		t.Fatalf("Dispatch asks after the answer = %+v, want the same ask answered", asks)
	}
	var closed struct{ Status string }
	r.person(http.MethodGet, "/api/v2/issues/"+issue, nil, http.StatusOK, &closed)
	if closed.Status != "done" {
		t.Fatalf("Dispatch issue after the answer = %+v, want done", closed)
	}
	t.Logf("Dispatch accepted a person's answer to the one late-check ask, while %s stayed done", issue)
}

func TestAnAnswerAskingForTheRestartResumesTheTree(t *testing.T) {
	t.Parallel()
	r := newDoneByChecksRigWith(t, doneByChecksOptions{noController: true, issues: []doneByChecksIssueSpec{{
		title: doneByChecksTitle, verification: doneByChecksVerification, number: doneByChecksPull, head: stepRecordsHead,
	}}})
	path := "/api/v1/issues/" + r.key
	r.person(http.MethodPatch, path, map[string]string{"status": "backlog"}, http.StatusOK, nil)
	r.awaitIssue(r.key, "the root is parked", inPhase(phase.Done))
	generation := r.issueRow(r.key).Generation
	if r.controllerSession != "" || !r.issueRow(r.key).Lingers() {
		t.Fatal("fixture needs a parked root and no registered controller")
	}

	var original struct{ ID string }
	r.person(http.MethodPost, "/api/v2/issues/"+r.key+"/asks", map[string]any{"question": "Which result should the architect read?"}, http.StatusCreated, &original)
	r.person(http.MethodPost, "/api/v1/asks/"+original.ID+"/answer", map[string]any{
		"text": "The first result.", "expected_edited_at": nil,
	}, http.StatusOK, nil)

	var asks []struct {
		ID, State string
		Options   []struct{ Label string }
	}
	var resumeID string
	testwait.Eventually(t, "Dispatch to show one restart ask", func() bool {
		asks = nil
		if r.personRead(path+"/asks?state=all", &asks) != nil || len(asks) != 2 {
			return false
		}
		for _, ask := range asks {
			if ask.ID != original.ID && ask.State == "open" && len(ask.Options) == 2 &&
				ask.Options[0].Label == "Resume" && ask.Options[1].Label == "Keep it parked" {
				resumeID = ask.ID
				return true
			}
		}
		return false
	})
	if status, err := r.dispatchStatus(r.key); err != nil || status != "backlog" {
		t.Fatalf("Dispatch before the restart answer = %q, %v; want backlog", status, err)
	}
	r.person(http.MethodPost, "/api/v1/asks/"+resumeID+"/answer", map[string]any{
		"selected": []string{"Resume"}, "expected_edited_at": nil,
	}, http.StatusOK, nil)
	testwait.Eventually(t, "the root to return through admission", func() bool {
		row := r.issueRow(r.key)
		return row.Generation == generation+1 && !row.Lingers()
	})
	asks = nil
	r.person(http.MethodGet, path+"/asks?state=all", nil, http.StatusOK, &asks)
	if len(asks) != 2 {
		t.Fatalf("Dispatch holds %d asks after the resume, want the original and the answered restart ask", len(asks))
	}
	answered := map[string]string{}
	for _, ask := range asks {
		answered[ask.ID] = ask.State
	}
	if answered[original.ID] != "answered" || answered[resumeID] != "answered" {
		t.Fatalf("Dispatch ask states = %v; want %s and %s both answered", answered, original.ID, resumeID)
	}
}
