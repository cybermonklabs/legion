//go:build testhooks

package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// An ask block that lands in a closed issue's document after the close's sweep, and has no ask
// row, is resolved while the issue is closed - it opens no ask and gets no row - and the issue's
// reopen through PATCH makes it an open ask credited to its author (R2). alice's browser,
// connected before the close, writes the block. The resumption, run once the store holds the
// block, arms the document's settlement, which the test runs by moving the service's clock past
// it (awaitSettledOn), on the closed issue: the version holds the block with no state, since on a
// fleet of one build no stored version holds an ask's state, the asks member of the text an agent
// reads holds it resolved from the issue's close (docs.TextWithAsks), no ask row names it, and
// doc_ask_block_authors records its author. The document holds no block of an ask the close
// withdrew, so the reopen's ask-state write leaves the document's own markdown, as the writes to
// its live tree left it (liveTree), and its stored updates as they were, and the reopen marks it
// owing a settlement instead (docs.MarkReopenOwedAskDocuments). The settlement the resumption
// after the reopen arms opens the block's ask, credited to the recorded author, and the text an
// agent reads shows it open.
func TestAnAskBlockWithNoRowIsResolvedWhileClosedAndOpensAtTheReopen(t *testing.T) {
	t.Parallel()
	handler, database, documentService, settles := newClosedSettlementHandler(t)
	ctx := context.Background()
	issue := createInteractionIssue(t, handler, "TEST", "An ask block across a close", "Context\n")
	spec := issue.PrimaryArtifactID
	settleNow(t, documentService, database, spec, settles)
	peer := connectBrowserPeer(t, documentService, spec)
	closeArtifactIssue(t, handler, issue.Key)

	settleNow(t, documentService, database, spec, settles)
	stored := storedUpdateCount(t, database, spec)
	peer.appendParagraph(t, ":::ask{#closed-decision urgency=\"med\" multiple=\"false\"}\nAsked while the issue is closed?\n:::\n")
	peer.barrier(t)
	awaitStoredUpdates(t, database, spec, stored+1)
	author := model.Actor{Kind: "user", ID: "alice"}
	if err := documentService.ResumeOwedSettlementsForTest(ctx, 0); err != nil {
		t.Fatalf("resume the closed issue's owed settlements: %v", err)
	}
	version := awaitSettledVersionHolding(t, handler, database, spec, "#closed-decision", settles)
	if id := findBlockAsk(t, handler, issue.Key, spec, "closed-decision"); id != "" {
		t.Fatalf("the block written on the closed issue is ask %s, want no ask while the issue is closed", id)
	}
	requireNoAnswerAttributes(t, "the saved version", version)
	if !strings.Contains(version, `#closed-decision urgency="med" multiple="false"}`) {
		t.Fatalf("the saved version reads:\n%s\nwant the block saved with no state: an ask's state is held on its node alone", version)
	}
	if recorded, ok := recordedAskAuthor(t, database, spec, "closed-decision"); !ok || !recorded.SameAs(author) {
		t.Fatalf("the block's recorded author is %+v (recorded %t), want %+v, whose browser wrote it", recorded, ok, author)
	}
	requireLiveText(t, handler, spec, `#closed-decision state="resolved"`+"\n")
	live := liveTree(t, documentService, spec)

	updates := storedUpdateCount(t, database, spec)
	if reopened := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	if after := liveTree(t, documentService, spec); after == "" || after != live {
		t.Fatalf("the reopen's ask-state write changed the document:\n%s\nwant it as it was:\n%s", after, live)
	}
	if after := storedUpdateCount(t, database, spec); after != updates {
		t.Fatalf("the reopen's ask-state write stored %d updates, want none", after-updates)
	}
	if !documentOwesSettlement(t, database, spec) {
		t.Fatal("the reopen left the document owing no settlement, so nothing opens the block's ask")
	}

	if err := documentService.ResumeOwedSettlementsForTest(ctx, 0); err != nil {
		t.Fatalf("resume the reopened issue's owed settlements: %v", err)
	}
	opened := awaitSettledOn(t, "the reopened issue's settlement to open the block's ask (the ask last read)", func() (model.Ask, bool) {
		var ask model.Ask
		if id := findBlockAsk(t, handler, issue.Key, spec, "closed-decision"); id != "" {
			ask = readBlockAsk(t, handler, id)
		}
		return ask, ask.State == "open"
	}, settles)
	if !opened.Author.SameAs(author) {
		t.Fatalf("the block's ask is credited to %+v, want %+v, its recorded author", opened.Author, author)
	}
	requireLiveText(t, handler, spec, `#closed-decision state="open"`)
}

// recordedAskAuthor is the author doc_ask_block_authors records for document's ask block
// blockID, and whether it records one.
func recordedAskAuthor(t *testing.T, database *store.Store, document, blockID string) (model.Actor, bool) {
	t.Helper()
	var raw []byte
	err := database.Pool.QueryRow(context.Background(), `
		select actor from doc_ask_block_authors where artifact_id = $1 and block_id = $2
	`, document, blockID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Actor{}, false
	}
	if err != nil {
		t.Fatalf("read the recorded author of block %s: %v", blockID, err)
	}
	var actor model.Actor
	if err := json.Unmarshal(raw, &actor); err != nil {
		t.Fatalf("decode the recorded author of block %s: %v", blockID, err)
	}
	return actor, true
}
