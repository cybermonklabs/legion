//go:build e2e

package daemon

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
)

type planRolesLive struct {
	*planRolesRig
	reads *stepRecordsLive
}

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
func TestPlanRolesLive(t *testing.T) {
	fixtureenv.Live(t)
	proof := newLiveProof(t, "scripts/e2e/plan-roles.sh")
	proof.cfg.Models = []string{planProberModel}
	root := liveCLICheckout(t)
	rig := newPlanRolesRig(t, proof, startHandoffDispatch(t, root).scratchDispatch, 3)
	l := &planRolesLive{planRolesRig: rig, reads: &stepRecordsLive{stepRecordsRig: rig.stepRecordsRig, root: root, cliHome: t.TempDir()}}
	l.reads.mintReader("plan-roles-reader")
	runs, noBlock, otherModel := l.issues[0].key, l.issues[1].key, l.issues[2].key
	l.note("Dispatch %s (database of its own), project %s mapped to %s, issues %s, %s and %s; daemon at dispatch_url %s with the listed models %v",
		l.dispatch.base, l.cfg.Project, liveRepo, runs, noBlock, otherModel, l.cfg.DispatchURL, l.cfg.ListedModels())

	l.on(runs)
	l.check("plan-role-creatable", func() {
		l.requirePlanRoleCreatable()
		l.note("GET /api/v1/schema/blocks serves plan_role as a type this build creates")
	})
	var plan string
	l.check("role-block-stored", func() { plan = l.roleBlockStored() })
	l.check("plan-role-runs", func() { l.planRoleRuns(plan) })
	l.check("control-no-role-block", func() {
		l.on(noBlock)
		l.refused(planWithProber("", false), "step 2 of task a names the role prober, which neither Legion, the plan nor the repository's .legion/roles defines.")
	})
	l.check("model-not-listed", func() {
		l.on(otherModel)
		l.refused(planWithProber("other-model", true), "step 2 of task a names the role prober, whose model other-model the deployment does not list; it lists prober-model.")
	})
}

func (l *planRolesLive) roleBlockStored() string {
	t := l.t
	t.Helper()
	owner := l.worker(claim.RoleArchitect)
	shell := cliShell{t: t, dir: l.reads.cliHome, session: owner.session, base: l.dispatch.base, token: l.dispatch.token}
	out, code := shell.bun(nil, dispatchCLI(l.reads.root), "artifact", "--issue", l.key, "--name", "plan.md", "--content", planWithProber(planProberModel, true))
	printed := string(out.stdout) + string(out.stderr)
	if code != 0 {
		t.Fatalf("`dispatch artifact --issue %s --name plan.md` as the owner's session %s exited %d: %s", l.key, owner.session, code, printed)
	}
	if ref := "dispatch://" + l.key + "/artifact/plan-md"; !strings.Contains(printed, ref) {
		t.Fatalf("`dispatch artifact --issue %s --name plan.md` printed %q, want the reference %s", l.key, printed, ref)
	}
	var summary struct {
		Documents []struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		} `json:"documents"`
	}
	if err := l.personRead("/api/v1/issues/"+l.key+"/summary", &summary); err != nil {
		t.Fatalf("read the documents of %s: %v", l.key, err)
	}
	id := ""
	for _, document := range summary.Documents {
		if document.Slug == "plan-md" {
			id = document.ID
		}
	}
	if id == "" {
		t.Fatalf("the documents of %s are %+v, want one of the slug plan-md", l.key, summary.Documents)
	}
	read, err := dispatch.New(l.dispatch.base, api.DaemonAPIVersion(), dispatch.BearerTransport(l.dispatch.token, nil)).PlanDocument(context.Background(), id, 1)
	if err != nil {
		t.Fatalf("read %s at version 1 with its blocks as the daemon: %v", id, err)
	}
	var role, task *dispatch.DocumentBlock
	for i, block := range read.Blocks {
		switch {
		case block.Type == "plan_role" && block.ID == string(planProber):
			role = &read.Blocks[i]
		case block.Type == "plan_task" && block.ID == "a":
			task = &read.Blocks[i]
		}
	}
	switch {
	case role == nil || task == nil || len(read.Blocks) != 2 || read.IssueKey != l.key:
		t.Fatalf("%s at version 1 reads %+v, want the blocks plan_role prober and plan_task a on %s", id, read, l.key)
	case role.Attributes["type"] != "testing" || role.Attributes["model"] != planProberModel || strings.TrimSpace(role.Text) != planProberPrompt:
		t.Fatalf("the block plan_role prober of %s reads the attributes %v and the body %q, want type=testing, model=%s and %q", id, role.Attributes, role.Text, planProberModel, planProberPrompt)
	}
	l.note("the owner's session %s wrote plan.md (%s) on %s with `dispatch artifact`; version 1 read with ?blocks=true lists plan_role prober (type=%s, model=%s, body %q) and plan_task a (steps %q)",
		owner.session, id, l.key, role.Attributes["type"], role.Attributes["model"], strings.TrimSpace(role.Text), task.Attributes["steps"])
	return id
}

func (l *planRolesLive) planRoleRuns(plan string) {
	t := l.t
	t.Helper()
	status, body := l.registerPlan(plan, 1)
	if status != http.StatusOK {
		t.Fatalf("register_plan of %s version 1 = %d %s, want 200", plan, status, body)
	}
	var taken api.PlanRegisterResponse
	decodeInto(t, "the answer of register_plan", body, &taken)
	if taken.Plan.Version != 1 || len(taken.Plan.Tasks) != 1 || taken.Plan.Tasks[0].ID != "a" || !slices.Equal(taken.Plan.Tasks[0].Steps, []string{"implementer", string(planProber)}) {
		t.Fatalf("register_plan answered %s, want version 1 with one task a naming implementer and prober", body)
	}
	l.note("POST /legion/v1/plans/register with the architect's grant, version 1 of %s on %s: 200 %s", plan, l.key, strings.TrimSpace(body))
	if err := l.walkImplementerProber(); err != nil {
		t.Fatal(err)
	}
	l.note("%s walked implementing, step (prober, its spawn spec naming %s and its prompt holding the plan's), and merging with the retro beside the merge, to done", l.key, planProberModel)
	var out string
	var err error
	for deadline := time.Now().Add(stepRecordsWait); ; time.Sleep(time.Second) {
		var code int
		out, code = l.reads.steps()
		if code != 0 {
			t.Fatalf("`dispatch steps --issue %s` exited %d: %s", l.key, code, out)
		}
		if err = planRoleLinesHold(l.key, out); err == nil || time.Now().After(deadline) {
			break
		}
	}
	if err != nil {
		t.Fatalf("`dispatch steps --issue %s` printed\n%s\nand the read does not hold the walk of `implementer prober`: %v", l.key, out, err)
	}
	l.note("`dispatch steps --issue %s` as the person, exit 0:", l.key)
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		l.note("  %s", line)
	}
}

func planRoleLinesHold(issue, out string) error {
	want := []stepWant{
		{kind: "step", step: 1, attempt: 1, role: "implementer", typ: "implementation", result: "passed"},
		{kind: "step", step: 2, attempt: 1, role: string(planProber), typ: "testing", result: "passed"},
		{kind: "retro", attempt: 1, role: "implementer", result: "passed"},
		{kind: "merge", attempt: 1, role: "merger", result: "passed"},
	}
	if err := taskLinesHold(issue, out, "a", want); err != nil {
		return err
	}
	printed, err := parseSteps(issue, out)
	if err != nil {
		return err
	}
	for i, model := range []string{stepRecordsModel, planProberModel} {
		if got := findLine(printed.lines, want[i]); got.model != model {
			return fmt.Errorf("%s prints %q: want the model %s", lineName(want[i]), got.text, model)
		}
	}
	return nil
}

func (l *planRolesLive) refused(text, reason string) {
	t := l.t
	t.Helper()
	plan := l.document("plan.md", text)
	status, body := l.registerPlan(plan, 1)
	var refusal api.PlanRefusal
	if status == http.StatusConflict {
		decodeInto(t, "the refusal of register_plan", body, &refusal)
	}
	want := api.PlanReason{Task: "a", Reason: reason}
	if status != http.StatusConflict || refusal.Code != "PLAN_REFUSED" || !slices.Contains(refusal.Reasons, want) {
		t.Fatalf("register_plan of %s on %s = %d %s, want 409 PLAN_REFUSED with the reason %+v", plan, l.key, status, body, want)
	}
	var rows int
	if err := l.st.Pool().QueryRow(context.Background(), `select (select count(*) from issue_plans where issue = $1)
		+ (select count(*) from plan_roles where issue = $1)`, l.key).Scan(&rows); err != nil {
		t.Fatalf("read the plan rows of %s: %v", l.key, err)
	}
	if rows != 0 {
		t.Fatalf("the refused plan left %d rows in issue_plans and plan_roles on %s, want none", rows, l.key)
	}
	l.note("register_plan of version 1 of %s on %s: %d %s; %s holds no plan rows", plan, l.key, status, strings.TrimSpace(body), l.key)
}

//nolint:paralleltest // fixtureenv.Live gives the test the operator's environment.
func TestRegisterTaskPlanFromAnAuthoredDispatchDocument(t *testing.T) {
	fixtureenv.Live(t)
	proof := newLiveProof(t, "scripts/e2e/plan-roles.sh")
	proof.cfg.Models = []string{planProberModel}
	root := liveCLICheckout(t)
	rig := newPlanRolesRig(t, proof, startHandoffDispatch(t, root).scratchDispatch, 3)
	l := &planRolesLive{planRolesRig: rig}
	l.on(rig.issues[2].key)
	checkDocumentedTaskGraph(t, l, root)
	l.on(rig.issues[0].key)
	text := fmt.Sprintf(`:::plan_task{#a role="tester" agent="read-results" model="%s" merges="false" size="2"}
Read and check the published results.
:::
`, planProberModel)
	id := l.document("plan.md", text)
	status, body := l.registerPlan(id, 1)
	if status != http.StatusOK {
		t.Fatalf("register plan version 1 of %s = %d %s", id, status, body)
	}
	var snapshot struct {
		Plan *struct {
			ArtifactID *string `json:"artifact_id"`
			Version    *int    `json:"version"`
			Tasks      []struct {
				ID      string `json:"id"`
				BlockID string `json:"block_id"`
				Role    string `json:"role"`
				Agent   string `json:"agent"`
				Model   string `json:"model"`
			} `json:"tasks"`
		} `json:"plan"`
	}
	if err := l.personRead("/api/v2/issues/"+l.key+"/workflow", &snapshot); err != nil {
		t.Fatalf("read the selected task plan after registration: %v", err)
	}
	if snapshot.Plan == nil || snapshot.Plan.ArtifactID == nil || *snapshot.Plan.ArtifactID != id ||
		snapshot.Plan.Version == nil || *snapshot.Plan.Version != 1 || len(snapshot.Plan.Tasks) != 1 {
		t.Fatalf("registered snapshot = %+v, want the single task from document %s", snapshot.Plan, id)
	}
	task := snapshot.Plan.Tasks[0]
	if task.ID != "a" || task.BlockID == "" || task.Role != "tester" || task.Agent != "read-results" || task.Model != planProberModel {
		t.Fatalf("registered task = %+v, want the authored role, agent, model and a stable block identity", task)
	}
	legacyIssue := rig.issues[1].key
	legacy := l.documentOf(legacyIssue, "plan.md", planOf("implementer", "reviewer"))
	client := dispatch.New(l.dispatch.base, api.DaemonAPIVersion(), dispatch.BearerTransport(l.dispatch.token, nil))
	read, err := client.PlanDocument(t.Context(), legacy, 1)
	if err != nil {
		t.Fatalf("read the legacy step document on %s: %v", legacyIssue, err)
	}
	if len(read.Blocks) != 1 || read.Blocks[0].Attributes["steps"] != "implementer reviewer" || read.Blocks[0].Attributes["role"] != "" {
		t.Fatalf("legacy document lost its step declaration: %+v", read.Blocks)
	}
}

func checkDocumentedTaskGraph(t *testing.T, live *planRolesLive, root string) {
	t.Helper()
	const concepts = "docs/site/src/content/docs/legion/concepts.md"
	doc, err := os.ReadFile(filepath.Join(root, concepts))
	if err != nil {
		t.Fatalf("read %s from the test checkout: %v", concepts, err)
	}
	_, section, ok := strings.Cut(string(doc), "\n### The plan of an issue\n")
	if !ok {
		t.Fatalf("%s has no plan section", concepts)
	}
	_, fenced, ok := strings.Cut(section, "\n```markdown\n")
	if !ok {
		t.Fatalf("%s has no plan example", concepts)
	}
	markdown, _, ok := strings.Cut(fenced, "\n```\n")
	if !ok {
		t.Fatalf("%s has no end to its plan example", concepts)
	}

	id := live.document("plan.md", strings.ReplaceAll(markdown, "WIDGETS-42", live.key)+"\n")
	status, body := live.registerPlan(id, 1)
	if status != http.StatusOK {
		t.Fatalf("register the documented plan %s version 1 = %d %s", id, status, body)
	}
	var snapshot dispatch.WorkflowSnapshot
	if err := live.personRead("/api/v2/issues/"+live.key+"/workflow", &snapshot); err != nil {
		t.Fatalf("read the selected documented plan: %v", err)
	}
	selected := snapshot.Plan
	if selected == nil || selected.ArtifactID == nil || *selected.ArtifactID != id ||
		selected.Version == nil || *selected.Version != 1 || len(selected.Tasks) != 5 {
		t.Fatalf("selected documented plan = %+v, want the five tasks of document %s version 1", selected, id)
	}
	want := []struct {
		id, role, agent string
		needs, attests  []string
		merges          *bool
	}{
		{id: "a", role: "implementer", agent: "inventory-json", merges: new(false)},
		{id: "b", role: "implementer", agent: "inventory-cli", merges: new(false)},
		{id: "j", role: "joiner", agent: "inventory-join", needs: []string{"a", "b"}, merges: new(true)},
		{id: "t", role: "tester", needs: []string{"j"}, attests: []string{"a", "b", "j"}},
		{id: "r", role: "reviewer", needs: []string{"j"}, attests: []string{"a", "b", "j"}},
	}
	for _, expected := range want {
		index := slices.IndexFunc(selected.Tasks, func(task dispatch.WorkflowTask) bool { return task.ID == expected.id })
		if index < 0 {
			t.Fatalf("selected documented plan has no task %s: %+v", expected.id, selected.Tasks)
		}
		task := selected.Tasks[index]
		if task.BlockID == "" || task.Role != expected.role || task.Agent != expected.agent ||
			!slices.Equal(task.Needs, expected.needs) || !slices.Equal(task.Attests, expected.attests) {
			t.Fatalf("task %s = %+v, want role %q, agent %q, needs %v and attests %v", task.ID, task, expected.role, expected.agent, expected.needs, expected.attests)
		}
		if !reflect.DeepEqual(task.Merges, expected.merges) {
			t.Fatalf("task %s did not retain the documented separate-merge choice", task.ID)
		}
	}
	t.Logf("Dispatch selected five documented tasks at version 1 of %s; J needs A and B, and T and R need J and attest A, B and J", id)
}
