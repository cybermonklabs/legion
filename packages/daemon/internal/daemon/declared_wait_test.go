package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const mergeWindow = "the merge window opens at 09:00 UTC"

func openRunOf(t *testing.T, pool *store.Pool, records record.Store, issue string, token claim.Token) record.Run {
	t.Helper()
	var run record.Run
	var found bool
	if err := store.TransactWith(t.Context(), pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		run, found, err = records.RunOfClaim(ctx, tx, issue, 1, token)
		return err
	}); err != nil {
		t.Fatalf("read the run %s works: %v", token, err)
	}
	if !found || run.Claim != token || run.Mark != record.RunOpen {
		t.Fatalf("%s works %+v (found %t), want its own open run of %s", token, run, found, issue)
	}
	return run
}

func mergeRunOf(t *testing.T, pool *store.Pool, records record.Store, issue string, token claim.Token) record.Run {
	t.Helper()
	run := openRunOf(t, pool, records, issue, token)
	if run.Ref.Kind() != record.PlaceMerge || run.Role != claim.RoleMerger {
		t.Fatalf("%s works %+v, want its merge run", token, run)
	}
	return run
}

func reportsOf(published []listenerPublish) []string {
	var reports []string
	for _, publish := range published {
		reports = append(reports, publish.Message+" "+publish.Payload)
	}
	return reports
}

func requireNoReportHolds(t *testing.T, pool *store.Pool, project, text string, acceptedOn func(topic string) []listenerPublish) {
	t.Helper()
	kinds := append(stateKindNames(), string(record.OutboxKindWorkerEvent))
	testwait.Eventually(t, "the daemon to publish each report it queued", func() bool {
		var queued int
		if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind = any($1)`, kinds).Scan(&queued); err != nil {
			t.Fatalf("count the queued reports: %v", err)
		}
		return queued == 0
	})
	for _, topic := range []string{notify.WorkerTopic(project), notify.StateTopic(project)} {
		reports := reportsOf(acceptedOn(topic))
		if len(reports) == 0 {
			t.Fatalf("the daemon published no report on %s, so this check proves nothing", topic)
		}
		for _, report := range reports {
			if strings.Contains(report, text) {
				t.Fatalf("a report on %s holds %q, the text an agent gave its wait: %s", topic, text, report)
			}
		}
	}
}

func requireWaitOnMergeRun(t *testing.T, reader string, view *api.WaitView, id string, run record.Run, wakeAt time.Time) {
	t.Helper()
	want := api.WaitView{ID: id, Issue: run.Ref.Issue(), Generation: run.Ref.Generation(), Task: run.Ref.Task().String(),
		Kind: record.PlaceMerge, Position: run.Ref.Position(), Attempt: run.Ref.Starts(), Claim: run.Claim}
	if view == nil {
		t.Fatalf("%s names no wait, want %+v", reader, want)
	}
	got := api.WaitView{ID: view.ID, Issue: view.Issue, Generation: view.Generation, Task: view.Task, Kind: view.Kind,
		Position: view.Position, Attempt: view.Attempt, Claim: view.Claim}
	if got != want {
		t.Fatalf("%s names the wait %+v, want %+v", reader, got, want)
	}
	if view.WaitingOn != mergeWindow || !view.WakeAt.Equal(wakeAt) {
		t.Fatalf("%s names reason %q and wake %v, want %q at %v", reader, view.WaitingOn, view.WakeAt, mergeWindow, wakeAt)
	}
}

func (r *leftRig) registersThroughTheAPI(token claim.Token, session string) string {
	r.t.Helper()
	launch := r.machine(token).Claim().Generation
	r.must(token, supervise.StreamHello{Claim: token, Generation: launch})
	registered := r.call(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: lastLaunch(r.t, r.rt, token).BootToken, SessionID: session, OmpSessionFile: leftSessionFile(session),
		AgentID: session, PluginContract: api.DaemonAPIVersion(),
	}, "")
	if registered.Code != http.StatusOK {
		r.t.Fatalf("register %s on %s = %d, want 200; body %s", token, session, registered.Code, registered.Body)
	}
	var answer claim.RegisterResponse
	if err := json.Unmarshal(registered.Body.Bytes(), &answer); err != nil {
		r.t.Fatalf("decode the registration of %s: %v", token, err)
	}
	if ready := r.call(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: session, Secret: answer.Secret, Generation: launch,
	}, ""); ready.Code != http.StatusNoContent {
		r.t.Fatalf("ready %s on %s = %d, want 204; body %s", token, session, ready.Code, ready.Body)
	}
	if got := r.machine(token).Claim(); !supervise.SaidReady(got.State) || got.Session != session {
		r.t.Fatalf("%s after its ready is %s on %q, want a claim that can be prompted on %s", token, got.State, got.Session, session)
	}
	return answer.Secret
}

func (r *pauseDaemonRig) startsBlockedBy(issue, blocker string) {
	r.t.Helper()
	blockers := []string{blocker}
	r.board.place(blocker, "in_progress", "", false)
	r.board.block(issue, blockers)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: issue, Project: r.project, Seq: 1,
			Status: record.Carry("in_progress"), Parent: record.Carry(""), Blockers: record.Carry(blockers)}); err != nil {
			return err
		}
		return r.records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: blocker, Project: r.project, Seq: 1,
			Status: record.Carry("in_progress"), Parent: record.Carry(""), Blockers: record.Carry[[]string](nil)})
	}); err != nil {
		r.t.Fatalf("mirror what %s waits on: %v", issue, err)
	}
}

func (r *pauseDaemonRig) workerEventsOf(delivery string) []string {
	r.t.Helper()
	var kinds []string
	for _, published := range r.envoy.acceptedOn(notify.WorkerTopic(r.project)) {
		var report record.WorkerEvent
		if err := json.Unmarshal([]byte(published.Payload), &report); err != nil {
			r.t.Fatalf("decode the worker report %q: %v", published.Payload, err)
		}
		for _, event := range report.Events {
			if event.Delivery == delivery {
				kinds = append(kinds, event.Kind)
			}
		}
	}
	return kinds
}

func TestADeclaredWaitOfALiveClaimSendsItsTimeTaskToTheRunningSession(t *testing.T) {
	t.Parallel()
	const waitingOn = "the remote check with the marked text"
	for _, tc := range []struct {
		name      string
		blockedBy int
		wakeIn    time.Duration
		task      string
	}{
		{name: "its time comes", task: "The time of your wait live-wait came."},
		{name: "its blockers are done", blockedBy: 9, wakeIn: time.Hour,
			task: "Every issue that blocked yours when you declared your wait live-wait is done or no longer blocks it: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPauseDaemonRig(t, nil)
			issue := r.issue(1)
			implementer := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
			r.seed(r.root(issue, phase.Implementing), implementer, r.running(issue, claim.RoleArchitect, supervise.StateIdle))
			var blockers []string
			if tc.blockedBy != 0 {
				blockers = []string{r.issue(tc.blockedBy)}
				r.startsBlockedBy(issue, blockers[0])
			}
			r.boot()
			sh := r.dialShim(pauseRigBootToken(implementer.Token))
			run := openRunOf(t, r.pool, r.records, issue, implementer.Token)
			declared := r.clock.Now().UTC().Add(-time.Minute)
			r.applyFact("api", "wait-declared:live-wait", intake.WaitDeclared{Run: run.Ref, Claim: implementer.Token, Generation: implementer.Generation, Session: implementer.Session,
				ID: "live-wait", WaitingOn: waitingOn, At: declared, WakeAt: declared.Add(time.Minute + tc.wakeIn), TakenEntry: run.Entry.Entry})
			if stored := openRunOf(t, r.pool, r.records, issue, implementer.Token); stored.Wait == nil || !slices.Equal(stored.Wait.Blockers, blockers) {
				t.Fatalf("the declared wait is %+v, want one with the blockers %v", stored.Wait, blockers)
			}
			for _, blocker := range blockers {
				r.board.place(blocker, "done", "", false)
				r.board.sequence(blocker, "V", 100)
				r.applyFact("dispatch", "blocker-done:"+blocker,
					intake.DispatchIssue{Key: blocker, Seq: 100, Type: "issue.closed", Status: "done", Title: blocker, Rank: "V"})
			}

			prompt := promptWithin(t, sh, 10*time.Second)

			if !strings.Contains(prompt.Message, tc.task) || !strings.Contains(prompt.Message, waitingOn) {
				t.Fatalf("the live implementer was prompted %q, want its wait's task with %q and %q", prompt.Message, tc.task, waitingOn)
			}
			if launched := r.rt.launchesOf(implementer.Token); len(launched) != 0 {
				t.Fatalf("the implementer was launched %+v, want its wait's task sent to the session that stood idle", launched)
			}
			if held := r.claim(implementer.Token); held.Pending == nil || held.Pending.WaitID != "live-wait" {
				t.Fatalf("the implementer holds the task %+v, want the task of wait live-wait", held.Pending)
			}
			sh.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
			r.eventually("the reports of the wait's prompt and of its answer", func() bool {
				kinds := r.workerEventsOf(prompt.DeliveryID)
				return slices.Contains(kinds, workerevent.Prompt) && slices.Contains(kinds, workerevent.PromptResult)
			})
			requireNoReportHolds(t, r.pool, r.project, waitingOn, r.envoy.acceptedOn)
		})
	}
}

func TestReadRecordShowsAMergersDeclaredWaitOnItsMergeRun(t *testing.T) {
	t.Parallel()
	const session = "ses-merger-window"
	const delivery = "retained-merge-delivery"
	r := newLeftRig(t)
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
	recordtest.Seed(t, r.pool, mergeWaitIssue(), phase.Merging)
	holdSlot(t, r.pool, leftRoot)
	recordPullRequest(t, r.pool, r.records, leftRoot, "legion/"+leftRoot, 42, "head", record.PullRequestOpen)
	token := r.launch(leftRoot, leftRoot, claim.RoleMerger)
	secret := r.registersThroughTheAPI(token, session)
	run := mergeRunOf(t, r.pool, r.records, leftRoot, token)
	r.must(token, supervise.RequestDeliver{Claim: token, ID: delivery, Phase: phase.Merging, Role: claim.RoleMerger,
		Generation: run.Ref.Generation(), PlanTask: run.Ref.Task().String(), Entry: run.Entry.Entry, Task: "Merge the change."})
	if pending := r.machine(token).Claim().Pending; pending == nil || pending.ID != delivery {
		t.Fatalf("the merger holds %+v, want the retained run's delivery %s", pending, delivery)
	}
	r.takeTask(token)
=======
	r.put(record.Issue{Key: leftRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: leftRoot, Title: "root", Phase: phase.Merging, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true,
		LastDispatchSeq: 5})
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: leftRoot,
			Repo: "acme/widgets", Number: 42, Branch: "legion/" + leftRoot, HeadSHA: "head", Failing: []string{}})
	}); err != nil {
		t.Fatalf("record pull request #42 of %s: %v", leftRoot, err)
	}
	token := r.launch(leftRoot, leftRoot, claim.RoleMerger)
	secret := r.registersThroughTheAPI(token, session)
	run := mergeRunOf(t, r.pool, r.records, leftRoot, token)
	const delivery = "merger-wait-entry"
	r.must(token, supervise.RequestDeliver{Claim: token, ID: delivery, Task: "Merge the approved change.",
		Role: claim.RoleMerger, Phase: phase.Merging, Generation: run.Ref.Generation(), Entry: run.Entry.Entry,
		PlanTask: run.Ref.Task().String(), PhaseAssignment: true, PhaseAssignmentEntry: run.Entry.Entry})
	r.must(token, supervise.StreamTurnStart{Claim: token, DeliveryID: delivery})
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
	recordedWaits := func() []*api.WaitView {
		t.Helper()
		recorder := r.call(http.MethodGet, "/legion/v1/issues/"+leftRoot+"/record", nil, leftOperatorToken)
		if recorder.Code != http.StatusOK {
			t.Fatalf("the record of %s = %d, want 200; body %s", leftRoot, recorder.Code, recorder.Body)
		}
		var shown struct {
			Waits []*api.WaitView `json:"waits"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &shown); err != nil {
			t.Fatalf("decode the record of %s: %v", leftRoot, err)
		}
		return shown.Waits
	}
	if waits := recordedWaits(); len(waits) != 0 {
		t.Fatalf("the record of %s names the waits %+v before the merger declares, want none", leftRoot, waits)
	}

	wakeAt := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	declared := r.call(http.MethodPost, "/legion/v1/claims/wait", api.WaitRequest{ClaimToken: token, SessionID: session, Secret: secret,
		WaitingOn: mergeWindow, WakeAt: wakeAt.Format(time.RFC3339)}, "")

	if declared.Code != http.StatusOK {
		t.Fatalf("the merger's declaration = %d, want 200; body %s", declared.Code, declared.Body)
	}
	var answer api.WaitResponse
	if err := json.Unmarshal(declared.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the declaration's answer: %v", err)
	}
	if answer.Wait == nil || answer.Wait.ID == "" {
		t.Fatalf("the declaration's answer %+v names no wait", answer)
	}
	id := answer.Wait.ID
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
	requireWaitOnMergeRun(t, "the declaration's answer", answer.Wait, id, run, wakeAt)
	if stored := mergeRunOf(t, r.pool, r.records, leftRoot, token); stored.Ref != run.Ref || stored.Wait == nil || stored.Wait.ID != id ||
		stored.Wait.Session != session || stored.Wait.EndedAt != nil || stored.Wait.WaitingOn != mergeWindow || !stored.Wait.WakeAt.Equal(wakeAt) {
=======
	requireWaitOnMergeRun(t, "the declaration's answer", answer.Wait, id, run)
	if taken := answer.Wait.TakenDelivery; taken != delivery {
		t.Fatalf("the wait names taken delivery %q, want %q", taken, delivery)
	}
	if stored := mergeRunOf(t, r.pool, r.records, leftRoot, token); stored.Ref != run.Ref || stored.Wait == nil || stored.Wait.ID != id ||
		stored.Wait.Session != session || stored.Wait.TakenDelivery != delivery || stored.Wait.EndedAt != nil {
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
		t.Fatalf("the merge run after the declaration is %+v, want the standing wait %s of session %s on %v", stored, id, session, run.Ref)
	}
	waits := recordedWaits()
	if len(waits) != 1 {
		t.Fatalf("the record of %s names the waits %+v, want the merger's one", leftRoot, waits)
	}
	requireWaitOnMergeRun(t, "read_record", waits[0], id, run, wakeAt)
	owed := r.call(http.MethodPost, "/legion/v1/claims/owed", api.OwedRequest{ClaimToken: token, SessionID: session, Secret: secret}, "")
	if owed.Code != http.StatusOK {
		t.Fatalf("the merger's owed answer = %d, want 200; body %s", owed.Code, owed.Body)
	}
	var told api.OwedResponse
	if err := json.Unmarshal(owed.Body.Bytes(), &told); err != nil {
		t.Fatalf("decode the merger's owed answer: %v", err)
	}
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
	requireWaitOnMergeRun(t, "the owed answer", told.Wait, id, run, wakeAt)
}

func mergeWaitIssue() record.Issue {
	return record.Issue{Key: leftRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: leftRoot, Title: "root", Phase: phase.Merging, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true,
		LastDispatchSeq: 5}
}

type mergerWaitDispatch struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	dispatch.TaskWaitClient
	snapshot dispatch.WorkflowSnapshot
	launch   store.SavedTaskLaunch
}

func (d *mergerWaitDispatch) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	if issue != d.snapshot.Issue {
		return dispatch.WorkflowSnapshot{}, errors.New("unexpected issue for the merge task's snapshot")
	}
	return d.snapshot, nil
}

func (d *mergerWaitDispatch) TaskLaunchEligible(_ context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof) (bool, error) {
	return launch == d.launch.TaskLaunch && session == d.launch.Session && proof == d.launch.TaskLaunchProof, nil
}

func (d *mergerWaitDispatch) DeclareTaskWait(_ context.Context, issue, id string, input report.TaskWaitDeclaration) (report.TaskWait, error) {
	if issue != d.launch.Issue || input.TaskWaitProof != d.launch.TaskWaitProof() || id == "" {
		return report.TaskWait{}, errors.New("unexpected task launch proof for the merge wait")
	}
	wait := report.TaskWait{ID: id, Task: input.Task, Attempt: input.Attempt, Launch: input.Launch,
		Session: input.Session, WaitingOn: input.WaitingOn, WakeAt: input.WakeAt, Current: true, DeclaredAt: time.Now().UTC()}
	d.snapshot.People = &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{TaskWait: &wait}}}
	return wait, nil
}

func TestAMergersTaskWaitIsOwedOnItsExactLaunch(t *testing.T) {
	t.Parallel()
	const session = "ses-merger-task-wait"
	r := newLeftRig(t)
	r.put(mergeWaitIssue())
	holdSlot(t, r.pool, leftRoot)
	token := r.token(leftRoot, claim.RoleMerger)
	setPhaseTaskDeps(r.st, r.sup)
	task := newPhaseTaskFixture(t, r.st, r.runner, leftRoot, dispatch.WorkflowTask{
		ID: "merge", Role: "merger", Agent: "merger", Type: "merge", Repository: "acme/widgets", Text: "Merge the change."})
	secret := r.registersThroughTheAPI(token, session)
	launch := task.give(1, session)
	authority := &mergerWaitDispatch{snapshot: task.snapshot, launch: launch, TaskWorkflowClient: task.board}
	r.api = api.NewServer("127.0.0.1", 8437, api.Options{
		Supervisor: r.sup, Pool: r.pool, Record: r.records, Project: "legion", DispatchProject: "LEGION",
		Dispatch: authority, Handlers: r.runner.handlers, Log: quietLogger(),
	}).Handler

	readOwed := func() api.OwedResponse {
		t.Helper()
		response := r.call(http.MethodPost, "/legion/v1/claims/owed",
			api.OwedRequest{ClaimToken: token, SessionID: session, Secret: secret}, "")
		var answer api.OwedResponse
		if err := json.Unmarshal(response.Body.Bytes(), &answer); response.Code != http.StatusOK || err != nil {
			t.Fatalf("read the merger's owed work: code=%d body=%s error=%v", response.Code, response.Body, err)
		}
		return answer
	}
	owed := readOwed()
	if !owed.Owes || owed.Wait != nil {
		t.Fatalf("the merger owes %+v before declaring a wait, want its task with no wait", owed)
	}

	wakeAt := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	response := r.call(http.MethodPost, "/legion/v1/claims/wait", api.WaitRequest{ClaimToken: token, SessionID: session, Secret: secret,
		WaitingOn: mergeWindow, WakeAt: wakeAt.Format(time.RFC3339)}, "")
	var answer api.WaitResponse
	if err := json.Unmarshal(response.Body.Bytes(), &answer); response.Code != http.StatusOK || err != nil || answer.Wait == nil {
		t.Fatalf("declare the merge wait: code=%d body=%s error=%v", response.Code, response.Body, err)
	}
	owed = readOwed()
	if !owed.Owes {
		t.Fatalf("the merger's task is no longer owed while its wait stands: %+v", owed)
	}
	want := api.WaitView{ID: answer.Wait.ID, Issue: leftRoot, Task: "merge", Kind: "task", Claim: token,
		TaskAttempt: launch.Attempt, TaskLaunch: 1, WaitingOn: mergeWindow, WakeAt: wakeAt}
	for name, got := range map[string]*api.WaitView{"declaration": answer.Wait, "owed": owed.Wait} {
		if got == nil || got.ID == "" || got.ID != want.ID || got.Issue != want.Issue || got.Claim != want.Claim ||
			got.Kind != want.Kind || got.Task != want.Task || got.TaskAttempt != want.TaskAttempt || got.TaskLaunch != want.TaskLaunch ||
			got.WaitingOn != want.WaitingOn || !got.WakeAt.Equal(want.WakeAt) {
			t.Errorf("the %s names the wait %+v, want %+v", name, got, want)
		}
	}
=======
	requireWaitOnMergeRun(t, "the owed answer", told.Wait, id, run)
	r.must(token, supervise.StreamTurnEnd{Claim: token})
	r.must(token, supervise.StreamPromptResult{Claim: token, DeliveryID: delivery, AgentInvoked: true})
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
}

func promptWithin(t *testing.T, sh *shim, d time.Duration) shimwire.Prompt {
	t.Helper()
	if err := sh.conn.SetReadDeadline(time.Now().Add(d)); err != nil {
		t.Fatalf("set the read deadline: %v", err)
	}
	for {
		line, err := sh.lines.ReadBytes('\n')
		if errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("the daemon sent the agent no prompt within %s", d)
		}
		if err != nil {
			t.Fatalf("read a frame from the daemon: %v", err)
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			sh.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			sh.answerState(f.ID, false)
		case shimwire.Prompt:
			return f
		default:
			t.Fatalf("the daemon sent %#v, want the prompt", f)
		}
	}
}

func TestWaitSettlementThroughDaemonEntryPoints(t *testing.T) {
	t.Parallel()
	t.Run("boot reconciliation", func(t *testing.T) {
		parent := startedParent
		client := &bootClaimDispatch{outboxDispatch: &outboxDispatch{}, listing: []dispatch.IssueSummary{
			{Key: filedChild, Parent: &parent, Status: "triage", LastSeq: 1},
		}}
		pool, w := catchUpRig(t, client, 1)
		w.consumers = bootClaimConsumers(t, pool)
		w.handlers = admit.Handlers(w.records, w.dispatchProject, w.engine, w.admission)
		seedStartedParent(t, pool, parent)
		run := seedDaemonSettlementWait(t, pool, parent, "boot-wait", "boot-session")
		assertDaemonSettlementWait(t, pool, run, "boot-wait", "")

		if err := w.reconcile(t.Context()); err != nil {
			t.Fatalf("reconcile the boot listing: %v", err)
		}
		assertDaemonSettlementParentHeld(t, pool, parent, filedChild)
		assertDaemonSettlementWait(t, pool, run, "boot-wait", "run ended")
	})

	t.Run("outbox handover drop", func(t *testing.T) {
		pool, w := catchUpRig(t, nil, 1)
		w.handlers = admit.Handlers(w.records, w.dispatchProject, w.engine, w.admission)
		seedStartedParent(t, pool, startedParent)
		run := seedDaemonSettlementWait(t, pool, startedParent, "outbox-wait", "old-session")
		const root, member = "CAPTURE-70", "CAPTURE-71"
		linger := catchUpClock().Add(time.Hour)
		closed := bootRecord(root, "done", phase.Done)
		closed.LingerUntil = &linger
		seedTickIssue(t, pool, *closed)
		child := bootRecord(member, "in_progress", phase.Admitted)
		child.Tree, child.Parent = root, new(string(root))
		seedTickIssue(t, pool, *child)
		seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
			return records.PutHandover(ctx, tx, record.Handover{Issue: member, Tree: root, Generation: 1})
		})
		applyFact(t, pool, "test", "outbox-wait-control", intake.ControllerTick{}, workflow.WaitReconciler{Engine: w.engine})
		assertDaemonSettlementWait(t, pool, run, "outbox-wait", "")
		tag, err := pool.Exec(t.Context(), "update claims set session = 'new-session' where token = $1", string(run.Claim))
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("change the claim's session outside intake: %s, %v", tag, err)
		}
		assertDaemonSettlementWait(t, pool, run, "outbox-wait", "")

		runner := &outbox{pool: pool, records: w.records, handlers: w.handlers}
		if err := runner.dropHandover(t.Context(), member, record.HandOverStatusWrite("todo", "in_progress", root, 1)); err != nil {
			t.Fatalf("drop the handover through outbox settlement: %v", err)
		}
		seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
			kept, err := records.Handover(ctx, tx, member)
			if err == nil && kept != nil {
				t.Fatalf("the outbox left the handover in place: %+v", kept)
			}
			return err
		})
		assertDaemonSettlementWait(t, pool, run, "outbox-wait", "fresh session")
	})

	t.Run("child issue fact", func(t *testing.T) {
		pool, w := catchUpRig(t, nil, 1)
		w.handlers = admit.Handlers(w.records, w.dispatchProject, w.engine, w.admission)
		seedStartedParent(t, pool, startedParent)
		child := bootRecord(filedChild, "todo", phase.Admitted)
		child.Tree, child.Parent, child.LastDispatchSeq = startedParent, new("CAPTURE-62"), 1
		seedTickIssue(t, pool, *child)
		run := seedDaemonSettlementWait(t, pool, startedParent, "parent-wait", "parent-session")
		assertDaemonSettlementWait(t, pool, run, "parent-wait", "")

		result, err := intake.ApplyFact(t.Context(), pool, "dispatch", "child-moved-under-parent", intake.DispatchIssue{
			Key: filedChild, Parent: startedParent, Seq: 2, Type: "issue.updated", Status: "todo",
			Title: filedChild, Rank: "B", ResolvedRepo: "acme/widgets", Blockers: []string{"CAPTURE-63"},
		}, w.handlers...)
		if err != nil || result.Refusal != nil || result.Duplicate || result.Unspent {
			t.Fatalf("apply the child fact: result %+v, error %v", result, err)
		}
		if parent := copied(t, pool, filedChild).parent; parent != startedParent {
			t.Fatalf("the child fact copied parent %q, want %s", parent, startedParent)
		}
		assertDaemonSettlementParentHeld(t, pool, startedParent, filedChild)
		assertDaemonSettlementWait(t, pool, run, "parent-wait", "run ended")
	})

	t.Run("root of another project", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		seedStartedParent(t, pool, startedParent)
		const foreignRoot, member = "OTHER-70", "CAPTURE-71"
		root := bootRecord(foreignRoot, "in_progress", phase.Admitted)
		root.Project = "OTHER"
		seedTickIssue(t, pool, *root)
		child := bootRecord(member, "in_progress", phase.Implementing)
		child.Tree, child.Parent = foreignRoot, new(string(foreignRoot))
		seedTickIssue(t, pool, *child)
		foreign := seedDaemonSettlementWait(t, pool, member, "foreign-root-wait", "foreign-root-session")
		local := seedDaemonSettlementWait(t, pool, startedParent, "local-root-wait", "local-root-session")
		assertDaemonSettlementWait(t, pool, foreign, "foreign-root-wait", "")
		assertDaemonSettlementWait(t, pool, local, "local-root-wait", "")

		engine := workflow.New(ProjectRecords("CAPTURE"), workflow.Config{
			Project: "CAPTURE", Steps: config.DesignGateRootIssues.Steps(),
		}, quietLogger(), workflowtest.Core)
		applyFact(t, pool, "test", "foreign-root-waits", intake.ControllerTick{}, workflow.WaitReconciler{Engine: engine})
		assertDaemonSettlementWait(t, pool, foreign, "foreign-root-wait", "tree closed or lingers")
		assertDaemonSettlementWait(t, pool, local, "local-root-wait", "")
	})
}

func seedDaemonSettlementWait(t *testing.T, pool *store.Pool, issue, id, session string) record.Run {
	t.Helper()
	at := catchUpClock().Add(-time.Second)
	var run record.Run
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		var found bool
		var err error
		run, found, err = records.LatestRun(ctx, tx, issue, record.StepPlace{Task: "default", Kind: record.PlaceStep, Place: 2})
		if err != nil {
			return err
		}
		if !found || run.Mark != record.RunOpen || run.Role != claim.RoleImplementer {
			t.Fatalf("seed %s: expected an open implementer run, got %+v", issue, run)
		}
		if _, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			select $1, 'capture', tree, key, 'implementer', generation, $2, $3, 'ready', 0, 0, 0, 0
			from issues where key = $4`, string(run.Claim), session, "/sessions/"+session+".jsonl", issue); err != nil {
			return err
		}
		return records.PutRunWait(ctx, tx, run.Ref, run.Claim, record.RunWait{
			ID: id, WaitingOn: "the remote check", Session: session, DeclaredAt: at,
			WakeAt: at.Add(time.Hour), TakenEntry: run.Entry.Entry,
		})
	})
	return run
}

func assertDaemonSettlementWait(t *testing.T, pool *store.Pool, run record.Run, id, cause string) {
	t.Helper()
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		read, found, err := records.Run(ctx, tx, run.Ref)
		if err != nil {
			return err
		}
		if !found || read.Wait == nil || read.Wait.ID != id {
			t.Fatalf("run of %s lost its wait %s: found=%t, wait=%+v", run.Ref.Issue(), id, found, read.Wait)
		}
		if open := read.Wait.EndedAt == nil; open != (cause == "") || read.Wait.EndCause != cause {
			t.Fatalf("wait %s: open=%t, cause=%q; want open=%t, cause=%q", id, open, read.Wait.EndCause, cause == "", cause)
		}
		if read.Wait.EndedAt != nil && read.Wait.EndedAt.Before(read.Wait.DeclaredAt) {
			t.Fatalf("wait %s ended at %s before it was declared at %s", id, read.Wait.EndedAt, read.Wait.DeclaredAt)
		}
		return nil
	})
}

func assertDaemonSettlementParentHeld(t *testing.T, pool *store.Pool, parent, child string) {
	t.Helper()
	read := recordOf(t, pool, record.NewStore(), parent)
	if read.Phase != phase.AwaitingChildren || read.ChildrenWait == nil || !slices.Equal(read.ChildrenWait.Children, []string{child}) {
		t.Fatalf("%s stands at %s with wait %+v, want awaiting_children for %s", parent, read.Phase, read.ChildrenWait, child)
	}
}
