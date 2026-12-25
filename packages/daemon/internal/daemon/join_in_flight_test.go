package daemon

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

var joinMigrations = []string{"_plan_step_together.up.sql", "_join_reports.up.sql", "_task_attestations.up.sql",
	"_submitted_reviews.up.sql", "_phase_handoff_report.up.sql", "_no_round_count.up.sql",
	"_attestation_block_identity.up.sql", "_tree_fence.up.sql", "_shared_return_reports_fence.up.sql",
	"_blocker_merge_reads.up.sql", "_worker_events_fence.up.sql", "_flow_runs.up.sql"}

type oldDefaultStepsRig struct {
	*inFlightRig
	later walkIssue
}

func (r *stepRecordsRig) testerBeforeReviewer() error {
	r.t.Helper()
	if got := string(r.d.state().Issues[r.key].Phase); got != string(phase.Testing) {
		return fmt.Errorf("%s stands in %s, want testing, where its tester works", r.key, got)
	}
	var entry int64
	if err := r.st.Pool().QueryRow(context.Background(), `select coalesce(max(entry), 0) from phases where issue = $1 and role = 'reviewer'`,
		r.key).Scan(&entry); err != nil {
		return fmt.Errorf("read the entry of %s's reviewer: %w", r.key, err)
	}
	var reviewerStarts int64
	var tester string
	if err := r.st.Pool().QueryRow(context.Background(), `select coalesce(max(starts) filter (where place = 4), 0),
		coalesce(max(starts || ' ' || run) filter (where place = 3), '')
		from step_starts where issue = $1 and task = 'default' and kind = 'step' and place in (3, 4)`,
		r.key).Scan(&reviewerStarts, &tester); err != nil {
		return fmt.Errorf("read the starts of %s's tester and reviewer: %w", r.key, err)
	}
	wantTester := "1 " + string(record.RunOpen)
	if entry != 0 || reviewerStarts != 0 || tester != wantTester {
		return fmt.Errorf("%s's reviewer started at the implementer's pass, while its tester works: its phases row stands at entry %d, its step at place 4 counts %d starts, and the tester's step at place 3 reads %q; want no entry, no start at place 4, and an open run at place 3, %q",
			r.key, entry, reviewerStarts, tester, wantTester)
	}
	return nil
}

func (r *inFlightRig) seedOldDefaultSteps(issue *inFlightIssue) {
	r.t.Helper()
	key := issue.key
	place := map[phase.Phase]int{phase.Implementing: 2, phase.Testing: 3}[issue.stands]
	if place == 0 {
		r.t.Fatalf("%s stands in %s, and the release before's default steps are seeded for an issue in implementing or in testing", key, issue.stands)
	}
	r.exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ($1, 1, 0, 'default', '', '', now() - interval '4 hours')`, key)
	r.exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, steps_by_default, state, running_kind, position, pass, branch)
		values ($1, 1, 'default', 0, 'The project''s default steps.', true, 'running', 'step', $2, 0, $3)`, key, place, claim.IssueBranch(key))
	r.exec(`insert into plan_branches (issue, generation, branch, one_task) values ($1, 1, $2, true)`, key, claim.IssueBranch(key))
	r.exec(`insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent) values
		($1, 1, 'default', 1, 'planner', 'planning', '', 'planner'),
		($1, 1, 'default', 2, 'implementer', 'implementation', '', 'implementer'),
		($1, 1, 'default', 3, 'tester', 'testing', '', 'tester'),
		($1, 1, 'default', 4, 'reviewer', 'review', '', 'reviewer'),
		($1, 1, 'default', 5, 'acceptance', 'review', 'owner', '')`, key)
	r.exec(`update phases set step_task = 'default', step_place = case role when 'implementer' then 2 else 3 end where issue = $1`, key)
	r.exec(`update claims set plugin_contract = $2 where issue = $1`, key, api.OwnerPlanContract)
	r.exec(`insert into run_retros (issue, generation, tree, started_at, retro_beside_merge)
		values ($1, 1, $1, now() - interval '4 hours', true)`, key)
}
