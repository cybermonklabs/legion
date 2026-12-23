// A restart of the daemon in the middle of an owner's plan: a step that had started goes on in the
// run its start began, and a boot resumes neither a stopped task's step nor a parent held for its
// children. Each test boots the whole daemon over the real Dispatch of this package's tests, walks
// an issue from its owner's plan (ownerStepsRig, owner_steps_rig_test.go), stops the daemon and
// boots a second one on the same store, the same Dispatch and the same ports, each pane outliving
// the daemon as a tmux pane does (stepRecordsRig's restartWith).
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The daemon restarts between the start of a step and its completion. An issue's
// owner gives the plan `implementer reviewer`, and the implementer starts: one launch, one start of
// task a's step 1 (step_starts) and its start record. The daemon stops and a second one boots on the
// same store: it launches no implementer again, raises no new entry, counts no second start, and the
// record is the same one. The implementer completes, under the key that names task a and pass 0;
// the reviewer starts once, and the implementer's record ends passed under the id its start wrote.
// The control deletes the issue's plan rows before the second boot, and the same check must fail:
// the issue then gets today's default plan rather than its owner's line. The boot cannot preserve
// task a's open run as the sole run, so the same structured continuity check must fail.
func TestARestartBetweenAStepsStartAndItsCompletion(t *testing.T) {
	t.Parallel()
	rig := func(t *testing.T) *ownerStepsRig {
		return newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
	}
	t.Run("the restart", func(t *testing.T) {
		t.Parallel()
		r := rig(t)
		if err := r.restartBetweenStartAndCompletion(func() {}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("control: the plan rows deleted before the second boot", func(t *testing.T) {
		t.Parallel()
		r := rig(t)
		err := r.restartBetweenStartAndCompletion(r.deletePlanRows)
		if err == nil {
			t.Fatalf("the restart of %s with its plan rows deleted passed the check of the plan implementer reviewer", r.key)
		}
		var mismatch *restartedStepStartsMismatch
		if !errors.As(err, &mismatch) {
			t.Fatalf("the check of %s with its plan rows deleted = %v, want the typed mismatch of its original open run", r.key, err)
		}
		t.Logf("control: the check of %s with its plan rows deleted fails: %v", r.key, err)
	})
}

// restartedStepStartsMismatch is the continuity failure itself, not a setup or transport error.
type restartedStepStartsMismatch struct {
	issue     string
	got, want []string
}

func (m *restartedStepStartsMismatch) Error() string {
	return fmt.Sprintf("after the restart %s's step starts read %v, want %v", m.issue, m.got, m.want)
}

// restartBetweenStartAndCompletion is the walk of the test above, with between run on the store
// while no daemon runs. A fault of the daemon fails the test; an answer the check does not hold is
// the error.
func (r *ownerStepsRig) restartBetweenStartAndCompletion(between func()) error {
	t := r.t
	t.Helper()
	r.givePlan("implementer", "reviewer")
	r.openGate(phase.Implementing)
	implementer := r.worker(claim.RoleImplementer)
	implementer.take()
	var started stepRecordRead
	r.waitSteps("the start of task a's step 1", func(got stepRecordsRead) error {
		started = got.find("step", 1, 1)
		if started.ID == "" || started.Task != "a" || started.Role != "implementer" || started.StartedAt == nil || started.EndedAt != nil {
			return fmt.Errorf("task a's step 1 reads %+v, want the implementer's run started and not ended", started)
		}
		return nil
	})
	oneStart := []string{"a step 1 starts 1 run open"}
	if launches, starts := r.launchesOfRole(claim.RoleImplementer), r.stepStarts(); len(launches) != 1 || !reflect.DeepEqual(starts, oneStart) {
		t.Fatalf("before the restart %s's implementer was launched %v and its step starts read %v, want one launch and %v", r.key, launches, starts, oneStart)
	}
	runOf := func() record.Run {
		t.Helper()
		var run record.Run
		if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			stored, found, err := r.records.LatestRun(ctx, tx, r.key, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1})
			if err != nil {
				return err
			}
			if !found {
				return fmt.Errorf("task a's first step has no run")
			}
			run = stored
			return nil
		}); err != nil {
			t.Fatalf("read the implementer's stored run: %v", err)
		}
		return run
	}
	beforeRun := runOf()
	if beforeRun.Entry.Entry < 1 || beforeRun.Claim != implementer.token {
		t.Fatalf("before the restart the implementer's run is %+v, want its exact claim and raised entry", beforeRun)
	}

	startedBefore := r.lastStartRows(r.key, claim.RoleImplementer)
	r.restartWith(between)
	// Every start the second boot makes is a supervise row that its facts write in their own
	// transactions (waitBootsRepaired), and a launch follows only such a row through the outbox, whose
	// run first records itself as its claim's newest start (supervise.Machine.StartedBy). Once those
	// facts are applied, a start of the implementer is either still in the outbox or recorded on its
	// claim, read in that order so that a row that runs between the two reads is seen at the second.
	r.waitBootsRepaired(2)
	if queued := r.startsQueued(r.key, claim.RoleImplementer); queued != 0 {
		return fmt.Errorf("the second boot queued %d starts of %s's implementer, want none of a step whose run had started", queued, r.key)
	}
	if started := r.lastStartRows(r.key, claim.RoleImplementer); !maps.Equal(started, startedBefore) {
		return fmt.Errorf("the second boot ran a start of %s's implementer (newest start rows %v, before %v), want none of a step whose run had started",
			r.key, started, startedBefore)
	}
	if launches := r.launchesOfRole(claim.RoleImplementer); len(launches) != 0 {
		return fmt.Errorf("the second boot launched %s's implementer again (%v), want no launch of a step whose run had started", r.key, launches)
	}
	if starts := r.stepStarts(); !reflect.DeepEqual(starts, oneStart) {
		return &restartedStepStartsMismatch{issue: r.key, got: starts, want: oneStart}
	}
	if after := runOf(); after.Ref != beforeRun.Ref || after.Entry != beforeRun.Entry || after.Claim != beforeRun.Claim {
		return fmt.Errorf("after the restart %s's implementer run is %+v, want the same reference, claim and entry as %+v", r.key, after, beforeRun)
	}

	r.github.open("legion/"+r.key, r.number)
	if status, body := r.complete(implementer, api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead,
		Report: r.report(implementer.session, "implement")}); status != http.StatusOK {
		t.Fatalf("the implementer's completion after the restart = %d %s, want 200", status, body)
	}
	implementer.endTurn()
	var stands string
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, r.key+" to leave implementing", func() bool {
		stands = string(r.d.state().Issues[r.key].Phase)
		return stands != string(phase.Implementing)
	})
	if stands != string(phase.Reviewing) {
		return fmt.Errorf("after the implementer's completion %s stands in %s, want reviewing, the step after the implementer in its owner's plan", r.key, stands)
	}
	r.awaitLaunch(r.token(claim.RoleReviewer))
	if launches := r.launchesOfRole(claim.RoleReviewer); len(launches) != 1 {
		return fmt.Errorf("%s's reviewer was launched %v, want once", r.key, launches)
	}
	if testers := r.launchesOfRole(claim.RoleTester); len(testers) != 0 {
		return fmt.Errorf("%s's tester was launched %v, want none: the plan names no tester", r.key, testers)
	}
	r.waitSteps("the end of task a's step 1 under the id its start wrote", func(got stepRecordsRead) error {
		if ended := got.find("step", 1, 1); ended.ID != started.ID || ended.EndedAt == nil || ended.Result != "passed" {
			return fmt.Errorf("task a's step 1 reads %+v, want %s ended passed", ended, started.ID)
		}
		return nil
	})
	var keyed int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from processed_events where source = 'api' and event_id like $1`,
		"handoff:"+r.key+":%:implementing:a:0:%").Scan(&keyed); err != nil {
		t.Fatal(err)
	}
	if keyed != 1 {
		return fmt.Errorf("the record holds %d completions of %s's implementing keyed with task a and pass 0, want 1", keyed, r.key)
	}
	return nil
}

// waitBoots waits for the record to hold count boots' own facts as applied (intake.DaemonBooted):
// each is a boot's resume by rule and its admission pass.
func (r *ownerStepsRig) waitBoots(count int) {
	r.t.Helper()
	var applied int
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, fmt.Sprintf("%d boots of the daemon to apply their facts", count), func() bool {
		if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from processed_events where source = 'daemon' and event_id like $1`,
			"boot:"+r.cfg.Project+":%").Scan(&applied); err != nil {
			r.t.Fatalf("count the boots applied: %v", err)
		}
		return applied >= count
	})
}

// waitBootsRepaired waits for the record to hold count boots' own facts as applied: each boot's
// fact (intake.DaemonBooted), which is its resume by rule and its admission pass, and the repair of
// the owners' acceptances that the first boot applies after it (intake.OwnersAcceptanceRepair). The
// repair is applied under the one id the project keeps for it (repairOwnersAcceptances), so a later
// boot's apply is a duplicate that writes no row and repairs nothing: one repair row stands for
// every boot.
func (r *ownerStepsRig) waitBootsRepaired(count int) {
	r.t.Helper()
	var boots, repairs int
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, fmt.Sprintf("%d boots of the daemon to apply their facts", count), func() bool {
		if err := r.st.Pool().QueryRow(context.Background(), `select count(*) filter (where event_id like $1), count(*) filter (where event_id = $2)
			from processed_events where source = 'daemon'`, "boot:"+r.cfg.Project+":%", "owners-acceptance-repair:"+r.cfg.Project).Scan(&boots, &repairs); err != nil {
			r.t.Fatalf("count the boots applied: %v", err)
		}
		return boots >= count && repairs > 0
	})
}

// lastStartRows is the newest start the outbox ran against each claim of key, by token
// (claims.last_start_row, which supervise.Machine.StartedBy writes), of role alone where role is
// set.
func (r *ownerStepsRig) lastStartRows(key string, role claim.Role) map[string]int64 {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select token, last_start_row from claims
		where issue = $1 and ($2 = '' or role = $2)`, key, string(role))
	if err != nil {
		r.t.Fatalf("read the newest start of each claim of %s: %v", key, err)
	}
	defer rows.Close()
	started := map[string]int64{}
	for rows.Next() {
		var token string
		var row int64
		if err := rows.Scan(&token, &row); err != nil {
			r.t.Fatalf("read the newest start of each claim of %s: %v", key, err)
		}
		started[token] = row
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the newest start of each claim of %s: %v", key, err)
	}
	return started
}

// The real boot: a task stopped at testing, whose tester the outbox has suspended
// (step_stop), and a parent held before its retro for the child beneath it. The daemon stops and a
// second one boots on the same store: once its boot has applied its resume by rule, neither issue
// has a start queued or a launch, the tester is still suspended by the daemon, and each hold stands.
// The control clears the stop before the second boot as the workflow writes and clears it together
// (stopTask, startAtFirstStep), the issue's hold and its task's stopped state: task a running at
// testing again, the issue standing in testing on it (seedIssueAt), where a stopped task's step is
// no running step (record.Issue.Running), whatever the issue's phase. The boot's resume by rule
// then starts the tester again.
func TestABootResumesNoStoppedStepAndNoHeldParent(t *testing.T) {
	t.Parallel()
	t.Run("the boot", func(t *testing.T) {
		t.Parallel()
		r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 2, config.Project{})
		stopped := r.stopAtTesting()
		r.on(r.issues[1].key)
		parent := r.holdForChildren()
		startedBefore := map[string]map[string]int64{stopped: r.lastStartRows(stopped, ""), parent: r.lastStartRows(parent, "")}
		r.restartWith(func() {})
		// A start the second boot makes is a supervise row its facts write, which the outbox runs
		// as its claim's newest start before any launch it asks (restartBetweenStartAndCompletion).
		r.waitBootsRepaired(2)
		for _, key := range []string{stopped, parent} {
			if starts := r.startsQueued(key, ""); starts != 0 {
				t.Fatalf("the second boot queued %d starts on %s, want none: it is held", starts, key)
			}
			if started := r.lastStartRows(key, ""); !maps.Equal(started, startedBefore[key]) {
				t.Fatalf("the second boot ran a start on %s (newest start rows %v, before %v), want none: it is held", key, started, startedBefore[key])
			}
			if launches := r.issueLaunches(key); len(launches) != 0 {
				t.Fatalf("the second boot launched %v on %s, want nothing: it is held", launches, key)
			}
		}
		r.holds(stopped, record.HoldTaskStopped)
		r.holds(parent, record.HoldForChildren)
		if tester := r.d.claim(r.tokenOf(stopped, claim.RoleTester)); tester.State != string(supervise.StateSuspended) || tester.SuspendedBy != string(supervise.SuspendedByDaemon) {
			t.Fatalf("after the second boot %s's tester is %s by %q, want suspended by the daemon", stopped, tester.State, tester.SuspendedBy)
		}
	})

	t.Run("control: the stop cleared before the second boot", func(t *testing.T) {
		t.Parallel()
		r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
		stopped := r.stopAtTesting()
		r.restartWith(func() {
			if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				issue, err := r.records.Issue(ctx, tx, stopped)
				if err != nil || issue == nil {
					return fmt.Errorf("read %s: %v (recorded %t)", stopped, err, issue != nil)
				}
				_, err = seedIssueAt(ctx, tx, r.records, *issue, phase.Testing)
				return err
			}); err != nil {
				t.Fatalf("clear the stop of %s: %v", stopped, err)
			}
		})
		r.waitBootsRepaired(2)
		r.awaitLaunch(r.tokenOf(stopped, claim.RoleTester))
		t.Logf("control: with the hold cleared, the second boot launched %s's tester: %v", stopped, r.launchesOfRole(claim.RoleTester))
	})
}

// stopAtTesting walks the walk's issue on the plan `implementer tester` to testing, has its tester
// take its task, and has its owner stop task a there (stop_task). Once the tester's turn ends, the
// outbox's step_stop suspends it, by the daemon, and the issue stands held from testing. The
// tester's pane has stopped, so the walk forgets its claimant. It answers the issue's key.
func (r *ownerStepsRig) stopAtTesting() string {
	t := r.t
	t.Helper()
	r.givePlan("implementer", "tester")
	r.openGate(phase.Implementing)
	r.runStep("implementer", answerPass, phase.Testing)
	tester := r.worker(claim.RoleTester)
	tester.take()
	status, body := r.d.request(http.MethodPost, "/legion/v1/tasks/stop", map[string]any{
		"grantId": r.worker(claim.RoleArchitect).grant(), "issue": r.key, "task": "a"}, false)
	if status != http.StatusOK {
		t.Fatalf("stop_task of %s's task a = %d %s, want 200", r.key, status, body)
	}
	tester.endTurn()
	var last api.OperatorClaim
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the step_stop of "+r.key+"'s tester", func() bool {
		last = r.d.claim(tester.token)
		return last.State == string(supervise.StateSuspended) && last.SuspendedBy == string(supervise.SuspendedByDaemon)
	})
	r.holds(r.key, record.HoldTaskStopped)
	delete(r.claims, tester.token)
	return r.key
}

// holdForChildren walks the walk's issue on the plan `implementer reviewer`, with a child beneath it
// in reviewing (seedChildInReviewing), through its implementer and an approving review: it passes
// its last step, its plan has no acceptance, and the child is still in the workflow, so Legion holds
// it before its retro. It answers the issue's key.
func (r *ownerStepsRig) holdForChildren() string {
	r.t.Helper()
	r.givePlan("implementer", "reviewer")
	r.openGate(phase.Implementing)
	r.seedChildInReviewing()
	r.runStep("implementer", answerPass, phase.Reviewing)
	r.runStep("reviewer", answerPass, phase.Held)
	r.holds(r.key, record.HoldForChildren)
	return r.key
}

// holds fails the test unless key stands held for reason.
func (r *ownerStepsRig) holds(key string, reason record.HoldReason) {
	r.t.Helper()
	if got := r.d.state().Issues[key]; string(got.Phase) != string(phase.Held) || got.HoldReason != string(reason) {
		r.t.Fatalf("%s stands in %s held for %q, want held for %q", key, got.Phase, got.HoldReason, reason)
	}
}

// issueLaunches is every launch of a claim of key the daemon running now has made.
func (r *ownerStepsRig) issueLaunches(key string) []string {
	var launches []string
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == key {
			launches = append(launches, call.Method+" "+string(call.Spec.Role))
		}
	}
	return slices.Clip(launches)
}

// startsQueued is how many supervise starts the daemon's outbox holds for key, of role alone where
// role is set.
func (r *ownerStepsRig) startsQueued(key string, role claim.Role) int {
	r.t.Helper()
	var count int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and ($2 = '' or payload->>'role' = $2)`, key, string(role)).Scan(&count); err != nil {
		r.t.Fatalf("count the starts queued for %s: %v", key, err)
	}
	return count
}

// A merger reports after the last step passed, before the merge, and the owner stops the task. A
// version that changes the task, which keeps its ID, restarts the fixing work, directly or held for
// an open Dispatch child, and the restart carries the report and names it, and neither unrelated
// open reason, in the held task and in the start task. Where the owner stops the restarted task
// again, before its implementer takes that start or after, and a later version changes it again,
// the second restart's start task names the report the same way, as does its held task where a
// second open child holds it. The merge marks the report merged, and the next change carries only
// the unrelated reasons. The task holds implementation work, so no version can replace it.
func TestAStoppedPlanRestartCarriesTheDefectItRepairs(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name               string
		held, stops, taken bool
	}{
		{name: "direct restart"},
		{name: "awaiting children", held: true},
		{name: "direct restart stopped again before the start is taken", stops: true},
		{name: "direct restart stopped again after the start is taken", stops: true, taken: true},
		{name: "awaiting children stopped again before the start is taken", held: true, stops: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			natsURL := workflowNATS(t)
			r := newOwnerStepsRig(t, newLiveProofOn(t, natsURL), startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL}), 1, config.Project{})
			artifact := r.givePlan("implementer", "tester")
			r.openGate(phase.Implementing)
			r.runStep("implementer", answerPass, phase.Testing)
			r.runStep("tester", answerPass, phase.Merging)
			r.retro()
			merger := r.worker(claim.RoleMerger)
			merger.take()
			const text = "The retry still runs after its budget expires."
			status, body := r.d.request(http.MethodPost, "/legion/v1/defects/report", api.DefectReportRequest{
				GrantID: merger.grant(), Issue: r.key, Defect: text, Head: stepRecordsHead}, false)
			var reported api.DefectReportResponse
			if status != http.StatusOK || json.Unmarshal(body, &reported) != nil || reported.State != "recorded" {
				t.Fatalf("the merger's report after the last step = %d %s, want 200 recorded", status, body)
			}
			id, err := strconv.ParseInt(reported.Defect, 10, 64)
			if err != nil || id == 0 {
				t.Fatalf("the merger's reported defect ID = %q, %v", reported.Defect, err)
			}
			before := r.restartStateOf(r.key)
			if before.issue.Phase != phase.Merging || before.issue.Generation != 1 || len(before.plan.Tasks) != 1 ||
				before.plan.Tasks[0].Task != "a" || before.plan.Tasks[0].Counts.Pass != 0 ||
				len(before.defects) != 1 || before.defects[0].CarriedBy != 0 || before.issue.NextChange != 0 {
				t.Fatalf("before the stop = %+v, tasks %+v, defects %+v, report %+v; want generation 1, task a pass 0 and an uncarried report",
					before.issue, before.plan.Tasks, before.defects, reported)
			}
			if before.retro == nil || before.retro.Open() || before.retro.Outcome != record.RetroOutcomePassed ||
				before.retro.EndedBy != record.RetroEndReport {
				t.Fatalf("the reported retro before the stop = %+v, want this generation's completed retro", before.retro)
			}
			// These open reasons test the generation and kind exclusions independently.
			const earlierReport = "An earlier generation's unrelated report."
			const separateRequest = "A separate request for later work."
			var ineligible []int64
			if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				for _, reason := range []record.Defect{
					{Issue: r.key, Generation: 0, Kind: record.DefectKindDefect, Role: claim.RoleMerger, Head: stepRecordsHead,
						Text: earlierReport, ReportedAt: time.Now().UTC()},
					{Issue: r.key, Generation: 1, Kind: record.DefectKindRequest, Role: claim.RoleController,
						Text: separateRequest, ReportedAt: time.Now().UTC()},
				} {
					id, err := r.records.PutDefect(ctx, tx, reason)
					if err != nil {
						return err
					}
					ineligible = append(ineligible, id)
				}
				return nil
			}); err != nil {
				t.Fatalf("seed the ineligible reasons: %v", err)
			}
			stopTask := func(task string) {
				t.Helper()
				status, body := r.d.request(http.MethodPost, "/legion/v1/tasks/stop", map[string]any{
					"grantId": r.worker(claim.RoleArchitect).grant(), "issue": r.key, "task": task}, false)
				if status != http.StatusOK {
					t.Fatalf("stop task %s = %d %s, want 200", task, status, body)
				}
			}
			suspended := func(worker *stepClaimant) {
				t.Helper()
				worker.endTurn()
				testwait.Eventually(t, "the stopped "+string(worker.role)+" to be suspended by the daemon", func() bool {
					got := r.d.claim(worker.token)
					return got.State == string(supervise.StateSuspended) && got.SuspendedBy == string(supervise.SuspendedByDaemon)
				})
				r.holds(r.key, record.HoldTaskStopped)
			}
			stopTask("a")
			suspended(merger)
			mergerLaunches := len(r.launchesOfRole(claim.RoleMerger))
			// A report's line names its id beside its kind and text (workflow's reasonLines); the id
			// alone, here a single digit, would match the task's other numbers.
			reportLine := reported.Defect + " (defect) " + text
			discloses := func(what, task string) {
				t.Helper()
				if !strings.Contains(task, reportLine) || strings.Contains(task, earlierReport) || strings.Contains(task, separateRequest) {
					t.Fatalf("%s's disclosure = %q, want only report line %q", what, task, reportLine)
				}
			}
			restart := func(what string, version int, markdown, task string, pass int) {
				t.Helper()
				var child string
				if row.held {
					child = r.restartChild("An open child holding the " + what)
				}
				revised := r.upload("plan.md", markdown, r.live(artifact).Token)
				if revised.id != artifact || revised.version != version {
					t.Fatalf("the plan of the %s = %+v, want version %d of %s", what, revised, version, artifact)
				}
				if status, body := r.registerPlan(artifact, version); status != http.StatusOK {
					t.Fatalf("register the plan of the %s = %d %s, want 200", what, status, body)
				}
				after := r.restartStateOf(r.key)
				// Responsibility already belongs to the restart before any wait for its start or merge.
				if fixed := after.defect(id); fixed.CarriedBy != before.issue.Generation || !fixed.Open() {
					t.Fatalf("before-merge responsibility after the %s: defect %d = %+v, want the fixing generation %d to carry it",
						what, id, fixed, before.issue.Generation)
				}
				for _, other := range ineligible {
					if got := after.defect(other); got.ID != other || got.CarriedBy != 0 || !got.Open() {
						t.Fatalf("ineligible-report preservation after the %s: reason %d = %+v, want open and uncarried", what, other, got)
					}
				}
				if after.issue.Generation != before.issue.Generation || after.issue.NextChange != 0 || len(after.plan.Tasks) != 1 ||
					after.plan.Tasks[0].Task != task || after.plan.Tasks[0].Counts.Pass != pass {
					t.Fatalf("the issue after the %s = %+v with tasks %+v, want generation %d unchanged, task %s pass %d",
						what, after.issue, after.plan.Tasks, before.issue.Generation, task, pass)
				}
				if row.held {
					if after.issue.Phase != phase.AwaitingChildren || after.issue.ChildrenWait == nil ||
						after.issue.ChildrenWait.Start != phase.Implementing || r.startsQueued(r.key, "") != 0 {
						t.Fatalf("the %s held for %s = %+v, want awaiting_children holding implementing with no worker start queued", what, child, after.issue)
					}
					discloses("the "+what+"'s held task", after.issue.ChildrenWait.Task)
					r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"status": "done"}, http.StatusOK, nil)
				}
				r.waitPhase(phase.Implementing)
			}
			if row.stops && !row.taken {
				// The issue's supervise rows wait until the second stop is recorded, so that stop
				// finds the first restart's start queued and untaken.
				r.heldOutbox.hold(r.key, record.OutboxKindSupervise)
			}
			// A reviewer attests the restarted task's work.
			restart("first restart", 2, planOf("implementer", "reviewer"), "a", 1)
			implementer := r.worker(claim.RoleImplementer)
			take := func(what string) {
				t.Helper()
				prompt, told := implementer.receiveWithin(stepRecordsWait, (*stepClaimant).relaunched)
				if !told {
					got := r.d.claim(implementer.token)
					t.Fatalf("the implementer received no task of the %s within %s: claim %s at generation %d",
						what, stepRecordsWait, got.State, got.Generation)
				}
				implementer.answer()
				implementer.startTurn(prompt)
				discloses("the "+what+"'s start task", prompt.Message)
			}
			if row.stops {
				if row.taken {
					take("first restart")
					stopTask("a")
				} else {
					if queued := r.startsQueued(r.key, claim.RoleImplementer); queued != 1 {
						t.Fatalf("the implementer's starts queued before the second stop = %d, want the first restart's one", queued)
					}
					stopTask("a")
					r.heldOutbox.releaseKind(r.key, record.OutboxKindSupervise)
				}
				suspended(implementer)
				testwait.Eventually(t, "the first restart's start to leave the outbox", func() bool { return r.startsQueued(r.key, claim.RoleImplementer) == 0 })
				if !row.taken && len(implementer.prompts) != 0 {
					t.Fatalf("the implementer holds %d prompts after the second stop, want the first restart's start never sent", len(implementer.prompts))
				}
				restart("second restart", 3, textPlan("a", "implementer reviewer", "Make the change the issue asks for, within the retry's budget."), "a", 2)
				take("second restart")
			} else {
				take("first restart")
			}
			r.finish(implementer, "implement", api.HandoffCompleteRequest{Summary: "the reported retry is fixed", Commit: stepRecordsHead}, phase.Reviewing)
			r.runStep("reviewer", answerPass, phase.Merging)
			// The restart keeps the issue generation, whose retro already reported.
			if got := r.restartStateOf(r.key).retro; !reflect.DeepEqual(got, before.retro) {
				t.Fatalf("the fixing work's retro = %+v, want the same completed retro %+v", got, before.retro)
			}
			testwait.Eventually(t, "the stopped merger's new launch for the fixing merge", func() bool {
				return len(r.launchesOfRole(claim.RoleMerger)) > mergerLaunches
			})
			merger.relaunched()
			fixingMerger := r.worker(claim.RoleMerger)
			fixingMerger.take()
			r.merge()
			merged := r.restartStateOf(r.key)
			if fixed := merged.defect(id); merged.issue.Generation != before.issue.Generation ||
				fixed.MergedAt == nil || fixed.WithdrawnAt != nil || fixed.CarriedBy != before.issue.Generation {
				t.Fatalf("after-merge resolution: defect %d = %+v, want merged by fixing generation %d", id, fixed, before.issue.Generation)
			}
			for _, other := range ineligible {
				if got := merged.defect(other); got.ID != other || !got.Open() {
					t.Fatalf("ineligible-report preservation after merge: reason %d = %+v, want still open", other, got)
				}
			}
			// The merger's completion permits the unrelated open reasons to start later work.
			if status, body := r.complete(fixingMerger, api.HandoffCompleteRequest{Summary: "merged the fixing work", Commit: stepRecordsHead}); status != http.StatusOK {
				t.Fatalf("complete the fixing merger = %d %s, want 200", status, body)
			}
			fixingMerger.endTurn()
			testwait.Eventually(t, "only the unrelated reasons to enter the next change", func() bool {
				return readIssue(t, r.st.Pool(), r.key).NextChange > before.issue.Generation
			})
			later := r.restartStateOf(r.key)
			if fixed := later.defect(id); fixed.Open() || fixed.CarriedBy != before.issue.Generation {
				t.Fatalf("a later change carries the fixed report: %+v at generation %d", fixed, later.issue.Generation)
			}
			for _, other := range ineligible {
				if got := later.defect(other); !got.Open() || got.CarriedBy != later.issue.NextChange {
					t.Fatalf("the later change's unrelated reason %d = %+v, want open and carried by %d", other, got, later.issue.NextChange)
				}
			}
		})
	}
}

// restartState is the durable identity and responsibility a restart must preserve.
type restartState struct {
	issue   record.Issue
	plan    *record.StoredPlan
	gates   map[record.DesignStep]record.DesignGate
	phases  []record.PhaseRow
	defects []record.Defect
	pull    *record.PullRequest
	retro   *record.RunRetro
}

func (s restartState) defect(id int64) record.Defect {
	for _, defect := range s.defects {
		if defect.ID == id {
			return defect
		}
	}
	return record.Defect{}
}

// restartStateOf reads the issue's durable restart state from the daemon's store.
func (r *ownerStepsRig) restartStateOf(key string) restartState {
	r.t.Helper()
	var got restartState
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("no issue %s", key)
		}
		got.issue = *issue
		if got.plan, err = r.records.Plan(ctx, tx, key, issue.Generation); err != nil {
			return err
		}
		if got.gates, err = r.records.GatesOf(ctx, tx, key); err != nil {
			return err
		}
		if got.phases, err = r.records.Phases(ctx, tx, key); err != nil {
			return err
		}
		if got.defects, err = r.records.Defects(ctx, tx, key); err != nil {
			return err
		}
		if got.retro, err = r.records.RunRetro(ctx, tx, key, issue.Generation); err != nil {
			return err
		}
		got.pull, err = r.records.MergePullRequestRow(ctx, tx, key)
		return err
	}); err != nil {
		r.t.Fatalf("read the restart identity of %s: %v", key, err)
	}
	return got
}

// restartChild creates an unlabelled, open Dispatch child and waits for its mirrored link.
func (r *ownerStepsRig) restartChild(title string) string {
	r.t.Helper()
	var child createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{
		"project": r.cfg.Project, "title": title, "parent": r.key}, http.StatusCreated, &child)
	testwait.Eventually(r.t, "the mirrored open child "+child.Key, func() bool {
		var found bool
		if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			children, err := r.records.DispatchChildren(ctx, tx, []string{r.key})
			for _, got := range children[r.key] {
				found = found || got.Key == child.Key
			}
			return err
		}); err != nil {
			r.t.Fatal(err)
		}
		return found
	})
	return child.Key
}

// A live child's running next change keeps its identity through a newer todo and boot recovery.
// Only withdrawal and a fresh passing read end the change that opened no pull request.
func TestARunningChildsNextChangeSurvivesTodoAndBootBeforeWithdrawal(t *testing.T) {
	t.Parallel()
	t.Run("implementing_seed", func(t *testing.T) {
		t.Parallel()
		natsURL := workflowNATS(t)
		r := newOwnerStepsRig(t, newLiveProofOn(t, natsURL), startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL}), 1, config.Project{})
		r.givePlan("implementer", "reviewer")
		r.openGate(phase.Implementing)
		child, defect := r.seedRunningChildChange()
		r.continueRunningChildChange(child, defect, "a", 3, 0)
	})
	for _, held := range []bool{false, true} {
		name := "free_slot"
		if held {
			name = "held_capacity"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			steps, err := planwords.ParseSteps("implementer reviewer")
			if err != nil {
				t.Fatal(err)
			}
			natsURL := workflowNATS(t)
			issues := 1
			if held {
				issues = 2
			}
			r := newOwnerStepsRig(t, newLiveProofOn(t, natsURL), startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL}),
				issues, config.Project{DefaultSteps: steps})
			if held {
				r.restartWith(func() { r.cfg.AdmissionCap = 1 })
				r.waitBoots(2)
			}
			r.givePlan("implementer", "reviewer")
			r.openGate(phase.Implementing)
			if held {
				root := r.key
				r.restartChild("An open sibling holding the parent's implementation")
				r.waitPhaseOf(root, phase.AwaitingChildren)
				r.on(r.issues[1].key)
				r.givePlan("implementer", "reviewer")
				r.openGate(phase.Implementing)
				r.worker(claim.RoleImplementer).take()
				r.on(root)
			}
			child, defect, queuedRead := r.createRunningChildChange(held)
			r.continueRunningChildChange(child, defect, planwords.DefaultTask, 0, queuedRead)
		})
	}
}

// newestIssueEventSeq is the sequence of key's newest issue event in Dispatch's log, decoded as
// the daemon's consumer decodes it (issueFactsOf). The record's LastDispatchSeq counts issue
// events alone (intake.IsIssueEvent), while Dispatch's last_seq also counts the documents the
// daemon writes on the issue, close-wait.md among them, which no issue event follows. A wait for
// the record to reach what Dispatch shows compares it with this sequence, never with last_seq,
// whichever of the reassertion's echo and such a document lands first.
func (r *ownerStepsRig) newestIssueEventSeq(key string) int64 {
	r.t.Helper()
	client := dispatch.New(r.dispatch.base, api.DaemonAPIVersion(), dispatch.BearerTransport(r.dispatch.token, nil))
	var newest int64
	for _, event := range issueFactsOf(loggedEventsAfter(r.t, client, key, 0)) {
		newest = max(newest, event.Seq)
	}
	return newest
}

// continueRunningChildChange proves the live todo, offline todo and withdrawal sequence.
func (r *ownerStepsRig) continueRunningChildChange(child string, defect int64, task string, pass int, queuedRead int64) {
	t := r.t
	t.Helper()
	before := r.restartStateOf(child)
	if !before.issue.Merge.Complete() || before.issue.Merge.Number != before.issue.NextChangeFollows || before.pull != nil {
		t.Fatalf("the child's retained merge = %+v, follows %d, pull %+v; want a complete earlier merge and no new pull request",
			before.issue.Merge, before.issue.NextChangeFollows, before.pull)
	}
	starts := r.stepStartsOfGeneration(child, 2)
	if want := []string{fmt.Sprintf("%s step 1 starts 1 run open", task)}; !reflect.DeepEqual(starts, want) {
		t.Fatalf("the child's persistent starts before todo = %v, want %v", starts, want)
	}
	identity := func(when string) {
		t.Helper()
		r.runningChildIdentity(child, before, starts, when)
	}
	todo := func() createdIssue {
		t.Helper()
		was := readIssue(t, r.st.Pool(), child).LastDispatchSeq
		var written createdIssue
		r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"status": "todo"}, http.StatusOK, &written)
		if written.LastSeq <= was {
			t.Fatalf("the child's todo sequence = %d, want strictly newer than %d", written.LastSeq, was)
		}
		return written
	}
	reasserted := func(when string, written createdIssue) {
		t.Helper()
		testwait.Eventually(t, "the child's "+when+" todo to reach the record", func() bool {
			return readIssue(t, r.st.Pool(), child).LastDispatchSeq >= written.LastSeq
		})
		// An applied todo preserves identity without waiting for status reassertion and its echo.
		identity("after " + when + " todo")
		testwait.Eventually(t, "the child's "+when+" reassertion and Dispatch echo", func() bool {
			var shown struct {
				Status string `json:"status"`
			}
			if err := r.personRead("/api/v1/issues/"+child, &shown); err != nil {
				t.Fatal(err)
			}
			newest := r.newestIssueEventSeq(child)
			got := readIssue(t, r.st.Pool(), child)
			return shown.Status == "in_progress" && newest > written.LastSeq &&
				got.Status == "in_progress" && got.DispatchStatus == "in_progress" && got.LastDispatchSeq >= newest
		})
		identity("after " + when + " reassertion and echo")
	}
	reasserted("live", todo())
	var offline createdIssue
	var boots int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from processed_events where source = 'daemon' and event_id like $1`,
		"boot:"+r.cfg.Project+":%").Scan(&boots); err != nil {
		t.Fatal(err)
	}
	r.restartWith(func() { offline = todo() })
	r.waitBoots(boots + 1)
	reasserted("boot-recovered", offline)

	status, body := r.d.request(http.MethodPost, "/legion/v1/defects/withdraw", api.DefectWithdrawRequest{
		GrantID: r.worker(claim.RoleArchitect).grant(), Issue: child, Defect: strconv.FormatInt(defect, 10),
		Reason: "The merged fix already prevents the retry from exceeding its budget."}, false)
	var withdrawn api.DefectWithdrawResponse
	if status != http.StatusOK || json.Unmarshal(body, &withdrawn) != nil || withdrawn.State != "withdrawn" {
		t.Fatalf("withdraw the child's last report = %d %s, want 200 withdrawn", status, body)
	}
	stillOpen := func(when string) {
		t.Helper()
		got := r.restartStateOf(child)
		if got.issue.Phase != phase.Implementing || got.issue.Generation != 2 || got.issue.NextChange != 2 ||
			got.pull != nil || got.defect(defect).WithdrawnAt == nil || !reflect.DeepEqual(r.stepStartsOfGeneration(child, 2), starts) ||
			!reflect.DeepEqual(got.plan, before.plan) || !reflect.DeepEqual(got.gates, before.gates) || !reflect.DeepEqual(got.phases, before.phases) {
			t.Fatalf("the child's change ended %s: issue %+v, defect %+v, pull %+v, starts %v; want change 2 still implementing with no new start or pull request",
				when, got.issue, got.defect(defect), got.pull, r.stepStartsOfGeneration(child, 2))
		}
	}
	stillOpen("at withdrawal without a fresh read")
	var queuedReads int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'close_read'`,
		child).Scan(&queuedReads); err != nil || queuedReads != 1 {
		t.Fatalf("the withdrawal's queued close reads = %d, %v, want one", queuedReads, err)
	}
	// Deliver outbox replies through the running daemon's configured handlers.
	applyRead := func(id string, fact intake.CloseChecksRead) { r.applyChildCheckRead(child, id, fact) }
	passing := record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: child, Checks: []dispatch.CheckBlock{{
		BlockID: "c-after", When: dispatch.CheckAfterMerge, PassStands: dispatch.PassStands{Answer: dispatch.PassStandsYes},
		ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: before.issue.Merge.SHA}},
	}}}}
	stale := passing
	stale.Results.Checks = slices.Clone(passing.Results.Checks)
	stale.Results.Checks[0].ComparedWith = []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: strings.Repeat("5", 40)}}
	reads := []struct {
		name string
		fact intake.CloseChecksRead
	}{
		{name: "a passing read that names an earlier merge", fact: intake.CloseChecksRead{Issue: child, Generation: 2, Answer: &stale}},
		{name: "a failed read of this generation", fact: intake.CloseChecksRead{Issue: child, Generation: 2,
			Failure: "Dispatch did not answer the check read"}},
	}
	for n, read := range reads {
		applyRead(strconv.Itoa(n), read.fact)
		stillOpen("after " + read.name)
	}
	if queuedRead == 0 {
		applyRead("fresh", intake.CloseChecksRead{Issue: child, Generation: 2, Answer: &passing})
	} else {
		r.finishChildChangeWithQueuedRead(child, queuedRead, before.issue.Generation)
	}
	r.waitPhaseOf(child, phase.Verifying)
	ended := r.restartStateOf(child)
	endedStarts := r.stepStartsOfGeneration(child, 2)
	if ended.issue.Generation != 2 || ended.issue.NextChange != 0 || ended.issue.Status != "testing" || ended.pull != nil ||
		ended.issue.Merge != before.issue.Merge || !reflect.DeepEqual(endedStarts, []string{fmt.Sprintf("%s step 1 starts 1 run ended", task)}) ||
		len(ended.plan.Tasks) != 1 || ended.plan.Tasks[0].Task != task || ended.plan.Tasks[0].Counts.Pass != pass || ended.plan.Tasks[0].State != record.TaskDone {
		t.Fatalf("the fresh read's final transition = %+v, task %+v, pull %+v, starts %v; want verifying at generation 2 with no change or new pull request, "+
			"task %s done at pass %d, its one start ended and no new pull request", ended.issue, ended.plan.Tasks, ended.pull, endedStarts, task, pass)
	}
}

// runningChildIdentity compares durable work identity, not status echo progress.
func (r *ownerStepsRig) runningChildIdentity(child string, before restartState, starts []string, when string) {
	r.t.Helper()
	got := r.restartStateOf(child)
	if got.issue.Tree != before.issue.Tree || got.issue.Generation != before.issue.Generation ||
		got.issue.NextChange != before.issue.NextChange || got.issue.NextChanges != before.issue.NextChanges ||
		got.issue.NextChangeFollows != before.issue.NextChangeFollows || got.issue.Phase != phase.Implementing ||
		got.issue.Merge != before.issue.Merge || !reflect.DeepEqual(got.plan, before.plan) ||
		!reflect.DeepEqual(got.gates, before.gates) || !reflect.DeepEqual(got.phases, before.phases) ||
		!reflect.DeepEqual(got.defects, before.defects) || got.pull != nil || !reflect.DeepEqual(r.stepStartsOfGeneration(child, before.issue.Generation), starts) {
		task := before.plan.Tasks[0]
		r.t.Fatalf("running-child identity changed %s: issue %+v, plan %+v, gates %+v, phases %+v, defects %+v, starts %v; "+
			"want generation/change %d, original task %s/pass %d, phase entries, gates, carried report and persistent starts",
			when, got.issue, got.plan, got.gates, got.phases, got.defects, r.stepStartsOfGeneration(child, before.issue.Generation),
			before.issue.Generation, task.Task, task.Counts.Pass)
	}
}

// applyChildCheckRead delivers and checks an outbox reply through the booted daemon.
func (r *ownerStepsRig) applyChildCheckRead(child, id string, fact intake.CloseChecksRead) {
	t := r.t
	t.Helper()
	fact.ReadAt = time.Now().UTC().Truncate(time.Microsecond)
	result, err := r.apply(context.Background(), "outbox", "identity-read:"+child+":"+id, fact)
	if err != nil || result.Duplicate || result.Unspent {
		t.Fatalf("apply check read %s = %+v, %v, want a newly applied fact", id, result, err)
	}
	if result.Refusal != nil {
		t.Fatalf("apply check read %s: refused %+v", id, *result.Refusal)
	}
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		read, err := r.records.NewestCheckRead(ctx, tx, child)
		if err != nil {
			return err
		}
		if read == nil || read.Generation != fact.Generation || !read.ReadAt.Equal(fact.ReadAt) || read.Failure != fact.Failure {
			return fmt.Errorf("stored check read = %+v, want generation %d at %s with failure %q",
				read, fact.Generation, fact.ReadAt, fact.Failure)
		}
		return nil
	}); err != nil {
		t.Fatalf("check read %s did not become the newest read: %v", id, err)
	}
}

// finishChildChangeWithQueuedRead releases the old queued work, not a replacement fact.
// Later reads stay held so the end in verifying can be inspected before closing the issue.
func (r *ownerStepsRig) finishChildChangeWithQueuedRead(child string, row int64, generation uint64) {
	t := r.t
	t.Helper()
	var queuedGeneration uint64
	var unleased bool
	if err := r.st.Pool().QueryRow(context.Background(), `select (payload->>'generation')::bigint, lease_until is null
		from outbox where id = $1 and issue = $2 and kind = 'close_read'`, row, child).Scan(&queuedGeneration, &unleased); err != nil {
		t.Fatalf("the original queued close read did not survive to withdrawal: %v", err)
	}
	if queuedGeneration+1 != generation || !unleased {
		t.Fatalf("the retained close read %d names generation %d, unleased %t, want the prior generation %d unleased",
			row, queuedGeneration, unleased, generation-1)
	}
	released := time.Now().UTC().Truncate(time.Microsecond)
	r.heldOutbox.releaseRow(row)
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the original queued close read to execute and apply its real reply", func() bool {
		var applied bool
		if err := r.st.Pool().QueryRow(context.Background(), `select exists(select 1 from processed_events
			where source = 'outbox' and event_id like $1)`, fmt.Sprintf("close-read:%s:%d:%%", child, row)).Scan(&applied); err != nil {
			t.Fatal(err)
		}
		return applied
	})
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		read, err := r.records.NewestCheckRead(ctx, tx, child)
		if err != nil {
			return err
		}
		if read == nil || read.Generation != generation || read.ReadAt.Before(released) || read.Failure != "" || len(read.Answer) == 0 {
			return fmt.Errorf("stored read %+v, want generation %d read after release %s with an answer and no failure",
				read, generation, released)
		}
		return nil
	}); err != nil {
		t.Fatalf("queued-read generation capture: %v", err)
	}
}

// createRunningChildChange starts at a settled merge and lets a check read create the change.
// Status work stays unleased until the real gate opening has promoted the child.
func (r *ownerStepsRig) createRunningChildChange(held bool) (string, int64, int64) {
	t := r.t
	t.Helper()
	child, defect := r.seedMergedChildForChange()
	prior := r.restartStateOf(child)
	passing := record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: child, Checks: []dispatch.CheckBlock{{
		BlockID: "c-after", When: dispatch.CheckAfterMerge, PassStands: dispatch.PassStands{Answer: dispatch.PassStandsYes},
		ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: prior.issue.Merge.SHA}},
	}}}}
	// A read of an earlier merge asks the real judge to queue its retry at N.
	// The same unleased row must survive creation and later execute at N+1.
	stale := passing
	stale.Results.Checks = slices.Clone(passing.Results.Checks)
	stale.Results.Checks[0].ComparedWith = []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: strings.Repeat("5", 40)}}
	r.applyChildCheckRead(child, "await-create", intake.CloseChecksRead{Issue: child, Generation: prior.issue.Generation, Answer: &stale})
	var queuedRead int64
	if err := r.st.Pool().QueryRow(context.Background(), `select id from outbox where issue = $1 and kind = 'close_read'
		and (payload->>'generation')::bigint = $2 and lease_until is null`, child, prior.issue.Generation).Scan(&queuedRead); err != nil {
		t.Fatalf("the verifying child's real queued read at generation %d: %v", prior.issue.Generation, err)
	}
	generation, changes := prior.issue.Generation+1, prior.issue.NextChanges+1
	createdIdentity := func(when string) restartState {
		t.Helper()
		got := r.restartStateOf(child)
		if got.issue.Generation != generation || got.issue.NextChange != generation || got.issue.NextChanges != changes ||
			got.issue.Tree != prior.issue.Tree || got.issue.NextChangeFollows != prior.issue.NextChangeFollows ||
			got.issue.Merge != prior.issue.Merge || got.defect(defect).CarriedBy != generation ||
			!got.defect(defect).Open() || !reflect.DeepEqual(got.gates, prior.gates) || got.pull != nil {
			t.Fatalf("created-child responsibility changed %s: issue %+v, defect %+v, gates %+v, pull %+v; "+
				"want generation/change %d, count %d, carried report and retained merge/follows/gates",
				when, got.issue, got.defect(defect), got.gates, got.pull, generation, changes)
		}
		return got
	}
	slots := func() []string {
		t.Helper()
		rows, err := r.st.Pool().Query(context.Background(), `select issue from slots order by issue`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var keys []string
		for rows.Next() {
			var key string
			if err := rows.Scan(&key); err != nil {
				t.Fatal(err)
			}
			keys = append(keys, key)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return keys
	}
	var holders []string
	if held {
		holders = []string{r.issues[1].key}
		if got := slots(); r.cfg.AdmissionCap != 1 || !reflect.DeepEqual(got, holders) {
			t.Fatalf("held-capacity setup: cap %d, slots %v, want cap 1 full with %v", r.cfg.AdmissionCap, got, holders)
		}
	}
	r.heldOutbox.hold(child, record.OutboxKindDispatchStatus)
	r.applyChildCheckRead(child, "create", intake.CloseChecksRead{Issue: child, Generation: prior.issue.Generation, Answer: &passing})
	created := createdIdentity("after the creation read")
	var oldReadKept bool
	if err := r.st.Pool().QueryRow(context.Background(), `select exists(select 1 from outbox
		where id = $1 and kind = 'close_read' and (payload->>'generation')::bigint = $2 and lease_until is null)`,
		queuedRead, prior.issue.Generation).Scan(&oldReadKept); err != nil || !oldReadKept {
		t.Fatalf("creation replaced or relabelled the old queued read %d: kept %t, %v", queuedRead, oldReadKept, err)
	}
	var todoRows int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox
		where issue = $1 and kind = 'dispatch_status' and payload->>'status' = 'todo' and lease_until is null`,
		child).Scan(&todoRows); err != nil || todoRows != 1 {
		t.Fatalf("the creation's deferred todo rows = %d, %v, want one unleased real status write", todoRows, err)
	}
	if held {
		if created.issue.Phase != phase.Admitted || len(r.stepStartsOfGeneration(child, generation)) != 0 {
			t.Fatalf("the full-cap creation = %+v, starts %v, want admitted with no implementation start", created.issue, r.stepStartsOfGeneration(child, generation))
		}
		const obsoleteTask = "This obsolete planner start must finish before capacity frees."
		var row int64
		if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if err := workflow.StartOrOwe(ctx, tx, r.records, child, record.SuperviseRequest{Op: "start", Tree: r.key,
				Role: claim.RolePlanner, Generation: generation, Phase: phase.Planning, Task: obsoleteTask, Entry: 1}, time.Now().UTC()); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'supervise'
				and payload->>'task' = $2 and payload->>'needsSlot' = 'true' and lease_until is null`, child, obsoleteTask).Scan(&row)
		}); err != nil {
			t.Fatalf("queue the exact unleased slot-held planner start: %v", err)
		}
		result, err := r.apply(context.Background(), "controller", "retire-planner:"+child, intake.ControllerTick{})
		if err != nil || result.Duplicate || result.Unspent || result.Refusal != nil {
			t.Fatalf("the full-cap admission pass = %+v, %v, want an applied controller fact", result, err)
		}
		var remains bool
		if err := r.st.Pool().QueryRow(context.Background(), `select exists(select 1 from outbox where id = $1)`, row).Scan(&remains); err != nil {
			t.Fatal(err)
		}
		if remains {
			t.Fatalf("held-capacity exact-row-finished: obsolete planner row %d remains after the full-cap admission pass, before capacity frees", row)
		}
		after := createdIdentity("after the full-cap admission pass")
		if after.issue.Phase != phase.Admitted || !reflect.DeepEqual(after.plan, created.plan) ||
			!reflect.DeepEqual(after.phases, created.phases) || !reflect.DeepEqual(slots(), holders) || len(r.stepStartsOfGeneration(child, generation)) != 0 {
			t.Fatalf("the fenced-start repair changed admitted work: issue %+v, plan %+v, phases %+v, slots %v, starts %v",
				after.issue, after.plan, after.phases, slots(), r.stepStartsOfGeneration(child, generation))
		}
		r.person(http.MethodPatch, "/api/v1/issues/"+r.issues[1].key, map[string]string{"status": "done"}, http.StatusOK, nil)
	}
	r.waitPhaseOf(child, phase.Implementing)
	promoted := createdIdentity("after gate opening")
	starts := r.stepStartsOfGeneration(child, generation)
	if want := []string{planwords.DefaultTask + " step 1 starts 1 run open"}; !reflect.DeepEqual(starts, want) ||
		promoted.plan == nil || promoted.plan.Version.Source != record.PlanSourceDefault ||
		len(promoted.plan.Tasks) != 1 || promoted.plan.Tasks[0].Task != planwords.DefaultTask ||
		promoted.plan.Tasks[0].Counts.Pass != 0 || promoted.plan.Tasks[0].State != record.TaskRunning ||
		promoted.plan.Tasks[0].Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
		t.Fatalf("the gate opening = %+v, plan %+v, starts %v, want one default implementation at step 1 pass 0",
			promoted.issue, promoted.plan, starts)
	}
	// The event log supplies the actual daemon actor, session and sequence.
	// No status work for the child could run before this post-gate baseline.
	client := dispatch.New(r.dispatch.base, api.DaemonAPIVersion(), dispatch.BearerTransport(r.dispatch.token, nil))
	r.heldOutbox.releaseKind(child, record.OutboxKindDispatchStatus)
	var echo intake.DispatchIssue
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the creation's real delayed todo echo to be consumed after gate opening", func() bool {
		for _, event := range issueFactsOf(loggedEventsAfter(t, client, child, promoted.issue.LastDispatchSeq)) {
			if event.Status == "todo" {
				echo = event
				break
			}
		}
		return echo.Seq > promoted.issue.LastDispatchSeq && readIssue(t, r.st.Pool(), child).LastDispatchSeq >= echo.Seq
	})
	if !echo.DaemonActor || echo.ActorSession != "" {
		t.Fatalf("the delayed creation echo = %+v, want Dispatch's daemon actor with no session", echo)
	}
	r.runningChildIdentity(child, promoted, starts, "after delayed creation todo echo")
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the creation's status work and reassertion echoes to settle", func() bool {
		shown, err := client.IssueRow(context.Background(), child)
		if err != nil {
			t.Fatal(err)
		}
		newest := r.newestIssueEventSeq(child)
		got := readIssue(t, r.st.Pool(), child)
		return shown.Status == "in_progress" && newest > echo.Seq &&
			got.Status == "in_progress" && got.DispatchStatus == "in_progress" && got.LastDispatchSeq >= newest
	})
	r.runningChildIdentity(child, promoted, starts, "after delayed creation reassertion and echo")
	for _, call := range r.rt.Calls() {
		if call.Spec.Issue == child && call.Spec.Role == claim.RolePlanner && (call.Method == "Spawn" || call.Method == "Resume") {
			t.Fatalf("the obsolete planner started: %+v", call)
		}
	}
	return child, defect, queuedRead
}

// seededChild is a child Dispatch filed for the rig's root, as its answer names it.
type seededChild struct {
	createdIssue
	PrimaryArtifactID string `json:"primary_artifact_id"`
}

// seededChildOnBoard files a child of the rig's root titled title, with a spec, and moves it to
// status with the legion label once plan, where it is set, has given it its plan document, whose
// artifact it answers. The child's close reads are held before it enters the daemon's store: the
// test delivers their answers itself, while status writes and their echoes still run.
func (r *ownerStepsRig) seededChildOnBoard(title, status string, plan func(key string) string) (seededChild, string) {
	r.t.Helper()
	var child seededChild
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": title,
		"parent": r.key, "spec": "Keep the retry within its budget.\n"}, http.StatusCreated, &child)
	r.heldOutbox.hold(child.Key, record.OutboxKindCloseRead)
	artifact := ""
	if plan != nil {
		artifact = plan(child.Key)
	}
	r.person(http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"status": status, "labels": []string{"legion"}}, http.StatusOK, &child.createdIssue)
	return child, artifact
}

// putSeededChild records issue as a seeded child stands: the issue with its retained merge
// snapshot, its approved design gate, plan and run entry, and defect, whose id it answers. Each of
// tasks is given waiting (recordtest.PutPlan), the seed starts it and puts it where issue's phase
// stands, with the runs of its walk (recordtest.SeedAt), and refuses a branch the task names that
// the start did not give it; the counts the task names are then written as its walk keeps them
// (record.Store.PutReturnCounts).
func (r *ownerStepsRig) putSeededChild(ctx context.Context, tx pgx.Tx, issue record.Issue, gate string, plan record.PlanVersion,
	tasks []record.PlanTask, steps []record.PlanStep, row record.PhaseRow, from phase.Phase, defect record.Defect) (int64, error) {
	if err := recordtest.WriteIssue(ctx, tx, r.records, issue); err != nil {
		return 0, err
	}
	if wrote, err := r.records.PutMergeSnapshot(ctx, tx, issue.Key, issue.Merge); err != nil {
		return 0, err
	} else if !wrote {
		return 0, fmt.Errorf("the retained merge snapshot of %s was not stored", issue.Key)
	}
	approved := 1
	if err := r.records.PutGate(ctx, tx, record.DesignGate{Issue: issue.Key, ArtifactID: gate,
		LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true}); err != nil {
		return 0, err
	}
	given := make([]record.PlanTask, len(tasks))
	for i, task := range tasks {
		given[i] = record.PlanTask{Issue: task.Issue, Generation: task.Generation, Task: task.Task, PlanVersion: task.PlanVersion,
			BlockText: task.BlockText, Needs: task.Needs, Merges: task.Merges, StepsByDefault: task.StepsByDefault}
	}
	if err := recordtest.PutPlan(ctx, tx, r.records, plan, given, steps); err != nil {
		return 0, err
	}
	if _, err := recordtest.SeedAt(ctx, tx, r.records, issue, issue.Phase); err != nil {
		return 0, err
	}
	stored, err := r.records.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return 0, err
	}
	for _, task := range tasks {
		seeded, ok := stored.TaskOf(task.Task)
		switch {
		case !ok:
			return 0, fmt.Errorf("the plan of %s at generation %d holds no task %s after its seed", issue.Key, issue.Generation, task.Task)
		case task.Branch != "" && seeded.Branch != task.Branch:
			return 0, fmt.Errorf("the seed of %s gave task %s the branch %q, want %q", issue.Key, task.Task, seeded.Branch, task.Branch)
		}
		if err := r.records.PutReturnCounts(ctx, tx, task.Issue, task.Generation, task.Task, task.Counts); err != nil {
			return 0, err
		}
	}
	if err := r.records.PutPhase(ctx, tx, row); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `update step_starts set entry = $4, entry_task = $5, entry_from = $6, started_at = $7
		where issue = $1 and generation = $2 and role = $3 and starts = (
			select max(starts) from step_starts where issue = $1 and generation = $2 and role = $3)`,
		issue.Key, issue.Generation, row.Role, row.Entry, row.EntryTask, from, row.EntryRaisedAt); err != nil {
		return 0, err
	}
	return r.records.PutDefect(ctx, tx, defect)
}

// seedMergedChildForChange records a verifying child whose merger completion is settled.
// Its old task and phase facts must not become the new generation's implementation.
func (r *ownerStepsRig) seedMergedChildForChange() (string, int64) {
	t := r.t
	t.Helper()
	const title = "A merged child needing a next change"
	child, _ := r.seededChildOnBoard(title, "testing", nil)
	root, now := r.key, time.Now().UTC().Truncate(time.Microsecond)
	var defect int64
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue := record.Issue{Key: child.Key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: root, Parent: &root,
			Project: r.cfg.Project, Title: title, Phase: phase.Verifying, Generation: 1,
			NextChanges: 0, NextChangeFollows: r.number + 1, NextChangeFollowsRepo: liveRepo, Status: "testing", DispatchStatus: "testing",
			Rank: child.Rank, LastDispatchSeq: child.LastSeq, HandedOver: true, MergerCompletionOwed: false,
			Merge: record.Merge{Repo: liveRepo, Number: r.number + 1, Base: "main", Head: stepRecordsHead,
				SHA: strings.Repeat("6", 40), MergedAt: now}}
		issue.CloseWait, _ = json.Marshal(record.StoredWait{Entered: now, EnteredGeneration: issue.Generation})
		var err error
		defect, err = r.putSeededChild(ctx, tx, issue, child.PrimaryArtifactID,
			record.PlanVersion{Issue: child.Key, Generation: 1, Version: 1, Source: record.PlanSourceOwner, GivenBy: r.token(claim.RoleArchitect), GivenAt: now},
			[]record.PlanTask{{Issue: child.Key, Generation: 1, Task: "old", PlanVersion: 1, BlockText: "The merged work.",
				Counts: record.ReturnCounts{Pass: 3}, Branch: claim.IssueBranch(child.Key)}},
			[]record.PlanStep{{Issue: child.Key, Generation: 1, Task: "old", Position: 1, Role: "implementer",
				Type: planwords.TypeImplementation, Agent: "implementer"}},
			record.PhaseRow{Issue: child.Key, Role: claim.RoleMerger, Claim: r.tokenOf(child.Key, claim.RoleMerger), Entry: 7,
				EntryTask: "The settled merge.", StepTask: "old", StepPlace: 1, EntryRaisedAt: now}, phase.Merging,
			record.Defect{Issue: child.Key, Generation: 1, Kind: record.DefectKindDefect, Text: "The retry exceeds its budget.",
				Role: claim.RoleMerger, Head: stepRecordsHead, ReportedAt: now})
		return err
	}); err != nil {
		t.Fatalf("seed the merged verifying child: %v", err)
	}
	// Verifying uses Dispatch's testing status. Observe the real board before arming its hold.
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the merged child's verifying status in Dispatch and the record", func() bool {
		var shown struct {
			Status string `json:"status"`
		}
		if err := r.personRead("/api/v1/issues/"+child.Key, &shown); err != nil {
			t.Fatal(err)
		}
		got := readIssue(t, r.st.Pool(), child.Key)
		return shown.Status == "testing" && got.Phase == phase.Verifying && got.LastDispatchSeq >= child.LastSeq
	})
	return child.Key, defect
}

// seedRunningChildChange records the running child shape under the rig's live root.
// The child has its old merge, one carried report, a task and gate, and one persistent start.
func (r *ownerStepsRig) seedRunningChildChange() (string, int64) {
	r.t.Helper()
	const title = "A child on its next change"
	child, artifact := r.seededChildOnBoard(title, "in_progress", func(key string) string {
		return r.documentOf(key, "plan.md", planOf("implementer", "reviewer"))
	})
	root, now := r.key, time.Now().UTC().Truncate(time.Microsecond)
	var defect int64
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue := record.Issue{Key: child.Key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: root, Parent: &root,
			Project: r.cfg.Project, Title: title, Phase: phase.Implementing, Generation: 2, NextChange: 2,
			NextChanges: 1, NextChangeFollows: r.number + 1, NextChangeFollowsRepo: liveRepo, Status: "in_progress", DispatchStatus: "in_progress",
			Rank: child.Rank, LastDispatchSeq: child.LastSeq, HandedOver: true,
			Merge: record.Merge{Repo: liveRepo, Number: r.number + 1, Base: "main", Head: stepRecordsHead,
				SHA: strings.Repeat("6", 40), MergedAt: now.Add(-time.Hour)}}
		issue.CloseWait, _ = json.Marshal(record.StoredWait{Entered: now, EnteredGeneration: issue.Generation})
		var err error
		defect, err = r.putSeededChild(ctx, tx, issue, child.PrimaryArtifactID,
			record.PlanVersion{Issue: child.Key, Generation: 2, Version: 1, ArtifactID: artifact,
				Source: record.PlanSourceOwner, GivenBy: r.token(claim.RoleArchitect), GivenAt: now},
			[]record.PlanTask{{Issue: child.Key, Generation: 2, Task: "a", PlanVersion: 1, BlockText: "Keep the retry within its budget.",
				Counts: record.ReturnCounts{Pass: 3}, Branch: claim.IssueBranch(child.Key)}},
			[]record.PlanStep{
				{Issue: child.Key, Generation: 2, Task: "a", Position: 1, Role: "implementer", Type: planwords.TypeImplementation, Agent: "implementer"},
				{Issue: child.Key, Generation: 2, Task: "a", Position: 2, Role: "reviewer", Type: planwords.TypeReview, Agent: "reviewer"},
			},
			record.PhaseRow{Issue: child.Key, Role: claim.RoleImplementer, Claim: r.tokenOf(child.Key, claim.RoleImplementer),
				Entry: 7, EntryTask: "Continue the child's existing implementation.", StepTask: "a", StepPlace: 1,
				EntryRaisedAt: now}, phase.Admitted,
			record.Defect{Issue: child.Key, Generation: 1, Kind: record.DefectKindDefect, Text: "The retry exceeds its budget.",
				Role: claim.RoleMerger, Head: stepRecordsHead, ReportedAt: now, CarriedBy: 2})
		return err
	}); err != nil {
		r.t.Fatalf("seed the running child's next change: %v", err)
	}
	return child.Key, defect
}
