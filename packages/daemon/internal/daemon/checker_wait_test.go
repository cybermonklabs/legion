package daemon

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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

// TestAWaitingProductionCheckerReceivesMessagesAndReleasesItsPod boots the actual daemon,
// listener, Dispatch, launchers and Sandbox runtime. Each route must independently wake a pod
// after a real release. A queued start or a message mark cannot satisfy its receiver assertions.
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

	checks := map[string]record.ProductionCheck{}
	for _, issue := range rig.issues[1:] {
		t.Run(issue.name, func(t *testing.T) {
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
				checkerWaitHeld(t, rig, issue, "tree_not_live", "in_turn")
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
			checkerWaitClaimDispatch(t, board, issue.key, kept.Session)
			for _, route := range []string{"role", "direct", "dispatch"} {
				message := issue.name + "/live/" + route
				checkerWaitSend(t, rig, board, issue, route, message)
				checkerWaitReceipt(t, rig, issue, message, kept.Session)
				if got := rig.agents.role(issue.key, string(issue.role)); got.Registered != kept.Registered {
					t.Fatalf("live delivery restarted %s: registrations %d -> %d", issue.key, kept.Registered, got.Registered)
				}
				checkerWaitUnchanged(t, rig, snapshot)
			}
			for _, route := range []string{"role", "direct", "dispatch"} {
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
				checkerWaitSend(t, rig, board, issue, route, message)
				rig.awaitResumed(issue, before.Registered+1)
				checkerWaitReceipt(t, rig, issue, message, kept.Session)
				got := rig.agents.role(issue.key, string(issue.role))
				if len(got.Resumes) != before.Registered+1 || got.Resumes[len(got.Resumes)-1] != kept.SessionFile || got.SessionFile != kept.SessionFile {
					t.Fatalf("%s resumed with argv %v and session file %q, want --resume %q", issue.key, got.Resumes, got.SessionFile, kept.SessionFile)
				}
				if rig.pods.starts(issue.pod) != starts+1 {
					t.Fatalf("%s pod starts = %d, want %d", issue.key, rig.pods.starts(issue.pod), starts+1)
				}
				checkerWaitUnchanged(t, rig, snapshot)
			}
			checks[issue.key] = snapshot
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

	// Two scheduled checks share one role. Both named looks and both last-bound looks must be
	// delivered, and the receiver's turn trace must alternate start/end rather than overlap.
	issue := rig.issues[1]
	extra := checkerWaitOpen(t, rig, issue, 3)
	wake := clock.Now().Add(time.Hour).Truncate(time.Microsecond)
	checkerWaitReport(t, rig, issue, extra, "pending", &wake)
	checks["extra"] = readCheckOpenedAt(t, rig.pool, rig.records, extra)
	clock.ahead.Store(int64(61 * time.Minute))
	for key, check := range checks {
		checkerWaitDue(t, rig, check, "check_wake")
		got := checkerWaitLook(t, rig, check, check.Looks+1, false)
		owner := checkerWaitIssue(rig, check.Issue)
		checkerWaitReport(t, rig, owner, got, "pending", &got.BoundAt)
		checks[key] = readCheckOpenedAt(t, rig.pool, rig.records, got)
	}
	clock.ahead.Store(int64(3 * time.Hour))
	for _, check := range checks {
		checkerWaitDue(t, rig, check, "check_bound")
		got := checkerWaitLook(t, rig, check, check.Looks+1, true)
		checkerWaitReport(t, rig, checkerWaitIssue(rig, check.Issue), got, "pending", nil)
		closed := readCheckOpenedAt(t, rig.pool, rig.records, got)
		if closed.Open() || closed.Outcome != record.CheckNotRun {
			t.Fatalf("last look = %+v, want closed not_run", closed)
		}
	}
	for _, issue := range rig.issues[1:] {
		turns := rig.agents.role(issue.key, string(issue.role)).Turns
		for i, turn := range turns {
			want := "turn_start"
			if i%2 == 1 {
				want = "turn_end"
			}
			if turn.Text != want {
				t.Fatalf("overlapping role turns on %s: %+v", issue.key, turns)
			}
		}
		if len(turns)%2 != 0 {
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
	checkerWaitLook(t, r, check, 1, false)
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

func checkerWaitReceipt(t *testing.T, r *idleWakeRig, issue idleRigIssue, message, session string) {
	t.Helper()
	idleRigDeliveredOnce(t, r, issue, message)
	for _, received := range r.agents.messages(issue.key, string(issue.role)) {
		if strings.Contains(received.Text, message) && received.Session != session {
			t.Fatalf("payload %q reached %q, want saved session %q", message, received.Session, session)
		}
	}
}

func checkerWaitUnchanged(t *testing.T, r *idleWakeRig, before record.ProductionCheck) {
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
	if got.Phase != at || got.Status != status || got.Generation != before.Generation || (got.LingerUntil != nil) != (standing == "lingering") {
		t.Fatalf("message changed the issue's lifecycle: %+v", got)
	}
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

func checkerWaitLook(t *testing.T, r *idleWakeRig, check record.ProductionCheck, look int, last bool) record.ProductionCheck {
	t.Helper()
	var got record.ProductionCheck
	idleRigEventually(t, fmt.Sprintf("look %d of %s reaching the checking process", look, check.Issue), func() bool {
		checkerWaitEffectsDue(t, r, check.Issue)
		got = readCheckOpenedAt(t, r.pool, r.records, check)
		if got.Looks != look || !got.LookOpen || got.Last != last {
			return false
		}
		for _, prompt := range r.agents.prompts(check.Issue, string(check.Role)) {
			if strings.Contains(prompt.Text, got.CurrentLookID()) {
				return true
			}
		}
		return false
	})
	return got
}

func checkerWaitHeld(t *testing.T, r *idleWakeRig, issue idleRigIssue, reasons ...string) {
	t.Helper()
	idleRigEventually(t, "independent lifecycle hold keeping "+issue.key+"'s actual pod", func() bool {
		r.quietIssues(issue)
		if !r.kube.pod(issue.pod) || r.kube.sandbox(issue.pod) == nil {
			t.Fatalf("%s lost its protected pod or Sandbox", issue.key)
		}
		// Read the same durable holds as release-records without the protected claim's
		// credential: a broken release can retire that claim before its pod disappears.
		var held bool
		if err := r.pool.QueryRow(t.Context(), `select exists (select 1 from pod_holds
			where project = $1 and issue = $2 and reason = any($3) and passes >= 2 and at >= $4)`,
			r.project, issue.key, reasons, time.Now().Add(-time.Hour)).Scan(&held); err != nil {
			t.Fatalf("read the protected pod's hold records: %v", err)
		}
		return held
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
