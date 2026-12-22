package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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

// The idle release reads a declared wait through FillIdleClaims, not only FillIdleClaimsAt.
// The child keeps its own open run while its root closes and lingers, so judging the child as its
// own root would retain a wait that ended. A fresh session cannot keep the old session's wait.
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

// mergeWindow is the hold a merger of these cases waits on: a hold it cannot move, named in its
// declaration's text alone. Nothing of the daemon's records it, so the issue and its task stand
// unheld in merging, and the merger owes its merge throughout.
const mergeWindow = "the merge window opens at 09:00 UTC"

// mergeRunOf is the stored run token's claim works on issue at generation 1, read as the wait
// route reads it (record.Store.RunOfClaim), failing t unless it is that claim's own open merge
// run: the run a merger in merging works.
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

// requireWaitOnMergeRun fails t unless view, what reader answers of a wait, names the wait id on
// run, the merge run the merger works: its issue, generation, task, the merge kind, its position
// and attempt, and its claim.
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

// registersThroughTheAPI is bringUp through the daemon's own routes: the shim's hello, the agent's
// registration on session (POST /legion/v1/claims/register), which issues the secret the agent's
// later calls carry, and its ready (POST /legion/v1/claims/ready). It answers that secret.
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

// A merger in merging that waits on a hold it cannot move declares its wait through the daemon's
// own route, with the secret its registration issued, and the wait is recorded on the merge run
// it works. read_record (GET /legion/v1/issues/{key}/record, built from the state's own
// projection) and the owed answer name that run as the declaration's answer and the stored run
// do: the same task, the merge kind, its position and attempt, the merger's claim and the
// declaration's id. Before the declaration the record names no wait.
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
	// The merger's ready queued the start that hands it its merging task (workflow's
	// readyWorkerTask), which it takes: its claim then serves its generation's task, the stored run
	// the wait route reads (supervise.Claim.ServingRun).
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

// A merger in merging whose wait stands on the merge run it works is quiet past
// worker_silence_minutes, and the silence sweep writes it no start row and its architect no
// worker-silent notice, and leaves the wait standing. The sweep's fact is left unspent, so once
// the merger's session hears news that ends the wait, the next sweep applies the same fact and
// repairs the merger as it repairs any silent phase worker: one start row with its phase's resume
// task and one worker-silent notice. Each sweep's rows are read before anything runs them.
func TestAMergersDeclaredWaitKeepsTheSilenceSweepQuietUntilItEnds(t *testing.T) {
	t.Parallel()
	worker := claim.RoleMerger
	rig := newPodUpdateRig(t, silentWorker(worker))
	rig.movesTo(phase.Merging)
	rig.recordsItsPullRequest(record.PullRequestOpen)
	rig.assigns(worker, silenceEntry)
	token, session := rig.tokens[worker], rig.claimOf(worker).Session
	run := mergeRunOf(t, rig.pool, rig.records, podUpdateIssue, token)
	declared := rig.clock.Now().UTC()
	applyFact(t, rig.pool, "api", "wait-declared:merge-window", intake.WaitDeclared{Run: run.Ref, Claim: token, Session: session,
		ID: "merge-window", WaitingOn: mergeWindow, At: declared, WakeAt: declared.Add(time.Hour), TakenEntry: run.Entry.Entry}, rig.engine)
	rig.goesQuiet(worker)

	rig.sweepForSilence()

	if got := rig.starts(); len(got) != 0 {
		t.Fatalf("the supervise rows of %s while the merger's wait stands = %+v, want none: the wait explains its quiet", podUpdateIssue, got)
	}
	if notices := rig.silenceNotices(); len(notices) != 0 {
		t.Fatalf("the notices of %s while the merger's wait stands = %+v, want none: the wait explains its quiet", podUpdateIssue, notices)
	}
	if kept := mergeRunOf(t, rig.pool, rig.records, podUpdateIssue, token); kept.Ref != run.Ref || kept.Wait == nil ||
		kept.Wait.ID != "merge-window" || kept.Wait.EndedAt != nil {
		t.Fatalf("the merge run after the sweep is %+v, want the wait merge-window still standing on %v", kept, run.Ref)
	}
	applyFact(t, rig.pool, "api", "wait-news:merge-window", intake.WaitNews{Issue: podUpdateIssue, Claim: token, Session: session,
		ID: "merge-window"}, rig.engine)
	if ended := mergeRunOf(t, rig.pool, rig.records, podUpdateIssue, token); ended.Wait == nil || ended.Wait.EndedAt == nil {
		t.Fatalf("the merge run after the session's news is %+v, want its wait ended", ended)
	}

	rig.sweepForSilence()

	starts := rig.starts()
	if len(starts) != 1 || starts[0].Op != "start" || starts[0].Role != worker || starts[0].Phase != phase.Merging ||
		!starts[0].ResumeTask || starts[0].Task == "" {
		t.Fatalf("the supervise rows of %s once the wait ended = %+v, want the one start row with the merger's resume task",
			podUpdateIssue, starts)
	}
	notices := rig.silenceNotices()
	if len(notices) != 1 || notices[0].Kind != "worker-silent" || notices[0].Role != worker || notices[0].Phase != phase.Merging {
		t.Fatalf("the notices of %s once the wait ended = %+v, want the one worker-silent notice of the merger in merging",
			podUpdateIssue, notices)
	}
}

// The release of a merger's pod arms no backstop for it while its declared wait stands on its
// merge run, and cancels the backstop the release before it armed, as for a step's worker
// (TestADeclaredWaitCancelsOlderBackstopsBeforeTheNextRelease). With no wait, and again once the
// wait has ended, the release arms the merger's backstop.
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

// A backstop armed for a merger's released pod before the merger declared its wait, and due while
// that wait stands on its merge run, fires nothing and wakes nobody: the pass leaves its fact
// unspent, the row stays armed and no start row is queued. Once the merger's session hears news
// that ends the wait, the next pass fires the same row and wakes the merger, as it wakes a merger
// with no wait.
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
