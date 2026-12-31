package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/bakeoff"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api"
)

type answerer func(c bakeoff.Case, id string, offered map[string]string) agentloop.Decision

type standIn struct {
	server    *httptest.Server
	calls     atomic.Int64
	bearer    atomic.Value
	pages     sync.Map
	linePages sync.Map
	known     sync.Map
	refuses   string
	slow      atomic.Int64
}

func newStandIn(t *testing.T, delay time.Duration, answer answerer) *standIn {
	t.Helper()
	cases, err := bakeoff.Load(bakeoff.Files)
	if err != nil {
		t.Fatal(err)
	}
	byWords := map[string]bakeoff.Case{}
	for _, c := range cases {
		byWords[c.Words] = c
	}
	s := &standIn{}
	s.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.calls.Add(1)
		s.bearer.Store(r.Header.Get("Authorization"))
		var asked struct {
			State     map[string]any                `json:"state"`
			Questions map[string]agentloop.Question `json:"questions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		time.Sleep(delay)
		words, _ := asked.State["request"].(string)
		if _, chooses := asked.Questions["group"]; chooses {
			s.pages.Store(words, asked.State["page"])
			time.Sleep(time.Duration(s.slow.Load()))
		}
		if _, reads := asked.Questions[question.WritesID]; reads {
			s.linePages.Store(words, asked.State["page"])
		}
		if _, refused := asked.Questions[s.refuses]; refused {
			http.Error(w, "the stand-in refuses", http.StatusInternalServerError)
			return
		}
		c, known := byWords[words]
		if more, held := s.known.Load(words); !known && held {
			c, known = more.(bakeoff.Case), true
		}
		if !known {
			c = bakeoff.Case{Words: words, Action: bakeoff.Action{bakeoff.ActionNone}, Asks: new(bool)}
		}
		answers := map[string]agentloop.Decision{}
		for id, q := range asked.Questions {
			var offered map[string]string
			_ = json.Unmarshal(q.Criteria, &offered)
			answers[id] = answer(c, id, offered)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"model": "jev-latest", "answers": answers,
			"usage": map[string]int{"input_tokens": 1, "output_tokens": 1}})
	}))
	t.Cleanup(s.server.Close)
	return s
}

func asLabelled(t *testing.T) answerer {
	t.Helper()
	catalogue, err := api.BuildGoingAPI()
	if err != nil {
		t.Fatal(err)
	}
	groupOf := func(change bakeoff.Action) string {
		operation, _ := catalogue.Named(change[0])
		return operation.Group
	}
	var mu sync.Mutex
	given := map[string][]string{}
	return func(c bakeoff.Case, id string, offered map[string]string) agentloop.Decision {
		changes := c.Changes()
		writes := map[string]string{bakeoff.WritesNone: question.WritesNothing, bakeoff.WritesCreate: question.WritesNewIssue,
			bakeoff.WritesChange: question.WritesOther}[c.Writes()]
		switch id {
		case question.WritesID:
			return pick(writes)
		case question.InstructsID:
			return yesNo(writes != question.WritesNothing)
		case question.AsksID:
			return yesNo(*c.Asks)
		case "several":
			return yesNo(len(changes) > 1)
		case "count":
			return pick(strconv.Itoa(min(len(changes), 4)))
		case "group":
			if len(changes) == 0 {
				return pick("nothing")
			}
			return pick(groupOf(changes[0]))
		case "next":
			if len(changes) < 2 {
				return pick("none")
			}
			return pick(groupOf(changes[1]))
		case "more":
			mu.Lock()
			defer mu.Unlock()
			if len(given[c.Words]) >= len(changes) {
				return pick("none")
			}
			return pick(groupOf(changes[len(given[c.Words])]))
		case "route":
			mu.Lock()
			defer mu.Unlock()
			if !strings.Contains(offered["none"], "no other write") {
				delete(given, c.Words)
			}
			for _, change := range changes {
				if slices.ContainsFunc(change, func(name string) bool { return slices.Contains(given[c.Words], name) }) {
					continue
				}
				for _, name := range change {
					if _, held := offered[name]; held {
						given[c.Words] = append(given[c.Words], name)
						return pick(name)
					}
				}
			}
			return pick("none")
		}
		return yesNo(false)
	}
}

func pick(option string) agentloop.Decision {
	return agentloop.Decision{Type: "choice", Choice: option, Confidence: 1}
}

func yesNo(yes bool) agentloop.Decision {
	if yes {
		return agentloop.Decision{Type: "noul", Noul: 1, Confidence: 1}
	}
	return agentloop.Decision{Type: "noul", Confidence: 1}
}

func keyFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(path, []byte("the-decision-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func runBakeoff(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var out bytes.Buffer
	code := run(t.Context(), args, &out, &out)
	return code, out.String()
}

func measured(t *testing.T) (string, *standIn) {
	t.Helper()
	model := newStandIn(t, 0, asLabelled(t))
	saved := filepath.Join(t.TempDir(), "answers.json")
	if code, out := runBakeoff(t, "--endpoint", model.server.URL, "--key-file", keyFile(t), "--out", saved); code != 0 {
		t.Fatalf("the measured run: exit %d\n%s", code, out)
	}
	return saved, model
}

func TestEveryActionOfTheCasesIsAWriteTheCatalogueOffers(t *testing.T) {
	catalogue, err := api.BuildGoingAPI()
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"cases.json", "three-writes.json"} {
		data, err := fs.ReadFile(bakeoff.Files, file)
		if err != nil {
			t.Fatal(err)
		}
		cases, err := bakeoff.Parse(data)
		if err != nil {
			t.Fatal(err)
		}
		for i, c := range cases {
			for _, change := range c.Changes() {
				for _, name := range change {
					if operation, held := catalogue.Named(name); !held || !operation.Writes() {
						t.Errorf("%s: case %d (%q) names %q, which is no write of the catalogue", file, i, c.Words, name)
					}
				}
			}
		}
	}
}

func TestARunOfRightAnswersMeetsTheFloorsAndKeepsEveryAnswer(t *testing.T) {
	model := newStandIn(t, 0, asLabelled(t))
	saved := filepath.Join(t.TempDir(), "answers.json")
	code, out := runBakeoff(t, "--endpoint", model.server.URL, "--key-file", keyFile(t), "--out", saved)
	if code != 0 || !strings.Contains(out, "RESULT: meets") || !strings.Contains(out, "right line: 139 of 139 (100.0%)") ||
		!strings.Contains(out, "right action: 139 of 139 (100.0%)") {
		t.Fatalf("exit %d, want 0 with every line and action right:\n%s", code, out)
	}
	if got := model.bearer.Load(); got != "Bearer the-decision-key" {
		t.Errorf("the decision calls presented %q, want the key file's key as a bearer", got)
	}
	var kept savedRun
	data, err := os.ReadFile(saved)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &kept); err != nil {
		t.Fatal(err)
	}
	if len(kept.Answers) != bakeoff.R13Cases || kept.Model != "jev-latest" {
		t.Fatalf("the saved run holds %d answers of %q, want %d of jev-latest", len(kept.Answers), kept.Model, bakeoff.R13Cases)
	}
	several := slices.IndexFunc(kept.Answers, func(a bakeoff.Answer) bool { return len(a.Operations) == 2 })
	if several < 0 || !kept.Answers[several].Chose || !slices.Equal(kept.Answers[several].Named, kept.Answers[several].Operations) {
		t.Errorf("no kept answer holds the two operations a case of two changes asks for, named by its line as chosen")
	}
	if named := namedAll(t); !strings.Contains(out, named) ||
		!strings.Contains(out, "right action, 3 or more changes: no such case, so not measured\n") {
		t.Errorf("want %q and no case of three changes measured:\n%s", named, out)
	}
}

func namedAll(t *testing.T) string {
	t.Helper()
	cases, err := bakeoff.Load(bakeoff.Files)
	if err != nil {
		t.Fatal(err)
	}
	do := 0
	for _, c := range cases {
		if c.Line() == bakeoff.LineDo {
			do++
		}
	}
	return fmt.Sprintf("do lines that name their changes: %d of %d, %d of them the action's own writes in its order\n", do, do, do)
}

func TestADoLineWaitsForTheChangesItNamesAndOtherLinesDoNot(t *testing.T) {
	no, yes := false, true
	cases := []bakeoff.Case{
		{Words: "close DEMO-12", Context: bakeoff.Context{Path: "/"}, Action: bakeoff.Action{"PATCH /api/v2/issues/{key}"}, Asks: &no},
		{Words: "plans for the week", Context: bakeoff.Context{Path: "/"}, Action: bakeoff.Action{bakeoff.ActionNone}, Asks: &no},
		{Words: "who owns DEMO-12?", Context: bakeoff.Context{Path: "/"}, Action: bakeoff.Action{bakeoff.ActionNone}, Asks: &yes},
	}
	data, _ := json.Marshal(cases)
	path, saved := filepath.Join(t.TempDir(), "cases.json"), filepath.Join(t.TempDir(), "answers.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		slow time.Duration
		said string
	}{
		{300 * time.Millisecond, "do lines that name their changes: 1 of 1, 1 of them"},
		{700 * time.Millisecond, "do lines that name their changes: 0 of 1, 0 of them"},
	} {
		model := newStandIn(t, 0, asLabelled(t))
		for _, c := range cases {
			model.known.Store(c.Words, c)
		}
		model.slow.Store(int64(row.slow))
		code, out := runBakeoff(t, "--endpoint", model.server.URL, "--key-file", keyFile(t), "--cases", path, "--out", saved)
		if code != 0 || !strings.Contains(out, row.said) {
			t.Fatalf("a choice of %s: exit %d, want 0 and %q:\n%s", row.slow, code, row.said, out)
		}
		kept, err := readRun(saved)
		if err != nil {
			t.Fatal(err)
		}
		var p95 float64
		at := max(strings.Index(out, "do lines, with their wait"), 0)
		if _, err := fmt.Sscanf(out[at:], "do lines, with their wait for the changes they name: p50 %f ms, p95 %f ms", new(float64), &p95); err != nil || p95 < 300 || p95 >= 500 {
			t.Errorf("a choice of %s: the do lines' p95 reads %.0f (%v); want the one do line's wait of 300 to 500 ms:\n%s", row.slow, p95, err, out)
		}
		for _, a := range kept.Answers {
			if waited := a.Millis >= 300; waited != (a.Line == bakeoff.LineDo) || a.Millis >= 500 {
				t.Errorf("a choice of %s: the %s line of %q took %.0f ms; want the choice's wait, up to 450 ms, in a do line's time and in no other",
					row.slow, a.Line, a.Words, a.Millis)
			}
		}
	}
}

func TestADoLineThatNamesOtherWritesThanTheActionIsNotCountedAsTheActions(t *testing.T) {
	no := false
	cases := []bakeoff.Case{{Words: "close DEMO-12", Context: bakeoff.Context{Path: "/"}, Action: bakeoff.Action{"PATCH /api/v2/issues/{key}"}, Asks: &no}}
	data, _ := json.Marshal(cases)
	path := filepath.Join(t.TempDir(), "cases.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	labelled := asLabelled(t)
	var counted atomic.Int64
	model := newStandIn(t, 0, func(c bakeoff.Case, id string, offered map[string]string) agentloop.Decision {
		if id == "count" && c.Words == cases[0].Words && counted.Add(1) == 1 {
			return pick("2")
		}
		return labelled(c, id, offered)
	})
	for _, c := range cases {
		model.known.Store(c.Words, c)
	}
	saved := filepath.Join(t.TempDir(), "answers.json")
	code, out := runBakeoff(t, "--endpoint", model.server.URL, "--key-file", keyFile(t), "--cases", path, "--out", saved)
	if code != 0 || !strings.Contains(out, "do lines that name their changes: 1 of 1, 0 of them the action's own writes in its order\n") {
		kept, _ := os.ReadFile(saved)
		t.Fatalf("a line that hands its one write to the planner while the action does not: exit %d, want 0 with the line named and not the action's own:\n%s\n%s", code, out, kept)
	}
}

func TestTheCasesOfThreeChangesAreCountedBesideTheFloor(t *testing.T) {
	no := false
	cases := []bakeoff.Case{{Words: "close DEMO-12, comment that it shipped and release my claim", Context: bakeoff.Context{Path: "/issues/DEMO-12", Project: "DEMO", Issue: "DEMO-12"},
		Action: bakeoff.Action{"PATCH /api/v2/issues/{key}"}, Also: []bakeoff.Action{{"POST /api/v2/issues/{key}/comments"}, {"DELETE /api/v2/issues/{key}/claim"}}, Asks: &no}}
	data, _ := json.Marshal(cases)
	path := filepath.Join(t.TempDir(), "cases.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	labelled := asLabelled(t)
	for _, row := range []struct {
		name   string
		counts string
		stops  bool
		said   string
	}{
		{"all three named", "3", false, "a do line that says nothing wrong 1 of 1 (100.0%), floor 95%; 1 of them name every change, 0 name some and the planner; writes named 3 of 3, no floor\n"},
		{"two named as the whole", "2", false, "a do line that says nothing wrong 0 of 1 (0.0%), floor 95%; 0 of them name every change, 0 name some and the planner; writes named 2 of 3, no floor\n"},
		{"two named of the three counted", "3", true, "a do line that says nothing wrong 1 of 1 (100.0%), floor 95%; 0 of them name every change, 1 name some and the planner; writes named 2 of 3, no floor\n"},
		{"two named of four or more counted", "4", true, "a do line that says nothing wrong 0 of 1 (0.0%), floor 95%; 0 of them name every change, 0 name some and the planner; writes named 2 of 3, no floor\n"},
	} {
		model := newStandIn(t, 0, func(c bakeoff.Case, id string, offered map[string]string) agentloop.Decision {
			switch {
			case id == "count":
				return pick(row.counts)
			case id == "more" && row.stops:
				return pick("none")
			}
			return labelled(c, id, offered)
		})
		for _, c := range cases {
			model.known.Store(c.Words, c)
		}
		_, out := runBakeoff(t, "--endpoint", model.server.URL, "--key-file", keyFile(t), "--cases", path)
		if !strings.Contains(out, "right action, 3 or more changes: "+row.said) {
			t.Errorf("%s: want %q:\n%s", row.name, row.said, out)
		}
	}
}

func TestTheChoiceIsAskedOnTheCasesPage(t *testing.T) {
	no := false
	cases := []bakeoff.Case{
		{Words: "close it", Context: bakeoff.Context{Path: "/issues/DEMO-12/artifacts/spec-md", Project: "DEMO", Issue: "DEMO-12", Block: "b-r3"}},
		{Words: "close that", Context: bakeoff.Context{Issue: "DEMO-7"}},
		{Words: "file one", Context: bakeoff.Context{Project: "SANDBOX"}},
		{Words: "file two", Context: bakeoff.Context{Path: "/projects/DEMO/issues", Project: "DEMO"}},
	}
	for i := range cases {
		cases[i].Action, cases[i].Asks = bakeoff.Action{bakeoff.ActionNone}, &no
	}
	data, _ := json.Marshal(cases)
	path := filepath.Join(t.TempDir(), "cases.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	model := newStandIn(t, 0, asLabelled(t))
	if code, out := runBakeoff(t, "--endpoint", model.server.URL, "--key-file", keyFile(t), "--cases", path); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	for _, c := range cases {
		want := going.Page{Path: c.Context.Path, Project: c.Context.Project, Issue: c.Context.Issue, Block: c.Context.Block}.Words()
		if said, _ := model.pages.Load(c.Words); said != want {
			t.Errorf("the choice of operations for %q was asked on %v, want %q", c.Words, said, want)
		}
		if said, _ := model.linePages.Load(c.Words); said != want {
			t.Errorf("the line of %q was read on %v, want %q", c.Words, said, want)
		}
	}
}

func TestTheSameAnswersAgainstTenChangedLabelsReadUnderTheFloor(t *testing.T) {
	saved, model := measured(t)
	cases, err := bakeoff.Load(bakeoff.Files)
	if err != nil {
		t.Fatal(err)
	}
	changed := 0
	for i := range cases {
		if changed < 10 && cases[i].Writes() == bakeoff.WritesNone {
			cases[i].Action = bakeoff.Action{"POST /api/v2/issues/{key}/comments"}
			changed++
		}
	}
	data, _ := json.Marshal(cases)
	changedPath := filepath.Join(t.TempDir(), "cases.json")
	if err := os.WriteFile(changedPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	calls := model.calls.Load()
	code, out := runBakeoff(t, "--score", saved, "--cases", changedPath)
	if code != 1 || !strings.Contains(out, "right line: 129 of 139 (92.8%)") || !strings.Contains(out, "right action: 129 of 139 (92.8%)") {
		t.Fatalf("scored against ten changed labels: exit %d, want 1 and 129 of 139 lines and actions right:\n%s", code, out)
	}
	if model.calls.Load() != calls {
		t.Errorf("--score called the model")
	}
}

func TestTheSameAnswersWithEveryChangeMovedMissOnlyTheActionFloor(t *testing.T) {
	saved, model := measured(t)
	calls := model.calls.Load()
	code, out := runBakeoff(t, "--score", saved, "--moved")
	if code != 1 || !strings.Contains(out, "right line: 139 of 139 (100.0%)") || !strings.Contains(out, "right action: 71 of 139 (51.1%)") {
		t.Fatalf("scored with every change moved: exit %d, want 1, every line right and only the 71 actions of no write or new issues:\n%s", code, out)
	}
	if model.calls.Load() != calls {
		t.Errorf("--score --moved called the model")
	}
}

func TestAMoveThatCannotBeBuiltEndsTheScore(t *testing.T) {
	dir := t.TempDir()
	casesPath, saved := filepath.Join(dir, "cases.json"), filepath.Join(dir, "answers.json")
	words := "close DEMO-1 and say why"
	if err := os.WriteFile(casesPath, []byte(`[{"words":"`+words+`","context":{"path":"/"},"action":"PATCH /api/v2/issues/{key}","also":["POST /api/v2/issues/{key}/comments"],"asks":false}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	run, err := json.Marshal(savedRun{Repeats: 1, Answers: []bakeoff.Answer{{Words: words, Writes: bakeoff.WritesChange, Line: bakeoff.LineDo, Decided: true, Chose: true,
		Operations: []string{"PATCH /api/v2/issues/{key}", "POST /api/v2/issues/{key}/comments"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(saved, run, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out := runBakeoff(t, "--score", saved, "--cases", casesPath); code != 0 {
		t.Fatalf("the run unmoved: exit %d, want 0:\n%s", code, out)
	}
	code, out := runBakeoff(t, "--score", saved, "--cases", casesPath, "--moved")
	if code != 1 || !strings.Contains(out, `case 0 ("close DEMO-1 and say why") names too many of the cases' operations`) || strings.Contains(out, "right action") {
		t.Fatalf("a case whose changes name every operation of the cases, moved: exit %d, want 1 with the case named and no score:\n%s", code, out)
	}
}

func TestAModelThatReadsAllWordsAsAQuestionMissesTheLineFloor(t *testing.T) {
	labelled := asLabelled(t)
	model := newStandIn(t, 0, func(c bakeoff.Case, id string, offered map[string]string) agentloop.Decision {
		if id == question.AsksID {
			return yesNo(true)
		}
		return labelled(c, id, offered)
	})
	code, out := runBakeoff(t, "--endpoint", model.server.URL, "--key-file", keyFile(t))
	if code != 1 || !strings.Contains(out, "right line, line on top: 114 of 139") || !strings.Contains(out, "right action: 139 of 139") {
		t.Fatalf("every words read as a question: exit %d, want 1 with 114 lines and every action right:\n%s", code, out)
	}
}

func TestAModelThatChoosesNoWriteMissesTheActionFloor(t *testing.T) {
	labelled := asLabelled(t)
	model := newStandIn(t, 0, func(c bakeoff.Case, id string, offered map[string]string) agentloop.Decision {
		if id == "group" {
			return pick("nothing")
		}
		return labelled(c, id, offered)
	})
	code, out := runBakeoff(t, "--endpoint", model.server.URL, "--key-file", keyFile(t))
	if code != 1 || !strings.Contains(out, "right line: 139 of 139") || !strings.Contains(out, "right action: 66 of 139 (47.5%)") {
		t.Fatalf("no write chosen: exit %d, want 1 with every line right and only the 66 actions of none:\n%s", code, out)
	}
}

func TestAModelThatChoosesOneWriteForTwoChangesMissesTheActionFloor(t *testing.T) {
	labelled := asLabelled(t)
	model := newStandIn(t, 0, func(c bakeoff.Case, id string, offered map[string]string) agentloop.Decision {
		switch id {
		case "several":
			return yesNo(false)
		case "count":
			return pick(strconv.Itoa(min(len(c.Changes()), 1)))
		}
		return labelled(c, id, offered)
	})
	code, out := runBakeoff(t, "--endpoint", model.server.URL, "--key-file", keyFile(t))
	if code != 1 || !strings.Contains(out, "right action: 132 of 139 (95.0%)") || !strings.Contains(out, "right action handed to the planner: 0 of 0 handed") {
		t.Fatalf("one write for two changes: exit %d, want 1 with the 7 cases of two changes wrong:\n%s", code, out)
	}
}

func TestOneWriteChosenOfTwoTheModelCountsGoesRightToThePlanner(t *testing.T) {
	labelled := asLabelled(t)
	model := newStandIn(t, 0, func(c bakeoff.Case, id string, offered map[string]string) agentloop.Decision {
		if id == "several" {
			return yesNo(false)
		}
		return labelled(c, id, offered)
	})
	code, out := runBakeoff(t, "--endpoint", model.server.URL, "--key-file", keyFile(t))
	if code != 0 || !strings.Contains(out, "right action: 139 of 139") || !strings.Contains(out, "right action handed to the planner: 7 of 7 handed") ||
		!strings.Contains(out, namedAll(t)) {
		t.Fatalf("one write chosen of the two counted: exit %d, want 0 with the 7 cases of two changes handed right to the planner:\n%s", code, out)
	}
	wrong := newStandIn(t, 0, func(c bakeoff.Case, id string, offered map[string]string) agentloop.Decision {
		if id == "count" && len(c.Changes()) == 1 {
			return pick("2")
		}
		return labelled(c, id, offered)
	})
	code, out = runBakeoff(t, "--endpoint", wrong.server.URL, "--key-file", keyFile(t))
	if code != 1 || !strings.Contains(out, "right action: 73 of 139") || !strings.Contains(out, "right action handed to the planner: 0 of 66 handed") ||
		!strings.Contains(out, "and the planner") {
		t.Fatalf("one write chosen of one, counted as two: exit %d, want 1 with the 66 cases of one change handed wrongly to the planner:\n%s", code, out)
	}
}

func TestAChoiceTheModelFailsIsAnUnansweredAction(t *testing.T) {
	cases, err := bakeoff.Load(bakeoff.Files)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(cases[:3])
	few := filepath.Join(t.TempDir(), "cases.json")
	if err := os.WriteFile(few, data, 0o600); err != nil {
		t.Fatal(err)
	}
	model := newStandIn(t, 0, asLabelled(t))
	model.refuses = "group"
	code, out := runBakeoff(t, "--endpoint", model.server.URL, "--key-file", keyFile(t), "--cases", few)
	if code != 1 || !strings.Contains(out, "right action: 0 of 3") || !strings.Contains(out, "right action unanswered: 3, each a wrong action") ||
		!strings.Contains(out, "got the model: provider_error: 500") || !strings.Contains(out, "right line: 3 of 3") {
		t.Fatalf("a model that fails the choice: exit %d, want 1 with every action unanswered, the model's fault named, and every line right:\n%s", code, out)
	}
}

func TestASlowModelMissesTheTimeFloor(t *testing.T) {
	cases, err := bakeoff.Load(bakeoff.Files)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(cases[:3])
	few := filepath.Join(t.TempDir(), "cases.json")
	if err := os.WriteFile(few, data, 0o600); err != nil {
		t.Fatal(err)
	}
	model := newStandIn(t, 520*time.Millisecond, asLabelled(t))
	code, out := runBakeoff(t, "--endpoint", model.server.URL, "--key-file", keyFile(t), "--cases", few)
	if code != 1 || !strings.Contains(out, "right line in under 500 ms: 0 of 3") || !strings.Contains(out, "right line unanswered: 3, each a wrong line") {
		t.Fatalf("a model slower than 500 ms: exit %d, want 1 with none in time and all three cut off at the server's 500 ms:\n%s", code, out)
	}
}

func TestNoKeyMeasuresNothing(t *testing.T) {
	model := newStandIn(t, 0, asLabelled(t))
	for _, args := range [][]string{{"--endpoint", model.server.URL}, {"--endpoint", model.server.URL, "--key-file", keyFile(t), "--moved"}} {
		code, out := runBakeoff(t, args...)
		if code != 2 || !strings.Contains(out, "--key-file") || model.calls.Load() != 0 {
			t.Fatalf("%v: exit %d after %d calls, want 2 and no call:\n%s", args, code, model.calls.Load(), out)
		}
	}
}
