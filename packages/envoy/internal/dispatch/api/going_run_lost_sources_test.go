package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestADeletedCommentIsNoSourceOfTheAnswerAfterIt(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
	written := dispatchRequest(t, w.alice, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "The winter timetable waits for the harbour."}, "")
	requireCommandStatus(t, "comment on the issue", written, http.StatusCreated)
	comment := decodeBody[struct {
		ID string `json:"id"`
	}](t, written).ID
	requireCommandStatus(t, "delete the comment", dispatchRequest(t, w.alice, http.MethodDelete, "/api/v1/comments/"+comment, nil, ""), http.StatusOK)

	c := w.converse(t, w.alice)
	c.ask(t, "what is "+issue+" about", "The winter timetable is on its way.", &scriptedDecisions{})
	says := barRunSays(t, w.alice, c.last)
	if strings.Contains(says, goingWordsHidden) || !strings.Contains(says, "on its way") {
		t.Fatalf("after a comment of %s was deleted before the question, the run says:\n%s\nwant the answer, and no withheld line", issue, says)
	}
	if reply := barRunReply(t, w.alice, c.last); reply == goingWordsHidden {
		t.Fatalf("the read of the run holds %q, want the answer: the person lost nothing", reply)
	}
}

func TestAPlanKeepsNoWordsMadeFromASourceItsReaderLost(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
	createTestIssue(t, w.alice, "VAULT", "Harbour code "+harbourCode+" opens the east gate")
	c := w.converse(t, w.bob)
	c.ask(t, "what is VAULT-1 about", harbourAnswer, &scriptedDecisions{})
	c.file(t, "file an issue for that in "+commandWitnessProject)
	run := c.last
	plan := func() string {
		t.Helper()
		res := dispatchRequest(t, w.bob, http.MethodGet, commandBarRuns+"/"+run, nil, "")
		requireCommandStatus(t, "read the run and its plan", res, http.StatusOK)
		var read struct {
			Plan *struct {
				Rows []struct {
					Arguments json.RawMessage `json:"arguments"`
				} `json:"rows"`
			} `json:"plan"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &read); err != nil {
			t.Fatal(err)
		}
		if read.Plan == nil || len(read.Plan.Rows) == 0 {
			t.Fatalf("the run holds no plan: %s", res.Body)
		}
		var written []string
		for _, row := range read.Plan.Rows {
			written = append(written, string(row.Arguments))
		}
		return strings.Join(written, "\n")
	}
	if held := plan(); !strings.Contains(held, "lock") {
		t.Fatalf("while bob sees VAULT the plan holds %s, want the title the run wrote", held)
	}
	w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
	says := barRunSays(t, w.bob, run)
	replace := strings.Index(says, "event: "+question.FrameReplace)
	if replace < 0 || !strings.Contains(says[replace:min(replace+60, len(says))], `{"blocks":true}`) || replace > strings.Index(says, goingWordsHidden) {
		t.Errorf("the stream of a run whose reader lost a source does not take back its blocks before the fixed line:\n%s", says)
	}
	held := plan()
	if strings.Contains(held, "lock") || strings.Contains(held, harbourCode) {
		t.Errorf("after bob lost VAULT the plan still holds the words made from it: %s", held)
	}
	if !strings.Contains(held, commandWitnessProject) {
		t.Errorf("the plan lost the project its row writes in: %s", held)
	}
}
