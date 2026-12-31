//go:build testhooks

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest/schemapage"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type anchorCommandIdentity struct{}

func (anchorCommandIdentity) Login(*http.Request) (string, error) { return "alice", nil }

type anchorCommandWorld struct {
	database   *store.Store
	url        string
	documents  *docs.Service
	handler    http.Handler
	issue      string
	artifactID string
}

func newAnchorCommandWorld(t *testing.T, markdown string) *anchorCommandWorld {
	t.Helper()
	database := storetest.Open(t)
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{
		Store: database, Events: broker, Settle: time.Hour, Identity: anchorCommandIdentity{},
	})
	t.Cleanup(func() { _ = documents.Shutdown(context.Background()) })
	people := peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)
	if err := people.Record(t.Context(), "alice"); err != nil {
		t.Fatalf("record alice: %v", err)
	}
	world := &anchorCommandWorld{
		database: database, url: database.Pool.Config().ConnString(), documents: documents,
		handler: routerFor(t, resolveWith(t, nil), routes.AppContextOptions{
			Store: database, Docs: documents, Events: broker, People: people,
		}),
	}
	world.send(t, "create the project", http.MethodPost, "/api/v1/projects",
		map[string]string{"key": "DOC", "name": "Documents"}, http.StatusCreated, nil)
	var issue struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	world.send(t, "create the issue", http.MethodPost, "/api/v1/issues",
		map[string]string{"project": "DOC", "title": "Document", "spec": markdown}, http.StatusCreated, &issue)
	world.issue, world.artifactID = issue.Key, issue.PrimaryArtifactID
	return world
}

func (w *anchorCommandWorld) send(t *testing.T, what, method, target string, body any, status int, into any) {
	t.Helper()
	response := serve(w.handler, personRequest(t, method, target, body, "alice"))
	if response.Code != status {
		t.Fatalf("%s: %s %s answered %d %s, want %d", what, method, target, response.Code, response.Body.String(), status)
	}
	if into == nil {
		return
	}
	if err := json.Unmarshal(response.Body.Bytes(), into); err != nil {
		t.Fatalf("%s: decode %s: %v", what, response.Body.String(), err)
	}
}

func (w *anchorCommandWorld) comment(t *testing.T, quote string) (string, *string) {
	t.Helper()
	var created struct {
		ID     string `json:"id"`
		Anchor *struct {
			BlockID *string `json:"block_id"`
		} `json:"anchor"`
	}
	w.send(t, "comment on "+strconv.Quote(quote), http.MethodPost, "/api/v1/issues/"+w.issue+"/comments", map[string]any{
		"body": "On " + quote + ".", "anchor": map[string]any{"artifact": "spec", "quote": quote},
	}, http.StatusCreated, &created)
	if created.ID == "" || created.Anchor == nil {
		t.Fatalf("the comment on %q answers no id or no anchor", quote)
	}
	return created.ID, created.Anchor.BlockID
}

func (w *anchorCommandWorld) edit(t *testing.T, what string, ops ...map[string]any) {
	t.Helper()
	w.send(t, what, http.MethodPost, "/api/v1/artifacts/"+w.artifactID+"/edits", map[string]any{"ops": ops}, http.StatusOK, nil)
}

func (w *anchorCommandWorld) legacy(t *testing.T, id string, orphaned bool) {
	t.Helper()
	if _, err := w.database.Pool.Exec(context.Background(), `
		update comments
		set anchor = jsonb_set(anchor - 'block_id' - 'cleared_block_id', '{orphaned}', to_jsonb($2::boolean))
		where id = $1
	`, id, orphaned); err != nil {
		t.Fatalf("store the comment %s as a release before block ids wrote it: %v", id, err)
	}
}

func (w *anchorCommandWorld) blockOf(t *testing.T, quote string) string {
	t.Helper()
	var read struct {
		Markdown string `json:"markdown"`
		Blocks   []struct {
			ID   string `json:"id"`
			From int    `json:"from"`
			To   int    `json:"to"`
		} `json:"blocks"`
	}
	w.send(t, "read the blocks of the document", http.MethodGet, "/api/v1/artifacts/"+w.artifactID+"/text?blocks=true",
		nil, http.StatusOK, &read)
	found := -1
	for index, block := range read.Blocks {
		if !strings.Contains(read.Markdown[block.From:block.To], quote) {
			continue
		}
		if found < 0 || block.To-block.From < read.Blocks[found].To-read.Blocks[found].From {
			found = index
		}
	}
	if found < 0 {
		t.Fatalf("no block of %q holds %q", read.Markdown, quote)
	}
	return read.Blocks[found].ID
}

type anchorCommandRead struct {
	block, anchorBlock string
}

func (w *anchorCommandWorld) read(t *testing.T, id string) anchorCommandRead {
	t.Helper()
	var read struct {
		Comment struct {
			Anchor *struct {
				BlockID *string `json:"block_id"`
			} `json:"anchor"`
			AnchorBlock *struct {
				ID string `json:"id"`
			} `json:"anchor_block"`
			AnchorBlockError string `json:"anchor_block_error"`
		} `json:"comment"`
	}
	w.send(t, "read the comment "+id, http.MethodGet, "/api/v1/comments/"+id, nil, http.StatusOK, &read)
	if read.Comment.AnchorBlockError != "" {
		t.Fatalf("the read of the comment %s answers anchor_block_error %q, so it could not read the document", id, read.Comment.AnchorBlockError)
	}
	var got anchorCommandRead
	if read.Comment.Anchor != nil && read.Comment.Anchor.BlockID != nil {
		got.block = *read.Comment.Anchor.BlockID
	}
	if read.Comment.AnchorBlock != nil {
		got.anchorBlock = read.Comment.AnchorBlock.ID
	}
	return got
}

func (w *anchorCommandWorld) run(t *testing.T) string {
	t.Helper()
	if err := w.documents.Quiesce(context.Background()); err != nil {
		t.Fatalf("quiesce the document service before the command: %v", err)
	}
	var out bytes.Buffer
	if status := backfillAnchorBlocks(context.Background(), w.url, "", text.Origins{}, &out); status != 0 {
		t.Fatalf("backfill-anchor-blocks exited %d, want 0:\n%s", status, out.String())
	}
	if !strings.Contains(out.String(), "backfill-anchor-blocks: comments=") {
		t.Fatalf("backfill-anchor-blocks wrote no report:\n%s", out.String())
	}
	return out.String()
}

func (w *anchorCommandWorld) peerEdit(t *testing.T, text string, change func(*pmdoc.Node) error) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(w.documents.ServeHTTP))
	t.Cleanup(server.Close)
	document := crdt.New()
	peer := docstest.Dial(t,
		"ws"+strings.TrimPrefix(server.URL, "http")+"/ws/doc/"+w.artifactID+
			"?"+schemapage.Query(),
		http.Header{"X-Dispatch-User": []string{"alice"}}, w.artifactID, document)
	t.Cleanup(peer.Close)
	if _, err := peer.AwaitAuthentication(t, strconv.Itoa(pmdoc.SchemaVersion())); err != nil {
		t.Fatalf("authenticate the peer: %v", err)
	}
	if err := peer.AwaitText(t, peerMarkdown, text); err != nil {
		t.Fatalf("the peer's copy of the document: %v", err)
	}
	fragment := document.GetXmlFragment("prosemirror")
	var changeErr error
	if _, err := peer.Send(func(txn *crdt.Transaction) {
		tree, err := pmdoc.ReadInTransaction(txn, fragment)
		if err != nil {
			changeErr = err
			return
		}
		if changeErr = change(tree); changeErr != nil {
			return
		}
		changeErr = pmdoc.Update(txn, fragment, tree)
	}); err != nil || changeErr != nil {
		t.Fatalf("the peer's edit: %v %v", err, changeErr)
	}
	testwait.UntilPolling(t, 20*time.Millisecond, "the room's text to show the peer's edit", func() (string, bool) {
		markdown, err := w.documents.Text(context.Background(), w.artifactID)
		if err != nil {
			t.Fatalf("read the room's text: %v", err)
		}
		return markdown, markdown != text
	})
	peer.Close()
	if err := w.documents.Quiesce(context.Background()); err != nil {
		t.Fatalf("quiesce the document service: %v", err)
	}
}

func peerMarkdown(peer *docstest.Peer) string {
	tree, err := pmdoc.Read(peer.Doc.GetXmlFragment("prosemirror"))
	if err != nil {
		return fmt.Sprintf("(does not read: %v)", err)
	}
	markdown, err := pmdoc.Render(tree)
	if err != nil {
		return fmt.Sprintf("(does not render: %v)", err)
	}
	return markdown
}

func splitUnderOneBlockID(word string) func(*pmdoc.Node) error {
	return func(tree *pmdoc.Node) error {
		for index, child := range tree.Children {
			cut := -1
			for run, node := range child.Children {
				if node.Type == "text" && strings.Contains(node.Text, word) {
					cut = run
					break
				}
			}
			if cut <= 0 {
				continue
			}
			first := &pmdoc.Node{Type: child.Type, Attrs: child.Attrs, Children: child.Children[:cut]}
			second := &pmdoc.Node{Type: child.Type, Attrs: child.Attrs, Children: child.Children[cut:]}
			if last := first.Children[len(first.Children)-1]; last.Type == "text" {
				last.Text = strings.TrimRight(last.Text, " ")
			}
			children := make([]*pmdoc.Node, 0, len(tree.Children)+1)
			children = append(children, tree.Children[:index]...)
			children = append(children, first, second)
			children = append(children, tree.Children[index+1:]...)
			tree.Children = children
			return nil
		}
		return fmt.Errorf("no top-level block holds %q", word)
	}
}

func TestTheBackfillAnchorBlocksCommandLeavesAnOrphanWithoutABlock(t *testing.T) {
	t.Parallel()

	t.Run("an orphaned row whose quote stands once", func(t *testing.T) {
		t.Parallel()
		world := newAnchorCommandWorld(t, "Introduction.\n\nTarget passage.\n")
		comment, block := world.comment(t, "Target passage")
		if block == nil {
			t.Fatal("the comment on Target passage pinned no block")
		}
		world.edit(t, "delete the anchored block", map[string]any{"op": "delete", "block": *block})
		world.edit(t, "write the quote again, unmarked, in a paragraph of its own",
			map[string]any{"op": "insert", "markdown": "Target passage.", "after": "end"})
		world.legacy(t, comment, true)

		world.run(t)

		if read := world.read(t, comment); read != (anchorCommandRead{}) {
			t.Errorf("after the command the orphan reads block_id %q, anchor_block %q, want neither", read.block, read.anchorBlock)
		}
	})

	t.Run("a resolved row whose quote a later edit wrote again", func(t *testing.T) {
		t.Parallel()
		world := newAnchorCommandWorld(t, "one\n\ntwo\n\nOther passage.\n")
		comment, block := world.comment(t, "one two")
		if block != nil {
			t.Fatalf("the comment across the two paragraphs pinned the block %q, want none", *block)
		}
		world.send(t, "resolve the comment", http.MethodPost, "/api/v1/comments/"+comment+"/resolve",
			map[string]any{}, http.StatusOK, nil)
		first, second := world.blockOf(t, "one"), world.blockOf(t, "two")
		world.edit(t, "delete both marked paragraphs",
			map[string]any{"op": "delete", "block": first}, map[string]any{"op": "delete", "block": second})
		world.edit(t, "write the quote again, unmarked, in a paragraph of its own",
			map[string]any{"op": "insert", "markdown": "one two", "after": "end"})

		world.run(t)

		if read := world.read(t, comment); read != (anchorCommandRead{}) {
			t.Errorf("after the command the resolved row reads block_id %q, anchor_block %q, the copy of its quote; want neither",
				read.block, read.anchorBlock)
		}
	})

	t.Run("a legacy row whose mark stands", func(t *testing.T) {
		t.Parallel()
		world := newAnchorCommandWorld(t, "Introduction.\n\nTarget passage.\n")
		comment, _ := world.comment(t, "Target passage")
		world.legacy(t, comment, false)

		world.run(t)

		want := world.blockOf(t, "Target passage")
		if read := world.read(t, comment); read != (anchorCommandRead{block: want, anchorBlock: want}) {
			t.Errorf("after the command the row reads block_id %q, anchor_block %q, want %q, the block that holds its mark",
				read.block, read.anchorBlock, want)
		}
	})

	t.Run("two orphaned rows, one whose mark was restored", func(t *testing.T) {
		t.Parallel()
		world := newAnchorCommandWorld(t, "Introduction.\n\nRestored passage.\n\nCopied passage.\n")
		restored, _ := world.comment(t, "Restored passage")
		copied, block := world.comment(t, "Copied passage")
		if block == nil {
			t.Fatal("the comment on Copied passage pinned no block")
		}
		world.edit(t, "delete the copied row's block", map[string]any{"op": "delete", "block": *block})
		world.edit(t, "write its quote again, unmarked, in a paragraph of its own",
			map[string]any{"op": "insert", "markdown": "Copied passage.", "after": "end"})
		world.legacy(t, restored, true)
		world.legacy(t, copied, true)

		world.run(t)

		want := world.blockOf(t, "Restored passage")
		if read := world.read(t, restored); read != (anchorCommandRead{block: want, anchorBlock: want}) {
			t.Errorf("after the command the restored row reads block_id %q, anchor_block %q, want %q, the block that holds its own mark",
				read.block, read.anchorBlock, want)
		}
		if read := world.read(t, copied); read != (anchorCommandRead{}) {
			t.Errorf("after the command the orphan reads block_id %q, anchor_block %q, the block of a copy of its quote; want neither",
				read.block, read.anchorBlock)
		}
	})

	t.Run("a row whose mark lies in the second of two halves holding one id", func(t *testing.T) {
		t.Parallel()
		world := newAnchorCommandWorld(t, "Introduction.\n\nAlpha beta.\n")
		comment, held := world.comment(t, "beta")
		if held == nil {
			t.Fatal("the comment on beta pinned no block")
		}
		world.legacy(t, comment, false)
		world.peerEdit(t, "Introduction.\n\nAlpha beta.\n", splitUnderOneBlockID("beta"))

		world.run(t)

		read := world.read(t, comment)
		if read.block == *held {
			t.Errorf("the command pinned the row to %q, the id both halves held, want the second half's new id", read.block)
		}
		if want := world.blockOf(t, "beta"); read != (anchorCommandRead{block: want, anchorBlock: want}) {
			t.Errorf("after the command the row reads block_id %q, anchor_block %q, want %q, the block that holds its mark once the repeat was repaired",
				read.block, read.anchorBlock, want)
		}
	})
}
