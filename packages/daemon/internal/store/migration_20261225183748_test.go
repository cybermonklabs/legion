package store

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

const issueStoppedByRelease = "the release before the stop marks"

const (
	stoppedClaim     = "legion-legion-legion-3-implementer"
	stoppedChecker   = "legion-legion-legion-3-tester"
	stopMarkSnapshot = `select 'issue ' || key || ' ' || status || ' ' || stopped_by from issues
		union all select 'claim ' || token || ' ' || last_start_row || ' ' || stopped_start_row from claims
		union all select 'start ' || id || ' ' || payload::text from outbox
		union all select 'version ' || version from schema_version where version = 20261225183748
		order by 1`
	stopMarkStartPayload = `{"op": "start", "tree": "LEGION-1", "role": "implementer", "generation": 1}`
	stopMarkLookPayload  = `{"op": "start", "tree": "LEGION-1", "role": "tester", "claim": "legion-legion-legion-3-tester-2", "generation": 1, "checkLook": 1}`
)

func stopMarkIssue(key, status, stoppedBy string) string {
	return fmt.Sprintf(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, stopped_by)
		values ('%[1]s', 'LEGION-1', 'LEGION', '%[1]s', 'implementing', 1, '%[2]s', '%[1]s', 1, '%[3]s')`, key, status, stoppedBy)
}

func stopMarkClaim(issue, token, role string, lastStart, stoppedStart int) string {
	return fmt.Sprintf(`insert into claims (token, project, tree, issue, role, generation, state, session, session_file,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak, last_start_row, stopped_start_row)
		values ('%s', 'legion', 'LEGION-1', '%s', '%s', 1, 'queued', 'ses', '', 0, 0, 0, 0, %d, %d)`, token, issue, role, lastStart, stoppedStart)
}

func stopMarkStart(id int, issue, payload string) string {
	return fmt.Sprintf(`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, lease_token)
		values (%d, 'supervise', '%s', '%s', 0, now(), '', '')`, id, issue, payload)
}

// A rollback past the stop marks cannot keep a stop, so its way back refuses while one is held and
// leaves the store as it found it, read back after the refusal. It reads only columns no newer way back
// removes, so it gives the same answer at its own version, after every newer way back, and with its
// begin and commit lines taken off inside one transaction, as `legion store downgrade` runs it.
func TestTheStopMarksWayBackRefusesWhileAStopIsHeld(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		seed    []string
		refused string
	}{
		{name: "a live stopped issue", refused: "a stop holds LEGION-2,",
			seed: []string{stopMarkIssue("LEGION-1", "in_progress", ""), stopMarkIssue("LEGION-2", "in_progress", "LEGION-1")}},
		{name: "a queued start at or before the stop that released its claim", refused: "a stop released " + stoppedClaim + " of LEGION-3,",
			seed: []string{stopMarkIssue("LEGION-3", "in_progress", ""), stopMarkStart(40, "LEGION-3", stopMarkStartPayload),
				stopMarkClaim("LEGION-3", stoppedClaim, "implementer", 90, 40)}},
		{name: "a relaunch from a last start at or before the stop", refused: "a stop released " + stoppedClaim + " of LEGION-3,",
			seed: []string{stopMarkIssue("LEGION-3", "in_progress", ""), stopMarkClaim("LEGION-3", stoppedClaim, "implementer", 39, 40)}},
		{name: "a queued look of a closed issue's production check, its worker named again since", refused: "a stop released " + stoppedChecker + " of LEGION-3,",
			seed: []string{stopMarkIssue("LEGION-3", "done", ""), stopMarkStart(40, "LEGION-3", stopMarkLookPayload),
				stopMarkClaim("LEGION-3", stoppedChecker, "tester", 90, 40)}},
		{name: "a newer authorized start, the older work gone",
			seed: []string{stopMarkIssue("LEGION-3", "in_progress", ""), stopMarkStart(41, "LEGION-3", stopMarkStartPayload),
				stopMarkClaim("LEGION-3", stoppedClaim, "implementer", 41, 40)}},
		{name: "a stop's mark and last start on an issue closed since",
			seed: []string{stopMarkIssue("LEGION-3", "done", "LEGION-1"), stopMarkClaim("LEGION-3", stoppedClaim, "implementer", 39, 40)}},
	} {
		for _, at := range []string{"at its own version", "after every newer way back", "stripped into one transaction"} {
			t.Run(tc.name+"/"+at, func(t *testing.T) {
				t.Parallel()
				st := emptyStore(t)
				if at == "after every newer way back" {
					if _, err := st.Migrate(context.Background()); err != nil {
						t.Fatalf("migrate: %v", err)
					}
				} else {
					migrateThrough(t, st, IssueStoppedByVersion)
				}
				execAll(t, st, tc.seed...)
				conn := openWayBackConn(t, st)
				if at == "after every newer way back" {
					runTheWaysBack(t, conn, IssueStoppedByVersion, 0, "LEGION")
				}
				before := rowsAsText(t, st, stopMarkSnapshot)
				block := wayBackOf(t, IssueStoppedByVersion, issueStoppedByRelease)
				var err error
				if at == "stripped into one transaction" {
					var kept []string
					for _, line := range strings.Split(block, "\n") {
						if line != "begin;" && line != "commit;" {
							kept = append(kept, line)
						}
					}
					if len(kept) != len(strings.Split(block, "\n"))-2 {
						t.Fatalf("the way back has no begin and commit lines of their own to take off:\n%s", block)
					}
					_, err = conn.run(t, "begin;\n"+strings.Join(kept, "\n")+"\ncommit;", "")
				} else {
					_, err = conn.run(t, block, "")
				}
				columns := rowsAsText(t, st, `select table_name || '.' || column_name from information_schema.columns
					where table_schema = current_schema() and column_name in ('stopped_by', 'stopped_start_row') order by 1`)
				if tc.refused == "" {
					if err != nil || len(columns) != 0 {
						t.Fatalf("the way back with no stop held = %v, leaving %v; want it run and both columns gone", err, columns)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), tc.refused) {
					t.Fatalf("the way back while a stop is held = %v, want a refusal naming %q", err, tc.refused)
				}
				if after := rowsAsText(t, st, stopMarkSnapshot); !reflect.DeepEqual(after, before) {
					t.Fatalf("the store after the refusal = %q, want it as it was, %q", after, before)
				}
				if want := []string{"claims.stopped_start_row", "issues.stopped_by"}; !reflect.DeepEqual(columns, want) {
					t.Fatalf("the columns after the refusal = %q, want %q", columns, want)
				}
			})
		}
	}
}
