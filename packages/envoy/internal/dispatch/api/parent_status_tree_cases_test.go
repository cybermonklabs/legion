// parent_status_tree_cases_test.go holds the table cases of the issue tree's proved model
// (packages/daemon/internal/core/lean/Cores/Tree/Cases.lean) that Dispatch's writes and its
// start-up repair answer. Project 1 of the model is ruleProject, which
// DISPATCH_PARENT_STATUS_RULE_PROJECTS lists, and project 2 is ruleUnlistedProject; issue n of the
// model is the issue numbered n of its project. A row of the model that Dispatch cannot express
// is named where it is left out: a create of a closed issue (a create files the issue in triage),
// and a move of a closed issue, which Dispatch refuses before the rule (409 ISSUE_CLOSED).
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// treeRow is an issue of the model's states as the cases load it: its key, status and parent.
type treeRow struct {
	key, status, parent string
}

// treeToday is the model's `today`: 1 done; 2 todo under 1; 3 backlog; 4 in_progress under 3; 5
// done (p2); 6 todo under 5 (p2); 8 done; 9 done under 8 (p2); 10 todo under 9; 11 done under 12;
// 12 done; 13 done; 14 done under 13 (p2); 15 done under 14; 20 todo (p2); 21 todo under 20 (p2).
var treeToday = []treeRow{
	{"ACME-1", "done", ""},
	{"ACME-2", "todo", "ACME-1"},
	{"ACME-3", "backlog", ""},
	{"ACME-4", "in_progress", "ACME-3"},
	{"OTHR-5", "done", ""},
	{"OTHR-6", "todo", "OTHR-5"},
	{"ACME-8", "done", ""},
	{"OTHR-9", "done", "ACME-8"},
	{"ACME-10", "todo", "OTHR-9"},
	{"ACME-11", "done", "ACME-12"},
	{"ACME-12", "done", ""},
	{"ACME-13", "done", ""},
	{"OTHR-14", "done", "ACME-13"},
	{"ACME-15", "done", "OTHR-14"},
	{"OTHR-20", "todo", ""},
	{"OTHR-21", "todo", "OTHR-20"},
}

// treeGood is the model's `good = repair today`: 1 and 8 in_progress, every other row as today.
var treeGood = treeWith(treeToday, map[string]string{"ACME-1": "in_progress", "ACME-8": "in_progress"})

// treeWith is rows with each status of moved written over its issue's.
func treeWith(rows []treeRow, moved map[string]string) []treeRow {
	out := slices.Clone(rows)
	for index, row := range out {
		if status, ok := moved[row.key]; ok {
			out[index].status = status
		}
	}
	return out
}

// treeRig is a server whose DISPATCH_PARENT_STATUS_RULE_PROJECTS lists ruleProject alone, with
// rows loaded straight into its database, a parent before its children, each with its key,
// number, status, parent and a closed one's closed_at.
func treeRig(t *testing.T, rows []treeRow) ruleRig {
	t.Helper()
	rig := newListedRuleRig(t)
	batch := &pgx.Batch{}
	for inserted := map[string]bool{}; len(inserted) < len(rows); {
		progressed := false
		for _, row := range rows {
			if inserted[row.key] || (row.parent != "" && !inserted[row.parent]) {
				continue
			}
			project, digits, _ := strings.Cut(row.key, "-")
			number, err := strconv.Atoi(digits)
			if err != nil {
				t.Fatalf("the case's key %s has no number: %v", row.key, err)
			}
			var parent *string
			if row.parent != "" {
				parent = new(row.parent)
			}
			batch.Queue(`
				insert into issues (key, project_key, number, title, status, parent_key, created_by, rank, closed_at)
				values ($1, $2, $3, $4, $5::text, $6, '{"kind":"user","id":"alice"}', $7, case when $5::text = 'done' then now() end)
			`, row.key, project, number, "Issue "+row.key, row.status, parent, fmt.Sprintf("U%06d", number))
			inserted[row.key], progressed = true, true
		}
		if !progressed {
			t.Fatalf("the case names a parent it does not hold")
		}
	}
	batch.Queue(`update projects set next_number = 30 where key in ($1, $2)`, ruleProject, ruleUnlistedProject)
	if err := rig.database.Pool.SendBatch(context.Background(), batch).Close(); err != nil {
		t.Fatalf("load the case: %v", err)
	}
	// A create's near-copy gate drains search_items_queue first in a test server
	// (drainSearchItemsBeforeSearch), so the case's own queued items are drained here: a refused
	// write's fingerprint then holds only what the write itself changed.
	drainSearchItems(t, context.Background(), rig.database)
	return rig
}

// requireTree fails t for each row of want that the database does not hold with its status and
// its parent.
func requireTree(t *testing.T, rig ruleRig, want []treeRow) {
	t.Helper()
	for _, row := range want {
		rig.requireIssue(t, row.key, row.status, row.parent)
	}
}

// treeRowKeys is the keys of rows.
func treeRowKeys(rows []treeRow) []string {
	keys := make([]string, 0, len(rows))
	for _, row := range rows {
		keys = append(keys, row.key)
	}
	return keys
}

// TestTheTreeModelsRepairCases: the model's rows for the start-up repair. Over today, a start
// that lists project 1 moves 1 and 8 to in_progress (8 over open 10 through the unlisted closed
// 9) and changes no link: the state is good. A start over good changes nothing. A start that
// lists both projects also moves 5 and 9, and 14 stays done, since nothing below it is open.
func TestTheTreeModelsRepairCases(t *testing.T) {
	t.Parallel()
	t.Run("today, listing project 1, repairs to good", func(t *testing.T) {
		t.Parallel()
		rig := treeRig(t, treeToday)
		requireRepairAtBoot(t, rig, ruleProject)
		requireTree(t, rig, treeGood)
	})
	t.Run("good, repaired again, changes nothing", func(t *testing.T) {
		t.Parallel()
		rig := treeRig(t, treeGood)
		before := databaseFingerprint(t, rig.database)
		requireRepairAtBoot(t, rig, ruleProject)
		assertUnchanged(t, "a repair of good", before, databaseFingerprint(t, rig.database))
	})
	t.Run("today, listing both projects, also reopens 5 and 9", func(t *testing.T) {
		t.Parallel()
		rig := treeRig(t, treeToday)
		requireRepairAtBoot(t, rig, ruleProject, ruleUnlistedProject)
		requireTree(t, rig, treeWith(treeGood, map[string]string{"OTHR-5": "in_progress", "OTHR-9": "in_progress"}))
	})
}

// requireRepairAtBoot runs the start-up repair over rig's database for projects and fails t on
// its error.
func requireRepairAtBoot(t *testing.T, rig ruleRig, projects ...string) {
	t.Helper()
	if err := repairAtBoot(t.Context(), rig.deps, projects); err != nil {
		t.Fatalf("the repair of %v at a start: %v", projects, err)
	}
}

// TestTheTreeModelsWriteCases: the model's rows for Dispatch's writes over good, each on a
// database of its own, with project 1 listed. Each row names its event and what it expects.
func TestTheTreeModelsWriteCases(t *testing.T) {
	t.Parallel()
	status := func(key, to string) ruleWrite { return patchOf(key, map[string]any{"status": to}) }
	move := func(key, parent string) ruleWrite { return patchOf(key, map[string]any{"parent": parent}) }
	create := func(project, parent string) ruleWrite {
		return ruleWrite{http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": "Issue 30", "parent": parent, "force": true}}
	}
	for _, row := range []struct {
		name   string
		writes []ruleWrite
		// code is the answer's status and the refusal's code, empty for a write that is taken.
		code  int
		refus string
		// holders is the whole refusal of the rule, when it names them.
		holders []ruleHolder
		// after is the statuses that the writes change, over good, and parents the parents.
		after   map[string]string
		parents map[string]string
	}{
		{name: "reopen 15: 13 moves to in_progress over the unlisted closed 14, which stays done",
			writes: []ruleWrite{status("ACME-15", "todo")}, after: map[string]string{"ACME-15": "todo", "ACME-13": "in_progress"}},
		{name: "reopen 15 to a hold: 13 still moves to in_progress",
			writes: []ruleWrite{status("ACME-15", "backlog")}, after: map[string]string{"ACME-15": "backlog", "ACME-13": "in_progress"}},
		{name: "reopen 11: 12 moves to in_progress",
			writes: []ruleWrite{status("ACME-11", "todo")}, after: map[string]string{"ACME-11": "todo", "ACME-12": "in_progress"}},
		{name: "reopen 13 directly: 13 takes todo and nothing else moves",
			writes: []ruleWrite{status("ACME-13", "todo")}, after: map[string]string{"ACME-13": "todo"}},
		{name: "close 8 is refused: 10 is open below it through the unlisted closed 9",
			writes: []ruleWrite{status("ACME-8", "done")}, code: http.StatusConflict, refus: "PARENT_STATUS_CONFLICT",
			holders: []ruleHolder{{"ACME-10", "Issue ACME-10", "todo", "descendant", "ACME-10 (todo) is below ACME-8 and is not done"}}},
		{name: "close 20 is taken: 20 is unlisted, over its open child 21",
			writes: []ruleWrite{status("OTHR-20", "done")}, after: map[string]string{"OTHR-20": "done"}},
		{name: "create under 12 is refused",
			writes: []ruleWrite{create(ruleProject, "ACME-12")}, code: http.StatusConflict, refus: "PARENT_STATUS_CONFLICT",
			holders: []ruleHolder{{"ACME-12", "Issue ACME-12", "done", "parent", "ACME-12 (done) is the parent of the new issue and is done"}}},
		{name: "create (p2) under 14 is refused: the listed closed 13 stands above the unlisted 14",
			writes: []ruleWrite{create(ruleUnlistedProject, "OTHR-14")}, code: http.StatusConflict, refus: "PARENT_STATUS_CONFLICT",
			holders: []ruleHolder{{"OTHR-14", "Issue OTHR-14", "done", "parent", "OTHR-14 (done) is the parent of the new issue and is done"}}},
		{name: "create (p2) under 5 is taken: no listed closed issue stands at or above 5",
			writes: []ruleWrite{create(ruleUnlistedProject, "OTHR-5")}},
		{name: "move 2 under 12 is refused",
			writes: []ruleWrite{move("ACME-2", "ACME-12")}, code: http.StatusConflict, refus: "PARENT_STATUS_CONFLICT",
			holders: []ruleHolder{{"ACME-12", "Issue ACME-12", "done", "parent", "ACME-12 (done) is the parent of ACME-2 and is done"}}},
		{name: "move 5 under 12 is refused: Dispatch moves no closed issue",
			writes: []ruleWrite{move("OTHR-5", "ACME-12")}, code: http.StatusConflict, refus: "ISSUE_CLOSED"},
		{name: "move 1 under 2 is refused: a cycle",
			writes: []ruleWrite{move("ACME-1", "ACME-2")}, code: http.StatusConflict, refus: "PARENT_INPUT"},
		{name: "move 2 under 99 is refused: no such parent",
			writes: []ruleWrite{move("ACME-2", "ACME-99")}, code: http.StatusBadRequest, refus: "PARENT_INPUT"},
		{name: "move 2 under 3 is taken",
			writes: []ruleWrite{move("ACME-2", "ACME-3")}, parents: map[string]string{"ACME-2": "ACME-3"}},
		{name: "hold 1 is taken, and 2 keeps todo",
			writes: []ruleWrite{status("ACME-1", "backlog")}, after: map[string]string{"ACME-1": "backlog"}},
		{name: "4 to testing under the held 3 is taken",
			writes: []ruleWrite{status("ACME-4", "testing")}, after: map[string]string{"ACME-4": "testing"}},
		{name: "hold 1 then return it to in_progress leaves good",
			writes: []ruleWrite{status("ACME-1", "backlog"), status("ACME-1", "in_progress")}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := treeRig(t, treeGood)
			want := treeWith(treeGood, row.after)
			for index := range want {
				if parent, ok := row.parents[want[index].key]; ok {
					want[index].parent = parent
				}
			}
			before := databaseFingerprint(t, rig.database)
			var last ruleWrite
			for _, write := range row.writes {
				last = write
				response := rig.send(t, write)
				if row.code == 0 {
					requireTakenByTheRule(t, write, response)
					continue
				}
				var refusal struct{ Code string }
				_ = json.Unmarshal(response.Body.Bytes(), &refusal)
				if response.Code != row.code || refusal.Code != row.refus {
					t.Fatalf("%s %v: status=%d body=%.400s, want %d %s", write, write.body, response.Code, response.Body.String(), row.code, row.refus)
				}
				if row.holders != nil {
					requireRuleRefusal(t, write.String(), response, row.holders)
				}
			}
			if row.code != 0 {
				// A refused write changes nothing.
				assertUnchanged(t, last.String(), before, databaseFingerprint(t, rig.database))
			}
			requireTree(t, rig, want)
		})
	}
}

// TestNoLinkNamesAMissingIssue: the model refuses a link to an issue that does not exist, and a
// create of an issue whose key a link already names, and Dispatch's schema makes both impossible:
// issues.parent_key is a foreign key to issues.key, so a link to a missing issue is refused by the
// database itself (23503), whoever writes it, and a create takes the next number of its project,
// past every key the project holds, so no link can name it beforehand. Both rows are the model's
// `dangling` case.
func TestNoLinkNamesAMissingIssue(t *testing.T) {
	t.Parallel()
	rig := treeRig(t, treeGood)
	_, err := rig.database.Pool.Exec(context.Background(), `update issues set parent_key = 'ACME-77' where key = 'ACME-2'`)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23503" {
		t.Errorf("a link from ACME-2 to the missing ACME-77 written straight into the database answered %v, want a foreign-key violation (23503)", err)
	}
	created := rig.send(t, ruleWrite{http.MethodPost, "/api/v1/issues", map[string]any{"project": ruleProject, "title": "A new root", "force": true}})
	if created.Code != http.StatusCreated {
		t.Fatalf("create a root: status=%d body=%s", created.Code, created.Body.String())
	}
	key := decodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
	if slices.Contains(treeRowKeys(treeGood), key) {
		t.Errorf("the create took the key %s, which an issue already holds", key)
	}
}
