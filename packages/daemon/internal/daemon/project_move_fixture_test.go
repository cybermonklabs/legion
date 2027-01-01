package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const moveBound = 20 * time.Second
const movePoll = 40 * time.Millisecond

const moveOlderImage = "ghcr.io/example/worker@sha256:" + "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

type projectMove struct {
	rig                                                                    *idleWakeRig
	legion                                                                 string
	boundClock                                                             *clocktest.Fake
	deliveryReady                                                          *atomic.Pointer[claim.Token]
	deliveryHeld                                                           *atomic.Pointer[claim.Token]
	push, answer, silent, clean, turn, stopped, old, unstarted, restarting idleRigIssue
	retries                                                                map[string]chan idleRigCommand
	retryStarts                                                            map[claim.Token]idleRigStart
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
	var deliveryReady, deliveryHeld atomic.Pointer[claim.Token]
	rig := newIdleRigWith(t, idleRigOptions{
		Clock: supervise.RealClock{}, workspaces: true, secondCluster: true,
		podLoadSettle: idleRigFastPodLoadSettle, noWakeJitter: true, outboxSweep: movePoll,
		projectSecretsOnWrite: true, seededLaunchersOnly: true,
		unpacedKubeRequests: true,
		releaseTiming: projectReleaseTiming{
			boundClock: boundClock,
			poll:       movePoll,
			deliveryNow: func(token claim.Token) time.Time {
				at := time.Now()
				if held := deliveryHeld.Load(); held != nil && *held == token {
					return time.Time{}
				}
				if ready := deliveryReady.Load(); ready != nil && *ready == token {
					return at.Add(config.ClaimFirstTurnBound + roleTakenMargin)
				}
				return at
			},
		},
		orphanSweep: 250 * time.Millisecond,
		BeforeBoot:  (*idleWakeRig).seedReleaseStarts,
		configure: func(cfg *config.Config) {
			moveConfiguration(cfg)
			cfg.PodUpdateGrace = 30 * time.Minute
		},
	},
		idleRigSeed{name: "push", roles: implementer, plan: &idleRigPlan{TakeTurn: true}},
		idleRigSeed{name: "answer", roles: implementer, plan: &idleRigPlan{TakeTurn: true}},
		idleRigSeed{name: "silent", roles: implementer},
		idleRigSeed{name: "clean", roles: []claim.Role{claim.RoleImplementer, claim.RoleArchitect, claim.RolePlanner}},
		idleRigSeed{name: "turn", roles: implementer, plan: &idleRigPlan{StayInTurn: true}},
		idleRigSeed{name: "stopped", roles: implementer},
		idleRigSeed{name: "old", roles: implementer, plan: &idleRigPlan{TakeTurn: true}},
		idleRigSeed{name: "unstarted", roles: implementer, heldBack: true},
		idleRigSeed{name: "restarting", roles: implementer},
	)
	t.Logf("initial fixture and boot: %s", time.Since(setupBegan))
	m := &projectMove{rig: rig, legion: buildLegion(t), boundClock: boundClock, deliveryReady: &deliveryReady, deliveryHeld: &deliveryHeld,
		push: rig.issue("push"), answer: rig.issue("answer"), silent: rig.issue("silent"), clean: rig.issue("clean"),
		turn: rig.issue("turn"), stopped: rig.issue("stopped"), old: rig.issue("old"),
		unstarted: rig.issue("unstarted"), restarting: rig.issue("restarting"), retries: map[string]chan idleRigCommand{},
		retryStarts: map[claim.Token]idleRigStart{}}
	rig.launchIssues(slices.DeleteFunc(m.issues(), func(issue idleRigIssue) bool {
		return issue.heldBack != nil
	})...)
	m.awaitController(t)
	t.Logf("initial role readiness: %s", time.Since(setupBegan))

	m.leaveWork(t, "first")
	if !rig.kube.madeByAnOlderDaemon(m.old.pod, moveOlderImage) {
		t.Fatalf("the pod of %s is not in the first cluster to stand for an older daemon's", m.old.key)
	}
	controller := rig.agents.role(idleRigControllerPod, string(claim.RoleController))
	rig.controllerAsksForPodUpdate(controller.Session, controller.Secret, m.old)
	moveEventually(t, "the update round the controller asked for open over the older daemon's pod", func() bool {
		return rig.claimsByToken()[rig.token(m.old)].UpdateRound != ""
	})
	m.operator(t, "stop", m.stopped, m.stopped.role)
	moveEventually(t, "the stopped claim queued with no process", func() bool {
		c := rig.claimsByToken()[rig.token(m.stopped)]
		return c.State == string(api.ClaimQueued) && c.Locator == nil
	})
	m.operator(t, "stop", m.restarting, m.restarting.role)
	moveEventually(t, "the operator's stop of the role that starts again stored", func() bool {
		c := rig.claimsByToken()[rig.token(m.restarting)]
		return c.State == string(api.ClaimQueued) && c.Locator == nil
	})
	rig.stopLaunchers(rig.kube, m.restarting)
	m.awaitSettled(t)
	m.retryInFlight(t, m.restarting)
	m.awaitLaunchInFlight(t, m.unstarted)
	return m
}

func (m *projectMove) retryInFlight(t *testing.T, issue idleRigIssue) {
	t.Helper()
	r := m.rig
	token := r.token(issue)
	starts := r.watchStarts()
	args := append([]string{"claims", "retry", "--claim", string(token), "--wait", testwait.Remaining(t).Round(time.Second).String()}, r.operatorFlags()...)
	answered := make(chan idleRigCommand, 1)
	m.retries[issue.name] = answered
	go func() { answered <- legionRun(m.legion, args...) }()
	m.awaitLaunchInFlight(t, issue)
	seen, err := starts.seen()
	if err != nil {
		t.Fatalf("read the outbox's start rows after the retry of %s: %v", token, err)
	}
	written := seen[idleRigKey(issue.key, string(issue.role))]
	if len(written) != 1 {
		t.Fatalf("the retry of %s wrote the start rows %+v, want the one start of its phase", token, written)
	}
	m.retryStarts[token] = written[0]
}

func (m *projectMove) awaitLaunchInFlight(t *testing.T, issue idleRigIssue) {
	t.Helper()
	r := m.rig
	token := r.token(issue)
	moveEventually(t, "the pod of "+issue.name+" standing with its claim's launch in flight", func() bool {
		return r.kube.pod(issue.pod) && r.claimsByToken()[token].State == string(api.ClaimStarting)
	})
}

func moveConfiguration(cfg *config.Config) {
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst = 1200, 1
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
	background := []idleRigIssue{m.push, m.answer, m.old}
	for _, issue := range background {
		plan := m.rig.agents.planOf(issue.key, string(issue.role))
		plan.Background = []string{"subagent"}
		m.rig.agents.setPlan(issue.key, string(issue.role), plan)
	}
	for _, issue := range background {
		m.rig.awaitReported(m.rig.token(issue), "subagent")
	}
}

func (m *projectMove) silentRunsBackgroundWork() {
	r := m.rig
	plan := r.agents.planOf(m.silent.key, string(m.silent.role))
	plan.Background = []string{"subagent"}
	r.agents.setPlan(m.silent.key, string(m.silent.role), plan)
	r.awaitReported(r.token(m.silent), "subagent")
}

func (m *projectMove) operator(t *testing.T, act string, issue idleRigIssue, role claim.Role) {
	t.Helper()
	token := m.rig.roleToken(issue, role)
	if status, body := m.rig.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/"+act, nil, true); status/100 != 2 {
		t.Fatalf("%s %s = %d; body %s", act, token, status, body)
	}
}

func (m *projectMove) controllerToken() claim.Token { return claim.ControllerToken(m.rig.project) }

// moveResumeTask is the resume task of the implementing phase of a root the move's rig seeds: a root of acme/widgets
// titled "An idle pod", with no pull request.
func moveResumeTask(key string) string {
	return "Working copy: branch legion/" + key + ", directory /legion/workspaces/acme/widgets/" + strings.ToLower(key) + ".\n" +
		"Continue An idle pod. Issue: " + key + ". Phase: implementing. Resume the existing phase work.\n\n" +
		"When the assignment calls for a pull request and this repository skips CI on drafts, open the pull request as a draft with the first push. " +
		"When work returns to implementation and its assigned pull request is open, make it a draft with `gh pr ready --undo`. " +
		"Mark that pull request ready at the point your task names, or before completion if it names none.\n\n" +
		"Stack only for code you need from another open issue in this repository. Do not stack on an ancestor issue. " +
		"Your task's steps must include `acceptance:owner`. In the pull request body's `Chain` line, record the base branch and starting commit. " +
		"After the prerequisite merges, retarget to the default branch if GitHub did not. Retargeting alone starts no merge."
}

func (m *projectMove) awaitController(t *testing.T) {
	t.Helper()
	r := m.rig
	moveEventually(t, "the daemon's controller running, registered and ready", func() bool {
		c, ok := r.claimsByToken()[m.controllerToken()]
		return ok && idleRigWorking(c) && r.agents.role(idleRigControllerPod, string(claim.RoleController)).Registered > 0
	})
}

func (m *projectMove) awaitSettled(t *testing.T) {
	t.Helper()
	r := m.rig
	turn, unstarted := r.token(m.turn), r.token(m.unstarted)
	moveEventually(t, "the setup's wakes all run: none waiting, no start queued, and no delivery held but the turn's and the held-back pod's", func() bool {
		if !m.startsSettled(t, m.unstarted) {
			return false
		}
		for token, c := range r.claimsByToken() {
			if token != turn && token != unstarted && c.Pending != nil {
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

func (m *projectMove) startsSettled(t *testing.T, held ...idleRigIssue) bool {
	t.Helper()
	heldBack := func(key string) bool {
		return slices.ContainsFunc(held, func(issue idleRigIssue) bool { return issue.key == key })
	}
	for _, waiting := range m.rig.api.state().WakesWaiting {
		if !slices.ContainsFunc(held, func(issue idleRigIssue) bool { return waiting.Claim == m.rig.token(issue) }) {
			return false
		}
	}
	keys := make([]string, 0, len(m.issues()))
	for _, issue := range m.issues() {
		if !heldBack(issue.key) {
			keys = append(keys, issue.key)
		}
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

type moveClaim struct {
	issue, state, session, pod, pending, pendingTask string
	generation                                       uint64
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
	agent := r.agents.role(issue.key, string(issue.role))
	status, body := r.api.request(http.MethodPost, "/legion/v1/claims/task",
		api.ClaimTaskRequest{ClaimToken: claim.Token(agent.Claim), SessionID: agent.Session, Secret: agent.Secret}, false)
	if status != http.StatusOK {
		t.Fatalf("%s's %s asking claims/task after its entry was raised = %d %s, want 200", issue.key, issue.role, status, body)
	}
	return task
}

type moveRelease struct {
	name        string
	command     idleRigCommand
	release     api.ProjectReleaseResponse
	before      map[claim.Token]moveClaim
	stopped     []claim.Token
	asksBefore  map[string]int
	asksAfter   map[string]int
	created     int
	starts      *startWatcher
	restarted   time.Time
	entryTask   string
	heldThrough int64
	retried     map[claim.Token]idleRigStart
	waited      map[claim.Token]idleRigStart
}

func (m *projectMove) beginRelease(t *testing.T, name string) *moveRelease {
	t.Helper()
	r := m.rig
	r.awaitReportsSinceLastTurn()
	rd := &moveRelease{name: name, before: m.claimsNow(), asksBefore: m.askCounts(),
		created: len(r.aimed().createdNames()), starts: r.watchStarts(), retried: m.retryStarts, waited: map[claim.Token]idleRigStart{}}
	m.retryStarts = map[claim.Token]idleRigStart{}
	for token, c := range rd.before {
		if idleRigRunningWord(c.state) || moveStarting(c.state) {
			rd.stopped = append(rd.stopped, token)
		}
	}
	slices.Sort(rd.stopped)
	return rd
}

func moveStarting(state string) bool { return state == string(api.ClaimStarting) }

func (m *projectMove) release(t *testing.T, name string, atBound []idleRigIssue, during func(rd *moveRelease)) *moveRelease {
	t.Helper()
	r := m.rig
	rd := m.beginRelease(t, name)
	previous, _ := r.releaseNow()
	done := m.runRelease(moveBound)
	if during != nil {
		m.awaitLine(t, m.clean.pod, api.ReleaseDeleted)
		during(rd)
	}
	id := m.endBackground(t, previous.ID)
	m.advanceReleaseToBound(t, name, id, atBound)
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

func (m *projectMove) endBackground(t *testing.T, previous int64) int64 {
	t.Helper()
	r := m.rig
	var running api.ProjectReleaseResponse
	moveEventually(t, "the new release recorded with the quiet pod deleted", func() bool {
		view, ok := r.releaseNow()
		if !ok || view.ID <= previous {
			return false
		}
		running = view
		line, listed := releaseLineNow(view, m.clean.pod)
		return listed && line.Deleted()
	})
	background := []idleRigIssue{m.push, m.answer, m.old}
	for _, issue := range background {
		if line, listed := releaseLineNow(running, issue.pod); !listed || line.Outcome != api.ReleaseWaiting {
			t.Errorf("the release's line of %s is %s while its role reports background work, want the pod held", issue.name, lineJSON(line))
		}
	}
	m.pushWork(t)
	for _, issue := range background {
		r.endBackground(issue, issue.role)
	}
	return running.ID
}

func (m *projectMove) pushWork(t *testing.T) {
	t.Helper()
	work, pod, branch := m.rig.work, m.push.pod, "legion/"+m.push.key
	if changed := work.jj(t, pod, "log", "--no-graph", "-r", "@ & ~empty()", "-T", "commit_id"); changed != "" {
		work.jj(t, pod, "commit", "-m", "The implementer's work, pushed before its background work ended")
	}
	work.jj(t, pod, "bookmark", "set", branch, "-r", "@-")
	work.jj(t, pod, "git", "push", "--bookmark", branch)
}

func (m *projectMove) advanceReleaseToBound(t *testing.T, name string, id int64, atBound []idleRigIssue) {
	t.Helper()
	waiting := make(map[string]idleRigIssue, len(atBound))
	for _, issue := range atBound {
		waiting[issue.pod] = issue
	}
	var bound time.Time
	moveEventually(t, "the "+name+" release waiting only for its bound", func() bool {
		running, ok := m.rig.releaseNow()
		if !ok || running.ID != id {
			return false
		}
		if got := running.BoundAt.Sub(running.StartedAt); got != moveBound {
			t.Fatalf("release %d records a bound of %s; want %s", running.ID, got, moveBound)
		}
		if running.FinishedAt != nil {
			t.Fatalf("release %d finished before its bound clock advanced", running.ID)
		}
		seen := 0
		for _, line := range running.Result.Sandboxes {
			if line.Kind != runtime.ProjectSandboxIssue {
				continue
			}
			if _, held := waiting[line.Name]; held {
				if line.Outcome != api.ReleaseWaiting {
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

func lineJSON(line api.ReleasedSandbox) string {
	encoded, err := json.Marshal(line)
	if err != nil {
		return fmt.Sprintf("%+v", line)
	}
	return string(encoded)
}
