package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const classIssue = "PROOF-1"

const classQuiet = "PROOF-2"

func classStore(t *testing.T) *Store {
	t.Helper()
	st := notConverted(t, storeBefore(t, int(versionObsoleteHolds)-1))
	recordBoot(t, st, precheckProject)
	return st
}

func issueRow(issue, status, phase, columns, values string) string {
	return fmt.Sprintf(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq%s)
		values ('%s', '%s', '%s', 'a fixture issue', '%s', 1, '%s', '%s', 1%s)`,
		columns, issue, issue, precheckProject, phase, status, issue, values)
}

func claimOf(issue string) string {
	return "legion-proof-" + strings.ToLower(issue) + "-implementer"
}

func markSeed(issue string, committed bool, kind, role, suspended string) string {
	return fmt.Sprintf(`insert into issue_releases (project, issue, generation, boundary_row, started_row, role,
		first_row, last_row, kind, committed, wake_row, suspended)
		values ('%s', '%s', 1, 1, 0, '%s', 1, 1, '%s', %t, 0, '%s')`,
		precheckProject, issue, role, kind, committed, suspended)
}

func pauseSeed(id int, issue string) []string {
	return []string{
		fmt.Sprintf(`insert into project_pauses (id, project, began_at, by_kind, reason)
			values (%d, '%s', now(), 'operator', 'a fixture pause')`, id, precheckProject),
		fmt.Sprintf(`insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at)
			values (%d, '%s', '%s', '%s', 'implementer', now())`, id, precheckProject, claimOf(issue), issue),
	}
}

type upgradeClassCase struct {
	version       int64
	refuses       bool
	rows          int64
	outRows       int64
	noIssue       bool
	seed          func(issue, status string, n int) []string
	quiet         []string
	before, after string
	wantBefore    []string
	wantAfter     []string
}

func notesOfClass(precheck UpgradePrecheck, version int64, name string) []UpgradeNote {
	var found []UpgradeNote
	for _, note := range precheck.Reported {
		if note.Migration == version && note.Condition == name {
			found = append(found, note)
		}
	}
	return found
}

func findingsOfClass(precheck UpgradePrecheck, version int64, name string) []UpgradeFinding {
	var found []UpgradeFinding
	for _, finding := range precheck.Findings {
		if finding.Migration == version && finding.Condition == name {
			found = append(found, finding)
		}
	}
	return found
}

func classMigrations(t *testing.T, st *Store, version int64, before, after string, wantBefore, wantAfter []string) {
	t.Helper()
	if _, err := st.migrate(t.Context(), migrationsThrough(t, int(version)-1)); err != nil {
		t.Fatalf("migrate to the schema before %d: %v", version, err)
	}
	if got := rowsAsText(t, st, before); !slices.Equal(got, wantBefore) {
		t.Fatalf("before migration %d the store reads %v; want %v: the row this class counts is gone before its own migration",
			version, got, wantBefore)
	}
	applyVersion(t, st, int(version))
	if got := rowsAsText(t, st, after); !slices.Equal(got, wantAfter) {
		t.Fatalf("after migration %d the store reads %v; want %v", version, got, wantAfter)
	}
}

// Each class of the cold upgrade path counts the row its migration rewrites or deletes and no
// other row, and the migration itself, run over the same fixture, changes exactly that row. A
// refusing class puts its in-workflow rows in findings; every other class, and the out-of-workflow
// rows of a refusing class, go to reported.
func TestEachClassCountsTheRowsItsMigrationRewrites(t *testing.T) {
	t.Parallel()
	for name, tc := range upgradeClassCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := classStore(t)
			seed := tc.seed(classIssue, "in_progress", 0)
			if len(tc.quiet) > 0 {
				seed = append(seed, tc.quiet...)
			}
			execAll(t, st, seed...)

			precheck := precheckRead(t, st, precheckProject)
			rows := tc.rows
			if rows == 0 {
				rows = 1
			}
			issues := []string{classIssue}
			if tc.noIssue {
				issues = []string{}
			}
			notes := notesOfClass(precheck, tc.version, name)
			findings := findingsOfClass(precheck, tc.version, name)
			switch {
			case tc.refuses:
				if precheck.Status != UpgradeRefused {
					t.Fatalf("the precheck over a row of %s is %q; want %q", name, precheck.Status, UpgradeRefused)
				}
				if len(findings) != 1 || findings[0].Rows != rows || !slices.Equal(findings[0].Issues, issues) {
					t.Fatalf("%s refuses with %+v; want one finding of %d rows over %v", name, findings, rows, issues)
				}
				if len(notes) != 1 || !notes[0].OutOfWorkflow || notes[0].Rows != 0 {
					t.Fatalf("%s reports %+v; want its out-of-workflow note alone, at 0 rows", name, notes)
				}
			default:
				if check := checkStatus(t, precheck, CheckSuspensionPreservation); check.Status != UpgradeClean {
					t.Fatalf("over a row of %s the preservation check is %q; want %q", name, check.Status, UpgradeClean)
				}
				if len(findings) != 0 {
					t.Fatalf("%s refuses with %+v; want it reported only", name, findings)
				}
				if len(notes) != 2 || notes[0].OutOfWorkflow || !notes[1].OutOfWorkflow {
					t.Fatalf("%s reports %+v; want its in-workflow note and then its out-of-workflow note", name, notes)
				}
				if notes[0].Rows != rows || !slices.Equal(notes[0].Issues, issues) || notes[1].Rows != 0 {
					t.Fatalf("%s reports %+v; want %d rows over %v in the workflow and none out of it", name, notes, rows, issues)
				}
			}

			classMigrations(t, st, tc.version, tc.before, tc.after, tc.wantBefore, tc.wantAfter)
		})
	}
}

// A row of an issue the workflow has left never refuses: it is reported out of the workflow, with
// its own count. The control is one issue in each status of record.OutOfWorkflowStatuses.
func TestARefusingClassOnlyReportsAnIssueOutOfTheWorkflow(t *testing.T) {
	t.Parallel()
	for name, tc := range upgradeClassCases() {
		if !tc.refuses {
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := classStore(t)
			var seed []string
			for n, status := range record.OutOfWorkflowStatuses {
				seed = append(seed, tc.seed(fmt.Sprintf("PROOF-1%d", n), status, n)...)
			}
			execAll(t, st, seed...)

			precheck := precheckRead(t, st, precheckProject)
			rows := tc.outRows
			if rows == 0 {
				rows = int64(len(record.OutOfWorkflowStatuses)) * max(tc.rows, 1)
			}
			if precheck.Status == UpgradeRefused {
				t.Fatalf("a row of %s of an issue out of the workflow refuses with %+v; want it reported", name, precheck.Findings)
			}
			notes := notesOfClass(precheck, tc.version, name)
			if len(notes) != 1 || !notes[0].OutOfWorkflow || notes[0].Rows != rows {
				t.Fatalf("%s reports %+v for issues out of the workflow; want one out-of-workflow note of %d rows", name, notes, rows)
			}
			if int64(len(notes[0].Issues)) != rows/max(tc.rows, 1) {
				t.Fatalf("%s names %v for issues out of the workflow; want one key for each issue it counts", name, notes[0].Issues)
			}
		})
	}
}

// A statement an earlier check or class cannot run leaves every later read its own answer: each
// check, and each class query inside a check, reads in its own savepoint.
func TestAReadThatFailsLeavesTheLaterReadsTheirOwnAnswer(t *testing.T) {
	t.Parallel()
	for name, broken := range map[string][]string{
		"a relation an earlier check reads": {`alter table core_subjects rename to core_subjects_renamed`},
		"a relation an earlier class reads": {
			fmt.Sprintf(`insert into project_pauses (id, project, began_at, by_kind, reason)
				values (1, '%s', now(), 'operator', 'a fixture pause')`, precheckProject),
			resumeSeed(classIssue, "1", ""),
			`alter table pod_resumes rename to pod_resumes_kept`,
			`create function refuse_to_read() returns boolean language plpgsql as $$ begin raise exception 'unreadable'; end $$`,
			`create view pod_resumes as select * from pod_resumes_kept where refuse_to_read()`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := classStore(t)
			execAll(t, st, append([]string{
				issueRow(classIssue, "in_progress", "implementing", "", ""),
				claimSeed(claimOf(classIssue), classIssue, "suspended", ", suspended_by", ", 'operator'"),
			}, broken...)...)

			precheck := precheckRead(t, st, precheckProject)

			if check := checkStatus(t, precheck, CheckSuspensionPreservation); check.Status != UpgradeRefused {
				t.Fatalf("with %s unreadable the preservation check is %q with code %q; want %q from its own read",
					name, check.Status, check.Code(), UpgradeRefused)
			}
			findings := findingsOfClass(precheck, versionSuspensionRemoved, "claim.suspended.operator")
			if len(findings) != 1 || findings[0].Rows != 1 || !slices.Equal(findings[0].Issues, []string{classIssue}) {
				t.Fatalf("with %s unreadable the claim the operator stopped is %+v; want one finding of one row over %s",
					name, findings, classIssue)
			}
			if notes := notesOfClass(precheck, versionUnownedReleaseRemoved, "release.history"); len(notes) != 2 {
				t.Fatalf("with %s unreadable a class after it reports %+v; want its two notes", name, notes)
			}
		})
	}
}

func upgradeClassCases() map[string]upgradeClassCase {
	plain := func(rows ...func(issue string, n int) string) func(string, string, int) []string {
		return func(issue, status string, n int) []string {
			seeded := []string{issueRow(issue, status, "implementing", "", "")}
			for _, row := range rows {
				seeded = append(seeded, row(issue, n))
			}
			return seeded
		}
	}
	outbox := func(kind, payload string) func(string, int) string {
		return func(issue string, _ int) string { return outboxSeed(kind, issue, payload) }
	}
	claim := func(state, columns, values string) func(string, int) string {
		return func(issue string, _ int) string { return claimSeed(claimOf(issue), issue, state, columns, values) }
	}
	return map[string]upgradeClassCase{
		"hold.person": {
			version: versionObsoleteHolds, refuses: true, outRows: 3,
			seed: func(issue, status string, _ int) []string {
				return []string{issueRow(issue, status, "held", ", hold_reason", ", ''")}
			},
			quiet:      []string{issueRow(classQuiet, "in_progress", "implementing", "", "")},
			before:     `select phase from issues where key = '` + classIssue + `'`,
			after:      `select phase from issues where key = '` + classIssue + `'`,
			wantBefore: []string{"held"}, wantAfter: []string{"admitted"},
		},
		"hold.daemon": {
			version: versionObsoleteHolds,
			seed: func(issue, status string, _ int) []string {
				return []string{issueRow(issue, status, "held", ", hold_reason", ", 'plan-sinks'")}
			},
			quiet:      []string{issueRow(classQuiet, "in_progress", "implementing", "", "")},
			before:     `select phase from issues where key = '` + classIssue + `'`,
			after:      `select phase from issues where key = '` + classIssue + `'`,
			wantBefore: []string{"held"}, wantAfter: []string{"admitted"},
		},
		"notice.hold_notices": {
			version:    versionObsoleteHolds,
			seed:       plain(outbox("notice", `{"kind":"resting-root"}`)),
			quiet:      []string{outboxSeed("notice", classQuiet, `{"kind":"something-else"}`)},
			before:     `select issue from outbox order by issue`,
			after:      `select issue from outbox order by issue`,
			wantBefore: []string{classIssue, classQuiet}, wantAfter: []string{classQuiet},
		},
		"task.git_writes": {
			version:    versionTaskWritesRemoved,
			seed:       plain(outbox("issue_branch", `{"generation":1}`)),
			quiet:      []string{outboxSeed("supervise", classQuiet, `{"op":"start"}`)},
			before:     `select issue from outbox order by issue`,
			after:      `select issue from outbox order by issue`,
			wantBefore: []string{classIssue, classQuiet}, wantAfter: []string{classQuiet},
		},
		"task.join_wait": {
			version: versionTaskWritesRemoved,
			seed: func(issue, status string, _ int) []string {
				return append([]string{issueRow(issue, status, "implementing", "", "")},
					taskSeed(issue, "a", "running", "join", "merge")...)
			},
			quiet: append([]string{issueRow(classQuiet, "in_progress", "implementing", "", "")},
				taskSeed(classQuiet, "a", "running", "agent", "merge")...),
			before:     `select state || ' ' || step_wait from plan_tasks where issue = '` + classIssue + `'`,
			after:      `select state || ' ' || step_wait from plan_tasks where issue = '` + classIssue + `'`,
			wantBefore: []string{"running join"}, wantAfter: []string{"running join"},
		},
		"task.branch_prep": {
			version: versionTaskPreparationRemoved,
			seed: func(issue, status string, _ int) []string {
				seeded := append([]string{issueRow(issue, status, "implementing", "", "")},
					taskSeed(issue, "a", "waiting", "", "")...)
				return append(seeded, outboxSeed("task_branch", issue, `{"generation":"1","task":"a"}`))
			},
			quiet: append(append([]string{issueRow(classQuiet, "in_progress", "implementing", "", "")},
				taskSeed(classQuiet, "a", "waiting", "", "")...),
				outboxSeed("task_branch", classQuiet, `{"generation":"1","task":"a","readAttestations":"true"}`)),
			before:     `select kind from outbox where issue = '` + classIssue + `'`,
			after:      `select kind from outbox where issue = '` + classIssue + `'`,
			wantBefore: []string{"task_branch"}, wantAfter: nil,
		},
		"claim.suspended.released_idle": {
			version:    versionIdleReleaseRemoved,
			seed:       plain(claim("suspended", ", suspended_by", ", 'released'")),
			quiet:      []string{claimSeed(claimOf(classQuiet), classQuiet, "queued", ", suspended_by", ", 'released'")},
			before:     `select suspended_by from claims where issue = '` + classIssue + `'`,
			after:      `select suspended_by from claims where issue = '` + classIssue + `'`,
			wantBefore: []string{"released"}, wantAfter: []string{"daemon"},
		},
		"claim.suspended.released_by_open_pause": {
			version: versionIdleReleaseRemoved,
			seed: func(issue, status string, n int) []string {
				seeded := []string{issueRow(issue, status, "implementing", "", ""),
					claimSeed(claimOf(issue), issue, "suspended", ", suspended_by", ", 'released'")}
				return append(seeded, pauseSeed(n+1, issue)...)
			},
			quiet:      []string{claimSeed(claimOf(classQuiet), classQuiet, "suspended", ", suspended_by", ", 'released'")},
			before:     `select suspended_by from claims where issue = '` + classIssue + `'`,
			after:      `select suspended_by from claims where issue = '` + classIssue + `'`,
			wantBefore: []string{"released"}, wantAfter: []string{"daemon"},
		},
		"pause.held_wake": {
			version: versionIdleReleaseRemoved,
			seed: func(issue, status string, n int) []string {
				return []string{issueRow(issue, status, "implementing", "", ""),
					fmt.Sprintf(`insert into project_pauses (id, project, began_at, by_kind, reason)
						values (%d, '%s', now(), 'operator', 'a fixture pause')`, n+1, precheckProject),
					resumeSeed(issue, fmt.Sprintf("%d", n+1), ""),
				}
			},
			quiet:      []string{resumeSeed(classQuiet, "null", "now()")},
			before:     `select (to_regclass('pod_resumes') is null)::text`,
			after:      `select (to_regclass('pod_resumes') is null)::text`,
			wantBefore: []string{"false"}, wantAfter: []string{"true"},
		},
		"pause.pod_hold": {
			version: versionIdleReleaseRemoved,
			seed: func(issue, status string, n int) []string {
				return []string{issueRow(issue, status, "implementing", "", ""),
					fmt.Sprintf(`insert into project_pauses (id, project, began_at, by_kind, reason)
						values (%d, '%s', now(), 'operator', 'a fixture pause')`, n+1, precheckProject),
					fmt.Sprintf(`insert into project_pause_pod_holds (pause_id, project, issue, held_at)
						values (%d, '%s', '%s', now())`, n+1, precheckProject, issue),
				}
			},
			before:     `select (to_regclass('project_pause_pod_holds') is null)::text`,
			after:      `select (to_regclass('project_pause_pod_holds') is null)::text`,
			wantBefore: []string{"false"}, wantAfter: []string{"true"},
		},
		"pause.replacement_hold": {
			version: versionIdleReleaseRemoved,
			seed: func(issue, status string, n int) []string {
				return []string{issueRow(issue, status, "implementing", "", ""),
					fmt.Sprintf(`insert into pod_replacements (project, operation, issue, pod_uid, takes, target_uid, record, pause_hold_id)
						values ('%s', 'first-%d', '%s', 'pod-%d', 'pod', 'uid-%d', '{}'::jsonb, 1)`,
						precheckProject, n, issue, n, n),
				}
			},
			quiet: []string{`insert into pod_replacements (project, operation, issue, pod_uid, takes, target_uid, record)
				values ('` + precheckProject + `', 'second', '` + classQuiet + `', 'pod-9', 'pod', 'uid-9', '{}'::jsonb)`},
			before: `select count(*)::text from information_schema.columns
				where table_name = 'pod_replacements' and column_name = 'pause_hold_id'`,
			after: `select count(*)::text from information_schema.columns
				where table_name = 'pod_replacements' and column_name = 'pause_hold_id'`,
			wantBefore: []string{"1"}, wantAfter: []string{"0"},
		},
		"release.idle.uncommitted": {
			version: versionIdleReleaseRemoved,
			seed: func(issue, status string, _ int) []string {
				return []string{issueRow(issue, status, "implementing", "", ""), markSeed(issue, false, "idle", "implementer", "{}")}
			},
			quiet:      []string{issueRow(classQuiet, "in_progress", "implementing", "", ""), markSeed(classQuiet, true, "idle", "implementer", "{}")},
			before:     `select issue from issue_releases order by issue`,
			after:      `select issue from issue_releases order by issue`,
			wantBefore: []string{classIssue, classQuiet}, wantAfter: []string{classQuiet},
		},
		"release.idle.uncommitted.start_added": {
			version: versionIdleReleaseRemoved,
			seed: func(issue, status string, _ int) []string {
				return []string{
					issueRow(issue, status, "implementing", "", ""),
					claimSeed(claimOf(issue), issue, "suspended", ", suspended_by", ", 'released'"),
					markSeed(issue, false, "idle", "implementer", "{"+claimOf(issue)+"}"),
				}
			},
			quiet: []string{issueRow(classQuiet, "in_progress", "implementing", "", ""),
				claimSeed(claimOf(classQuiet), classQuiet, "suspended", ", suspended_by", ", 'released'"),
				markSeed(classQuiet, true, "idle", "implementer", "{"+claimOf(classQuiet)+"}")},
			before:     `select count(*)::text from outbox where issue = '` + classIssue + `'`,
			after:      `select payload->>'op' from outbox where issue = '` + classIssue + `'`,
			wantBefore: []string{"0"}, wantAfter: []string{"start"},
		},
		"release.idle.uncommitted.rows_deleted": {
			version: versionIdleReleaseRemoved,
			seed: func(issue, status string, _ int) []string {
				return []string{
					issueRow(issue, status, "implementing", "", ""),
					outboxSeed("issue_release", issue, `{"op":"teardown"}`),
					fmt.Sprintf(`insert into issue_releases (project, issue, generation, boundary_row, started_row, role,
						first_row, last_row, kind, committed, wake_row, suspended)
						select '%s', '%s', 1, o.id, 0, 'implementer', o.id, o.id, 'idle', false, 0, '{}'
						from outbox o where o.issue = '%s'`, precheckProject, issue, issue),
				}
			},
			quiet:      []string{outboxSeed("issue_release", classQuiet, `{"op":"teardown"}`)},
			before:     `select issue from outbox order by issue`,
			after:      `select issue from outbox order by issue`,
			wantBefore: []string{classIssue, classQuiet}, wantAfter: []string{classQuiet},
		},
		"release.queued.role_stop": {
			version:    versionIdleReleaseRemoved,
			seed:       plain(outbox("supervise", `{"op":"release"}`)),
			quiet:      []string{outboxSeed("supervise", classQuiet, `{"op":"start"}`)},
			before:     `select issue from outbox order by issue`,
			after:      `select issue from outbox order by issue`,
			wantBefore: []string{classIssue, classQuiet}, wantAfter: []string{classQuiet},
		},
		"release.resume_mark": {
			version:    versionIdleReleaseRemoved,
			seed:       plain(outbox("supervise", `{"op":"start","releaseResume":true}`)),
			quiet:      []string{outboxSeed("supervise", classQuiet, `{"op":"start"}`)},
			before:     `select coalesce(payload->>'releaseResume', '-') from outbox where issue = '` + classIssue + `'`,
			after:      `select coalesce(payload->>'releaseResume', '-') from outbox where issue = '` + classIssue + `'`,
			wantBefore: []string{"true"}, wantAfter: []string{"-"},
		},
		"release.give_up": {
			version: versionIdleReleaseRemoved,
			seed: func(issue, status string, n int) []string {
				return []string{
					issueRow(issue, status, "implementing", "", ""),
					markSeed(issue, true, "idle", "implementer", "{}"),
					fmt.Sprintf(`insert into pod_release_give_ups (project, issue, issue_release_id, at)
						select '%s', '%s', m.id, now() from issue_releases m where m.issue = '%s'`,
						precheckProject, issue, issue),
				}
			},
			before:     `select (to_regclass('pod_release_give_ups') is null)::text`,
			after:      `select (to_regclass('pod_release_give_ups') is null)::text`,
			wantBefore: []string{"false"}, wantAfter: []string{"true"},
		},
		"wake.open": {
			version: versionIdleReleaseRemoved,
			seed: func(issue, status string, _ int) []string {
				return []string{issueRow(issue, status, "implementing", "", ""), resumeSeed(issue, "null", "")}
			},
			quiet:      []string{resumeSeed(classQuiet, "null", "now()")},
			before:     `select (to_regclass('pod_resumes') is null)::text`,
			after:      `select (to_regclass('pod_resumes') is null)::text`,
			wantBefore: []string{"false"}, wantAfter: []string{"true"},
		},
		"wake.backstop_armed": {
			version: versionIdleReleaseRemoved,
			seed: func(issue, status string, _ int) []string {
				return []string{issueRow(issue, status, "implementing", "", ""),
					`insert into pod_wake_backstops (project, issue, role, due_at) values ('` + precheckProject + `', '` + issue + `', 'implementer', now())`}
			},
			quiet: []string{`insert into pod_wake_backstops (project, issue, role, due_at, fired)
				values ('` + precheckProject + `', '` + classQuiet + `', 'implementer', now(), true)`},
			before:     `select (to_regclass('pod_wake_backstops') is null)::text`,
			after:      `select (to_regclass('pod_wake_backstops') is null)::text`,
			wantBefore: []string{"false"}, wantAfter: []string{"true"},
		},
		"wake.listener_report": {
			version: versionIdleReleaseRemoved, noIssue: true,
			seed: func(issue, status string, _ int) []string {
				return []string{issueRow(issue, status, "implementing", "", ""),
					`insert into listener_reports (project, ready_at) values ('` + precheckProject + `', now())`}
			},
			before:     `select (to_regclass('listener_reports') is null)::text`,
			after:      `select (to_regclass('listener_reports') is null)::text`,
			wantBefore: []string{"false"}, wantAfter: []string{"true"},
		},
		"claim.suspended.operator": {
			version: versionSuspensionRemoved, refuses: true,
			seed:       plain(claim("suspended", ", suspended_by", ", 'operator'")),
			quiet:      []string{claimSeed(claimOf(classQuiet), classQuiet, "queued", ", suspended_by", ", 'operator'")},
			before:     `select suspended_by from claims where issue = '` + classIssue + `'`,
			after:      `select suspended_by from claims where issue = '` + classIssue + `'`,
			wantBefore: []string{"operator"}, wantAfter: []string{"daemon"},
		},
		"claim.suspended.controller": {
			version: versionSuspensionRemoved, refuses: true,
			seed:       plain(claim("suspended", ", suspended_by", ", 'controller'")),
			quiet:      []string{claimSeed(claimOf(classQuiet), classQuiet, "queued", ", suspended_by", ", 'controller'")},
			before:     `select suspended_by from claims where issue = '` + classIssue + `'`,
			after:      `select suspended_by from claims where issue = '` + classIssue + `'`,
			wantBefore: []string{"controller"}, wantAfter: []string{"daemon"},
		},
		"release.unowned_operator_hold": {
			version: versionSuspensionRemoved,
			seed: func(issue, status string, _ int) []string {
				return []string{issueRow(issue, status, "implementing", "", ""),
					`insert into pod_holds (project, issue, reason, first_at, at)
						values ('` + precheckProject + `', '` + issue + `', 'unowned_operator_suspended', now(), now())`}
			},
			quiet: []string{`insert into pod_holds (project, issue, reason, first_at, at)
				values ('` + precheckProject + `', '` + classQuiet + `', 'unowned_no_claim', now(), now())`},
			before:     `select issue from pod_holds order by issue`,
			after:      `select issue from pod_holds order by issue`,
			wantBefore: []string{classIssue, classQuiet}, wantAfter: []string{classQuiet},
		},
		"wake.backstop_start": {
			version:    versionBackstopWakesRemoved,
			seed:       plain(outbox("supervise", `{"op":"start","wakeKind":"backstop"}`)),
			quiet:      []string{outboxSeed("supervise", classQuiet, `{"op":"start","wakeKind":"message"}`)},
			before:     `select issue from outbox order by issue`,
			after:      `select issue from outbox order by issue`,
			wantBefore: []string{classIssue, classQuiet}, wantAfter: []string{classQuiet},
		},
		"claim.suspended.project_release": {
			version:    versionClaimSuspensionRemoved,
			seed:       plain(claim("suspended", ", suspended_by", ", 'project_release'")),
			quiet:      []string{claimSeed(claimOf(classQuiet), classQuiet, "queued", ", suspended_by", ", 'project_release'")},
			before:     `select state from claims where issue = '` + classIssue + `'`,
			after:      `select state from claims where issue = '` + classIssue + `'`,
			wantBefore: []string{"suspended"}, wantAfter: []string{"queued"},
		},
		"claim.suspended.daemon": {
			version:    versionClaimSuspensionRemoved,
			seed:       plain(claim("suspended", ", suspended_by", ", 'daemon'")),
			quiet:      []string{claimSeed(claimOf(classQuiet), classQuiet, "queued", ", suspended_by", ", 'daemon'")},
			before:     `select state from claims where issue = '` + classIssue + `'`,
			after:      `select state from claims where issue = '` + classIssue + `'`,
			wantBefore: []string{"suspended"}, wantAfter: []string{"queued"},
		},
		"claim.suspended.exit": {
			version:    versionClaimSuspensionRemoved,
			seed:       plain(claim("suspended", ", suspended_by", ", 'exit'")),
			quiet:      []string{claimSeed(claimOf(classQuiet), classQuiet, "queued", ", suspended_by", ", 'exit'")},
			before:     `select state from claims where issue = '` + classIssue + `'`,
			after:      `select state from claims where issue = '` + classIssue + `'`,
			wantBefore: []string{"suspended"}, wantAfter: []string{"queued"},
		},
		"claim.suspended.no_source": {
			version:    versionClaimSuspensionRemoved,
			seed:       plain(claim("suspended", ", suspended_by", ", 'unknown'")),
			quiet:      []string{claimSeed(claimOf(classQuiet), classQuiet, "suspended", ", suspended_by", ", 'daemon'")},
			before:     `select state from claims where issue = '` + classIssue + `'`,
			after:      `select state from claims where issue = '` + classIssue + `'`,
			wantBefore: []string{"suspended"}, wantAfter: []string{"queued"},
		},
		"claim.suspended.locator": {
			version:    versionClaimSuspensionRemoved,
			seed:       plain(claim("suspended", ", suspended_by, locator", `, 'daemon', '{"pod":"pod-1"}'::jsonb`)),
			quiet:      []string{claimSeed(claimOf(classQuiet), classQuiet, "suspended", ", suspended_by", ", 'daemon'")},
			before:     `select coalesce(locator->>'pod', '-') from claims where issue = '` + classIssue + `'`,
			after:      `select coalesce(locator->>'pod', '-') from claims where issue = '` + classIssue + `'`,
			wantBefore: []string{"pod-1"}, wantAfter: []string{"-"},
		},
		"claim.suspended.step_suspended": {
			version: versionClaimSuspensionRemoved,
			seed:    plain(claim("queued", ", suspended_by, step_suspended", ", 'daemon', true")),
			quiet:   []string{claimSeed(claimOf(classQuiet), classQuiet, "queued", ", step_suspended", ", false")},
			before: `select count(*)::text from information_schema.columns
				where table_name = 'claims' and column_name = 'step_suspended'`,
			after: `select count(*)::text from information_schema.columns
				where table_name = 'claims' and column_name = 'step_suspended'`,
			wantBefore: []string{"1"}, wantAfter: []string{"0"},
		},
		"wake.exit_start": {
			version:    versionClaimSuspensionRemoved,
			seed:       plain(outbox("supervise", `{"op":"start","exitWake":true}`)),
			quiet:      []string{outboxSeed("supervise", classQuiet, `{"op":"start"}`)},
			before:     `select coalesce(payload->>'exitWake', '-') from outbox where issue = '` + classIssue + `'`,
			after:      `select coalesce(payload->>'exitWake', '-') from outbox where issue = '` + classIssue + `'`,
			wantBefore: []string{"true"}, wantAfter: []string{"-"},
		},
		"stop.queued_suspend": {
			version:    versionClaimSuspensionRemoved,
			seed:       plain(outbox("supervise", `{"op":"suspend"}`)),
			quiet:      []string{outboxSeed("supervise", classQuiet, `{"op":"start"}`)},
			before:     `select payload->>'op' from outbox where issue = '` + classIssue + `'`,
			after:      `select payload->>'op' from outbox where issue = '` + classIssue + `'`,
			wantBefore: []string{"suspend"}, wantAfter: []string{"end_session"},
		},
		"pause.open": {
			version: versionPauseStopsOfTheController, noIssue: true,
			seed: func(issue, status string, n int) []string {
				return []string{issueRow(issue, status, "implementing", "", ""),
					fmt.Sprintf(`insert into project_pauses (id, project, began_at, by_kind, reason)
						values (%d, '%s', now(), 'operator', 'a fixture pause')`, n+1, precheckProject)}
			},
			before:     `select count(*)::text from project_pauses where ended_at is null`,
			after:      `select count(*)::text from project_pauses where ended_at is null`,
			wantBefore: []string{"1"}, wantAfter: []string{"1"},
		},
		"pause.owed_stop": {
			version: versionPauseStopsOfTheController,
			seed: func(issue, status string, n int) []string {
				return append([]string{issueRow(issue, status, "implementing", "", "")}, pauseSeed(n+1, issue)...)
			},
			before: `select position('role = ''controller''' in pg_get_constraintdef(oid))::text
				from pg_constraint where conname = 'project_pause_stops_issue_check'`,
			after: `select (position('role = ''controller''' in pg_get_constraintdef(oid)) > 0)::text
				from pg_constraint where conname = 'project_pause_stops_issue_check'`,
			wantBefore: []string{"0"}, wantAfter: []string{"true"},
		},
		"claim.retired.stop_marked": {
			version: versionStopRuleMarksRemoved, refuses: true,
			seed:  plain(claim("retired", ", retired_at_write_mark", ", 1000000000")),
			quiet: []string{claimSeed(claimOf(classQuiet), classQuiet, "retired", ", retired_at_write_mark", ", 0")},
			before: `select count(*)::text from information_schema.columns
				where table_name = 'claims' and column_name = 'retired_at_write_mark'`,
			after: `select count(*)::text from information_schema.columns
				where table_name = 'claims' and column_name = 'retired_at_write_mark'`,
			wantBefore: []string{"1"}, wantAfter: []string{"0"},
		},
		"claim.retired.start_outlived": {
			version: versionStopRuleMarksRemoved, refuses: true,
			seed: func(issue, status string, _ int) []string {
				return []string{
					issueRow(issue, status, "implementing", "", ""),
					outboxSeed("supervise", issue, `{"op":"start","role":"implementer"}`),
					claimSeed(claimOf(issue), issue, "retired", ", retired_at_write_mark", ", 1000000000"),
				}
			},
			quiet: []string{outboxSeed("supervise", classQuiet, `{"op":"start","role":"implementer"}`),
				claimSeed(claimOf(classQuiet), classQuiet, "retired", ", retired_at_write_mark", ", 1")},
			before: `select count(*)::text from information_schema.columns
				where table_name = 'outbox' and column_name = 'write_mark'`,
			after: `select count(*)::text from information_schema.columns
				where table_name = 'outbox' and column_name = 'write_mark'`,
			wantBefore: []string{"1"}, wantAfter: []string{"0"},
		},
		"claim.retired.unmarked": {
			version:    versionClaimsOver,
			seed:       plain(claim("retired", ", retired_at_write_mark", ", 0")),
			quiet:      []string{claimSeed(claimOf(classQuiet), classQuiet, "queued", ", retired_at_write_mark", ", 0")},
			before:     `select state from claims where issue = '` + classIssue + `'`,
			after:      `select state from claims where issue = '` + classIssue + `'`,
			wantBefore: []string{"retired"}, wantAfter: []string{"queued"},
		},
		"claim.launch_uncertain": {
			version:    versionClaimsOver,
			seed:       plain(claim("launch_uncertain", "", "")),
			quiet:      []string{claimSeed(claimOf(classQuiet), classQuiet, "queued", "", "")},
			before:     `select state from claims where issue = '` + classIssue + `'`,
			after:      `select state from claims where issue = '` + classIssue + `'`,
			wantBefore: []string{"launch_uncertain"}, wantAfter: []string{"launching"},
		},
		"claim.suspended.kept_phase_task": {
			version: versionClaimsEndKeptTask, refuses: true,
			seed: func(issue, status string, _ int) []string {
				return []string{
					issueRow(issue, status, "implementing", "", ""),
					claimSeed(claimOf(issue), issue, "suspended", ", suspended_by", ", 'operator'"),
					fmt.Sprintf(`insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, phase)
						values ('%s', 'delivery-%s', 'a', now(), 'implementing')`, claimOf(issue), issue),
				}
			},
			quiet: []string{claimSeed(claimOf(classQuiet), classQuiet, "suspended", ", suspended_by", ", 'operator'"),
				fmt.Sprintf(`insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, phase)
					values ('%s', 'delivery-quiet', 'a', now(), '')`, claimOf(classQuiet))},
			before: `select count(*)::text from information_schema.columns
				where table_name = 'claims' and column_name = 'end_kept_task'`,
			after:      `select end_kept_task::text from claims where issue = '` + classIssue + `'`,
			wantBefore: []string{"0"}, wantAfter: []string{"false"},
		},
		"notice.controller_provider_errors": {
			version:    versionControllerNoticesDropped,
			seed:       plain(outbox("controller_notice", `{"kind":"provider-errors"}`)),
			quiet:      []string{outboxSeed("controller_notice", classQuiet, `{"kind":"something-else"}`)},
			before:     `select issue from outbox order by issue`,
			after:      `select issue from outbox order by issue`,
			wantBefore: []string{classIssue, classQuiet}, wantAfter: []string{classQuiet},
		},
		"release.idle.committed": {
			version: versionUnownedReleaseRemoved,
			seed: func(issue, status string, _ int) []string {
				return []string{issueRow(issue, status, "implementing", "", ""), markSeed(issue, true, "idle", "implementer", "{}")}
			},
			before:     `select issue from issue_releases order by issue`,
			after:      `select (to_regclass('issue_releases') is null)::text`,
			wantBefore: []string{classIssue}, wantAfter: []string{"true"},
		},
		"release.idle.recorded": {
			version: versionUnownedReleaseRemoved,
			seed: func(issue, status string, _ int) []string {
				return []string{
					issueRow(issue, status, "implementing", "", ""),
					markSeed(issue, true, "idle", "implementer", "{}"),
					fmt.Sprintf(`insert into pod_releases (project, issue, at, issue_release_id)
						select '%s', '%s', now(), m.id from issue_releases m where m.issue = '%s'`,
						precheckProject, issue, issue),
				}
			},
			before:     `select issue from pod_releases order by issue`,
			after:      `select (to_regclass('pod_releases') is null)::text`,
			wantBefore: []string{classIssue}, wantAfter: []string{"true"},
		},
		"release.unowned": {
			version: versionUnownedReleaseRemoved,
			seed: func(issue, status string, _ int) []string {
				return []string{issueRow(issue, status, "implementing", "", ""), markSeed(issue, false, "unowned", "", "{}")}
			},
			before:     `select kind from issue_releases order by issue`,
			after:      `select (to_regclass('issue_releases') is null)::text`,
			wantBefore: []string{"unowned"}, wantAfter: []string{"true"},
		},
		"release.queued.teardown": {
			version:    versionUnownedReleaseRemoved,
			seed:       plain(outbox("issue_release", `{"op":"teardown"}`)),
			quiet:      []string{outboxSeed("supervise", classQuiet, `{"op":"start"}`)},
			before:     `select issue from outbox order by issue`,
			after:      `select issue from outbox order by issue`,
			wantBefore: []string{classIssue, classQuiet}, wantAfter: []string{classQuiet},
		},
		"release.queued.workspace_check": {
			version:    versionUnownedReleaseRemoved,
			seed:       plain(outbox("issue_bundle", `{}`)),
			quiet:      []string{outboxSeed("issue_bundle", classQuiet, `{"close":true}`)},
			before:     `select issue from outbox order by issue`,
			after:      `select issue from outbox order by issue`,
			wantBefore: []string{classIssue, classQuiet}, wantAfter: []string{classQuiet},
		},
		"release.history": {
			version: versionUnownedReleaseRemoved,
			seed: func(issue, status string, _ int) []string {
				return []string{
					issueRow(issue, status, "implementing", "", ""),
					markSeed(issue, true, "idle", "implementer", "{}"),
					fmt.Sprintf(`insert into pod_releases (project, issue, at, issue_release_id)
						select '%s', '%s', now(), m.id from issue_releases m where m.issue = '%s'`,
						precheckProject, issue, issue),
				}
			},
			before:     `select issue from pod_releases order by issue`,
			after:      `select (to_regclass('pod_releases') is null)::text`,
			wantBefore: []string{classIssue}, wantAfter: []string{"true"},
		},
		"release.session_snapshot": {
			version: versionUnownedReleaseRemoved,
			seed: func(issue, status string, _ int) []string {
				return []string{
					issueRow(issue, status, "implementing", "", ""),
					markSeed(issue, true, "idle", "implementer", "{}"),
					fmt.Sprintf(`insert into issue_release_worker_sessions (issue_release_id, claim, role, session)
						select m.id, '%s', 'implementer', 'ses-%s' from issue_releases m where m.issue = '%s'`,
						claimOf(issue), issue, issue),
				}
			},
			before:     `select (to_regclass('issue_release_worker_sessions') is null)::text`,
			after:      `select (to_regclass('issue_release_worker_sessions') is null)::text`,
			wantBefore: []string{"false"}, wantAfter: []string{"true"},
		},
	}
}

func taskSeed(issue, task, state, wait, kind string) []string {
	since := "null"
	if wait != "" {
		since = "'2026-12-20T07:00:00Z'"
	}
	return []string{
		fmt.Sprintf(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ('%s', 1, 1, 'owner', 'plan-%s', '%s', '2026-12-20T06:00:00Z')`,
			issue, strings.ToLower(issue), claimOf(issue)),
		fmt.Sprintf(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind,
			position, step_wait, step_wait_since, needs)
			values ('%s', 1, '%s', 1, 'Make the change.', '%s', '%s', 0, '%s', %s, '{}')`,
			issue, task, state, kind, wait, since),
	}
}

func resumeSeed(issue, pause, closed string) string {
	if closed == "" {
		closed = "null"
	}
	return fmt.Sprintf(`insert into pod_resumes (release_id, project, issue, role, claim, kind, at, clock_at, pause_id, closed_at)
		values (0, '%s', '%s', 'implementer', '%s', 'delivery', now(), now(), %s, %s)`,
		precheckProject, issue, claimOf(issue), pause, closed)
}

const ofThisConversion = `conversion_id = (select u.conversion_id from upgrade_cutover u where u.state = 'converted')`

type convertedRecord struct {
	named string
	rows  string
	want  []string
}

func conversionRecordsOfRefusingClasses() map[string][]convertedRecord {
	heldClaim := func(class, reason string) []convertedRecord {
		return []convertedRecord{{
			named: "the hold of the stopped claim",
			rows: `select class || ' ' || token || ' ' || issue || ' ' || role || ' ' || quote_literal(reason)
				from claim_holds where ` + ofThisConversion + ` and issue = '` + classIssue + `' order by token`,
			want: []string{class + " " + claimOf(classIssue) + " " + classIssue + " implementer " + reason},
		}}
	}
	return map[string][]convertedRecord{
		"hold.person": {{
			named: "the person hold of the issue a person held",
			rows: `select issue || ' ' || generation::text || ' plan ' || plan_version::text || ' ' ||
				quote_literal(task) || ' ' || quote_literal(hold_reason)
				from person_holds where ` + ofThisConversion + ` and issue = '` + classIssue + `' order by task`,
			want: []string{classIssue + " 1 plan 0 '' ''"},
		}},
		"claim.suspended.operator":   heldClaim("operator", "''"),
		"claim.suspended.controller": heldClaim("controller", "''"),
		"claim.retired.stop_marked":  heldClaim("operator", "'an operator''s stop retired this claim before the upgrade'"),
		"claim.retired.start_outlived": {{
			named: "the start the stop outlived, archived",
			rows: `select relation || ' ' || reason || ' ' || (row_image->'payload'->>'op')
				from upgrade_archived_rows where ` + ofThisConversion + ` and relation = 'outbox'
					and row_image->>'issue' = '` + classIssue + `' order by row_key`,
			want: []string{"outbox superseded start"},
		}, {
			named: "the queued rows of its issue",
			rows:  `select kind from outbox where issue = '` + classIssue + `' order by id`,
			want:  nil,
		}},
		"claim.suspended.kept_phase_task": {{
			named: "the claim whose phase task the conversion keeps",
			rows: `select token || ' ' || state || ' ' || end_kept_task::text from claims
				where issue = '` + classIssue + `' order by token`,
			want: []string{claimOf(classIssue) + " queued true"},
		}},
	}
}

// A class that refuses the cold upgrade path refuses it on a store this build does not convert,
// and on a store it converts the precheck reports the same rows instead. There the conversion
// keeps the stop: the hold, the archived start or the kept phase task stands in the repaired
// schema. Its control is to drop that class's restore from conversionRepairSteps, which leaves
// the record empty.
func TestARefusingClassStopsTheColdUpgradeAndTheConversionKeepsItsStop(t *testing.T) {
	t.Parallel()
	kept := conversionRecordsOfRefusingClasses()
	for name, tc := range upgradeClassCases() {
		if !tc.refuses {
			continue
		}
		records, named := kept[name]
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if !named {
				t.Fatalf("the class %s names no record of its stop; each refusing class leaves one the conversion keeps", name)
			}
			seed := append(tc.seed(classIssue, "in_progress", 0), tc.quiet...)

			cold := classStore(t)
			execAll(t, cold, seed...)
			refused := precheckRead(t, cold, precheckProject)
			findings := findingsOfClass(refused, tc.version, name)
			if refused.Status != UpgradeRefused || len(findings) != 1 {
				t.Fatalf("on a store this build does not convert the precheck over %s is %q with the findings %+v; "+
					"want it refused on one finding of the class", name, refused.Status, findings)
			}

			st, dsn := sOldStore(t)
			recordBoot(t, st, precheckProject)
			execAll(t, st, seed...)
			lifted := precheckRead(t, st, precheckProject)
			if check := checkStatus(t, lifted, CheckSuspensionPreservation); check.Status != UpgradeClean {
				t.Fatalf("on a store this build converts the preservation check over %s is %q with the findings %+v; want %q",
					name, check.Status, lifted.Findings, UpgradeClean)
			}
			notes := notesOfClass(lifted, tc.version, name)
			if len(notes) != 2 || notes[0].OutOfWorkflow || !notes[1].OutOfWorkflow {
				t.Fatalf("the converting store reports %+v for %s; want its in-workflow note and then its out-of-workflow note",
					notes, name)
			}
			if notes[0].Rows != findings[0].Rows || !slices.Equal(notes[0].Issues, findings[0].Issues) {
				t.Fatalf("the converting store reports %d rows over %v for %s; want the %d rows over %v the other store refuses",
					notes[0].Rows, notes[0].Issues, name, findings[0].Rows, findings[0].Issues)
			}

			booted := bootingStore(t, dsn, precheckProject)
			applied, err := booted.MigrateForBoot(testwait.Context(t), precheckProject)
			if err != nil || applied == 0 {
				t.Fatalf("the boot's conversion of the store holding a row of %s applied %d, %v; want every pending migration",
					name, applied, err)
			}
			for _, record := range records {
				if got := rowsAsText(t, st, record.rows); !slices.Equal(got, record.want) {
					t.Fatalf("after the conversion of a store holding a row of %s, %s reads %q; want %q",
						name, record.named, got, record.want)
				}
			}
		})
	}
}
