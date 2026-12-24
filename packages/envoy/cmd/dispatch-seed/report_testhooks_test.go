//go:build testhooks

package main

import (
	"bytes"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestRunSeedsATinyScaleUnderEachProfile holds the command to exiting 0 at minScale under each
// profile it offers, each run on a database of its own: each profile seeds two issues there,
// neither of them with a parent, so several figures of the report read no row, and such a figure
// must print a line rather than fail the run after every row is written.
// Only the run that migrates may drop the obsolete vector index. Every run must
// keep the three indexes used for individual kinds.
//
// Negative control: with max(children) concatenated into the children-per-parent figure without
// orNone, the runs exit 1 on `children per parent: can't scan into dest[0]: cannot scan NULL into
// *string`. Without Seed's retirement call, the migrating case still sees the obsolete index.
func TestRunSeedsATinyScaleUnderEachProfile(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		args    []string
		migrate bool
	}{
		{name: "default"},
		{name: expertPressProfile, args: []string{"--profile", expertPressProfile}},
		{name: "default with migration", migrate: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := t.Context()
			for _, statement := range store.RetiredIndexRebuildsForTest() {
				if _, err := database.Pool.Exec(ctx, statement); err != nil {
					t.Fatalf("rebuild %q: %v", statement, err)
				}
			}
			args := append([]string{"--database-url", databaseURLOf(t, database),
				"--scale", fmt.Sprint(minScale)}, row.args...)
			if !row.migrate {
				args = append(args, "--no-migrate")
			}
			var stdout, stderr bytes.Buffer
			if code := run(ctx, args, &stdout, &stderr); code != 0 {
				t.Fatalf("dispatch-seed at --scale %v, %s, exited %d: %s\n%s",
					minScale, row.name, code, stderr.String(), stdout.String())
			}
			var graphs []string
			if err := database.Pool.QueryRow(ctx, `select coalesce(array_agg(c.relname::text order by c.relname), '{}')
				from pg_index i join pg_class c on c.oid = i.indexrelid join pg_am am on am.oid = c.relam
				where i.indrelid = 'public.embeddings'::regclass and am.amname = 'hnsw'`).Scan(&graphs); err != nil {
				t.Fatalf("read the HNSW indexes of embeddings: %v", err)
			}
			want := []string{"embeddings_cosine_ask_part", "embeddings_cosine_issue", "embeddings_cosine_message_block"}
			if !row.migrate {
				want = append([]string{"embeddings_cosine"}, want...)
			}
			if !slices.Equal(graphs, want) {
				t.Errorf("after seeding (migrate=%t) the HNSW indexes of embeddings are %q; want %q", row.migrate, graphs, want)
			}
		})
	}
}
