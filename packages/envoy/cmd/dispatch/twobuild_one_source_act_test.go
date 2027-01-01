//go:build twobuild

package main

import (
	"fmt"
	"slices"
	"testing"
)

func (w *oneSourceWorld) answersListed(p *dispatchProcess, id string) (map[string]*oneSourceGivenAnswer, error) {
	shown, err := w.question(p, id)
	if err != nil {
		return nil, err
	}
	var ofIssue []oneSourceQuestion
	if err := w.get(p, w.person("asker"), "/api/v1/issues/"+w.issue+"/asks?state=all", &ofIssue); err != nil {
		return nil, err
	}
	var page struct {
		Items []oneSourceQuestion `json:"items"`
	}
	if err := w.get(p, w.person("asker"), "/api/v2/issues/"+w.issue+"/asks?state=all&limit=200", &page); err != nil {
		return nil, err
	}
	var mine struct {
		Rows []struct {
			AskID   string                `json:"ask_id"`
			Current bool                  `json:"current"`
			Answer  *oneSourceGivenAnswer `json:"answer"`
		} `json:"rows"`
	}
	if err := w.get(p, w.person("answerer"), "/api/v1/me/answers", &mine); err != nil {
		return nil, err
	}
	listed := map[string]*oneSourceGivenAnswer{"the question": shown.Answer, "the first list of the issue": nil, "the second list of the issue": nil, "what the person answered": nil}
	for list, questions := range map[string][]oneSourceQuestion{"the first list of the issue": ofIssue, "the second list of the issue": page.Items} {
		if at := slices.IndexFunc(questions, func(each oneSourceQuestion) bool { return each.ID == id }); at >= 0 {
			listed[list] = questions[at].Answer
		}
	}
	for _, row := range mine.Rows {
		if row.AskID == id && row.Current {
			listed["what the person answered"] = row.Answer
		}
	}
	return listed, nil
}

func (w *oneSourceWorld) actListed(p *dispatchProcess, id, selected, session string) error {
	listed, err := w.answersListed(p, id)
	if err != nil {
		return err
	}
	for list, answer := range listed {
		if answer == nil || !slices.Equal(answer.Selected, []string{selected}) {
			return fmt.Errorf("%s through the %s shows the answer %+v, want %s", list, w.servers.builds.buildName(p), answer, selected)
		}
		shown := ""
		if answer.Act != nil {
			shown = answer.Act.Session
		}
		if shown != session {
			return fmt.Errorf("%s through the %s says that the session %q answered, want %q", list, w.servers.builds.buildName(p), shown, session)
		}
	}
	return nil
}

func TestTwoBuildsReadWhichAgentAnsweredFromEachOther(t *testing.T) {
	t.Parallel()
	s := newOneSourceServers(t)
	s.startOlder(t)
	s.startNewer(t)
	for _, changes := range s.running() {
		w := s.newWorld(t, changes, "an answer that the "+s.builds.buildName(changes)+" changes")
		if err := w.ask(changes, "question", w.agent(), "issues/"+w.issue, map[string]any{"actor": w.session("asking")}); err != nil {
			t.Fatal(err)
		}
		for _, step := range []struct {
			name, selected string
			through        *dispatchProcess
			asAgent        bool
		}{
			{"an agent answers", "First", s.other(changes), true},
			{"the agent changes the answer", "Second", changes, true},
			{"the person changes the answer", "First", changes, false},
			{"the agent changes the answer again", "Second", changes, true},
		} {
			if err := w.answer(step.through, "question", step.selected, step.asAgent); err != nil {
				t.Fatalf("%s: %s: %v", w.name, step.name, err)
			}
			session := ""
			if step.asAgent {
				session = w.session("answering")["id"]
			}
			for _, reads := range s.running() {
				if err := w.actListed(reads, w.ids["question"], step.selected, session); err != nil {
					t.Errorf("%s: after %s: %v", w.name, step.name, err)
				}
			}
		}
	}
	requireCopiesEqualTheGraph(t, s.builds, "asks", "user_threads")
}
