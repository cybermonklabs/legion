package daemon

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

func TestCIFailureDuringRetroAndMergeWaitsForTheMerger(t *testing.T) {
	r, client := newAttestationRig(t)
	provider := attestationProvider(r)
	// Serve the scratch provider's CI event record without running the lane backfill.
	if _, err := provider.Exec(t.Context(), `insert into ci_lane_controls
		(generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control, serving, backfill_completed_at)
		values (1, 'activate', 'event-fixture', 'event-fixture', now() - interval '1 hour', 0, 0, 'lane-control:1:event-fixture', '{}', true, now())`); err != nil {
		t.Fatalf("activate the scratch CI event record: %v", err)
	}
	base := r.repo.Head(t, "main")
	verification := r.document("verification.md", `:::check{#joined-proof when="before_merge" surface="cli" negative_control="A broken build fails." ci_check="build"}
The change builds.
:::
`)
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#work role="implementer" merges="true" workspace="worktree"}
Implement the change.
:::

:::plan_task{#review role="reviewer" attests=%q}
Review the change.
:::
`, "dispatch://"+r.key+"/artifact/plan-md#b-work"))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the plan = %d %s", status, body)
	}
	approveTypedPlan(r)

	work := takeAttestationTask(r, client, "work", claim.RoleImplementer, base, 0)
	branchMatch := briefBranch.FindStringSubmatch(work.message)
	if len(branchMatch) != 2 {
		t.Fatalf("the implementer's prompt names no branch: %q", work.message)
	}
	branch := branchMatch[1]
	head := r.repo.Commit(t, branch, map[string]string{"change.txt": "the change\n"}, "Implement the change")
	_, pull := attestationPull(r, branch, head, base)
	if _, err := provider.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, array['build'], now())`, liveRepo, base); err != nil {
		t.Fatalf("record main's required build: %v", err)
	}
	requireProjectFixes := func(want int) {
		t.Helper()
		var project string
		var fixes int
		err := provider.QueryRow(t.Context(), `select p.key, count(f.fix)
			from projects p join issues i on i.project_key = p.key
			left join workflow_task_ci_failures f on f.issue_key = i.key
			where i.key = $1 group by p.key`, r.key).Scan(&project, &fixes)
		if err != nil || project != r.cfg.Project || fixes != want {
			t.Fatalf("Dispatch project %s records %d CI fixes for %s (%v), want %d in %s", project, fixes, r.key, err, want, r.cfg.Project)
		}
	}
	work.submit(t, client, report.Facts{Summary: "Implemented the change.", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pull}})
	work.worker.endTurn()
	review := takeAttestationTask(r, client, "review", claim.RoleReviewer, head, pull)
	review.submit(t, client, report.Facts{Summary: "Reviewed the change.", Commit: head, Verdict: "pass", Body: "{}"})
	review.worker.endTurn()

	view := readTypedPlan(t, client, r.key)
	workSlot := typedPlanSlot(t, view, "work")
	retroID := fmt.Sprintf("generated/retro/%d/%s", view.Plan.Generation, workSlot.Key)
	mergerID := fmt.Sprintf("generated/merger/%d/%s", view.Plan.Generation, workSlot.Key)
	retro := takeAttestationTask(r, client, retroID, claim.RoleRetro, head, pull)
	before := readTypedPlan(t, client, r.key)
	requireMergerWaiting := func(view dispatch.WorkflowSnapshot) {
		t.Helper()
		for _, slot := range view.Tasks {
			if slot.ID == mergerID && (slot.Attempt != "" || slot.LaunchReady) {
				t.Fatalf("the merger acquired the pull before required CI passed: %+v", slot)
			}
		}
	}
	requireMergerWaiting(before)
	requireAttestationInputs(t, before, retro.start.Run, []dispatch.WorkflowInput{{Attempt: work.start.Run}, {Attempt: review.start.Run}})
	t.Logf("retrospective %s is bound to open pull #%d at %s before the merger is taken", retro.start.Run, pull, head)
	recordOutboxWrites(t, r.st.Pool())

	publish := func(run int, conclusion, state, reason string) {
		t.Helper()
		recordRetroCI(t, provider, r.key, head, branch, run, conclusion)
		var observed []dispatch.WorkflowCheckSet
		if !testwait.Holds(10*time.Second, 50*time.Millisecond, func() bool {
			observed = readTypedPlan(t, client, r.key).Checks
			return slices.ContainsFunc(observed, func(set dispatch.WorkflowCheckSet) bool {
				return set.Current && set.Repository == liveRepo && set.Head == head && slices.ContainsFunc(set.Checks, func(check dispatch.WorkflowCheck) bool {
					return check.ID == attestationCheck && check.State == state && (reason == "" || check.Reason == reason) && check.CI == conclusion && check.Cursor > 0
				})
			})
		}) {
			var details any
			r.person(http.MethodGet, "/api/v2/issues/"+r.key+"/checks?at="+head, nil, http.StatusOK, &details)
			t.Fatalf("the check did not settle CI %s at %s: %+v. Check details: %+v", conclusion, head, observed, details)
		}
	}
	workLaunches := launchesOfToken(r.rt, work.worker.token)
	grantedFix := func(failure dispatch.WorkflowCIFailure) bool { return failure.Fix != "" }
	requireHeld := func(stage string, beforeReport bool) dispatch.WorkflowSnapshot {
		t.Helper()
		view := readTypedPlan(t, client, r.key)
		if !slices.ContainsFunc(view.PullRequests, func(p dispatch.WorkflowPull) bool {
			return p.Repository == liveRepo && p.Number == pull && p.Head == head && p.State == "open"
		}) {
			t.Fatalf("%s: pull #%d is not open at %s: %+v", stage, pull, head, view.PullRequests)
		}
		slot := typedPlanSlot(t, view, "work")
		launches := launchesOfToken(r.rt, work.worker.token) - workLaunches
		if slot.Attempt != work.start.Run || launches != 0 || slices.ContainsFunc(view.CIFailures, grantedFix) ||
			beforeReport && (len(view.CIFailures) != 0 || len(view.FailureRounds) != 0) {
			t.Fatalf("%s: Dispatch selected attempt %s (original %s), recorded CI failures %+v and %d failure rounds, and the daemon started %d more implementer processes",
				stage, slot.Attempt, work.start.Run, view.CIFailures, len(view.FailureRounds), launches)
		}
		requireProjectFixes(0)
		t.Logf("%s: zero fixes and zero implementer starts for the open pull #%d at %s", stage, pull, head)
		return view
	}

	publish(1, "failure", "no", "fail")
	held := requireHeld("retro bound, merger not taken", true)
	if a := attestationAttempt(t, held, retro.start.Run); !a.Current || a.Report != nil || len(a.Launches) != 1 || a.Launches[0].Retired {
		t.Fatalf("the retrospective was not active at the failure: %+v", a)
	}
	requireMergerWaiting(held)
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the failure notice for the implementer during retro", func() bool {
		var count int
		err := r.st.Pool().QueryRow(t.Context(), `select count(*) from outbox_written where issue = $1 and kind = $2
			and payload->>'role' = $3 and position($4 in payload->>'body') > 0
			and position($5 in payload->>'body') > 0`, r.key, string(record.OutboxKindRoleMessage), work.worker.token, head, attestationCheck).Scan(&count)
		if err != nil || count > 1 {
			t.Fatalf("read the implementer's CI notices: %d (%v)", count, err)
		}
		return count == 1
	})

	// The required check has to pass before a merger can take the open pull.
	publish(2, "success", "yes", "")
	merger := takeAttestationTask(r, client, mergerID, claim.RoleMerger, head, pull)
	publish(3, "failure", "no", "fail")
	merging := requireHeld("merger bound, before its report", true)
	if a := attestationAttempt(t, merging, merger.start.Run); !a.Current || a.Report != nil || len(a.Launches) != 1 || a.Launches[0].Retired {
		t.Fatalf("the merger was not active at the failure: %+v", a)
	}
	decision := merger.submit(t, client, report.Facts{Summary: "The required build failed on the assigned pull.",
		Commit: head, Verdict: "fail", FailedTasks: []string{workSlot.Key}})
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the daemon to settle the merger's launch from the accepted report", func() bool {
		launch, err := r.st.ReadTaskLaunch(t.Context(), merger.saved.TaskLaunch, merger.saved.TeamRun)
		if err != nil {
			t.Fatalf("read the daemon's merger launch %s/%d: %v", merger.start.Run, merger.start.Launch, err)
		}
		return launch.Settled
	})
	reported := requireHeld("merger reported failure, worker still running", false)
	if len(reported.CIFailures) != 1 || reported.CIFailures[0].Source != work.start.Run ||
		reported.CIFailures[0].Repository != liveRepo || reported.CIFailures[0].Head != head ||
		reported.CIFailures[0].Check != attestationCheck || reported.CIFailures[0].Round == "" {
		t.Fatalf("after the merger's report %s, want only the pending check %s at %s for %s, got %+v",
			decision.ID, attestationCheck, head, work.start.Run, reported.CIFailures)
	}
	pending := reported.CIFailures[0]
	a := attestationAttempt(t, reported, merger.start.Run)
	if a.Report == nil || a.Report.ID != decision.ID || !slices.ContainsFunc(a.Launches, func(launch dispatch.WorkflowLaunch) bool {
		return launch.Number == merger.start.Launch && launch.Session == merger.saved.Session &&
			!launch.Retired && launch.EndedAt == nil && launch.ScopeEndedAt == nil
	}) {
		t.Fatalf("the merger's report %s did not stand on its running launch %s/%d: %+v",
			decision.ID, merger.start.Run, merger.start.Launch, a)
	}
	merger.worker.waitState(supervise.StateWorking)

	merger.worker.endTurn()
	endedAt := time.Now().UTC().Truncate(time.Microsecond)
	r.rt.Emit(runtime.Observation{Locator: *merger.saved.ProcessLocator, Kind: runtime.Gone, At: endedAt})
	merger.worker.closeConn()

	var settled dispatch.WorkflowSnapshot
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to record the merger's exact launch end and return its work", func() bool {
		settled = readTypedPlan(t, client, r.key)
		a := attestationAttempt(t, settled, merger.start.Run)
		ended := slices.ContainsFunc(a.Launches, func(launch dispatch.WorkflowLaunch) bool {
			return launch.Number == merger.start.Launch && launch.Session == merger.saved.Session &&
				launch.EndedAt != nil && launch.EndedAt.Equal(endedAt)
		})
		id := typedPlanSlot(t, settled, "work").Attempt
		if !ended && (id != work.start.Run || slices.ContainsFunc(settled.CIFailures, grantedFix)) {
			t.Fatalf("Dispatch returned %s before recording merger launch %s/%d ended at %s: work %s, fixes %+v, launches %+v",
				work.start.Run, merger.start.Run, merger.start.Launch, endedAt, id, settled.CIFailures, a.Launches)
		}
		return ended && id != "" && id != work.start.Run
	})
	fixID := typedPlanSlot(t, settled, "work").Attempt
	fix := attestationAttempt(t, settled, fixID)
	mergerAttempt := attestationAttempt(t, settled, merger.start.Run)
	if fix.Previous != work.start.Run || fix.FixCheck != attestationCheck || len(settled.CIFailures) != 1 ||
		settled.CIFailures[0].Fix != fixID || settled.CIFailures[0].Source != work.start.Run || settled.CIFailures[0].Head != head ||
		settled.CIFailures[0].Repository != liveRepo || settled.CIFailures[0].Check != attestationCheck ||
		settled.CIFailures[0].Round != pending.Round ||
		mergerAttempt.Report == nil || mergerAttempt.Report.ID != decision.ID ||
		!slices.ContainsFunc(settled.FailureRounds, func(round dispatch.WorkflowFailureRound) bool {
			return round.ID == settled.CIFailures[0].Round && slices.Contains(round.Members, merger.start.Run) &&
				slices.Contains(round.Reports, decision.ID) && slices.Contains(round.Failed, work.start.Run)
		}) {
		t.Fatalf("the merger's receipt %s did not author the one return: fix %+v, failures %+v, rounds %+v, merger %+v",
			decision.ID, fix, settled.CIFailures, settled.FailureRounds, mergerAttempt)
	}
	requireProjectFixes(1)
	var returns int
	if err := provider.QueryRow(t.Context(), `select count(*) from workflow_task_take_requests
		where issue_key = $1 and task_key = $2 and return_digest is not null`, r.key, workSlot.Key).Scan(&returns); err != nil || returns != 1 {
		t.Fatalf("the daemon sent %d grouped Return requests for %s, want one after the merger ended: %v", returns, workSlot.Key, err)
	}
	if main := r.repo.Head(t, "main"); main != base {
		t.Fatalf("the merger returned the failed work but main moved from %s to %s", base, main)
	}
	t.Logf("merger session %s recorded receipt %s and returned %s once as %s", merger.saved.Session, decision.ID, work.start.Run, fixID)
}

// The scratch server has no GitHub delivery consumer. Record the completed provider run and its
// suite in the provider mirror, then let Dispatch's settler read them and publish the check state.
func recordRetroCI(t *testing.T, db *pgx.Conn, issue, head, branch string, run int, conclusion string) {
	t.Helper()
	delivery := fmt.Sprintf("build-%d", run)
	_, err := db.Exec(t.Context(), `with suite as (
		insert into ci_check_suites (check_suite_id, repository_id, repo, head_sha, app_id, app_slug,
		status, conclusion, head_branch, latest_check_runs_count, lists_pull_request, created_at, updated_at,
		completed_attempt, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		values ($1, $2, $3, $4, 15368, 'github-actions', 'completed', $5, $6, 1, true, now(), now(),
		1, now(), now(), $1, 1, $7) returning check_suite_id
	), workflow as (
		insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, head_branch,
		status, conclusion, run_started_at, updated_at, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		select $1, 1, check_suite_id, $3, $4, '.github/workflows/build.yml', 'pull_request', $6,
		'completed', $5, now(), now(), now(), now(), $1, 1, $7 from suite
	)
	insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name, app_id, app_slug,
	check_suite_id, status, conclusion, started_at, completed_at, html_url, first_stored_at,
	last_message_at, stream_seq, stream_epoch, delivery, listed_attempt)
	select $1, $2, $3, $4, 'build', 15368, 'github-actions', check_suite_id, 'completed', $5,
	now(), now(), $8, now(), now(), $1, 1, $7, 1 from suite`, run, attestationRepositoryID,
		liveRepo, head, conclusion, branch, delivery, fmt.Sprintf("https://github.com/%s/runs/%d", liveRepo, run))
	if err != nil {
		t.Fatalf("record provider build %d at %s: %v", run, head, err)
	}
	if _, err := db.Exec(t.Context(), `select check_states_owe($1)`, issue); err != nil {
		t.Fatalf("mark the provider build %d for settlement: %v", run, err)
	}
}
