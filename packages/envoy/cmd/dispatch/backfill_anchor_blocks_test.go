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

// anchorCommandIdentity names every document connection alice: the socket takes the identity
// service's answer and nothing else (Service.requestActor), and a peer is how a repeat comes to
// stand in a live document, since no markdown may write one id twice (pmdoc.RepeatedBlockID).
type anchorCommandIdentity struct{}

func (anchorCommandIdentity) Login(*http.Request) (string, error) { return "alice", nil }

// anchorCommandWorld is one subtest's database, with the document the command runs over and a
// service of the test's own for seeding it. The command opens its own store and service on the
// same database, as the operator's run does.
type anchorCommandWorld struct {
	database   *store.Store
	url        string
	documents  *docs.Service
	artifactID string
}

// newAnchorCommandWorld is a database holding one issue, one document of markdown, and a document
// service that settles only when a test asks it to.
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

// write runs one document write in a transaction of its own, as every caller of a document write
// does: the service joined to it, and the ledger committed with it.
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

// mark marks quote in the live document with a comment mark of its own, as a browser writing a
// comment's mark does, and answers the block the mark landed in.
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

// comment inserts a comment row whose anchor names the document, the mark id and the quote, and
// holds no block id: the legacy row this command exists for. resolved and orphaned are the row's
// own state, which the command reads but never writes.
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

// edit runs one batch of edit operations through the document's own write path, as the edits
// route does.
func (w *anchorCommandWorld) edit(t *testing.T, what string, ops ...model.EditOp) {
	t.Helper()
	w.write(t, what, func(ctx context.Context) error {
		_, err := w.documents.ApplyOps(ctx, w.artifactID, ops, model.Actor{Kind: "user", ID: "alice"}, nil)
		return err
	})
}

// blockOf is the block the quote stands in now, which a row pinned by its mark or by its quote
// names: the smallest block of the document's text whose rendering holds the quote.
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

// blockNamed is the block id the comment's stored anchor names, "" where it names none.
func (w *anchorCommandWorld) blockNamed(t *testing.T, id string) string {
	t.Helper()
	var block string
	if err := w.database.Pool.QueryRow(context.Background(),
		`select coalesce(anchor->>'block_id', '') from comments where id = $1`, id).Scan(&block); err != nil {
		t.Fatalf("read the block id of the comment %s: %v", id, err)
	}
	return block
}

// run runs the backfill-anchor-blocks subcommand over the world's database, as the operator runs
// it, and fails the test unless it exits 0. It answers what the command wrote.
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

// peerEdit makes change in a browser peer's copy of the document and sends it to the room, which
// is how a document comes to hold what no server write would leave: two blocks under one id. Once
// the room's text shows the edit, the peer leaves and the service is quiesced: Quiesce closes the
// room, which stores the update, with every settle timer stopped, so the repeat reaches the
// database unrepaired and the command, which reads the document from there, meets it.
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

// peerMarkdown is the markdown a peer's copy of the document renders.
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

// splitUnderOneBlockID splits the top-level block holding word in two, before the run that holds
// it, with both halves keeping the block's id: what peers' merged edits leave until a settlement
// repairs the repeat. The mark on word lies in the second half alone.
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

// The backfill-anchor-blocks command pins a row only to the block that holds the row's own mark,
// found in the same tree, and never to a copy of its quote: an orphaned row, and a row whose mark
// the document lacks, stay unpinned, so an orphan is placed nowhere. A row whose mark stands is
// pinned to the block holding it, and a row whose mark lies in the second of two halves that both
// hold one id is pinned once the command's own block-id stamp has repaired that repeat, which it
// runs before its anchor stage.
func TestTheBackfillAnchorBlocksCommandLeavesAnOrphanWithoutABlock(t *testing.T) {
	t.Parallel()

	t.Run("an orphaned row whose quote stands once", func(t *testing.T) {
		t.Parallel()
		world := newAnchorCommandWorld(t, "Introduction.\n\nTarget passage.\n")
		// A legacy orphan: its quote stands in the document, as unmarked text, and the document
		// holds no mark of it.
		comment := world.comment(t, "00000000-0000-4000-8000-000000000201", "m-orphan", "Target passage", false, true)

		world.run(t)

		if block := world.blockNamed(t, comment); block != "" {
			t.Errorf("the command pinned the orphan to %q, want it left with no block", block)
		}
	})

	t.Run("a resolved row whose quote a later edit wrote again", func(t *testing.T) {
		t.Parallel()
		world := newAnchorCommandWorld(t, "one\n\ntwo\n\nOther passage.\n")
		// A mark across two top-level blocks pins no block, so the row stores none.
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
