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

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/intake"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestTheExperimentSetsHowEachIssueIsDone(t *testing.T) {
	t.Parallel()
	start := time.Now()
	natsURL := testnats.URL(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, env: createsStaged})
	t.Logf("experiment scratch Dispatch booted at %dns", time.Since(start).Nanoseconds())
	t.Run("owner", func(t *testing.T) {
		t.Parallel()
		issues := tenIssuesUnder(t, board, "EXPOWNER", []config.Experiment{planningExperiment(config.ExperimentOn, "a")}, start)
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
		issues := tenIssuesUnder(t, board, "EXPDEFAULT", []config.Experiment{planningExperiment(config.ExperimentOn, "b")}, start)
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
		issues := tenIssuesUnder(t, board, "EXPSHARES", []config.Experiment{declared}, start)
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
		issues := childrenUnder(t, board, "EXPCHILD", declared, start)
		if err := drawnAsTheSeed(issues, declared, 11); err != nil {
			t.Fatal(err)
		}
		t.Logf("the root %s and its ten children were drawn %+v, the seed's own draws in the order of creation", issues[0].key, issues)
	})

	t.Run("control-no-experiment", func(t *testing.T) {
		t.Parallel()
		issues := tenIssuesUnder(t, board, "EXPCONTROL", nil, start)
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

func bootExperimentRig(t *testing.T, board *scratchDispatch, project string, experiments []config.Experiment, admissionCap int, logPhase func(string)) *personHandoverRig {
	t.Helper()
	r := newProjectRigOn(t, board, board.natsURL, project, "acme/widgets", admissionCap)
	if r.cfg.Project != project {
		t.Fatalf("experiment fixture has project %q, want its own project %q", r.cfg.Project, project)
	}
	r.cfg.Projects[project] = config.Project{Experiments: experiments}
	r.experimentSource = seeded(11)
	logPhase("fixture created")
	r.boot()
	logPhase("daemon booted")
	wantProjectToken, err := claim.ProjectToken(project)
	if err != nil {
		t.Fatalf("the daemon token for experiment project %q: %v", project, err)
	}
	status, body := r.d.request(http.MethodGet, "/healthz", nil, false)
	var health api.Health
	if err := json.Unmarshal(body, &health); status != http.StatusOK || err != nil || health.Project != wantProjectToken {
		t.Fatalf("experiment daemon health is HTTP %d %s (%v), want its own project token %q", status, body, err, wantProjectToken)
	}
	return r
}

func requireExperimentIssueProject(t *testing.T, key, project string) {
	t.Helper()
	if !strings.HasPrefix(key, project+"-") {
		t.Fatalf("Dispatch returned experiment issue %q, want an issue in project %q", key, project)
	}
}

func tenIssuesUnder(t *testing.T, board *scratchDispatch, project string, experiments []config.Experiment, start time.Time) []drawnIssue {
	t.Helper()
	logPhase := experimentPhaseLog(t, start)
	defer t.Cleanup(func() { logPhase("body done") })
	r := bootExperimentRig(t, board, project, experiments, len(experimentTitles), logPhase)
	drawInOrder := slices.ContainsFunc(experiments, func(e config.Experiment) bool {
		return e.Mode == config.ExperimentRandom
	})
	issues := make([]drawnIssue, len(experimentTitles))
	created := make([]scratchIssue, len(experimentTitles))
	keys := make([]string, len(experimentTitles))
	for i, title := range experimentTitles {
		created[i] = r.create(asSession, title, map[string]any{"labels": []string{"legion"}})
		requireExperimentIssueProject(t, created[i].Key, project)
		setDispatchStatus(t, r.baseURL, created[i].Key, "todo")
		if drawInOrder {
			r.waitForExperimentRecord(created[i].Key)
		}
		issues[i].key = created[i].Key
		keys[i] = created[i].Key
	}
	logPhase("root writes done")
	if !drawInOrder {
		for _, issue := range created {
			r.waitForExperimentRecord(issue.Key)
		}
	}
	logPhase("roots recorded")
	slotsRecorded := r.allExperimentRows(keys, experimentSlotCount)
	settledAfter(t, r.d, "admit all experiment roots into slots through "+keys[len(keys)-1], slotsRecorded, func(s api.State) bool {
		for _, issue := range issues {
			if !slices.Contains(s.Admission.Active, issue.key) {
				return false
			}
		}
		return true
	})
	logPhase("slots active")

	grants := make([]func() string, len(created))
	for i, issue := range created {
		grants[i] = r.registerAdmittedArchitect(issue.Key)
	}
	logPhase("architects registered and roots in progress")
	for i, issue := range created {
		document := r.uploadDocument(issue.Key, "plan.md", ownersPlan(issue.Key))
		issues[i].answers = []planAnswer{r.givePlan(issue.Key, document, grants[i]), r.givePlan(issue.Key, document, grants[i])}
		r.writeGateRegistration(issue.Key, issue.PrimaryArtifactID, grants[i])
	}
	logPhase("plans and gates registered")
	gatesRecorded := r.allExperimentRows(keys, `select count(distinct issue) from design_gates where issue = any($1::text[])`)
	state, body := settledAfter(t, r.d, "record every experiment design gate", gatesRecorded, func(s api.State) bool {
		for _, issue := range created {
			if s.Issues[issue.Key].DesignGate == nil {
				return false
			}
		}
		return true
	})
	for _, issue := range created {
		r.checkGateUnapproved(issue.Key, state.Issues[issue.Key].DesignGate, body)
	}
	logPhase("unapproved gates observed")
	for _, issue := range created {
		r.approve(issue.PrimaryArtifactID)
	}
	logPhase("gates approved")
	for i := range issues {
		r.readDrawn(&issues[i])
	}
	logPhase("draws and first tasks read")
	t.Logf("the ten issues came to %+v", issues)
	return issues
}

func childrenUnder(t *testing.T, board *scratchDispatch, project string, declared config.Experiment, start time.Time) []drawnIssue {
	t.Helper()
	logPhase := experimentPhaseLog(t, start)
	defer t.Cleanup(func() { logPhase("body done") })
	r := bootExperimentRig(t, board, project, []config.Experiment{declared}, len(experimentTitles)+1, logPhase)
	root := r.create(asSession, "Platform migration umbrella", map[string]any{"labels": []string{"legion"}})
	requireExperimentIssueProject(t, root.Key, project)
	setDispatchStatus(t, r.baseURL, root.Key, "todo")
	rootSlotted := r.allExperimentRows([]string{root.Key}, experimentSlotCount)
	settledAfter(t, r.d, "admit "+root.Key+" into a slot", rootSlotted, func(s api.State) bool {
		return slices.Contains(s.Admission.Active, root.Key)
	})
	r.registerAdmittedArchitect(root.Key)
	logPhase("root admitted and architect registered")
	issues := []drawnIssue{{key: root.Key}}
	for _, title := range experimentTitles {
		child := r.create(asPerson, title, map[string]any{"labels": []string{"legion"}, "parent": root.Key})
		requireExperimentIssueProject(t, child.Key, project)
		r.setStatus(child.Key, "todo")
		r.waitForExperimentRecord(child.Key)
		issues = append(issues, drawnIssue{key: child.Key})
	}
	logPhase("children recorded in order")
	settled(t, r.d, "record every experiment child under "+root.Key, func(s api.State) bool {
		for _, child := range issues[1:] {
			recorded, ok := s.Issues[child.key]
			if !ok || recorded.Tree != root.Key {
				return false
			}
		}
		return true
	})
	logPhase("child trees observed")
	for i := range issues {
		r.readGroup(&issues[i])
	}
	logPhase("draws read")
	return issues
}

const experimentSlotCount = `select count(*) from slots where issue = any($1::text[])`

func (r *personHandoverRig) allExperimentRows(keys []string, query string) func() bool {
	r.t.Helper()
	ctx := testwait.Context(r.t)
	return func() bool {
		r.t.Helper()
		var rows int
		if err := r.pool.QueryRow(ctx, query, keys).Scan(&rows); err != nil {
			r.t.Fatalf("read readiness for %d experiment issues: %v", len(keys), err)
		}
		return rows == len(keys)
	}
}

func experimentPhaseLog(t *testing.T, start time.Time) func(string) {
	t.Helper()
	logPhase := func(phase string) {
		t.Helper()
		t.Logf("experiment phase %s %q at %dns", t.Name(), phase, time.Since(start).Nanoseconds())
	}
	logPhase("start")
	t.Cleanup(func() { logPhase("cleanup done") })
	return logPhase
}

func (r *personHandoverRig) waitForExperimentRecord(key string) {
	t := r.t
	path := "/legion/v1/issues/" + key + "/record"
	bound := testwait.Remaining(t)
	var status int
	var body []byte
	started := time.Now()
	var reads, missing int
	var readTime time.Duration
	deadline := started.Add(bound)
	recordStored := r.allExperimentRows([]string{key}, `select count(*) from issues where key = any($1::text[])`)
	readRecord := func() bool {
		began := time.Now()
		status, body = r.d.request(http.MethodGet, path, nil, true)
		readTime += time.Since(began)
		reads++
		if status == http.StatusNotFound {
			var failure api.Failure
			if err := json.Unmarshal(body, &failure); err == nil && failure.Code == "RECORD_NOT_FOUND" {
				missing++
				return false
			}
		}
		ok, err := stateAnswered(status, body)
		if err != nil {
			t.Fatalf("read the daemon's issue record for %s: %v", key, err)
		}
		if !ok {
			return false
		}
		var issue api.Issue
		if err := json.Unmarshal(body, &issue); err != nil || issue.Key != key {
			t.Fatalf("decode the daemon's issue record for %s: %s (error %v)", key, body, err)
		}
		return issue.Status != "" && issue.Status != string(api.Unrecorded)
	}
	var recorded bool
	for time.Now().Before(deadline) {
		interval := 50 * time.Millisecond
		if reads == 0 || recordStored() {
			if recorded = readRecord(); recorded {
				break
			}
			if reads > 1 {
				interval = 200 * time.Millisecond
			}
		}
		time.Sleep(min(interval, time.Until(deadline)))
	}
	if !recorded {
		recorded = readRecord()
	}
	elapsed := time.Since(started)
	if !recorded {
		t.Fatalf("the daemon did not commit the issue record of %s within %s after %d reads, %d missing, %s in reads over %s; last response HTTP %d %s",
			key, bound, reads, missing, readTime, elapsed, status, body)
	}
	t.Logf("experiment record wait %s: %d reads, %d missing, %s in reads over %s", key, reads, missing, readTime, elapsed)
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
