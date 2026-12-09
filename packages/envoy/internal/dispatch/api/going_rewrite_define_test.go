package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/going/agent/agenttest"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// newGoingRewriteDefine gives the generic schema driver the real Rewrite and Define handlers,
// backed by the same HTTP model stand-in as the handlers' own tests. A rejected rewrite is still
// an accepted request, so this default need not fit every ask the generic seed makes.
func newGoingRewriteDefine(t *testing.T) *RewriteDefine {
	t.Helper()
	stand := modeltest.New(t,
		modeltest.Rule{Contains: rewriteMarker, Reply: modeltest.Reply{Text: keptRewrite(t)}},
		modeltest.Rule{Contains: defineMarker, Reply: modeltest.Reply{Text: `{"definitions":[{"words":"store","meaning":"The stored record.","links":[]}]}`}},
	)
	return NewRewriteDefine(RewriteDefineConfig{Model: standInModel(stand.URL), Rules: reviewer.DefaultRules})
}

// goingPlanOverRewrite runs the real agent and approval path on the handler rig, without another
// server or database. The plan rig supplies the person identity, as in its other approval tests.
func goingPlanOverRewrite(t *testing.T, rewrite *rewriteRig) goingPlanRig {
	t.Helper()
	return newGoingPlanRigOver(t, goingWritesRig{
		mux: rewrite.handler, network: rewrite.handler, served: rewrite.served,
		database: rewrite.database, sessions: store.NewPgSessionStore(rewrite.database.Pool),
	})
}

// goingDefinitionRead runs a read through a real leased run and the server's route path. Its
// caller is the run's person, not a test's bearer or a direct handler call.
func goingDefinitionRead(t *testing.T, rig goingAgentRig, login, tool string, arguments map[string]any) agentwire.CallAnswer {
	t.Helper()
	run, token := rig.working(t, login, "Read with "+tool)
	answer, err := rig.call(goingRouteCall(run, token, 1, 1, tool, arguments))
	if err != nil {
		t.Fatalf("%s's %s: %v", login, tool, err)
	}
	return answer
}

// goingAnswerDefinitionSideQuestion checks the Definition route's accepted reply and stored answer.
func goingAnswerDefinitionSideQuestion(t *testing.T, rig *rewriteRig, id, body string) {
	t.Helper()
	answered := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+id+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": askWriter}, "attempt": 1, "body": body,
	}, "agent-token")
	if answered.Code != http.StatusAccepted {
		t.Fatalf("the writer's definition reply: %d %s, want 202", answered.Code, answered.Body.String())
	}
	if got := decodeBody[definitionAnswerRead](t, answered); got != (definitionAnswerRead{ID: id, State: definitionAgentAnswered, Body: body}) {
		t.Fatalf("the writer's definition answer = %+v, want definition %s answered with %q", got, id, body)
	}
}

// TestRewriteAndDefineWaitForThePersonInBothModes holds approval at an observable boundary:
// even a review that approves every row makes no request, record, model call or side question.
// After a person approves, each write runs as that person and keeps the route's actual status,
// and its row names no delivery: neither tool stores a message whose delivery it could say.
func TestRewriteAndDefineWaitForThePersonInBothModes(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{goingModeAsk, goingModeAutoReview} {
		for _, tool := range []string{"dispatch_rewrite_ask", "dispatch_define_words"} {
			t.Run(mode+"/"+tool, func(t *testing.T) {
				rw := newRewriteRig(t, []string{"btw"}, modeltest.Rule{Contains: defineMarker,
					Reply: modeltest.Reply{Text: `{"definitions":[{"words":"node","meaning":"The test runner.","links":[]}]}`}})
				rig := goingPlanOverRewrite(t, rw)
				ask := rw.ask(rewriteQuestion)
				arguments := map[string]any{"ask": ask}
				status := http.StatusAccepted
				if tool == "dispatch_define_words" {
					arguments = map[string]any{"ask_id": ask, "words": []any{"node"}}
					status = http.StatusCreated
				}
				// Exercise the server's approval gate too, not only call_tool's refusal in
				// the model loop. A client that sends the write directly cannot bypass it.
				unapproved, lease := rig.working(t, "alice", "Attempt an unapproved "+tool)
				rig.exec(t, `update going_runs set mode = $2 where id = $1::uuid`, unapproved, mode)
				_, err := rig.call(goingRouteCall(unapproved, lease, 1, 1, tool, arguments))
				requireAgentCode(t, err, agentwire.CodeWriteNotApproved, "an unapproved "+tool+" in "+mode)
				rig.settleQueue(t)
				words := tool + " in " + mode
				rig.loop.script.set(words, func(n int) agenttest.Reply {
					switch n {
					case 1:
						return toolCall("find_tools", map[string]any{"need": tool})
					case 2:
						return toolCall("call_tool", map[string]any{"tool": tool, "arguments": arguments})
					case 3:
						return proposing(goingChange(tool, arguments))
					case 4:
						if mode == goingModeAutoReview {
							return toolCall(toolReviewPlanName, map[string]any{"asked": []int{0}})
						}
					}
					return answered("The request is recorded. Its background work may still be running.")
				})
				run := rig.begin(t, goingLoopRun{login: "alice", words: words, mode: mode})
				plan := rig.waiting(t, run)
				if len(plan.Rows) != 1 || plan.Rows[0].State != "waiting" || !slices.Contains(plan.Rows[0].Waits, string(goingClassMessage)) {
					t.Fatalf("before approval: %+v", plan.Rows)
				}
				results := rig.toolResults(t, run)
				if len(results) < 2 || !strings.Contains(results[0], tool) || !strings.Contains(results[1], "call_tool does not run") {
					t.Fatalf("the tool was not discoverable and refused as a direct read: %q", results)
				}
				if rewrites, definitions := rig.count(t, `select count(*) from ask_rewrites`), rig.count(t, `select count(*) from definitions`); rewrites != 0 || definitions != 0 {
					t.Fatalf("before approval: %d rewrites, %d definitions", rewrites, definitions)
				}
				if len(rw.listener.frames()) != 0 || len(rw.stand.Requests()) != 0 {
					t.Fatal("a model call or side question ran before the person's approval")
				}
				beforeEvents := rig.count(t, `select count(*) from events where issue_key = $1`, rw.issue)
				rig.answer(t, run, "approve", map[string]any{"plan": 1})
				if record := rig.ended(t, run, time.Minute); record.state != "done" {
					t.Fatalf("after approval: %s %s", record.state, record.reason)
				}
				row := rig.plan(t, run).Rows[0]
				if row.State != "done" || row.Result == nil || row.Result.Status != status {
					t.Fatalf("the approved request lost its status %d: %+v", status, row)
				}
				if row.Result.Delivery != nil {
					t.Fatalf("the approved request's row says its message was %s, want no delivery", *row.Result.Delivery)
				}
				if tool == "dispatch_rewrite_ask" {
					var by model.Actor
					var raw []byte
					if err := rw.database.Pool.QueryRow(t.Context(), `select asked_by from ask_rewrites where ask_id = $1::uuid`, ask).Scan(&raw); err != nil {
						t.Fatal(err)
					}
					if err := json.Unmarshal(raw, &by); err != nil || by.ID != "alice" || by.Act == nil || by.Act.Run != run {
						t.Fatalf("the rewrite's recorded person: %+v (%v)", by, err)
					}
					question := rw.sideQuestionOf(ask)
					read := goingDefinitionRead(t, rig.goingAgentRig, "alice", "dispatch_read_ask", map[string]any{"ask": ask})
					var current goingAskRead
					if err := json.Unmarshal(read.Body, &current); err != nil || current.Ask.Rewrite == nil || current.Ask.Rewrite.State != model.RewriteRewriting || current.Ask.Question != rewriteQuestion {
						t.Fatalf("202 was not kept as an in-progress request: %s (%v)", read.Body, err)
					}
					rw.answerSideQuestion(question, agentAnswer)
					rw.waitRewrite(ask, model.RewriteRewritten)
					read = goingDefinitionRead(t, rig.goingAgentRig, "alice", "dispatch_read_ask", map[string]any{"ask": ask})
					if err := json.Unmarshal(read.Body, &current); err != nil || current.Ask.Rewrite == nil || current.Ask.Question != rewriteBody || current.Ask.Rewrite.State != model.RewriteRewritten {
						t.Fatalf("the completed rewrite was not readable: %s (%v)", read.Body, err)
					}
				} else {
					var id, person string
					if err := rw.database.Pool.QueryRow(t.Context(), `select id::text, person from definitions where ask_id = $1::uuid`, ask).Scan(&id, &person); err != nil || person != "alice" {
						t.Fatalf("the definition's recorded person: %q (%v)", person, err)
					}
					read := goingDefinitionRead(t, rig.goingAgentRig, "alice", "dispatch_read_definition", map[string]any{"definition": id})
					var definition definitionRead
					if err := json.Unmarshal(read.Body, &definition); err != nil || definition.Agent.State != definitionAgentWaiting || definition.Agent.Session != askWriter || len(definition.Definitions) == 0 {
						t.Fatalf("the private definition lost its waiting state: %s (%v)", read.Body, err)
					}
					if rig.count(t, `select count(*) from events where issue_key = $1`, rw.issue) != beforeEvents {
						t.Fatal("Define emitted an issue event")
					}
					goingAnswerDefinitionSideQuestion(t, rw, id, agentAnswer)
					read = goingDefinitionRead(t, rig.goingAgentRig, "alice", "dispatch_read_definition", map[string]any{"definition": id})
					if err := json.Unmarshal(read.Body, &definition); err != nil || definition.Agent.State != definitionAgentAnswered || definition.Agent.Answer != agentAnswer {
						t.Fatalf("the private definition lost its later session answer: %s (%v)", read.Body, err)
					}
					if rig.count(t, `select count(*) from messages where id = $1::uuid`, id) != 0 || rig.count(t, `select count(*) from events where issue_key = $1`, rw.issue) != beforeEvents {
						t.Fatal("Define's side question or answer made a message row or issue event")
					}
				}
				lines := rig.undone(t, run, tool)
				if len(lines) != 1 || lines[0].Outcome.Message != goingRecordedNotUndone {
					t.Fatalf("the request invented an undo: %+v", lines)
				}
			})
		}
	}
}

// TestDefinitionToolsKeepPrivateOwnershipAndReaderRestrictions uses the run's real credential
// for each GET, including pagination and the reader gate, rather than forwarding captured JSON.
func TestDefinitionToolsKeepPrivateOwnershipAndReaderRestrictions(t *testing.T) {
	t.Parallel()
	rw := newRewriteRig(t, nil)
	rig := goingPlanOverRewrite(t, rw)
	ask := rw.ask(rewriteQuestion)
	makeDefinition := func(login, word string) definitionRead {
		return decodeBody[definitionRead](t, rig.fixture(t, login, http.MethodPost, "/api/v1/definitions",
			map[string]any{"ask_id": ask, "words": []string{word}}))
	}
	alice := makeDefinition("alice", "alice-private-selection")
	bob := makeDefinition("bob", "bob-private-selection")
	for _, login := range []string{"alice", "bob"} {
		own, other := alice, bob
		if login == "bob" {
			own, other = bob, alice
		}
		read := goingDefinitionRead(t, rig.goingAgentRig, login, "dispatch_read_definition", map[string]any{"definition": own.ID})
		if read.Status != http.StatusOK || !strings.Contains(string(read.Body), own.Words[0]) {
			t.Fatalf("%s could not read their own definition: %d %s", login, read.Status, read.Body)
		}
		read = goingDefinitionRead(t, rig.goingAgentRig, login, "dispatch_read_definition", map[string]any{"definition": other.ID})
		if read.Status != http.StatusNotFound || !strings.Contains(string(read.Body), "DEFINITION_NOT_FOUND") || strings.Contains(string(read.Body), other.Words[0]) {
			t.Fatalf("%s read another person's definition: %d %s", login, read.Status, read.Body)
		}
		read = goingDefinitionRead(t, rig.goingAgentRig, login, "dispatch_list_my_definitions", map[string]any{"limit": 1, "offset": 0})
		var listed page[definitionRead]
		if err := json.Unmarshal(read.Body, &listed); err != nil || read.Status != http.StatusOK || len(listed.Items) != 1 || listed.Items[0].ID != own.ID || strings.Contains(string(read.Body), other.ID) {
			t.Fatalf("%s's private page: %d %s (%v)", login, read.Status, read.Body, err)
		}
		read = goingDefinitionRead(t, rig.goingAgentRig, login, "dispatch_list_my_definitions", map[string]any{"limit": 1, "offset": 1})
		if err := json.Unmarshal(read.Body, &listed); err != nil || read.Status != http.StatusOK || len(listed.Items) != 0 || listed.Total != 1 {
			t.Fatalf("%s's offset page: %d %s (%v)", login, read.Status, read.Body, err)
		}
		read = goingDefinitionRead(t, rig.goingAgentRig, login, "dispatch_list_reader_words", map[string]any{"reader": login, "limit": 1, "offset": 0})
		if read.Status != http.StatusOK || !strings.Contains(string(read.Body), own.Words[0]) || strings.Contains(string(read.Body), other.Words[0]) {
			t.Fatalf("%s's words: %d %s", login, read.Status, read.Body)
		}
		read = goingDefinitionRead(t, rig.goingAgentRig, login, "dispatch_list_reader_words", map[string]any{"reader": other.Person})
		if read.Status != http.StatusForbidden || !strings.Contains(string(read.Body), "READER_WORDS_FORBIDDEN") || strings.Contains(string(read.Body), other.Words[0]) {
			t.Fatalf("%s read another person's words: %d %s", login, read.Status, read.Body)
		}
	}
	read := goingDefinitionRead(t, rig.goingAgentRig, "alice", "dispatch_read_definition", map[string]any{"definition": alice.ID[:8]})
	if read.Status < http.StatusBadRequest {
		t.Fatalf("a definition prefix was accepted: %d %s", read.Status, read.Body)
	}
}

// TestRewriteAndDefineToolsPreserveModelFailures checks the real asynchronous failure path:
// Rewrite is accepted and later fails without changing wording, and Define records its model
// failure with no fabricated meaning or session answer. A request its route refuses - a Rewrite
// of an answered ask, a Define of an ask that does not exist - fails its row. No row of either
// names a delivery: neither tool stores a message whose delivery it could say.
func TestRewriteAndDefineToolsPreserveModelFailures(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"dispatch_rewrite_ask", "dispatch_define_words"} {
		t.Run(tool, func(t *testing.T) {
			rw := newRewriteRig(t, nil,
				modeltest.Rule{Contains: rewriteMarker, Reply: modeltest.Reply{Status: http.StatusBadRequest, Text: "The rewrite model refused this request."}},
				modeltest.Rule{Contains: defineMarker, Reply: modeltest.Reply{Status: http.StatusBadRequest, Text: "The definition model refused this request."}},
			)
			rig := goingPlanOverRewrite(t, rw)
			ask := rw.ask(rewriteQuestion)
			arguments := map[string]any{"ask": ask}
			if tool == "dispatch_define_words" {
				arguments = map[string]any{"ask_id": ask, "words": []any{"node"}}
			}
			words := "request the failing " + tool
			rig.loop.script.set(words, func(n int) agenttest.Reply {
				if n == 1 {
					return toolCall("find_tools", map[string]any{"need": tool})
				}
				if n == 2 {
					return proposing(goingChange(tool, arguments))
				}
				return answered("The request returned. Read its recorded outcome.")
			})
			run := rig.begin(t, goingLoopRun{login: "alice", words: words})
			rig.waiting(t, run)
			rig.answer(t, run, "approve", map[string]any{"plan": 1})
			if record := rig.ended(t, run, time.Minute); record.state != "done" {
				t.Fatalf("the approved request: %s %s", record.state, record.reason)
			}
			if said := rowDeliveries(rig.plan(t, run)); !slices.Equal(said, []string{"nothing"}) {
				t.Fatalf("the approved request's row says its message was %v, want nothing", said)
			}
			if tool == "dispatch_rewrite_ask" {
				rw.waitRewrite(ask, model.RewriteFailed)
				read := goingDefinitionRead(t, rig.goingAgentRig, "alice", "dispatch_read_ask", map[string]any{"ask": ask})
				var current goingAskRead
				if err := json.Unmarshal(read.Body, &current); err != nil || current.Ask.Rewrite == nil || current.Ask.Rewrite.State != model.RewriteFailed || current.Ask.Rewrite.Reason == "" || current.Ask.Question != rewriteQuestion {
					t.Fatalf("the failed rewrite lost its reason or changed wording: %s (%v)", read.Body, err)
				}
			} else {
				var id string
				if err := rw.database.Pool.QueryRow(context.Background(), `select id::text from definitions where ask_id = $1::uuid`, ask).Scan(&id); err != nil {
					t.Fatal(err)
				}
				read := goingDefinitionRead(t, rig.goingAgentRig, "alice", "dispatch_read_definition", map[string]any{"definition": id})
				var definition definitionRead
				if err := json.Unmarshal(read.Body, &definition); err != nil || definition.Failure == "" || len(definition.Definitions) != 0 || definition.Agent.State != definitionAgentNone {
					t.Fatalf("the failed definition invented a meaning or answer: %s (%v)", read.Body, err)
				}
			}
			refused, status := map[string]any{"ask_id": uuid.NewString(), "words": []any{"node"}}, http.StatusNotFound
			if tool == "dispatch_rewrite_ask" {
				answeredAsk := rw.ask(rewriteQuestion)
				rig.fixture(t, "alice", http.MethodPost, "/api/v1/asks/"+answeredAsk+"/answer", map[string]any{
					"selected": []string{"Ship it"}, "expected_edited_at": nil,
				})
				refused, status = map[string]any{"ask": answeredAsk}, http.StatusConflict
			}
			refusedRun, token := rig.working(t, "alice", "Request a refused "+tool)
			rig.approve(t, refusedRun, tool, refused)
			if answer, err := rig.call(goingRouteCall(refusedRun, token, 1, 1, tool, refused)); err != nil || answer.Status != status {
				t.Fatalf("the refused request: %d %s (%v), want its route's %d", answer.Status, answer.Body, err, status)
			}
			plan := rig.plan(t, refusedRun)
			if len(plan.Rows) != 1 || plan.Rows[0].State != "failed" || plan.Rows[0].Result == nil || plan.Rows[0].Result.Status != status {
				t.Fatalf("the refused request's rows are %+v, want its one row failed with %d", plan.Rows, status)
			}
			if said := rowDeliveries(plan); !slices.Equal(said, []string{"nothing"}) {
				t.Fatalf("the refused request's row says its message was %v, want nothing", said)
			}
		})
	}
}

// TestDefineWordsRuleKeepsTheRoutesTrimmedSelectionBounds exercises the Go rule at the same
// Unicode and trimming boundaries as the TypeScript contract, without adding another bound.
func TestDefineWordsRuleKeepsTheRoutesTrimmedSelectionBounds(t *testing.T) {
	t.Parallel()
	selections := make([]any, contracts.DefineSelectionsMax+1)
	for index := range selections {
		selections[index] = "store"
	}
	blanks := make([]any, contracts.DefineSelectionsMax+5)
	for index := range blanks {
		blanks[index] = " "
	}
	blanks = append(blanks, "store")
	for _, test := range []struct {
		words   []any
		allowed bool
	}{
		{[]any{"store"}, true}, {[]any{" ", " store "}, true}, {[]any{strings.Repeat("𐀀", contracts.DefineSelectionMax)}, true},
		{[]any{"\uFEFF"}, true}, {[]any{"\u0085"}, false},
		{[]any{}, false}, {[]any{" "}, false}, {[]any{strings.Repeat("𐀀", contracts.DefineSelectionMax+1)}, false},
		{selections[:contracts.DefineSelectionsMax], true}, {selections, false}, {blanks, true},
	} {
		t.Run(fmt.Sprintf("%v", test.allowed)+fmt.Sprint(len(test.words)), func(t *testing.T) {
			call := goingRuleCall{"ask_id": "0190c7d2-1111-7222-8333-444444444444", "words": test.words}
			if allowed := goingToolRules["dispatch_define_words"](call, "selection bounds") == ""; allowed != test.allowed {
				t.Fatalf("selection bounds accepted %v, want %v", allowed, test.allowed)
			}
		})
	}
}

// TestDefinitionToolKeepsAnUnansweredSideQuestion expires a real delivered question in the
// database rather than changing the process-wide side-question clock.
func TestDefinitionToolKeepsAnUnansweredSideQuestion(t *testing.T) {
	t.Parallel()
	rw := newRewriteRig(t, []string{"btw"})
	rig := goingPlanOverRewrite(t, rw)
	ask := rw.ask(rewriteQuestion)
	arguments := map[string]any{"ask_id": ask, "words": []any{"node"}}
	run, token := rig.working(t, "alice", "Define the node")
	rig.approve(t, run, "dispatch_define_words", arguments)
	answer, err := rig.call(goingRouteCall(run, token, 1, 1, "dispatch_define_words", arguments))
	if err != nil || answer.Status != http.StatusCreated {
		t.Fatalf("the approved Define: %d %s (%v)", answer.Status, answer.Body, err)
	}
	var definition definitionRead
	if err := json.Unmarshal(answer.Body, &definition); err != nil || definition.Agent.State != definitionAgentWaiting {
		t.Fatalf("the delivered side question is not waiting: %s (%v)", answer.Body, err)
	}
	rig.exec(t, `update definitions set created_at = now() - interval '2 minutes' where id = $1::uuid`, definition.ID)
	read := goingDefinitionRead(t, rig.goingAgentRig, "alice", "dispatch_read_definition", map[string]any{"definition": definition.ID})
	if err := json.Unmarshal(read.Body, &definition); err != nil || read.Status != http.StatusOK ||
		definition.Agent.State != definitionAgentUnanswered || definition.Agent.Answer != "" ||
		definition.Agent.Until == nil || definition.Agent.Until.After(time.Now()) || len(definition.Definitions) == 0 {
		t.Fatalf("the expired side question invented an answer or lost its definition: %d %s (%v)", read.Status, read.Body, err)
	}
}

// TestDefinitionAndRewriteToolsKeepTheRunsTokenScopes never upgrades a run's personal token: person-only
// routes refuse a grant whose token holds no person scope now, as a token narrowed in Settings after
// the run began holds none, and even a person-scoped run reads its own words.
func TestDefinitionAndRewriteToolsKeepTheRunsTokenScopes(t *testing.T) {
	t.Parallel()
	rw := newRewriteRig(t, nil)
	rig := goingPlanOverRewrite(t, rw)
	ask := rw.ask(rewriteQuestion)
	definition := decodeBody[definitionRead](t, rig.fixture(t, "alice", http.MethodPost, "/api/v1/definitions",
		map[string]any{"ask_id": ask, "words": []string{"aliceword"}}))
	rig.fixture(t, "bob", http.MethodPost, "/api/v1/definitions",
		map[string]any{"ask_id": ask, "words": []string{"bobword"}})
	grants := goingGrantRig{database: rig.database}
	token := personalTokenOwnedBy(t, rig.database, "alice")
	beforeCalls := len(rw.stand.Requests())
	for _, call := range []struct {
		tool      string
		arguments map[string]any
		write     bool
	}{
		{"dispatch_read_definition", map[string]any{"definition": definition.ID}, false},
		{"dispatch_list_my_definitions", map[string]any{}, false},
		{"dispatch_rewrite_ask", map[string]any{"ask": ask}, true},
		{"dispatch_define_words", map[string]any{"ask_id": ask, "words": []any{"node"}}, true},
	} {
		t.Run(call.tool, func(t *testing.T) {
			run, lease := rig.working(t, "alice", "Call "+call.tool+" with a token that holds no person scope")
			grants.granted(t, rig.served, run, goingStarting(goingBearer(token)))
			if call.write {
				rig.approve(t, run, call.tool, call.arguments)
			}
			answer, err := rig.call(goingRouteCall(run, lease, 1, 1, call.tool, call.arguments))
			if err != nil || answer.Status != http.StatusForbidden {
				t.Fatalf("the run upgraded the token for %s: %d %s (%v)", call.tool, answer.Status, answer.Body, err)
			}
		})
	}
	if len(rw.stand.Requests()) != beforeCalls || rig.count(t, `select count(*) from ask_rewrites`) != 0 ||
		rig.count(t, `select count(*) from definitions`) != 2 {
		t.Fatal("a refused token caused model work or a private write")
	}
	token = personalTokenOwnedBy(t, rig.database, "alice", model.ScopePerson)
	run, lease := rig.working(t, "alice", "Read Bob's words with a personal token")
	grants.granted(t, rig.served, run, goingStarting(goingBearer(token)))
	answer, err := rig.call(goingRouteCall(run, lease, 1, 1, "dispatch_list_reader_words", map[string]any{"reader": "bob"}))
	if err != nil || answer.Status != http.StatusForbidden || !strings.Contains(string(answer.Body), "READER_WORDS_FORBIDDEN") {
		t.Fatalf("a token widened the run's reader restriction: %d %s (%v)", answer.Status, answer.Body, err)
	}
}

// TestPrivateDefinitionReadsTrackThePostsInASessionAnswer proves that a private answer is not
// postless: both definition reads record its quoted source and withdraw when that source is deleted.
func TestPrivateDefinitionReadsTrackThePostsInASessionAnswer(t *testing.T) {
	t.Parallel()
	rw := newRewriteRig(t, []string{"btw"})
	rig := goingPlanOverRewrite(t, rw)
	ask := rw.ask(rewriteQuestion)
	const word = "moonquayword"
	const body = "The " + word + " left the quay at noon."
	message := decodeBody[model.Message](t, rig.fixture(t, "alice", http.MethodPost,
		"/api/v1/issues/"+rw.issue+"/messages", map[string]any{"body": body})).ID
	arguments := map[string]any{"ask_id": ask, "words": []any{"node"}}
	writeRun, lease := rig.working(t, "alice", "Define the node")
	rig.approve(t, writeRun, "dispatch_define_words", arguments)
	created, err := rig.call(goingRouteCall(writeRun, lease, 1, 1, "dispatch_define_words", arguments))
	if err != nil || created.Status != http.StatusCreated {
		t.Fatalf("the approved definition: %d %s (%v)", created.Status, created.Body, err)
	}
	var definition definitionRead
	if err := json.Unmarshal(created.Body, &definition); err != nil {
		t.Fatal(err)
	}
	goingAnswerDefinitionSideQuestion(t, rw, definition.ID, body+" Ref: dispatch://"+rw.issue+"/message/"+message)
	var runs []string
	for _, read := range []struct {
		tool      string
		arguments map[string]any
	}{
		{"dispatch_read_definition", map[string]any{"definition": definition.ID}},
		{"dispatch_list_my_definitions", map[string]any{}},
	} {
		run, token := rig.working(t, "alice", "Read my private definition with "+read.tool)
		answer, err := rig.call(goingRouteCall(run, token, 1, 1, read.tool, read.arguments))
		if err != nil || answer.Status != http.StatusOK || !strings.Contains(string(answer.Body), word) {
			t.Fatalf("the session answer was not read: %d %s (%v)", answer.Status, answer.Body, err)
		}
		if rig.count(t, `select count(*) from going_run_posts where run_id = $1::uuid and message_id = $2::uuid`, run, message) != 1 {
			t.Fatalf("%s did not record the post quoted by the private session answer", read.tool)
		}
		runs = append(runs, run)
	}
	rig.fixture(t, "alice", http.MethodDelete, "/api/v1/messages/"+message, nil)
	for _, run := range runs {
		response := rig.fixture(t, "alice", http.MethodGet, "/api/v1/going/runs/"+run, nil)
		if !strings.Contains(response.Body.String(), "ANSWER_WITHDRAWN") || strings.Contains(response.Body.String(), word) {
			t.Fatalf("the private read kept the deleted source's words: %s", response.Body.String())
		}
	}
}
