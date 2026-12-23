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

const moveBound = 20 * time.Second

const moveOlderImage = "ghcr.io/example/worker@sha256:" + "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

const moveOtherAccount = "legion-worker-before"

const moveRefusal = "Unknown command: read-unpushed"

type projectMove struct {
	rig                                                                          *idleWakeRig
	legion                                                                       string
	push, answer, silent, clean, turn, stopped, held, old, unstarted, restarting idleRigIssue
	recovered                                                                    *moveRelease
	resumes                                                                      map[string]chan idleRigCommand
}

func newProjectMove(t *testing.T) *projectMove {
	t.Helper()
	implementer := []claim.Role{claim.RoleImplementer}
	rig := newIdleRigWith(t, idleRigOptions{
		holdAPIPort: true, Clock: supervise.RealClock{}, workspaces: true, secondCluster: true,
		orphanSweep: 2 * time.Second, entrySweep: 2 * time.Second,
		configure: func(cfg *config.Config) {
			moveConfiguration(cfg)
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
	m := &projectMove{rig: rig, legion: buildLegion(t),
		push: rig.issue("push"), answer: rig.issue("answer"), silent: rig.issue("silent"), clean: rig.issue("clean"),
		turn: rig.issue("turn"), stopped: rig.issue("stopped"), held: rig.issue("held"), old: rig.issue("old"),
		unstarted: rig.issue("unstarted"), restarting: rig.issue("restarting"), resumes: map[string]chan idleRigCommand{}}
	rig.launchAll()
	m.awaitController(t)

	m.leaveWork(t, "first")
	rig.work.work(t, m.held.pod, []string{"held-unpushed.txt"}, "")
	if !rig.kube.madeByAnOlderDaemon(m.old.pod, moveOlderImage) {
		t.Fatalf("the pod of %s is not in the first cluster to stand for an older daemon's", m.old.key)
	}
	if !rig.kube.onAnotherAccount(m.held.pod, moveOtherAccount) {
		t.Fatalf("the pod of %s is not in the first cluster to stand for one on another service account", m.held.key)
	}
	idleRigEventually(t, "the update rounds open over the older daemon's pod and over the operator's pod", func() bool {
		claims := rig.claimsByToken()
		return claims[rig.token(m.old)].UpdateRound != "" && claims[rig.token(m.held)].UpdateRound != ""
	})
	m.operator(t, "stop", m.stopped, m.stopped.role)
	m.operator(t, "suspend", m.held, m.held.role)
	idleRigEventually(t, "the stopped claim retired, the operator's suspension stored in its update round and the update round open over the older daemon's pod", func() bool {
		claims := rig.claimsByToken()
		return claims[rig.token(m.stopped)].State == string(supervise.StateRetired) &&
			claims[rig.token(m.held)].State == string(supervise.StateSuspended) && claims[rig.token(m.held)].UpdateRound != "" &&
			claims[rig.token(m.old)].UpdateRound != ""
	})
	m.operator(t, "suspend", m.restarting, m.restarting.role)
	idleRigEventually(t, "the operator's suspension of the role that starts again stored", func() bool {
		c := rig.claimsByToken()[rig.token(m.restarting)]
		return c.State == string(supervise.StateSuspended) && c.SuspendedBy == string(supervise.SuspendedByOperator)
	})
	rig.stopLaunchers(rig.kube, m.restarting)
	m.awaitSettled(t)
	m.resumeInFlight(t, m.restarting)
	m.resumeInFlight(t, m.unstarted)
	return m
}

func (m *projectMove) resumeInFlight(t *testing.T, issue idleRigIssue) {
	t.Helper()
	r := m.rig
	token := r.token(issue)
	args := append([]string{"claims", "resume", "--claim", string(token), "--wait", testwait.Remaining(t).Round(time.Second).String()}, r.operatorFlags()...)
	answered := make(chan idleRigCommand, 1)
	m.resumes[issue.name] = answered
	go func() { answered <- legionRun(m.legion, args...) }()
	idleRigEventually(t, "the pod of "+issue.name+" standing with its claim's launch in flight", func() bool {
		return r.kube.pod(issue.pod) && r.claimsByToken()[token].State == string(supervise.StateLaunching)
	})
}

func moveConfiguration(cfg *config.Config) {
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst = 60, 1
	cfg.Runtime.Kubernetes.IdleRelease = config.IdleReleaseConfig{}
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
		return ok && idleRigWorking(c.State) && r.agents.role(idleRigControllerPod, string(claim.RoleController)).Registered > 0
	})
}

func (m *projectMove) awaitSettled(t *testing.T) {
	t.Helper()
	r := m.rig
	turn := r.token(m.turn)
	idleRigEventually(t, "the setup's wakes all run: none waiting, no start queued, and no delivery held but the turn's", func() bool {
		if waiting := r.api.state().WakesWaiting; len(waiting) != 0 {
			return false
		}
		for _, issue := range m.issues() {
			if len(r.outboxRowsOf(issue.key, record.OutboxKindSupervise)) != 0 {
				return false
			}
		}
		for token, c := range r.claimsByToken() {
			if token != turn && c.Pending != nil {
				return false
			}
		}
		return true
	})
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
		if c := claims[m.rig.roleToken(issue, role)]; idleRigWorking(c.State) {
			running = append(running, role)
		}
	}
	return running
}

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
	name        string
	command     idleRigCommand
	release     api.ProjectReleaseResponse
	before      map[claim.Token]moveClaim
	running     map[string][]claim.Role
	stopped     []claim.Token
	asksBefore  map[string]int
	asksAfter   map[string]int
	created     int
	starts      *startWatcher
	restarted   time.Time
	entryTask   string
	heldThrough int64
}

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
		if idleRigWorking(c.state) || moveStarting(c.state) {
			rd.stopped = append(rd.stopped, token)
		}
	}
	slices.Sort(rd.stopped)
	return rd
}

func moveStarting(state string) bool {
	switch supervise.ClaimState(state) {
	case supervise.StateLaunching, supervise.StateShimConnected, supervise.StateRegistered:
		return true
	}
	return false
}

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

func lineJSON(line api.ReleasedSandbox) string {
	encoded, err := json.Marshal(line)
	if err != nil {
		return fmt.Sprintf("%+v", line)
	}
	return string(encoded)
}
