package daemon

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type leftReadmission int

const (
	notReadmitted leftReadmission = iota
	carriedRun
	freshRun
)

// The release before re-admitted the issue at generation 2 as an orphan that carries its run, at
// its review (227f7d0e admit/admit.go:1908-1917): its plan came with it, each task where it stood
// (record/plan.go:682-730), and step_starts kept the implementer's run of generation 1, which one
// row a place holds (migration 20261207052831). The re-admission ended the review's open run of
// generation 1, a run of another generation than its issue's (workflow/run_end.go:352-355), and the
// promotion's start ran the review again at generation 2 (workflow/effects.go:1228-1239), which
// wrote the review's row again. The import gives the implementer's run of generation 1 the pass at
// the head its phase row handed off, under the identity its step record has, and makes no run of
// generation 2 for the step. The review of generation 2 attests that pass and starts at that head.
func TestAnImportGivesThePassToTheRunAnOrphanCarriedFromItsEarlierGeneration(t *testing.T) {
	t.Parallel()
	left := leftInReviewing
	left.readmitted = carriedRun
	r := seedLeftIssueRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), left)
	head := r.legacyHandoff(claim.RoleImplementer)
	r.boot()
	imported := r.importedWorkflow()
	implemented := workflow.StepID(r.key, 1, record.StepPlace{Task: left.task, Kind: record.PlaceStep, Place: 1}, 1)
	pass := findImportAttempt(imported.Attempts, implemented)
	if pass == nil || pass.Report == nil || pass.Decision != "pass" || pass.Report.Facts.Verdict != "pass" || pass.Report.Facts.Commit != head {
		t.Fatalf("the implementer's run %s of generation 1 is the attempt %+v in the import of %s at generation 2, want the pass at %s, "+
			"the head its phase row handed off: the orphan carried that run; the attempts are %s", implemented, pass, r.key, head, describeAttempts(attemptsAt(imported, 1)))
	}
	if at := attemptsAt(imported, 1); len(at) != 1 {
		t.Fatalf("the import of %s holds the attempts %s at step 1, want only the run %s of generation 1 the orphan carried", r.key,
			describeAttempts(at), implemented)
	}
	reviewed := workflow.StepID(r.key, 2, record.StepPlace{Task: left.task, Kind: record.PlaceStep, Place: left.place}, 1)
	review := currentAttemptAt(imported, 2)
	if review == nil || review.ID != reviewed || len(review.Inputs) != 1 || review.Inputs[0].Attempt != implemented || !review.Inputs[0].Attests ||
		len(review.Launches) == 0 {
		t.Fatalf("the review of %s is %+v, want the run %s of generation 2 that attests the implementer's pass %s", r.key, review, reviewed, implemented)
	}
	if launch := review.Launches[len(review.Launches)-1]; launch.Placement == nil || launch.Placement.Revision != head {
		t.Fatalf("the review of %s starts at %+v, want %s, the head of the pass it attests", r.key, launch.Placement, head)
	}
}

// The release before re-admitted the issue at generation 2 as an orphan that carries its run, at its
// review, after a tester that handed off no commit: at 227f7d0e a handoff must name a commit only
// from an implementer or a merger (api/handoff.go:240-242), so a tester's phase row can name none,
// and an implementer's always names one. The import gives the tester's run of generation 1 its pass
// with no commit and runs no tester again. The review attests the implementer's pass and starts at
// the implementer's head, and no attempt names another commit.
func TestAnImportGivesACarriedTesterThatHandedOffNoCommitItsPassAndTheReviewTheImplementersHead(t *testing.T) {
	t.Parallel()
	left := leftIssue{source: record.PlanSourceOwner, task: "a", steps: []string{"implementer", "tester", "reviewer"}, place: 3,
		readmitted: carriedRun, testerNoCommit: true}
	r := seedLeftIssueRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), left)
	head := r.legacyHandoff(claim.RoleImplementer)
	r.boot()
	imported := r.importedWorkflow()
	ran := func(place int) string {
		return workflow.StepID(r.key, 1, record.StepPlace{Task: left.task, Kind: record.PlaceStep, Place: place}, 1)
	}
	implemented, tested := ran(1), ran(2)
	if pass := findImportAttempt(imported.Attempts, implemented); pass == nil || pass.Report == nil || pass.Decision != "pass" ||
		pass.Report.Facts.Commit != head {
		t.Fatalf("the implementer's run %s of generation 1 is the attempt %+v in the import of %s, want the pass at %s: the attempts are %s",
			implemented, pass, r.key, head, describeAttempts(attemptsAt(imported, 1)))
	}
	at := attemptsAt(imported, 2)
	if len(at) != 1 || at[0].ID != tested || at[0].Report == nil || at[0].Decision != "pass" || at[0].Report.Facts.Verdict != "pass" ||
		at[0].Report.Facts.Commit != "" {
		t.Fatalf("the import of %s holds the attempts %s at the tester's step, want only the tester's run %s of generation 1, "+
			"passed with no commit, as it handed off", r.key, describeAttempts(at), tested)
	}
	review := currentAttemptAt(imported, 3)
	if review == nil || len(review.Launches) == 0 || !slices.ContainsFunc(review.Inputs, func(in dispatch.WorkflowInput) bool {
		return in.Attempt == implemented && in.Attests
	}) || slices.ContainsFunc(review.Inputs, func(in dispatch.WorkflowInput) bool {
		return in.Attests && in.Attempt != implemented || in.Attempt != implemented && in.Attempt != tested
	}) {
		t.Fatalf("the review of %s is %+v, want it to attest the implementer's pass %s and nothing else", r.key, review, implemented)
	}
	if launch := review.Launches[len(review.Launches)-1]; launch.Placement == nil || launch.Placement.Revision != head {
		t.Fatalf("the review of %s starts at %+v, want %s, the implementer's head: the tester handed off no commit", r.key, launch.Placement, head)
	}
	for _, attempt := range imported.Attempts {
		if attempt.Report != nil && attempt.Report.Facts.Commit != "" && attempt.Report.Facts.Commit != head {
			t.Fatalf("the attempt %s of %s reports commit %s, want %s or none: the task has no other commit", attempt.ID, r.key,
				attempt.Report.Facts.Commit, head)
		}
		for _, launch := range attempt.Launches {
			if launch.Placement != nil && launch.Placement.Revision != "" && launch.Placement.Revision != head {
				t.Fatalf("a launch of the attempt %s of %s starts at %s, want %s or none: the task has no other commit", attempt.ID, r.key,
					launch.Placement.Revision, head)
			}
		}
	}
}

// The release before re-admitted the issue at generation 2 without its run, as a root's re-admission
// does: its plan starts from its start (227f7d0e record/plan.go:682-688, workflow/plan.go:160-163),
// and its walk started step 1 again, which wrote that place's row again. The tester's run and the
// reviewer's run of generation 1 stand at places the walk of generation 2 has not reached, so they
// stand for no step of generation 2: the import holds no attempt of either.
func TestAnImportHoldsNoRunOfAnEarlierGenerationThatTheIssueDidNotCarry(t *testing.T) {
	t.Parallel()
	left := leftIssue{source: record.PlanSourceOwner, task: "a", steps: []string{"implementer", "tester", "reviewer"}, place: 3, readmitted: freshRun}
	r := seedLeftIssueRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), left)
	r.boot()
	imported := r.importedWorkflow()
	if currentAttemptAt(imported, 1) == nil {
		t.Fatalf("the import of %s holds no current attempt at step 1, where the walk of generation 2 stands: the attempts are %s",
			r.key, describeAttempts(attemptsAt(imported, 1)))
	}
	for _, place := range []int{2, 3} {
		if at := attemptsAt(imported, place); len(at) != 0 {
			t.Fatalf("the import of %s holds the attempts %s at step %d, want none: the run there is of generation 1, "+
				"which the re-admission did not carry", r.key, describeAttempts(at), place)
		}
	}
}

func (r *leftIssueRig) legacyHandoff(role claim.Role) string {
	r.t.Helper()
	stage, err := store.ReadTaskWorkflowImport(context.Background(), r.st.Pool(), r.key)
	if err != nil {
		r.t.Fatalf("read the import source of %s: %v", r.key, err)
	}
	var source store.LegacyTaskSource
	if err := json.Unmarshal(stage.Legacy, &source); err != nil {
		r.t.Fatalf("decode the import source of %s: %v", r.key, err)
	}
	for _, row := range source.Phases {
		if row.Role == string(role) && row.Commit != "" {
			return row.Commit
		}
	}
	r.t.Fatalf("the import source of %s holds no %s's phase row with a head: %+v", r.key, role, source.Phases)
	return ""
}

func attemptsAt(imported dispatch.TaskWorkflowImport, place int) []dispatch.TaskImportAttempt {
	var at []dispatch.TaskImportAttempt
	for _, attempt := range imported.Attempts {
		if attempt.LegacyPlace == place {
			at = append(at, attempt)
		}
	}
	return at
}

func describeAttempts(at []dispatch.TaskImportAttempt) string {
	body, err := json.Marshal(at)
	if err != nil {
		return err.Error()
	}
	return string(body)
}

func currentAttemptAt(imported dispatch.TaskWorkflowImport, place int) *dispatch.TaskImportAttempt {
	for i := range imported.Attempts {
		if imported.Attempts[i].LegacyPlace == place && imported.Attempts[i].Current {
			return &imported.Attempts[i]
		}
	}
	return nil
}

func (r *leftIssueRig) seedReadmission() {
	t, left := r.t, r.left
	t.Helper()
	if left.readmitted == notReadmitted {
		return
	}
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := r.st.Pool().Exec(context.Background(), statement, args...); err != nil {
			t.Fatalf("write %s of %s in the columns of the release before: %v", what, r.key, err)
		}
	}
	exec("the second generation", `update issues set generation = 2 where key = $1`, r.key)
	exec("the plan versions of the second generation", `insert into issue_plans (issue, generation, version, source, artifact_id, given_by,
		given_at, earlier_givers)
		select issue, 2, version, source, artifact_id, given_by, given_at, earlier_givers from issue_plans where issue = $1 and generation = 1`, r.key)
	if left.readmitted == freshRun {
		exec("the tasks of the second generation, at their start", `insert into plan_tasks (issue, generation, task, plan_version, block_text,
			needs, part_of, parent_ref, owner_role, merges, steps_by_default, state)
			select issue, 2, task, plan_version, block_text, needs, part_of, parent_ref, owner_role, merges, steps_by_default, 'waiting'
			from plan_tasks where issue = $1 and generation = 1`, r.key)
	} else {
		exec("the carried tasks", `insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, part_of, parent_ref,
			owner_role, merges, steps_by_default, state, stopped_reason, running_kind, position, pass, rounds, conflict_rounds, backward_moves, cap_told)
			select issue, 2, task, plan_version, block_text, needs, part_of, parent_ref, owner_role, merges, steps_by_default,
			state, stopped_reason, running_kind, position, pass, rounds, conflict_rounds, backward_moves, cap_told
			from plan_tasks where issue = $1 and generation = 1`, r.key)
	}
	exec("the plan steps of the second generation", `insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
		select issue, 2, task, position, role, type, agent_key, agent from plan_steps where issue = $1 and generation = 1`, r.key)
	if left.readmitted == freshRun {
		r.seedFreshRun(exec)
		return
	}
	exec("the claims serving the second generation", `update claims set serving_generation = 2 where issue = $1`, r.key)
	working := record.StepPlace{Task: left.task, Kind: record.PlaceStep, Place: left.place}
	exec("the run the promotion started at the second generation", `update step_starts set record = record || jsonb_build_object('id', $2::text, 'generation', 2)
		where issue = $1 and kind = 'step' and place = $3`, r.key, workflow.StepID(r.key, 2, working, 1), left.place)
	exec("the review's entry given at the second generation", `update phases set entry_given_generation = 2 where issue = $1 and step_place = $2`,
		r.key, left.place)
}

func (r *leftIssueRig) seedFreshRun(exec func(what, statement string, args ...any)) {
	t, left := r.t, r.left
	t.Helper()
	exec("the phase rows the new generation cleared", `update phases set handoff_commit = '', handoff_record = '', handoff_version = 0,
		rounds = 0, conflict_rounds = 0, backward_moves = '{}'::jsonb, cap_told = 0, verdict = '', summary = '', decision = null,
		reviewed_head = '', entry_task = '', entry_awaiting = null, entry_given_task = '', entry_given_entry = 0, entry_given_generation = 0,
		step_task = '', step_place = 0 where issue = $1`, r.key)
	exec("the end of the reviewer's run of generation 1", `update step_starts set run = 'ended' where issue = $1 and run = 'open'`, r.key)
	exec("the walk of generation 2 at step 1", `update plan_tasks set state = 'running', running_kind = 'step', position = 1
		where issue = $1 and generation = 2`, r.key)
	exec("the issue at its implementer again", `update issues set phase = $2 where key = $1`, r.key, string(phase.Implementing))
	implementer := r.token(claim.RoleImplementer)
	task := r.releaseBeforeTask(1)
	started := time.Now().Add(-10 * time.Minute).Truncate(time.Microsecond)
	exec("the implementer's entry at generation 2", `update phases set entry = entry + 1, entry_task = $2, entry_raised_at = $3, entry_from = $4,
		entry_given_task = $2, entry_given_entry = entry + 1, entry_given_generation = 2, step_task = $5, step_place = 1
		where issue = $1 and role = 'implementer'`, r.key, task, started, string(phase.Admitted), left.task)
	first := record.StepPlace{Task: left.task, Kind: record.PlaceStep, Place: 1}
	exec("the implementer's start at generation 2", `update step_starts set starts = 2, started_at = $2, run = 'open',
		record = jsonb_build_object('id', $3::text, 'task', $4::text, 'step', 1, 'kind', 'step', 'role', 'implementer',
			'type', 'implementation', 'agent', $5::text, 'generation', 2, 'started_at', $2::timestamptz)
		where issue = $1 and kind = 'step' and place = 1`, r.key, started, workflow.StepID(r.key, 2, first, 2), left.task, string(implementer))
	session := "ses_implementer_" + strings.ToLower(r.key)
	r.sessions[claim.RoleImplementer] = session
	exec("the implementer's claim", `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak, boot_token_hash, serving_generation, tree_epoch, plugin_contract,
		failure, failure_cause, failed_at, given_entry, served_entry)
		values ($1, $2, $3, $3, 'implementer', 1, $4, $5, $6, 0, 0, 0, 0, $7, 2, 1, $8, '', '', null, 2, 2)`,
		string(implementer), r.project, r.key, session, sessionFile(session), string(supervise.StateLaunching),
		supervise.HashBootToken("interrupted-"+string(implementer)), releaseBeforeContract(t))
	writePrompt(t, r.cfg, implementer)
	r.keepSessionFile(r.key, session)
}
