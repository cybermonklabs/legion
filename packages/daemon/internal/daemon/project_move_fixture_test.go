package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// moveBound is the release's logical deadline. The fixture advances its bound
// clock only after the responding pods have settled and the other asks reached their roles.
const moveBound = 20 * time.Second
const movePoll = 40 * time.Millisecond

const moveOlderImage = "ghcr.io/example/worker@sha256:" + "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

// moveOtherAccount is the Kubernetes service account the operator's pod runs on: another than the
// one the rig's daemon names, so a pod update round opens over that pod while it runs the
// daemon's own image (onAnotherAccount), the account being drift that breaks the pod.
const moveOtherAccount = "legion-worker-before"

// moveRefusal is what a shim older than the read answers it: it forwards the frame to Oh My Pi,
// which knows no such command.
const moveRefusal = "Unknown command: read-unpushed"

type projectMove struct {
	rig           *idleWakeRig
	legion        string
	boundClock    *clocktest.Fake
	deliveryReady *atomic.Pointer[claim.Token]
	// The issues, one pod each:
	//   - push: unpushed commits and a working-copy change, whose role pushes them and answers;
	//   - answer: an unpushed commit, whose role answers with no push;
	//   - silent: an unpushed commit, whose role does not answer, and whose phase entry is raised
	//     during the first release, so its claim stands behind its entry at the boot;
	//   - clean: only a working-copy commit with no change, holding the tree's architect, a role
	//     of an earlier phase (the planner) and its phase's owner level with its entry; during
	//     the first release a notice arrives for its architect, which is the delivery, and a
	//     role message for its implementer;
	//   - turn: a role in a turn at the bound;
	//   - stopped: a pod in which no role process runs, since an operator stopped its one role,
	//     whose claim retired;
	//   - held: a claim an operator suspended in an open update round, with an unpushed commit
	//     on the pod's disk;
	//   - old: a pod an older daemon made, below the floor, running another image, in an open
	//     update round, whose shim refuses the read;
	//   - unstarted: a pod in which no role process ever started, its claim's first launch in
	//     flight at the first release;
	//   - restarting: a pod whose role is starting again, its claim's launch on its session in
	//     flight at the first release. From the boot after that release its claim and the
	//     unstarted pod's each run as the clean pod's implementer does.
	push, answer, silent, clean, turn, stopped, held, old, unstarted, restarting idleRigIssue
	// recovered is the release of the operator's recovery, which the next step's restart ends.
	recovered *moveRelease
	// resumes answers each operator's resume the setup leaves in flight, by its issue's name, once
	// the daemon has answered that command (resumeInFlight).
	resumes map[string]chan idleRigCommand
}

type moveWakeClock struct {
	supervise.RealClock
	heldAt   time.Time
	released <-chan struct{}
}

func (c moveWakeClock) Now() time.Time {
	select {
	case <-c.released:
		return c.RealClock.Now()
	default:
		return c.heldAt
	}
}

func (c moveWakeClock) At(at time.Time, f func()) supervise.Cancel {
	return c.RealClock.At(at, func() {
		<-c.released
		f()
	})
}

func newProjectMove(t *testing.T) *projectMove {
	t.Helper()
	setupBegan := time.Now()
	implementer := []claim.Role{claim.RoleImplementer}
	boundClock := clocktest.New(time.Now())
	var deliveryReady atomic.Pointer[claim.Token]
	rig := newIdleRigWith(t, idleRigOptions{
		holdAPIPort: true, Clock: supervise.RealClock{}, workspaces: true, secondCluster: true,
		podLoadSettle: idleRigFastPodLoadSettle, noWakeJitter: true, outboxSweep: movePoll,
		projectSecretsOnWrite: true, seededLaunchersOnly: true,
		unpacedKubeRequests: true,
		releaseTiming: projectReleaseTiming{
			boundClock: boundClock,
			poll:       movePoll,
			deliveryNow: func(token claim.Token) time.Time {
				at := time.Now()
				if ready := deliveryReady.Load(); ready != nil && *ready == token {
					return at.Add(config.ClaimFirstTurnBound + roleTakenMargin)
				}
				return at
			},
		},
		// The pod update round over the older daemon's pod opens at a sweep, and a phase entry
		// raised with no fact is converged at another; each is a minute apart in production.
		orphanSweep: 250 * time.Millisecond, entrySweep: 250 * time.Millisecond,
		configure: func(cfg *config.Config) {
			moveConfiguration(cfg)
			// A round past its bound replaces its pod at the next sweep, whatever its roles
			// answered, and the rig's configuration leaves pod_update_grace_minutes at zero, so
			// a round's bound has come as it opens. The rounds of the move stay open until a
			// release ends them, as they do under that key's default.
			cfg.PodUpdateGrace = 30 * time.Minute
		},
	},
		idleRigSeed{name: "push", roles: implementer, plan: &idleRigPlan{TakeTurn: true, AnswerRelease: true, PushOnRelease: true}},
		idleRigSeed{name: "answer", roles: implementer, plan: &idleRigPlan{TakeTurn: true, AnswerRelease: true}},
		idleRigSeed{name: "silent", roles: implementer},
		idleRigSeed{name: "clean", roles: []claim.Role{claim.RoleImplementer, claim.RoleArchitect, claim.RolePlanner}},
		idleRigSeed{name: "turn", roles: implementer, plan: &idleRigPlan{StayInTurn: true}},
		idleRigSeed{name: "stopped", roles: implementer},
		idleRigSeed{name: "held", roles: implementer, plan: &idleRigPlan{TakeTurn: true, AnswerRelease: true, PushOnRelease: true}},
		idleRigSeed{name: "old", roles: implementer, plan: &idleRigPlan{TakeTurn: true, RefuseRead: moveRefusal, AnswerRelease: true}},
		idleRigSeed{name: "unstarted", roles: implementer, heldBack: true},
		idleRigSeed{name: "restarting", roles: implementer},
	)
	t.Logf("initial fixture and boot: %s", time.Since(setupBegan))
	m := &projectMove{rig: rig, legion: buildLegion(t), boundClock: boundClock, deliveryReady: &deliveryReady,
		push: rig.issue("push"), answer: rig.issue("answer"), silent: rig.issue("silent"), clean: rig.issue("clean"),
		turn: rig.issue("turn"), stopped: rig.issue("stopped"), held: rig.issue("held"), old: rig.issue("old"),
		unstarted: rig.issue("unstarted"), restarting: rig.issue("restarting"), resumes: map[string]chan idleRigCommand{}}
	rig.launchIssues(slices.DeleteFunc(m.issues(), func(issue idleRigIssue) bool {
		return issue.heldBack != nil
	})...)
	m.awaitController(t)
	t.Logf("initial role readiness: %s", time.Since(setupBegan))

	m.leaveWork(t, "first")
	if err := rig.work.work(t.Context(), m.held.pod, []string{"held-unpushed.txt"}, ""); err != nil {
		t.Fatal(err)
	}
	// A round opens over a pod one of its claims records a process in, so the operator's pod
	// drifts while its role still runs, and the operator's suspension then holds a claim in its
	// round. Only drift that breaks a pod opens a round: the older daemon's
	// contract below the floor, and the operator's pod's account.
	if !rig.kube.madeByAnOlderDaemon(m.old.pod, moveOlderImage) {
		t.Fatalf("the pod of %s is not in the first cluster to stand for an older daemon's", m.old.key)
	}
	if !rig.kube.onAnotherAccount(m.held.pod, moveOtherAccount) {
		t.Fatalf("the pod of %s is not in the first cluster to stand for one on another service account", m.held.key)
	}
	moveEventually(t, "the update rounds open over the older daemon's pod and over the operator's pod", func() bool {
		claims := rig.claimsByToken()
		return claims[rig.token(m.old)].UpdateRound != "" && claims[rig.token(m.held)].UpdateRound != ""
	})
	m.operator(t, "stop", m.stopped, m.stopped.role)
	m.operator(t, "suspend", m.held, m.held.role)
	moveEventually(t, "the stopped claim retired, the operator's suspension stored in its update round and the update round open over the older daemon's pod", func() bool {
		claims := rig.claimsByToken()
		return claims[rig.token(m.stopped)].State == string(supervise.StateRetired) &&
			claims[rig.token(m.held)].State == string(supervise.StateSuspended) && claims[rig.token(m.held)].UpdateRound != "" &&
			claims[rig.token(m.old)].UpdateRound != ""
	})
	// The role that is starting again ran, an operator suspended it, and the launchers of its pod
	// stopped, as when the pod's one container ends and has not started again. The operator's
	// resume of it then waits for a launcher, as the resume of the pod the rig holds back does.
	m.operator(t, "suspend", m.restarting, m.restarting.role)
	moveEventually(t, "the operator's suspension of the role that starts again stored", func() bool {
		c := rig.claimsByToken()[rig.token(m.restarting)]
		return c.State == string(supervise.StateSuspended) && c.SuspendedBy == string(supervise.SuspendedByOperator)
	})
	rig.stopLaunchers(rig.kube, m.restarting)
	// The wakes the setup owes run before the resumes below, which stay the setup's last acts: an
	// operator's request is no wake the pacing holds, so they leave nothing for it to owe.
	m.awaitSettled(t)
	m.resumeInFlight(t, m.restarting)
	m.resumeInFlight(t, m.unstarted)
	return m
}

// resumeInFlight has the operator resume issue's one claim with `legion claims resume`, and waits
// until issue's pod stands in the first cluster with the claim launching: its launch in flight,
// in a pod with no launcher to start a role process through. The daemon answers a resume once its
// launch has ended, so the command runs on a goroutine of its own and is read after the release
// that stops the claim (checkCutShort). A launch waits the boot timeout for its launcher and is
// then charged a failure (sandbox's awaitRoleLauncher), so these resumes are the last acts of the
// setup, and the first release comes well inside that wait.
func (m *projectMove) resumeInFlight(t *testing.T, issue idleRigIssue) {
	t.Helper()
	r := m.rig
	token := r.token(issue)
	args := append([]string{"claims", "resume", "--claim", string(token), "--wait", testwait.Remaining(t).Round(time.Second).String()}, r.operatorFlags()...)
	answered := make(chan idleRigCommand, 1)
	m.resumes[issue.name] = answered
	go func() { answered <- legionRun(m.legion, args...) }()
	moveEventually(t, "the pod of "+issue.name+" standing with its claim's launch in flight", func() bool {
		return r.kube.pod(issue.pod) && r.claimsByToken()[token].State == string(supervise.StateLaunching)
	})
}

// moveConfiguration is the daemon's configuration in both move tests.
func moveConfiguration(cfg *config.Config) {
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst = 1200, 1
	cfg.Runtime.Kubernetes.IdleRelease = config.IdleReleaseConfig{}
}

func (m *projectMove) leaveWork(t *testing.T, move string) {
	t.Helper()
	work := m.rig.work
	var pushErr, answerErr error
	func() {
		var edits sync.WaitGroup
		defer edits.Wait()
		edits.Go(func() {
			pushErr = work.work(t.Context(), m.push.pod, []string{"push-one-" + move + ".txt", "push-two-" + move + ".txt"}, "push-change-"+move+".txt")
		})
		edits.Go(func() {
			answerErr = work.work(t.Context(), m.answer.pod, []string{"answer-" + move + ".txt"}, "")
		})
		if err := work.work(t.Context(), m.silent.pod, []string{"silent-" + move + ".txt"}, ""); err != nil {
			t.Fatal(err)
		}
		work.leaveLocalTag(t, m.silent.pod, "silent-"+move, "legion/"+m.silent.key+"@origin")
	}()
	if err := errors.Join(pushErr, answerErr); err != nil {
		t.Fatal(err)
	}
}

func (m *projectMove) operator(t *testing.T, act string, issue idleRigIssue, role claim.Role) {
	t.Helper()
	token := m.rig.roleToken(issue, role)
	if status, body := m.rig.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/"+act, nil, true); status/100 != 2 {
		t.Fatalf("%s %s = %d; body %s", act, token, status, body)
	}
}

func (m *projectMove) controllerToken() claim.Token { return claim.ControllerToken(m.rig.project) }

// resumeTask is the resume task the daemon sends the worker of issue's phase, as the record holds
// the issue now: workflow.Engine.ResumeTask, the one place every resume is composed, on the
// daemon's own engine configuration (engineConfig), read in a transaction that writes nothing.
func (m *projectMove) resumeTask(t *testing.T, issue string) string {
	t.Helper()
	ctx := t.Context()
	tx, err := m.rig.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the read of the resume task of %s: %v", issue, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	records := record.NewStore()
	stored, err := records.Issue(ctx, tx, issue)
	if err != nil || stored == nil {
		t.Fatalf("read the record of %s: %+v, %v", issue, stored, err)
	}
	engine := workflow.New(records, engineConfig(m.rig.cfg, "", nil), quietLogger(), workflowtest.Core)
	s, err := engine.PromotedScope(ctx, tx, *stored, stored.RunWorkerAt(nil, "", stored.Phase))
	if err != nil {
		t.Fatalf("read the scope of %s for its resume task: %v", issue, err)
	}
	task, err := engine.ResumeTask(ctx, tx, s)
	if err != nil {
		t.Fatalf("compose the resume task of %s: %v", issue, err)
	}
	return task
}

func (m *projectMove) awaitController(t *testing.T) {
	t.Helper()
	r := m.rig
	moveEventually(t, "the daemon's controller running, registered and ready", func() bool {
		c, ok := r.claimsByToken()[m.controllerToken()]
		return ok && idleRigWorking(c.State) && r.agents.role(idleRigControllerPod, string(claim.RoleController)).Registered > 0
	})
}

// awaitSettled waits until every wake the setup owes has run: the daemon's wake pacing holds none
// (api.State.WakesWaiting), the outbox holds no supervise row of an issue of the move, and no claim
// holds a pending delivery but the one in its turn at the bound (turn), which holds it on purpose.
func (m *projectMove) awaitSettled(t *testing.T) {
	t.Helper()
	r := m.rig
	turn := r.token(m.turn)
	moveEventually(t, "the setup's wakes all run: none waiting, no start queued, and no delivery held but the turn's", func() bool {
		if !m.startsSettled(t) {
			return false
		}
		for token, c := range r.claimsByToken() {
			if token != turn && c.Pending != nil {
				return false
			}
		}
		return true
	})
}

func moveEventually(t *testing.T, what string, condition func() bool) {
	t.Helper()
	idleRigWaiting(t, what, movePoll, condition)
}

func (m *projectMove) startsSettled(t *testing.T) bool {
	t.Helper()
	if len(m.rig.api.state().WakesWaiting) != 0 {
		return false
	}
	keys := make([]string, 0, len(m.issues()))
	for _, issue := range m.issues() {
		keys = append(keys, issue.key)
	}
	var pending bool
	if err := m.rig.pool.QueryRow(t.Context(), `select exists (
		select 1 from outbox where kind = $1 and issue = any($2::text[])
	)`, string(record.OutboxKindSupervise), keys).Scan(&pending); err != nil {
		t.Fatalf("read the move's queued lifecycle rows: %v", err)
	}
	return !pending
}

func (m *projectMove) issues() []idleRigIssue {
	return []idleRigIssue{m.push, m.answer, m.silent, m.clean, m.turn, m.stopped, m.held, m.old, m.unstarted, m.restarting}
}

func (m *projectMove) askCounts() map[string]int {
	counts := map[string]int{}
	for _, issue := range m.issues() {
		for _, role := range issue.roles {
			counts[idleRigKey(issue.key, string(role))] = len(m.rig.releaseAsks(issue.key, role))
		}
	}
	counts[idleRigControllerPod] = len(m.rig.releaseAsks(idleRigControllerPod, claim.RoleController))
	return counts
}

type moveClaim struct {
	issue, state, suspendedBy, session, pod, pending, pendingTask string
	generation                                                    uint64
	launchFailures, deaths                                        int
	registered, prompts                                           int
	registeredAt                                                  time.Time
}

func (m *projectMove) claimsNow() map[claim.Token]moveClaim {
	r := m.rig
	now := map[claim.Token]moveClaim{}
	for token, c := range r.claimsByToken() {
		role := r.agents.role(agentKey(c), string(c.Role))
		pending, pendingTask := "", ""
		if c.Pending != nil {
			pending, pendingTask = c.Pending.ID, c.Pending.Task
		}
		now[token] = moveClaim{issue: c.Issue, state: c.State, suspendedBy: c.SuspendedBy, session: c.Session, pod: podOf(c.Locator),
			pending: pending, pendingTask: pendingTask, generation: c.Generation, launchFailures: c.Budgets.LaunchFailures, deaths: c.Budgets.Deaths,
			registered: role.Registered, prompts: len(role.Prompts), registeredAt: role.RegisteredAt}
	}
	return now
}

func agentKey(c api.OperatorClaim) string {
	if c.Issue == "" {
		return idleRigControllerPod
	}
	return c.Issue
}

func askedRoles(line api.ReleasedSandbox) []claim.Role {
	roles := make([]claim.Role, len(line.Asked))
	for i, asked := range line.Asked {
		roles[i] = asked.Role
	}
	return roles
}

func sameRoles(got, want []claim.Role) bool {
	got, want = slices.Clone(got), slices.Clone(want)
	slices.Sort(got)
	slices.Sort(want)
	return slices.Equal(got, want)
}

func (m *projectMove) runningRoles(issue idleRigIssue, claims map[claim.Token]moveClaim) []claim.Role {
	var running []claim.Role
	for _, role := range issue.roles {
		if c := claims[m.rig.roleToken(issue, role)]; idleRigWorking(c.state) {
			running = append(running, role)
		}
	}
	return running
}

// Raise the entry on the stored step run: admission reads its entry there, not from the
// phase projection. Keep the claim's given entry unchanged.
func (m *projectMove) raiseEntry(t *testing.T, issue idleRigIssue) string {
	t.Helper()
	r := m.rig
	ctx := context.Background()
	task := "Implement " + issue.key + " again: the reviewer asked for a change after the release began."
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		runs, err := r.records.EntryRuns(ctx, tx, []string{issue.key})
		if err != nil {
			return err
		}
		held, _ := record.RoleEntryRun(runs, issue.key, issue.role)
		_, err = recordtest.SeedEntry(ctx, tx, r.records, issue.key, issue.role,
			record.RunEntry{Entry: held.Entry.Entry + 1, Task: task}, time.Now().UTC())
		return err
	}); err != nil {
		t.Fatalf("raise the entry of %s's %s: %v", issue.key, issue.role, err)
	}
	return task
}

type moveRelease struct {
	name    string
	command idleRigCommand
	release api.ProjectReleaseResponse
	before  map[claim.Token]moveClaim
	running map[string][]claim.Role
	// stopped is the claims the release stops: every claim running or starting at its start.
	stopped    []claim.Token
	asksBefore map[string]int
	asksAfter  map[string]int
	created    int
	starts     *startWatcher
	restarted  time.Time
	// entryTask is the work of the entry raised during the release, "" when none was.
	entryTask string
	// heldThrough is the newest start row written before the daemon stopped for its restart: a
	// start above it is one the boot wrote.
	heldThrough int64
}

// beginRelease reads what a release is checked against before it starts, once every role whose
// report the release reads has reported since its last turn (awaitReportsSinceLastTurn): what it
// reads is then what the release finds, and the clean pod is asked nothing. The wait passes over
// the pod in a turn, whose plan keeps it there. Every release runRelease runs begins here.
func (m *projectMove) beginRelease(t *testing.T, name string) *moveRelease {
	t.Helper()
	r := m.rig
	r.awaitReportsSinceLastTurn()
	rd := &moveRelease{name: name, before: m.claimsNow(), running: map[string][]claim.Role{}, asksBefore: m.askCounts(),
		created: len(r.aimed().createdNames()), starts: r.watchStarts()}
	for _, issue := range m.issues() {
		rd.running[issue.key] = m.runningRoles(issue, rd.before)
	}
	for token, c := range rd.before {
		if idleRigWorking(c.state) || moveStarting(c.state) {
			rd.stopped = append(rd.stopped, token)
		}
	}
	slices.Sort(rd.stopped)
	return rd
}

// moveStarting is whether a claim's state is one a role process coming up is behind: launching,
// its shim connected, or registered and not yet ready. With the states a live role process is
// behind (idleRigWorking) these are the states of the claims a release stops, "those whose role
// process runs or starts at the release".
func moveStarting(state string) bool {
	switch supervise.ClaimState(state) {
	case supervise.StateLaunching, supervise.StateShimConnected, supervise.StateRegistered:
		return true
	}
	return false
}

func (m *projectMove) release(t *testing.T, name string, atBound []idleRigIssue, during func(rd *moveRelease)) *moveRelease {
	t.Helper()
	r := m.rig
	rd := m.beginRelease(t, name)
	previous, _ := r.releaseNow()
	done := m.runRelease(moveBound)
	if during != nil {
		m.awaitLine(t, m.clean.pod, api.ReleaseDeletedClean)
		during(rd)
	}
	m.advanceReleaseToBound(t, name, previous.ID, atBound)
	ran := testwait.Receive(t, "the end of the "+name+" run of legion project release", done)
	rd.command, rd.release = ran.command, ran.release
	t.Logf("the %s release exited %d; stdout %s; stderr %q", name, rd.command.code, rd.command.stdout, rd.command.stderr)
	rd.asksAfter = m.askCounts()
	if got := len(r.aimed().createdNames()); got != rd.created {
		t.Errorf("the cluster's Sandboxes were made %d times by the end of the %s release, want the %d before it: the released daemon made a pod",
			got, name, rd.created)
	}
	return rd
}

// Advance after the daemon marks the asks delivered, the stand-ins record
// receipt, and only the nonresponders' timers remain armed.
func (m *projectMove) advanceReleaseToBound(t *testing.T, name string, previous int64, atBound []idleRigIssue) {
	t.Helper()
	waiting := make(map[string]idleRigIssue, len(atBound))
	for _, issue := range atBound {
		waiting[issue.pod] = issue
	}
	var bound time.Time
	moveEventually(t, "the "+name+" release waiting only for its bound", func() bool {
		running, ok := m.rig.releaseNow()
		if !ok || running.ID == previous {
			return false
		}
		if got := running.BoundAt.Sub(running.StartedAt); got != moveBound {
			t.Fatalf("release %d records a bound of %s; want %s", running.ID, got, moveBound)
		}
		if running.FinishedAt != nil {
			t.Fatalf("release %d finished before its bound clock advanced", running.ID)
		}
		round := projectReleaseRound(running.ID)
		seen := 0
		for _, line := range running.Result.Sandboxes {
			if line.Kind != runtime.ProjectSandboxIssue {
				continue
			}
			if issue, held := waiting[line.Name]; held {
				received := slices.ContainsFunc(m.rig.agents.messages(issue.key, string(issue.role)), func(message idleRigMessage) bool {
					match := idleRigReleaseAsk.FindStringSubmatch(message.Text)
					return len(match) > 1 && match[1] == round
				})
				if !received || line.Outcome != api.ReleaseWaiting || m.rig.logged(askPublishedLine, map[string]string{
					"round": round, "claim": string(m.rig.token(issue)),
				}) != 1 {
					return false
				}
				seen++
			} else if line.Outcome == api.ReleaseWaiting {
				return false
			}
		}
		armed := 0
		for _, when := range m.boundClock.Armed() {
			if when.Equal(running.BoundAt) {
				armed++
			}
		}
		bound = running.BoundAt
		return seen == len(waiting) && armed == len(waiting)
	})
	m.boundClock.Set(bound)
}

type moveCommand struct {
	command idleRigCommand
	release api.ProjectReleaseResponse
}

// runRelease starts `legion project release --bound <bound> --json` on a goroutine of its own,
// since the command waits for the release to finish while the test acts on it, and answers what it
// printed once it ends. It fails nothing itself.
func (m *projectMove) runRelease(bound time.Duration) <-chan moveCommand {
	if now := time.Now(); now.After(m.boundClock.Now()) {
		m.boundClock.Set(now)
	}
	args := m.rig.releaseArgs("--bound", bound.String())
	done := make(chan moveCommand, 1)
	go func() {
		command := legionRun(m.legion, args...)
		var release api.ProjectReleaseResponse
		_ = json.Unmarshal([]byte(command.stdout), &release)
		done <- moveCommand{command, release}
	}()
	return done
}

func (m *projectMove) awaitLine(t *testing.T, name string, outcome api.ReleaseOutcome) {
	t.Helper()
	r := m.rig
	moveEventually(t, "the running release's line of "+name+" reading "+string(outcome), func() bool {
		status, body := r.api.request(http.MethodGet, api.ProjectReleaseRoute, nil, true)
		if status != http.StatusOK {
			return false
		}
		var running api.ProjectReleaseResponse
		if json.Unmarshal(body, &running) != nil {
			return false
		}
		line, ok := releaseLineNow(running, name)
		if !ok {
			return false
		}
		return line.Outcome == outcome || outcome == api.ReleaseDeleted && line.Deleted()
	})
}

// lineJSON is a release's line as the daemon serves it, its counts written out rather than as the
// pointers a %+v prints.
func lineJSON(line api.ReleasedSandbox) string {
	encoded, err := json.Marshal(line)
	if err != nil {
		return fmt.Sprintf("%+v", line)
	}
	return string(encoded)
}
