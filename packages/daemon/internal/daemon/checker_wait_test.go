package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// checkerWaitClock advances supervision and the workflow engine, not a check's saved schedule.
// The outbox still reads the wall clock, so the proof brings each named timer and its freshly
// queued immediate effects due explicitly. The inherited stillClock timers never fire.
type checkerWaitClock struct {
	stillClock
	ahead atomic.Int64
}

func (c *checkerWaitClock) Now() time.Time { return time.Now().Add(time.Duration(c.ahead.Load())) }

// The actual daemon, listener, Dispatch, launchers and Sandbox runtime keep the checking
// session reachable between looks. A verifying issue keeps its pod; once the workflow has
// left, each message route must independently wake a checker from a real release.
// A queued start or a message mark cannot satisfy the receiver assertions.
func TestAWaitingProductionCheckerReceivesMessagesAndReleasesItsPod(t *testing.T) {
	t.Parallel()
	names := []string{"running-tree"}
	plans := map[string]idleRigPlan{}
	parents := map[string]string{}
	for _, standing := range []string{"verifying", "done", "lingering"} {
		for _, ending := range []string{"pending", "pass", "fail"} {
			name := standing + "-" + ending
			names = append(names, name)
			plans[name] = idleRigPlan{TakeTurn: true, ExitsAsReleasedInProduction: true}
			if standing == "done" {
				parents[name] = "running-tree"
			}
		}
	}
	clock := &checkerWaitClock{}
	var board *scratchDispatch
	rig := newIdleWakeRigWith(t, idleRigOptions{Clock: clock, Parents: parents, BeforeBoot: func(r *idleWakeRig) {
		r.cfg.Projects[r.cfg.Project] = config.Project{ProductionCheck: claim.RoleImplementer}
		r.cfg.ProductionCheckBound = 2 * time.Hour
		board = startScratchDispatchOn(t, scratchDispatchOptions{natsURL: r.natsURL, env: []string{"ENVOY_URL=" + r.listener.url}})
		dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/projects", map[string]any{"key": r.cfg.Project, "name": "Checker wait"}, nil, asPerson)
		for _, issue := range r.issues {
			var made struct {
				Key string `json:"key"`
			}
			dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": r.cfg.Project, "title": issue.name, "spec": "# Checker wait\n\nKeep the saved checking session reachable.\n",
			}, &made, asPerson)
			if made.Key != issue.key {
				t.Fatalf("Dispatch made %s, want the rig's issue %s", made.Key, issue.key)
			}
		}
	}}, plans, names...)

	// Each case is one issue: its own pod, role, checks and Dispatch thread, and each of its waits
	// reads only that issue's rows, pod and messages. The idle rule decides a pod from its own issue
	// and that issue's root alone (pods.IdleView), and the done issues' root stays implementing, so the
	// cases of each stage below run at once (subtestsAtOnce). A stage ends when its last case has,
	// before the clock moves for the next.
	var checksMu sync.Mutex
	checks := map[string]record.ProductionCheck{}
	// waited counts the cases whose released dispatch message the listener held back on its first
	// delivery. Its cap can refuse a few of them a slot when the cases send at once
	// (checkerWaitRedelivery), but not every one: a stage in which none waited no longer checks the
	// agent wait or the hold at all.
	var waited atomic.Int32
	run, wait := subtestsAtOnce(t)
	for _, issue := range rig.issues[1:] {
		run(issue.name, func(t *testing.T) {
			standing, ending, _ := strings.Cut(issue.name, "-")
			checkerWaitStanding(t, rig, issue, standing)
			first := checkerWaitOpen(t, rig, issue, 1)
			var second record.ProductionCheck
			if ending != "pending" {
				second = checkerWaitOpen(t, rig, issue, 2)
			}
			wake := clock.Now().Add(time.Hour).Truncate(time.Microsecond)
			checkerWaitReport(t, rig, issue, first, "pending", &wake)
			if ending != "pending" {
				// The second check's look is still open: a verifying issue's pod is kept for it,
				// and a done or lingering issue's is its close's while the look runs.
				held := workflow.IdleHoldTreeNotLive.String()
				if standing == "verifying" {
					held = workflow.IdleHoldCheckLookOpen.String()
				}
				checkerWaitHeld(t, rig, issue, held)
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
			releasedRoutes := []string{"role", "direct", "dispatch"}
			if standing == "verifying" {
				checkerWaitHeld(t, rig, issue, workflow.IdleHoldVerifying.String())
				releasedRoutes = nil
			}
			for _, route := range releasedRoutes {
				before := rig.agents.role(issue.key, string(issue.role))
				starts := rig.pods.starts(issue.pod)
				rig.awaitReleased(issue)
				idleRigEventually(t, "every launcher and role process of the released pod to end", func() bool {
					return rig.pods.stops(issue.pod) == starts
				})
				if rig.kube.pod(issue.pod) || rig.kube.sandbox(issue.pod) != nil {
					t.Fatal("release relabeled the claim without removing its pod and Sandbox")
				}
				message := issue.name + "/released/" + route
				var redeliver func() bool
				if route == "dispatch" {
					redeliver = checkerWaitRedelivery(t, rig, issue, message)
				}
				checkerWaitSend(t, rig, board, issue, route, message)
				if redeliver != nil && redeliver() {
					waited.Add(1)
				}
				rig.awaitResumed(issue, before.Registered+1)
				checkerWaitReceipt(t, rig, issue, message, kept.Session)
				got := rig.agents.role(issue.key, string(issue.role))
				if len(got.Resumes) != before.Registered+1 || got.Resumes[len(got.Resumes)-1] != kept.SessionFile || got.SessionFile != kept.SessionFile {
					t.Fatalf("%s resumed with argv %v and session file %q, want --resume %q", issue.key, got.Resumes, got.SessionFile, kept.SessionFile)
				}
				if rig.pods.starts(issue.pod) != starts+1 {
					t.Fatalf("%s pod starts = %d, want %d", issue.key, rig.pods.starts(issue.pod), starts+1)
				}
				checkerWaitUnchanged(t, rig, snapshot, stored)
			}
			checksMu.Lock()
			checks[issue.key] = snapshot
			checksMu.Unlock()
			receiver := rig.agents.role(issue.key, string(issue.role))
			encoded, err := json.Marshal(map[string]any{
				"session": receiver.Session, "session_file": receiver.SessionFile, "resumes": receiver.Resumes,
				"messages": receiver.Messages, "turns": receiver.Turns, "lifecycle": rig.releaseRecords(issue),
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("checker wait receiver and release/start trace: %s", encoded)
		})
	}
	wait()
	if !t.Failed() && waited.Load() == 0 {
		t.Fatalf("the listener held back none of the %d released dispatch messages on its first delivery: each was refused a slot by its cap, so no case checked the agent wait or the hold for the session's consumer", len(rig.issues)-1)
	}

	// Two scheduled checks share one role. The second's named look comes due while the role's turn
	// on the first's runs, and its task is published into that turn in the first's place
	// (checkerWaitCompetingLooks). Every other check's named look, and then every check's last
	// look at its bound, is delivered after its own timer, and the shared role's two last looks one
	// at a time.
	issue := rig.issues[1]
	extra := checkerWaitOpen(t, rig, issue, 3)
	wake := clock.Now().Add(time.Hour).Truncate(time.Microsecond)
	checkerWaitReport(t, rig, issue, extra, "pending", &wake)
	checks["extra"] = readCheckOpenedAt(t, rig.pool, rig.records, extra)
	clock.ahead.Store(int64(61 * time.Minute))
	looked := map[string]record.ProductionCheck{}
	if !t.Run("named-looks", func(t *testing.T) {
		run, wait := subtestsAtOnce(t)
		run(issue.name, func(t *testing.T) {
			first, second := checkerWaitCompetingLooks(t, rig, issue, checks[issue.key], checks["extra"])
			checkerWaitReport(t, rig, issue, first, "pending", &first.BoundAt)
			checkerWaitReport(t, rig, issue, second, "pending", &second.BoundAt)
			first, second = readCheckOpenedAt(t, rig.pool, rig.records, first), readCheckOpenedAt(t, rig.pool, rig.records, second)
			checksMu.Lock()
			looked[issue.key], looked["extra"] = first, second
			checksMu.Unlock()
		})
		for key, check := range checks {
			if check.Issue == issue.key {
				continue
			}
			owner := checkerWaitIssue(rig, check.Issue)
			run(owner.name, func(t *testing.T) {
				baseline := len(rig.agents.prompts(check.Issue, string(check.Role)))
				checkerWaitDue(t, rig, check, "check_wake")
				got := checkerWaitLook(t, rig, check, check.Looks+1, false, baseline)
				checkerWaitReport(t, rig, owner, got, "pending", &got.BoundAt)
				got = readCheckOpenedAt(t, rig.pool, rig.records, got)
				checksMu.Lock()
				looked[key] = got
				checksMu.Unlock()
			})
		}
		wait()
	}) {
		return
	}
	checks = looked
	clock.ahead.Store(int64(3 * time.Hour))
	if !t.Run("bounds", func(t *testing.T) {
		run, wait := subtestsAtOnce(t)
		for _, owner := range rig.issues[1:] {
			var owned []record.ProductionCheck
			for _, check := range checks {
				if check.Issue == owner.key {
					owned = append(owned, check)
				}
			}
			if len(owned) == 0 {
				continue
			}
			run(owner.name, func(t *testing.T) {
				for _, check := range owned {
					baseline := len(rig.agents.prompts(check.Issue, string(check.Role)))
					checkerWaitDue(t, rig, check, "check_bound")
					got := checkerWaitLook(t, rig, check, check.Looks+1, true, baseline)
					checkerWaitReport(t, rig, owner, got, "pending", nil)
					closed := readCheckOpenedAt(t, rig.pool, rig.records, got)
					if closed.Open() || closed.Outcome != record.CheckNotRun {
						t.Fatalf("last look = %+v, want closed not_run", closed)
					}
				}
			})
		}
		wait()
	}) {
		return
	}
	if !t.Run("closes", func(t *testing.T) {
		run, wait := subtestsAtOnce(t)
		for _, issue := range rig.issues[1:] {
			run(issue.name, func(t *testing.T) {
				if turns := rig.agents.role(issue.key, string(issue.role)).Turns; len(turns)%2 != 0 {
					t.Fatalf("%s has an unfinished role turn: %+v", issue.key, turns)
				}
				if strings.HasPrefix(issue.name, "lingering-") {
					endLinger(t, rig.pool, issue.key, func(what string, cond func() bool) { idleRigEventually(t, what, cond) })
				}
				if strings.HasPrefix(issue.name, "lingering-") || strings.HasPrefix(issue.name, "done-") {
					idleRigEventually(t, "closed-check tree cleanup of "+issue.key, func() bool {
						checkerWaitEffectsDue(t, rig, issue.key)
						return rig.api.claim(rig.token(issue)).State == string(supervise.StateRetired) && !rig.kube.pod(issue.pod) && rig.kube.sandbox(issue.pod) == nil
					})
				}
			})
		}
		wait()
	}) {
		return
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
		status, body = r.listener.send(map[string]any{"target_session": r.session(issue), "message": message,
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

// idleRigCopyHold is how long the rig's listener holds a copy it left to a session's own consumer
// before it reads whether that consumer took it: cmd/listener's consumerCopyHold, which no
// setting changes. It differs from the rig's agent wait (idleRigAgentWait), so the delay of the
// listener's NAK says which of the two the listener took.
const idleRigCopyHold = 9 * time.Second

// checkerWaitRedelivery observes the listener's answer to this exact Dispatch message on its first
// delivery, which takes one of three paths. On the no-record path the listener answers with its
// delayed NAK of the agent wait, which this checks, and asks JetStream to redeliver the message
// after the server applied that NAK: the listener still takes that path whole, including the first
// wait; only the server's wall-clock wait is driven.
//
// The daemon ends the receiver's process and then sends the clean stop of its session, so until
// that stop reaches the listener the listener can read the session live: it then holds the
// message for the session's consumer, a NAK of idleRigCopyHold, and at the delivery after the hold
// reports the session's agent wake under the message's own key, the consumer of a process that
// ended having taken nothing. Its check is that report, by its key, within idleRigHoldBound; the
// caller's awaitResumed then waits for the role that wake brings back.
//
// Either wait takes a slot of the listener's capped set of messages it holds back
// (cmd/listener's unplaceableDeferralCap), which this rig's cases, sending at once, can fill: a
// first delivery that finds the set full holds nothing, writes the listener's WARN naming the cap
// for that message (idleRigCapRefusalLines), reports the session's wake at once and acknowledges
// the message, since a message held past the cap would keep a slot of the durable's MaxAckPending
// that the cap is there to bound. That path's check is the acknowledgement of the first delivery,
// the listener's record that the cap refused this exact message, and the wake report under the
// message's own key. An acknowledgement the listener did not record as the cap's fails: below the
// cap the message must wait.
//
// The answer is matched to this message alone: the listener's own durable (idleRigListenerDurable),
// the session's agent subject, and the decoded Dispatch event of the comment on this issue whose
// body is message, so neither a hand-off on a subject that also ends in the session nor another
// message that quotes this one is taken for it.
func checkerWaitRedelivery(t *testing.T, r *idleWakeRig, issue idleRigIssue, message string) func() (waited bool) {
	t.Helper()
	conn := testnats.Connect(t, r.natsURL)
	answers, err := conn.SubscribeSync("$JS.ACK.ENVOY_NOTIFICATIONS.>")
	if err != nil {
		t.Fatal(err)
	}
	advisories, err := conn.SubscribeSync("$JS.EVENT.ADVISORY.CONSUMER.MSG_NAKED.ENVOY_NOTIFICATIONS.>")
	if err != nil {
		t.Fatal(err)
	}
	wakes, err := conn.SubscribeSync("notifications.legion.wake")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = answers.Unsubscribe()
		_ = advisories.Unsubscribe()
		_ = wakes.Unsubscribe()
	})
	ctx, cancel := context.WithTimeout(t.Context(), testwait.Remaining(t))
	t.Cleanup(cancel)
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	return func() bool {
		t.Helper()
		stream, err := r.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
		if err != nil {
			t.Fatal(err)
		}
		var first *nats.Msg
		var metadata *nats.MsgMetadata
		var held, decided *listenerwire.Envelope
		idleRigEventually(t, "the listener's answer to the first delivery of "+message+": its agent wait, its hold for the session's consumer, or its wake at once", func() bool {
			answer, err := answers.NextMsg(100 * time.Millisecond)
			if errors.Is(err, nats.ErrTimeout) {
				return false
			}
			if err != nil {
				t.Fatal(err)
			}
			meta, err := (&nats.Msg{Reply: answer.Subject, Sub: answer.Sub}).Metadata()
			if err != nil || !idleRigListenerDurable(meta.Consumer) || meta.NumDelivered != 1 {
				return false
			}
			acked := bytes.Equal(bytes.TrimSpace(answer.Data), []byte("+ACK"))
			if !acked && !bytes.HasPrefix(answer.Data, []byte("-NAK")) {
				return false
			}
			stored, err := stream.GetMsg(t.Context(), meta.Sequence.Stream)
			if err != nil {
				t.Fatalf("read the answered stream message %d: %v", meta.Sequence.Stream, err)
			}
			if stored.Subject != idleRigAgentSubjectPrefix+r.session(issue) {
				return false
			}
			var item listenerwire.Envelope
			if json.Unmarshal(stored.Data, &item) != nil || !checkerWaitIsComment(item, issue, message) {
				return false
			}
			if acked {
				decided = &item
				return true
			}
			var delay struct {
				Delay time.Duration `json:"delay"`
			}
			if err := json.Unmarshal(bytes.TrimSpace(bytes.TrimPrefix(answer.Data, []byte("-NAK"))), &delay); err != nil {
				t.Fatalf("listener NAK for %s = %q: %v", message, answer.Data, err)
			}
			switch delay.Delay {
			case idleRigAgentWait:
			case idleRigCopyHold:
				held = &item
			default:
				t.Fatalf("listener NAK for %s = %q, want the %s agent wait or the %s hold for the session's consumer", message, answer.Data, idleRigAgentWait, idleRigCopyHold)
			}
			first, metadata = answer, meta
			return true
		})
		if held != nil {
			idleRigAwaitCopyWake(t, wakes, r.session(issue), *held, message)
			// LIVE-PATH is a test-only mark of a message the listener held for the session's
			// consumer while it still read the receiver live, which the planted controls count to
			// show the window was exercised.
			t.Logf("LIVE-PATH the listener held %s for the consumer of %s, and its wake for the copy followed", message, r.session(issue))
			return true
		}
		if decided != nil {
			if !idleRigCapRefused(t, r, r.session(issue), decided.EventID) {
				t.Fatalf("the listener acknowledged the first delivery of %s (event %s) with no wait and no hold, and wrote no record that its cap refused that message within %s: below the cap the message must wait the agent wait",
					message, decided.EventID, idleRigHoldBound)
			}
			if _, ok := idleRigAgentWakeOf(t, wakes, r.session(issue), *decided); !ok {
				t.Fatalf("the listener's cap refused the first delivery of %s and acknowledged it, and no wake report keyed on its dedupe key %q followed within %s",
					message, decided.DedupeKey, idleRigHoldBound)
			}
			t.Logf("the listener's set of held messages was full at the first delivery of %s, so it reported the wake of %s at once", message, r.session(issue))
			return false
		}
		// The server emits this advisory while applying the NAK under the consumer lock. Waiting
		// for it prevents the original delayed NAK from landing after our immediate one.
		idleRigEventually(t, "JetStream to apply the delayed NAK of "+message, func() bool {
			advisory, err := advisories.NextMsg(100 * time.Millisecond)
			if errors.Is(err, nats.ErrTimeout) {
				return false
			}
			if err != nil {
				t.Fatal(err)
			}
			var taken struct {
				Consumer   string `json:"consumer"`
				StreamSeq  uint64 `json:"stream_seq"`
				Deliveries uint64 `json:"deliveries"`
			}
			if err := json.Unmarshal(advisory.Data, &taken); err != nil {
				t.Fatalf("decode JetStream's NAK advisory: %v", err)
			}
			return taken.Consumer == metadata.Consumer && taken.StreamSeq == metadata.Sequence.Stream && taken.Deliveries == metadata.NumDelivered
		})
		if err := conn.Publish(first.Subject, []byte("-NAK")); err != nil {
			t.Fatalf("request redelivery of %s: %v", message, err)
		}
		if err := conn.FlushWithContext(ctx); err != nil {
			t.Fatalf("flush the redelivery request for %s: %v", message, err)
		}
		return true
	}
}

// idleRigListenerDurable reports whether consumer is the durable of the rig's own listener, whose
// machine id is idlerig and which runs in the fixed naming mode: bus.ListenerDurable's
// listener-<machine id>.
func idleRigListenerDurable(consumer string) bool {
	return consumer == "listener-idlerig"
}

// checkerWaitIsComment reports whether item, a message the stream stored on a session's agent
// subject, is Dispatch's copy of the comment on issue whose body is message: an envelope whose
// payload is the comment.created event of that issue, carrying that body whole. A hand-off, a role
// forward or another comment that quotes message is none.
func checkerWaitIsComment(item listenerwire.Envelope, issue idleRigIssue, message string) bool {
	var event struct {
		Type     string `json:"type"`
		IssueKey string `json:"issue_key"`
		Payload  struct {
			IssueKey      string `json:"issue_key"`
			Body          string `json:"body"`
			BodyTruncated bool   `json:"body_truncated"`
		} `json:"payload"`
	}
	if json.Unmarshal([]byte(item.Payload), &event) != nil {
		return false
	}
	return event.Type == "comment.created" && event.IssueKey == issue.key && event.Payload.IssueKey == issue.key &&
		event.Payload.Body == message && !event.Payload.BodyTruncated
}

// idleRigCapRefusalLines are the WARN lines the rig's listener writes for a first delivery its
// capped set of held messages has no slot for, before it reports that message's wake at once:
// cmd/listener's consumerCopyUnheldLine, for a copy it would have held for a live session's
// consumer, and its agentWaitUnheldLine, for a message to a session with no record that would have
// waited the agent wait. Each names the message's session and event, with the reason deferral_cap.
var idleRigCapRefusalLines = []string{
	"listener could not hold a copy for its session's consumer",
	"listener could not hold a message for the agent wait",
}

// idleRigCapRefused reports whether the rig's listener wrote, within idleRigHoldBound, one of
// idleRigCapRefusalLines for event on session's agent subject with the reason deferral_cap: the
// listener's own record that its cap, and nothing else, left that message no wait. The line is
// written before the message is decided, so it is in the log by the time its acknowledgement is
// seen, unless the process has yet to flush it.
func idleRigCapRefused(t *testing.T, r *idleWakeRig, session, event string) bool {
	t.Helper()
	return testwait.Holds(min(idleRigHoldBound, testwait.Remaining(t)), testwait.Poll, func() bool {
		data, err := os.ReadFile(r.listener.logs)
		if err != nil {
			t.Fatalf("read the rig listener's log: %v", err)
		}
		for line := range strings.SplitSeq(string(data), "\n") {
			var entry struct {
				Level          string `json:"level"`
				Msg            string `json:"msg"`
				SessionID      string `json:"session_id"`
				EventID        string `json:"event_id"`
				DeliveryStatus string `json:"delivery_status"`
				Reason         string `json:"reason"`
			}
			if json.Unmarshal([]byte(line), &entry) != nil || !slices.Contains(idleRigCapRefusalLines, entry.Msg) {
				continue
			}
			if entry.Level == "WARN" && entry.SessionID == session && entry.EventID == event &&
				entry.DeliveryStatus == "deferral_cap" && entry.Reason == "deferral_cap" {
				return true
			}
		}
		return false
	})
}

// idleRigStoredCopy is the copy of message the stream holds last on session's agent subject: the
// forward a role publish answered 200 stored for the role's holder. A role publish with no payload
// carries its message as the copy's payload summary, so the copy is matched on its stored bytes, as
// checkerWaitRedelivery matches the message it reads, and not on one field.
func idleRigStoredCopy(t *testing.T, r *idleWakeRig, session, message string) listenerwire.Envelope {
	t.Helper()
	stream, err := r.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	stored, err := stream.GetLastMsgForSubject(t.Context(), idleRigAgentSubjectPrefix+session)
	if err != nil {
		t.Fatalf("read the copy the stream holds for %s: %v", session, err)
	}
	var item listenerwire.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil || !strings.Contains(string(stored.Data), message) {
		t.Fatalf("the stream's last message for %s = %s, %v; want the copy of %q", session, stored.Data, err, message)
	}
	return item
}

// idleRigAwaitCopyWake waits for the agent wake report of session the listener raises for copied,
// a copy it held for the session's consumer and found untaken (idleRigAgentWakeOf), and returns
// it. A copy the listener acknowledged with no report fails here.
func idleRigAwaitCopyWake(t *testing.T, wakes *nats.Subscription, session string, copied listenerwire.Envelope, what string) listenerwire.Envelope {
	t.Helper()
	event, ok := idleRigAgentWakeOf(t, wakes, session, copied)
	if !ok {
		t.Fatalf("the listener held %s for the consumer of %s, which it still read live, and no wake report keyed legion.wake.agent.%s.%s followed within %s",
			what, session, session, copied.DedupeKey, idleRigHoldBound)
	}
	return event
}

// idleRigAgentWakeOf waits on wakes, within idleRigHoldBound and the test's own deadline, for the
// agent wake report of session the listener raises for item, a message on the session's agent
// subject, and reports whether it came. Only that report ends the wait: it is keyed on the
// message's own dedupe key (cmd/listener's agentWakeID, legion.wake.agent.<session>.<dedupe key>),
// where a followed topic's report and another message's name the session too.
func idleRigAgentWakeOf(t *testing.T, wakes *nats.Subscription, session string, item listenerwire.Envelope) (listenerwire.Envelope, bool) {
	t.Helper()
	key := "legion.wake.agent." + session + "." + item.DedupeKey
	var event listenerwire.Envelope
	came := testwait.Holds(min(idleRigHoldBound, testwait.Remaining(t)), testwait.Poll, func() bool {
		msg, err := wakes.NextMsg(100 * time.Millisecond)
		if err != nil {
			return false
		}
		if err := json.Unmarshal(msg.Data, &event); err != nil {
			t.Fatal(err)
		}
		return event.DedupeKey == key
	})
	return event, came
}

func checkerWaitReceipt(t *testing.T, r *idleWakeRig, issue idleRigIssue, message, session string) {
	t.Helper()
	idleRigDeliveredOnce(t, r, issue, message)
	for _, received := range r.agents.messages(issue.key, string(issue.role)) {
		if strings.Contains(received.Text, message) && received.Session != session {
			t.Fatalf("payload %q reached %q, want saved session %q", message, received.Session, session)
		}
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
	standing, _, _ := strings.Cut(issue.name, "-")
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

// checkerWaitHeld waits for the idle tick to keep issue's actual pod under reason, the one hold
// the caller's stage names, in a streak that is still running and that the tick counted at least
// twice after this wait began, which is after the stage's own act: a streak that ended, or passes
// counted before the stage, show nothing of it.
func checkerWaitHeld(t *testing.T, r *idleWakeRig, issue idleRigIssue, reason string) {
	t.Helper()
	// The streak of reason still running as the stage begins, if one is, and what it has counted.
	var streak, counted int64
	if err := r.pool.QueryRow(t.Context(), `select coalesce(max(id), 0), coalesce(max(passes), 0) from pod_holds
		where project = $1 and issue = $2 and reason = $3 and not ended`, r.project, issue.key, reason).Scan(&streak, &counted); err != nil {
		t.Fatalf("read the running %s streak of %s's pod: %v", reason, issue.key, err)
	}
	idleRigEventually(t, "a running "+reason+" hold of "+issue.key+"'s actual pod, counted twice in this stage", func() bool {
		r.quietIssues(issue)
		if !r.kube.pod(issue.pod) || r.kube.sandbox(issue.pod) == nil {
			t.Fatalf("%s lost its protected pod or Sandbox", issue.key)
		}
		// Read the same durable holds as release-records without the protected claim's
		// credential: a broken release can retire that claim before its pod disappears.
		var passes int64
		if err := r.pool.QueryRow(t.Context(), `select coalesce(sum(case when id = $4 then passes - $5 else passes end), 0)::bigint
			from pod_holds where project = $1 and issue = $2 and reason = $3 and not ended`,
			r.project, issue.key, reason, streak, counted).Scan(&passes); err != nil {
			t.Fatalf("read the protected pod's hold records: %v", err)
		}
		return passes >= 2
	})
	// The back-dating above is this wait's own: it makes the idle tick weigh the pod, and record
	// its hold, now. Left in place it would also be the clock of the caller's next stage, and the
	// claim of a look that closes after this wait, with nothing written since, would be released
	// at the very next tick. The rows are written now again, so that stage's idle period runs
	// from here, as it runs from a role's last write in production.
	if _, err := r.pool.Exec(t.Context(), `update claims set updated_at = now() where project = $1 and issue = $2`,
		r.project, issue.key); err != nil {
		t.Fatalf("write the claims of %s now again after the hold's back-dating: %v", issue.key, err)
	}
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

// checkerWaitCompetingLooks brings the named look of first due, which the role takes in a turn the
// test holds, and then the named look of second, of the same issue, while that turn runs. The
// second look's task takes the place of the taken one (supervise's queue): it is published into
// that turn at once, naming the delivery it replaces in its payload (Delivery.Replaces), and the
// claim holds it unconfirmed while it serves the first look in that turn. Each task is recorded as
// the session's consumer relays it, with the delivery whose turn was running then. A message in
// the held turn reaches the saved session and changes neither the pending task, nor the look the
// claim serves, nor the turn. Once the held turn ends, the agent takes the other look's task, and
// each look's fresh, nonempty id has reached the role in exactly one task after the ones it held
// before. Both deliveries' own turns must start and end, and the stored claim must retire the
// second task before this answers the two checks, in the order given, with their new looks open.
func checkerWaitCompetingLooks(t *testing.T, r *idleWakeRig, issue idleRigIssue, first, second record.ProductionCheck) (record.ProductionCheck, record.ProductionCheck) {
	t.Helper()
	before := r.agents.role(issue.key, string(issue.role))
	baseline := len(before.Prompts)
	wireBaseline := len(before.WirePrompts)
	turnBaseline := len(before.Turns)
	r.agents.setPlan(issue.key, string(issue.role), idleRigPlan{TakeTurn: true, HoldTurn: true, ExitsAsReleasedInProduction: true})
	var a, b record.ProductionCheck
	// wirePrompts is each task with a look of a or b the session's consumer relayed since the
	// baseline, every one of them in the saved session.
	wirePrompts := func(session string) []idleRigMessage {
		var looks []idleRigMessage
		for _, prompt := range r.agents.role(issue.key, string(issue.role)).WirePrompts[wireBaseline:] {
			if !slices.ContainsFunc([]string{a.CurrentLookID(), b.CurrentLookID()}, func(look string) bool {
				return look != "" && strings.Contains(prompt.Text, look)
			}) {
				continue
			}
			if prompt.Session != session {
				t.Fatalf("the task %s reached session %q, want saved session %q", prompt.ID, prompt.Session, session)
			}
			looks = append(looks, prompt)
		}
		return looks
	}
	// deliveryOf is the delivery of the one relayed task that carries look, "" for none yet.
	deliveryOf := func(prompts []idleRigMessage, look string) string {
		for _, prompt := range prompts {
			if strings.Contains(prompt.Text, look) {
				return prompt.Delivery
			}
		}
		return ""
	}

	// The first look comes due, and the role takes its task in a turn the test holds.
	checkerWaitDue(t, r, first, "check_wake")
	var held supervise.Claim
	idleRigEventually(t, "the first named look of "+issue.key+" open under a fresh id and taken in a held turn", func() bool {
		checkerWaitEffectsDue(t, r, issue.key)
		a = readCheckOpenedAt(t, r.pool, r.records, first)
		if !a.LookOpen || a.Looks != first.Looks+1 || a.CurrentLookID() == "" || a.CurrentLookID() == first.CurrentLookID() {
			return false
		}
		held = checkerWaitClaim(t, r, issue)
		serving := held.ServingCheck()
		return held.State == supervise.StateWorking && held.Pending != nil && !held.Pending.ConfirmedAt.IsZero() &&
			held.Pending.CheckLook.OpenedAt.Equal(a.OpenedAt) && held.Pending.CheckLook.Look == a.Looks &&
			serving.OpenedAt.Equal(a.OpenedAt) && serving.Look == a.Looks
	})
	activeDelivery := held.Pending.ID

	// The second look comes due while that turn runs: its task takes the place of the taken one and
	// is published into the turn.
	checkerWaitDue(t, r, second, "check_wake")
	idleRigEventually(t, "the second named look of "+issue.key+" open under a fresh distinct id and published into the held turn", func() bool {
		checkerWaitEffectsDue(t, r, issue.key)
		b = readCheckOpenedAt(t, r.pool, r.records, second)
		if !b.LookOpen || b.Looks != second.Looks+1 || b.CurrentLookID() == "" || b.CurrentLookID() == second.CurrentLookID() ||
			b.CurrentLookID() == a.CurrentLookID() {
			return false
		}
		held = checkerWaitClaim(t, r, issue)
		serving := held.ServingCheck()
		return held.State == supervise.StateWorking && held.Pending != nil && held.Pending.ConfirmedAt.IsZero() &&
			held.Pending.CheckLook.OpenedAt.Equal(b.OpenedAt) && held.Pending.CheckLook.Look == b.Looks &&
			held.Pending.Replaces == activeDelivery && held.Pending.EventID != "" && !held.Pending.DeliveredAt.IsZero() &&
			serving.OpenedAt.Equal(a.OpenedAt) && serving.Look == a.Looks &&
			deliveryOf(wirePrompts(held.Session), b.CurrentLookID()) == held.Pending.ID
	})
	active, queued := a, b
	checkRelayed := func(when string) {
		t.Helper()
		wire := wirePrompts(held.Session)
		if idleRigCount(wire, active.CurrentLookID()) != 1 || idleRigCount(wire, queued.CurrentLookID()) != 1 {
			t.Fatalf("%s, %s's session was relayed %d tasks with the held turn's look and %d with the other; want each once: %+v",
				when, issue.key, idleRigCount(wire, active.CurrentLookID()), idleRigCount(wire, queued.CurrentLookID()), wire)
		}
		for _, prompt := range wire {
			switch {
			case strings.Contains(prompt.Text, active.CurrentLookID()) && (prompt.DuringTurn != "" || prompt.Replaces != ""):
				t.Fatalf("the held turn's own task %s was relayed during turn %q, replacing %q; want it relayed in no turn, replacing nothing: %+v",
					prompt.Delivery, prompt.DuringTurn, prompt.Replaces, prompt)
			case strings.Contains(prompt.Text, queued.CurrentLookID()) && (prompt.DuringTurn != activeDelivery || prompt.Replaces != activeDelivery):
				t.Fatalf("the other look's task %s was relayed during turn %q, replacing %q; want both the held turn's delivery %s: %+v",
					prompt.Delivery, prompt.DuringTurn, prompt.Replaces, activeDelivery, prompt)
			}
		}
	}
	checkRelayed("while the turn of the first look is held")
	message := issue.name + "/competing-looks/held-turn"
	checkerWaitSend(t, r, nil, issue, "role", message)
	checkerWaitReceipt(t, r, issue, message, held.Session)
	after := checkerWaitClaim(t, r, issue)
	if served, serving := after.ServingCheck(), held.ServingCheck(); after.State != supervise.StateWorking ||
		!reflect.DeepEqual(after.Pending, held.Pending) ||
		served.Look != serving.Look || !served.OpenedAt.Equal(serving.OpenedAt) || !after.LastTurnStart.Equal(held.LastTurnStart) {
		t.Fatalf("a message in the held turn of %s changed the competing looks' ownership or the turn: %+v -> %+v", issue.key, held, after)
	}
	checkRelayed("after a message in the held turn")
	r.agents.setPlan(issue.key, string(issue.role), idleRigPlan{TakeTurn: true, ExitsAsReleasedInProduction: true})
	idleRigEventually(t, "both fresh look payloads reaching "+issue.key+"'s saved session exactly once and both turns retiring", func() bool {
		wire := wirePrompts(held.Session)
		role := r.agents.role(issue.key, string(issue.role))
		prompts := role.Prompts[baseline:]
		if idleRigCount(wire, a.CurrentLookID()) != 1 || idleRigCount(wire, b.CurrentLookID()) != 1 ||
			idleRigCount(prompts, a.CurrentLookID()) != 1 || idleRigCount(prompts, b.CurrentLookID()) != 1 {
			return false
		}
		// Task counts plus Idle can describe the first turn's end before the queued turn
		// starts. Match both actual turns to the delivery ids on these two taken tasks.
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
