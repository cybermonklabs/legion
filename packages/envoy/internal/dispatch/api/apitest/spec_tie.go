//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func ShapedInto(t *testing.T, database *store.Store, address string) []graphstore.Tuple {
	t.Helper()
	held, err := graphstore.CurrentIn(context.Background(), database.Pool, refs.BlockNodeKind, address, []string{refs.TupleShaped})
	if err != nil {
		t.Fatalf("read the shaped tuples into %s: %v", address, err)
	}
	return held
}

func TuplesText(tuples []graphstore.Tuple) string {
	if len(tuples) == 0 {
		return "none"
	}
	parts := make([]string, len(tuples))
	for index, tuple := range tuples {
		parts[index] = fmt.Sprintf("%s:%s %s %s:%s asserted=%t seq=%d source_event=%d",
			tuple.FromKind, tuple.FromID, tuple.Kind, tuple.ToKind, tuple.ToID, tuple.Asserted, tuple.Seq, tuple.SourceEvent)
	}
	return strings.Join(parts, "; ")
}

func RequireShapedFrom(t *testing.T, database *store.Store, what, address string, want ...string) map[string]graphstore.Tuple {
	t.Helper()
	held := ShapedInto(t, database, address)
	byNear := map[string]graphstore.Tuple{}
	for _, tuple := range held {
		byNear[tuple.FromKind+":"+tuple.FromID] = tuple
	}
	matched := len(held) == len(want)
	for _, near := range want {
		if _, found := byNear[near]; !found {
			matched = false
		}
	}
	if !matched {
		t.Fatalf("%s: the store states the shaped tuples %s into %s, want one from each of %v", what, TuplesText(held), address, want)
	}
	return byNear
}
