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
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchlog"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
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
	issues := tenIssuesUnder(t, []config.Experiment{planningExperiment(config.ExperimentOn, "a")})
	for _, issue := range issues {
		if !issue.drawn || issue.variant != "a" || issue.plan != string(config.PlanGroupOwner) {
			t.Fatalf("%s holds the row %+v of the experiment planning; want the arm a, whose plan is owner", issue.key, issue)
		}
	}
	if err := ranAsTheirGroups(issues); err != nil {
		t.Fatal(err)
	}
}

func TestAnExperimentOnItsDefaultArmRunsEachIssueUnderTheDefaultPlan(t *testing.T) {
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
}

func TestAProjectThatDeclaresNoExperimentDrawsNoArm(t *testing.T) {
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
}

func TestARandomExperimentDrawsEachIssueFromItsSourceAndRunsItAsItsGroup(t *testing.T) {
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
}

func TestARandomExperimentDrawsEachChildOfATreeFromItsSource(t *testing.T) {
	t.Parallel()
	declared := planningExperiment(config.ExperimentRandom, "")
	issues := childrenUnder(t, declared)
	if err := drawnAsTheSeed(issues, declared, 11); err != nil {
		t.Fatal(err)
	}
	t.Logf("the root %s and its ten children were drawn %+v, the seed's own draws in the order of creation", issues[0].key, issues)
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
			want := 0
			if arm.told {
				want = 1
			}
			var told []record.Notice
			testwait.Holds(30*time.Second, 100*time.Millisecond, func() bool {
				told = writtenNotices(t, r.pool, child.Key, "plan-not-taken")
				return len(told) >= want
			})
			testwait.Holds(3*time.Second, 100*time.Millisecond, func() bool {
				told = writtenNotices(t, r.pool, child.Key, "plan-not-taken")
				return len(told) > want
			})
			if len(told) != want || want == 1 && told[0].Role != claim.RoleArchitect {
				t.Fatalf("the plan-not-taken notices of %s = %+v; want exactly %d, each to the architect", child.Key, told, want)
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
			work, client, snapshot := defaultIssueWithOwnerPlan(t, arm.group, func(w http.ResponseWriter, r *http.Request) {
				t.Errorf("the reconcile of a started owner plan called Dispatch: %s %s", r.Method, r.URL.Path)
				http.Error(w, "the stand-in answers no call", http.StatusConflict)
			})
			snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: "5e8a1d47-2f6c-4b93-a0e8-c37d14b9f625", Task: "build", TaskKey: "build"}}
			for range 2 {
				if err := work.applyTaskSnapshot(t.Context(), snapshot, client, nil); err != nil {
					t.Fatalf("reconcile %s in the group %s: %v", custodyTestIssue, arm.group, err)
				}
			}
			told := writtenNotices(t, work.pool, custodyTestIssue, "plan-not-taken")
			want := []string{}
			if arm.told {
				want = append(want, "Legion kept the owner plan instead of taking the experiment's default steps: version 2 of document "+
					ownerPlanDocument+". The issue's task build has a task attempt")
			}
			if !noticesBegin(told, want) || ownerPlanSelected(t, work) != arm.told {
				t.Fatalf("after two reconciles of %s in the group %s, whose owner plan has a task attempt, the plan-not-taken notices are %+v and the owner plan's selection is recorded: %v; want notices to the architect that begin %q, and the selection recorded: %v",
					custodyTestIssue, arm.group, told, ownerPlanSelected(t, work), want, arm.told)
			}
		})
	}
}

func TestTheArchitectOfADefaultIssueLearnsOnceWhatBecameOfItsOwnerPlan(t *testing.T) {
	t.Parallel()
	for _, arm := range []struct {
		name      string
		answer    func(w http.ResponseWriter, write dispatch.TaskPlanWrite)
		failFirst bool
		after     func(dispatch.WorkflowSnapshot) dispatch.WorkflowSnapshot
		want      string
		selected  bool
	}{
		{
			name: "reply lost",
			answer: func(w http.ResponseWriter, _ dispatch.TaskPlanWrite) {
				http.Error(w, "the reply was lost", http.StatusInternalServerError)
			},
			failFirst: true,
			after: func(held dispatch.WorkflowSnapshot) dispatch.WorkflowSnapshot {
				held.Plan = &dispatch.WorkflowPlan{ID: workflow.PlanID(custodyTestIssue, 1), Generation: 1, Source: record.PlanSourceDefault,
					Group: string(config.PlanGroupDefault), Tasks: []dispatch.WorkflowTask{{ID: "implement", Role: "implementer"}}}
				return held
			},
			want: "The first step of " + custodyTestIssue + " took no plan: version 2 of document " + ownerPlanDocument + ". " + custodyTestIssue +
				" is in the variant b of the experiment planning",
		},
		{
			name: "reply lost, then a later generation",
			answer: func(w http.ResponseWriter, _ dispatch.TaskPlanWrite) {
				http.Error(w, "the reply was lost", http.StatusInternalServerError)
			},
			failFirst: true,
			after: func(held dispatch.WorkflowSnapshot) dispatch.WorkflowSnapshot {
				held.Plan = &dispatch.WorkflowPlan{ID: workflow.PlanID(custodyTestIssue, 2), Generation: 2, Source: record.PlanSourceDefault,
					Group: string(config.PlanGroupDefault), Tasks: []dispatch.WorkflowTask{{ID: "implement", Role: "implementer"}}}
				return held
			},
		},
		{
			name: "kept by Dispatch",
			answer: func(w http.ResponseWriter, write dispatch.TaskPlanWrite) {
				document, version := ownerPlanDocument, ownerPlanVersion
				_ = json.NewEncoder(w).Encode(dispatch.WorkflowPlan{ID: ownerPlanID, Generation: int64(write.Generation), Source: record.PlanSourceOwner,
					Group: string(config.PlanGroupOwner), ArtifactID: &document, Version: &version, Tasks: []dispatch.WorkflowTask{{ID: "build", Role: "implementer"}}})
			},
			after: func(held dispatch.WorkflowSnapshot) dispatch.WorkflowSnapshot { return held },
			want: "Legion kept the owner plan instead of taking the experiment's default steps: version 2 of document " + ownerPlanDocument +
				". Dispatch kept it because the issue has a task attempt or a recorded step",
			selected: true,
		},
	} {
		t.Run(arm.name, func(t *testing.T) {
			t.Parallel()
			var writes atomic.Int64
			work, client, snapshot := defaultIssueWithOwnerPlan(t, string(config.PlanGroupDefault), func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPut || !strings.HasSuffix(r.URL.Path, "/plans/"+workflow.PlanID(custodyTestIssue, 1)) {
					t.Errorf("the default steps of %s made %s %s", custodyTestIssue, r.Method, r.URL.Path)
					http.NotFound(w, r)
					return
				}
				var write dispatch.TaskPlanWrite
				if err := json.NewDecoder(r.Body).Decode(&write); err != nil || write.Source != record.PlanSourceDefault || write.Group != string(config.PlanGroupDefault) ||
					write.PassesOverVersion == nil || *write.PassesOverVersion != ownerPlanVersion {
					t.Errorf("the default steps of %s wrote %+v (%v); want the source default, the group default and passes_over_version %d",
						custodyTestIssue, write, err, ownerPlanVersion)
				}
				writes.Add(1)
				arm.answer(w, write)
			})
			defaults := []taskgraph.Role{{Name: "implementer", Type: "implementation"}, {Name: "reviewer", Type: "review"}}
			if err := work.applyTaskSnapshot(t.Context(), snapshot, client, defaults); (err != nil) != arm.failFirst {
				t.Fatalf("the first reconcile of %s, whose owner plan has no task attempt, answered %v; want an error: %v", custodyTestIssue, err, arm.failFirst)
			}
			first := writes.Load()
			if first == 0 {
				t.Fatalf("the first reconcile of %s never wrote the default steps", custodyTestIssue)
			}
			if arm.failFirst {
				if told := writtenNotices(t, work.pool, custodyTestIssue, "plan-not-taken"); len(told) != 0 {
					t.Fatalf("a default plan write whose reply was lost told the architect %+v; want no notice yet", told)
				}
			}
			later := arm.after(snapshot)
			for range 2 {
				if err := work.applyTaskSnapshot(t.Context(), later, client, defaults); err != nil {
					t.Fatalf("a later reconcile of %s: %v", custodyTestIssue, err)
				}
			}
			told := writtenNotices(t, work.pool, custodyTestIssue, "plan-not-taken")
			want := []string{}
			if arm.want != "" {
				want = append(want, arm.want)
			}
			var markers int
			if err := work.pool.QueryRow(t.Context(), `select count(*) from processed_events where source = $1`, planPassingOverSource).Scan(&markers); err != nil {
				t.Fatal(err)
			}
			if writes.Load() != first || !noticesBegin(told, want) || markers != 0 || ownerPlanSelected(t, work) != arm.selected {
				t.Fatalf("after three reconciles of %s, Dispatch got %d plan writes (want %d), the plan-not-taken notices are %+v (want %q, each to the architect), %d pass-over markers remain (want 0), and the owner plan's selection is recorded: %v (want %v)",
					custodyTestIssue, writes.Load(), first, told, want, markers, ownerPlanSelected(t, work), arm.selected)
			}
		})
	}
}

func TestAnOwnerPlanEditedWhileLegionPassesItOverIsDecidedAgainFromItsNewVersion(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var named []int
	edited := ownerPlanVersion + 1
	work, client, snapshot := defaultIssueWithOwnerPlan(t, string(config.PlanGroupDefault), func(w http.ResponseWriter, r *http.Request) {
		var write dispatch.TaskPlanWrite
		if err := json.NewDecoder(r.Body).Decode(&write); err != nil || r.Method != http.MethodPut || write.PassesOverVersion == nil {
			t.Errorf("the default steps of %s made %s %s with %+v (%v); want a plan write that names the owner plan's version",
				custodyTestIssue, r.Method, r.URL.Path, write, err)
			http.Error(w, "the stand-in answers only plan writes", http.StatusBadRequest)
			return
		}
		mu.Lock()
		named = append(named, *write.PassesOverVersion)
		mu.Unlock()
		if *write.PassesOverVersion == edited {
			_ = json.NewEncoder(w).Encode(dispatch.WorkflowPlan{ID: workflow.PlanID(custodyTestIssue, 1), Generation: 1, Source: record.PlanSourceDefault,
				Group: string(config.PlanGroupDefault), Tasks: []dispatch.WorkflowTask{{ID: "implement", Role: "implementer"}}})
			return
		}
		document := ownerPlanDocument
		_ = json.NewEncoder(w).Encode(dispatch.WorkflowPlan{ID: ownerPlanID, Generation: 1, Source: record.PlanSourceOwner,
			Group: string(config.PlanGroupOwner), ArtifactID: &document, Version: &edited, Tasks: []dispatch.WorkflowTask{{ID: "build", Role: "implementer"}}})
	})
	defaults := []taskgraph.Role{{Name: "implementer", Type: "implementation"}, {Name: "reviewer", Type: "review"}}
	if err := work.applyTaskSnapshot(t.Context(), snapshot, client, defaults); err != nil {
		t.Fatalf("reconcile %s, whose owner plan Dispatch holds at a newer version than Legion read: %v", custodyTestIssue, err)
	}
	var markers int
	if err := work.pool.QueryRow(t.Context(), `select count(*) from processed_events where source = $1`, planPassingOverSource).Scan(&markers); err != nil {
		t.Fatal(err)
	}
	if told := writtenNotices(t, work.pool, custodyTestIssue, "plan-not-taken"); len(told) != 0 || markers != 0 || ownerPlanSelected(t, work) {
		t.Fatalf("after Dispatch answered version %d of the owner plan of %s, which Legion read at version %d, the plan-not-taken notices are %+v, %d pass-over markers remain and the owner plan's selection is recorded: %v; want no notice, no marker and no selection",
			edited, custodyTestIssue, ownerPlanVersion, told, markers, ownerPlanSelected(t, work))
	}
	snapshot.Plan.Version = &edited
	if err := work.applyTaskSnapshot(t.Context(), snapshot, client, defaults); err != nil {
		t.Fatalf("reconcile %s after Legion read version %d of its owner plan: %v", custodyTestIssue, edited, err)
	}
	told := writtenNotices(t, work.pool, custodyTestIssue, "plan-not-taken")
	want := "The first step of " + custodyTestIssue + " took no plan: version " + fmt.Sprint(edited) + " of document " + ownerPlanDocument + ". " +
		custodyTestIssue + " is in the variant b of the experiment planning"
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(named, []int{ownerPlanVersion, edited}) || !noticesBegin(told, []string{want}) || ownerPlanSelected(t, work) {
		t.Fatalf("the default steps of %s named the owner plan versions %v (want %v), the plan-not-taken notices are %+v (want one to the architect that begins %q), and the owner plan's selection is recorded: %v (want false)",
			custodyTestIssue, named, []int{ownerPlanVersion, edited}, told, want, ownerPlanSelected(t, work))
	}
}

func TestAnOwnerPlanOfAnotherGenerationIsNeitherPassedOverNorReportedKept(t *testing.T) {
	t.Parallel()
	work, client, snapshot := defaultIssueWithOwnerPlan(t, string(config.PlanGroupDefault), func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("the reconcile of an owner plan of another generation called Dispatch: %s %s", r.Method, r.URL.Path)
		http.Error(w, "the stand-in answers no call", http.StatusConflict)
	})
	snapshot.Plan.Generation = 2
	defaults := []taskgraph.Role{{Name: "implementer", Type: "implementation"}}
	for range 2 {
		if err := work.applyTaskSnapshot(t.Context(), snapshot, client, defaults); err != nil {
			t.Fatalf("reconcile %s, whose owner plan is of generation 2 while Legion runs generation 1: %v", custodyTestIssue, err)
		}
	}
	var markers int
	if err := work.pool.QueryRow(t.Context(), `select count(*) from processed_events where source = $1`, planPassingOverSource).Scan(&markers); err != nil {
		t.Fatal(err)
	}
	if told := writtenNotices(t, work.pool, custodyTestIssue, "plan-not-taken"); len(told) != 0 || markers != 0 || ownerPlanSelected(t, work) {
		t.Fatalf("after two reconciles of %s, whose owner plan is of generation 2 while Legion runs generation 1, the plan-not-taken notices are %+v, %d pass-over markers remain and the owner plan's selection is recorded: %v; want no notice, no marker and no selection",
			custodyTestIssue, told, markers, ownerPlanSelected(t, work))
	}
}

const ownerPlanID, ownerPlanDocument, ownerPlanVersion = "0d2b6f3e-8c41-4a9e-b7d5-91e3c6a2f048", "7c1f9e52-3b0d-4c8e-9a51-2d6f0b8e4a17", 2

func defaultIssueWithOwnerPlan(t *testing.T, group string, answer http.HandlerFunc) (*workflowRuntime, *dispatch.HTTPClient, dispatch.WorkflowSnapshot) {
	t.Helper()
	st := taskCustodyTestStore(t)
	for _, statement := range []string{
		`insert into slots (issue, index, admitted_at) values ($1, 0, now())`,
		`insert into experiment_assignments (issue_key, experiment, unit, variant, mode, drawn_at, plan)
			values ($1, 'planning', 'issue', 'b', 'on', now(), '` + group + `')`,
	} {
		if _, err := st.Pool().Exec(t.Context(), statement, custodyTestIssue); err != nil {
			t.Fatal(err)
		}
	}
	recordOutboxWrites(t, st.Pool())
	server := httptest.NewServer(answer)
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION"}, quietLogger(), workflowtest.Core)
	work := &workflowRuntime{pool: st.Pool(), bootStore: st, records: records, engine: engine, dispatch: client, dispatchProject: "LEGION", projectID: "legion"}
	document, version := ownerPlanDocument, ownerPlanVersion
	return work, client, dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress",
		Plan: &dispatch.WorkflowPlan{ID: ownerPlanID, Generation: 1, Source: record.PlanSourceOwner,
			Group: string(config.PlanGroupOwner), ArtifactID: &document, Version: &version,
			Tasks: []dispatch.WorkflowTask{{ID: "build", Role: "implementer"}}}}
}

func noticesBegin(told []record.Notice, want []string) bool {
	if len(told) != len(want) {
		return false
	}
	for i, notice := range told {
		if notice.Role != claim.RoleArchitect || !strings.HasPrefix(notice.Reason, want[i]) {
			return false
		}
	}
	return true
}

func ownerPlanSelected(t *testing.T, work *workflowRuntime) bool {
	t.Helper()
	var selected bool
	if err := work.pool.QueryRow(t.Context(), `select exists (select 1 from experiment_owner_plan_selections
		where issue_key = $1 and generation = 1)`, custodyTestIssue).Scan(&selected); err != nil {
		t.Fatal(err)
	}
	return selected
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
	started := time.Now()
	stage := started
	t.Cleanup(func() { t.Logf("experiment phase including cleanup elapsed=%s", time.Since(started)) })
	note := func(phase string) {
		t.Logf("experiment phase %s elapsed=%s total=%s", phase, time.Since(stage), time.Since(started))
		stage = time.Now()
	}
	r := newPersonHandoverRig(t, len(experimentTitles))
	note("rig construction")
	r.cfg.Projects[r.cfg.Project] = config.Project{Experiments: experiments}
	r.experimentSource = seeded(11)
	listener := httptest.NewServer(newNoticeListener())
	t.Cleanup(listener.Close)
	r.cfg.EnvoyURL = listener.URL
	r.boot()
	note("daemon boot")
	t.Cleanup(func() {
		logExperimentDaemonWork(t, r.logs.String())
		logExperimentDispatchRequests(t, r.scratch.output.String())
	})
	drawsInOrder := slices.ContainsFunc(experiments, func(declared config.Experiment) bool { return declared.Mode == config.ExperimentRandom })
	issues := make([]drawnIssue, len(experimentTitles))
	created := make([]scratchIssue, len(experimentTitles))
	for i, title := range experimentTitles {
		issueStarted := time.Now()
		created[i] = r.create(asSession, title, map[string]any{"labels": []string{"legion"}})
		createdAt := time.Now()
		issues[i].key = created[i].Key
		setDispatchStatus(t, r.baseURL, created[i].Key, "todo")
		todoAt := time.Now()
		if drawsInOrder {
			r.recorded(created[i].Key)
		}
		t.Logf("experiment issue %d created and recorded elapsed=%s", i+1, time.Since(issueStarted))
		t.Logf("experiment issue phases %d key=%s begin=%d created=%d todo=%d recorded=%d",
			i+1, created[i].Key, issueStarted.UnixNano(), createdAt.UnixNano(), todoAt.UnixNano(), time.Now().UnixNano())
	}
	note("create, move and ordered record")
	grants := make([]func() string, len(created))
	documents := make([]string, len(created))
	for i, issue := range created {
		grants[i] = r.admitted(issue.Key)
		documents[i] = r.uploadDocument(issue.Key, "plan.md", ownersPlan(issue.Key))
	}
	note("admissions and plan upload")
	for i, issue := range created {
		issues[i].answers = []planAnswer{r.givePlan(issue.Key, documents[i], grants[i]), r.givePlan(issue.Key, documents[i], grants[i])}
	}
	note("both plan replies")
	for i, issue := range created {
		r.registerGate(issue.Key, issue.PrimaryArtifactID, grants[i])
		r.approve(issue.PrimaryArtifactID)
	}
	note("gate registration and approval")
	for i := range issues {
		r.readDrawn(&issues[i])
	}
	note("native worker and draw readback")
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

func (r *personHandoverRig) recorded(key string) {
	r.t.Helper()
	testwait.Eventually(r.t, "the daemon to record "+key+", and so draw its arms, before the next issue moves to todo", func() bool {
		var recorded bool
		if err := r.pool.QueryRow(r.t.Context(), `select exists (select 1 from issues where key = $1)`, key).Scan(&recorded); err != nil {
			r.t.Fatalf("read whether the daemon recorded %s: %v", key, err)
		}
		return recorded
	})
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

func logExperimentDaemonWork(t *testing.T, logs string) {
	t.Helper()
	var passes, outboxFailures, refused, registryRetries int
	for _, line := range strings.Split(logs, "\n") {
		var entry struct {
			Message  string    `json:"msg"`
			Fact     string    `json:"fact"`
			Began    time.Time `json:"began"`
			Duration int64     `json:"duration"`
			Error    string    `json:"error"`
		}
		if json.Unmarshal([]byte(line), &entry) != nil {
			continue
		}
		switch entry.Message {
		case "admission: pass":
			passes++
			t.Logf("experiment admission pass fact=%s begin=%d duration=%d", entry.Fact, entry.Began.UnixNano(), entry.Duration)
		case "outbox row failed":
			outboxFailures++
		case "legion daemon could not write to the agent registry; trying again":
			registryRetries++
		}
		if strings.Contains(entry.Error, "127.0.0.1:9020") && strings.Contains(entry.Error, "connection refused") {
			refused++
		}
	}
	t.Logf("experiment daemon work admission_passes=%d outbox_failures=%d listener_connection_refusals=%d registry_retries=%d",
		passes, outboxFailures, refused, registryRetries)
}

func logExperimentDispatchRequests(t *testing.T, output string) {
	t.Helper()
	count := 0
	for _, line := range dispatchlog.ServerLines(output) {
		if line.Message != "dispatch: request" {
			continue
		}
		path, _ := line.Field("path")
		if path != "/api/v1/issues" && !strings.HasPrefix(path, "/api/v1/issues/") && !strings.HasPrefix(path, "/api/v2/issues/") {
			continue
		}
		at, _ := line.Field("time")
		method, _ := line.Field("method")
		agent, _ := line.Field("user_agent")
		status, _ := line.Field("status")
		elapsed, _ := line.Field("elapsed_ms")
		db, _ := line.Field("db_ms")
		statements, _ := line.Field("db_calls")
		wait, _ := line.Field("db_wait_ms")
		t.Logf("experiment issue request method=%s path=%q daemon=%t end=%s status=%s elapsed_ms=%s db_ms=%s db_calls=%s db_wait_ms=%s",
			method, path, strings.HasPrefix(agent, "legion-daemon"), at, status, elapsed, db, statements, wait)
		count++
	}
	t.Logf("experiment issue requests count=%d", count)
}
