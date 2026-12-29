package main

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type graphEdgeArm struct {
	refstest.GraphViewArm
	text string
}

func graphEdgeArms(t *testing.T, database *store.Store) []graphEdgeArm {
	t.Helper()
	var definition string
	if err := database.Pool.QueryRow(context.Background(),
		`select pg_get_viewdef('graph_edges', true)`).Scan(&definition); err != nil {
		t.Fatalf("read the graph_edges definition: %v", err)
	}
	parsed := refstest.ParseGraphViewArms(t, definition)
	guarded, _, closed := strings.Cut(definition, ") g\n")
	_, union, _ := strings.Cut(guarded, "FROM (")
	texts := strings.Split(union, "UNION ALL")
	if !closed || len(texts) != len(parsed) {
		t.Fatalf("graph_edges parses as %d arms, and the union its endpoint guards wrap (found: %t) splits into %d texts", len(parsed), closed, len(texts))
	}
	arms := make([]graphEdgeArm, len(parsed))
	for index, arm := range parsed {
		arms[index] = graphEdgeArm{GraphViewArm: arm, text: texts[index]}
	}
	return arms
}

func armRows(t *testing.T, database *store.Store, index int, arm string) int {
	t.Helper()
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from (`+arm+`) arm`).Scan(&rows); err != nil {
		t.Fatalf("count arm %d of graph_edges: %v\n%s", index+1, err, arm)
	}
	return rows
}
