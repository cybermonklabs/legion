// The live proof of dispatch://INFRA-3518's c-task-ends, its part 2: the task of a production
// check's look that the turn match fails for ends with its look when the look's bound ends it, and
// the next look's task, with a look id of its own, takes its place. The tester's claim holds look
// 1's task unconfirmed behind a turn of the agent's own (busyTurn) when the bound comes due, so
// only the look fence drops it: workflow's lookHolds, which run hands the supervisor (daemon.go,
// plan.lookHolds and LookHolds). Supervise reads a missing fence as "every delivery holds", and the
// faster tests of the fence (look_task_ends_test.go's TestALooksTaskEndsAtEveryPlace,
// outbox_check_test.go, api's handoff_check_look_id_test.go, supervise's look_task_test.go) each
// set it themselves, so a run that dropped either line passes them. Here the claim would keep the
// ended look's task, look 2's start would wait on `a delivery is already pending`, and the test
// fails at next-look.
//
// It is an ordinary test of the package, which CI's daemon-live job runs by name, on the job's
// PostgreSQL and the package's test NATS server (newLiveIssueProof, through newLiveProof), with the
// job's git and jj 0.38 or later, which the daemon's boot refuses to start without. The daemon's
// log goes to the test's directory under LEGION_TEST_DAEMON_LOG_DIR (liveLogDir).
//
// The step prints `== <step>`, what it observed and `ok <step>`, or `FAIL <step> at <assertion>`,
// naming the assertion it failed at (lookIDLive.fails): check-opened, look-id, next-look, own-id,
// pending or silent.
//
// The daemon is booted as this package's other whole-daemon proofs boot it (startDaemonLogging
// over the fake runtime, liveIssueProof of live_issue_proof_test.go). The fixture is a tree of the
// run's own project: a root in accepting and its child, the issue whose production check the step
// drives, as api/handoff_check_route_test.go's fixture holds them. The child reaches testing as
// production's does — its implementer, a launch the previous daemon never recorded that the boot
// relaunches, takes the implementing task the daemon sends it and completes over HTTP in that
// task's turn, and its tester takes the testing task over the worker stream — and closes merged as
// that fixture closes it, since a merge during testing closes nothing: GitHub's merge of its pull
// request arrives while it is in testing, and a person then moves it to done on Dispatch, which
// opens the check and starts its first look on the tester's claim, which a child's close spares.
//
// The tester's agent is a raw shim (lookIDAgent over liveClaimant): it reads every frame the
// daemon sends on a goroutine of its own, answers the protocol negotiation and the state probe
// (get_state) as the real shim and Oh My Pi do, answers busy (the pinned Oh My Pi's session_busy)
// each prompt that arrives in a turn, and hands every other prompt to the step. The daemon's wait
// for a turn is the machines' clock, still (fakeRuntime's stillClock). A look's bound and a look's
// wake are brought forward by SQL on outbox.next_at, and the outbox is swept every
// lookIDOutboxSweep so the row runs then. What the proof stands in for lies outside the change:
// Dispatch is liveDispatch (lookIDDispatch), GitHub is liveGitHub, Envoy's listener for the
// daemon's notices is the package's noticeListener, and no agent runs.
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// The run's fixed values: the base branch of the pull request and the head the checked issue's
// pull request is at and merges at.
const (
	lookIDBranch = "main"
	lookIDHead   = "c0ffee0000000000000000000000000000000001"
)

// lookIDWait bounds every wait of the step for the daemon to do what it is driven to.
const lookIDWait = 2 * time.Minute

// lookIDOutboxSweep is how often the daemon sweeps its outbox lanes (overrides.outboxSweep): the
// sweep is what runs a row whose due time the step brought forward by SQL, a look's bound or a
// look's wake, where the lane's own timer still waits for the time the row was queued for.
const lookIDOutboxSweep = time.Second

// What the driver reads of a look's task (workflow's checkTask): lookIDLine is the line that gives
// the look's id, lookIDOpenedLine the part that gives the check's opening time, and lookIDNumber
// the look's number.
var (
	lookIDLine       = regexp.MustCompile("look id `([^`]+)`")
	lookIDOpenedLine = regexp.MustCompile("check_opened_at `([^`]+)`")
	lookIDNumber     = regexp.MustCompile(`Look (\d+), woken by`)
)

// checkTaskLeadText opens every task of a production check's look (workflow's checkTaskLead).
const checkTaskLeadText = "Production check of "

// lookIDLive is one run of the proof: the test, and the assertion the step failed at.
type lookIDLive struct {
	t  *testing.T
	at string
}

// TestProductionCheckLookIDLive drives the proof's step on a daemon of its own.
func TestProductionCheckLookIDLive(t *testing.T) {
	// Not parallel: a live proof of the whole daemon, whose step holds wall-clock bounds (the
	// daemon's sends and each wait's own) that the parallel tests' load could make it miss.
	r := &lookIDLive{t: t}
	r.run("task ends with its look, part 2", r.endsByBound)
}

// ---- how the step runs and fails -----------------------------------------------------------------

// run runs the step between its `== name` and `ok name (<s>s)` lines. A step that fails prints
// `FAIL name at <assertion> (<s>s)`, naming the assertion it failed at (fails).
func (r *lookIDLive) run(name string, body func()) {
	started := time.Now()
	defer func() {
		if r.t.Failed() {
			fmt.Printf("FAIL %s at %s (%ds)\n", name, r.atOrWait(), int(time.Since(started).Seconds()))
		}
	}()
	fmt.Printf("== %s\n", name)
	body()
	if !r.t.Failed() {
		fmt.Printf("ok %s (%ds)\n", name, int(time.Since(started).Seconds()))
	}
}

// atOrWait is the assertion the step failed at, or the words for a failure of a wait or a read of
// its own, which names no assertion.
func (r *lookIDLive) atOrWait() string {
	if r.at == "" {
		return "none of its named assertions (a wait or a read of its own)"
	}
	return r.at
}

// fails ends the step at its named assertion, which run prints.
func (r *lookIDLive) fails(assertion, format string, args ...any) {
	r.t.Helper()
	r.at = assertion
	r.t.Fatalf(assertion+": "+format, args...)
}

// note prints what the step drove or read, under its heading.
func (r *lookIDLive) note(format string, args ...any) {
	fmt.Printf("   "+format+"\n", args...)
}

// ---- the step ------------------------------------------------------------------------------------

// endsByBound is the step: the child reaches testing, its tester's testing turn ends and its task
// retires, and the child closes merged, which opens the check at look 1 and sends look 1's task to
// the idle tester. The tester answers it busy in a turn of its own (busyTurn), and look 1's bound,
// brought forward, ends the look while that turn runs; the turn then ends. The end of look 1
// suspended the tester, whose pane closes (stopAgent); the wake of look 2, brought forward, starts
// look 2 and resumes the tester's session, and look 2's task reaches the resumed connection
// (nextLook). No text of the ended look reaches either connection after it ended (silent).
func (r *lookIDLive) endsByBound() {
	f := r.fixture()
	f.seedImplementing()
	f.boot()
	tester := f.toTesting()
	tester.finish()
	tester.awaitIdle("the tester's testing turn to end and its task to retire")
	check := f.closeMerged()
	task := tester.prompt("the look-1 task", checkTaskLeadText)
	r.busyTurn(f, tester, task)
	firstID := tester.readLook(task)
	r.note("look 1's task reached the tester, which began a turn of its own while that send was in flight and answered it busy")
	ended := time.Now()
	f.boundComesDue()
	tester.finish()
	r.note("look 1's bound, brought forward while that turn ran, ended it; the turn then ended")
	f.awaitSuspended(claim.RoleTester, "the end of look 1 to suspend the tester")
	f.stopAgent(tester)
	launched := f.launches(claim.RoleTester)
	f.wakeComesDue(2)
	resumed := f.resume(claim.RoleTester, "ses_tester", launched, "look 2's start to resume the tester")
	r.nextLook(f, resumed, 2, check.OpenedAt, firstID)
	r.silent("silent", ended, 2, check.OpenedAt, tester, resumed)
}

// busyTurn is the turn match failing for task, a look's task that reached a's connection while
// the agent was in no turn: the agent begins a turn of its own while that send is in flight and
// answers the prompt busy, as Oh My Pi answers a prompt while a turn streams. The daemon takes
// that turn for no task's, and task waits for its end unread and unconfirmed: no prompt of it was
// acknowledged, so no result of a turn ever names it.
func (r *lookIDLive) busyTurn(f *lookIDFixture, a *lookIDAgent, task shimwire.Prompt) {
	f.t.Helper()
	a.begin("")
	mark := f.logMark()
	a.busy(task)
	f.awaitLogged("the daemon to read the busy answer to the look's send", mark, a.role, "supervise: the agent refused the prompt", map[string]any{"delivery": task.DeliveryID})
}

// lookOf reads text as a look's task (workflow's checkTask): the look's number and the opening
// time of its check, and whether text is a look's task that gives both.
func lookOf(text string) (int, time.Time, bool) {
	number, opened := lookIDNumber.FindStringSubmatch(text), lookIDOpenedLine.FindStringSubmatch(text)
	if !strings.Contains(text, checkTaskLeadText) || number == nil || opened == nil {
		return 0, time.Time{}, false
	}
	n, err := strconv.Atoi(number[1])
	if err != nil {
		return 0, time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, opened[1])
	if err != nil {
		return 0, time.Time{}, false
	}
	return n, at, true
}

// isLook says whether text is the task of look n of the check opened at opened.
func isLook(text string, n int, opened time.Time) bool {
	got, at, ok := lookOf(text)
	return ok && got == n && at.Equal(opened)
}

// silent fails the step at assertion when the task of any look but look n of the check opened at
// opened reached the connection of one of agents after since, answered busy or not: the text of a
// look that had ended, sent again.
func (r *lookIDLive) silent(assertion string, since time.Time, n int, opened time.Time, agents ...*lookIDAgent) {
	r.t.Helper()
	for _, a := range agents {
		for _, got := range a.since(since) {
			if strings.Contains(got.prompt.Message, checkTaskLeadText) && !isLook(got.prompt.Message, n, opened) {
				r.fails(assertion, "the task of an ended look reached the %s's connection %s after it ended (answered busy: %t): %s",
					a.role, got.at.Sub(since).Round(time.Millisecond), got.busy, firstLine(got.prompt.Message))
			}
		}
	}
	r.note("no text of an ended look reached the tester's connection after it ended")
}

// nextLook waits for the task of look n of the check opened at opened to reach a's connection and
// holds it to what the step passes on (ownLook). A text of another look that reaches the
// connection first is the text of a look that ended, sent again: with one, the step fails at
// next-look once the start row of look n names what it waits on (startRowError), and with none
// once the wait runs out, naming those texts, what the claim holds and that start row's last error
// — with no look fence, `a delivery is already pending`, the ended look's task the claim keeps. A
// task that is no look's the agent takes and works in a turn of its own (workNoLooksTask), and look
// n's task follows it.
func (r *lookIDLive) nextLook(f *lookIDFixture, a *lookIDAgent, n int, opened time.Time, ended ...string) {
	r.t.Helper()
	deadline := time.Now().Add(lookIDWait)
	var others []string
	for {
		if prompt, came := a.next(time.Second); came {
			switch {
			case isLook(prompt.Message, n, opened):
				r.ownLook(f, a, prompt, n, opened, ended)
				return
			case strings.Contains(prompt.Message, checkTaskLeadText):
				others = append(others, firstLine(prompt.Message))
			default:
				r.workNoLooksTask(a, prompt)
			}
		}
		if waits := f.startRowError(n); (len(others) > 0 && waits != "") || time.Now().After(deadline) {
			held := f.claimView(a.role)
			r.fails("next-look", "the task of look %d did not reach the %s's connection; %d texts of other looks did (%s); its claim is %s holding %s; the start row of look %d last met %q",
				n, a.role, len(others), strings.Join(others, " | "), held.State, describeHeld(held.Pending), n, waits)
		}
	}
}

// ownLook holds prompt, the task of look n of the check opened at opened, to what the step passes
// on: it gives a look id of its own — none an ended look's task gave (ended), and the one the store
// holds for look n of that check (storedLookID) — and it is the claim's pending task, whose stored
// look id is that id.
func (r *lookIDLive) ownLook(f *lookIDFixture, a *lookIDAgent, prompt shimwire.Prompt, n int, opened time.Time, ended []string) {
	r.t.Helper()
	id := a.readLook(prompt)
	if reused, stored := slices.Contains(ended, id), f.storedLookID(n, opened); reused || id != stored {
		r.fails("own-id", "look %d's task gives the look id of an ended look: %t; the id the store holds for look %d: %t, want false and true",
			n, reused, n, id == stored)
	}
	task, lookID := f.pendingTask(a.role)
	if !isLook(task, n, opened) || lookID != id {
		r.fails("pending", "the %s's claim holds %q, with the look id of the task that reached it: %t; want the task of look %d",
			a.role, firstLine(task), lookID == id, n)
	}
	r.note("look %d's task reached the %s's connection with its own number and look id, and is the claim's pending task", n, a.role)
}

// workNoLooksTask is the agent taking and working prompt, a task that is no look's — the daemon's
// own record of what the last let-go of the process ended (supervise's queueRelaunch, which the
// ready after a relaunch or a resume delivers) — in a turn of its own, as an agent does.
func (r *lookIDLive) workNoLooksTask(a *lookIDAgent, prompt shimwire.Prompt) {
	r.t.Helper()
	a.ack(prompt)
	a.begin(prompt.ID)
	a.finish()
	r.note("the %s took and worked a task that is no look's: %s", a.role, firstLine(prompt.Message))
}

// ---- the fixture: a daemon over a tree whose child's check the step drives -----------------------

// lookIDFixture is the run's daemon and the tree it runs: liveIssueProof grown for a child, whose
// key is the proof's issue and whose pull request is the proof's, under a root of its own; the
// sequence number of the child's latest Dispatch event, which each move raises; and the daemon's
// own log kept in memory as it is written.
type lookIDFixture struct {
	liveIssueProof
	r        *lookIDLive
	root     string
	rootGate record.DesignGate
	seq      int
	// logged is the running daemon's own log, kept in memory as it is written.
	logged *recordingLog
	// implementer is the implementer that walked the checked issue to testing (toTesting), whose
	// pane the close stops (closeMerged).
	implementer *liveClaimant
}

// fixture readies the run's daemon over a fresh project, its tree not yet seeded and the daemon
// not yet booted: the child is the proof's issue, under `production_check: tester`, with a check
// bound of two weeks, the shipped default. GitHub's stand-in serves the proof's pull request
// (liveGitHub), and Dispatch's is lookIDDispatch.
func (r *lookIDLive) fixture() *lookIDFixture {
	r.t.Helper()
	p := newLiveIssueProof(r.t, lookIDBranch, "the child whose production check a report names by its look id")
	f := &lookIDFixture{liveIssueProof: p, r: r, root: p.cfg.Project + "-1", seq: 1}
	f.key = p.cfg.Project + "-2"
	f.cfg.Projects = map[string]config.Project{f.cfg.Project: {ProductionCheck: claim.RoleTester}}
	f.cfg.ProductionCheckBound = 336 * time.Hour
	f.serveGitHub(&liveGitHub{sha: lookIDHead})
	f.rootGate = openSpecGate(f.root, 1)
	board := httptest.NewServer(lookIDDispatch{liveDispatch: f.board, gate: f.rootGate})
	r.t.Cleanup(board.Close)
	f.cfg.DispatchURL = board.URL
	return f
}

// lookIDDispatch serves the root's approved spec and returns not found for artifact reviews.
// The design gate reads the approval, and design news records the reviews as unreadable.
// The embedded board serves the other routes.
type lookIDDispatch struct {
	*liveDispatch
	gate record.DesignGate
}

func (b lookIDDispatch) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method == http.MethodGet && req.URL.Path == "/api/v1/artifacts/"+b.gate.ArtifactID {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"approval":{"state":"approved","version":%d,"latest_version":%d}}`,
			*b.gate.ApprovedVersion, b.gate.LatestVersion)
		return
	}
	if req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/api/v1/artifacts/") && strings.HasSuffix(req.URL.Path, "/reviews") {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"code":"`+dispatch.ArtifactNotFound+`","error":"artifact not found"}`)
		return
	}
	b.liveDispatch.ServeHTTP(w, req)
}

// seedRoot records the root as api/handoff_check_route_test.go's fixture holds it: handed to
// Legion, in accepting, holding its tree's admission slot, its lifecycle open under the workflow,
// and on Dispatch's board. A root in accepting had its spec approved before its children ran, so
// its design gate stands open (openSpecGate).
func (f *lookIDFixture) seedRoot(ctx context.Context, tx pgx.Tx) error {
	if err := f.records.PutIssue(ctx, tx, record.Issue{
		Key: f.root, Repo: liveRepo, DefaultBranch: lookIDBranch, GitHubRepo: liveRepo, Tree: f.root, Project: f.cfg.Project,
		Title: "the tree the checked child merges in", Phase: phase.Accepting, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "M", LastDispatchSeq: 1, HandedOver: true,
	}); err != nil {
		return err
	}
	if err := f.records.PutGate(ctx, tx, f.rootGate); err != nil {
		return err
	}
	return f.admit(ctx, tx, f.root)
}

// seedImplementing records the tree as the daemon holds it the moment the child's implementer
// began work: the root (seedRoot), the child implementing on an open pull request at lookIDHead,
// and the child's implementer's claim as a launch a previous daemon began and never recorded,
// serving run 1, which the boot relaunches, as liveIssueProof's seedImplementing does for a root.
func (f *lookIDFixture) seedImplementing() {
	t := f.t
	t.Helper()
	ctx := context.Background()
	f.board.show(f.root, "in_progress")
	// Dispatch shows the root's spec approved at its latest version, as its gate row records it,
	// for the read before each start of a gated step (the outbox's designGateStandsInDispatch).
	f.board.approve(openSpecGate(f.root, 1).ArtifactID, 1, 1)
	f.board.place(f.key, "in_progress", f.root, false)
	parent := f.root
	f.write("the tree, the child's pull request and the root's slot", func(tx pgx.Tx) error {
		if err := f.seedRoot(ctx, tx); err != nil {
			return err
		}
		if err := f.records.PutIssue(ctx, tx, record.Issue{
			Key: f.key, Repo: liveRepo, DefaultBranch: lookIDBranch, GitHubRepo: liveRepo, Tree: f.root, Parent: &parent,
			Project: f.cfg.Project, Title: f.title, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
			Rank: "N", LastDispatchSeq: 1,
		}); err != nil {
			return err
		}
		return f.records.PutPullRequest(ctx, tx, record.PullRequest{
			State: record.PullRequestOpen, Issue: f.key, Repo: liveRepo, Number: f.number, Branch: claim.IssueBranch(f.key),
			HeadSHA: lookIDHead, Base: lookIDBranch, Failing: []string{},
		})
	})
	if _, err := f.st.OpenTreeLifecycle(ctx, f.project, f.root, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", f.root, err)
	}
	if _, err := f.st.AdmitClaim(ctx, supervise.Claim{
		Token: f.token(claim.RoleImplementer), Project: f.project, Tree: f.root, Issue: f.key, Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
		ServingGeneration: 1,
	}); err != nil {
		t.Fatalf("record the implementer's unfinished launch: %v", err)
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		writePrompt(t, f.cfg, f.token(role))
	}
}

// boot starts the whole daemon on the store as it stands, as liveIssueProof.boot does, with the
// daemon's own log also kept in memory as it is written (recordingLog) and the outbox swept every
// lookIDOutboxSweep.
func (f *lookIDFixture) boot() {
	f.t.Helper()
	f.rt.InPod = true
	o := fakeRuntime(f.rt, f.built)
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = f.github.url
	o.outboxSweep = lookIDOutboxSweep
	f.logged = newRecordingLog(f.log())
	f.d = startDaemonLogging(f.t, f.cfg, o, slog.New(f.logged))
}

// exec runs one statement against the daemon's store, failing the step with what it was for.
func (f *lookIDFixture) exec(what, statement string, args ...any) {
	f.t.Helper()
	if _, err := f.st.Pool().Exec(context.Background(), statement, args...); err != nil {
		f.t.Fatalf("%s: %v", what, err)
	}
}

// awaitCheck waits for the child's check to hold what want says, and returns it.
func (f *lookIDFixture) awaitCheck(what string, want func(record.ProductionCheck) bool) record.ProductionCheck {
	f.t.Helper()
	var got record.ProductionCheck
	testwait.WithinPolling(f.t, lookIDWait, 100*time.Millisecond, what, func() bool {
		var open bool
		if err := f.st.Pool().QueryRow(context.Background(), `select exists (select 1 from production_checks where issue = $1)`, f.key).Scan(&open); err != nil {
			f.t.Fatalf("read whether %s has a production check: %v", f.key, err)
		}
		if !open {
			return false
		}
		got = readProductionCheck(f.t, f.st.Pool(), f.records, f.key)
		return want(got)
	})
	return got
}

// claimView is the operator's view of role's claim on the child.
func (f *lookIDFixture) claimView(role claim.Role) api.OperatorClaim {
	f.t.Helper()
	return f.d.claim(f.token(role))
}

// launches is how many launches the fake runtime was asked to make of role's claim.
func (f *lookIDFixture) launches(role claim.Role) int {
	token, launched := f.token(role), 0
	for _, call := range f.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			launched++
		}
	}
	return launched
}

// logMark is how many records the running daemon has logged: the mark a later read of the log
// starts from (awaitLogged).
func (f *lookIDFixture) logMark() int { return f.logged.count() }

// awaitLogged waits for the running daemon to log, after the mark from, a line of role's claim
// whose message starts with prefix and whose attributes hold attrs, and returns it.
func (f *lookIDFixture) awaitLogged(what string, from int, role claim.Role, prefix string, attrs map[string]any) loggedRecord {
	f.t.Helper()
	token := string(f.token(role))
	var found *loggedRecord
	testwait.WithinPolling(f.t, lookIDWait, 50*time.Millisecond, what, func() bool {
		found = f.logged.firstAfter(from, func(kept loggedRecord) bool {
			if !strings.HasPrefix(kept.Message, prefix) || kept.Attrs["claim"] != token {
				return false
			}
			for key, value := range attrs {
				if kept.Attrs[key] != value {
					return false
				}
			}
			return true
		})
		return found != nil
	})
	return *found
}

// moveChild publishes Dispatch's own issue.updated event of a person moving the child to status,
// under the root, as Dispatch publishes one, the board moving with it. Each move is the next event
// of the child's sequence.
func (f *lookIDFixture) moveChild(status string) {
	f.t.Helper()
	f.seq++
	f.board.place(f.key, status, f.root, false)
	payload, err := json.Marshal(map[string]any{
		"id": f.seq, "issue_key": f.key, "project": f.cfg.Project, "seq": f.seq, "type": "issue.updated",
		"actor": map[string]string{"kind": "user", "id": "operator"}, "notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano),
		"payload": map[string]any{
			"key": f.key, "status": status, "title": f.title, "rank": "N", "labels": liveDispatchLabels(false),
			"last_seq": f.seq, "project": f.cfg.Project, "resolved_repo": liveRepo, "parent": f.root,
		},
	})
	if err != nil {
		f.t.Fatalf("encode the Dispatch event of %s: %v", f.key, err)
	}
	f.publish("notifications.dispatch.issue."+f.key+".issue.updated", "dispatch", fmt.Sprintf("%s-%s-%d", f.key, status, f.seq), string(payload))
}

// grant is a capability grant minted now for session, a session of the child's tree, as its
// `legion` tool mints one per operation: the tree is the root's, which liveSession.grant, a
// grant on a root's own tree, does not name.
func (f *lookIDFixture) grant(session *liveSession) string {
	f.t.Helper()
	status, body := f.d.request(http.MethodPost, "/legion/v1/grants",
		api.GrantRequest{SessionID: session.session, Secret: session.secret, Tree: f.root, Issue: f.key}, false)
	if status != http.StatusOK {
		f.t.Fatalf("the grant of %s = %d %s, want 200", session.token, status, body)
	}
	var granted api.GrantResponse
	if err := json.Unmarshal(body, &granted); err != nil {
		f.t.Fatalf("decode the grant of %s: %v", session.token, err)
	}
	return granted.GrantID
}

// toTesting walks the seeded child to testing as production does: its implementer, which the
// boot relaunched, comes up ready and takes the implementing task the daemon sends it at that
// ready (liveClaimant.takeTask), as an agent answers each prompt it reads, and in that task's turn
// completes implementing at lookIDHead, naming a handoff record of its own, which hands the
// testing phase to the tester; the turn then ends. A send of that task left unanswered would stay
// in flight while the tester comes up, which holds the tester's testing task (supervise's
// issueInTurn), and that send's end at its deadline is no turn's end (IssueTurnEnded), while the
// fake runtime makes no sweep that would send the held task then. The tester registers, takes the
// testing task and works it. It answers the tester, in the turn of that task.
func (f *lookIDFixture) toTesting() *lookIDAgent {
	t := f.t
	t.Helper()
	imp := f.claimant(claim.RoleImplementer, "ses_implementer")
	// The tester's pin of a race an earlier form of this fixture lost in 3 of 10 runs: once
	// the implementer is ready, the daemon sends it its implementing task, and this pause lets that
	// send start before the turn below, as it can in any run. The fixture must still bring the
	// tester its testing task. The daemon holds the tester's phase task while the implementer's send
	// is in flight (supervise's issueInTurn), and the fake runtime runs no sweep to send it later.
	time.Sleep(time.Second)
	imp.takeTask("Phase: implementing")
	status, body := f.d.request(http.MethodPost, "/legion/v1/handoff/complete", api.HandoffCompleteRequest{
		GrantID: f.grant(imp.liveSession), Summary: "implemented it", Commit: lookIDHead,
		HandoffID: imp.handoff("implement"), HandoffVersion: 1,
	}, false)
	if status != http.StatusOK {
		t.Fatalf("the implementer's completion = %d %s, want 200", status, body)
	}
	imp.endTurn()
	f.implementer = imp
	f.waitFor("the child in testing", func(got api.Issue) bool { return got.Phase == phase.Testing })
	tester := f.agent(f.register(claim.RoleTester, "ses_tester"))
	tester.ready()
	testing := tester.prompt("the tester's testing task", "Phase: testing")
	tester.ack(testing)
	tester.begin(testing.ID)
	f.r.note("%s reached testing; its tester was launched, registered and prompted its testing task (%s), and works it", f.key, firstLine(testing.Message))
	return tester
}

// closeMerged closes the checked issue merged while it is in testing, as the fixture of
// api/handoff_check_route_test.go closes it: GitHub's merge of its pull request arrives, which the
// daemon records and tells the architect of, since a merge during testing closes nothing, and then
// a person moves the issue to done on Dispatch. The close opens the tester's production check,
// whose first look starts on the tester's claim, which a child's close spares. It answers the
// check open at look 1.
func (f *lookIDFixture) closeMerged() record.ProductionCheck {
	f.t.Helper()
	f.waitProcessed(f.publishMergeOf(f.number, f.key, lookIDHead, lookIDBranch))
	f.moveChild("done")
	check := f.awaitCheck("the close to open the production check at look 1", func(c record.ProductionCheck) bool {
		return c.Open() && c.Looks == 1 && c.LookOpen
	})
	if check.Role != claim.RoleTester {
		f.r.fails("check-opened", "the check the close opened is the %s's, want the tester's", check.Role)
	}
	f.r.note("the merge arrived in testing and the person's done closed %s; the check opened at %s for the tester, look 1 open",
		f.key, check.OpenedAt.UTC().Format(time.RFC3339Nano))
	f.stopImplementer()
	return check
}

// stopImplementer is the end of the pane of the implementer that walked the checked issue to
// testing: the child's close retires its claim, and the pane it stops closes its connection.
func (f *lookIDFixture) stopImplementer() {
	f.t.Helper()
	token := f.token(claim.RoleImplementer)
	testwait.WithinPolling(f.t, lookIDWait, 50*time.Millisecond, "the close to stop the implementer's claim", func() bool {
		state := f.d.claim(token).State
		return state == string(supervise.StateRetired) || state == string(supervise.StateSuspended)
	})
	_ = f.implementer.sh.conn.Close()
	f.implementer = nil
}

// awaitSuspended waits for role's claim to stand suspended both as its machine publishes it and as
// the store holds it: a machine publishes a claim before the write that keeps it.
func (f *lookIDFixture) awaitSuspended(role claim.Role, what string) {
	f.t.Helper()
	token := f.token(role)
	testwait.WithinPolling(f.t, lookIDWait, 100*time.Millisecond, what, func() bool {
		return f.d.claim(token).State == string(supervise.StateSuspended) &&
			storedClaimState(f.t, f.st.Pool(), token) == supervise.StateSuspended
	})
}

// resume waits for the daemon to launch role's claim again after the launched launches it had
// made, which must resume session's file, and for the claim to hold that launch's process, so its
// shim's hello is taken; it then brings the agent up in that launch as the plugin does (register)
// and reports it ready.
func (f *lookIDFixture) resume(role claim.Role, session string, launched int, what string) *lookIDAgent {
	t := f.t
	t.Helper()
	testwait.WithinPolling(t, lookIDWait, 50*time.Millisecond, what, func() bool { return f.launches(role) > launched })
	launch := lastLaunch(t, f.rt, f.token(role))
	if resumes := "/sessions/" + session + ".jsonl"; launch.ResumeSessionFile != resumes {
		t.Fatalf("the daemon launched the %s again with the session file %q, want %q", role, launch.ResumeSessionFile, resumes)
	}
	testwait.WithinPolling(t, lookIDWait, 50*time.Millisecond, fmt.Sprintf("the %s's claim to hold the process of its launch %d", role, launch.Generation), func() bool {
		held := f.claimView(role)
		return held.Generation == launch.Generation && held.Locator != nil
	})
	a := f.agent(f.register(role, session))
	a.ready()
	f.r.note("the %s came up ready in session %s", role, session)
	return a
}

// stopAgent is the end of the pane a's agent played, which the daemon stopped: its connection
// closes, as the stopped pane's does.
func (f *lookIDFixture) stopAgent(a *lookIDAgent) {
	_ = a.sh.conn.Close()
}

// storedLookID is the look id the store holds for look n of the check opened at opened
// (production_checks.look_id for that look and check instance), "" for none.
func (f *lookIDFixture) storedLookID(n int, opened time.Time) string {
	f.t.Helper()
	var id string
	var look int
	var at *time.Time
	if err := f.st.Pool().QueryRow(context.Background(),
		`select coalesce(look_id, ''), coalesce(look_id_look, 0), look_id_opened_at from production_checks where issue = $1`, f.key).Scan(&id, &look, &at); err != nil {
		f.t.Fatalf("read the look id the store holds for %s: %v", f.key, err)
	}
	if look != n || at == nil || !at.Equal(opened) {
		return ""
	}
	return id
}

// pendingTask is the text of role's pending task as the claim store holds it, and the look id it
// carries (pending_task_deliveries.look_id): "" for no task.
func (f *lookIDFixture) pendingTask(role claim.Role) (string, string) {
	f.t.Helper()
	var task, lookID string
	err := f.st.Pool().QueryRow(context.Background(), `select task, coalesce(look_id, '') from pending_task_deliveries where claim_token = $1`,
		string(f.token(role))).Scan(&task, &lookID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ""
	}
	if err != nil {
		f.t.Fatalf("read the %s's pending task: %v", role, err)
	}
	return task, lookID
}

// startRowError is the last error the newest start row of look n of the checked issue met, as the
// outbox keeps it while the row waits to run again: "" for a row that met none or has run.
func (f *lookIDFixture) startRowError(n int) string {
	f.t.Helper()
	var why string
	err := f.st.Pool().QueryRow(context.Background(), `select last_error from outbox where issue = $1 and kind = $2
		and payload->>'op' = 'start' and payload->>'checkLook' = $3 order by id desc limit 1`,
		f.key, string(record.OutboxKindSupervise), strconv.Itoa(n)).Scan(&why)
	if errors.Is(err, pgx.ErrNoRows) {
		return ""
	}
	if err != nil {
		f.t.Fatalf("read the start row of look %d of %s: %v", n, f.key, err)
	}
	return why
}

// boundComesDue brings look 1's bound, its check_look row, due now, and waits for it to end the
// look.
func (f *lookIDFixture) boundComesDue() {
	f.t.Helper()
	f.exec("bring look 1's bound forward", "update outbox set next_at = now() where issue = $1 and kind = $2", f.key, string(record.OutboxKindCheckLook))
	f.awaitCheck("look 1's bound to end it", func(c record.ProductionCheck) bool { return c.Looks == 1 && !c.LookOpen })
}

// wakeComesDue brings the check's wake, its check_wake row, due now, where look n is due next, and
// waits for it to start look n.
func (f *lookIDFixture) wakeComesDue(n int) {
	f.t.Helper()
	f.exec(fmt.Sprintf("bring the wake of look %d forward", n), "update outbox set next_at = now() where issue = $1 and kind = $2", f.key, string(record.OutboxKindCheckWake))
	f.awaitCheck(fmt.Sprintf("the wake to start look %d", n), func(c record.ProductionCheck) bool { return c.Looks == n && c.LookOpen })
}

// ---- the tester's agent --------------------------------------------------------------------------

// lookIDAgent is the tester's claim as the step plays its agent over the worker stream: the
// registered session (liveClaimant), every prompt the daemon sends it, read on a goroutine of its
// own (listen), and whether the agent is in a turn, which its answer to the daemon's state probe
// says. A prompt that arrives while the agent is in no turn is handed to the step, which answers
// it; one that arrives in a turn is answered busy at once, as the pinned Oh My Pi answers a prompt
// while a turn streams. Every prompt is kept with the moment it arrived (since).
type lookIDAgent struct {
	*liveClaimant
	f       *lookIDFixture
	prompts chan shimwire.Prompt
	mu      sync.Mutex
	inTurn  bool
	arrived []lookIDPrompt
}

// lookIDPrompt is one prompt that reached an agent's connection, when it arrived, and whether the
// agent answered it busy at once, being in a turn.
type lookIDPrompt struct {
	prompt shimwire.Prompt
	at     time.Time
	busy   bool
}

// agent plays session, a registered session of the fixture's, and reads its connection from now
// on (listen).
func (f *lookIDFixture) agent(session *liveSession) *lookIDAgent {
	a := &lookIDAgent{liveClaimant: &liveClaimant{liveSession: session}, f: f, prompts: make(chan shimwire.Prompt, 16)}
	a.listen()
	return a
}

// listen reads every frame the daemon sends the agent's connection until it closes or the step
// ends it (shim.serve): it answers the protocol negotiation and the state probe as the real shim
// and Oh My Pi answer them, answers busy a prompt that arrives in a turn and hands every other
// prompt to the step. An answer that fails to write fails the step unless the daemon has begun to
// stop, whose stop closes the connection under it.
func (a *lookIDAgent) listen() {
	sh, d := a.sh, a.f.d
	reply := func(frame shimwire.Frame) {
		if err := sh.writer.WriteFrame(frame); err != nil && !d.stopped.Load() {
			a.f.t.Errorf("answer %s for the %s: %v", frame.FrameType(), a.role, err)
		}
	}
	sh.serve(func() {
		for {
			line, err := sh.lines.ReadBytes('\n')
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				continue
			}
			switch got := frame.(type) {
			case shimwire.NegotiateProtocol:
				reply(shimwire.Response{ID: got.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
			case shimwire.GetState:
				a.mu.Lock()
				streaming := a.inTurn
				a.mu.Unlock()
				data, _ := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
				reply(shimwire.Response{ID: got.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
			case shimwire.Prompt:
				a.mu.Lock()
				busy := a.inTurn
				a.arrived = append(a.arrived, lookIDPrompt{prompt: got, at: time.Now(), busy: busy})
				a.mu.Unlock()
				if busy {
					reply(busyAnswer(got))
					continue
				}
				select {
				case a.prompts <- got:
				case <-sh.stopping:
					return
				}
			}
		}
	})
}

// next is the next prompt handed to the step within, and whether one came.
func (a *lookIDAgent) next(within time.Duration) (shimwire.Prompt, bool) {
	select {
	case prompt := <-a.prompts:
		return prompt, true
	case <-time.After(within):
		return shimwire.Prompt{}, false
	}
}

// prompt is the next prompt handed to the step, which must say want: what names it.
func (a *lookIDAgent) prompt(what, want string) shimwire.Prompt {
	t := a.f.t
	t.Helper()
	prompt, ok := a.next(lookIDWait)
	if !ok {
		held := a.f.d.claim(a.token)
		t.Fatalf("%s did not reach the %s's connection within %s: its claim is %s holding %s", what, a.role, lookIDWait, held.State, describeHeld(held.Pending))
	}
	if !strings.Contains(prompt.Message, want) {
		t.Fatalf("the %s was prompted %q, want %s, saying %q", a.role, firstLine(prompt.Message), what, want)
	}
	return prompt
}

// since is every prompt that reached the agent's connection after at, answered busy or not.
func (a *lookIDAgent) since(at time.Time) []lookIDPrompt {
	a.mu.Lock()
	defer a.mu.Unlock()
	var after []lookIDPrompt
	for _, got := range a.arrived {
		if got.at.After(at) {
			after = append(after, got)
		}
	}
	return after
}

// ack is Oh My Pi acknowledging prompt: its admission.
func (a *lookIDAgent) ack(prompt shimwire.Prompt) {
	a.sh.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
}

// busy is Oh My Pi refusing prompt because its session is in a turn (busyAnswer).
func (a *lookIDAgent) busy(prompt shimwire.Prompt) {
	a.sh.send(busyAnswer(prompt))
}

// busyAnswer is Oh My Pi's refusal of prompt while a turn streams: session_busy, in the words the
// pinned Oh My Pi gives.
func busyAnswer(prompt shimwire.Prompt) shimwire.Response {
	return shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: false, Error: keptBusyRefusal, Code: shimwire.CodeSessionBusy}
}

// begin is the agent beginning a turn, on prompt when the turn is that prompt's and on nothing
// when it is a turn of its own (liveClaimant.startTurn): from here its answer to the state probe
// is that it streams, and a prompt sent it is answered busy.
func (a *lookIDAgent) begin(prompt string) {
	a.f.t.Helper()
	a.mu.Lock()
	a.inTurn = true
	a.mu.Unlock()
	a.startTurn(prompt)
}

// finish attempts the agent's activity report and logs any failure to post it. It sends
// agent_end and any prompt result without waiting for the daemon to record the end.
func (a *lookIDAgent) finish() {
	a.f.t.Helper()
	d := a.f.d
	encoded, err := json.Marshal(claim.ActivityRequest{
		ClaimToken: a.token,
		SessionID:  a.session,
		Secret:     a.secret,
		Activity:   claim.SessionActivity{At: time.Now().UTC(), BackgroundWork: claim.BackgroundWork{}},
	})
	if err != nil {
		a.f.t.Fatalf("encode the turn's report of %s: %v", a.token, err)
	}
	response, err := d.client.Post(d.base+"/legion/v1/claims/activity", "application/json", bytes.NewReader(encoded))
	if err != nil {
		a.f.t.Logf("the turn's report of %s was not sent: %v", a.token, err)
	} else {
		defer response.Body.Close()
		if response.StatusCode != http.StatusNoContent {
			body, _ := io.ReadAll(response.Body)
			a.f.t.Logf("the turn's report of %s was not sent: %d %s", a.token, response.StatusCode, body)
		}
	}
	a.mu.Lock()
	a.inTurn = false
	a.mu.Unlock()
	a.sh.send(shimwire.AgentEnd{})
	if a.turn != "" {
		a.sh.send(shimwire.PromptResult{ID: a.turn, AgentInvoked: true})
	}
	a.turn = ""
}

// awaitIdle waits for the agent's claim to stand idle holding no task: its turn over and the task
// that turn was retired.
func (a *lookIDAgent) awaitIdle(what string) {
	a.f.t.Helper()
	testwait.WithinPolling(a.f.t, lookIDWait, 50*time.Millisecond, what, func() bool {
		held := a.f.d.claim(a.token)
		return held.State == string(supervise.StateIdle) && held.Pending == nil
	})
}

// readLook is the look's id read from prompt, a look's task, as the agent reads it: the task is
// the one text that gives the id. The task must give the check's opening time too, as an RFC 3339
// time.
func (a *lookIDAgent) readLook(prompt shimwire.Prompt) string {
	t := a.f.t
	t.Helper()
	opened := lookIDOpenedLine.FindStringSubmatch(prompt.Message)
	if opened == nil {
		t.Fatalf("the look's task gives no check_opened_at: %s", prompt.Message)
	}
	if _, err := time.Parse(time.RFC3339Nano, opened[1]); err != nil {
		t.Fatalf("the look's task's check_opened_at %q is no RFC 3339 time: %v", opened[1], err)
	}
	found := lookIDLine.FindStringSubmatch(prompt.Message)
	if found == nil {
		a.f.r.fails("look-id", "the look's task gives no look id: %s", prompt.Message)
	}
	return found[1]
}

// describeHeld is a claim's pending task as a failure names it.
func describeHeld(p *api.DeliveryView) string {
	if p == nil {
		return "no task"
	}
	confirmed := "unconfirmed"
	if p.ConfirmedAt != nil {
		confirmed = "confirmed"
	}
	return fmt.Sprintf("task %q (%s, %d failed sends: %q)", firstLine(p.Task), confirmed, p.SendFailures, p.LastSendError)
}
