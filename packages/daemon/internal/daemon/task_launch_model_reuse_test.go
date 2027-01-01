package daemon

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestTypedTaskLaunchDoesNotBindAnIncompatibleReadyWorker(t *testing.T) {
	t.Parallel()
	const firstModel, changedModel = "old-provider/old-model", "new-provider/new-model"
	const repo = "acme/widgets"
	for _, tc := range []struct {
		name, model                                          string
		reuse, confirmed, transportLost, endsWhileConfirming bool
		missingWorkspace, differentWorkspace                 bool
	}{
		{name: "compatible worker keeps its process", model: firstModel, reuse: true},
		{name: "different model needs a fresh process", model: changedModel},
		{name: "old process ends while confirmation is held", model: changedModel, endsWhileConfirming: true},
		{name: "an already confirmed launch keeps its binding", model: changedModel, confirmed: true, reuse: true},
		{name: "lost confirmation leaves the old process running", model: changedModel, transportLost: true},
		{name: "missing workspace binding needs a fresh process", model: firstModel, missingWorkspace: true},
		{name: "mismatched workspace binding needs a fresh process", model: firstModel, differentWorkspace: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
			r.sup.deps.Specs = reuseModelSpecs{specs{models: []string{firstModel, changedModel}}}
			type replacementNotice struct {
				worker     claim.Token
				session    string
				generation uint64
				detail     string
			}
			loss := make(chan replacementNotice, 1)
			r.sup.deps.SessionLost = func(c supervise.Claim, _ supervise.SessionLoss, detail string) {
				loss <- replacementNotice{c.Token, c.Abandoned.Session, c.Generation, detail}
			}
			_, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
			if err != nil {
				t.Fatal(err)
			}
			const agent, task = "same-worker", "build"
			worker, err := claim.AgentToken(r.project, custodyTestIssue, agent)
			if err != nil {
				t.Fatal(err)
			}
			prior, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: worker, Project: r.project,
				Issue: custodyTestIssue, Tree: custodyTestIssue, Role: claim.RoleImplementer,
				State: supervise.StateQueued})
			if err != nil {
				t.Fatal(err)
			}
			conn := fake.NewConn()
			r.conns.Register(worker, conn)
			issuePlace := report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: repo}
			priorTask := dispatch.WorkflowTask{ID: "previous", Role: "implementer", Type: "implementation", Agent: agent, Model: firstModel, Repository: repo}
			spawn := withTaskLaunch(ctx, taskLaunchSpec{Definition: priorTask, Placement: issuePlace})
			if err := prior.Handle(spawn, supervise.RequestSpawn{Claim: worker}); err != nil {
				t.Fatal(err)
			}
			r.sayReady(worker, prior)
			held := prior.Claim()
			if held.State != supervise.StateReady || held.Session == "" || held.Locator == nil || held.Pending != nil ||
				held.WorkingRepository == nil || held.WorkingRepository.String() != repo {
				t.Fatalf("existing worker must be ready, registered, and free in %s: %+v", repo, held)
			}
			spawns := r.rt.CallsOf("Spawn")
			if len(spawns) != 1 {
				t.Fatalf("existing worker launched %d processes, want one", len(spawns))
			}
			if spec := spawns[0].Spec; spec.Model != firstModel || spec.Backend != runtime.BackendOmp {
				t.Fatalf("existing worker launched with backend %q and model %q, want Oh My Pi and %q", spec.Backend, spec.Model, firstModel)
			}
			if err := prior.Handle(ctx, supervise.StreamAnswered{Claim: worker, Generation: held.Generation, Model: firstModel}); err != nil {
				t.Fatal(err)
			}
			if got := prior.LastAnswer().Model; got != firstModel {
				t.Fatalf("existing worker reported model %q, want %q", got, firstModel)
			}
			priorPlace := &issuePlace
			if tc.missingWorkspace {
				priorPlace = nil
			}
			previous := recordReadyTaskLaunch(t, st, held, priorTask, priorPlace)

			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 5)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			definition := dispatch.WorkflowTask{ID: task, Role: "implementer", Type: "implementation", Agent: agent, Model: tc.model, Repository: repo}
			placement := issuePlace
			if tc.differentWorkspace {
				workspace := "worktree"
				definition.Workspace = &workspace
				placement.Workspace, placement.PlaceKey = workspace, custodyTestIssue+"/"+task
			}
			resolved, err := (specs{models: []string{firstModel, changedModel}}).resolveTaskRole(ctx, held, taskLaunchSpec{Definition: definition}, *held.WorkingRepository, "")
			if err != nil || resolved.def.Model != tc.model {
				t.Fatalf("new task resolves to model %q, want %q: %v", resolved.def.Model, tc.model, err)
			}
			attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: task, TeamRun: take.TeamRun, Definition: definition, Current: true}
			if tc.confirmed {
				attempt.Launches = []dispatch.WorkflowLaunch{{Number: 1, Session: held.Session, Placement: &placement}}
			}
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Attempts: []dispatch.WorkflowAttempt{attempt, previous}}
			slot := dispatch.WorkflowTaskSlot{ID: task, Key: task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, ReadinessRevision: 6, LaunchReady: true}
			client := &holdReuseConfirmation{team: take.TeamRun, placement: placement, entered: make(chan report.Binding, 1), proceed: make(chan struct{})}
			if tc.transportLost {
				client.failure = io.ErrUnexpectedEOF
			}
			unblock := sync.OnceFunc(func() { close(client.proceed) })
			defer unblock()
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project, outbox: &outbox{supervisor: r.sup}}
			done := make(chan error, 1)
			go func() { done <- w.launchSelectedTask(ctx, snapshot, slot) }()
			var binding report.Binding
			select {
			case binding = <-client.entered:
			case err := <-done:
				t.Fatalf("task returned before requesting exact confirmation: %v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("task never reached exact confirmation")
			}
			if spawns, stops := len(r.rt.CallsOf("Spawn")), len(r.rt.CallsOf("Stop")); spawns != 1 || stops != 0 || len(conn.Prompts()) != 0 {
				t.Errorf("before confirmation: %d starts, %d stops, %d prompts; want only the prior process and no side effects", spawns, stops, len(conn.Prompts()))
			}
			saved, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, task, custodyTestAttempt)
			if err != nil || !found || saved.BindingID != binding.BindingID || saved.Launch != 1 || saved.ProcessGeneration != 0 || saved.Session != "" {
				t.Errorf("held confirmation used %+v against staged launch %+v, found %t, err %v", binding, saved, found, err)
			}
			wantSession := ""
			if tc.reuse {
				wantSession = held.Session
			}
			if binding.Session != wantSession {
				t.Errorf("exact Dispatch confirmation bound session %q reporting %q for requested model %q, want session %q", binding.Session, firstModel, tc.model, wantSession)
			}
			r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			if tc.endsWhileConfirming {
				if err := prior.StopTaskProcess(ctx, held.Generation); err != nil {
					t.Fatalf("observe the old worker's end while Dispatch holds confirmation: %v", err)
				}
			}
			unblock()
			err = <-done
			if tc.transportLost {
				view := prior.Claim()
				if !errors.Is(err, io.ErrUnexpectedEOF) || view.Generation != held.Generation || view.Session != held.Session ||
					view.Locator == nil || view.Locator.Incarnation != held.Locator.Incarnation || len(r.rt.CallsOf("Stop")) != 0 ||
					len(r.rt.CallsOf("Spawn")) != 1 || len(conn.Prompts()) != 0 {
					t.Fatalf("unconfirmed replacement changed the old process: err %v, session %q generation %d, starts %d, stops %d",
						err, view.Session, view.Generation, len(r.rt.CallsOf("Spawn")), len(r.rt.CallsOf("Stop")))
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			testwait.Returns(t, "the worker delivery to settle", prior.Wait)
			bound, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, task, custodyTestAttempt)
			if err != nil || !found || bound.BindingID != saved.BindingID || bound.Launch != saved.Launch {
				t.Fatalf("the opened launch changed exact receipt identity: before %+v, after %+v, found %t, err %v", saved, bound, found, err)
			}
			if tc.reuse {
				view := prior.Claim()
				prompts := conn.Prompts()
				if bound.Session != held.Session || bound.ProcessGeneration != held.Generation || view.Locator == nil ||
					view.Locator.Incarnation != held.Locator.Incarnation || len(r.rt.CallsOf("Stop")) != 0 ||
					len(r.rt.CallsOf("Spawn")) != 1 || len(prompts) != 1 || prompts[0].DeliveryID != bound.BindingID {
					t.Fatalf("compatible session did not receive its exact launch on the original process: launch %+v, claim %+v, prompts %d", bound, view, len(conn.Prompts()))
				}
				return
			}
			spawns = r.rt.CallsOf("Spawn")
			stops, probes := r.rt.CallsOf("Stop"), r.rt.CallsOf("Probe")
			view := prior.Claim()
			if bound.Session != "" || bound.Claim != held.Token || bound.ProcessGeneration <= held.Generation ||
				view.Session != "" || view.Abandoned.Session != held.Session || len(conn.Prompts()) != 0 {
				t.Errorf("the old session received new work or was not replaced: launch session %q generation %d, prior %q generation %d, abandoned %q, prompts %d",
					bound.Session, bound.ProcessGeneration, held.Session, held.Generation, view.Abandoned.Session, len(conn.Prompts()))
			}
			if len(stops) != 1 || stops[0].Locator.Claim != held.Token || stops[0].Locator.Incarnation != held.Locator.Incarnation ||
				len(probes) != 1 || probes[0].Locator.Claim != held.Token || probes[0].Locator.Incarnation != held.Locator.Incarnation || len(spawns) != 2 ||
				spawns[1].Spec.Model != tc.model || spawns[1].Spec.ResumeSessionID != "" || spawns[1].Spec.ResumeSessionFile != "" {
				t.Fatalf("replacement did not observe the exact old process end and spawn the requested model without resuming: %d stops, %d probes, %d starts",
					len(stops), len(probes), len(spawns))
			}
			select {
			case notice := <-loss:
				if notice.worker != held.Token || notice.session != held.Session || notice.generation != held.Generation {
					t.Fatalf("replacement notice named %s session %q at generation %d; want %s session %q at generation %d",
						notice.worker, notice.session, notice.generation, held.Token, held.Session, held.Generation)
				}
				if tc.model != firstModel && (!strings.Contains(notice.detail, firstModel) || !strings.Contains(notice.detail, tc.model)) {
					t.Fatalf("replacement notice omitted either model %q or %q: %q", firstModel, tc.model, notice.detail)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the replaced session produced no session-loss notice")
			}

			const freshSession = "ses-fresh-implementer"
			fresh := fake.NewConn()
			r.conns.Register(worker, fresh)
			if err := prior.Handle(ctx, supervise.RequestRegister{Claim: worker, Generation: bound.ProcessGeneration, Session: freshSession,
				SessionFile: "/sessions/fresh.jsonl", PluginContract: r.sup.deps.PluginContract}); err != nil {
				t.Fatalf("register the replacement: %v", err)
			}
			if err := prior.Handle(ctx, supervise.RequestReady{Claim: worker, Generation: bound.ProcessGeneration, Session: freshSession}); err != nil {
				t.Fatalf("ready the replacement: %v", err)
			}
			snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: bound.Launch, Agent: agent, Placement: &client.placement}}
			if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
				t.Fatal(err)
			}
			testwait.Returns(t, "the replacement delivery to settle", prior.Wait)
			current, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, task, custodyTestAttempt)
			prompts := fresh.Prompts()
			if err != nil || !found || current.BindingID != bound.BindingID || current.Launch != bound.Launch ||
				current.ProcessGeneration != bound.ProcessGeneration || current.Session != freshSession ||
				len(prompts) != 1 || prompts[0].DeliveryID != current.BindingID || len(conn.Prompts()) != 0 || len(r.rt.CallsOf("Spawn")) != 2 {
				t.Fatalf("the new session did not receive the same confirmed launch: before %+v, after %+v, err %v, old/fresh prompts %d/%d",
					bound, current, err, len(conn.Prompts()), len(fresh.Prompts()))
			}
		})
	}
}

func TestTheAskOfAKeyedAgentIsAnsweredItsNextTasksDelivery(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const model, repo, agent = "test-provider/model", "acme/widgets", "same-worker"
	const task, brief = "next", "Build the next part of the widget."
	const session, secret = "ses-keyed-implementer", "the keyed worker's test capability"
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	r.sup.deps.Specs = reuseModelSpecs{specs{models: []string{model}}}
	_, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := claim.AgentToken(r.project, custodyTestIssue, agent)
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: worker, Project: r.project, Issue: custodyTestIssue,
		Tree: custodyTestIssue, Role: claim.RoleImplementer, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	placement := report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: repo}
	priorTask := dispatch.WorkflowTask{ID: "previous", Role: "implementer", Type: "implementation", Agent: agent, Model: model, Repository: repo}
	if err := m.Handle(withTaskLaunch(ctx, taskLaunchSpec{Definition: priorTask, Placement: placement}), supervise.RequestSpawn{Claim: worker}); err != nil {
		t.Fatal(err)
	}
	generation, hash := m.Claim().Generation, sha256.Sum256([]byte(secret))
	for _, event := range []supervise.Event{
		supervise.RequestRegister{Claim: worker, Generation: generation, Session: session, SessionFile: "/sessions/keyed.jsonl",
			CapabilityHash: hash[:], PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: worker, Generation: generation, Session: session},
		supervise.StreamAnswered{Claim: worker, Generation: generation, Model: model},
	} {
		if err := m.Handle(ctx, event); err != nil {
			t.Fatalf("prepare the named worker with %T: %v", event, err)
		}
	}
	previous := recordReadyTaskLaunch(t, st, m.Claim(), priorTask, &placement)
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	definition := dispatch.WorkflowTask{ID: task, Role: "implementer", Type: "implementation", Agent: agent, Model: model, Repository: repo, Text: brief}
	next := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: task, TeamRun: take.TeamRun, Definition: definition, Current: true}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Attempts: []dispatch.WorkflowAttempt{next, previous}}
	slot := dispatch.WorkflowTaskSlot{ID: task, Key: task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, ReadinessRevision: 6, LaunchReady: true}
	client := &retroLaunchAuthority{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project, outbox: &outbox{supervisor: r.sup}}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	testwait.Returns(t, "the next task delivery to settle", m.Wait)
	held := m.View().Claim
	pending := held.Pending
	expectedLaunch := claim.TaskLaunch{Issue: custodyTestIssue, Task: task, Attempt: custodyTestAttempt, Launch: 1}
	if held.Session != session || pending == nil || pending.TaskLaunch == nil || *pending.TaskLaunch != expectedLaunch ||
		!pending.ConfirmedAt.IsZero() || client.binding.Session != session || pending.ID != client.binding.BindingID || !strings.Contains(pending.Task, brief) {
		t.Fatalf("worker before polling holds %+v, want session %s with its unconfirmed next task and exact launch", held, session)
	}
	conn := fake.NewConn()
	r.conns.Register(worker, conn)
	var logs syncBuffer
	handler := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: r.sup, Project: r.project, DispatchProject: "LEGION",
		Pool: st.Pool(), Record: record.NewStore(), Trees: st, Dispatch: client, Pause: retroLaunchPause{store: st}, Log: jsonLogger(&logs)}).Handler
	body, err := json.Marshal(api.ClaimTaskRequest{ClaimToken: worker, SessionID: session, Secret: secret})
	if err != nil {
		t.Fatal(err)
	}
	poll := func() api.ClaimTaskResponse {
		t.Helper()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/legion/v1/claims/task", bytes.NewReader(body)))
		var answer api.ClaimTaskResponse
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != http.StatusOK {
			t.Fatalf("task poll = %d %s (%v), want a successful task response", response.Code, response.Body, err)
		}
		return answer
	}
	if denied := poll(); denied.DeliveryID != "" || denied.Task != "" {
		t.Fatalf("poll before exact Dispatch authority delivered %+v", denied)
	}
	client.launch = expectedLaunch
	if answer := poll(); answer.DeliveryID != pending.ID || answer.Task != pending.Task {
		t.Fatalf("task poll answered %+v, want delivery %q with the authorized next task", answer, pending.ID)
	}
	lines := loggedMessages(t, logs.String(), "api: answered a claim's ask for its task")
	if len(lines) != 1 || lines[0]["rule"] != "D3" || lines[0]["claim"] != string(worker) ||
		lines[0]["session"] != session || lines[0]["delivery"] != pending.ID {
		t.Fatalf("task poll logged %+v, want one D3 decision for %s, session %s, delivery %s", lines, worker, session, pending.ID)
	}
	if got := m.View().Claim; got.Session != session || got.Generation != generation || got.Pending == nil ||
		got.Pending.ID != pending.ID || !got.Pending.ConfirmedAt.IsZero() || len(conn.Prompts()) != 0 ||
		len(r.rt.CallsOf("Spawn")) != 1 || len(r.rt.CallsOf("Resume")) != 0 || len(r.rt.CallsOf("Stop")) != 0 {
		t.Fatalf("poll changed the existing session or started a process: claim %+v, prompts %d, spawns %d, resumes %d",
			got, len(conn.Prompts()), len(r.rt.CallsOf("Spawn")), len(r.rt.CallsOf("Resume")))
	}
}

func TestALaunchWhoseConfirmedSessionTheDaemonDidNotRecordResumesThatSession(t *testing.T) {
	t.Parallel()
	const model, repo, agent, task = "test-provider/model", "acme/widgets", "same-worker", "next"
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	r.sup.deps.Specs = reuseModelSpecs{specs{models: []string{model}}}
	if _, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	worker, err := claim.AgentToken(r.project, custodyTestIssue, agent)
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: worker, Project: r.project, Issue: custodyTestIssue,
		Tree: custodyTestIssue, Role: claim.RoleImplementer, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	conn := fake.NewConn()
	r.conns.Register(worker, conn)
	place := report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: repo}
	prior := dispatch.WorkflowTask{ID: "previous", Role: "implementer", Type: "implementation", Agent: agent, Model: model, Repository: repo}
	if err := m.Handle(withTaskLaunch(ctx, taskLaunchSpec{Definition: prior, Placement: place}), supervise.RequestSpawn{Claim: worker}); err != nil {
		t.Fatal(err)
	}
	r.sayReady(worker, m)
	if err := m.Handle(ctx, supervise.StreamAnswered{Claim: worker, Generation: m.Claim().Generation, Model: model}); err != nil {
		t.Fatal(err)
	}
	held := m.Claim()
	previous := recordReadyTaskLaunch(t, st, held, prior, &place)
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	next := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: task, TeamRun: take.TeamRun, Current: true,
		Definition: dispatch.WorkflowTask{ID: task, Role: "implementer", Type: "implementation", Agent: agent, Model: model, Repository: repo}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Attempts: []dispatch.WorkflowAttempt{next, previous}}
	client := &lostTaskConfirmation{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}}
	slot := dispatch.WorkflowTaskSlot{ID: task, Key: task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, ReadinessRevision: 6, LaunchReady: true}
	ob := &outbox{supervisor: r.sup, pool: st.Pool(), records: record.NewStore(), trees: st, project: r.project, log: quietLogger(), now: time.Now}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project, outbox: ob, log: quietLogger()}

	prompts := len(conn.Prompts())
	lost := w.launchSelectedTask(ctx, snapshot, slot)
	testwait.Returns(t, "the launch whose answer was lost to settle", m.Wait)
	saved, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, task, custodyTestAttempt)
	if !errors.Is(lost, io.ErrUnexpectedEOF) || err != nil || !found || saved.Launch != 1 || saved.Session != "" || saved.ProcessGeneration != 0 ||
		client.binding.BindingID != saved.BindingID || client.binding.Session != held.Session || len(conn.Prompts()) != prompts {
		t.Fatalf("lost answer: %v, local launch %+v (found %t, %v), Dispatch binding %+v, new prompts %d",
			lost, saved, found, err, client.binding, len(conn.Prompts())-prompts)
	}
	r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	if _, err := endClaim(ctx, m, supervise.RequestEnd{Claim: worker, Reason: "the worker ends after the lost answer"}); err != nil {
		t.Fatal(err)
	}
	testwait.Returns(t, "the end to settle", m.Wait)
	if c := m.Claim(); c.State != supervise.StateQueued || c.Locator != nil || !c.HoldsSession(held.Session) {
		t.Fatalf("after the end the worker is %s with locator %v and session %q, want it queued with no process and session %q", c.State, c.Locator, c.Session, held.Session)
	}

	snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{
		Number: 1, BindingID: client.binding.BindingID, Session: client.binding.Session, Agent: agent, Placement: &place,
	}}
	spawns, resumes := len(r.rt.CallsOf("Spawn")), len(r.rt.CallsOf("Resume"))
	for range 4 {
		r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
		if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
			t.Fatal(err)
		}
		testwait.Returns(t, "the pass to settle", m.Wait)
	}
	starts := r.rt.CallsOf("Resume")[resumes:]
	bound, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, task, custodyTestAttempt)
	if len(r.rt.CallsOf("Spawn")) != spawns || len(starts) != 1 || err != nil || !found || bound.Launch != 1 ||
		bound.BindingID != saved.BindingID || bound.Session != held.Session || bound.ProcessGeneration != held.Generation+1 ||
		bound.ProcessGeneration != m.Claim().Generation {
		t.Fatalf("after four passes, resumed %d times and spawned %d times, with launch %+v (found %t, %v); want one resume of %q on the original binding",
			len(starts), len(r.rt.CallsOf("Spawn"))-spawns, bound, found, err, held.Session)
	}
	if resumed := cmp.Or(starts[0].Spec.ResumeSessionID, starts[0].Spec.ResumeSession); resumed != held.Session {
		t.Fatalf("resumed %q, want %q", resumed, held.Session)
	}
}

type lostTaskConfirmation struct {
	taskConfirmationTestClient
	dispatch.RunReports
	binding report.Binding
}

func (c *lostTaskConfirmation) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	if c.binding.BindingID != "" && (binding.BindingID != c.binding.BindingID || binding.Session != c.binding.Session) {
		return report.Confirmation{}, &dispatch.Error{Status: http.StatusConflict}
	}
	confirmed, err := c.taskConfirmationTestClient.ConfirmTaskLaunch(ctx, issue, attempt, number, binding)
	if err == nil && c.binding.BindingID == "" {
		c.binding = binding
		return report.Confirmation{}, io.ErrUnexpectedEOF
	}
	return confirmed, err
}

func recordReadyTaskLaunch(t *testing.T, st *store.Store, worker supervise.Claim, definition dispatch.WorkflowTask, placement *report.Placement) dispatch.WorkflowAttempt {
	t.Helper()
	ctx := t.Context()
	const priorAttempt = "29abebe8-06c5-4da2-8bba-034ba682eb19"
	take, err := st.ReserveTaskTake(ctx, worker.Issue, definition.ID, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, priorAttempt); err != nil {
		t.Fatal(err)
	}
	identity := claim.TaskLaunch{Issue: worker.Issue, Task: definition.ID, Attempt: priorAttempt, Launch: 1}
	launch, err := st.ReserveTaskLaunch(ctx, identity, take.TeamRun, worker.Token)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.BindTaskProcess(ctx, launch, worker.Generation); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskSession(ctx, launch, worker.Session); err != nil {
		t.Fatal(err)
	}
	return dispatch.WorkflowAttempt{
		ID: launch.Attempt, TaskKey: launch.Task, TeamRun: launch.TeamRun, Current: true, Definition: definition,
		Launches: []dispatch.WorkflowLaunch{{Number: launch.Launch, Session: worker.Session, Agent: definition.Agent, Placement: placement}},
		Report: &report.Receipt{ID: "previous-workspace-receipt", Issue: launch.Issue, Run: launch.Attempt, Launch: launch.Launch,
			Session: worker.Session, Status: report.Accepted},
	}
}

func TestTaskSessionReuseKeepsTheActualRepositoryRoleType(t *testing.T) {
	t.Parallel()
	const role claim.Role = "checker"
	const model = "test-provider/model"
	builder := specs{
		models: []string{model},
		repositoryRoles: func(context.Context, ghrepo.Repository, string) ([]stepplan.PlanRole, error) {
			return []stepplan.PlanRole{{Name: string(role), Type: stepplan.TypeTesting, Model: model}}, nil
		},
	}
	launch := taskLaunchSpec{
		Definition: dispatch.WorkflowTask{Role: string(role)},
		Placement:  report.Placement{Repository: "acme/widgets"},
	}
	for _, recorded := range []string{"testing", "implementation", ""} {
		worker := supervise.Claim{Issue: custodyTestIssue, Role: role, SessionRun: supervise.SessionRun{WorkerModel: model, RoleType: recorded}}
		reason, roleType, err := taskSessionMismatch(t.Context(), builder, worker, role, launch, model)
		if err != nil {
			t.Fatal(err)
		}
		if recorded == "testing" {
			if reason != "" || roleType != recorded {
				t.Fatalf("compatible session with type %q: reason %q, type %q", recorded, reason, roleType)
			}
		} else if reason == "" || roleType != "" {
			t.Fatalf("session with type %q would be reused: reason %q, type %q", recorded, reason, roleType)
		}
	}
}

type reuseModelSpecs struct{ specs }

func (s reuseModelSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	launch, found := taskLaunchFrom(ctx)
	if !found {
		return runtime.SpawnSpec{}, errors.New("missing exact task model input")
	}
	repo, err := ghrepo.Parse("task placement repository", launch.Placement.Repository)
	if err != nil {
		return runtime.SpawnSpec{}, err
	}
	role, err := s.resolveTaskRole(ctx, c, launch, repo, "")
	return runtime.SpawnSpec{Model: role.def.Model, Backend: runtime.Backend(role.def.Backend), Repository: repo}, err
}

type holdReuseConfirmation struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	team      string
	placement report.Placement
	entered   chan report.Binding
	proceed   chan struct{}
	first     sync.Once
	failure   error
}

func (c *holdReuseConfirmation) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	if issue != custodyTestIssue || attempt != custodyTestAttempt || number != 1 || binding.TeamRun != c.team ||
		binding.BindingID == "" || binding.ReadinessRevision != 6 || binding.AgentKey != "same-worker" || binding.Start != 0 ||
		binding.Repository != c.placement.Repository {
		return report.Confirmation{}, fmt.Errorf("confirmation did not use the selected attempt's exact fence: %+v", binding)
	}
	c.first.Do(func() { c.entered <- binding })
	select {
	case <-c.proceed:
		if c.failure != nil {
			return report.Confirmation{}, c.failure
		}
		return report.Confirmation{Placement: &c.placement}, nil
	case <-ctx.Done():
		return report.Confirmation{}, ctx.Err()
	}
}
