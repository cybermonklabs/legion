//go:build testhooks

package apitest

import (
	"context"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const RunCloseSpec = "Context\n\n" +
	":::ask{#deleted-decision urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n"

func ChangedByRunInto(t *testing.T, database *store.Store, run string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select from_kind || '/' || from_id from graph_tuples
		where kind = $1 and to_kind = $2 and to_id = $3
		order by 1
	`, graphstore.TupleChangedByRun, graphstore.KindInteraction, run)
	if err != nil {
		t.Fatalf("read the changed_by_run tuples to run %s: %v", run, err)
	}
	var from []string
	for rows.Next() {
		var node string
		if err := rows.Scan(&node); err != nil {
			rows.Close()
			t.Fatalf("read a changed_by_run tuple to run %s: %v", run, err)
		}
		from = append(from, node)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the changed_by_run tuples to run %s: %v", run, err)
	}
	return from
}

func ChangedByRunOutOf(t *testing.T, database *store.Store, kind, id string) []string {
	t.Helper()
	edges, err := refs.Edges(context.Background(), database.Pool, RecordedReader(t, database.Pool, RunDocumentAuthor), refs.Query{Direction: "out", Kind: kind, ID: id})
	if err != nil {
		t.Fatalf("read alice's ?from= of %s/%s: %v", kind, id, err)
	}
	var to []string
	for _, edge := range edges {
		if edge.Kind == graphstore.TupleChangedByRun {
			to = append(to, edge.Node.Kind+"/"+edge.Node.ID)
		}
	}
	slices.Sort(to)
	return to
}
