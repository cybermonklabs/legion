package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const fixedPlanRefusal = "the recorded plan experiment allows only the default work task's text to change"

func TestAnOwnerAlonePlanTakesATextEditAndRefusesAStructuralChange(t *testing.T) {
	t.Parallel()
	editFixedPlan(t, "c", config.PlanGroupOwnerAlone, claim.RoleImplementer, false, ownerAlonePlanMade)
}

func TestAnOwnerAlonePlanStoredWithNoNeedsListTakesATextEditAndRefusesAStructuralChange(t *testing.T) {
	t.Parallel()
	editFixedPlan(t, "c", config.PlanGroupOwnerAlone, claim.RoleImplementer, true, ownerAlonePlanMade)
}

func ownerAlonePlanMade(tasks []dispatch.WorkflowTask) error {
	want := []dispatch.WorkflowTask{
		{ID: "implementer", Role: "implementer", Type: "implementation", Agent: "owner"},
		{ID: "acceptance", Role: "acceptance", Agent: "owner", Needs: []string{"implementer"}},
	}
	if !slices.EqualFunc(tasks, want, sameFixedTask) {
		return fmt.Errorf("Dispatch holds the owner-alone plan %+v; want the architect's implementation, and its acceptance with no type and no attestation", tasks)
	}
	return nil
}

func TestADefaultPlanTakesATextEditAndRefusesAStructuralChange(t *testing.T) {
	t.Parallel()
	editFixedPlan(t, "b", config.PlanGroupDefault, claim.RolePlanner, false, func(tasks []dispatch.WorkflowTask) error {
		roles := make([]string, len(tasks))
		for i, task := range tasks {
			roles[i] = task.Role
		}
		acceptance := tasks[len(tasks)-1]
		if !slices.Equal(roles, []string{"planner", "implementer", "tester", "reviewer", "acceptance"}) ||
			acceptance.ID != "acceptance" || acceptance.Agent != "owner" || acceptance.Type != "review" || len(acceptance.Attests) != 0 {
			return fmt.Errorf("Dispatch holds the default plan %+v; want the default steps, and the owner's acceptance of the review type with no attestation", tasks)
		}
		return nil
	})
}

func editFixedPlan(t *testing.T, variant string, group config.PlanGroup, first claim.Role, unlisted bool, created func([]dispatch.WorkflowTask) error) {
	t.Helper()
	r := newPersonHandoverRig(t, 1)
	declared := planningExperiment(config.ExperimentOn, variant)
	declared.Variants = append(declared.Variants, config.Variant{Name: "c", Weight: 1, Plan: config.PlanGroupOwnerAlone})
	r.cfg.Projects[r.cfg.Project] = config.Project{Experiments: []config.Experiment{declared}}
	r.boot()
	issue := r.create(asSession, experimentTitles[0], map[string]any{"labels": []string{"legion"}})
	grant := r.admit(issue.Key)
	var selected dispatch.WorkflowSnapshot
	testwait.Eventually(t, "Dispatch to select the "+string(group)+" plan that Legion makes for "+issue.Key, func() bool {
		dispatchCall(t, r.baseURL, http.MethodGet, "/api/v2/issues/"+issue.Key+"/workflow", nil, &selected)
		return selected.Plan != nil && selected.Plan.Source == record.PlanSourceDefault && selected.Plan.Group == string(group) && len(selected.Plan.Tasks) != 0
	})
	if err := created(selected.Plan.Tasks); err != nil {
		t.Fatal(err)
	}
	if unlisted {
		if selected.Plan.Tasks[0].Needs == nil {
			t.Fatalf("Dispatch holds the plan of %s with no needs list on its implementer before the test removes it: %+v", issue.Key, selected.Plan.Tasks)
		}
		r.dropStoredNeedsList(selected.Plan.ID)
		dispatchCall(t, r.baseURL, http.MethodGet, "/api/v2/issues/"+issue.Key+"/workflow", nil, &selected)
		if selected.Plan == nil || len(selected.Plan.Tasks) == 0 || selected.Plan.Tasks[0].Needs != nil {
			t.Fatalf("Dispatch serves the plan of %s as %+v after its stored implementer lost its needs list; want no list", issue.Key, selected.Plan)
		}
	}
	made := selected.Plan.Tasks

	work := "Build the widget."
	document, version := r.planDocument(issue.Key, fixedPlanDocument(issue.Key, made, work))
	r.requireTaken(issue.Key, group, document, version, grant, made, work, "the first document of the plan")

	r.registerGate(issue.Key, issue.PrimaryArtifactID, grant)
	r.approve(issue.PrimaryArtifactID)
	testwait.Eventually(t, "Dispatch to start the "+string(first)+" task of "+issue.Key, func() bool {
		dispatchCall(t, r.baseURL, http.MethodGet, "/api/v2/issues/"+issue.Key+"/workflow", nil, &selected)
		return slices.ContainsFunc(selected.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
			return slot.Role == string(first) && !slot.Cancelled && slot.ClosedAt == nil && (slot.LaunchReady || slot.Attempt != "")
		})
	})

	work = "Build the widget and its retry loop."
	edited, version := r.planDocument(issue.Key, fixedPlanDocument(issue.Key, made, work))
	if edited != document {
		t.Fatalf("Dispatch stored the edited plan of %s as the document %s; want a later version of %s", issue.Key, edited, document)
	}
	r.requireTaken(issue.Key, group, document, version, grant, made, work, "a later version of the plan")
	taken := version

	attesting := slices.Clone(made)
	attesting[len(attesting)-1].Attests = []string{"implementer"}
	_, version = r.planDocument(issue.Key, fixedPlanDocument(issue.Key, attesting, work))
	r.requireRefused(issue.Key, group, document, version, taken, grant, made, work, "the acceptance attests the implementer")

	added := append(slices.Clone(made), dispatch.WorkflowTask{ID: "check", Role: "tester", Needs: []string{"implementer"}, Attests: []string{"implementer"}})
	_, version = r.planDocument(issue.Key, fixedPlanDocument(issue.Key, added, work))
	r.requireRefused(issue.Key, group, document, version, taken, grant, made, work, "a tester task is added")

	if group != config.PlanGroupOwnerAlone {
		return
	}
	if testwait.Holds(2*time.Second, 100*time.Millisecond, func() bool {
		dispatchCall(t, r.baseURL, http.MethodGet, "/api/v2/issues/"+issue.Key+"/workflow", nil, &selected)
		return slices.ContainsFunc(selected.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
			return slot.Role == string(claim.RoleTester) || strings.HasPrefix(slot.Key, "generated/production/")
		}) || slices.Contains(r.launchedRoles(issue.Key), claim.RoleTester)
	}) {
		t.Fatalf("the owner-alone issue %s started a tester: tasks %+v, launched roles %v", issue.Key, selected.Tasks, r.launchedRoles(issue.Key))
	}
}

func sameFixedTask(a, b dispatch.WorkflowTask) bool {
	return a.ID == b.ID && a.Role == b.Role && a.Type == b.Type && a.Agent == b.Agent && a.Model == b.Model &&
		slices.Equal(a.Needs, b.Needs) && slices.Equal(a.Attests, b.Attests) && a.ChildIssue == b.ChildIssue &&
		equalPointer(a.Workspace, b.Workspace) && equalPointer(a.Merges, b.Merges) &&
		a.Repository == b.Repository && a.PullRequest == b.PullRequest
}

func equalPointer[T comparable](a, b *T) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func fixedPlanDocument(issue string, tasks []dispatch.WorkflowTask, work string) string {
	refs := func(ids []string) string {
		named := make([]string, len(ids))
		for i, id := range ids {
			named[i] = "dispatch://" + issue + "/artifact/plan-md#b-" + id
		}
		return strings.Join(named, " ")
	}
	var text strings.Builder
	for _, task := range tasks {
		fmt.Fprintf(&text, ":::plan_task{#%s role=%q", task.ID, task.Role)
		if task.Agent != "" {
			fmt.Fprintf(&text, " agent=%q", task.Agent)
		}
		if len(task.Needs) != 0 {
			fmt.Fprintf(&text, " needs=%q", refs(task.Needs))
		}
		if len(task.Attests) != 0 {
			fmt.Fprintf(&text, " attests=%q", refs(task.Attests))
		}
		text.WriteString("}\n")
		if task.ID == "implementer" {
			text.WriteString(work + "\n")
		}
		text.WriteString(":::\n\n")
	}
	return text.String()
}

func (r *personHandoverRig) planDocument(key, content string) (string, int) {
	r.t.Helper()
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	upload := map[string]any{"name": "plan.md", "content": content}
	if token := r.documentToken(key, "plan.md"); token != "" {
		upload["precondition"] = map[string]string{"document": token}
	}
	dispatchCallAs(r.t, r.baseURL, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", upload, &uploaded, asSession)
	if uploaded.Artifact.ID == "" || uploaded.Version.Number < 1 {
		r.t.Fatalf("Dispatch stored the plan of %s as %+v; want a document and its version", key, uploaded)
	}
	return uploaded.Artifact.ID, uploaded.Version.Number
}

func (r *personHandoverRig) dropStoredNeedsList(plan string) {
	r.t.Helper()
	ctx := r.t.Context()
	conn, err := pgx.Connect(ctx, r.scratch.database)
	if err != nil {
		r.t.Fatalf("open scratch Dispatch's database: %v", err)
	}
	defer conn.Close(ctx)
	tag, err := conn.Exec(ctx, `update workflow_nodes set attributes = attributes #- '{tasks,0,needs}'
		where kind = 'plan' and id = $1 and attributes #>> '{tasks,0,id}' = 'implementer'`, plan)
	if err != nil || tag.RowsAffected() != 1 {
		r.t.Fatalf("remove the implementer's needs list from the stored plan %s: %v rows, %v", plan, tag.RowsAffected(), err)
	}
}

func (r *personHandoverRig) registerVersion(key, document string, version int, grant func() string) (int, api.PlanRefusal) {
	r.t.Helper()
	var status int
	var refusal api.PlanRefusal
	testwait.Eventually(r.t, fmt.Sprintf("Dispatch to show version %d of %s to register_plan on %s", version, document, key), func() bool {
		var body []byte
		status, body = r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
			GrantID: grant(), Issue: key, ArtifactID: document, Version: version,
		}, false)
		refusal = api.PlanRefusal{}
		if status != http.StatusOK {
			if err := json.Unmarshal(body, &refusal); err != nil {
				r.t.Fatalf("decode the answer %d to version %d of the plan of %s from %s: %v", status, version, key, body, err)
			}
		}
		return refusal.Code != "VERSION_NOT_IN_DISPATCH"
	})
	return status, refusal
}

func (r *personHandoverRig) requireTaken(key string, group config.PlanGroup, document string, version int, grant func() string, made []dispatch.WorkflowTask, work, change string) {
	r.t.Helper()
	if status, refusal := r.registerVersion(key, document, version, grant); status != http.StatusOK {
		r.t.Fatalf("register_plan of version %d of %s's %s plan, where %s changes only the text of its implementer, = %d %+v; want 200",
			version, key, group, change, status, refusal)
	}
	r.requireSelected(key, group, document, version, made, work)
}

func (r *personHandoverRig) requireRefused(key string, group config.PlanGroup, document string, version, taken int, grant func() string, made []dispatch.WorkflowTask, work, change string) {
	r.t.Helper()
	status, refusal := r.registerVersion(key, document, version, grant)
	if status != http.StatusConflict || refusal.Code != "PLAN_REFUSED" ||
		!slices.ContainsFunc(refusal.Reasons, func(reason api.PlanReason) bool { return reason.Reason == fixedPlanRefusal }) {
		r.t.Fatalf("register_plan of version %d of %s's %s plan, where %s, = %d %+v; want 409 PLAN_REFUSED because %s",
			version, key, group, change, status, refusal, fixedPlanRefusal)
	}
	r.requireSelected(key, group, document, taken, made, work)
}

func (r *personHandoverRig) requireSelected(key string, group config.PlanGroup, document string, version int, made []dispatch.WorkflowTask, work string) {
	r.t.Helper()
	var selected dispatch.WorkflowSnapshot
	dispatchCall(r.t, r.baseURL, http.MethodGet, "/api/v2/issues/"+key+"/workflow", nil, &selected)
	held := selected.Plan
	if held == nil || held.Group != string(group) || held.ArtifactID == nil || *held.ArtifactID != document ||
		held.Version == nil || *held.Version != version || !slices.EqualFunc(held.Tasks, made, sameFixedTask) {
		r.t.Fatalf("Dispatch selected %+v for %s; want version %d of %s in the group %s with the tasks Legion made, %+v", held, key, version, document, group, made)
	}
	for _, task := range held.Tasks {
		want := ""
		if task.ID == "implementer" {
			want = work
		}
		if strings.TrimSpace(task.Text) != want {
			r.t.Fatalf("Dispatch selected the text %q for the task %s of %s; want %q", task.Text, task.ID, key, want)
		}
	}
}
