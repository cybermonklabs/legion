package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

// rewriteWith is alice's Rewrite of the ask id with the instructions body, answered as POST
// /asks/{id}/instructed-rewrites answers it; rewriteWithout is her Rewrite with none, as POST
// /asks/{id}/rewrites answers it.
func (rig *rewriteRig) rewriteWith(id string, body any) *httptest.ResponseRecorder {
	rig.t.Helper()
	return dispatchRequest(rig.t, rig.handler, http.MethodPost, "/api/v1/asks/"+id+"/instructed-rewrites", body, "alice")
}

func (rig *rewriteRig) rewriteWithout(id string) *httptest.ResponseRecorder {
	rig.t.Helper()
	return dispatchRequest(rig.t, rig.handler, http.MethodPost, "/api/v1/asks/"+id+"/rewrites", nil, "alice")
}

// rawDispatchRequest sends the body as written, including malformed JSON.
func rawDispatchRequest(method, target, body, login string) *http.Request {
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", login)
	return request
}

// rewriteUnsized is alice's instructed Rewrite of the ask id at version (v1 or v2) with an empty
// body that declares no length, as a body sent chunked does (ContentLength -1).
func (rig *rewriteRig) rewriteUnsized(id, version string) *httptest.ResponseRecorder {
	rig.t.Helper()
	request := rawDispatchRequest(http.MethodPost, "/api/"+version+"/asks/"+id+"/instructed-rewrites", "", "alice")
	request.Body = io.NopCloser(strings.NewReader(""))
	request.ContentLength = -1
	request.TransferEncoding = []string{"chunked"}
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, request)
	return response
}

// instructionsOf is what the ask id's ask_rewrites row holds as its run's instructions, nil for
// none.
func (rig *rewriteRig) instructionsOf(id string) *string {
	rig.t.Helper()
	var instructions *string
	if err := rig.database.Pool.QueryRow(context.Background(), `select instructions from ask_rewrites where ask_id = $1::uuid`, id).Scan(&instructions); err != nil {
		rig.t.Fatalf("read ask %s's run's instructions: %v", id, err)
	}
	return instructions
}

// instructionsBlock is the block the model's input holds a run's instructions in.
func instructionsBlock(instructions string) string {
	return "<reader_instructions>\n" + instructions + "\n</reader_instructions>"
}

// A Rewrite's instructions hold at most 2,000 characters, counted as code points once the white
// space at both ends is trimmed: 2,001 are refused before any run starts, and 2,000 start one,
// which keeps them trimmed. A Rewrite with no instructions, and an instructed one with no body,
// with an empty body of unknown length (sent chunked) at /api/v1 and /api/v2, with `{}` and with
// white space alone, each start a run with none.
func TestInstructionsOverTheirBoundAreRefused(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, []string{"steer"}, modeltest.Rule{Contains: "<reader_instructions>", Reply: modeltest.Reply{Text: keptAgainst(t)}})
	id := rig.ask(rewriteQuestion)
	// Code points of two and four bytes, so a bound counted in bytes or UTF-16 units refuses 2,000.
	over := " " + strings.Repeat("é", 1_000) + strings.Repeat("😀", 1_001) + "\n"
	refused := rig.rewriteWith(id, map[string]any{"instructions": over})
	if refused.Code != http.StatusBadRequest {
		t.Fatalf("2,001 characters: %d %s, want 400", refused.Code, refused.Body.String())
	}
	wantCode(t, refused, "REWRITE_INSTRUCTIONS_TOO_LONG")
	if runs := countRows(t, rig.database, `select count(*) from ask_rewrites where ask_id = $1::uuid`, id); runs != 0 {
		t.Fatalf("%d runs after the refused Rewrite, want none", runs)
	}

	inside := strings.Repeat("é", 1_000) + strings.Repeat("😀", 1_000)
	started := rig.rewriteWith(id, map[string]any{"instructions": "  " + inside + "  "})
	if started.Code != http.StatusAccepted {
		t.Fatalf("2,000 characters: %d %s, want 202", started.Code, started.Body.String())
	}
	if answer := decodeBody[askRewriteAnswer](t, started); !answer.Started || answer.Rewrite.Instructions != inside {
		t.Fatalf("2,000 characters answered started %v with %d bytes of instructions, want a run started with the %d trimmed",
			answer.Started, len(answer.Rewrite.Instructions), len(inside))
	}
	rig.waitRewrite(id, model.RewriteRewritten)
	if got := rig.instructionsOf(id); got == nil || *got != inside {
		t.Fatalf("the run of 2,000 characters keeps instructions %v, want them trimmed", got)
	}

	for _, request := range []struct {
		name string
		send func(id string) *httptest.ResponseRecorder
	}{
		{"a Rewrite with no instructions", rig.rewriteWithout},
		{"an instructed Rewrite with no body", func(id string) *httptest.ResponseRecorder { return rig.rewriteWith(id, nil) }},
		{"an instructed Rewrite with an empty body of unknown length at /api/v1", func(id string) *httptest.ResponseRecorder {
			return rig.rewriteUnsized(id, "v1")
		}},
		{"an instructed Rewrite with an empty body of unknown length at /api/v2", func(id string) *httptest.ResponseRecorder {
			return rig.rewriteUnsized(id, "v2")
		}},
		{"`{}`", func(id string) *httptest.ResponseRecorder { return rig.rewriteWith(id, map[string]any{}) }},
		{"white space alone", func(id string) *httptest.ResponseRecorder {
			return rig.rewriteWith(id, map[string]any{"instructions": " \n\t "})
		}},
	} {
		asked := rig.ask(rewriteQuestion)
		response := request.send(asked)
		if response.Code != http.StatusAccepted {
			t.Fatalf("%s: %d %s, want 202", request.name, response.Code, response.Body.String())
		}
		if answer := decodeBody[askRewriteAnswer](t, response); !answer.Started || answer.Rewrite.Instructions != "" {
			t.Fatalf("%s answered %+v, want a run started with no instructions", request.name, answer)
		}
		rig.waitRewrite(asked, model.RewriteRewritten)
		if got := rig.instructionsOf(asked); got != nil {
			t.Fatalf("%s: the run keeps instructions %q, want none", request.name, *got)
		}
	}
	for _, request := range rig.rewriteRequests() {
		if strings.Count(request.Text, "<reader_instructions>") > 1 {
			t.Fatalf("a rewrite request holds more than one instructions block:\n%s", request.Text)
		}
	}
	if with := countContaining(rig.rewriteRequests(), "<reader_instructions>"); with != 1 {
		t.Fatalf("%d rewrite requests hold an instructions block, want the one run that had instructions", with)
	}
}

// POST /asks/{id}/rewrites takes no body. An empty one and one of white space alone are the
// Rewrite with no instructions; a body that holds anything else, `{}` among them, since no page of
// any release sends one, is refused before the ask is read, naming what it holds and, where it
// holds instructions, the route they go to. A refused request starts no run and asks no model.
func TestARewriteTakesNoBody(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, []string{"steer"})
	for _, row := range []struct {
		name, body string
		names      []string
	}{
		{"instructions", `{"instructions":"x"}`, []string{`"instructions"`, "POST /asks/{id}/instructed-rewrites"}},
		{"a member it does not know", `{"foo":1}`, []string{`"foo"`}},
		{"an object of no member", `{}`, []string{"an empty JSON object"}},
		{"no JSON object", `"Make it shorter."`, []string{"a JSON string"}},
	} {
		id := rig.ask(rewriteQuestion)
		refused := httptest.NewRecorder()
		rig.handler.ServeHTTP(refused, rawDispatchRequest(http.MethodPost, "/api/v1/asks/"+id+"/rewrites", row.body, "alice"))
		code, text := refusalOf(t, refused)
		for _, name := range row.names {
			if refused.Code != http.StatusBadRequest || code != "INVALID_JSON" || !strings.Contains(text, name) {
				t.Errorf("%s: answered %d %s %q, want 400 INVALID_JSON naming %s", row.name, refused.Code, code, text, name)
			}
		}
		if runs := countRows(t, rig.database, `select count(*) from ask_rewrites where ask_id = $1::uuid`, id); runs != 0 {
			t.Errorf("%s: %d runs after the refused Rewrite, want none", row.name, runs)
		}
	}
	if asked := len(rig.rewriteRequests()); asked != 0 {
		t.Fatalf("the refused Rewrites asked the model %d times, want none", asked)
	}

	for _, row := range []struct{ name, body string }{{"an empty body", ""}, {"white space alone", " \n\t "}} {
		id := rig.ask(rewriteQuestion)
		started := httptest.NewRecorder()
		rig.handler.ServeHTTP(started, rawDispatchRequest(http.MethodPost, "/api/v2/asks/"+id+"/rewrites", row.body, "alice"))
		if started.Code != http.StatusAccepted {
			t.Fatalf("%s: %d %s, want 202", row.name, started.Code, started.Body.String())
		}
		if answer := decodeBody[askRewriteAnswer](t, started); !answer.Started || answer.Rewrite.Instructions != "" {
			t.Fatalf("%s answered %+v, want a run started with no instructions", row.name, answer)
		}
		rig.waitRewrite(id, model.RewriteRewritten)
	}
}

// POST /asks/{id}/instructed-rewrites refuses a body whose instructions it cannot read, before the
// ask is read, at /api/v1 and /api/v2 alike: one that holds a member the route does not declare,
// named, such as a misspelled "instruction", and instructions of null. Each would otherwise be a
// Rewrite with no instructions, answered 202, of words no run read. No run starts and no model is
// asked.
func TestAnInstructedRewriteBodyItCannotReadIsRefused(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, []string{"steer"})
	for _, row := range []struct {
		name, version string
		body          map[string]any
		names         string
	}{
		{"a misspelled member", "v1", map[string]any{"instruction": "Make it shorter."}, `"instruction"`},
		{"a member beside the instructions", "v2", map[string]any{"instructions": "Make it shorter.", "tone": "warm"}, `"tone"`},
		{"instructions of null", "v1", map[string]any{"instructions": nil}, "instructions are null"},
		{"instructions of null", "v2", map[string]any{"instructions": nil}, "instructions are null"},
	} {
		id := rig.ask(rewriteQuestion)
		refused := dispatchRequest(t, rig.handler, http.MethodPost, "/api/"+row.version+"/asks/"+id+"/instructed-rewrites", row.body, "alice")
		if code, text := refusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "INVALID_JSON" || !strings.Contains(text, row.names) {
			t.Errorf("%s at %s: answered %d %s %q, want 400 INVALID_JSON naming %s", row.name, row.version, refused.Code, code, text, row.names)
		}
		if runs := countRows(t, rig.database, `select count(*) from ask_rewrites where ask_id = $1::uuid`, id); runs != 0 {
			t.Errorf("%s at %s: %d runs after the refused Rewrite, want none", row.name, row.version, runs)
		}
	}
	if asked := len(rig.rewriteRequests()); asked != 0 {
		t.Fatalf("the refused Rewrites asked the model %d times, want none", asked)
	}
}

// A person who cannot read an ask's private project is answered of it exactly as of an ask that
// does not exist (INFRA-6168), whatever body a Rewrite request sends: a body either route refuses
// gets one answer, status and body, for both, so the refusal tells no one the private ask is there,
// and a body each route takes gets the 404 of an id no ask has. The project's owner then has the
// ask rewritten, so the hidden ask is one that is there to be told apart from the missing one.
func TestARewriteOfAnAskTheCallerCannotReadAnswersAsAMissingAsk(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, []string{"steer"})
	hidden := rig.ask(rewriteQuestion)
	const missing = "00000000-0000-4000-8000-000000000001"
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update projects set owner = 'alice', visibility = 'private' where key = (select project_key from issues where key = $1)`,
		rig.issue); err != nil {
		t.Fatalf("make the ask's project private: %v", err)
	}
	over, err := json.Marshal(map[string]string{"instructions": strings.Repeat("a", 2_001)})
	if err != nil {
		t.Fatalf("encode instructions over their bound: %v", err)
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, row := range []struct {
			name, route, body string
			status            int
		}{
			{"a plain Rewrite with a body", "rewrites", `{"foo":1}`, http.StatusBadRequest},
			{"an instructed Rewrite with a member it does not declare", "instructed-rewrites", `{"instruction":"x"}`, http.StatusBadRequest},
			{"an instructed Rewrite of instructions over their bound", "instructed-rewrites", string(over), http.StatusBadRequest},
			{"a plain Rewrite", "rewrites", "", http.StatusNotFound},
			{"an instructed Rewrite", "instructed-rewrites", `{"instructions":"Make it shorter."}`, http.StatusNotFound},
		} {
			answer := func(id string) *httptest.ResponseRecorder {
				response := httptest.NewRecorder()
				rig.handler.ServeHTTP(response, rawDispatchRequest(http.MethodPost, version+"/asks/"+id+"/"+row.route, row.body, "bob"))
				return response
			}
			absent, private := answer(missing), answer(hidden)
			if want := strings.ReplaceAll(absent.Body.String(), missing, hidden); absent.Code != row.status ||
				private.Code != absent.Code || private.Body.String() != want {
				t.Errorf("%s, %s: an ask in a private project bob cannot read answers %d %s, and an ask that does not exist %d %s, want one answer, %d",
					version, row.name, private.Code, private.Body.String(), absent.Code, absent.Body.String(), row.status)
			}
		}
	}
	if runs := countRows(t, rig.database, `select count(*) from ask_rewrites where ask_id = $1::uuid`, hidden); runs != 0 {
		t.Fatalf("bob's requests left %d runs of the hidden ask, want none", runs)
	}
	if owner := rig.rewriteWithout(hidden); owner.Code != http.StatusAccepted {
		t.Fatalf("the project's owner's Rewrite of the hidden ask: %d %s, want 202", owner.Code, owner.Body.String())
	}
	rig.waitRewrite(hidden, model.RewriteRewritten)
}

// POST /asks/{id}/rewrites takes no body, so neither document declares one for it, and a client
// generated from either sends none; POST /asks/{id}/instructed-rewrites declares its body, which
// it does not require, since no body is a Rewrite with no instructions.
func TestTheDocumentsDeclareABodyForTheInstructedRewriteAlone(t *testing.T) {
	t.Parallel()
	eachOpenAPIVersion(t, func(t *testing.T, version apiVersion) {
		var document struct {
			Paths map[string]map[string]json.RawMessage `json:"paths"`
		}
		if err := json.Unmarshal(renderOpenAPI(t, version), &document); err != nil {
			t.Fatalf("read the /api/v%d document: %v", version, err)
		}
		bodyOf := func(route string) (declared, required bool) {
			t.Helper()
			post, ok := document.Paths[fmt.Sprintf("/api/v%d%s", version, route)]["post"]
			if !ok {
				t.Fatalf("the /api/v%d document describes no POST %s", version, route)
			}
			var operation struct {
				RequestBody *struct {
					Required bool `json:"required"`
				} `json:"requestBody"`
			}
			if err := json.Unmarshal(post, &operation); err != nil {
				t.Fatalf("read POST %s: %v", route, err)
			}
			return operation.RequestBody != nil, operation.RequestBody != nil && operation.RequestBody.Required
		}
		if declared, _ := bodyOf("/asks/{id}/rewrites"); declared {
			t.Errorf("the /api/v%d document declares a request body for POST /asks/{id}/rewrites, which takes none", version)
		}
		if declared, required := bodyOf("/asks/{id}/instructed-rewrites"); !declared || required {
			t.Errorf("the /api/v%d document declares POST /asks/{id}/instructed-rewrites's body %v and required %v, want declared and not required",
				version, declared, required)
		}
	})
}

// countContaining is how many of requests hold text.
func countContaining(requests []modeltest.Request, text string) int {
	count := 0
	for _, request := range requests {
		if strings.Contains(request.Text, text) {
			count++
		}
	}
	return count
}

// A run's instructions go to both of its model calls, its first rewrite and the refine that read
// the asking session's answer; each applied rewrite's ask.edited holds them as its reason, the
// run's row and every ask read hold them, and the next run of the ask, given none, starts with
// none.
func TestARewriteCarriesItsInstructions(t *testing.T) {
	t.Parallel()
	const instructions = "Make it shorter, and keep the term node."
	rig := newRewriteRig(t, []string{"btw", "aside", "steer"},
		modeltest.Rule{Contains: "<writer_answer>", Reply: modeltest.Reply{Text: withKept(t, refineRule(t).Reply.Text)}},
		modeltest.Rule{Contains: "<reader_instructions>", Reply: modeltest.Reply{Text: keptAgainst(t)}})
	id := rig.ask(rewriteQuestion)
	response := rig.rewriteWith(id, map[string]any{"instructions": "\n" + instructions + "  "})
	if response.Code != http.StatusAccepted {
		t.Fatalf("the Rewrite with instructions: %d %s, want 202", response.Code, response.Body.String())
	}
	if answer := decodeBody[askRewriteAnswer](t, response); answer.Rewrite.Instructions != instructions {
		t.Fatalf("the Rewrite answered %+v, want its instructions", answer.Rewrite)
	}
	rig.waitRewrite(id, model.RewriteRewritten)
	rig.answerSideQuestion(rig.sideQuestionOf(id), agentAnswer)
	pollUntil(t, 20*time.Second, "the refine's ask.edited", func() bool { return len(rig.edits(id)) == 2 })

	requests := rig.rewriteRequests()
	if len(requests) != 2 || !strings.Contains(requests[1].Text, "<writer_answer>") {
		t.Fatalf("the stand-in got %d rewrite requests, want the first rewrite and the refine", len(requests))
	}
	for i, request := range requests {
		if strings.Count(request.Text, instructionsBlock(instructions)) != 1 {
			t.Errorf("rewrite request %d holds the instructions block %d times, want once:\n%s",
				i, strings.Count(request.Text, instructionsBlock(instructions)), request.Text)
		}
	}
	for i, edit := range rig.edits(id) {
		if edit.Rewrite == nil || edit.Rewrite.Reason != instructions {
			t.Errorf("ask.edited %d's rewrite is %+v, want the instructions as its reason", i, edit.Rewrite)
		}
	}
	if got := rig.instructionsOf(id); got == nil || *got != instructions {
		t.Fatalf("the run's row keeps instructions %v, want %q", got, instructions)
	}
	if read := rewriteOf(t, rig.handler, "/api/v1/asks/"+id, "alice", id); read == nil || read.State != model.RewriteRewritten ||
		read.Instructions != instructions || read.Reason != "" {
		t.Fatalf("the ask's read carries rewrite %+v, want rewritten with the instructions and no reason", read)
	}

	// The next run, given no instructions, starts with none: its row's column is reset when it
	// starts, its request holds no block, and its ask.edited no reason.
	next := rig.rewrite(id)
	if !next.Started || next.Rewrite.Instructions != "" {
		t.Fatalf("the next Rewrite answered %+v, want a run started with no instructions", next)
	}
	if got := rig.instructionsOf(id); got != nil {
		t.Fatalf("the next run starts with the instructions %q of the run before, want none", *got)
	}
	pollUntil(t, 20*time.Second, "the next run's ask.edited", func() bool { return len(rig.edits(id)) == 3 })
	if edit := rig.edits(id)[2]; edit.Rewrite == nil || edit.Rewrite.Reason != "" {
		t.Fatalf("the next run's ask.edited rewrite is %+v, want no reason", edit.Rewrite)
	}
	if requests := rig.rewriteRequests(); len(requests) != 3 || strings.Contains(requests[2].Text, "<reader_instructions>") {
		t.Fatalf("the stand-in got %d rewrite requests, want a third with no instructions block", len(requests))
	}
	if read := rewriteOf(t, rig.handler, "/api/v1/asks/"+id, "alice", id); read == nil || read.Instructions != "" {
		t.Fatalf("the ask's read after the next run carries rewrite %+v, want no instructions", read)
	}
}

// A run whose instructions ask for what a rewrite does not change fails with that rule's sentence
// first, then the reason Preserve gives, and the ask stays as it was; its failed rewrite holds the
// instructions, which the card reopens its box with. A run with no instructions that breaks the
// same rule keeps today's reason, Preserve's alone.
func TestAnInstructionToBreakWhatARewriteKeepsFailsWithThatRule(t *testing.T) {
	t.Parallel()
	const instructions = "Call the first option Ship now."
	relabel := rewriteJSON(t, rewriteBody, false,
		option("Ship now", "Release it today, with the failing test."), option("Do not file", "Wait until the test passes."))
	rig := newRewriteRig(t, []string{"steer"},
		modeltest.Rule{Contains: "<reader_instructions>", Reply: modeltest.Reply{Text: withKept(t, relabel)}},
		modeltest.Rule{Contains: rewriteMarker, Reply: modeltest.Reply{Text: relabel}})

	plain := rig.ask(rewriteQuestion)
	rig.rewrite(plain)
	today := rig.waitRewrite(plain, model.RewriteFailed)
	if today == "" || strings.HasPrefix(today, reviewer.KeepOptionLabels.Sentence()) {
		t.Fatalf("the run with no instructions failed with %q, want Preserve's reason alone", today)
	}

	instructed := rig.ask(rewriteQuestion)
	if response := rig.rewriteWith(instructed, map[string]any{"instructions": instructions}); response.Code != http.StatusAccepted {
		t.Fatalf("the Rewrite with instructions: %d %s, want 202", response.Code, response.Body.String())
	}
	reason := rig.waitRewrite(instructed, model.RewriteFailed)
	told := (&reviewer.NotApplied{Rule: reviewer.KeepOptionLabels, Reason: today}).Told()
	if !strings.HasPrefix(reason, reviewer.KeepOptionLabels.Sentence()+" ") || reason != told {
		t.Fatalf("the run with instructions failed with %q, want %q: the option_labels rule's sentence, then Preserve's reason", reason, told)
	}
	if got := rig.question(instructed); got != rewriteQuestion {
		t.Fatalf("the ask asks %q after the refused rewrite, want %q", got, rewriteQuestion)
	}
	if labels := rig.options(instructed); len(labels) != 2 || labels[0].Label != "Ship it" || labels[1].Label != "Do not file" {
		t.Fatalf("the ask's options after the refused rewrite = %+v, want Ship it and Do not file", labels)
	}
	if edits := rig.edits(instructed); len(edits) != 0 {
		t.Fatalf("the refused rewrite wrote %d ask.edited events, want none", len(edits))
	}
	if read := rewriteOf(t, rig.handler, "/api/v1/asks/"+instructed, "alice", instructed); read == nil ||
		read.State != model.RewriteFailed || read.Reason != told || read.Instructions != instructions {
		t.Fatalf("the ask's read carries rewrite %+v, want failed with the rule's reason and the instructions", read)
	}
	if read := rewriteOf(t, rig.handler, "/api/v1/asks/"+plain, "alice", plain); read == nil || read.Reason != today || read.Instructions != "" {
		t.Fatalf("the plain ask's read carries rewrite %+v, want today's reason and no instructions", read)
	}
}

// withKept is reply, a stand-in's rewrite, with kept, the rules an instruction asked it to change
// and it kept, as the reply schema of a call with instructions has every reply name them (none is
// an empty list).
func withKept(t *testing.T, reply string, kept ...string) string {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal([]byte(reply), &fields); err != nil {
		t.Fatal(err)
	}
	fields["kept"] = append([]string{}, kept...)
	encoded, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// keptAgainst is the stand-in's rewrite of rewriteQuestion that keeps what a rewrite keeps, for a
// call with instructions, naming kept.
func keptAgainst(t *testing.T, kept ...string) string {
	t.Helper()
	return withKept(t, keptRewrite(t), kept...)
}

// A run whose instructions ask for a change a rewrite does not make, and whose rewrite keeps what
// it keeps and says so, is applied, and its rewrite says which rule it kept: its ask.edited names
// the rule, and every ask read gives the rule's sentence as the written rewrite's reason, which
// the card shows after Rewritten. A run with no instructions names no rule and has no reason.
func TestARewriteThatKeptWhatAnInstructionAskedSaysWhichRule(t *testing.T) {
	t.Parallel()
	const instructions = "Rename the option Ship it to Ship now."
	rig := newRewriteRig(t, []string{"steer"},
		modeltest.Rule{Contains: "<reader_instructions>", Reply: modeltest.Reply{Text: keptAgainst(t, "option_labels")}})

	instructed := rig.ask(rewriteQuestion)
	if response := rig.rewriteWith(instructed, map[string]any{"instructions": instructions}); response.Code != http.StatusAccepted {
		t.Fatalf("the Rewrite with instructions: %d %s, want 202", response.Code, response.Body.String())
	}
	rig.waitRewrite(instructed, model.RewriteRewritten)
	if edit := rig.rewriteEdit(instructed); edit.Rewrite == nil || !slices.Equal(edit.Rewrite.Kept, []string{"option_labels"}) {
		t.Fatalf("the applied rewrite's ask.edited is %+v, want it to name option_labels alone", edit.Rewrite)
	}
	if read := rewriteOf(t, rig.handler, "/api/v1/asks/"+instructed, "alice", instructed); read == nil || read.State != model.RewriteRewritten ||
		read.Reason != reviewer.KeepOptionLabels.Sentence() || read.Instructions != instructions {
		t.Fatalf("the ask's read carries rewrite %+v, want rewritten with the option_labels rule's sentence as its reason", read)
	}
	if labels := rig.options(instructed); len(labels) != 2 || labels[0].Label != "Ship it" {
		t.Fatalf("the ask's options after the rewrite = %+v, want the label Ship it kept", labels)
	}

	plain := rig.ask(rewriteQuestion)
	rig.rewrite(plain)
	rig.waitRewrite(plain, model.RewriteRewritten)
	if edit := rig.rewriteEdit(plain); edit.Rewrite == nil || edit.Rewrite.Kept != nil {
		t.Fatalf("the rewrite with no instructions has ask.edited %+v, want no rule named", edit.Rewrite)
	}
	if read := rewriteOf(t, rig.handler, "/api/v1/asks/"+plain, "alice", plain); read == nil || read.Reason != "" {
		t.Fatalf("the plain ask's read carries rewrite %+v, want no reason", read)
	}
}
