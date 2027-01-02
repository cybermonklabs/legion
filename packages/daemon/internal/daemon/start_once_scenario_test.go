package daemon

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const startOnceWait = 20 * time.Second

type startOnceRun struct {
	t          *testing.T
	r          *tasksRig
	client     *dispatch.HTTPClient
	controller string
	unrelated  string
	architect  *stepClaimant
}

type startOnceArm struct {
	name      string
	child     string
	token     claim.Token
	worker    *stepClaimant
	launch    fake.Call
	admission scratchEvent
}

// TestAManagedChildStartsOnceAndOnlyItsManagingArchitectMovesIt runs one Legion root on the daemon
// and its controlled runtime against a real Dispatch whose project lists the parent-status rule,
// requires proven sessions and binds a controller session. A person files two children in triage,
// one bound to a task of the root's plan and one bound to none, and a third child. The controller
// places each in backlog, and each waits on an open issue. Another tree's architect cannot move a
// child to todo; the root's architect can, and Dispatch then shows the child waiting on the open
// issue while the daemon starts nothing, the same todo again changes nothing, and Dispatch refuses
// the daemon's own checked admission. A person pauses the third child while it waits. Once the open
// issue is done, each of the other two children is admitted once and the daemon queues and launches
// its architect once; the root stays as it was. The architect's todo of the paused child, which now
// waits on nothing, is refused for the pause and starts nothing. After a daemon restart, the
// architect's todo of a running child is refused for its start, the person's close of the finished
// issue is refused as closed, and nothing starts again. The root's architect parks the unbound
// child, another tree's architect cannot park the bound one, and the retired release and park
// routes answer 410 and change nothing.
func TestAManagedChildStartsOnceAndOnlyItsManagingArchitectMovesIt(t *testing.T) {
	t.Parallel()
	s := &startOnceRun{t: t, controller: "ses-start-once-controller", unrelated: "ses-architect-of-another-tree"}
	s.r, s.client = newConfiguredAttestationRig(t, func(r *tasksRig) {
		recordOutboxWrites(t, r.st.Pool())
		r.dispatch.stop()
		r.dispatch.env = append(r.dispatch.env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS="+r.cfg.Project)
		r.dispatch.start()
		r.person(http.MethodPatch, "/api/v2/projects/"+r.cfg.Project, map[string]any{"proven_sessions": true}, http.StatusOK, nil)
	})
	r, root := s.r, s.r.key
	s.architect = r.worker(claim.RoleArchitect)
	s.publishController()
	other := s.file("Survey the harbour cranes", "")
	if err := s.client.PutRoleHolders(t.Context(), other, []dispatch.RoleHolder{{Role: string(claim.RoleArchitect), Session: s.unrelated}}); err != nil {
		t.Fatalf("publish %s as the architect of the other tree %s: %v", s.unrelated, other, err)
	}
	s.awaitArchitectOf(root, s.architect.session)

	blocker := s.file("Calibrate the tide gauge first", "")
	s.person(blocker, map[string]any{"status": "todo"})
	arms := []*startOnceArm{{name: "bound"}, {name: "unbound"}}
	for _, arm := range arms {
		arm.child = s.file("Chart the "+arm.name+" channel", root)
		arm.token = r.tokenOf(arm.child, claim.RoleArchitect)
	}
	paused := s.file("Chart the paused channel", root)
	s.bindToRoot(arms[0].child)
	rootBefore := r.d.state().Issues[root]

	children := []string{arms[0].child, arms[1].child, paused}
	for _, child := range children {
		s.controllerPlacesInBacklog(child)
		s.person(child, map[string]any{"blocked_by": []string{blocker}})
		s.refusedTodo("another tree's architect", child, s.unrelated, "architect")
		s.takenTodo(child)
		s.requireHeld(child, blocker)
		s.repeatedTodo(child)
		s.requireHeld(child, blocker)
	}
	s.requireLaunches("while each child waits on "+blocker, time.Second, 0, children...)
	for _, child := range children {
		s.requireCheckedAdmissionRefused(child)
	}
	s.person(paused, map[string]any{"status": "icebox"})

	s.person(blocker, map[string]any{"status": "done"})
	for _, arm := range arms {
		s.awaitStart(arm)
	}
	launched := len(arms)
	s.refusedTodo("the root's architect", paused, s.architect.session, paused+" stays in icebox.", "Only a person or the project's controller can resume a paused child.")
	s.requireLaunches("after the paused child's refused todo", time.Second, launched, children...)
	s.requireRootUnchanged(rootBefore)

	r.restartAttestation()
	for _, arm := range arms {
		s.refusedTodo("the root's architect", arm.child, s.architect.session, "started")
	}
	r.person(http.MethodPatch, "/api/v2/issues/"+blocker, map[string]any{"status": "done"}, http.StatusConflict, nil)
	s.requireLaunches("after the restart and the repeated writes", 2*time.Second, launched, children...)
	for _, arm := range arms {
		s.requireStartedOnce(arm)
		s.requireSameWorker(arm)
	}
	s.requireRootUnchanged(rootBefore)
	if launches := launchesOf(r.rt, r.tokenOf(paused, claim.RoleArchitect)); len(launches) != 0 {
		t.Fatalf("the paused child %s was launched %s, want no launch while a person holds it", paused, startOnceCalls(launches))
	}

	bound, unbound := arms[0], arms[1]
	s.parked(unbound)
	s.refusedPark(bound)
	s.retiredRoutes(bound, unbound)
	s.requireLaunches("after the parks and the retired routes", 0, launched, children...)
	for _, arm := range arms {
		s.requireStartedOnce(arm)
	}
}

func (s *startOnceRun) file(title, parent string) string {
	s.t.Helper()
	body := map[string]any{"project": s.r.cfg.Project, "title": title}
	if parent != "" {
		body["parent"] = parent
	}
	var created scratchIssue
	s.r.person(http.MethodPost, "/api/v1/issues", body, http.StatusCreated, &created)
	if parent != "" && created.Status != "triage" {
		s.t.Fatalf("the person filed %s under %s in %s, want triage", created.Key, parent, created.Status)
	}
	if parent != "" {
		s.person(created.Key, map[string]any{"labels": []string{"legion"}})
	}
	return created.Key
}

func (s *startOnceRun) person(key string, change map[string]any) scratchIssue {
	s.t.Helper()
	var moved scratchIssue
	s.r.person(http.MethodPatch, "/api/v2/issues/"+key, change, http.StatusOK, &moved)
	return moved
}

func (s *startOnceRun) as(session string, daemon bool, method, path string, body any) (int, []byte) {
	t := s.t
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	token := sharedScratchBroker().mint(session, s.r.cfg.Project, daemon, keyThumbprint(t, key))
	client := &http.Client{Timeout: 10 * time.Second, Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	return dispatchAnswerWithClient(t, client, s.r.dispatch.base, method, path, body, func(request *http.Request) {
		request.Header.Set("Authorization", "DPoP "+token)
	})
}

func (s *startOnceRun) publishController() {
	s.t.Helper()
	controller := s.controller
	binding, err := s.client.PutProjectController(s.t.Context(), s.r.cfg.Project, dispatch.ProjectControllerPublication{StatusSession: &controller, Revision: 1})
	if err != nil || binding.StatusSession == nil || *binding.StatusSession != controller {
		s.t.Fatalf("bind %s as the controller of %s: %+v, %v", controller, s.r.cfg.Project, binding, err)
	}
}

func (s *startOnceRun) awaitArchitectOf(key, session string) {
	s.t.Helper()
	var last []dispatch.RoleHolder
	if !testwait.Holds(startOnceWait, 100*time.Millisecond, func() bool {
		var set struct {
			Holders []dispatch.RoleHolder `json:"holders"`
		}
		if s.r.personRead("/api/v2/issues/"+key+"/role-holder-session-set", &set) != nil {
			return false
		}
		last = set.Holders
		return slices.ContainsFunc(set.Holders, func(h dispatch.RoleHolder) bool {
			return h.Role == string(claim.RoleArchitect) && h.Session == session
		})
	}) {
		s.t.Fatalf("Dispatch names %+v on %s, want the daemon's architect %s", last, key, session)
	}
}

func (s *startOnceRun) bindToRoot(child string) {
	s.t.Helper()
	r := s.r
	plan := r.document("plan.md", fmt.Sprintf(":::plan_task{#delegate role=\"implementer\" issue=\"dispatch://%s\"}\nChart the channel in the child.\n:::\n", child))
	if status, body := r.registerPlan(plan, 1); status != http.StatusOK {
		s.t.Fatalf("register the plan of %s that binds %s = %d %s, want 200", r.key, child, status, body)
	}
	approveTypedPlan(r)
	testwait.WithinPolling(s.t, startOnceWait, 100*time.Millisecond, "the root's selected plan binding "+child, func() bool {
		view := readTypedPlan(s.t, s.client, r.key)
		return view.Plan != nil && slices.ContainsFunc(view.Plan.Tasks, func(task dispatch.WorkflowTask) bool { return task.ChildIssue == child })
	})
}

func (s *startOnceRun) events(key string) []scratchEvent {
	s.t.Helper()
	var events []scratchEvent
	if err := s.r.personRead("/api/v1/issues/"+key+"/events", &events); err != nil {
		s.t.Fatalf("read the events of %s: %v", key, err)
	}
	return events
}

func (s *startOnceRun) issue(key string) scratchIssue {
	s.t.Helper()
	var read scratchIssue
	if err := s.r.personRead("/api/v1/issues/"+key, &read); err != nil {
		s.t.Fatalf("read %s: %v", key, err)
	}
	return read
}

func (s *startOnceRun) controllerPlacesInBacklog(child string) {
	s.t.Helper()
	status, answer := s.as(s.controller, false, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"status": "backlog"})
	events := s.events(child)
	last := events[len(events)-1]
	if status != http.StatusOK || s.issue(child).Status != "backlog" || last.status() != "backlog" || last.Actor.ID != s.controller {
		s.t.Fatalf("the controller's backlog of %s = %d %s, and its last event %+v, want backlog written by %s", child, status, answerNote(answer), last, s.controller)
	}
}

func (s *startOnceRun) takenTodo(child string) {
	s.t.Helper()
	status, answer := s.as(s.architect.session, false, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"status": "todo"})
	if status != http.StatusOK || s.issue(child).Status != "todo" {
		s.t.Fatalf("the root's architect's todo of %s = %d %s, want it taken", child, status, answerNote(answer))
	}
}

func (s *startOnceRun) repeatedTodo(child string) {
	s.t.Helper()
	before, events := s.issue(child), s.events(child)
	status, answer := s.as(s.architect.session, false, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"status": "todo"})
	after := s.issue(child)
	if status != http.StatusOK || after.Status != "todo" || after.LastSeq != before.LastSeq || len(s.events(child)) != len(events) {
		s.t.Fatalf("the root's architect's repeated todo of %s = %d %s and moved it from %d to %d, want it taken with nothing written", child, status, answerNote(answer), before.LastSeq, after.LastSeq)
	}
}

func (s *startOnceRun) refusedTodo(who, child, session string, causes ...string) {
	s.t.Helper()
	before, events := s.issue(child), s.events(child)
	status, answer := s.as(session, false, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"status": "todo"})
	after := s.issue(child)
	named := !slices.ContainsFunc(causes, func(cause string) bool { return !strings.Contains(string(answer), cause) })
	if status != http.StatusForbidden || refusalCode(answer) != "STATUS_WRITE_NOT_PERMITTED" || !named {
		s.t.Fatalf("%s's todo of %s in %s = %d %s, want 403 STATUS_WRITE_NOT_PERMITTED naming %q", who, child, before.Status, status, answerNote(answer), causes)
	}
	if after.Status != before.Status || after.LastSeq != before.LastSeq || len(s.events(child)) != len(events) {
		s.t.Fatalf("%s's refused todo moved %s from %s at %d to %s at %d", who, child, before.Status, before.LastSeq, after.Status, after.LastSeq)
	}
}

func (s *startOnceRun) requireHeld(child, blocker string) {
	s.t.Helper()
	view := readTypedPlan(s.t, s.client, child)
	if view.Status != "todo" || !view.Labeled || view.Admission.Eligible || !reflect.DeepEqual(view.Admission.BlockedBy, []string{blocker}) {
		s.t.Fatalf("%s reads status %s, labeled %t and admission %+v, want it todo and held on the open blocker %s", child, view.Status, view.Labeled, view.Admission, blocker)
	}
	if moved := slices.ContainsFunc(s.events(child), func(e scratchEvent) bool { return e.status() == "in_progress" }); moved {
		s.t.Fatalf("%s moved to in_progress while it waits on %s: %+v", child, blocker, s.events(child))
	}
}

func (s *startOnceRun) requireCheckedAdmissionRefused(child string) {
	s.t.Helper()
	read := s.issue(child)
	status, answer := s.as(dispatch.DaemonSession(s.r.cfg.Project), true, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{
		"status": "in_progress", "expected_sequence": read.LastSeq, "check_admission": true,
		"actor": map[string]string{"kind": "session", "id": dispatch.DaemonSession(s.r.cfg.Project)},
	})
	if status != http.StatusConflict || refusalCode(answer) != "ISSUE_CHANGED" || !strings.Contains(string(answer), "no longer qualifies for admission") {
		s.t.Fatalf("the daemon's checked admission of %s while it waits = %d %s, want 409 ISSUE_CHANGED naming the admission check", child, status, answerNote(answer))
	}
	if after := s.issue(child); after.Status != "todo" || after.LastSeq != read.LastSeq {
		s.t.Fatalf("the refused checked admission moved %s to %s at %d", child, after.Status, after.LastSeq)
	}
}

func (s *startOnceRun) awaitStart(arm *startOnceArm) {
	s.t.Helper()
	r := s.r
	testwait.WithinPolling(s.t, startOnceWait, 50*time.Millisecond, "the launch of "+string(arm.token), func() bool {
		return len(launchesOf(r.rt, arm.token)) > 0
	})
	arm.worker = r.workerOf(arm.child, claim.RoleArchitect)
	launches := launchesOf(r.rt, arm.token)
	arm.launch = launches[0]
	var admissions []scratchEvent
	for _, e := range s.events(arm.child) {
		if e.status() == "in_progress" {
			admissions = append(admissions, e)
		}
	}
	if len(launches) != 1 || launches[0].Method != "Spawn" || len(admissions) != 1 || admissions[0].Actor.ID != dispatch.DaemonSession(r.cfg.Project) {
		s.t.Fatalf("the %s child %s was launched %+v and admitted %+v, want one spawn after one admission by the daemon", arm.name, arm.child, startOnceCalls(launches), admissions)
	}
	arm.admission = admissions[0]
	if got := r.d.state().Issues[arm.child]; got.Tree != r.key || got.Status != "in_progress" {
		s.t.Fatalf("the started %s child %s stands in tree %s at %s, want tree %s at in_progress", arm.name, arm.child, got.Tree, got.Status, r.key)
	}
	s.t.Logf("the %s child %s: admission event %d, launch %s generation %d, session %s", arm.name, arm.child, arm.admission.ID, arm.launch.Method, arm.launch.Spec.Generation, arm.worker.session)
}

func (s *startOnceRun) requireRootUnchanged(before api.Issue) {
	s.t.Helper()
	r := s.r
	got := r.d.state().Issues[r.key]
	if got.Phase != before.Phase || got.Generation != before.Generation || got.Status != before.Status || got.Tree != before.Tree {
		s.t.Fatalf("the root %s stands %s at generation %d, %s, want it as it stood: %s at generation %d, %s", r.key, got.Phase, got.Generation, got.Status,
			before.Phase, before.Generation, before.Status)
	}
	if read := s.issue(r.key); read.Status != "in_progress" {
		s.t.Fatalf("the root %s reads %s in Dispatch, want in_progress", r.key, read.Status)
	}
}

func (s *startOnceRun) requireLaunches(when string, window time.Duration, want int, children ...string) {
	s.t.Helper()
	r := s.r
	launched := func() []fake.Call {
		var calls []fake.Call
		for _, child := range children {
			calls = append(calls, launchesOf(r.rt, r.tokenOf(child, claim.RoleArchitect))...)
		}
		return calls
	}
	if len(launched()) != want || testwait.Holds(window, 50*time.Millisecond, func() bool { return len(launched()) != want }) {
		s.t.Fatalf("the daemon holds %d launches of the children's architects %s, want %d: %s", len(launched()), when, want, startOnceCalls(launched()))
	}
}

func (s *startOnceRun) requireStartedOnce(arm *startOnceArm) {
	s.t.Helper()
	if launches := launchesOf(s.r.rt, arm.token); len(launches) != 1 || launches[0].Spec.BootToken != arm.launch.Spec.BootToken {
		s.t.Fatalf("starts for the %s child %s = %s, want its one first %s", arm.name, arm.child, startOnceCalls(launches), arm.launch.Method)
	}
	if starts := s.queuedStarts(arm.child); len(starts) != 1 || starts[0].Generation != arm.launch.Spec.Generation {
		generations := make([]uint64, len(starts))
		for i, start := range starts {
			generations[i] = start.Generation
		}
		s.t.Fatalf("the daemon queued %d starts of the %s child %s's architect, at generations %v, want the one start of generation %d",
			len(starts), arm.name, arm.child, generations, arm.launch.Spec.Generation)
	}
	var admissions []scratchEvent
	for _, e := range s.events(arm.child) {
		if e.status() == "in_progress" {
			admissions = append(admissions, e)
		}
	}
	if len(admissions) != 1 || admissions[0].ID != arm.admission.ID {
		s.t.Fatalf("the %s child %s holds admissions %+v, want the one grant %d", arm.name, arm.child, admissions, arm.admission.ID)
	}
}

func (s *startOnceRun) queuedStarts(child string) []record.SuperviseRequest {
	s.t.Helper()
	rows, err := s.r.st.Pool().Query(s.t.Context(), `select payload from outbox_written
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = 'architect' order by id`, child)
	if err != nil {
		s.t.Fatalf("read the architect starts queued for %s: %v", child, err)
	}
	starts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.SuperviseRequest, error) {
		var payload []byte
		if err := row.Scan(&payload); err != nil {
			return record.SuperviseRequest{}, err
		}
		data, err := record.DecodeOutboxPayload(record.OutboxRow{Issue: child, Kind: record.OutboxKindSupervise, Payload: payload})
		if err != nil {
			return record.SuperviseRequest{}, err
		}
		return data.(record.SuperviseRequest), nil
	})
	if err != nil {
		s.t.Fatalf("decode the architect starts queued for %s: %v", child, err)
	}
	return starts
}

func (s *startOnceRun) requireSameWorker(arm *startOnceArm) {
	s.t.Helper()
	held := s.r.d.claim(arm.token)
	if held.Generation != arm.launch.Spec.Generation || held.Session != arm.worker.session {
		s.t.Fatalf("the %s child's architect %s holds generation %d and session %s, want generation %d and session %s", arm.name, arm.token,
			held.Generation, held.Session, arm.launch.Spec.Generation, arm.worker.session)
	}
	if got := s.issue(arm.child); got.Status != "in_progress" {
		s.t.Fatalf("the %s child %s reads %s after the restart, want in_progress", arm.name, arm.child, got.Status)
	}
}

func (s *startOnceRun) parked(arm *startOnceArm) {
	s.t.Helper()
	status, answer := s.as(s.architect.session, false, http.MethodPatch, "/api/v2/issues/"+arm.child, map[string]any{"status": "backlog"})
	if status != http.StatusOK || s.issue(arm.child).Status != "backlog" {
		s.t.Fatalf("the root's architect's backlog of its working child %s = %d %s, want it taken", arm.child, status, answerNote(answer))
	}
	testwait.WithinPolling(s.t, startOnceWait, 100*time.Millisecond, "the end of "+string(arm.token)+" on its park", func() bool {
		stops, releases := processEnds(s.r.rt, arm.token)
		return stops+releases > 0
	})
}

func (s *startOnceRun) refusedPark(arm *startOnceArm) {
	s.t.Helper()
	before, events := s.issue(arm.child), s.events(arm.child)
	status, answer := s.as(s.unrelated, false, http.MethodPatch, "/api/v2/issues/"+arm.child, map[string]any{"status": "backlog"})
	if status != http.StatusForbidden || refusalCode(answer) != "STATUS_WRITE_NOT_PERMITTED" {
		s.t.Fatalf("another tree's architect's backlog of the working child %s = %d %s, want 403 STATUS_WRITE_NOT_PERMITTED", arm.child, status, answerNote(answer))
	}
	if after := s.issue(arm.child); after.Status != before.Status || after.LastSeq != before.LastSeq || len(s.events(arm.child)) != len(events) {
		s.t.Fatalf("the refused backlog moved %s from %s to %s", arm.child, before.Status, after.Status)
	}
	if stops, releases := processEnds(s.r.rt, arm.token); stops+releases != 0 {
		s.t.Fatalf("the refused backlog of %s ended its architect: %d stops, %d releases", arm.child, stops, releases)
	}
}

func (s *startOnceRun) retiredRoutes(bound, unbound *startOnceArm) {
	s.t.Helper()
	r := s.r
	calls, commands := len(r.rt.Calls()), outboxWrites(s.t, r.st.Pool(), bound.child, record.OutboxKindSupervise)
	keys := []string{r.key, bound.child, unbound.child}
	before := map[string]scratchIssue{}
	for _, key := range keys {
		before[key] = s.issue(key)
	}
	for _, retired := range []struct {
		path string
		body map[string]any
	}{
		{"/legion/v1/waves/release", map[string]any{"grantId": s.architect.grant(), "issues": []string{unbound.child}}},
		{"/legion/v1/children/park", map[string]any{"grantId": s.architect.grant(), "issue": bound.child}},
	} {
		status, body := r.d.request(http.MethodPost, retired.path, retired.body, false)
		var failure struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(body, &failure); status != http.StatusGone || err != nil || failure.Code != "ROUTE_REMOVED" {
			s.t.Fatalf("POST %s = %d %s, want 410 ROUTE_REMOVED", retired.path, status, body)
		}
	}
	for _, key := range keys {
		if after := s.issue(key); after.Status != before[key].Status || after.LastSeq != before[key].LastSeq {
			s.t.Fatalf("after the retired routes %s reads %s at %d, want %s at %d", key, after.Status, after.LastSeq, before[key].Status, before[key].LastSeq)
		}
	}
	if testwait.Holds(time.Second, 100*time.Millisecond, func() bool { return len(r.rt.Calls()) != calls }) {
		s.t.Fatalf("the retired routes moved the runtime: %s", startOnceCalls(r.rt.Calls()[calls:]))
	}
	if written := outboxWrites(s.t, r.st.Pool(), bound.child, record.OutboxKindSupervise); written != commands {
		s.t.Fatalf("the retired routes queued %d runtime commands for %s, want none", written-commands, bound.child)
	}
}

func startOnceCalls(calls []fake.Call) string {
	named := make([]string, len(calls))
	for i, call := range calls {
		named[i] = fmt.Sprintf("%s %s of %s at generation %d with boot token %s", call.Method, call.Spec.Role, call.Spec.Issue, call.Spec.Generation, call.Spec.BootToken)
	}
	return "[" + strings.Join(named, "; ") + "]"
}
