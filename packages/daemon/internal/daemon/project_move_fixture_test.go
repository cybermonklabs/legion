package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// moveBound is the bound of every release of the move test that runs to its end: long enough for
// the role that pushes to commit, push and answer, and short enough that the pods that wait for it
// cost the run little.
const moveBound = 20 * time.Second

const moveOlderImage = "ghcr.io/example/worker@sha256:" + "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

// moveRefusal is what a shim older than the read answers it: it forwards the frame to Oh My Pi,
// which knows no such command.
const moveRefusal = "Unknown command: read-unpushed"

type projectMove struct {
	rig    *idleWakeRig
	legion string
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
	//     whose claim stands queued;
	//   - old: a pod an older daemon made, below the floor, running another image, in an open
	//     update round, whose shim refuses the read;
	//   - unstarted: a pod in which no role process ever started, its claim's first launch in
	//     flight at the first release;
	//   - restarting: a pod whose role is starting again, its claim's launch on its session in
	//     flight at the first release. From the boot after that release its claim and the
	//     unstarted pod's each run as the clean pod's implementer does.
	push, answer, silent, clean, turn, stopped, old, unstarted, restarting idleRigIssue
	// retries answers each operator's retry the setup leaves in flight, by its issue's name, once
	// the daemon has answered that command (retryInFlight).
	retries map[string]chan idleRigCommand
}

func newProjectMove(t *testing.T) *projectMove {
	t.Helper()
	implementer := []claim.Role{claim.RoleImplementer}
	rig := newIdleRigWith(t, idleRigOptions{
		Clock: supervise.RealClock{}, workspaces: true, secondCluster: true,
		// The pod update round over the older daemon's pod opens at a sweep, and a phase entry
		// raised with no fact is converged at another; each is a minute apart in production.
		orphanSweep: 2 * time.Second, entrySweep: 2 * time.Second,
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
		idleRigSeed{name: "old", roles: implementer, plan: &idleRigPlan{TakeTurn: true, RefuseRead: moveRefusal, AnswerRelease: true}},
		idleRigSeed{name: "unstarted", roles: implementer, heldBack: true},
		idleRigSeed{name: "restarting", roles: implementer},
	)
	m := &projectMove{rig: rig, legion: buildLegion(t),
		push: rig.issue("push"), answer: rig.issue("answer"), silent: rig.issue("silent"), clean: rig.issue("clean"),
		turn: rig.issue("turn"), stopped: rig.issue("stopped"), old: rig.issue("old"),
		unstarted: rig.issue("unstarted"), restarting: rig.issue("restarting"), retries: map[string]chan idleRigCommand{}}
	rig.launchAll()
	m.awaitController(t)

	m.leaveWork(t, "first")
	// A round opens over a pod one of its claims records a process in. Only drift that breaks a
	// pod opens a round: the older daemon's contract below the floor.
	if !rig.kube.madeByAnOlderDaemon(m.old.pod, moveOlderImage) {
		t.Fatalf("the pod of %s is not in the first cluster to stand for an older daemon's", m.old.key)
	}
	idleRigEventually(t, "the update round open over the older daemon's pod", func() bool {
		return rig.claimsByToken()[rig.token(m.old)].UpdateRound != ""
	})
	m.operator(t, "stop", m.stopped, m.stopped.role)
	idleRigEventually(t, "the stopped claim queued with no process", func() bool {
		c := rig.claimsByToken()[rig.token(m.stopped)]
		return c.State == string(api.ClaimQueued) && c.Locator == nil
	})
	// The role that is starting again ran, an operator stopped it, and the launchers of its pod
	// stopped, as when the pod's one container ends and has not started again. The operator's
	// retry of it then waits for a launcher, as the boot's start of the pod the rig holds back does.
	m.operator(t, "stop", m.restarting, m.restarting.role)
	idleRigEventually(t, "the operator's stop of the role that starts again stored", func() bool {
		c := rig.claimsByToken()[rig.token(m.restarting)]
		return c.State == string(api.ClaimQueued) && c.Locator == nil
	})
	rig.stopLaunchers(rig.kube, m.restarting)
	// The wakes the setup owes run before the retry below, which stays the setup's last act: an
	// operator's request is no wake the pacing holds, so it leaves nothing for the pacing to owe.
	m.awaitSettled(t)
	m.retryInFlight(t, m.restarting)
	// The boot started the claim of the pod the rig holds back, whose launch is in flight in a pod
	// with no launcher to start a role process through.
	m.awaitLaunchInFlight(t, m.unstarted)
	return m
}

// retryInFlight has the operator start issue's one queued claim again with `legion claims retry`,
// and waits until the claim's launch is in flight (awaitLaunchInFlight). The daemon answers a retry
// once its launch has ended, so the command runs on a goroutine of its own and is read after the
// release that stops the claim (checkCutShort). A launch waits the boot timeout for its launcher
// and is then charged a failure (sandbox's awaitRoleLauncher), so this retry is the last act of the
// setup, and the first release comes well inside that wait.
func (m *projectMove) retryInFlight(t *testing.T, issue idleRigIssue) {
	t.Helper()
	r := m.rig
	token := r.token(issue)
	args := append([]string{"claims", "retry", "--claim", string(token), "--wait", testwait.Remaining(t).Round(time.Second).String()}, r.operatorFlags()...)
	answered := make(chan idleRigCommand, 1)
	m.retries[issue.name] = answered
	go func() { answered <- legionRun(m.legion, args...) }()
	m.awaitLaunchInFlight(t, issue)
}

// awaitLaunchInFlight waits until issue's pod stands in the first cluster with its claim starting:
// its launch in flight, in a pod with no launcher to start a role process through.
func (m *projectMove) awaitLaunchInFlight(t *testing.T, issue idleRigIssue) {
	t.Helper()
	r := m.rig
	token := r.token(issue)
	idleRigEventually(t, "the pod of "+issue.name+" standing with its claim's launch in flight", func() bool {
		return r.kube.pod(issue.pod) && r.claimsByToken()[token].State == string(api.ClaimStarting)
	})
}

// moveConfiguration is the daemon's configuration in both move tests: it launches the project's
// controller itself, so the controller's pod moves with the issues' pods; its wakes are paced one a
// second, so the starts of a boot wait their turn where the state shows them (wakesWaiting); and
// it releases no idle pod, since a pod the idle rule took would be no case of the move.
func moveConfiguration(cfg *config.Config) {
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst = 60, 1
}

func (m *projectMove) leaveWork(t *testing.T, move string) {
	t.Helper()
	work := m.rig.work
	work.work(t, m.push.pod, []string{"push-one-" + move + ".txt", "push-two-" + move + ".txt"}, "push-change-"+move+".txt")
	work.work(t, m.answer.pod, []string{"answer-" + move + ".txt"}, "")
	work.work(t, m.silent.pod, []string{"silent-" + move + ".txt"}, "")
	work.leaveLocalTag(t, m.silent.pod, "silent-"+move, "legion/"+m.silent.key+"@origin")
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
	idleRigEventually(t, "the daemon's controller running, registered and ready", func() bool {
		c, ok := r.claimsByToken()[m.controllerToken()]
		return ok && idleRigWorking(c) && r.agents.role(idleRigControllerPod, string(claim.RoleController)).Registered > 0
	})
}

// awaitSettled waits until every wake the setup owes has run: the daemon's wake pacing holds none
// (api.State.WakesWaiting), the outbox holds no supervise row of an issue of the move, and no claim
// holds a pending delivery but the one in its turn at the bound (turn), which holds it on purpose.
// The pacing lets one wake out a second (moveConfiguration), so a task owed at the end of the setup
// can still reach its role after newProjectMove returns, and the role's turn then moves its claim
// from ready to idle. A subtest's snapshot of the claims taken before that turn (dryRun's, which
// asserts that the dry run moved no claim) would read the turn as the dry run's.
//
// The boot's start of the pod the rig holds back (unstarted) is in flight on purpose as well: its
// launch waits in its wake for a launcher the pod never starts (awaitLaunchInFlight), so its wake,
// its start and any task that start gave it are left out of what settles here.
func (m *projectMove) awaitSettled(t *testing.T) {
	t.Helper()
	r := m.rig
	turn, unstarted := r.token(m.turn), r.token(m.unstarted)
	idleRigEventually(t, "the setup's wakes all run: none waiting, no start queued, and no delivery held but the turn's and the held-back pod's", func() bool {
		for _, waiting := range r.api.state().WakesWaiting {
			if waiting.Claim != unstarted {
				return false
			}
		}
		for _, issue := range m.issues() {
			if issue.key != m.unstarted.key && len(r.outboxRowsOf(issue.key, record.OutboxKindSupervise)) != 0 {
				return false
			}
		}
		for token, c := range r.claimsByToken() {
			if token != turn && token != unstarted && c.Pending != nil {
				return false
			}
		}
		return true
	})
}

func (m *projectMove) issues() []idleRigIssue {
	return []idleRigIssue{m.push, m.answer, m.silent, m.clean, m.turn, m.stopped, m.old, m.unstarted, m.restarting}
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

// moveClaim is a claim as a step of the move reads it: the operator's view's word for its state,
// and beside it the project release's mark the store holds (claims.release_stopped), which that
// view does not serve.
type moveClaim struct {
	issue, state, session, pod, pending, pendingTask string
	releaseStopped                                   bool
	launchFailures, deaths                           int
	registered, prompts                              int
	registeredAt                                     time.Time
}

func (m *projectMove) claimsNow() map[claim.Token]moveClaim {
	r := m.rig
	now := map[claim.Token]moveClaim{}
	marked := map[claim.Token]bool{}
	rows, err := r.pool.Query(context.Background(), `select token, release_stopped from claims where project = $1`, r.project)
	if err != nil {
		r.t.Fatalf("read the release marks of the claims: %v", err)
	}
	for rows.Next() {
		var token string
		var stopped bool
		if err := rows.Scan(&token, &stopped); err != nil {
			rows.Close()
			r.t.Fatalf("read the release mark of a claim: %v", err)
		}
		marked[claim.Token(token)] = stopped
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the release marks of the claims: %v", err)
	}
	for token, c := range r.claimsByToken() {
		role := r.agents.role(agentKey(c), string(c.Role))
		pending, pendingTask := "", ""
		if c.Pending != nil {
			pending, pendingTask = c.Pending.ID, c.Pending.Task
		}
		now[token] = moveClaim{issue: c.Issue, state: c.State, releaseStopped: marked[token], session: c.Session, pod: podOf(c.Locator),
			pending: pending, pendingTask: pendingTask, launchFailures: c.Budgets.LaunchFailures, deaths: c.Budgets.Deaths,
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

func (m *projectMove) runningRoles(issue idleRigIssue) []claim.Role {
	claims := m.rig.claimsByToken()
	var running []claim.Role
	for _, role := range issue.roles {
		if c := claims[m.rig.roleToken(issue, role)]; idleRigWorking(c) {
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
		rd.running[issue.key] = m.runningRoles(issue)
	}
	for token, c := range rd.before {
		if idleRigRunningWord(c.state) || moveStarting(c.state) {
			rd.stopped = append(rd.stopped, token)
		}
	}
	slices.Sort(rd.stopped)
	return rd
}

// moveStarting is whether a claim's word is the one the operator's view serves for a role
// process coming up: launching, its shim connected, or registered and not yet ready. With the
// word of a live role process (idleRigRunningWord) these are the claims a release stops, "those
// whose role process runs or starts at the release".
func moveStarting(state string) bool { return state == string(api.ClaimStarting) }

func (m *projectMove) release(t *testing.T, name string, during func(rd *moveRelease)) *moveRelease {
	t.Helper()
	r := m.rig
	rd := m.beginRelease(t, name)
	done := m.runRelease(moveBound)
	if during != nil {
		m.awaitLine(t, m.clean.pod, api.ReleaseDeletedClean)
		during(rd)
	}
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

type moveCommand struct {
	command idleRigCommand
	release api.ProjectReleaseResponse
}

// runRelease starts `legion project release --bound <bound> --json` on a goroutine of its own,
// since the command waits for the release to finish while the test acts on it, and answers what it
// printed once it ends. It fails nothing itself.
func (m *projectMove) runRelease(bound time.Duration) <-chan moveCommand {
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
	idleRigEventually(t, "the running release's line of "+name+" reading "+string(outcome), func() bool {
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
