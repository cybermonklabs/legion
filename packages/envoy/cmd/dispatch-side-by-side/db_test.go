package main

import (
	"fmt"
	"testing"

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
