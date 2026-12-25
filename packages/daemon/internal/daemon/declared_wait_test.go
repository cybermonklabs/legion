package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestADeclaredWaitCancelsOlderBackstopsBeforeTheNextRelease(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t)
	c := r.claim(claim.RoleImplementer, supervise.StateSuspended)
	var run record.Run
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var found bool
		var err error
		run, found, err = r.pauses.records.RunOfClaim(ctx, tx, pauseIssue, 1, c.Token)
		if err == nil && !found {
			t.Fatal("the fixture has no stored implementer run")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	c.GivenEntry, c.ServedEntry = run.Entry.Entry, run.Entry.Entry
	r.putClaim(c)
	runner := &outbox{pool: r.pool, records: r.pauses.records, trees: r.st, project: "legion",
		backstop: time.Hour, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	issue, err := runner.issue(r.ctx, pauseIssue)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{string(c.Token)}
	if err := runner.armBackstops(r.ctx, issue); err != nil {
		t.Fatal(err)
	}
	if got := openBackstopTokens(t, r.pool, pauseIssue); !slices.Equal(got, want) {
		t.Fatalf("the first release armed %v, want %v", got, want)
	}
	at := time.Now().UTC()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.pauses.records.PutRunWait(ctx, tx, run.Ref, c.Token, record.RunWait{
			ID: "wait-a", WaitingOn: "the check result", Session: c.Session, TakenEntry: run.Entry.Entry,
			DeclaredAt: at, WakeAt: at.Add(time.Hour),
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := runner.armBackstops(r.ctx, issue); err != nil {
		t.Fatal(err)
	}
	if got := openBackstopTokens(t, r.pool, pauseIssue); len(got) != 0 {
		t.Fatalf("the waiting worker retained or rearmed backstops: %v", got)
	}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.pauses.records.EndRunWait(ctx, tx, run.Ref, "wait-a", "news", "test-news", at.Add(time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := runner.armBackstops(r.ctx, issue); err != nil {
		t.Fatal(err)
	}
	if got := openBackstopTokens(t, r.pool, pauseIssue); !slices.Equal(got, want) {
		t.Fatalf("the ended wait still blocked backstops: %v, want %v", got, want)
	}
}

func TestTheIdleViewJudgesADeclaredWaitOnItsIssueTreeAndSession(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t)
	root := podIssueRecord()
	root.Key, root.Tree = "LEGION-207", "LEGION-207"
	putOutboxIssue(t, r.pool, r.pauses.records, root)
	child := podIssueRecord()
	child.Tree, child.Parent = root.Key, &root.Key
	putOutboxIssue(t, r.pool, r.pauses.records, child)
	c := r.claim(claim.RoleImplementer, supervise.StateIdle)
	c.Tree = root.Key
	var run record.Run
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var found bool
		var err error
		run, found, err = r.pauses.records.RunOfClaim(ctx, tx, pauseIssue, 1, c.Token)
		if err == nil && !found {
			t.Fatal("the fixture has no stored implementer run")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	c.GivenEntry, c.ServedEntry = run.Entry.Entry, run.Entry.Entry
	r.putClaim(c)
	at := time.Now().UTC()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.pauses.records.PutRunWait(ctx, tx, run.Ref, c.Token, record.RunWait{
			ID: "idle-wait", WaitingOn: "the check result", Session: c.Session, TakenEntry: run.Entry.Entry,
			DeclaredAt: at, WakeAt: at.Add(time.Hour),
		})
	}); err != nil {
		t.Fatal(err)
	}

	decision, read := r.idleDecisionWithPastDueReminder(c)
	if !read.WaitStanding {
		t.Fatalf("the idle view lost the standing wait on %v under root %s: %+v", run.Ref, root.Key, read)
	}
	if !decision.Release {
		t.Fatalf("the standing wait left the pod held by %s, want released despite the past-due reminder", decision.Hold)
	}

	if _, err := r.pool.Exec(r.ctx, `update issues set phase = 'done', status = 'done',
		linger_until = now() + interval '1 hour' where key = $1`, root.Key); err != nil {
		t.Fatal(err)
	}
	if _, read := r.idleDecisionWithPastDueReminder(c); read.WaitStanding {
		t.Fatalf("the idle view retained the child's wait after root %s closed and lingered", root.Key)
	}
	if _, err := r.pool.Exec(r.ctx, `update issues set phase = 'implementing', status = 'in_progress',
		linger_until = null where key = $1`, root.Key); err != nil {
		t.Fatal(err)
	}
	if _, read := r.idleDecisionWithPastDueReminder(c); !read.WaitStanding {
		t.Fatal("the idle view lost the unchanged wait after its root returned")
	}

	c.Session = "fresh-implementer-session"
	r.putClaim(c)
	decision, read = r.idleDecisionWithPastDueReminder(c)
	if read.WaitStanding {
		t.Fatal("the idle view retained a wait declared by the replaced session")
	}
	if decision.Hold != workflow.IdleHoldReminder {
		t.Fatalf("the fresh session's pod is held by %s, want %s: the old session's wait no longer suppresses its reminder",
			decision.Hold, workflow.IdleHoldReminder)
	}
}

const mergeWindow = "the merge window opens at 09:00 UTC"

func mergeRunOf(t *testing.T, pool *store.Pool, records record.Store, issue string, token claim.Token) record.Run {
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
	if !found || run.Ref.Kind() != record.PlaceMerge || run.Role != claim.RoleMerger || run.Claim != token || run.Mark != record.RunOpen {
		t.Fatalf("%s works %+v (found %t), want its own open merge run", token, run, found)
	}
	return run
}

func requireWaitOnMergeRun(t *testing.T, reader string, view *api.WaitView, id string, run record.Run) {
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

func TestReadRecordShowsAMergersDeclaredWaitOnItsMergeRun(t *testing.T) {
	t.Parallel()
	const session = "ses-merger-window"
	r := newLeftRig(t)
	r.put(record.Issue{Key: leftRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: leftRoot, Title: "root", Phase: phase.Merging, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true,
		LastDispatchSeq: 5})
	recordPullRequest(t, r.pool, r.records, leftRoot, "legion/"+leftRoot, 42, "head", record.PullRequestOpen)
	token := r.launch(leftRoot, leftRoot, claim.RoleMerger)
	secret := r.registersThroughTheAPI(token, session)
	r.runStarts(leftRoot, claim.RoleMerger)
	r.takeTask(token)
	run := mergeRunOf(t, r.pool, r.records, leftRoot, token)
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

	declared := r.call(http.MethodPost, "/legion/v1/claims/wait", api.WaitRequest{ClaimToken: token, SessionID: session, Secret: secret,
		WaitingOn: mergeWindow, WakeAt: time.Now().UTC().Add(time.Hour).Format(time.RFC3339)}, "")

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
	requireWaitOnMergeRun(t, "the declaration's answer", answer.Wait, id, run)
	if stored := mergeRunOf(t, r.pool, r.records, leftRoot, token); stored.Ref != run.Ref || stored.Wait == nil || stored.Wait.ID != id ||
		stored.Wait.Session != session || stored.Wait.EndedAt != nil {
		t.Fatalf("the merge run after the declaration is %+v, want the standing wait %s of session %s on %v", stored, id, session, run.Ref)
	}
	waits := recordedWaits()
	if len(waits) != 1 {
		t.Fatalf("the record of %s names the waits %+v, want the merger's one", leftRoot, waits)
	}
	requireWaitOnMergeRun(t, "read_record", waits[0], id, run)
	owed := r.call(http.MethodPost, "/legion/v1/claims/owed", api.OwedRequest{ClaimToken: token, SessionID: session, Secret: secret}, "")
	if owed.Code != http.StatusOK {
		t.Fatalf("the merger's owed answer = %d, want 200; body %s", owed.Code, owed.Body)
	}
	var told api.OwedResponse
	if err := json.Unmarshal(owed.Body.Bytes(), &told); err != nil {
		t.Fatalf("decode the merger's owed answer: %v", err)
	}
	requireWaitOnMergeRun(t, "the owed answer", told.Wait, id, run)
}

func TestAMergersDeclaredWaitCancelsItsBackstopAndArmsNoneUntilItEnds(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t)
	r.standAt(phase.Merging)
	records := record.NewStore()
	recordPullRequest(t, r.pool, records, pauseIssue, "legion/"+pauseIssue, 42, "head", record.PullRequestOpen)
	c := r.claim(claim.RoleMerger, supervise.StateSuspended)
	run := mergeRunOf(t, r.pool, records, pauseIssue, c.Token)
	c.GivenEntry, c.ServedEntry = run.Entry.Entry, run.Entry.Entry
	r.putClaim(c)
	runner := &outbox{pool: r.pool, records: r.pauses.records, trees: r.st, project: "legion",
		backstop: time.Hour, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	issue, err := runner.issue(r.ctx, pauseIssue)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{string(c.Token)}
	if err := runner.armBackstops(r.ctx, issue); err != nil {
		t.Fatal(err)
	}
	if got := openBackstopTokens(t, r.pool, pauseIssue); !slices.Equal(got, want) {
		t.Fatalf("the release of the merger with no wait armed %v, want %v", got, want)
	}
	at := time.Now().UTC()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutRunWait(ctx, tx, run.Ref, c.Token, record.RunWait{
			ID: "merge-window", WaitingOn: mergeWindow, Session: c.Session, TakenEntry: run.Entry.Entry,
			DeclaredAt: at, WakeAt: at.Add(time.Hour),
		})
	}); err != nil {
		t.Fatal(err)
	}

	if err := runner.armBackstops(r.ctx, issue); err != nil {
		t.Fatal(err)
	}

	if got := openBackstopTokens(t, r.pool, pauseIssue); len(got) != 0 {
		t.Fatalf("the release of the waiting merger kept or armed the backstops %v, want none", got)
	}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := records.EndRunWait(ctx, tx, run.Ref, "merge-window", "news", "test-news", at.Add(time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := runner.armBackstops(r.ctx, issue); err != nil {
		t.Fatal(err)
	}
	if got := openBackstopTokens(t, r.pool, pauseIssue); !slices.Equal(got, want) {
		t.Fatalf("the release after the merger's wait ended armed %v, want %v", got, want)
	}
}

func TestADueBackstopWakesNoMergerWhileItsDeclaredWaitStands(t *testing.T) {
	t.Parallel()
	const session = "ses-merger"
	w, pool, _ := wakeRuntime(t)
	ctx := context.Background()
	records := record.NewStore()
	merging := podIssueRecord()
	merging.Phase = phase.Merging
	putOutboxIssue(t, pool, records, merging)
	recordPullRequest(t, pool, records, pauseIssue, "legion/"+pauseIssue, 42, "head", record.PullRequestOpen)
	merger := mustClaimToken(t, pauseIssue, claim.RoleMerger)
	if err := w.idleStore.PutClaim(ctx, supervise.Claim{Token: merger, Project: "legion", Tree: pauseIssue, Issue: pauseIssue,
		Role: claim.RoleMerger, Generation: 1, ServingGeneration: 1, State: supervise.StateSuspended,
		SuspendedBy: supervise.SuspendedByReleased, Session: session}); err != nil {
		t.Fatalf("store the released merger: %v", err)
	}
	run := mergeRunOf(t, pool, records, pauseIssue, merger)
	released := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	if _, _, err := w.idleStore.RecordPodRelease(ctx, store.PodRelease{Project: "legion", Issue: pauseIssue, Generation: 1,
		Roles: []string{string(claim.RoleMerger)}, At: released}); err != nil {
		t.Fatalf("record the pod's release: %v", err)
	}
	if err := w.idleStore.ArmPodBackstop(ctx, store.PodWakeBackstop{Project: "legion", Issue: pauseIssue, Claim: merger,
		Role: claim.RoleMerger, ArmedAt: released, DueAt: time.Now().UTC().Add(-time.Minute)}); err != nil {
		t.Fatalf("arm the backstop: %v", err)
	}
	podRecords, err := w.idleStore.PodRecordsOf("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	engine := workflow.New(projectRecords{Store: records, project: "LEGION", wake: w.wakeOutbox, log: quietLogger()},
		workflow.Config{Project: "LEGION", Pods: podRecords, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	w.handlers = []intake.Handler{engine}
	declared := time.Now().UTC().Truncate(time.Microsecond)
	applyFact(t, pool, "api", "wait-declared:merge-window", intake.WaitDeclared{Run: run.Ref, Claim: merger, Session: session,
		ID: "merge-window", WaitingOn: mergeWindow, At: declared, WakeAt: declared.Add(time.Hour), TakenEntry: run.Entry.Entry}, engine)
	starts := func() int {
		t.Helper()
		var queued int
		if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = 'supervise' and issue = $1 and payload->>'op' = 'start'`,
			pauseIssue).Scan(&queued); err != nil {
			t.Fatalf("count the start rows of %s: %v", pauseIssue, err)
		}
		return queued
	}

	w.fireDueBackstops(ctx, time.Now().UTC())

	if got := openBackstopTokens(t, pool, pauseIssue); !slices.Equal(got, []string{string(merger)}) {
		t.Fatalf("the backstops of %s after a pass during the merger's wait = %v, want the merger's still armed", pauseIssue, got)
	}
	if queued := starts(); queued != 0 {
		t.Fatalf("a pass during the merger's wait queued %d start rows, want none: no backstop wakes a merger whose wait stands", queued)
	}
	applyFact(t, pool, "api", "wait-news:merge-window", intake.WaitNews{Issue: pauseIssue, Claim: merger, Session: session,
		ID: "merge-window"}, engine)

	w.fireDueBackstops(ctx, time.Now().UTC())

	if woken := backstopWokeClaim(t, pool); woken != merger {
		t.Fatalf("the backstop's wake after the wait ended queued a start for %s, want the merger %s", woken, merger)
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

func TestATaskWaitKeepsTheIssueSlotUntilTheOtherTasksWait(t *testing.T) {
	t.Parallel()
	r := newLeftRig(t)
	issue := record.Issue{Key: leftRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: leftRoot, Title: "Task waits", Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "U", HandedOver: true, LastDispatchSeq: 5}
	r.put(issue)
	holdSlot(t, r.pool, leftRoot)
	steps := []stepplan.Step{{Role: "implementer"}}
	tasks := []stepplan.Task{
		{ID: "dependencies", Text: "Update dependencies.", Steps: steps},
		{ID: "package", Text: "Update the package.", Steps: steps},
		{ID: "checks", Text: "Update the checks.", Steps: steps},
		{ID: "integrate", Text: "Integrate the three changes.", Steps: steps,
			Needs: []string{"dependencies", "package", "checks"}, Merges: true},
	}
	applyFact(t, r.pool, "api", "give-wait-plan", intake.PlanGiven{Issue: leftRoot, Generation: 1,
		GivenBy: mustClaimToken(t, leftRoot, claim.RoleArchitect), Plan: stepplan.Plan{ArtifactID: "wait-plan", Version: 1, Tasks: tasks}}, r.engine)
	if err := store.TransactScoped(r.engine.OpenFact(r.ctx), r.pool, "start the waiting plan's first steps", treelock.Exclusive(),
		func(ctx context.Context, tx pgx.Tx) error {
			if err := r.engine.StartFirstPhase(ctx, tx, issue, nil); err != nil {
				return err
			}
			return r.engine.SettleFact(ctx, tx)
		}); err != nil {
		t.Fatalf("start the plan's first steps: %v", err)
	}
	branches, err := r.runner.listDue(r.ctx, leftRoot, []record.OutboxKind{record.OutboxKindIssueBranch}, r.clock.Now())
	if err != nil || len(branches) != 1 {
		t.Fatalf("read the issue-branch setup row: got %d rows, error %v", len(branches), err)
	}
	if !r.runLifecycle(branches[0]) {
		t.Fatal("the issue-branch setup did not finish")
	}
	var stored *record.StoredPlan
	if err := store.TransactWith(r.ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stored, err = r.records.Plan(ctx, tx, leftRoot, issue.Generation)
		return err
	}); err != nil || stored == nil {
		t.Fatalf("read the started plan: present %t, error %v", stored != nil, err)
	}
	for _, id := range []string{"dependencies", "package"} {
		task, ok := stored.TaskOf(id)
		if !ok || task.StepWait != record.StepWaitJoin || task.JoinAttempt == 0 || len(task.Needs) != 0 {
			t.Fatalf("task %s = %+v, want an independent task waiting for its branch join", id, task)
		}
		applyFact(t, r.pool, "outbox", "wait-test-joined-"+id, intake.TaskJoined{
			Issue: leftRoot, Generation: issue.Generation, Task: id, Branch: task.BranchOf(leftRoot),
			Attempt: task.JoinAttempt, Head: branchBaseCommit,
		}, r.engine)
	}
	if held := slotHolders(t, r.pool); !slices.Equal(held, []string{leftRoot}) {
		t.Fatalf("slot holders before declaring any waits = %v, want [%s]", held, leftRoot)
	}
	if starts := entryStartRows(t, r.pool, leftRoot); len(starts) != 3 {
		t.Fatalf("the plan queued %d starts, want one per independent task while integrate waits for its inputs", len(starts))
	}
	deps := r.takeWaitSlotStart("dependencies")
	pack := r.takeWaitSlotStart("package")
	due := r.waitSlotStart("checks")
	_, runnable := r.waitSlotDueRow(due.row.ID)
	if _, found := r.sup.Machine(due.token); found || !runnable {
		t.Fatalf("checks before the wait has a claim %t and runnable start %t (row %d); want a runnable start and no claim yet", found, runnable, due.row.ID)
	}

	r.declareTaskWait(deps)
	r.requireTaskWaits("dependencies")
	if working := r.machine(pack.token).Claim(); working.State != supervise.StateWorking {
		t.Fatalf("package's claim is %s after dependencies declared a wait, want it still in its turn", working.State)
	}
	if held := slotHolders(t, r.pool); !slices.Contains(held, leftRoot) {
		t.Errorf("%s returned its admission slot after dependencies declared a wait while package was in a turn and checks had a step due; slot holders = %v, releasedForWaitAt = %v",
			leftRoot, held, r.issue(leftRoot).ReleasedForWaitAt)
	}
	due = r.waitSlotStart("checks")
	if _, ready := r.waitSlotDueRow(due.row.ID); !ready {
		_, claimed := r.sup.Machine(due.token)
		t.Fatalf("checks' queued start row %d is blocked from worker dispatch after dependencies declared a wait; claim %s exists = %t, launches = %d",
			due.row.ID, due.token, claimed, launchesOfToken(r.rt, due.token))
	}

	r.declareTaskWait(pack)
	r.requireTaskWaits("dependencies", "package")
	if held := slotHolders(t, r.pool); !slices.Contains(held, leftRoot) {
		t.Errorf("%s returned its admission slot with checks still due after both other workers declared waits; slot holders = %v", leftRoot, held)
	}
	checks := r.takeWaitSlotStart("checks")
	r.declareTaskWait(checks)
	r.requireTaskWaits("checks", "dependencies", "package")
	if held, released := slotHolders(t, r.pool), r.issue(leftRoot).ReleasedForWaitAt; slices.Contains(held, leftRoot) || released == nil {
		t.Fatalf("%s did not return its admission slot after checks, its last live task, declared a wait; slot holders = %v, releasedForWaitAt = %v",
			leftRoot, held, released)
	}
}

type waitSlotStart struct {
	entryStartRow
	token claim.Token
}

func (r *leftRig) waitSlotStart(task string) waitSlotStart {
	r.t.Helper()
	for _, start := range entryStartRows(r.t, r.pool, leftRoot) {
		if start.request.PlanTask != task {
			continue
		}
		token, err := start.request.ClaimOf("legion", leftRoot)
		if err != nil || !start.request.NeedsSlot || start.request.Entry == 0 {
			r.t.Fatalf("task %s start row %d: claim %s (%v), needs slot %t, entry %d; want a worker start with a slot and entry",
				task, start.row.ID, token, err, start.request.NeedsSlot, start.request.Entry)
		}
		return waitSlotStart{entryStartRow: start, token: token}
	}
	r.t.Fatalf("task %s has no queued worker start", task)
	return waitSlotStart{}
}

func (r *leftRig) waitSlotDueRow(id int64) (record.OutboxRow, bool) {
	r.t.Helper()
	rows, err := r.runner.listDue(r.ctx, leftRoot, []record.OutboxKind{record.OutboxKindSupervise}, r.clock.Now())
	if err != nil {
		r.t.Fatalf("read runnable worker starts: %v", err)
	}
	index := slices.IndexFunc(rows, func(row record.OutboxRow) bool { return row.ID == id })
	if index == -1 {
		return record.OutboxRow{}, false
	}
	return rows[index], true
}

type waitSlotWorker struct {
	token    claim.Token
	task     string
	session  string
	secret   string
	delivery string
	entry    int64
}

func (r *leftRig) takeWaitSlotStart(task string) waitSlotWorker {
	r.t.Helper()
	start := r.waitSlotStart(task)
	row, due := r.waitSlotDueRow(start.row.ID)
	if !due {
		r.t.Fatalf("%s's start row %d is blocked from worker dispatch; slot holders = %v", task, start.row.ID, slotHolders(r.t, r.pool))
	}
	_, agent, _ := start.token.Cut()
	token := r.token(leftRoot, claim.Role(agent))
	if err := r.runner.runRow(r.ctx, row); err != nil {
		r.t.Fatalf("execute %s's start row %d: %v", task, row.ID, err)
	}
	r.settle()
	if spawnsOfToken(r.rt, token) != 1 {
		r.t.Fatalf("start row %d did not launch %s's worker %s exactly once", start.row.ID, task, token)
	}
	session := "ses-wait-" + task
	secret := r.registersThroughTheAPI(token, session)
	held := r.machine(token).Claim()
	prompts := r.conns[token].Prompts()
	if held.Pending == nil || held.Pending.PlanTask != task || held.Pending.Entry != start.request.Entry ||
		len(prompts) != 1 || prompts[0].DeliveryID != held.Pending.ID {
		r.t.Fatalf("%s's claim %s has pending delivery %+v and %d prompts; want its own entry %d delivered to the worker",
			task, token, held.Pending, len(prompts), start.request.Entry)
	}
	delivery := held.Pending.ID
	r.must(token, supervise.StreamTurnStart{Claim: token, DeliveryID: delivery})
	if got := r.machine(token).Claim(); got.State != supervise.StateWorking || got.GivenEntry != start.request.Entry {
		r.t.Fatalf("%s's worker %s is %s with given entry %d, want a turn on entry %d", task, token, got.State, got.GivenEntry, start.request.Entry)
	}
	return waitSlotWorker{token: token, task: task, session: session, secret: secret, delivery: delivery, entry: start.request.Entry}
}

func (r *leftRig) declareTaskWait(worker waitSlotWorker) {
	r.t.Helper()
	reply := r.call(http.MethodPost, "/legion/v1/claims/wait", api.WaitRequest{ClaimToken: worker.token, SessionID: worker.session,
		Secret: worker.secret, WaitingOn: "An external check", WakeAt: r.clock.Now().Add(time.Hour).UTC().Format(time.RFC3339)}, "")
	if reply.Code != http.StatusOK {
		r.t.Fatalf("declare a wait for %s: status %d, body %s", worker.task, reply.Code, reply.Body)
	}
	var answer api.WaitResponse
	if err := json.Unmarshal(reply.Body.Bytes(), &answer); err != nil {
		r.t.Fatalf("decode %s's declared wait: %v", worker.task, err)
	}
	if w := answer.Wait; w == nil || w.ID == "" || w.Task != worker.task || w.Position != 1 || w.TakenEntry != worker.entry || w.Claim != worker.token {
		r.t.Fatalf("%s's declaration recorded %+v, want a wait on step 1 at entry %d on %s", worker.task, w, worker.entry, worker.token)
	}
	r.must(worker.token, supervise.StreamPromptResult{Claim: worker.token, DeliveryID: worker.delivery, AgentInvoked: true})
	r.must(worker.token, supervise.StreamTurnEnd{Claim: worker.token})
	if got := r.machine(worker.token).Claim(); got.State != supervise.StateIdle {
		r.t.Fatalf("%s's worker is %s after declaring its wait and ending its turn, want idle", worker.task, got.State)
	}
	r.admitPass()
}

func (r *leftRig) requireTaskWaits(want ...string) {
	r.t.Helper()
	var waiting []string
	if err := store.TransactWith(r.ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		runs, err := r.records.OpenRuns(ctx, tx, []string{leftRoot})
		if err != nil {
			return err
		}
		for _, run := range runs {
			if run.Wait != nil && run.Wait.EndedAt == nil {
				waiting = append(waiting, run.Ref.Task().String())
			}
		}
		return nil
	}); err != nil {
		r.t.Fatalf("read the tasks' stored waits: %v", err)
	}
	slices.Sort(waiting)
	if !slices.Equal(waiting, want) {
		r.t.Fatalf("the plan has open waits on %v, want %v", waiting, want)
	}
}
