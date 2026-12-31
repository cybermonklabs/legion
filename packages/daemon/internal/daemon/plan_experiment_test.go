package daemon

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/intake"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheExperimentSetsHowEachIssueIsDone(t *testing.T) {
	t.Parallel()
	suiteStarted := time.Now()
	t.Run("owner", func(t *testing.T) {
		t.Parallel()
		timing := newExperimentTiming(t, suiteStarted)
		issues := tenIssuesUnder(t, []config.Experiment{planningExperiment(config.ExperimentOn, "a")}, timing)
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
		timing := newExperimentTiming(t, suiteStarted)
		issues := tenIssuesUnder(t, []config.Experiment{planningExperiment(config.ExperimentOn, "b")}, timing)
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
		timing := newExperimentTiming(t, suiteStarted)
		declared := planningExperiment(config.ExperimentRandom, "")
		issues := tenIssuesUnder(t, []config.Experiment{declared}, timing)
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
		timing := newExperimentTiming(t, suiteStarted)
		declared := planningExperiment(config.ExperimentRandom, "")
		issues := childrenUnder(t, declared, timing)
		if err := drawnAsTheSeed(issues, declared, 11); err != nil {
			t.Fatal(err)
		}
		t.Logf("the root %s and its ten children were drawn %+v, the seed's own draws in the order of creation", issues[0].key, issues)
	})

	t.Run("control-no-experiment", func(t *testing.T) {
		t.Parallel()
		timing := newExperimentTiming(t, suiteStarted)
		issues := tenIssuesUnder(t, nil, timing)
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

type experimentPhaseTiming struct {
	Count   int           `json:"count"`
	TotalNS time.Duration `json:"total_ns"`
}

func (phase *experimentPhaseTiming) add(started time.Time) {
	phase.TotalNS += time.Since(started)
	phase.Count++
}

type experimentTiming struct {
	Subtest       string                           `json:"subtest"`
	Failed        bool                             `json:"failed"`
	StartOffsetNS time.Duration                    `json:"start_offset_ns"`
	BodyNS        time.Duration                    `json:"body_ns"`
	CleanupNS     time.Duration                    `json:"cleanup_ns"`
	Phases        map[string]experimentPhaseTiming `json:"phases"`
	StateRequests experimentPhaseTiming            `json:"state_requests"`

	started, bodyEnded time.Time
}

func newExperimentTiming(t *testing.T, suiteStarted time.Time) *experimentTiming {
	started := time.Now()
	timing := &experimentTiming{
		Subtest:       t.Name(),
		StartOffsetNS: started.Sub(suiteStarted),
		Phases:        make(map[string]experimentPhaseTiming),
		started:       started,
	}
	t.Cleanup(func() {
		timing.CleanupNS = time.Since(timing.bodyEnded)
		timing.Failed = t.Failed()
		summary, _ := json.Marshal(timing)
		t.Logf("experiment_timing %s", summary)
	})
	return timing
}

func (timing *experimentTiming) markBodyEnd() {
	timing.bodyEnded = time.Now()
	timing.BodyNS = timing.bodyEnded.Sub(timing.started)
}

func (timing *experimentTiming) record(name string, started time.Time) {
	phase := timing.Phases[name]
	phase.add(started)
	timing.Phases[name] = phase
}

func (timing *experimentTiming) observeDaemon(r *personHandoverRig) {
	r.observeAdmit = timing.record
	r.d.client.Transport = experimentStateTransport{
		Transport: r.d.transport,
		requests:  &timing.StateRequests,
	}
}

type experimentStateTransport struct {
	*http.Transport
	requests *experimentPhaseTiming
}

func (transport experimentStateTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Method != http.MethodGet || request.URL.Path != "/legion/v1/state" || request.URL.RawQuery != "" {
		return transport.Transport.RoundTrip(request)
	}
	started := time.Now()
	response, err := transport.Transport.RoundTrip(request)
	if err != nil {
		transport.requests.add(started)
		return response, err
	}
	response.Body = &experimentStateBody{ReadCloser: response.Body, started: started, requests: transport.requests}
	return response, nil
}

type experimentStateBody struct {
	io.ReadCloser
	started  time.Time
	requests *experimentPhaseTiming
}

func (body *experimentStateBody) Close() error {
	err := body.ReadCloser.Close()
	body.requests.add(body.started)
	return err
}

func tenIssuesUnder(t *testing.T, experiments []config.Experiment, timing *experimentTiming) []drawnIssue {
	t.Helper()
	defer t.Cleanup(timing.markBodyEnd)
	started := time.Now()
	r := newPersonHandoverRig(t, len(experimentTitles))
	r.cfg.Projects[r.cfg.Project] = config.Project{Experiments: experiments}
	r.experimentSource = seeded(11)
	timing.record("fixture_create", started)
	started = time.Now()
	r.boot()
	timing.record("daemon_boot", started)
	timing.observeDaemon(r)
	issues := make([]drawnIssue, len(experimentTitles))
	created := make([]scratchIssue, len(experimentTitles))
	grants := make([]func() string, len(experimentTitles))
	for i, title := range experimentTitles {
		started = time.Now()
		created[i] = r.create(asSession, title, map[string]any{"labels": []string{"legion"}})
		timing.record("issue_create", started)
		grants[i] = r.admit(created[i].Key)
		issues[i].key = created[i].Key
	}
	for i, issue := range created {
		started = time.Now()
		document := r.uploadDocument(issue.Key, "plan.md", ownersPlan(issue.Key))
		timing.record("plan_upload", started)
		started = time.Now()
		first := r.givePlan(issue.Key, document, grants[i])
		timing.record("register_plan_first", started)
		started = time.Now()
		second := r.givePlan(issue.Key, document, grants[i])
		timing.record("register_plan_second", started)
		issues[i].answers = []planAnswer{first, second}
		started = time.Now()
		r.registerGate(issue.Key, issue.PrimaryArtifactID, grants[i])
		timing.record("gate_register", started)
		started = time.Now()
		r.approve(issue.PrimaryArtifactID)
		timing.record("gate_approve", started)
	}
	for i := range issues {
		r.readDrawn(&issues[i], timing)
	}
	t.Logf("the ten issues came to %+v", issues)
	return issues
}

func childrenUnder(t *testing.T, declared config.Experiment, timing *experimentTiming) []drawnIssue {
	t.Helper()
	defer t.Cleanup(timing.markBodyEnd)
	started := time.Now()
	r := newPersonHandoverRig(t, len(experimentTitles)+1)
	r.cfg.Projects[r.cfg.Project] = config.Project{Experiments: []config.Experiment{declared}}
	r.experimentSource = seeded(11)
	timing.record("fixture_create", started)
	started = time.Now()
	r.boot()
	timing.record("daemon_boot", started)
	timing.observeDaemon(r)
	started = time.Now()
	root := r.create(asSession, "Platform migration umbrella", map[string]any{"labels": []string{"legion"}})
	timing.record("issue_create", started)
	r.admit(root.Key)
	issues := []drawnIssue{{key: root.Key}}
	for _, title := range experimentTitles {
		started = time.Now()
		child := r.create(asPerson, title, map[string]any{"labels": []string{"legion"}, "parent": root.Key})
		timing.record("issue_create", started)
		started = time.Now()
		r.setStatus(child.Key, "todo")
		timing.record("status_move", started)
		started = time.Now()
		settled(t, r.d, "record the child "+child.Key, func(s api.State) bool {
			recorded, ok := s.Issues[child.Key]
			return ok && recorded.Tree == root.Key
		})
		timing.record("child_tree_wait", started)
		issues = append(issues, drawnIssue{key: child.Key})
	}
	for i := range issues {
		started = time.Now()
		r.readGroup(&issues[i])
		timing.record("draw_read", started)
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

func (r *personHandoverRig) readDrawn(issue *drawnIssue, timing *experimentTiming) {
	r.t.Helper()
	began := time.Now()
	r.readGroup(issue)
	timing.record("draw_read", began)
	var selected dispatch.WorkflowSnapshot
	var started []string
	began = time.Now()
	testwait.Eventually(r.t, "Dispatch to start the first task of "+issue.key+"'s plan under its approved basis", func() bool {
		dispatchCall(r.t, r.baseURL, http.MethodGet, "/api/v2/issues/"+issue.key+"/workflow", nil, &selected)
		started = nil
		for _, slot := range selected.Tasks {
			if !slot.Cancelled && slot.ClosedAt == nil && (slot.LaunchReady || slot.Attempt != "") {
				started = append(started, slot.Role)
			}
		}
		return selected.Plan != nil && selected.Approval.Approved && len(started) != 0
	})
	timing.record("first_task_wait", began)
	if len(started) != 1 {
		r.t.Fatalf("Dispatch started the tasks %v of %s's plan %+v, want its one first task", started, issue.key, selected.Plan)
	}
	issue.firstTask, issue.source, issue.group = started[0], selected.Plan.Source, selected.Plan.Group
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
