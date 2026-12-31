package main

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var unownedVectors = []struct{ kind, id string }{
	{"issue", "SEEDNOOWNER-1"},
	{"document_block", "00000000-0000-4000-8000-000000000001#b1"},
	{"comment_block", "comment/00000000-0000-4000-8000-000000000002#b1"},
	{"message_block", "message/00000000-0000-4000-8000-000000000003#b1"},
	{"ask_part", "ask/00000000-0000-4000-8000-000000000004#b1"},
	{"comment", "00000000-0000-4000-8000-000000000005"},
}

func TestTheBatchCopyQueuesTheRepairsThePerRowCopyQueues(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	kinds := make([]string, len(unownedVectors))
	ids := make([]string, len(unownedVectors))
	for i, vector := range unownedVectors {
		kinds[i], ids[i] = vector.kind, vector.id
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into embeddings (kind, id, text_snapshot, content_hash)
		select kind, id, 'a vector of no owner', md5(id) from unnest($1::text[], $2::text[]) as v (kind, id)`,
		kinds, ids); err != nil {
		t.Fatalf("write the rows of the vectors of no owner: %v", err)
	}
	write := func(batched bool) (repairs []string, copies int) {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.WithoutCancel(ctx))
		if batched {
			if _, err := tx.Exec(ctx, `alter table public.embeddings disable trigger meaning_vectors_update`); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := tx.Exec(ctx, `
			update embeddings e set embedding = array_fill(0.01::real, array[1536])::vector, model = 'seed-test'
			  from unnest($1::text[], $2::text[]) as v (kind, id)
			 where e.kind = v.kind and e.id = v.id`, kinds, ids); err != nil {
			t.Fatalf("write the vectors of no owner: %v", err)
		}
		if batched {
			if _, err := tx.Exec(ctx, meaningVectorCopies, kinds, ids); err != nil {
				t.Fatalf("copy the vectors of no owner as the seed does: %v", err)
			}
			if _, err := tx.Exec(ctx, `alter table public.embeddings enable trigger meaning_vectors_update`); err != nil {
				t.Fatal(err)
			}
		}
		rows, err := tx.Query(ctx, `select kind || ' ' || owner_id from meaning_vectors_owner_repairs order by 1`)
		if err != nil {
			t.Fatal(err)
		}
		if repairs, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			t.Fatal(err)
		}
		if err := tx.QueryRow(ctx, `select count(*) from meaning_vectors`).Scan(&copies); err != nil {
			t.Fatal(err)
		}
		return repairs, copies
	}
	want, wantCopies := write(false)
	got, gotCopies := write(true)
	queued := map[string]bool{}
	for _, repair := range want {
		kind, _, _ := strings.Cut(repair, " ")
		queued[kind] = true
	}
	for _, vector := range unownedVectors[:5] {
		if !queued[vector.kind] {
			t.Fatalf("the per-row copy queued no repair for the %s of no owner, so the fixture does not reach that kind: %q", vector.kind, want)
		}
	}
	if queued["comment"] {
		t.Fatalf("the per-row copy queued a repair for a kind it copies none of: %q", want)
	}
	if wantCopies != 0 || gotCopies != 0 {
		t.Fatalf("the vectors of no owner left %d copies through the per-row copy and %d through the batch; want none", wantCopies, gotCopies)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the batch copy queued the owner repairs\n  %q\nwhere the per-row copy queues\n  %q", got, want)
	}
	t.Logf("both copies queued %q and wrote no copy", want)
}

type afterSteps struct {
	hooks map[string]func()
	ran   []string
}

func (a *afterSteps) Write(line []byte) (int, error) {
	if step, _, ended := strings.Cut(string(line), ": done in "); ended {
		if hook, ok := a.hooks[step]; ok {
			a.ran = append(a.ran, step)
			hook()
		}
	}
	return len(line), nil
}
