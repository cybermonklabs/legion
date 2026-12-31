package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// treeStorage is one table, view column or column of the daemon schema that holds tree state: the
// state a daemon that keeps no tree of its own does not store, since Dispatch owns each issue's
// parent and the engine reads it there. column is "" for a whole table.
type treeStorage struct {
	state, table, column string
}

func (s treeStorage) String() string {
	if s.column == "" {
		return fmt.Sprintf("%s: table %s", s.state, s.table)
	}
	return fmt.Sprintf("%s: %s.%s", s.state, s.table, s.column)
}

// listedTreeStorage is the parent, ancestry, mirror, tree generation, handover, linger and
// child-wait state the daemon's migrations have created, renamed copies included. Each entry names
// the migration that adds it.
var listedTreeStorage = []treeStorage{
	// Parent: the issue's parent and tree as this daemon last recorded them (0001, 0004), and the
	// parent a re-parented root was last told about (20261029120900).
	{state: "parent", table: "issues", column: "parent"},
	{state: "parent", table: "issues", column: "tree"},
	{state: "parent", table: "issues", column: "told_parent"},
	// Ancestry: the Dispatch parent chain a queued root waits under (0059).
	{state: "ancestry", table: "issues", column: "ancestry"},
	// Mirror: Dispatch's parent as the blockers mirror copies it (0052, 20261120055717), and the
	// staged copies a repository recovery publishes into mirror reads (20261229130633).
	{state: "mirror", table: "dispatch_issues", column: "parent"},
	{state: "mirror", table: "dispatch_issues", column: "parent_seq"},
	{state: "mirror", table: "dispatch_recovery_rows", column: "parent"},
	{state: "mirror", table: "published_dispatch_recovery_rows", column: "parent"},
	// Tree generation: the tree run of an issue (20261201223437) and its copy on a review
	// assignment (20261213104702), the lifecycles of a tree and the epoch a claim bound in one
	// (0033), and the renamed copies of that epoch (20261231045511).
	{state: "tree generation", table: "issues", column: "tree_generation"},
	{state: "tree generation", table: "review_assignments", column: "tree_generation"},
	{state: "tree generation", table: "tree_lifecycles"},
	{state: "tree generation", table: "claims", column: "tree_epoch"},
	{state: "tree generation", table: "claims", column: "operator_tree"},
	{state: "tree generation", table: "claims", column: "tree_left"},
	// Handover: a finished root's hand-over of its unfinished children (0040) and the tree a
	// re-admitted root left (0059).
	{state: "handover", table: "handovers"},
	{state: "handover", table: "handed_over_roots"},
	{state: "handover", table: "issues", column: "handed_over_from"},
	// Linger: a stopped or finished tree's linger (0004, 20261228153531).
	{state: "linger", table: "issues", column: "linger_until"},
	{state: "linger", table: "linger_spared"},
	// Child wait: a parent's wait on its children (20261114232555, 20261209072212), the
	// re-admission it waits through (20261205212853), the members it owes a pass (20261123224717),
	// and the release retries and first notices of a parent's children (0041, 20261104004500).
	{state: "child wait", table: "issues", column: "children_wait_since"},
	{state: "child wait", table: "issues", column: "children_wait_children"},
	{state: "child wait", table: "issues", column: "children_wait_start"},
	{state: "child wait", table: "issues", column: "children_wait_task"},
	{state: "child wait", table: "issues", column: "children_wait_reason"},
	{state: "child wait", table: "issues", column: "children_wait_pull_repo"},
	{state: "child wait", table: "issues", column: "children_wait_pull_number"},
	{state: "child wait", table: "issues", column: "children_wait_pull_known"},
	{state: "child wait", table: "issues", column: "children_wait_owner"},
	{state: "child wait", table: "issues", column: "children_wait_readmission"},
	{state: "child wait", table: "issues", column: "children_waited_at"},
	{state: "child wait", table: "issues", column: "readmitted_generation"},
	{state: "child wait", table: "issues", column: "readmitted_seq"},
	{state: "child wait", table: "issues", column: "members_owed"},
	{state: "child wait", table: "child_release_retries"},
	{state: "child wait", table: "children_first_notices"},
}

// renamedTreeStorage finds a column or table that holds the same state under a name the list does
// not have yet, so a rename does not hide a copy.
const (
	renamedTreeColumn = `(^|_)(parent|ancestry|tree_generation|tree_epoch|tree_left|operator_tree|handed_over_from|handover|linger|children_wait|children_waited|readmitted|members_owed)(_|$)`
	renamedTreeTable  = `(^|_)(tree_lifecycles?|handovers?|handed_over|linger|child_release|children_first|ancestr)(_|$)`
)

// TestTheDaemonSchemaHoldsNoTreeState reads the migrated daemon schema and names each table and
// column that still holds parent, ancestry, mirror, tree generation, handover, linger or child-wait
// state, renamed copies included. It passes only once each of them is dropped.
func TestTheDaemonSchemaHoldsNoTreeState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedStore(t).Pool()
	var present []string
	listed := map[string]bool{}
	for _, storage := range listedTreeStorage {
		listed[storage.table+"."+storage.column] = true
		var exists bool
		var err error
		if storage.column == "" {
			err = pool.QueryRow(ctx, `select to_regclass(current_schema() || '.' || $1) is not null`, storage.table).Scan(&exists)
		} else {
			err = pool.QueryRow(ctx, `select exists (select 1 from information_schema.columns
				where table_schema = current_schema() and table_name = $1 and column_name = $2)`, storage.table, storage.column).Scan(&exists)
		}
		if err != nil {
			t.Fatalf("read whether the schema holds %s: %v", storage, err)
		}
		if exists {
			present = append(present, storage.String())
		}
	}
	rows, err := pool.Query(ctx, `select c.table_name, c.column_name from information_schema.columns c
		where c.table_schema = current_schema() and c.column_name ~ $1
		union
		select t.table_name, '' from information_schema.tables t
		where t.table_schema = current_schema() and t.table_name ~ $2
		order by 1, 2`, renamedTreeColumn, renamedTreeTable)
	if err != nil {
		t.Fatalf("read the columns and tables whose names hold tree state: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var table, column string
		if err := rows.Scan(&table, &column); err != nil {
			t.Fatalf("read a column or table whose name holds tree state: %v", err)
		}
		if listed[table+"."+column] || column != "" && listed[table+"."] {
			continue
		}
		present = append(present, treeStorage{state: "copy the list does not name", table: table, column: column}.String())
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the columns and tables whose names hold tree state: %v", err)
	}
	var tables int
	if err := pool.QueryRow(ctx, `select count(*) from information_schema.tables where table_schema = current_schema()`).Scan(&tables); err != nil || tables == 0 {
		t.Fatalf("the migrated schema shows %d tables (%v): a read of nothing would pass this test", tables, err)
	}
	slices.Sort(present)
	if len(present) != 0 {
		t.Errorf("the daemon schema still holds %d stores of tree state the daemon must not keep:\n%s", len(present), strings.Join(present, "\n"))
	}
}
