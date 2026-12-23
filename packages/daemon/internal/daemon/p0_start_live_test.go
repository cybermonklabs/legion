// The booted-daemon proof of P0 starts and of changes to the P0 bound while the daemon runs.
// A P0 issue starts at the next admission pass even while the regular cap is full, within one
// rest and one pass of its event. The bound legion.yaml gives decides the first admission pass.
// A change by the operator or the controller, to a number, to none or back to legion.yaml's
// bound, decides its own fact's pass, with no restart.
//
// It boots the whole daemon through this package's own whole-daemon harness (startDaemonLogging,
// which calls run as `legion start` does) on a real Postgres and JetStream, from the configuration
// legion.yaml loads into with an admission cap of 1 and a P0 bound of 1, over liveProof's Dispatch
// stand-in (liveDispatch), with no agent: every claim is launched by the package's fake runtime.
// Nothing is seeded. Each root reaches the daemon as Dispatch's own issue.updated event of a person
// handing it to Legion, in the shape a Dispatch that resolves priorities writes, as the hand-written
// files of internal/intake/testdata/dispatch-resolved are: `resolved_priority` and `priority_from`
// beside `priority`, and `changed`. The daemon applies the stand-in's read of the row of a root it does
// not record yet in place of the event (prepareIssue), so the stand-in answers the same three keys
// for it. Each change of the bound goes through the daemon's own routes: the operator's, which
// `legion project set-p0-bound` and `clear-p0-bound` call under the operator's bearer, and the
// controller's, which the `legion` tool calls under a controller grant. Every step is judged by what
// GET /legion/v1/state answers and by the daemon's own log, never by the store, and the daemon is
// never restarted.
//
// Like admission_issues_live_test.go it carries no build tag and runs in the ordinary
// `go test ./internal/daemon/`, over the broker that package's other tests take (workflowNATS):
// the daemon's Bazel targets run this package under the race detector (daemon_test and
// daemon_group1_test to daemon_group5_test), in the test legs of .github/workflows/ci.yaml.
package daemon

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	p0StartCap             = 1
	p0StartBound           = 1
	p0StartAncestor        = "OTHER-5"
	p0StartLine            = "admission starts a P0 issue outside the cap"
	p0HoldLine             = "admission holds a P0 issue at the P0 bound"
	p0BoundOperatorRoute   = "/legion/v1/operator/project/p0-bound"
	p0BoundControllerRoute = "/legion/v1/project/p0-bound"
)

var (
	p0StartOwnP2       = liveDispatchPriority{own: new(2), resolved: new(2)}
	p0StartOwnP0       = liveDispatchPriority{own: new(0), resolved: new(0)}
	p0StartInheritedP0 = liveDispatchPriority{resolved: new(0), from: p0StartAncestor}
)

type p0StartLive struct {
	liveProof
	logs                                                       *syncBuffer
	roots                                                      []string
	startedAt                                                  time.Time
	ordinary, explicit, inherited, third, fourth, fifth, sixth string
	controllerSession, controllerSecret                        string
}

// TestAP0IssueStartsAtAFullCapAndTheBoundChangesLive drives the steps of the proof against one
// booted daemon, in the order each step's state follows from the last: an ordinary root fills the
// cap of 1; an explicit P0 root starts beside it at the next admission pass, within one rest and
// one pass of its event; an inherited P0 root waits first in the line at legion.yaml's bound of 1
// from its first admission pass; the operator's route
// sets 2, which starts it at the change's pass, sets none, which starts a third P0 root held at 2,
// and clears, which returns to the configured 1, holds a fourth and stops none; and the
// controller's route makes the same three changes, each deciding the next pass. Every change is
// also read back from `admission.p0Bound`: the bound in force, the configured one, and who set the
// live value, when and why (p0BoundReads).
func TestAP0IssueStartsAtAFullCapAndTheBoundChangesLive(t *testing.T) {
	t.Parallel()
	r := newP0StartLive(t)
	r.step("a-an-ordinary-root-fills-the-cap", r.ordinaryRootFillsTheCap)
	r.step("b-an-explicit-p0-root-starts-at-once-at-the-full-cap", r.explicitP0StartsAtTheFullCap)
	r.step("c-an-inherited-p0-root-waits-first-at-the-configured-bound-from-its-first-pass", r.inheritedP0WaitsAtTheConfiguredBound)
	r.step("d-the-operators-set-none-and-clear-each-decide-the-next-pass", r.operatorChangesTheBound)
	r.step("e-the-controllers-set-none-and-clear-each-decide-the-next-pass", r.controllerChangesTheBound)
}

func newP0StartLive(t *testing.T) *p0StartLive {
	t.Helper()
	proof := newLiveProofOn(t, workflowNATS(t))
	proof.cfg.AdmissionCap = p0StartCap
	proof.cfg.AdmissionP0Bound = new(p0StartBound)
	r := &p0StartLive{liveProof: proof, logs: &syncBuffer{}}
	r.board.place(p0StartAncestor, "in_progress", "", false)
	r.board.prioritize(p0StartAncestor, p0StartOwnP0)
	rt := fake.NewRuntime()
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = admissionIssuesGitHub(t)
	log := slog.New(slog.NewMultiHandler(r.log().Handler(), slog.NewJSONHandler(r.logs, nil)))
	r.d = startDaemonLogging(t, r.cfg, o, log)
	r.note("booted: admission cap %d, legion.yaml's admission_p0_bound %d, no issue recorded; %s on Dispatch's board at its own P0",
		p0StartCap, p0StartBound, p0StartAncestor)
	return r
}

func (r *p0StartLive) handOver(n int, parent string, priority liveDispatchPriority) string {
	t := r.t
	t.Helper()
	key := fmt.Sprintf("%s-%d", r.cfg.Project, n)
	r.board.place(key, "todo", parent, true)
	r.board.prioritize(key, priority)
	var parentKey any
	ancestors := []string{}
	if parent != "" {
		parentKey, ancestors = parent, []string{parent}
	}
	at := time.Now().UTC().Format(time.RFC3339Nano)
	issue := map[string]any{
		"key": key, "title": key, "number": n, "project": r.cfg.Project, "parent": parentKey, "ancestors": ancestors,
		"status": "todo", "changed": []string{"status", "labels"}, "rank": "U", "labels": liveDispatchLabels(true),
		"claim": nil, "blocked_by": []string{}, "last_seq": 2, "resolved_repo": liveRepo, "closed_at": nil,
		"created_at": at, "updated_at": at,
	}
	maps.Copy(issue, priority.fields())
	r.publishDispatch("notifications.dispatch.issue."+key+".issue.updated", map[string]any{
		"issue_key": key, "artifact_id": nil, "project": r.cfg.Project, "seq": 2, "type": "issue.updated",
		"actor": map[string]string{"kind": "user", "id": "human"}, "notify": true, "created_at": at, "payload": issue,
	})
	r.roots = append(r.roots, key)
	fields, err := json.Marshal(priority.fields())
	if err != nil {
		t.Fatal(err)
	}
	r.note("drove Dispatch's issue.updated of a person handing %s to Legion: todo, parent %v, %s", key, parentKey, fields)
	return key
}

type stateAnswer struct {
	state     api.State
	admission json.RawMessage
}

func (r *p0StartLive) fetchState() *stateAnswer {
	t := r.t
	t.Helper()
	status, body := r.d.request(http.MethodGet, "/legion/v1/state", nil, true)
	if status != http.StatusOK {
		t.Fatalf("GET the state = %d %s, want 200", status, body)
	}
	var served struct {
		Admission json.RawMessage `json:"admission"`
	}
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	answer := &stateAnswer{admission: served.Admission}
	if err := json.Unmarshal(body, &answer.state); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	return answer
}

func (r *p0StartLive) quote(what string, answer *stateAnswer) {
	r.note("%s: admission %s", what, answer.admission)
	for _, key := range r.roots {
		issue, recorded := answer.state.Issues[key]
		if !recorded {
			r.note("   issues.%s: the state records no such issue", key)
			continue
		}
		line := "none"
		if issue.WaitingLine != nil {
			line = fmt.Sprintf("place %d at %s: %s", issue.WaitingLine.Place, priorityText(issue.WaitingLine.Priority), issue.WaitingLine.Reason)
		}
		r.note("   issues.%s: phase %s, slot %s, priority %s, resolvedPriority %s, priorityFrom %q, waitingLine %s",
			key, issue.Phase, slotOf(issue), priorityText(issue.Priority), priorityText(issue.ResolvedPriority), issue.PriorityFrom, line)
	}
}

func (r *p0StartLive) quoted(what string) api.State {
	r.t.Helper()
	answer := r.fetchState()
	r.quote(what, answer)
	return answer.state
}

func (r *p0StartLive) waitForState(what string, want func(api.State) bool) api.State {
	r.t.Helper()
	var judged *stateAnswer
	held := false
	defer func() {
		if !held && judged != nil {
			r.quote("the last answer before the wait for "+what+" gave up", judged)
		}
	}()
	testwait.Eventually(r.t, what, func() bool {
		judged = r.fetchState()
		return want(judged.state)
	})
	held = true
	r.quote(what, judged)
	return judged.state
}

func holdsSlot(state api.State, key string) bool {
	return slices.Contains(state.Admission.Active, key) && state.Issues[key].Slot != nil
}

func waitsFirst(state api.State, key string) bool {
	waiting := state.Admission.Waiting
	issue := state.Issues[key]
	return state.Admission.Rank != nil && state.Admission.Rank.Unread == nil &&
		len(waiting) > 0 && waiting[0] == key && issue.WaitingLine != nil && issue.Slot == nil
}

func priorityText(priority *api.PriorityView) string {
	if priority == nil || record.Priority(*priority) == record.NoPriority {
		return "none"
	}
	return record.Priority(*priority).String()
}

func boundText(bound *int) string {
	if bound == nil {
		return "none"
	}
	return strconv.Itoa(*bound)
}

func (r *p0StartLive) requireHolders(state api.State, p0 int, want ...string) {
	r.t.Helper()
	if got := holders(state); !slices.Equal(got, slices.Sorted(slices.Values(want))) {
		r.t.Fatalf("admission.active = %v, want %v", got, slices.Sorted(slices.Values(want)))
	}
	if got := state.Admission.P0Holders; got == nil || *got != p0 {
		r.t.Fatalf("admission.p0Holders = %v, want %d of the %d holders", got, p0, len(want))
	}
}

func (r *p0StartLive) requirePriorities(state api.State, key, own, resolved, from string) {
	r.t.Helper()
	got := state.Issues[key]
	if priorityText(got.Priority) != own || priorityText(got.ResolvedPriority) != resolved || got.PriorityFrom != from {
		r.t.Fatalf("%s's priority %s, resolvedPriority %s, priorityFrom %q; want %s, %s and %q as Dispatch sent them",
			key, priorityText(got.Priority), priorityText(got.ResolvedPriority), got.PriorityFrom, own, resolved, from)
	}
}

func (r *p0StartLive) logged(msg, issue string, want map[string]any) map[string]any {
	t := r.t
	t.Helper()
	var found map[string]any
	testwait.Eventually(t, fmt.Sprintf("the daemon's line %q for %s with %v", msg, issue, want), func() bool {
		for _, line := range loggedMessages(t, r.logs.String(), msg) {
			if line["issue"] != issue {
				continue
			}
			if !slices.ContainsFunc(slices.Collect(maps.Keys(want)), func(field string) bool {
				return fmt.Sprint(line[field]) != fmt.Sprint(want[field])
			}) {
				found = line
				return true
			}
		}
		return false
	})
	r.note("logged: %q issue %s, p0_holders %v, other_holders %v, cap %v, p0_bound %v",
		msg, issue, found["p0_holders"], found["other_holders"], found["cap"], found["p0_bound"])
	return found
}

func (r *p0StartLive) requireStarts(keys ...string) {
	r.t.Helper()
	var started []string
	for _, line := range loggedMessages(r.t, r.logs.String(), p0StartLine) {
		started = append(started, fmt.Sprint(line["issue"]))
	}
	slices.Sort(started)
	if want := slices.Sorted(slices.Values(keys)); !slices.Equal(started, want) {
		r.t.Fatalf("the daemon logged P0 starts of %v, want one each of %v", started, want)
	}
}

func (r *p0StartLive) p0BoundReads(what string, view *api.P0BoundView, inForce *int, live *api.P0BoundLiveView, since time.Time) {
	t := r.t
	t.Helper()
	if view == nil {
		t.Fatalf("%s gives no P0 bound, want %s in force", what, boundText(inForce))
	}
	if boundText(view.Bound) != boundText(inForce) || boundText(view.Configured) != boundText(new(p0StartBound)) {
		t.Fatalf("%s gives the bound %s in force and %s in legion.yaml, want %s and %d",
			what, boundText(view.Bound), boundText(view.Configured), boundText(inForce), p0StartBound)
	}
	switch {
	case live == nil && view.Live != nil:
		t.Fatalf("%s gives the live value %+v, want none to stand", what, *view.Live)
	case live == nil:
	case view.Live == nil:
		t.Fatalf("%s gives no live value, want %s set by %+v", what, boundText(live.Bound), live.SetBy)
	case boundText(view.Live.Bound) != boundText(live.Bound) || view.Live.SetBy != live.SetBy || view.Live.Reason != live.Reason:
		t.Fatalf("%s gives the live value %s set by %+v for %q, want %s set by %+v for %q",
			what, boundText(view.Live.Bound), view.Live.SetBy, view.Live.Reason, boundText(live.Bound), live.SetBy, live.Reason)
	case view.Live.SetAt.Before(since.Truncate(time.Millisecond)) || view.Live.SetAt.After(time.Now()):
		t.Fatalf("%s gives the live value set at %s, want a moment from %s to now", what, view.Live.SetAt, since)
	}
	r.note("read back from %s: the bound %s in force, %s in legion.yaml, live %s", what, boundText(view.Bound), boundText(view.Configured), liveText(view.Live))
}

func liveText(live *api.P0BoundLiveView) string {
	if live == nil {
		return "none"
	}
	by := live.SetBy.Kind
	if live.SetBy.Session != "" {
		by += " " + live.SetBy.Session
	}
	return fmt.Sprintf("%s set by %s at %s: %s", boundText(live.Bound), by,
		live.SetAt.Format(time.RFC3339Nano), live.Reason)
}

func (r *p0StartLive) change(path string, body any, operator bool) api.P0BoundView {
	t := r.t
	t.Helper()
	status, answer := r.d.request(http.MethodPost, path, body, operator)
	if status != http.StatusOK {
		t.Fatalf("POST %s = %d %s, want 200", path, status, answer)
	}
	var view api.P0BoundView
	if err := json.Unmarshal(answer, &view); err != nil {
		t.Fatalf("decode the answer of POST %s %s: %v", path, answer, err)
	}
	r.note("drove POST %s: %d %s", path, status, strings.TrimSpace(string(answer)))
	return view
}

func (r *p0StartLive) ordinaryRootFillsTheCap() {
	t := r.t
	r.ordinary = r.handOver(1, "", p0StartOwnP2)
	state := r.waitForState(r.ordinary+" holding the cap's one slot", func(state api.State) bool {
		return holdsSlot(state, r.ordinary)
	})
	if state.Admission.Cap != p0StartCap {
		t.Fatalf("admission.cap = %d, want legion.yaml's %d", state.Admission.Cap, p0StartCap)
	}
	r.requireHolders(state, 0, r.ordinary)
	r.requirePriorities(state, r.ordinary, "P2", "P2", "")
	r.p0BoundReads("the state at the first step", state.Admission.P0Bound, new(p0StartBound), nil, time.Time{})
	r.requireStarts()
	r.startedAt = state.Daemon.StartedAt
}

func (r *p0StartLive) explicitP0StartsAtTheFullCap() {
	r.explicit = r.handOver(2, "", p0StartOwnP0)
	state := r.waitForState(r.explicit+" holding a slot beside the full cap", func(state api.State) bool {
		return holdsSlot(state, r.explicit)
	})
	r.requireHolders(state, 1, r.ordinary, r.explicit)
	r.requirePriorities(state, r.explicit, "P0", "P0", "")
	r.logged(p0StartLine, r.explicit, map[string]any{"p0_holders": 1, "other_holders": 1, "cap": p0StartCap})
	r.requireStarts(r.explicit)
}

func (r *p0StartLive) inheritedP0WaitsAtTheConfiguredBound() {
	t := r.t
	r.inherited = r.handOver(3, p0StartAncestor, p0StartInheritedP0)
	state := r.waitForState(r.inherited+" waiting first in the line", func(state api.State) bool {
		return waitsFirst(state, r.inherited)
	})
	r.requireHolders(state, 1, r.ordinary, r.explicit)
	r.requirePriorities(state, r.inherited, "none", "P0", p0StartAncestor)
	line := state.Issues[r.inherited].WaitingLine
	if line.Place != 1 || priorityText(line.Priority) != "P0" {
		t.Fatalf("%s's waitingLine is place %d at %s, want place 1 at P0", r.inherited, line.Place, priorityText(line.Priority))
	}
	if from := "the priority of " + p0StartAncestor; !strings.Contains(line.Reason, from) {
		t.Fatalf("%s's waitingLine reason %q, want it to name %q, where Dispatch's priority_from says its P0 comes from", r.inherited, line.Reason, from)
	}
	r.logged(p0HoldLine, r.inherited, map[string]any{"p0_bound": p0StartBound, "p0_holders": 1, "other_holders": 1, "cap": p0StartCap})
	r.requireStarts(r.explicit)
}

func (r *p0StartLive) operatorChangesTheBound() {
	operator := api.PauseActorView{Kind: "operator"}
	r.boundStartsTheWaitingRoot(r.inherited, "the operator's set of 2", p0BoundOperatorRoute,
		api.OperatorP0BoundRequest{Bound: new(2), Reason: "two P0 issues at once"}, true,
		&api.P0BoundLiveView{Bound: new(2), SetBy: operator, Reason: "two P0 issues at once"}, 2, r.ordinary, r.explicit, r.inherited)

	r.third = r.handOver(4, "", p0StartOwnP0)
	r.heldAtTheBound(r.third, 2, 2, r.ordinary, r.explicit, r.inherited)
	r.boundStartsTheWaitingRoot(r.third, "the operator's set of none", p0BoundOperatorRoute,
		api.OperatorP0BoundRequest{Unbounded: true, Reason: "start every P0 issue"}, true,
		&api.P0BoundLiveView{SetBy: operator, Reason: "start every P0 issue"}, 3, r.ordinary, r.explicit, r.inherited, r.third)

	r.clearHoldsTheNext("the operator's clear", p0BoundOperatorRoute+"/clear",
		api.OperatorP0BoundClearRequest{Reason: "back to legion.yaml"}, true, func() string {
			r.fourth = r.handOver(5, p0StartAncestor, p0StartInheritedP0)
			return r.fourth
		}, 3, r.ordinary, r.explicit, r.inherited, r.third)
	r.requireStarts(r.explicit, r.inherited, r.third)
}

func (r *p0StartLive) controllerChangesTheBound() {
	t := r.t
	r.registerController()
	controller := api.PauseActorView{Kind: "controller", Session: r.controllerSession}
	r.boundStartsTheWaitingRoot(r.fourth, "the controller's set of 4", p0BoundControllerRoute,
		api.ProjectP0BoundRequest{GrantID: r.controllerGrant(), Bound: new(4), Reason: "four P0 issues at once"}, false,
		&api.P0BoundLiveView{Bound: new(4), SetBy: controller, Reason: "four P0 issues at once"}, 4,
		r.ordinary, r.explicit, r.inherited, r.third, r.fourth)

	r.fifth = r.handOver(6, "", p0StartOwnP0)
	r.heldAtTheBound(r.fifth, 4, 4, r.ordinary, r.explicit, r.inherited, r.third, r.fourth)
	r.boundStartsTheWaitingRoot(r.fifth, "the controller's set of none", p0BoundControllerRoute,
		api.ProjectP0BoundRequest{GrantID: r.controllerGrant(), Unbounded: true, Reason: "start every P0 issue again"}, false,
		&api.P0BoundLiveView{SetBy: controller, Reason: "start every P0 issue again"}, 5,
		r.ordinary, r.explicit, r.inherited, r.third, r.fourth, r.fifth)

	state := r.clearHoldsTheNext("the controller's clear", p0BoundControllerRoute+"/clear",
		api.ProjectP0BoundClearRequest{GrantID: r.controllerGrant(), Reason: "back to legion.yaml again"}, false, func() string {
			r.sixth = r.handOver(7, p0StartAncestor, p0StartInheritedP0)
			return r.sixth
		}, 5, r.ordinary, r.explicit, r.inherited, r.third, r.fourth, r.fifth)
	r.requireStarts(r.explicit, r.inherited, r.third, r.fourth, r.fifth)
	if state.Daemon.Boots != 1 || !state.Daemon.StartedAt.Equal(r.startedAt) {
		t.Fatalf("the daemon is boot %d started %s, want the one boot started %s at the first step: no step restarts it",
			state.Daemon.Boots, state.Daemon.StartedAt, r.startedAt)
	}
}

func (r *p0StartLive) boundStartsTheWaitingRoot(waiting, what, route string, body any, operator bool,
	live *api.P0BoundLiveView, p0 int, holders ...string,
) {
	r.t.Helper()
	since := time.Now()
	answer := r.change(route, body, operator)
	r.p0BoundReads("the answer of "+what, &answer, live.Bound, live, since)
	state := r.waitForState(waiting+" holding a slot after "+what, func(state api.State) bool {
		return holdsSlot(state, waiting)
	})
	r.p0BoundReads("the state after "+what, state.Admission.P0Bound, live.Bound, live, since)
	r.requireHolders(state, p0, holders...)
	r.logged(p0StartLine, waiting, map[string]any{"p0_holders": p0, "other_holders": 1, "cap": p0StartCap, "p0_bound": boundText(live.Bound)})
}

func (r *p0StartLive) heldAtTheBound(root string, bound, p0 int, holders ...string) {
	r.t.Helper()
	state := r.waitForState(fmt.Sprintf("%s waiting first in the line at the bound of %d", root, bound), func(state api.State) bool {
		return waitsFirst(state, root)
	})
	r.requireHolders(state, p0, holders...)
	r.logged(p0HoldLine, root, map[string]any{"p0_bound": bound, "p0_holders": p0, "other_holders": 1, "cap": p0StartCap})
}

func (r *p0StartLive) clearHoldsTheNext(what, route string, body any, operator bool, next func() string, p0 int, holders ...string) api.State {
	r.t.Helper()
	since := time.Now()
	answer := r.change(route, body, operator)
	r.p0BoundReads("the answer of "+what, &answer, new(p0StartBound), nil, since)
	state := r.quoted("the state after " + what)
	r.p0BoundReads("the state after "+what, state.Admission.P0Bound, new(p0StartBound), nil, since)
	r.requireHolders(state, p0, holders...)
	root := next()
	r.heldAtTheBound(root, p0StartBound, p0, holders...)
	state = r.quoted("the state once " + root + " waits")
	r.p0BoundReads("the state once "+root+" waits", state.Admission.P0Bound, new(p0StartBound), nil, since)
	return state
}

func (r *p0StartLive) registerController() {
	t := r.t
	t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/controller/secret",
		api.ControllerSecretRequest{PluginContract: api.DaemonAPIVersion()}, true)
	if status != http.StatusOK {
		t.Fatalf("the controller's boot secret = %d %s, want 200", status, body)
	}
	var capability api.ControllerSecretResponse
	if err := json.Unmarshal(body, &capability); err != nil {
		t.Fatalf("decode the controller's boot secret %s: %v", body, err)
	}
	r.controllerSession = "ses_controller_" + randomSuffix(t)
	status, body = r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: capability.Secret, SessionID: r.controllerSession, OmpSessionFile: "/sessions/" + r.controllerSession + ".jsonl",
		AgentID: r.controllerSession, PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register the controller = %d %s, want 200", status, body)
	}
	var registered api.ControllerRegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the controller's registration %s: %v", body, err)
	}
	r.controllerSecret = registered.Secret
	r.note("the project's controller is registered as %s, whose grants the controller's changes carry", r.controllerSession)
}

func (r *p0StartLive) controllerGrant() string {
	t := r.t
	t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/grants",
		api.GrantRequest{SessionID: r.controllerSession, Secret: r.controllerSecret}, false)
	if status != http.StatusOK {
		t.Fatalf("mint the controller's grant = %d %s, want 200", status, body)
	}
	var minted api.GrantResponse
	if err := json.Unmarshal(body, &minted); err != nil {
		t.Fatalf("decode the controller's grant %s: %v", body, err)
	}
	return minted.GrantID
}
