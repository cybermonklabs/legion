package main

import (
	"context"
	"crypto/rand"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A role may maintain a partitioned table and not its root. The vacuum of that table takes each
// of its partitions, so the list names the table and none of its partitions: a partition listed
// beside it would be vacuumed twice.
func TestTheVacuumListsAMaintainedPartitionedTableAndNoneOfItsPartitions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	var version int
	if err := database.Pool.QueryRow(ctx, `select current_setting('server_version_num')::int`).Scan(&version); err != nil {
		t.Fatalf("read the server's version: %v", err)
	}
	if version < 170000 {
		t.Skipf("the server's version is %d: before PostgreSQL 17 no MAINTAIN privilege lists the relations, and the seed vacuums the whole database (relationsToVacuum)", version)
	}
	role := "seed_vacuum_" + strings.ToLower(rand.Text())
	if _, err := database.Pool.Exec(ctx, `create role `+role+` nologin`); err != nil {
		t.Fatalf("create role %s: %v; this test needs a login that may create roles (CREATEROLE) or a superuser", role, err)
	}
	t.Cleanup(func() {
		for _, statement := range []string{`drop owned by ` + role, `drop role ` + role} {
			if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
				t.Errorf("%s: %v", statement, err)
			}
		}
	})
	for _, statement := range []string{
		`grant ` + role + ` to current_user`,
		`create schema s`,
		`grant usage on schema s to ` + role,
		`create table s.root (k int, v text) partition by range (k)`,
		`create table s.mid partition of s.root for values from (0) to (100) partition by range (k)`,
		`create table s.leaf1 partition of s.mid for values from (0) to (50)`,
		`create table s.leaf2 partition of s.mid for values from (50) to (100)`,
		`create table s.other partition of s.root for values from (100) to (200)`,
		`grant maintain on s.mid, s.leaf1, s.leaf2 to ` + role,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the role's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `set local role `+role); err != nil {
		t.Fatalf("set role %s: %v", role, err)
	}
	rows, err := tx.Query(ctx, vacuumedRelations)
	if err != nil {
		t.Fatalf("list the relations to vacuum as %s: %v", role, err)
	}
	listed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[vacuumedRelation])
	if err != nil {
		t.Fatalf("list the relations to vacuum as %s: %v", role, err)
	}
	var tree []vacuumedRelation
	for _, relation := range listed {
		if strings.HasPrefix(relation.Name, "s.") {
			tree = append(tree, relation)
		}
	}
	if want := []vacuumedRelation{{Name: "s.mid", Nameable: true}}; !slices.Equal(tree, want) {
		t.Fatalf("a role that may maintain s.mid, s.leaf1 and s.leaf2 and not s.root lists %v of the tree, want %v: the vacuum of s.mid takes s.leaf1 and s.leaf2", tree, want)
	}
}
