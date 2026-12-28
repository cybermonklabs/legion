package main

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func graphEdgeArms(t *testing.T, database *store.Store) []string {
	t.Helper()
	var definition string
	if err := database.Pool.QueryRow(context.Background(),
		`select pg_get_viewdef('graph_edges', true)`).Scan(&definition); err != nil {
		t.Fatalf("read the graph_edges definition: %v", err)
	}
	arms := strings.Split(definition, "UNION ALL")
	for index, arm := range arms {
		arms[index] = strings.TrimSuffix(strings.TrimSpace(arm), ";")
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

func armPair(arm string) (kind, toKind string, ok bool) {
	kindLiteral := armKindLiteral.FindStringSubmatch(arm)
	toKindLiteral := armToKindLiteral.FindStringSubmatch(arm)
	if kindLiteral == nil || toKindLiteral == nil {
		return "", "", false
	}
	return kindLiteral[1], toKindLiteral[1], true
}
