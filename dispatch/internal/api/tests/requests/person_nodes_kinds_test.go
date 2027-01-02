//go:build testhooks

package requests_test

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/graphstore"
	"github.com/cybermonklabs/legion/dispatch/internal/refs"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

// The kinds of a person's list stand twice: in Go, and in person_nodes_lists, by which a row of
// person_nodes says whether the list shows it. A kind that only Go knows would be missing
// from every person's list, with no error.
func TestPersonNodesListEveryKindThatAPersonsListShows(t *testing.T) {
	t.Parallel()
	listed := append([]string{graphstore.KindComment}, core.PersonNodeKindsBesideComments...)
	asked := append([]string{refs.BlockNodeKind, graphstore.KindIssue, graphstore.KindAsk, graphstore.KindArtifact, graphstore.KindSession, graphstore.KindPerson}, listed...)
	rows, err := storetest.Open(t).Pool.Query(t.Context(), `
		select address, bool_or(lists), bool_and(lists) from (
			select `+graphstore.AddressKindSQL("kind", "id")+` as address, person_nodes_lists(kind, id) as lists
			from unnest($1::text[]) kind, unnest(array['INFRA-1/spec#a', 'lens/l1#a']) id
			where kind <> '`+graphstore.KindLensBlock+`'
		) stored group by address`, asked)
	if err != nil {
		t.Fatal(err)
	}
	var address string
	var some, every bool
	var lists []string
	if _, err := pgx.ForEachRow(rows, []any{&address, &some, &every}, func() error {
		if some != every {
			t.Errorf("person_nodes_lists answers both ways for the kind %s", address)
		}
		if some {
			lists = append(lists, address)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(lists)
	slices.Sort(listed)
	if !slices.Equal(lists, listed) {
		t.Errorf("person_nodes_lists names the kinds %q, want the kinds that the list shows, %q", lists, listed)
	}
}
