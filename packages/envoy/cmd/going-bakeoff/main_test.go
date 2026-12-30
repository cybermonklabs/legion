package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/bakeoff"
	"github.com/sjawhar/envoy/going/question"
)

type standIn struct {
	server *httptest.Server
	calls  atomic.Int64
	bearer atomic.Value
}

func newStandIn(t *testing.T, delay time.Duration, answer func(c bakeoff.Case, id string) agentloop.Decision) *standIn {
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
		c, known := byWords[words]
		if !known {
			c = bakeoff.Case{Words: words, Action: bakeoff.ActionNone, Asks: new(bool)}
		}
		answers := map[string]agentloop.Decision{}
		for id := range asked.Questions {
			answers[id] = answer(c, id)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"model": "jev-latest", "answers": answers,
			"usage": map[string]int{"input_tokens": 1, "output_tokens": 1}})
	}))
	t.Cleanup(s.server.Close)
	return s
}

func asLabelled(c bakeoff.Case, id string) agentloop.Decision {
	writes := map[string]string{bakeoff.WritesNone: question.WritesNothing, bakeoff.WritesCreate: question.WritesNewIssue,
		bakeoff.WritesChange: question.WritesOther}[c.Writes()]
	switch id {
	case question.WritesID:
		return agentloop.Decision{Type: "choice", Choice: writes, Confidence: 1}
	case question.InstructsID:
		return yesNo(writes != question.WritesNothing)
	case question.AsksID:
		return yesNo(*c.Asks)
	}
	return agentloop.Decision{Type: "noul", Confidence: 1}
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

func TestARunOfRightAnswersMeetsTheFloorsAndKeepsEveryAnswer(t *testing.T) {
	model := newStandIn(t, 0, asLabelled)
	saved := filepath.Join(t.TempDir(), "answers.json")
	code, out := runBakeoff(t, "--endpoint", model.server.URL, "--key-file", keyFile(t), "--out", saved)
	if code != 0 || !strings.Contains(out, "RESULT: meets") {
		t.Fatalf("exit %d, want 0 with the floors met:\n%s", code, out)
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
}

func TestTheSameAnswersAgainstTenChangedLabelsReadUnderTheFloor(t *testing.T) {
	model := newStandIn(t, 0, asLabelled)
	dir := t.TempDir()
	saved := filepath.Join(dir, "answers.json")
	if code, out := runBakeoff(t, "--endpoint", model.server.URL, "--key-file", keyFile(t), "--out", saved); code != 0 {
		t.Fatalf("the measured run: exit %d\n%s", code, out)
	}
	cases, err := bakeoff.Load(bakeoff.Files)
	if err != nil {
		t.Fatal(err)
	}
	changed := 0
	for i := range cases {
		if changed < 10 && cases[i].Action == bakeoff.ActionNone {
			cases[i].Action = "dispatch_comment"
			changed++
		}
	}
	data, _ := json.Marshal(cases)
	changedPath := filepath.Join(dir, "cases.json")
	if err := os.WriteFile(changedPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	calls := model.calls.Load()
	code, out := runBakeoff(t, "--score", saved, "--cases", changedPath)
	if code != 1 || !strings.Contains(out, "right kind of write and line: 120 of 130 (92.3%)") {
		t.Fatalf("scored against ten changed labels: exit %d, want 1 and 120 of 130 right:\n%s", code, out)
	}
	if model.calls.Load() != calls {
		t.Errorf("--score called the model")
	}
}

func TestAModelThatReadsAllWordsAsAQuestionMissesTheLineFloor(t *testing.T) {
	model := newStandIn(t, 0, func(c bakeoff.Case, id string) agentloop.Decision {
		if id == question.AsksID {
			return yesNo(true)
		}
		return asLabelled(c, id)
	})
	code, out := runBakeoff(t, "--endpoint", model.server.URL, "--key-file", keyFile(t))
	if code != 1 || !strings.Contains(out, "right line on top: 105 of 130") {
		t.Fatalf("every words read as a question: exit %d, want 1 with 105 lines right:\n%s", code, out)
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
	model := newStandIn(t, 520*time.Millisecond, asLabelled)
	code, out := runBakeoff(t, "--endpoint", model.server.URL, "--key-file", keyFile(t), "--cases", few)
	if code != 1 || !strings.Contains(out, "in under 500 ms: 0 of 3") || !strings.Contains(out, "unanswered: 3, floor 0") {
		t.Fatalf("a model slower than 500 ms: exit %d, want 1 with none in time and all three cut off at the server's 500 ms:\n%s", code, out)
	}
}

func TestNoKeyMeasuresNothing(t *testing.T) {
	model := newStandIn(t, 0, asLabelled)
	code, out := runBakeoff(t, "--endpoint", model.server.URL)
	if code != 2 || !strings.Contains(out, "--key-file") || model.calls.Load() != 0 {
		t.Fatalf("no key: exit %d after %d calls, want 2 and no call:\n%s", code, model.calls.Load(), out)
	}
}
