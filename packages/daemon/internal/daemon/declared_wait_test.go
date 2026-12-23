package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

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

// A declared wait of a claim that was never released or suspended reaches its worker at its time.
// The implementer stands idle in its live session after the turn that declared the wait a minute
// ago; the wait's timer row comes due, the daemon applies its time (workflow's waitDue), and the
// start that time queues reaches the running session as a prompt naming the wait, with no launch
// of any kind. Idle pod release and its backstop are gone (plan p-agents), so this is what wakes a
// live worker whose wait heard no news.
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
	// A wait declared a minute ago that woke a minute after its declaration: due now. sg6 took the
	// one-minute floor off a declared wait (workflow.MaxWaitAhead is its one bound), so the minute is
	// this test's own.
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

// promptWithin is the prompt the daemon sends sh's agent within d, answering each negotiation and
// each question of whether the agent is in a turn before it, as Oh My Pi answers them out of a
// turn. It fails the test where none comes.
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
