// The rig of the whole-daemon tests of an owner's plan, and of its live driver
// (owner_steps_live_test.go): the walk's rig of the step records (stepRecordsRig) over issues that
// stand at admitted with no design gate and no pull request, so nothing of an issue starts before
// its owner, the architect of its tree, has given its plan (givePlan) and registered its spec
// (openGate). Each fact of GitHub reaches the booted daemon through its own reads and its own
// intake, never through a write to its store: the pull request is listed by GitHub's API from the
// implementer's completion on (the daemon's read of the branch applies the opened), a review is a
// person's on the stream, and the merge is GitHub's envelope on the stream.
package daemon

import (
	"context"
	"fmt"
	"net/http"
	"os"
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
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// ownerStepsRig is the walk's rig over issues whose owner gives their plan before their work
// starts, with the id of each issue's spec, its primary document, by issue, and the role files its
// GitHub serves for liveRepo, by role (servingRoleFile).
type ownerStepsRig struct {
	*stepRecordsRig
	specs     map[string]string
	roleFiles map[claim.Role]func() string
}

// stepAnswer is how the agent of one step of a walk answers: pass, or fail, a tester's verdict
// fail or a review that requests changes, which returns the task to its implementer.
type stepAnswer string

const (
	answerPass stepAnswer = "pass"
	answerFail stepAnswer = "fail"
)

// newOwnerStepsRig sets up dispatch, a running Dispatch, with the run's project, which runs as
// project says (its production check, its default steps), its repository mapping and issues issues,
// each created with a spec, seeds the daemon's store of proof with each issue at admitted with no
// design gate and no pull request (seedAdmitted), boots the daemon at Dispatch and registers each
// tree's architect. Nothing of an issue starts until its gate opens (firstStep). The walk's steps act
// on the first issue until on moves them. configure runs before boot after all issues are seeded.
func newOwnerStepsRig(t *testing.T, proof liveProof, dispatch *scratchDispatch, issues int, project config.Project, configure ...func(*ownerStepsRig)) *ownerStepsRig {
	t.Helper()
	r := seededOwnerStepsRig(t, proof, dispatch, issues, project, newStepRecordsGitHub(t))
	for _, setup := range configure {
		setup(r)
	}
	r.boot()
	r.registerArchitects()
	return r
}

// seededOwnerStepsRig prepares the issues before boot, with the supplied GitHub stand-in.
func seededOwnerStepsRig(t *testing.T, proof liveProof, dispatch *scratchDispatch, issues int, project config.Project, github *stepRecordsGitHub) *ownerStepsRig {
	t.Helper()
	// A Dispatch project key is at most ten characters, and the daemon's project is its Dispatch
	// project, so the run's project is a short one of its own.
	proof.cfg.Project = "OS" + randomSuffix(t)[:6]
	proof.cfg.Projects = map[string]config.Project{proof.cfg.Project: project}
	proof.cfg.AdmissionCap = 8
	var err error
	if proof.project, err = claim.ProjectToken(proof.cfg.Project); err != nil {
		t.Fatal(err)
	}
	number, err := strconv.ParseInt(randomSuffix(t)[:6], 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	r := &ownerStepsRig{stepRecordsRig: &stepRecordsRig{liveProof: proof, dispatch: dispatch, github: github,
		claims: map[claim.Token]*stepClaimant{}, waits: make(chan claim.Token, 16)}, specs: map[string]string{}}
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(r.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	r.cfg.DispatchURL = r.dispatch.base
	r.person(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Owner steps"}, http.StatusCreated, nil)
	r.person(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": liveRepo}, http.StatusOK, nil)
	for place := range issues {
		var spec struct {
			createdIssue
			PrimaryArtifactID string `json:"primary_artifact_id"`
		}
		r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": ownerStepsTitle(t, place),
			"spec": "The issue's change, as its owner states it.\n"}, http.StatusCreated, &spec)
		if spec.PrimaryArtifactID == "" {
			t.Fatalf("Dispatch created %s with no primary document", spec.Key)
		}
		created := spec.createdIssue
		r.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, http.StatusOK, &created)
		r.specs[created.Key] = spec.PrimaryArtifactID
		r.issues = append(r.issues, walkIssue{key: created.Key, title: ownerStepsTitle(t, place), number: int(number) + 1 + place})
		r.on(created.Key)
		r.seedAdmitted(created.Rank, created.LastSeq)
	}
	return r
}

// ownerStepsTitles are the titles of the issues this rig creates past the walk's own
// (walkTitles), in order. Dispatch refuses a new issue whose title is a near copy of an open
// one's, so no two of all of them share a word that counts.
var ownerStepsTitles = []string{"Sixth ticket completes with its report", "Seventh entry idles until CI settles", "Eighth change retests a moved head"}

// ownerStepsTitle is the title of the issue at place: the walk's own where walkTitles holds one,
// else this rig's.
func ownerStepsTitle(t *testing.T, place int) string {
	t.Helper()
	if place < len(walkTitles) {
		return walkTitles[place]
	}
	if beyond := place - len(walkTitles); beyond < len(ownerStepsTitles) {
		return ownerStepsTitles[beyond]
	}
	t.Fatalf("the rig has no title for the issue at place %d: walkTitles holds %d and ownerStepsTitles %d", place, len(walkTitles), len(ownerStepsTitles))
	return ""
}

// registerArchitects registers each tree's architect, whose launch the boot relaunched
// (seedAdmitted), and moves the walk's steps to the first issue.
func (r *ownerStepsRig) registerArchitects() {
	r.t.Helper()
	for _, issue := range r.issues {
		r.on(issue.key)
		r.worker(claim.RoleArchitect)
	}
	r.on(r.issues[0].key)
}

// seedAdmitted records the walk's issue as the daemon holds a root its architect has just begun:
// handed to Legion at admitted, its lifecycle under the workflow, no design gate registered, no
// pull request, and its architect's claim a launch a previous daemon began and never recorded,
// which the boot relaunches.
func (r *ownerStepsRig) seedAdmitted(rank string, seq int64) {
	t := r.t
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return recordtest.WriteIssue(ctx, tx, r.records, record.Issue{
			Key: r.key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: r.key, Project: r.cfg.Project,
			Title: r.title(), Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
			Rank: rank, LastDispatchSeq: seq, HandedOver: true,
		})

	}); err != nil {
		t.Fatalf("seed %s: %v", r.key, err)
	}
	if _, err := r.st.OpenTreeLifecycle(ctx, r.project, r.key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", r.key, err)
	}
	architect := r.token(claim.RoleArchitect)
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
		Token: architect, Project: r.project, Tree: r.key, Issue: r.key, Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
	}); err != nil {
		t.Fatalf("record the architect's unfinished launch on %s: %v", r.key, err)
	}
	writePrompt(t, r.cfg, architect)
}

// title is the walk's issue's title.
func (r *ownerStepsRig) title() string {
	for _, issue := range r.issues {
		if issue.key == r.key {
			return issue.title
		}
	}
	return ""
}

// planOf is the text of a plan.md with one task a whose steps attribute names steps, or names none
// for no steps.
func planOf(steps ...string) string {
	return planOfTask("a", steps...)
}

func planOfTask(task string, steps ...string) string {
	return ":::plan_task{#" + task + " steps=\"" + strings.Join(steps, " ") + "\"}\nMake the change the issue asks for.\n:::\n"
}

// document uploads markdown as the document name onto the walk's issue (documentOf).
func (r *ownerStepsRig) document(name, markdown string) string {
	r.t.Helper()
	return r.documentOf(r.key, name, markdown)
}

// documentOf uploads markdown as the document name onto issue, as a person through Dispatch's
// route, and answers its id. Dispatch stores it at version 1.
func (r *ownerStepsRig) documentOf(issue, name, markdown string) string {
	r.t.Helper()
	var created struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	r.person(http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": name, "content": markdown}, http.StatusCreated, &created)
	if created.Artifact.ID == "" {
		r.t.Fatalf("Dispatch answered the upload of %s on %s with no artifact id", name, issue)
	}
	return created.Artifact.ID
}

// registerPlan is the architect of the walk's issue giving Legion version of the document artifact
// as the issue's plan (registerPlanOf).
func (r *ownerStepsRig) registerPlan(artifact string, version int) (int, string) {
	r.t.Helper()
	return r.registerPlanOf(r.key, artifact, version)
}

// registerPlanOf is the architect of the walk's issue giving Legion version of the document
// artifact as the plan of issue, an issue of its tree (register_plan), answered as the daemon's
// status and body.
func (r *ownerStepsRig) registerPlanOf(issue, artifact string, version int) (int, string) {
	r.t.Helper()
	return r.registerPlanAs(r.worker(claim.RoleArchitect), issue, artifact, version)
}

func (r *ownerStepsRig) registerPlanAs(c *stepClaimant, issue, artifact string, version int) (int, string) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: c.grant(), Issue: issue, ArtifactID: artifact, Version: version}, false)
	return status, string(body)
}

// givePlan writes plan.md on the walk's issue with one task a naming steps (planOf) and has its
// architect give version 1 of it, which the daemon must take.
func (r *ownerStepsRig) givePlan(steps ...string) string {
	r.t.Helper()
	return r.givePlanFor("a", steps...)
}

func (r *ownerStepsRig) givePlanFor(task string, steps ...string) string {
	r.t.Helper()
	artifact := r.document("plan.md", planOfTask(task, steps...))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		r.t.Fatalf("register_plan of %s's plan %q = %d %s, want 200", r.key, strings.Join(steps, " "), status, body)
	}
	return artifact
}

// openGate approves the spec, reports the design, and checks which phase starts first.
func (r *ownerStepsRig) openGate(first phase.Phase) {
	r.t.Helper()
	if got := r.firstStep(); got != first {
		r.t.Fatalf("%s's first phase after its design report is %s, want %s", r.key, got, first)
	}
}

// firstStep completes the design after the spec is approved and returns the phase that starts.
func (r *ownerStepsRig) firstStep() phase.Phase {
	r.t.Helper()
	r.approveDesignGate()
	reportOwnerDesign(r.t, r.d, r.worker(claim.RoleArchitect).grant())
	var stands string
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, r.key+" to leave admitted after its design report", func() bool {
		stands = string(r.d.state().Issues[r.key].Phase)
		return stands != "" && stands != string(phase.Admitted)
	})
	return phase.Phase(stands)
}

func (r *ownerStepsRig) approveDesignGate() {
	r.t.Helper()
	spec := r.specs[r.key]
	r.person(http.MethodPost, "/api/v1/artifacts/"+spec+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated, nil)
	status, body := r.d.request(http.MethodPost, "/legion/v1/gates/register", map[string]any{
		"grantId": r.worker(claim.RoleArchitect).grant(), "issue": r.key, "artifactId": spec, "version": 1}, false)
	if status != http.StatusOK {
		r.t.Fatalf("register_gate of %s = %d %s, want 200", r.key, status, body)
	}
}

func reportOwnerDesign(t *testing.T, d *daemon, grant string) {
	t.Helper()
	status, body := d.request(http.MethodPost, "/legion/v1/handoff/complete", api.HandoffCompleteRequest{
		GrantID: grant, DesignComplete: new(true), Summary: "Design complete.", Report: `{"summary":"Use the issue plan."}`,
	}, false)
	if status != http.StatusOK {
		t.Fatalf("report owner design: %d %s, want 200", status, body)
	}
}

// stepPhase is the phase a step of a plan runs as, which a step word names by its role.
func stepPhase(t *testing.T, step string) phase.Phase {
	t.Helper()
	switch step {
	case "planner":
		return phase.Planning
	case "implementer":
		return phase.Implementing
	case "tester":
		return phase.Testing
	case "reviewer":
		return phase.Reviewing
	case "acceptance:owner":
		return phase.Accepting
	}
	t.Fatalf("the step %q runs as no phase of this release", step)
	return ""
}

// walkSteps drives each step's report, waiting for all reports of a stored join before a return.
// With no stored join, including the no-plan-rows fallback, it walks the steps sequentially.
func (r *ownerStepsRig) walkSteps(steps []string, answers ...stepAnswer) {
	r.t.Helper()
	joined := map[int]bool{}
	if r.runsTogether() {
		rows, err := r.st.Pool().Query(context.Background(), `select position from plan_steps s
			where issue = $1 and generation = (select generation from issues where key = $1)
			and to_jsonb(s)->>'together' = 'true'`, r.key)
		if err != nil {
			r.t.Fatalf("read the joined steps of %s: %v", r.key, err)
		}
		for rows.Next() {
			var position int
			if err := rows.Scan(&position); err != nil {
				rows.Close()
				r.t.Fatal(err)
			}
			joined[position] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			r.t.Fatal(err)
		}
	}
	for place, run := 0, 0; place < len(steps); {
		end := place + 1
		for end < len(steps) && joined[end+1] {
			end++
		}
		failed := false
		for at := place; at < end; at++ {
			answer := answerPass
			if run < len(answers) {
				answer = answers[run]
			}
			run++
			failed = failed || answer == answerFail
			next := stepPhase(r.t, steps[place])
			if at == end-1 {
				switch {
				case failed:
					next = phase.Implementing
				case end < len(steps):
					next = stepPhase(r.t, steps[end])
				default:
					next = r.lastStepInto()
				}
			}
			r.runStep(steps[at], answer, next)
		}
		place = end
		if failed {
			place = slices.Index(steps, "implementer")
		}
	}
	r.retro()
	r.merge()
}

// runStep is one run of step on the walk's issue, its agent answering answer, and the wait for the
// issue to stand in next. The implementer's completion is the first moment GitHub lists the issue's
// pull request, so the daemon reads it on its own.
func (r *ownerStepsRig) runStep(step string, answer stepAnswer, next phase.Phase) {
	t := r.t
	t.Helper()
	switch {
	case step == "planner" && answer == answerPass:
		r.work(claim.RolePlanner, "plan", api.HandoffCompleteRequest{Summary: "planned"}, next)
	case step == "implementer" && answer == answerPass:
		c := r.worker(claim.RoleImplementer)
		c.take()
		r.openImplementerPullRequest(c.token)
		r.finish(c, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead}, next)
	case step == "tester":
		r.work(claim.RoleTester, "test", api.HandoffCompleteRequest{Summary: "the criteria read " + string(answer), Verdict: string(answer), Commit: stepRecordsHead}, next)
	case step == "reviewer":
		state := "APPROVED"
		if answer == answerFail {
			state = "CHANGES_REQUESTED"
		}
		r.review(state, next)
	case step == "acceptance:owner" && answer == answerPass:
		if into := r.signOff(r.key); into != next {
			t.Fatalf("the architect's sign-off of %s moved it into %s, want %s", r.key, into, next)
		}
	default:
		t.Fatalf("the walk has no answer %s for the step %s", answer, step)
	}
}

// openImplementerPullRequest puts the fixture pull request on the branch assigned to its worker.
func (r *ownerStepsRig) openImplementerPullRequest(implementer claim.Token) {
	r.t.Helper()
	if r.github.opened(r.number) {
		return
	}
	tasks := r.d.state().Issues[r.key].Tasks
	if len(tasks) == 0 {
		r.github.open(claim.IssueBranch(r.key), r.number)
		return
	}
	for _, task := range tasks {
		if task.Claim == implementer && task.Branch != "" {
			r.github.open(task.Branch, r.number)
			return
		}
	}
	r.t.Fatalf("%s has no assigned task branch for %s in %+v", r.key, implementer, tasks)
}

// launchesOfRole is every launch of role's claim on the walk's issue the daemon running now has
// made, in order.
func (r *ownerStepsRig) launchesOfRole(role claim.Role) []string {
	token := r.token(role)
	var methods []string
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			methods = append(methods, call.Method)
		}
	}
	return methods
}

// stepStarts is each run of step_starts of the walk's issue, `<task> <kind> <place> starts <n>
// run <run>`, in key order: by its place and its count.
func (r *ownerStepsRig) stepStarts() []string {
	r.t.Helper()
	return r.stepStartsOf(r.key)
}

// stepStartsOf reads the persistent step starts of key in key order.
func (r *ownerStepsRig) stepStartsOf(key string) []string {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select task, kind, place, starts, run from step_starts where issue = $1
		order by task, kind, place, starts`, key)
	if err != nil {
		r.t.Fatalf("read the step starts of %s: %v", key, err)
	}
	defer rows.Close()
	var all []string
	for rows.Next() {
		var task, kind, run string
		var place int
		var starts int64
		if err := rows.Scan(&task, &kind, &place, &starts, &run); err != nil {
			r.t.Fatal(err)
		}
		all = append(all, fmt.Sprintf("%s %s %d starts %d run %s", task, kind, place, starts, run))
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return all
}

// stepStartsOfGeneration reads only the starts of the named generation.
func (r *ownerStepsRig) stepStartsOfGeneration(key string, generation uint64) []string {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select task, kind, place, starts, run from step_starts
		where issue = $1 and generation = $2 order by task, kind, place, starts`, key, generation)
	if err != nil {
		r.t.Fatalf("read the step starts of %s at generation %d: %v", key, generation, err)
	}
	defer rows.Close()
	var all []string
	for rows.Next() {
		var task, kind, run string
		var place int
		var starts int64
		if err := rows.Scan(&task, &kind, &place, &starts, &run); err != nil {
			r.t.Fatal(err)
		}
		all = append(all, fmt.Sprintf("%s %s %d starts %d run %s", task, kind, place, starts, run))
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return all
}

// deletePlanRows deletes the walk's issue's rows from plan_steps, plan_tasks and issue_plans, at
// every generation, from the daemon's store.
func (r *ownerStepsRig) deletePlanRows() {
	r.t.Helper()
	for _, table := range []string{"plan_steps", "plan_tasks", "issue_plans"} {
		r.exec("delete from "+table+" where issue = $1", r.key)
	}
}

// planRows is how many rows the walk's issue holds in plan_steps, plan_tasks and issue_plans.
func (r *ownerStepsRig) planRows() int {
	r.t.Helper()
	var count int
	if err := r.st.Pool().QueryRow(context.Background(), `select (select count(*) from plan_steps where issue = $1)
		+ (select count(*) from plan_tasks where issue = $1) + (select count(*) from issue_plans where issue = $1)`, r.key).Scan(&count); err != nil {
		r.t.Fatalf("count the plan rows of %s: %v", r.key, err)
	}
	return count
}

// ownerStepsHandoff is one handoff record of an issue as Dispatch answers it: its id, phase and
// version, which the issue's list carries, and its author, step session and body, which the record
// itself does.
type ownerStepsHandoff struct {
	ID          string `json:"id"`
	Phase       string `json:"phase"`
	Version     int    `json:"version"`
	Body        string `json:"body"`
	StepSession string `json:"step_session"`
	Author      struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"author"`
}

// handoffRecorded is the one record of word Dispatch holds on issue, written under session with
// the body report, read as a person reads it: the issue's handoffs
// (GET /api/v1/issues/{key}/handoffs) narrowed to that word, then each of them read whole
// (GET /api/v1/handoffs/{id}). The error names what does not hold: no record, more than one, an
// author that is not that session, or a body that is not report byte for byte.
func (l *ownerStepsRig) handoffRecorded(issue, word, session, report string) (ownerStepsHandoff, error) {
	t := l.t
	t.Helper()
	var listed []ownerStepsHandoff
	if err := l.personRead("/api/v1/issues/"+issue+"/handoffs", &listed); err != nil {
		t.Fatalf("read the handoffs of %s: %v", issue, err)
	}
	ofWord := slices.DeleteFunc(listed, func(record ownerStepsHandoff) bool { return record.Phase != word })
	if len(ofWord) != 1 {
		return ownerStepsHandoff{}, fmt.Errorf("%s holds %d %s records, want the one the completion wrote: %+v", issue, len(ofWord), word, ofWord)
	}
	var read ownerStepsHandoff
	if err := l.personRead("/api/v1/handoffs/"+ofWord[0].ID, &read); err != nil {
		t.Fatalf("read the %s record %s of %s: %v", word, ofWord[0].ID, issue, err)
	}
	if !writtenForStep(read.Author.Kind, read.Author.ID, read.StepSession, issue, session) {
		return ownerStepsHandoff{}, fmt.Errorf("%s's %s record %s was written by %+v for session %q, want %s for the session %s the claim registered",
			issue, word, read.ID, read.Author, read.StepSession, dispatch.DaemonSession(issue), session)
	}
	if read.Body != report {
		return ownerStepsHandoff{}, fmt.Errorf("%s's %s record %s holds the body %q, want the completion's report %q", issue, word, read.ID, read.Body, report)
	}
	return read, nil
}

// writtenForStep says whether a handoff record of key is one the issue's daemon wrote as itself
// for session's step: its author is the session of the daemon of key's project
// (dispatch.DaemonSession), which only that daemon's broker token proves, and it names session as
// its step_session.
func writtenForStep(kind, author, stepSession, key, session string) bool {
	return kind == "session" && author == dispatch.DaemonSession(key) && stepSession == session
}
