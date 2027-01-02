//go:build testhooks

package apitest

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func CommentCreatedEvent(t *testing.T, database *store.Store, comment string) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(context.Background(), `
		select id from events where type = 'comment.created' and payload->>'id' = $1
	`, comment).Scan(&id); err != nil {
		t.Fatalf("read the event that stored the comment: %v", err)
	}
	return id
}

func TuplesTheWriteAppended(t *testing.T, database *store.Store, kind, id string) []graphstore.Tuple {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select from_kind, from_id, kind, to_kind, to_id, at, source_event
		from graph_tuples
		where xmin::text = (
			select first.xmin::text from graph_tuples first
			where first.from_kind = $1 and first.from_id = $2
			order by first.seq
			limit 1
		)
		order by seq
	`, kind, id)
	if err != nil {
		t.Fatalf("read the tuples the write of %s %s appended: %v", kind, id, err)
	}
	defer rows.Close()
	var tuples []graphstore.Tuple
	for rows.Next() {
		var tuple graphstore.Tuple
		var name string
		if err := rows.Scan(&tuple.FromKind, &tuple.FromID, &name, &tuple.ToKind, &tuple.ToID,
			&tuple.At, &tuple.SourceEvent); err != nil {
			t.Fatalf("read a tuple the write of %s %s appended: %v", kind, id, err)
		}
		t.Logf("the write appended %s %s %s -> %s %q, cause %d",
			tuple.FromKind, tuple.FromID, name, tuple.ToKind, tuple.ToID, tuple.SourceEvent)
		tuples = append(tuples, graphseedtest.Named(name, tuple))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the tuples the write of %s %s appended: %v", kind, id, err)
	}
	if len(tuples) == 0 {
		t.Fatalf("the write stated nothing about the %s %s it stored", kind, id)
	}
	return tuples
}

func WriteAgentNodes(t *testing.T, database *store.Store, person, role, session string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	at := time.Now().UTC()
	who := model.Actor{Kind: "system", ID: "store-tuples-test"}
	page := graphstore.RoleNode(role, who, at, graphstore.NoEvent)
	page.Type, page.ID = graphstore.TypePage, graphstore.RolePageID(role)
	nodes := []graphstore.Node{
		page,
		graphstore.PersonNode(person, who, at, graphstore.NoEvent),
		graphstore.RoleNode(role, who, at, graphstore.NoEvent),
		graphstore.SessionNode(session, who, at, graphstore.NoEvent),
	}
	arms, params, err := graphstore.WriteArms(1, nodes, nil, []graphstore.Claim{{
		FromKind: graphstore.KindPage, FromID: graphstore.RolePageID(role),
		Kind: graphstore.LinkPartOf, ToKind: graphstore.KindRole, ToID: role,
		At: at, Who: who, SourceEvent: graphstore.NoEvent,
	}})
	if err != nil {
		t.Fatalf("build the write: %v", err)
	}
	if _, err := tx.Exec(ctx, "with "+arms+"\nselect 1", params...); err != nil {
		t.Fatalf("write the people and the agents: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
}
