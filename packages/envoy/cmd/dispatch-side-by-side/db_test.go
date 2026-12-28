package main

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg"
)

func TestARowWhoseTransactionCommitsAfterALaterRowIsStillRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, testpg.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, pool.Close)
	if _, err := pool.Exec(ctx, `create table notes (id int primary key)`); err != nil {
		t.Fatal(err)
	}
	if _, err := sidebyside.InstallChangeLog(ctx, pool); err != nil {
		t.Fatal(err)
	}
	late, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = late.Rollback(ctx) })
	if _, err := late.Exec(ctx, `insert into notes values (1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into notes values (2)`); err != nil {
		t.Fatal(err)
	}
	var cursor sidebyside.ChangeCursor
	first, err := readChanges(ctx, pool, &cursor)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 1 || fmt.Sprint(first[0].New["id"]) != "2" {
		t.Fatalf("the first read answered %+v, want only the committed row 2", first)
	}
	if err := late.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	second, err := readChanges(ctx, pool, &cursor)
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 1 || fmt.Sprint(second[0].New["id"]) != "1" {
		t.Fatalf("the read after the late commit answered %+v, want row 1, which the late transaction logged first", second)
	}
	third, err := readChanges(ctx, pool, &cursor)
	if err != nil {
		t.Fatal(err)
	}
	if len(third) != 0 {
		t.Fatalf("a third read answered %+v, want nothing read twice", third)
	}
}

// The recorder's servers keep their sessions on the seed while the run copies it: the copy ends none
// of them, and each clone holds the seed's rows.
func TestTheSeedIsCopiedWithoutEndingTheRecordersSessions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	seedURL := testpg.URL(t)
	recorder, err := pgx.Connect(ctx, seedURL)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = recorder.Close(context.WithoutCancel(ctx)) })
	if _, err := recorder.Exec(ctx, `create table notes (id int primary key); insert into notes values (7)`); err != nil {
		t.Fatal(err)
	}
	admin, err := pgx.Connect(ctx, seedURL)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = admin.Close(context.WithoutCancel(ctx)) })
	seed := recorder.Config().Database
	clones := []string{seed + "_copy_base", seed + "_copy_head"}
	for _, clone := range clones {
		testcleanup.Add(t, func() { _ = dropDatabase(context.WithoutCancel(ctx), admin, clone) })
	}
	if err := cloneSeed(ctx, admin, seedURL, seed, clones...); err != nil {
		t.Fatal(err)
	}
	if _, err := recorder.Exec(ctx, `insert into notes values (8)`); err != nil {
		t.Fatalf("the recorder's session on the seed no longer serves: %v", err)
	}
	for _, clone := range clones {
		address, err := databaseURL(seedURL, clone)
		if err != nil {
			t.Fatal(err)
		}
		copied, err := pgx.Connect(ctx, address)
		if err != nil {
			t.Fatal(err)
		}
		var ids []int
		rows, err := copied.Query(ctx, `select id from notes order by id`)
		if err == nil {
			ids, err = pgx.CollectRows(rows, pgx.RowTo[int])
		}
		_ = copied.Close(ctx)
		if err != nil || len(ids) != 1 || ids[0] != 7 {
			t.Fatalf("the copy %s holds %v (%v), want the seed's one row, 7", clone, ids, err)
		}
	}
}
