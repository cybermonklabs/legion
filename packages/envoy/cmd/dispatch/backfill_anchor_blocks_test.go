package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
)

type anchorCommandIdentity struct{}

func (anchorCommandIdentity) Login(*http.Request) (string, error) { return "alice", nil }

type anchorCommandWorld struct {
	database   *store.Store
	url        string
	documents  *docs.Service
	artifactID string
}

func newAnchorCommandWorld(t *testing.T, markdown string) *anchorCommandWorld {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	for _, seed := range []struct {
		what, query string
	}{
		{"the project", `insert into projects (key, name, default_assignee) values ('DOC', 'Documents', 'alice')`},
		{"the issue", `insert into issues (key, project_key, number, title, created_by, rank)
			values ('DOC-1', 'DOC', 1, 'Document', '{"kind":"user","id":"alice"}', 'U')`},
	} {
		if _, err := database.Pool.Exec(ctx, seed.query); err != nil {
			t.Fatalf("seed %s: %v", seed.what, err)
		}
	}
	var artifactID string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('DOC-1', 'DOC', 'spec-md', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&artifactID); err != nil {
		t.Fatalf("seed the artifact: %v", err)
	}
	documents := docs.New(docs.Deps{
		Store: database, Events: events.NewBroker(), Settle: time.Hour, Identity: anchorCommandIdentity{},
	})
	t.Cleanup(func() { _ = documents.Shutdown(context.Background()) })
	world := &anchorCommandWorld{
		database: database, url: database.Pool.Config().ConnString(), documents: documents, artifactID: artifactID,
	}
	world.write(t, "seed the document's text", func(ctx context.Context) error {
		_, err := documents.SeedText(ctx, artifactID, markdown, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	return world
}

func (w *anchorCommandWorld) write(t *testing.T, what string, run func(ctx context.Context) error) {
	t.Helper()
	ctx := context.Background()
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction to %s: %v", what, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	joined, ledger := w.documents.Join(ctx, tx)
	defer ledger.Discard()
	if err := run(joined); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the transaction to %s: %v", what, err)
	}
}

func (w *anchorCommandWorld) mark(t *testing.T, markID, quote string) string {
	t.Helper()
	var anchored docs.Anchored
	w.write(t, fmt.Sprintf("mark %q", quote), func(ctx context.Context) (err error) {
		anchored, err = w.documents.MarkQuote(ctx, w.artifactID, docs.MarkSpec{
			Kind: docs.MarkComment, ID: markID, By: model.Actor{Kind: "user", ID: "alice"},
		}, quote, nil)
		return err
	})
	return anchored.BlockID
}

func (w *anchorCommandWorld) comment(t *testing.T, id, markID, quote string, resolved, orphaned bool) string {
	t.Helper()
	if _, err := w.database.Pool.Exec(context.Background(), `
		insert into comments (id, issue_key, author, body, resolved, anchor)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Anchored comment', $2,
			jsonb_build_object('artifact_id', $3::text, 'mark_id', $4::text, 'version', 1,
				'quote', $5::text, 'orphaned', $6::boolean))
	`, id, resolved, w.artifactID, markID, quote, orphaned); err != nil {
		t.Fatalf("insert the comment %s: %v", id, err)
	}
	return id
}

func (w *anchorCommandWorld) edit(t *testing.T, what string, ops ...model.EditOp) {
	t.Helper()
	w.write(t, what, func(ctx context.Context) error {
		_, err := w.documents.ApplyOps(ctx, w.artifactID, ops, model.Actor{Kind: "user", ID: "alice"}, nil)
		return err
	})
}

func (w *anchorCommandWorld) blockOf(t *testing.T, quote string) string {
	t.Helper()
	markdown, blocks, err := w.documents.TextWithBlocks(context.Background(), w.artifactID)
	if err != nil {
		t.Fatalf("read the blocks of the document to find %q: %v", quote, err)
	}
	found := -1
	for index, block := range blocks {
		if !strings.Contains(markdown[block.From:block.To], quote) {
			continue
		}
		if found < 0 || block.To-block.From < blocks[found].To-blocks[found].From {
			found = index
		}
	}
	if found < 0 {
		t.Fatalf("no block of %q holds %q", markdown, quote)
	}
	return blocks[found].ID
}

func (w *anchorCommandWorld) blockNamed(t *testing.T, id string) string {
	t.Helper()
	var block string
	if err := w.database.Pool.QueryRow(context.Background(),
		`select coalesce(anchor->>'block_id', '') from comments where id = $1`, id).Scan(&block); err != nil {
		t.Fatalf("read the block id of the comment %s: %v", id, err)
	}
	return block
}

func (w *anchorCommandWorld) run(t *testing.T) string {
	t.Helper()
	var out bytes.Buffer
	if status := backfillAnchorBlocks(context.Background(), w.url, "", text.Origins{}, &out); status != 0 {
		t.Fatalf("backfill-anchor-blocks exited %d, want 0:\n%s", status, out.String())
	}
	if !strings.Contains(out.String(), "backfill-anchor-blocks: asks=") {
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
			"?schema_version="+strconv.Itoa(pmdoc.SchemaVersion()),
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
		comment := world.comment(t, "00000000-0000-4000-8000-000000000201", "m-orphan", "Target passage", false, true)

		world.run(t)

		if block := world.blockNamed(t, comment); block != "" {
			t.Errorf("the command pinned the orphan to %q, want it left with no block", block)
		}
	})

	t.Run("a resolved row whose quote a later edit wrote again", func(t *testing.T) {
		t.Parallel()
		world := newAnchorCommandWorld(t, "one\n\ntwo\n\nOther passage.\n")
		if block := world.mark(t, "m-resolved", "one two"); block != "" {
			t.Fatalf("the mark across the two paragraphs pinned the block %q, want none", block)
		}
		comment := world.comment(t, "00000000-0000-4000-8000-000000000202", "m-resolved", "one two", true, false)
		first, second := world.blockOf(t, "one"), world.blockOf(t, "two")
		world.edit(t, "delete both marked paragraphs",
			model.EditOp{Op: "delete", Block: first}, model.EditOp{Op: "delete", Block: second})
		world.edit(t, "write the quote again, unmarked, in a paragraph of its own",
			model.EditOp{Op: "insert", Markdown: "one two", After: "end"})

		world.run(t)

		if block := world.blockNamed(t, comment); block != "" {
			t.Errorf("the command pinned the resolved row to %q, the copy of its quote, want it left with no block", block)
		}
	})

	t.Run("a legacy row whose mark stands", func(t *testing.T) {
		t.Parallel()
		world := newAnchorCommandWorld(t, "Introduction.\n\nTarget passage.\n")
		world.mark(t, "m-standing", "Target passage")
		comment := world.comment(t, "00000000-0000-4000-8000-000000000203", "m-standing", "Target passage", false, false)

		world.run(t)

		if block, want := world.blockNamed(t, comment), world.blockOf(t, "Target passage"); block != want {
			t.Errorf("the command pinned the row to %q, want %q, the block that holds its mark", block, want)
		}
	})

	t.Run("two orphaned rows, one whose mark was restored", func(t *testing.T) {
		t.Parallel()
		world := newAnchorCommandWorld(t, "Introduction.\n\nRestored passage.\n\nCopied passage.\n")
		world.mark(t, "m-restored", "Restored passage")
		restored := world.comment(t, "00000000-0000-4000-8000-000000000204", "m-restored", "Restored passage", false, true)
		copied := world.comment(t, "00000000-0000-4000-8000-000000000205", "m-copied", "Copied passage", false, true)

		world.run(t)

		if block, want := world.blockNamed(t, restored), world.blockOf(t, "Restored passage"); block != want {
			t.Errorf("the command pinned the restored row to %q, want %q, the block that holds its own mark", block, want)
		}
		if block := world.blockNamed(t, copied); block != "" {
			t.Errorf("the command pinned the orphan to %q, the block of a copy of its quote, want it left with no block", block)
		}
	})

	t.Run("a row whose mark lies in the second of two halves holding one id", func(t *testing.T) {
		t.Parallel()
		world := newAnchorCommandWorld(t, "Introduction.\n\nAlpha beta.\n")
		held := world.mark(t, "m-repeat", "beta")
		comment := world.comment(t, "00000000-0000-4000-8000-000000000206", "m-repeat", "beta", false, false)
		world.peerEdit(t, "Introduction.\n\nAlpha beta.\n", splitUnderOneBlockID("beta"))

		world.run(t)

		block := world.blockNamed(t, comment)
		if block == held {
			t.Errorf("the command pinned the row to %q, the id both halves held, want the second half's new id", block)
		}
		if want := world.blockOf(t, "beta"); block != want {
			t.Errorf("the command pinned the row to %q, want %q, the block that holds its mark once the repeat was repaired", block, want)
		}
	})
}
