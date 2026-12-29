package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestClosingAnIssueWithAnUnloadableDocumentWithdrawsItsAsksAndReopeningRestoresThem(t *testing.T) {
	t.Parallel()
	f := newRepairFixtureSettlingAfter(t, pastTheRun)
	issue := createInteractionIssue(t, f.handler, "TEST", "Closing beside an unloadable document", "Context\n")
	uploaded := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "notes.md", "content": "Notes\n",
	}, "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the notes: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	notes := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
	plainAsk := createSessionAsk(t, f.handler, issue.Key, "Which region?")

	if corrupted := makeDocumentUnloadable(t, f, notes); corrupted != 1 {
		t.Fatalf("the notes hold %d stored updates, want the upload's one", corrupted)
	}

	handled := handledIssueWakes(t, f, issue.Key)
	closed := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice")
	if closed.Code != http.StatusOK {
		t.Fatalf("close beside the unloadable notes: status=%d body=%s", closed.Code, closed.Body.String())
	}
	awaitIssueWake(t, f, issue.Key, handled)
	requireWithdrawn(t, f.handler, issue.Key, plainAsk, model.Actor{Kind: "user", ID: "alice", Proven: true})
	handled = handledIssueWakes(t, f, issue.Key)
	reopened := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice")
	if reopened.Code != http.StatusOK {
		t.Fatalf("reopen beside the unloadable notes: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	awaitIssueWake(t, f, issue.Key, handled)
	if got := readBlockAsk(t, f.handler, plainAsk); got.State != "open" || got.Resolution != nil {
		t.Fatalf("ask %s after the reopen = %s %#v, want open with no record", plainAsk, got.State, got.Resolution)
	}

	closer := repairActor("session-older-closer")
	closeWithoutWithdrawing(t, f, issue.Key, &closer, time.Now())
	if repair := repairNow(t, f); repair.Withdrawn != 1 {
		t.Fatalf("repair of the closed issue = %+v, want its plain ask withdrawn", repair)
	}
	requireWithdrawn(t, f.handler, issue.Key, plainAsk, closer)
	reopenWithoutRestoring(t, f, issue.Key, "todo", repairActor("session-older-reopener"))
	if repair := repairNow(t, f); repair.Restored != 1 {
		t.Fatalf("repair of the reopened issue = %+v, want its plain ask restored", repair)
	}
	if got := readBlockAsk(t, f.handler, plainAsk); got.State != "open" || got.Resolution != nil {
		t.Fatalf("ask %s after the repair's restoration = %s %#v, want open with no record", plainAsk, got.State, got.Resolution)
	}
}

func TestRebuildingAClosedIssuesUnloadableDocumentShowsItsWithdrawnDecisionBlockResolved(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t)
	issue := createInteractionIssue(t, f.handler, "TEST", "Rebuilding a closed issue's document", "Context\n")
	uploaded := sessionRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"actor": sessionActor(), "name": "notes.md",
		"content": "Notes\n\n:::ask{#rebuilt-decision urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n",
	})
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the notes: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	notes := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
	awaitIndexedAskBlock(t, f.handler, notes, "rebuilt-decision", "Ship it?")
	blockAsk := requireBlockAsk(t, f.handler, issue.Key, notes, "rebuilt-decision")
	open := `#rebuilt-decision urgency="med" multiple="false"}`
	awaitVersionText(t, f.handler, notes, "the open decision in the latest version", contains(open))
	awaitSettled(t, f.database, notes)

	makeDocumentUnloadable(t, f, notes)

	if closed := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close beside the unloadable notes: status=%d body=%s", closed.Code, closed.Body.String())
	}
	requireWithdrawn(t, f.handler, issue.Key, blockAsk, model.Actor{Kind: "user", ID: "alice", Proven: true})

	rebuilt := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/artifacts/"+notes+"/rebuild", map[string]any{}, "alice")
	if rebuilt.Code != http.StatusOK {
		t.Fatalf("rebuild the notes: status=%d body=%s", rebuilt.Code, rebuilt.Body.String())
	}
	live := liveTree(t, f.documents, notes)
	if !strings.Contains(live, `#rebuilt-decision urgency="med" multiple="false" state="resolved"`) {
		t.Fatalf("the rebuilt notes' live tree:\n%s\nwant the withdrawn ask block resolved", live)
	}
	if strings.Contains(live, open) {
		t.Fatalf("the rebuilt notes' live tree:\n%s\nshows the withdrawn ask block open on a closed issue", live)
	}
	requireLiveText(t, f.handler, notes, `#rebuilt-decision state="resolved"`)
	requireWithdrawn(t, f.handler, issue.Key, blockAsk, model.Actor{Kind: "user", ID: "alice", Proven: true})

	if reopened := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	if got := readBlockAsk(t, f.handler, blockAsk); got.State != "open" || got.Resolution != nil {
		t.Fatalf("ask %s after the reopen = %s %#v, want open with no record", blockAsk, got.State, got.Resolution)
	}
	requireLiveTree(t, f.documents, notes, open)
	requireLiveText(t, f.handler, notes, `#rebuilt-decision state="open"`)
}

func TestRebuildingAClosedIssuesDocumentWritesTheAskAttributesAsTheFleetStands(t *testing.T) {
	t.Parallel()
	for _, twoBuilds := range []bool{false, true} {
		name := "a fleet of one build"
		if twoBuilds {
			name = "two builds serving"
		}
		t.Run(name, func(t *testing.T) {
			f := newRepairFixture(t)
			issue := createInteractionIssue(t, f.handler, "TEST", "Rebuilding a closed issue's answered copy", closeDecision)
			awaitIndexedAskBlock(t, f.handler, issue.PrimaryArtifactID, "close-decision", "Ship it?")
			source := requireBlockAsk(t, f.handler, issue.Key, issue.PrimaryArtifactID, "close-decision")
			answerDecisionBlock(t, f.handler, source, "alice", []string{"Yes"}, "Ship it this week.", nil)
			uploaded := sessionRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
				"actor": sessionActor(), "name": "notes.md",
				"content": "Notes\n\n:::ask{#rebuilt-decision urgency=\"med\" multiple=\"false\"}\nShip the notes?\n\n- Yes: Now.\n- No: Later.\n:::\n\n" +
					strings.TrimPrefix(closeDecision, "Context\n\n"),
			})
			if uploaded.Code != http.StatusCreated {
				t.Fatalf("upload the notes: status=%d body=%s", uploaded.Code, uploaded.Body.String())
			}
			notes := decodeBody[struct {
				Artifact model.Artifact `json:"artifact"`
			}](t, uploaded).Artifact.ID
			awaitIndexedAskBlock(t, f.handler, notes, "rebuilt-decision", "Ship the notes?")
			own := requireBlockAsk(t, f.handler, issue.Key, notes, "rebuilt-decision")
			awaitTextShows(t, f.handler, notes, "the notes' copy of the answered decision", contains(`copied_from="`+source+`"`), nil)
			awaitSettled(t, f.database, notes)

			makeDocumentUnloadable(t, f, notes)
			if closed := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
				t.Fatalf("close beside the unloadable notes: status=%d body=%s", closed.Code, closed.Body.String())
			}
			requireWithdrawn(t, f.handler, issue.Key, own, model.Actor{Kind: "user", ID: "alice", Proven: true})
			if twoBuilds {
				registerTwoBuilds(t, f.database)
				stored := storedUpdatesOf(t, f, notes)
				refused := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/artifacts/"+notes+"/rebuild", map[string]any{}, "alice")
				if refused.Code != http.StatusConflict {
					t.Fatalf("rebuild beside another build: status=%d body=%s", refused.Code, refused.Body.String())
				}
				wantCode(t, refused, "DOCUMENT_LIVE")
				if after := storedUpdatesOf(t, f, notes); after != stored {
					t.Fatalf("the refused rebuild left the stored updates %s, want %s", after, stored)
				}
				return
			}
			if rebuilt := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/artifacts/"+notes+"/rebuild", map[string]any{}, "alice"); rebuilt.Code != http.StatusOK {
				t.Fatalf("rebuild the notes: status=%d body=%s", rebuilt.Code, rebuilt.Body.String())
			}

			live := liveTree(t, f.documents, notes)
			ownRow, sourceRow := readBlockAsk(t, f.handler, own), readBlockAsk(t, f.handler, source)
			requireAskAttributesInStep(t, live, "rebuilt-decision", ownRow, "")
			requireAskAttributesInStep(t, live, "close-decision", sourceRow, "dispatch://"+issue.Key+"/spec")
			if err := f.documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
				t.Fatalf("settle the rebuilt notes: %v", err)
			}
			awaitSettled(t, f.database, notes)
			_, version := documentTexts(t, f.handler, notes)
			requireAskAttributesInStep(t, version, "rebuilt-decision", ownRow, "")
			requireAskAttributesInStep(t, version, "close-decision", sourceRow, "dispatch://"+issue.Key+"/spec")
			requireLiveText(t, f.handler, notes,
				`#rebuilt-decision state="resolved"`,
				`#close-decision state="answered" answered_by="alice"`,
			)
		})
	}
}

func requireAskAttributesInStep(t *testing.T, markdown, blockID string, ask model.Ask, copied string) {
	t.Helper()
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatalf("parse the document:\n%s\n%v", markdown, err)
	}
	var block *pmdoc.Node
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "ask" && node.ID() == blockID {
			block = node
		}
		return block == nil
	})
	if block == nil {
		t.Fatalf("the document holds no ask block %s:\n%s", blockID, markdown)
	}
	want := map[string]any{"state": ask.State}
	if ask.State == "answered" && ask.Answer != nil {
		want["answered_by"] = ask.Answer.User
		want["answered_at"] = asks.AnsweredAtValue(ask.Answer.At)
	}
	if copied != "" {
		want["copied_from"] = ask.ID
		want["copied_from_document"] = copied
	}
	for _, name := range []string{"state", "answered_by", "answered_at", "selected", "answer", "copied_from", "copied_from_document"} {
		got, held := block.Attrs.Block[name]
		wanted, isWanted := want[name]
		gotJSON, _ := json.Marshal(got)
		wantJSON, _ := json.Marshal(wanted)
		if held != isWanted || string(gotJSON) != string(wantJSON) {
			t.Errorf("ask block %s %s = %s (held %t), want %s (held %t), as its ask's row holds it", blockID, name, gotJSON, held, wantJSON, isWanted)
		}
	}
}

func storedUpdatesOf(t *testing.T, f repairFixture, document string) string {
	t.Helper()
	var stored string
	if err := f.database.Pool.QueryRow(context.Background(), `
		select coalesce(string_agg(version::text || ':' || encode(update, 'hex'), ',' order by version), '')
		from doc_updates where artifact_id = $1
	`, document).Scan(&stored); err != nil {
		t.Fatalf("read the notes' stored updates: %v", err)
	}
	return stored
}

func makeDocumentUnloadable(t *testing.T, f repairFixture, document string) int64 {
	t.Helper()
	ctx := context.Background()
	if err := f.documents.Evict(ctx, document); err != nil {
		t.Fatalf("evict the notes: %v", err)
	}
	if _, err := f.database.Pool.Exec(ctx, `delete from doc_settlements_pending where artifact_id = $1`, document); err != nil {
		t.Fatalf("clear the notes' owed settlement: %v", err)
	}
	corrupted, err := f.database.Pool.Exec(ctx, `update doc_updates set update = '\xff'::bytea where artifact_id = $1`, document)
	if err != nil {
		t.Fatalf("corrupt the notes' history: %v", err)
	}
	if _, err := docs.NewPgVersioned(f.database).LoadDocument(ctx, document); !errors.Is(err, docs.ErrDocumentUnloadable) {
		t.Fatalf("load the corrupted notes: %v, want ErrDocumentUnloadable", err)
	}
	return corrupted.RowsAffected()
}
