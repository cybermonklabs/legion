//go:build testhooks

package plain_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/documentkit"
	"github.com/cybermonklabs/legion/dispatch/internal/displaymodel"
	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/explaintest"
	"github.com/cybermonklabs/legion/internal/testkit/testpg/testdb"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func TestWriteAdviceCountsDecisionBlocksAtDocumentWriteTime(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateAdviceProject(t, handler, "ADVICE")

	withoutBlocks := "# Proposal\n\nNo decision here.\n"
	without := testserver.CreateAdviceIssue(t, handler, "ADVICE", "No decisions", &withoutBlocks)
	if without.Advice == nil || without.Advice.DecisionBlocks == nil || *without.Advice.DecisionBlocks != 0 {
		t.Fatalf("zero-block issue advice = %#v", without.Advice)
	}

	withBlocks := `# Proposal

:::ask{#first urgency="med" multiple="false" state="open"}
Which path?
:::

:::ask{#second urgency="high" multiple="false" state="answered" answered_by="alice" answered_at="2026-09-12T13:20:00Z" selected="[&#x22;REST&#x22;]" answer="Ship REST first."}
Which transport?

* REST: Existing platform
* gRPC: Adds streaming
:::
`
	with := testserver.CreateAdviceIssue(t, handler, "ADVICE", "Two decisions", &withBlocks)
	if with.Advice == nil || with.Advice.DecisionBlocks == nil || *with.Advice.DecisionBlocks != 2 {
		t.Fatalf("two-block issue advice = %#v", with.Advice)
	}

	withoutSpec := testserver.CreateAdviceIssue(t, handler, "ADVICE", "No spec", nil)
	if withoutSpec.Advice == nil {
		t.Fatal("issue created without a spec omitted advice")
	}
	if withoutSpec.Advice.DecisionBlocks != nil {
		t.Fatalf("decision_blocks of an issue created without a spec = %d, want absent", *withoutSpec.Advice.DecisionBlocks)
	}
	if withoutSpec.Advice.YourOpenAsks == nil {
		t.Fatal("human issue-create your_open_asks decoded as nil, want []")
	}

	projectUpload := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/ADVICE/artifacts", map[string]string{
		"name": "project-spec.md", "content": withBlocks,
	}, "alice")
	if projectUpload.Code != http.StatusCreated {
		t.Fatalf("project upload: status=%d body=%s", projectUpload.Code, projectUpload.Body.String())
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(projectUpload.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode project upload: %v", err)
	}
	var projectAdvice map[string]json.RawMessage
	if err := json.Unmarshal(raw["advice"], &projectAdvice); err != nil {
		t.Fatalf("decode project advice: %v body=%s", err, projectUpload.Body.String())
	}
	var projectCount int
	if err := json.Unmarshal(projectAdvice["decision_blocks"], &projectCount); err != nil || projectCount != 2 {
		t.Fatalf("project decision_blocks = %d err=%v", projectCount, err)
	}
	if _, added := projectAdvice["decision_blocks_added"]; added {
		t.Fatalf("project upload included decision_blocks_added: %s", projectUpload.Body.String())
	}
	contract := testserver.NewTourContractOf(t, core.ApiV1ForTest)
	contract.Hold(t, testserver.TableRoute(t, "POST /api/v1/projects/{key}/artifacts"), projectUpload)

	issueUpload := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+with.Key+"/artifacts", map[string]string{
		"name": "questions.md", "content": withBlocks,
	}, "alice")
	issueUploadAdvice := testserver.AdviceFromResponse(t, issueUpload.Code, issueUpload.Body.String())
	if issueUploadAdvice.DecisionBlocks == nil || *issueUploadAdvice.DecisionBlocks != 2 {
		t.Fatalf("issue artifact decision_blocks = %#v, want 2", issueUploadAdvice.DecisionBlocks)
	}
	if issueUploadAdvice.IssueStatus != "triage" {
		t.Fatalf("issue artifact status = %q, want triage", issueUploadAdvice.IssueStatus)
	}
	if issueUploadAdvice.DecisionBlocksAdded != nil {
		t.Fatalf("issue upload included decision_blocks_added: %s", issueUpload.Body.String())
	}
	contract.Hold(t, testserver.TableRoute(t, "POST /api/v1/issues/{key}/artifacts"), issueUpload)
}

func TestWriteAdviceOmitsDecisionBlocksWhenMarkdownCannotBeParsed(t *testing.T) {
	t.Parallel()
	blocks := documentkit.ReadDocumentBlocksForTest(":::callout{#broken}\nUnclosed\n")
	if blocks != nil {
		t.Fatalf("invalid markdown document blocks = %#v, want absent", blocks)
	}
	encoded, err := json.Marshal(displaymodel.WithAdvice(map[string]bool{"ok": true}, &displaymodel.WriteAdvice{
		IssueStatus: "triage", YourOpenAsks: []displaymodel.AdviceAsk{}, DocumentBlocks: blocks,
	}))
	if err != nil {
		t.Fatalf("marshal advice: %v", err)
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &envelope); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	var rawAdvice map[string]json.RawMessage
	if err := json.Unmarshal(envelope["advice"], &rawAdvice); err != nil {
		t.Fatalf("decode advice: %v", err)
	}
	for _, field := range []string{"decision_blocks", "unparsed_openers"} {
		if _, exists := rawAdvice[field]; exists {
			t.Fatalf("parse failure emitted %s: %s", field, encoded)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAdvisedResponseWritesTheAdviceAfterThePayloadsOwnFields(t *testing.T) {
	t.Parallel()
	advice := map[string]int{"decision_blocks": 2}
	for _, row := range []struct {
		name    string
		payload any
		want    string
	}{
		{"fields", map[string]any{"key": "ACME-1", "ok": true}, `{"key":"ACME-1","ok":true,"advice":{"decision_blocks":2}}`},
		{"no field", struct{}{}, `{"advice":{"decision_blocks":2}}`},
	} {
		encoded, err := json.Marshal(displaymodel.WithRawAdvice(row.payload, advice))
		if err != nil || string(encoded) != row.want {
			t.Errorf("%s: %s, %v; want %s", row.name, encoded, err, row.want)
		}
	}
	for _, payload := range []any{[]int{1}, "text", nil} {
		if encoded, err := json.Marshal(displaymodel.WithRawAdvice(payload, advice)); err == nil {
			t.Errorf("payload %#v: %s, want a refusal", payload, encoded)
		}
	}
}

func TestReadDocumentBlocksReadsPastCode(t *testing.T) {
	t.Parallel()
	blocks := documentkit.ReadDocumentBlocksForTest("Context\n\n```md\n:::ask{urgency=\"med\"}\n```\n\n:::ask{urgency=\"med\"}\nShip it?\n:::\n\nThen write :::callout{kind=\"note\"} as text.\n")
	if blocks == nil || blocks.DecisionBlocks != 1 || blocks.UnparsedOpeners == nil || blocks.UnparsedOpeners.Count != 1 {
		t.Fatalf("blocks = %#v (unparsed %#v), want one ask block and the one opening after it", blocks, blocks.UnparsedOpeners)
	}
}

func TestReadDocumentBlocksQuotesLongOpenings(t *testing.T) {
	t.Parallel()
	name := strings.Repeat("n", 90)
	colons := strings.Repeat(":", 90)
	blocks := documentkit.ReadDocumentBlocksForTest("Write :::" + name + "{a=\"b\"} and " + colons + "ask{} as text.\n")
	if blocks == nil || blocks.UnparsedOpeners == nil || blocks.UnparsedOpeners.Count != 2 ||
		!strings.Contains(blocks.UnparsedOpeners.Examples[0], ":::"+name+"{") || !strings.Contains(blocks.UnparsedOpeners.Examples[1], colons+"ask{") {
		t.Fatalf("blocks = %#v, want both long openings quoted whole", blocks)
	}
}

func TestWriteAdviceReportsTypedBlockOpeningsStoredAsText(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateAdviceProject(t, handler, "OPENERS")

	asText := "Intro 27::::ask{urgency=\"med\"} Ship it? 33:::: 57::::ask{urgency=\"low\"} Later?\n\nThe syntax is `:::ask{urgency=\"med\"}`.\n"
	created := testserver.CreateAdviceIssue(t, handler, "OPENERS", "Openings as text", &asText)
	if created.Advice == nil || created.Advice.DecisionBlocks == nil || *created.Advice.DecisionBlocks != 0 {
		t.Fatalf("advice = %#v, want decision_blocks 0", created.Advice)
	}
	openers := created.Advice.UnparsedOpeners
	if openers == nil || openers.Count != 2 || len(openers.Examples) != 2 ||
		!strings.Contains(openers.Examples[0], `::::ask{urgency="med"}`) || !strings.Contains(openers.Examples[1], `::::ask{urgency="low"}`) {
		t.Fatalf("unparsed_openers = %#v, want the two openings inside the line and not the one in code", openers)
	}

	asBlock := "Context\n\n:::ask{urgency=\"med\"}\nShip it?\n:::\n\nThe syntax is `:::ask{urgency=\"med\"}`.\n"
	parsed := testserver.CreateAdviceIssue(t, handler, "OPENERS", "Opening as a block", &asBlock)
	if parsed.Advice == nil || parsed.Advice.DecisionBlocks == nil || *parsed.Advice.DecisionBlocks != 1 || parsed.Advice.UnparsedOpeners != nil {
		t.Fatalf("advice = %#v, want one ask block and no unparsed_openers", parsed.Advice)
	}

	projectUpload := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/OPENERS/artifacts", map[string]string{
		"name": "notes.md", "content": asText,
	}, "alice")
	if projectAdvice := testserver.AdviceFromResponse(t, projectUpload.Code, projectUpload.Body.String()); projectAdvice.UnparsedOpeners == nil || projectAdvice.UnparsedOpeners.Count != 2 {
		t.Fatalf("project document advice = %#v, want two unparsed openers", projectAdvice)
	}
}

func TestWriteAdviceExcludesMergeTrainRecordsFromCadenceCount(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateAdviceProject(t, handler, "RECORDS")
	actor := apitest.AdviceSessionActor("session-records")
	record := "Accepted for the merge train: example-org/sample-project#42 at 0123456789abcdef0123456789abcdef01234567"
	newPost := func(t *testing.T) func(string) *int {
		t.Helper()
		issue := testserver.CreateAdviceIssue(t, handler, "RECORDS", "Count comments", nil)
		path := "/api/v1/issues/" + issue.Key + "/comments"
		return func(body string) *int {
			t.Helper()
			response := apitest.SessionRequest(t, handler, http.MethodPost, path, map[string]any{"body": body, "actor": actor})
			if response.Code != http.StatusCreated {
				t.Fatalf("comment: status=%d body=%s", response.Code, response.Body.String())
			}
			var answer struct {
				Advice map[string]json.RawMessage `json:"advice"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
				t.Fatal(err)
			}
			if answer.Advice == nil {
				t.Fatal("response omitted all advice")
			}
			raw, found := answer.Advice["session_writes_since_human"]
			if !found {
				return nil
			}
			if string(raw) == "null" {
				t.Fatal("cadence count is null, want an integer or an absent field")
			}
			var count int
			if err := json.Unmarshal(raw, &count); err != nil {
				t.Fatalf("decode cadence count: %v", err)
			}
			return &count
		}
	}

	t.Run("record itself has no count", func(t *testing.T) {
		post := newPost(t)
		if got := post(record + "\nDetails."); got != nil {
			t.Fatalf("record: count = %d, want absent", *got)
		}
	})
	t.Run("eleven records then an ordinary comment", func(t *testing.T) {
		post := newPost(t)
		for range 11 {
			post(record)
		}
		if got := post("A seed run completed."); got == nil {
			t.Fatal("ordinary comment after records: count absent, want 1")
		} else if *got != 1 {
			t.Fatalf("ordinary comment after records: count = %d, want 1", *got)
		}
	})
	shown := func(count *int) string {
		if count == nil {
			return "absent"
		}
		return fmt.Sprint(*count)
	}
	for _, row := range []struct{ name, head, own, next string }{
		{"an uppercase SHA-1 head", strings.Repeat("0123ABCD", 5), "absent", "1"},
		{"a SHA-256 head", strings.Repeat("0123abcd", 8), "absent", "1"},
		{"an uppercase SHA-256 head", strings.Repeat("0123ABCD", 8), "absent", "1"},
		{"a head of 41 digits", strings.Repeat("a", 41), "1", "2"},
		{"a head of 63 digits", strings.Repeat("a", 63), "1", "2"},
		{"a head of 65 digits", strings.Repeat("a", 65), "1", "2"},
	} {
		t.Run(row.name, func(t *testing.T) {
			post := newPost(t)
			if got := shown(post("Accepted for the merge train: example-org/sample-project#42 at " + row.head)); got != row.own {
				t.Errorf("the acceptance line's own count = %s, want %s", got, row.own)
			}
			if got := shown(post("A seed run completed.")); got != row.next {
				t.Errorf("the count of the ordinary comment after it = %s, want %s", got, row.next)
			}
		})
	}
	t.Run("ordinary comments still count", func(t *testing.T) {
		post := newPost(t)
		for want := 1; want <= 12; want++ {
			if got := post("Another ordinary comment."); got == nil {
				t.Fatalf("ordinary comment: count absent, want %d", want)
			} else if *got != want {
				t.Fatalf("ordinary comment: count = %d, want %d", *got, want)
			}
		}
		if got := post(record); got != nil {
			t.Fatalf("record after ordinary comments: count = %d, want absent", *got)
		}
		if got := post("Discussion\n" + record); got == nil {
			t.Fatal("record mentioned on a later line: count absent, want 13")
		} else if *got != 13 {
			t.Fatalf("record mentioned on a later line: count = %d, want 13", *got)
		}
		shortRecord := "Accepted for the merge train: example-org/sample-project#42 at 01234567"
		if got := post(shortRecord); got == nil {
			t.Fatal("incomplete record: count absent, want 14")
		} else if *got != 14 {
			t.Fatalf("incomplete record: count = %d, want 14", *got)
		}
	})
}

func TestWriteAdviceCountsSessionWritesSinceLastHumanEvent(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held(), Settle: apitest.PastTheRun})
	apitest.CreateAdviceProject(t, handler, "COUNT")
	spec := "# Count\n"
	issue := testserver.CreateAdviceIssue(t, handler, "COUNT", "Count writes", &spec)
	actor := apitest.AdviceSessionActor("session-counter")
	path := "/api/v1/issues/" + issue.Key + "/messages"

	for want := 1; want <= 3; want++ {
		response := apitest.SessionRequest(t, handler, http.MethodPost, path, map[string]any{
			"body": "session message", "actor": actor,
		})
		advice := testserver.AdviceFromResponse(t, response.Code, response.Body.String())
		if advice.SessionWritesSinceHuman != want {
			t.Fatalf("message %d count = %d, want %d", want, advice.SessionWritesSinceHuman, want)
		}
	}

	humanComment := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]string{
		"body": "human response",
	}, "alice")
	if advice := testserver.AdviceFromResponse(t, humanComment.Code, humanComment.Body.String()); advice.SessionWritesSinceHuman != 0 {
		t.Fatalf("human comment count = %d, want 0", advice.SessionWritesSinceHuman)
	}
	afterComment := apitest.SessionRequest(t, handler, http.MethodPost, path, map[string]any{"body": "after comment", "actor": actor})
	if advice := testserver.AdviceFromResponse(t, afterComment.Code, afterComment.Body.String()); advice.SessionWritesSinceHuman != 1 {
		t.Fatalf("count after human comment = %d, want 1", advice.SessionWritesSinceHuman)
	}

	patch := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice")
	if advice := testserver.AdviceFromResponse(t, patch.Code, patch.Body.String()); advice.SessionWritesSinceHuman != 0 {
		t.Fatalf("human patch count = %d, want 0", advice.SessionWritesSinceHuman)
	}
	afterPatch := apitest.SessionRequest(t, handler, http.MethodPost, path, map[string]any{"body": "after patch", "actor": actor})
	if advice := testserver.AdviceFromResponse(t, afterPatch.Code, afterPatch.Body.String()); advice.SessionWritesSinceHuman != 1 {
		t.Fatalf("count after human patch = %d, want 1", advice.SessionWritesSinceHuman)
	}

	reset := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]string{"body": "reset before ask"}, "alice")
	if reset.Code != http.StatusCreated {
		t.Fatalf("reset comment: status=%d body=%s", reset.Code, reset.Body.String())
	}
	ask := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Does an ask count?", "actor": actor,
	})
	if advice := testserver.AdviceFromResponse(t, ask.Code, ask.Body.String()); advice.SessionWritesSinceHuman != 1 {
		t.Fatalf("ask.opened count = %d, want 1", advice.SessionWritesSinceHuman)
	}

	reset = apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]string{"body": "reset before system"}, "alice")
	if reset.Code != http.StatusCreated {
		t.Fatalf("second reset comment: status=%d body=%s", reset.Code, reset.Body.String())
	}
	beforeSystem := apitest.SessionRequest(t, handler, http.MethodPost, path, map[string]any{"body": "before system", "actor": actor})
	if advice := testserver.AdviceFromResponse(t, beforeSystem.Code, beforeSystem.Body.String()); advice.SessionWritesSinceHuman != 1 {
		t.Fatalf("count before system event = %d, want 1", advice.SessionWritesSinceHuman)
	}
	appendAdviceSystemEvent(t, database, issue.Key)
	afterSystem := apitest.SessionRequest(t, handler, http.MethodPost, path, map[string]any{"body": "after system", "actor": actor})
	if advice := testserver.AdviceFromResponse(t, afterSystem.Code, afterSystem.Body.String()); advice.SessionWritesSinceHuman != 2 {
		t.Fatalf("system event changed count: got %d, want 2", advice.SessionWritesSinceHuman)
	}
}

func appendAdviceSystemEvent(t *testing.T, database *store.Store, issueKey string) {
	t.Helper()
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin system event: %v", err)
	}
	defer tx.Rollback(context.Background())
	broker := events.NewBroker()
	if _, err := broker.Append(context.Background(), tx, core.OwnerEventForTest(core.IssueOwnerForTest(issueKey),
		model.CheckStateChangedEventType, model.CheckStatesActor, model.CheckStateChangedEventPayload{Issue: issueKey},
	)); err != nil {
		t.Fatalf("append system event: %v", err)
	}
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit system event: %v", err)
	}
}

func TestWriteAdviceListsOnlyCallersOpenAsksAndExcludesCreatedAsk(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateAdviceProject(t, handler, "ASKS")
	spec := "# Asks\n"
	issue := testserver.CreateAdviceIssue(t, handler, "ASKS", "Open asks", &spec)
	actorA := apitest.AdviceSessionActor("session-a")
	actorB := apitest.AdviceSessionActor("session-b")

	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which option?", "actor": actorA,
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", created.Code, created.Body.String())
	}
	var askResponse struct {
		ID     string                      `json:"id"`
		Advice *testserver.TestWriteAdvice `json:"advice"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &askResponse); err != nil {
		t.Fatalf("decode created ask: %v", err)
	}
	if askResponse.Advice == nil || len(askResponse.Advice.YourOpenAsks) != 0 || askResponse.Advice.YourOpenAsks == nil {
		t.Fatalf("created ask advice = %#v, want non-nil empty your_open_asks", askResponse.Advice)
	}

	messagePath := "/api/v1/issues/" + issue.Key + "/messages"
	messageA := apitest.SessionRequest(t, handler, http.MethodPost, messagePath, map[string]any{"body": "from A", "actor": actorA})
	adviceA := testserver.AdviceFromResponse(t, messageA.Code, messageA.Body.String())
	if len(adviceA.YourOpenAsks) != 1 || adviceA.YourOpenAsks[0].ID != askResponse.ID || adviceA.YourOpenAsks[0].Question != "Which option?" {
		t.Fatalf("session A open asks = %#v", adviceA.YourOpenAsks)
	}

	messageB := apitest.SessionRequest(t, handler, http.MethodPost, messagePath, map[string]any{"body": "from B", "actor": actorB})
	adviceB := testserver.AdviceFromResponse(t, messageB.Code, messageB.Body.String())
	if len(adviceB.YourOpenAsks) != 0 || adviceB.YourOpenAsks == nil {
		t.Fatalf("session B open asks = %#v, want []", adviceB.YourOpenAsks)
	}

	resolved := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askResponse.ID+"/resolve", map[string]any{
		"kind": "resolved", "reason": "Decided elsewhere", "actor": actorA,
	})
	if resolved.Code != http.StatusOK {
		t.Fatalf("resolve ask: status=%d body=%s", resolved.Code, resolved.Body.String())
	}
	afterResolve := apitest.SessionRequest(t, handler, http.MethodPost, messagePath, map[string]any{"body": "after resolve", "actor": actorA})
	adviceAfterResolve := testserver.AdviceFromResponse(t, afterResolve.Code, afterResolve.Body.String())
	if len(adviceAfterResolve.YourOpenAsks) != 0 || adviceAfterResolve.YourOpenAsks == nil {
		t.Fatalf("resolved ask remains in advice: %#v", adviceAfterResolve.YourOpenAsks)
	}
}

func TestWriteAdviceLimitsOpenAsksToTwoOldest(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held(), Settle: apitest.PastTheRun})
	apitest.CreateAdviceProject(t, handler, "LIMIT")
	spec := "# Limited advice\n"
	issue := testserver.CreateAdviceIssue(t, handler, "LIMIT", "Limit open asks", &spec)
	actor := apitest.AdviceSessionActor("session-limit")
	ids := make([]string, 0, 3)
	for _, question := range []string{"First?", "Second?", "Third?"} {
		response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
			"question": question, "actor": actor,
		})
		if response.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", question, response.Code, response.Body.String())
		}
		var created struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
			t.Fatalf("decode %q: %v", question, err)
		}
		ids = append(ids, created.ID)
	}

	message := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "show blockers", "actor": actor,
	})
	advice := testserver.AdviceFromResponse(t, message.Code, message.Body.String())
	if len(advice.YourOpenAsks) != 2 ||
		advice.YourOpenAsks[0].ID != ids[0] ||
		advice.YourOpenAsks[1].ID != ids[1] {
		t.Fatalf("open asks = %#v, want the two oldest ids %q, %q", advice.YourOpenAsks, ids[0], ids[1])
	}
}

func TestWriteAdviceReportsIssueStatusAtWriteTime(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateAdviceProject(t, handler, "STATUS")
	spec := "# Status\n"
	issue := testserver.CreateAdviceIssue(t, handler, "STATUS", "Status advice", &spec)
	actor := apitest.AdviceSessionActor("session-status")
	path := "/api/v1/issues/" + issue.Key + "/messages"

	triage := apitest.SessionRequest(t, handler, http.MethodPost, path, map[string]any{"body": "triage write", "actor": actor})
	if advice := testserver.AdviceFromResponse(t, triage.Code, triage.Body.String()); advice.IssueStatus != "triage" {
		t.Fatalf("triage message status = %q", advice.IssueStatus)
	}
	patched := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "in_progress"}, "alice")
	if advice := testserver.AdviceFromResponse(t, patched.Code, patched.Body.String()); advice.IssueStatus != "in_progress" {
		t.Fatalf("patch status = %q", advice.IssueStatus)
	}
	edited := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops":   []map[string]string{{"op": "replace", "find": "Status", "with": "Progress"}},
		"actor": actor,
	})
	editAdvice := testserver.AdviceFromResponse(t, edited.Code, edited.Body.String())
	if editAdvice.IssueStatus != "in_progress" || editAdvice.DecisionBlocks != nil {
		t.Fatalf("edit advice = %#v, want in-progress status without decision_blocks", editAdvice)
	}
	if editAdvice.DecisionBlocksAdded == nil || *editAdvice.DecisionBlocksAdded != 0 {
		t.Fatalf("edit advice = %#v, want zero added ask blocks after replacing text", editAdvice)
	}
	testserver.NewTourContractOf(t, core.ApiV1ForTest).Hold(t, testserver.TableRoute(t, "POST /api/v1/artifacts/{id}/edits"), edited)
	inProgress := apitest.SessionRequest(t, handler, http.MethodPost, path, map[string]any{"body": "in-progress write", "actor": actor})
	if advice := testserver.AdviceFromResponse(t, inProgress.Code, inProgress.Body.String()); advice.IssueStatus != "in_progress" {
		t.Fatalf("post-patch message status = %q", advice.IssueStatus)
	}
}

type decisionBlockInsert struct {
	Name     string   `json:"name"`
	Markdown string   `json:"markdown"`
	Asks     []string `json:"asks"`
}

func readDecisionBlockInserts(t *testing.T) []decisionBlockInsert {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("../../testdata", "decision-block-inserts.json"))
	if err != nil {
		t.Fatalf("read the decision-block table: %v", err)
	}
	var rows []decisionBlockInsert
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("decode the decision-block table: %v", err)
	}
	if len(rows) == 0 {
		t.Fatal("the decision-block table holds no row")
	}
	return rows
}

func TestWriteAdviceAnswersWhoOwnsTheIssuesStatus(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	actor := apitest.AdviceSessionActor("session-owner")

	parent := testserver.LabelledIssueKey(t, handler, "OWNED", "Split the billing worker", []string{"legion"}, "")
	child := testserver.LabelledIssueKey(t, handler, "OWNED", "Draft an invoice renderer", nil, parent)
	for _, want := range []struct {
		name    string
		key     string
		managed bool
	}{
		{"the legion label", testserver.LabelledIssueKey(t, handler, "OWNED", "Rotate the certificates", []string{"legion"}, ""), true},
		{"the label as Legion", testserver.LabelledIssueKey(t, handler, "OWNED", "Back up the volume", []string{"Legion"}, ""), true},
		{"a child under a labelled parent", child, true},
		{"a grandchild under a labelled root", testserver.LabelledIssueKey(t, handler, "OWNED", "Number the invoices", nil, child), true},
		{"the label as LEGION", testserver.LabelledIssueKey(t, handler, "OWNED", "Drain the queue", []string{"LEGION"}, ""), true},
		{"no such label on it or above it", testserver.LabelledIssueKey(t, handler, "OWNED", "Tidy the checklist", []string{"infra"}, ""), false},
	} {
		t.Run(want.name, func(t *testing.T) {
			written := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+want.key+"/messages", map[string]any{
				"body": "session write", "actor": actor,
			})
			advice := testserver.AdviceFromResponse(t, written.Code, written.Body.String())
			if advice.LegionManagedStatus == nil || *advice.LegionManagedStatus != want.managed {
				t.Fatalf("advice legion_managed_status = %#v, want %v", advice.LegionManagedStatus, want.managed)
			}
		})
	}

	human := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+parent+"/messages", map[string]any{
		"body": "human write",
	}, "alice")
	if human.Code != http.StatusCreated {
		t.Fatalf("human message: status=%d body=%s", human.Code, human.Body.String())
	}
	if _, asked := apitest.RawAdviceFields(t, "a human write", human.Body.String())["legion_managed_status"]; asked {
		t.Fatalf("human write advice carried legion_managed_status: %s", human.Body.String())
	}
}

func TestWriteAdviceLeavesWhoOwnsTheStatusUnaskedPastTriage(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	key := testserver.LabelledIssueKey(t, handler, "PAST", "Already under way", []string{"legion"}, "")
	moved := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{
		"status": "in_progress",
	}, "alice")
	if moved.Code != http.StatusOK {
		t.Fatalf("move the issue out of triage: status=%d body=%s", moved.Code, moved.Body.String())
	}

	written := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/messages", map[string]any{
		"body": "session write", "actor": apitest.AdviceSessionActor("session-past-triage"),
	})
	if advice := testserver.AdviceFromResponse(t, written.Code, written.Body.String()); advice.IssueStatus != "in_progress" {
		t.Fatalf("advice issue_status = %q, want in_progress", advice.IssueStatus)
	}
	if _, asked := apitest.RawAdviceFields(t, "a write past triage", written.Body.String())["legion_managed_status"]; asked {
		t.Fatalf("a write past triage asked who owns the status: %s", written.Body.String())
	}
}

func TestWriteAdviceKeepsItsFieldsWhenTheLegionWalkFails(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewFailingAdviceHandler(t, "legion_managed_status", 0)
	apitest.CreateAdviceProject(t, handler, "WALK")
	spec := "# Walk failure\n"
	issue := testserver.CreateAdviceIssue(t, handler, "WALK", "Failed label walk", &spec)
	actor := apitest.AdviceSessionActor("session-walk")

	asked := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which transport?", "actor": actor,
	})
	if asked.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", asked.Code, asked.Body.String())
	}
	askID := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, asked).ID

	written := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "the walk is not the advice", "actor": actor,
	})
	advice := testserver.AdviceFromResponse(t, written.Code, written.Body.String())
	if advice.IssueStatus != "triage" {
		t.Fatalf("advice issue_status = %q, want triage: %s", advice.IssueStatus, written.Body.String())
	}
	if advice.SessionWritesSinceHuman != 2 {
		t.Fatalf("advice session_writes_since_human = %d, want 2: %s", advice.SessionWritesSinceHuman, written.Body.String())
	}
	if len(advice.YourOpenAsks) != 1 || advice.YourOpenAsks[0].ID != askID {
		t.Fatalf("advice your_open_asks = %#v, want the open ask %q", advice.YourOpenAsks, askID)
	}
	if _, answered := apitest.RawAdviceFields(t, "a write whose walk failed", written.Body.String())["legion_managed_status"]; answered {
		t.Fatalf("a failed walk must omit legion_managed_status rather than answer it: %s", written.Body.String())
	}
}

func TestDocumentEditAdviceCountsTheAskBlocksTheEditAdded(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateAdviceProject(t, handler, "ADDED")
	const spec = "# Spec\n\nPick a transport.\n\n:::ask{#decision urgency=\"high\"}\nWhich transport?\n:::\n\nContext ends with no drift.\n"
	insert := func(markdown string) func(t *testing.T, artifactID string) []map[string]any {
		return func(*testing.T, string) []map[string]any {
			return []map[string]any{{"op": "insert", "markdown": markdown, "after": "end"}}
		}
	}
	type addedCase struct {
		name  string
		ops   func(t *testing.T, artifactID string) []map[string]any
		added int
		asks  []string
	}
	var cases []addedCase
	for _, row := range readDecisionBlockInserts(t) {
		cases = append(cases, addedCase{name: row.Name, ops: insert(row.Markdown), added: len(row.Asks), asks: row.Asks})
	}
	for _, test := range append(cases, []addedCase{
		{name: "a retype into an ask block", ops: func(t *testing.T, artifactID string) []map[string]any {
			blocks := apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/blocks", nil, "alice"))
			for _, block := range blocks {
				if block.Type == "paragraph" {
					return []map[string]any{{"op": "retype", "block": block.ID, "type": "ask", "attributes": map[string]any{"urgency": "high"}}}
				}
			}
			t.Fatalf("blocks = %#v, want a paragraph", blocks)
			return nil
		}, added: 1},
		{name: "a move of an ask block", ops: func(*testing.T, string) []map[string]any {
			return []map[string]any{{"op": "move", "block": "decision", "after": "no drift."}}
		}, added: 0},
		{name: "a reworded ask block", ops: func(*testing.T, string) []map[string]any {
			return []map[string]any{{"op": "replace", "find": "Which transport?", "with": "Which wire transport?"}}
		}, added: 0},
	}...) {
		for _, guarded := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, guarded=%t", test.name, guarded), func(t *testing.T) {
				specText := spec
				issue := testserver.CreateAdviceIssue(t, handler, "ADDED", test.name, &specText)
				body := map[string]any{"ops": test.ops(t, issue.PrimaryArtifactID)}
				if guarded {
					document := apitest.DecodeBody[apitest.DocumentPreconditionRead](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/text", nil, "alice"))
					body["precondition"] = map[string]string{"document": document.Token}
				}
				edited := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", body, "alice")
				advice := testserver.AdviceFromResponse(t, edited.Code, edited.Body.String())
				if advice.DecisionBlocksAdded == nil || *advice.DecisionBlocksAdded != test.added {
					t.Fatalf("decision_blocks_added = %v, want %d: %s", advice.DecisionBlocksAdded, test.added, edited.Body.String())
				}
				if advice.DecisionBlocks != nil || advice.IssueStatus != "triage" {
					t.Fatalf("edit advice = %#v, want the issue's status and no decision_blocks", advice)
				}
				if test.asks == nil {
					return
				}
				want := append([]string{"decision"}, test.asks...)
				var asks []string
				for _, block := range apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice")) {
					if block.Type == "ask" {
						asks = append(asks, block.ID)
					}
				}
				if !slices.Equal(asks, want) {
					t.Fatalf("ask blocks after the edit = %q, want %q", asks, want)
				}
			})
		}
	}

	upload := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/ADDED/artifacts", map[string]string{
		"name": "project-notes.md", "content": "# Notes\n\nBody.\n",
	}, "alice")
	if upload.Code != http.StatusCreated {
		t.Fatalf("project upload: status=%d body=%s", upload.Code, upload.Body.String())
	}
	document := apitest.DecodeBody[struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}](t, upload)
	edited := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.Artifact.ID+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "insert", "markdown": "> :::ask{#window}\n> Which deployment window?\n> :::", "after": "end"}},
	}, "alice")
	if edited.Code != http.StatusOK {
		t.Fatalf("project document edit: status=%d body=%s", edited.Code, edited.Body.String())
	}
	var raw struct {
		Advice map[string]json.RawMessage `json:"advice"`
	}
	if err := json.Unmarshal(edited.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode project document edit: %v", err)
	}
	checks, _ := apitest.DecisionBlockChecksOf(t, edited)
	if string(raw.Advice["decision_blocks_added"]) != "1" || len(checks) != 1 || checks[0].BlockID != "window" {
		t.Fatalf("project document edit advice = %v, want the count and the block's check alone", raw.Advice)
	}
}

func TestWriteAdviceOnIdempotentExternalIssueCreate(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateAdviceProject(t, handler, "EXTERNAL")
	first := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"external": "owner/repo#777", "project": "EXTERNAL",
	}, "alice")
	if first.Code != http.StatusCreated {
		t.Fatalf("first external create: status=%d body=%s", first.Code, first.Body.String())
	}
	ignoredSpec := ":::ask{#ignored urgency=\"med\" multiple=\"false\" state=\"open\"}\nIgnored?\n:::\n"
	second := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"external": "owner/repo#777",
		"project":  "EXTERNAL",
		"spec":     ignoredSpec,
	}, "alice")
	advice := testserver.AdviceFromResponse(t, second.Code, second.Body.String())
	if second.Code != http.StatusOK || advice.IssueStatus != "triage" || advice.YourOpenAsks == nil {
		t.Fatalf("idempotent external advice = %#v status=%d body=%s", advice, second.Code, second.Body.String())
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(second.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode idempotent external response: %v", err)
	}
	var rawAdvice map[string]json.RawMessage
	if err := json.Unmarshal(envelope["advice"], &rawAdvice); err != nil {
		t.Fatalf("decode idempotent external advice: %v", err)
	}
	if _, exists := rawAdvice["decision_blocks"]; exists {
		t.Fatalf("ignored spec produced decision_blocks: %s", second.Body.String())
	}
}

func TestWriteAdviceStaysBoundedOnLongIssueHistory(t *testing.T) {
	t.Parallel()
	probe := &adviceCountProbe{}
	handler, served, issueKey := adviceOnALongIssueHistory(t, probe)

	var setting string
	var plan []byte
	(*api.ServerAdviceQueryHookForTest(served)) = func(ctx context.Context, tx pgx.Tx, query string) error {
		switch query {
		case "session_writes_since_human":
			if err := tx.QueryRow(ctx, `show statement_timeout`).Scan(&setting); err != nil {
				return fmt.Errorf("read the count's statement_timeout: %w", err)
			}
			if _, err := tx.Exec(ctx, `set local statement_timeout = 0`); err != nil {
				return fmt.Errorf("lift statement_timeout for the count: %w", err)
			}
			probe.next.Store(store.ConnForTest(tx))
		case "your_open_asks":
			statement := probe.count.Load()
			if statement == nil {
				return errors.New("the session-write count sent no statement")
			}
			if err := tx.QueryRow(ctx, `explain (analyze, timing off, format json) `+statement.SQL, statement.Args...).Scan(&plan); err != nil {
				return fmt.Errorf("explain the session-write count: %w", err)
			}
			if _, err := tx.Exec(ctx, `select set_config('statement_timeout', $1, true)`, adviceStatementTimeout); err != nil {
				return fmt.Errorf("restore statement_timeout for the remaining advice: %w", err)
			}
		}
		return nil
	}

	response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/messages", map[string]any{
		"body": "bounded advice", "actor": apitest.AdviceSessionActor(adviceHistoryWriter),
	})
	if setting == "" {
		t.Fatal("the advice answered without running its count of the session's writes")
	}
	if setting != adviceStatementTimeout {
		t.Fatalf("the advice counted the session's writes under statement_timeout %q, want the %s writeAdvice sets", setting, adviceStatementTimeout)
	}
	advice := testserver.AdviceFromResponse(t, response.Code, response.Body.String())
	if advice.SessionWritesSinceHuman != contracts.SessionWritesSinceHumanMax {
		t.Fatalf("session write count = %d after %d writes, want the cap, %d", advice.SessionWritesSinceHuman, adviceHistoryEvents+1, contracts.SessionWritesSinceHumanMax)
	}
	if len(plan) == 0 {
		t.Fatal("the advice answered without checking its session-write count's plan")
	}
	requireAdviceCountThroughItsIndexes(t, explaintest.OnePlan(t, plan), "the count a session's write sends")
}

const (
	adviceHistoryWriter    = "session-performance"
	adviceHistoryEvents    = 5000
	adviceStatementTimeout = "500ms"
)

func adviceOnALongIssueHistory(t *testing.T, tracer pgx.QueryTracer) (http.Handler, *api.ServerForTest, string) {
	t.Helper()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Clock: clocktest.Held(), Settle: apitest.PastTheRun, Tracer: tracer,
	})
	apitest.CreateAdviceProject(t, handler, "PERF")
	other := testserver.CreateAdviceIssue(t, handler, "PERF", "Unrelated history", nil)
	seedAdviceHistory(t, database, other.Key, "session-unrelated", 2*adviceHistoryEvents)
	issue := testserver.CreateAdviceIssue(t, handler, "PERF", "Long event history", nil)
	seedAdviceHistory(t, database, issue.Key, adviceHistoryWriter, adviceHistoryEvents)
	if err := testdb.ExecSetupMaintenance(testwait.Context(t), database.Pool, `analyze events`); err != nil {
		t.Fatalf("analyze events: %v", err)
	}
	return handler, served, issue.Key
}

type adviceCountProbe struct {
	next  atomic.Pointer[pgx.Conn]
	count atomic.Pointer[pgx.TraceQueryStartData]
}

func (p *adviceCountProbe) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if p.next.CompareAndSwap(conn, nil) {
		p.count.Store(&data)
	}
	return ctx
}

func (*adviceCountProbe) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func seedAdviceHistory(t *testing.T, database *store.Store, issueKey, actor string, count int) {
	t.Helper()
	ctx := testwait.Context(t)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin event seed: %v", err)
	}
	defer tx.Rollback(context.Background())
	if err := store.LockOwner(ctx, tx, store.IssueOwner(issueKey)); err != nil {
		t.Fatalf("lock issue for event seed: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		with advanced as (
			update issues set last_seq = last_seq + $2 where key = $1 returning last_seq
		), written as (
			insert into events (issue_key, seq, type, actor, payload, notify)
			select $1, last_seq - $2 + ordinal, 'message.created',
			       jsonb_build_object('kind', 'session', 'id', $3::text), '{}'::jsonb, false
			from advanced cross join generate_series(1, $2::int) ordinal
			returning id
		)
		insert into event_delivery_state (id, published_at) select id, now() from written
	`, issueKey, count, actor); err != nil {
		t.Fatalf("seed events for %s: %v", issueKey, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit event seed: %v", err)
	}
}

func TestAnEditReadsItsDocumentsReviewAndApprovalRequestOnce(t *testing.T) {
	t.Parallel()
	const most = 47
	counter := &testserver.RoundTrips{}
	options, _ := testserver.TracedIssueReadOptions(t, counter)
	handler, _, _ := testserver.NewTestServer(t, options)
	apitest.CreateAdviceProject(t, handler, "READONCE")
	spec := "# Plain\n\nNobody has reviewed this.\n"
	issue := testserver.CreateAdviceIssue(t, handler, "READONCE", "Edited twice", &spec)
	edit := func(ctx context.Context, line string) {
		t.Helper()
		body, err := json.Marshal(map[string]any{
			"actor": apitest.AdviceSessionActor("session-read-once"),
			"ops":   []map[string]any{{"op": "insert", "markdown": line, "after": "end"}},
		})
		if err != nil {
			t.Fatalf("encode the edit: %v", err)
		}
		request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer agent-token")
		edited := httptest.NewRecorder()
		handler.ServeHTTP(edited, request)
		advice := testserver.AdviceFromResponse(t, edited.Code, edited.Body.String())
		if advice.SupersededApproval != nil || advice.MovedApprovalRequest != nil {
			t.Fatalf("advice = %#v, want no approval and no request: the document has neither", advice)
		}
	}
	edit(context.Background(), "The session's first line.")
	counter.Take()
	edit(context.WithValue(context.Background(), apitest.CountedRead{}, true), "Its second line.")
	trips, batched := counter.TakeBatched()
	sent := slices.Concat(trips, batched)
	for what, text := range map[string]string{"newest review": "from artifact_reviews", "open approval request": "a.kind = 'approval' and"} {
		reads := 0
		for _, statement := range sent {
			if strings.Contains(statement, text) {
				reads++
			}
		}
		if reads != 1 {
			t.Errorf("the edit read its document's %s %d times, want once", what, reads)
		}
	}
	if len(trips) > most {
		t.Errorf("the edit made %d round trips, want at most %d:\n%s", len(trips), most, strings.Join(apitest.RoundTripLines(trips), "\n"))
	}
}

func TestWriteAdviceFailureDoesNotAbortWrite(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewFailingAdviceHandler(t, "session_writes_since_human", 0)
	apitest.CreateAdviceProject(t, handler, "FAIL")
	spec := "# Failure isolation\n"
	issue := testserver.CreateAdviceIssue(t, handler, "FAIL", "Advice failure", &spec)

	response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "must still commit", "actor": apitest.AdviceSessionActor("session-failure"),
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("message with failed advice: status=%d body=%s", response.Code, response.Body.String())
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode failure-isolated response: %v", err)
	}
	if _, exists := body["advice"]; exists {
		t.Fatalf("failed advice query still emitted advice: %s", response.Body.String())
	}
	var messages int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from messages where issue_key = $1 and body = 'must still commit'
	`, issue.Key).Scan(&messages); err != nil {
		t.Fatalf("count committed messages: %v", err)
	}
	if messages != 1 {
		t.Fatalf("committed messages = %d, want 1", messages)
	}
}

func TestDocumentEditAdviceKeepsCountWhenIssueAdviceFails(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewFailingAdviceHandler(t, "session_writes_since_human", 0)
	apitest.CreateAdviceProject(t, handler, "COUNT")
	spec := "# Count-only advice\n"
	issue := testserver.CreateAdviceIssue(t, handler, "COUNT", "Failed issue advice", &spec)

	edited := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops":   []map[string]string{{"op": "insert", "markdown": ":::ask{#window}\nWhich deployment window?\n:::", "after": "end"}},
		"actor": apitest.AdviceSessionActor("session-count-only"),
	})
	advice := testserver.AdviceFromResponse(t, edited.Code, edited.Body.String())
	if advice.DecisionBlocksAdded == nil || *advice.DecisionBlocksAdded != 1 {
		t.Fatalf("edit advice = %#v, want one added ask block: %s", advice, edited.Body.String())
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(edited.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode count-only edit response: %v", err)
	}
	var rawAdvice map[string]json.RawMessage
	if err := json.Unmarshal(body["advice"], &rawAdvice); err != nil {
		t.Fatalf("decode count-only advice: %v body=%s", err, edited.Body.String())
	}
	checks, _ := apitest.DecisionBlockChecksOf(t, edited)
	if len(rawAdvice) != 2 || len(checks) != 1 || checks[0].BlockID != "window" || checks[0].Suggestions == nil {
		t.Fatalf("count-only advice fields = %#v, want decision_blocks_added and the block's check alone", rawAdvice)
	}
}

func TestACommentAnswerThatCountsNoBlocksHoldsToTheV1Document(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateAdviceProject(t, handler, "HOLDS")
	issue := testserver.CreateAdviceIssue(t, handler, "HOLDS", "A comment answer", nil)
	response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "A comment that changes no document.", "actor": apitest.AdviceSessionActor("session-holds"),
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("comment: status=%d body=%s", response.Code, response.Body.String())
	}
	advice := apitest.RawAdviceFields(t, "the comment answer", response.Body.String())
	if advice["issue_status"] == nil {
		t.Fatalf("the comment answer's advice is %s, want the issue's status in it", response.Body.String())
	}
	for _, member := range []string{"decision_blocks", "decision_blocks_added"} {
		if _, sent := advice[member]; sent {
			t.Fatalf("the comment answer's advice holds %s, and this test needs an answer that leaves it out: %s", member, response.Body.String())
		}
	}
	testserver.NewTourContractOf(t, core.ApiV1ForTest).Hold(t, testserver.TableRoute(t, "POST /api/v1/issues/{key}/comments"), response)
}
