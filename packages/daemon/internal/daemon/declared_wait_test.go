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

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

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

func TestADeclaredWaitOfALiveClaimSendsItsTimeTaskToTheRunningSession(t *testing.T) {
	t.Parallel()
	const waitingOn = "the remote check"
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	implementer := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
	r.seed(r.root(issue, phase.Implementing), implementer, r.running(issue, claim.RoleArchitect, supervise.StateIdle))
	r.boot()
	sh := r.dialShim(pauseRigBootToken(implementer.Token))
	var run record.Run
	if err := store.TransactWith(t.Context(), r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var found bool
		var err error
		run, found, err = r.records.RunOfClaim(ctx, tx, issue, 1, implementer.Token)
		if err == nil && !found {
			t.Fatalf("%s works no stored run of %s", implementer.Token, issue)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	declared := r.clock.Now().UTC().Add(-time.Minute)
	r.applyFact("api", "wait-declared:live-wait", intake.WaitDeclared{Run: run.Ref, Claim: implementer.Token, Session: implementer.Session,
		ID: "live-wait", WaitingOn: waitingOn, At: declared, WakeAt: declared.Add(time.Minute), TakenEntry: run.Entry.Entry})

	prompt := promptWithin(t, sh, 10*time.Second)

	if !strings.Contains(prompt.Message, "The time of your wait live-wait came.") || !strings.Contains(prompt.Message, waitingOn) {
		t.Fatalf("the live implementer was prompted %q, want its wait's time task naming live-wait and %q", prompt.Message, waitingOn)
	}
	if launched := r.rt.launchesOf(implementer.Token); len(launched) != 0 {
		t.Fatalf("the implementer was launched %+v, want its time task sent to the session that stood idle", launched)
	}
	if held := r.claim(implementer.Token); held.Pending == nil || held.Pending.WaitID != "live-wait" {
		t.Fatalf("the implementer holds the task %+v, want the time task of wait live-wait", held.Pending)
	}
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

func TestAWaitReleasesTheSlotWhenTheOwnerRetryNamesAnOlderOpenAcceptance(t *testing.T) {
	t.Parallel()
	r := newLeftRig(t)
	r.seedWaitRetryPlan(true)
	owner := r.token(leftRoot, claim.RoleArchitect)
	r.seedFailedWaitRetryClaim(owner, claim.RoleArchitect, "ses-wait-owner")
	r.declareWaitRetryFact(mustClaimToken(t, leftRoot, claim.RoleImplementer), "ses-wait-a", "wait-a", r.clock.Now().Add(time.Hour))
	r.requireTaskWaits("a")

	const entry = 2
	member := r.issue(leftRoot)
	if got := member.RunningAt(phase.Accepting); len(got) != 2 ||
		!slices.ContainsFunc(got, func(step record.RunningStep) bool { return step.Task == "b" && !step.Held }) ||
		!slices.ContainsFunc(got, func(step record.RunningStep) bool { return step.Task == "c" && !step.Held }) {
		t.Fatalf("projected owner acceptances = %+v, want b and c both open", got)
	}
	var older record.Run
	var rowID int64
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		place := record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 2}
		run, found, err := r.records.LatestRun(ctx, tx, leftRoot, place)
		if err != nil || !found || run.Mark != record.RunOpen || run.Claim != owner {
			t.Fatalf("task b's owner acceptance = %+v (found %t, error %v), want its open run", run, found, err)
		}
		older, err = restartRun(ctx, tx, r.records, run, owner, run.Entry, r.clock.Now().Add(-time.Minute))
		if err != nil {
			return err
		}
		chosen, found, err := r.records.RunOfClaim(ctx, tx, leftRoot, member.Generation, owner)
		if err != nil || !found || chosen.Mark != record.RunOpen || chosen.Ref.Task().String() != "c" || !chosen.StartedAt.After(older.StartedAt) {
			t.Fatalf("run selected for %s = %+v (found %t, error %v), want c open and newer than b", owner, chosen, found, err)
		}
		if err := r.records.PutPhase(ctx, tx, record.PhaseRow{Issue: leftRoot, Role: claim.RoleArchitect, Claim: owner,
			Entry: entry, EntryTask: "Accept task b.", EntryRaisedAt: r.clock.Now()}); err != nil {
			return err
		}
		step := older.Ref.Notice()
		start := record.SuperviseRequest{Op: "start", Tree: leftRoot, Role: claim.RoleArchitect,
			Generation: member.GenerationOf("start", claim.RoleArchitect), Phase: phase.Accepting,
			PlanTask: "b", Entry: entry, Task: "Accept task b.", OwnerStep: &step}
		row, err := workflow.StartRow(ctx, tx, r.records, leftRoot, start, r.clock.Now())
		if err != nil {
			return err
		}
		rowID, err = r.records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		t.Fatalf("record both owner acceptances and queue b's retry: %v", err)
	}
	if got := rolePhaseRow(t, r.pool, leftRoot, claim.RoleArchitect); got.Claim != owner || got.Entry != entry {
		t.Fatalf("stored architect phase row = %+v, want owner %s at entry %d", got, owner, entry)
	}
	rows := roleStartRows(t, r.pool, leftRoot, claim.RoleArchitect)
	if len(rows) != 1 || rows[0].row.ID != rowID || rows[0].request.Entry != entry || rows[0].request.OwnerStep == nil ||
		*rows[0].request.OwnerStep != older.Ref.Notice() || rows[0].request.PlanTask != "b" {
		t.Fatalf("queued owner starts = %+v, want only the current-entry retry %d of b's open acceptance", rows, rowID)
	}
	if got := slotHolders(t, r.pool); !slices.Equal(got, []string{leftRoot}) {
		t.Fatalf("slot holders before admission = %v, want only %s", got, leftRoot)
	}
	r.admitPass()
	if got := slotHolders(t, r.pool); len(got) != 0 {
		t.Errorf("slot holders while a waits and only the older owner retry is queued = %v, want none", got)
	}
	r.dispatchWaitRetryRow(rowID)
	if got := loggedMessages(t, r.logs.String(), startLeftLine); len(got) != 1 || got[0]["row"] != float64(rowID) {
		t.Fatalf("machine refusals in the outbox log = %v, want ErrStartLeft for row %d", got, rowID)
	}
	if got := launchesOfToken(r.rt, owner); got != 0 {
		t.Fatalf("owner launches after dispatch of b's refused retry = %d, want none", got)
	}
}

func TestAWaitKeepsTheSlotForACurrentTimedWakeOfAFailedSibling(t *testing.T) {
	t.Parallel()
	const expired, replacement = "wait-b", "wait-b-replacement"
	const session = "ses-wait-b"
	for _, tc := range []struct {
		name       string
		waitID     string
		endCause   string
		holders    []string
		wantLaunch int
	}{
		{name: "current", waitID: expired, endCause: "its time came", holders: []string{leftRoot}, wantLaunch: 1},
		{name: "superseded", waitID: replacement, endCause: "news reached the session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newLeftRig(t)
			r.seedWaitRetryPlan(false)
			worker := r.token(leftRoot, "implementer-2")
			r.seedFailedWaitRetryClaim(worker, claim.RoleImplementer, session)
			r.declareWaitRetryFact(worker, session, expired, r.clock.Now().Add(-time.Minute))
			applyFact(t, r.pool, "outbox", "retry-wait-due", intake.WaitDue{Issue: leftRoot, ID: expired}, r.engine)

			starts := roleStartRows(t, r.pool, leftRoot, claim.RoleImplementer)
			if len(starts) != 1 {
				t.Fatalf("worker starts after WaitDue = %+v, want only b's timed wake", starts)
			}
			wake := starts[0]
			target, err := wake.request.ClaimOf("legion", leftRoot)
			if err != nil || target != worker || wake.request.WaitID != expired || wake.request.Phase != "" ||
				wake.request.PlanTask != "" || wake.request.Entry != 0 || wake.request.Task == "" || wake.request.NeedsSlot || wake.request.RuleResume {
				t.Fatalf("timed wake = %+v (claim %s, error %v), want a phase-less start of b's failed worker for %s", wake.request, target, err, expired)
			}

			if tc.waitID == replacement {
				r.declareWaitRetryFact(worker, session, replacement, r.clock.Now().Add(time.Hour))
				applyFact(t, r.pool, "api", "retry-wait-replacement-news", intake.WaitNews{
					Issue: leftRoot, Claim: worker, Session: session, ID: replacement,
				}, r.engine)
			}
			r.declareWaitRetryFact(mustClaimToken(t, leftRoot, claim.RoleImplementer), "ses-wait-a", "wait-a", r.clock.Now().Add(time.Hour))
			r.requireTaskWaits("a")
			member := r.issue(leftRoot)
			if err := store.TransactWith(r.ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
				run, found, err := r.records.RunOfClaim(ctx, tx, leftRoot, 1, worker)
				if err != nil || !found || run.Ref.Task().String() != "b" || run.Mark != record.RunOpen ||
					run.Wait == nil || run.Wait.ID != tc.waitID || run.Wait.EndedAt == nil || run.Wait.EndCause != tc.endCause {
					t.Fatalf("b's open run and wait = %+v (found %t, error %v), want its ended wait %s with cause %q", run, found, err, tc.waitID, tc.endCause)
				}
				held, err := r.records.RoleRun(ctx, tx, worker, member, claim.RoleImplementer)
				if err != nil || held.Claim == nil || held.Claim.GivenEntry != 1 || run.Entry.Entry != 1 {
					t.Fatalf("failed worker claim = %+v, open entry = %d (error %v), want entry 1 already taken", held.Claim, run.Entry.Entry, err)
				}
				_, found, err = r.records.RunOfWait(ctx, tx, leftRoot, expired)
				if err != nil || found != (tc.waitID == expired) {
					t.Fatalf("lookup of wake wait %s found it = %t (error %v), want found = %t", expired, found, err, tc.waitID == expired)
				}
				return nil
			}); err != nil {
				t.Fatalf("read b's wait before admission: %v", err)
			}
			if got := slotHolders(t, r.pool); !slices.Equal(got, []string{leftRoot}) {
				t.Fatalf("slot holders before admission = %v, want only %s", got, leftRoot)
			}
			r.admitPass()
			if got := slotHolders(t, r.pool); !slices.Equal(got, tc.holders) {
				t.Errorf("slot holders after admission with a %s wake for b = %v, want %v", tc.name, got, tc.holders)
			}

			r.dispatchWaitRetryRow(wake.row.ID)
			if got := launchesOfToken(r.rt, worker); got != tc.wantLaunch {
				t.Fatalf("b's launches after dispatch of its %s wake = %d, want %d", tc.name, got, tc.wantLaunch)
			}
			if tc.waitID == replacement {
				const staleWaitStart = "outbox wait-time start is stale; finished without a launch or delivery"
				if got := loggedMessages(t, r.logs.String(), staleWaitStart); len(got) != 1 || got[0]["row"] != float64(wake.row.ID) {
					t.Fatalf("stale wait starts in the outbox log = %v, want row %d refused for its old wait", got, wake.row.ID)
				}
			}
		})
	}
}

func TestATimedWakeUsesItsOwnSiblingStepToCheckTheSavedSession(t *testing.T) {
	t.Parallel()
	const expired, session = "wait-b", "ses-wait-b"
	agentOf := func(task string) stepplan.AgentID {
		return stepplan.AgentOf(task, 1, stepplan.Step{Role: "implementer"}).ID()
	}
	for _, tc := range []struct {
		name       string
		savedAgent stepplan.AgentID
		launches   bool
	}{
		{name: "its own agent", savedAgent: agentOf("b"), launches: true},
		{name: "another task's agent", savedAgent: agentOf("a")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newLeftRig(t)
			r.seedWaitRetryPlan(false)
			worker := r.token(leftRoot, "implementer-2")
			c := supervise.Claim{Token: worker, Project: "legion", Tree: leftRoot, Issue: leftRoot, Role: claim.RoleImplementer,
				State: supervise.StateQueued, Generation: 1, ServingGeneration: 1, GivenEntry: 1, ServedEntry: 1,
				Session: session, SessionAgent: tc.savedAgent, SessionFile: leftSessionFile(session)}
			if _, _, err := createPinnedForTest(t, r.sup, r.ctx, c); err != nil {
				t.Fatal(err)
			}
			r.declareWaitRetryFact(worker, session, expired, r.clock.Now().Add(-time.Minute))
			applyFact(t, r.pool, "outbox", "retry-wait-due", intake.WaitDue{Issue: leftRoot, ID: expired}, r.engine)
			starts := roleStartRows(t, r.pool, leftRoot, claim.RoleImplementer)
			if len(starts) != 1 || starts[0].request.WaitID != expired || starts[0].request.Agent != "" {
				t.Fatalf("starts = %+v, want the single agentless timed wake for b", starts)
			}
			r.declareWaitRetryFact(mustClaimToken(t, leftRoot, claim.RoleImplementer), "ses-wait-a", "wait-a", r.clock.Now().Add(time.Hour))
			r.requireTaskWaits("a")
			r.admitPass()
			if holds := slices.Contains(slotHolders(t, r.pool), leftRoot); holds != tc.launches {
				t.Errorf("the issue holds a slot = %t, want %t while a waits", holds, tc.launches)
			}
			wake, due := r.waitSlotDueRow(starts[0].row.ID)
			if !due {
				t.Fatalf("the outbox cannot judge timed wake %d", starts[0].row.ID)
			}
			if err := r.runner.runRow(r.ctx, wake); err != nil {
				t.Fatal(err)
			}
			r.settle()
			if got := launchesOfToken(r.rt, worker); (got == 1) != tc.launches || got > 1 {
				t.Fatalf("b's launches = %d, want one = %t", got, tc.launches)
			}
			if got := r.machine(worker).Claim().Session; got != session {
				t.Fatalf("b's session = %q, want its original session %q", got, session)
			}
			r.requireTaskWaits("a")
		})
	}
}

func (r *leftRig) seedWaitRetryPlan(ownerAcceptances bool) {
	r.t.Helper()
	const generation = 1
	issue := record.Issue{Key: leftRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: leftRoot, Title: "Task waits", Phase: phase.Implementing, Generation: generation, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "U", HandedOver: true, LastDispatchSeq: 5}
	r.put(issue)
	holdSlot(r.t, r.pool, leftRoot)

	version := record.PlanVersion{Issue: leftRoot, Generation: generation, Version: 1, ArtifactID: "wait-retry-plan",
		Source: record.PlanSourceOwner, GivenBy: mustClaimToken(r.t, leftRoot, claim.RoleArchitect), GivenAt: r.clock.Now()}
	var tasks []record.PlanTask
	var steps []record.PlanStep
	entries := map[string]record.RunEntry{}
	addTask := func(task string, agent claim.Agent, accepting bool) {
		steps = append(steps, record.PlanStep{Issue: leftRoot, Generation: generation, Task: task, Position: 1,
			Role: "implementer", Agent: agent, Type: "implementation"})
		position := 1
		if accepting {
			position = 2
			steps = append(steps, record.PlanStep{Issue: leftRoot, Generation: generation, Task: task, Position: position,
				Role: "acceptance", AgentKey: "owner", Type: "review"})
		} else {
			entries[task] = record.RunEntry{Entry: 1}
		}
		tasks = append(tasks, record.PlanTask{Issue: leftRoot, Generation: generation, Task: task, PlanVersion: 1,
			BlockText: "Do " + task + ".", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: position}})
	}
	addTask("a", "implementer", false)
	addTask("b", "implementer-2", ownerAcceptances)
	if ownerAcceptances {
		addTask("c", "implementer-3", true)
	}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return seedRunningPlan(ctx, tx, r.records, version, tasks, steps, entries, nil)
	}); err != nil {
		r.t.Fatalf("seed the parallel waiting and retry tasks: %v", err)
	}
	worker := mustClaimToken(r.t, leftRoot, claim.RoleImplementer)
	if _, err := r.st.PutClaim(r.ctx, supervise.Claim{Token: worker, Project: "legion", Tree: leftRoot, Issue: leftRoot,
		Role: claim.RoleImplementer, State: supervise.StateIdle, Generation: 1, ServingGeneration: generation,
		Session: "ses-wait-a", GivenEntry: 1, ServedEntry: 1}); err != nil {
		r.t.Fatalf("store a's worker: %v", err)
	}
}

func (r *leftRig) seedFailedWaitRetryClaim(token claim.Token, role claim.Role, session string) {
	r.t.Helper()
	failed := supervise.Claim{Token: token, Project: "legion", Tree: leftRoot, Issue: leftRoot, Role: role,
		State: supervise.StateFailed, Generation: 1, ServingGeneration: 1, Session: session, SessionFile: leftSessionFile(session),
		Failure: "launch failures ran out", FailureCause: supervise.CauseNeverRegistered, FailedAt: r.clock.Now().Add(-time.Minute)}
	if role == claim.RoleImplementer {
		failed.GivenEntry, failed.ServedEntry = 1, 1
	}
	machine, _, err := createPinnedForTest(r.t, r.sup, r.ctx, failed)
	if err != nil {
		r.t.Fatalf("seed failed claim %s: %v", token, err)
	}
	if got := machine.Claim(); got.State != supervise.StateFailed || got.Session != session {
		r.t.Fatalf("claim %s = %s in %q, want failed in %q", token, got.State, got.Session, session)
	}
}

func (r *leftRig) declareWaitRetryFact(token claim.Token, session, id string, wakeAt time.Time) {
	r.t.Helper()
	member := r.issue(leftRoot)
	var run record.Run
	if err := store.TransactWith(r.ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var found bool
		var err error
		run, found, err = r.records.RunOfClaim(ctx, tx, leftRoot, member.Generation, token)
		if err == nil && (!found || run.Mark != record.RunOpen) {
			r.t.Fatalf("claim %s's run = %+v (found %t), want an open run to declare wait %s", token, run, found, id)
		}
		return err
	}); err != nil {
		r.t.Fatalf("read the run for wait %s: %v", id, err)
	}
	applyFact(r.t, r.pool, "api", "retry-wait-"+id, intake.WaitDeclared{
		Run: run.Ref, Claim: token, Session: session, ID: id, WaitingOn: "An external check",
		At: wakeAt.Add(-time.Hour), WakeAt: wakeAt, TakenEntry: run.Entry.Entry,
	}, r.engine)
}

func (r *leftRig) dispatchWaitRetryRow(rowID int64) {
	r.t.Helper()
	row, due := r.waitSlotDueRow(rowID)
	if !due {
		r.t.Fatalf("queued retry row %d is not due for %s", rowID, leftRoot)
	}
	if err := r.runner.runRow(r.ctx, row); err != nil {
		r.t.Fatalf("dispatch retry row %d: %v", rowID, err)
	}
	r.settle()
	if rows := r.outboxRows(`select id, kind, issue, payload from outbox where id = $1`, rowID); len(rows) != 0 {
		r.t.Fatalf("retry row %d remains queued after dispatch: %+v", rowID, rows)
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

func TestAReleasedSlotReturnsForAnOwedEntryWhileItsSiblingStillWaits(t *testing.T) {
	t.Parallel()
	for _, state := range []supervise.ClaimState{supervise.StateWorking, supervise.StateIdle} {
		t.Run(string(state), func(t *testing.T) {
			replayOwedSiblingEntry(t, state)
		})
	}
}

func replayOwedSiblingEntry(t *testing.T, state supervise.ClaimState) {
	t.Helper()
	r := newLeftRig(t)
	issue := record.Issue{Key: leftRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: leftRoot, Title: "A worker owes a new entry", Phase: phase.Admitted, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "U", HandedOver: true, LastDispatchSeq: 5}
	r.put(issue)
	holdSlot(t, r.pool, leftRoot)
	steps := []stepplan.Step{{Role: "implementer"}}
	tasks := []stepplan.Task{
		{ID: "waiting", Text: "Wait for the remote check.", Steps: steps},
		{ID: "worker", Text: "Update the package.", Steps: steps},
		{ID: "integrate", Text: "Integrate both changes.", Steps: steps, Needs: []string{"waiting", "worker"}, Merges: true},
	}
	applyFact(t, r.pool, "api", "give-recovery-plan", intake.PlanGiven{Issue: leftRoot, Generation: 1,
		GivenBy: mustClaimToken(t, leftRoot, claim.RoleArchitect), Plan: stepplan.Plan{ArtifactID: "recovery-plan", Version: 49, Tasks: tasks}}, r.engine)
	if err := store.TransactScoped(r.engine.OpenFact(r.ctx), r.pool, "start the recovery plan", treelock.Exclusive(),
		func(ctx context.Context, tx pgx.Tx) error {
			if err := r.engine.StartFirstPhase(ctx, tx, issue, nil); err != nil {
				return err
			}
			return r.engine.SettleFact(ctx, tx)
		}); err != nil {
		t.Fatal(err)
	}

	waiting := r.takeWaitSlotStart("waiting")
	worker := r.takeWaitSlotStart("worker")
	r.must(worker.token, supervise.StreamPromptResult{Claim: worker.token, DeliveryID: worker.delivery, AgentInvoked: true})
	r.must(worker.token, supervise.StreamTurnEnd{Claim: worker.token})
	if state == supervise.StateWorking {
		r.must(worker.token, supervise.StreamTurnStart{Claim: worker.token})
	}
	r.declareTaskWait(waiting)
	nextEntry := worker.entry + 4
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		run, found, err := r.records.RunOfClaim(ctx, tx, leftRoot, issue.Generation, worker.token)
		if err != nil {
			return err
		}
		if !found || run.Entry.Entry != worker.entry {
			t.Fatalf("worker run = %+v (found %t), want entry %d", run, found, worker.entry)
		}
		entry := run.Entry
		entry.Entry = nextEntry
		entry.Task = "Work the current entry. Issue: " + leftRoot
		if _, err := restartRun(ctx, tx, r.records, run, worker.token, entry, r.clock.Now()); err != nil {
			return err
		}
		return r.records.ReleaseSlotForWait(ctx, tx, leftRoot, r.clock.Now())
	}); err != nil {
		t.Fatal(err)
	}
	r.requireTaskWaits("waiting")
	before := r.machine(worker.token).Claim()
	sentBefore := len(r.conns[worker.token].Prompts())
	if before.State != state || before.GivenEntry != worker.entry || before.Pending != nil ||
		slices.Contains(slotHolders(t, r.pool), leftRoot) || r.issue(leftRoot).ReleasedForWaitAt == nil {
		t.Fatalf("claim before recovery = %s, given %d, pending %+v, slots %v, wait-release mark %v",
			before.State, before.GivenEntry, before.Pending, slotHolders(t, r.pool), r.issue(leftRoot).ReleasedForWaitAt)
	}

	r.admitPass()
	if held := slotHolders(t, r.pool); !slices.Contains(held, leftRoot) {
		t.Fatalf("owed entry %d did not get its issue's slot while another task waited: holders = %v", nextEntry, held)
	}
	start := r.waitSlotStart(worker.task)
	row, due := r.waitSlotDueRow(start.row.ID)
	if !due || start.request.Entry != nextEntry || start.token != worker.token {
		t.Fatalf("start for owed entry %d: %+v, due %t", nextEntry, start, due)
	}
	if err := r.runner.runRow(r.ctx, row); err != nil {
		t.Fatal(err)
	}
	r.settle()
	queued := r.machine(worker.token).Claim()
	wantSent := sentBefore
	if state == supervise.StateIdle {
		wantSent++
	}
	if queued.State != state || queued.Session != before.Session || queued.Generation != before.Generation ||
		queued.GivenEntry != nextEntry || queued.Pending == nil || queued.Pending.Entry != nextEntry ||
		len(r.conns[worker.token].Prompts()) != wantSent {
		t.Fatalf("claim after queueing entry %d = %s, session %q, generation %d, given %d, pending %+v, prompts %d",
			nextEntry, queued.State, queued.Session, queued.Generation, queued.GivenEntry, queued.Pending, len(r.conns[worker.token].Prompts()))
	}

	if state == supervise.StateWorking {
		r.must(worker.token, supervise.StreamTurnEnd{Claim: worker.token})
		r.settle()
	}
	sent := r.conns[worker.token].Prompts()
	if len(sent) != sentBefore+1 || sent[len(sent)-1].DeliveryID != queued.Pending.ID {
		t.Fatalf("sent %d prompts, want exactly one more for entry %d with delivery %s", len(sent), nextEntry, queued.Pending.ID)
	}
	if pending := r.machine(worker.token).Claim().Pending; pending == nil || !pending.ConfirmedAt.IsZero() {
		t.Fatalf("pending delivery before the worker takes its turn = %+v, want an unconfirmed delivery", pending)
	}
	r.must(worker.token, supervise.StreamTurnStart{Claim: worker.token, DeliveryID: queued.Pending.ID})
	taken := r.machine(worker.token).Claim()
	if taken.Session != before.Session || taken.Pending == nil || taken.Pending.ID != queued.Pending.ID || taken.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("claim after taking entry %d = session %q, pending %+v, want the original session and confirmed delivery", nextEntry, taken.Session, taken.Pending)
	}
	r.requireTaskWaits("waiting")
}
