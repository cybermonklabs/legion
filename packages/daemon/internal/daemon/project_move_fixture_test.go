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
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const moveBound = 20 * time.Second
const movePoll = 40 * time.Millisecond

const moveOlderImage = "ghcr.io/example/worker@sha256:" + "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

const moveRefusal = "Unknown command: read-unpushed"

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
		idleRigSeed{name: "old", roles: implementer, plan: &idleRigPlan{TakeTurn: true, RefuseRead: moveRefusal, AnswerRelease: true}},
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
	launched, err := starts.launched()
	if err != nil {
		t.Fatalf("read the task launches after the retry of %s: %v", token, err)
	}
	key := idleRigKey(issue.key, string(issue.role))
	written, launches := seen[key], launched[key]
	one := append(append([]idleRigStart{}, written...), launches...)
	if len(one) != 1 {
		t.Fatalf("the retry of %s wrote the start rows %+v and the task launches %+v, want the one start of its phase",
			token, written, launches)
	}
	m.retryStarts[token] = one[0]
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
	moveEventually(t, "the daemon's controller running, registered and ready", func() bool {
		c, ok := r.claimsByToken()[m.controllerToken()]
		return ok && idleRigWorking(c) && r.agents.role(idleRigControllerPod, string(claim.RoleController)).Registered > 0
	})
}

func (m *projectMove) awaitSettled(t *testing.T) {
	t.Helper()
	r := m.rig
	turn, unstarted := r.token(m.turn), r.token(m.unstarted)
	unsettled := ""
	defer func() {
		if t.Failed() && unsettled != "" {
			t.Logf("the setup's wakes left %s", unsettled)
		}
	}()
	moveEventually(t, "the setup's wakes all run: none waiting, no start queued, and no delivery held but the turn's, "+
		"the held-back pod's and the task launch a working role took", func() bool {
		if unsettled = m.unsettledStarts(t, m.unstarted); unsettled != "" {
			return false
		}
		took := r.tookItsDelivery()
		for token, c := range r.claimsByToken() {
			if token == turn || token == unstarted || took(c) {
				continue
			}
			unsettled = fmt.Sprintf("the claim %s, %s, holding the delivery %s of %q", token, c.State, c.Pending.ID, c.Pending.Task)
			return false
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
	return m.unsettledStarts(t, held...) == ""
}

func (m *projectMove) unheldProcesses(t *testing.T, tokens []claim.Token) string {
	t.Helper()
	now := m.claimsNow()
	behind := []string{}
	for _, token := range tokens {
		if token == m.controllerToken() {
			continue
		}
		c := now[token]
		if c.generation == 0 || c.session == "" {
			behind = append(behind, fmt.Sprintf("%s runs generation %d in session %q", token, c.generation, c.session))
			continue
		}
		var held int
		if err := m.rig.pool.QueryRow(t.Context(), `select count(*) from task_agent_launches
			where claim_token = $1 and process_generation = $2 and ended_at is null and session in ('', $3)`,
			string(token), int64(c.generation), c.session).Scan(&held); err != nil {
			t.Fatalf("read the task launch holding the process of %s: %v", token, err)
		}
		if held == 0 {
			behind = append(behind, fmt.Sprintf("%s at generation %d in session %s holds %s",
				token, c.generation, c.session, m.taskLaunchRows(t, token)))
		}
	}
	return strings.Join(behind, "; ")
}

func (m *projectMove) taskLaunchRows(t *testing.T, token claim.Token) string {
	t.Helper()
	rows, err := m.rig.pool.Query(t.Context(), `select issue, task_key, attempt::text, launch, session, process_generation,
		ended_at is null, process_locator is not null, coalesce(recovery_notice, '')
		from task_agent_launches where claim_token = $1 order by launch desc limit 4`, string(token))
	if err != nil {
		t.Fatalf("read the task launches of %s: %v", token, err)
	}
	defer rows.Close()
	read := []string{}
	for rows.Next() {
		var issue, task, attempt, session, notice string
		var launch, generation int64
		var open, located bool
		if err := rows.Scan(&issue, &task, &attempt, &launch, &session, &generation, &open, &located, &notice); err != nil {
			t.Fatalf("read a task launch of %s: %v", token, err)
		}
		read = append(read, fmt.Sprintf("%s/%s attempt %s launch %d session %q process generation %d open %t located %t recovery notice %q, %d workflow reads of that attempt",
			issue, task, attempt, launch, session, generation, open, located, notice, m.rig.tasks.foldsOf(issue, attempt)))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the task launches of %s: %v", token, err)
	}
	if len(read) == 0 {
		return "no task launch"
	}
	return strings.Join(read, ", ")
}

func (m *projectMove) unsettledStarts(t *testing.T, held ...idleRigIssue) string {
	t.Helper()
	heldBack := func(key string) bool {
		return slices.ContainsFunc(held, func(issue idleRigIssue) bool { return issue.key == key })
	}
	for _, waiting := range m.rig.api.state().WakesWaiting {
		if !slices.ContainsFunc(held, func(issue idleRigIssue) bool { return waiting.Claim == m.rig.token(issue) }) {
			return fmt.Sprintf("the wake of %s waiting", waiting.Claim)
		}
	}
	keys := make([]string, 0, len(m.issues()))
	for _, issue := range m.issues() {
		if !heldBack(issue.key) {
			keys = append(keys, issue.key)
		}
	}
	var row int64
	var issue, op string
	err := m.rig.pool.QueryRow(t.Context(), `select id, issue, coalesce(payload->>'op', '')
		from outbox where kind = $1 and issue = any($2::text[]) order by id limit 1`,
		string(record.OutboxKindSupervise), keys).Scan(&row, &issue, &op)
	if errors.Is(err, pgx.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatalf("read the move's queued lifecycle rows: %v", err)
	}
	return fmt.Sprintf("the outbox row %d, the %s of %s, queued", row, op, issue)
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
		if c := claims[m.rig.roleToken(issue, role)]; idleRigRunningWord(c.state) {
			running = append(running, role)
		}
	}
	return running
}

func (m *projectMove) raiseEntry(t *testing.T, issue idleRigIssue) {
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
}

func (m *projectMove) giveTaskWork(t *testing.T, issue idleRigIssue) (string, string) {
	t.Helper()
	r := m.rig
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, r.cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	text := "Implement " + issue.key + " once more: the work Dispatch gave its task while the release was open."
	return r.tasks.renew(ctx, st, issue.key, issue.role, text), text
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
	arrived     string
	arrivedText string
	heldThrough int64
	turnAttempt string
	retried     map[claim.Token]idleRigStart
	waited      map[claim.Token]idleRigStart
}

func (m *projectMove) beginRelease(t *testing.T, name string) *moveRelease {
	t.Helper()
	r := m.rig
	r.awaitReportsSinceLastTurn()
	rd := &moveRelease{name: name, before: m.claimsNow(), running: map[string][]claim.Role{}, asksBefore: m.askCounts(),
		created: len(r.aimed().createdNames()), starts: r.watchStarts(), retried: m.retryStarts, waited: map[claim.Token]idleRigStart{}}
	m.retryStarts = map[claim.Token]idleRigStart{}
	for _, issue := range m.issues() {
		rd.running[issue.key] = m.runningRoles(issue, rd.before)
	}
	for token, c := range rd.before {
		if idleRigRunningWord(c.state) || moveStarting(c.state) {
			rd.stopped = append(rd.stopped, token)
		}
	}
	rd.turnAttempt = m.openTaskAttempt(t, r.token(m.turn))
	slices.Sort(rd.stopped)
	return rd
}

func (m *projectMove) openTaskAttempt(t *testing.T, token claim.Token) string {
	t.Helper()
	attempt := ""
	err := m.rig.pool.QueryRow(t.Context(), `select attempt::text from task_agent_launches
		where claim_token = $1 and ended_at is null order by launch desc limit 1`, string(token)).Scan(&attempt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatalf("read the open task launch of %s: %v", token, err)
	}
	return attempt
}

func (m *projectMove) holdsTaskAttempt(t *testing.T, token claim.Token, attempt string) bool {
	t.Helper()
	generation := m.claimsNow()[token].generation
	if generation == 0 {
		return false
	}
	var held int
	if err := m.rig.pool.QueryRow(t.Context(), `select count(*) from task_agent_launches
		where claim_token = $1 and attempt::text = $2 and process_generation = $3 and ended_at is null`,
		string(token), attempt, int64(generation)).Scan(&held); err != nil {
		t.Fatalf("read the task launch holding the attempt %s of %s: %v", attempt, token, err)
	}
	return held > 0
}

func (m *projectMove) inTurnOnItsTask(t *testing.T, token claim.Token) bool {
	t.Helper()
	var held bool
	if err := m.rig.pool.QueryRow(t.Context(), `select exists (select 1 from pending_task_deliveries
		where claim_token = $1 and task_launch is not null and confirmed_at is not null)`,
		string(token)).Scan(&held); err != nil {
		t.Fatalf("read the task delivery %s holds: %v", token, err)
	}
	return held
}

func (m *projectMove) probeIssueEvent(t *testing.T, issue idleRigIssue) {
	t.Helper()
	r := m.rig
	r.board.mu.Lock()
	seq := r.board.lastSeq(issue.key) + 1
	body := r.board.issueBody(issue.key)
	r.board.mu.Unlock()
	r.board.sequence(issue.key, "U", seq)
	at := time.Now().UTC().Format(time.RFC3339Nano)
	r.publishDispatch("notifications.dispatch.issue."+issue.key+".issue.updated",
		issueUpdatedEvent(r.cfg.Project, issue.key, int(seq), body, at))
	t.Logf("the probe sent Dispatch's issue.updated of %s at sequence %d", issue.key, seq)
}

func (m *projectMove) workflowRead(key string) (dispatch.WorkflowSnapshot, error) {
	var snapshot dispatch.WorkflowSnapshot
	asked, err := http.NewRequestWithContext(context.Background(), http.MethodGet,
		m.rig.cfg.DispatchURL+"/api/v2/issues/"+key+"/workflow", nil)
	if err != nil {
		return snapshot, err
	}
	answer, err := http.DefaultClient.Do(asked)
	if err != nil {
		return snapshot, err
	}
	defer answer.Body.Close()
	if answer.StatusCode != http.StatusOK {
		return snapshot, fmt.Errorf("the task front answered %s", answer.Status)
	}
	if err := json.NewDecoder(answer.Body).Decode(&snapshot); err != nil {
		return snapshot, err
	}
	return snapshot, nil
}

func (m *projectMove) launchPassReading(t *testing.T, token claim.Token, issue idleRigIssue) string {
	t.Helper()
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, m.rig.cfg.PostgresDSN)
	if err != nil {
		return fmt.Sprintf("the store would not open: %v", err)
	}
	defer st.Close()
	held, err := st.TaskClaimLaunches(ctx, token)
	if err != nil {
		return fmt.Sprintf("the task launches of %s would not be read: %v", token, err)
	}
	var launch store.SavedTaskLaunch
	for _, saved := range held {
		if saved.EndedAt == nil && saved.Launch >= launch.Launch {
			launch = saved
		}
	}
	if launch.Launch == 0 {
		return "the claim holds no open task launch"
	}
	c, found, err := st.ReadClaim(ctx, token)
	if err != nil || !found {
		return fmt.Sprintf("the claim %s would not be read: found %t: %v", token, found, err)
	}
	snapshot, err := m.workflowRead(issue.key)
	if err != nil {
		return fmt.Sprintf("the workflow of %s would not be read: %v", issue.key, err)
	}
	attempt, named := taskAttemptOf(snapshot, launch.Attempt)
	if !named {
		return fmt.Sprintf("the workflow of %s names no attempt %s", issue.key, launch.Attempt)
	}
	var slot dispatch.WorkflowTaskSlot
	for _, task := range snapshot.Tasks {
		if task.Attempt == launch.Attempt {
			slot = task
			break
		}
	}
	rows := []string{}
	for _, row := range attempt.Launches {
		place := "no placement"
		if row.Placement != nil {
			place = fmt.Sprintf("%s/%s in %s", row.Placement.Workspace, row.Placement.PlaceKey, row.Placement.Repository)
		}
		rows = append(rows, fmt.Sprintf("launch %d session %q retired %t ended %t route %q %s",
			row.Number, row.Session, row.Retired, row.EndedAt != nil, row.ReportWriteRoute, place))
	}
	pending := ""
	if c.Pending != nil {
		pending = c.Pending.ID
	}
	binding := taskLaunchBinding(snapshot, attempt, slot, launch, string(c.Role))
	working := ""
	if c.WorkingRepository != nil {
		working = c.WorkingRepository.String()
	}
	return fmt.Sprintf("the claim is %s holding %q, session %q, working repository %q, process %t ended %t at generation %d; "+
		"its open launch %d holds session %q at generation %d, located %t; the workflow names %d launches of the attempt [%s]; "+
		"the binding takes repository %q revision %q pull %d; the placement matches %t",
		c.State, pending, c.Session, working, c.Locator != nil, !c.ProcessEndedAt().IsZero(), c.Generation,
		launch.Launch, launch.Session, launch.ProcessGeneration, launch.ProcessLocator != nil, len(attempt.Launches), strings.Join(rows, "; "),
		binding.Repository, binding.Revision, binding.PullRequest,
		taskSessionPlacementMatches(snapshot, c, held, launch, attempt, binding.Repository))
}

func moveStarting(state string) bool { return state == string(api.ClaimStarting) }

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

func (m *projectMove) advanceReleaseToBound(t *testing.T, name string, previous int64, atBound []idleRigIssue) {
	t.Helper()
	waiting := make(map[string]idleRigIssue, len(atBound))
	for _, issue := range atBound {
		waiting[issue.pod] = issue
	}
	var bound time.Time
	var why string
	defer func() {
		if t.Failed() && why != "" {
			t.Logf("the %s release's last reading: %s", name, why)
		}
	}()
	moveEventually(t, "the "+name+" release waiting only for its bound", func() bool {
		running, ok := m.rig.releaseNow()
		if !ok || running.ID == previous {
			why = fmt.Sprintf("no release after %d: read %t", previous, ok)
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
		read := []string{}
		for _, line := range running.Result.Sandboxes {
			if line.Kind != runtime.ProjectSandboxIssue {
				continue
			}
			issue, held := waiting[line.Name]
			if !held {
				read = append(read, fmt.Sprintf("%s=%s", line.Name, line.Outcome))
				if line.Outcome == api.ReleaseWaiting {
					why = fmt.Sprintf("release %d: %s waits and was not asked to", running.ID, line.Name)
					return false
				}
				continue
			}
			received := slices.ContainsFunc(m.rig.agents.messages(issue.key, string(issue.role)), func(message idleRigMessage) bool {
				match := idleRigReleaseAsk.FindStringSubmatch(message.Text)
				return len(match) > 1 && match[1] == round
			})
			published := m.rig.logged(askPublishedLine, map[string]string{"round": round, "claim": string(m.rig.token(issue))})
			read = append(read, fmt.Sprintf("%s=%s ask=%t published=%d", line.Name, line.Outcome, received, published))
			if !received || line.Outcome != api.ReleaseWaiting || published != 1 {
				why = fmt.Sprintf("release %d round %s: %s", running.ID, round, strings.Join(read, ", "))
				return false
			}
			seen++
		}
		armed := 0
		for _, when := range m.boundClock.Armed() {
			if when.Equal(running.BoundAt) {
				armed++
			}
		}
		bound = running.BoundAt
		why = fmt.Sprintf("release %d round %s: seen %d of %d, armed %d of %d at %s, lines %s", running.ID, round, seen, len(waiting),
			armed, len(waiting), running.BoundAt.Format(time.RFC3339Nano), strings.Join(read, ", "))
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
