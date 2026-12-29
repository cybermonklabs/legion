package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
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

func TestARunThatRecordedNoSourceIsJudgedByTheWordsItWrote(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
	createTestIssue(t, w.alice, "VAULT", "Harbour code "+harbourCode+" opens the east gate")
	c := w.converse(t, w.bob)
	said := "VAULT-1 says the harbour code is " + harbourCode + "."
	c.ask(t, "what is the harbour code", said, &scriptedDecisions{})
	run := c.last
	if _, err := w.db.Pool.Exec(t.Context(), `update going_run_steps set body = body - 'made_from' where run_id = $1::uuid`, run); err != nil {
		t.Fatal(err)
	}
	if says := barRunSays(t, w.bob, run); !strings.Contains(says, harbourCode) || strings.Contains(says, goingWordsHidden) {
		t.Fatalf("while bob sees VAULT, a run that recorded no source says:\n%s\nwant its answer", says)
	}
	w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
	says := barRunSays(t, w.bob, run)
	for _, word := range []string{harbourCode, "VAULT"} {
		if strings.Contains(says, word) {
			t.Errorf("after bob lost VAULT, a run that recorded no source still says %q:\n%s", word, says)
		}
	}
	if strings.Contains(says, "event: reply\n") || strings.Count(says, "event: end\n") != 1 {
		t.Errorf("after bob lost VAULT, a run that recorded no source says:\n%s\nwant its end without its answer", says)
	}
	if reply := barRunReply(t, w.bob, run); reply != "" {
		t.Errorf("the read of a run that recorded no source holds %q, want no answer", reply)
	}
}

func TestARunThatNamesNothingItsReaderLostKeepsItsWords(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
	createTestIssue(t, w.alice, "VAULT", "Harbour code "+harbourCode+" opens the east gate")
	c := w.converse(t, w.bob)
	c.ask(t, "what is "+commandWitnessProject+"-1 about", "The winter timetable is on its way.", &scriptedDecisions{})
	run := c.last
	if _, err := w.db.Pool.Exec(t.Context(), `update going_run_steps set body = body - 'made_from' where run_id = $1::uuid`, run); err != nil {
		t.Fatal(err)
	}
	w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
	if says := barRunSays(t, w.bob, run); !strings.Contains(says, "on its way") || strings.Contains(says, goingWordsHidden) {
		t.Errorf("a run that names nothing bob lost says:\n%s\nwant its answer", says)
	}
}

func TestARunStartedAgainFinishesTheAnswerItShowed(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
	run := startBarRun(t, w.bob, goingRunInput{Words: "close " + issue, Line: "do"})
	// What a run that was stopped while it answered leaves behind: a block on the page, and no
	// reply under it. The judgment below answers that the request asks nothing.
	if _, err := w.db.Pool.Exec(t.Context(), `insert into going_run_events (run_id, sequence, name, data)
		values ($1::uuid, 1, 'block', jsonb_build_object('block', jsonb_build_object('kind', 'table')))`, run); err != nil {
		t.Fatal(err)
	}
	startChangePlanner(t, w.server, &scriptedDecisions{yes: []string{"op:status"}, picks: map[string]string{"status:" + issue: "done"}}, "",
		func(a *AgentListener) { a.s.deps.ChangeWriter = &recordedWriter{answer: harbourAnswer} })
	testwait.Until(t, "the run to answer or to wait for its person", func() (string, bool) {
		res := dispatchRequest(t, w.bob, http.MethodGet, commandBarRuns+"/"+run, nil, "")
		requireCommandStatus(t, "read the run", res, http.StatusOK)
		read := decodeBody[struct{ State, Reply string }](t, res)
		return read.State + " " + read.Reply, read.Reply != "" || read.State == "waiting" || read.State == "done" || read.State == "failed"
	})
	if reply := barRunReply(t, w.bob, run); reply == "" {
		t.Error("a run started again after it showed a block writes no words under the block")
	}
}
