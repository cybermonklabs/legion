package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type markReadGate struct {
	docs.API
	read    chan struct{}
	release chan struct{}
	once    sync.Once
}

func (g *markReadGate) VerifyMark(ctx context.Context, artifactID string, kind docs.MarkKind, id string) (docs.Anchored, error) {
	anchored, err := g.API.VerifyMark(ctx, artifactID, kind, id)
	g.once.Do(func() {
		close(g.read)
		select {
		case <-g.release:
		case <-ctx.Done():
		}
	})
	return anchored, err
}

const browserMarkID = "m-browser"

type markWritten struct {
	ID     string        `json:"id"`
	Anchor *model.Anchor `json:"anchor"`
}

func createFromABrowserMark(
	t *testing.T, kind docs.MarkKind, route string, body map[string]any, peerEdit func(*pmdoc.Node) error,
) (*anchorRig, *syncedPeer, string, markWritten) {
	t.Helper()
	rig, world := newAnchorEventRig(t, testServerOptions{settle: time.Hour, documentSocket: true}, anchorEventSpec)
	writeBrowserMark(t, rig.database, rig.documents, rig.spec, docs.MarkSpec{
		Kind: kind, ID: browserMarkID, By: model.Actor{Kind: "user", ID: "alice"},
	}, "beta")
	held := rig.blockID(t, "Alpha beta.")
	peer := rig.peer(t)
	gate := &markReadGate{API: world.served.deps.Docs, read: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(gate.release) })
	testcleanup.Add(t, release)
	world.served.deps.Docs = gate

	target := "/api/v1/issues/" + rig.key + "/" + route
	created := startJSONRequest(t, testwait.Context(t), rig.handler, http.MethodPost, target, body)
	testwait.Receive(t, "the create to read the browser's mark", gate.read)
	peer.edit(t, peerEdit)
	peer.barrier(t)
	release()
	answer := testwait.Receive(t, "the create to answer once the peer's edit reached the room", created)
	if answer.Code != http.StatusCreated {
		t.Fatalf("POST %s from the browser's mark: status=%d body=%s", target, answer.Code, answer.Body.String())
	}
	return rig, peer, held, decodeBody[markWritten](t, answer)
}

func (r *anchorRig) requireRefreshNamesItsOpenedEvent(t *testing.T, askID string) {
	t.Helper()
	opened := kindEventsAfter(t, r.database, "ask.opened", askID, 0)[0].ID
	for _, refresh := range kindEventsAfter(t, r.database, "ask.anchor_refreshed", askID, 0) {
		var payload struct {
			OpenedEventID json.RawMessage `json:"opened_event_id"`
		}
		if err := json.Unmarshal(refresh.Payload, &payload); err != nil {
			t.Fatalf("decode the stored ask.anchor_refreshed %d (%s): %v", refresh.ID, refresh.Payload, err)
		}
		if string(payload.OpenedEventID) != strconv.FormatInt(opened, 10) {
			t.Errorf("the stored ask.anchor_refreshed %d of %s carries opened_event_id %q, want %d, the id of its ask.opened event",
				refresh.ID, askID, payload.OpenedEventID, opened)
		}
	}
}

func TestACreateFromAMarkIDTakesTheBlockAPeerMovedTheMarkTo(t *testing.T) {
	t.Parallel()
	const moved = "later-half"
	anchor := map[string]any{"artifact": "spec", "mark_id": browserMarkID}
	for _, create := range []struct {
		name, route, table, event, refreshed string
		kind                                 docs.MarkKind
		body                                 map[string]any
	}{
		{name: "a comment", route: "comments", table: "comments", event: "comment.created", refreshed: "comment.anchor_refreshed",
			kind: docs.MarkComment, body: map[string]any{"body": "On beta.", "anchor": anchor}},
		{name: "an ask", route: "asks", table: "asks", event: "ask.opened", refreshed: "ask.anchor_refreshed",
			kind: docs.MarkAsk, body: map[string]any{"question": "Is beta right?", "anchor": anchor}},
	} {
		t.Run(create.name, func(t *testing.T) {
			rig, _, held, written := createFromABrowserMark(t, create.kind, create.route, create.body, func(tree *pmdoc.Node) error {
				return splitPeerBlock(tree, "beta", moved)
			})

			if written.Anchor == nil || written.Anchor.BlockID == nil || *written.Anchor.BlockID != moved {
				t.Errorf("the 201 answer carries the anchor %+v, want block_id %q, the half the peer's split moved the mark to from %q",
					written.Anchor, moved, held)
			}
			if row, holds := rowAnchor(t, rig.database, create.table, written.ID); !holds || row.BlockID == nil || *row.BlockID != moved {
				t.Errorf("the %s row holds %s, want block_id %q", create.table, row, moved)
			}
			for _, event := range eventAnchors(t, rig.database, create.event, written.ID, 0) {
				if !event.carries || event.anchor.BlockID == nil || *event.anchor.BlockID != moved {
					t.Errorf("the %s event %d carries %s, want block_id %q", create.event, event.event, event.anchor, moved)
				}
			}
			requireAppendedBefore(t, rig.database, written.ID, create.event, create.refreshed)
			if create.kind == docs.MarkAsk {
				rig.requireRefreshNamesItsOpenedEvent(t, written.ID)
			}
		})
	}

	t.Run("a comment whose block the peer deleted", func(t *testing.T) {
		rig, _, held, written := createFromABrowserMark(t, docs.MarkComment, "comments", map[string]any{"body": "On beta.", "anchor": anchor},
			func(tree *pmdoc.Node) error { return dropPeerBlock(tree, "Alpha ") })

		if row, holds := rowAnchor(t, rig.database, "comments", written.ID); !holds || row.BlockID != nil || !row.Orphaned {
			t.Errorf("the comments row holds %s, want it orphaned and naming no block", row)
		}
		rig.requireCleared(t, "after the create whose refresh cleared the block id", "comments", written.ID, held)
		requireAnswerCarriesTheRowsAnchor(t, rig.database, "the 201 answer", "comments", written.ID, written.Anchor)
		requireEventCarriesTheRowsAnchor(t, rig.database, "comment.created", anchoredEventWrite{table: "comments", id: written.ID})
		requireAppendedBefore(t, rig.database, written.ID, "comment.created", "comment.anchor_refreshed")
		if cleared := rig.clearEvents(t, written.ID); !slices.Contains(cleared, held) {
			t.Errorf("the comment's events record the clears %v, want one of %q", cleared, held)
		}
	})

	t.Run("an ask whose block the peer deleted, closed before the block comes back", func(t *testing.T) {
		var deleted *pmdoc.Node
		rig, peer, held, written := createFromABrowserMark(t, docs.MarkAsk, "asks", map[string]any{"question": "Is beta right?", "anchor": anchor},
			func(tree *pmdoc.Node) error {
				index, block, err := peerBlock(tree, "Alpha ")
				if err != nil {
					return err
				}
				deleted = block
				replaceChild(tree, index)
				return nil
			})

		var stored, latest int
		if err := rig.database.Pool.QueryRow(context.Background(), `
			select (select (anchor->>'version')::int from asks where id = $1),
				(select max(number) from artifact_versions where artifact_id = $2)
		`, written.ID, rig.spec).Scan(&stored, &latest); err != nil {
			t.Fatalf("read the ask's stored anchor version and the document's latest version: %v", err)
		}
		if stored != latest || written.Anchor == nil || written.Anchor.Version != latest {
			t.Errorf("the ask's row stores anchor version %d and the 201 answer carries %+v, want version %d, the one the create's snapshot wrote",
				stored, written.Anchor, latest)
		}
		if row, holds := rowAnchor(t, rig.database, "asks", written.ID); !holds || row.BlockID != nil || !row.Orphaned {
			t.Errorf("the asks row holds %s, want it orphaned and naming no block", row)
		}
		rig.requireCleared(t, "after the create whose refresh cleared the block id", "asks", written.ID, held)
		requireEventCarriesTheRowsAnchor(t, rig.database, "ask.opened", anchoredEventWrite{table: "asks", id: written.ID})
		requireAppendedBefore(t, rig.database, written.ID, "ask.opened", "ask.anchor_refreshed")
		rig.requireRefreshNamesItsOpenedEvent(t, written.ID)
		if cleared := rig.clearEvents(t, written.ID); !slices.Contains(cleared, held) {
			t.Errorf("the ask's events record the clears %v, want one of %q", cleared, held)
		}

		rig.post(t, "resolve the ask", "/api/v1/asks/"+written.ID+"/resolve",
			map[string]any{"kind": "resolved", "reason": "Decided elsewhere."})
		peer.edit(t, func(tree *pmdoc.Node) error {
			index, intro, err := peerBlock(tree, "Intro")
			if err != nil {
				return err
			}
			replaceChild(tree, index, intro, deleted)
			return nil
		})
		peer.barrier(t)
		rig.settlePeerUpdates(t)
		placed := rig.blockID(t, "Alpha beta.")
		if row, holds := rowAnchor(t, rig.database, "asks", written.ID); !holds || row.BlockID == nil || *row.BlockID != placed {
			t.Errorf("after the block came back and the settlement ran, the closed ask's row holds %s, want block_id %q, the block holding its mark",
				row, placed)
		}
	})
}
