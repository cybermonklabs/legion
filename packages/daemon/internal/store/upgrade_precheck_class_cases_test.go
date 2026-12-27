package store

import (
	"fmt"
	"strings"
)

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
			version: versionObsoleteHolds, outRows: 3,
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
				return append(append([]string{issueRow(issue, status, "implementing", "", "")},
					taskSeed(issue, "a", "running", "join", "merge")...),
					outboxSeed("issue_branch", issue, `{"generation":1}`))
			},
			quiet: append([]string{issueRow(classQuiet, "in_progress", "implementing", "", "")},
				taskSeed(classQuiet, "a", "running", "agent", "merge")...),
			before:     joinWaitReadback,
			after:      joinWaitReadback,
			wantBefore: []string{"running join + 1"}, wantAfter: []string{"running join + 0"},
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
			version:    versionSuspensionRemoved,
			seed:       plain(claim("suspended", ", suspended_by", ", 'operator'")),
			quiet:      []string{claimSeed(claimOf(classQuiet), classQuiet, "queued", ", suspended_by", ", 'operator'")},
			before:     `select suspended_by from claims where issue = '` + classIssue + `'`,
			after:      `select suspended_by from claims where issue = '` + classIssue + `'`,
			wantBefore: []string{"operator"}, wantAfter: []string{"daemon"},
		},
		"claim.suspended.controller": {
			version:    versionSuspensionRemoved,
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
			read:       pauseReadback(`select count(*)::text from project_pauses where ended_at is null`),
			wantBefore: []string{"1", "controller refused", "implementer refused"},
			wantAfter:  []string{"1", "controller admitted", "implementer refused"},
		},
		"pause.owed_stop": {
			version: versionPauseStopsOfTheController,
			seed: func(issue, status string, n int) []string {
				return append([]string{issueRow(issue, status, "implementing", "", "")}, pauseSeed(n+1, issue)...)
			},
			read:       pauseReadback(`select count(*)::text from project_pause_stops where issue = '` + classIssue + `'`),
			wantBefore: []string{"1", "controller refused", "implementer refused"},
			wantAfter:  []string{"1", "controller admitted", "implementer refused"},
		},
		"claim.retired.stop_marked": {
			version: versionStopRuleMarksRemoved,
			seed:    plain(claim("retired", ", retired_at_write_mark", ", 1000000000")),
			quiet:   []string{claimSeed(claimOf(classQuiet), classQuiet, "retired", ", retired_at_write_mark", ", 0")},
			before: `select count(*)::text from information_schema.columns
				where table_name = 'claims' and column_name = 'retired_at_write_mark'`,
			after: `select count(*)::text from information_schema.columns
				where table_name = 'claims' and column_name = 'retired_at_write_mark'`,
			wantBefore: []string{"1"}, wantAfter: []string{"0"},
		},
		"claim.retired.start_outlived": {
			version: versionStopRuleMarksRemoved,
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
		"claim.suspended.kept_phase_task of a release's stop": {
			version: versionIdleReleaseRemoved, class: "claim.suspended.kept_phase_task",
			seed:       keptPhaseTask("released"),
			quiet:      keptPhaseTask("operator")(classQuiet, "in_progress", 0),
			before:     keptPhaseTaskReadback,
			after:      keptPhaseTaskReadback,
			wantBefore: []string{"suspended released"}, wantAfter: []string{"suspended daemon"},
		},
		"claim.suspended.kept_phase_task of an operator's stop": {
			version: versionSuspensionRemoved, class: "claim.suspended.kept_phase_task",
			seed:       keptPhaseTask("operator"),
			quiet:      keptPhaseTask("released")(classQuiet, "in_progress", 0),
			before:     keptPhaseTaskReadback,
			after:      keptPhaseTaskReadback,
			wantBefore: []string{"suspended operator"}, wantAfter: []string{"suspended daemon"},
		},
		"claim.suspended.kept_phase_task": {
			version:    versionClaimSuspensionRemoved,
			seed:       keptPhaseTask("project_release"),
			quiet:      keptPhaseTask("operator")(classQuiet, "in_progress", 0),
			before:     keptPhaseTaskReadback,
			after:      keptPhaseTaskReadback,
			wantBefore: []string{"suspended project_release"}, wantAfter: []string{"queued -"},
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
		"release.queued.teardown of an uncommitted idle release": {
			version: versionIdleReleaseRemoved, class: "release.queued.teardown",
			seed: func(issue, status string, _ int) []string {
				return []string{issueRow(issue, status, "implementing", "", ""),
					outboxSeed("issue_release", issue, `{"op":"teardown"}`), releaseOverOutbox(issue, false)}
			},
			quiet:      []string{outboxSeed("issue_release", classQuiet, `{"op":"teardown"}`), releaseOverOutbox(classQuiet, true)},
			before:     `select issue from outbox where kind = 'issue_release' order by issue`,
			after:      `select issue from outbox where kind = 'issue_release' order by issue`,
			wantBefore: []string{classIssue, classQuiet}, wantAfter: []string{classQuiet},
		},
		"release.queued.workspace_check of an uncommitted idle release": {
			version: versionIdleReleaseRemoved, class: "release.queued.workspace_check",
			seed: func(issue, status string, _ int) []string {
				return []string{issueRow(issue, status, "implementing", "", ""),
					outboxSeed("issue_bundle", issue, `{}`), releaseOverOutbox(issue, false)}
			},
			quiet:      []string{outboxSeed("issue_bundle", classQuiet, `{}`), releaseOverOutbox(classQuiet, true)},
			before:     `select issue from outbox where kind = 'issue_bundle' order by issue`,
			after:      `select issue from outbox where kind = 'issue_bundle' order by issue`,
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
				return append([]string{issueRow(issue, status, "implementing", "", "")}, sessionSeed(issue, true)...)
			},
			quiet:      append([]string{issueRow(classQuiet, "in_progress", "implementing", "", "")}, sessionSeed(classQuiet, false)...),
			before:     sessionsReadback,
			after:      `select (to_regclass('issue_release_worker_sessions') is null)::text`,
			wantBefore: []string{classIssue}, wantAfter: []string{"true"},
		},
		"release.session_snapshot of an uncommitted idle release": {
			version: versionIdleReleaseRemoved, class: "release.session_snapshot",
			seed: func(issue, status string, _ int) []string {
				return append([]string{issueRow(issue, status, "implementing", "", "")}, sessionSeed(issue, false)...)
			},
			quiet:      append([]string{issueRow(classQuiet, "in_progress", "implementing", "", "")}, sessionSeed(classQuiet, true)...),
			before:     sessionsReadback,
			after:      sessionsReadback,
			wantBefore: []string{classIssue, classQuiet}, wantAfter: []string{classQuiet},
		},
	}
}

const sessionsReadback = `select m.issue from issue_release_worker_sessions w
	join issue_releases m on m.id = w.issue_release_id order by m.issue`

func sessionSeed(issue string, committed bool) []string {
	return []string{
		markSeed(issue, committed, "idle", "implementer", "{}"),
		fmt.Sprintf(`insert into issue_release_worker_sessions (issue_release_id, claim, role, session)
			select m.id, '%s', 'implementer', 'ses-%s' from issue_releases m where m.issue = '%s'`,
			claimOf(issue), issue, issue),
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

func releaseOverOutbox(issue string, committed bool) string {
	return fmt.Sprintf(`insert into issue_releases (project, issue, generation, boundary_row, started_row, role,
		first_row, last_row, kind, committed, wake_row, suspended)
		select '%s', '%s', 1, min(o.id), 0, 'implementer', min(o.id), max(o.id), 'idle', %t, 0, '{}'
		from outbox o where o.issue = '%s'`, precheckProject, issue, committed, issue)
}

func keptPhaseTask(stoppedBy string) func(issue, status string, _ int) []string {
	return func(issue, status string, _ int) []string {
		return []string{
			issueRow(issue, status, "implementing", "", ""),
			claimSeed(claimOf(issue), issue, "suspended", ", suspended_by", ", '"+stoppedBy+"'"),
			fmt.Sprintf(`insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, phase)
				values ('%s', 'delivery-%s', 'a', now(), 'implementing')`, claimOf(issue), issue),
		}
	}
}

const keptPhaseTaskReadback = `select c.state || ' ' || coalesce(to_jsonb(c)->>'suspended_by', '-') from claims c
	where c.issue = '` + classIssue + `'`
