//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
)

var twoReleasesCLIStatus = regexp.MustCompile(`status: ([1-5][0-9]{2})`)

var twoReleasesCLICode = regexp.MustCompile(`^([A-Z][A-Z0-9_]+): `)

func twoReleasesRoutes(r *twoReleasesRun) {
	t := r.t
	fixtureenv.Live(t)
	proof := newLiveProof(t, "scripts/e2e/two-releases.sh")
	l := newOwnerStepsClientLive(t, proof, 1, false)
	key := l.issues[0].key
	r.earlierOn(l)
	l.on(key)
	architect := l.worker(claim.RoleArchitect)
	r.pinEarlierContract(l, architect)

	var plan string
	l.check("earlier-plan-publication", func() {
		plan = r.publish(l, architect, key, "plan.md", clientLonePlan)
		r.record(twoReleasesOp{ID: "dispatch-artifact", Daemon: "B", Outcome: "ok", Detail: "artifact " + plan})
	})
	l.check("earlier-plan-selection", func() {
		outcome := l.older(architect, "register_plan", map[string]any{"issue": key, "artifactId": plan, "version": 1}, nil)
		r.record(twoReleasesOp{ID: "legion-plans-register", Daemon: "B", Outcome: earlierOutcome(outcome), Detail: outcome.String()})
		if err := earlierPlanTaken(outcome, 1, "a"); err != nil {
			t.Fatal(err)
		}
		view := readTypedPlan(t, l.reads, key)
		if view.Plan == nil || view.Plan.ArtifactID == nil || *view.Plan.ArtifactID != plan || view.Plan.Version == nil || *view.Plan.Version != 1 {
			t.Fatalf("Dispatch selects %+v for %s after the earlier client's register_plan, want version 1 of %s", view.Plan, key, plan)
		}
	})
	l.check("earlier-stop-task", func() {
		before := readTypedPlan(t, l.reads, key)
		stop := l.older(architect, "stop_task", map[string]any{"issue": key, "task": "a"}, nil)
		r.record(twoReleasesOp{ID: "legion-tasks-stop", Daemon: "B", Outcome: earlierOutcome(stop), Detail: stop.String()})
		after := readTypedPlan(t, l.reads, key)
		if a, b := typedPlanSlot(t, before, "a"), typedPlanSlot(t, after, "a"); a.Attempt != b.Attempt || b.Cancelled {
			t.Fatalf("the refused stop_task changed task a: before %+v, after %+v", a, b)
		}
	})
	l.check("earlier-register-gate", func() {
		gate := l.older(architect, "tool", map[string]any{"host": "omp", "input": map[string]any{"op": "register_gate", "issue": key,
			"artifactId": l.specs[key], "version": 1, "step": "spec"}}, nil)
		r.record(twoReleasesOp{ID: "legion-gates-register", Daemon: "B", Outcome: earlierOutcome(gate), Detail: gate.String()})
	})
	for _, read := range []struct {
		id   string
		args []string
	}{
		{"dispatch-steps", []string{"steps", "--issue", key}},
		{"dispatch-plans", []string{"plans", "--project", l.cfg.Project, "--since", "1970-01-01T00:00:00Z"}},
		{"dispatch-doc-read", []string{"doc-read", "--issue", key, "--artifact", plan, "--version", "1"}},
	} {
		l.check("earlier-"+read.id, func() {
			out, err := r.earlierCLI(l, architect, read.args...)
			outcome := "ok"
			if err != nil {
				outcome = "error " + err.Error()
			}
			r.record(twoReleasesOp{ID: read.id, Daemon: "B", Outcome: outcome, Detail: out})
		})
	}
	l.check("earlier-step-write", func() {
		r.earlierStepWrite(l, architect)
	})
	view := readTypedPlan(t, l.reads, key)
	if launched := slices.ContainsFunc(taskAttempts(view, "a"), func(attempt dispatch.WorkflowAttempt) bool { return len(attempt.Launches) != 0 }); launched {
		t.Fatalf("task a of %s has a launch after the routes part, which approves no plan: %+v", key, taskAttempts(view, "a"))
	}
}

func (r *twoReleasesRun) earlierStepWrite(l *ownerStepsClientLive, c *stepClaimant) {
	t := r.t
	t.Helper()
	key := l.key
	id := uuid.NewString()
	body, err := json.Marshal(map[string]any{"actor": map[string]string{"kind": "session", "id": c.session}, "task": "a", "step": 1, "kind": "step",
		"role": string(claim.RoleImplementer), "type": "implementing", "agent": string(c.token), "generation": 1,
		"started_at": time.Now().UTC().Format(time.RFC3339)})
	if err != nil {
		t.Fatal(err)
	}
	before := readTypedPlan(t, l.reads, key)
	out, err := r.earlierCLI(l, c, "api", "--method", "PUT", "--path", "/api/v1/issues/"+key+"/steps/"+id, "--body", string(body))
	outcome, detail := "ok", out
	if err != nil {
		outcome, detail = "error "+err.Error(), out+" "+err.Error()
		status, code := twoReleasesCLIStatus.FindStringSubmatch(err.Error()), twoReleasesCLICode.FindStringSubmatch(out)
		if status != nil && code != nil {
			outcome = status[1] + " " + code[1]
		}
	}
	r.record(twoReleasesOp{ID: "dispatch-step-write", Daemon: "B", Outcome: outcome, Detail: detail})
	after := readTypedPlan(t, l.reads, key)
	if was, is := twoReleasesSignOffView(before, ""), twoReleasesSignOffView(after, ""); was != is {
		t.Fatalf("the earlier CLI's step write on %s answered %s, and Dispatch changed:\nbefore %s\nafter  %s", key, outcome, was, is)
	}
	var steps json.RawMessage
	l.person(http.MethodGet, "/api/v1/issues/"+key+"/steps", nil, http.StatusOK, &steps)
	if strings.Contains(string(steps), id) {
		t.Fatalf("the earlier CLI's step write on %s answered %s, and the steps of %s hold the record %s: %s", key, outcome, key, id, steps)
	}
	l.note("the earlier CLI's PUT of step %s on %s with the agent's token answered %s; the steps hold no record %s, and Dispatch holds the same tasks and attempts", id, key, outcome, id)
}
