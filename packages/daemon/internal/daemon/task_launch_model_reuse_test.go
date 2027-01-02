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
	"slices"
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
	const noProvider, otherProvider = "old-model", "new-provider/old-model"
	models := []string{firstModel, changedModel, noProvider, otherProvider}
	const repo = "acme/widgets"
	for _, tc := range []struct {
		name, model                                          string
		reuse, confirmed, transportLost, endsWhileConfirming bool
		missingWorkspace, differentWorkspace                 bool
	}{
		{name: "compatible worker keeps its process", model: firstModel, reuse: true},
		{name: "the same model without its provider keeps the process", model: noProvider, reuse: true},
		{name: "different model needs a fresh process", model: changedModel},
		{name: "a model of the same name at another provider needs a fresh process", model: otherProvider},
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
			r.sup.deps.Specs = reuseModelSpecs{specs{models: models}}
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
			resolved, err := (specs{models: models}).resolveTaskRole(ctx, held, taskLaunchSpec{Definition: definition}, *held.WorkingRepository, "")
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

type searchesThatProveAbsence struct{ *launchSearches }

func (searchesThatProveAbsence) TaskProcessMissProvesAbsence() bool { return true }

// TestATaskThatNeedsAnotherSessionDoesNotStartInTheSessionAnEndKept gives an agent's next task another model or role
// after an end that kept the worker's session. The task starts in a fresh session. A launch that did not finish is
// searched for its process first. A task that names the model of the session without its provider resumes the session.
func TestATaskThatNeedsAnotherSessionDoesNotStartInTheSessionAnEndKept(t *testing.T) {
	t.Parallel()
	const firstModel, changedModel, noProvider = "old-provider/old-model", "new-provider/new-model", "old-model"
	const repo, agent, task = "acme/widgets", "same-worker", "build"
	planRoles := func(context.Context, ghrepo.Repository, string) ([]stepplan.PlanRole, error) {
		return []stepplan.PlanRole{{Name: "builder", Type: stepplan.TypeImplementation, Model: firstModel},
			{Name: "checker", Type: stepplan.TypeTesting, Model: firstModel}}, nil
	}
	const stop, end, unfinished, standing = "stop", "end", "unfinished", "standing"
	for _, tc := range []struct {
		name                string
		how                 string
		firstRole, nextRole claim.Role
		nextModel           string
		resumes             bool
	}{
		{name: "the same model without its provider, after the end of an idle release or a move", how: end, firstRole: claim.RoleImplementer, nextRole: claim.RoleImplementer, nextModel: noProvider, resumes: true},
		{name: "another model, after a stop on request", how: stop, firstRole: claim.RoleImplementer, nextRole: claim.RoleImplementer, nextModel: changedModel},
		{name: "another model, after the end of an idle release or a move", how: end, firstRole: claim.RoleImplementer, nextRole: claim.RoleImplementer, nextModel: changedModel},
		{name: "another role of the same agent, after a stop on request", how: stop, firstRole: "builder", nextRole: "checker", nextModel: firstModel},
		{name: "an unfinished launch whose process the search proves absent", how: unfinished, firstRole: claim.RoleImplementer, nextRole: claim.RoleImplementer, nextModel: changedModel},
		{name: "an unfinished launch whose process the search finds", how: standing, firstRole: claim.RoleImplementer, nextRole: claim.RoleImplementer, nextModel: changedModel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
			r.sup.deps.Specs = reuseModelSpecs{specs{models: []string{firstModel, changedModel, noProvider}, repositoryRoles: planRoles}}
			searches := &launchSearches{Runtime: r.rt}
			r.sup.deps.Runtime = searchesThatProveAbsence{searches}
			_, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
			if err != nil {
				t.Fatal(err)
			}
			worker, err := claim.AgentToken(r.project, custodyTestIssue, agent)
			if err != nil {
				t.Fatal(err)
			}
			issuePlace := report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: repo}
			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 5)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			admitted := supervise.Claim{Token: worker, Project: r.project, Issue: custodyTestIssue, Tree: custodyTestIssue,
				Role: tc.firstRole, State: supervise.StateQueued}
			lingering := tc.how == unfinished || tc.how == standing
			if lingering {
				admitted.State, admitted.Generation = supervise.StateLaunching, 2
				admitted.Session, admitted.SessionFile = "ses-implementer", "/sessions/implementer.jsonl"
				admitted.SessionRun = supervise.SessionRun{WorkerModel: firstModel, Backend: runtime.BackendOmp, Role: tc.firstRole}
			}
			prior, _, err := createPinnedForTest(t, r.sup, ctx, admitted)
			if err != nil {
				t.Fatal(err)
			}
			var attempts []dispatch.WorkflowAttempt
			kept := prior.Claim()
			if lingering {
				launch, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: task, Attempt: custodyTestAttempt, Launch: 1}, take.TeamRun, worker)
				if err != nil {
					t.Fatal(err)
				}
				if err := st.BindTaskProcess(ctx, launch, admitted.Generation); err != nil {
					t.Fatal(err)
				}
				if !kept.UnfinishedLaunch() || kept.Session == "" {
					t.Fatalf("the claim is %s with locator %v and session %q, want an unfinished launch that holds a session", kept.State, kept.Locator, kept.Session)
				}
			} else {
				r.conns.Register(worker, fake.NewConn())
				priorTask := dispatch.WorkflowTask{ID: "previous", Role: string(tc.firstRole), Type: "implementation", Agent: agent, Model: firstModel, Repository: repo}
				if err := prior.Handle(withTaskLaunch(ctx, taskLaunchSpec{Definition: priorTask, Placement: issuePlace}), supervise.RequestSpawn{Claim: worker}); err != nil {
					t.Fatal(err)
				}
				r.sayReady(worker, prior)
				held := prior.Claim()
				if err := prior.Handle(ctx, supervise.StreamAnswered{Claim: worker, Generation: held.Generation, Model: firstModel}); err != nil {
					t.Fatal(err)
				}
				attempts = append(attempts, recordReadyTaskLaunch(t, st, held, priorTask, &issuePlace))
				r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
				var ending supervise.Event = supervise.RequestStop{Claim: worker, By: supervise.AskedByOperator, Asked: true}
				if tc.how == end {
					ending = supervise.RequestEnd{Claim: worker, Reason: "the idle worker's pod is released"}
				}
				if err := prior.Handle(ctx, ending); err != nil {
					t.Fatalf("end the ready worker by %T: %v", ending, err)
				}
				testwait.Returns(t, "the end to settle", prior.Wait)
				kept = prior.Claim()
				if kept.State != supervise.StateQueued || kept.Locator != nil || kept.Session != held.Session || kept.Session == "" ||
					!kept.ProcessEndedAt().IsZero() || kept.Role != tc.firstRole {
					t.Fatalf("the %T left the worker %s with locator %v, session %q, role %s and process end %v; want it queued, with no process and no recorded end, keeping session %q and role %s",
						ending, kept.State, kept.Locator, kept.Session, kept.Role, kept.ProcessEndedAt(), held.Session, tc.firstRole)
				}
			}
			searches.standing.Store(tc.how == standing)
			before := len(r.rt.Calls())

			definition := dispatch.WorkflowTask{ID: task, Role: string(tc.nextRole), Type: "implementation", Agent: agent, Model: tc.nextModel, Repository: repo}
			attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: task, TeamRun: take.TeamRun, Definition: definition, Current: true}
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Attempts: append([]dispatch.WorkflowAttempt{attempt}, attempts...)}
			slot := dispatch.WorkflowTaskSlot{ID: task, Key: task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, ReadinessRevision: 6, LaunchReady: true}
			client := &holdReuseConfirmation{team: take.TeamRun, placement: issuePlace, entered: make(chan report.Binding, 1), proceed: make(chan struct{})}
			close(client.proceed)
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project, outbox: &outbox{supervisor: r.sup}}
			if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
				t.Fatalf("the launch pass: %v", err)
			}
			testwait.Returns(t, "the launch to settle", prior.Wait)

			var starts, stops []fake.Call
			for _, call := range r.rt.Calls()[before:] {
				switch call.Method {
				case "Spawn", "Resume":
					starts = append(starts, call)
				case "Stop":
					stops = append(stops, call)
				}
			}
			started := make([]string, 0, len(starts))
			for _, call := range starts {
				started = append(started, fmt.Sprintf("%s of model %s as role %s at generation %d resuming session %q (file %q)",
					call.Method, call.Spec.Model, call.Spec.Role, call.Spec.Generation, cmp.Or(call.Spec.ResumeSessionID, call.Spec.ResumeSession), call.Spec.ResumeSessionFile))
			}
			now := prior.Claim()
			if lingering && !slices.Equal(searches.searched, []uint64{admitted.Generation}) {
				t.Fatalf("the launch searched the generations %v for the unfinished launch's process, want generation %d searched once before the claim is judged; started %v",
					searches.searched, admitted.Generation, started)
			}
			if tc.how == standing {
				if len(starts) != 0 || len(stops) != 0 || now.Locator == nil || now.Locator.Incarnation != "standing" ||
					now.Session != kept.Session || now.Abandoned.Session != "" || now.Role != tc.firstRole {
					t.Fatalf("after the search found the unfinished launch's process the launch made %v and %d stops, and the claim holds %v with session %q (abandoned %q) as role %s; want the found process adopted, its session %q kept, and nothing started or stopped",
						started, len(stops), now.Locator, now.Session, now.Abandoned.Session, now.Role, kept.Session)
				}
				return
			}
			if tc.resumes {
				if len(starts) != 1 || starts[0].Method != "Resume" || cmp.Or(starts[0].Spec.ResumeSessionID, starts[0].Spec.ResumeSession) != kept.Session ||
					now.Session != kept.Session || now.Abandoned.Session != "" {
					t.Fatalf("the next task of model %s started %v and left session %q with %q abandoned; want one Resume of the kept session %q, which ran under model %s",
						tc.nextModel, started, now.Session, now.Abandoned.Session, kept.Session, firstModel)
				}
				return
			}
			if len(starts) != 1 || starts[0].Method != "Spawn" || starts[0].Spec.Model != tc.nextModel || starts[0].Spec.Role != tc.nextRole ||
				starts[0].Spec.ResumeSessionID != "" || starts[0].Spec.ResumeSessionFile != "" || starts[0].Spec.ResumeSession != "" {
				t.Fatalf("the next task of model %s as role %s started %v; want one fresh Spawn of that model and role, resuming no session: the kept session %q ran under model %s as role %s",
					tc.nextModel, tc.nextRole, started, kept.Session, firstModel, tc.firstRole)
			}
			if len(stops) != 0 {
				t.Fatalf("the launch stopped %d processes, want none: the kept session had no process", len(stops))
			}
			if now.Role != tc.nextRole || now.Abandoned.Session != kept.Session {
				t.Fatalf("after the fresh start the claim runs as role %s and abandoned session %q, want role %s and the kept session %q abandoned",
					now.Role, now.Abandoned.Session, tc.nextRole, kept.Session)
			}
			bound, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, task, custodyTestAttempt)
			if err != nil || !found || bound.Session == kept.Session || bound.ProcessGeneration != starts[0].Spec.Generation {
				t.Fatalf("the next task's launch is %+v (found %t, %v), want it bound to the fresh process at generation %d and to no kept session",
					bound, found, err, starts[0].Spec.Generation)
			}
		})
	}
}

// TestATaskOfAnotherRoleOfTheSameAgentStartsInASessionOfItsOwn gives one agent tasks of two roles on one model. A
// session keeps the prompt and the GitHub App of the role that it started with, so a task of another role starts a
// fresh one. A joiner task runs as an implementer, and an owner task of the architect runs as the architect.
func TestATaskOfAnotherRoleOfTheSameAgentStartsInASessionOfItsOwn(t *testing.T) {
	t.Parallel()
	implementing := roleSessionTask("previous", "implementer", "same-worker")
	for _, tc := range []struct {
		name        string
		agent       string
		role        claim.Role
		first, next dispatch.WorkflowTask
		stop, reuse bool
		want        claim.Role
	}{
		{name: "a reviewer task after the implementer's session that an end kept", agent: "same-worker", role: claim.RoleImplementer,
			first: implementing, next: roleSessionTask("check", "reviewer", "same-worker"), stop: true, want: claim.RoleReviewer},
		{name: "a reviewer task after the implementer's ready session", agent: "same-worker", role: claim.RoleImplementer,
			first: implementing, next: roleSessionTask("check", "reviewer", "same-worker"), want: claim.RoleReviewer},
		{name: "a joiner task in the implementer's ready session", agent: "same-worker", role: claim.RoleImplementer,
			first: implementing, next: roleSessionTask("join", "joiner", "same-worker"), reuse: true, want: claim.RoleImplementer},
		{name: "the architect's own acceptance task in its ready session", agent: string(claim.RoleArchitect), role: claim.RoleArchitect,
			first: roleSessionTask("design", "architect", "owner"), next: roleSessionTask("accept", "acceptance", "owner"), reuse: true, want: claim.RoleArchitect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRoleSessionRig(t, tc.agent, tc.role, tc.first)
			held := g.m.Claim()
			if tc.stop {
				if err := g.m.Handle(g.ctx, supervise.RequestStop{Claim: g.worker, By: supervise.AskedByOperator, Asked: true}); err != nil {
					t.Fatalf("stop the ready worker on request: %v", err)
				}
				testwait.Returns(t, "the stop to settle", g.m.Wait)
			}
			mark, stops, prompts := movedTaskMark(g.r.rt), len(g.r.rt.CallsOf("Stop")), len(g.conn.Prompts())
			const attempt = "8c0d6e1e-4f0b-4b8a-9d11-5a1f4d0a7e21"
			team := g.take(tc.next.ID, attempt)
			g.pass(team, tc.next.ID, attempt, tc.next, nil, g.previous)
			starts, stopped, now := movedTaskStarts(g.r.rt, mark), len(g.r.rt.CallsOf("Stop"))-stops, g.m.Claim()
			if tc.reuse {
				if len(starts) != 0 || stopped != 0 || len(g.conn.Prompts()) != prompts+1 || now.Session != held.Session || now.Role != tc.want {
					t.Fatalf("the %s task %s started %s and stopped %d processes, and the session %q got %d prompts; want the ready session %q of role %s to take it, with nothing started or stopped",
						tc.next.Role, tc.next.ID, roleSessionStarts(starts), stopped, now.Session, len(g.conn.Prompts())-prompts, held.Session, tc.want)
				}
				return
			}
			wantStops := 1
			if tc.stop {
				wantStops = 0
			}
			if len(starts) != 1 || starts[0].Method != "Spawn" || starts[0].Spec.Role != tc.want || starts[0].Spec.ResumeSessionID != "" ||
				starts[0].Spec.ResumeSessionFile != "" || starts[0].Spec.ResumeSession != "" || stopped != wantStops || len(g.conn.Prompts()) != prompts {
				t.Fatalf("the %s task after the session %q of role %s started %s, stopped %d processes and gave that session %d prompts; want one fresh Spawn as role %s, %d stops and no prompt",
					tc.next.Role, held.Session, held.Role, roleSessionStarts(starts), stopped, len(g.conn.Prompts())-prompts, tc.want, wantStops)
			}
			if now.Role != tc.want || now.Abandoned.Session != held.Session {
				t.Fatalf("after the fresh start the claim runs as role %s and abandoned session %q, want role %s and session %q abandoned",
					now.Role, now.Abandoned.Session, tc.want, held.Session)
			}
		})
	}
}

// TestAnAgentOfTwoRolesStartsAFreshSessionAtEachChangeOfRole runs an implementer task, a reviewer task and an
// implementer task again on one agent. Each change of role starts one fresh session, and no later pass replaces it.
func TestAnAgentOfTwoRolesStartsAFreshSessionAtEachChangeOfRole(t *testing.T) {
	t.Parallel()
	g := newRoleSessionRig(t, "same-worker", claim.RoleImplementer, roleSessionTask("previous", "implementer", "same-worker"))
	others := []dispatch.WorkflowAttempt{g.previous}
	for i, step := range []struct {
		attempt string
		task    dispatch.WorkflowTask
	}{
		{"0e3b9a52-1f43-4c55-8a0e-7c2d9b6f1a01", roleSessionTask("check", "reviewer", "same-worker")},
		{"0e3b9a52-1f43-4c55-8a0e-7c2d9b6f1a02", roleSessionTask("rebuild", "implementer", "same-worker")},
	} {
		held := g.m.Claim()
		mark := movedTaskMark(g.r.rt)
		team := g.take(step.task.ID, step.attempt)
		g.pass(team, step.task.ID, step.attempt, step.task, nil, others...)
		starts, now := movedTaskStarts(g.r.rt, mark), g.m.Claim()
		want := claim.Role(step.task.Role)
		if len(starts) != 1 || starts[0].Method != "Spawn" || starts[0].Spec.Role != want || starts[0].Spec.ResumeSessionFile != "" ||
			starts[0].Spec.ResumeSessionID != "" || now.Role != want || now.Abandoned.Session != held.Session {
			t.Fatalf("step %d, the %s task after the session %q of role %s, started %s and left the claim as role %s with session %q abandoned; want one fresh Spawn as role %s, the claim of that role, and the earlier session abandoned",
				i+1, want, held.Session, held.Role, roleSessionStarts(starts), now.Role, now.Abandoned.Session, want)
		}
		fresh := now.Generation
		for _, ev := range []supervise.Event{
			supervise.RequestRegister{Claim: g.worker, Generation: fresh, Session: fmt.Sprintf("ses-step-%d", i+1),
				SessionFile: fmt.Sprintf("/sessions/step-%d.jsonl", i+1), PluginContract: api.DaemonAPIVersion()},
			supervise.RequestReady{Claim: g.worker, Generation: fresh, Session: fmt.Sprintf("ses-step-%d", i+1)},
		} {
			if err := g.m.Handle(g.ctx, ev); err != nil {
				t.Fatalf("step %d, handle %T at generation %d: %v", i+1, ev, fresh, err)
			}
		}
		launch, found, err := g.st.LatestTaskLaunch(g.ctx, custodyTestIssue, step.task.ID, step.attempt)
		if err != nil || !found {
			t.Fatalf("the launch of step %d: found %t, %v", i+1, found, err)
		}
		launches := []dispatch.WorkflowLaunch{{Number: launch.Launch, Agent: "same-worker", Placement: &g.place}}
		again := movedTaskMark(g.r.rt)
		g.pass(team, step.task.ID, step.attempt, step.task, launches, others...)
		if repeated := movedTaskStarts(g.r.rt, again); len(repeated) != 0 {
			t.Fatalf("step %d, the next pass of the same task started %s, want none: its fresh session runs as its role", i+1, roleSessionStarts(repeated))
		}
		pending := g.m.Claim().Pending
		if pending == nil || pending.TaskLaunch == nil || *pending.TaskLaunch != launch.TaskLaunch {
			t.Fatalf("step %d, the fresh session holds %+v, want the task's launch %+v", i+1, pending, launch.TaskLaunch)
		}
		session := g.m.Claim().Session
		for _, ev := range []supervise.Event{
			supervise.StreamTurnStart{Claim: g.worker, DeliveryID: pending.ID},
			supervise.StreamTurnEnd{Claim: g.worker},
			supervise.StreamPromptResult{Claim: g.worker, DeliveryID: pending.ID, AgentInvoked: true},
		} {
			if err := g.m.Handle(g.ctx, ev); err != nil {
				t.Fatalf("step %d, handle %T: %v", i+1, ev, err)
			}
		}
		testwait.Returns(t, "the turn to end", g.m.Wait)
		others = append(others, dispatch.WorkflowAttempt{ID: step.attempt, TaskKey: step.task.ID, TeamRun: team, Current: true, Definition: step.task,
			Launches: []dispatch.WorkflowLaunch{{Number: launch.Launch, Session: session, Agent: "same-worker", Placement: &g.place}},
			Report: &report.Receipt{ID: "report-" + step.task.ID, Issue: custodyTestIssue, Run: step.attempt, Launch: launch.Launch,
				Session: session, Status: report.Accepted}})
	}
}

// TestATaskOfAnotherRoleWaitsForATurnWhoseStartIsStillInTheInbox posts the start of a turn to the ready implementer.
// The launch of a review that reads the worker before its machine has decided that event must not stop it.
func TestATaskOfAnotherRoleWaitsForATurnWhoseStartIsStillInTheInbox(t *testing.T) {
	t.Parallel()
	const attempt = "0e3b9a52-1f43-4c55-8a0e-7c2d9b6f1a03"
	g := newRoleSessionRig(t, "same-worker", claim.RoleImplementer, roleSessionTask("previous", "implementer", "same-worker"))
	review := roleSessionTask("check", "reviewer", "same-worker")
	team := g.take(review.ID, attempt)
	reached, letGo := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(letGo) })
	t.Cleanup(release)
	g.r.sup.beforeDecision = func(token claim.Token, ev supervise.Event) {
		if _, starts := ev.(supervise.StreamTurnStart); starts && token == g.worker {
			close(reached)
			<-letGo
		}
	}
	if !g.r.sup.post(g.worker, supervise.StreamTurnStart{Claim: g.worker}) {
		t.Fatal("setup: the supervisor took no event for the worker")
	}
	testwait.Receive(t, "the start of the turn to reach the worker's machine", reached)
	mark, stops := movedTaskMark(g.r.rt), len(g.r.rt.CallsOf("Stop"))
	untouched := func(when string, want supervise.ClaimState) {
		t.Helper()
		g.pass(team, review.ID, attempt, review, nil, g.previous)
		if starts, stopped := movedTaskStarts(g.r.rt, mark), len(g.r.rt.CallsOf("Stop"))-stops; len(starts) != 0 || stopped != 0 || g.m.Claim().State != want {
			t.Fatalf("%s the launch of the review started %s, stopped the implementer %d times and left it %s; want no start, no stop and %s",
				when, roleSessionStarts(starts), stopped, g.m.Claim().State, want)
		}
	}
	untouched("while the start of the turn waits in the inbox,", supervise.StateReady)
	release()
	moveTurnDecided(t, g.r.sup, g.worker)
	untouched("during the turn,", supervise.StateWorking)
	if !g.r.sup.post(g.worker, supervise.StreamTurnEnd{Claim: g.worker}) {
		t.Fatal("the supervisor took no end of the turn")
	}
	moveTurnDecided(t, g.r.sup, g.worker)
	g.pass(team, review.ID, attempt, review, nil, g.previous)
	if starts := movedTaskStarts(g.r.rt, mark); len(starts) != 1 || starts[0].Method != "Spawn" || starts[0].Spec.Role != claim.RoleReviewer {
		t.Fatalf("after the turn the launch of the review started %s, want one fresh Spawn as role %s", roleSessionStarts(starts), claim.RoleReviewer)
	}
}

// TestATaskOfAnotherRoleIsReadAgainAfterATurnThatNoTaskStarted begins a turn of the implementer after the review's launch
// was confirmed. Nobody reports the end of a turn that a direct message started, so each pass that meets the turn has to
// ask for the next read.
func TestATaskOfAnotherRoleIsReadAgainAfterATurnThatNoTaskStarted(t *testing.T) {
	t.Parallel()
	const attempt = "3c5d1f60-7a2e-4b0c-9a7d-51e0b6c2d804"
	g := newRoleSessionRig(t, "same-worker", claim.RoleImplementer, roleSessionTask("previous", "implementer", "same-worker"))
	review := roleSessionTask("check", "reviewer", "same-worker")
	team := g.take(review.ID, attempt)
	if _, err := g.st.Pool().Exec(g.ctx, "update issues set last_dispatch_seq = $2 where key = $1", custodyTestIssue, pacedLaunchRevision); err != nil {
		t.Fatal(err)
	}
	snapshot := &dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Status: "in_progress", Labeled: true, Revision: pacedLaunchRevision,
		Attempts: []dispatch.WorkflowAttempt{{ID: attempt, TaskKey: review.ID, TeamRun: team, Definition: review, Current: true}, g.previous},
		Tasks: []dispatch.WorkflowTaskSlot{{ID: review.ID, Key: review.ID, Role: review.Role, TeamRun: team, Attempt: attempt,
			LaunchReady: true, ReadinessRevision: pacedLaunchRevision}}}
	p := runPacedLaunchRig(t, g.st, snapshot, review.ID, func(ctx context.Context, p *pacedLaunchRig, read dispatch.WorkflowSnapshot) error {
		return p.w.launchSelectedTask(ctx, read, read.Tasks[0])
	})
	p.w.outbox.supervisor = g.r.sup
	reached, letGo := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(letGo) })
	t.Cleanup(release)
	g.r.sup.beforeDecision = func(token claim.Token, ev supervise.Event) {
		if _, starts := ev.(supervise.StreamTurnStart); starts && token == g.worker {
			close(reached)
			<-letGo
		}
	}
	p.dispatch.change(func() {
		p.dispatch.refuse = func(report.Binding) error {
			release()
			return nil
		}
	})
	if !g.r.sup.post(g.worker, supervise.StreamTurnStart{Claim: g.worker}) {
		t.Fatal("setup: the supervisor took no event for the worker")
	}
	testwait.Receive(t, "the start of the turn to reach the worker's machine", reached)
	mark, stops := movedTaskMark(g.r.rt), len(g.r.rt.CallsOf("Stop"))
	untouched := func(when string) {
		t.Helper()
		if starts, stopped := movedTaskStarts(g.r.rt, mark), len(g.r.rt.CallsOf("Stop"))-stops; len(starts) != 0 || stopped != 0 || g.m.Claim().State != supervise.StateWorking {
			t.Fatalf("%s the launch of the review started %s, stopped the implementer %d times and left it %s; want no start, no stop and %s",
				when, roleSessionStarts(starts), stopped, g.m.Claim().State, supervise.StateWorking)
		}
	}
	p.deliverSettled()
	if asked := p.dispatch.asked(); asked != 1 {
		t.Fatalf("premise: the first pass asked Dispatch for %d confirmations, want one before it met the turn", asked)
	}
	untouched("as the turn began,")
	p.nextPacedRead(1)
	untouched("at the read during the turn,")
	if !g.r.sup.post(g.worker, supervise.StreamTurnEnd{Claim: g.worker}) {
		t.Fatal("the supervisor took no end of the turn")
	}
	moveTurnDecided(t, g.r.sup, g.worker)
	g.r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	p.nextPacedRead(1)
	if starts := movedTaskStarts(g.r.rt, mark); len(starts) != 1 || starts[0].Method != "Spawn" || starts[0].Spec.Role != claim.RoleReviewer {
		t.Fatalf("at the read after the turn the launch of the review started %s, want one fresh Spawn as role %s", roleSessionStarts(starts), claim.RoleReviewer)
	}
}

func TestATaskOfAnotherRoleOnAWorkerWithNoSessionStartsInItsOwnRole(t *testing.T) {
	t.Parallel()
	const agent = "same-worker"
	for _, held := range []claim.Role{claim.RolePlanner, claim.RoleImplementer} {
		t.Run("the worker's last task ran as "+string(held), func(t *testing.T) {
			t.Parallel()
			task := dispatch.WorkflowTask{ID: "build", Role: string(claim.RolePlanner), Agent: agent, Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull}
			p := newPacedLaunchRig(t, task, func(s *dispatch.WorkflowSnapshot) { s.PullRequests = openPullAt(pacedLaunchHead) })
			worker := mustClaimToken(t, custodyTestIssue, claim.Role(agent))
			stored := supervise.Claim{Token: worker, Project: p.project, Tree: custodyTestIssue, Issue: custodyTestIssue, Role: held,
				State: supervise.StateQueued, Generation: 1}
			if _, err := p.st.PutClaim(p.ctx, stored); err != nil {
				t.Fatal(err)
			}
			if _, err := p.sup.restore(p.ctx, []supervise.Claim{stored}); err != nil {
				t.Fatal(err)
			}
			if err := p.deliver(); err != nil {
				t.Fatalf("the launch pass: %v", err)
			}
			spawns := p.rt.CallsOf("Spawn")
			if len(spawns) != 1 || spawns[0].Spec.Claim != worker {
				t.Fatalf("the pass spawned %d processes (%+v), want one of %s", len(spawns), spawns, worker)
			}
			if got := spawns[0].Spec.Role; got != claim.RolePlanner {
				t.Fatalf("the task of role %s started as role %s, with that role's prompt and GitHub App; want %s", claim.RolePlanner, got, claim.RolePlanner)
			}
		})
	}
}

const roleSessionRepo = "acme/widgets"

func roleSessionTask(id, role, agent string) dispatch.WorkflowTask {
	return dispatch.WorkflowTask{ID: id, Role: role, Agent: agent, Model: "test-provider/model", Repository: roleSessionRepo}
}

func roleSessionStarts(starts []fake.Call) string {
	described := make([]string, 0, len(starts))
	for _, call := range starts {
		described = append(described, fmt.Sprintf("%s as role %s at generation %d resuming session %q (file %q)",
			call.Method, call.Spec.Role, call.Spec.Generation, cmp.Or(call.Spec.ResumeSessionID, call.Spec.ResumeSession), call.Spec.ResumeSessionFile))
	}
	return fmt.Sprintf("%v", described)
}

type roleSessionRig struct {
	t        *testing.T
	ctx      context.Context
	st       *store.Store
	r        *issueRig
	m        *supervise.Machine
	worker   claim.Token
	conn     *fake.Conn
	place    report.Placement
	previous dispatch.WorkflowAttempt
	w        *workflowRuntime
}

func newRoleSessionRig(t *testing.T, agent string, role claim.Role, first dispatch.WorkflowTask) *roleSessionRig {
	t.Helper()
	ctx := t.Context()
	g := &roleSessionRig{t: t, ctx: ctx, st: taskCustodyTestStore(t), r: newIssueRig(t),
		place: report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: roleSessionRepo}}
	g.r.sup.store, g.r.sup.deps.Store = g.st, g.st
	g.r.sup.deps.TaskClaim, g.r.sup.deps.TaskProcessHeld = g.st.HasTaskClaim, g.st.TaskProcessHeld
	g.r.sup.deps.Specs = reuseModelSpecs{specs{models: []string{first.Model}}}
	_, err := g.st.OpenTreeLifecycle(ctx, g.r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	if g.worker, err = claim.AgentToken(g.r.project, custodyTestIssue, claim.Agent(taskSlotName(agent))); err != nil {
		t.Fatal(err)
	}
	if g.m, _, err = createPinnedForTest(t, g.r.sup, ctx, supervise.Claim{Token: g.worker, Project: g.r.project, Issue: custodyTestIssue,
		Tree: custodyTestIssue, Role: role, State: supervise.StateQueued}); err != nil {
		t.Fatal(err)
	}
	g.conn = fake.NewConn()
	g.r.conns.Register(g.worker, g.conn)
	if err := g.m.Handle(withTaskLaunch(ctx, taskLaunchSpec{Definition: first, Placement: g.place}), supervise.RequestSpawn{Claim: g.worker}); err != nil {
		t.Fatal(err)
	}
	g.r.sayReady(g.worker, g.m)
	held := g.m.Claim()
	if err := g.m.Handle(ctx, supervise.StreamAnswered{Claim: g.worker, Generation: held.Generation, Model: first.Model}); err != nil {
		t.Fatal(err)
	}
	if held.State != supervise.StateReady || held.Session == "" || held.SessionRun.Role != role {
		t.Fatalf("the first worker is %s with session %q, its session running as role %q; want it ready, in a session of role %s", held.State, held.Session, held.SessionRun.Role, role)
	}
	g.previous = recordReadyTaskLaunch(t, g.st, held, first, &g.place)
	g.r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	g.w = &workflowRuntime{pool: g.st.Pool(), bootStore: g.st, dispatch: &roleTaskConfirmation{placement: g.place}, dispatchProject: "LEGION",
		projectID: g.r.project, outbox: &outbox{supervisor: g.r.sup}}
	return g
}

func (g *roleSessionRig) take(task, attempt string) string {
	g.t.Helper()
	take, err := g.st.ReserveTaskTake(g.ctx, custodyTestIssue, task, 5)
	if err != nil {
		g.t.Fatal(err)
	}
	if err := g.st.RecordTaskTake(g.ctx, take, attempt); err != nil {
		g.t.Fatal(err)
	}
	return take.TeamRun
}

func (g *roleSessionRig) pass(team, task, attempt string, definition dispatch.WorkflowTask, launches []dispatch.WorkflowLaunch, others ...dispatch.WorkflowAttempt) {
	g.t.Helper()
	current := dispatch.WorkflowAttempt{ID: attempt, TaskKey: task, TeamRun: team, Definition: definition, Current: true, Launches: launches}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Attempts: append([]dispatch.WorkflowAttempt{current}, others...)}
	slot := dispatch.WorkflowTaskSlot{ID: task, Key: task, TeamRun: team, Attempt: attempt, ReadinessRevision: 6, LaunchReady: true}
	g.r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	if err := g.w.launchSelectedTask(g.ctx, snapshot, slot); err != nil {
		g.t.Fatalf("the launch pass of %s: %v", task, err)
	}
	testwait.Returns(g.t, "the launch to settle", g.m.Wait)
}

type roleTaskConfirmation struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	placement report.Placement
}

func (c *roleTaskConfirmation) ConfirmTaskLaunch(_ context.Context, issue, _ string, _ uint64, binding report.Binding) (report.Confirmation, error) {
	if issue != custodyTestIssue || binding.BindingID == "" || binding.TeamRun == "" {
		return report.Confirmation{}, &dispatch.Error{Status: http.StatusConflict}
	}
	return report.Confirmation{Placement: &c.placement}, nil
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
	testRetryAfterLostTaskConfirmation(t, lostConfirmationRetry{})
}

func TestFreshRetryAfterLostTaskConfirmation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		lostConfirmationRetry
	}{
		{name: "fresh retry with a recorded session", lostConfirmationRetry: lostConfirmationRetry{retry: true, fresh: true, recorded: true}},
		{name: "fresh retry after the worker dies", lostConfirmationRetry: lostConfirmationRetry{retry: true, fresh: true}},
		{name: "plain retry after the worker dies", lostConfirmationRetry: lostConfirmationRetry{retry: true}},
		{name: "fresh retry refused while the worker lives", lostConfirmationRetry: lostConfirmationRetry{retry: true, fresh: true, alive: true}},
		{name: "fresh retry already saved when the daemon restarts", lostConfirmationRetry: lostConfirmationRetry{retry: true, fresh: true, restart: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testRetryAfterLostTaskConfirmation(t, tc.lostConfirmationRetry)
		})
	}
}

type lostConfirmationRetry struct {
	retry, fresh, alive, recorded, restart bool
}

func testRetryAfterLostTaskConfirmation(t *testing.T, tc lostConfirmationRetry) {
	t.Helper()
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
	if !tc.alive {
		r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
		if _, err := endClaim(ctx, m, supervise.RequestEnd{Claim: worker, Reason: "the worker ends after the lost answer"}); err != nil {
			t.Fatal(err)
		}
		testwait.Returns(t, "the end to settle", m.Wait)
		if c := m.Claim(); c.State != supervise.StateQueued || c.Locator != nil || !c.HoldsSession(held.Session) {
			t.Fatalf("after the end the worker is %s with locator %v and session %q, want it queued with no process and session %q", c.State, c.Locator, c.Session, held.Session)
		}
	}
	if tc.recorded {
		if err := st.RecordTaskSession(ctx, saved, held.Session); err != nil {
			t.Fatal(err)
		}
	}
	if tc.retry {
		c := m.Claim()
		issues, err := st.TaskRetryIssues(ctx, c.Token)
		if err != nil || !slices.Contains(issues, snapshot.Issue) || c.Pending != nil {
			t.Fatalf("retry discovery: issues %v, pending %v, error %v; want its issue with no bound delivery", issues, c.Pending, err)
		}
		if tc.alive {
			err := m.Handle(ctx, supervise.RequestAskedRetry{Claim: worker, FreshSession: true, By: supervise.AskedByOperator})
			var refused *supervise.RefusedError
			if !errors.As(err, &refused) {
				t.Fatalf("fresh retry of the live worker answered %v, want a refusal", err)
			}
		} else {
			retry := supervise.TaskRetry{Generation: c.Generation, StoppedRow: c.StoppedStartRow, Stopped: c.StopHolds(),
				Fresh: tc.fresh, By: supervise.AskedByOperator}
			if err := m.CheckTaskRetry(ctx, retry); err != nil {
				t.Fatal(err)
			}
			if err := m.PrepareTaskRetry(ctx, retry); err != nil {
				t.Fatal(err)
			}
		}
		stored, found, err := st.ReadClaim(ctx, worker)
		if err != nil || !found {
			t.Fatalf("read the worker after retry: found %t, %v", found, err)
		}
		if tc.fresh && !tc.alive {
			if stored.State != supervise.StateQueued || stored.Locator != nil || stored.Session != "" || stored.Abandoned.Session != held.Session {
				t.Fatalf("fresh retry of the dead worker did not save the abandoned session: %+v", stored)
			}
		} else if !stored.HoldsSession(held.Session) || stored.Abandoned.Session != "" ||
			tc.alive && (stored.Locator == nil || stored.Generation != held.Generation) {
			t.Fatalf("the retry changed the kept session or process: %+v", stored)
		}
		if tc.restart {
			loc := runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: worker,
				Incarnation: runtime.SandboxIncarnation("prepared-pod", stored.Generation),
				Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "prepared", PodUID: "prepared-pod",
					Container: runtime.IssuePodContainer, Generation: stored.Generation}}
			if err := st.BindPreparedTaskPod(ctx, saved, loc); err != nil {
				t.Fatal(err)
			}
			releaseTaskBindingAsV51(t, st, stored, saved)
			abandoned := saved
			abandoned.Session = stored.Abandoned.Session
			if err := st.EndLostTaskSession(ctx, abandoned, stored.Abandoned.At); !errors.Is(err, store.ErrTaskCustodyChanged) {
				t.Fatalf("retiring the confirmed session with an unproved prepared start returned %v", err)
			}
			prepared, err := st.ReadTaskLaunch(ctx, saved.TaskLaunch, saved.TeamRun)
			if err != nil || prepared.ProcessGeneration != 0 || prepared.PreparedPod == nil || prepared.EndedAt != nil {
				t.Fatalf("the rollback receipt was lost: launch %+v, error %v", prepared, err)
			}
			if err := st.ClearUnstartedTaskProcess(ctx, prepared, stored.Generation); err != nil {
				t.Fatal(err)
			}
			r.sup.stop()
			r = newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
			r.sup.deps.Specs = reuseModelSpecs{specs{models: []string{model}}}
			if _, err := r.sup.restore(ctx, []supervise.Claim{stored}); err != nil {
				t.Fatal(err)
			}
			var restored bool
			m, restored = r.sup.Machine(worker)
			if !restored {
				t.Fatal("the new daemon did not load the worker saved by the old daemon")
			}
			w = &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project, outbox: ob, log: quietLogger()}
			ob.supervisor = r.sup
		}
	}

	snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{
		Number: 1, BindingID: client.binding.BindingID, Session: client.binding.Session, Agent: agent, Placement: &place,
	}}
	spawns, resumes := len(r.rt.CallsOf("Spawn")), len(r.rt.CallsOf("Resume"))
	for range 4 {
		if !tc.alive {
			r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
		}
		if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
			t.Fatal(err)
		}
		testwait.Returns(t, "the pass to settle", m.Wait)
		snapshot.Attempts[0].Launches[0].Retired = client.retirements > 0
	}
	newSpawns, newResumes := r.rt.CallsOf("Spawn")[spawns:], r.rt.CallsOf("Resume")[resumes:]
	bound, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, task, custodyTestAttempt)
	if err != nil || !found {
		t.Fatalf("read the launch after four passes: found %t, %v", found, err)
	}
	switch {
	case tc.alive:
		if client.retirements != 0 || len(newSpawns) != 0 || len(newResumes) != 0 || bound.EndedAt != nil ||
			bound.BindingID != saved.BindingID || bound.ProcessGeneration != held.Generation || !m.Claim().HoldsSession(held.Session) {
			t.Fatalf("the refused retry changed the live launch: retired %d, spawned %d, resumed %d, launch %+v",
				client.retirements, len(newSpawns), len(newResumes), bound)
		}
	case tc.fresh:
		if client.retirements != 1 || len(newSpawns) != 1 || len(newResumes) != 0 ||
			bound.Launch != 2 || bound.BindingID == saved.BindingID || bound.ProcessGeneration != held.Generation+1 {
			t.Fatalf("after a fresh retry and four passes: retired %d, spawned %d, resumed %d; launch %d generation %d session %q ended %v; want one retirement and one fresh start",
				client.retirements, len(newSpawns), len(newResumes), bound.Launch, bound.ProcessGeneration, bound.Session, bound.EndedAt)
		}
		ended, err := st.ReadTaskLaunch(ctx, saved.TaskLaunch, saved.TeamRun)
		if err != nil || ended.EndedAt == nil || ended.Session != held.Session || ended.BindingID != saved.BindingID {
			t.Fatalf("the original launch was not durably ended with the abandoned session: %+v, %v", ended, err)
		}
	default:
		if client.retirements != 0 || len(newSpawns) != 0 || len(newResumes) != 1 || bound.Launch != 1 ||
			bound.BindingID != saved.BindingID || bound.Session != held.Session || bound.ProcessGeneration != held.Generation+1 ||
			bound.ProcessGeneration != m.Claim().Generation {
			t.Fatalf("after four passes, retired %d, spawned %d, resumed %d, with launch %+v; want one resume of %q on the original binding",
				client.retirements, len(newSpawns), len(newResumes), bound, held.Session)
		}
		if resumed := cmp.Or(newResumes[0].Spec.ResumeSessionID, newResumes[0].Spec.ResumeSession); resumed != held.Session {
			t.Fatalf("resumed %q, want %q", resumed, held.Session)
		}
	}
}

type lostTaskConfirmation struct {
	taskConfirmationTestClient
	dispatch.RunReports
	binding     report.Binding
	retirements int
}

func (c *lostTaskConfirmation) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	if number == 2 && c.retirements == 1 && binding.Session == "" && binding.BindingID != c.binding.BindingID {
		return c.taskConfirmationTestClient.ConfirmTaskLaunch(ctx, issue, attempt, 1, binding)
	}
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

func (c *lostTaskConfirmation) RetireReportLaunch(_ context.Context, issue, attempt string, number uint64) (report.Retirement, error) {
	if issue != custodyTestIssue || attempt != custodyTestAttempt || number != 1 {
		return report.Retirement{}, &dispatch.Error{Status: http.StatusConflict}
	}
	c.retirements++
	return report.Retirement{}, nil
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

func TestImportedSessionSurvivesARefusedStart(t *testing.T) {
	t.Parallel()
	const role claim.Role = "checker"
	const model, session = "test-provider/model", "ses-old"
	for _, tc := range []struct {
		name                                                string
		refusals                                            int
		plan, resume, applied                               bool
		servedType, queuedType, recordedType, answeredModel string
	}{
		{name: "repository role first start", resume: true, servedType: "testing", answeredModel: model},
		{name: "repository role retries after refusal", refusals: 1, resume: true, servedType: "testing", answeredModel: model},
		{name: "repository role retries after two refusals", refusals: 2, resume: true, servedType: "testing", answeredModel: model},
		{name: "repository role after another process that took no task", applied: true, resume: true, servedType: "testing", answeredModel: model},
		{name: "repository role changed", servedType: "implementation", answeredModel: model},
		{name: "repository role whose queued step names another type", resume: true, servedType: "testing", queuedType: "implementation", answeredModel: model},
		{name: "repository role lacks evidence", answeredModel: model},
		{name: "repository role model changed", servedType: "testing", answeredModel: "test-provider/old-model"},
		{name: "plan role retries without historical type", plan: true, refusals: 1, resume: true, queuedType: "testing", answeredModel: model},
		{name: "plan role retries with historical type", plan: true, refusals: 1, resume: true, servedType: "testing", answeredModel: model},
		{name: "plan role with incompatible historical type", plan: true, servedType: "implementation", answeredModel: model},
		{name: "repository role whose session recorded another type", recordedType: "implementation", servedType: "testing", answeredModel: model},
		{name: "plan role whose session recorded another type keeps it as for every task", plan: true, resume: true,
			recordedType: "implementation", servedType: "implementation", answeredModel: model},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := dispatch.WorkflowTask{ID: "build", Role: string(role), Repository: pacedLaunchRepo}
			if tc.plan {
				task.Type, task.Model, task.RolePrompt = "testing", model, new("Read the evidence.")
			}
			p := &importedStart{pacedLaunchRig: newPacedLaunchRig(t, task, func(s *dispatch.WorkflowSnapshot) {
				a := &s.Attempts[0]
				a.Task, a.PlanID, a.PlanVersion = "build", importUUID(bootStoreImportID, "plan"), 1
			}), worker: mustClaimToken(t, custodyTestIssue, role)}
			p.sup.deps.TaskSessionOwed = p.st.TaskSessionOwed
			recordImportedQueuedStart(t, p.st, p.worker, role, p.dispatch.snapshot.Attempts[0].TeamRun)
			p.queued = supervise.Delivery{ID: bootStoreQueuedDelivery, Task: "Check the evidence.", Role: role,
				Generation: 1, Entry: 7, PlanTask: task.ID, QueuedAt: time.Now().UTC().Add(-time.Minute)}
			held := supervise.Claim{
				Token: p.worker, Project: p.project, Tree: custodyTestIssue, Issue: custodyTestIssue, Role: role, Pending: &p.queued,
				State: supervise.StateQueued, Generation: 1, Session: session, SessionFile: "/sessions/old.jsonl",
				AnsweredModel: tc.answeredModel,
				SessionRun:    supervise.SessionRun{WorkerModel: tc.answeredModel, Backend: runtime.BackendOmp, Role: role, RoleType: tc.recordedType},
			}
			if tc.applied {
				held.Generation = 3
				if _, err := p.st.Pool().Exec(t.Context(), `insert into claim_launches (claim, generation) values ($1, 2)`, string(p.worker)); err != nil {
					t.Fatal(err)
				}
			}
			p.sup.deps.Specs = reuseModelSpecs{specs{
				models: []string{model},
				repositoryRoles: func(context.Context, ghrepo.Repository, string) ([]stepplan.PlanRole, error) {
					return []stepplan.PlanRole{{Name: string(role), Type: stepplan.TypeTesting, Model: model}}, nil
				},
			}}
			if _, err := p.st.PutClaimAndDelivery(t.Context(), held, p.queued); err != nil {
				t.Fatal(err)
			}
			if _, err := p.sup.restore(t.Context(), []supervise.Claim{held}); err != nil {
				t.Fatal(err)
			}
			p.conns.Register(p.worker, fake.NewConn())
			legacy := fmt.Sprintf(`{"plan_versions":[{"generation":1,"version":1,"source":"owner","artifact_id":"plan"}],
				"claims":[{"token":%[1]q,"role":"checker","state":"queued","session":%[2]q,"generation":1,"serving_generation":1,"served_entry":5}],
				"runs":[{"generation":1,"task":"build","kind":"step","place":1,"starts":1,"entry":5,"claim":%[1]q,"role":"checker","run":"ended","plan_version":1,"record":{"type":%[3]q}},
				{"generation":1,"task":"build","kind":"step","place":1,"starts":2,"entry":7,"claim":%[1]q,"role":"checker","run":"open","plan_version":1,"record":{"id":%[4]q}}],
				"deliveries":[{"claim_token":%[1]q,"delivery_id":%[5]q,"generation":1,"entry":7,"role":"checker","plan_task":"build","queued_at":%[6]q}]}`,
				string(p.worker), session, tc.servedType, custodyTestAttempt, p.queued.ID, p.queued.QueuedAt.Format(time.RFC3339Nano))
			payload := fmt.Sprintf(`{"import_id":%q,"attempts":[{"id":%q,"task":"build","team_run":%q,"current":true,"plan_version":1,"role":"checker","type":%q}]}`,
				bootStoreImportID, custodyTestAttempt, p.dispatch.snapshot.Attempts[0].TeamRun, tc.queuedType)
			if _, err := p.st.Pool().Exec(t.Context(), `update task_workflow_imports set legacy = $2::jsonb, payload = $3::jsonb where issue = $1`,
				custodyTestIssue, legacy, payload); err != nil {
				t.Fatal(err)
			}
			if tc.refusals != 0 {
				p.refuseBeforeTheProcess(staleLaunch)
			}
			p.deliverSettled()
			for i := range tc.refusals {
				c, launch := p.stored(), p.launch()
				var applied bool
				err := p.st.Pool().QueryRow(t.Context(), `select exists(select from claim_launches where claim = $1 and generation > 1)`,
					string(p.worker)).Scan(&applied)
				if err != nil || applied || c.Session != session || c.Generation <= 1 || c.Pending == nil || c.Pending.ID != p.queued.ID ||
					!c.Pending.DeliveredAt.IsZero() || !c.Pending.ConfirmedAt.IsZero() ||
					c.Pending.TaskLaunch != nil && *c.Pending.TaskLaunch != launch.TaskLaunch || launch.Launch != 1 || launch.ProcessGeneration != 0 {
					t.Fatalf("refusal did not keep the original delivery unsent for a start without a process: session %q, generation %d, pending %+v, launch %d, process %d, receipt %t (%v)",
						c.Session, c.Generation, c.Pending, launch.Launch, launch.ProcessGeneration, applied, err)
				}
				if i+1 == tc.refusals {
					p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return nil } })
				}
				p.nextPacedRead(p.dispatch.asked())
			}
			p.machine().Wait()
			starts := slices.Concat(p.rt.CallsOf("Spawn"), p.rt.CallsOf("Resume"))
			if len(starts) != 1 {
				t.Fatalf("got %d process starts, want one", len(starts))
			}
			if got, want := starts[0].Spec.ResumeSessionID, tc.resume; (got == session) != want {
				t.Fatalf("resumed %q, want reuse of %q: %t", got, session, want)
			}
		})
	}
}

type untypedResumeSpecs struct{ reuseModelSpecs }

func (s untypedResumeSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	if _, found := taskLaunchFrom(ctx); found {
		return s.reuseModelSpecs.SpawnSpec(ctx, c)
	}
	repo, err := ghrepo.Parse("the issue repository", pacedLaunchRepo)
	return runtime.SpawnSpec{Model: s.models[0], Backend: runtime.BackendOmp, Repository: repo}, err
}

// The pause of the move to the new daemon stops an imported worker; the resume after it starts the same conversation
// again with no task, so the new process records no role type. The task start that follows must keep that
// conversation when the old release's archive proves its type: the served entry's step, or the one unsent step
// of a first start that served nothing. Work served or another task taken since the import proves nothing.
func TestAnImportedSessionKeepsItsConversationAfterAnUntypedResume(t *testing.T) {
	t.Parallel()
	const role claim.Role = "checker"
	const model = "test-provider/model"
	session := "ses-" + string(role)
	for _, tc := range []struct {
		name                 string
		plan, firstStart     bool
		keep, servedSince    bool
		tookAnother          bool
		servedType, openType string
	}{
		{name: "a repository role resumed after its served entry", keep: true, servedType: "testing"},
		{name: "a plan role that attests resumed after its served entry", plan: true, keep: true, servedType: "testing"},
		{name: "a first start that served nothing", firstStart: true, keep: true, openType: "testing"},
		{name: "a plan role's first start that served nothing", plan: true, firstStart: true, keep: true, openType: "testing"},
		{name: "a first start whose unsent step is of another type", firstStart: true, openType: "implementation"},
		{name: "a served entry of another type", servedType: "implementation"},
		{name: "a plan role whose type changed", plan: true, servedType: "implementation"},
		{name: "work served since the import", servedSince: true, servedType: "testing"},
		{name: "another task taken since the import", tookAnother: true, servedType: "testing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := dispatch.WorkflowTask{ID: "build", Role: string(role), Repository: pacedLaunchRepo}
			if tc.plan {
				task.Type, task.Model, task.RolePrompt, task.Attests = "testing", model, new("Read the evidence."), []string{"change"}
			}
			p := &importedStart{pacedLaunchRig: newPacedLaunchRig(t, task, func(s *dispatch.WorkflowSnapshot) {
				a := &s.Attempts[0]
				a.Task, a.PlanID, a.PlanVersion = "build", importUUID(bootStoreImportID, "plan"), 1
			}), worker: mustClaimToken(t, custodyTestIssue, role)}
			p.sup.deps.TaskSessionOwed = p.st.TaskSessionOwed
			p.sup.deps.DeliveryWaits = func(supervise.Claim, bool, string) error {
				return errors.New("the task the earlier release queued waits for its launch")
			}
			team := p.dispatch.snapshot.Attempts[0].TeamRun
			recordImportedQueuedStart(t, p.st, p.worker, role, team)
			p.queued = supervise.Delivery{ID: bootStoreQueuedDelivery, Task: "Check the evidence.", Role: role,
				Generation: 1, Entry: 7, PlanTask: task.ID, QueuedAt: time.Now().UTC().Add(-time.Minute)}
			held := supervise.Claim{
				Token: p.worker, Project: p.project, Tree: custodyTestIssue, Issue: custodyTestIssue, Role: role, Pending: &p.queued,
				State: supervise.StateQueued, Generation: 1, Session: session, SessionFile: "/sessions/old.jsonl", AnsweredModel: model,
				SessionRun: supervise.SessionRun{WorkerModel: model, Backend: runtime.BackendOmp, Role: role},
			}
			if tc.servedSince {
				held.ServingGeneration, held.ServedEntry = 1, 6
			}
			p.sup.deps.Specs = untypedResumeSpecs{reuseModelSpecs{specs{
				models: []string{model},
				repositoryRoles: func(context.Context, ghrepo.Repository, string) ([]stepplan.PlanRole, error) {
					return []stepplan.PlanRole{{Name: string(role), Type: stepplan.TypeTesting, Model: model}}, nil
				},
			}}}
			if _, err := p.st.PutClaimAndDelivery(t.Context(), held, p.queued); err != nil {
				t.Fatal(err)
			}
			if _, err := p.sup.restore(t.Context(), []supervise.Claim{held}); err != nil {
				t.Fatal(err)
			}
			p.conns.Register(p.worker, fake.NewConn())
			served, runs := `"serving_generation":1,"served_entry":5`, fmt.Sprintf(
				`{"generation":1,"task":"build","kind":"step","place":1,"starts":1,"entry":5,"claim":%q,"role":"checker","run":"ended","plan_version":1,"record":{"type":%q}},
				{"generation":1,"task":"build","kind":"step","place":1,"starts":2,"entry":7,"claim":%[1]q,"role":"checker","run":"open","plan_version":1,"record":{"id":%q}}`,
				string(p.worker), tc.servedType, custodyTestAttempt)
			if tc.firstStart {
				served, runs = `"serving_generation":0,"served_entry":0`, fmt.Sprintf(
					`{"generation":1,"task":"build","kind":"step","place":1,"starts":1,"entry":7,"claim":%q,"role":"checker","run":"open","plan_version":1,"record":{"id":%q,"type":%q}}`,
					string(p.worker), custodyTestAttempt, tc.openType)
			}
			legacy := fmt.Sprintf(`{"plan_versions":[{"generation":1,"version":1,"source":"owner","artifact_id":"plan"}],
				"claims":[{"token":%[1]q,"role":"checker","state":"queued","session":%[2]q,"generation":1,%[3]s}],
				"runs":[%[4]s],
				"deliveries":[{"claim_token":%[1]q,"delivery_id":%[5]q,"generation":1,"entry":7,"role":"checker","plan_task":"build","queued_at":%[6]q}]}`,
				string(p.worker), session, served, runs, p.queued.ID, p.queued.QueuedAt.Format(time.RFC3339Nano))
			payload := fmt.Sprintf(`{"import_id":%q,"attempts":[{"id":%q,"task":"build","team_run":%q,"current":true,"plan_version":1,"role":"checker"}]}`,
				bootStoreImportID, custodyTestAttempt, team)
			if _, err := p.st.Pool().Exec(t.Context(), `update task_workflow_imports set legacy = $2::jsonb, payload = $3::jsonb where issue = $1`,
				custodyTestIssue, legacy, payload); err != nil {
				t.Fatal(err)
			}
			if _, err := p.st.OpenTreeLifecycle(p.ctx, p.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatal(err)
			}
			machine := p.machine()
			if err := machine.Handle(p.ctx, supervise.RequestSpawn{Claim: p.worker}); err != nil {
				t.Fatal(err)
			}
			p.sayReady(p.worker, machine)
			resumed := machine.Claim()
			if resumes := p.rt.CallsOf("Resume"); len(resumes) != 1 || resumes[0].Spec.ResumeSessionID != session || resumes[0].Spec.RoleType != "" ||
				resumed.Generation != 2 || resumed.Session != session || resumed.SessionRun.RoleType != "" || resumed.Locator == nil ||
				resumed.Pending == nil || resumed.Pending.ID != p.queued.ID || !resumed.Pending.DeliveredAt.IsZero() {
				t.Fatalf("the resume after the pause must start %q again with no role type and keep the queued task unsent: %d resumes, %+v",
					session, len(resumes), resumed)
			}
			if tc.tookAnother {
				if _, err := p.st.Pool().Exec(t.Context(), `insert into task_agent_launches
					(issue, task_key, attempt, launch, team_run, claim_token, session, process_generation, ended_at)
					values ($1, 'other', gen_random_uuid(), 1, $2::uuid, $3, $4, 2, now())`, custodyTestIssue, team, string(p.worker), session); err != nil {
					t.Fatal(err)
				}
			}
			t.Cleanup(func() {
				if t.Failed() {
					launch, found, err := p.st.LatestTaskLaunch(context.Background(), p.issue, p.task, custodyTestAttempt)
					c, _, _ := p.st.ReadClaim(context.Background(), p.worker)
					t.Logf("DEBUG launch %+v found %t err %v", launch, found, err)
					t.Logf("DEBUG claim state %s gen %d session %q pending %+v locator %v roletype %q", c.State, c.Generation, c.Session, c.Pending, c.Locator, c.SessionRun.RoleType)
					t.Logf("DEBUG calls spawn %d resume %d stop %d; sent %+v", len(p.rt.CallsOf("Spawn")), len(p.rt.CallsOf("Resume")), len(p.rt.CallsOf("Stop")), p.dispatch.sent)
					for _, line := range strings.Split(p.logs.String(), "\n") {
						t.Logf("DEBUG log %s", line)
					}
				}
			})
			p.deliverSettled()
			p.machine().Wait()
			if tc.keep {
				testwait.Eventually(t, "the task to bind the resumed conversation", func() bool {
					launch, found, err := p.st.LatestTaskLaunch(t.Context(), p.issue, p.task, custodyTestAttempt)
					return err == nil && found && launch.Session == session && launch.ProcessGeneration == 2
				}, testwait.Span(20*time.Second))
			} else {
				testwait.Eventually(t, "the task to start a fresh session", func() bool { return len(p.rt.CallsOf("Spawn")) == 1 })
			}
			p.machine().Wait()
			spawns, stops := p.rt.CallsOf("Spawn"), p.rt.CallsOf("Stop")
			if tc.keep && (len(spawns) != 0 || len(stops) != 0 || p.stored().Session != session) {
				t.Fatalf("the task replaced the resumed conversation %q: %d spawns, %d stops, session %q", session, len(spawns), len(stops), p.stored().Session)
			}
			if tc.keep {
				wantType := "testing"
				if tc.plan {
					wantType = ""
				}
				p.dispatch.mu.Lock()
				sent := slices.Clone(p.dispatch.sent)
				p.dispatch.mu.Unlock()
				for _, b := range sent {
					if b.RoleType != wantType {
						t.Fatalf("the kept conversation's task binding names role type %q, want the task's own %q", b.RoleType, wantType)
					}
				}
				if resumes, recorded := p.rt.CallsOf("Resume"), p.stored().SessionRun.RoleType; len(resumes) != 1 || recorded != "" && recorded != wantType {
					t.Fatalf("the kept conversation started %d processes and records role type %q, want the one resume and %q or none",
						len(resumes), recorded, wantType)
				}
			}
			if !tc.keep && (len(spawns) != 1 || spawns[0].Spec.ResumeSessionID != "") {
				t.Fatalf("the task kept a conversation the archive does not prove: %d spawns", len(spawns))
			}
		})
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
	for _, tc := range []struct {
		name, recorded, answered string
		retained                 []string
		reuse, planDefined       bool
	}{
		{name: "matching recorded type", recorded: "testing", answered: model, reuse: true},
		{name: "different recorded type", recorded: "implementation", answered: model},
		{name: "missing historical type", answered: model},
		{name: "proven historical testing type", retained: []string{"testing"}, answered: model, reuse: true},
		{name: "the repository type changed", retained: []string{"implementation"}, answered: model},
		{name: "two historical types, one of them another", retained: []string{"testing", "implementation"}, answered: model},
		{name: "the worker model changed", retained: []string{"testing"}, answered: "test-provider/old-model"},
		{name: "matching restored plan role", retained: []string{"testing"}, answered: model, reuse: true, planDefined: true},
		{name: "restored plan role without historical type keeps its session", answered: model, reuse: true, planDefined: true},
		{name: "different restored plan role", retained: []string{"implementation"}, answered: model, planDefined: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			selected := launch
			if tc.planDefined {
				selected.Definition.Type = "testing"
				selected.Definition.RolePrompt = new("Read the evidence.")
			}
			worker := supervise.Claim{Issue: custodyTestIssue, Role: role, SessionRun: supervise.SessionRun{WorkerModel: tc.answered, RoleType: tc.recorded}}
			reason, roleType, err := taskSessionMismatch(t.Context(), builder, worker, role, selected, tc.answered, tc.retained)
			if err != nil {
				t.Fatal(err)
			}
			if tc.reuse {
				wantType := "testing"
				if tc.planDefined {
					wantType = ""
				}
				if reason != "" || roleType != wantType {
					t.Fatalf("the compatible session would be replaced: reason %q, type %q", reason, roleType)
				}
			} else if reason == "" || roleType != "" {
				t.Fatalf("the incompatible session would be reused: reason %q, type %q", reason, roleType)
			}
		})
	}
}

func TestRetainedRoleTypeComesFromTheOriginalServedEntry(t *testing.T) {
	t.Parallel()
	const captured = `{
		"plan_versions":[{"generation":7,"version":2,"source":"owner","artifact_id":"chosen-plan"},
			{"generation":7,"version":3,"source":"owner","artifact_id":"chosen-plan"}],
		"claims":[{"token":"worker","role":"probe","session":"original","generation":4,"serving_generation":7,"served_entry":5}],
		"runs":[
			{"claim":"worker","role":"probe","kind":"step","run":"ended","generation":7,"entry":5,
				"plan_version":2,"record":{"type":"testing"}},
			{"claim":"worker","role":"probe","kind":"step","run":"open","generation":7,"entry":6,
				"plan_version":3,"record":{"type":"review"}}]
	}`
	for _, tc := range []struct {
		name   string
		want   []string
		change func(*legacyTaskWorkflow, *supervise.Claim)
	}{
		{name: "an older selected version proves the actual type", want: []string{"testing"}},
		{name: "repeated served runs agree on the type", want: []string{"testing"}, change: func(s *legacyTaskWorkflow, _ *supervise.Claim) {
			s.Runs = append(s.Runs, s.Runs[0])
		}},
		{name: "repeated served runs disagree on the type", want: []string{"testing", "implementation"}, change: func(s *legacyTaskWorkflow, _ *supervise.Claim) {
			other := s.Runs[0]
			other.Record.Type = "implementation"
			s.Runs = append(s.Runs, other)
		}},
		{name: "another role at the same entry does not shadow the served role", want: []string{"testing"}, change: func(s *legacyTaskWorkflow, _ *supervise.Claim) {
			other := s.Runs[0]
			other.Role, other.Record.Type = "other-role", "implementation"
			s.Runs = append(s.Runs, other)
		}},
		{name: "the next queued entry proves nothing about the session", change: func(s *legacyTaskWorkflow, _ *supervise.Claim) {
			s.Runs = s.Runs[1:]
		}},
		{name: "the served entry has no type", change: func(s *legacyTaskWorkflow, _ *supervise.Claim) {
			s.Runs[0].Record.Type = ""
		}},
		{name: "the served entry has no selected version", change: func(s *legacyTaskWorkflow, _ *supervise.Claim) {
			s.PlanVersions = s.PlanVersions[1:]
		}},
		{name: "another role served that entry", change: func(s *legacyTaskWorkflow, _ *supervise.Claim) {
			s.Runs[0].Role = "different-role"
		}},
		{name: "another issue generation served the same entry", change: func(s *legacyTaskWorkflow, _ *supervise.Claim) {
			s.Runs[0].Generation--
		}},
		{name: "a contradictory session is recorded", change: func(s *legacyTaskWorkflow, _ *supervise.Claim) {
			s.Runs[0].Record.Session = "unrelated"
		}},
		{name: "a run of another session does not hide a later run of this one", want: []string{"testing"}, change: func(s *legacyTaskWorkflow, _ *supervise.Claim) {
			other := s.Runs[0]
			other.Record.Session, other.Record.Type = "unrelated", "implementation"
			s.Runs = append([]store.LegacyTaskRun{other}, s.Runs...)
		}},
		{name: "the worker generation predates the archive", change: func(_ *legacyTaskWorkflow, c *supervise.Claim) {
			c.Generation--
		}},
		{name: "the old step predates the current conversation", change: func(s *legacyTaskWorkflow, c *supervise.Claim) {
			c.Abandoned.At = time.Now()
			s.Runs[0].StartedAt = new(c.Abandoned.At.Add(-time.Minute))
		}},
		{name: "a step that started in the current conversation proves its type", want: []string{"testing"}, change: func(s *legacyTaskWorkflow, c *supervise.Claim) {
			c.Abandoned.At = time.Now()
			s.Runs[0].StartedAt = new(c.Abandoned.At.Add(time.Minute))
		}},
		{name: "an open run of the served entry cancels the proof", change: func(s *legacyTaskWorkflow, _ *supervise.Claim) {
			open := s.Runs[0]
			open.State = "open"
			s.Runs = append(s.Runs, open)
		}},
		{name: "a run of the served entry that is not a step cancels the proof", change: func(s *legacyTaskWorkflow, _ *supervise.Claim) {
			other := s.Runs[0]
			other.Kind = "agent"
			s.Runs = append(s.Runs, other)
		}},
		{name: "a run of the served entry that names no type cancels the proof", change: func(s *legacyTaskWorkflow, _ *supervise.Claim) {
			untyped := s.Runs[0]
			untyped.Record.Type = ""
			s.Runs = append(s.Runs, untyped)
		}},
		{name: "a run of the served entry under no plan version cancels the proof", change: func(s *legacyTaskWorkflow, _ *supervise.Claim) {
			unplanned := s.Runs[0]
			unplanned.PlanVersion = nil
			s.Runs = append(s.Runs, unplanned)
		}},
		{name: "a run of the served entry under a version the owner did not select cancels the proof", change: func(s *legacyTaskWorkflow, _ *supervise.Claim) {
			unselected := s.Runs[0]
			unselected.PlanVersion = new(9)
			s.Runs = append(s.Runs, unselected)
		}},
		{name: "a run before the current conversation does not cancel the proof of a run in it", want: []string{"testing"},
			change: func(s *legacyTaskWorkflow, c *supervise.Claim) {
				c.Abandoned.At = time.Now()
				earlier := s.Runs[0]
				earlier.StartedAt, earlier.Record.Type = new(c.Abandoned.At.Add(-time.Minute)), "implementation"
				s.Runs[0].StartedAt = new(c.Abandoned.At.Add(time.Minute))
				s.Runs = append([]store.LegacyTaskRun{earlier}, s.Runs...)
			}},
		{name: "a process that had just died still proves the type of its session", want: []string{"testing"}, change: func(s *legacyTaskWorkflow, _ *supervise.Claim) {
			s.Claims[0].EndedGeneration = s.Claims[0].Generation
		}},
		{name: "another conversation cannot use archived proof", change: func(_ *legacyTaskWorkflow, c *supervise.Claim) {
			c.Session = "unrelated"
		}},
		{name: "work the current claim served since the import proves nothing", change: func(_ *legacyTaskWorkflow, c *supervise.Claim) {
			c.ServingGeneration, c.ServedEntry = 7, 6
		}},
		{name: "the served entry the import kept still proves the type", want: []string{"testing"}, change: func(_ *legacyTaskWorkflow, c *supervise.Claim) {
			c.ServingGeneration, c.ServedEntry = 7, 5
		}},
		{name: "a second row of the claim proves nothing", change: func(s *legacyTaskWorkflow, _ *supervise.Claim) {
			s.Claims = append(s.Claims, s.Claims[0])
		}},
		{name: "a first start that served nothing is typed by its one unsent step", want: []string{"review"}, change: firstStartServedNothing},
		{name: "a first start's step that was sent proves nothing", change: func(s *legacyTaskWorkflow, c *supervise.Claim) {
			firstStartServedNothing(s, c)
			s.Deliveries[0].DeliveredAt = new(time.Now())
		}},
		{name: "a first start with two queued steps proves nothing", change: func(s *legacyTaskWorkflow, c *supervise.Claim) {
			firstStartServedNothing(s, c)
			s.Deliveries = append(s.Deliveries, s.Deliveries[0])
		}},
		{name: "news queued to a first start proves nothing", change: func(s *legacyTaskWorkflow, c *supervise.Claim) {
			firstStartServedNothing(s, c)
			s.Deliveries[0].NewsOnly = true
		}},
		{name: "a first start with no open step proves nothing", change: func(s *legacyTaskWorkflow, c *supervise.Claim) {
			firstStartServedNothing(s, c)
			s.Runs[1].State = "ended"
		}},
		{name: "a first start that served another role's entry proves nothing", change: func(s *legacyTaskWorkflow, c *supervise.Claim) {
			firstStartServedNothing(s, c)
			s.Claims[0].RoleEntries = map[string]struct {
				Served int64 `json:"served"`
			}{"other-role": {Served: 3}}
		}},
		{name: "half a served entry proves nothing", change: func(s *legacyTaskWorkflow, _ *supervise.Claim) {
			s.Claims[0].ServedEntry = 0
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var source legacyTaskWorkflow
			if err := json.Unmarshal([]byte(captured), &source); err != nil {
				t.Fatal(err)
			}
			worker := supervise.Claim{Token: "worker", Role: "probe", Session: "original", Generation: 4}
			if tc.change != nil {
				tc.change(&source, &worker)
			}
			if got, _ := retainedServedRoleTypes(source, worker); !slices.Equal(got, tc.want) {
				t.Fatalf("archived role types = %q, want %q", got, tc.want)
			}
		})
	}
}

func firstStartServedNothing(s *legacyTaskWorkflow, _ *supervise.Claim) {
	s.Claims[0].ServingGeneration, s.Claims[0].ServedEntry = 0, 0
	s.Deliveries = []store.LegacyTaskDelivery{{Claim: "worker", ID: "queued-step", Generation: 7, Entry: 6}}
}

func TestImportedRoleTypeOnlyUsesItsOwnDeliveryBinding(t *testing.T) {
	t.Parallel()
	launch := claim.TaskLaunch{Issue: custodyTestIssue, Task: "probe", Attempt: custodyTestAttempt, Launch: 2}
	proof := claim.TaskLaunchProof{TeamRun: "team", BindingID: "binding"}
	for _, tc := range []struct {
		name   string
		change func(*taskStart)
		want   bool
	}{
		{name: "retained delivery is no longer pending", change: func(s *taskStart) { s.c.Pending = nil }, want: true},
		{name: "original queued delivery", change: func(s *taskStart) {
			s.c.Pending.TaskLaunch, s.c.Pending.Generation, s.c.Pending.Entry = nil, 1, 2
		}, want: true},
		{name: "retained delivery adopted to this launch", want: true},
		{name: "other pending delivery", change: func(s *taskStart) { s.c.Pending.ID = "other" }},
		{name: "delivery still names the ended launch", change: func(s *taskStart) { s.c.Pending.TaskLaunch.Launch-- }},
		{name: "delivery names another binding", change: func(s *taskStart) { s.c.Pending.TaskLaunchProof.BindingID = "other" }},
		{name: "another team owns this reservation", change: func(s *taskStart) { s.otherReservation = true }},
		{name: "task serves another issue", change: func(s *taskStart) { s.outside = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			held := launch
			s := taskStart{
				issue: custodyTestIssue,
				c: supervise.Claim{Token: "worker", Issue: custodyTestIssue, Pending: &supervise.Delivery{
					ID: "outbox:98", TaskLaunch: &held, TaskLaunchProof: proof,
				}},
				queued: store.LegacyTaskDelivery{Claim: "worker", ID: "outbox:98", Generation: 1, Entry: 2},
				launch: store.SavedTaskLaunch{Claim: "worker", TaskLaunch: launch, TaskLaunchProof: proof},
			}
			if tc.change != nil {
				tc.change(&s)
			}
			if got := s.canReadImportedRoleType(); got != tc.want {
				t.Fatalf("reuse of archived role type authorized: %t, want %t", got, tc.want)
			}
		})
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
	spec := runtime.SpawnSpec{Model: role.def.Model, Backend: runtime.Backend(role.def.Backend), Repository: repo}
	if !claim.IsBuiltin(c.Role) && launch.Definition.RolePrompt == nil {
		spec.RoleType = string(role.def.Type)
	}
	return spec, err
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
