package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const anchorEventSpec = "Intro.\n\nAlpha beta.\n\nOutro.\n"

type anchorFields struct {
	Quote    string  `json:"quote"`
	Orphaned bool    `json:"orphaned"`
	BlockID  *string `json:"block_id"`
}

func (a anchorFields) String() string {
	block := "null"
	if a.BlockID != nil {
		block = strconv.Quote(*a.BlockID)
	}
	return fmt.Sprintf("quote %q orphaned %t block_id %s", a.Quote, a.Orphaned, block)
}

func newAnchorEventRig(t *testing.T, options testServerOptions, markdown string) (*anchorRig, *asOfThreadWorld) {
	t.Helper()
	handler, database, deps, served := newRegisteredTestServer(t, options)
	documents, ok := deps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("the server's document service is %T, want *docs.Service", deps.Docs)
	}
	issue := createInteractionIssue(t, handler, "ANCE", "Anchored events", markdown)
	rig := &anchorRig{
		handler: handler, database: database, documents: documents,
		key: issue.Key, spec: issue.PrimaryArtifactID,
	}
	return rig, &asOfThreadWorld{handler: handler, served: served}
}

func peerDeletesTheAnchoredBlock(t *testing.T, rig *anchorRig) {
	t.Helper()
	peer := rig.peer(t)
	peer.edit(t, func(tree *pmdoc.Node) error { return dropPeerBlock(tree, "Alpha ") })
	peer.barrier(t)
}

func rowAnchor(t *testing.T, database *store.Store, table, id string) (anchorFields, bool) {
	t.Helper()
	var encoded []byte
	if err := database.Pool.QueryRow(context.Background(),
		`select anchor from `+table+` where id = $1`, id).Scan(&encoded); err != nil {
		t.Fatalf("read the anchor of the %s row %s: %v", table, id, err)
	}
	return decodeAnchorFields(t, "the "+table+" row", encoded)
}

type carriedAnchor struct {
	event   int64
	anchor  anchorFields
	carries bool
}

type kindEvent struct {
	ID      int64
	Payload []byte
}

func kindEventsAfter(t *testing.T, database *store.Store, kind, id string, after int64) []kindEvent {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id, payload from events
		where type = $1 and payload->>'id' = $2 and id > $3 order by id
	`, kind, id, after)
	if err != nil {
		t.Fatalf("read the %s events of %s after the event %d: %v", kind, id, after, err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowToStructByPos[kindEvent])
	if err != nil {
		t.Fatalf("read the %s events of %s after the event %d: %v", kind, id, after, err)
	}
	if len(stored) == 0 {
		t.Fatalf("the write stored no %s of %s after the event %d", kind, id, after)
	}
	return stored
}

func requireAppendedBefore(t *testing.T, database *store.Store, id, first, then string) {
	t.Helper()
	earlier, later := kindEventsAfter(t, database, first, id, 0)[0], kindEventsAfter(t, database, then, id, 0)[0]
	if later.ID < earlier.ID {
		t.Errorf("the write appended %s as event %d and %s as event %d, want %s first", then, later.ID, first, earlier.ID, first)
	}
}

func eventAnchors(t *testing.T, database *store.Store, kind, id string, after int64) []carriedAnchor {
	t.Helper()
	stored := kindEventsAfter(t, database, kind, id, after)
	carried := make([]carriedAnchor, 0, len(stored))
	for _, event := range stored {
		var payload struct {
			Anchor json.RawMessage `json:"anchor"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("decode the %s event %d (%s): %v", kind, event.ID, event.Payload, err)
		}
		anchor, carries := decodeAnchorFields(t, fmt.Sprintf("the %s event %d", kind, event.ID), payload.Anchor)
		carried = append(carried, carriedAnchor{event: event.ID, anchor: anchor, carries: carries})
	}
	return carried
}

func decodeAnchorFields(t *testing.T, what string, encoded []byte) (anchorFields, bool) {
	t.Helper()
	if len(encoded) == 0 || string(encoded) == "null" {
		return anchorFields{}, false
	}
	var anchor anchorFields
	if err := json.Unmarshal(encoded, &anchor); err != nil {
		t.Fatalf("decode the anchor of %s (%s): %v", what, encoded, err)
	}
	return anchor, true
}

func requireEventCarriesTheRowsAnchor(t *testing.T, database *store.Store, kind string, write anchoredEventWrite) {
	t.Helper()
	held, holds := rowAnchor(t, database, write.table, write.id)
	for _, event := range eventAnchors(t, database, kind, write.id, write.after) {
		switch {
		case holds != event.carries:
			t.Errorf("the %s %d of %s carries an anchor (%t) while its row holds one (%t): %s against %s",
				kind, event.event, write.id, event.carries, holds, event.anchor, held)
		case holds && event.anchor.String() != held.String():
			t.Errorf("the %s %d of %s carries %s, want %s, the anchor its write left on the row",
				kind, event.event, write.id, event.anchor, held)
		}
	}
}

func requireAnswerCarriesTheRowsAnchor(t *testing.T, database *store.Store, what, table, id string, answered *model.Anchor) {
	t.Helper()
	held, holds := rowAnchor(t, database, table, id)
	if (answered != nil) != holds {
		t.Errorf("%s of %s carries an anchor (%t) while its row holds one (%t): %+v against %s", what, id, answered != nil, holds, answered, held)
		return
	}
	if answered == nil {
		return
	}
	carried := anchorFields{Quote: answered.Quote, Orphaned: answered.Orphaned, BlockID: answered.BlockID}
	if carried.String() != held.String() {
		t.Errorf("%s of %s carries %s, want %s, the anchor its write left on the row", what, id, carried, held)
	}
}

type anchoredEventWrite struct {
	table, id string
	after     int64
}

func (r *anchorRig) postPatch(t *testing.T, what, target string, body any) {
	t.Helper()
	response := dispatchRequest(t, r.handler, http.MethodPatch, target, body, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
	}
}

func refreshEventOrphanedBefore(t *testing.T, database *store.Store, kind, id string, after int64) (bool, bool, bool) {
	t.Helper()
	var stands bool
	var flag *bool
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) > 0, bool_or((payload->>'orphaned_before')::boolean) from (
			select payload from events
			where type = $1 and payload->>'id' = $2 and id > $3 order by id desc limit 1
		) newest
	`, kind, id, after).Scan(&stands, &flag); err != nil {
		t.Fatalf("read the orphaned_before of the newest %s of %s: %v", kind, id, err)
	}
	if flag == nil {
		return stands, false, false
	}
	return stands, true, *flag
}

func refreshEventBlockID(t *testing.T, database *store.Store, kind, id string, after int64) (string, bool) {
	t.Helper()
	var stands bool
	var block *string
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) > 0, max(payload->'anchor'->>'block_id') from (
			select payload from events
			where type = $1 and payload->>'id' = $2 and id > $3 order by id desc limit 1
		) newest
	`, kind, id, after).Scan(&stands, &block); err != nil {
		t.Fatalf("read the block id of the newest %s of %s: %v", kind, id, err)
	}
	if block == nil {
		return "", stands
	}
	return *block, stands
}

func requireOrphanedBefore(t *testing.T, database *store.Store, when, kind, id string, after int64, want bool) {
	t.Helper()
	stands, carried, flag := refreshEventOrphanedBefore(t, database, kind, id, after)
	if !stands || !carried || flag != want {
		t.Errorf("%s: the newest %s of %s stands (%t) and carries orphaned_before (%t) as %t; want one carrying %t, the flag the refresh read on the row",
			when, kind, id, stands, carried, flag, want)
	}
}

func TestARefreshEventSaysTheOrphanedFlagItRead(t *testing.T) {
	t.Parallel()

	t.Run("a first orphaning, for a comment and for an ask", func(t *testing.T) {
		rig, _ := newAnchorEventRig(t, testServerOptions{settle: time.Hour, documentSocket: true}, anchorEventSpec)
		comment := rig.comment(t, "On beta.", "beta", nil)
		ask := rig.ask(t, "Is beta right?", "beta")
		before := lastEventID(t, rig.database)
		peerDeletesTheAnchoredBlock(t, rig)
		rig.settlePeerUpdates(t)

		requireOrphanedBefore(t, rig.database, "after the deletion that orphaned it",
			"comment.anchor_refreshed", comment.ID, before, false)
		requireOrphanedBefore(t, rig.database, "after the deletion that orphaned it",
			"ask.anchor_refreshed", ask.ID, before, false)
	})

	t.Run("an explicit restoration of the mark, for a comment and for an ask", func(t *testing.T) {
		rig, _ := newAnchorEventRig(t, testServerOptions{settle: time.Hour, documentSocket: true}, anchorEventSpec)
		comment := rig.comment(t, "On beta.", "beta", nil)
		ask := rig.ask(t, "Is beta right?", "beta")
		peer := rig.peer(t)
		peer.edit(t, func(tree *pmdoc.Node) error { return dropMarkedRuns(tree) })
		peer.barrier(t)
		rig.settlePeerUpdates(t)
		if read := rig.readComment(t, comment.ID); read.Anchor == nil || !read.Anchor.Orphaned {
			t.Fatalf("the comment reads %+v before the restoration, want it orphaned", read.Anchor)
		}
		before := lastEventID(t, rig.database)

		peer.edit(t, func(tree *pmdoc.Node) error {
			return restoreMarkedRun(tree, "beta", []pmdoc.Mark{
				{Type: string(docs.MarkComment), Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some(comment.Anchor.MarkID)}}},
				{Type: string(docs.MarkAsk), Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some(ask.Anchor.MarkID)}}},
			})
		})
		peer.barrier(t)
		rig.settlePeerUpdates(t)
		if read := rig.readComment(t, comment.ID); read.Anchor == nil || read.Anchor.Orphaned {
			t.Fatalf("the comment reads %+v after the restoration, want it attached again", read.Anchor)
		}

		requireOrphanedBefore(t, rig.database, "after the restoration of its mark",
			"comment.anchor_refreshed", comment.ID, before, true)
		requireOrphanedBefore(t, rig.database, "after the restoration of its mark",
			"ask.anchor_refreshed", ask.ID, before, true)
	})

	t.Run("a split that moves an attached anchor's block id", func(t *testing.T) {
		rig, _ := newAnchorEventRig(t, testServerOptions{settle: time.Hour, documentSocket: true}, anchorEventSpec)
		comment := rig.comment(t, "On beta.", "beta", nil)
		before := lastEventID(t, rig.database)
		peer := rig.peer(t)
		peer.edit(t, func(tree *pmdoc.Node) error { return splitPeerBlock(tree, "beta", "later-half") })
		peer.barrier(t)
		rig.settlePeerUpdates(t)

		requireOrphanedBefore(t, rig.database, "after the split that moved its block id",
			"comment.anchor_refreshed", comment.ID, before, false)
		if moved, stands := refreshEventBlockID(t, rig.database, "comment.anchor_refreshed", comment.ID, before); stands &&
			moved != "later-half" {
			t.Errorf("the split's comment.anchor_refreshed names the block %q, want the later half's id", moved)
		}
	})

	t.Run("a clear of an already-orphaned row", func(t *testing.T) {
		rig, _ := newAnchorEventRig(t, testServerOptions{settle: time.Hour, documentSocket: true}, anchorEventSpec)
		comment := rig.comment(t, "On beta.", "beta", nil)
		held := *comment.Anchor.BlockID
		peer := rig.peer(t)
		peer.edit(t, func(tree *pmdoc.Node) error { return dropMarkedRuns(tree) })
		peer.barrier(t)
		rig.settlePeerUpdates(t)
		if read := rig.readComment(t, comment.ID); read.Anchor == nil || !read.Anchor.Orphaned {
			t.Fatalf("the comment reads %+v, want it orphaned before its block goes", read.Anchor)
		}
		before := lastEventID(t, rig.database)

		peer.edit(t, func(tree *pmdoc.Node) error { return dropPeerBlock(tree, "Alpha") })
		peer.barrier(t)
		rig.settlePeerUpdates(t)

		requireOrphanedBefore(t, rig.database, "after the block of an orphan was deleted",
			"comment.anchor_refreshed", comment.ID, before, true)
		if cleared := rig.clearEvents(t, comment.ID); !slices.Contains(cleared, held) {
			t.Errorf("the clear's events carry the cleared block ids %v, want the %q the row held among them", cleared, held)
		}
	})
}

func restoreMarkedRun(tree *pmdoc.Node, words string, marks []pmdoc.Mark) error {
	for _, child := range tree.Children {
		if !strings.HasPrefix(blockText(child), "Alpha") {
			continue
		}
		child.Children = append(child.Children, &pmdoc.Node{
			Type: "text", Text: " " + words, Marks: marks,
		})
		return nil
	}
	return fmt.Errorf("the document holds no block the marks of %q stood in", words)
}
