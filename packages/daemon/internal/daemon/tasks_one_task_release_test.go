package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

var defaultStepsAtTesting = leftIssue{source: record.PlanSourceDefault, task: stepplan.DefaultTask,
	steps: []string{"implementer", "tester", "reviewer"}, place: 2}

func TestAnIssueThatRunsAtTheReleaseKeepsItsWorkingCopy(t *testing.T) {
	t.Parallel()
	r := seedLeftIssueRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), defaultStepsAtTesting)
	want := r.issuesCopy()
	stage, err := store.ReadTaskWorkflowImport(t.Context(), r.st.Pool(), r.key)
	if err != nil || stage.ID == "" || stage.Imported {
		t.Fatalf("read the staged release import: %+v, %v", stage, err)
	}
	type retainedPhase struct {
		Role claim.Role `json:"role"`
		Task string     `json:"entry_task"`
	}
	var source struct {
		Phases []retainedPhase `json:"phases"`
	}
	if err := json.Unmarshal(stage.Legacy, &source); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(source.Phases, func(row retainedPhase) bool {
		step, ok := taskStepOf(shimwire.Prompt{Message: row.Task})
		return ok && row.Role == claim.RoleTester && step.phase == string(phase.Testing) && step.place == 2 && step.copy() == want
	}) {
		t.Fatalf("the import did not retain the predecessor tester's exact entry on %+v: %+v", want, source.Phases)
	}

	client := typedPlanDispatchClient(t, r.cfg)
	w := &workflowRuntime{pool: r.st.Pool(), dispatch: client, outbox: &outbox{}, engine: new(workflow.Engine),
		dispatchProject: r.cfg.Project, log: quietLogger()}
	if err := w.prepareTaskWorkflow(t.Context(), r.key); err != nil {
		t.Fatalf("import the released workflow: %v", err)
	}
	view := readTypedPlan(t, client, r.key)
	if view.Plan == nil || len(view.Plan.Tasks) != 3 {
		t.Fatalf("the older implementation, test and review did not become three selected tasks: %+v", view.Plan)
	}
	implementation, tester, reviewer := view.Plan.Tasks[0], view.Plan.Tasks[1], view.Plan.Tasks[2]
	if implementation.Role != "implementer" || tester.Role != "tester" || reviewer.Role != "reviewer" ||
		!slices.Equal(tester.Needs, []string{implementation.ID}) || !slices.Equal(reviewer.Needs, []string{tester.ID}) ||
		!slices.Equal(reviewer.Attests, []string{implementation.ID}) {
		t.Fatalf("the imported graph lost the predecessor's ordered implementation, test and review: %+v", view.Plan.Tasks)
	}
	if head := r.repo.Head(t, want.branch); head == "" || r.openPullOf(want.branch) != r.number {
		t.Fatalf("the released working copy %s did not keep a head and open pull request %d", want.branch, r.number)
	}

	if given, want := r.branchesGiven(), []string{claim.IssueBranch(r.key) + " one task"}; !slices.Equal(given, want) {
		t.Fatalf("plan_branches holds %v for %s, want %v alone, the issue's branch the upgrade gave as to a plan of one task: no name is given", given, r.key, want)
	}
	if queued := r.queued(); slices.Contains(queued, "task_branch") {
		t.Fatalf("the outbox queued the rows %v for %s after the upgrade, want no task_branch row", queued, r.key)
	}
	if complete, err := store.ReadTaskWorkflowImport(t.Context(), r.st.Pool(), r.key); err != nil ||
		!complete.Imported || complete.ID != stage.ID {
		t.Fatalf("import receipt did not settle the staged release %s: %+v, %v", stage.ID, complete, err)
	}
}

func TestAnIssueOfOneTaskGoesOnAcrossTheRelease(t *testing.T) {
	t.Parallel()
	ofTwoSteps := []string{"implementer", "reviewer"}
	for _, tc := range []struct {
		name string
		left leftIssue
	}{
		{"left at its step 1 of implementer reviewer", leftIssue{source: record.PlanSourceOwner, task: "a", steps: ofTwoSteps, place: 1}},
		{"left at its step 2 of implementer reviewer", leftIssue{source: record.PlanSourceOwner, task: "a", steps: ofTwoSteps, place: 2}},
		{"held at testing", leftIssue{source: defaultStepsAtTesting.source, task: defaultStepsAtTesting.task, steps: defaultStepsAtTesting.steps,
			place: defaultStepsAtTesting.place, held: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newLeftIssueRig(t, tc.left)
			r.meet(claim.RoleArchitect)
			r.resumedInItsSession(claim.RoleArchitect)
			r.wentOnFromItsTask()
		})
	}
}

func (r *leftIssueRig) branchesGiven() []string {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select branch, one_task from plan_branches where issue = $1 order by generation, branch`, r.key)
	if err != nil {
		r.t.Fatalf("read the names given for %s: %v", r.key, err)
	}
	defer rows.Close()
	var given []string
	for rows.Next() {
		var branch string
		var oneTask bool
		if err := rows.Scan(&branch, &oneTask); err != nil {
			r.t.Fatal(err)
		}
		if oneTask {
			branch += " one task"
		}
		given = append(given, branch)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return given
}

func (r *leftIssueRig) seedContinuation() {
	r.seedRebuiltLaunch()
	if r.left.place == 1 {
		return
	}
	r.keepPriorImplementation()
	t := r.t
	ctx := t.Context()
	pool := r.st.Pool()
	role := r.left.role()
	token := string(r.token(role))
	var started time.Time
	if err := pool.QueryRow(ctx, `select entry_raised_at from phases where issue = $1 and step_task = $2 and step_place = $3`,
		r.key, r.left.task, r.left.place).Scan(&started); err != nil {
		t.Fatalf("read the predecessor's %s entry: %v", role, err)
	}
	place := record.StepPlace{Task: r.left.task, Kind: record.PlaceStep, Place: r.left.place}
	run := record.StepRecord{
		ID: workflow.StepID(r.key, 1, place, 1), Task: place.Task, Step: place.Place, Kind: place.Kind,
		Role: string(role), Type: string(stepTypes[string(role)]), Agent: token, Generation: 1,
		StartedAt: &started, StartCommit: &r.implementationHead,
		StepPullRequest: &record.StepPullRequest{Repo: liveRepo, Number: r.number},
	}
	if _, err := pool.Exec(ctx, `insert into step_starts (issue, generation, task, kind, place, starts, claim, role,
		entry, branch, pr_repo, pr_number, started_at, start_commit, run, record)
		values ($1, 1, $2, 'step', $3, 1, $4, $5, 1, $6, $7, $8, $9, $10, 'open', $11)`,
		r.key, place.Task, place.Place, token, role, claim.IssueBranch(r.key), liveRepo, r.number, started, r.implementationHead, run); err != nil {
		t.Fatalf("record the predecessor's open %s run at %s: %v", role, r.implementationHead, err)
	}
	if _, err := pool.Exec(ctx, `update claims set given_entry = 1, served_entry = 1 where token = $1`, token); err != nil {
		t.Fatalf("record which entry the predecessor's %s served: %v", role, err)
	}
}

// seedUncountedReview leaves the store as a release that counted the implementation's start and
// recorded its result, but counted no start of the review it left launching.
func (r *leftIssueRig) seedUncountedReview() {
	r.seedRebuiltLaunch()
	r.keepPriorImplementation()
}

// seedRebuiltLaunch brings the store to the schema of the release that recorded step commits and
// records the rebuilt role profile of the working role's launch, as that release wrote it.
func (r *leftIssueRig) seedRebuiltLaunch() {
	t := r.t
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	const stepCommits = 20261208143936
	before := releaseBeforeSchema(t).Version
	applyMigrationsByHand(t, r.st, slices.DeleteFunc(all, func(m migrations.Migration) bool {
		return m.Version <= before || m.Version > stepCommits
	}))
	role := r.left.role()
	if _, err := r.st.Pool().Exec(t.Context(), `insert into claim_launches (claim, generation, role_profile)
		values ($1, 1, $2)`, string(r.token(role)), runtime.RebuiltRoleProfile); err != nil {
		t.Fatalf("record the predecessor's role profile for %s: %v", role, err)
	}
}

func (r *leftIssueRig) keepPriorImplementation() {
	t := r.t
	t.Helper()

	task := r.left.task
	branch := claim.IssueBranch(r.key)
	head := r.repo.Head(t, branch)
	r.implementationHead = head
	role := claim.RoleImplementer
	place := record.StepPlace{Task: task, Kind: record.PlaceStep, Place: 1}
	at := time.Now().UTC().Truncate(time.Microsecond)
	started, ended := at.Add(-3*time.Hour), at.Add(-2*time.Hour)
	run := record.StepRecord{
		ID: workflow.StepID(r.key, 1, place, 1), Task: task, Step: place.Place, Kind: place.Kind,
		Role: string(role), Type: string(stepplan.TypeImplementation), Agent: string(r.token(role)),
		Generation: 1, StartedAt: &started,
		StepPullRequest: &record.StepPullRequest{Repo: liveRepo, Number: r.number},
	}
	ctx := t.Context()
	pool := r.st.Pool()
	if _, err := pool.Exec(ctx, `insert into step_starts (issue, generation, task, kind, place, starts, claim, role,
		entry, branch, pr_repo, pr_number, started_at, end_commit, run, record)
		values ($1, 1, $2, 'step', 1, 1, $3, $4, 1, $5, $6, $7, $8, $9, 'ended', $10)`,
		r.key, task, run.Agent, run.Role, branch, liveRepo, r.number, started, head, run); err != nil {
		t.Fatalf("record the predecessor's ended implementation: %v", err)
	}
	run.EndedAt, run.Result, run.EndCommit = &ended, new("passed"), &head
	session := "ses_implementer_" + strings.ToLower(r.key)
	hand, err := typedPlanDispatchClient(t, r.cfg).WriteHandoff(ctx, dispatch.HandoffWrite{
		Issue: r.key, Phase: "implement", Session: session, Key: run.ID,
		Body: fmt.Sprintf(`{"schemaVersion":1,"phase":"implement","issue":%q,"summary":"Completed before the release"}`, r.key),
	})
	if err != nil {
		t.Fatalf("publish the predecessor's implementation report: %v", err)
	}
	r.implementationHandoff = hand.ID
	run.Session, run.Report = &session, &hand.ID
	if _, err := pool.Exec(ctx, `update phases set handoff_record = $2, handoff_version = $3
		where issue = $1 and role = 'implementer'`, r.key, hand.ID, hand.Version); err != nil {
		t.Fatalf("record the implementation handoff on the predecessor's phase: %v", err)
	}
	row, err := record.NewOutboxRow(r.key, run, ended)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into outbox (issue, kind, payload, attempts, next_at, last_error)
		values ($1, $2, $3, 0, $4, '')`, row.Issue, row.Kind, row.Payload, row.NextAt); err != nil {
		t.Fatalf("queue the predecessor's implementation result: %v", err)
	}
}

func (r *leftIssueRig) wentOnFromItsTask() {
	r.t.Helper()
	role := r.left.role()
	if !r.left.held {
		r.meet(role)
		r.resumedInItsSession(role)
	}

	start := int64(0)
	if r.left.place > 1 {
		start = 1
	}
	want := workflow.StepID(r.key, 1, record.StepPlace{Task: r.left.task, Kind: record.PlaceStep, Place: r.left.place}, start)
	client := typedPlanDispatchClient(r.t, r.cfg)
	ctx := r.t.Context()
	testwait.Eventually(r.t, "the boot's first task roster pass to finish", func() bool {
		var done bool
		if err := r.st.Pool().QueryRow(ctx, `select exists (
			select 1 from daemon_boot b join processed_events e
			on e.source = 'daemon' and e.event_id = 'boot-pass:' || b.project || ':' || b.id
			where b.project = $1)`, r.cfg.Project).Scan(&done); err != nil {
			r.t.Fatalf("read the first roster pass: %v", err)
		}
		return done
	})
	view, err := client.WorkflowSnapshot(ctx, r.key)
	if err != nil || view.Plan == nil {
		r.t.Fatalf("read the imported plan of %s: %+v, %v", r.key, view.Plan, err)
	}
	if len(view.Plan.Tasks) != len(r.left.steps) {
		r.t.Fatalf("the imported plan has %d tasks, want %d: %+v", len(view.Plan.Tasks), len(r.left.steps), view.Plan.Tasks)
	}
	task := view.Plan.Tasks[r.left.place-1]
	attempt, found := taskAttemptOf(view, want)
	if !found || !attempt.Current || attempt.Task != task.ID || attempt.Definition.Role != string(role) {
		r.t.Fatalf("Dispatch did not keep %s as the current attempt for %s at predecessor step %d: %+v", want, task.ID, r.left.place, view.Attempts)
	}
	if r.left.held {
		r.keptTheFailedTester(attempt)
	} else {
		r.keptTheActiveLaunch(client, attempt, role, string(r.token(role)), r.number)
	}
	if r.left.place > 1 {
		r.keptTheImplementationResult(view, attempt)
	}
	if r.left.held {
		r.retryTheFailedTester(client, attempt)
	}
}

// keptTheActiveLaunch checks that attempt holds one live launch, launch 1, by agent in the role's
// recorded session, at the implementation's head on pull request pull, that the role's claim holds
// it, and that the claim owes its task. An imported launch names the claim as its agent and keeps
// the predecessor's pull request; a launch the daemon reserves names the attempt's agent key, and
// one for a task whose definition names no pull request works at the attested commit alone.
func (r *leftIssueRig) keptTheActiveLaunch(client *dispatch.HTTPClient, attempt dispatch.WorkflowAttempt, role claim.Role, agent string, pull int) {
	r.t.Helper()
	ctx := r.t.Context()
	session := r.sessions[role]
	if len(attempt.Launches) != 1 {
		r.t.Fatalf("attempt %s has %d launches, want the original launch alone", attempt.ID, len(attempt.Launches))
	}
	launch := attempt.Launches[0]
	if launch.Number != 1 || launch.Agent != agent || launch.Session != session ||
		launch.Retired || launch.EndedAt != nil {
		r.t.Fatalf("attempt %s did not retain %s's live launch by %s in session %s: %+v", attempt.ID, role, agent, session, launch)
	}
	key := claim.TaskLaunch{Issue: r.key, Task: attempt.TaskKey, Attempt: attempt.ID, Launch: launch.Number}
	saved, err := r.st.ReadTaskLaunch(ctx, key, attempt.TeamRun)
	if err != nil || saved.Claim != r.token(role) {
		r.t.Fatalf("read the exact saved launch of %s: claim %s, want %s (%v)", role, saved.Claim, r.token(role), err)
	}
	if eligible, err := client.TaskLaunchEligible(ctx, key, session, saved.TaskLaunchProof); err != nil || !eligible {
		r.t.Fatalf("the original launch of %s in session %s cannot continue: eligible %t, %v", role, session, eligible, err)
	}
	if r.left.place > 1 && (launch.Placement == nil || launch.Placement.Revision != r.implementationHead ||
		launch.Placement.Repository != liveRepo || launch.Placement.PullRequest != pull) {
		r.t.Fatalf("the %s lost its placement at %s in %s#%d: %+v",
			role, r.implementationHead, liveRepo, pull, launch.Placement)
	}
	worker := r.claims[r.token(role)]
	request := api.OwedRequest{ClaimToken: worker.token, SessionID: worker.session, Secret: worker.secret}
	current := r.d.claim(worker.token)
	want := fmt.Sprintf("task:%s:%s:%d:%d:%s", r.key, attempt.ID, launch.Number, current.Generation, key.Task)
	var owed api.OwedResponse
	var status int
	if !testwait.Holds(5*time.Second, testwait.Poll, func() bool {
		var body []byte
		status, body = r.d.request(http.MethodPost, "/legion/v1/claims/owed", request, false)
		if err := json.Unmarshal(body, &owed); err != nil {
			r.t.Fatalf("read %s's owed work: HTTP %d %q (%v)", role, status, body, err)
		}
		return status == http.StatusOK && owed.Owes && owed.WorkID == want
	}) {
		r.t.Fatalf("%s's owed work = HTTP %d %+v, want %s", role, status, owed, want)
	}
	r.t.Logf("%s owes %s", role, owed.WorkID)
}

func (r *leftIssueRig) keptTheImplementationResult(view dispatch.WorkflowSnapshot, continued dispatch.WorkflowAttempt) {
	r.t.Helper()
	want := workflow.StepID(r.key, 1, record.StepPlace{Task: r.left.task, Kind: record.PlaceStep, Place: 1}, 1)
	implementation, found := taskAttemptOf(view, want)
	pull := implementation.Report
	if !found || pull == nil || pull.Commit != r.implementationHead || pull.HandoffID != r.implementationHandoff ||
		implementation.Decision != "pass" || pull.PullRequest == nil ||
		pull.PullRequest.Repository != liveRepo || pull.PullRequest.Number != r.number {
		r.t.Fatalf("the predecessor's completed implementation %s at %s did not survive the import: %+v",
			want, r.implementationHead, view.Attempts)
	}
	if !slices.Contains(continued.Inputs, dispatch.WorkflowInput{Attempt: want, Attests: true}) {
		r.t.Fatalf("the continued %s lost its input %s: %+v", r.left.role(), want, continued.Inputs)
	}
	for _, attempt := range view.Attempts {
		if attempt.ID != want && attempt.Task == view.Plan.Tasks[0].ID {
			r.t.Fatalf("the upgrade started a second implementation attempt: %+v", attempt)
		}
	}
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == r.key && call.Spec.Role == claim.RoleImplementer {
			r.t.Fatalf("the upgrade launched an implementer again although %s was already at %s", r.key, r.left.role())
		}
	}
}

func (r *leftIssueRig) keptTheFailedTester(attempt dispatch.WorkflowAttempt) {
	r.t.Helper()
	if issue := readIssue(r.t, r.st.Pool(), r.key); issue == nil || issue.Phase != phase.Testing || issue.Generation != 1 {
		r.t.Fatalf("the obsolete hold did not clear at the original testing position: %+v", issue)
	}
	token := r.token(claim.RoleTester)
	tester, found, err := r.st.ReadClaim(r.t.Context(), token)
	if err != nil || !found || tester.State != supervise.StateFailed || tester.Session != r.sessions[claim.RoleTester] ||
		tester.Budgets.LaunchFailures != 3 || len(attempt.Launches) != 0 {
		r.t.Fatalf("the upgraded tester claim %s is %s in session %s with %d launch failures (found %t, error %v). Its attempt has launches %+v",
			token, tester.State, tester.Session, tester.Budgets.LaunchFailures, found, err, attempt.Launches)
	}
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == r.key && call.Spec.Role == claim.RoleTester {
			r.t.Fatalf("the upgrade launched a tester before its architect acted on failure: %+v", call.Spec.Claim)
		}
	}
	testwait.Eventually(r.t, "the exhausted tester's failure to reach its architect", func() bool {
		for _, line := range loggedLines(r.t, r.logs.String(), `"msg":"outbox notice published"`) {
			if line["kind"] == "worker-died" && line["issue"] == r.key && line["architect"] == string(r.token(claim.RoleArchitect)) {
				return true
			}
		}
		return false
	})
}

func (r *leftIssueRig) retryTheFailedTester(client *dispatch.HTTPClient, attempt dispatch.WorkflowAttempt) {
	r.t.Helper()
	role := claim.RoleTester
	token := r.token(role)
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", nil, true)
	if status != http.StatusAccepted && status != http.StatusOK {
		r.t.Fatalf("retry the failed tester %s: HTTP %d %s", token, status, body)
	}
	ctx := r.t.Context()
	var current dispatch.WorkflowAttempt
	if !testwait.Holds(8*time.Second, testwait.Poll, func() bool {
		view, err := client.WorkflowSnapshot(ctx, r.key)
		if err != nil {
			r.t.Fatalf("read the plan after the retry: %v", err)
		}
		current, _ = taskAttemptOf(view, attempt.ID)
		return current.Current && len(current.Launches) != 0
	}) {
		tester, _, err := r.st.ReadClaim(ctx, token)
		r.t.Fatalf("the operator's retry answered %d %s. Attempt %+v has no current launch; the tester is %s at generation %d with %d failures (%v)",
			status, body, current, tester.State, tester.Generation, tester.Budgets.LaunchFailures, err)
	}
	r.meet(role)
	r.resumedInItsSession(role)
	// The launch records its session once the resumed process binds it.
	var view dispatch.WorkflowSnapshot
	if !testwait.Holds(5*time.Second, testwait.Poll, func() bool {
		var err error
		if view, err = client.WorkflowSnapshot(ctx, r.key); err != nil {
			r.t.Fatalf("read the plan after the retried tester resumed: %v", err)
		}
		current, _ = taskAttemptOf(view, attempt.ID)
		return len(current.Launches) == 1 && current.Launches[0].Session == r.sessions[role]
	}) {
		r.t.Fatalf("the retried tester's launch did not record its session %s: %+v", r.sessions[role], current.Launches)
	}
	// The testing task's definition names no pull request, so the daemon's launch names none.
	r.keptTheActiveLaunch(client, current, role, taskAgentKey(view, current), 0)
}
