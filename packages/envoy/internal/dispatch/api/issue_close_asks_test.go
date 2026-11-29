package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Closing an issue withdraws every open ask it holds, whoever closes it: each is recorded resolved
// as withdrawn by the close, naming the closer, and stops reading open in the documents too.
// Reopening the issue opens exactly those asks again.

// closeDecision is the decision block the closing tests' spec holds, and a copy of it a second
// document of the issue holds.
const closeDecision = "Context\n\n:::ask{#close-decision urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n"

// closeAsksFixture is an issue holding one open ask of every kind - a plain ask waiting on a
// person, a plain ask waiting on its agent, a decision block in the spec with a copy of it in a
// second document, an approval request on the spec - beside an answered and a retracted ask.
type closeAsksFixture struct {
	handler   http.Handler
	database  *store.Store
	documents *docs.Service
	// documentClock is the fake the document service settles on, nil for the real clock: the
	// clock a test of the fixture hands the waits that take clocks.
	documentClock *clocktest.Fake
	issue         string
	spec          string
	copy          string
	// open are the open asks: the person's, the agent's, the decision block's, the approval's.
	personAsk, agentAsk, blockAsk, approvalAsk string
	answeredAsk, retractedAsk                  string
}

func (f closeAsksFixture) open() []string {
	return []string{f.personAsk, f.agentAsk, f.blockAsk, f.approvalAsk}
}

// newCloseAsksFixture is newCloseAsksFixtureSettlingAfter with a settle delay of 20 ms on the real
// clock: the settlement a write arms runs while the test does.
func newCloseAsksFixture(t *testing.T) closeAsksFixture {
	t.Helper()
	return newCloseAsksFixtureSettlingAfter(t, 20*time.Millisecond)
}

// newCloseAsksFixtureSettlingAfter is closeAsksFixture over a document service whose settle delay
// is settle, on the real clock. Given clocks' one fake, the service runs on it (docs.Deps.Clock)
// and production's settle (docs.DefaultSettle), which a wait moves the fake through, so settle must
// be zero; more than one clock fails the test, since the service runs on one. The server is
// registered with that fake (registerQuietServerUntil), so awaitSettled moves it, and the fixture's
// own waits for the spec's block and the copy's text move it too. Wherever the fixture needs a
// settlement it runs it itself (SettleIssueDocuments), so it is built the same whatever the delay
// or the clock, and it leaves no document owing one.
func newCloseAsksFixtureSettlingAfter(t *testing.T, settle time.Duration, clocks ...*clocktest.Fake) closeAsksFixture {
	t.Helper()
	if len(clocks) > 1 {
		t.Fatalf("newCloseAsksFixtureSettlingAfter: given %d clocks, want at most one, the document service's", len(clocks))
	}
	var documentClock *clocktest.Fake
	if len(clocks) == 1 {
		documentClock = clocks[0]
		if settle != 0 {
			t.Fatalf("newCloseAsksFixtureSettlingAfter sets settle %s beside a fake document clock: a fixture on a fake settle clock runs production's settle, so leave settle zero", settle)
		}
	}
	var documents *docs.Service
	handler, database, _, served := newInteractionServer(t, func(database *store.Store) docs.API {
		deps := docs.Deps{Store: database, Settle: settle}
		if documentClock != nil {
			deps.Clock = documentClock
		}
		documents = docs.New(deps)
		t.Cleanup(func() { _ = docstest.Shutdown(t, testwait.Context(t), documents) })
		return documents
	})
	registerQuietServerUntil(t.Cleanup, database, served, documents, documentClock)
	issue := createInteractionIssue(t, handler, "TEST", "Closing with asks", closeDecision)
	f := closeAsksFixture{handler: handler, database: database, documents: documents, documentClock: documentClock, issue: issue.Key, spec: issue.PrimaryArtifactID}
	settleDocuments := func(what string) {
		t.Helper()
		if err := documents.SettleIssueDocuments(context.Background(), f.issue); err != nil {
			t.Fatalf("settle %s: %v", what, err)
		}
	}
	settleDocuments("the spec")
	awaitIndexedAskBlock(t, handler, f.spec, "close-decision", "Ship it?", clocks...)
	f.blockAsk = requireBlockAsk(t, handler, f.issue, f.spec, "close-decision")
	uploaded := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+f.issue+"/artifacts", map[string]any{
		"actor": sessionActor(), "name": "spec-record.md", "content": closeDecision,
	})
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the copy: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	f.copy = decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
	settleDocuments("the copy")
	awaitDocumentText(t, handler, f.copy, "the copy of the open decision", contains(
		`#close-decision urgency="med" multiple="false" state="open" copied_from="`+f.blockAsk+`"`,
	), nil, clocks...)
	awaitSettled(t, database, f.spec, f.copy)
	f.approvalAsk = requestApproval(t, handler, f.spec).ID

	f.personAsk = createSessionAsk(t, handler, f.issue, "Which region?")
	f.agentAsk = createSessionAsk(t, handler, f.issue, "Which owner?")
	if reply := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments", map[string]any{
		"body": "Who are the candidates?", "ask_id": f.agentAsk,
	}, "alice"); reply.Code != http.StatusCreated {
		t.Fatalf("reply to the agent's ask: status=%d body=%s", reply.Code, reply.Body.String())
	}
	f.answeredAsk = createSessionAsk(t, handler, f.issue, "Ship on Monday?")
	if answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+f.answeredAsk+"/answer", map[string]any{
		"text": "Yes.",
	}, "alice"); answered.Code != http.StatusOK {
		t.Fatalf("answer: status=%d body=%s", answered.Code, answered.Body.String())
	}
	f.retractedAsk = createSessionAsk(t, handler, f.issue, "Still needed?")
	if retracted := sessionRequest(t, handler, http.MethodPost, "/api/v1/asks/"+f.retractedAsk+"/resolve", map[string]any{
		"kind": "retracted", "reason": "Not needed.", "actor": sessionActor(),
	}); retracted.Code != http.StatusOK {
		t.Fatalf("retract: status=%d body=%s", retracted.Code, retracted.Body.String())
	}
	for ask, want := range map[string]string{f.personAsk: "human", f.agentAsk: "agent", f.blockAsk: "human", f.approvalAsk: "human"} {
		if got := readBlockAsk(t, handler, ask); got.State != "open" || got.WaitingOn != want {
			t.Fatalf("ask %s = %s waiting on %q, want open waiting on %s", ask, got.State, got.WaitingOn, want)
		}
	}
	settleDocuments("the issue's documents")
	awaitSettled(t, database, f.spec, f.copy)
	return f
}

// closer is one of the writers that close issues, as their requests reach PATCH
// /api/v1/issues/{key}.
type closer struct {
	name  string
	actor model.Actor
	send  func(t *testing.T, handler http.Handler, issue string, body map[string]any) *httptest.ResponseRecorder
}

var closers = []closer{
	{
		name:  "a person",
		actor: model.Actor{Kind: "user", ID: "alice"},
		send: func(t *testing.T, handler http.Handler, issue string, body map[string]any) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, body, "alice")
		},
	},
	sessionCloser("an agent session", "session-0123456789abcdef"),
	// The Legion daemon's request (packages/daemon/internal/dispatch/client.go SetStatus).
	sessionCloser("the Legion daemon", "legion-daemon:TEST"),
}

func sessionCloser(name, id string) closer {
	return closer{
		name:  name,
		actor: model.Actor{Kind: "session", ID: id},
		send: func(t *testing.T, handler http.Handler, issue string, body map[string]any) *httptest.ResponseRecorder {
			withActor := map[string]any{"actor": map[string]any{"kind": "session", "id": id}}
			for key, value := range body {
				withActor[key] = value
			}
			return sessionRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, withActor)
		},
	}
}

// Closing an issue withdraws its open asks and writes their blocks resolved into the issue's
// documents, and the settlement that write leaves owed runs on the closed issue: it saves one
// version of each document showing the blocks resolved, which notifies nobody, and changes no ask
// row, no answer or review, and appends no ask event. Reopening restores exactly the withdrawn
// asks and writes their blocks open again, and the settlement that leaves owed saves one more
// version of each document, equal to its live text. The document service's settle timer runs on a
// fake clock that, once the fixture is built, only awaitSettled moves, through the fixture's
// registration, and the test calls awaitSettled only right after a settlement it ran itself
// (SettleIssueDocuments, as the timer, the room's next load or the resumption would), so the test
// runs each settlement itself, and each read in between meets the issue as the write before it
// left it. The settlement's versions move the issue's sequence past the close's, so the reopen is
// sent against a read taken after that settlement, as a client that reads the issue before it
// writes sends it.
func TestClosingAnIssueWithdrawsItsOpenAsksAndReopeningRestoresThem(t *testing.T) {
	t.Parallel()
	for _, closer := range closers {
		t.Run(closer.name, func(t *testing.T) {
			t.Parallel()
			f := newCloseAsksFixtureSettlingAfter(t, 0, clocktest.New(time.Now()))
			ctx := context.Background()
			documents := []string{f.spec, f.copy}
			resolved := map[string]string{
				f.spec: `#close-decision urgency="med" multiple="false" state="resolved"`,
				f.copy: `#close-decision urgency="med" multiple="false" state="resolved" copied_from="` + f.blockAsk + `"`,
			}
			preClose := readIssueDetail(t, f.handler, f.issue)
			if len(preClose.OpenAsks) != 4 {
				t.Fatalf("open asks before the close = %d, want 4", len(preClose.OpenAsks))
			}
			settledRows := askRowTexts(t, f.database, f.answeredAsk, f.retractedAsk)
			versions := map[string][]string{}
			for _, document := range documents {
				versions[document] = versionHashes(t, f.database, document)
			}
			reviews := reviewCount(t, f.database, f.spec, f.copy)
			decisions := decisionEventCount(t, f.database, f.issue)
			openedBefore := map[string]int{}
			recordsBefore := map[string]model.Ask{}
			for _, ask := range f.open() {
				openedBefore[ask] = askEventCount(t, f.database, ask, "ask.opened")
				recordsBefore[ask] = readBlockAsk(t, f.handler, ask)
			}
			if inbox := inboxAskIDs(t, f.handler); !containsAll(inbox, f.open()) {
				t.Fatalf("inbox before the close = %v, want every open ask %v", inbox, f.open())
			}

			closed := closer.send(t, f.handler, f.issue, map[string]any{"status": "done"})
			if closed.Code != http.StatusOK {
				t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
			}
			response := decodeBody[model.Issue](t, closed)
			closedBy := latestEventActor(t, f.database, f.issue, "issue.closed")
			if closedBy.Kind != closer.actor.Kind || closedBy.ID != closer.actor.ID {
				t.Fatalf("issue.closed actor = %#v, want %s %s", closedBy, closer.actor.Kind, closer.actor.ID)
			}

			detail := readIssueDetail(t, f.handler, f.issue)
			if len(detail.OpenAsks) != 0 {
				t.Fatalf("open asks after the close = %d, want none", len(detail.OpenAsks))
			}
			if response.LastSeq != detail.LastSeq {
				t.Fatalf("close response last_seq = %d, a read of the issue answers %d", response.LastSeq, detail.LastSeq)
			}
			for _, ask := range f.open() {
				requireWithdrawn(t, f.handler, f.issue, ask, closedBy)
				if count := askEventCount(t, f.database, ask, "ask.resolved"); count != 1 {
					t.Fatalf("ask %s has %d ask.resolved events, want 1", ask, count)
				}
			}
			for _, document := range documents {
				requireLiveText(t, f.handler, document, resolved[document])
			}
			if got := askRowTexts(t, f.database, f.answeredAsk, f.retractedAsk); !reflect.DeepEqual(got, settledRows) {
				t.Fatalf("the answered and retracted asks changed:\n%v\nwant\n%v", got, settledRows)
			}
			if got := decisionEventCount(t, f.database, f.issue); got != decisions {
				t.Fatalf("the close appended %d answer or review events", got-decisions)
			}
			if got := reviewCount(t, f.database, f.spec, f.copy); got != reviews {
				t.Fatalf("the close wrote %d reviews", got-reviews)
			}
			if approval := readApproval(t, f.handler, f.spec).Approval; approval != nil && approval.State == "awaiting" {
				t.Fatalf("the spec's approval = %#v, want no request awaiting", approval)
			}
			for _, document := range documents {
				if got := versionHashes(t, f.database, document); !reflect.DeepEqual(got, versions[document]) {
					t.Fatalf("the close wrote versions of %s:\n%v\nwant\n%v", document, got, versions[document])
				}
			}

			// The settlement the close's write left owed, on the closed issue.
			asks := append(f.open(), f.answeredAsk, f.retractedAsk)
			rows := askRowTexts(t, f.database, asks...)
			askEvents := issueAskEventCount(t, f.database, f.issue)
			if err := f.documents.SettleIssueDocuments(ctx, f.issue); err != nil {
				t.Fatalf("settle the closed issue's documents: %v", err)
			}
			awaitSettled(t, f.database, documents...)
			for _, document := range documents {
				var version string
				versions[document], version = requireOneVersionMore(t, f.handler, f.database, document, versions[document])
				if !strings.Contains(version, resolved[document]) {
					t.Fatalf("the closed issue's settlement saved %s as:\n%s\nwant the block resolved: %s", document, version, resolved[document])
				}
			}
			requireQuietVersionEvents(t, f.database, f.issue, response.LastSeq, len(documents))
			if got := askRowTexts(t, f.database, asks...); !reflect.DeepEqual(got, rows) {
				t.Fatalf("the closed issue's settlement changed the asks:\n%v\nwant them as the close left them\n%v", got, rows)
			}
			if got := issueAskEventCount(t, f.database, f.issue); got != askEvents {
				t.Fatalf("the closed issue's settlement appended %d ask events", got-askEvents)
			}
			if got := decisionEventCount(t, f.database, f.issue); got != decisions {
				t.Fatalf("the closed issue's settlement appended %d answer or review events", got-decisions)
			}
			if got := reviewCount(t, f.database, f.spec, f.copy); got != reviews {
				t.Fatalf("the closed issue's settlement wrote %d reviews", got-reviews)
			}
			if approval := readApproval(t, f.handler, f.spec).Approval; approval != nil && approval.State == "awaiting" {
				t.Fatalf("the spec's approval after the closed issue's settlement = %#v, want no request awaiting", approval)
			}

			stale := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+f.issue, map[string]any{
				"status": "todo", "expected_sequence": preClose.LastSeq,
			}, "alice")
			if stale.Code != http.StatusConflict || !strings.Contains(stale.Body.String(), `"code":"ISSUE_CHANGED"`) {
				t.Fatalf("reopen against the pre-close sequence: status=%d body=%s", stale.Code, stale.Body.String())
			}
			settled := readIssueDetail(t, f.handler, f.issue)
			reopened := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+f.issue, map[string]any{
				"status": "todo", "expected_sequence": settled.LastSeq,
			}, "alice")
			if reopened.Code != http.StatusOK {
				t.Fatalf("reopen against the sequence read after the closed issue's settlement: status=%d body=%s", reopened.Code, reopened.Body.String())
			}
			reopenResponse := decodeBody[model.Issue](t, reopened)

			detail = readIssueDetail(t, f.handler, f.issue)
			if got, want := openAskIDs(detail), sorted(f.open()); !reflect.DeepEqual(got, want) {
				t.Fatalf("open asks after the reopen = %v, want exactly the withdrawn %v", got, want)
			}
			if reopenResponse.LastSeq != detail.LastSeq {
				t.Fatalf("reopen response last_seq = %d, a read of the issue answers %d", reopenResponse.LastSeq, detail.LastSeq)
			}
			for _, ask := range f.open() {
				got := readBlockAsk(t, f.handler, ask)
				before := recordsBefore[ask]
				if got.State != "open" || got.Resolution != nil || got.Answer != nil || got.WaitingOn != before.WaitingOn {
					t.Fatalf("restored ask %s = %s %#v waiting on %q, want open with no record waiting on %q",
						ask, got.State, got.Resolution, got.WaitingOn, before.WaitingOn)
				}
				if !reflect.DeepEqual(got.Approval, before.Approval) {
					t.Fatalf("restored ask %s approval = %#v, want %#v", ask, got.Approval, before.Approval)
				}
				if count := askEventCount(t, f.database, ask, "ask.opened"); count != openedBefore[ask]+1 {
					t.Fatalf("ask %s has %d ask.opened events, want %d", ask, count, openedBefore[ask]+1)
				}
				if actor := latestAskEventActor(t, f.database, ask, "ask.opened"); actor.Kind != "user" || actor.ID != "alice" {
					t.Fatalf("restoration of %s credited to %#v, want the reopener", ask, actor)
				}
			}
			if got := askRowTexts(t, f.database, f.answeredAsk, f.retractedAsk); !reflect.DeepEqual(got, settledRows) {
				t.Fatalf("the reopen changed the answered and retracted asks:\n%v\nwant\n%v", got, settledRows)
			}
			if approval := readApproval(t, f.handler, f.spec).Approval; approval == nil || approval.State != "awaiting" {
				t.Fatalf("the spec's approval after the reopen = %#v, want awaiting", approval)
			}
			requireLiveText(t, f.handler, f.spec, `#close-decision urgency="med" multiple="false" state="open"`)
			requireLiveText(t, f.handler, f.copy, `#close-decision urgency="med" multiple="false" state="open" copied_from="`+f.blockAsk+`"`)
			if inbox := inboxAskIDs(t, f.handler); !containsAll(inbox, f.open()) {
				t.Fatalf("inbox after the reopen = %v, want every restored ask %v", inbox, f.open())
			}
			// The settlement the reopen's write left owed: one more version of each document, the
			// blocks open again.
			if err := f.documents.SettleIssueDocuments(ctx, f.issue); err != nil {
				t.Fatalf("settle the reopened issue's documents: %v", err)
			}
			awaitSettled(t, f.database, documents...)
			for _, document := range documents {
				_, version := requireOneVersionMore(t, f.handler, f.database, document, versions[document])
				if live, _ := documentTexts(t, f.handler, document); version == "" || version != live {
					t.Fatalf("the reopened issue's settlement saved %s as:\n%s\nwant its live text:\n%s", document, version, live)
				}
			}
		})
	}
}

// failingSettlement is a document service whose settlement of an issue's documents before its
// close fails, leaving the blocks written since the last settlement without an ask.
type failingSettlement struct {
	docs.API
}

func (failingSettlement) SettleIssueDocuments(context.Context, string) error {
	return errors.New("settlement failed")
}

// A decision block written a moment before the close, which its settlement (its timer on a fake
// clock nothing moves) has not indexed, is still withdrawn by the close: the close settles the
// issue's documents first, so the block is an ask, credited to whoever wrote it. When that
// settlement fails, the block is no ask to withdraw, but the close still leaves it reading
// resolved, and the reopen's settlement opens it as its author's ask.
func TestClosingAnIssueWithdrawsADecisionBlockNotYetSettled(t *testing.T) {
	t.Parallel()
	for _, settlementFails := range []bool{false, true} {
		name := "settled by the close"
		if settlementFails {
			name = "settlement fails"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var documentService *docs.Service
			handler, _ := newInteractionHandler(t, func(database *store.Store) docs.API {
				// The service's clock is a fake that nothing moves and that is registered for no
				// wait (registerQuietServerUntil), so the settlement the block's write arms never
				// fires: the only settlements are the close's and the one this test runs.
				documentService = docs.New(docs.Deps{Store: database, Clock: clocktest.New(time.Now())})
				t.Cleanup(func() { _ = docstest.Shutdown(t, testwait.Context(t), documentService) })
				if settlementFails {
					return failingSettlement{API: documentService}
				}
				return documentService
			})
			issue := createInteractionIssue(t, handler, "TEST", "A late decision", "Context\n")
			edited := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
				"actor": sessionActor(),
				"ops": []map[string]string{{
					"op": "insert", "after": "end",
					"markdown": ":::ask{#late-decision urgency=\"high\" multiple=\"false\"}\nShip late?\n:::\n",
				}},
			})
			if edited.Code != http.StatusOK {
				t.Fatalf("write the decision block: status=%d body=%s", edited.Code, edited.Body.String())
			}
			if id := findBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "late-decision"); id != "" {
				t.Fatalf("the decision block is ask %s before any settlement", id)
			}
			closed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice")
			if closed.Code != http.StatusOK {
				t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
			}
			requireLiveText(t, handler, issue.PrimaryArtifactID, `#late-decision urgency="high" multiple="false" state="resolved"`)
			id := findBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "late-decision")
			if !settlementFails {
				if id == "" {
					t.Fatal("the close's settlement never indexed the decision block")
				}
				ask := readBlockAsk(t, handler, id)
				if ask.Author.Kind != "session" || ask.Author.ID != sessionActor()["id"] {
					t.Fatalf("withdrawn decision's author = %#v, want the session that wrote it", ask.Author)
				}
				requireWithdrawn(t, handler, issue.Key, id, model.Actor{Kind: "user", ID: "alice", Proven: true})
				return
			}
			if id != "" {
				t.Fatalf("the decision block is ask %s although its settlement failed", id)
			}
			if reopened := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
				t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
			}
			if err := documentService.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
				t.Fatalf("settle the reopened issue's documents: %v", err)
			}
			id = findBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "late-decision")
			if id == "" {
				t.Fatal("the reopen's settlement never indexed the decision block")
			}
			ask := readBlockAsk(t, handler, id)
			if ask.State != "open" || ask.Author.Kind != "session" || ask.Author.ID != sessionActor()["id"] {
				t.Fatalf("indexed decision = %s by %#v, want open by the session that wrote it", ask.State, ask.Author)
			}
			requireLiveText(t, handler, issue.PrimaryArtifactID, `#late-decision urgency="high" multiple="false" state="open"`)
		})
	}
}

// pastedCloseDecision is the spec's decision block as a browser's paste copies it, with the id
// and the state the block it copies carries.
const pastedCloseDecision = ":::ask{#close-decision urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n"

// A decision block a browser pasted a moment before the close repeats the id of the block it
// copies, so it is no ask until a settlement stamps it an id of its own. The close settles the
// issue's documents first, so the pasted block is an ask under a new id, withdrawn with the block
// it copies, each with a record naming the closer. When that settlement fails, the pasted block is
// no ask to withdraw, and a write addressed by its id lands on the block it copies; the close's
// sweep still leaves it reading resolved beside that block, and the reopen's settlement stamps it
// and opens it as a new ask, beside the restored one.
func TestClosingAnIssueWithdrawsADecisionBlockPastedUnderARepeatedID(t *testing.T) {
	t.Parallel()
	for _, settlementFails := range []bool{false, true} {
		name := "settled by the close"
		if settlementFails {
			name = "settlement fails"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var documentService *docs.Service
			handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
				// The service's clock is a fake that nothing moves and that is registered for no
				// wait (registerQuietServerUntil), so no timer's settlement stamps the pasted block
				// before the close: the only settlements are the ones this test and the close run,
				// and awaitSettled below only reads that the spec owes none after the first.
				documentService = docs.New(docs.Deps{Store: database, Identity: headerIdentity(database), Clock: clocktest.New(time.Now())})
				t.Cleanup(func() { _ = docstest.Shutdown(t, testwait.Context(t), documentService) })
				if settlementFails {
					return failingSettlement{API: documentService}
				}
				return documentService
			})
			issue := createInteractionIssue(t, handler, "TEST", "A pasted decision", closeDecision)
			if err := documentService.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
				t.Fatalf("settle the spec: %v", err)
			}
			awaitSettled(t, database, issue.PrimaryArtifactID)
			original := requireBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "close-decision")

			pasted, err := pmdoc.Parse(pastedCloseDecision)
			if err != nil {
				t.Fatal(err)
			}
			peer := connectBrowserPeer(t, documentService, issue.PrimaryArtifactID)
			peer.edit(t, func(tree *pmdoc.Node) error {
				tree.Children = append(tree.Children, pasted.Children...)
				return nil
			})
			peer.barrier(t)
			if live, _ := documentTexts(t, handler, issue.PrimaryArtifactID); strings.Count(live, `#close-decision urgency="med" multiple="false" state="open"`) != 2 {
				t.Fatalf("the document does not hold the pasted copy under the repeated id:\n%s", live)
			}
			if asks := documentBlockAsks(t, handler, issue.Key, issue.PrimaryArtifactID); len(asks) != 1 {
				t.Fatalf("the document holds %d asks before any settlement of the paste, want the spec's alone", len(asks))
			}

			closed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice")
			if closed.Code != http.StatusOK {
				t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
			}
			closer := model.Actor{Kind: "user", ID: "alice", Proven: true}
			requireWithdrawn(t, handler, issue.Key, original, closer)
			live, _ := documentTexts(t, handler, issue.PrimaryArtifactID)
			if strings.Contains(live, `state="open"`) {
				t.Fatalf("a block of the closed issue still reads open:\n%s", live)
			}
			if !settlementFails {
				pastedAsk := pastedBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID)
				requireWithdrawn(t, handler, issue.Key, pastedAsk.ID, closer)
				if strings.Count(live, `state="resolved"`) != 2 || !strings.Contains(live, "#"+*pastedAsk.BlockID+` urgency="med" multiple="false" state="resolved"`) {
					t.Fatalf("live text:\n%s\nwant the spec's block and the pasted block %s resolved", live, *pastedAsk.BlockID)
				}
				return
			}
			if strings.Count(live, `#close-decision urgency="med" multiple="false" state="resolved"`) != 2 {
				t.Fatalf("live text:\n%s\nwant both blocks under close-decision resolved", live)
			}
			if asks := documentBlockAsks(t, handler, issue.Key, issue.PrimaryArtifactID); len(asks) != 1 {
				t.Fatalf("the document holds %d asks although the paste's settlement failed, want the spec's alone", len(asks))
			}

			if reopened := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
				t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
			}
			if err := documentService.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
				t.Fatalf("settle the reopened issue's documents: %v", err)
			}
			if restored := readBlockAsk(t, handler, original); restored.State != "open" || restored.Resolution != nil {
				t.Fatalf("the spec's ask after the reopen = %s %#v, want open", restored.State, restored.Resolution)
			}
			pastedAsk := pastedBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID)
			if pastedAsk.State != "open" {
				t.Fatalf("the pasted block's ask after the reopen = %s, want open", pastedAsk.State)
			}
			requireLiveText(t, handler, issue.PrimaryArtifactID,
				`#close-decision urgency="med" multiple="false" state="open"`,
				"#"+*pastedAsk.BlockID+` urgency="med" multiple="false" state="open"`,
			)
		})
	}
}

// documentBlockAsks is every ask, in any state, indexed for a block of document.
func documentBlockAsks(t *testing.T, handler http.Handler, issue, document string) []model.Ask {
	t.Helper()
	listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/asks?state=all", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list asks: status=%d body=%s", listed.Code, listed.Body.String())
	}
	var asks []model.Ask
	for _, ask := range decodeBody[[]model.Ask](t, listed) {
		if ask.BlockID != nil && ask.BlockArtifact != nil && ask.BlockArtifact.ID == document {
			asks = append(asks, ask)
		}
	}
	return asks
}

// pastedBlockAsk is the one ask of document indexed for a block other than close-decision: the
// pasted copy of the spec's decision block, under the id a settlement stamped it.
func pastedBlockAsk(t *testing.T, handler http.Handler, issue, document string) model.Ask {
	t.Helper()
	var found []model.Ask
	for _, ask := range documentBlockAsks(t, handler, issue, document) {
		if *ask.BlockID != "close-decision" {
			found = append(found, ask)
		}
	}
	if len(found) != 1 || found[0].Question != "Ship it?" {
		t.Fatalf("asks for the pasted block = %#v, want one asking %q under an id of its own", found, "Ship it?")
	}
	return found[0]
}

// otherProcessHandler mounts the API stack of a second envoy-dispatch process on database, as
// secondProcessHandler does, with a document service whose clock is a fake that nothing moves and
// that is registered for no wait (registerQuietServerUntil): nothing the second process writes is
// settled there while a test runs.
func otherProcessHandler(t *testing.T, database *store.Store) http.Handler {
	t.Helper()
	second := storetest.SecondProcess(t, database)
	broker := events.NewBroker()
	documentService := docs.New(docs.Deps{Store: second, Events: broker, Origins: testOrigins, Clock: clocktest.New(time.Now())})
	t.Cleanup(func() { _ = docstest.Shutdown(t, testwait.Context(t), documentService) })
	deps, err := NewDeps(DepsInput{
		Store:       second,
		Identity:    headerIdentity(second),
		AgentTokens: sharedAgentTokens(t, "agent-token"),
		ServerURL:   "https://dispatch.example",
		Docs:        documentService,
		Events:      broker,
	})
	if err != nil {
		t.Fatalf("new API dependencies for the other process: %v", err)
	}
	mux := http.NewServeMux()
	background := Register(mux, t.Context(), deps)
	t.Cleanup(func() {
		testwait.Returns(t, "the other process's background work to return once the test's context ended", background.Wait)
	})
	return mux
}

// A decision block written a moment before the close is withdrawn by it, with a record naming the
// closer, even when the agent's next edit landed on another envoy-dispatch process and left this
// process's room behind the document's durable head (no room sync runs here, so the room hears of
// nothing). A read is never older than the stored head all the same, and the close's settlement
// catches the room up under the document's lock and settles, so the block is an ask, credited to
// the session that wrote it, before the close withdraws it. Settled once and given up on, the
// block would only be marked resolved by the close's sweep, with no ask and no record of who
// closed it.
func TestClosingAnIssueWithdrawsADecisionBlockWhoseRoomAnotherProcessLeftBehind(t *testing.T) {
	t.Parallel()
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		// The service's clock is a fake that nothing moves and that is registered for no wait
		// (registerQuietServerUntil), so the settlement the block's write arms never fires: the
		// only settlement is the close's.
		documentService := docs.New(docs.Deps{Store: database, Clock: clocktest.New(time.Now())})
		t.Cleanup(func() { _ = docstest.Shutdown(t, testwait.Context(t), documentService) })
		return documentService
	})
	other := otherProcessHandler(t, database)
	issue := createInteractionIssue(t, handler, "TEST", "A decision on two processes", "Context\n")
	insert := func(handler http.Handler, markdown string) {
		t.Helper()
		edited := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
			"actor": sessionActor(),
			"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": markdown}},
		})
		if edited.Code != http.StatusOK {
			t.Fatalf("edit the document: status=%d body=%s", edited.Code, edited.Body.String())
		}
	}
	insert(handler, ":::ask{#late-decision urgency=\"high\" multiple=\"false\"}\nShip late?\n:::\n")
	insert(other, "Written on the other process.\n")
	if live, _ := documentTexts(t, handler, issue.PrimaryArtifactID); !strings.Contains(live, "Written on the other process.") {
		t.Fatalf("this process's read of the document is older than the other process's stored edit:\n%s", live)
	}
	if id := findBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "late-decision"); id != "" {
		t.Fatalf("the decision block is ask %s before any settlement", id)
	}

	closed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice")
	if closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}
	id := findBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "late-decision")
	if id == "" {
		t.Fatal("the close's settlement never indexed the decision block")
	}
	ask := readBlockAsk(t, handler, id)
	if ask.Author.Kind != "session" || ask.Author.ID != sessionActor()["id"] {
		t.Fatalf("withdrawn decision's author = %#v, want the session that wrote it", ask.Author)
	}
	requireWithdrawn(t, handler, issue.Key, id, model.Actor{Kind: "user", ID: "alice", Proven: true})
	requireLiveText(t, handler, issue.PrimaryArtifactID,
		"Written on the other process.",
		`#late-decision urgency="high" multiple="false" state="resolved"`,
	)
}

// peerInsertDocs runs insert once, right after the close's transaction has written the issue's
// documents and before it commits: the window a browser connected to a document's room can still
// write in.
type peerInsertDocs struct {
	docs.API
	insert func()
	once   sync.Once
}

func (d *peerInsertDocs) WriteIssueAskStates(ctx context.Context, issueKey string, asks []model.Ask, actor model.Actor, markUnindexed bool) ([]docs.BlockRef, error) {
	written, err := d.API.WriteIssueAskStates(ctx, issueKey, asks, actor, markUnindexed)
	if err == nil && !markUnindexed && d.insert != nil {
		d.once.Do(d.insert)
	}
	return written, err
}

// A browser writing a decision block into a document after the close's transaction forked it and
// before it committed leaves the block in the room, where it gets no ask on the closed issue: the
// close's sweep, once the rooms are closed, leaves it reading resolved, and the settlement that
// then runs on the closed issue saves it so, still with no ask (reconcileAskBlocks).
func TestABrowsersDecisionBlockWrittenDuringTheCloseReadsResolved(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	var documentService *docs.Service
	wrapper := &peerInsertDocs{}
	handler, database, _, served := newInteractionServer(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Identity: headerIdentity(database), Clock: fake})
		t.Cleanup(func() { _ = docstest.Shutdown(t, testwait.Context(t), documentService) })
		wrapper.API = documentService
		return wrapper
	})
	registerQuietServerUntil(t.Cleanup, database, served, documentService, fake)
	issue := createInteractionIssue(t, handler, "TEST", "A browser writes during the close", closeDecision)
	awaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "close-decision", "Ship it?", fake)
	awaitSettled(t, database, issue.PrimaryArtifactID)
	peer := connectBrowserPeer(t, documentService, issue.PrimaryArtifactID)
	wrapper.insert = func() {
		peer.appendParagraph(t, ":::ask{#peer-decision urgency=\"low\" multiple=\"false\"}\nWritten during the close?\n:::\n")
		peer.barrier(t)
	}
	closed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice")
	if closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}
	requireLiveText(t, handler, issue.PrimaryArtifactID,
		`#close-decision urgency="med" multiple="false" state="resolved"`,
		`#peer-decision urgency="low" multiple="false" state="resolved"`,
	)
	awaitSettled(t, database, issue.PrimaryArtifactID)
	if id := findBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "peer-decision"); id != "" {
		t.Fatalf("the browser's block is ask %s on a closed issue", id)
	}
	if _, version := documentTexts(t, handler, issue.PrimaryArtifactID); !contains(
		`#close-decision urgency="med" multiple="false" state="resolved"`,
		`#peer-decision urgency="low" multiple="false" state="resolved"`,
	)(version) {
		t.Fatalf("the closed issue's settlement left the newest version reading:\n%s\nwant both decision blocks resolved", version)
	}
}

// Every close withdraws the asks open at that close, and every reopen restores them, once each.
func TestEachCloseAndReopenWithdrawsAndRestoresOnce(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	var documentService *docs.Service
	handler, database, _, served := newInteractionServer(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Clock: fake})
		t.Cleanup(func() { _ = docstest.Shutdown(t, testwait.Context(t), documentService) })
		return documentService
	})
	registerQuietServerUntil(t.Cleanup, database, served, documentService, fake)
	issue := createInteractionIssue(t, handler, "TEST", "Closed and reopened twice", closeDecision)
	awaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "close-decision", "Ship it?", fake)
	asks := []string{requireBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "close-decision"), createSessionAsk(t, handler, issue.Key, "Which region?")}
	opened := map[string]int{}
	for _, ask := range asks {
		opened[ask] = askEventCount(t, database, ask, "ask.opened")
	}
	for cycle := 1; cycle <= 2; cycle++ {
		closer := closers[cycle]
		if closed := closer.send(t, handler, issue.Key, map[string]any{"status": "done"}); closed.Code != http.StatusOK {
			t.Fatalf("close %d: status=%d body=%s", cycle, closed.Code, closed.Body.String())
		}
		closedBy := latestEventActor(t, database, issue.Key, "issue.closed")
		for _, ask := range asks {
			requireWithdrawn(t, handler, issue.Key, ask, closedBy)
			if count := askEventCount(t, database, ask, "ask.resolved"); count != cycle {
				t.Fatalf("after close %d ask %s has %d ask.resolved events, want %d", cycle, ask, count, cycle)
			}
		}
		requireLiveText(t, handler, issue.PrimaryArtifactID, `#close-decision urgency="med" multiple="false" state="resolved"`)
		if reopened := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "in_progress"}, "alice"); reopened.Code != http.StatusOK {
			t.Fatalf("reopen %d: status=%d body=%s", cycle, reopened.Code, reopened.Body.String())
		}
		for _, ask := range asks {
			if got := readBlockAsk(t, handler, ask); got.State != "open" || got.Resolution != nil {
				t.Fatalf("after reopen %d ask %s = %s %#v, want open", cycle, ask, got.State, got.Resolution)
			}
			if count := askEventCount(t, database, ask, "ask.opened"); count != opened[ask]+cycle {
				t.Fatalf("after reopen %d ask %s has %d ask.opened events, want %d", cycle, ask, count, opened[ask]+cycle)
			}
		}
		requireLiveText(t, handler, issue.PrimaryArtifactID, `#close-decision urgency="med" multiple="false" state="open"`)
	}
}

// requireWithdrawn fails t unless ask reads as withdrawn by the close of issue, made by closedBy.
func requireWithdrawn(t *testing.T, handler http.Handler, issue, ask string, closedBy model.Actor) {
	t.Helper()
	got := readBlockAsk(t, handler, ask)
	if got.State != "resolved" || got.Resolution == nil {
		t.Fatalf("ask %s = %s %#v, want resolved", ask, got.State, got.Resolution)
	}
	if got.Resolution.Kind != "withdrawn" || got.Resolution.Reason != "Withdrawn by the close of "+issue+"." {
		t.Fatalf("ask %s resolution = %#v, want withdrawn by the close of %s", ask, got.Resolution, issue)
	}
	if !reflect.DeepEqual(got.Resolution.Actor, closedBy) {
		t.Fatalf("ask %s withdrawn by %#v, want the closer %#v", ask, got.Resolution.Actor, closedBy)
	}
	if got.Resolution.At.IsZero() {
		t.Fatalf("ask %s resolution has no time", ask)
	}
}

func createSessionAsk(t *testing.T, handler http.Handler, issue, question string) string {
	t.Helper()
	created := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": question, "actor": sessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create ask %q: status=%d body=%s", question, created.Code, created.Body.String())
	}
	return decodeBody[model.Ask](t, created).ID
}

// findBlockAsk is the id of the ask indexed for blockID on document, "" when none is.
func findBlockAsk(t *testing.T, handler http.Handler, issue, document, blockID string) string {
	t.Helper()
	listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/asks?state=all", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list asks: status=%d body=%s", listed.Code, listed.Body.String())
	}
	for _, ask := range decodeBody[[]model.Ask](t, listed) {
		if ask.BlockID != nil && *ask.BlockID == blockID && ask.BlockArtifact != nil && ask.BlockArtifact.ID == document {
			return ask.ID
		}
	}
	return ""
}

func requireBlockAsk(t *testing.T, handler http.Handler, issue, document, blockID string) string {
	t.Helper()
	id := findBlockAsk(t, handler, issue, document, blockID)
	if id == "" {
		t.Fatalf("no ask for block %s on %s", blockID, document)
	}
	return id
}

type issueDetailRead struct {
	LastSeq  int `json:"last_seq"`
	OpenAsks []struct {
		ID string `json:"id"`
	} `json:"open_asks"`
}

func readIssueDetail(t *testing.T, handler http.Handler, issue string) issueDetailRead {
	t.Helper()
	read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read issue: status=%d body=%s", read.Code, read.Body.String())
	}
	return decodeBody[issueDetailRead](t, read)
}

func openAskIDs(detail issueDetailRead) []string {
	ids := make([]string, 0, len(detail.OpenAsks))
	for _, ask := range detail.OpenAsks {
		ids = append(ids, ask.ID)
	}
	return sorted(ids)
}

func sorted(values []string) []string {
	values = slices.Clone(values)
	slices.Sort(values)
	return values
}

func containsAll(have, want []string) bool {
	for _, value := range want {
		if !slices.Contains(have, value) {
			return false
		}
	}
	return true
}

func inboxAskIDs(t *testing.T, handler http.Handler) []string {
	t.Helper()
	inbox := dispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "alice")
	if inbox.Code != http.StatusOK {
		t.Fatalf("read inbox: status=%d body=%s", inbox.Code, inbox.Body.String())
	}
	var ids []string
	for _, ask := range decodeBody[[]model.Ask](t, inbox) {
		ids = append(ids, ask.ID)
	}
	return ids
}

// requireLiveText fails t unless document's live text holds every one of parts.
func requireLiveText(t *testing.T, handler http.Handler, document string, parts ...string) {
	t.Helper()
	live, _ := documentTexts(t, handler, document)
	if !contains(parts...)(live) {
		t.Fatalf("document %s live text:\n%s\nwant it to hold %q", document, live, parts)
	}
}

// awaitSettled waits until none of documents owes a settlement. It moves the fake document clocks
// of the servers registered on database when the wait begins (quietServersOn): after each read it
// moves each one to its earliest deadline within reach, and it returns only once none has a
// deadline left within reach (awaitSettledOn). Unlike the quiet wait, it refuses no database: on
// one with no registered server, or whose servers run on the real clock, it moves nothing and reads
// while settlements run on the real timer. Its one bound is the test binary's deadline
// (testwait.Until): a settlement a loaded machine starts late still ends the wait, and one that
// never runs fails it by name, with the count still owed.
func awaitSettled(t *testing.T, database *store.Store, documents ...string) {
	t.Helper()
	var clocks []*clocktest.Fake
	for _, quiet := range quietServersOn(database.Pool.Config().ConnConfig.Database) {
		if quiet.documentClock != nil {
			clocks = append(clocks, quiet.documentClock)
		}
	}
	awaitSettledOn(t, fmt.Sprintf("documents %v to owe no settlement (the count of their pending settlements)", documents), func() (int, bool) {
		var pending int
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) from doc_settlements_pending where artifact_id = any($1::uuid[])
		`, documents).Scan(&pending); err != nil {
			t.Fatalf("read pending settlements: %v", err)
		}
		return pending, pending == 0
	}, clocks...)
}

// askRowTexts is each ask's whole row as the database stores it.
func askRowTexts(t *testing.T, database *store.Store, asks ...string) []string {
	t.Helper()
	rows := make([]string, 0, len(asks))
	for _, ask := range asks {
		var row string
		if err := database.Pool.QueryRow(context.Background(), `select to_jsonb(a)::text from asks a where id = $1`, ask).Scan(&row); err != nil {
			t.Fatalf("read ask row %s: %v", ask, err)
		}
		rows = append(rows, row)
	}
	return rows
}

// versionHashes is every stored version of documents, each with its markdown's hash.
func versionHashes(t *testing.T, database *store.Store, documents ...string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select artifact_id::text || ' v' || number || ' ' || md5(coalesce(markdown, ''))
		from artifact_versions where artifact_id = any($1::uuid[]) order by artifact_id, number
	`, documents)
	if err != nil {
		t.Fatalf("read versions: %v", err)
	}
	defer rows.Close()
	var hashes []string
	for rows.Next() {
		var hash string
		if err := rows.Scan(&hash); err != nil {
			t.Fatalf("read version: %v", err)
		}
		hashes = append(hashes, hash)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read versions: %v", err)
	}
	if len(hashes) == 0 {
		t.Fatalf("documents %v have no versions", documents)
	}
	return hashes
}

// requireOneVersionMore fails t unless document's stored versions are before, as versionHashes
// read them, and one more, and answers them with the markdown of that newest version.
func requireOneVersionMore(t *testing.T, handler http.Handler, database *store.Store, document string, before []string) ([]string, string) {
	t.Helper()
	got := versionHashes(t, database, document)
	if len(got) != len(before)+1 || !reflect.DeepEqual(got[:len(before)], before) {
		t.Fatalf("document %s has versions:\n%v\nwant\n%v\nand one more", document, got, before)
	}
	_, version := documentTexts(t, handler, document)
	return got, version
}

func reviewCount(t *testing.T, database *store.Store, documents ...string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from artifact_reviews where artifact_id = any($1::uuid[])
	`, documents).Scan(&count); err != nil {
		t.Fatalf("count reviews: %v", err)
	}
	return count
}

// decisionEventCount counts issue's events that record an answer or a review.
func decisionEventCount(t *testing.T, database *store.Store, issue string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from events
		where issue_key = $1 and type in ('ask.answered', 'artifact.approved', 'artifact.changes_requested')
	`, issue).Scan(&count); err != nil {
		t.Fatalf("count decision events: %v", err)
	}
	return count
}

func askEventCount(t *testing.T, database *store.Store, ask, eventType string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from events where type = $2 and payload->>'id' = $1
	`, ask, eventType).Scan(&count); err != nil {
		t.Fatalf("count %s events of %s: %v", eventType, ask, err)
	}
	return count
}

func latestEventActor(t *testing.T, database *store.Store, issue, eventType string) model.Actor {
	t.Helper()
	return scanEventActor(t, database, `
		select actor from events where issue_key = $1 and type = $2 order by seq desc limit 1
	`, issue, eventType)
}

func latestAskEventActor(t *testing.T, database *store.Store, ask, eventType string) model.Actor {
	t.Helper()
	return scanEventActor(t, database, `
		select actor from events where payload->>'id' = $1 and type = $2 order by id desc limit 1
	`, ask, eventType)
}

func scanEventActor(t *testing.T, database *store.Store, query string, args ...any) model.Actor {
	t.Helper()
	var raw []byte
	if err := database.Pool.QueryRow(context.Background(), query, args...).Scan(&raw); err != nil {
		t.Fatalf("read event actor: %v", err)
	}
	var actor model.Actor
	if err := json.Unmarshal(raw, &actor); err != nil {
		t.Fatalf("decode event actor: %v", err)
	}
	return actor
}

// countedAskStateWrites is the document service with its sweep writes counted: every call of
// WriteIssueAskStates, which is the one write a close's sweep makes (sweepIssueAskBlocksTx).
type countedAskStateWrites struct {
	docs.API
	writes atomic.Int32
}

func (c *countedAskStateWrites) WriteIssueAskStates(ctx context.Context, issueKey string, asks []model.Ask, actor model.Actor, markUnindexed bool) ([]docs.BlockRef, error) {
	c.writes.Add(1)
	return c.API.WriteIssueAskStates(ctx, issueKey, asks, actor, markUnindexed)
}

// A close's sweep decides whether the issue is still closed under the issue's owner lock
// (sweepClosedIssueAsksTx): a reopen committed while the sweep waited for that lock leaves the
// reopened issue's documents alone. The test holds the lock as the reopen does and commits the
// reopen while the sweep waits; a sweep that read the issue before the lock would write the
// closed issue's ask states into the documents of an issue that is open again.
func TestACloseSweepThatWaitedOutAReopenWritesNothing(t *testing.T) {
	t.Parallel()
	// The document service runs on a fake clock that no wait of this test moves: the server
	// registers it (newRegisteredTestServer), and the test calls none of the waits that move a
	// registered clock (awaitSettled, awaitQuietDatabase), so the settlement the issue's creation
	// arms never runs, and the sweep is the only writer this test sees wait on the owner lock.
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{documentClock: clocktest.New(time.Now())})
	issue := createInteractionIssue(t, handler, "TEST", "Swept after a reopen", "Context\n")
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `update issues set status = 'done', closed_at = now() where key = $1`, issue.Key); err != nil {
		t.Fatalf("close the issue: %v", err)
	}
	counted := &countedAskStateWrites{API: served.deps.Docs}
	served.deps.Docs = counted

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the reopen: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := store.LockOwner(ctx, holder, store.IssueOwner(issue.Key)); err != nil {
		t.Fatalf("take the issue's owner lock: %v", err)
	}
	swept := make(chan error, 1)
	go func() {
		swept <- served.sweepClosedIssueAsksTx(ctx, issue.Key, nil, model.Actor{Kind: "user", ID: "alice"})
	}()
	if err, early, _ := storetest.AwaitOwnerLockWaiter(t, database, "the close's sweep", swept); early {
		t.Fatalf("the sweep answered %v while this test held the issue's owner lock: it decided on the issue "+
			"under no lock", err)
	}
	if _, err := holder.Exec(ctx, `update issues set status = 'todo', closed_at = null where key = $1`, issue.Key); err != nil {
		t.Fatalf("reopen the issue: %v", err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the reopen: %v", err)
	}
	if err := testwait.Receive(t, "the sweep's answer once the reopen committed", swept); err != nil {
		t.Fatalf("the sweep: %v", err)
	}
	if writes := counted.writes.Load(); writes != 0 {
		t.Fatalf("the sweep wrote the ask states of %s %d time(s) after a reopen committed while it waited: it "+
			"read the issue as closed before the issue's owner lock", issue.Key, writes)
	}
}
