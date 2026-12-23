//go:build e2e

// The live proof's driver for INFRA-5602 (A1 and A2): when an issue Legion started closes and its
// last run had no retro, Legion runs that retro after the close, in the way it runs a production
// check after a merge. The retro task of an open issue whose pull request merged names
// report_defect for an unmet requirement and omits the root architect's role topic.
// After the close, each retro's agent gets one task. The task says that the issue is closed,
// that the retro moves it nowhere, that the retro skill's steps that move work back do not apply,
// and where a finding goes. The retro completes with a plan
// rating, which the daemon takes and the Dispatch stand-in records beside the retro's row; the
// issue's status stays as the close left it; and an issue whose last run had its retro, or that
// Legion never started, gets none. scripts/e2e/retro-after-close.sh builds this driver with
// `-tags e2e` and owns the nats-server and the PostgreSQL it runs against, through the run
// lib/live-daemon-proof.sh makes around every whole-daemon live proof.
//
// The daemon is the whole daemon: run, the function `legion start` calls, through this package's
// whole-daemon harness (startDaemonLogging). Facts enter only by the transports production has: the
// Dispatch envelopes of the ENVOY_NOTIFICATIONS stream, the daemon's own HTTP routes, its worker
// stream, GitHub's pull-request events, and the runtime's own report of a process. A step reads
// GET /legion/v1/state, the operator's claim listing, the prompts each claim's process was given,
// what the daemon wrote to the Dispatch stand-in (the step rows and the plan ratings
// liveDispatch keeps, and every status it set), the launches the fake runtime was asked for, and
// the daemon's own PostgreSQL.
//
// What the proof stands in for lies outside the change. Dispatch is liveDispatch, the board the
// package's whole-daemon live proofs share (dispatch_board_test.go), fronted by linkedDispatch for
// the blocked_by links the driver gave an issue; GitHub is stepRecordsGitHub, which holds the pull
// request of each branch the driver opens and merges; Envoy's listener for the daemon's notices is
// the package's noticeListener; and no agent runs: each claim is launched by the package's fake
// runtime, and the driver plays each claim over the daemon's own worker stream and HTTP routes, as
// a pane's shim and its agent do (retroAgent). The one real Envoy is the listener of
// packages/envoy/cmd/listener, built with testbuild.EnvoyBinary and run on the proof's
// nats-server beside the stand-ins (startIdleRigListener): it owns the notification stream, and
// it is the one component that sees a message published to a role topic no live session holds and
// reports the wake the daemon acts on, so the root's retro agent sends its finding through it.
//
// The driver names no production symbol of this change: it reads what the daemon records of a retro
// through the Dispatch stand-in's step rows, the daemon's HTTP routes, the prompts the agents were
// given and the claims the runtime launched, and three tables through SQL: run_retros, for an
// issue's retros after a close (retrosAfterClose, which reads none where the table does not exist,
// as on main), tree_lifecycles, for a lifecycle's epoch (lifecycleEpoch) and whether its cleanup is
// reserved (treeCleanup), and outbox, for the linger_close row a park queues, which it brings due
// with the issue's linger_until (endLinger), for the linger_close rows that name the end of a
// tree's last retro after a close (retrosEndedRows), which it brings due with that end and the
// tree's run_retros ends moved an hour back (passHourAfterRetros), and for a retro phase's start
// row still queued (queuedRetroStarts). So the same file builds and runs on main beside this
// branch's linger_end_test.go (endLinger) and its change of the Dispatch stand-in
// (dispatch_board_test.go), which the script's negative control lays over main with it
// (scripts/e2e/docs/retro-after-close.md).
//
// Each step runs on its own and prints `== <step>`, then `ok <step>` or `FAIL <step> at
// <assertion>`; a step that fails does not stop the next, and the test fails at the end if any
// step did.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	retroWait   = 20 * time.Second
	retroPoll   = 50 * time.Millisecond
	retroCap    = 12
	retroLinger = 72 * time.Hour
)

const (
	retroNowhereClause = "the retro moves it nowhere"
	retroSkillClause   = "steps that move work back do not apply"
	retroFindingClause = "goes to the tree's root architect"
	retroPendingClause = "another open child of the same parent carries is pending and goes to no one"
)

const retroArchitectWakeOpening = "Your tree left the workflow, and the daemon stopped your session with it. A retro Legion runs after the close of an issue ran in your tree within the last hour"

type retroStepFailure struct{ at string }

type retroLive struct {
	liveProof
	rt               *fake.Runtime
	built            *built
	github           *stepRecordsGitHub
	links            *linkedDispatch
	listener         *idleRigListener
	natsURL          string
	tree, r2, r3, r4 string
	root             *retroAgent
	mu               sync.Mutex
	seq              int64
	number           int
	issues           int
	agents           map[claim.Token]*retroAgent
	registrations    int
	failed           []string
	member           string
	memberAgent      *retroAgent
	child            string
	childArchitect   *retroAgent
	lastMember       string
}

// TestTheRetroRunsAfterTheCloseLive drives the proof's steps against one booted daemon: steps 1 to 9,
// 17, 18, 14, 19 and 20, then the root's (11) and the member's retro it leaves open (10), then 21,
// then the parked roots (12, 22 on R2, and 13), then 23 on R4. Steps 15 and 16 are the plan's after
// INFRA-3570's branch is merged in. Steps 19 to 23 are the tester's live probes of the fixes of
// review rounds 1 to 4, which the architect made steps of the proof.
//
//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
func TestTheRetroRunsAfterTheCloseLive(t *testing.T) {
	fixtureenv.Live(t)
	r := newRetroLive(t)
	r.run("grandchild-closed", r.grandchildClosed)
	r.run("child-closed", r.childClosed)
	r.run("person-closed", r.personClosed)
	r.run("backlog-then-closed", r.backlogThenClosed)
	r.run("retro-had", r.retroHad)
	r.run("never-started", r.neverStarted)
	r.run("parent-closed", r.parentClosed)
	r.run("closed-in-retro", r.closedInRetro)
	r.run("merged-early", r.mergedEarly)
	r.run("sent-back-then-closed", r.sentBackThenClosed)
	r.run("retro-task-held-at-close", r.retroTaskHeldAtClose)
	r.run("todo-ends-retro", r.todoEndsRetro)
	r.run("todo-drops-held-task", r.todoDropsHeldTask)
	r.run("member-left-open", r.memberLeftOpen)
	r.run("root-closed", r.rootClosed)
	r.run("member-open-at-root-close", r.memberOpenAtRootClose)
	r.run("todo-ends-lingering-trees-last-retro", r.todoEndsLingeringTreesLastRetro)
	r.run("root-closed-in-linger", r.rootClosedInLinger)
	r.run("woken-root-stops", r.wokenRootStops)
	r.run("expired-root-closed", r.expiredRootClosed)
	r.run("past-linger-todo-reserves-cleanup", r.pastLingerTodoReservesCleanup)
	if len(r.failed) > 0 {
		t.Fatalf("%d steps did not hold: %s", len(r.failed), strings.Join(r.failed, ", "))
	}
}

func newRetroLive(t *testing.T) *retroLive {
	t.Helper()
	natsURL := os.Getenv(liveNATSURLEnv)
	if natsURL == "" {
		t.Skipf("%s is unset, so there is no broker to drive the daemon's intake through; scripts/e2e/retro-after-close.sh starts a nats-server and sets it", liveNATSURLEnv)
	}
	listener := startIdleRigListener(t, natsURL, "retro-proof")
	cfg := workflowConfig(t, natsURL)
	p := liveProof{t: t, cfg: cfg, board: newLiveDispatch(t, cfg.Project), notices: newNoticeListener(), records: record.NewStore()}
	envoyServer := httptest.NewServer(p.notices)
	t.Cleanup(envoyServer.Close)
	p.cfg.EnvoyURL = envoyServer.URL
	var err error
	if p.project, err = claim.ProjectToken(cfg.Project); err != nil {
		t.Fatal(err)
	}
	p.js = workflowJetStream(t, natsURL)
	ctx := context.Background()
	if p.st, err = testpg.OpenStore(ctx, p.cfg.PostgresDSN); err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(p.st.Close)
	if _, err := p.st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the store: %v", err)
	}
	p.cfg.AdmissionCap = retroCap
	p.cfg.Linger = retroLinger
	links := &linkedDispatch{board: p.board, links: map[string][]string{}}
	front := httptest.NewServer(links)
	t.Cleanup(front.Close)
	p.cfg.DispatchURL = front.URL
	r := &retroLive{liveProof: p, rt: fake.NewRuntime(), built: &built{}, github: newStepRecordsGitHub(t), links: links, listener: listener,
		natsURL: natsURL, seq: 1, number: 100, issues: 4, agents: map[claim.Token]*retroAgent{}}
	r.rt.InPod = true
	key := func(n int) string { return fmt.Sprintf("%s-%d", p.cfg.Project, n) }
	r.tree, r.r2, r.r3, r.r4 = key(1), key(2), key(3), key(4)
	r.seedRoot(r.tree, "A")
	r.seedRoot(r.r2, "B")
	r.seedRoot(r.r3, "C")
	r.seedRoot(r.r4, "D")
	o := fakeRuntime(r.rt, r.built)
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = r.github.url
	r.d = startDaemonLogging(t, r.cfg, o, r.log())
	r.root = r.register(r.tree, r.tree, claim.RoleArchitect)
	r.note("booted the daemon over the proof's nats-server and its own PostgreSQL, with the Envoy listener beside the stand-ins; registered and readied %s's architect as session %s", r.tree, r.root.session)
	return r
}

func (r *retroLive) seedRoot(key, rank string) {
	t := r.t
	t.Helper()
	ctx := context.Background()
	r.board.show(key, "in_progress")
	approved := 1
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, r.records, record.Issue{
			Key: key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: key, Project: r.cfg.Project,
			Title: key, Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: rank,
			LastDispatchSeq: 1, HandedOver: true,
		}); err != nil {
			return err
		}
		return r.records.PutGate(ctx, tx, record.DesignGate{Issue: key, ArtifactID: "spec-" + key, LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true})
	}); err != nil {
		t.Fatalf("seed %s: %v", key, err)
	}
	r.board.approve("spec-"+key, approved, 1)
	if _, err := r.st.OpenTreeLifecycle(ctx, r.project, key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", key, err)
	}
	architect := r.token(key, claim.RoleArchitect)
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
		Token: architect, Project: r.project, Tree: key, Issue: key, Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
	}); err != nil {
		t.Fatalf("record the architect's unfinished launch on %s: %v", key, err)
	}
	writePrompt(t, r.cfg, architect)
}

func (r *retroLive) run(name string, body func()) {
	fmt.Printf("== %s\n", name)
	started := time.Now()
	var failure *retroStepFailure
	completed := false
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if v := recover(); v != nil {
				if f, ok := v.(retroStepFailure); ok {
					failure = &f
					return
				}
				failure = &retroStepFailure{at: fmt.Sprintf("a panic: %v", v)}
			}
		}()
		body()
		completed = true
	}()
	testwait.Receive(r.t, "the step "+name+" to end", done)
	switch {
	case failure != nil:
		fmt.Printf("FAIL %s at %s\n", name, failure.at)
		r.failed = append(r.failed, name)
	case !completed:
		fmt.Printf("FAIL %s at a call that stopped the step; the test's log above says which\n", name)
		r.failed = append(r.failed, name)
	default:
		fmt.Printf("ok %s (%ds)\n", name, int(time.Since(started).Seconds()))
	}
}

func (r *retroLive) fail(format string, args ...any) {
	panic(retroStepFailure{at: fmt.Sprintf(format, args...)})
}

func (r *retroLive) until(what string, bound time.Duration, cond func() bool) {
	r.t.Helper()
	if !testwait.Holds(bound, retroPoll, cond) {
		r.fail("%s: not within %s", what, bound)
	}
}

func (r *retroLive) grandchildClosed() {
	c, g := r.newKey(), r.newKey()
	r.child = c
	r.board.place(c, "triage", r.tree, false)
	r.releaseBy(r.root, c)
	r.startsPlanning(c)
	childArchitect := r.register(c, r.tree, claim.RoleArchitect)
	r.childArchitect = childArchitect
	r.walkTo(c, phase.Implementing)
	implementer := r.registerTask(c, r.tree, claim.RoleImplementer)
	r.board.place(g, "triage", c, false)
	r.releaseBy(childArchitect, g)
	r.startsPlanning(g)
	r.waitPhase(c, phase.AwaitingChildren)
	r.note("T's architect released %s, run into implementing, and %s's architect released %s, which started its first phase: %s waits for it in awaiting_children",
		c, c, g, c)
	r.openPullRequest(c)
	implementer.endTurn()
	r.note("%s's implementer pushed head %s on pull request #%d and stopped", c, stepRecordsHead[:7], r.pullRequestOf(c))

	mark := r.markOf(g, claim.RoleImplementer)
	r.sessionWrite(childArchitect, g, "done")
	r.note("%s's architect wrote done on %s: an issue.updated envelope, actor %s", c, g, childArchitect.session)
	agent, task := r.retroTask(g, r.tree, mark)
	r.requireR2(g, r.tree, task.Message, childArchitect)
	r.note("read back: one retro task went to %s (the implementer of %s, %s) after the close: %s", agent.token, g, r.launchKind(agent.token), firstLine(task.Message))
	r.completesRetro(g, agent, mark, 4)
	r.requireStatusStays(g, "done", mark)
	r.waitPhase(c, phase.Implementing)
	implementer.next()
	implementer.endTurn()
	r.note("read back: with %s closed, %s came back to implementing and its implementer took the task of the return", g, c)
}

func (r *retroLive) childClosed() {
	c := r.child
	if c == "" || r.childArchitect == nil {
		r.fail("step 1 left no child C with its own architect registered")
	}
	mark := r.markOf(c, claim.RoleImplementer)
	r.sessionWrite(r.root, c, "done")
	r.note("%s's architect wrote done on %s: an issue.updated envelope, actor %s", r.tree, c, r.root.session)
	agent, task := r.retroTask(c, r.tree, mark)
	r.requireR2(c, r.tree, task.Message, r.childArchitect)
	r.note("read back: one retro task went to %s (the implementer of %s, which pushed the head) after the close, naming the role topic of %s's architect and not that of %s's own architect %s: %s",
		agent.token, c, r.tree, c, r.childArchitect.token, firstLine(task.Message))
	status, body := agent.post("/legion/v1/phase/backward", api.PhaseBackwardRequest{GrantID: agent.grant(), To: phase.Implementing, Reason: "the retro found a gap"})
	if status == http.StatusOK || !strings.Contains(body, "BACKWARD_REFUSED") {
		r.fail("the retro agent's backward move of the closed %s was answered %d %s, want BACKWARD_REFUSED", c, status, body)
	}
	r.note("read back: the backward move of %s with the retro agent's grant was refused %d %s", c, status, strings.TrimSpace(body))
	r.completesRetro(c, agent, mark, 4)
	r.requireStatusStays(c, "done", mark)
}

func (r *retroLive) personClosed() {
	c := r.todoChild(r.tree)
	mark := r.markOf(c, claim.RoleImplementer)
	r.person(c, "done", r.tree, false)
	r.note("a person closed %s: an issue.updated envelope, status done", c)
	agent, task := r.retroTask(c, r.tree, mark)
	r.requireTaskOnce(c, mark)
	r.requireRetroStarted(c, 0)
	r.member, r.memberAgent = c, agent
	r.note("read back: one retro task went to %s after the close: %s; its retro row started and is left open", agent.token, firstLine(task.Message))
}

func (r *retroLive) backlogThenClosed() {
	c := r.todoChild(r.tree)
	r.walkTo(c, phase.Implementing)
	implementer := r.registerTask(c, r.tree, claim.RoleImplementer)
	implementer.endTurn()
	file := r.d.claim(implementer.token).SessionFile
	r.person(c, "backlog", r.tree, false)
	r.waitStatus(c, "backlog")
	r.until("the implementer of "+c+" suspended with its session kept by the park", retroWait, func() bool {
		return claimHeldIn(r.d.claim(implementer.token), supervise.StateQueued, nil)
	})
	implementer.end()
	mark := r.markOf(c, claim.RoleImplementer)
	time.Sleep(liveSettle)
	r.requireNoRetro(c, mark, "the move to backlog")
	r.note("read back: %s moved to backlog, its implementer suspended with session %s kept, and no retro task or row over %s", c, implementer.session, liveSettle)
	r.person(c, "done", r.tree, false)
	r.note("a person closed %s: an issue.updated envelope, status done", c)
	agent, _ := r.retroTask(c, r.tree, mark)
	if kind := r.launchKind(agent.token); kind != "Resume" || r.launchOf(agent.token).ResumeSessionFile != file {
		r.fail("the retro's agent of %s was launched by a %s of %q, want a Resume of its kept session file %q", c, kind, r.launchOf(agent.token).ResumeSessionFile, file)
	}
	r.note("read back: one retro task went to %s, resumed in its kept session file %s", agent.token, file)
	r.completesRetro(c, agent, mark, 4)
}

func (r *retroLive) retroHad() {
	c := r.todoChild(r.tree)
	r.walkTo(c, phase.Retro)
	implementer := r.agents[r.token(c, claim.RoleImplementer)]
	retro := implementer.next()
	r.note("%s reached its retro: its implementer was given %s", c, firstLine(retro.Message))
	implementer.completeRetroInPhase(4)
	r.waitPhase(c, phase.Merging)
	rows := len(r.retroRows(c))
	r.awaitRetroRow(c, 0, retroRowWant{result: "passed", rating: 4})
	mark := r.markOf(c, claim.RoleImplementer)
	r.mergeOf(c)
	r.waitPhase(c, phase.Done)
	time.Sleep(liveSettle)
	r.requireNoRetro(c, mark, "its merge")
	if got := len(r.retroRows(c)); got != rows {
		r.fail("%s has %d retro rows after its merge, want the %d its own retro wrote", c, got, rows)
	}
	r.note("read back: %s's retro passed, it closed on its checks after its merge, and over %s no task, row or launch followed", c, liveSettle)
}

func (r *retroLive) neverStarted() {
	c := r.heldChild(r.tree)
	mark := r.markOf(c, claim.RoleImplementer)
	r.person(c, "done", r.tree, false)
	r.waitStatus(c, "done")
	time.Sleep(liveSettle)
	r.requireNoRetro(c, mark, "its close")
	r.note("read back: %s closed before its first phase, and over %s no retro task, row or launch of its implementer", c, liveSettle)
}

func (r *retroLive) parentClosed() {
	p := r.heldChild(r.tree)
	pc := r.newKey()
	r.person(pc, "todo", p, false)
	r.startsPlanning(pc)
	r.note("%s is held at admitted by a blocked_by link while its child %s started its first phase", p, pc)
	mark := r.markOf(p, claim.RoleImplementer)
	r.person(p, "done", r.tree, false)
	r.note("a person closed %s while %s runs: an issue.updated envelope, status done", p, pc)
	agent, task := r.retroTask(p, r.tree, mark)
	if kind := r.launchKind(agent.token); kind != "Spawn" {
		r.fail("the retro's agent of %s was launched by a %s, want a Spawn: no implementer of it ever launched", p, kind)
	}
	r.requireTaskOnce(p, mark)
	r.note("read back: one retro task went to %s, which the fake runtime recorded as a Spawn: %s", agent.token, firstLine(task.Message))
	r.completesRetro(p, agent, mark, 3)
}

func (r *retroLive) closedInRetro() {
	c := r.todoChild(r.tree)
	r.walkTo(c, phase.Retro)
	implementer := r.agents[r.token(c, claim.RoleImplementer)]
	retro := implementer.next()
	if !strings.Contains(retro.Message, "Phase: retro.") {
		r.fail("%s's implementer was given %q in its retro, want the retro's task", c, firstLine(retro.Message))
	}
	session := r.d.claim(implementer.token).Session
	calls := len(r.rt.Calls())
	mark := r.markOf(c, claim.RoleImplementer)
	grant := implementer.grant()
	r.person(c, "done", r.tree, false)
	r.note("a person closed %s while its retro turn runs: an issue.updated envelope, status done", c)
	r.waitStatus(c, "done")
	status, body := implementer.post("/legion/v1/handoff/complete", api.HandoffCompleteRequest{GrantID: grant, Summary: "retro written", PlanRating: new(4), PlanReason: new("The plan fit the work.")})
	answered := len(r.rt.Calls())
	if status != http.StatusOK {
		r.fail("the retro's completion after the close of %s was answered %d %s, want 200", c, status, strings.TrimSpace(body))
	}
	for _, call := range r.rt.Calls()[calls:answered] {
		switch call.Method {
		case "Stop", "Release":
			if call.Locator.Claim == implementer.token || call.Released.Claim == implementer.token {
				r.fail("the close stopped the retro's turn: the runtime was asked for a %s of %s before the report", call.Method, implementer.token)
			}
		case "Spawn", "Resume":
			if call.Spec.Claim == implementer.token {
				r.fail("the close launched the retro's agent again: the runtime was asked for a %s of %s before the report", call.Method, implementer.token)
			}
		}
	}
	if held := r.d.claim(implementer.token); held.Session != session {
		r.fail("the retro's agent of %s runs session %q after the close, want %q kept", c, held.Session, session)
	}
	implementer.endTurn()
	r.note("read back: the completion was answered 200, and from the close to that answer the runtime was asked for no suspend, release, resume or spawn of %s", implementer.token)
	r.awaitRetroRow(c, 0, retroRowWant{result: "passed", rating: 4})
	time.Sleep(liveSettle)
	if got := r.retroTasksSince(c, claim.RoleImplementer, taskMark{}, false); got != 1 {
		r.fail("%s's implementer was given %d retro tasks, want the one it was working when the close came", c, got)
	}
	r.requireStatusStays(c, "done", mark)
	r.note("read back: no second retro task came, the retro row ended passed with the plan rating, and %s stays done", c)
}

func (r *retroLive) mergedEarly() {
	c := r.todoChild(r.tree)
	r.walkTo(c, phase.Accepting)
	number := r.pullRequestOf(c)
	r.github.merged(number)
	r.waitProcessed(r.publishMergeOf(number, c, stepRecordsHead, "main"))
	r.note("%s's pull request #%d merged while the issue stands in accepting: a pr-merged notice, no close", c, number)
	r.signOff(c)
	implementer := r.agents[r.token(c, claim.RoleImplementer)]
	retro := implementer.next()
	topic := notify.RoleTopicPrefix + string(r.token(r.tree, claim.RoleArchitect))
	r.requireTaskHolds(c, retro.Message, "report_defect", "report_defect")
	if strings.Contains(retro.Message, topic) {
		r.fail("%s's open retro task names the root architect's role topic %s: %s", c, topic, firstLine(retro.Message))
	}
	if strings.Contains(retro.Message, retroClosedClause) {
		r.fail("the retro task of the open issue %s says %q: %s", c, retroClosedClause, firstLine(retro.Message))
	}
	r.note("read back: %s's open retro task names report_defect and omits the root architect's role topic", c)
	implementer.completeRetroInPhase(4)
	r.awaitRetroRow(c, 0, retroRowWant{result: "passed", rating: 4})
	r.waitPhase(c, phase.Done)
	mark := r.markOf(c, claim.RoleImplementer)
	time.Sleep(liveSettle)
	r.requireNoRetro(c, mark, "its merge")
	r.note("read back: the retro passed, %s closed on its checks after its merge, and over %s no retro task followed the close", c, liveSettle)
}

func (r *retroLive) sentBackThenClosed() {
	c := r.todoChild(r.tree)
	r.walkTo(c, phase.Retro)
	implementer := r.agents[r.token(c, claim.RoleImplementer)]
	implementer.next()
	status, body := implementer.post("/legion/v1/phase/backward", api.PhaseBackwardRequest{GrantID: implementer.grant(), To: phase.Implementing, Reason: "the retro found a gap"})
	if status != http.StatusOK {
		r.fail("the retro's backward move of %s was answered %d %s, want 200", c, status, strings.TrimSpace(body))
	}
	implementer.endTurn()
	r.waitPhase(c, phase.Implementing)
	r.awaitRetroRow(c, 0, retroRowWant{result: "failed"})
	rows := len(r.retroRows(c))
	r.note("read back: %s's retro moved the work back to implementing; its retro row ended failed, with no rating", c)
	mark := r.markOf(c, claim.RoleImplementer)
	r.person(c, "done", r.tree, false)
	r.waitStatus(c, "done")
	time.Sleep(liveSettle)
	r.requireNoRetro(c, mark, "its close")
	if got := len(r.retroRows(c)); got != rows {
		r.fail("%s has %d retro rows after its close, want the %d of its own retro", c, got, rows)
	}
	r.note("read back: a person closed %s, and over %s no retro task, row or launch followed: a retro row of its run began before the close", c, liveSettle)
}

func (r *retroLive) todoEndsRetro() {
	c := r.todoChild(r.tree)
	mark := r.markOf(c, claim.RoleImplementer)
	r.person(c, "done", r.tree, false)
	agent, task := r.retroTask(c, r.tree, mark)
	r.requireTaskOnce(c, mark)
	r.requireRetroStarted(c, 0)
	r.note("a person closed %s: one retro task went to %s (%s), and its retro row started", c, agent.token, firstLine(task.Message))
	blocker := r.newKey()
	r.waitProcessedAny(r.publishIssue(userActor, blocker, "in_progress", "", nil, false))
	r.backlogThenTodo(c, r.tree, []string{blocker}, false)
	r.note("a person set %s to backlog and then back to todo under %s, blocked_by %s: two issue.updated envelopes", c, r.tree, blocker)
	r.awaitRetroRow(c, 0, retroRowWant{result: "stopped"})
	r.waitIssue(c+" re-entered at admitted, held by "+blocker, c, func(i api.Issue) bool { return i.Phase == phase.Admitted && i.Status == "todo" })
	rows := len(r.retroRows(c))
	r.note("read back: %s's retro row ended stopped with no rating, and the child stands at admitted", c)
	marked := r.markOf(c, claim.RoleImplementer)
	r.person(c, "done", r.tree, false)
	r.waitStatus(c, "done")
	time.Sleep(liveSettle)
	r.requireNoRetro(c, marked, "its second close")
	if got := len(r.retroRows(c)); got != rows {
		r.fail("%s has %d retro rows after its second close, want the %d of its first run", c, got, rows)
	}
	r.note("read back: closed again before its second run's first phase, %s got no retro task, row or launch over %s", c, liveSettle)
}

func (r *retroLive) retroTaskHeldAtClose() {
	c := r.todoChild(r.tree)
	r.walkTo(c, phase.Accepting)
	implementer := r.agents[r.token(c, claim.RoleImplementer)]
	implementer.beginOwnTurn()
	r.signOff(c)
	r.waitPhase(c, phase.Retro)
	r.until("the retro's task queued on "+string(implementer.token)+" behind its own turn, taken by none, its start row finished", retroWait, func() bool {
		p := r.d.claim(implementer.token).Pending
		return p != nil && p.Phase == phase.Retro && p.ConfirmedAt == nil && r.queuedRetroStarts(c) == 0
	})
	r.note("%s is in its retro: its implementer, in a turn of its own, holds the retro's task %s unconfirmed, and no start of the retro is queued",
		c, r.d.claim(implementer.token).Pending.ID)
	mark := r.markOf(c, claim.RoleImplementer)
	before := len(r.retroRows(c))
	r.person(c, "done", r.tree, false)
	r.waitStatus(c, "done")
	r.note("a person closed %s while its retro's task waited behind the agent's own turn: an issue.updated envelope, status done", c)
	implementer.endOwnTurn()
	task := implementer.next()
	if !retroTaskText(task.Message, false) {
		r.fail("%s's implementer was given %q once its own turn ended, want the retro's task it held at the close", c, firstLine(task.Message))
	}
	r.note("read back: once its own turn ended, %s was sent the retro's task it held at the close: %s", implementer.token, firstLine(task.Message))
	status, body := implementer.complete(api.HandoffCompleteRequest{Summary: "retro written", PlanRating: new(4), PlanReason: new("The plan fit the work.")})
	if status != http.StatusOK {
		r.fail("the retro's completion with the plan rating 4 was answered %d %s, want 200", status, strings.TrimSpace(body))
	}
	implementer.endTurn()
	r.awaitRetroRow(c, max(before-1, 0), retroRowWant{result: "passed", rating: 4})
	time.Sleep(liveSettle)
	if got := r.retroTasksSince(c, claim.RoleImplementer, mark, false); got != 1 {
		r.fail("%s's implementer was given %d retro tasks after the close, want the one it held", c, got)
	}
	r.requireStatusStays(c, "done", mark)
	r.note("read back: the completion was answered 200, Dispatch's retro row of %s ended passed, rated 4, and no other retro task came over %s", c, liveSettle)
}

func (r *retroLive) todoDropsHeldTask() {
	c := r.todoChild(r.tree)
	r.walkTo(c, phase.Implementing)
	implementer := r.registerTask(c, r.tree, claim.RoleImplementer)
	implementer.endTurn()
	implementer.beginOwnTurn()
	pending := func() string {
		if p := r.d.claim(implementer.token).Pending; p != nil {
			return p.ID
		}
		return "none"
	}
	mark := r.markOf(c, claim.RoleImplementer)
	r.person(c, "done", r.tree, false)
	r.waitStatus(c, "done")
	r.requireRetroStarted(c, 0)
	var held *api.DeliveryView
	if !testwait.Holds(retroWait, retroPoll, func() bool {
		held = r.d.claim(implementer.token).Pending
		return held != nil && held.ConfirmedAt == nil && retroTaskText(held.Task, true)
	}) {
		holds := "none"
		if held != nil {
			holds = fmt.Sprintf("%s, confirmed %v, its first line %q", held.ID, held.ConfirmedAt != nil, firstLine(held.Task))
		}
		r.fail("the retro after the close's task held unconfirmed on %s behind its own turn: not within %s; the claim's pending task is %s", implementer.token, retroWait, holds)
	}
	r.note("a person closed %s while its implementer is in a turn of its own; read back: the claim holds the retro's task after the close %s unconfirmed, its text naming %q and %q: %s",
		c, held.ID, "Phase: retro.", retroClosedClause, firstLine(held.Task))
	blocker := r.newKey()
	r.waitProcessedAny(r.publishIssue(userActor, blocker, "in_progress", "", nil, false))
	r.backlogThenTodo(c, r.tree, []string{blocker}, false)
	r.awaitRetroRow(c, 0, retroRowWant{result: "stopped"})
	r.note("a person set %s to backlog and then back to todo under %s, blocked_by %s; read back: its retro row ended stopped; the claim's pending task now %s", c, r.tree, blocker, pending())
	implementer.endOwnTurn()
	time.Sleep(liveSettle)
	got := r.retroTasksSince(c, claim.RoleImplementer, mark, false)
	r.note("read back: after its own turn ended, %s's implementer was given %d retro tasks over %s; its pending task %s", c, got, liveSettle, pending())
	r.person(c, "done", r.tree, false)
	r.waitStatus(c, "done")
	if got != 0 {
		r.fail("%s's implementer was given %d retro tasks after the todo ended its retro after the close, want none", c, got)
	}
}

func (r *retroLive) memberLeftOpen() {
	r.lastMember = r.leaveRetroOpen(r.tree)
}

func (r *retroLive) leaveRetroOpen(root string) string {
	r.t.Helper()
	c := r.todoChild(root)
	mark := r.markOf(c, claim.RoleImplementer)
	r.person(c, "done", root, false)
	agent, task := r.retroTask(c, root, mark)
	r.requireTaskOnce(c, mark)
	r.requireRetroStarted(c, 0)
	r.note("a person closed %s; read back: one retro task went to %s (%s); its retro row started and is left open past %s's close", c, agent.token, firstLine(task.Message), root)
	return c
}

func (r *retroLive) rootClosed() {
	t := r.tree
	token := r.root.token
	file := r.d.claim(token).SessionFile
	mark := r.markOf(t, claim.RoleImplementer)
	r.person(t, "done", "", true)
	r.note("a person closed %s after its first phase: an issue.updated envelope, status done", t)
	agent, task := r.retroTask(t, t, mark)
	r.requireR2(t, t, task.Message)
	r.until("T's architect suspended by the close", retroWait, func() bool {
		return claimHeldIn(r.d.claim(token), supervise.StateQueued, nil)
	})
	r.root.end()
	r.note("read back: one retro task went to %s; %s's architect is suspended by the close with session file %s kept", agent.token, t, file)
	finding := r.publishFinding(t, token, agent)
	r.root = r.wokenArchitect(t, token, file, r.root.boot, finding)
	r.completesRetro(t, agent, mark, 5)
}

func (r *retroLive) publishFinding(root string, architect claim.Token, agent *retroAgent) string {
	r.t.Helper()
	finding := "a requirement the retro of " + root + " found unmet"
	status, body := r.listener.publish(map[string]any{
		"topic": notify.RoleTopicPrefix + string(architect), "message": finding,
		"source": "agent", "source_session": agent.session, "idempotency_key": "retro-finding-" + root,
	})
	var answer struct {
		Kept       bool   `json:"kept"`
		KeptReason string `json:"kept_reason"`
	}
	if err := json.Unmarshal([]byte(body), &answer); err != nil || status != http.StatusAccepted || !answer.Kept {
		r.fail("the finding's publish to %s answered %d %s, want 202 kept for a role no live session holds", notify.RoleTopicPrefix+string(architect), status, body)
	}
	r.note("the retro agent published its finding to %s through the Envoy listener: %d, kept (%s)", notify.RoleTopicPrefix+string(architect), status, answer.KeptReason)
	return finding
}

func (r *retroLive) wokenArchitect(root string, token claim.Token, file, boot, finding string) *retroAgent {
	r.t.Helper()
	r.until("the daemon resuming "+string(token)+" in its kept session on the listener's wake", retroWait, func() bool {
		launches := launchesSince(r.rt, token, 0)
		last := launches[len(launches)-1]
		return last.Method == "Resume" && last.Spec.ResumeSessionFile == file && last.Spec.BootToken != boot
	})
	resumed := r.register(root, root, claim.RoleArchitect)
	envoy := r.joinEnvoy(resumed)
	r.until("the kept finding delivered to the resumed architect's session", retroWait, func() bool { return envoy.got(finding) == 1 })
	wake := resumed.next()
	if prompts := resumed.promptsFrom(0); len(prompts) != 1 || !strings.Contains(wake.Message, retroArchitectWakeOpening) {
		r.fail("the resumed architect %s got %d tasks (first %q), want one retro wake task holding %q",
			token, len(prompts), wake.Message, retroArchitectWakeOpening)
	}
	r.note("read back: the daemon resumed %s from its kept session file %s on the listener's wake; the session took the role, was delivered the finding once and received the daemon's retro wake task once", token, file)
	return resumed
}

func (r *retroLive) memberOpenAtRootClose() {
	c, agent := r.member, r.memberAgent
	if c == "" || agent == nil {
		r.fail("step 3 left no retro to complete: it got no retro task after the close")
	}
	held := r.d.claim(agent.token)
	if claimHeldIn(held, supervise.StateQueued, nil) {
		r.fail("the root's close stopped the retro's agent of %s: its claim is %s, want it kept while its retro is open", c, held.State)
	}
	r.note("read back: %s's retro agent %s stands %s after the root's close", c, agent.token, held.State)
	r.completesRetro(c, agent, taskMark{}, 4)
}

func (r *retroLive) todoEndsLingeringTreesLastRetro() {
	c := r.lastMember
	if c == "" {
		r.fail("member-left-open left no child")
	}
	token := r.root.token
	r.root.endTurn()
	r.waitState(token, supervise.StateIdle)
	if _, open := r.retrosAfterClose(c); open != 1 {
		r.fail("%s holds %d open retros after a close before the todo, want 1", c, open)
	}
	before := r.retrosEndedRows(r.tree)
	time.Sleep(liveSettle)
	if held, stored := r.d.claim(token), storedClaimState(r.t, r.st.Pool(), token); !claimHeldIn(held, supervise.StateIdle, func() supervise.ClaimState { return stored }) {
		r.fail("T's architect %s stands %s (inTurn %t), %s in the store, before the todo, want idle", token, held.State, held.InTurn, stored)
	}
	r.note("T's architect %s ended its turn and stands idle; read back: %s's retro after its close is the tree's last open one; %d linger_close row(s) with retrosEnded of %s",
		token, c, before, r.tree)
	r.backlogThenTodo(c, r.tree, r.links.of(c), true)
	r.awaitRetroRow(c, 0, retroRowWant{result: "stopped"})
	r.note("a person labelled %s, set it to backlog and then back to todo; read back: its retro row ended stopped; it stands %s in tree %s", c, r.d.state().Issues[c].Phase, r.d.state().Issues[c].Tree)
	stopped := testwait.Holds(retroWait*3, retroPoll, func() bool { return claimHeldIn(r.d.claim(token), supervise.StateQueued, nil) })
	held := r.d.claim(token)
	after := r.retrosEndedRows(r.tree)
	r.note("read back: after the todo, T's architect stands %s (suspended); %d linger_close row(s) with retrosEnded of %s", held.State, after, r.tree)
	if !stopped {
		r.fail("T's architect %s stands %s after the todo ended its tree's last open retro, want it queued", token, held.State)
	}
	if after <= before {
		r.fail("no linger_close row with retrosEnded of %s was queued by the todo (%d before, %d after)", r.tree, before, after)
	}
	r.root.end()
}

func (r *retroLive) rootClosedInLinger() {
	r.parkedRootClosed(r.r2, "icebox", false)
}

func (r *retroLive) wokenRootStops() {
	token := r.token(r.r2, claim.RoleArchitect)
	r.mu.Lock()
	woken := r.agents[token]
	r.mu.Unlock()
	if woken == nil {
		r.fail("no process of %s is held by the driver", token)
	}
	woken.endTurn()
	r.waitState(token, supervise.StateIdle)
	var rows int
	r.until("a linger_close row of "+r.r2+" carrying retrosEnded", retroWait, func() bool {
		rows = r.retrosEndedRows(r.r2)
		return rows > 0
	})
	var due time.Time
	var endedText string
	if err := r.st.Pool().QueryRow(context.Background(), `select next_at, payload->>'retrosEnded' from outbox where issue = $1 and kind = 'linger_close'
		and payload->>'retrosEnded' is not null order by next_at limit 1`, r.r2).Scan(&due, &endedText); err != nil {
		r.fail("read the due time and the retrosEnded of %s's linger_close row: %v", r.r2, err)
	}
	ended, err := time.Parse(time.RFC3339Nano, endedText)
	if err != nil {
		r.fail("%s's linger_close row carries retrosEnded %q, which is no time: %v", r.r2, endedText, err)
	}
	if after := due.Sub(ended); (after - time.Hour).Abs() > time.Second {
		r.fail("%s's linger_close row is due %s, %s after the end it names (retrosEnded %s), want an hour after it, to within a second",
			r.r2, due.UTC().Format(time.RFC3339Nano), after, endedText)
	}
	r.note("%s's architect %s ended its turn on the finding; read back: %d linger_close row(s) with retrosEnded queued, the first due %s (%s from now), %s after the end it names (%s)",
		r.r2, token, rows, due.UTC().Format(time.RFC3339), time.Until(due).Round(time.Second), due.Sub(ended).Round(time.Millisecond), endedText)
	r.passHourAfterRetros(r.r2)
	r.until(string(token)+" queued once the hour after its tree's last retro came due", retroWait*3, func() bool {
		return claimHeldIn(r.d.claim(token), supervise.StateQueued, nil)
	})
	woken.end()
	r.note("read back: the daemon ended the session of %s (queued) once that row came due; %s stands %s", token, r.r2, r.d.state().Issues[r.r2].Phase)
}

func (r *retroLive) expiredRootClosed() {
	r.parkedRootClosed(r.r3, "triage", true)
}

func (r *retroLive) pastLingerTodoReservesCleanup() {
	root := r.r4
	r.waitIssue(root+" in planning", root, func(i api.Issue) bool { return i.Phase == phase.Planning })
	architect := r.register(root, root, claim.RoleArchitect)
	r.note("registered and readied %s's architect as session %s", root, architect.session)
	c := r.leaveRetroOpen(root)
	mark := r.markOf(root, claim.RoleImplementer)
	r.person(root, "done", "", true)
	r.note("a person closed %s after its first phase: an issue.updated envelope, status done", root)
	agent, _ := r.retroTask(root, root, mark)
	r.until("the architect of "+root+" suspended by the close", retroWait, func() bool {
		return claimHeldIn(r.d.claim(architect.token), supervise.StateQueued, nil)
	})
	architect.end()
	r.completesRetro(root, agent, mark, 4)
	token := architect.token
	endLinger(r.t, r.st.Pool(), root, func(what string, cond func() bool) { r.until(what, retroWait, cond) })
	r.lingerEndRan(root)
	r.until(root+"'s architect queued by its linger's end", retroWait*3, func() bool {
		return claimHeldIn(r.d.claim(token), supervise.StateQueued, nil)
	})
	time.Sleep(liveSettle)
	started, epoch := r.treeCleanup(root)
	if _, open := r.retrosAfterClose(c); open != 1 {
		r.fail("%s holds %d open retros after a close after %s's linger end, want 1", c, open, root)
	}
	r.note("read back: %s's linger ended early with %s's retro after its close open: %s's architect retired; %s's lifecycle epoch %d, cleanup_started %v; %s's implementer stands %s",
		root, c, root, root, epoch, started, c, r.d.claim(r.token(c, claim.RoleImplementer)).State)
	r.backlogThenTodo(c, root, r.links.of(c), true)
	r.awaitRetroRow(c, 0, retroRowWant{result: "stopped"})
	r.note("a person labelled %s, set it to backlog and then back to todo; read back: its retro row ended stopped; it stands %s in tree %s", c, r.d.state().Issues[c].Phase, r.d.state().Issues[c].Tree)
	var rows int
	r.until("a linger_close row of "+root+" carrying retrosEnded", retroWait, func() bool {
		rows = r.retrosEndedRows(root)
		return rows > 0
	})
	r.passHourAfterRetros(root)
	r.note("read back: %d linger_close row(s) with retrosEnded of %s queued; the hour after the end made to pass and the row brought due", rows, root)
	reserved := testwait.Holds(retroWait*3, retroPoll, func() bool { s, _ := r.treeCleanup(root); return s })
	started, epoch = r.treeCleanup(root)
	var closes int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'linger_close'`, root).Scan(&closes); err != nil {
		r.fail("read the linger_close rows of %s: %v", root, err)
	}
	r.note("read back: after the hour, %s's lifecycle epoch %d, cleanup_started %v; %d linger_close row(s) of %s left queued", root, epoch, started, closes, root)
	if !reserved {
		r.fail("%s's tree cleanup was not reserved after the close owed the hour after its last retro's end came due", root)
	}
}

func (r *retroLive) parkedRootClosed(root, status string, expired bool) {
	r.waitIssue(root+" in planning", root, func(i api.Issue) bool { return i.Phase == phase.Planning })
	var architect *retroAgent
	if !expired {
		architect = r.register(root, root, claim.RoleArchitect)
		r.note("registered and readied %s's architect as session %s", root, architect.session)
	}
	r.walkTo(root, phase.Implementing)
	implementer := r.registerTask(root, root, claim.RoleImplementer)
	implementer.endTurn()
	file := r.d.claim(implementer.token).SessionFile
	r.person(root, status, "", true)
	r.waitStatus(root, status)
	r.until("the implementer of "+root+" suspended with its session kept by the park", retroWait, func() bool {
		return claimHeldIn(r.d.claim(implementer.token), supervise.StateQueued, nil)
	})
	implementer.end()
	var architectFile string
	if architect != nil {
		r.until("the architect of "+root+" suspended with its session kept by the park", retroWait, func() bool {
			return claimHeldIn(r.d.claim(architect.token), supervise.StateQueued, nil)
		})
		architectFile = r.d.claim(architect.token).SessionFile
		architect.end()
	}
	epoch := r.lifecycleEpoch(root)
	if expired {
		endLinger(r.t, r.st.Pool(), root, func(what string, cond func() bool) { r.until(what, retroWait, cond) })
		r.lingerEndRan(root)
		r.until("every claim of "+root+" queued by its linger's end", retroWait*3, func() bool {
			return claimHeldIn(r.d.claim(implementer.token), supervise.StateQueued, nil)
		})
		r.note("read back: %s's linger ended early (its linger_close row brought due), and its implementer's claim is retired with its session kept", root)
	}
	mark := r.markOf(root, claim.RoleImplementer)
	time.Sleep(liveSettle)
	r.requireNoRetro(root, mark, "the move to "+status)
	r.person(root, "done", "", true)
	r.note("a person moved %s to %s, then closed it: issue.updated envelopes", root, status)
	agent, task := r.retroTask(root, root, mark)
	if kind := r.launchKind(agent.token); kind != "Resume" || r.launchOf(agent.token).ResumeSessionFile != file {
		r.fail("the retro's agent of %s was launched by a %s of %q, want a Resume of its kept session file %q", root, kind, r.launchOf(agent.token).ResumeSessionFile, file)
	}
	if expired {
		if after := r.lifecycleEpoch(root); after <= epoch {
			r.fail("%s's lifecycle stands at epoch %d after the close, want it reopened above epoch %d for the retro", root, after, epoch)
		}
	}
	r.requireTaskOnce(root, mark)
	r.note("read back: one retro task went to %s, resumed in its kept session file %s: %s", agent.token, file, firstLine(task.Message))
	if architect == nil {
		r.completesRetro(root, agent, mark, 4)
		return
	}
	finding := r.publishFinding(root, architect.token, agent)
	r.completesRetro(root, agent, mark, 4)
	if _, open := r.retrosAfterClose(root); open != 0 {
		r.fail("%s's run_retros rows hold %d open retros after its report, want none: the report ended the tree's last open retro", root, open)
	}
	r.note("read back: the retro's report came at once after the finding and ended the last open retro of %s's tree", root)
	r.wokenArchitect(root, architect.token, architectFile, architect.boot, finding)
}

type retroAgent struct {
	r          *retroLive
	token      claim.Token
	issue      string
	tree       string
	role       claim.Role
	session    string
	file       string
	boot       string
	secret     string
	sh         *shim
	n          int
	writing    sync.Mutex
	mu         sync.Mutex
	prompts    []shimwire.Prompt
	open       []string
	openSince  time.Time
	inTurn     bool
	aloneTurns aloneTurnQueue
	closed     bool
	taken      int
}

func (r *retroLive) register(issue, tree string, role claim.Role) *retroAgent {
	r.t.Helper()
	token := r.token(issue, role)
	r.mu.Lock()
	prev := r.agents[token]
	r.mu.Unlock()
	known, session := "", "ses_"+string(role)+"_"+issue
	if prev != nil {
		known, session = prev.boot, prev.session
	}
	var spec runtime.SpawnSpec
	r.until("the runtime launching "+string(token), retroWait, func() bool {
		launches := launchesSince(r.rt, token, 0)
		if len(launches) == 0 {
			return false
		}
		spec = launches[len(launches)-1].Spec
		return spec.BootToken != known
	})
	return r.bring(issue, tree, role, session, spec)
}

func (r *retroLive) bring(issue, tree string, role claim.Role, session string, spec runtime.SpawnSpec) *retroAgent {
	t := r.t
	t.Helper()
	token := r.token(issue, role)
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	r.mu.Lock()
	r.registrations++
	n := r.registrations
	r.mu.Unlock()
	a := &retroAgent{r: r, token: token, issue: issue, tree: tree, role: role, session: session, file: "/sessions/" + session + ".jsonl",
		boot: spec.BootToken, n: n}
	a.sh = dialShim(t, address, spec.BootToken)
	r.until(string(token)+" with its shim connected", retroWait, func() bool {
		return claimHeldIn(r.d.claim(token), supervise.StateShimConnected, func() supervise.ClaimState {
			return storedClaimState(r.t, r.st.Pool(), token)
		})
	})
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: spec.BootToken, SessionID: session, OmpSessionFile: a.file, AgentID: session, PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		r.fail("register %s = %d %s, want 200", token, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		r.fail("decode the registration of %s: %v", token, err)
	}
	a.secret = registered.Secret
	a.sh.serve(a.serve)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: session, Secret: a.secret, Generation: spec.Generation,
	}, false); status != http.StatusNoContent {
		r.fail("ready %s = %d %s, want 204", token, status, body)
	}
	r.mu.Lock()
	r.agents[token] = a
	r.mu.Unlock()
	return a
}

func (a *retroAgent) serve() {
	reader := a.sh.lines
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			continue
		}
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			if !a.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true}) {
				return
			}
		case shimwire.GetState:
			a.mu.Lock()
			streaming := len(a.open) > 0 || a.inTurn || a.aloneTurns.streaming()
			a.mu.Unlock()
			data, _ := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
			if !a.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data}) {
				return
			}
		case shimwire.Prompt:
			if !a.send(shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Success: true}) {
				return
			}
			a.mu.Lock()
			a.prompts = append(a.prompts, f)
			if a.role == claim.RoleArchitect && !a.inTurn {
				a.aloneTurns.queue(a.sh, &a.mu, func(beforeEnd func()) {
					a.turnAlone(f, beforeEnd)
				})
				a.mu.Unlock()
				continue
			}
			if len(a.open) == 0 {
				a.openSince = time.Now()
			}
			a.open = append(a.open, f.ID)
			a.mu.Unlock()
			a.answer()
			if !a.send(shimwire.AgentStart{DeliveryID: f.DeliveryID}) {
				return
			}
		}
	}
}

func (a *retroAgent) turnAlone(prompt shimwire.Prompt, beforeEnd func()) {
	if a.connectionEnded() {
		return
	}
	a.answer()
	since := time.Now()
	if !a.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID}) || !a.awaitTurnStart(since) {
		return
	}
	a.reportActivity()
	beforeEnd()
	a.send(shimwire.AgentEnd{})
	a.send(shimwire.PromptResult{ID: prompt.ID, AgentInvoked: true})
}

func (a *retroAgent) awaitTurnStart(since time.Time) bool {
	if !testwait.Holds(retroWait, retroPoll, func() bool {
		if a.connectionEnded() {
			return true
		}
		return a.r.turnStartRecorded(a.token, since)
	}) {
		a.r.t.Errorf("the daemon did not record the start of %s's turn within %s", a.token, retroWait)
		return false
	}
	return !a.connectionEnded()
}

func (a *retroAgent) reportActivity() {
	if a.connectionEnded() {
		return
	}
	if err := a.r.d.reportActivity(a.token, a.session, a.secret, claim.BackgroundWork{}); err != nil && !a.connectionEnded() {
		a.r.t.Logf("the turn-end report of %s was not sent: %v", a.token, err)
	}
}

func (a *retroAgent) connectionEnded() bool {
	if a.sh.ending() {
		return true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.closed
}

func (a *retroAgent) send(frame shimwire.Frame) bool {
	a.writing.Lock()
	defer a.writing.Unlock()
	return a.sh.writer.WriteFrame(frame) == nil
}

func (a *retroAgent) answer() {
	provider, model, _ := strings.Cut(stepRecordsModel, "/")
	frame, err := json.Marshal(map[string]any{"type": "message_end", "message": map[string]any{"role": "assistant", "provider": provider, "model": model}})
	if err != nil {
		a.r.fail("encode the model's answer: %v", err)
	}
	a.send(shimwire.Raw{Type: "message_end", JSON: frame})
}

func (a *retroAgent) endTurn() {
	a.mu.Lock()
	running, since := len(a.open) > 0, a.openSince
	a.mu.Unlock()
	if !running || !a.awaitTurnStart(since) {
		return
	}
	a.reportActivity()
	a.mu.Lock()
	open := a.open
	a.open = nil
	a.mu.Unlock()
	a.send(shimwire.AgentEnd{})
	for _, id := range open {
		a.send(shimwire.PromptResult{ID: id, AgentInvoked: true})
	}
}

func (a *retroAgent) end() {
	a.mu.Lock()
	a.closed = true
	a.mu.Unlock()
	_ = a.sh.conn.Close()
}

func (a *retroAgent) next() shimwire.Prompt {
	a.r.t.Helper()
	var prompt shimwire.Prompt
	a.r.until("a task for "+string(a.token), retroWait, func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		if len(a.prompts) <= a.taken {
			return false
		}
		prompt = a.prompts[a.taken]
		a.taken++
		return true
	})
	return prompt
}

func (a *retroAgent) promptsFrom(n int) []shimwire.Prompt {
	a.mu.Lock()
	defer a.mu.Unlock()
	if n >= len(a.prompts) {
		return nil
	}
	return slices.Clone(a.prompts[n:])
}

func (a *retroAgent) grant() string {
	a.r.t.Helper()
	status, body := a.r.d.request(http.MethodPost, "/legion/v1/grants",
		api.GrantRequest{SessionID: a.session, Secret: a.secret, Tree: a.tree, Issue: a.issue}, false)
	if status != http.StatusOK {
		a.r.fail("the grant of %s = %d %s, want 200", a.token, status, body)
	}
	var granted api.GrantResponse
	if err := json.Unmarshal(body, &granted); err != nil {
		a.r.fail("decode the grant of %s: %v", a.token, err)
	}
	return granted.GrantID
}

func (a *retroAgent) post(path string, body any) (int, string) {
	a.r.t.Helper()
	status, answered := a.r.d.request(http.MethodPost, path, body, false)
	return status, string(answered)
}

func (a *retroAgent) complete(req api.HandoffCompleteRequest) (int, string) {
	a.r.t.Helper()
	req.GrantID = a.grant()
	return a.post("/legion/v1/handoff/complete", req)
}

func (a *retroAgent) completeRetroInPhase(rating int) {
	a.r.t.Helper()
	status, body := a.complete(api.HandoffCompleteRequest{Summary: "retro written", Commit: stepRecordsHead, PlanRating: new(rating), PlanReason: new("The plan fit the work.")})
	if status != http.StatusOK {
		a.r.fail("the retro's completion of %s was answered %d %s, want 200", a.issue, status, strings.TrimSpace(body))
	}
	a.endTurn()
}

func (a *retroAgent) ownTurn() {
	a.r.t.Helper()
	a.beginOwnTurn()
	a.endOwnTurn()
	a.r.waitState(a.token, supervise.StateIdle)
}

func (a *retroAgent) beginOwnTurn() {
	a.r.t.Helper()
	a.r.until("no prompt turn running on "+string(a.token), retroWait, func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.aloneTurns.open() != nil {
			return false
		}
		a.inTurn = true
		return true
	})
	since := time.Now()
	a.send(shimwire.AgentStart{})
	if !a.awaitTurnStart(since) {
		a.r.fail("the turn of %s did not start", a.token)
	}
}

func (a *retroAgent) endOwnTurn() {
	a.r.t.Helper()
	a.answer()
	a.reportActivity()
	a.mu.Lock()
	a.inTurn = false
	a.mu.Unlock()
	a.send(shimwire.AgentEnd{})
}

func (r *retroLive) waitState(token claim.Token, state supervise.ClaimState) {
	r.t.Helper()
	r.until(string(token)+" in state "+string(state), retroWait, func() bool {
		return claimHeldIn(r.d.claim(token), state, func() supervise.ClaimState { return storedClaimState(r.t, r.st.Pool(), token) })
	})
}

func (r *retroLive) lingerEndRan(root string) {
	r.t.Helper()
	r.until("the linger_close row of "+root+" run", retroWait*3, func() bool {
		var left int
		if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'linger_close'`, root).Scan(&left); err != nil {
			r.fail("read the linger_close rows of %s: %v", root, err)
		}
		return left == 0
	})
}

type retroEnvoy struct {
	mu       sync.Mutex
	messages []string
	seen     map[uint64]bool
}

func (e *retroEnvoy) got(text string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, message := range e.messages {
		if strings.Contains(message, text) {
			n++
		}
	}
	return n
}

func (r *retroLive) joinEnvoy(agent *retroAgent) *retroEnvoy {
	t := r.t
	t.Helper()
	e := &retroEnvoy{seen: map[uint64]bool{}}
	bus := testnats.Connect(t, r.natsURL)
	reply := func(msg *nats.Msg, word string) {
		if err := bus.Publish(msg.Reply, []byte(word)); err == nil {
			_ = bus.Flush()
		}
	}
	if _, err := bus.Subscribe(idleRigDeliverSubjectPrefix+agent.session, func(msg *nats.Msg) {
		if msg.Header.Get(idleRigProbeHeader) == "1" {
			if msg.Reply != "" {
				reply(msg, idleRigRelayDone)
			}
			return
		}
		var item idleRigEnvelope
		if err := json.Unmarshal(msg.Data, &item); err != nil || msg.Reply == "" {
			return
		}
		sequence, err := strconv.ParseUint(msg.Header.Get(idleRigStreamSeqHeader), 10, 64)
		if err != nil {
			return
		}
		reply(msg, idleRigRelayReceived)
		e.mu.Lock()
		if !e.seen[sequence] {
			e.seen[sequence] = true
			e.messages = append(e.messages, item.text())
		}
		e.mu.Unlock()
		reply(msg, idleRigRelayDone)
	}); err != nil {
		r.fail("subscribe to the relay subject of %s: %v", agent.session, err)
	}
	if err := bus.Flush(); err != nil {
		r.fail("flush the subscription of %s: %v", agent.session, err)
	}
	status, body := r.listener.call("/v1/interests/subscribe", map[string]any{
		"session_id": agent.session, "dir": "/legion/workspaces/" + agent.issue, "topics": []string{},
		"host": "127.0.0.1", "title": string(agent.role), "self_subscribed": true, "capabilities": []string{"prompt_async"},
		"plugin": "retro-proof", "plugin_version": "0",
		"delivery": map[string]any{"consumer": true, "epoch": fmt.Sprintf("retro-proof-%d-%d", os.Getpid(), time.Now().UnixNano())},
	})
	var answer struct {
		Delivery *struct {
			Mode    string `json:"mode"`
			Subject string `json:"subject"`
		} `json:"delivery"`
	}
	if err := json.Unmarshal([]byte(body), &answer); err != nil || status != http.StatusOK || answer.Delivery == nil ||
		answer.Delivery.Mode != idleRigDeliveryConsumer || answer.Delivery.Subject != idleRigDeliverSubjectPrefix+agent.session {
		r.fail("the listener's registration of %s answered %d %s, want its own consumer relayed on %s", agent.session, status, body, idleRigDeliverSubjectPrefix+agent.session)
	}
	if status, body := r.listener.call("/v1/roles/set", map[string]any{"role": string(agent.token), "session_id": agent.session}); status != http.StatusOK {
		r.fail("the listener's claim of the role %s by %s answered %d %s, want 200", agent.token, agent.session, status, body)
	}
	return e
}

var userActor = map[string]string{"kind": "user", "id": "operator"}

func (r *retroLive) newKey() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.issues++
	return fmt.Sprintf("%s-%d", r.cfg.Project, r.issues)
}

func (r *retroLive) token(issue string, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, issue, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

func (r *retroLive) publishIssue(actor map[string]string, key, status, parent string, blockers []string, handed bool) string {
	r.t.Helper()
	r.board.place(key, status, parent, handed)
	r.links.link(key, blockers)
	r.mu.Lock()
	r.seq++
	seq := r.seq
	r.mu.Unlock()
	var parentKey any
	if parent != "" {
		parentKey = parent
	}
	issue := map[string]any{
		"key": key, "status": status, "title": key, "parent": parentKey, "rank": "M",
		"labels": liveDispatchLabels(handed), "last_seq": seq, "project": r.cfg.Project, "resolved_repo": liveRepo,
	}
	if len(blockers) > 0 {
		issue["blocked_by"] = blockers
	}
	return r.publishDispatch("notifications.dispatch.issue."+key+".issue.updated", map[string]any{
		"issue_key": key, "project": r.cfg.Project, "seq": seq, "type": "issue.updated",
		"actor": actor, "notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano), "payload": issue,
	})
}

func (r *retroLive) person(key, status, parent string, handed bool) {
	r.t.Helper()
	r.publishIssue(userActor, key, status, parent, r.links.of(key), handed)
}

func (r *retroLive) backlogThenTodo(key, parent string, blockers []string, handed bool) {
	r.t.Helper()
	r.waitProcessedAny(r.publishIssue(userActor, key, "backlog", parent, blockers, handed))
	time.Sleep(liveSettle)
	if rows := r.retroRows(key); len(rows) == 0 || rows[len(rows)-1]["started_at"] == nil || rows[len(rows)-1]["ended_at"] != nil {
		r.fail("%s's retro after its close is not open %s after a person's backlog is taken, want it open until the todo; the rows: %v", key, liveSettle, rows)
	}
	r.waitProcessedAny(r.publishIssue(userActor, key, "todo", parent, blockers, handed))
}

func (r *retroLive) sessionWrite(by *retroAgent, key, status string) {
	r.t.Helper()
	r.board.mu.Lock()
	issue := r.board.issues[key]
	r.board.mu.Unlock()
	r.publishIssue(map[string]string{"kind": "session", "id": by.session}, key, status, issue.parent, r.links.of(key), issue.handed)
}

func (r *retroLive) echo(key string) {
	r.t.Helper()
	r.board.mu.Lock()
	issue := r.board.issues[key]
	r.board.mu.Unlock()
	r.publishIssue(map[string]string{"kind": "session", "id": dispatch.DaemonSession(key)}, key, issue.status, issue.parent, r.links.of(key), issue.handed)
}

func (r *retroLive) releaseBy(by *retroAgent, keys ...string) {
	r.t.Helper()
	status, body := by.post("/legion/v1/waves/release", api.WaveReleaseRequest{GrantID: by.grant(), Issues: keys})
	if status != http.StatusOK {
		r.fail("release_children of %v by %s's architect = %d %s, want 200", keys, by.issue, status, strings.TrimSpace(body))
	}
	for _, key := range keys {
		if !r.board.wrote(key, "todo") {
			r.fail("the release wrote no todo of %s to the Dispatch stand-in", key)
		}
		r.echo(key)
	}
}

func (r *retroLive) todoChild(parent string) string {
	r.t.Helper()
	key := r.newKey()
	r.person(key, "todo", parent, false)
	r.startsPlanning(key)
	keepTodaysLine(r.t, r.st, key)
	return key
}

func (r *retroLive) heldChild(parent string) string {
	r.t.Helper()
	blocker, key := r.newKey(), r.newKey()
	r.waitProcessedAny(r.publishIssue(userActor, blocker, "in_progress", "", nil, false))
	r.waitProcessedAny(r.publishIssue(userActor, key, "todo", parent, []string{blocker}, false))
	r.waitIssue(key+" at admitted, blocked on "+blocker, key, func(i api.Issue) bool {
		return i.Phase == phase.Admitted && i.Why != nil && i.Why.State == api.WhyBlocked && strings.Contains(i.Why.Reason, blocker)
	})
	return key
}

func (r *retroLive) startsPlanning(key string) {
	r.t.Helper()
	r.waitIssue(key+" in planning", key, func(i api.Issue) bool { return i.Phase == phase.Planning })
}

func (r *retroLive) waitIssue(what, key string, want func(api.Issue) bool) {
	r.t.Helper()
	var last api.Issue
	if !testwait.Holds(retroWait, retroPoll, func() bool {
		issue, ok := r.d.state().Issues[key]
		last = issue
		return ok && want(issue)
	}) {
		r.fail("%s: %s is %s/%s, not within %s", what, key, last.Phase, last.Status, retroWait)
	}
}

func (r *retroLive) waitPhase(key string, want phase.Phase) {
	r.t.Helper()
	r.waitIssue(key+" in "+string(want), key, func(i api.Issue) bool { return i.Phase == want })
}

func (r *retroLive) waitStatus(key, want string) {
	r.t.Helper()
	r.waitIssue(key+" at "+want, key, func(i api.Issue) bool { return i.Status == want })
}

func (r *retroLive) waitProcessedAny(eventID string) {
	r.t.Helper()
	r.until("the daemon taking the envelope "+eventID, retroWait, func() bool {
		var taken bool
		if err := r.st.Pool().QueryRow(context.Background(), "select exists(select 1 from processed_events where event_id = $1)", eventID).Scan(&taken); err != nil {
			r.t.Fatalf("read the processed event %s: %v", eventID, err)
		}
		return taken
	})
}

func (r *retroLive) walkTo(key string, to phase.Phase) {
	r.t.Helper()
	tree := r.treeOf(key)
	for _, step := range []struct {
		at   phase.Phase
		next phase.Phase
		do   func()
	}{
		{phase.Planning, phase.Implementing, func() {
			r.complete(key, tree, claim.RolePlanner, "plan", api.HandoffCompleteRequest{Summary: "planned"})
		}},
		{phase.Implementing, phase.Testing, func() {
			r.openPullRequest(key)
			r.complete(key, tree, claim.RoleImplementer, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead})
		}},
		{phase.Testing, phase.Reviewing, func() {
			answer, _ := r.github.pullRequest(r.pullRequestOf(key))
			var pull struct {
				Head struct {
					SHA string `json:"sha"`
				} `json:"head"`
			}
			if err := json.Unmarshal([]byte(answer), &pull); err != nil {
				r.fail("decode the pull request head the tester reads for %s: %v", key, err)
			}
			r.complete(key, tree, claim.RoleTester, "test", testCompletion(pull.Head.SHA))
		}},
		{phase.Reviewing, phase.Accepting, func() {
			reviewer := r.registerTask(key, tree, claim.RoleReviewer)
			if submitted := r.d.submitReview(api.ReviewSubmitRequest{GrantID: reviewer.grant(), Event: record.ReviewApprove, Body: "Approved."}); submitted.Head != stepRecordsHead {
				r.fail("the daemon posted %s's reviewer's approval at %s, want %s", key, submitted.Head, stepRecordsHead)
			}
			reviewer.endTurn()
		}},
		{phase.Accepting, phase.Retro, func() { r.signOff(key) }},
	} {
		if r.d.state().Issues[key].Phase != step.at {
			continue
		}
		step.do()
		r.waitPhase(key, step.next)
		if step.next == to {
			return
		}
	}
	if got := r.d.state().Issues[key].Phase; got != to {
		r.fail("%s stands in %s, want it walked to %s", key, got, to)
	}
}

func (r *retroLive) treeOf(key string) string {
	if key == r.r2 || key == r.r3 {
		return key
	}
	return r.tree
}

func (r *retroLive) registerTask(key, tree string, role claim.Role) *retroAgent {
	r.t.Helper()
	agent := r.register(key, tree, role)
	agent.next()
	return agent
}

func (r *retroLive) complete(key, tree string, role claim.Role, word string, req api.HandoffCompleteRequest) {
	r.t.Helper()
	agent := r.registerTask(key, tree, role)
	if word != "" {
		req.Report = handoffReport(key, agent.session, word)
	}
	if status, body := agent.complete(req); status != http.StatusOK {
		r.fail("the %s's completion of %s's %s = %d %s, want 200", role, key, word, status, strings.TrimSpace(body))
	}
	agent.endTurn()
}

func (r *retroLive) openPullRequest(key string) {
	r.t.Helper()
	r.mu.Lock()
	r.number++
	number := r.number
	r.mu.Unlock()
	r.github.open(claim.IssueBranch(key), number)
}

func (r *retroLive) pullRequestOf(key string) int {
	r.t.Helper()
	for place, answer := range r.github.pullRequests(false) {
		var pull struct {
			Number int `json:"number"`
			Head   struct {
				Ref string `json:"ref"`
			} `json:"head"`
		}
		if err := json.Unmarshal([]byte(answer), &pull); err != nil {
			r.fail("decode pull request %d: %v", place, err)
		}
		if pull.Head.Ref == claim.IssueBranch(key) {
			return pull.Number
		}
	}
	r.fail("GitHub holds no pull request on %s", claim.IssueBranch(key))
	return 0
}

func (r *retroLive) signOff(issue string) {
	r.t.Helper()
	r.root.ownTurn()
	status, body := r.root.post("/legion/v1/signoff", api.SignOffRequest{GrantID: r.root.grant(), Issue: issue})
	if status != http.StatusOK {
		r.fail("the architect's sign-off of %s = %d %s, want 200", issue, status, strings.TrimSpace(body))
	}
	r.waitPhase(issue, phase.Retro)
}

func (r *retroLive) mergeOf(key string) {
	r.t.Helper()
	token := r.token(key, claim.RoleMerger)
	r.until("the runtime launching "+string(token), retroWait, func() bool { return len(launchesSince(r.rt, token, 0)) > 0 })
	number := r.pullRequestOf(key)
	r.github.merged(number)
	r.publishMergeOf(number, key, stepRecordsHead, "main")
}

type taskMark struct {
	agent         *retroAgent
	prompts       int
	launches      int
	registrations int
	writes        int
	retros        int
}

func (r *retroLive) markOf(issue string, role claim.Role) taskMark {
	r.t.Helper()
	token := r.token(issue, role)
	retros, _ := r.retrosAfterClose(issue)
	r.mu.Lock()
	defer r.mu.Unlock()
	mark := taskMark{agent: r.agents[token], launches: len(launchesSince(r.rt, token, 0)), registrations: r.registrations, writes: len(r.board.writes()),
		retros: retros}
	if mark.agent != nil {
		mark.prompts = len(mark.agent.promptsFrom(0))
	}
	return mark
}

func (r *retroLive) retrosAfterClose(issue string) (opened, open int) {
	r.t.Helper()
	ctx := context.Background()
	var table bool
	if err := r.st.Pool().QueryRow(ctx, "select to_regclass('run_retros') is not null").Scan(&table); err != nil {
		r.fail("look for the run_retros table: %v", err)
	}
	if !table {
		return 0, 0
	}
	if err := r.st.Pool().QueryRow(ctx, `select count(*) filter (where opened_at is not null),
		count(*) filter (where opened_at is not null and ended_at is null) from run_retros where issue = $1`, issue).Scan(&opened, &open); err != nil {
		r.fail("read the run_retros rows of %s: %v", issue, err)
	}
	return opened, open
}

func (r *retroLive) retroTasksSince(issue string, role claim.Role, mark taskMark, closed bool) int {
	r.t.Helper()
	token := r.token(issue, role)
	r.mu.Lock()
	agents := slices.Collect(func(yield func(*retroAgent) bool) {
		for _, a := range r.agents {
			if a.token == token && !yield(a) {
				return
			}
		}
	})
	r.mu.Unlock()
	count := 0
	for _, a := range agents {
		from := 0
		switch {
		case a == mark.agent:
			from = mark.prompts
		case a.n <= mark.registrations && mark.registrations > 0:
			continue
		}
		for _, p := range a.promptsFrom(from) {
			if retroTaskText(p.Message, closed) {
				count++
			}
		}
	}
	return count
}

func (r *retroLive) retroTask(issue, tree string, mark taskMark) (*retroAgent, shimwire.Prompt) {
	r.t.Helper()
	token := r.token(issue, claim.RoleImplementer)
	var found *retroAgent
	var task shimwire.Prompt
	if !testwait.Holds(retroWait, retroPoll, func() bool {
		if launches := launchesSince(r.rt, token, 0); len(launches) > mark.launches {
			r.mu.Lock()
			current := r.agents[token]
			r.mu.Unlock()
			if latest := launches[len(launches)-1].Spec; current == nil || current.boot != latest.BootToken {
				session := "ses_" + string(claim.RoleImplementer) + "_" + issue
				if current != nil {
					session = current.session
				}
				r.bring(issue, tree, claim.RoleImplementer, session, latest)
			}
		}
		r.mu.Lock()
		a := r.agents[token]
		r.mu.Unlock()
		if a == nil {
			return false
		}
		from := 0
		if a == mark.agent {
			from = mark.prompts
		}
		for _, p := range a.promptsFrom(from) {
			if retroTaskText(p.Message, true) {
				found, task = a, p
				return true
			}
		}
		return false
	}) {
		r.fail("no retro task came to the implementer of %s after its close, within %s", issue, retroWait)
	}
	return found, task
}

func (r *retroLive) requireTaskOnce(issue string, mark taskMark) {
	r.t.Helper()
	time.Sleep(liveSettle)
	r.requireOneRetroTask(issue, mark)
}

func (r *retroLive) requireOneRetroTask(issue string, mark taskMark) {
	r.t.Helper()
	if got := r.retroTasksSince(issue, claim.RoleImplementer, mark, true); got != 1 {
		r.fail("the implementer of %s was given %d retro tasks after the close, want exactly one", issue, got)
	}
}

func (r *retroLive) requireNoRetro(issue string, mark taskMark, cause string) {
	r.t.Helper()
	token := r.token(issue, claim.RoleImplementer)
	if got := r.retroTasksSince(issue, claim.RoleImplementer, mark, true); got != 0 {
		r.fail("the implementer of %s was given %d retro tasks after %s, want none", issue, got, cause)
	}
	if launches := len(launchesSince(r.rt, token, 0)); launches != mark.launches {
		r.fail("the runtime was asked for %d launches of %s's implementer after %s, want none", launches-mark.launches, issue, cause)
	}
	if opened, open := r.retrosAfterClose(issue); opened != mark.retros || open != 0 {
		r.fail("%s's run_retros rows hold %d retros after a close, %d of them open, after %s; want the %d they held before and none open",
			issue, opened, open, cause, mark.retros)
	}
}

func (r *retroLive) requireR2(issue, tree, task string, owning ...*retroAgent) {
	r.t.Helper()
	topic := notify.RoleTopicPrefix + string(r.token(tree, claim.RoleArchitect))
	r.requireTaskHolds(issue, task, "the test root's architect's role topic "+topic, topic, retroClosedClause, retroNowhereClause, retroSkillClause, retroFindingClause, retroPendingClause)
	for _, architect := range owning {
		if other := notify.RoleTopicPrefix + string(architect.token); strings.Contains(task, other) {
			r.fail("%s's retro task names %s, the role topic of %s's architect, want the test root's %s alone", issue, other, architect.issue, topic)
		}
	}
}

func (r *retroLive) requireTaskHolds(issue, task, what string, wants ...string) {
	r.t.Helper()
	for place, want := range wants {
		if !strings.Contains(task, want) {
			if place == 0 {
				r.fail("%s's retro task does not name %s: %s", issue, what, firstLine(task))
			}
			r.fail("%s's retro task does not say %q: %s", issue, want, task)
		}
	}
}

func (r *retroLive) requireStatusStays(key, status string, mark taskMark) {
	r.t.Helper()
	got := r.d.state().Issues[key]
	if got.Status != status || got.Phase != phase.Done {
		r.fail("%s stands in %s/%s after its retro, want it %s as the close left it", key, got.Phase, got.Status, status)
	}
	r.board.mu.Lock()
	shown := r.board.issues[key].status
	r.board.mu.Unlock()
	if shown != status {
		r.fail("Dispatch shows %s at %s after its retro, want %s", key, shown, status)
	}
	for _, write := range r.board.writes()[mark.writes:] {
		if write.Issue == key && write.Status != "" {
			r.fail("the daemon set %s to %s after its close", key, write.Status)
		}
	}
	r.note("read back: %s stays %s in the daemon's state and on Dispatch's board", key, status)
}

func (r *retroLive) launchOf(token claim.Token) runtime.SpawnSpec {
	launches := launchesSince(r.rt, token, 0)
	if len(launches) == 0 {
		return runtime.SpawnSpec{}
	}
	return launches[len(launches)-1].Spec
}

func (r *retroLive) launchKind(token claim.Token) string {
	launches := launchesSince(r.rt, token, 0)
	if len(launches) == 0 {
		return "no launch"
	}
	return launches[len(launches)-1].Method
}

func (r *retroLive) retroRows(issue string) []map[string]any {
	b := r.board
	b.mu.Lock()
	defer b.mu.Unlock()
	var rows []map[string]any
	for _, id := range b.stepOrder {
		row := b.steps[id]
		if row["issue"] != issue || row["kind"] != "retro" {
			continue
		}
		copied := map[string]any{}
		for field, value := range row {
			copied[field] = value
		}
		rows = append(rows, copied)
	}
	return rows
}

type retroRowWant struct {
	result string
	rating int
}

func (r *retroLive) awaitRetroRow(issue string, from int, want retroRowWant) {
	r.t.Helper()
	var last []map[string]any
	if !testwait.Holds(retroWait, retroPoll, func() bool {
		rows := r.retroRows(issue)
		if len(rows) > from {
			last = rows[from:]
		}
		for _, row := range last {
			if row["started_at"] == nil || row["ended_at"] == nil || row["result"] != want.result {
				continue
			}
			if want.rating == 0 {
				return row["rating"] == nil
			}
			return row["rating"] == float64(want.rating) && row["rating_reason"] != nil
		}
		return false
	}) {
		r.fail("%s's retro row did not show its start and its end %s%s in Dispatch's step rows within %s; the rows: %v", issue, want.result,
			map[bool]string{true: fmt.Sprintf(" with the plan rating %d", want.rating)}[want.rating != 0], retroWait, last)
	}
}

func (r *retroLive) requireRetroStarted(issue string, from int) {
	r.t.Helper()
	var rows []map[string]any
	if !testwait.Holds(retroWait, retroPoll, func() bool {
		if rows = r.retroRows(issue); len(rows) <= from {
			return false
		}
		return rows[from]["started_at"] != nil && rows[from]["ended_at"] == nil
	}) {
		r.fail("%s's retro row did not show its start and no end in Dispatch's step rows within %s; the rows: %v", issue, retroWait, rows)
	}
}

func (r *retroLive) completesRetro(issue string, agent *retroAgent, mark taskMark, rating int) {
	r.t.Helper()
	before := len(r.retroRows(issue))
	status, body := agent.complete(api.HandoffCompleteRequest{Summary: "retro written", PlanRating: new(rating), PlanReason: new("The plan fit the work.")})
	if status != http.StatusOK {
		r.fail("the retro's completion with the plan rating %d was answered %d %s, want 200", rating, status, strings.TrimSpace(body))
	}
	agent.endTurn()
	r.awaitRetroRow(issue, max(before-1, 0), retroRowWant{result: "passed", rating: rating})
	r.requireOneRetroTask(issue, mark)
	r.note("read back: the retro's completion by %s was answered 200; Dispatch's retro row of %s shows its start and its end passed, rated %d; it was given the one retro task", agent.token, issue, rating)
}

func (r *retroLive) lifecycleEpoch(root string) int64 {
	r.t.Helper()
	var epoch int64
	if err := r.st.Pool().QueryRow(context.Background(), "select epoch from tree_lifecycles where tree = $1", root).Scan(&epoch); err != nil {
		r.fail("read the lifecycle of %s: %v", root, err)
	}
	return epoch
}

func (r *retroLive) treeCleanup(root string) (bool, int64) {
	r.t.Helper()
	var started bool
	var epoch int64
	if err := r.st.Pool().QueryRow(context.Background(), "select cleanup_started, epoch from tree_lifecycles where tree = $1", root).Scan(&started, &epoch); err != nil {
		r.fail("read the lifecycle of %s: %v", root, err)
	}
	return started, epoch
}

func (r *retroLive) retrosEndedRows(root string) int {
	r.t.Helper()
	var n int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'linger_close'
		and payload->>'retrosEnded' is not null`, root).Scan(&n); err != nil {
		r.fail("read the linger_close rows of %s: %v", root, err)
	}
	return n
}

func (r *retroLive) passHourAfterRetros(root string) {
	r.t.Helper()
	ctx := context.Background()
	if _, err := r.st.Pool().Exec(ctx, `update run_retros set ended_at = ended_at - interval '61 minutes' where tree = $1 and ended_at is not null`, root); err != nil {
		r.fail("move the retro ends of %s's tree back an hour: %v", root, err)
	}
	if _, err := r.st.Pool().Exec(ctx, `update outbox set next_at = now(), payload = jsonb_set(payload, '{retrosEnded}',
		to_jsonb(to_char(((payload->>'retrosEnded')::timestamptz - interval '61 minutes') at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')))
		where issue = $1 and kind = 'linger_close' and payload->>'retrosEnded' is not null`, root); err != nil {
		r.fail("bring the linger_close rows of %s due: %v", root, err)
	}
}

func (r *retroLive) queuedRetroStarts(issue string) int {
	r.t.Helper()
	var n int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'phase' = 'retro'`, issue).Scan(&n); err != nil {
		r.fail("read the queued retro starts of %s: %v", issue, err)
	}
	return n
}
