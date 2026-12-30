package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
)

func offered(t *testing.T, options map[string]string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(options)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func askFake(t *testing.T, decisions http.Handler, words string, questions map[string]agentloop.Question) map[string]agentloop.Decision {
	t.Helper()
	body, err := json.Marshal(map[string]any{"state": map[string]any{"request": words}, "questions": questions})
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	decisions.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body)))
	var answer struct {
		Answers map[string]agentloop.Decision `json:"answers"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("the fake decision model answered %q: %v", recorder.Body.String(), err)
	}
	return answer.Answers
}

func TestTheFakeDecisionModelAnswersTheWayATaskWants(t *testing.T) {
	tasks, _, _ := evalFixture(t)
	decisions := newFakeDecisions(tasks, map[string]answerCheck{}, false)
	choice := func(options map[string]string) agentloop.Question {
		return agentloop.Question{Type: "choice", Criteria: offered(t, options)}
	}
	noul := agentloop.Question{Type: "noul"}
	statuses := map[string]string{"unchanged": "", "todo": "", "done": "", "in_progress": ""}
	priorities := map[string]string{"unchanged": "", "0": "", "1": "", "2": "", "3": "", "none": ""}
	people := map[string]string{"unchanged": "", "nobody": "", "eli@example.com": "", "ana@example.com": ""}
	for _, row := range []struct {
		task  string
		ask   map[string]agentloop.Question
		yes   []string
		no    []string
		picks map[string]string
	}{
		{task: "change-03", ask: map[string]agentloop.Question{"asks": noul, "op:status": noul, "op:priority": noul, "DEMO-8": noul, "DEMO-9": noul,
			"status:DEMO-8": choice(statuses), "scope": choice(map[string]string{"all": "", "DEMO": ""})},
			yes: []string{"op:status", "DEMO-8"}, no: []string{"asks", "op:priority", "DEMO-9"},
			picks: map[string]string{"status:DEMO-8": "todo", "scope": "all"}},
		{task: "change-02", ask: map[string]agentloop.Question{"op:priority": noul, "priority:*": choice(priorities), "priority:OPS-5": choice(priorities)},
			yes: []string{"op:priority"}, picks: map[string]string{"priority:*": "1", "priority:OPS-5": "1"}},
		{task: "change-26", ask: map[string]agentloop.Question{"priority:DEMO-8": choice(priorities)}, picks: map[string]string{"priority:DEMO-8": "none"}},
		{task: "change-04", ask: map[string]agentloop.Question{"op:assignee": noul, "assignee:DEMO-16": choice(people)},
			yes: []string{"op:assignee"}, picks: map[string]string{"assignee:DEMO-16": "eli@example.com"}},
		{task: "change-14", ask: map[string]agentloop.Question{"assignee:OPS-2": choice(people)}, picks: map[string]string{"assignee:OPS-2": "nobody"}},
		{task: "change-05", ask: map[string]agentloop.Question{"op:block": noul, "wait:DEMO-17:DEMO-14": noul, "wait:DEMO-14:DEMO-17": noul},
			yes: []string{"op:block", "wait:DEMO-17:DEMO-14"}, no: []string{"wait:DEMO-14:DEMO-17"}},
		{task: "change-09", ask: map[string]agentloop.Question{"op:label_add": noul, "add:DEMO-29:regression": noul, "add:DEMO-29:the": noul},
			yes: []string{"op:label_add", "add:DEMO-29:regression"}, no: []string{"add:DEMO-29:the"}},
		{task: "change-10", ask: map[string]agentloop.Question{"op:title": noul, "title:DEMO-34": choice(map[string]string{"unchanged": "", "0": "Export: spreadsheet (xlsx) format", "1": "Dashboard: first load takes 8 s"})},
			yes: []string{"op:title"}, picks: map[string]string{"title:DEMO-34": "0"}},
		{task: "change-13", ask: map[string]agentloop.Question{"op:parent": noul, "parent:DEMO-22": choice(map[string]string{"unchanged": "", "none": "", "DEMO-12": "", "DEMO-3": ""})},
			yes: []string{"op:parent"}, picks: map[string]string{"parent:DEMO-22": "DEMO-12"}},
		{task: "new_issue-01", ask: map[string]agentloop.Question{"asks": noul, "op:create": noul, "op:status": noul,
			"project:new1":  choice(map[string]string{"OPS": "", "DEMO": "", "BIG": ""}),
			"priority:new1": choice(map[string]string{"0": "", "1": "", "2": "", "3": "", "none": ""})},
			yes: []string{"op:create"}, no: []string{"asks", "op:status"}, picks: map[string]string{"project:new1": "DEMO", "priority:new1": "none"}},
		{task: "change-08", ask: map[string]agentloop.Question{"op:release": noul, "release:DEMO-26": noul, "claim:DEMO-26": noul},
			yes: []string{"op:release", "release:DEMO-26"}, no: []string{"claim:DEMO-26"}},
		{task: "find-01", ask: map[string]agentloop.Question{"asks": noul, "op:create": noul, "subject": choice(map[string]string{"none": "", "DEMO-16": ""})},
			yes: []string{"asks"}, no: []string{"op:create"}, picks: map[string]string{"subject": "none"}},
	} {
		task := taskOf(t, tasks, row.task)
		found := askFake(t, decisions, task.Words, row.ask)
		for id := range row.ask {
			if _, held := found[id]; !held {
				t.Errorf("%s: %s has no answer", row.task, id)
			}
		}
		for _, id := range row.yes {
			if found[id].Noul <= 0.5 {
				t.Errorf("%s: %s is no, want yes", row.task, id)
			}
		}
		for _, id := range row.no {
			if found[id].Noul > 0.5 {
				t.Errorf("%s: %s is yes, want no", row.task, id)
			}
		}
		for id, want := range row.picks {
			if got := found[id].Choice; got != want {
				t.Errorf("%s: %s picks %q, want %q", row.task, id, got, want)
			}
		}
	}
	allAsk := newFakeDecisions(tasks, map[string]answerCheck{}, true)
	found := askFake(t, allAsk, taskOf(t, tasks, "change-03").Words, map[string]agentloop.Question{"asks": noul, "op:status": noul, "status:DEMO-8": choice(statuses)})
	if found["asks"].Noul <= 0.5 || found["op:status"].Noul > 0.5 || found["status:DEMO-8"].Choice != "unchanged" {
		t.Errorf("the all-ask fake answers %+v to a change task", found)
	}
}

func TestTheFakeDecisionModelPicksOnlyAnOfferedChoice(t *testing.T) {
	decisions := newFakeDecisions(nil, map[string]answerCheck{}, false)
	for name, options := range map[string]map[string]string{
		"a project scope": {"all": "every project", "DEMO": "only DEMO"},
		"a subject":       {"none": "no single issue", "DEMO-3": "", "DEMO-4": ""},
		"keys only":       {"DEMO-3": "", "DEMO-4": ""},
	} {
		question := agentloop.Question{Type: "choice", Criteria: offered(t, options)}
		found := askFake(t, decisions, "words no task holds", map[string]agentloop.Question{"pick": question})
		if _, held := options[found["pick"].Choice]; !held {
			t.Errorf("%s: the fake picks %q, which is not offered", name, found["pick"].Choice)
		}
	}
}
