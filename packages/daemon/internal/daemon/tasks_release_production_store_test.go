package daemon

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const productionBuildSchema = 20261223125516

type upgradeHook struct {
	run func(*leftIssueRig)
}

// The release before raised the implementer's entry on its phases row, and round 1 of the
// implementer ran at entry 1. The store then took migration 20261207052831_step_runs and moved to a
// production build (6ca8f1c4, newest migration 20261223125516_pull_request_merge_read_fence), which
// writes a worker's entry on its run and no longer on its phases row (6ca8f1c4
// record/store_phases.go:103-112, 167-173). The work went back to the implementer: round 2 ran at
// entry 2, ended at its commit and completed the row, which kept entry 1. Then the tester started.
// The import of that store gives round 2 the pass at the commit it handed off, gives round 1 no
// pass and no commit of round 2, and the tester attests round 2.
func TestAnImportOfAProductionBuildsStorePassesTheRoundThatCompletedAPhaseRowKeptAtAnOlderEntry(t *testing.T) {
	t.Parallel()
	var h1, h2 string
	left := leftIssue{source: record.PlanSourceOwner, task: "a", steps: []string{"implementer", "tester", "reviewer"}, place: 2}
	left.beforeUpgrade = &upgradeHook{run: func(r *leftIssueRig) { h1, h2 = r.implementerRoundTwoOnAProductionBuild() }}
	r := seedLeftIssueRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), left)
	stage, err := store.ReadTaskWorkflowImport(context.Background(), r.st.Pool(), r.key)
	if err != nil || stage.ID == "" {
		t.Fatalf("read the import the capture staged for %s: %+v, %v", r.key, stage, err)
	}
	source, err := decodeTaskImportSource(r.key, stage)
	if err != nil {
		t.Fatalf("decode the staged source of %s: %v", r.key, err)
	}
	imported, err := convertTaskWorkflow(r.key, stage, stage.ID, source, nil)
	if err != nil {
		t.Fatalf("convert the staged source of %s: %v", r.key, err)
	}
	round := func(starts int64) string {
		return workflow.StepID(r.key, 1, record.StepPlace{Task: left.task, Kind: record.PlaceStep, Place: 1}, starts)
	}
	var seen []string
	got, attested := map[string]string{}, map[string]bool{}
	for _, attempt := range imported.Attempts {
		commit := ""
		if attempt.Report != nil {
			commit = attempt.Report.Facts.Commit
		}
		seen = append(seen, fmt.Sprintf("%s (task %s): %q at %q, inputs %+v", attempt.ID, attempt.Task, attempt.Decision, commit, attempt.Inputs))
		if attempt.ID == round(1) || attempt.ID == round(2) {
			got[attempt.ID] = attempt.Decision + "@" + commit
		}
		for _, input := range attempt.Inputs {
			if input.Attests {
				attested[input.Attempt] = true
			}
		}
	}
	describe := fmt.Sprintf("round 1 %s ran at entry 1 and handed off %s; round 2 %s ran at entry 2, ended at %s and completed the row, "+
		"which kept entry 1; the import holds %s", round(1), h1, round(2), h2, strings.Join(seen, "; "))
	if got[round(2)] != "pass@"+h2 {
		t.Errorf("round 2 of the implementer imports as %q, want %q: %s", got[round(2)], "pass@"+h2, describe)
	}
	if strings.HasPrefix(got[round(1)], "pass") || strings.HasSuffix(got[round(1)], "@"+h2) {
		t.Errorf("round 1 of the implementer imports as %q, want no pass and not the commit %s of round 2: %s", got[round(1)], h2, describe)
	}
	if !attested[round(2)] || attested[round(1)] {
		t.Errorf("the import attests round 2: %t, round 1: %t, want round 2 only: %s", attested[round(2)], attested[round(1)], describe)
	}
}

func (r *leftIssueRig) implementerRoundTwoOnAProductionBuild() (string, string) {
	t, ctx, key, task := r.t, context.Background(), r.key, r.left.task
	t.Helper()
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := r.st.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("write %s: %v", what, err)
		}
	}
	var h1 string
	if err := r.st.Pool().QueryRow(ctx, `select handoff_commit from phases where issue = $1 and role = 'implementer' and step_task = $2 and step_place = 1`,
		key, task).Scan(&h1); err != nil || h1 == "" {
		t.Fatalf("read the implementer's handoff of round 1 on %s: %q, %v", key, h1, err)
	}
	for place, run := range map[int]string{1: "ended", 2: "open"} {
		var rows int
		if err := r.st.Pool().QueryRow(ctx, `select count(*) from step_starts where issue = $1 and task = $2 and kind = 'step' and place = $3`,
			key, task, place).Scan(&rows); err != nil {
			t.Fatalf("count the runs of %s/%d on %s: %v", task, place, key, err)
		}
		if rows != 0 {
			continue
		}
		role := r.left.steps[place-1]
		agent, at := string(r.token(claim.Role(role))), time.Now().Add(-3*time.Hour).Truncate(time.Microsecond)
		if run == "open" {
			at = time.Now().Add(-time.Hour).Truncate(time.Microsecond)
			exec("the entry the tester's claim was given and served", `update claims set serving_generation = 1, given_entry = 1, served_entry = 1
				where token = $1`, agent)
		}
		exec(fmt.Sprintf("the %s run of %s/%d", run, task, place), `insert into step_starts (issue, task, kind, place, starts, agent, started_at, run,
			record, start_totals)
			values ($1, $2, 'step', $3, 1, $4, $5, $6, jsonb_build_object('id', $7::text, 'task', $2::text, 'step', $3::integer, 'kind', 'step',
				'role', $8::text, 'type', $9::text, 'agent', $4::text, 'generation', 1, 'started_at', $5::timestamptz),
				'{"generation": 0, "live": false, "fromZero": 0}'::jsonb)`,
			key, task, place, agent, at, run, workflow.StepID(key, 1, record.StepPlace{Task: task, Kind: record.PlaceStep, Place: place}, 1),
			role, string(stepTypes[role]))
	}
	exec("the implementer's entry before 20261207052831_step_runs", `update phases set entry = 1, entry_raised_at = now() - interval '4 hours'
		where issue = $1 and role = 'implementer' and step_task = $2 and step_place = 1`, key, task)

	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	from := releaseBeforeSchema(t).Version
	var build []migrations.Migration
	for _, migration := range all {
		if migration.Version > from && migration.Version <= productionBuildSchema {
			build = append(build, migration)
		}
	}
	slices.SortFunc(build, func(x, y migrations.Migration) int { return cmp.Compare(x.Version, y.Version) })
	applyMigrationsByHand(t, r.st, build)

	branch := claim.IssueBranch(key)
	h2 := r.repo.Commit(t, branch, map[string]string{key + "-round-2.txt": "round 2 of the implementer of " + key + "\n"},
		key+": round 2 of the implementer")
	start := func(place int, role claim.Role, entry int64, ago time.Duration, startCommit string) int64 {
		t.Helper()
		var starts int64
		if err := r.st.Pool().QueryRow(ctx, `select coalesce(max(starts), 0) + 1 from step_starts where issue = $1 and task = $2 and kind = 'step' and place = $3`,
			key, task, place).Scan(&starts); err != nil {
			t.Fatalf("count the starts of %s/%d on %s: %v", task, place, key, err)
		}
		at := time.Now().Add(-ago).UTC()
		id := workflow.StepID(key, 1, record.StepPlace{Task: task, Kind: record.PlaceStep, Place: place}, starts)
		exec(fmt.Sprintf("start %d of %s/%d", starts, task, place), `with cleared_sign_off as (
			delete from step_sign_offs where issue = $1 and task = $2 and kind = 'step' and place = $3)
			insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run,
			record, entry, entry_task, given_task, entry_from, entry_moved_back, plan_artifact, plan_version, branch, pr_repo, pr_number,
			start_commit, end_commit, given_pull_known, given_pull_repo, given_pull_number, role, block_id)
			select $1::text, 1::bigint, $2::text, 'step'::text, $3::integer, $4::bigint, $5::text, $6::timestamptz, 'open',
				jsonb_build_object('id', $7::text, 'task', $2::text, 'step', $3::integer, 'kind', 'step', 'role', $8::text, 'type', $9::text,
					'agent', $5::text, 'generation', 1, 'started_at', $6::timestamptz),
				$10::bigint, $13::text, '', '', false,
				coalesce(given.artifact_id, ''), coalesce(given.version, 0), $11::text,
				(select repo from pull_requests where issue = $1 and branch = $11 order by number desc limit 1),
				(select number from pull_requests where issue = $1 and branch = $11 order by number desc limit 1),
				$12::text, '', false, '', 0, step_run_role($1, 1, $2, 'step', $3),
				coalesce((select block_id from plan_tasks where issue = $1 and generation = 1 and task = $2), '')
			from (select 1) one
			left join lateral (select plan.artifact_id, plan.version from issue_plans plan
				where plan.issue = $1 and plan.generation = 1 order by plan.version desc limit 1) given on true`,
			key, task, place, starts, string(r.token(role)), at, id, string(role), string(stepTypes[string(role)]), entry, branch, startCommit,
			fmt.Sprintf("the entry of start %d", starts))
		exec(fmt.Sprintf("the entry %d the claim of %s/%d was given and served", entry, task, place),
			`update claims set serving_generation = 1, given_entry = $2, served_entry = $2 where token = $1`, string(r.token(role)), entry)
		return starts
	}
	round := start(1, claim.RoleImplementer, 2, 100*time.Minute, h1)
	exec("the end of round 2", `update step_starts set run = 'ended', end_commit = $7 where issue = $1 and generation = $2 and task = $3
		and kind = $4 and place = $5 and starts = $6 and run = 'open'`, key, 1, task, "step", 1, round, h2)
	exec("round 2's completion of the implementer's row", `insert into phases (issue, role, claim, handoff_commit, pass, handoff_record, handoff_version, handoff_report, handoff_session, backward_moves, verdict, summary,
		decision, completed_at, entry, entry_task, entry_awaiting, entry_raised_at, entry_moved_back, entry_from, reviewed_head, step_task, step_place, reviewed_heads)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, false, null, $19, $20, $21, $22)
		on conflict (issue, role, step_task, step_place) do update set claim = excluded.claim,
		handoff_commit = excluded.handoff_commit, pass = excluded.pass,
		handoff_record = excluded.handoff_record, handoff_version = excluded.handoff_version,
		handoff_report = excluded.handoff_report, handoff_session = excluded.handoff_session,
		backward_moves = excluded.backward_moves, verdict = excluded.verdict,
		summary = excluded.summary, decision = excluded.decision,
		completed_at = excluded.completed_at, reviewed_head = excluded.reviewed_head, reviewed_heads = excluded.reviewed_heads`,
		key, "implementer", string(r.token(claim.RoleImplementer)), h2, 1, "implementer-round-2-"+key, 1, "", "",
		"{}", "", "round 2 done", nil, time.Now().Add(-90*time.Minute).UTC(), 0, "", nil, nil, "", task, 1, "{}")
	return h1, h2
}
