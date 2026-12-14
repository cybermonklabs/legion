package daemon

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// checkerWaitClock is the daemon clock of the checker proofs. Its Now runs ahead of the wall clock
// by ahead, which only the main proof moves: supervision and the workflow engine read the moved
// time, while the outbox still reads the wall clock, so that proof brings each named timer and its
// freshly queued immediate effects due explicitly. base arms every timer but one: stillClock{},
// whose timers never fire, in the main proof, and supervise.RealClock{} where supervision's timers
// run as in production.
//
// The one it keeps is the lifecycle pass's tick, which the daemon arms on this same clock
// (workflowRuntime.lifecycleClock). A proof runs the pass when a stage needs one (lifecyclePass)
// and reads the next tick the pass arms as its end, so no pass runs between the stages.
type checkerWaitClock struct {
	base  supervise.Clock
	ahead atomic.Int64

	mu   sync.Mutex
	tick *checkerWaitTick
}

// checkerWaitTick is the lifecycle pass's armed tick, held until the proof runs it.
type checkerWaitTick struct {
	clock *checkerWaitClock
	fire  func()
}

func (t *checkerWaitTick) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	if t.clock.tick != t {
		return false
	}
	t.clock.tick = nil
	return true
}

func (c *checkerWaitClock) Now() time.Time { return time.Now().Add(time.Duration(c.ahead.Load())) }

func (c *checkerWaitClock) AfterFunc(d time.Duration, f func()) supervise.Cancel {
	if !checkerWaitArmsLifecycle() {
		return c.base.AfterFunc(d, f)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tick = &checkerWaitTick{clock: c, fire: f}
	return c.tick
}

func (c *checkerWaitClock) At(at time.Time, f func()) supervise.Cancel { return c.base.At(at, f) }

func (c *checkerWaitClock) Sleep(ctx context.Context, d time.Duration) error {
	return c.base.Sleep(ctx, d)
}

// checkerWaitArmsLifecycle is whether the clock's caller is the lifecycle pass arming its tick
// (workflowRuntime.tickLifecycle): the machines arm their timers on the same clock, and only the
// caller tells them apart.
func checkerWaitArmsLifecycle() bool {
	pcs := make([]uintptr, 8)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		frame, more := frames.Next()
		if !strings.Contains(frame.Function, "checkerWait") {
			return strings.HasSuffix(frame.Function, ".(*workflowRuntime).tickLifecycle")
		}
		if !more {
			return false
		}
	}
}

// lifecyclePass runs one pass of the daemon's lifecycle pass (closeLeftPods) and returns once it
// has ended, which the tick it arms after it shows.
func (c *checkerWaitClock) lifecyclePass(t *testing.T) {
	t.Helper()
	var tick *checkerWaitTick
	idleRigEventually(t, "the lifecycle pass's tick armed", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		tick, c.tick = c.tick, nil
		return tick != nil
	})
	tick.fire()
	idleRigEventually(t, "the lifecycle pass to end and arm its next tick", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.tick != nil
	})
}

// checkerWaitStandings are the standings a checker waits for its next look in: its issue in
// verifying, a child closed done under a running tree, a member of a lingering tree, and a root
// closed done that does not linger.
var checkerWaitStandings = []string{"verifying", "done", "lingering", "closed-root"}

// checkerWaitStandingOf is the standing the issue named name is given: the one its name starts
// with, or its whole name where it names none.
func checkerWaitStandingOf(name string) string {
	for _, standing := range checkerWaitStandings {
		if name == standing || strings.HasPrefix(name, standing+"-") {
			return standing
		}
	}
	return name
}

// TestAWaitingProductionCheckerReceivesMessagesInItsSavedSession boots the actual daemon,
// listener, Dispatch, launchers and Sandbox runtime. A verifying issue keeps its checker's pod
// through quiet time, and each route reaches the live session. A closed issue's pod is closed by
// the lifecycle pass between looks, and each route must independently start the saved session in
// a new pod. A queued start or a message mark cannot satisfy its receiver assertions. Once its last
// check closes, a closed issue's checker is retired and its pod and Sandbox are gone: a closed
// root's taken by the lifecycle pass after its quiet grace and a read of its workspace.
func TestAWaitingProductionCheckerReceivesMessagesInItsSavedSession(t *testing.T) {
	t.Parallel()
	names := []string{"running-tree"}
	plans := map[string]idleRigPlan{}
	children := map[string]string{}
	for _, standing := range checkerWaitStandings {
		for _, ending := range []string{"pending", "pass", "fail"} {
			name := standing + "-" + ending
			names = append(names, name)
			plans[name] = idleRigPlan{TakeTurn: true, ExitsAsReleasedInProduction: true}
			if standing == "done" {
				children[name] = "running-tree"
			}
		}
	}
	clock := &checkerWaitClock{base: stillClock{}}
	var board *scratchDispatch
	rig := newIdleWakeRigWith(t, idleRigOptions{Clock: clock, Children: children, Prepared: func(r *idleWakeRig) {
		r.cfg.Projects[r.cfg.Project] = config.Project{ProductionCheck: claim.RoleImplementer}
		r.cfg.ProductionCheckBound = 2 * time.Hour
		board = startScratchDispatchOn(t, scratchDispatchOptions{natsURL: r.natsURL, env: []string{"ENVOY_URL=" + r.listener.url}})
		dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/projects", map[string]any{"key": r.cfg.Project, "name": "Checker wait"}, nil, asPerson)
		for _, issue := range r.issues {
			var made struct {
				Key string `json:"key"`
			}
			// The rig's issues share one spec and near-copy titles, which Dispatch refuses as
			// possible duplicates unless the create is forced.
			dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": r.cfg.Project, "title": issue.name, "spec": "# Checker wait\n\nKeep the saved checking session reachable.\n", "force": true,
			}, &made, asPerson)
			if made.Key != issue.key {
				t.Fatalf("Dispatch made %s, want the rig's issue %s", made.Key, issue.key)
			}
		}
	}}, plans, names...)

	checks := map[string]record.ProductionCheck{}
	for _, issue := range rig.issues[1:] {
		t.Run(issue.name, func(t *testing.T) {
			standing := checkerWaitStandingOf(issue.name)
			ending := strings.TrimPrefix(issue.name, standing+"-")
			checkerWaitStanding(t, rig, issue, standing)
			first := checkerWaitOpen(t, rig, issue, 1)
			var second record.ProductionCheck
			if ending != "pending" {
				second = checkerWaitOpen(t, rig, issue, 2)
			}
			wake := clock.Now().Add(time.Hour).Truncate(time.Microsecond)
			checkerWaitReport(t, rig, issue, first, "pending", &wake)
			if ending != "pending" {
				// The second check's look is still open, and an open look keeps the pod in every
				// standing.
				checkerWaitKept(t, rig, issue)
				checkerWaitReport(t, rig, issue, second, ending, nil)
				closed := readCheckOpenedAt(t, rig.pool, rig.records, second)
				want := record.CheckRecorded
				if ending == "fail" {
					want = record.CheckDefect
				}
				if closed.Open() || closed.Outcome != want {
					t.Fatalf("second check = %+v, want closed as %s", closed, want)
				}
			}
			kept := rig.agents.role(issue.key, string(issue.role))
			snapshot := readCheckOpenedAt(t, rig.pool, rig.records, first)
			if !snapshot.Open() || snapshot.LookOpen || snapshot.WakeAt == nil {
				t.Fatalf("waiting check = %+v, want its named inter-look wait", snapshot)
			}
			stored := *readIssue(t, rig.pool, issue.key)
			checkerWaitClaimDispatch(t, board, issue.key, kept.Session)
			for _, route := range []string{"role", "direct", "dispatch"} {
				message := issue.name + "/live/" + route
				checkerWaitSend(t, rig, board, issue, route, message)
				checkerWaitReceipt(t, rig, issue, message, kept.Session)
				if got := rig.agents.role(issue.key, string(issue.role)); got.Registered != kept.Registered {
					t.Fatalf("live delivery restarted %s: registrations %d -> %d", issue.key, kept.Registered, got.Registered)
				}
				checkerWaitUnchanged(t, rig, snapshot, stored)
			}
			for _, route := range []string{"role", "direct", "dispatch"} {
				before := rig.agents.role(issue.key, string(issue.role))
				starts := rig.pods.starts(issue.pod)
				if standing == "verifying" {
					checkerWaitKept(t, rig, issue)
					message := issue.name + "/quiet/" + route
					checkerWaitSend(t, rig, board, issue, route, message)
					checkerWaitReceipt(t, rig, issue, message, kept.Session)
					if got := rig.agents.role(issue.key, string(issue.role)); got.Registered != before.Registered || rig.pods.starts(issue.pod) != starts {
						t.Fatalf("a message to the kept pod of %s started it again: registrations %d -> %d, pod starts %d -> %d",
							issue.key, before.Registered, got.Registered, starts, rig.pods.starts(issue.pod))
					}
				} else {
					checkerWaitClosed(t, rig, issue)
					message := issue.name + "/closed/" + route
					checkerWaitSend(t, rig, board, issue, route, message)
					checkerWaitStarted(t, rig, issue, before.Registered+1)
					checkerWaitReceipt(t, rig, issue, message, kept.Session)
					got := rig.agents.role(issue.key, string(issue.role))
					if got.Session != kept.Session || len(got.Resumes) != before.Registered+1 || got.Resumes[len(got.Resumes)-1] != kept.SessionFile ||
						got.SessionFile != kept.SessionFile {
						t.Fatalf("%s started session %q with argv %v and session file %q, want session %q with --resume %q",
							issue.key, got.Session, got.Resumes, got.SessionFile, kept.Session, kept.SessionFile)
					}
					if rig.pods.starts(issue.pod) != starts+1 {
						t.Fatalf("%s pod starts = %d, want %d", issue.key, rig.pods.starts(issue.pod), starts+1)
					}
				}
				checkerWaitUnchanged(t, rig, snapshot, stored)
			}
			checks[issue.key] = snapshot
			receiver := rig.agents.role(issue.key, string(issue.role))
			encoded, err := json.Marshal(map[string]any{
				"session": receiver.Session, "session_file": receiver.SessionFile, "resumes": receiver.Resumes,
				"messages": receiver.Messages, "turns": receiver.Turns, "pod_starts": rig.pods.starts(issue.pod),
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("checker wait receiver and start trace: %s", encoded)
		})
	}

	// The stages below take up the check and the claim each subtest left, and the cleanup of a
	// check no stage closed would wait out the binary's deadline.
	if t.Failed() {
		return
	}

	// Two scheduled checks share one role. Their named looks come due together and compete for
	// that role's one turn (checkerWaitCompetingLooks). Every other check's named look, and then
	// every check's last look at its bound, is delivered after its own timer, one at a time.
	issue := rig.issues[1]
	extra := checkerWaitOpen(t, rig, issue, 3)
	wake := clock.Now().Add(time.Hour).Truncate(time.Microsecond)
	checkerWaitReport(t, rig, issue, extra, "pending", &wake)
	checks["extra"] = readCheckOpenedAt(t, rig.pool, rig.records, extra)
	clock.ahead.Store(int64(61 * time.Minute))
	first, second := checkerWaitCompetingLooks(t, rig, issue, checks[issue.key], checks["extra"])
	checkerWaitReport(t, rig, issue, first, "pending", &first.BoundAt)
	checkerWaitReport(t, rig, issue, second, "pending", &second.BoundAt)
	checks[issue.key] = readCheckOpenedAt(t, rig.pool, rig.records, first)
	checks["extra"] = readCheckOpenedAt(t, rig.pool, rig.records, second)
	for key, check := range checks {
		if check.Issue == issue.key {
			continue
		}
		baseline := len(rig.agents.prompts(check.Issue, string(check.Role)))
		checkerWaitDue(t, rig, check, "check_wake")
		got := checkerWaitLook(t, rig, check, check.Looks+1, false, baseline)
		owner := checkerWaitIssue(rig, check.Issue)
		checkerWaitReport(t, rig, owner, got, "pending", &got.BoundAt)
		checks[key] = readCheckOpenedAt(t, rig.pool, rig.records, got)
	}
	clock.ahead.Store(int64(3 * time.Hour))
	for _, check := range checks {
		baseline := len(rig.agents.prompts(check.Issue, string(check.Role)))
		checkerWaitDue(t, rig, check, "check_bound")
		got := checkerWaitLook(t, rig, check, check.Looks+1, true, baseline)
		checkerWaitReport(t, rig, checkerWaitIssue(rig, check.Issue), got, "pending", nil)
		closed := readCheckOpenedAt(t, rig.pool, rig.records, got)
		if closed.Open() || closed.Outcome != record.CheckNotRun {
			t.Fatalf("last look = %+v, want closed not_run", closed)
		}
	}
	for _, issue := range rig.issues[1:] {
		if turns := rig.agents.role(issue.key, string(issue.role)).Turns; len(turns)%2 != 0 {
			t.Fatalf("%s has an unfinished role turn: %+v", issue.key, turns)
		}
		standing := checkerWaitStandingOf(issue.name)
		if standing == "lingering" {
			endLinger(t, rig.pool, issue.key, func(what string, cond func() bool) { idleRigEventually(t, what, cond) })
		}
		if standing == "verifying" {
			continue
		}
		cleaned := func() bool {
			checkerWaitEffectsDue(t, rig, issue.key)
			gone := !rig.kube.pod(issue.pod) && rig.kube.sandbox(issue.pod) == nil
			return gone && rig.api.claim(rig.token(issue)).State == string(supervise.StateRetired)
		}
		// The Sandbox suspension the last check's close queues acts on a root only while its tree
		// lingers (store.IssueSuspension), so a closed root's pod is the lifecycle pass's to take.
		if standing == "closed-root" {
			checkerWaitPassUntil(t, rig, "the lifecycle pass closing the pod of "+issue.key+" after its last check closed", cleaned, issue)
			continue
		}
		idleRigEventually(t, "closed-check cleanup of "+issue.key, cleaned)
	}
	rig.kube.requireServed(t)
}

func checkerWaitStanding(t *testing.T, r *idleWakeRig, issue idleRigIssue, standing string) {
	t.Helper()
	at, status := phase.Done, "done"
	var until *time.Time
	if standing == "verifying" {
		at, status = phase.Verifying, "testing"
	}
	if standing == "lingering" {
		value := r.clock.Now().Add(idleRigLinger)
		until = &value
	}
	if issue.key == issue.tree {
		r.board.show(issue.key, status)
	} else {
		r.board.place(issue.key, status, issue.tree, false)
	}
	r.board.mu.Lock()
	if r.board.unreadChecks == nil {
		r.board.unreadChecks = map[string]bool{}
	}
	r.board.unreadChecks[issue.key] = standing == "verifying"
	r.board.mu.Unlock()
	if _, err := r.pool.Exec(t.Context(), `update issues set phase = $2, status = $3, linger_until = $4 where key = $1`, issue.key, string(at), status, until); err != nil {
		t.Fatal(err)
	}
	if until != nil {
		read := readIssue(t, r.pool, issue.key)
		enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, issue.key, record.LingerClose{Generation: read.Generation}, *until))
	}
}

func checkerWaitIssue(r *idleWakeRig, key string) idleRigIssue {
	for _, issue := range r.issues {
		if issue.key == key {
			return issue
		}
	}
	r.t.Fatalf("no rig issue %s", key)
	return idleRigIssue{}
}

func checkerWaitOpen(t *testing.T, r *idleWakeRig, issue idleRigIssue, number int) record.ProductionCheck {
	t.Helper()
	// The prompts the role holds before the look's start is queued: its task must be a new one.
	baseline := len(r.agents.prompts(issue.key, string(issue.role)))
	read := readIssue(t, r.pool, issue.key)
	check := openCheck(*read, idleRigHead(issue.key))
	check.OpenedAt = r.clock.Now().Add(time.Duration(number) * time.Microsecond).UTC().Truncate(time.Microsecond)
	check.BoundAt = check.OpenedAt.Add(2 * time.Hour)
	check.LookWakeAt, check.LastWakeAt = &check.OpenedAt, &check.OpenedAt
	check.LookID, check.LookIDOpenedAt, check.LookIDLook = rand.Text(), check.OpenedAt, 1
	check.Generation, check.OpenedGeneration, check.Number, check.Repo = read.Generation, read.Generation, number, liveRepo
	read.Merge = record.Merge{Repo: liveRepo, Number: number, SHA: check.MergeSHA, Head: check.MergeSHA, Base: "main", MergedAt: check.OpenedAt.Add(-time.Minute)}
	putOutboxIssue(t, r.pool, r.records, *read)
	putProductionCheck(t, r.pool, r.records, check)
	row := record.SuperviseRequest{Op: "start", Tree: issue.tree, Role: issue.role, Generation: read.Generation,
		CheckLook: 1, CheckOpenedAt: check.OpenedAt, LookID: check.LookID,
		Task: fmt.Sprintf("Production check of %s. Look 1.\nLook id: %s\n", issue.key, check.LookID)}
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, issue.key, row, r.clock.Now()))
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, issue.key, record.CheckBound{OpenedAt: check.OpenedAt}, check.BoundAt))
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, issue.key, record.CheckLook{Look: 1, OpenedAt: check.OpenedAt}, check.OpenedAt.Add(workflow.CheckLookBound)))
	checkerWaitLook(t, r, check, 1, false, baseline)
	return check
}

func checkerWaitReport(t *testing.T, r *idleWakeRig, issue idleRigIssue, check record.ProductionCheck, verdict string, wake *time.Time) {
	t.Helper()
	seen := r.agents.role(issue.key, string(issue.role))
	status, body := r.api.request(http.MethodPost, "/legion/v1/grants", api.GrantRequest{
		SessionID: seen.Session, Secret: seen.Secret, Tree: issue.tree, Issue: issue.key,
	}, false)
	if status != http.StatusOK {
		t.Fatalf("grant for %s = %d %s", issue.key, status, body)
	}
	var grant api.GrantResponse
	if err := json.Unmarshal(body, &grant); err != nil {
		t.Fatal(err)
	}
	status, body = r.api.request(http.MethodPost, "/legion/v1/handoff/complete", api.HandoffCompleteRequest{
		GrantID: grant.GrantID, CheckOpenedAt: &check.OpenedAt, LookID: check.CurrentLookID(),
		Verdict: verdict, Summary: "production check " + verdict, WakeAt: wake,
	}, false)
	if status != http.StatusOK {
		t.Fatalf("%s report on %s = %d %s", verdict, issue.key, status, body)
	}
	idleRigEventually(t, "the report's role effects to finish on "+issue.key, func() bool {
		var finished bool
		checkerWaitEffectsDue(t, r, issue.key)
		if err := r.pool.QueryRow(t.Context(), `select not exists (select 1 from outbox where issue = $1
			and kind = 'supervise' and payload->>'op' in ('retire_look', 'suspend', 'issue_close'))`, issue.key).Scan(&finished); err != nil {
			t.Fatal(err)
		}
		return finished
	})
}

func checkerWaitClaimDispatch(t *testing.T, d *scratchDispatch, issue, session string) {
	t.Helper()
	status, answer := dispatchAnswerWith(t, d.base, http.MethodPost, "/api/v1/issues/"+issue+"/claim",
		map[string]any{"actor": map[string]string{"kind": "session", "id": session}}, bearing(scratchAgentToken))
	if status != http.StatusOK && status != http.StatusCreated {
		t.Fatalf("claim %s as its checking session = %d %s", issue, status, answer)
	}
}

func checkerWaitSend(t *testing.T, r *idleWakeRig, d *scratchDispatch, issue idleRigIssue, route, message string) {
	t.Helper()
	var status int
	var body string
	switch route {
	case "role":
		status, body = r.listener.publish(map[string]any{"topic": notify.RoleTopicPrefix + string(r.token(issue)), "message": message,
			"source": "agent", "source_session": idleRigSender, "idempotency_key": message})
	case "direct":
		status, body = r.listener.send(map[string]any{"target_session": checkerWaitSession(t, r, issue), "message": message,
			"source": "agent", "source_session": idleRigSender, "idempotency_key": message})
	case "dispatch":
		dispatchCallAs(t, d.base, http.MethodPost, "/api/v1/issues/"+issue.key+"/comments", map[string]any{
			"anchor": map[string]string{"artifact": "spec", "quote": "Keep the saved checking session reachable."}, "body": message,
		}, nil, asPerson)
		return
	default:
		t.Fatalf("unknown checker message route %s", route)
	}
	if status != http.StatusOK && status != http.StatusAccepted {
		t.Fatalf("%s message = %d %s", route, status, body)
	}
}

func checkerWaitReceipt(t *testing.T, r *idleWakeRig, issue idleRigIssue, message, session string) {
	t.Helper()
	checkerWaitDeliveredOnce(t, r, issue, message)
	for _, received := range r.agents.messages(issue.key, string(issue.role)) {
		if strings.Contains(received.Text, message) && received.Session != session {
			t.Fatalf("payload %q reached %q, want saved session %q", message, received.Session, session)
		}
	}
}

// checkerWaitSession is the session issue's role process registered.
func checkerWaitSession(t *testing.T, r *idleWakeRig, issue idleRigIssue) string {
	t.Helper()
	seen := r.agents.role(issue.key, string(issue.role))
	if seen.Session == "" {
		t.Fatalf("%s's role process has registered no session", issue.key)
	}
	return seen.Session
}

// checkerWaitDeliveredOnce waits for message to reach issue's session and requires that it reached
// it exactly once. Every message a session is given reaches it as a frame of the session's one
// consumer, in the order the listener stored them, and the role process records each frame as it
// answers it (idleRigRoleProcess.openDelivery and relayed), a role-lane forward included. So a
// second copy of message is recorded before a message the listener took after it: this sends one
// such message, waits for it, and reads the count then, rather than waiting out a span.
func checkerWaitDeliveredOnce(t *testing.T, r *idleWakeRig, issue idleRigIssue, message string) {
	t.Helper()
	recorded := func(text string) int {
		return idleRigCount(r.agents.messages(issue.key, string(issue.role)), text)
	}
	idleRigEventually(t, "the message reaching the session of "+issue.key, func() bool {
		return recorded(message) >= 1
	})
	// The session's own message count only grows, so each delivery is followed by a message of its
	// own, and the text holds none of message's words, which idleRigCount matches on.
	after := fmt.Sprintf("the rig's next message to %s, its %dth", issue.key, len(r.agents.messages(issue.key, string(issue.role))))
	status, body := r.listener.send(map[string]any{
		"target_session": checkerWaitSession(t, r, issue), "message": after,
		"source": "agent", "source_session": idleRigSender, "idempotency_key": after,
	})
	if status != http.StatusOK {
		t.Fatalf("the message sent to the session of %s after %q answered %d %s, want 200", issue.key, message, status, body)
	}
	idleRigEventually(t, "the message sent to "+issue.key+" after "+message, func() bool {
		return recorded(after) >= 1
	})
	if got := recorded(message); got != 1 {
		t.Fatalf("the session of %s recorded the message %q %d times for the one attempt the listener accepted, want once: %+v",
			issue.key, message, got, r.agents.messages(issue.key, string(issue.role)))
	}
}

// checkerWaitUnchanged requires the check before as it was, and the issue as stored before the
// delivery (stored): its phase, status and generation, and the exact moment its linger ends, read
// back through the same store, so the store's own precision is no difference. Its phase and status
// are also the ones the issue's standing names.
func checkerWaitUnchanged(t *testing.T, r *idleWakeRig, before record.ProductionCheck, stored record.Issue) {
	t.Helper()
	if got := readCheckOpenedAt(t, r.pool, r.records, before); !reflect.DeepEqual(got, before) {
		t.Fatalf("message changed the check, look identity or schedule: %+v -> %+v", before, got)
	}
	issue := checkerWaitIssue(r, before.Issue)
	standing := checkerWaitStandingOf(issue.name)
	at, status := phase.Done, "done"
	if standing == "verifying" {
		at, status = phase.Verifying, "testing"
	}
	got := readIssue(t, r.pool, before.Issue)
	if got.Phase != at || got.Status != status || got.Generation != before.Generation || (got.LingerUntil != nil) != (standing == "lingering") ||
		!checkerWaitSameLifecycle(got, &stored) {
		t.Fatalf("message changed the issue's lifecycle: %+v -> %+v", stored, *got)
	}
}

func checkerWaitSameLifecycle(got, want *record.Issue) bool {
	return got.Phase == want.Phase && got.Status == want.Status && got.Generation == want.Generation &&
		sameInstant(got.LingerUntil, want.LingerUntil)
}

// checkerWaitPauseHeldStart reads whether a pause still holds a supervise start of issue.
// Callers keep the assertion and the diagnostic for their own stage.
func checkerWaitPauseHeldStart(ctx context.Context, pool *store.Pool, issue string) (bool, error) {
	var held bool
	err := pool.QueryRow(ctx, `select exists (select 1 from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and coalesce((payload->>'pause')::bigint, 0) > 0)`, issue).Scan(&held)
	return held, err
}

func checkerWaitDue(t *testing.T, r *idleWakeRig, check record.ProductionCheck, kind string) {
	t.Helper()
	moved, err := r.pool.Exec(t.Context(), `update outbox set next_at = now()
		where issue = $1 and kind = $2 and (payload->>'openedAt')::timestamptz = $3`, check.Issue, kind, check.OpenedAt)
	if err != nil || moved.RowsAffected() != 1 {
		t.Fatalf("bring %s of %s's check opened %s due: %d rows, %v", kind, check.Issue, check.OpenedAt, moved.RowsAffected(), err)
	}
}

// checkerWaitEffectsDue lets the outbox run immediate effects the advanced workflow clock
// queued, including the look's start, its task retirement and the closed issue's cleanup.
// Named timers keep their own driver, and no retry's backoff or live lease is changed.
func checkerWaitEffectsDue(t *testing.T, r *idleWakeRig, issue string) {
	t.Helper()
	clock, advancing := r.clock.(*checkerWaitClock)
	if !advancing || clock.ahead.Load() == 0 {
		return
	}
	if _, err := r.pool.Exec(t.Context(), `update outbox set next_at = now()
		where issue = $1 and attempts = 0 and lease_token = '' and next_at > now() and next_at <= $2
		and kind not in ('check_wake', 'check_look', 'check_bound', 'linger_close')`, issue, clock.Now()); err != nil {
		t.Fatalf("bring the immediate effects of %s due on the outbox's wall clock: %v", issue, err)
	}
}

// checkerWaitLook waits for look of check to stand open, last as asked, under a look id of its
// own, and for that id to reach the checking process in exactly one of the prompts it was given
// after its first baseline ones. baseline is how many prompts the role held before the caller
// queued the look's start or brought its timer due, so a delivery faster than this wait still
// counts and no prompt from before it does. An empty id is no look's, and a new look that kept
// the id of the look before it is refused.
func checkerWaitLook(t *testing.T, r *idleWakeRig, check record.ProductionCheck, look int, last bool, baseline int) record.ProductionCheck {
	t.Helper()
	var got record.ProductionCheck
	idleRigEventually(t, fmt.Sprintf("look %d of %s reaching the checking process in one prompt after its first %d", look, check.Issue, baseline), func() bool {
		checkerWaitEffectsDue(t, r, check.Issue)
		got = readCheckOpenedAt(t, r.pool, r.records, check)
		id := got.CurrentLookID()
		if got.Looks != look || !got.LookOpen || got.Last != last || id == "" {
			return false
		}
		if look > check.Looks && id == check.CurrentLookID() {
			t.Fatalf("look %d of %s's check opened %s kept the id of look %d", look, check.Issue, check.OpenedAt, check.Looks)
		}
		prompts := r.agents.prompts(check.Issue, string(check.Role))
		return len(prompts) >= baseline && idleRigCount(prompts[baseline:], id) == 1
	})
	return got
}

// checkerWaitHeld waits for the lifecycle pass to keep issue's actual pod under reason, the one
// hold the caller's stage names, in a streak that is still running and that the pass counted at
// least twice after this wait began, which is after the stage's own act: a streak that ended, or
// passes counted before the stage, show nothing of it.
func checkerWaitHeld(t *testing.T, r *idleWakeRig, issue idleRigIssue, reason string) {
	t.Helper()
	// The streak of reason still running as the stage begins, if one is, and what it has counted.
	var streak, counted int64
	if err := r.pool.QueryRow(t.Context(), `select coalesce(max(id), 0), coalesce(max(passes), 0) from pod_holds
		where project = $1 and issue = $2 and reason = $3 and not ended`, r.project, issue.key, reason).Scan(&streak, &counted); err != nil {
		t.Fatalf("read the running %s streak of %s's pod: %v", reason, issue.key, err)
	}
	checkerWaitPassUntil(t, r, "a running "+reason+" hold of "+issue.key+"'s actual pod, counted twice in this stage", func() bool {
		if !r.kube.pod(issue.pod) || r.kube.sandbox(issue.pod) == nil {
			t.Fatalf("%s lost its protected pod or Sandbox", issue.key)
		}
		// The durable holds are read without the protected claim's credential: a broken close can
		// suspend that claim before its pod disappears.
		var passes int64
		if err := r.pool.QueryRow(t.Context(), `select coalesce(sum(case when id = $4 then passes - $5 else passes end), 0)::bigint
			from pod_holds where project = $1 and issue = $2 and reason = $3 and not ended`,
			r.project, issue.key, reason, streak, counted).Scan(&passes); err != nil {
			t.Fatalf("read the protected pod's hold records: %v", err)
		}
		return passes >= 2
	}, issue)
	checkerWaitWritten(t, r, issue)
}

// checkerWaitQuiet back-dates every claim of issues past the lifecycle pass's grace
// (leftPodQuietGrace) rather than waiting it out: the pass reads a pod's quiet time off its claim
// rows and nothing else (pods.IdleView.QuietSince), so those rows are the clock the grace is
// measured against.
func checkerWaitQuiet(t *testing.T, r *idleWakeRig, issues ...idleRigIssue) {
	t.Helper()
	keys := make([]string, 0, len(issues))
	for _, issue := range issues {
		keys = append(keys, issue.key)
	}
	if _, err := r.pool.Exec(t.Context(), `update claims set updated_at = now() - interval '30 minutes'
		where project = $1 and issue = any($2)`, r.project, keys); err != nil {
		t.Fatalf("back-date the claims of %v: %v", keys, err)
	}
}

// checkerWaitWritten writes issue's claims now again after a stage's back-dating
// (checkerWaitQuiet). Left in place, the back-dating would be the quiet time every later pass
// reads, and a pass the proof runs for a later stage would close the pod at once; written now,
// that stage's quiet time runs from here, as it runs from a role's last write in production.
func checkerWaitWritten(t *testing.T, r *idleWakeRig, issue idleRigIssue) {
	t.Helper()
	if _, err := r.pool.Exec(t.Context(), `update claims set updated_at = now() where project = $1 and issue = $2`,
		r.project, issue.key); err != nil {
		t.Fatalf("write the claims of %s now again after the back-dating: %v", issue.key, err)
	}
}

// checkerWaitPassUntil runs one lifecycle pass a poll over issues' claims made quiet past its
// grace (checkerWaitQuiet), until done holds.
func checkerWaitPassUntil(t *testing.T, r *idleWakeRig, what string, done func() bool, issues ...idleRigIssue) {
	t.Helper()
	clock := r.clock.(*checkerWaitClock)
	idleRigEventually(t, what, func() bool {
		checkerWaitQuiet(t, r, issues...)
		clock.lifecyclePass(t)
		return done()
	})
}

// checkerWaitKept runs the lifecycle pass twice over issue's claims made quiet past its grace and
// requires that both passes kept issue's pod: the pod and its Sandbox stand with the uids they
// had, no launcher of it stopped or started, its claim is live, and no row of a close of it is
// queued.
func checkerWaitKept(t *testing.T, r *idleWakeRig, issue idleRigIssue) {
	t.Helper()
	clock := r.clock.(*checkerWaitClock)
	pod, sandbox := r.livePodUID(issue), r.kube.uid(issue.pod)
	starts, stops := r.pods.starts(issue.pod), r.pods.stops(issue.pod)
	for range 2 {
		checkerWaitQuiet(t, r, issue)
		clock.lifecyclePass(t)
	}
	var closing bool
	if err := r.pool.QueryRow(t.Context(), `select exists (select 1 from outbox where issue = $1
		and (kind in ('issue_bundle', 'issue_suspend') or kind = 'supervise' and payload->>'op' = 'suspend'))`, issue.key).Scan(&closing); err != nil {
		t.Fatalf("read the close rows of %s: %v", issue.key, err)
	}
	held := r.api.claim(r.token(issue))
	if r.podUID(issue) != pod || r.kube.uid(issue.pod) != sandbox || r.pods.starts(issue.pod) != starts || r.pods.stops(issue.pod) != stops ||
		closing || !idleRigWorking(held.State) {
		t.Fatalf("the lifecycle pass did not keep the pod of %s: pod %q -> %q, Sandbox %q -> %q, pod starts %d -> %d, stops %d -> %d, close queued %t, claim %s by %q",
			issue.key, pod, r.podUID(issue), sandbox, r.kube.uid(issue.pod), starts, r.pods.starts(issue.pod), stops, r.pods.stops(issue.pod),
			closing, held.State, held.SuspendedBy)
	}
	checkerWaitWritten(t, r, issue)
}

// checkerWaitClosed runs the lifecycle pass over issue's claims made quiet past its grace until it
// has closed issue's pod: the pod and its Sandbox gone, every launcher and role process of it
// ended, and the checking claim suspended `released`, which a message starts the same session from
// in a new pod (workflow.CheckWakeOf). The close is no release: the issue holds neither a
// release's mark nor its record, which historical recovery reads.
func checkerWaitClosed(t *testing.T, r *idleWakeRig, issue idleRigIssue) {
	t.Helper()
	starts := r.pods.starts(issue.pod)
	seen := "never read"
	defer func() {
		if t.Failed() {
			t.Logf("the pod of %s, as the close's wait last read it: %s", issue.key, seen)
		}
	}()
	checkerWaitPassUntil(t, r, "the lifecycle pass closing the pod of "+issue.key, func() bool {
		c := r.api.claim(r.token(issue))
		pod, sandbox := r.kube.pod(issue.pod), r.kube.sandbox(issue.pod) != nil
		seen = fmt.Sprintf("claim %s by %q, pod %t, Sandbox %t", c.State, c.SuspendedBy, pod, sandbox)
		if pod || sandbox || c.State != string(supervise.StateSuspended) {
			return false
		}
		// With the pod gone, nothing changes the suspension's source again.
		if c.SuspendedBy != string(supervise.SuspendedByReleased) {
			t.Fatalf("the close of %s's pod suspended its checker by %q, want %q, the source a message starts it again from",
				issue.key, c.SuspendedBy, supervise.SuspendedByReleased)
		}
		return true
	}, issue)
	idleRigEventually(t, "every launcher and role process of the closed pod of "+issue.key+" to end", func() bool {
		return r.pods.stops(issue.pod) == starts
	})
	var marks, releases int
	if err := r.pool.QueryRow(t.Context(), `select (select count(*) from issue_releases where project = $1 and issue = $2),
		(select count(*) from pod_releases where project = $1 and issue = $2)`, r.project, issue.key).Scan(&marks, &releases); err != nil {
		t.Fatalf("read the release rows of %s: %v", issue.key, err)
	}
	if marks != 0 || releases != 0 {
		t.Fatalf("the close of %s's pod wrote %d release marks and %d release records, want none", issue.key, marks, releases)
	}
}

// checkerWaitStarted waits for issue's role to run: its process registered registrations times in
// all, and its claim live.
func checkerWaitStarted(t *testing.T, r *idleWakeRig, issue idleRigIssue, registrations int) {
	t.Helper()
	idleRigEventually(t, fmt.Sprintf("the %s of %s live and registered %d times", issue.role, issue.key, registrations), func() bool {
		return r.agents.role(issue.key, string(issue.role)).Registered >= registrations && idleRigWorking(r.api.claim(r.token(issue)).State)
	})
}

// checkerWaitStartArchitect starts the root architect of issue, a tree root of the rig, as
// admission's promotion starts a tree's architect: a plain start of the role, which the outbox runs
// by creating the claim and spawning it in the issue's pod. It waits for the architect's process to
// register and its claim to be live.
func checkerWaitStartArchitect(t *testing.T, r *idleWakeRig, issue idleRigIssue) idleRigIssue {
	t.Helper()
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, issue.key,
		record.SuperviseRequest{Op: "start", Tree: issue.key, Role: claim.RoleArchitect, Generation: 1}, time.Now()))
	architect := issue
	architect.role = claim.RoleArchitect
	checkerWaitStarted(t, r, architect, 1)
	return architect
}

// checkerWaitClaim is the claim of issue's role as the daemon's store holds it, read without the
// claim's credential: its queued task and the look and the retro its turns serve are what the
// ownership checks compare.
func checkerWaitClaim(t *testing.T, r *idleWakeRig, issue idleRigIssue) supervise.Claim {
	t.Helper()
	var c supervise.Claim
	if err := store.TransactWith(t.Context(), r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		c, err = store.ClaimTx(ctx, tx, r.token(issue))
		return err
	}); err != nil {
		t.Fatalf("read the claim of %s's %s: %v", issue.key, issue.role, err)
	}
	return c
}

// checkerWaitCompetingLooks brings the named looks of two checks of issue due together while the
// role holds the turn it takes on the first look it is sent. The other look waits as the claim's
// stored, queued task, neither prompted nor delivered, while the claim serves the look in that
// turn. Wire prompts are recorded before the serial handler can acknowledge them, with the
// delivery whose turn was running at the read, so an unacknowledged send cannot hide in the queue.
// A message in the held turn reaches the saved session and changes neither the queued task, nor
// the look the claim serves, nor the turn. Once the held turn ends, each look's fresh, nonempty
// id reaches the role in exactly one prompt after the ones it held before. Both deliveries' own
// turns must start and end, and the stored claim must retire the queued task before this answers
// the two checks, in the order given, with their new looks open.
func checkerWaitCompetingLooks(t *testing.T, r *idleWakeRig, issue idleRigIssue, first, second record.ProductionCheck) (record.ProductionCheck, record.ProductionCheck) {
	t.Helper()
	before := r.agents.role(issue.key, string(issue.role))
	baseline := len(before.Prompts)
	wireBaseline := len(before.WirePrompts)
	turnBaseline := len(before.Turns)
	r.agents.setPlan(issue.key, string(issue.role), idleRigPlan{TakeTurn: true, HoldTurn: true, ExitsAsReleasedInProduction: true})
	checkerWaitDue(t, r, first, "check_wake")
	checkerWaitDue(t, r, second, "check_wake")
	var a, b record.ProductionCheck
	idleRigEventually(t, "both competing named looks of "+issue.key+" open under fresh distinct ids", func() bool {
		checkerWaitEffectsDue(t, r, issue.key)
		a = readCheckOpenedAt(t, r.pool, r.records, first)
		b = readCheckOpenedAt(t, r.pool, r.records, second)
		return a.LookOpen && b.LookOpen && a.Looks == first.Looks+1 && b.Looks == second.Looks+1 &&
			a.CurrentLookID() != "" && b.CurrentLookID() != "" && a.CurrentLookID() != first.CurrentLookID() &&
			b.CurrentLookID() != second.CurrentLookID() && a.CurrentLookID() != b.CurrentLookID()
	})
	var held supervise.Claim
	var active, queued record.ProductionCheck
	idleRigEventually(t, "one look's turn held on "+issue.key+" and the competing look durably queued", func() bool {
		checkerWaitEffectsDue(t, r, issue.key)
		held = checkerWaitClaim(t, r, issue)
		if held.State != supervise.StateWorking || held.Pending == nil || !held.Pending.ConfirmedAt.IsZero() {
			return false
		}
		serving := held.ServingCheck()
		active, queued = a, b
		if serving.OpenedAt.Equal(b.OpenedAt) {
			active, queued = b, a
		}
		return serving.OpenedAt.Equal(active.OpenedAt) && serving.Look == active.Looks &&
			held.Pending.CheckLook.OpenedAt.Equal(queued.OpenedAt) && held.Pending.CheckLook.Look == queued.Looks &&
			!held.Pending.Prompted && held.Pending.DeliveredAt.IsZero() && held.Pending.MarkedBy == ""
	})
	if prompts := r.agents.prompts(issue.key, string(issue.role))[baseline:]; idleRigCount(prompts, active.CurrentLookID()) != 1 ||
		idleRigCount(prompts, queued.CurrentLookID()) != 0 {
		t.Fatalf("while the turn of %s's look is held, its role was prompted %d times with that look and %d times with the queued one; want once and never",
			issue.key, idleRigCount(prompts, active.CurrentLookID()), idleRigCount(prompts, queued.CurrentLookID()))
	}
	wirePrompts := func() []idleRigMessage {
		prompts := r.agents.role(issue.key, string(issue.role)).WirePrompts[wireBaseline:]
		for _, prompt := range prompts {
			if !strings.Contains(prompt.Text, a.CurrentLookID()) && !strings.Contains(prompt.Text, b.CurrentLookID()) {
				continue
			}
			if prompt.DuringTurn != "" {
				t.Fatalf("worker-stream prompt %s for delivery %s of %s arrived during the held turn of delivery %s, before its serial handler acknowledged it: %+v",
					prompt.ID, prompt.Delivery, issue.key, prompt.DuringTurn, prompt)
			}
			if prompt.Session != held.Session {
				t.Fatalf("worker-stream prompt %s reached session %q, want saved session %q", prompt.ID, prompt.Session, held.Session)
			}
		}
		return prompts
	}
	message := issue.name + "/competing-looks/held-turn"
	checkerWaitSend(t, r, nil, issue, "role", message)
	checkerWaitReceipt(t, r, issue, message, held.Session)
	after := checkerWaitClaim(t, r, issue)
	if served, serving := after.ServingCheck(), held.ServingCheck(); after.State != supervise.StateWorking ||
		!reflect.DeepEqual(after.Pending, held.Pending) || after.Pending.Prompted ||
		served.Look != serving.Look || !served.OpenedAt.Equal(serving.OpenedAt) || !after.LastTurnStart.Equal(held.LastTurnStart) {
		t.Fatalf("a message in the held turn of %s changed the competing looks' ownership or the turn: %+v -> %+v", issue.key, held, after)
	}
	if prompts := wirePrompts(); idleRigCount(prompts, active.CurrentLookID()) != 1 ||
		idleRigCount(prompts, queued.CurrentLookID()) != 0 {
		t.Fatalf("while the turn of %s's look is held, its worker stream received %d prompts with that look and %d with the queued one; want once and never: %+v",
			issue.key, idleRigCount(prompts, active.CurrentLookID()), idleRigCount(prompts, queued.CurrentLookID()), prompts)
	}
	r.agents.setPlan(issue.key, string(issue.role), idleRigPlan{TakeTurn: true, ExitsAsReleasedInProduction: true})
	idleRigEventually(t, "both fresh look payloads reaching "+issue.key+"'s saved session exactly once and both turns retiring", func() bool {
		wire := wirePrompts()
		role := r.agents.role(issue.key, string(issue.role))
		prompts := role.Prompts[baseline:]
		if idleRigCount(wire, a.CurrentLookID()) != 1 || idleRigCount(wire, b.CurrentLookID()) != 1 ||
			idleRigCount(prompts, a.CurrentLookID()) != 1 || idleRigCount(prompts, b.CurrentLookID()) != 1 {
			return false
		}
		// Prompt counts plus Idle can describe the first turn's end before the queued turn
		// starts. Match both actual turns to the delivery ids on these two confirmed prompts.
		deliveries := make(map[string]bool, 2)
		for _, check := range []record.ProductionCheck{a, b} {
			for _, prompt := range prompts {
				if !strings.Contains(prompt.Text, check.CurrentLookID()) {
					continue
				}
				if prompt.Delivery == "" || deliveries[prompt.Delivery] || prompt.Session != held.Session {
					t.Fatalf("competing look %s has no distinct delivery in the saved session: %+v", check.CurrentLookID(), prompt)
				}
				deliveries[prompt.Delivery] = true
			}
		}
		for delivery := range deliveries {
			starts, ends := 0, 0
			for _, turn := range role.Turns[turnBaseline:] {
				if turn.Delivery != delivery {
					continue
				}
				if turn.Session != held.Session {
					t.Fatalf("look delivery %s ran in session %q, want %q", delivery, turn.Session, held.Session)
				}
				switch turn.Text {
				case "turn_start":
					starts++
				case "turn_end":
					ends++
				}
			}
			if starts > 1 || ends > 1 {
				t.Fatalf("look delivery %s started %d turns and ended %d, want exactly one of each", delivery, starts, ends)
			}
			if starts != 1 || ends != 1 {
				return false
			}
		}
		c := checkerWaitClaim(t, r, issue)
		return c.State == supervise.StateIdle && c.Pending == nil && c.Session == held.Session &&
			c.ServingCheckLook.Look == queued.Looks && c.ServingCheckLook.OpenedAt.Equal(queued.OpenedAt)
	})
	return a, b
}

// sameInstant is whether two optional times are both absent or name the same instant.
func sameInstant(got, want *time.Time) bool {
	if got == nil || want == nil {
		return got == nil && want == nil
	}
	return got.Equal(*want)
}
