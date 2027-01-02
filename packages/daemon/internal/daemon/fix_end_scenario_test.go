package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestFixEndScenario runs the cases of the CI fix rules for work with an implementer, and for a failure that no task
// holds, each on its own real Dispatch, daemon, repository and GitHub stand-in, whose pull request merge route refuses
// a head whose required build has not passed. Each case records provider CI runs at the heads they tested and reads
// the attempts, notices, launches and project totals that follow. The three tests after it run the cases whose work
// has no implementer of its own, one case each, so each fits its part's time.
func TestFixEndScenario(t *testing.T) {
	t.Parallel()
	runFixEndCases(t, []fixEndCase{
		{"A_pending_then_failed_job", fixEndPendingThenFailed},
		{"B_unchanged_fix_then_passing_job", fixEndUnchangedFixThenPass},
		{"D_failure_while_the_retro_runs", TestCIFailureDuringRetroAndMergeWaitsForTheMerger},
		{"fallback_architect_without_implementer_or_checker", fixEndArchitectFallback},
	})
}

// TestFixEndContainedScenario runs the case whose unmerged work reaches main only through a containing tester.
func TestFixEndContainedScenario(t *testing.T) {
	t.Parallel()
	runFixEndCases(t, []fixEndCase{{"C_containing_tester_returns_named_input", fixEndContainingTester}})
}

// TestFixEndRefusalScenario runs the case whose tester hears the merger's refusal before it names the failed input.
func TestFixEndRefusalScenario(t *testing.T) {
	t.Parallel()
	runFixEndCases(t, []fixEndCase{{"E_merger_refusal_reaches_the_tester_before_Q_returns", fixEndMergerRefusal}})
}

// TestFixEndDeliveryScenario runs the case whose checker names one of the two unmerged inputs it delivers.
func TestFixEndDeliveryScenario(t *testing.T) {
	t.Parallel()
	runFixEndCases(t, []fixEndCase{{"F_checker_names_one_unmerged_input", fixEndCheckerDelivery}})
}

type fixEndCase struct {
	name string
	run  func(*testing.T)
}

func runFixEndCases(t *testing.T, cases []fixEndCase) {
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.run(t)
		})
	}
}

const (
	fixEndCheck  = "build-proof"
	fixEndLogURL = "https://github.com/" + liveRepo + "/runs/"
	// fixEndWait bounds a wait that a planted fault can make fail, so the fault ends the case before the
	// binary's deadline and reads as a failure of its own assertion.
	fixEndWait = 30 * time.Second
)

// fixEndChecks selects the checks of a case's verification beside the required build.
type fixEndChecks uint8

const (
	// fixEndTested adds the check a tester records at the head it tested. A CI job does not decide a tester's
	// verdict, so a tester's report returns the inputs it names only when this check fails there.
	fixEndTested fixEndChecks = 1 << iota
	// fixEndReleased adds a required result after the merge.
	fixEndReleased
)

type fixEnd struct {
	t         *testing.T
	r         *tasksRig
	client    *dispatch.HTTPClient
	provider  *pgx.Conn
	base      string
	runs      int
	merges    *httptest.Server
	architect *stepClaimant
}

func newFixEnd(t *testing.T, want fixEndChecks, plan func(link func(...string) string) string) *fixEnd {
	t.Helper()
	return newFixEndOn(t, want, func(_ *tasksRig, link func(...string) string) string { return plan(link) }, nil)
}

// newFixEndOn lets the plan prepare the repository on the rig before it names its tasks, and lets bound wait on
// Dispatch between the plan's registration and its approval.
func newFixEndOn(t *testing.T, want fixEndChecks, plan func(r *tasksRig, link func(...string) string) string, bound func(r *tasksRig)) *fixEnd {
	t.Helper()
	r, client := newAttestationRig(t, "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=1s")
	f := &fixEnd{t: t, r: r, client: client, provider: attestationProvider(r), base: r.repo.Head(t, "main"), architect: r.worker(claim.RoleArchitect)}
	if _, err := f.provider.Exec(t.Context(), `insert into ci_lane_controls
		(generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control, serving, backfill_completed_at)
		values (1, 'activate', 'event-fixture', 'event-fixture', now() - interval '1 hour', 0, 0, 'lane-control:1:event-fixture', '{}', true, now())`); err != nil {
		t.Fatalf("activate the scratch CI event record: %v", err)
	}
	checks := ":::check{#" + fixEndCheck + ` when="before_merge" surface="cli" negative_control="A broken build fails." ci_check="build"}` +
		"\nThe change builds.\n:::\n"
	if want&fixEndTested != 0 {
		checks += "\n:::check{#" + attestationCheck + ` when="before_merge" surface="cli" run="check joined inputs" negative_control="A broken input fails the check."}` +
			"\nThe tested inputs work together.\n:::\n"
	}
	if want&fixEndReleased != 0 {
		checks += "\n:::check{#released when=\"after_merge\" surface=\"cli\" run=\"check the released build\"}\nThe merged build serves the change.\n:::\n"
	}
	verification := r.document("verification.md", checks)
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	link := func(ids ...string) string {
		links := make([]string, len(ids))
		for i, id := range ids {
			links[i] = "dispatch://" + r.key + "/artifact/plan-md#b-" + id
		}
		return strings.Join(links, " ")
	}
	if status, body := r.registerPlan(r.document("plan.md", plan(r, link)), 1); status != http.StatusOK {
		t.Fatalf("register the plan = %d %s", status, body)
	}
	if bound != nil {
		bound(r)
	}
	approveTypedPlan(r)
	if _, err := f.provider.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, array['build'], now())`, liveRepo, f.base); err != nil {
		t.Fatalf("record main's required build: %v", err)
	}
	recordOutboxWrites(t, r.st.Pool())
	merges := attestationProvider(r)
	f.merges = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		f.serveProtectedMerge(w, req, merges)
	}))
	t.Cleanup(f.merges.Close)
	return f
}

func (f *fixEnd) view() dispatch.WorkflowSnapshot {
	f.t.Helper()
	return readTypedPlan(f.t, f.client, f.r.key)
}

func (f *fixEnd) take(id string, role claim.Role, head string, pulls ...int) attestationTask {
	f.t.Helper()
	return takeAttestationTask(f.r, f.client, id, role, head, pulls...)
}

// tested records the tester's check at the head it tested, waits until Dispatch shows it there, and returns the result.
func (f *fixEnd) tested(head, verdict string) string {
	f.t.Helper()
	result := recordAttestationCheck(f.r, head, verdict)
	state, reason := "yes", ""
	if verdict == "fail" {
		state, reason = "no", "fail"
	}
	awaitAttestationCheck(f.r, f.client, head, state, reason)
	return result
}

// retract withdraws an earlier result of the tester's check, so that a new result at the same head decides it.
func (f *fixEnd) retract(result, reason string) {
	f.t.Helper()
	f.r.person(http.MethodPost, "/api/v1/results/"+result+"/retract", map[string]string{"reason": reason}, http.StatusCreated, nil)
}

func (f *fixEnd) branchOf(task attestationTask) string {
	f.t.Helper()
	named := briefBranch.FindStringSubmatch(task.message)
	if len(named) != 2 {
		f.t.Fatalf("the prompt of %s names no branch: %q", task.start.Run, task.message)
	}
	return named[1]
}

func (f *fixEnd) report(task attestationTask, facts report.Facts) report.Receipt {
	f.t.Helper()
	if facts.Body == "" && report.HandoffPhase(string(task.worker.role)) != "" {
		facts.Body = "{}"
	}
	receipt := task.submit(f.t, f.client, facts)
	task.worker.endTurn()
	return receipt
}

func pullFacts(summary, head string, pull int) report.Facts {
	return report.Facts{Summary: summary, Commit: head, Body: "{}", PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pull}}
}

// recordCI writes one provider run of the required build at head, with conclusion empty for a run still in
// progress. A conclusion at a head whose run is still in progress completes that run, as GitHub does. It returns the
// run number and the run's log address.
func (f *fixEnd) recordCI(head, branch, conclusion string) (int, string) {
	t := f.t
	t.Helper()
	if conclusion != "" {
		if run := f.completePending(head, conclusion); run != 0 {
			return run, fixEndLogURL + strconv.Itoa(run)
		}
	}
	f.runs++
	run := f.runs
	logURL := fixEndLogURL + strconv.Itoa(run)
	status, done := "completed", "now()"
	ended := conclusion
	if conclusion == "" {
		status, done, ended = "in_progress", "null", ""
	}
	delivery := fmt.Sprintf("fix-end-build-%d", run)
	_, err := f.provider.Exec(t.Context(), `with suite as (
		insert into ci_check_suites (check_suite_id, repository_id, repo, head_sha, app_id, app_slug,
		status, conclusion, head_branch, latest_check_runs_count, lists_pull_request, created_at, updated_at,
		completed_attempt, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		values ($1, $2, $3, $4, 15368, 'github-actions', $9, $5, $6, 1, true, now(), now(),
		case when $9 = 'completed' then 1 end, now(), now(), $1, 1, $7) returning check_suite_id
	), workflow as (
		insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, head_branch,
		status, conclusion, run_started_at, updated_at, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		select $1, 1, check_suite_id, $3, $4, '.github/workflows/build.yml', 'pull_request', $6,
		$9, $5, now(), now(), now(), now(), $1, 1, $7 from suite
	)
	insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name, app_id, app_slug,
	check_suite_id, status, conclusion, started_at, completed_at, html_url, first_stored_at,
	last_message_at, stream_seq, stream_epoch, delivery, listed_attempt)
	select $1, $2, $3, $4, 'build', 15368, 'github-actions', check_suite_id, $9, $5,
	now(), `+done+`, $8, now(), now(), $1, 1, $7, 1 from suite`, run, attestationRepositoryID,
		liveRepo, head, ended, branch, delivery, logURL, status)
	if err != nil {
		t.Fatalf("record provider build %d at %s: %v", run, head, err)
	}
	if _, err := f.provider.Exec(t.Context(), `select check_states_owe($1)`, f.r.key); err != nil {
		t.Fatalf("mark the provider build %d for settlement: %v", run, err)
	}
	return run, logURL
}

// completePending completes the build still in progress at head with conclusion and returns its run number, or
// returns 0 when no build runs there.
func (f *fixEnd) completePending(head, conclusion string) int {
	t := f.t
	t.Helper()
	var run int
	if err := f.provider.QueryRow(t.Context(), `select coalesce(max(check_suite_id), 0) from ci_check_suites
		where repo = $1 and head_sha = $2 and status <> 'completed'`, liveRepo, head).Scan(&run); err != nil {
		t.Fatalf("read the build in progress at %s: %v", head, err)
	}
	if run == 0 {
		return 0
	}
	for _, statement := range []string{
		`update ci_check_suites set status = 'completed', conclusion = $2, completed_attempt = 1, updated_at = now(),
			last_message_at = now() where check_suite_id = $1`,
		`update ci_workflow_runs set status = 'completed', conclusion = $2, updated_at = now(), last_message_at = now()
			where check_suite_id = $1`,
		`update ci_check_runs set status = 'completed', conclusion = $2, completed_at = now(), last_message_at = now()
			where check_suite_id = $1`,
	} {
		if _, err := f.provider.Exec(t.Context(), statement, run, conclusion); err != nil {
			t.Fatalf("complete build %d at %s as %s: %v", run, head, conclusion, err)
		}
	}
	if _, err := f.provider.Exec(t.Context(), `select check_states_owe($1)`, f.r.key); err != nil {
		t.Fatalf("mark the completed build %d for settlement: %v", run, err)
	}
	return run
}

// ci records one provider run of the required build at the pull's current head and waits until Dispatch shows the
// build's state there. It returns the run's log address.
func (f *fixEnd) ci(head, branch, conclusion string) string {
	t := f.t
	t.Helper()
	run, logURL := f.recordCI(head, branch, conclusion)
	state, ci := "no", conclusion
	switch conclusion {
	case "success":
		state = "yes"
	case "":
		ci = ""
	}
	var observed []dispatch.WorkflowCheckSet
	if !testwait.Holds(20*time.Second, 50*time.Millisecond, func() bool {
		observed = f.view().Checks
		return slices.ContainsFunc(observed, func(set dispatch.WorkflowCheckSet) bool {
			return set.Current && set.Repository == liveRepo && set.Head == head && slices.ContainsFunc(set.Checks, func(check dispatch.WorkflowCheck) bool {
				return check.ID == fixEndCheck && (check.State == state || ci == "" && check.State == "unknown") && check.Cursor > 0 &&
					(ci == "" && check.CI != "failure" && check.CI != "success" || check.CI == ci)
			})
		})
	}) {
		var details any
		f.r.person(http.MethodGet, "/api/v2/issues/"+f.r.key+"/checks?at="+head, nil, http.StatusOK, &details)
		t.Fatalf("Dispatch did not settle build run %d (%q) at %s: %+v. Check details: %+v", run, conclusion, head, observed, details)
	}
	return logURL
}

// ciFormer records one provider build conclusion at a head the pull has already left and waits until Dispatch
// records that build there. It returns the run's log address.
func (f *fixEnd) ciFormer(head, branch, conclusion string) string {
	t := f.t
	t.Helper()
	run, logURL := f.recordCI(head, branch, conclusion)
	var observed []dispatch.WorkflowCheckSet
	if !testwait.Holds(20*time.Second, 50*time.Millisecond, func() bool {
		observed = f.view().Checks
		return slices.ContainsFunc(observed, func(set dispatch.WorkflowCheckSet) bool {
			return set.Repository == liveRepo && set.Head == head && slices.ContainsFunc(set.Checks, func(check dispatch.WorkflowCheck) bool {
				return check.ID == fixEndCheck && check.CI == conclusion && check.Cursor > 0
			})
		})
	}) {
		t.Fatalf("Dispatch did not record former-head build run %d (%q) at %s: %+v", run, conclusion, head, observed)
	}
	return logURL
}

func (f *fixEnd) mergerID(view dispatch.WorkflowSnapshot, task string) string {
	return fmt.Sprintf("generated/merger/%d/%s", view.Plan.Generation, typedPlanSlot(f.t, view, task).Key)
}

// takeMerger waits until Dispatch makes the merger of task ready, printing the workflow if it does not, and then takes
// the merger's launch at head on pull.
func (f *fixEnd) takeMerger(task, head string, pull int) attestationTask {
	f.t.Helper()
	var id string
	if !testwait.Holds(fixEndWait, testwait.Poll, func() bool {
		view := f.view()
		id = f.mergerID(view, task)
		at := slices.IndexFunc(view.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.ID == id })
		return at >= 0 && (view.Tasks[at].Ready || view.Tasks[at].LaunchReady || view.Tasks[at].Attempt != "")
	}) {
		view := f.view()
		f.t.Fatalf("the merger of %s did not become ready: %s; stored %s; %s", task, describeSource(view, task), f.storedRows(), describeFixEnd(view))
	}
	return f.take(id, claim.RoleMerger, head, pull)
}

// describeSource names what Dispatch holds of the current attempt of task: its report's pull request, its definition's
// binding and merge, the placement of each launch, and each input with the pull request its report names.
func describeSource(view dispatch.WorkflowSnapshot, task string) string {
	slot := slices.IndexFunc(view.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.ID == task })
	if slot < 0 {
		return "no slot " + task
	}
	reported := func(id string) string {
		at := slices.IndexFunc(view.Attempts, func(a dispatch.WorkflowAttempt) bool { return a.ID == id })
		if at < 0 || view.Attempts[at].Report == nil || view.Attempts[at].Report.Facts.PullRequest == nil {
			return "none"
		}
		return fmt.Sprintf("%+v", *view.Attempts[at].Report.Facts.PullRequest)
	}
	at := slices.IndexFunc(view.Attempts, func(a dispatch.WorkflowAttempt) bool { return a.ID == view.Tasks[slot].Attempt })
	if at < 0 {
		return "no attempt of " + task
	}
	a := view.Attempts[at]
	var b strings.Builder
	fmt.Fprintf(&b, "source %s %.8s reported pull %s bound %+v definition %s#%d merges %v", task, a.ID, reported(a.ID), a.BoundPull,
		a.Definition.Repository, a.Definition.PullRequest, a.Definition.Merges)
	for _, launch := range a.Launches {
		if launch.Placement != nil {
			fmt.Fprintf(&b, " launch %d role %s placed %+v", launch.Number, launch.RoleType, *launch.Placement)
		}
	}
	for _, input := range a.Inputs {
		fmt.Fprintf(&b, " input %.8s attests %t pull %s", input.Attempt, input.Attests, reported(input.Attempt))
	}
	return b.String()
}

// storedRows reads Dispatch's stored slots and report decisions of the issue, cancelled slots included.
func (f *fixEnd) storedRows() string {
	t := f.t
	t.Helper()
	db, err := pgx.Connect(t.Context(), f.r.dispatch.database)
	if err != nil {
		return "unread: " + err.Error()
	}
	defer db.Close(t.Context())
	var b strings.Builder
	rows, err := db.Query(t.Context(), `select task_key, cancelled, coalesce(attempt::text, '') from workflow_task_slots
		where issue_key = $1 order by task_key`, f.r.key)
	if err != nil {
		return "unread slots: " + err.Error()
	}
	for rows.Next() {
		var key, attempt string
		var cancelled bool
		if err := rows.Scan(&key, &cancelled, &attempt); err != nil {
			return "unread slot: " + err.Error()
		}
		fmt.Fprintf(&b, "{slot %s cancelled=%t attempt=%.8s} ", key, cancelled, attempt)
	}
	rows.Close()
	rows, err = db.Query(t.Context(), `select run_id::text, coalesce(task_decision, ''), coalesce(result_pull_request::text, ''),
		coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0) from workflow_run_reports where issue_key = $1 order by id`, f.r.key)
	if err != nil {
		return b.String() + "unread reports: " + err.Error()
	}
	defer rows.Close()
	for rows.Next() {
		var run, decision, pull string
		var repository, number int64
		if err := rows.Scan(&run, &decision, &pull, &repository, &number); err != nil {
			return b.String() + "unread report: " + err.Error()
		}
		fmt.Fprintf(&b, "{report %.8s %s pull=%s ids=%d/%d} ", run, decision, pull, repository, number)
	}
	return b.String()
}

// awaitMergeRecorded waits until Dispatch records the protected merge of pull at head, which the merger then reports.
func (f *fixEnd) awaitMergeRecorded(pull int, head string) {
	f.t.Helper()
	var view dispatch.WorkflowSnapshot
	if !testwait.Holds(fixEndWait, testwait.Poll, func() bool {
		view = f.view()
		return slices.ContainsFunc(view.PullRequests, func(p dispatch.WorkflowPull) bool {
			return p.Number == pull && p.Head == head && p.State == "merged" && p.Protected
		})
	}) {
		f.t.Fatalf("Dispatch did not record the protected merge of #%d at %s: %s", pull, head, describeFixEnd(view))
	}
}

// endLaunch ends the turn and the process of task's launch, as its worker stopping does.
func (f *fixEnd) endLaunch(task attestationTask) {
	f.t.Helper()
	task.worker.waitState(supervise.StateWorking)
	task.worker.endTurn()
	f.r.rt.Emit(runtime.Observation{Locator: *task.saved.ProcessLocator, Kind: runtime.Gone, At: time.Now().UTC().Truncate(time.Microsecond)})
	task.worker.closeConn()
}

// awaitDelivered waits until Dispatch records, from the merged pull request, the delivery of task's current attempt.
func (f *fixEnd) awaitDelivered(task string) dispatch.WorkflowSnapshot {
	f.t.Helper()
	var view dispatch.WorkflowSnapshot
	if !testwait.Holds(fixEndWait, testwait.Poll, func() bool {
		view = f.view()
		current := typedPlanSlot(f.t, view, task).Attempt
		return current != "" && attestationAttempt(f.t, view, current).Delivered
	}) {
		f.t.Fatalf("Dispatch did not record the delivery of %s from its merged pull request: %s; %s", task, describeSource(view, task), describeFixEnd(view))
	}
	return view
}

// launches counts the launches Dispatch records across the attempts of task.
func (f *fixEnd) launches(task string) int {
	f.t.Helper()
	n := 0
	for _, a := range f.view().Attempts {
		if a.Definition.ID == task {
			n += len(a.Launches)
		}
	}
	return n
}

// mergedFacts is the report of a merger that merged pull at head as merge.
func mergedFacts(summary, head string, pull int, merge string) report.Facts {
	return report.Facts{Summary: summary, Commit: head,
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pull, MergeCommit: merge}}
}

// requireUnfinished fails when the merge of task went ahead, the issue closed, the work was delivered, or a merger
// started during the hold.
func (f *fixEnd) requireUnfinished(stage, task string, hold time.Duration) {
	f.t.Helper()
	var merger dispatch.WorkflowTaskSlot
	var view dispatch.WorkflowSnapshot
	starts := taskRoleRuntimeStarts(f.r, claim.RoleMerger)
	if testwait.Holds(hold, testwait.Poll, func() bool {
		view = f.view()
		id := f.mergerID(view, task)
		at := slices.IndexFunc(view.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.ID == id })
		if at >= 0 {
			merger = view.Tasks[at]
		}
		work := typedPlanSlot(f.t, view, task)
		delivered := work.Attempt != "" && attestationAttempt(f.t, view, work.Attempt).Delivered
		return !view.Open || view.Status == "done" || delivered || at >= 0 && (merger.Ready || merger.LaunchReady || merger.Attempt != "") ||
			taskRoleRuntimeStarts(f.r, claim.RoleMerger) != starts
	}) {
		f.t.Fatalf("%s: the work of %s went on to its merge: issue open %t status %s, merger %+v, merger starts %d (were %d)",
			stage, task, view.Open, view.Status, merger, taskRoleRuntimeStarts(f.r, claim.RoleMerger), starts)
	}
}

type fixEndNotice struct {
	role string
	body string
}

// notices lists the daemon's role messages that tell a CI failure of the build check.
func (f *fixEnd) notices() []fixEndNotice {
	f.t.Helper()
	rows, err := f.r.st.Pool().Query(f.t.Context(), `select payload from outbox_written where issue = $1 and kind = $2 order by id`,
		f.r.key, string(record.OutboxKindRoleMessage))
	if err != nil {
		f.t.Fatalf("read the role messages written for %s: %v", f.r.key, err)
	}
	defer rows.Close()
	var told []fixEndNotice
	for rows.Next() {
		var payload []byte
		var message record.RoleMessage
		if err := rows.Scan(&payload); err != nil || json.Unmarshal(payload, &message) != nil {
			f.t.Fatalf("read a role message written for %s: %v", f.r.key, err)
		}
		if strings.Contains(message.Body, fmt.Sprintf("The CI job for check %q", fixEndCheck)) {
			told = append(told, fixEndNotice{role: message.Role, body: message.Body})
		}
	}
	return told
}

// requireNotice waits for the daemon's notices of the build check's failures and fails unless there is exactly one,
// to the role session to, naming the pull request and the head that Dispatch recorded the failure at.
func (f *fixEnd) requireNotice(stage string, to claim.Token, pull int, head string) {
	f.t.Helper()
	var told []fixEndNotice
	if !testwait.Holds(fixEndWait, testwait.Poll, func() bool {
		told = f.notices()
		return len(told) != 0
	}) {
		f.t.Fatalf("%s: the daemon told no one of the failure at %s: %s", stage, head, describeFixEnd(f.view()))
	}
	want := fmt.Sprintf("The CI job for check %q failed for %s#%d at %s.", fixEndCheck, liveRepo, pull, head)
	if testwait.Holds(time.Second, testwait.Poll, func() bool {
		told = f.notices()
		return len(told) != 1
	}) || told[0].role != string(to) || !strings.HasPrefix(told[0].body, want) {
		f.t.Fatalf("%s: the daemon told %+v, want only %s told %q", stage, told, to, want)
	}
}

type fixEndDelivery struct {
	target string
	body   string
}

// commentsTo lists Dispatch's comment deliveries to the given session whose body holds every fragment.
func (f *fixEnd) commentsTo(session string, fragments ...string) []fixEndDelivery {
	f.t.Helper()
	db, err := pgx.Connect(f.t.Context(), f.r.dispatch.database)
	if err != nil {
		f.t.Fatalf("read Dispatch's deliveries: %v", err)
	}
	defer db.Close(f.t.Context())
	rows, err := db.Query(f.t.Context(), `select d.target, c.body from comments c
		join comment_deliveries d on d.comment_id = c.id
		where c.issue_key = $1 and d.target = $2 order by c.id`, f.r.key, "session:"+session)
	if err != nil {
		f.t.Fatalf("read Dispatch's deliveries to %s: %v", session, err)
	}
	defer rows.Close()
	var got []fixEndDelivery
	for rows.Next() {
		var d fixEndDelivery
		if err := rows.Scan(&d.target, &d.body); err != nil {
			f.t.Fatal(err)
		}
		if !slices.ContainsFunc(fragments, func(fragment string) bool { return !strings.Contains(d.body, fragment) }) {
			got = append(got, d)
		}
	}
	return got
}

// architectComments lists Dispatch's comment deliveries to the architect's session whose body holds every fragment.
func (f *fixEnd) architectComments(fragments ...string) []fixEndDelivery {
	f.t.Helper()
	return f.commentsTo(f.architect.session, fragments...)
}

// returns lists the attempts that return the work of attempt of: later attempts of the same task that name it as
// their previous attempt. A generated role, such as a retrospective, also names the work it follows; it is no return.
func (f *fixEnd) returns(view dispatch.WorkflowSnapshot, of string) []dispatch.WorkflowAttempt {
	var back []dispatch.WorkflowAttempt
	for _, attempt := range view.Attempts {
		if attempt.Previous == of && sameTaskAsPrevious(view, attempt) {
			back = append(back, attempt)
		}
	}
	return back
}

func sameTaskAsPrevious(view dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt) bool {
	return slices.ContainsFunc(view.Attempts, func(previous dispatch.WorkflowAttempt) bool {
		return previous.ID == attempt.Previous && previous.Definition.ID == attempt.Definition.ID
	})
}

func (f *fixEnd) awaitReturn(task, from, why string) dispatch.WorkflowSnapshot {
	f.t.Helper()
	var view dispatch.WorkflowSnapshot
	if !testwait.Holds(fixEndWait, testwait.Poll, func() bool {
		view = f.view()
		current := typedPlanSlot(f.t, view, task).Attempt
		return current != "" && current != from
	}) {
		f.t.Fatalf("timed out waiting for %s: %s", why, describeFixEnd(view))
	}
	return view
}

// describeFixEnd names each attempt's task, decision and standing, and the failures, rounds and defects Dispatch holds.
func describeFixEnd(view dispatch.WorkflowSnapshot) string {
	var b strings.Builder
	for _, a := range view.Attempts {
		decision := ""
		if a.Report != nil {
			decision = a.Report.Facts.Verdict + "@" + a.Report.Facts.Commit
		}
		fmt.Fprintf(&b, "[%s %.8s cur=%t dec=%q rep=%.20q prev=%.8s fix=%q dlv=%t stands=%t launches=%d] ",
			a.Definition.ID, a.ID, a.Current, a.Decision, decision, a.Previous, a.FixCheck, a.Delivered, a.PassStands, len(a.Launches))
	}
	for _, slot := range view.Tasks {
		fmt.Fprintf(&b, "<slot %s ready=%t launch=%t attempt=%.8s cancelled=%t> ", slot.ID, slot.Ready, slot.LaunchReady, slot.Attempt, slot.Cancelled)
	}
	fmt.Fprintf(&b, "failures=%d rounds=%d defects=%d", len(view.CIFailures), len(view.FailureRounds), len(view.Defects))
	for _, pull := range view.PullRequests {
		fmt.Fprintf(&b, " pull#%d@%.8s %s protected=%t", pull.Number, pull.Head, pull.State, pull.Protected)
	}
	for _, set := range view.Checks {
		for _, check := range set.Checks {
			fmt.Fprintf(&b, " check %s@%.8s=%s/%s", check.ID, set.Head, check.State, check.Reason)
		}
	}
	return b.String()
}

type fixEndStep struct {
	ID          string  `json:"id"`
	Role        string  `json:"role"`
	StartCommit *string `json:"start_commit"`
	EndCommit   *string `json:"end_commit"`
	FixCheck    *string `json:"fix_check"`
}

// steps reads Dispatch's attempt records of the issue by attempt.
func (f *fixEnd) steps() map[string]fixEndStep {
	f.t.Helper()
	var read struct {
		Tasks []struct {
			Steps []fixEndStep `json:"steps"`
		} `json:"tasks"`
	}
	f.r.person(http.MethodGet, "/api/v1/issues/"+f.r.key+"/steps", nil, http.StatusOK, &read)
	steps := map[string]fixEndStep{}
	for _, task := range read.Tasks {
		for _, step := range task.Steps {
			steps[step.ID] = step
		}
	}
	return steps
}

func text(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// launchedAt is the revision Dispatch placed the first launch of attempt at: the start the attempt was given.
func (f *fixEnd) launchedAt(attempt string) string {
	f.t.Helper()
	launches := attestationAttempt(f.t, f.view(), attempt).Launches
	if len(launches) == 0 || launches[0].Placement == nil || launches[0].Placement.Revision == "" {
		f.t.Fatalf("Dispatch placed no launch of attempt %s at a revision: %+v", attempt, launches)
	}
	return launches[0].Placement.Revision
}

// requireStep fails unless Dispatch's record of attempt links start and end and names fix as its fixed check.
func (f *fixEnd) requireStep(attempt, start, end, fix string) {
	f.t.Helper()
	step, found := f.steps()[attempt]
	if !found || text(step.StartCommit) != start || text(step.EndCommit) != end || text(step.FixCheck) != fix {
		f.t.Fatalf("Dispatch records attempt %s (found %t) with start %q, end %q, fixed check %q; want start %s, end %s, fixed check %q",
			attempt, found, text(step.StartCommit), text(step.EndCommit), text(step.FixCheck), start, end, fix)
	}
}

// projectFixes reads the count of fixes that the project's issue list gives the issue.
func (f *fixEnd) projectFixes() int {
	f.t.Helper()
	var page struct {
		Items []struct {
			Key       string `json:"key"`
			PlanFacts *struct {
				Fixes int `json:"fixes"`
			} `json:"plan_facts"`
		} `json:"items"`
	}
	f.r.person(http.MethodGet, "/api/v2/issues?project="+f.r.cfg.Project+"&include=plan_facts&limit=200", nil, http.StatusOK, &page)
	for _, item := range page.Items {
		if item.Key == f.r.key && item.PlanFacts != nil {
			return item.PlanFacts.Fixes
		}
	}
	f.t.Fatalf("the project read of %s lists no plan facts for %s: %+v", f.r.cfg.Project, f.r.key, page.Items)
	return 0
}

func (f *fixEnd) requireProjectFixes(want int) {
	f.t.Helper()
	if got := f.projectFixes(); got != want {
		f.t.Fatalf("the project read counts %d fixes for %s, want %d", got, f.r.key, want)
	}
}

// serveProtectedMerge is GitHub's pull request merge route under branch protection: it merges the pull request's
// branch into main only when the head is the one asked for and the newest required build at that head succeeded.
func (f *fixEnd) serveProtectedMerge(w http.ResponseWriter, req *http.Request, db *pgx.Conn) {
	answer := func(status int, body map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	rest, onPulls := strings.CutPrefix(req.URL.Path, "/repos/"+liveRepo+"/pulls/")
	number, route, _ := strings.Cut(rest, "/")
	pull, err := strconv.Atoi(number)
	if !onPulls || route != "merge" || req.Method != http.MethodPut || err != nil {
		answer(http.StatusNotFound, map[string]any{"message": "Not Found"})
		return
	}
	var asked struct {
		SHA string `json:"sha"`
	}
	if err := json.NewDecoder(req.Body).Decode(&asked); err != nil {
		answer(http.StatusUnprocessableEntity, map[string]any{"message": err.Error()})
		return
	}
	var branch string
	for _, p := range f.r.repo.PullRequests() {
		if p.Number == pull && p.State == "open" {
			branch = p.Head
		}
	}
	head, err := f.r.repo.TryHead(branch)
	if branch == "" || err != nil || head != asked.SHA {
		answer(http.StatusConflict, map[string]any{"message": "Head branch was modified. Review and try the merge again."})
		return
	}
	var conclusion *string
	err = db.QueryRow(req.Context(), `select conclusion from ci_check_runs where repo = $1 and head_sha = $2 and name = 'build'
		order by stream_seq desc limit 1`, liveRepo, head).Scan(&conclusion)
	if err != nil && err != pgx.ErrNoRows {
		answer(http.StatusInternalServerError, map[string]any{"message": err.Error()})
		return
	}
	if conclusion == nil || *conclusion != "success" {
		answer(http.StatusMethodNotAllowed, map[string]any{"message": "Required status check \"build\" has not succeeded."})
		return
	}
	merged := httptest.NewRecorder()
	body, _ := json.Marshal(map[string]string{"base": "main", "head": branch})
	f.r.repo.Handler(merged, httptest.NewRequest(http.MethodPost, "/repos/"+liveRepo+"/merges", strings.NewReader(string(body))))
	var merge struct {
		SHA string `json:"sha"`
	}
	if merged.Code != http.StatusCreated || json.Unmarshal(merged.Body.Bytes(), &merge) != nil || merge.SHA == "" {
		answer(http.StatusInternalServerError, map[string]any{"message": merged.Body.String()})
		return
	}
	answer(http.StatusOK, map[string]any{"sha": merge.SHA, "merged": true, "message": "Pull Request successfully merged"})
}

// merge is the merger's call of the protected merge route for pull at head. It returns the status, the merge
// revision and GitHub's message.
func (f *fixEnd) merge(pull int, head string) (int, string, string) {
	f.t.Helper()
	body, _ := json.Marshal(map[string]string{"sha": head, "merge_method": "merge"})
	req, err := http.NewRequest(http.MethodPut, fmt.Sprintf("%s/repos/%s/pulls/%d/merge", f.merges.URL, liveRepo, pull), strings.NewReader(string(body)))
	if err != nil {
		f.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer agent-of-merger")
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatalf("call the protected merge of #%d: %v", pull, err)
	}
	defer res.Body.Close()
	var answer struct {
		SHA     string `json:"sha"`
		Message string `json:"message"`
	}
	if err := json.NewDecoder(res.Body).Decode(&answer); err != nil {
		f.t.Fatalf("decode the protected merge answer of #%d: %v", pull, err)
	}
	return res.StatusCode, answer.SHA, answer.Message
}

// recordMerge records in the provider mirror GitHub's merge of pull at head into main at merge, and publishes
// Dispatch's event of the finalized pull request to the daemon.
func (f *fixEnd) recordMerge(pull int, head, merge string) {
	t := f.t
	t.Helper()
	if _, err := f.provider.Exec(t.Context(), `update merge_window_repositories set base_sha = $2, read_at = now() where repo = $1`, liveRepo, merge); err != nil {
		t.Fatalf("record the protected tip %s: %v", merge, err)
	}
	if _, err := f.provider.Exec(t.Context(), `update pull_request_heads
		set state = 'merged', merge_commit_sha = $4, merged_at = now(), event_at = now(), checked_at = now(), verified_repository_event_at = now()
		where repo = $1 and number = $2 and head_sha = $3`, liveRepo, pull, head, merge); err != nil {
		t.Fatalf("record the merge of #%d at %s: %v", pull, head, err)
	}
	const finalized = "pull_request.finalized"
	var eventID int64
	if err := f.provider.QueryRow(t.Context(), `with next as (
			update issues set last_seq = last_seq + 1 where key = $1 returning last_seq
		)
		insert into events (issue_key, seq, type, actor, payload, notify)
		select $1, last_seq, $2, '{"kind":"system","id":"pull-request-finalized"}',
			jsonb_build_object('repository', $3::text, 'number', $4::int, 'head', $5::text, 'merge', $6::text,
				'base', 'main', 'state', 'merged', 'protected', true), false from next
		returning id`, f.r.key, finalized, liveRepo, pull, head, merge).Scan(&eventID); err != nil {
		t.Fatalf("record the finalized pull #%d: %v", pull, err)
	}
	raw, found, err := f.client.IssueEvent(t.Context(), f.r.key, eventID)
	if err != nil || !found {
		t.Fatalf("read the finalized pull event %d: found %t, error %v", eventID, found, err)
	}
	subject := "notifications.dispatch.issue." + f.r.cfg.Project + "." + f.r.key + "." + finalized
	event, err := json.Marshal(dispatchEnvelope(subject, eventID, raw))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.r.js.Publish(t.Context(), subject, event); err != nil {
		t.Fatal(err)
	}
}

const fixEndImplementerAndTester = `:::plan_task{#work role="implementer" merges="true" workspace="worktree"}
Implement the change.
:::

:::plan_task{#test role="tester" attests=%q}
Test the change.
:::
`

// fixEndTestedWork runs the implementer and the tester of fixEndImplementerAndTester while the required build is in
// progress, then fails the build and takes the fix that follows.
type fixEndTestedWork struct {
	branch   string
	head     string
	pull     int
	work     attestationTask
	original report.Receipt
	test     attestationTask
	pass     report.Receipt
	failLog  string
	fix      attestationTask
	fixRun   dispatch.WorkflowAttempt
	launches int
}

func (f *fixEnd) testedWorkThenFailure() fixEndTestedWork {
	t := f.t
	t.Helper()
	var w fixEndTestedWork
	w.work = f.take("work", claim.RoleImplementer, f.base, 0)
	w.branch = f.branchOf(w.work)
	w.head = f.r.repo.Commit(t, w.branch, map[string]string{"change.txt": "the change\n"}, "Implement the change")
	_, w.pull = attestationPull(f.r, w.branch, w.head, f.base)
	w.original = f.report(w.work, pullFacts("Implemented the change.", w.head, w.pull))
	w.launches = f.launches("work")

	f.ci(w.head, w.branch, "")
	w.test = f.take("test", claim.RoleTester, w.head, 0, w.pull)
	w.pass = f.report(w.test, report.Facts{Summary: "The change behaves as planned.", Commit: w.head})
	f.requireUnfinished("the required build is in progress after the tester's report", "work", 5*time.Second)
	if view := f.view(); len(view.CIFailures) != 0 || typedPlanSlot(t, view, "work").Attempt != w.original.Run {
		t.Fatalf("a build in progress recorded failures %+v or replaced attempt %s", view.CIFailures, w.original.Run)
	}

	w.failLog = f.ci(w.head, w.branch, "failure")
	f.awaitReturn("work", w.original.Run, "the failed build to return the tested work as its fix")
	w.fix = f.take("work", claim.RoleImplementer, "", 0, w.pull)
	view := f.view()
	w.fixRun = attestationAttempt(t, view, w.fix.start.Run)
	if w.fixRun.Previous != w.original.Run || w.fixRun.FixCheck != fixEndCheck || len(view.CIFailures) != 1 ||
		view.CIFailures[0].Fix != w.fix.start.Run || view.CIFailures[0].Head != w.head || view.CIFailures[0].Check != fixEndCheck ||
		view.CIFailures[0].Source != w.original.Run {
		t.Fatalf("the failed build did not start one fix of %s for %s at %s: fix %+v, failures %+v",
			w.original.Run, fixEndCheck, w.head, w.fixRun, view.CIFailures)
	}
	for _, evidence := range []string{fixEndCheck, w.head, w.failLog, "build"} {
		if !strings.Contains(w.fix.message, evidence) {
			t.Errorf("the fix's brief lacks %q:\n%s", evidence, w.fix.message)
		}
	}
	if got := f.launches("work") - w.launches; got != 1 {
		t.Fatalf("the failed build started %d launches of the work, want one fix", got)
	}
	f.requireUnfinished("the required build failed", "work", time.Second)
	return w
}

func fixEndPendingThenFailed(t *testing.T) {
	f := newFixEnd(t, 0, func(link func(...string) string) string {
		return fmt.Sprintf(fixEndImplementerAndTester, link("work"))
	})
	w := f.testedWorkThenFailure()
	unchanged := f.report(w.fix, pullFacts("Read the failed build and left the change as it was.", w.head, w.pull))
	fixRuns := f.launches("work")

	var notice []fixEndDelivery
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch's notice of the unchanged fix to the architect", func() bool {
		notice = f.architectComments(unchanged.ID, w.head, fixEndCheck)
		return len(notice) != 0
	})
	if len(notice) != 1 || !strings.Contains(notice[0].body, w.failLog) || !strings.Contains(notice[0].body, "build") {
		t.Fatalf("the architect got %+v, want one notice naming the fix report %s, the check, the job, %s and its log %s",
			notice, unchanged.ID, w.head, w.failLog)
	}

	again := f.ci(w.head, w.branch, "failure")
	if testwait.Holds(5*time.Second, testwait.Poll, func() bool {
		view := f.view()
		return f.launches("work") != fixRuns || len(view.CIFailures) != 1 || len(f.returns(view, w.fix.start.Run)) != 0 ||
			typedPlanSlot(t, view, "work").Attempt != w.fix.start.Run
	}) {
		view := f.view()
		t.Fatalf("the repeated build failure at %s started another fix: launches of the work %d, then %d; failures %+v; returns of the fix %+v",
			w.head, fixRuns, f.launches("work"), view.CIFailures, f.returns(view, w.fix.start.Run))
	}
	if got := f.architectComments(w.head, fixEndCheck); len(got) != 1 || strings.Contains(got[0].body, again) {
		t.Fatalf("after the repeated failure the architect has %+v, want only the one notice", got)
	}
	f.requireUnfinished("the fix reported no change and the build failed again", "work", time.Second)

	f.requireStep(w.original.Run, f.base, w.head, "")
	f.requireStep(w.fix.start.Run, f.launchedAt(w.fix.start.Run), w.head, fixEndCheck)
	f.requireStep(w.pass.Run, w.head, w.head, "")
	f.requireProjectFixes(1)
}

func fixEndUnchangedFixThenPass(t *testing.T) {
	f := newFixEnd(t, 0, func(link func(...string) string) string {
		return fmt.Sprintf(fixEndImplementerAndTester, link("work"))
	})
	w := f.testedWorkThenFailure()
	if test := attestationAttempt(t, f.view(), w.pass.Run); test.Report == nil || test.Report.ID != w.pass.ID || test.Decision == "fail" {
		t.Fatalf("the failed build replaced the tester's report %s: %+v", w.pass.ID, test)
	}
	f.report(w.fix, pullFacts("Read the failed build and left the change as it was.", w.head, w.pull))
	f.requireUnfinished("the unchanged fix reported while the build still failed", "work", 3*time.Second)

	f.ci(w.head, w.branch, "success")
	view := f.view()
	if test := attestationAttempt(t, view, w.pass.Run); !test.Current || !test.PassStands || test.Report == nil || test.Report.ID != w.pass.ID {
		t.Fatalf("the passing build did not keep the tester's report %s: %+v", w.pass.ID, test)
	}
	merger := f.takeMerger("work", w.head, w.pull)
	status, merge, message := f.merge(w.pull, w.head)
	if status != http.StatusOK || merge == "" || !f.r.ancestor(w.head, merge) {
		t.Fatalf("the protected merge of #%d at %s answered %d %q at %q, want the merge", w.pull, w.head, status, message, merge)
	}
	f.recordMerge(w.pull, w.head, merge)
	f.report(merger, mergedFacts("Merged the tested change.", w.head, w.pull, merge))
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to record the delivery of the work", func() bool {
		view = f.view()
		current := typedPlanSlot(t, view, "work").Attempt
		return current != "" && attestationAttempt(t, view, current).Delivered
	})
	var ordinary []dispatch.WorkflowAttempt
	for _, attempt := range view.Attempts {
		if (attempt.Definition.ID == "work" || attempt.Definition.ID == "test") && attempt.Previous != "" && attempt.FixCheck == "" {
			ordinary = append(ordinary, attempt)
		}
	}
	if len(ordinary) != 0 || len(taskAttempts(view, "test")) != 1 || typedPlanSlot(t, view, "work").Attempt != w.fix.start.Run {
		t.Fatalf("the delivery counted returns %+v, tester attempts %+v, work %s; want no return besides fix %s",
			ordinary, taskAttempts(view, "test"), typedPlanSlot(t, view, "work").Attempt, w.fix.start.Run)
	}
	f.requireStep(w.fix.start.Run, f.launchedAt(w.fix.start.Run), w.head, fixEndCheck)
	f.requireProjectFixes(1)
}

// fixEndArchitectFallback gives the issue neither an implementer nor a checker: its plan holds only the architect's
// acceptance, which merges a pull request bound to it. The required build fails there, and the daemon tells the
// architect, once.
func fixEndArchitectFallback(t *testing.T) {
	var branch, head string
	var provider *pgx.Conn
	var pull int
	f := newFixEndOn(t, 0, func(r *tasksRig, _ func(...string) string) string {
		branch = claim.IssueBranch(r.key) + ".accepted"
		head = r.repo.Commit(t, branch, map[string]string{"change.txt": "the accepted change\n"}, "Make the change")
		provider, pull = attestationPull(r, branch, head, r.repo.Head(t, "main"))
		return fmt.Sprintf(":::plan_task{#accept role=\"acceptance\" merges=\"true\" pull_request=%q}\nAccept the change on its pull request.\n:::\n",
			fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, pull))
	}, func(r *tasksRig) { awaitPullRead(t, provider, pull) })
	if view := f.view(); slices.ContainsFunc(view.Plan.Tasks, func(task dispatch.WorkflowTask) bool {
		role := taskRuntimeRole(task.Role)
		return role == claim.RoleImplementer || role == claim.RoleTester || role == claim.RoleReviewer
	}) {
		t.Fatalf("the plan assigns an implementer or a checker: %+v", view.Plan.Tasks)
	}
	f.ci(head, branch, "failure")
	f.requireNotice("the failure with no implementer or checker", f.architect.token, pull, head)
	if testwait.Holds(2*time.Second, testwait.Poll, func() bool { return len(f.notices()) != 1 }) {
		t.Fatalf("the failure was told again: %+v", f.notices())
	}
}

// awaitPullRead waits until the scratch Dispatch has read the recorded pull from the GitHub stand-in.
func awaitPullRead(t *testing.T, provider *pgx.Conn, pull int) {
	t.Helper()
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to read the recorded pull from GitHub", func() bool {
		var read bool
		if err := provider.QueryRow(t.Context(), `select facts_at is not null or verified_repository_event_at is distinct from event_at
			from pull_request_heads where repo = $1 and number = $2`, liveRepo, pull).Scan(&read); err != nil {
			t.Fatalf("read the provider mirror after reconciliation: %v", err)
		}
		return read
	})
}

const fixEndContainedPlan = `:::plan_task{#p role="implementer" merges="false" workspace="worktree"}
Implement the change.
:::

:::plan_task{#contain role="tester" needs=%[1]q attests=%[1]q pull_request=%[3]q merges="true"}
Test the change on its pull request. If the required build fails, name only the failed input.
:::

:::plan_task{#review role="reviewer" needs=%[2]q attests=%[2]q}
Review the tested head.
:::
`

// fixEndContainingTester proves C: P's work reaches main only through a containing tester task that attests it and
// has no implementer of its own. A required build that fails at the tester's edited head, or at P's former head,
// starts no fix and returns no work; the assigned tester alone hears the current failure from Dispatch; and only the
// tester's report naming P returns P, once, before the corrected input is checked and delivered.
func fixEndContainingTester(t *testing.T) {
	var branch, headP string
	var db *pgx.Conn
	var pull int
	f := newFixEndOn(t, fixEndTested, func(r *tasksRig, link func(...string) string) string {
		branch = claim.IssueBranch(r.key) + ".p"
		headP = r.repo.Commit(t, branch, map[string]string{"change.txt": "the change\n"}, "Implement the change")
		db, pull = attestationPull(r, branch, headP, r.repo.Head(t, "main"))
		return fmt.Sprintf(fixEndContainedPlan, link("p"), link("contain"), fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, pull))
	}, func(r *tasksRig) { awaitPullRead(t, db, pull) })

	// P finishes its unmerged work: the head of the pull request that only the containing tester delivers.
	p := f.take("p", claim.RoleImplementer, f.base, 0)
	pOriginal := f.report(p, report.Facts{Summary: "Implemented the change.", Commit: headP})
	pStarts := taskRoleRuntimeStarts(f.r, claim.RoleImplementer)

	// The containing tester starts on P's head, then its behaviour-preserving edit moves the pull to a head of its
	// own. The tester's launch stays bound to the head it took, as Dispatch binds it.
	tester := f.take("contain", claim.RoleTester, headP, 0, pull)
	headEdit := f.r.repo.Commit(t, branch, map[string]string{"format.txt": "tidy without changing behaviour\n"}, "Tidy the change")
	moveAttestationPull(f.r, db, pull, headP, headEdit)
	if got := attestationAttempt(t, f.view(), tester.start.Run).Inputs; len(got) != 1 || !got[0].Attests || got[0].Attempt != pOriginal.Run {
		t.Fatalf("the containing tester does not attest P's exact attempt %s: %+v", pOriginal.Run, got)
	}

	// A failure at P's former head is obsolete once the edit moved the pull: it wakes no one and returns nothing.
	f.ciFormer(headP, branch, "failure")
	if testwait.Holds(3*time.Second, testwait.Poll, func() bool {
		view := f.view()
		return len(f.notices()) != 0 || typedPlanSlot(t, view, "p").Attempt != pOriginal.Run ||
			len(view.CIFailures) != 0 || len(f.returns(view, pOriginal.Run)) != 0
	}) {
		t.Fatalf("the obsolete failure at %s woke the tester or returned P: notices %+v, P %s, returns %+v",
			headP, f.notices(), typedPlanSlot(t, f.view(), "p").Attempt, f.returns(f.view(), pOriginal.Run))
	}

	// The required build fails at the tester's edited head. Dispatch tells the assigned tester alone; no fix starts.
	f.ci(headEdit, branch, "failure")
	f.requireNotice("the current failure at the containing tester's head", tester.worker.token, pull, headEdit)
	if got := f.architectComments(fixEndCheck); len(got) != 0 {
		t.Fatalf("the architect heard the containing tester's failure: %+v", got)
	}
	if view := f.view(); len(view.CIFailures) != 0 || typedPlanSlot(t, view, "p").Attempt != pOriginal.Run ||
		taskRoleRuntimeStarts(f.r, claim.RoleImplementer) != pStarts || taskRoleRuntimeStarts(f.r, claim.RoleMerger) != 0 {
		t.Fatalf("the current failure started a fix or returned P: failures %+v, P %s, implementer starts %d (was %d), merger starts %d",
			view.CIFailures, typedPlanSlot(t, view, "p").Attempt, taskRoleRuntimeStarts(f.r, claim.RoleImplementer), pStarts, taskRoleRuntimeStarts(f.r, claim.RoleMerger))
	}

	// Only the tester's report naming P returns P, and it returns once. The tester records its check failing at the
	// head it tested, then reports.
	f.tested(headP, "fail")
	if view := f.view(); typedPlanSlot(t, view, "p").Attempt != pOriginal.Run || len(f.returns(view, pOriginal.Run)) != 0 {
		t.Fatalf("the tester's failed check returned P before its report: P %s, returns %+v", typedPlanSlot(t, view, "p").Attempt, f.returns(view, pOriginal.Run))
	}
	f.report(tester, report.Facts{Summary: "The change fails its test. Repair P.", Commit: headP, FailedTasks: []string{"p"}})
	returned := f.awaitReturn("p", pOriginal.Run, "the tester's report to return P")
	if back := f.returns(returned, pOriginal.Run); len(back) != 1 || len(returned.Defects) != 0 || len(returned.CIFailures) != 0 {
		t.Fatalf("the tester's report returned P %d times, want once as its own return with no defect or CI fix: returns %+v, defects %+v, failures %+v",
			len(back), back, returned.Defects, returned.CIFailures)
	}

	// P repairs its work; the containing tester checks the corrected input before the gate opens and the merge delivers.
	fix := f.take("p", claim.RoleImplementer, "", 0, pull)
	if fix.worker.token != p.worker.token || fix.start.Run == pOriginal.Run {
		t.Fatalf("P's return did not resume its own work: first %+v, return %+v", p.worker, fix.worker)
	}
	headFix := f.r.repo.Commit(t, branch, map[string]string{"change.txt": "the corrected change\n"}, "Repair the change")
	moveAttestationPull(f.r, db, pull, headEdit, headFix)
	fixReport := f.report(fix, report.Facts{Summary: "Repaired the change.", Commit: headFix})
	fresh := f.take("contain", claim.RoleTester, headFix, 0, pull)
	if fresh.start.Run == tester.start.Run {
		t.Fatalf("the containing tester did not relaunch on the corrected head %s: %+v", headFix, fresh.start)
	}
	if review := typedPlanSlot(t, f.view(), "review"); review.Attempt != "" || review.Ready || review.LaunchReady {
		t.Fatalf("the review started before the corrected input was tested: %+v", review)
	}
	f.ci(headFix, branch, "success")
	f.tested(headFix, "pass")
	// The containing tester merges, so its pass names the pull request it delivers.
	f.report(fresh, pullFacts("The corrected change behaves as planned.", headFix, pull))
	reviewer := f.take("review", claim.RoleReviewer, headFix, 0, pull)
	f.report(reviewer, report.Facts{Summary: "Reviewed the tested corrected head.", Commit: headFix, Verdict: "pass"})
	view := f.view()
	merger := f.takeMerger("contain", headFix, pull)
	status, merge, message := f.merge(pull, headFix)
	if status != http.StatusOK || merge == "" || !f.r.ancestor(headFix, merge) {
		t.Fatalf("the protected merge of #%d at %s answered %d %q at %q, want the merge", pull, headFix, status, message, merge)
	}
	f.recordMerge(pull, headFix, merge)
	f.awaitMergeRecorded(pull, headFix)
	f.report(merger, mergedFacts("Merged the tested change.", headFix, pull, merge))
	view = f.awaitDelivered("contain")
	if back := f.returns(view, pOriginal.Run); len(back) != 1 {
		t.Fatalf("P returned %d times across the whole case, want once: %+v", len(back), back)
	}
	_ = fixReport
}

const fixEndMergerRefusalPlan = `:::plan_task{#m role="implementer" merges="true" workspace="worktree"}
Implement M, which merges on its own.
:::

:::plan_task{#mt role="tester" needs=%[1]q attests=%[1]q}
Test M.
:::

:::plan_task{#q role="implementer" merges="false" workspace="worktree"}
Implement Q.
:::

:::plan_task{#e role="tester" needs=%[2]q attests=%[3]q pull_request=%[4]q merges="true"}
Test Q on its pull request once M is on main. If the required build fails, name only the failed input.
:::

:::plan_task{#er role="reviewer" needs=%[5]q attests=%[5]q}
Review the head E delivers.
:::
`

// fixEndMergerRefusal proves E: E has no implementer, and its tester needs the separately merged M and attests Q.
// The tester passes at E's candidate and the generated merger takes the merge; the required build then fails at
// that candidate and the protected merge refuses it. The build result alone returns nothing and wakes no tester.
// The merger's own report of the refusal and its cause returns the tester's work once, with the merger's receipt in
// the tester's brief and no CI fix; Q returns once only on the tester's report that names it, and E tests the
// corrected Q before the merge delivers it. M keeps its delivered work throughout.
func fixEndMergerRefusal(t *testing.T) {
	var branchQ, headQ string
	var db *pgx.Conn
	var pullQ int
	f := newFixEndOn(t, fixEndTested, func(r *tasksRig, link func(...string) string) string {
		branchQ = claim.IssueBranch(r.key) + ".q"
		headQ = r.repo.Commit(t, branchQ, map[string]string{"q.txt": "Q's change\n"}, "Implement Q")
		db, pullQ = attestationPull(r, branchQ, headQ, r.repo.Head(t, "main"))
		return fmt.Sprintf(fixEndMergerRefusalPlan, link("m"), link("m", "q"), link("q"),
			fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, pullQ), link("e"))
	}, func(r *tasksRig) { awaitPullRead(t, db, pullQ) })
	m := f.take("m", claim.RoleImplementer, f.base, 0)
	q := f.take("q", claim.RoleImplementer, f.base, 0)

	// M reaches main through its own tested protected merge.
	branchM := f.branchOf(m)
	headM := f.r.repo.Commit(t, branchM, map[string]string{"m.txt": "M's change\n"}, "Implement M")
	_, pullM := attestationPull(f.r, branchM, headM, f.base)
	mReport := f.report(m, pullFacts("Implemented M.", headM, pullM))
	mTester := f.take("mt", claim.RoleTester, headM, 0, pullM)
	f.ci(headM, branchM, "success")
	f.tested(headM, "pass")
	f.report(mTester, report.Facts{Summary: "M behaves as planned.", Commit: headM, Verdict: "pass"})
	mMerger := f.takeMerger("m", headM, pullM)
	status, mMerge, message := f.merge(pullM, headM)
	if status != http.StatusOK || mMerge == "" {
		t.Fatalf("the protected merge of M's #%d at %s answered %d %q", pullM, headM, status, message)
	}
	f.recordMerge(pullM, headM, mMerge)
	view := f.awaitDelivered("m")
	f.report(mMerger, mergedFacts("Merged M.", headM, pullM, mMerge))
	if delivered := typedPlanSlot(t, view, "m").Attempt; delivered != mReport.Run {
		t.Fatalf("M was delivered by attempt %s, not by its one reported attempt %s", delivered, mReport.Run)
	}
	mKept := func(stage string, view dispatch.WorkflowSnapshot) {
		t.Helper()
		if m := typedPlanSlot(t, view, "m"); m.Attempt != mReport.Run || !attestationAttempt(t, view, m.Attempt).Delivered || len(f.returns(view, mReport.Run)) != 0 {
			t.Fatalf("%s: delivered M did not keep its work %s: slot %+v, returns %+v", stage, mReport.Run, m, f.returns(view, mReport.Run))
		}
	}

	// Q finishes its unmerged work, the head of the pull request only E delivers, and E's tester passes it while the
	// required build is still in progress.
	qReport := f.report(q, report.Facts{Summary: "Implemented Q.", Commit: headQ})
	tester := f.take("e", claim.RoleTester, headQ, 0, pullQ)
	f.ci(headQ, branchQ, "")
	passed := f.tested(headQ, "pass")
	pass := f.report(tester, pullFacts("Q behaves as planned on E's candidate.", headQ, pullQ))
	f.requireUnfinished("the required build is in progress at E's candidate", "e", 3*time.Second)
	f.ci(headQ, branchQ, "success")
	// The tester owns the output it delivers, so a reviewer independent of it passes that head before the merge.
	review := f.take("er", claim.RoleReviewer, headQ, 0, pullQ)
	f.report(review, report.Facts{Summary: "Reviewed E's candidate.", Commit: headQ, Verdict: "pass"})
	merger := f.takeMerger("e", headQ, pullQ)

	// The required build then fails at the candidate. That result alone returns nothing and wakes no tester.
	testerLaunches := launchesOfToken(f.r.rt, tester.worker.token)
	f.ci(headQ, branchQ, "failure")
	if testwait.Holds(5*time.Second, testwait.Poll, func() bool {
		view := f.view()
		return len(view.CIFailures) != 0 || len(view.FailureRounds) != 0 || typedPlanSlot(t, view, "q").Attempt != qReport.Run ||
			typedPlanSlot(t, view, "e").Attempt != pass.Run || len(f.returns(view, pass.Run)) != 0 ||
			launchesOfToken(f.r.rt, tester.worker.token) != testerLaunches || len(f.notices()) != 0
	}) {
		view := f.view()
		t.Fatalf("the failed build alone returned work or woke the tester: failures %+v, rounds %+v, Q %s, E %s, returns of E %+v, tester launches %d (was %d), notices %+v",
			view.CIFailures, view.FailureRounds, typedPlanSlot(t, view, "q").Attempt, typedPlanSlot(t, view, "e").Attempt,
			f.returns(view, pass.Run), launchesOfToken(f.r.rt, tester.worker.token), testerLaunches, f.notices())
	}
	mKept("the failed build at E's candidate", f.view())

	// The protected merge refuses the candidate, and the merger reports the refusal and its cause.
	status, merged, refused := f.merge(pullQ, headQ)
	if status == http.StatusOK || merged != "" || refused == "" {
		t.Fatalf("the protected merge of #%d at %s answered %d %q at %q, want a refusal", pullQ, headQ, status, refused, merged)
	}
	cause := "The protected merge refused E's candidate because its required build failed: " + refused
	refusal := f.report(merger, report.Facts{Summary: cause, Commit: headQ, Verdict: "fail",
		FailedTasks: []string{typedPlanSlot(t, f.view(), "e").Key}})
	// Dispatch returns the work a merger holds once the merger's worker stops.
	f.endLaunch(merger)
	view = f.awaitReturn("e", pass.Run, "the merger's refusal to return the tester's work")
	back := f.returns(view, pass.Run)
	if len(back) != 1 || !slices.Contains(back[0].Findings, refusal.ID) || back[0].FixCheck != "" || len(view.CIFailures) != 0 {
		t.Fatalf("the merger's refusal did not return the tester's work once with receipt %s and no CI fix: returns %+v, failures %+v",
			refusal.ID, back, view.CIFailures)
	}
	if typedPlanSlot(t, view, "q").Attempt != qReport.Run || len(f.returns(view, qReport.Run)) != 0 || len(view.Defects) != 0 {
		t.Fatalf("the merger's refusal returned Q or recorded a defect: Q %s, returns %+v, defects %+v",
			typedPlanSlot(t, view, "q").Attempt, f.returns(view, qReport.Run), view.Defects)
	}
	mKept("the merger's refusal", view)
	retest := f.take("e", claim.RoleTester, headQ, 0, pullQ)
	if retest.start.Run != back[0].ID || !strings.Contains(retest.message, refused) {
		t.Fatalf("the returned tester %s did not receive the merger's refusal and cause %q:\n%s", retest.start.Run, refused, retest.message)
	}

	// The tester's report naming Q returns Q once; E tests the corrected Q before the merge delivers it. The refusal
	// shows the tester's earlier pass at the candidate was wrong, so the tester withdraws it and records the failure.
	f.retract(passed, "The required build failure at the candidate shows the earlier pass was wrong.")
	f.tested(headQ, "fail")
	f.report(retest, report.Facts{Summary: "Q fails its test.", Commit: headQ, FailedTasks: []string{"q"}})
	view = f.awaitReturn("q", qReport.Run, "the tester's report to return Q")
	if back := f.returns(view, qReport.Run); len(back) != 1 || len(view.Defects) != 0 {
		t.Fatalf("the tester's report returned Q %d times, want once, and recorded defects %+v, want none: %+v", len(back), view.Defects, back)
	}
	mKept("the tester's report naming Q", view)
	fix := f.take("q", claim.RoleImplementer, "", 0, pullQ)
	headFix := f.r.repo.Commit(t, branchQ, map[string]string{"q.txt": "Q's corrected change\n"}, "Repair Q")
	moveAttestationPull(f.r, db, pullQ, headQ, headFix)
	f.report(fix, report.Facts{Summary: "Repaired Q.", Commit: headFix})
	fresh := f.take("e", claim.RoleTester, headFix, 0, pullQ)
	if fresh.start.Run == retest.start.Run {
		t.Fatalf("E did not test the corrected Q at %s: %+v", headFix, fresh.start)
	}
	f.ci(headFix, branchQ, "success")
	f.tested(headFix, "pass")
	f.report(fresh, pullFacts("The corrected Q behaves as planned.", headFix, pullQ))
	review = f.take("er", claim.RoleReviewer, headFix, 0, pullQ)
	f.report(review, report.Facts{Summary: "Reviewed the corrected Q.", Commit: headFix, Verdict: "pass"})
	final := f.takeMerger("e", headFix, pullQ)
	status, merge, message := f.merge(pullQ, headFix)
	if status != http.StatusOK || merge == "" || !f.r.ancestor(headFix, merge) {
		t.Fatalf("the protected merge of #%d at %s answered %d %q at %q, want the merge", pullQ, headFix, status, message, merge)
	}
	f.recordMerge(pullQ, headFix, merge)
	f.awaitMergeRecorded(pullQ, headFix)
	f.report(final, mergedFacts("Merged the tested Q.", headFix, pullQ, merge))
	view = f.awaitDelivered("e")
	if back := f.returns(view, qReport.Run); len(back) != 1 || len(view.CIFailures) != 0 {
		t.Fatalf("Q returned %d times across the case, want once; failures %+v", len(back), view.CIFailures)
	}
	mKept("E's delivery", view)
}

const fixEndCheckerDeliveryPlan = `:::plan_task{#n role="implementer" merges="false" workspace="worktree"}
Implement input N.
:::

:::plan_task{#o role="implementer" merges="false" workspace="worktree"}
Implement input O.
:::

:::plan_task{#f role="tester" needs=%[1]q attests=%[1]q pull_request=%[2]q merges="true"}
Check both inputs on the joined pull request. If the required build fails, name only the failed input.
:::

:::plan_task{#fr role="reviewer" needs=%[3]q attests=%[3]q}
Review the head F delivers.
:::
`

// fixEndCheckerDelivery proves F: N and O finish unmerged work that only F delivers, on a joined pull request F's
// checker holds; F has no implementer. The required build fails at F's head: Dispatch tells the checker, and F is
// neither cancelled nor passed, nor merged, and no fix starts. The checker names only N, so N returns once and O
// keeps its work, with no defect in its place. The corrected N joins O's unchanged input, passes its required build
// and merges; one required result after the merge stays pending, so the issue stays open and no new change starts.
func fixEndCheckerDelivery(t *testing.T) {
	var branchN, joinBranch, headN, headO, joined string
	var provider *pgx.Conn
	var pull int
	f := newFixEndOn(t, fixEndTested|fixEndReleased, func(r *tasksRig, link func(...string) string) string {
		issue := claim.IssueBranch(r.key)
		branchN, joinBranch = issue+".n", issue+".join"
		branchO := issue + ".o"
		headN = r.repo.Commit(t, branchN, map[string]string{"n.txt": "N's broken change\n"}, "Implement N")
		headO = r.repo.Commit(t, branchO, map[string]string{"o.txt": "O's change\n"}, "Implement O")
		r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+joinBranch, headN)
		joined = mergeAttestationInput(r, joinBranch, branchO)
		provider, pull = attestationPull(r, joinBranch, joined, r.repo.Head(t, "main"))
		return fmt.Sprintf(fixEndCheckerDeliveryPlan, link("n", "o"), fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, pull), link("f"))
	}, func(r *tasksRig) { awaitPullRead(t, provider, pull) })
	n := f.take("n", claim.RoleImplementer, f.base, 0)
	o := f.take("o", claim.RoleImplementer, f.base, 0)
	first := f.report(n, report.Facts{Summary: "Implemented N.", Commit: headN})
	other := f.report(o, report.Facts{Summary: "Implemented O.", Commit: headO})
	implementers := taskRoleRuntimeStarts(f.r, claim.RoleImplementer)
	checker := f.take("f", claim.RoleTester, joined, pull)

	// The required build fails at F's head. Dispatch tells F's checker; F is held, and no fix starts.
	f.ci(joined, joinBranch, "failure")
	f.requireNotice("the current failure at F's head", checker.worker.token, pull, joined)
	f.requireUnfinished("the required build fails at F's head", "f", 3*time.Second)
	view := f.view()
	if slot := typedPlanSlot(t, view, "f"); slot.Cancelled || slot.Attempt != checker.start.Run || attestationAttempt(t, view, checker.start.Run).PassStands ||
		len(view.CIFailures) != 0 || typedPlanSlot(t, view, "n").Attempt != first.Run || typedPlanSlot(t, view, "o").Attempt != other.Run ||
		taskRoleRuntimeStarts(f.r, claim.RoleImplementer) != implementers {
		t.Fatalf("the failed build cancelled or passed F, or started a fix: F %+v, failures %+v, N %s, O %s, implementer starts %d (was %d)",
			slot, view.CIFailures, typedPlanSlot(t, view, "n").Attempt, typedPlanSlot(t, view, "o").Attempt,
			taskRoleRuntimeStarts(f.r, claim.RoleImplementer), implementers)
	}

	// The checker names only N: N returns once, O keeps its work, and Dispatch records no defect in their place.
	f.tested(joined, "fail")
	f.report(checker, report.Facts{Summary: "N fails its test. Repair only N.", Commit: joined, FailedTasks: []string{"n"}})
	view = f.awaitReturn("n", first.Run, "the checker's report to return N")
	if back := f.returns(view, first.Run); len(back) != 1 || typedPlanSlot(t, view, "o").Attempt != other.Run ||
		len(f.returns(view, other.Run)) != 0 || len(view.Defects) != 0 {
		t.Fatalf("the checker's report naming N returned %+v, O %s with returns %+v, defects %+v; want N once and O kept",
			back, typedPlanSlot(t, view, "o").Attempt, f.returns(view, other.Run), view.Defects)
	}

	// N corrects its work; the join takes N's new input beside O's unchanged one, and F checks it again.
	repair := f.take("n", claim.RoleImplementer, "", 0)
	fixed := f.r.repo.Commit(t, branchN, map[string]string{"n.txt": "N's corrected change\n"}, "Repair N")
	corrected := mergeAttestationInput(f.r, joinBranch, branchN)
	if !f.r.ancestor(fixed, corrected) || !f.r.ancestor(headO, corrected) || !f.r.ancestor(joined, corrected) {
		t.Fatalf("the corrected join %s lacks N's repair %s or O's unchanged input %s", corrected, fixed, headO)
	}
	moveAttestationPull(f.r, provider, pull, joined, corrected)
	second := f.report(repair, report.Facts{Summary: "Repaired N.", Commit: fixed})
	fresh := f.take("f", claim.RoleTester, corrected, pull)
	inputs := attestationAttempt(t, f.view(), fresh.start.Run).Inputs
	if len(inputs) != 2 || !slices.ContainsFunc(inputs, func(in dispatch.WorkflowInput) bool { return in.Attempt == second.Run && in.Attests }) ||
		!slices.ContainsFunc(inputs, func(in dispatch.WorkflowInput) bool { return in.Attempt == other.Run && in.Attests }) {
		t.Fatalf("F's new check does not attest N's repair %s and O's unchanged attempt %s: %+v", second.Run, other.Run, inputs)
	}
	f.ci(corrected, joinBranch, "success")
	f.tested(corrected, "pass")
	// F merges, so its pass names the pull request it delivers.
	f.report(fresh, pullFacts("Both inputs pass on the corrected join.", corrected, pull))
	// F's checker owns the output it delivers, so a reviewer independent of it passes that head before the merge.
	review := f.take("fr", claim.RoleReviewer, corrected, 0, pull)
	f.report(review, report.Facts{Summary: "Reviewed the corrected join.", Commit: corrected, Verdict: "pass"})
	merger := f.takeMerger("f", corrected, pull)
	status, merge, message := f.merge(pull, corrected)
	if status != http.StatusOK || merge == "" || !f.r.ancestor(fixed, merge) || !f.r.ancestor(headO, merge) {
		t.Fatalf("the protected merge of #%d at %s answered %d %q at %q, want a merge holding N's repair and O's input", pull, corrected, status, message, merge)
	}
	f.recordMerge(pull, corrected, merge)
	f.awaitMergeRecorded(pull, corrected)
	f.report(merger, mergedFacts("Merged the corrected join.", corrected, pull, merge))
	view = f.awaitDelivered("f")

	// One required result after the merge is still pending. The architect asks to close the issue: Dispatch refuses
	// the close, the issue stays open, and no new change starts.
	starts, generation := taskRoleRuntimeStarts(f.r, claim.RoleImplementer), view.Plan.Generation
	if status, answer := f.r.d.request(http.MethodPost, "/legion/v1/roots/close", map[string]any{
		"grantId": f.architect.grant(), "issue": f.r.key, "reason": "The corrected join is merged.",
	}, false); status != http.StatusOK {
		t.Fatalf("the architect's close request = %d %s, want it queued", status, answer)
	}
	var closing fixEndClose
	testwait.WithinPolling(t, fixEndWait, testwait.Poll, "Dispatch's answer to the architect's close request", func() bool {
		if err := f.r.personRead("/api/v2/issues/"+f.r.key+"/close", &closing); err != nil {
			t.Fatalf("read Dispatch's close of %s: %v", f.r.key, err)
		}
		return closing.State != "open" || closing.Request != nil && closing.Request.Outcome != "" && closing.Request.Outcome != "pending"
	})
	if closing.State != "open" || closing.Request == nil || closing.Request.Outcome != "refused" || closing.Request.Code == nil ||
		*closing.Request.Code != "ISSUE_CHECKS_NOT_PASSING" || !strings.Contains(closing.Request.Reason, "released") {
		t.Fatalf("the close with the required result after the merge missing = %+v, want the issue open and the close refused for the released check", closing)
	}
	if testwait.Holds(3*time.Second, testwait.Poll, func() bool {
		view = f.view()
		return !view.Open || view.Status == "done" || view.Plan.Generation != generation || taskRoleRuntimeStarts(f.r, claim.RoleImplementer) != starts
	}) {
		t.Fatalf("with a required result after the merge pending, the issue closed or a new change started: open %t, status %s, generation %d (was %d), implementer starts %d (was %d)",
			view.Open, view.Status, view.Plan.Generation, generation, taskRoleRuntimeStarts(f.r, claim.RoleImplementer), starts)
	}
	if back := f.returns(view, first.Run); len(back) != 1 || len(f.returns(view, other.Run)) != 0 {
		t.Fatalf("across F, N returned %d times and O %d times, want once and never", len(back), len(f.returns(view, other.Run)))
	}
}

type fixEndClose struct {
	State   string `json:"state"`
	Request *struct {
		Outcome string  `json:"outcome"`
		Code    *string `json:"code"`
		Reason  string  `json:"reason"`
	} `json:"request"`
}
