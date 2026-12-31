package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchlog"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/intake"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheExperimentSetsHowEachIssueIsDone(t *testing.T) {
	t.Parallel()
	start := time.Now()
	t.Run("owner", func(t *testing.T) {
		t.Parallel()
		issues := tenIssuesUnder(t, []config.Experiment{planningExperiment(config.ExperimentOn, "a")}, start)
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
		issues := tenIssuesUnder(t, []config.Experiment{planningExperiment(config.ExperimentOn, "b")}, start)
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
		issues := tenIssuesUnder(t, []config.Experiment{declared}, start)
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
		issues := childrenUnder(t, declared, start)
		if err := drawnAsTheSeed(issues, declared, 11); err != nil {
			t.Fatal(err)
		}
		t.Logf("the root %s and its ten children were drawn %+v, the seed's own draws in the order of creation", issues[0].key, issues)
	})

	t.Run("control-no-experiment", func(t *testing.T) {
		t.Parallel()
		issues := tenIssuesUnder(t, nil, start)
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

type experimentWorker struct {
	issue  string
	source string
}

func tenIssuesUnder(t *testing.T, experiments []config.Experiment, start time.Time) []drawnIssue {
	t.Helper()
	logPhase := experimentPhaseLog(t, start)
	defer t.Cleanup(func() { logPhase("body done") })
	r := newPersonHandoverRig(t, len(experimentTitles))
	reportExperimentDispatchRequests(r, start)
	r.cfg.Projects[r.cfg.Project] = config.Project{Experiments: experiments}
	r.experimentSource = seeded(11)
	var workers sync.Map
	observeLaunch := func(ctx context.Context) error {
		launch, ok := taskLaunchFrom(ctx)
		if ok && launch.Snapshot.Plan != nil && !launch.Outside && launch.WorkerIssue == launch.Snapshot.Issue &&
			slices.ContainsFunc(launch.Snapshot.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
				return slot.Attempt != "" && !slot.Cancelled && slot.ClosedAt == nil && slot.ID == launch.Definition.ID
			}) {
			workers.Store(experimentWorker{issue: launch.WorkerIssue, source: launch.Snapshot.Plan.Source}, true)
		}
		return nil
	}
	r.bootRuntime = fake.NewRuntime()
	r.bootRuntime.OnSpawn, r.bootRuntime.OnResume = observeLaunch, observeLaunch
	logPhase("fixture created")
	r.boot()
	logPhase("daemon booted")
	drawInOrder := slices.ContainsFunc(experiments, func(e config.Experiment) bool {
		return e.Mode == config.ExperimentRandom
	})
	issues := make([]drawnIssue, len(experimentTitles))
	created := make([]scratchIssue, len(experimentTitles))
	for i, title := range experimentTitles {
		created[i] = r.create(asSession, title, map[string]any{"labels": []string{"legion"}})
		setDispatchStatus(t, r.baseURL, created[i].Key, "todo")
		if drawInOrder {
			r.waitForExperimentRecord(created[i].Key)
		}
		issues[i].key = created[i].Key
	}
	logPhase("root writes done")
	if !drawInOrder {
		for _, issue := range created {
			r.waitForExperimentRecord(issue.Key)
		}
	}
	logPhase("roots recorded")
	var observedDue owedPassDue
	var observed bool
	reportOwedPass := func() {
		due, owed := r.owedPasses.due()
		if observed && due == observedDue {
			return
		}
		observed, observedDue = true, due
		var fireAt time.Duration
		if owed {
			fireAt = due.ended.Add(due.rest).Sub(start)
		}
		t.Logf("experiment admission debt %s clock=%dns owed=%t count=%d rest=%dns due=%dns",
			t.Name(), time.Since(start).Nanoseconds(), owed, due.count, due.rest.Nanoseconds(), fireAt.Nanoseconds())
	}
	reportOwedPass()
	settled(t, r.d, "admit all experiment roots into slots through "+issues[len(issues)-1].key, func(s api.State) bool {
		reportOwedPass()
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
	state, body := settled(t, r.d, "record every experiment design gate", func(s api.State) bool {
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
		r.readDrawn(&issues[i], &workers)
	}
	logPhase("draws and first tasks read")
	t.Logf("the ten issues came to %+v", issues)
	return issues
}

func childrenUnder(t *testing.T, declared config.Experiment, start time.Time) []drawnIssue {
	t.Helper()
	logPhase := experimentPhaseLog(t, start)
	defer t.Cleanup(func() { logPhase("body done") })
	r := newPersonHandoverRig(t, len(experimentTitles)+1)
	reportExperimentDispatchRequests(r, start)
	r.cfg.Projects[r.cfg.Project] = config.Project{Experiments: []config.Experiment{declared}}
	r.experimentSource = seeded(11)
	logPhase("fixture created")
	r.boot()
	logPhase("daemon booted")
	root := r.create(asSession, "Platform migration umbrella", map[string]any{"labels": []string{"legion"}})
	r.admit(root.Key)
	logPhase("root admitted and architect registered")
	issues := []drawnIssue{{key: root.Key}}
	for _, title := range experimentTitles {
		child := r.create(asPerson, title, map[string]any{"labels": []string{"legion"}, "parent": root.Key})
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

func reportExperimentDispatchRequests(r *personHandoverRig, start time.Time) {
	t := r.t
	t.Cleanup(func() {
		t.Logf("experiment admission origin %s %s", t.Name(), start.UTC().Format(time.RFC3339Nano))
		for _, line := range dispatchlog.ServerLinesEitherForm(r.logs.String()) {
			if line.Message == "admission: pass" || line.Message == "admission: slot taken" {
				t.Logf("experiment admission log %s %s", t.Name(), line.Raw)
			}
		}
		var requests, missingTiming int
		for _, line := range dispatchlog.ServerLines(r.scratch.output.String()) {
			if line.Message != "dispatch: request" {
				continue
			}
			requests++
			rawTime, _ := line.Field("time")
			completed, err := time.Parse(time.RFC3339Nano, rawTime)
			elapsed, hasElapsed := line.Field("elapsed_ms")
			route, hasRoute := line.Field("route")
			method, hasMethod := line.Field("method")
			if err != nil || !hasElapsed || !hasRoute || !hasMethod {
				missingTiming++
				continue
			}
			agent, _ := line.Field("user_agent")
			status, _ := line.Field("status")
			db, _ := line.Field("db_ms")
			dbCalls, _ := line.Field("db_calls")
			dbWait, _ := line.Field("db_wait_ms")
			t.Logf("experiment Dispatch %s %s %q daemon=%t status=%s end=%dns elapsed_ms=%s db_ms=%q db_calls=%q db_wait_ms=%q",
				t.Name(), method, route, strings.HasPrefix(agent, "legion-daemon"), status,
				completed.Sub(start).Nanoseconds(), elapsed, db, dbCalls, dbWait)
		}
		t.Logf("experiment Dispatch %s access requests=%d missing_timing=%d", t.Name(), requests, missingTiming)
	})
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
		if recorded = readRecord(); recorded {
			break
		}
		time.Sleep(min(200*time.Millisecond, time.Until(deadline)))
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

func (r *personHandoverRig) readDrawn(issue *drawnIssue, workers *sync.Map) {
	r.t.Helper()
	r.readGroup(issue)
	worker := experimentWorker{issue: issue.key, source: record.PlanSourceDefault}
	if slices.ContainsFunc(issue.answers, func(answer planAnswer) bool { return answer.status == http.StatusOK }) {
		worker.source = record.PlanSourceOwner
	}
	var selected dispatch.WorkflowSnapshot
	var started []string
	testwait.Eventually(r.t, "Dispatch to start the first task of "+issue.key+"'s plan under its approved basis and Legion to launch its worker", func() bool {
		if _, launched := workers.Load(worker); !launched {
			return false
		}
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
