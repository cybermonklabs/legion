//go:build twobuild && testhooks

package main

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type rankedRow struct{ ID, Title, Rank string }

type listOfBothBuilds struct {
	path            string
	rows            string
	create          func(title string) string
	hold            func(ctx context.Context, tx pgx.Tx, moved, last string) error
	waitsInPostgres func(sent int) int
}

func everyWrite(sent int) int { return sent }

func firstWriteOfEachServer(sent int) int { return min(sent, 2) }

func readRankedRows(t *testing.T, ctx context.Context, database *store.Store, list listOfBothBuilds) map[string]rankedRow {
	t.Helper()
	read, err := database.Pool.Query(ctx, list.rows)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := pgx.CollectRows(read, pgx.RowToStructByPos[rankedRow])
	if err != nil {
		t.Fatal(err)
	}
	byTitle, byRank := map[string]rankedRow{}, map[string]string{}
	for _, row := range rows {
		if other, taken := byRank[row.Rank]; taken {
			t.Errorf("%s and %s both hold the rank %q: %+v", other, row.ID, row.Rank, rows)
		}
		byTitle[row.Title], byRank[row.Rank] = row, row.ID
	}
	return byTitle
}

func TestRankWritesOfBothBuildsAreStoredWholeWithNoRankTwice(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.startNamed(t, true, previousApplication)
	current := builds.startNamed(t, false, currentApplication)
	project := uniqueProjectKey(t, "RANK")
	current.createProject(t, project, "Ranks of two builds")

	for name, list := range map[string]listOfBothBuilds{
		"board": {
			path: "/api/v1/issues",
			rows: `select key, title, rank from issues where project_key = '` + project + `'`,
			create: func(title string) string {
				return fmt.Sprintf(`{"project":%q,"title":%q,"force":true}`, project, title)
			},
			hold: func(ctx context.Context, tx pgx.Tx, moved, last string) error {
				return store.LockOwners(ctx, tx, store.ProjectOwner(project), store.IssueOwner(moved), store.IssueOwner(last))
			},
			waitsInPostgres: everyWrite,
		},
		"priority list": {
			path:   "/api/v2/priorities",
			rows:   `select id, attributes->>'title', attributes->>'rank' from priority_nodes where kind = 'priority'`,
			create: func(title string) string { return fmt.Sprintf(`{"id":%q,"title":%q}`, title, title) },
			hold: func(ctx context.Context, tx pgx.Tx, _, _ string) error {
				if _, err := prioritystore.LockRanks(ctx, tx); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtext($1))", "priority-rank")
				return err
			},
			waitsInPostgres: firstWriteOfEachServer,
		},
	} {
		t.Run(name, func(t *testing.T) {
			database, ctx := builds.database, testwait.Context(t)
			for _, title := range []string{"moved", "one", "two", "last"} {
				current.call(t, http.MethodPost, list.path, list.create(title), http.StatusCreated)
			}
			before := readRankedRows(t, ctx, database, list)
			moved, one, two, last := before["moved"], before["one"], before["two"], before["last"]
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			if err := list.hold(ctx, holder, moved.ID, last.ID); err != nil {
				t.Fatal(err)
			}

			move := func(process *dispatchProcess, id, title string) crossBuildWrite {
				return crossBuildWrite{process, http.MethodPatch, list.path + "/" + id, fmt.Sprintf(`{"title":%q,"rank":{"after":%q}}`, title, last.ID)}
			}
			writes := []struct {
				title  string
				of     string
				status int
				crossBuildWrite
			}{
				{"moved by the previous build", moved.ID, http.StatusOK, move(previous, moved.ID, "moved by the previous build")},
				{"moved by this build", moved.ID, http.StatusOK, move(current, moved.ID, "moved by this build")},
				{"one by the previous build", one.ID, http.StatusOK, move(previous, one.ID, "one by the previous build")},
				{"two by this build", two.ID, http.StatusOK, move(current, two.ID, "two by this build")},
				{"created-by-the-previous-build", "", http.StatusCreated, crossBuildWrite{previous, http.MethodPost, list.path, list.create("created-by-the-previous-build")}},
				{"created-by-this-build", "", http.StatusCreated, crossBuildWrite{current, http.MethodPost, list.path, list.create("created-by-this-build")}},
			}
			answers := make([]<-chan httpAnswer, len(writes))
			for i, write := range writes {
				answers[i] = write.send()
				storetest.WaitForLockWaiters(t, holder, list.waitsInPostgres(i+1))
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}

			landed := map[string]bool{}
			for i, write := range writes {
				answer := awaitAnswer(t, answers[i], "the write "+write.title)
				landed[write.title] = answer.status == write.status
				if landed[write.title] {
					continue
				}
				if answer.status != http.StatusServiceUnavailable {
					t.Errorf("the write %q answered %s, want %d, or %d after a deadlock", write.title, answer, write.status, http.StatusServiceUnavailable)
				}
				testwait.Eventually(t, "the process to log the deadlock that failed "+write.title, func() bool {
					return len(loggedDeadlocks(write.process.Output.String())) > 0
				})
			}
			after := readRankedRows(t, ctx, database, list)
			stands := map[string]rankedRow{}
			for _, row := range after {
				stands[row.ID] = row
			}
			for _, write := range writes {
				row, stored := after[write.title]
				if stored && (!landed[write.title] || row.Rank <= last.Rank) {
					t.Errorf("the write %q (answered as stored: %t) left %+v, want its whole write, after the rank %q, or none of it", write.title, landed[write.title], row, last.Rank)
				}
				if !stored && landed[write.title] && write.of != moved.ID {
					t.Errorf("the write %q answered as stored and no row holds it: %+v", write.title, after)
				}
			}
			if changed := stands[moved.ID] != moved; changed != (landed["moved by the previous build"] || landed["moved by this build"]) {
				t.Errorf("the row both builds move is %+v, and was %+v, where the builds answered %v", stands[moved.ID], moved, landed)
			}
		})
	}
}
