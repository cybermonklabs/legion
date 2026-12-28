package store

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

const stopMarkedClass = "claim.retired.stop_marked"

// stopMarkedClaim is a retired claim of role on issue that carries the write mark of its stop, as
// claimSeed writes one, with the token the daemon gives the issue's own claim of that role.
func stopMarkedClaim(issue, role string) (token, row string) {
	token = "legion-proof-" + strings.ToLower(issue) + "-" + role
	return token, fmt.Sprintf(`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak, retired_at_write_mark)
		values ('%s', 'proof', '%s', '%s', '%s', 1, 'ses-%s', '', 'retired', 0, 0, 0, 0, 1000000000)`,
		token, issue, issue, role, token)
}

// planOf gives issue a plan at its generation 1 and no task, so no step of it runs.
func planOf(issue string) string {
	return fmt.Sprintf(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('%s', 1, 1, 'owner', 'plan-%s', '%s', '2026-12-20T06:00:00Z')`, issue, strings.ToLower(issue), claimOf(issue))
}

// runningStep gives issue's plan task "a" running at its step 1, an implementer's step.
func runningStep(issue string) []string {
	return []string{
		planOf(issue),
		fmt.Sprintf(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind,
			position, step_wait, needs)
			values ('%s', 1, 'a', 1, 'Make the change.', 'running', 'step', 1, '', '{}')`, issue),
		fmt.Sprintf(`insert into plan_steps (issue, generation, task, position, role, type)
			values ('%s', 1, 'a', 1, 'implementer', 'implementation')`, issue),
	}
}

// openRunWithEntry is an open run of issue's step 1 of task "a" at generation 1, run by token,
// that raised entry 1.
func openRunWithEntry(issue, token string) string {
	return fmt.Sprintf(`insert into step_starts (issue, generation, task, kind, place, starts, claim, run, entry, role, branch)
		values ('%s', 1, 'a', 'step', 1, 1, '%s', 'open', 1, 'implementer', '')`, issue, token)
}

type stopMarkedRow struct {
	Token  string `json:"token"`
	Issue  string `json:"issue"`
	Role   string `json:"role"`
	Reason string `json:"reason"`
}

type stopMarkedEntry struct {
	Migration     int64           `json:"migration"`
	Condition     string          `json:"condition"`
	Rows          int64           `json:"rows"`
	Issues        []string        `json:"issues"`
	OutOfWorkflow bool            `json:"out_of_workflow"`
	Claims        []stopMarkedRow `json:"claims"`
}

// stopMarkedPrinted reads the class's findings and reported notes back from the JSON the precheck
// prints, so each row's reason is checked where the operator reads it.
func stopMarkedPrinted(t *testing.T, precheck UpgradePrecheck) (findings, notes []stopMarkedEntry) {
	t.Helper()
	printed, err := json.Marshal(precheck)
	if err != nil {
		t.Fatalf("print the precheck: %v", err)
	}
	var read struct {
		Status   string            `json:"status"`
		Findings []stopMarkedEntry `json:"findings"`
		Reported []stopMarkedEntry `json:"reported"`
	}
	if err := json.Unmarshal(printed, &read); err != nil {
		t.Fatalf("read the printed precheck %s: %v", printed, err)
	}
	for _, finding := range read.Findings {
		if finding.Migration == versionStopRuleMarksRemoved && finding.Condition == stopMarkedClass {
			findings = append(findings, finding)
		}
	}
	for _, note := range read.Reported {
		if note.Migration == versionStopRuleMarksRemoved && note.Condition == stopMarkedClass {
			notes = append(notes, note)
		}
	}
	return findings, notes
}

func sameRows(got []stopMarkedRow, want stopMarkedRow) bool {
	return len(got) == 1 && got[0] == want
}

// A retired claim that carries the write mark of its stop refuses the upgrade only where a path of
// the target build starts the queued claim the upgrade makes of it with no new start written: boot
// and project resume at its issue's open step (R1), admission's owed entry (R2), or a message to its
// tree's root architect (R3). Every other such claim is reported with its reason: in the workflow
// with none of those paths (S2), or out of the workflow (S1). Each row's reason is printed.
func TestAStopMarkedClaimRefusesOnlyWhereTheTargetStartsItAgain(t *testing.T) {
	t.Parallel()
	type situation struct {
		issue, status, role string
		rows                func(issue, token string) []string
		columns, values     string
		reason              string
		refuses, out        bool
	}
	for name, tc := range map[string]situation{
		"R1 its issue's open step is its own": {
			issue: classIssue, status: "in_progress", role: "implementer", reason: "R1", refuses: true,
			rows: func(issue, _ string) []string { return runningStep(issue) },
		},
		"R2 an open run of its issue owes it an entry": {
			issue: classIssue, status: "in_progress", role: "implementer", reason: "R2", refuses: true,
			columns: ", handed_over", values: ", true",
			rows: func(issue, token string) []string { return []string{planOf(issue), openRunWithEntry(issue, token)} },
		},
		"R3 it is its root's architect with a session": {
			issue: classIssue, status: "in_progress", role: "architect", reason: "R3", refuses: true,
			rows: func(issue, _ string) []string { return []string{planOf(issue)} },
		},
		"S2 no path of the target starts it": {
			issue: classIssue, status: "in_progress", role: "implementer", reason: "S2",
			rows: func(issue, _ string) []string { return []string{planOf(issue)} },
		},
		"S1 its issue is out of the workflow": {
			issue: classIssue, status: "done", role: "implementer", reason: "S1", out: true,
			rows: func(issue, _ string) []string { return runningStep(issue) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := classStore(t)
			token, claimRow := stopMarkedClaim(tc.issue, tc.role)
			seed := []string{issueRow(tc.issue, tc.status, "implementing", tc.columns, tc.values)}
			seed = append(seed, tc.rows(tc.issue, token)...)
			execAll(t, st, append(seed, claimRow)...)

			precheck := precheckRead(t, st, precheckProject)
			findings, notes := stopMarkedPrinted(t, precheck)
			want := stopMarkedRow{Token: token, Issue: tc.issue, Role: tc.role, Reason: tc.reason}
			if tc.refuses {
				if precheck.Status != UpgradeRefused {
					t.Fatalf("the precheck over a %s claim is %q; want %q", tc.reason, precheck.Status, UpgradeRefused)
				}
				if len(findings) != 1 || findings[0].Rows != 1 || len(findings[0].Issues) != 1 ||
					findings[0].Issues[0] != tc.issue || !sameRows(findings[0].Claims, want) {
					t.Fatalf("%s refuses with %+v; want one finding of 1 row over %s naming %+v", stopMarkedClass, findings, tc.issue, want)
				}
				for _, note := range notes {
					if len(note.Claims) != 0 {
						t.Fatalf("%s also reports %+v; want the refused claim in its finding alone", stopMarkedClass, note)
					}
				}
				return
			}
			if precheck.Status == UpgradeRefused || len(findings) != 0 {
				t.Fatalf("a %s claim refuses the upgrade (%q, %+v); want it reported only", tc.reason, precheck.Status, findings)
			}
			var reported []stopMarkedEntry
			for _, note := range notes {
				if note.Rows > 0 {
					reported = append(reported, note)
				}
			}
			if len(reported) != 1 || reported[0].OutOfWorkflow != tc.out || reported[0].Rows != 1 ||
				len(reported[0].Issues) != 1 || reported[0].Issues[0] != tc.issue || !sameRows(reported[0].Claims, want) {
				t.Fatalf("%s reports %+v; want one note, out of the workflow %t, of 1 row over %s naming %+v",
					stopMarkedClass, notes, tc.out, tc.issue, want)
			}
		})
	}
}
