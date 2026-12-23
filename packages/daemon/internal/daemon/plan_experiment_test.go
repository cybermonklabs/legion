package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The whole daemon draws the group of each new issue of a project that declares an experiment
// whose arms set `plan`, and the group sets how the issue is done: an issue of the arm `owner`
// takes its owner's plan as an issue of no experiment does, and one of the arm `default` runs the
// project's default steps, its owner's register_plan answered PLAN_NOT_TAKEN. The rig is the
// person's handover proof's (personHandoverRig): the real Dispatch server with its events on a
// real NATS, a real Postgres, and the daemon in process on the fake runtime, which its admission
// cap of ten lets take every issue at once. The daemon draws `random` from seeded(11), so the
// draws of a run are the seed's, in the order the issues are recorded.
//
// Each subtest creates ten labelled issues one at a time and hands each to Legion as the person's
// todo, waiting until the daemon has recorded it and launched its architect, so the order of the
// draws is the order of creation. The owner of each issue gives the plan `implementer reviewer`
// twice before its gate opens, and each issue's gate is registered and approved by the person. So
// the runs tell the groups apart issue by issue: an issue that takes its owner's plan starts at
// implementing, and one that runs the project's default steps starts at planning. Then each
// issue's row of the experiment, the phase its first step started in and the source of the plan
// its run walks are read from the daemon's database, the variant each record of its steps names
// is read from the real Dispatch (GET /api/v1/issues/{key}/steps), and each issue is held to the
// run its own recorded group sets, its records naming that group's variant or, for an issue of no
// group, none (ranAsTheirGroups). The children of the subtest children are recorded at todo and
// run no step, so they hold no record to read:
//
//   - owner: mode on at the arm a, so ten rows a/owner; each issue's plan is taken at both sends
//     and its run starts at implementing;
//   - default: mode on at the arm b, so ten rows b/default; both sends of each owner's plan are
//     answered 409 PLAN_NOT_TAKEN, since the workflow judges every give of a plan whatever its
//     id's mark (intake's factApplies), and each issue runs the default steps from planning;
//   - shares: mode random, a and b of weight 1 each, so the ten recorded arms, in the order of
//     creation, are the ten arms experiment.Draw gives over a fresh seeded(11), both arms are
//     drawn, and each issue runs as its own arm says; its control swaps one issue's recorded
//     group, and the check must then fail;
//   - children: the settings of shares, one root handed to Legion and ten children put to todo
//     under it one at a time: admission draws the root and the workflow draws each child it
//     records, from the one source, so the eleven arms are the seed's first eleven draws;
//   - control-no-experiment: the settings of shares with no experiment, so no issue holds a row
//     of planning, the comparison of shares fails, and each issue runs as with no experiment: it
//     takes its owner's plan.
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

const ownersPlan = ":::plan_task{#a steps=\"implementer reviewer\"}\nBuild the widget.\n:::\n"

type drawnIssue struct {
	key           string
	drawn         bool
	variant, plan string
	answers       []planAnswer
	firstStep     phase.Phase
	source        string
	records       []string
}

func variantRecorded(issue drawnIssue) string {
	if issue.plan == "" {
		return "none"
	}
	return "planning/" + issue.variant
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
		document := r.uploadDocument(issue.Key, "plan.md", ownersPlan)
		issues[i].answers = []planAnswer{r.givePlan(issue.Key, document, grants[i]), r.givePlan(issue.Key, document, grants[i])}
		r.registerGate(issue.Key, issue.PrimaryArtifactID, grants[i])
		r.approve(issue.PrimaryArtifactID)
	}
	for _, issue := range created {
		settled(t, r.d, "start the first step of "+issue.Key, func(s api.State) bool {
			started := s.Issues[issue.Key].Phase
			return started != "" && started != phase.Admitted
		})
	}
	for i := range issues {
		r.readDrawn(&issues[i])
		r.readRecords(&issues[i])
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
	ctx := r.t.Context()
	r.readGroup(issue)
	var step string
	if err := r.pool.QueryRow(ctx, `select phase from issues where key = $1`, issue.key).Scan(&step); err != nil {
		r.t.Fatalf("read the phase of %s: %v", issue.key, err)
	}
	issue.firstStep = phase.Phase(step)
	if err := r.pool.QueryRow(ctx, `select source from issue_plans
		where issue = $1 and generation = (select generation from issues where key = $1)
		order by version desc limit 1`, issue.key).Scan(&issue.source); err != nil {
		r.t.Fatalf("read the source of the plan of %s: %v", issue.key, err)
	}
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

func (r *personHandoverRig) readRecords(issue *drawnIssue) {
	r.t.Helper()
	testwait.Eventually(r.t, "the outbox to write every step record of "+issue.key, func() bool {
		var queued int
		if err := r.pool.QueryRow(r.t.Context(), `select count(*) from outbox where issue = $1 and kind = $2`,
			issue.key, string(record.OutboxKindStepRecord)).Scan(&queued); err != nil {
			r.t.Fatalf("count the step record rows of %s: %v", issue.key, err)
		}
		return queued == 0
	})
	var read struct {
		Tasks []struct {
			Steps []struct {
				Experiment *string `json:"experiment"`
				Variant    *string `json:"variant"`
			} `json:"steps"`
		} `json:"tasks"`
	}
	dispatchCall(r.t, r.baseURL, http.MethodGet, "/api/v1/issues/"+issue.key+"/steps", nil, &read)
	issue.records = nil
	for _, task := range read.Tasks {
		for _, step := range task.Steps {
			named := "none"
			if step.Experiment != nil && step.Variant != nil {
				named = *step.Experiment + "/" + *step.Variant
			}
			issue.records = append(issue.records, named)
		}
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
	}
	return nil
}

func ranAsTheirGroups(issues []drawnIssue) error {
	for _, issue := range issues {
		wantStep, wantSource := phase.Implementing, record.PlanSourceOwner
		want := planAnswer{status: http.StatusOK}
		if issue.plan == string(config.PlanGroupDefault) {
			wantStep, wantSource = phase.Planning, record.PlanSourceDefault
			refusal := intake.PlanNotTaken(issue.key, record.Assignment{Experiment: "planning", Variant: issue.variant, Plan: issue.plan})
			want = planAnswer{status: refusal.Status, failure: api.Failure{Code: refusal.Code, Error: refusal.Message}}
		}
		if issue.firstStep != wantStep || issue.source != wantSource {
			return fmt.Errorf("%s, of the group %q, started at %s on a plan of the source %s; want %s on a plan of the source %s",
				issue.key, issue.plan, issue.firstStep, issue.source, wantStep, wantSource)
		}
		if !slices.Equal(issue.answers, []planAnswer{want, want}) {
			return fmt.Errorf("the two sends of the owner's plan of %s, of the group %q, were answered %+v; want %+v both times", issue.key, issue.plan, issue.answers, want)
		}
		recorded := variantRecorded(issue)
		if len(issue.records) == 0 || slices.ContainsFunc(issue.records, func(named string) bool { return named != recorded }) {
			return fmt.Errorf("the records of %s's steps, of the group %q, name %q in Dispatch; want each to name %s", issue.key, issue.plan, issue.records, recorded)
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
