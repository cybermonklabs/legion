package daemon

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestProductionOutsideTaskUsesExecutingAdmission(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"source reconcile", "team lifecycle", "operator"} {
		t.Run(first, func(t *testing.T) { checkProductionOutsideTaskRelease(t, first, "build") })
	}
}

func TestOutsideTaskDeliveryStoresTheSourceGitHubRole(t *testing.T) {
	t.Parallel()
	checkProductionOutsideTaskRelease(t, "gitHub role", "build")
}

// On the tmux runtime, a held task delivery whose launch is bound to a pod workspace, or whose
// ready pane's worktree does not verify, is refused before it gets its GitHub role: the role would
// let the refused delivery be sent.
func TestOutsideTaskOnTmuxRefusesAPodWorkspaceBeforeItsGitHubRole(t *testing.T) {
	t.Parallel()
	checkProductionOutsideTaskRelease(t, gitHubRoleOnTmux+"pod", "build")
}

func TestOutsideTaskOnTmuxRefusesAnUnverifiedPaneBeforeItsGitHubRole(t *testing.T) {
	t.Parallel()
	checkProductionOutsideTaskRelease(t, gitHubRoleOnTmux+"worktree", "build")
}

// A held task delivery that a pass with no GitHub roles left without one gets its role on the next
// pass, which sends it to the ready session (SendMessage).
func TestAHeldTaskDeliveryWithNoGitHubRoleGetsItOnTheNextPass(t *testing.T) {
	t.Parallel()
	checkProductionOutsideTaskRelease(t, gitHubRoleAfterNone, "build")
}

// gitHubRoleAfterNone names a run of the gitHub role case whose first pass has no GitHub roles and
// whose second pass has them, on the same runtime.
const gitHubRoleAfterNone = "gitHub role after a pass with none"

// gitHubRoleOnTmux names a run of the gitHub role case whose last runSelectedTask sees the tmux
// runtime and the launch workspace after the prefix.
const gitHubRoleOnTmux = "gitHub role on a tmux "

// A held task delivery that a pass with no GitHub roles left without one gets its role in the next pass
// also where that pass takes the message over (adopt) as it attaches the live session and writes the same
// text again: AdoptQueuedTaskDelivery keeps a message whose text is unchanged as it is.
func TestAnAdoptedTaskDeliveryWithUnchangedTextGetsItsGitHubRole(t *testing.T) {
	t.Parallel()
	checkProductionOutsideTaskRelease(t, gitHubRoleAdopted, "build")
}

// gitHubRoleAdopted names a run of gitHubRoleAfterNone whose second pass finds no session recorded for the
// launch, so that it takes the held message over as it attaches the live session.
const gitHubRoleAdopted = "gitHub role adopted after a pass with none"

// The GitHub role of a task takes the type of its role from a read that the start makes without Cipher
// routing, where one holds it, so only a role that none holds asks deps.GitHubLeaseRole, which may read the
// repository's role file. An owner's task keeps the architect's lease, which main serves its session with. A
// role of a type that names no lease, such as a type that the deployment defines, takes
// supervise.NoGitHubRoleStep, so its message takes no role step and its worker keeps its owner route.
func TestATaskGitHubRoleTakesTheRoleTypeTheStartAlreadyHolds(t *testing.T) {
	t.Parallel()
	const read = "the lease of a read"
	var asked atomic.Int32
	var readsUnknown atomic.Bool
	deps := supervise.Deps{GitHubLeaseRole: func(_ context.Context, _ string, role claim.Role) (string, error) {
		asked.Add(1)
		if readsUnknown.Load() {
			return "", fmt.Errorf("the role %s has the type \"curation\", and %w", role, appauth.ErrUnknownRoleType)
		}
		return read, nil
	}}
	w := &workflowRuntime{outbox: &outbox{supervisor: &supervisor{deps: deps}}}
	snapshot := dispatch.WorkflowSnapshot{Issue: "LEGION-212"}
	implementation, testingType, review := string(stepplan.TypeImplementation), string(stepplan.TypeTesting), string(stepplan.TypeReview)
	started := supervise.Claim{SessionRun: supervise.SessionRun{Role: "fuzzer", RoleType: implementation}}
	curated := supervise.Claim{SessionRun: supervise.SessionRun{Role: "fuzzer", RoleType: "curation"}}
	otherRole := supervise.Claim{SessionRun: supervise.SessionRun{Role: "prober", RoleType: implementation}}
	architect := supervise.Claim{SessionRun: supervise.SessionRun{Role: claim.RoleArchitect}}
	servedTesting := claimRole{def: stepplan.RoleDef{Type: stepplan.TypeTesting}}
	process := runtime.Locator{Claim: "legion-legion-legion-212-fuzzer", Incarnation: "the source's process"}
	owner := supervise.Claim{Token: process.Claim, Session: "the source's session", Generation: 3, Locator: &process,
		SessionRun: supervise.SessionRun{Role: "fuzzer", RoleType: implementation}}
	owned := store.SavedTaskLaunch{Claim: owner.Token, Session: owner.Session, TeamRun: "the team's run",
		ProcessGeneration: owner.Generation, ProcessLocator: &process}
	for _, c := range []struct {
		name          string
		worker, task  claim.Role
		attemptType   string
		inlineType    string
		attests       []string
		reuseRoleType string
		served        claimRole
		session       supervise.Claim
		launch        store.SavedTaskLaunch
		teamRun       string
		outside, live bool
		readsUnknown  bool
		lease         string
		reads         int32
	}{
		{name: "the fit of the live session read this pass", reuseRoleType: implementation, lease: "implementer"},
		{name: "the role resolved for the agent's program", served: claimRole{def: stepplan.RoleDef{Type: stepplan.TypeImplementation}}, lease: "implementer"},
		{name: "the type that the live session's start recorded", session: started, live: true, lease: "implementer"},
		{name: "the live session's type over a newer program read", session: started, served: servedTesting, live: true, lease: "implementer"},
		{name: "a process that the step starts", session: started, lease: read, reads: 1},
		{name: "an outside task's session that owns no launch", session: started, outside: true, live: true, lease: read, reads: 1},
		{name: "an outside task's session that owns another team's launch", session: owner, launch: owned, teamRun: "another team's run", outside: true, live: true, lease: read, reads: 1},
		{name: "an outside attester whose session owns the exact launch", attemptType: review, attests: []string{"build"}, session: owner, launch: owned, teamRun: owned.TeamRun, outside: true, live: true, lease: "implementer"},
		{name: "an outside attester's owned session over a newer source read", attemptType: review, attests: []string{"build"}, session: owner, launch: owned, teamRun: owned.TeamRun, served: servedTesting, outside: true, live: true, lease: "implementer"},
		{name: "an outside task's source role that read resolved", session: started, served: servedTesting, outside: true, live: true, lease: "architect"},
		{name: "a session started for another role", session: otherRole, live: true, lease: read, reads: 1},
		{name: "an attesting producer, which Dispatch holds as review", attemptType: review, attests: []string{"build"}, session: started, live: true, lease: "implementer"},
		{name: "an attesting tester, which Dispatch holds as itself", attemptType: testingType, attests: []string{"build"}, session: started, live: true, lease: "architect"},
		{name: "an attesting task with no session type", attemptType: review, attests: []string{"build"}, lease: "architect"},
		{name: "an owner's task in the architect's session", worker: claim.RoleArchitect, session: architect, live: true, lease: "architect"},
		{name: "an owner's task whose type Dispatch holds", worker: claim.RoleArchitect, attemptType: implementation, session: architect, live: true, lease: "architect"},
		{name: "an owner's task with an inline implementation prompt", worker: claim.RoleArchitect, inlineType: implementation, session: architect, live: true, lease: "architect"},
		{name: "an owner's task whose role is Legion's implementer", worker: claim.RoleArchitect, task: claim.RoleImplementer, session: architect, live: true, lease: "architect"},
		{name: "an inline role of a type that the deployment defines", inlineType: "curation", lease: supervise.NoGitHubRoleStep},
		{name: "a type that the deployment defines, which Dispatch holds", attemptType: "curation", lease: supervise.NoGitHubRoleStep},
		{name: "the deployment's type that the live session's start recorded", session: curated, live: true, lease: supervise.NoGitHubRoleStep},
		{name: "a read that gives a type that names no lease", session: started, readsUnknown: true, lease: supervise.NoGitHubRoleStep, reads: 1},
	} {
		asked.Store(0)
		readsUnknown.Store(c.readsUnknown)
		definition := dispatch.WorkflowTask{ID: "fuzz", Role: "fuzzer", Attests: c.attests}
		if c.inlineType != "" {
			definition.Type, definition.RolePrompt = c.inlineType, new("Fuzz the parser.")
		}
		attempt := dispatch.WorkflowAttempt{RoleType: c.attemptType, TeamRun: c.teamRun, Definition: definition}
		s := &taskStart{w: w, snapshot: snapshot, attempt: attempt, role: cmp.Or(c.worker, "fuzzer"), reuseRoleType: c.reuseRoleType,
			served: c.served, c: c.session, launch: c.launch, outside: c.outside}
		lease, err := s.taskGitHubLease(t.Context(), cmp.Or(c.task, "fuzzer"), c.live)
		if err != nil || lease != c.lease || asked.Load() != c.reads {
			t.Errorf("%s: lease %q, error %v, after %d asks of deps.GitHubLeaseRole; want %q after %d", c.name, lease, err, asked.Load(), c.lease, c.reads)
		}
	}
}

type outsideTaskCheckout struct{}

func (outsideTaskCheckout) SpawnSpec(ctx context.Context, _ supervise.Claim) (runtime.SpawnSpec, error) {
	task, ok := taskLaunchFrom(ctx)
	if !ok {
		return runtime.SpawnSpec{}, errors.New("the outside worker needs a task placement")
	}
	repo, err := ghrepo.Parse("task placement repository", task.Placement.Repository)
	return runtime.SpawnSpec{Repository: repo}, err
}

func TestFoldedSourceKeepsItsOutsideWorkerUntilTheTeamStops(t *testing.T) {
	t.Parallel()
	checkProductionOutsideTaskRelease(t, "folded source", "build")
}

func TestOutsideTaskTransferKeepsLaunchAndRelease(t *testing.T) {
	t.Parallel()
	checkProductionOutsideTaskRelease(t, "team lifecycle", "generate-client")
}

func TestOutsideRepairWaitsForPredecessorOnAnotherClaim(t *testing.T) {
	for _, kind := range []string{"repair", "released", "person released same claim", "person released same claim with receipt", "old producer", "missing local launch", "session save interrupted", "result without scope end", "unknown result without scope end", "worker exit with live task child", "legacy local end", "legacy local end on same claim"} {
		t.Run(kind, func(t *testing.T) { checkOutsideReplacementPredecessor(t, kind) })
	}
}

func checkOutsideReplacementPredecessor(t *testing.T, kind string) {
	t.Helper()
	t.Parallel()
	ctx := t.Context()
	st, take := newOutsideBeforeReservation(t)
	rig := newIssueRig(t)
	rig.sup.store, rig.sup.deps.Store = st, st
	source := outsideBeforeReservationSnapshot(take, true)
	source.Repository = new("example/project")
	slot, first := source.Tasks[0], source.Attempts[0]
	const repair = "573d12f7-38bb-40f0-8485-242e6636f47a"
	personReleased := kind == "person released same claim" || kind == "person released same claim with receipt"
	released := kind == "released" || personReleased
	sameClaim := kind == "legacy local end on same claim" || personReleased
	processStarts := func() int { return len(rig.rt.CallsOf("Spawn")) + len(rig.rt.CallsOf("Resume")) }
	ordinaryExit := kind == "worker exit with live task child" || sameClaim
	if ordinaryExit {
		rig.sup.deps.TaskClaim, rig.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	}
	var published atomic.Pointer[report.LaunchExecution]
	var provedAt time.Time
	now := time.Now().UTC().Truncate(time.Microsecond)
	var endProved bool
	var stopCalls int
	var stopped runtime.Locator
	var stoppedGeneration uint64
	refused := errors.New("the predecessor is still running")
	scope := &outsideScopeFixture{Runtime: rig.rt, prove: func(_ context.Context, loc runtime.Locator, generation uint64) error {
		stopCalls++
		stopped, stoppedGeneration = loc, generation
		if !endProved {
			return refused
		}
		now = now.Add(time.Second)
		provedAt = now
		return nil
	}}
	rig.sup.deps.Runtime = scope
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/v2/openapi" {
			writeOutsideTaskTestJSON(t, w, json.RawMessage(`{"paths":{"/api/v2/issues/{key}/runs/{run}/reports":{"put":{}}}}`))
			return
		}
		if r.Method == http.MethodPut && r.URL.Path == "/api/v2/issues/"+source.Issue+"/runs/"+first.ID+"/launches/1/execution" {
			var execution report.LaunchExecution
			if err := json.NewDecoder(r.Body).Decode(&execution); err != nil || execution.TeamRun != take.TeamRun ||
				execution.BindingID == "" || execution.EndedAt == nil || execution.ExecutionModel != nil {
				t.Errorf("wrong execution observation: %+v, %v", execution, err)
				w.WriteHeader(http.StatusConflict)
				return
			}
			published.Store(&execution)
			writeOutsideTaskTestJSON(t, w, struct{}{})
			return
		}
		if r.Method != http.MethodPut || (r.URL.Path != "/api/v2/issues/"+source.Issue+"/runs/"+first.ID+"/launches/1" &&
			r.URL.Path != "/api/v2/issues/"+source.Issue+"/runs/"+repair+"/launches/1") {
			t.Errorf("unexpected Dispatch request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		var request report.Binding
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.TeamRun != take.TeamRun ||
			request.BindingID == "" || request.Repository != *source.Repository {
			t.Errorf("wrong launch binding: %+v, %v", request, err)
			w.WriteHeader(http.StatusConflict)
			return
		}
		// Dispatch names the durable report route back when the confirmation asked for it.
		writeOutsideTaskTestJSON(t, w, report.Confirmation{Placement: &report.Placement{
			Repository: *source.Repository, Workspace: "issue", PlaceKey: source.Issue,
		}, ReportWriteRoute: report.DurableWriteRoute})
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	work := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION",
		projectID: rig.project, outbox: &outbox{supervisor: rig.sup}, log: quietLogger(), now: func() time.Time { return now }}
	if err := work.runSelectedTask(ctx, client, source, slot, first); err != nil {
		t.Fatal(err)
	}
	initial, found, err := st.LatestTaskLaunch(ctx, source.Issue, slot.Key, first.ID)
	if err != nil || !found || initial.ProcessLocator == nil || initial.ProcessGeneration == 0 || processStarts() != 1 {
		t.Fatalf("the original task did not start: launch %+v, found %t, error %v", initial, found, err)
	}
	if !released && kind != "missing local launch" {
		checkProofAtStart := func(ctx context.Context) error {
			prior, err := st.ReadTaskLaunch(ctx, initial.TaskLaunch, initial.TeamRun)
			if err != nil || prior.BindingID != initial.BindingID || prior.ScopeEnd == nil || !prior.ScopeEnd.At.Equal(provedAt) {
				return fmt.Errorf("replacement reached the runtime without the exact committed scope end: %+v, %v", prior.ScopeEnd, err)
			}
			return nil
		}
		rig.rt.OnSpawn, rig.rt.OnResume = checkProofAtStart, checkProofAtStart
	}
	var live func(string)
	var stop func()
	if ordinaryExit {
		live, stop = outsideTaskLiveChild(t)
		live("before-worker-exit")
		m, unpin, found, err := rig.sup.MachineOf(ctx, initial.Claim)
		if err != nil || !found {
			t.Fatalf("read the exact original claim: found %t, err %v", found, err)
		}
		defer unpin()
		const session = "ordinary-outside-worker"
		rig.conns.Register(initial.Claim, fake.NewConn())
		for _, ev := range []supervise.Event{
			supervise.RequestRegister{Claim: initial.Claim, Generation: initial.ProcessGeneration, Session: session,
				SessionFile: "/sessions/" + session + ".jsonl", PluginContract: api.DaemonAPIVersion()},
			supervise.RequestReady{Claim: initial.Claim, Generation: initial.ProcessGeneration, Session: session},
		} {
			if err := m.Handle(ctx, ev); err != nil {
				t.Fatalf("register the original worker: %v", err)
			}
		}
		if err := st.RecordTaskSession(ctx, initial, session); err != nil {
			t.Fatal(err)
		}
		rig.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
		if err := m.StopTaskProcess(ctx, initial.ProcessGeneration); err != nil {
			t.Fatalf("observe the old worker gone through the ordinary stop path: %v", err)
		}
		worker, found, err := st.ReadClaim(ctx, initial.Claim)
		if err != nil || !found || worker.ProcessEndedAt().IsZero() || worker.ProcessEnded.Generation != initial.ProcessGeneration {
			t.Fatalf("the ordinary observation did not persist the original process end: found %t, generation %d, ended %s, err %v",
				found, worker.ProcessEnded.Generation, worker.ProcessEndedAt(), err)
		}
		sender := &outbox{pool: st.Pool(), records: record.NewStore(), dispatch: client, dispatchProject: "LEGION",
			project: rig.project, now: func() time.Time { return time.Now().Add(time.Hour) }, log: quietLogger()}
		if drained, _ := sender.drain(ctx, first.TeamIssue, []record.OutboxKind{taskExecutionKind}); !drained {
			t.Fatal("could not drain the existing execution publication lane")
		}
		live("after-ordinary-exit")
	}
	if err := st.RecordObservedTaskExit(ctx, initial, runtime.Observation{
		Locator: *initial.ProcessLocator, Kind: runtime.NotRecordedProcess, At: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	initial, err = st.ReadTaskLaunch(ctx, initial.TaskLaunch, initial.TeamRun)
	if err != nil || initial.EndedAt == nil || !ordinaryExit && initial.ExecutionEndedAt != nil {
		t.Fatalf("the predecessor must have a bookkeeping end without scope proof: %+v, %v", initial, err)
	}
	first.Current, first.Launches = false, []dispatch.WorkflowLaunch{{Number: 1, Retired: true}}
	if personReleased {
		first.Launches[0].BindingID = initial.BindingID
		first.Launches[0].ScopeEndedAt = &now
		if kind == "person released same claim with receipt" {
			grant := outsideTaskGrantOf(source.Issue, first)
			if err := st.RecordOutsideTaskRelease(ctx, grant, custodyTestRelease); err != nil {
				t.Fatal(err)
			}
		}
	}
	if ordinaryExit {
		first.Launches[0].Session = initial.Session
		if seen := published.Load(); seen != nil {
			if seen.BindingID != initial.BindingID || seen.TeamRun != initial.TeamRun {
				t.Fatalf("published end described another launch: %+v", seen)
			}
			first.Launches[0].EndedAt = seen.EndedAt
		}
	}
	legacyLocal := kind == "legacy local end" || sameClaim
	legacyEnd := now
	if legacyLocal {
		if _, err := st.Pool().Exec(ctx, `update task_agent_launches set execution_ended_at = $2 where binding_id = $1::uuid`,
			initial.BindingID, legacyEnd); err != nil {
			t.Fatal(err)
		}
	}
	switch kind {
	case "result without scope end":
		first.Launches[0].EndResult = "checkout_mismatch"
	case "unknown result without scope end":
		first.Launches[0].EndResult = "retained_result"
	case "missing local launch":
		if _, err := st.Pool().Exec(ctx, `delete from task_agent_launches where issue=$1 and attempt=$2`,
			source.Issue, first.ID); err != nil {
			t.Fatal(err)
		}
	case "session save interrupted":
		raw, err := json.Marshal(map[string]string{"session": "session-confirmed-before-crash", "binding_id": initial.BindingID})
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &first.Launches[0]); err != nil {
			t.Fatal(err)
		}
	}
	next := first
	next.ID, next.Previous, next.Current, next.Launches = repair, first.ID, true, nil
	// Decode a workflow snapshot from the producer at this boundary. An empty
	// value means that a verified Open ended custody; omission is not proof.
	switch kind {
	case "repair", "missing local launch", "session save interrupted", "result without scope end", "unknown result without scope end", "worker exit with live task child", "legacy local end", "legacy local end on same claim":
		raw, err := json.Marshal(map[string]string{"custody_previous": first.ID})
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &next); err != nil {
			t.Fatal(err)
		}
	case "released", "person released same claim", "person released same claim with receipt":
		if err := json.Unmarshal([]byte(`{"custody_previous":""}`), &next); err != nil {
			t.Fatal(err)
		}
	}
	if !sameClaim {
		next.Definition.Agent = "outside-repair"
	}
	source.Attempts = []dispatch.WorkflowAttempt{first, next}
	slot.Attempt = repair
	source.Tasks[0] = slot
	if kind == "missing local launch" {
		for range 2 {
			if err := work.runSelectedTask(ctx, client, source, slot, next); err == nil {
				t.Fatal("the Dispatch launch without a local row did not hold the replacement")
			}
			if starts := processStarts(); starts != 1 || stopCalls != 0 {
				t.Fatalf("a missing locator authorized stop or spawn: %d starts, %d stops", starts, stopCalls)
			}
		}
		now := time.Now().UTC()
		first.Launches[0].BindingID = initial.BindingID
		first.Launches[0].EndedAt = &now
		source.Attempts[0] = first
		if err := work.runSelectedTask(ctx, client, source, slot, next); err == nil || processStarts() != 1 || stopCalls != 0 {
			t.Fatalf("an old Dispatch execution timestamp without scope proof released the predecessor: %v", err)
		}
		first.Launches[0].BindingID = ""
		first.Launches[0].ScopeEndedAt = &now
		source.Attempts[0] = first
		if err := work.runSelectedTask(ctx, client, source, slot, next); err == nil || processStarts() != 1 || stopCalls != 0 {
			t.Fatalf("a Dispatch scope end without the exact binding released the predecessor: %v", err)
		}
		first.Launches[0].BindingID = initial.BindingID
		source.Attempts[0] = first
		if err := work.runSelectedTask(ctx, client, source, slot, next); err != nil {
			t.Fatal(err)
		}
		if starts := processStarts(); starts != 2 || stopCalls != 0 {
			t.Fatalf("exact Dispatch end did not permit one replacement: %d starts, %d stops", starts, stopCalls)
		}
		return
	}
	if !released {
		err := work.runSelectedTask(ctx, client, source, slot, next)
		if ordinaryExit {
			live("after-replacement-check")
			if seen := published.Load(); seen != nil || initial.ExecutionEndedAt != nil {
				t.Fatalf("ordinary worker exit published scope end with a live task child: wire %+v, stored %v, starts %d",
					seen, initial.ExecutionEndedAt, processStarts())
			}
			stop()
		}
		if starts := processStarts(); starts != 1 {
			t.Fatalf("repair started before the original task scope was proven stopped: got %d launches", starts)
		}
		if !errors.Is(err, refused) || stopCalls != 1 {
			t.Fatalf("unproven scope did not request an exact stop and retry: %d stops, error %v", stopCalls, err)
		}
		endProved = true
	}
	if personReleased {
		stop()
	}
	for range 2 {
		if err := work.runSelectedTask(ctx, client, source, slot, next); err != nil {
			t.Fatal(err)
		}
	}
	continued, found, err := st.LatestTaskLaunch(ctx, source.Issue, slot.Key, repair)
	if err != nil || !found || continued.ProcessLocator == nil || (continued.Claim == initial.Claim) != sameClaim ||
		continued.TeamRun != initial.TeamRun || processStarts() != 2 {
		t.Fatalf("replacement did not start once after the exact end: %+v, found %t, %d starts, error %v",
			continued, found, processStarts(), err)
	}
	ended, err := st.ReadTaskLaunch(ctx, initial.TaskLaunch, initial.TeamRun)
	if err != nil {
		t.Fatal(err)
	}
	if released {
		if stopCalls != 0 || ended.ScopeEnd != nil || !legacyLocal && ended.ExecutionEndedAt != nil {
			t.Fatalf("a fresh take after verified Open must not stop or rewrite the retired grant: %d stop calls, end %v, scope %+v",
				stopCalls, ended.ExecutionEndedAt, ended.ScopeEnd)
		}
	} else if stopCalls != 2 || !reflect.DeepEqual(stopped, *initial.ProcessLocator) ||
		stoppedGeneration != initial.ProcessGeneration || ended.ExecutionEndedAt == nil {
		t.Fatalf("the gate must prove and record the original scope's exact end: %d stops, locator %+v, generation %d, end %v",
			stopCalls, stopped, stoppedGeneration, ended.ExecutionEndedAt)
	}
	if !released && (ended.ScopeEnd == nil || !ended.ScopeEnd.At.Equal(provedAt)) {
		t.Fatalf("scope end was recorded as %+v, but proof arrived at %s", ended.ScopeEnd, provedAt)
	}
	if legacyLocal && (ended.ExecutionEndedAt == nil || !ended.ExecutionEndedAt.Equal(legacyEnd)) {
		t.Fatalf("re-proving scope end replaced the older execution timestamp: %+v", ended)
	}
}

func outsideTaskLiveChild(t *testing.T) (func(string), func()) {
	t.Helper()
	child := exec.CommandContext(t.Context(), "/bin/cat")
	input, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	})
	reader := bufio.NewReader(output)
	live := func(mark string) {
		t.Helper()
		if _, err := fmt.Fprintln(input, mark); err != nil {
			t.Fatal(err)
		}
		seen, err := reader.ReadString('\n')
		if err != nil || seen != mark+"\n" {
			t.Fatalf("task child %d did not respond to %q: %q, %v", child.Process.Pid, mark, seen, err)
		}
	}
	stop := func() {
		t.Helper()
		if err := input.Close(); err != nil {
			t.Fatal(err)
		}
		err := child.Wait()
		stopped = true
		if err != nil || !child.ProcessState.Success() {
			t.Fatalf("task child did not end: %v", err)
		}
	}
	return live, stop
}

func checkProductionOutsideTaskRelease(t *testing.T, firstActor, slotID string) {
	t.Helper()
	const teamIssue = "LEGION-209"
	const sourceIssue = "LEGION-210"
	const attemptID = "5a78e32f-ff9c-40b2-a9df-3ab4b0dc6dda"
	const otherIssue = "LEGION-211"
	const otherRun = "747d3ac3-cdf4-45b2-900b-6d8eb572b011"
	const otherAttempt = "ed4a66b4-e1da-4e2e-8283-39286058693f"
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	rig := newIssueRig(t)
	rig.sup.store, rig.sup.deps.Store = st, st
	if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, teamIssue); err != nil {
		t.Fatal(err)
	}
	team, err := st.ReserveTaskTake(ctx, teamIssue, "@plan", 1)
	if err != nil {
		t.Fatal(err)
	}
	teamJSON := fmt.Sprintf(`{"issue":"LEGION-209","project":"LEGION","open":true,"labeled":true,"status":"in_progress",
		"plan_task":{"id":"@plan","key":"@plan","attempt":"plan-attempt","team_run":%[1]q},
		"attempts":[{"id":"plan-attempt","task":"@plan","task_key":"@plan","team_project":"LEGION","team_issue":"LEGION-209","team_run":%[1]q,"current":true}]}`, team.TeamRun)
	sourceJSON := fmt.Sprintf(`{"issue":"LEGION-210","project":"LEGION","open":true,"status":"backlog","approval":{"required":true,"approved":false},
		"repository":"example/project","plan":{"tasks":[{"id":%[3]q,"role":"generator","type":"implementation","role_prompt":"Build the generated client."}]},
		"tasks":[{"id":%[3]q,"key":"build","role":"generator","attempt":%[2]q,"team_run":%[1]q,"readiness_revision":7,"launch_ready":true}],
		"attempts":[{"id":%[2]q,"task":"build","task_key":"build","team_project":"LEGION","team_issue":"LEGION-209","team_run":%[1]q,"current":true,"definition":{"id":"build","role":"generator","type":"implementation","role_prompt":"Build the generated client."}}]}`, team.TeamRun, attemptID, slotID)
	var source dispatch.WorkflowSnapshot
	if err := json.Unmarshal([]byte(sourceJSON), &source); err != nil {
		t.Fatal(err)
	}
	var confirmed, closed, opened atomic.Int32
	var teamStopped, sourceFolded atomic.Bool
	endedAt := time.Now()
	var releaseID atomic.Pointer[string]
	var executionEnd atomic.Pointer[time.Time]
	suspension := record.IssueSuspend{Tree: teamIssue, Generation: 1, TreeGeneration: 1}
	row, err := record.NewOutboxRow(teamIssue, suspension, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		row.ID, err = record.NewStore().EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	apps := roleApps(func(_ context.Context, issue string, name claim.Role) (record.PlanRole, bool, error) {
		if issue == teamIssue && name == "generator" {
			return record.PlanRole{Role: string(name), Type: stepplan.TypeTesting}, true, nil
		}
		return record.PlanRole{}, false, nil
	})
	if strings.HasPrefix(firstActor, "gitHub role") {
		rig.sup.deps.GitHubLeaseRole = apps.LeaseRole
		rig.sup.deps.Specs = outsideTaskCheckout{}
	}
	scope := &outsideScopeFixture{Runtime: rig.rt, onSpawn: func(ctx context.Context, spec runtime.SpawnSpec) {
		if strings.HasPrefix(firstActor, "gitHub role") {
			rig.rt.ScriptSpawn(fake.SpawnResult{Locator: runtime.Locator{
				Runtime: runtime.RuntimeTmux, Claim: spec.Claim, Incarnation: "31001:900001",
				Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}, GitHubEnrollmentThumbprint: "fixture-role-key",
			}})
		}
		if app, err := apps.Of(ctx, spec.Issue, spec.Role); err != nil || app != appauth.Implement {
			t.Errorf("outside implementation worker received App %q, error %v", app, err)
		}
		if app, err := apps.Of(t.Context(), spec.Issue, spec.Role); err != nil || app != appauth.Review {
			t.Errorf("the team's own testing worker received App %q, error %v", app, err)
		}
		if _, err := apps.Of(ctx, "LEGION-211", spec.Role); !errors.Is(err, appauth.ErrRoleNotDefined) {
			t.Errorf("an unrelated worker received outside-role authority: %v", err)
		}
	}}
	rig.sup.deps.Runtime = scope
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/openapi":
			writeOutsideTaskTestJSON(t, w, json.RawMessage(`{"paths":{"/api/v2/issues/{key}/runs/{run}/reports":{"put":{}}}}`))
		case "GET /api/v2/issues/LEGION-209/workflow":
			body := teamJSON
			if teamStopped.Load() {
				body = strings.ReplaceAll(body, `"status":"in_progress"`, `"status":"backlog"`)
			}
			_, _ = fmt.Fprint(w, body)
		case "GET /api/v2/issues/LEGION-210/workflow":
			current := source
			current.Tasks = append([]dispatch.WorkflowTaskSlot{}, source.Tasks...)
			if sourceFolded.Load() {
				current.Open, current.Status = false, record.DoneStatus
				current.Tasks[0].LaunchReady, current.Tasks[0].ReleaseRequired = false, true
			}
			if opened.Load() != 0 {
				current.Tasks[0].Attempt, current.Tasks[0].TeamRun = "", ""
				current.Tasks[0].Ready, current.Tasks[0].LaunchReady = true, false
				current.Attempts = nil
			} else if id := releaseID.Load(); id != nil {
				current.Tasks[0].ClosedAt, current.Tasks[0].ReleaseID = &endedAt, *id
			}
			writeOutsideTaskTestJSON(t, w, current)
		case "PUT /api/v2/issues/LEGION-210/runs/" + attemptID + "/launches/1":
			if r.URL.RawQuery != "report_write_route=reports" {
				t.Errorf("outside launch confirmation did not request the durable report binding: %s", r.URL)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var binding report.Binding
			if err := json.NewDecoder(r.Body).Decode(&binding); err != nil || binding.TeamRun != team.TeamRun || binding.ReadinessRevision != 7 || binding.BindingID == "" {
				t.Errorf("confirmation = %+v, %v", binding, err)
				w.WriteHeader(http.StatusConflict)
				return
			}
			confirmed.Add(1)
			writeOutsideTaskTestJSON(t, w, report.Confirmation{
				Placement:        &report.Placement{Repository: "example/project", Workspace: "issue", PlaceKey: sourceIssue},
				ReportWriteRoute: "reports",
			})
		case "POST /api/v2/issues/LEGION-210/tasks/build/release/close":
			var request dispatch.TaskReleaseClose
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.TeamRun != team.TeamRun ||
				request.Attempt != attemptID || !teamStopped.Load() && !sourceFolded.Load() {
				t.Errorf("closed the wrong task custody: %+v, %v", request, err)
				w.WriteHeader(http.StatusConflict)
				return
			}
			closed.Add(1)
			id := request.ReleaseID
			if id == "" {
				id = custodyTestRelease
			}
			releaseID.CompareAndSwap(nil, &id)
			writeOutsideTaskTestJSON(t, w, dispatch.TaskRelease{Task: "build", ReleaseID: *releaseID.Load(), ClosedAt: &endedAt,
				Launches: []dispatch.TaskLaunchEnd{{Attempt: attemptID, Number: 1}}, ScopeEndCensus: true})
		case "PUT /api/v2/issues/LEGION-210/runs/" + attemptID + "/launches/1/execution":
			var execution report.LaunchExecution
			launch, found, readErr := st.LatestTaskLaunch(r.Context(), sourceIssue, "build", attemptID)
			if err := json.NewDecoder(r.Body).Decode(&execution); err != nil || closed.Load() == 0 ||
				readErr != nil || !found || launch.ScopeEnd == nil || execution.ExecutionModel != nil ||
				execution.TeamRun != team.TeamRun || execution.BindingID != launch.BindingID || execution.EndedAt != nil ||
				!reflect.DeepEqual(execution.ScopeEnd, launch.ScopeEnd) {
				t.Errorf("recorded the wrong execution end: %+v, decode %v, saved %+v, read %v", execution, err, launch, readErr)
				w.WriteHeader(http.StatusConflict)
				return
			}
			executionEnd.Store(&execution.ScopeEnd.At)
			writeOutsideTaskTestJSON(t, w, report.LaunchExecutionReceipt{ScopeEnd: execution.ScopeEnd})
		case "POST /api/v2/issues/LEGION-210/tasks/build/release/open":
			if sourceFolded.Load() {
				opened.Add(1)
				t.Error("the daemon tried to open the folded source's grant")
				w.WriteHeader(http.StatusConflict)
				return
			}
			var request dispatch.TaskReleaseOpen
			id := releaseID.Load()
			launch, found, readErr := st.LatestTaskLaunch(r.Context(), sourceIssue, "build", attemptID)
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.TeamRun != team.TeamRun || id == nil || request.ReleaseID != *id ||
				readErr != nil || !found || launch.EndedAt == nil || executionEnd.Load() == nil ||
				len(request.Ended) != 1 || request.Ended[0] != (dispatch.TaskLaunchEnd{Attempt: attemptID, Number: 1, BindingID: launch.BindingID}) {
				t.Errorf("opened with the wrong stop proof: %+v, %v", request, err)
				w.WriteHeader(http.StatusConflict)
				return
			}
			opened.Add(1)
			writeOutsideTaskTestJSON(t, w, dispatch.TaskRelease{Task: "build", ReleaseID: *id})
		case "POST /api/v2/issues/LEGION-210/tasks/build/take":
			var request dispatch.TaskTake
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil ||
				request.TeamIssue != otherIssue || request.TeamRun != otherRun || request.ReadinessRevision != 7 {
				t.Errorf("the second team's take = %+v, %v", request, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if opened.Load() == 0 {
				http.Error(w, "the task remains closed", http.StatusConflict)
				return
			}
			writeOutsideTaskTestJSON(t, w, dispatch.TaskGrant{Task: "build", TeamRun: otherRun, Attempt: otherAttempt})
		default:
			t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	work := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: rig.sup}, log: quietLogger()}
	for range 2 {
		if err := work.applyTaskSnapshot(ctx, source, client, nil); err != nil {
			t.Fatal(err)
		}
	}
	spawned := rig.rt.CallsOf("Spawn")
	if len(spawned) != 1 || confirmed.Load() < 2 {
		t.Fatalf("backlogged source: %d processes, %d confirmations, want one process confirmed before spawn", len(spawned), confirmed.Load())
	}
	if issue, _ := spawned[0].Spec.Claim.Issue(); issue != teamIssue {
		t.Fatalf("physical claim %s must belong to the executing team %s", spawned[0].Spec.Claim, teamIssue)
	}
	launch, found, err := st.LatestTaskLaunch(ctx, sourceIssue, "build", attemptID)
	if err != nil || !found || launch.TaskLaunch != (claim.TaskLaunch{Issue: sourceIssue, Task: "build", Attempt: attemptID, Launch: 1}) ||
		launch.ProcessGeneration == 0 || launch.ProcessLocator == nil {
		t.Fatalf("original launch = %+v, %t, %v", launch, found, err)
	}
	if strings.HasPrefix(firstActor, "gitHub role") {
		machine, ok := rig.sup.Machine(launch.Claim)
		if !ok {
			t.Fatal("the executing team's worker is not supervised")
		}
		conn := fake.NewConn()
		rig.conns.Register(launch.Claim, conn)
		const session = "outside-github-role-session"
		for _, event := range []supervise.Event{
			supervise.RequestRegister{Claim: launch.Claim, Generation: launch.ProcessGeneration,
				Session: session, SessionFile: "/sessions/outside.jsonl", PluginContract: api.DaemonAPIVersion()},
			supervise.RequestReady{Claim: launch.Claim, Generation: launch.ProcessGeneration, Session: session},
		} {
			if err := machine.Handle(ctx, event); err != nil {
				t.Fatalf("ready outside worker: %v", err)
			}
		}
		rig.conns.Remove(launch.Claim)
		source.Attempts[0].Launches = []dispatch.WorkflowLaunch{
			{Number: launch.Launch, Placement: &report.Placement{Repository: "example/project", Workspace: "issue", PlaceKey: sourceIssue}},
		}
		current := machine.View().Claim
		held, err := st.TaskClaimLaunches(ctx, launch.Claim)
		if err != nil {
			t.Fatal(err)
		}
		if current.State != supervise.StateReady || !current.Locator.HasGitHubRoleRoute() ||
			!taskSessionOwnsLaunch(current, launch, team.TeamRun) ||
			!taskSessionPlacementMatches(source, current.Tree, current, held, launch, source.Attempts[0], "example/project") {
			t.Fatalf("ready outside session lacks its routed launch placement: state %s, locator %+v, repository %v, session %q",
				current.State, current.Locator, current.WorkingRepository, current.Session)
		}
		adopts := firstActor == gitHubRoleAdopted
		if workspace, onTmux := strings.CutPrefix(firstActor, gitHubRoleOnTmux); onTmux || firstActor == gitHubRoleAfterNone || adopts {
			// A first pass with no GitHub roles holds the bound delivery with none, as a daemon
			// does before Cipher role sessions are on; the second pass may give it the role.
			leaseRole := rig.sup.deps.GitHubLeaseRole
			rig.sup.deps.GitHubLeaseRole = nil
			if err := work.runSelectedTask(ctx, client, source, source.Tasks[0], source.Attempts[0]); err != nil {
				t.Fatalf("hold the outside task's delivery with no GitHub role: %v", err)
			}
			machine.Wait()
			rig.sup.deps.GitHubLeaseRole = leaseRole
			before, found, err := st.ReadClaim(ctx, launch.Claim)
			if err != nil || !found || before.Pending == nil || before.Pending.ID != launch.BindingID || before.Pending.GitHubLeaseRole != "" {
				t.Fatalf("the held delivery %s is not waiting for its GitHub role: %+v, found %t, error %v", launch.BindingID, before.Pending, found, err)
			}
			if !onTmux {
				if adopts {
					// With the launch's session recorded, the next pass sends the held message
					// (SendMessage). With none recorded, it takes the message over as it attaches
					// the live session and records the session again.
					first, found, err := st.LatestTaskLaunch(ctx, sourceIssue, "build", attemptID)
					if err != nil || !found || first.Session != session {
						t.Fatalf("the first pass recorded the launch session %q, found %t, error %v; want %q", first.Session, found, err, session)
					}
					tag, err := st.Pool().Exec(ctx, `update task_agent_launches set session = '' where issue = $1 and attempt = $2::uuid and launch = $3`,
						sourceIssue, attemptID, launch.Launch)
					cleared, found, readErr := st.LatestTaskLaunch(ctx, sourceIssue, "build", attemptID)
					if err != nil || tag.RowsAffected() != 1 || readErr != nil || !found || cleared.Session != "" {
						t.Fatalf("clear the launch session: %d rows, error %v; the launch then holds session %q, found %t, error %v",
							tag.RowsAffected(), err, cleared.Session, found, readErr)
					}
				}
				if err := work.runSelectedTask(ctx, client, source, source.Tasks[0], source.Attempts[0]); err != nil {
					t.Fatalf("give the held delivery its GitHub role: %v", err)
				}
				machine.Wait()
				worker, found, err := st.ReadClaim(ctx, launch.Claim)
				if err != nil || !found || worker.Pending == nil || worker.Pending.ID != launch.BindingID ||
					worker.Pending.GitHubLeaseRole != "implementer" {
					t.Fatalf("the second pass left the held delivery %s with no GitHub role, which holds its send: %+v, found %t, error %v",
						launch.BindingID, worker.Pending, found, err)
				}
				if adopts {
					again, found, err := st.LatestTaskLaunch(ctx, sourceIssue, "build", attemptID)
					if err != nil || !found || again.Session != session || worker.Pending.Task != before.Pending.Task {
						t.Fatalf("the second pass did not attach the session and keep the held text: launch session %q, found %t, error %v; "+
							"text kept %t. Want session %q and the same text", again.Session, found, err, worker.Pending.Task == before.Pending.Task, session)
					}
				}
				return
			}
			source.Attempts[0].Launches[0].Placement.Workspace = workspace
			rig.conns.Register(launch.Claim, conn)
			rig.sup.deps.Runtime = &tmux.Runtime{}
			refused := work.runSelectedTask(ctx, client, source, source.Tasks[0], source.Attempts[0])
			machine.Wait()
			worker, found, err := st.ReadClaim(ctx, launch.Claim)
			if refused == nil || err != nil || !found || worker.Pending == nil || worker.Pending.ID != launch.BindingID ||
				worker.Pending.GitHubLeaseRole != "" || len(conn.Prompts()) != 0 {
				t.Fatalf("a %s launch on tmux: refusal %v; stored delivery %+v, found %t, error %v; %d prompts sent. The tmux refusal must come before the GitHub role, which would let the delivery go",
					workspace, refused, worker.Pending, found, err, len(conn.Prompts()))
			}
			t.Logf("a %s launch on tmux was refused before its GitHub role: %v", workspace, refused)
			return
		}
		if err := work.runSelectedTask(ctx, client, source, source.Tasks[0], source.Attempts[0]); err != nil {
			t.Fatalf("queue the confirmed outside task: %v", err)
		}
		machine.Wait()
		worker, found, err := st.ReadClaim(ctx, launch.Claim)
		if err != nil || !found || worker.Pending == nil || worker.Pending.ID != launch.BindingID ||
			worker.Pending.GitHubLeaseRole != "implementer" {
			t.Fatalf("outside launch %s: stored delivery %+v, found %t, error %v. The source's generator is an implementer and the team's generator is a tester",
				launch.BindingID, worker.Pending, found, err)
		}
		return
	}
	if closed.Load() != 0 || opened.Load() != 0 || len(rig.rt.CallsOf("Stop")) != 0 {
		t.Fatal("source backlog released the executing team's process")
	}
	var sourceSlots, sourceReservations, sourceStatusWrites int
	if err := st.Pool().QueryRow(ctx, `select (select count(*) from slots where issue = $1),
		(select count(*) from admission_slot_reservations where issue = $1),
		(select count(*) from outbox where issue = $1 and kind = $2)`, sourceIssue, record.OutboxKindDispatchStatus).
		Scan(&sourceSlots, &sourceReservations, &sourceStatusWrites); err != nil ||
		sourceSlots != 0 || sourceReservations != 0 || sourceStatusWrites != 0 {
		t.Fatalf("the outside take admitted its backlogged source: %d slots, %d reservations, %d status writes, error %v",
			sourceSlots, sourceReservations, sourceStatusWrites, err)
	}
	boot := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: rig.project,
		outbox: &outbox{supervisor: rig.sup, project: rig.project, trees: st, log: quietLogger()},
		log:    quietLogger()}
	boot.taskIssues = &taskIssueQueue{work: boot, client: client}
	boot.outbox.releaseOutsideForTeam = boot.releaseExecutingTeamTasks
	if err := boot.outbox.suspendIssue(ctx, row, suspension); err != nil || closed.Load() != 0 || opened.Load() != 0 {
		t.Fatalf("a stale lifecycle row started a new close: %v, %d closes and %d opens", err, closed.Load(), opened.Load())
	}
	if firstActor == "folded source" {
		sourceFolded.Store(true)
		folded, err := client.WorkflowSnapshot(ctx, sourceIssue)
		if err != nil || folded.Open || folded.Status != record.DoneStatus || len(folded.Tasks) != 1 {
			t.Fatalf("read folded source: %+v, %v", folded, err)
		}
		slot := folded.Tasks[0]
		if slot.Key != "build" || slot.TeamRun != team.TeamRun || slot.Attempt != attemptID ||
			!slot.ReleaseRequired || slot.ClosedAt != nil || slot.Cancelled || slot.LaunchReady || launch.EndedAt != nil {
			t.Fatalf("the fold must name the original open grant and its running launch: slot %+v, launch %+v", slot, launch)
		}
		scope.prove = func(ctx context.Context, loc runtime.Locator, _ uint64) error {
			return rig.rt.Stop(ctx, loc)
		}
		// A release flag from the source cannot end work controlled by another team.
		for _, reconciler := range []*workflowRuntime{work, boot} {
			if err := reconciler.applyOutsideTasks(ctx, folded, client, nil); err != nil || closed.Load() != 0 || opened.Load() != 0 ||
				len(rig.rt.CallsOf("Stop")) != 0 || len(rig.rt.CallsOf("Spawn")) != 1 {
				t.Fatalf("the folded source changed outside execution: %v, %d closes, %d opens, %d stops, and %d starts",
					err, closed.Load(), opened.Load(), len(rig.rt.CallsOf("Stop")), len(rig.rt.CallsOf("Spawn")))
			}
		}
		retained, err := st.ReadTaskLaunch(ctx, launch.TaskLaunch, launch.TeamRun)
		if err != nil || !reflect.DeepEqual(retained, launch) {
			t.Fatalf("source fold changed the executing team's binding: before %+v, after %+v, error %v", launch, retained, err)
		}
		observed, err := rig.rt.Probe(ctx, *launch.ProcessLocator)
		if err != nil || observed.Kind != runtime.Alive {
			t.Fatalf("the outside process is %s after the source fold: %v", observed.Kind, err)
		}

		teamStopped.Store(true)
		scopeCalls := 0
		scope.prove = func(ctx context.Context, loc runtime.Locator, generation uint64) error {
			scopeCalls++
			if closed.Load() != 1 || generation != launch.ProcessGeneration || !reflect.DeepEqual(loc, *launch.ProcessLocator) {
				t.Fatalf("scope end got locator %+v generation %d and %d closes, want %+v generation %d after one close",
					loc, generation, closed.Load(), launch.ProcessLocator, launch.ProcessGeneration)
			}
			return rig.rt.Stop(ctx, loc)
		}
		if err := work.applyTaskSnapshot(ctx, folded, client, nil); err != nil || closed.Load() != 1 || scopeCalls != 1 || opened.Load() != 0 {
			t.Fatalf("executing team's stop = %v with %d closes, %d scope ends and %d opens, want one close, one scope end and no opens",
				err, closed.Load(), scopeCalls, opened.Load())
		}
		ended, err := st.ReadTaskLaunch(ctx, launch.TaskLaunch, launch.TeamRun)
		if err != nil || ended.EndedAt == nil || ended.ExecutionEndedAt == nil || ended.ScopeEnd == nil ||
			ended.ScopeEnd.Kind != report.TaskScopeStopped || ended.ScopeEnd.Generation != launch.ProcessGeneration {
			t.Fatalf("no durable end, execution end and stopped scope end for the old launch: %+v, %v", ended, err)
		}
		// The stop records when the launch, its execution and its process scope ended; nothing else in the
		// binding may change.
		original := ended
		original.EndedAt, original.ExecutionEndedAt, original.ScopeEnd = nil, nil, nil
		if !reflect.DeepEqual(launch, original) {
			t.Fatalf("team stop changed the original binding: before %+v, after %+v", launch, ended)
		}
		observed, err = rig.rt.Probe(ctx, *launch.ProcessLocator)
		if err != nil || observed.Kind != runtime.Gone {
			t.Fatalf("old process scope is %s after the team stopped: %v", observed.Kind, err)
		}
		closedSource, err := client.WorkflowSnapshot(ctx, sourceIssue)
		if err != nil || len(closedSource.Tasks) != 1 || closedSource.Tasks[0].ClosedAt == nil ||
			closedSource.Tasks[0].Attempt != attemptID || closedSource.Tasks[0].TeamRun != team.TeamRun {
			t.Fatalf("the original grant did not remain closed: %+v, %v", closedSource, err)
		}
		if err := work.applyTaskSnapshot(ctx, closedSource, client, nil); err != nil || closed.Load() != 1 || scopeCalls != 1 || opened.Load() != 0 {
			t.Fatalf("replay of the team's stop = %v with %d closes, %d scope ends and %d opens, want one close, one scope end and no opens",
				err, closed.Load(), scopeCalls, opened.Load())
		}
		replayed, err := st.ReadTaskLaunch(ctx, launch.TaskLaunch, launch.TeamRun)
		if err != nil || !reflect.DeepEqual(replayed, ended) {
			t.Fatalf("replay changed the old launch: before %+v, after %+v, error %v", ended, replayed, err)
		}
		executing, err := client.WorkflowSnapshot(ctx, teamIssue)
		local, localErr := store.ReadTaskTeam(ctx, st.Pool(), "LEGION", teamIssue, team.TeamRun)
		if err != nil || !executing.Open || executing.Status != "backlog" || !holdsOwnPlan(executing, "LEGION", team.TeamRun) ||
			localErr != nil || !local.Admitted || local.StoppedBy != "" || local.Status != "in_progress" {
			t.Fatalf("the team stop no longer identifies the original execution: Dispatch %+v, %v; local %+v, %v", executing, err, local, localErr)
		}
		return
	}
	wrongScope := errors.New("the task's detached scope has not ended")
	scope.prove = func(_ context.Context, loc runtime.Locator, generation uint64) error {
		if loc.Claim != launch.Claim || generation != launch.ProcessGeneration || loc.Incarnation != launch.ProcessLocator.Incarnation || closed.Load() == 0 {
			t.Fatalf("stop targeted %s/%d at %q before closing exact custody", loc.Claim, generation, loc.Incarnation)
		}
		return wrongScope
	}
	teamStopped.Store(true)
	first := func() error {
		switch firstActor {
		case "team lifecycle":
			work.taskIssues = &taskIssueQueue{work: work, client: client}
			return work.releaseExecutingTeamTasks(ctx, row, true)
		case "operator":
			if _, err := client.CloseTaskRelease(ctx, sourceIssue, "build", dispatch.TaskReleaseClose{
				TeamRun: team.TeamRun, Attempt: attemptID,
			}); err != nil {
				return err
			}
			closedSource, err := client.WorkflowSnapshot(ctx, sourceIssue)
			if err != nil {
				return err
			}
			return work.applyTaskSnapshot(ctx, closedSource, client, nil)
		default:
			return work.applyTaskSnapshot(ctx, source, client, nil)
		}
	}
	if err := first(); !errors.Is(err, wrongScope) || closed.Load() != 1 || opened.Load() != 0 {
		t.Fatalf("unproved scope returned %v with %d closes and %d opens", err, closed.Load(), opened.Load())
	}
	if err := st.RecordObservedTaskExit(ctx, launch, runtime.Observation{
		Kind: runtime.NotRecordedProcess, At: time.Now(), Locator: *launch.ProcessLocator,
	}); err != nil {
		t.Fatal(err)
	}
	saved, err := st.ReadTaskLaunch(ctx, launch.TaskLaunch, launch.TeamRun)
	if err != nil || saved.EndedAt == nil || saved.ExecutionEndedAt != nil {
		t.Fatalf("bookkeeping observation must leave the exact execution end unknown: %+v, %v", saved, err)
	}
	scope.prove = func(ctx context.Context, loc runtime.Locator, generation uint64) error {
		if loc.Claim != launch.Claim || generation != launch.ProcessGeneration || loc.Incarnation != launch.ProcessLocator.Incarnation {
			t.Fatalf("retry targeted a different process: %s/%d at %q", loc.Claim, generation, loc.Incarnation)
		}
		return rig.rt.Stop(ctx, loc)
	}
	closedSource, err := client.WorkflowSnapshot(ctx, sourceIssue)
	if err != nil {
		t.Fatal(err)
	}
	if err := boot.applyOutsideTasks(ctx, closedSource, client, nil); err != nil || opened.Load() != 0 {
		t.Fatalf("a closed snapshot with exact end proof returned %v with %d opens", err, opened.Load())
	}
	saved, err = st.ReadTaskLaunch(ctx, launch.TaskLaunch, launch.TeamRun)
	if err != nil || saved.ExecutionEndedAt == nil {
		t.Fatalf("the restarted release did not recover the exact execution end: %+v, %v", saved, err)
	}
	if _, err := st.Pool().Exec(ctx, `update issues set generation = 2 where key = $1`, teamIssue); err != nil {
		t.Fatal(err)
	}
	if err := boot.outbox.suspendIssue(ctx, row, suspension); err != nil {
		t.Fatal(err)
	}
	wantOpens := int32(1)
	if firstActor == "operator" {
		wantOpens = 0
	}
	if opened.Load() != wantOpens {
		t.Fatalf("the replayed lifecycle row made %d opens, want %d", opened.Load(), wantOpens)
	}
	if err := boot.outbox.suspendIssue(ctx, row, suspension); err != nil || opened.Load() != wantOpens {
		t.Fatalf("retry changed standing custody: %v, %d opens, want %d", err, opened.Load(), wantOpens)
	}
	grant, err := client.TakeTask(ctx, sourceIssue, "build", dispatch.TaskTake{
		TeamIssue: otherIssue, TeamRun: otherRun, RequestID: "16a251a2-2c29-4adb-950a-4a789130307c", ReadinessRevision: 7,
	})
	if firstActor == "operator" {
		if !taskCustodyRefusal(err) || releaseID.Load() == nil || *releaseID.Load() != custodyTestRelease {
			t.Fatalf("the operator's close did not stand: grant %+v, %v", grant, err)
		}
	} else if err != nil || grant.Attempt != otherAttempt || grant.TeamRun != otherRun {
		t.Fatalf("another team could not take the released task: %+v, %v", grant, err)
	}
	var sourceAdmitted bool
	if err := st.Pool().QueryRow(ctx, `select exists (select 1 from slots where issue = $1)`, sourceIssue).Scan(&sourceAdmitted); err != nil || sourceAdmitted {
		t.Fatalf("source admission = %v, %v", sourceAdmitted, err)
	}
}

type outsideScopeFixture struct {
	runtime.Runtime
	prove   func(context.Context, runtime.Locator, uint64) error
	onSpawn func(context.Context, runtime.SpawnSpec)
}

func (r *outsideScopeFixture) StopTaskScope(ctx context.Context, loc runtime.Locator, generation uint64) error {
	return r.prove(ctx, loc, generation)
}

func (r *outsideScopeFixture) SuspendIssue(ctx context.Context, _, _ string, authorize func(context.Context) (bool, error), _ ...func(context.Context, runtime.ActRead) error) error {
	allowed, err := authorize(ctx)
	if allowed {
		return errors.New("the superseded suspension may not stop the pod")
	}
	return err
}

func (r *outsideScopeFixture) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if r.onSpawn != nil {
		r.onSpawn(ctx, spec)
	}
	return r.Runtime.Spawn(ctx, spec)
}

func TestOutsideLaunchesCannotBothBindTheSameRoleGeneration(t *testing.T) {
	t.Parallel()
	const teamIssue = "LEGION-209"
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, teamIssue); err != nil {
		t.Fatal(err)
	}
	team, err := st.ReserveTaskTake(ctx, teamIssue, "@plan", 1)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := claim.NewToken("legion", teamIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AdmitTaskClaim(ctx, supervise.Claim{Token: worker, Issue: teamIssue, Project: "legion",
		Tree: teamIssue, Role: claim.RoleImplementer, State: supervise.StateLaunching, Generation: 1}); err != nil {
		t.Fatal(err)
	}
	loc := runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: worker, Incarnation: runtime.SandboxIncarnation("team-pod", 1),
		Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "team", PodUID: "team-pod",
			Container: runtime.IssuePodContainer, Generation: 1, TaskRepository: "example/project"}}
	launches := make([]store.SavedTaskLaunch, 0, 2)
	for _, attempt := range []claim.TaskLaunch{
		{Issue: "LEGION-210", Task: "build", Attempt: "5a78e32f-ff9c-40b2-a9df-3ab4b0dc6dda", Launch: 1},
		{Issue: "LEGION-211", Task: "build", Attempt: "24ba7cc0-9418-4c22-9ce0-52148a4bd885", Launch: 1},
	} {
		launch, err := st.ReserveTaskLaunch(ctx, attempt, team.TeamRun, worker)
		if err != nil {
			t.Fatal(err)
		}
		launches = append(launches, launch)
	}
	answers := make(chan error, len(launches))
	for _, launch := range launches {
		go func() { answers <- st.BindTaskProcessAt(ctx, launch, loc) }()
	}
	bound, refused := 0, 0
	for range launches {
		switch err := <-answers; {
		case err == nil:
			bound++
		case errors.Is(err, store.ErrTaskCustodyChanged):
			refused++
		default:
			t.Fatal(err)
		}
	}
	if bound != 1 || refused != 1 {
		t.Fatalf("physical role generation binds = %d, refusals = %d", bound, refused)
	}
	for _, launch := range launches {
		got, err := st.ReadTaskLaunch(ctx, launch.TaskLaunch, team.TeamRun)
		if err != nil {
			t.Fatal(err)
		}
		if got.ProcessGeneration == 0 {
			if err := st.EndUnstartedTaskLaunch(ctx, got); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if got.ProcessLocator == nil || got.ProcessLocator.Incarnation != loc.Incarnation ||
			got.ProcessLocator.Claim != worker || got.EndedAt != nil {
			t.Fatalf("bound physical slot lost its exact authority: %+v", got)
		}
	}
}

func TestAPodRoundEndsAnOutsideTaskScopeAgainstTheRecordedPodBeforeItReplacesThePod(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	ctx := rig.ctx
	implementer := rig.claimOf(claim.RoleImplementer)
	if _, err := rig.st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now()) on conflict do nothing`, podUpdateIssue); err != nil {
		t.Fatal(err)
	}
	team, err := rig.st.ReserveTaskTake(ctx, podUpdateIssue, "@plan", 1)
	if err != nil {
		t.Fatal(err)
	}
	outside, err := rig.st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: "LEGION-210", Task: "build", Attempt: "5a78e32f-ff9c-40b2-a9df-3ab4b0dc6dda", Launch: 1},
		team.TeamRun, implementer.Token)
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.st.BindTaskProcessAt(ctx, outside, *implementer.Locator); err != nil {
		t.Fatal(err)
	}
	var proved []string
	rig.s.runtime = &outsideScopeFixture{Runtime: rig.s.runtime, prove: func(_ context.Context, l runtime.Locator, generation uint64) error {
		proved = append(proved, fmt.Sprintf("%s generation %d after %d replacements", l.Incarnation, generation, len(rig.replacements())))
		return nil
	}}
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.awaitReplacement(1, "once the implementer answered")
	if want := []string{fmt.Sprintf("%s generation 1 after 0 replacements", implementer.Locator.Incarnation)}; !reflect.DeepEqual(proved, want) {
		t.Fatalf("the round proved the outside task's scope ended %q, want %q: against the recorded pod, before its replacement", proved, want)
	}
	ended, err := rig.st.ReadTaskLaunch(ctx, outside.TaskLaunch, team.TeamRun)
	if err != nil {
		t.Fatal(err)
	}
	if ended.ScopeEnd == nil || ended.EndedAt == nil {
		t.Fatalf("after the round the outside launch is %+v, want its scope end recorded against the recorded pod", ended)
	}
	var queued int
	if err := rig.st.Pool().QueryRow(ctx, `select count(*) from outbox where kind = $1 and issue = $2
		and payload->>'sourceIssue' = $3 and payload->>'attempt' = $4 and (payload->>'launch')::bigint = $5
		and payload->'execution'->'scope_end'->>'kind' = 'stopped'`, string(record.OutboxKindTaskLaunchExecution), podUpdateIssue,
		outside.Issue, outside.Attempt, outside.Launch).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != 1 {
		t.Fatalf("the round queued %d executions of the outside launch with its stopped scope for %s, want 1", queued, podUpdateIssue)
	}
}

func TestAnOutsideTaskScopeTheRoundEndsDisplacesItsHeldWorkerAndChargesNothing(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	ctx := rig.ctx
	implementer := rig.claimOf(claim.RoleImplementer)
	if _, err := rig.st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now()) on conflict do nothing`, podUpdateIssue); err != nil {
		t.Fatal(err)
	}
	team, err := rig.st.ReserveTaskTake(ctx, podUpdateIssue, "@plan", 1)
	if err != nil {
		t.Fatal(err)
	}
	outside, err := rig.st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: "LEGION-210", Task: "build", Attempt: "5a78e32f-ff9c-40b2-a9df-3ab4b0dc6dda", Launch: 1},
		team.TeamRun, implementer.Token)
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.st.BindTaskProcessAt(ctx, outside, *implementer.Locator); err != nil {
		t.Fatal(err)
	}
	var held []supervise.PodReplacementHold
	var afterGone supervise.Claim
	rig.s.runtime = &outsideScopeFixture{Runtime: rig.s.runtime, prove: func(context.Context, runtime.Locator, uint64) error {
		held = append(held, rig.claimOf(claim.RoleImplementer).PodReplacement)
		rig.sup.post(implementer.Token, supervise.RuntimeObservation{Observation: runtime.Observation{
			Locator: *implementer.Locator, Kind: runtime.Gone, At: rig.clock.Now(), Detail: "the round stopped the outside task's scope",
		}})
		rig.awaitPosted(claim.RoleImplementer)
		afterGone = rig.claimOf(claim.RoleImplementer)
		return nil
	}}
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.awaitReplacement(1, "once the implementer answered")
	if len(held) != 1 || !held[0].Matches(implementer.Locator) {
		t.Fatalf("the round stopped the outside task's scope while the implementer held %+v, want its process held for the replacement", held)
	}
	if afterGone.Budgets != implementer.Budgets || afterGone.DeathCharged || afterGone.EndedWork.Died || !afterGone.EndedWork.Displaced {
		t.Fatalf("once the round stopped its outside task's scope the implementer is %s with budgets %+v (before %+v), death charged %t and ended work %+v, want it displaced with nothing charged",
			afterGone.State, afterGone.Budgets, implementer.Budgets, afterGone.DeathCharged, afterGone.EndedWork)
	}
}

const outsideScopeHeldLine = "supervise: the update round keeps its pod until each outside task scope in it is ended against it; nothing was replaced and the round stays open"

func TestAnOutsideTaskScopeTheRoundCannotEndKeepsThePodAlsoPastTheBound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	ctx := rig.ctx
	implementer := rig.claimOf(claim.RoleImplementer)
	if _, err := rig.st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now()) on conflict do nothing`, podUpdateIssue); err != nil {
		t.Fatal(err)
	}
	team, err := rig.st.ReserveTaskTake(ctx, podUpdateIssue, "@plan", 1)
	if err != nil {
		t.Fatal(err)
	}
	outside, err := rig.st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: "LEGION-210", Task: "build", Attempt: "5a78e32f-ff9c-40b2-a9df-3ab4b0dc6dda", Launch: 1},
		team.TeamRun, implementer.Token)
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.st.BindTaskProcessAt(ctx, outside, *implementer.Locator); err != nil {
		t.Fatal(err)
	}
	refused := errors.New("the launcher of the pod is not connected")
	rig.s.runtime = &outsideScopeFixture{Runtime: rig.s.runtime, prove: func(context.Context, runtime.Locator, uint64) error { return refused }}
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.signal(claim.RoleImplementer, "a1b2c3d")
	testwait.Eventually(t, "the round to try its replacement and find the outside scope not ended", func() bool {
		rig.tick()
		return len(rig.notDue()) > 0
	})
	rig.awaitClaim(claim.RoleImplementer, "its process released from the replacement that did not happen", func(c supervise.Claim) bool {
		return c.PodReplacement == (supervise.PodReplacementHold{})
	})
	if notices := rig.stallNotices(); len(notices) != 0 {
		t.Fatalf("before the bound a role was told %q, want nothing", notices)
	}

	rig.clockAt(podUpdateBound)
	rig.tick()
	if replaced := rig.replacements(); len(replaced) != 0 {
		t.Fatalf("the pod was replaced %+v while the outside task's scope in it had not ended", replaced)
	}
	if lines := loggedLines(t, rig.logs.String(), outsideScopeHeldLine); len(lines) == 0 {
		t.Fatal("no log line says that the round keeps its pod until the outside scope is ended against it")
	}
	if notices := rig.stallNotices(); len(notices) != 0 {
		t.Fatalf("past the bound a role was told %q, want nothing: a round asks no role", notices)
	}
}

func TestAnOutsideTaskOfAWorkerRelaunchedIntoThePodAsTheRoundReplacesItIsEndedFirst(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	ctx := rig.ctx
	tester := rig.claimOf(claim.RoleTester)
	if _, err := rig.st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now()) on conflict do nothing`, podUpdateIssue); err != nil {
		t.Fatal(err)
	}
	team, err := rig.st.ReserveTaskTake(ctx, podUpdateIssue, "@plan", 1)
	if err != nil {
		t.Fatal(err)
	}
	var proved []string
	rig.s.runtime = &outsideScopeFixture{Runtime: rig.s.runtime, prove: func(_ context.Context, l runtime.Locator, generation uint64) error {
		proved = append(proved, fmt.Sprintf("%s generation %d after %d replacements", l.Incarnation, generation, len(rig.replacements())))
		return nil
	}}
	next := podUpdateLocator(tester.Token, podUpdateIssue, podUpdatePod)
	next.Sandbox.Generation = tester.Generation + 1
	next.Incarnation = runtime.SandboxIncarnation(podUpdatePod, next.Sandbox.Generation)
	var relaunched atomic.Bool
	rig.rt.HoldReplacePod(func() {
		if !relaunched.CompareAndSwap(false, true) {
			return
		}
		conn := fake.NewConn()
		rig.conns.Register(tester.Token, conn)
		rig.workers[claim.RoleTester] = conn
		rig.rt.ScriptResume(fake.SpawnResult{Locator: *next})
		rig.handle(claim.RoleTester, supervise.RuntimeObservation{Observation: runtime.Observation{
			Locator: *tester.Locator, Kind: runtime.Gone, At: rig.clock.Now(), Displaced: true,
		}})
		rig.registerInto(claim.RoleTester, podUpdatePod)
		outside, err := rig.st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: "LEGION-210", Task: "build", Attempt: "5a78e32f-ff9c-40b2-a9df-3ab4b0dc6dda", Launch: 1},
			team.TeamRun, tester.Token)
		if err != nil {
			t.Error(err)
			return
		}
		if err := rig.st.BindTaskProcessAt(ctx, outside, *rig.claimOf(claim.RoleTester).Locator); err != nil {
			t.Error(err)
		}
	})
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.awaitReplacement(1, "once nothing holds the pod")
	if want := []string{fmt.Sprintf("%s generation %d after 0 replacements", next.Incarnation, next.Sandbox.Generation)}; !reflect.DeepEqual(proved, want) {
		t.Fatalf("the round proved the outside task's scope ended %q, want %q: the relaunched tester's, before its replacement", proved, want)
	}
}

func TestAnOutsideTaskScopeTheRoundEndedChargesNothingWhenTheRoundThenKeepsThePod(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	ctx := rig.ctx
	implementer, tester := rig.claimOf(claim.RoleImplementer), rig.claimOf(claim.RoleTester)
	if _, err := rig.st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now()) on conflict do nothing`, podUpdateIssue); err != nil {
		t.Fatal(err)
	}
	team, err := rig.st.ReserveTaskTake(ctx, podUpdateIssue, "@plan", 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, bound := range []struct {
		worker        supervise.Claim
		task, attempt string
	}{
		{implementer, "build", "5a78e32f-ff9c-40b2-a9df-3ab4b0dc6dda"},
		{tester, "check", "0c3e7b52-9f1d-4a68-8e2b-5d4f6a7b8c9d"},
	} {
		outside, err := rig.st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: "LEGION-210", Task: bound.task, Attempt: bound.attempt, Launch: 1},
			team.TeamRun, bound.worker.Token)
		if err != nil {
			t.Fatal(err)
		}
		if err := rig.st.BindTaskProcessAt(ctx, outside, *bound.worker.Locator); err != nil {
			t.Fatal(err)
		}
	}
	refused := errors.New("the launcher of the pod is not connected")
	var stopped []claim.Token
	rig.s.runtime = &outsideScopeFixture{Runtime: rig.s.runtime, prove: func(_ context.Context, l runtime.Locator, _ uint64) error {
		if l.Claim == tester.Token {
			return refused
		}
		stopped = append(stopped, l.Claim)
		return nil
	}}
	rig.drifts(podUpdateDrift)
	rig.tick()
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		rig.awaitRound(role, podUpdateRound)
		rig.signal(role, "a1b2c3d")
	}
	testwait.Eventually(t, "the round to stop the implementer's outside scope and keep the pod for the tester's", func() bool {
		rig.tick()
		return len(rig.notDue()) > 0
	})
	rig.awaitClaim(claim.RoleTester, "its process released from the replacement that did not happen", func(c supervise.Claim) bool {
		return c.PodReplacement == (supervise.PodReplacementHold{})
	})
	if !reflect.DeepEqual(stopped, []claim.Token{implementer.Token}) {
		t.Fatalf("the round stopped the outside scopes of %v, want only the implementer's: the case's own premise", stopped)
	}
	rig.sup.post(implementer.Token, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *implementer.Locator, Kind: runtime.Gone, At: rig.clock.Now(), Detail: "the probe found the stopped process gone",
	}})
	rig.awaitPosted(claim.RoleImplementer)
	if after := rig.claimOf(claim.RoleImplementer); after.Budgets != implementer.Budgets || after.DeathCharged {
		t.Fatalf("after the round that stopped its outside scope kept the pod, the implementer has budgets %+v (before %+v) and death charged %t, want nothing charged",
			after.Budgets, implementer.Budgets, after.DeathCharged)
	}
}

func TestOutsideRosterGrantRetainsItsExactReleaseStateAcrossRestart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, take := newOutsideBeforeReservation(t)
	if _, err := st.Pool().Exec(ctx, `update issues set stopped_by = key where key = $1`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	const laterAttempt = "528c56f6-5aa4-4a2d-84b3-d05e2a389a23"
	const laterRelease = "c17f51c8-ecde-4280-8646-b0c544c36929"
	prior := store.OutsideTaskGrant{Issue: take.Issue, Task: take.Task, Attempt: custodyTestAttempt,
		TeamRun: take.TeamRun, Team: custodyTestIssue}
	later := prior
	later.Attempt = laterAttempt

	var reads atomic.Int32
	var laterOnRoster atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/projects/LEGION/outside-task-grants":
			standing := dispatch.OutsideTaskGrant{Issue: prior.Issue, Task: prior.Task, Attempt: prior.Attempt,
				TeamRun: prior.TeamRun, TeamIssue: prior.Team, Revision: 7}
			if laterOnRoster.Load() {
				standing.Attempt, standing.Revision = later.Attempt, 8
			}
			writeOutsideTaskTestJSON(t, w, struct {
				Grants []dispatch.OutsideTaskGrant `json:"grants"`
			}{Grants: []dispatch.OutsideTaskGrant{standing}})
		case "GET /api/v2/issues/" + take.Issue + "/workflow":
			reads.Add(1)
			http.Error(w, "source issue is private", http.StatusNotFound)
		default:
			t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	newQueue := func(local *store.Store) *taskIssueQueue {
		t.Helper()
		client := dispatch.New(server.URL, 1, server.Client().Transport)
		work := &workflowRuntime{pool: local.Pool(), bootStore: local, dispatch: client, dispatchProject: "LEGION", log: quietLogger()}
		queue, err := newTaskIssueQueue(work, client, nil)
		if err != nil {
			t.Fatal(err)
		}
		return queue
	}
	readRoster := func(queue *taskIssueQueue, wantAttempt string) {
		t.Helper()
		if grants, err := queue.outsideGrants(ctx); err != nil || len(grants) != 1 || grants[0].Attempt != wantAttempt {
			t.Fatalf("read exact roster observation %s: %+v, %v", wantAttempt, grants, err)
		}
	}

	queue := newQueue(st)
	readRoster(queue, prior.Attempt)
	if err := st.RecordOutsideTaskRelease(ctx, prior, custodyTestRelease); err != nil {
		t.Fatal(err)
	}
	laterOnRoster.Store(true)
	readRoster(queue, later.Attempt)
	restarted := newQueue(openOutboxStore(t, st.Pool()))
	team := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION"}
	if _, err := restarted.requireStopRelease(ctx, team, "restart-resume"); !dispatch.Missing(err) || reads.Load() != 1 {
		t.Fatalf("the roster-only retake must fence resume after restart: %v, source reads %d", err, reads.Load())
	}
	if err := restarted.work.bootStore.RecordOutsideTaskRelease(ctx, later, laterRelease); err != nil {
		t.Fatal(err)
	}
	readRoster(restarted, later.Attempt)
	restarted = newQueue(openOutboxStore(t, st.Pool()))
	if sources, err := restarted.requireStopRelease(ctx, team, "restart-resume"); err != nil || len(sources) != 0 || reads.Load() != 1 {
		t.Fatalf("a stale roster entry for an acknowledged grant fenced resume after restart: %v, sources %v, source reads %d",
			err, sources, reads.Load())
	}
}
