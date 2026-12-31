package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testrollback"
)

const issueStoppedByRelease = "the release before the stop marks"

const issueStopsSeenVersion = 20261228153519

func releaseBeforeWayBack(t *testing.T) string {
	t.Helper()
	group := []string{"begin;"}
	for _, version := range []int{issueStopsSeenVersion, IssueStoppedByVersion} {
		for line := range strings.SplitSeq(wayBackOf(t, version, fmt.Sprint(version)), "\n") {
			if line != "begin;" && line != "commit;" {
				group = append(group, line)
			}
		}
	}
	return strings.Join(append(group, "commit;"), "\n")
}

const (
	stoppedClaim   = "legion-legion-legion-3-implementer"
	stoppedChecker = "legion-legion-legion-3-tester"
	lookWorker     = "legion-legion-legion-3-tester-2"
	stopMarkRows   = `select 'issue ' || key || ' ' || status || ' ' || dispatch_status || ' ' || stopped_by from issues
		union all select 'claim ' || token || ' ' || state || ' ' || last_start_row || ' ' || stopped_start_row from claims
		union all select 'start ' || id || ' ' || payload::text from outbox
		union all select 'version ' || version from schema_version where version >= 20261228153509
		order by 1`
	stopMarkStartPayload = `{"op": "start", "tree": "LEGION-1", "role": "implementer", "generation": 1}`
	stopMarkLookPayload  = `{"op": "start", "tree": "LEGION-1", "role": "tester", "claim": "` + lookWorker + `", "generation": 1, "checkLook": 1}`
)

type stopMarkSeed struct {
	beforeImport string
	afterImport  string
}

func stopMarkIssue(key, status, shown, stoppedBy string) stopMarkSeed {
	return stopMarkSeed{
		beforeImport: fmt.Sprintf(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('%[1]s', 'LEGION-1', 'LEGION', '%[1]s', 'implementing', 1, '%[2]s', '%[1]s', 1)`, key, status),
		afterImport: fmt.Sprintf(`update issues set dispatch_status = '%s', stopped_by = '%s' where key = '%s'`, shown, stoppedBy, key),
	}
}

func stopMarkClaim(issue, token, role, state string, lastStart, stoppedStart int) stopMarkSeed {
	return stopMarkSeed{afterImport: fmt.Sprintf(`insert into claims (token, project, tree, issue, role, generation, state, session, session_file,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak, last_start_row, stopped_start_row)
		values ('%s', 'legion', 'LEGION-1', '%s', '%s', 1, '%s', 'ses', '', 0, 0, 0, 0, %d, %d)`, token, issue, role, state, lastStart, stoppedStart)}
}

func stopMarkStart(id int, issue, payload string) stopMarkSeed {
	return stopMarkOutbox(id, "supervise", issue, payload)
}

func stopMarkOutbox(id int, kind, issue, payload string) stopMarkSeed {
	return stopMarkSeed{afterImport: fmt.Sprintf(`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, lease_token)
		values (%d, '%s', '%s', '%s', 0, now(), '', '')`, id, kind, issue, payload)}
}

func stopMarkHandover(t *testing.T, approvalSeq int64) string {
	t.Helper()
	write := record.PersonHandoverStatusWrite("todo", "backlog")
	write.ApprovalSeq = approvalSeq
	row, err := record.NewOutboxRow("LEGION-1", write, time.Now())
	if err != nil {
		t.Fatalf("encode the person's handover: %v", err)
	}
	return string(row.Payload)
}

// stopMarkPayloadRefusal is the SQLSTATE of the refusal of a queued row the release before cannot read.
const stopMarkPayloadRefusal = "LGW04"

// stopMarkFoldedClose is an issue_close supervise payload, from a fold when folded says so.
func stopMarkFoldedClose(folded bool) string {
	if folded {
		return `{"op": "issue_close", "tree": "LEGION-1", "role": "architect", "generation": 1, "foldedClose": true}`
	}
	return `{"op": "issue_close", "tree": "LEGION-1", "role": "architect", "generation": 1}`
}

func stopMarkSnapshot(t *testing.T, st *Store) []string {
	t.Helper()
	snapshot := rowsAsText(t, st, stopMarkRows)
	if held := rowsAsText(t, st, `select 'table issue_stops_seen' where to_regclass('issue_stops_seen') is not null`); len(held) != 0 {
		snapshot = append(append(snapshot, held...),
			rowsAsText(t, st, `select 'seen ' || issue || ' ' || by_key || ' ' || by_seq from issue_stops_seen order by 1`)...)
	}
	return snapshot
}

// A rollback past the stop marks goes to a release that cannot keep a stop (the all-tree's release
// with 20261228153503 only, or one before both), so its way back refuses while a stop holds work that
// release would start again, or while the outbox holds a row it cannot read, and a refusal leaves the
// store as it was before any way back ran. On a store of this release the newer ways back run first,
// in the one transaction its header asks for; the control runs them each on its own, as the guide's
// default does, and shows what the refusal then could not keep. Each case that refuses names what
// would end it in the course of the work, and the cases after it show that end. A way back that runs
// keeps both columns for the next upgrade, as this lineage does.
func TestTheStopMarksWayBackRefusesWhileAStopIsHeld(t *testing.T) {
	t.Parallel()
	const (
		ownVersion    = "at its own version"
		grouped       = "grouped with every newer way back"
		releaseBefore = "grouped with the ways back the release before lacks, claims_over kept"
		separately    = "control: after every newer way back, each run on its own"
	)
	for _, tc := range []struct {
		name    string
		seed    []stopMarkSeed
		refused string
		code    string
	}{
		{name: "a live stopped issue", refused: "a stop holds LEGION-2,",
			seed: []stopMarkSeed{stopMarkIssue("LEGION-1", "in_progress", "in_progress", ""), stopMarkIssue("LEGION-2", "in_progress", "in_progress", "LEGION-1")}},
		{name: "an issue a person stopped in icebox", refused: "a stop holds LEGION-2,",
			seed: []stopMarkSeed{stopMarkIssue("LEGION-1", "in_progress", "in_progress", ""), stopMarkIssue("LEGION-2", "icebox", "icebox", "LEGION-2")}},
		{name: "a stopped issue closed and reopened in Dispatch, its own status still done", refused: "a stop holds LEGION-2,",
			seed: []stopMarkSeed{stopMarkIssue("LEGION-1", "in_progress", "in_progress", ""), stopMarkIssue("LEGION-2", "done", "in_progress", "LEGION-2")}},
		{name: "a queued start at or before the stop that released its claim", refused: "a stop released " + stoppedClaim + " of LEGION-3,",
			seed: []stopMarkSeed{stopMarkIssue("LEGION-3", "in_progress", "in_progress", ""), stopMarkStart(40, "LEGION-3", stopMarkStartPayload),
				stopMarkClaim("LEGION-3", stoppedClaim, "implementer", "queued", 90, 40)}},
		{name: "a relaunch from a last start at or before the stop", refused: "a stop released " + stoppedClaim + " of LEGION-3,",
			seed: []stopMarkSeed{stopMarkIssue("LEGION-3", "in_progress", "in_progress", ""), stopMarkClaim("LEGION-3", stoppedClaim, "implementer", "queued", 39, 40)}},
		{name: "a queued look of a closed issue's production check, its worker named again since", refused: "a stop released " + stoppedChecker + " of LEGION-3,",
			seed: []stopMarkSeed{stopMarkIssue("LEGION-3", "done", "done", ""), stopMarkStart(40, "LEGION-3", stopMarkLookPayload),
				stopMarkClaim("LEGION-3", stoppedChecker, "tester", "queued", 90, 40)}},
		{name: "a claim still launching from its last start, its issue closed since", refused: "a stop released " + stoppedClaim + " of LEGION-3,",
			seed: []stopMarkSeed{stopMarkIssue("LEGION-3", "done", "done", "LEGION-1"), stopMarkClaim("LEGION-3", stoppedClaim, "implementer", "launching", 39, 40)}},
		{name: "another claim that took over the stopped claim's work", refused: "a stop released " + stoppedChecker + " of LEGION-3,",
			seed: []stopMarkSeed{stopMarkIssue("LEGION-3", "in_progress", "in_progress", ""), stopMarkClaim("LEGION-3", stoppedChecker, "tester", "queued", 39, 40),
				stopMarkClaim("LEGION-3", lookWorker, "tester", "queued", 41, 0)}},
		{name: "a person's handover queued while its root was stopped, the root's own todo since",
			refused: "the outbox holds row 50, dispatch_status of LEGION-1, with approvalSeq,", code: stopMarkPayloadRefusal,
			seed: []stopMarkSeed{stopMarkIssue("LEGION-1", "todo", "todo", ""), stopMarkOutbox(50, "dispatch_status", "LEGION-1", stopMarkHandover(t, 7))}},
		{name: "an issue_close queued from a fold, which carries foldedClose",
			refused: "the outbox holds row 51, supervise of LEGION-1, with foldedClose,", code: stopMarkPayloadRefusal,
			seed: []stopMarkSeed{stopMarkIssue("LEGION-1", "todo", "todo", ""), stopMarkOutbox(51, "supervise", "LEGION-1", stopMarkFoldedClose(true))}},
		{name: "a newer authorized start, the older work gone",
			seed: []stopMarkSeed{stopMarkIssue("LEGION-3", "in_progress", "in_progress", ""), stopMarkStart(41, "LEGION-3", stopMarkStartPayload),
				stopMarkClaim("LEGION-3", stoppedClaim, "implementer", "queued", 41, 40)}},
		{name: "a stop's mark and a queued claim's last start on an issue closed since",
			seed: []stopMarkSeed{stopMarkIssue("LEGION-3", "done", "done", "LEGION-1"), stopMarkClaim("LEGION-3", stoppedClaim, "implementer", "queued", 39, 40)}},
		{name: "another claim that took over the stopped claim's work, its issue closed since",
			seed: []stopMarkSeed{stopMarkIssue("LEGION-3", "done", "done", ""), stopMarkClaim("LEGION-3", stoppedChecker, "tester", "queued", 39, 40),
				stopMarkClaim("LEGION-3", lookWorker, "tester", "queued", 41, 0)}},
		{name: "that person's handover once the outbox has sent it",
			seed: []stopMarkSeed{stopMarkIssue("LEGION-1", "todo", "todo", ""), stopMarkOutbox(50, "dispatch_status", "LEGION-1", stopMarkHandover(t, 7)),
				{afterImport: `update outbox set lease_token = 'run-1', lease_until = now() + interval '1 minute' where id = 50`},
				{afterImport: `delete from outbox where id = 50 and lease_token = 'run-1'`}}},
		{name: "a person's handover queued while no stop held its root, which carries no approvalSeq",
			seed: []stopMarkSeed{stopMarkIssue("LEGION-1", "todo", "todo", ""), stopMarkOutbox(50, "dispatch_status", "LEGION-1", stopMarkHandover(t, 0))}},
		{name: "an issue_close queued outside a fold, which carries no foldedClose",
			seed: []stopMarkSeed{stopMarkIssue("LEGION-1", "todo", "todo", ""), stopMarkOutbox(51, "supervise", "LEGION-1", stopMarkFoldedClose(false))}},
	} {
		for _, at := range []string{ownVersion, grouped, releaseBefore, separately} {
			if at == separately && tc.refused == "" {
				continue
			}
			t.Run(tc.name+"/"+at, func(t *testing.T) {
				t.Parallel()
				dsn := preTaskImportTemplate.Clone(t, "legion_store_pre_import")
				st, err := Open(t.Context(), dsn)
				if err != nil {
					t.Fatalf("open the pre-import database: %v", err)
				}
				st.Pool().UseProject(testProject)
				t.Cleanup(st.Close)
				for _, seed := range tc.seed {
					if seed.beforeImport != "" {
						execAll(t, st, seed.beforeImport)
					}
				}
				if at == ownVersion {
					migrateThrough(t, st, IssueStoppedByVersion)
				} else if _, err := st.Migrate(context.Background()); err != nil {
					t.Fatalf("migrate: %v", err)
				}
				for _, seed := range tc.seed {
					execAll(t, st, seed.afterImport)
				}
				if at != ownVersion {
					execAll(t, st, `insert into issue_stops_seen (issue, by_key, by_seq) select key, 'OTHER-1', 5 from issues order by key limit 1`)
				}
				before := stopMarkSnapshot(t, st)
				conn := openWayBackConn(t, st)
				switch at {
				case ownVersion:
					_, err = conn.run(t, wayBackOf(t, IssueStoppedByVersion, issueStoppedByRelease), "")
				case grouped:
					_, err = conn.run(t, testrollback.Grouped(t, IssueStoppedByVersion-1, 0, []string{"LEGION"}), "")
				case releaseBefore:
					_, err = conn.run(t, releaseBeforeWayBack(t), "")
				case separately:
					runTheWaysBack(t, conn, IssueStoppedByVersion, 0, "LEGION")
					_, err = conn.run(t, wayBackOf(t, IssueStoppedByVersion, issueStoppedByRelease), "")
				}
				columns := rowsAsText(t, st, `select table_name || '.' || column_name from information_schema.columns
					where table_schema = current_schema() and column_name in ('stopped_by', 'stopped_start_row') order by 1`)
				if at == releaseBefore {
					if kept := rowsAsText(t, st, `select tgname from pg_trigger where tgname = 'claims_over_follows_state'`); len(kept) != 1 {
						t.Fatalf("the trigger claims_over_follows_state after the way back to the release before = %q, want it kept: that release holds 20261225235304_claims_over", kept)
					}
				}
				if tc.refused == "" {
					kept := rowsAsText(t, st, `select version::text from schema_version where version = $1`, IssueStoppedByVersion)
					if want := []string{"claims.stopped_start_row", "issues.stopped_by"}; err != nil || !reflect.DeepEqual(columns, want) || len(kept) != 0 {
						t.Fatalf("the way back = %v, leaving columns %v and version rows %v; want it run, both columns kept and its version row gone", err, columns, kept)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), tc.refused) {
					t.Fatalf("the way back = %v, want a refusal naming %q", err, tc.refused)
				}
				if pgErr := (*pgconn.PgError)(nil); tc.code != "" && (!errors.As(err, &pgErr) || pgErr.Code != tc.code) {
					t.Fatalf("the way back = %v, want SQLSTATE %s", err, tc.code)
				}
				if want := []string{"claims.stopped_start_row", "issues.stopped_by"}; !reflect.DeepEqual(columns, want) {
					t.Fatalf("the columns after the refusal = %q, want %q", columns, want)
				}
				after := stopMarkSnapshot(t, st)
				if at == separately {
					if reflect.DeepEqual(after, before) {
						t.Fatalf("the store after the newer ways back ran on their own and this one refused = %q, the same as before them; "+
							"want the replay table and the newer version rows gone, which the grouped transaction keeps", after)
					}
					return
				}
				if !reflect.DeepEqual(after, before) {
					t.Fatalf("the store after the refusal = %q, want it as it was before any way back ran, %q", after, before)
				}
			})
		}
	}
}
