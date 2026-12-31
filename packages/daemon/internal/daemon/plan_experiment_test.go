package daemon

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/intake"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestTheExperimentSetsHowEachIssueIsDone(t *testing.T) {
	t.Parallel()
	t.Run("owner", func(t *testing.T) {
		t.Parallel()
		issues := tenIssuesUnder(t, []config.Experiment{planningExperiment(config.ExperimentOn, "a")})
		for _, issue := range issues {
			if !issue.drawn || issue.variant != "a" || issue.plan != string(config.PlanGroupOwner) {
				t.Fatalf("%s holds the row %+v of the experiment planning; want the arm a, whose plan is owner", issue.key, issue)
			}
		}
		if err := ranAsTheirGroups(issues); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("default", func(t *testing.T) {
		t.Parallel()
		issues := tenIssuesUnder(t, []config.Experiment{planningExperiment(config.ExperimentOn, "b")})
		for _, issue := range issues {
			if !issue.drawn || issue.variant != "b" || issue.plan != string(config.PlanGroupDefault) {
				t.Fatalf("%s holds the row %+v of the experiment planning; want the arm b, whose plan is default", issue.key, issue)
			}
		}
		if err := ranAsTheirGroups(issues); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("shares", func(t *testing.T) {
		t.Parallel()
		declared := planningExperiment(config.ExperimentRandom, "")
		issues := tenIssuesUnder(t, []config.Experiment{declared})
		if err := drawnAsTheSeed(issues, declared, 11); err != nil {
			t.Fatal(err)
		}
		arms := map[string]int{}
		for _, issue := range issues {
			arms[issue.variant]++
		}
		if arms["a"] == 0 || arms["b"] == 0 {
			t.Fatalf("the seed drew the arms %v for the ten issues; want both arms drawn, so each group's run is read", arms)
		}
		if err := ranAsTheirGroups(issues); err != nil {
			t.Fatal(err)
		}
		swapped := slices.Clone(issues)
		k := swappable(swapped)
		if k < 0 {
			t.Fatalf("no issue after the first to swap among %+v", issues)
		}
		swapped[k].variant, swapped[k].plan = otherArm(swapped[k])
		if err := ranAsTheirGroups(swapped); err == nil {
			t.Fatalf("the check passed with %s's group swapped from %q to %q; want it to fail, since the runs tell each issue's group apart", issues[k].key, issues[k].plan, swapped[k].plan)
		}
		t.Logf("the ten issues were drawn %v, the seed's own draws in the order of creation", arms)
	})

	t.Run("children", func(t *testing.T) {
		t.Parallel()
		declared := planningExperiment(config.ExperimentRandom, "")
		issues := childrenUnder(t, declared)
		if err := drawnAsTheSeed(issues, declared, 11); err != nil {
			t.Fatal(err)
		}
		t.Logf("the root %s and its ten children were drawn %+v, the seed's own draws in the order of creation", issues[0].key, issues)
	})

	t.Run("control-no-experiment", func(t *testing.T) {
		t.Parallel()
		issues := tenIssuesUnder(t, nil)
		err := drawnAsTheSeed(issues, planningExperiment(config.ExperimentRandom, ""), 11)
		if err == nil {
			t.Fatal("the comparison of the recorded arms with the seed's draws passed for a project that declares no experiment; want it to fail, since no issue holds a row of planning")
		}
		for _, issue := range issues {
			if issue.drawn {
				t.Fatalf("%s holds the row %+v of the experiment planning, which the project does not declare", issue.key, issue)
			}
		}
		if err := ranAsTheirGroups(issues); err != nil {
			t.Fatal(err)
		}
		t.Logf("with no experiment declared, the comparison failed: %v", err)
	})
}

func TestAChildsPlanGivenBeforeItStartsYieldsToItsGroup(t *testing.T) {
	t.Parallel()
	for _, arm := range []struct {
		variant, group, source string
		told                   bool
	}{
		{variant: "b", group: string(config.PlanGroupDefault), source: record.PlanSourceDefault, told: true},
		{variant: "a", group: string(config.PlanGroupOwner), source: record.PlanSourceOwner},
	} {
		t.Run(arm.group, func(t *testing.T) {
			t.Parallel()
			r := newPersonHandoverRig(t, 2)
			r.cfg.Projects[r.cfg.Project] = config.Project{Experiments: []config.Experiment{planningExperiment(config.ExperimentOn, arm.variant)}}
			r.experimentSource = seeded(11)
			r.boot()
			recordOutboxWrites(t, r.pool)
			parent := r.create(asSession, experimentTitles[0], map[string]any{"labels": []string{"legion"}})
			grant := r.admit(parent.Key)
			r.registerGate(parent.Key, parent.PrimaryArtifactID, grant)
			r.approve(parent.PrimaryArtifactID)
			settled(t, r.d, "the approval of "+parent.Key+"'s gate before its child starts", func(s api.State) bool {
				gate := s.Issues[parent.Key].DesignGate
				return gate != nil && gate.ApprovedVersion != nil
			})
			child := r.create(asPerson, experimentTitles[1], map[string]any{"labels": []string{"legion"}, "parent": parent.Key})
			r.setStatus(child.Key, "backlog")
			document := r.uploadDocument(child.Key, "plan.md", ownersPlan(child.Key))
			if given := r.givePlan(child.Key, document, grant); given.status != http.StatusOK {
				t.Fatalf("register_plan of %s's plan before it starts = %d %+v, want 200", child.Key, given.status, given.failure)
			}
			r.setStatus(child.Key, "todo")
			settled(t, r.d, "the start of "+child.Key+" in a slot of "+parent.Key+"'s tree", func(s api.State) bool {
				started, ok := s.Issues[child.Key]
				return ok && started.Tree == parent.Key && started.Slot != nil
			})
			drawn := drawnIssue{key: child.Key}
			r.readGroup(&drawn)
			if !drawn.drawn || drawn.variant != arm.variant || drawn.plan != arm.group {
				t.Fatalf("%s holds the row %+v of the experiment planning; want the arm %s, whose plan is %s", child.Key, drawn, arm.variant, arm.group)
			}
			var selected dispatch.WorkflowSnapshot
			if !testwait.Holds(time.Minute, 100*time.Millisecond, func() bool {
				dispatchCall(t, r.baseURL, http.MethodGet, "/api/v2/issues/"+child.Key+"/workflow", nil, &selected)
				return selected.Plan != nil && selected.Plan.Source == arm.source && selected.Plan.Group == arm.group
			}) {
				t.Fatalf("%s, drawn into %s with its owner's plan given before it started, runs the plan %+v; want a plan of the source %s and the group %s",
					child.Key, arm.group, selected.Plan, arm.source, arm.group)
			}
			var told []record.Notice
			testwait.Holds(30*time.Second, 100*time.Millisecond, func() bool {
				told = writtenNotices(t, r.pool, child.Key, "plan-not-taken")
				return len(told) != 0 || !arm.told
			})
			if got := len(told) == 1 && told[0].Role == claim.RoleArchitect; got != arm.told {
				t.Fatalf("the plan-not-taken notices of %s = %+v; want one to the architect: %v", child.Key, told, arm.told)
			}
		})
	}
}

func TestAStartedOwnerPlanOfADefaultIssueStandsAndItsArchitectIsTold(t *testing.T) {
	t.Parallel()
	for _, arm := range []struct {
		group string
		told  bool
	}{
		{group: string(config.PlanGroupDefault), told: true},
		{group: string(config.PlanGroupOwner)},
	} {
		t.Run(arm.group, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			const issue = custodyTestIssue
			st := taskCustodyTestStore(t)
			for _, statement := range []string{
				`insert into slots (issue, index, admitted_at) values ($1, 0, now())`,
				`insert into experiment_assignments (issue_key, experiment, unit, variant, mode, drawn_at, plan)
					values ($1, 'planning', 'issue', 'b', 'on', now(), '` + arm.group + `')`,
			} {
				if _, err := st.Pool().Exec(ctx, statement, issue); err != nil {
					t.Fatal(err)
				}
			}
			recordOutboxWrites(t, st.Pool())
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPut {
					t.Errorf("the reconcile of a started owner plan wrote %s %s", r.Method, r.URL.Path)
				}
				http.Error(w, "the stand-in answers no call", http.StatusConflict)
			}))
			t.Cleanup(server.Close)
			client := dispatch.New(server.URL, 1, server.Client().Transport)
			records := record.NewStore()
			engine := workflow.New(records, workflow.Config{Project: "LEGION"}, quietLogger(), workflowtest.Core)
			work := &workflowRuntime{pool: st.Pool(), bootStore: st, records: records, engine: engine, dispatch: client, dispatchProject: "LEGION", projectID: "legion"}
			document, version := "7c1f9e52-3b0d-4c8e-9a51-2d6f0b8e4a17", 2
			snapshot := dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress",
				Plan: &dispatch.WorkflowPlan{ID: "0d2b6f3e-8c41-4a9e-b7d5-91e3c6a2f048", Generation: 1, Source: record.PlanSourceOwner,
					Group: string(config.PlanGroupOwner), ArtifactID: &document, Version: &version,
					Tasks: []dispatch.WorkflowTask{{ID: "build", Role: "implementer"}}},
				Attempts: []dispatch.WorkflowAttempt{{ID: "5e8a1d47-2f6c-4b93-a0e8-c37d14b9f625", Task: "build", TaskKey: "build"}},
			}
			for range 2 {
				_ = work.applyTaskSnapshot(ctx, snapshot, client, nil)
			}
			told := writtenNotices(t, st.Pool(), issue, "plan-not-taken")
			want := "Legion kept the owner plan instead of taking the experiment's default steps: version 2 of document " + document +
				". Its task build has a task attempt"
			if got := len(told) == 1 && told[0].Role == claim.RoleArchitect && strings.HasPrefix(told[0].Reason, want); got != arm.told {
				t.Fatalf("after two reconciles of %s in the group %s, whose owner plan has a task attempt, the plan-not-taken notices are %+v; want one to the architect that begins %q: %v",
					issue, arm.group, told, want, arm.told)
			}
		})
	}
}

func seeded(seed uint64) func(uint64) (uint64, error) {
	var mu sync.Mutex
	values := rand.New(rand.NewPCG(seed, seed))
	return func(bound uint64) (uint64, error) {
		mu.Lock()
		defer mu.Unlock()
		return values.Uint64N(bound), nil
	}
}

func planningExperiment(mode config.ExperimentMode, onVariant string) config.Experiment {
	return config.Experiment{Name: "planning", Mode: mode, Unit: config.ExperimentIssue, OnVariant: onVariant,
		Variants: []config.Variant{
			{Name: "a", Weight: 1, Plan: config.PlanGroupOwner},
			{Name: "b", Weight: 1, Plan: config.PlanGroupDefault},
		}}
}

var experimentTitles = [...]string{
	"Ledger reconciles nightly",
	"Billing exports quarterly totals",
	"Search ranks fresher pages",
	"Onboarding emails welcome newcomers",
	"Cache evicts stale entries",
	"Uploads resume after drops",
	"Audit trail captures logins",
	"Dashboard charts weekly revenue",
	"Webhooks retry failed deliveries",
	"Profiles show avatar thumbnails",
}

func ownersPlan(issue string) string {
	built := "dispatch://" + issue + "/artifact/plan-md#b-a"
	return ":::plan_task{#a role=\"implementer\"}\nBuild the widget.\n:::\n\n" +
		":::plan_task{#b role=\"reviewer\" needs=\"" + built + "\" attests=\"" + built + "\"}\nReview the widget.\n:::\n"
}

type drawnIssue struct {
	key           string
	drawn         bool
	variant, plan string
	answers       []planAnswer
	firstTask     string
	source, group string
}

type planAnswer struct {
	status  int
	failure api.Failure
}

func tenIssuesUnder(t *testing.T, experiments []config.Experiment) []drawnIssue {
	t.Helper()
	r := newPersonHandoverRig(t, len(experimentTitles))
	r.cfg.Projects[r.cfg.Project] = config.Project{Experiments: experiments}
	r.experimentSource = seeded(11)
	r.boot()
	issues := make([]drawnIssue, len(experimentTitles))
	created := make([]scratchIssue, len(experimentTitles))
	grants := make([]func() string, len(experimentTitles))
	for i, title := range experimentTitles {
		created[i] = r.create(asSession, title, map[string]any{"labels": []string{"legion"}})
		grants[i] = r.admit(created[i].Key)
		issues[i].key = created[i].Key
	}
	for i, issue := range created {
		document := r.uploadDocument(issue.Key, "plan.md", ownersPlan(issue.Key))
		issues[i].answers = []planAnswer{r.givePlan(issue.Key, document, grants[i]), r.givePlan(issue.Key, document, grants[i])}
		r.registerGate(issue.Key, issue.PrimaryArtifactID, grants[i])
		r.approve(issue.PrimaryArtifactID)
	}
	for i := range issues {
		r.readDrawn(&issues[i])
	}
	t.Logf("the ten issues came to %+v", issues)
	return issues
}

func childrenUnder(t *testing.T, declared config.Experiment) []drawnIssue {
	t.Helper()
	r := newPersonHandoverRig(t, len(experimentTitles)+1)
	r.cfg.Projects[r.cfg.Project] = config.Project{Experiments: []config.Experiment{declared}}
	r.experimentSource = seeded(11)
	r.boot()
	root := r.create(asSession, "Platform migration umbrella", map[string]any{"labels": []string{"legion"}})
	r.admit(root.Key)
	issues := []drawnIssue{{key: root.Key}}
	for _, title := range experimentTitles {
		child := r.create(asPerson, title, map[string]any{"labels": []string{"legion"}, "parent": root.Key})
		r.setStatus(child.Key, "todo")
		settled(t, r.d, "record the child "+child.Key, func(s api.State) bool {
			recorded, ok := s.Issues[child.Key]
			return ok && recorded.Tree == root.Key
		})
		issues = append(issues, drawnIssue{key: child.Key})
	}
	for i := range issues {
		r.readGroup(&issues[i])
	}
	return issues
}

func (r *personHandoverRig) givePlan(key, document string, grant func() string) planAnswer {
	r.t.Helper()
	var answer planAnswer
	testwait.Eventually(r.t, "Dispatch to show version 1 of "+document+" to register_plan on "+key, func() bool {
		status, body := r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
			GrantID: grant(), Issue: key, ArtifactID: document, Version: 1,
		}, false)
		answer = planAnswer{status: status}
		if status != http.StatusOK {
			if err := json.Unmarshal(body, &answer.failure); err != nil {
				r.t.Fatalf("decode the refusal of the plan of %s from %s: %v", key, body, err)
			}
		}
		return answer.failure.Code != "VERSION_NOT_IN_DISPATCH"
	})
	return answer
}

func (r *personHandoverRig) readDrawn(issue *drawnIssue) {
	r.t.Helper()
	r.readGroup(issue)
	var selected dispatch.WorkflowSnapshot
	var started []string
	testwait.Eventually(r.t, "Dispatch to start the first task of "+issue.key+"'s plan under its approved basis and Legion to launch its worker", func() bool {
		dispatchCall(r.t, r.baseURL, http.MethodGet, "/api/v2/issues/"+issue.key+"/workflow", nil, &selected)
		started = nil
		for _, slot := range selected.Tasks {
			if !slot.Cancelled && slot.ClosedAt == nil && (slot.LaunchReady || slot.Attempt != "") {
				started = append(started, slot.Role)
			}
		}
		launched := r.launchedRoles(issue.key)
		return selected.Plan != nil && selected.Approval.Approved && len(started) != 0 &&
			slices.ContainsFunc(started, func(role string) bool { return slices.Contains(launched, claim.Role(role)) })
	})
	if len(started) != 1 {
		r.t.Fatalf("Dispatch started the tasks %v of %s's plan %+v, want its one first task", started, issue.key, selected.Plan)
	}
	issue.firstTask, issue.source, issue.group = started[0], selected.Plan.Source, selected.Plan.Group
}

func (r *personHandoverRig) launchedRoles(key string) []claim.Role {
	var roles []claim.Role
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == key {
			roles = append(roles, call.Spec.Role)
		}
	}
	return roles
}

func (r *personHandoverRig) readGroup(issue *drawnIssue) {
	r.t.Helper()
	err := r.pool.QueryRow(r.t.Context(), `select variant, plan from experiment_assignments where issue_key = $1 and experiment = 'planning'`,
		issue.key).Scan(&issue.variant, &issue.plan)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		r.t.Fatalf("read the row of the experiment planning of %s: %v", issue.key, err)
	default:
		issue.drawn = true
	}
}

func drawnAsTheSeed(issues []drawnIssue, declared config.Experiment, seed uint64) error {
	source := seeded(seed)
	for _, issue := range issues {
		want, err := experiment.Draw(declared, issue.key, source)
		if err != nil {
			return err
		}
		if !issue.drawn {
			return fmt.Errorf("%s holds no row of the experiment %s, where the source seeded %d draws the arm %s for it", issue.key, declared.Name, seed, want)
		}
		if issue.variant != want {
			return fmt.Errorf("%s was drawn into the arm %s of the experiment %s, where the source seeded %d draws the arm %s for it", issue.key, issue.variant, declared.Name, seed, want)
		}
		wantPlan := ""
		for _, variant := range declared.Variants {
			if variant.Name == want {
				wantPlan = string(variant.Plan)
			}
		}
		if issue.plan != wantPlan {
			return fmt.Errorf("%s was drawn into the arm %s with the plan group %q, where the experiment %s gives the arm %s the plan group %q",
				issue.key, issue.variant, issue.plan, declared.Name, want, wantPlan)
		}
	}
	return nil
}

func ranAsTheirGroups(issues []drawnIssue) error {
	for _, issue := range issues {
		wantTask, wantSource := string(claim.RoleImplementer), record.PlanSourceOwner
		want := planAnswer{status: http.StatusOK}
		if issue.plan == string(config.PlanGroupDefault) {
			wantTask, wantSource = string(claim.RolePlanner), record.PlanSourceDefault
			refusal := intake.PlanRefused([]stepplan.Refusal{{Reason: "the recorded plan experiment allows only the default work task's text to change"}})
			want = planAnswer{status: refusal.Status, failure: api.Failure{Code: refusal.Code, Error: refusal.Message}}
		}
		wantGroup := cmp.Or(issue.plan, string(config.PlanGroupOwner))
		if issue.firstTask != wantTask || issue.source != wantSource || issue.group != wantGroup {
			return fmt.Errorf("%s, of the group %q, started its %s task on a plan of the source %s and the group %q; want its %s task on a plan of the source %s and the group %q",
				issue.key, issue.plan, issue.firstTask, issue.source, issue.group, wantTask, wantSource, wantGroup)
		}
		if issue.drawn && issue.plan == string(config.PlanGroupOwner) {
			continue
		}
		if !slices.Equal(issue.answers, []planAnswer{want, want}) {
			return fmt.Errorf("the two sends of the owner's plan of %s, of the group %q, were answered %+v; want %+v both times", issue.key, issue.plan, issue.answers, want)
		}
	}
	return nil
}

func swappable(issues []drawnIssue) int {
	for _, plan := range []config.PlanGroup{config.PlanGroupOwner, config.PlanGroupDefault} {
		for k := 1; k < len(issues); k++ {
			if issues[k].plan == string(plan) {
				return k
			}
		}
	}
	return -1
}

func otherArm(issue drawnIssue) (variant, plan string) {
	if issue.plan == string(config.PlanGroupOwner) {
		return "b", string(config.PlanGroupDefault)
	}
	return "a", string(config.PlanGroupOwner)
}
