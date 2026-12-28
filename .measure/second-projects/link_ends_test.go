package refs

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// linkEnd is one table's links that end at a message or at its block, or start there. named is the SQL condition on the
// address of the message, $1, and of its block, $2.
type linkEnd struct{ table, end, named string }

var messageLinkEnds = []linkEnd{
	{"refs", "from the message", `from_kind = 'message' and from_id = $1 and $2 <> ''`},
	{"refs", "to the message", `to_kind = 'message' and to_id = $1 and $2 <> ''`},
	{"refs", "to its block", `to_kind = 'message_block' and to_id = $2 and $1 <> ''`},
	{"message_block_refs", "from its block", `message_id = $1::uuid and from_node = $2`},
	{"message_block_refs", "to the message", `to_kind = 'message' and to_id = $1 and $2 <> ''`},
	{"comment_block_refs", "to the message", `to_kind = 'message' and to_id = $1 and $2 <> ''`},
	{"ask_block_refs", "to the message", `to_kind = 'message' and to_id = $1 and $2 <> ''`},
	{"block_refs", "to the message", `to_kind = 'message' and to_id = $1 and $2 <> ''`},
	{"graph_tuples", "from the message", `from_kind = 'message' and from_id = $1 and to_kind = 'issue' and $2 <> ''`},
	{"graph_tuples", "to the message", `to_kind = 'message' and to_id = $1 and $2 <> ''`},
	{"workflow_tuples", "to the message", `to_kind = 'message' and to_id = $1 and $2 <> ''`},
}

// TestNoLinkIsReadWhereOneOfItsEndsIsHidden reads the tables of the links with no predicate of the product's, as any
// statement of a request can. A message that quotes one of HUSH is hidden with HUSH, and so is each link that names it.
func TestNoLinkIsReadWhereOneOfItsEndsIsHidden(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	w.exec("create a task", `insert into workflow_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('task', 'link-ends', 'task', 'project', 'live', now(), '{"kind":"user","id":"carol@example.com"}', 0)`)
	type message struct{ id, block, cited string }
	linked := func(id string) message {
		m := message{id: id, cited: w.issue(storedCountOpen, nil)}
		w.write("", []graphstore.Node{w.node(graphstore.KindMessage, id, storedCountOpen, storedCountAuthor, "")}, []graphstore.Tuple{
			w.tuple(graphstore.KindMessage, id, "mentions", graphstore.KindIssue, m.cited, storedCountAuthor)})
		m.block = w.blockLink(ItemMessage, id, graphstore.KindIssue, m.cited)
		w.reference(graphstore.KindMessage, id, graphstore.KindIssue, m.cited)
		comment := w.item(ItemComment, storedCountOpen)
		w.reference(graphstore.KindComment, comment, graphstore.KindMessage, id)
		w.reference(graphstore.KindComment, comment, ItemMessage.BlockKind(), m.block)
		w.write("", []graphstore.Node{w.node(graphstore.KindComment, comment, storedCountOpen, storedCountAuthor, "")}, []graphstore.Tuple{
			w.tuple(graphstore.KindComment, comment, "mentions", graphstore.KindMessage, id, storedCountAuthor)})
		for _, kind := range itemKinds {
			w.blockLink(kind, w.item(kind, storedCountOpen), graphstore.KindMessage, id)
		}
		w.documentBlockLink(storedCountOpen, graphstore.KindMessage, id, false)
		w.exec("name the message in a task", `insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('task', 'link-ends', 'mentions', 'message', $1, now(), '{"kind":"user","id":"carol@example.com"}', 0)`, id)
		return m
	}
	quoting, plain := linked(w.quotingMessage()), linked(w.item(ItemMessage, storedCountOpen))

	read := func(person string, m message, end linkEnd) int {
		t.Helper()
		_, viewer := w.viewer(person)
		var rows int
		if err := w.request.Pool.QueryRow(store.WithViewer(t.Context(), viewer), `select count(*) from `+end.table+` where `+end.named, m.id, m.block).Scan(&rows); err != nil {
			t.Fatalf("read %s %s as %s: %v", end.table, end.end, person, err)
		}
		return rows
	}
	for _, end := range messageLinkEnds {
		for _, reader := range []struct {
			person         string
			quoting, plain int
		}{{storedCountAuthor, 1, 1}, {storedCountOutsider, 0, 1}} {
			if got := read(reader.person, quoting, end); got != reader.quoting {
				t.Errorf("%s reads %d rows of %s %s that quotes HUSH, want %d", reader.person, got, end.table, end.end, reader.quoting)
			}
			if got := read(reader.person, plain, end); got != reader.plain {
				t.Errorf("%s reads %d rows of %s %s that quotes nothing, want %d", reader.person, got, end.table, end.end, reader.plain)
			}
		}
	}

	who, viewer := w.viewer(storedCountOutsider)
	ctx := store.WithViewer(t.Context(), viewer)
	requireLinksUnnamed(t, ctx, w, who, []string{quoting.id, quoting.block}, []Query{
		{Direction: "in", Kind: graphstore.KindIssue, ID: quoting.cited},
		{Direction: "in", Kind: graphstore.KindMessage, ID: quoting.id},
	})

	for _, end := range messageLinkEnds {
		if err := pgx.BeginFunc(t.Context(), w.database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), `update `+end.table+` set target_project_keys = array_remove(target_project_keys, $3) where `+end.named,
				quoting.id, quoting.block, storedCountHidden)
			return err
		}); err != nil {
			t.Fatalf("take HUSH out of the keys of %s: %v", end.table, err)
		}
		if got := read(storedCountOutsider, quoting, end); got != 1 {
			t.Errorf("control, without the message's second project: an outsider reads %d rows of %s %s, want 1", got, end.table, end.end)
		}
	}
}

// requireLinksUnnamed asks the reads of the product for the links of each node, and wants none of the addresses in any.
func requireLinksUnnamed(t *testing.T, ctx context.Context, w *linkedCountWorld, who model.Actor, addresses []string, queries []Query) {
	t.Helper()
	for _, query := range queries {
		edges, err := Edges(ctx, w.request.Pool, who, query)
		if err != nil {
			t.Fatalf("read the edges %s %s/%s: %v", query.Direction, query.Kind, query.ID, err)
		}
		for _, edge := range edges {
			if slices.Contains(addresses, edge.Node.ID) {
				t.Errorf("the edges %s %s/%s name %s/%s", query.Direction, query.Kind, query.ID, edge.Node.Kind, edge.Node.ID)
			}
		}
	}
	closure, err := Closure(ctx, w.request.Pool, who, storedCountOpen+"-1", text.Origins{})
	if err != nil {
		t.Fatalf("read the links of %s-1: %v", storedCountOpen, err)
	}
	for _, link := range slices.Concat(closure.Links, closure.LinkedFrom) {
		if slices.Contains(addresses, link.Node.ID) {
			t.Errorf("the links of %s-1 name %s/%s", storedCountOpen, link.Node.Kind, link.Node.ID)
		}
	}
}
