package main

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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
