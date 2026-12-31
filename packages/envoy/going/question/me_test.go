package question

import (
	"encoding/json"
	"strings"
	"testing"
)

func meRun(written ...string) *fakeRun {
	run := ferryRun(written...)
	run.reads["/api/v2/me"] = `{"kind":"user","person":"Ana@Example.com","scopes":["person"]}`
	run.reads["/api/v2/users?limit=200&offset=0"] = `{"items":[{"login":"ana@example.com","name":"Ana Example"},{"login":"ben@example.com","name":"Ben Example"}],"total":2}`
	return run
}

func TestAQuestionAboutMeIsAnsweredForThePersonAsking(t *testing.T) {
	run := meRun("[FERRY-7](1) is yours.")
	ask(t, run, "what is assigned to me")
	facts := factsOf(run)
	if !strings.Contains(facts, "The person asking is Ana Example (ana@example.com)") {
		t.Errorf("the facts do not name the person asking:\n%s", facts)
	}
	var state judgeState
	for _, frame := range run.frames {
		if frame.name == FrameStep && frame.data == "Read who is asking" {
			state.You = "read"
		}
	}
	if state.You == "" {
		t.Error("Dispatch did not read who is asking")
	}
}

func TestTheJudgmentsAndTheAssigneeChoiceHoldThePersonAsking(t *testing.T) {
	a := newAnswer(meRun(), Request{Words: "which issues are mine"})
	if err := a.readMe(t.Context()); err != nil {
		t.Fatal(err)
	}
	if a.me != "ana@example.com" || a.meName != "Ana Example" {
		t.Fatalf("the person asking is %q named %q, want ana@example.com named Ana Example", a.me, a.meName)
	}
	if you := a.state().You; you != "Ana Example (ana@example.com)" {
		t.Errorf("the judgments are given you=%q, want the name and the login", you)
	}
	question, held := a.listingQuestions([]map[string]any{{"assignee": "ben@example.com"}}, false)[pickAssignee]
	if !held {
		t.Fatal("the listing offers no assignee to keep to")
	}
	var offered map[string]string
	if err := json.Unmarshal(question.Criteria, &offered); err != nil {
		t.Fatal(err)
	}
	if _, offeredMe := offered["ana@example.com"]; !offeredMe {
		t.Errorf("the assignees offered are %v, want the person asking among them", offered)
	}
}

func TestAQuestionAboutMeWhoDispatchCannotReadSaysSo(t *testing.T) {
	run := meRun()
	run.statuses = map[string]int{"/api/v2/me": 503}
	a := newAnswer(run, Request{Words: "which issues are mine"})
	if err := a.readMe(t.Context()); err != nil {
		t.Fatal(err)
	}
	facts := strings.Join(a.facts, "\n")
	if !strings.Contains(facts, "could not read who is asking") {
		t.Errorf("the facts do not say that Dispatch could not read who is asking:\n%s", facts)
	}
	if !a.missed {
		t.Error("a read that did not answer does not forbid the words that Dispatch holds no answer")
	}
}

func TestAQuestionThatNamesNobodyReadsNoPerson(t *testing.T) {
	run := meRun("[FERRY-7](1) is about the winter timetable.")
	ask(t, run, "what does FERRY-7 say about winter")
	for _, frame := range run.frames {
		if frame.name == FrameStep && (frame.data == "Read who is asking" || frame.data == "Read the people") {
			t.Errorf("Dispatch read %q for a question that speaks of nobody", frame.data)
		}
	}
}
