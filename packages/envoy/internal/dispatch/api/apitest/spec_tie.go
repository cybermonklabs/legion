//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func ShapedInto(t *testing.T, database *store.Store, address string) []graphstore.Tuple {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select case when k.id is null then $2 else $3 end, coalesce(k.id::text, a.ref_key || '#' || l.block_id),
		       l.to_kind, l.to_id, l.created_at, coalesce(l.source_event, 0)
		from text_links l
		join artifacts a on a.id = l.from_id
		left join asks k on k.block_artifact_id = l.from_id and k.block_id = l.block_id
			and not `+refs.DecidesNow(`a.ref_key || '#' || l.block_id`)+`
		where l.from_kind = 'artifact' and l.kind = $4 and l.to_kind = $2 and l.to_id = $1
		order by 1, 2
	`, address, refs.BlockNodeKind, graphstore.KindAsk, graphstore.TupleShaped)
	if err != nil {
		t.Fatalf("read the shaped links into %s: %v", address, err)
	}
	held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (graphstore.Tuple, error) {
		tuple := graphstore.Tuple{Kind: graphstore.LinkShaped, Asserted: true}
		err := row.Scan(&tuple.FromKind, &tuple.FromID, &tuple.ToKind, &tuple.ToID, &tuple.At, &tuple.SourceEvent)
		return tuple, err
	})
	if err != nil {
		t.Fatalf("read the shaped links into %s: %v", address, err)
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
			tuple.FromKind, tuple.FromID, tuple.Name(), tuple.ToKind, tuple.ToID, tuple.Asserted, tuple.Seq, tuple.SourceEvent)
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
		t.Fatalf("%s: the store holds the shaped links %s into %s, want one from each of %v", what, TuplesText(held), address, want)
	}
	return byNear
}

// RequireShapedReadFrom fails t unless the references of the block at ref name as what shaped it the nodes want alone,
// each as its kind, a colon and its id.
func RequireShapedReadFrom(t *testing.T, handler http.Handler, what, ref string, want ...string) {
	t.Helper()
	read := GraphEdges(t, handler, url.Values{"to": {ref}, "kind": {graphstore.TupleShaped}})
	near := make([]string, len(read.Edges))
	for index, edge := range read.Edges {
		near[index] = edge.Node.Kind + ":" + edge.Node.ID
	}
	slices.Sort(near)
	slices.Sort(want)
	if !slices.Equal(near, want) {
		t.Fatalf("%s: the references of %s name %v as what shaped it, want %v", what, ref, near, want)
	}
}
