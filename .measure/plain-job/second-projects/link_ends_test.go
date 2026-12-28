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
type linkEnd struct {
	table, end, named string
	// onIssue is an end where only a message on an issue stands, since a message of a conversation cites nothing.
	onIssue bool
}

var messageLinkEnds = []linkEnd{
	{table: "refs", end: "from the message", named: `from_kind = 'message' and from_id = $1 and $2 <> ''`, onIssue: true},
	{table: "message_block_refs", end: "from its block", named: `message_id = $1::uuid and from_node = $2`, onIssue: true},
	{table: "graph_tuples", end: "from the message", named: `from_kind = 'message' and from_id = $1 and to_kind = 'person' and $2 <> ''`},
	{table: "refs", end: "to the message", named: `to_kind = 'message' and to_id = $1 and $2 <> ''`},
	{table: "refs", end: "to its block", named: `to_kind = 'message_block' and to_id = $2 and $1 <> ''`},
	{table: "message_block_refs", end: "to the message", named: `to_kind = 'message' and to_id = $1 and $2 <> ''`},
	{table: "comment_block_refs", end: "to the message", named: `to_kind = 'message' and to_id = $1 and $2 <> ''`},
	{table: "ask_block_refs", end: "to the message", named: `to_kind = 'message' and to_id = $1 and $2 <> ''`},
	{table: "block_refs", end: "to the message", named: `to_kind = 'message' and to_id = $1 and $2 <> ''`},
	{table: "graph_tuples", end: "to the message", named: `to_kind = 'message' and to_id = $1 and $2 <> ''`},
}

// TestNoLinkIsReadWhereOneOfItsEndsIsHidden reads the tables of the links with no predicate of the product's, as any
// statement of a request can. Two messages of OPEN are hidden with HUSH: the system's own on an issue, which tells of a
// child in HUSH, and one of a conversation that answers a block of a message of HUSH. So is each link that names them.
func TestNoLinkIsReadWhereOneOfItsEndsIsHidden(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	type message struct {
		id, block, cited string
		onIssue, hidden  bool
	}
	linked := func(m message) message {
		w.write("", []graphstore.Node{w.node(graphstore.KindMessage, m.id, storedCountOpen, storedCountAuthor, "")}, nil)
		nodes, tuples, _ := graphstore.AuthorFacts(graphstore.KindMessage, m.id, model.Actor{Kind: "user", ID: storedCountAuthor}, w.at, graphstore.NoEvent)
		w.write("", nodes, tuples)
		if m.onIssue {
			m.cited = w.issue(storedCountOpen, nil)
			m.block = w.blockLink(ItemMessage, m.id, graphstore.KindIssue, m.cited)
			w.reference(graphstore.KindMessage, m.id, graphstore.KindIssue, m.cited)
		} else {
			m.block = w.block(ItemMessage, m.id)
		}
		comment := w.item(ItemComment, storedCountOpen)
		w.reference(graphstore.KindComment, comment, graphstore.KindMessage, m.id)
		w.reference(graphstore.KindComment, comment, ItemMessage.BlockKind(), m.block)
		for _, kind := range itemKinds {
			w.blockLink(kind, w.item(kind, storedCountOpen), graphstore.KindMessage, m.id)
		}
		w.documentBlockLink(storedCountOpen, graphstore.KindMessage, m.id, true)
		return m
	}
	secret := w.conversationMessage(storedCountHidden, nil, nil)
	secretBlock := w.block(ItemMessage, secret)
	messages := map[string]message{
		"a message on an issue":                    linked(message{id: w.item(ItemMessage, storedCountOpen), onIssue: true}),
		"a message on an issue that tells of HUSH": linked(message{id: w.undeliveredMessage(), onIssue: true, hidden: true}),
		"a message of a conversation":              linked(message{id: w.conversationMessage(storedCountOpen, nil, nil)}),
		"a message that answers one of HUSH":       linked(message{id: w.conversationMessage(storedCountOpen, &secret, &secretBlock), hidden: true}),
	}

	read := func(person string, m message, end linkEnd) int {
		t.Helper()
		_, viewer := w.viewer(person)
		var rows int
		if err := w.request.Pool.QueryRow(store.WithViewer(t.Context(), viewer), `select count(*) from `+end.table+` where `+end.named, m.id, m.block).Scan(&rows); err != nil {
			t.Fatalf("read %s %s as %s: %v", end.table, end.end, person, err)
		}
		return rows
	}
	who, viewer := w.viewer(storedCountOutsider)
	outsider := store.WithViewer(t.Context(), viewer)
	for name, m := range messages {
		for _, end := range messageLinkEnds {
			if end.onIssue && !m.onIssue {
				continue
			}
			if got := read(storedCountAuthor, m, end); got != 1 {
				t.Errorf("%s: a member of HUSH reads %d rows of %s %s, want 1", name, got, end.table, end.end)
			}
			want := 1
			if m.hidden {
				want = 0
			}
			if got := read(storedCountOutsider, m, end); got != want {
				t.Errorf("%s: an outsider reads %d rows of %s %s, want %d", name, got, end.table, end.end, want)
			}
		}
		if !m.hidden {
			continue
		}
		queries := []Query{{Direction: "in", Kind: graphstore.KindMessage, ID: m.id}}
		if m.onIssue {
			queries = append(queries, Query{Direction: "in", Kind: graphstore.KindIssue, ID: m.cited})
		}
		requireLinksUnnamed(t, outsider, w, who, []string{m.id, m.block}, queries)
	}

	for name, m := range messages {
		for _, end := range messageLinkEnds {
			if !m.hidden || end.onIssue && !m.onIssue {
				continue
			}
			if err := pgx.BeginFunc(t.Context(), w.database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
					return err
				}
				_, err := tx.Exec(t.Context(), `update `+end.table+` set target_project_keys = array_remove(target_project_keys, $3) where `+end.named,
					m.id, m.block, storedCountHidden)
				return err
			}); err != nil {
				t.Fatalf("take HUSH out of the keys of %s: %v", end.table, err)
			}
			if got := read(storedCountOutsider, m, end); got != 1 {
				t.Errorf("control, %s without its second project: an outsider reads %d rows of %s %s, want 1", name, got, end.table, end.end)
			}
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
