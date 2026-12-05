package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agent/agenttest"
	"github.com/sjawhar/envoy/going/agentwire"
)

// issuesOf is a JSON list of issues of exactly size bytes, as GET /api/v1/issues answers a
// project's, and how many issues it lists: the last issue's title fills the list to its size.
func issuesOf(size int) ([]byte, int) {
	list := []byte("[")
	issues := 1
	for {
		row := fmt.Sprintf(`{"key":"ACME-%d","status":"todo","title":"Issue %d of the list"},`, issues, issues)
		if len(list)+len(row)+100 > size {
			break
		}
		list = append(list, row...)
		issues++
	}
	list = fmt.Appendf(list, `{"key":"ACME-%d","status":"todo","title":"`, issues)
	list = append(list, bytes.Repeat([]byte("x"), size-len(list)-len(`"}]`))...)
	return append(list, `"}]`...), issues
}

// readOnce works one turn of a run whose model reads ACME's issues once with call_tool, a read the
// server answers with answer, and then answers in prose; it answers the server, the fake model and
// the worker, whose turn ended done.
func readOnce(t *testing.T, answer agentwire.CallAnswer) (*fakeServer, *agenttest.Model, *worker) {
	t.Helper()
	read := agenttest.Reply{Calls: []agenttest.Call{{Name: toolCallTool, Arguments: map[string]any{
		"tool": "dispatch_issues", "arguments": map[string]any{"project": "ACME"},
	}}}}
	fake := agenttest.New(t, scriptedChecks(t, verdict(blockClaimPasses), read, agenttest.Reply{Text: "ACME lists its issues."}))
	server, client := newFakeServer(t, func(call agentwire.CallRequest) agentwire.CallAnswer {
		if call.Kind == agentwire.KindRoute {
			return answer
		}
		return answeredLine(agentwire.LineAsk)(call)
	})
	a := &agent{client: client, config: Config{Model: fake.Model()}, held: map[string]*worker{}, claimed: make(chan struct{}, 1), exit: make(chan struct{})}
	run := &agentwire.ClaimedRun{ID: "run-1", Words: "list ACME's issues", Level: "fast", Mode: "ask", LeaseToken: "lease-1"}
	w := newWorker(t.Context(), a, run, func() {})
	w.work()
	if end, _ := server.end(t); end.State != agentwire.StateDone {
		t.Fatalf("the run ended %s with %q, want done", end.State, end.Reason)
	}
	return server, fake, w
}

// savedRead is the run's one saved tool step, as the server took it.
func (s *fakeServer) savedRead(t *testing.T) agentwire.StepRequest {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	var tools []agentwire.StepRequest
	for _, step := range s.steps {
		if step.Kind == agentwire.StepTool {
			tools = append(tools, step)
		}
	}
	if len(tools) != 1 {
		t.Fatalf("the run saved %d tool steps, want its one read", len(tools))
	}
	return tools[0]
}

// savedBytes is the bytes of the bodies and the whole answers of every step the server took.
func (s *fakeServer) savedBytes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	saved := 0
	for _, step := range s.steps {
		saved += len(step.Body) + len(step.Whole)
	}
	return saved
}

// savedMembers is the members of body, a saved step's JSON object, by name.
func savedMembers(t *testing.T, body json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	var members map[string]json.RawMessage
	if err := json.Unmarshal(body, &members); err != nil {
		t.Fatalf("the saved step %.300s reads %v", body, err)
	}
	return members
}

// drawnCount draws a metric block that counts the rows of saved, the result of the saved step
// numbered step.
func drawnCount(t *testing.T, step int, saved SavedResult) (string, error) {
	t.Helper()
	block, err := going.ParseRunBlock(json.RawMessage(fmt.Sprintf(
		`{"kind":"metric","title":"Issues","steps":[{"step":%d,"call":%d}],"chain":[{"op":"count"}],"field":"count"}`, step, saved.Call)))
	if err != nil {
		t.Fatal(err)
	}
	result := going.Result{Step: step, Call: saved.Call, Tool: saved.Tool, Arguments: saved.Arguments, Status: saved.Status, Body: saved.Body}
	drawn, err := block.Draw([]going.Result{result})
	if err != nil {
		return "", err
	}
	rows, err := json.Marshal(drawn.Rows)
	return string(rows), err
}

// TestAReadPastTheModelsBoundIsSavedWholeForItsBlock: a read whose answer passes
// modelResultLimit and that the server did not cut, of 40 KiB and of agentwire.CallBodyLimit
// bytes. The model is told the answer's first bytes with the note that names the rest, and no
// model call of the run is given the rest. The step is saved with the whole answer beside what the
// model was told, its request within the step's limit, and a block over the saved step counts every
// issue the answer lists. The run's history keeps the step as the model was told it, without the
// whole answer, so the history's bound does not count it. The same step with its whole answer
// taken out, as a step that keeps none is saved, reads as the first bytes alone.
func TestAReadPastTheModelsBoundIsSavedWholeForItsBlock(t *testing.T) {
	t.Parallel()
	for _, size := range []int{40 << 10, agentwire.CallBodyLimit} {
		t.Run(fmt.Sprintf("an answer of %d bytes", size), func(t *testing.T) {
			t.Parallel()
			list, issues := issuesOf(size)
			server, fake, w := readOnce(t, agentwire.CallAnswer{Status: http.StatusOK, Body: list})

			requests := stepRequests(fake)
			if len(requests) != 2 {
				t.Fatalf("the run made %d model calls, want 2: the read and the answer", len(requests))
			}
			if told := strings.Join(requests[1].ToolResults(), "\n"); !strings.Contains(told, fmt.Sprintf(shortenedNote, size, modelResultLimit)) {
				t.Errorf("the model is told of the read %.300q…, want its first %d bytes and the note that names its %d", told, modelResultLimit, size)
			}
			last := fmt.Sprintf(`"ACME-%d"`, issues)
			for index, request := range fake.Requests() {
				if strings.Contains(request.Text(), last) {
					t.Errorf("model call %d is given the read's last issue %s, which lies past the first %d bytes", index+1, last, modelResultLimit)
				}
			}

			saved := server.savedRead(t)
			var body toolBody
			if err := json.Unmarshal(saved.Body, &body); err != nil {
				t.Fatalf("the step was saved as %.300s, which reads %v", saved.Body, err)
			}
			if len(saved.Whole) == 0 {
				t.Errorf("the step was saved as %.300s with no whole answer beside it, want it with the whole answer", saved.Body)
			}
			if held := savedMembers(t, saved.Body); held["whole"] != nil {
				t.Errorf("the step's body %.300s holds the whole answer, which goes beside it", saved.Body)
			}
			result, err := ReadWholeResult(saved.Body, saved.Whole)
			if err != nil {
				t.Fatal(err)
			}
			if result.Shortened || result.Cut || result.Tool != "dispatch_issues" {
				t.Errorf("the saved step reads as %s, shortened %t, cut %t, want dispatch_issues whole", result.Tool, result.Shortened, result.Cut)
			}
			if rows, err := drawnCount(t, saved.Step, result); err != nil || rows != fmt.Sprintf(`[{"count":%d}]`, issues) {
				t.Errorf("a block over the saved step counts %s (%v), want each of the %d issues", rows, err, issues)
			}

			at := slices.IndexFunc(w.history, func(step agentwire.SavedStep) bool { return step.Step == saved.Step })
			if at < 0 {
				t.Fatalf("the run's history holds no step %d", saved.Step)
			}
			var kept toolBody
			if err := json.Unmarshal(w.history[at].Body, &kept); err != nil || savedMembers(t, w.history[at].Body)["whole"] != nil || kept.Result != body.Result {
				t.Errorf("the run's history keeps the step as %.300s (%v), want it as the model was told it, without the whole answer", w.history[at].Body, err)
			}
			if history, sent := wholeBytes(w.history), server.savedBytes(); history > sent-len(saved.Whole) {
				t.Errorf("the run's history holds %d bytes of the %d the server took, want none of the whole answer's %d", history, sent, len(saved.Whole))
			}

			// The server's read of the step with no whole answer beside it, as of a step that
			// keeps none.
			result, err = ReadWholeResult(saved.Body, nil)
			if err != nil || !result.Shortened || len(result.Body) > modelResultLimit {
				t.Fatalf("the step without the whole answer reads as %d bytes, shortened %t (%v), want the first bytes alone", len(result.Body), result.Shortened, err)
			}
		})
	}
}

// TestAReadTheStepKeepsNoWholeAnswerOfIsSavedAsTheModelWasToldIt: a read past modelResultLimit whose
// whole answer no block could be drawn from, or that the step cannot carry, is saved as the model
// was told it, with no whole answer: an answer the server cut at agentwire.CallBodyLimit, which reads
// back cut; one that is no JSON; and one whose step, with the whole answer, would pass the step's
// size limit, as 1 MiB of "<" does once each is written \u003c, which is saved without it.
func TestAReadTheStepKeepsNoWholeAnswerOfIsSavedAsTheModelWasToldIt(t *testing.T) {
	t.Parallel()
	cut, _ := issuesOf(agentwire.CallBodyLimit)
	escaped := []byte(`["` + strings.Repeat("<", agentwire.CallBodyLimit-4) + `"]`)
	for _, row := range []struct {
		name   string
		answer agentwire.CallAnswer
	}{
		{name: "an answer the server cut", answer: agentwire.CallAnswer{Status: http.StatusOK, Body: cut, Cut: true}},
		{name: "an answer that is no JSON", answer: agentwire.CallAnswer{Status: http.StatusOK, Body: bytes.Repeat([]byte("a line of text\n"), 4<<10)}},
		{name: "an answer whose whole would pass the step's limit", answer: agentwire.CallAnswer{Status: http.StatusOK, Body: escaped}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server, _, _ := readOnce(t, row.answer)
			saved := server.savedRead(t)
			if saved.Whole != nil || savedMembers(t, saved.Body)["whole"] != nil {
				t.Fatalf("the step was saved as %.300s with %d bytes beside it, want it with no whole answer", saved.Body, len(saved.Whole))
			}
			result, err := ReadSavedResult(saved.Body)
			if err != nil || !result.Shortened || result.Cut != row.answer.Cut || len(result.Body) > modelResultLimit {
				t.Errorf("the saved step reads as %d bytes, shortened %t and cut %t (%v), want the first bytes the model was given, cut %t",
					len(result.Body), result.Shortened, result.Cut, err, row.answer.Cut)
			}
		})
	}
}

// TestACutReadsRefusalNamesANarrowerReadOfItsTool: the read a block's refusal of an answer the
// server cut names in its place is the same tool, filtered by the arguments of its spec that
// filter what it answers and in pages by those that page it, each by its name; a tool that takes
// neither, or one Dispatch has no spec of, is named a narrower read in general words.
func TestACutReadsRefusalNamesANarrowerReadOfItsTool(t *testing.T) {
	t.Parallel()
	for tool, want := range map[string]string{
		"dispatch_issues":               "dispatch_issues filtered by status, parent, label, priority, updated_since or route_status, or in pages with limit and offset",
		"dispatch_count_related_checks": "dispatch_count_related_checks filtered by project, source_kind, from or to",
		"dispatch_list_my_answers":      "dispatch_list_my_answers in pages with limit and offset",
		"dispatch_whoami":               narrowerReadless,
		toolWebRead:                     narrowerReadless,
	} {
		if got := NarrowerRead(tool); got != want {
			t.Errorf("a cut answer of %s names the narrower read %q, want %q", tool, got, want)
		}
	}
}
