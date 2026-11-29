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
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan" // the package's own `plan` type holds the bare name
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The whole daemon draws the group of each new issue of a project that declares an experiment
// whose arms set `plan`, and the group sets how the issue is done: an issue of the arm `owner`
// takes its owner's plan as an issue of no experiment does, one of the arm `default` runs the
// project's default steps, and one of the arm `owner-alone` runs one task, default, on the one step
// implementer:owner, which its owner does itself, and then the retro, which its owner does too.
// The owner of an issue of either of the last two has its register_plan answered PLAN_NOT_TAKEN.
// The rig is the person's handover proof's (personHandoverRig): the real Dispatch server with its
// events on a real NATS, a real Postgres, and the daemon in process on the fake runtime, which its
// admission cap of ten lets take every issue at once. The daemon draws `random` from
// seeded(experimentSeed), so the draws of a run are the seed's, in the order the issues are
// recorded.
//
// Each subtest creates ten labelled issues one at a time and hands each to Legion as the person's
// todo, waiting until the daemon has recorded it and launched its architect, so the order of the
// draws is the order of creation. The owner of each issue gives the plan `implementer reviewer`
// twice before its gate opens, and each issue's gate is registered and approved by the person. So
// the runs tell the groups apart issue by issue: an issue that takes its owner's plan starts at
// implementing on a plan of the source owner, one that runs the project's default steps starts at
// planning, and one of owner-alone starts at implementing on a plan of the source default whose
// one task is default on implementer:owner. Then each issue's row of the experiment, the phase its
// first step started in, the source of the plan its run walks and that plan's tasks and steps are
// read from the daemon's database, the variant each record of its steps names is read from the
// real Dispatch (GET /api/v1/issues/{key}/steps), and each issue is held to the run its own
// recorded group sets, its records naming that group's variant or, for an issue of no group, none
// (ranAsTheirGroups). The children of the subtest children are recorded at todo and run no step,
// so they hold no record to read:
//
//   - owner: mode on at the arm a, so ten rows a/owner; each issue's plan is taken at both sends
//     and its run starts at implementing;
//   - default: mode on at the arm b, so ten rows b/default; both sends of each owner's plan are
//     answered 409 PLAN_NOT_TAKEN, since the workflow judges every give of a plan whatever its
//     id's mark (intake's factApplies), and each issue runs the default steps from planning;
//   - owner-alone: mode on at the arm c, so ten rows c/owner-alone; both sends of each owner's plan
//     are answered 409 PLAN_NOT_TAKEN with the sentence of that group, and each issue runs its one
//     task, default, on the one step implementer:owner from implementing. Legion gives that step to
//     the owner, the issue's architect, and not to an implementer (givenToTheOwner): the
//     implementer's phases row of step 1 holds the owner's claim, an owner-step notice of step 1 is
//     queued for the owner, and the runtime launched or the outbox queued no start of the issue's
//     implementer's claim. Once the owner reports the step (ownerReports, as complete_step applies
//     the report), Legion gives the retro to the owner the same way. A group that ran the owner's
//     plan or the default steps fails ranAsTheirGroups, and one that gave the step or the retro to
//     an implementer fails givenToTheOwner;
//   - shares: mode random, the arm a of weight 2 and the arms b and c of weight 1 each, so the ten
//     recorded arms, in the order of creation, are the ten arms experiment.Draw gives over a fresh
//     seeded(experimentSeed), all three arms are drawn, and each issue runs as its own arm says;
//     its control swaps one issue's recorded group, and the check must then fail;
//   - children: the settings of shares, one root handed to Legion and ten children put to todo
//     under it one at a time: admission draws the root and the workflow draws each child it
//     records, from the one source, so the eleven arms are the seed's first eleven draws;
//   - control-no-experiment: the settings of shares with no experiment, so no issue holds a row
//     of planning, the comparison of shares fails, and each issue runs as with no experiment: it
//     takes its owner's plan.
func TestTheExperimentSetsHowEachIssueIsDone(t *testing.T) {
	t.Parallel()
	t.Run("owner", func(t *testing.T) {
		_, issues := tenIssuesUnder(t, []config.Experiment{planningExperiment(config.ExperimentOn, "a")})
		allDrawnInto(t, issues, "a", config.PlanGroupOwner)
		if err := ranAsTheirGroups(issues); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("default", func(t *testing.T) {
		_, issues := tenIssuesUnder(t, []config.Experiment{planningExperiment(config.ExperimentOn, "b")})
		allDrawnInto(t, issues, "b", config.PlanGroupDefault)
		if err := ranAsTheirGroups(issues); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("owner-alone", func(t *testing.T) {
		r, issues := tenIssuesUnder(t, []config.Experiment{planningExperiment(config.ExperimentOn, "c")})
		allDrawnInto(t, issues, "c", config.PlanGroupOwnerAlone)
		if err := ranAsTheirGroups(issues); err != nil {
			t.Fatal(err)
		}
		for i, issue := range issues {
			owner := r.architectToken(issue.key)
			step := r.readOwnersWork(issue.key, ownerAloneStep)
			if err := givenToTheOwner(issue.key, step, owner, phase.Implementing); err != nil {
				t.Fatal(err)
			}
			r.ownerReports(issue.key, i+1, step.entry)
			if at := r.record(issue.key).Phase; at != phase.Retro {
				t.Fatalf("%s stands in %s after its owner reported step 1; want retro, since its task runs no other step", issue.key, at)
			}
			if err := givenToTheOwner(issue.key, r.readOwnersWork(issue.key, ownerAloneRetro), owner, phase.Retro); err != nil {
				t.Fatal(err)
			}
		}
		t.Log("each of the ten issues ran its one step and then its retro under its owner's claim, and no start of an implementer's claim was launched or queued")
	})

	t.Run("shares", func(t *testing.T) {
		declared := planningExperiment(config.ExperimentRandom, "")
		_, issues := tenIssuesUnder(t, []config.Experiment{declared})
		if err := drawnAsTheSeed(issues, declared, experimentSeed); err != nil {
			t.Fatal(err)
		}
		arms := map[string]int{}
		for _, issue := range issues {
			arms[issue.variant]++
		}
		if arms["a"] == 0 || arms["b"] == 0 || arms["c"] == 0 {
			t.Fatalf("the seed drew the arms %v for the ten issues; want all three arms drawn, so each group's run is read", arms)
		}
		if err := ranAsTheirGroups(issues); err != nil {
			t.Fatal(err)
		}
		// Control: the same runs, with one issue's recorded group swapped to another arm's, must
		// fail the check, so the check reads each issue's run against its own group. The issue is
		// the first after the first of the arm a, or else of the arm b, or else of the arm c.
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

	// Control, run by hand: with the seam taken out (engineCfg.ExperimentSource in openWorkflow),
	// the engine draws from experiment.CryptoSource, and so does admission, which draws with the
	// engine's source; the comparison fails on the first issue the two disagree on.
	t.Run("children", func(t *testing.T) {
		declared := planningExperiment(config.ExperimentRandom, "")
		issues := childrenUnder(t, declared)
		if err := drawnAsTheSeed(issues, declared, experimentSeed); err != nil {
			t.Fatal(err)
		}
		t.Logf("the root %s and its ten children were drawn %+v, the seed's own draws in the order of creation", issues[0].key, issues)
	})

	t.Run("control-no-experiment", func(t *testing.T) {
		_, issues := tenIssuesUnder(t, nil)
		err := drawnAsTheSeed(issues, planningExperiment(config.ExperimentRandom, ""), experimentSeed)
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

// seeded is a random source of the shape a draw takes (experiment.Draw): each value is the next
// of one PCG seeded with seed, below the bound asked. The daemon hands its one source to its
// admission and its workflow, which draw on goroutines of their own, and a PCG is not safe to
// share, so one mutex holds it.
func seeded(seed uint64) func(uint64) (uint64, error) {
	var mu sync.Mutex
	values := rand.New(rand.NewPCG(seed, seed))
	return func(bound uint64) (uint64, error) {
		mu.Lock()
		defer mu.Unlock()
		return values.Uint64N(bound), nil
	}
}

// experimentSeed is the seed of the source each subtest's daemon draws `random` from (seeded). It
// was chosen so that the ten draws of shares, over the arms a, b and c of weights 2, 1 and 1, hold
// all three arms, so each group's run is read: the ten are a b a c c a a b a c, and the eleventh,
// the tenth child's in children, is a.
const experimentSeed = 11

// planningExperiment is the experiment planning, drawn for each issue at mode: its arm a runs
// each issue as its owner gives it (plan owner), of weight 2; its arm b runs the project's default
// steps (plan default), and its arm c runs the one step implementer:owner, the owner doing the
// whole issue itself (plan owner-alone), of weight 1 each. onVariant is the arm mode on gives every
// issue.
func planningExperiment(mode config.ExperimentMode, onVariant string) config.Experiment {
	return config.Experiment{Name: "planning", Mode: mode, Unit: config.ExperimentIssue, OnVariant: onVariant,
		Variants: []config.Variant{
			{Name: "a", Weight: 2, Plan: config.PlanGroupOwner},
			{Name: "b", Weight: 1, Plan: config.PlanGroupDefault},
			{Name: "c", Weight: 1, Plan: config.PlanGroupOwnerAlone},
		}}
}

// experimentTitles are the titles of the ten issues each subtest creates, in the order it creates
// them. Dispatch refuses a new issue whose title near-duplicates one of its project, so no two
// share a word.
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

// ownersPlan is the plan the owner of each issue of a subtest gives: one task whose steps are
// an implementer's and then a reviewer's, so a run that takes it starts at implementing, where the
// project's default steps start at planning.
const ownersPlan = ":::plan_task{#a steps=\"implementer reviewer\"}\nBuild the widget.\n:::\n"

// drawnIssue is what one issue of a subtest came to.
type drawnIssue struct {
	key string
	// drawn is whether the issue holds a row of the experiment planning, and variant and plan are
	// that row's arm and its plan.
	drawn         bool
	variant, plan string
	// answers are the daemon's answers to the two sends of the owner's register_plan.
	answers []planAnswer
	// firstStep is the phase the issue's run started its work in once its gate opened, and source
	// the source of the plan that run walks (record.PlanSourceOwner or record.PlanSourceDefault).
	firstStep phase.Phase
	source    string
	// tasks is each task of the plan in force at the issue's generation, by its id, as `<task>:
	// <steps>`, each step its role, or `<role>:<key>` where it names the key of its agent.
	tasks []string
	// records is the variant each record of the issue's steps names in Dispatch, in the order the
	// read lists them, as `<experiment>/<variant>`, or `none` for a record that names none.
	records []string
}

// variantRecorded is what each record of issue's steps should name: `planning/<variant>` for an
// issue whose row of planning sets how it is done, and `none` for one of no group.
func variantRecorded(issue drawnIssue) string {
	if issue.plan == "" {
		return "none"
	}
	return "planning/" + issue.variant
}

// planAnswer is one answer of the daemon to register_plan: its status, and its code and sentence
// where it refused.
type planAnswer struct {
	status  int
	failure api.Failure
}

// tenIssuesUnder boots the daemon at a project that declares experiments, drawing `random` from
// seeded(experimentSeed), takes ten issues through to the first step of each run, and answers the
// rig, whose daemon still runs, and what each issue came to, in the order of creation.
func tenIssuesUnder(t *testing.T, experiments []config.Experiment) (*personHandoverRig, []drawnIssue) {
	t.Helper()
	r := newPersonHandoverRig(t, len(experimentTitles))
	r.cfg.Projects[r.cfg.Project] = config.Project{Experiments: experiments}
	r.experimentSource = seeded(experimentSeed)
	r.boot()
	issues := make([]drawnIssue, len(experimentTitles))
	for i, title := range experimentTitles {
		created := r.create(asSession, title, map[string]any{"labels": []string{"legion"}})
		grant := r.admit(created.Key)
		issues[i].key = created.Key
		document := r.uploadDocument(created.Key, "plan.md", ownersPlan)
		issues[i].answers = []planAnswer{r.givePlan(created.Key, document, grant), r.givePlan(created.Key, document, grant)}
		r.registerGate(created.Key, created.PrimaryArtifactID, grant)
		r.approve(created.PrimaryArtifactID)
		settled(t, r.d, "start the first step of "+created.Key, func(s api.State) bool {
			started := s.Issues[created.Key].Phase
			return started != "" && started != phase.Admitted
		})
	}
	for i := range issues {
		r.readDrawn(&issues[i])
		r.readRecords(&issues[i])
	}
	t.Logf("the ten issues came to %+v", issues)
	return r, issues
}

// childrenUnder boots the daemon at a project that declares declared, drawing `random` from
// seeded(experimentSeed), hands one root to Legion as the person's todo, and then puts ten children
// under it to todo, one at a time, each by the person, waiting until the workflow has recorded
// each. The root is drawn by admission and each child by the workflow, as it records a todo child
// under a live tree, so the root takes the seed's first draw and the children the next ten. It
// answers the root and then the children, in the order of creation, each with its row of planning.
func childrenUnder(t *testing.T, declared config.Experiment) []drawnIssue {
	t.Helper()
	r := newPersonHandoverRig(t, len(experimentTitles)+1)
	r.cfg.Projects[r.cfg.Project] = config.Project{Experiments: []config.Experiment{declared}}
	r.experimentSource = seeded(experimentSeed)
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

// givePlan gives Legion the plan in version 1 of document as key's owner, as the architect's
// register_plan does, and answers what the daemon answered. Dispatch settles an uploaded version
// in its own time, so an answer that Dispatch does not show the version yet is asked again.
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

// readDrawn reads, from the daemon's database, issue's row of the experiment planning
// (readGroup), the phase its run is at, the source of the plan in force at its generation, and
// that plan's tasks with their steps.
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
	rows, err := r.pool.Query(ctx, `select t.task || ': ' || coalesce(string_agg(s.role || case when s.agent_key = '' then '' else ':' || s.agent_key end,
			' ' order by s.position), '')
		from plan_tasks t left join plan_steps s on s.issue = t.issue and s.generation = t.generation and s.task = t.task
		where t.issue = $1 and t.generation = (select generation from issues where key = $1)
		group by t.task order by t.task`, issue.key)
	if err != nil {
		r.t.Fatalf("read the tasks of the plan of %s: %v", issue.key, err)
	}
	if issue.tasks, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		r.t.Fatalf("read the tasks of the plan of %s: %v", issue.key, err)
	}
}

// readGroup reads issue's row of the experiment planning from the daemon's database: drawn is
// whether it holds one, and variant and plan are its arm and the arm's plan.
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

// readRecords reads, from the real Dispatch, the variant each record of issue's steps names, into
// issue.records, once the daemon's outbox holds no step_record row of the issue: the outbox writes
// each record on a lane of its own and deletes its row only once Dispatch has taken the record and,
// where the record names a pair, the pair after it, so from then on Dispatch holds every record the
// issue's run has queued as it will stay.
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

// allDrawnInto fails t unless each of issues holds a row of the experiment planning at the arm
// variant, whose plan is group: the arm mode on gives every issue of a subtest.
func allDrawnInto(t *testing.T, issues []drawnIssue, variant string, group config.PlanGroup) {
	t.Helper()
	for _, issue := range issues {
		if !issue.drawn || issue.variant != variant || issue.plan != string(group) {
			t.Fatalf("%s holds the row %+v of the experiment planning; want the arm %s, whose plan is %s", issue.key, issue, variant, group)
		}
	}
}

// drawnAsTheSeed is nil where the arm each issue recorded for declared, in the order of creation,
// is the arm experiment.Draw gives over a fresh seeded(seed), and otherwise names the first issue
// whose arm differs or which holds no row of declared.
func drawnAsTheSeed(issues []drawnIssue, declared config.Experiment, seed uint64) error {
	source := seeded(seed)
	for _, issue := range issues {
		want, err := experiment.Draw(declared, source)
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

// ranAsTheirGroups is nil where each issue ran as its own recorded group sets, and otherwise names
// the first issue that did not. Each issue's owner gave its plan twice. An issue of the group
// default runs the project's default steps, from planning, on a plan of the source default. An
// issue of the group owner-alone runs from implementing on a plan of the source default whose one
// task, default, runs on the one step implementer:owner (ownerAloneTasks). The owner of an issue
// of either was answered PLAN_NOT_TAKEN with the sentence of its group at both sends
// (notTakenAnswer). Any other issue, of the group owner or of none, runs as with no experiment: its
// owner's plan is taken at both sends, and its run starts at implementing on a plan of the source
// owner. Each issue's records of its steps, one at least, all name its group's variant, or none for
// an issue of no group (variantRecorded).
func ranAsTheirGroups(issues []drawnIssue) error {
	for _, issue := range issues {
		wantStep, wantSource := phase.Implementing, record.PlanSourceOwner
		want := planAnswer{status: http.StatusOK}
		var wantTasks []string
		switch config.PlanGroup(issue.plan) {
		case config.PlanGroupDefault:
			wantStep, wantSource = phase.Planning, record.PlanSourceDefault
			want = notTakenAnswer(issue.key, issue.variant, config.PlanGroupDefault)
		case config.PlanGroupOwnerAlone:
			wantSource, wantTasks = record.PlanSourceDefault, ownerAloneTasks
			want = notTakenAnswer(issue.key, issue.variant, config.PlanGroupOwnerAlone)
		}
		if issue.firstStep != wantStep || issue.source != wantSource {
			return fmt.Errorf("%s, of the group %q, started at %s on a plan of the source %s; want %s on a plan of the source %s",
				issue.key, issue.plan, issue.firstStep, issue.source, wantStep, wantSource)
		}
		if wantTasks != nil && !slices.Equal(issue.tasks, wantTasks) {
			return fmt.Errorf("%s, of the group %q, runs the plan whose tasks are %q; want %q", issue.key, issue.plan, issue.tasks, wantTasks)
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

// notTakenAnswer is the daemon's answer to register_plan on key, drawn into variant of planning,
// whose group takes no plan from its owner: 409 PLAN_NOT_TAKEN with the sentence of that group
// (intake.PlanNotTaken).
func notTakenAnswer(key, variant string, group config.PlanGroup) planAnswer {
	refusal := intake.PlanNotTaken(key, record.Assignment{Experiment: "planning", Variant: variant, Plan: string(group)})
	return planAnswer{status: refusal.Status, failure: api.Failure{Code: refusal.Code, Error: refusal.Message}}
}

// swappable is the index of the first issue after the first whose group is owner, or else
// default, or else owner-alone, or -1 where none stands.
func swappable(issues []drawnIssue) int {
	for _, group := range []config.PlanGroup{config.PlanGroupOwner, config.PlanGroupDefault, config.PlanGroupOwnerAlone} {
		for k := 1; k < len(issues); k++ {
			if issues[k].plan == string(group) {
				return k
			}
		}
	}
	return -1
}

// otherArm is an arm of planning that issue was not drawn into, and that arm's group: the arm
// after issue's own in the order a, b, c and round to a again, so an issue of owner is swapped to
// default, one of default to owner-alone, and one of owner-alone to owner. Each swap is to a group
// whose run ranAsTheirGroups tells apart from the issue's own.
func otherArm(issue drawnIssue) (variant, group string) {
	switch config.PlanGroup(issue.plan) {
	case config.PlanGroupOwner:
		return "b", string(config.PlanGroupDefault)
	case config.PlanGroupDefault:
		return "c", string(config.PlanGroupOwnerAlone)
	}
	return "a", string(config.PlanGroupOwner)
}

// ownerAloneTasks is the plan of an issue of the group owner-alone as readDrawn reads it: one task,
// default, on the one step implementer:owner (stepplan.OwnerAloneSteps).
var ownerAloneTasks = []string{stepplan.DefaultTask + ": implementer:owner"}

// ownerAloneStep and ownerAloneRetro are the two places of the task default of an issue of the
// group owner-alone, and its owner works both: its one step, and the retro after it.
var (
	ownerAloneStep  = record.StepPlace{Task: stepplan.DefaultTask, Kind: record.PlaceStep, Place: 1}
	ownerAloneRetro = record.StepPlace{Task: stepplan.DefaultTask, Kind: record.PlaceRetro}
)

// placeWords is place as a failure names it, in the words record.OwnerStepNotRunning names a place
// with (record.PlaceWords): `step <n> of task <task>`, or `the retro of task <task>`.
func placeWords(place record.StepPlace) string {
	return record.PlaceWords(record.TaskPlace{Kind: place.Kind, Position: place.Place}) + " of task " + place.Task
}

// toldWords is what an owner-step notice that tells place in the phase at says, as ownersWork
// holds it and givenToTheOwner looks for it: `<placeWords> in <phase>`.
func toldWords(place record.StepPlace, at phase.Phase) string {
	return placeWords(place) + " in " + string(at)
}

// ownersWork is who works one place of an issue's task: the place, the claim and the entry of the
// implementer's phases row of that place, the place and the phase each owner-step notice queued on
// the issue tells (toldWords), and the starts of the issue's implementer's own claim that the
// runtime launched or the outbox still queues.
type ownersWork struct {
	place            record.StepPlace
	claim            claim.Token
	entry            int64
	told             []string
	launchedOrQueued int
}

// readOwnersWork reads who works place of key's task (ownersWork): from the daemon's database the
// claim and the entry of the implementer's phases row of that place, none and 0 where the place
// holds no row, each owner-step notice its outbox holds on key (noticesOfKind) and the starts of
// key's implementer it still queues (roleStartRows); and from the runtime the launches of key's
// implementer's claim. The queued starts count beside the launches because a start the outbox has
// not run yet has launched nothing: the owner's report goes through an engine that wakes no outbox
// lane (applyAsTheDaemon), and the rig's outbox sweeps its lanes only every 30 s (outboxLease), so
// a start of the implementer's claim that a faulty engine queued at the retro would still wait in
// the outbox at the read.
func (r *personHandoverRig) readOwnersWork(key string, place record.StepPlace) ownersWork {
	r.t.Helper()
	work := ownersWork{place: place, launchedOrQueued: r.launches(string(r.roleToken(key, claim.RoleImplementer))) +
		len(roleStartRows(r.t, r.pool, key, claim.RoleImplementer))}
	var held string
	err := r.pool.QueryRow(r.t.Context(), `select claim, entry from phases where issue = $1 and role = $2 and step_task = $3 and step_place = $4`,
		key, string(claim.RoleImplementer), place.Task, place.Place).Scan(&held, &work.entry)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		r.t.Fatalf("read the implementer's phases row of %s of %s: %v", placeWords(place), key, err)
	}
	work.claim = claim.Token(held)
	for _, notice := range noticesOfKind(r.t, r.pool, key, record.OwnerStepNotice) {
		if notice.OwnerStep == nil {
			r.t.Fatalf("the owner-step notice %+v of %s names no run of a step", notice, key)
		}
		work.told = append(work.told, toldWords(notice.OwnerStep.StepPlace(), notice.Phase))
	}
	return work
}

// givenToTheOwner is nil where Legion gave the place work was read at (readOwnersWork) of key's
// task to key's owner, whose claim is owner, the claim of key's architect: the implementer's phases
// row of that place holds owner at an entry, an owner-step notice queued on key tells that place in
// at, and the runtime launched or the outbox queued no start of key's implementer's claim.
// Otherwise it names the first that does not hold. A place given to an implementer fails it on
// each: its row holds the implementer's claim, no owner-step tells it, and its start of the
// implementer's claim is queued in the outbox, or launched once the outbox has run it.
func givenToTheOwner(key string, work ownersWork, owner claim.Token, at phase.Phase) error {
	what := placeWords(work.place)
	if work.claim != owner || work.entry == 0 {
		return fmt.Errorf("the implementer's phases row of %s of %s holds the claim %q at entry %d; want the owner's claim %s at an entry",
			what, key, work.claim, work.entry, owner)
	}
	if told := toldWords(work.place, at); !slices.Contains(work.told, told) {
		return fmt.Errorf("the owner-step notices queued on %s tell %q; want one telling its owner %s", key, work.told, told)
	}
	if work.launchedOrQueued != 0 {
		return fmt.Errorf("the runtime launched or the outbox queued %d starts of the implementer's claim of %s; want none, since its owner does %s",
			work.launchedOrQueued, key, what)
	}
	return nil
}

// ownerReports applies the owner's report of step 1 of key's task default as complete_step applies
// it (api's completeStep): the implementer's completion of step 1 under the owner's claim, the
// claim of key's architect, at entry, the entry of the implementer's row of the step, naming its
// commit and its implement handoff record, and carrying the pull request number open on key's
// branch, which the route reads from GitHub and the workflow records with the report
// (intake.HandoffComplete.Opened): an implementer's step moves on only on a pull request recorded
// open. The rig runs no agent of the owner's and its GitHub stand-in serves no pull request, so
// the report is applied through an engine of the daemon's own configuration, as the rig applies
// each fact no act of its own makes (applyAsTheDaemon); a refusal fails the test.
func (r *personHandoverRig) ownerReports(key string, number int, entry int64) {
	r.t.Helper()
	const head = "c0ffee0123456789abcdef0123456789abcdef02"
	issue := r.record(key)
	opened := intake.PullRequestOpened{Repo: issue.GitHubRepo, Number: number, Branch: claim.IssueBranch(key), Base: issue.DefaultBranch,
		HeadSHA: head, URL: fmt.Sprintf("https://github.com/%s/pull/%d", issue.GitHubRepo, number), UpdatedAt: time.Now()}
	reported := r.applyAsTheDaemon("api", "owner-step-1-"+key, intake.HandoffComplete{Issue: key, Role: claim.RoleImplementer,
		Claim: r.architectToken(key), Generation: issue.Generation, Summary: "Built the widget.", Commit: head,
		HandoffRecord: "implement-" + key, HandoffVersion: 1, Entry: entry, Step: 1, Opened: &opened})
	if reported.Refusal != nil {
		r.t.Fatalf("the owner's report of step 1 of %s was refused: %+v", key, reported.Refusal)
	}
}
