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
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

type ownerStepsRig struct {
	*stepRecordsRig
	specs     map[string]string
	roleFiles map[claim.Role]func() string
}

type stepAnswer string

const (
	answerPass stepAnswer = "pass"
	answerFail stepAnswer = "fail"
)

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

func seededOwnerStepsRig(t *testing.T, proof liveProof, dispatch *scratchDispatch, issues int, project config.Project, github *stepRecordsGitHub) *ownerStepsRig {
	t.Helper()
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

var ownerStepsTitles = []string{"Sixth ticket completes with its report", "Seventh entry idles until CI settles", "Eighth change retests a moved head"}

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

func (r *ownerStepsRig) registerArchitects() {
	r.t.Helper()
	for _, issue := range r.issues {
		r.on(issue.key)
		r.worker(claim.RoleArchitect)
	}
	r.on(r.issues[0].key)
}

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

func (r *ownerStepsRig) title() string {
	for _, issue := range r.issues {
		if issue.key == r.key {
			return issue.title
		}
	}
	return ""
}

func planOf(steps ...string) string {
	return ":::plan_task{#a steps=\"" + strings.Join(steps, " ") + "\"}\nMake the change the issue asks for.\n:::\n"
}

func (r *ownerStepsRig) document(name, markdown string) string {
	r.t.Helper()
	return r.documentOf(r.key, name, markdown)
}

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

func (r *ownerStepsRig) registerPlan(artifact string, version int) (int, string) {
	r.t.Helper()
	return r.registerPlanOf(r.key, artifact, version)
}

func (r *ownerStepsRig) registerPlanOf(issue, artifact string, version int) (int, string) {
	r.t.Helper()
	tasks, roles := planTaskForm(r.t, r.dispatch.base, r.dispatch.token, artifact, version)
	status, body := r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: r.worker(claim.RoleArchitect).grant(), Issue: issue, ArtifactID: artifact, Version: version,
		Tasks: tasks, Roles: roles}, false)
	return status, string(body)
}

// planTaskForm reads the plan's blocks from Dispatch and builds the request's task form from them,
// as the Legion plugin does: register_plan reads no document, and Dispatch refuses a task that
// differs from its own copy of the block.
func planTaskForm(t *testing.T, base, token, artifact string, version int) ([]api.PlanTaskRequest, []api.PlanRoleRequest) {
	t.Helper()
	read, err := dispatch.New(base, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)).PlanDocument(t.Context(), artifact, version)
	if err != nil {
		t.Fatalf("read the blocks of %s at version %d: %v", artifact, version, err)
	}
	details := map[string]bool{}
	types := map[string]string{}
	var roles []api.PlanRoleRequest
	for _, block := range read.Blocks {
		switch {
		case block.Type == stepplan.RoleBlockType:
			roles = append(roles, api.PlanRoleRequest{
				Name: block.ID, Type: block.Attributes["type"], Model: block.Attributes["model"], Prompt: block.Text})
			types[block.ID] = block.Attributes["type"]
		case block.Type == stepplan.TaskBlockType && block.Attributes["role"] == "":
			details[block.ID] = true
		}
	}
	var tasks []api.PlanTaskRequest
	for _, block := range read.Blocks {
		role := block.Attributes["role"]
		if block.Type != stepplan.TaskBlockType || role == "" {
			continue
		}
		task := api.PlanTaskRequest{
			ID: block.ID, Role: role, Type: types[role], Agent: block.Attributes["agent"],
			Model: block.Attributes["model"], Needs: planTaskIDsOf(block.Attributes["needs"], details),
			PullRequest: block.Attributes["pull_request"],
		}
		if attests, named := block.Attributes["attests"]; named {
			task.Attests = planTaskIDsOf(attests, details)
		}
		if workspace, named := block.Attributes["workspace"]; named {
			task.Workspace = &workspace
		}
		if merges, named := block.Attributes["merges"]; named {
			does := merges == "true"
			task.Merges = &does
		}
		tasks = append(tasks, task)
	}
	return tasks, roles
}

func planTaskIDsOf(words string, details map[string]bool) []string {
	ids := []string{}
	for _, word := range strings.Fields(words) {
		id := word
		if at := strings.LastIndex(word, "#b-"); at >= 0 && strings.HasPrefix(word, "dispatch://") {
			id, _, _ = strings.Cut(word[at+len("#b-"):], ":")
		}
		if details[id] || slices.Contains(ids, id) {
			continue
		}
		ids = append(ids, id)
	}
	return ids
}

func (r *ownerStepsRig) givePlan(steps ...string) string {
	r.t.Helper()
	artifact := r.document("plan.md", planOf(steps...))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		r.t.Fatalf("register_plan of %s's plan %q = %d %s, want 200", r.key, strings.Join(steps, " "), status, body)
	}
	return artifact
}

func (r *ownerStepsRig) openGate(first phase.Phase) {
	r.t.Helper()
	if got := r.firstStep(); got != first {
		r.t.Fatalf("%s left admitted and its first step is %s, want %s", r.key, got, first)
	}
}

func (r *ownerStepsRig) firstStep() phase.Phase {
	r.t.Helper()
	spec := r.specs[r.key]
	r.person(http.MethodPost, "/api/v1/artifacts/"+spec+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated, nil)
	var stands string
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, r.key+" to leave admitted once its spec is approved", func() bool {
		stands = string(r.d.state().Issues[r.key].Phase)
		return stands != "" && stands != string(phase.Admitted)
	})
	return phase.Phase(stands)
}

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

func (r *ownerStepsRig) runStep(step string, answer stepAnswer, next phase.Phase) {
	t := r.t
	t.Helper()
	switch {
	case step == "planner" && answer == answerPass:
		r.work(claim.RolePlanner, "plan", api.HandoffCompleteRequest{Summary: "planned"}, next)
	case step == "implementer" && answer == answerPass:
		if !r.github.opened(r.number) {
			r.github.open("legion/"+r.key, r.number)
		}
		r.work(claim.RoleImplementer, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead}, next)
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

func (r *ownerStepsRig) stepStarts() []string {
	r.t.Helper()
	return r.stepStartsOf(r.key)
}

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

func (r *ownerStepsRig) deletePlanRows() {
	r.t.Helper()
	for _, table := range []string{"plan_steps", "plan_tasks", "issue_plans"} {
		r.exec("delete from "+table+" where issue = $1", r.key)
	}
}

func (r *ownerStepsRig) planRows() int {
	r.t.Helper()
	var count int
	if err := r.st.Pool().QueryRow(context.Background(), `select (select count(*) from plan_steps where issue = $1)
		+ (select count(*) from plan_tasks where issue = $1) + (select count(*) from issue_plans where issue = $1)`, r.key).Scan(&count); err != nil {
		r.t.Fatalf("count the plan rows of %s: %v", r.key, err)
	}
	return count
}
