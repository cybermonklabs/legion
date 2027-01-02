//go:build twobuild && testhooks

package main

import (
	"regexp"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ztOldSearch names the functions that main's store/retired_upkeep.go removes from a running database.
var ztOldSearch = regexp.MustCompile(`^(search_coverage_|embeddings_enqueue|search_upkeep_off\(|embedding_issue_sources_row_security_stamp\()`)

var ztDropped = regexp.MustCompile(`\b(repo_projects|project_role_holder_marks|ci_loss_interior_scan|merge_bot_runner_event(s|s_parked|_positions|_failures))\b`)

func ztFunctions(t *testing.T, b *twoBuilds) map[string]string {
	t.Helper()
	rows, err := b.database.Pool.Query(testwait.Context(t), `select p.oid::regprocedure::text, pg_get_functiondef(p.oid) from pg_proc p
		where p.pronamespace = 'public'::regnamespace and p.prokind in ('f', 'p') and not exists (select from pg_depend d where d.objid = p.oid and d.deptype = 'e')`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	functions := map[string]string{}
	for rows.Next() {
		var name, body string
		if err := rows.Scan(&name, &body); err != nil {
			t.Fatal(err)
		}
		functions[name] = body
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return functions
}

// TestZZTesterANewDatabaseMovesADocument: the head makes an empty database, and a document changes its project there on
// the head and on an earlier build beside it. No function there names a table that is gone, and each function is the one
// that a database of the earlier build has after the migrations.
func TestZZTesterANewDatabaseMovesADocument(t *testing.T) {
	ztEachEarlierBuild(t, func(t *testing.T, earlier previousBuild) {
		fresh := &twoBuilds{dispatchPair: newPairOn(t, openReleaseDB(t, storetest.Empty(t))), build: earlier, executable: twoBuildCurrentBeside(t, earlier)}
		finishLaneMigrate(t, startLaneMigrate(t, fresh.executable, fresh.databaseURL(t), lanePage(t), nil), 0)
		current := fresh.startCurrent(t, nil)
		first := ztWrite(t, fresh, current, "Fresh")
		old := fresh.startPrevious(t, nil)
		second := ztWrite(t, fresh, old, "Beside")
		ztRead(t, fresh, current, first, second)
		ztRead(t, fresh, old, first, second)
		if stand := ztStanding(t, fresh); stand != 0 {
			t.Errorf("a new database has %d of the tables", stand)
		}
		stop(t, old, current)
		ztCleanLog(t, "earlier build on a new database", old)
		ztCleanLog(t, "current build on a new database", current)

		upgraded := ztPair(t, earlier)
		stop(t, upgraded.startPrevious(t, nil))
		finishLaneMigrate(t, startLaneMigrate(t, upgraded.executable, upgraded.databaseURL(t), lanePage(t), nil), 0)
		if stand := ztStanding(t, upgraded); stand != 0 {
			t.Errorf("an upgraded database has %d of the tables", stand)
		}
		made, migrated := ztFunctions(t, fresh), ztFunctions(t, upgraded)
		ofMain := 0
		for name, body := range made {
			if gone := ztDropped.FindString(body); gone != "" {
				t.Errorf("on a new database %s names %s", name, gone)
			}
			if body != migrated[name] {
				t.Errorf("%s differs between a new database and an upgraded one", name)
			}
		}
		for name, body := range migrated {
			if gone := ztDropped.FindString(body); gone != "" {
				t.Errorf("on an upgraded database %s names %s", name, gone)
			}
			if _, both := made[name]; !both && ztOldSearch.MatchString(name) {
				ofMain++
			} else if !both {
				t.Errorf("%s is only on an upgraded database", name)
			}
		}
		t.Logf("%d functions on a new database, %d on an upgraded one, %d of them of the older search upkeep that main removes in the background", len(made), len(migrated), ofMain)
	})
}
