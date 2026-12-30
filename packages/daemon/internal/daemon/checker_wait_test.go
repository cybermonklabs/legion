package daemon

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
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
)

type checkerWaitClock struct {
	stillClock
	ahead atomic.Int64
}

func (c *checkerWaitClock) Now() time.Time { return time.Now().Add(time.Duration(c.ahead.Load())) }

func TestAWaitingProductionCheckerReceivesMessagesAndRunsEachLook(t *testing.T) {
	t.Parallel()
	testWaitingProductionChecker(t, "done")
}

func TestALingeringProductionCheckerReceivesMessagesAndRunsEachLook(t *testing.T) {
	t.Parallel()
	testWaitingProductionChecker(t, "lingering")
}

func TestAVerifyingProductionCheckerReceivesMessagesAndRunsEachLook(t *testing.T) {
	t.Parallel()
	testWaitingProductionChecker(t, "verifying")
}

func testWaitingProductionChecker(t *testing.T, standing string) {
	t.Helper()
	var seeds []idleRigSeed
	roles := []claim.Role{claim.RoleImplementer}
	parents := map[string]string{}
	if standing == "done" {
		seeds = append(seeds, idleRigSeed{name: "running-tree", roles: roles, withoutTask: true})
	}
	for _, ending := range []string{"pending", "pass", "fail"} {
		name := standing + "-" + ending
		seeds = append(seeds, idleRigSeed{name: name, roles: roles, withoutTask: true})
		if standing == "done" {
			parents[name] = "running-tree"
		}
	}
	clock := &checkerWaitClock{}
	var board *scratchDispatch
	rig := newIdleRigWith(t, idleRigOptions{Clock: clock, Parents: parents, outboxSweep: idleRigTick, BeforeBoot: func(r *idleWakeRig) {
		r.cfg.Projects[r.cfg.Project] = config.Project{ProductionCheck: claim.RoleImplementer}
		r.cfg.ProductionCheckBound = 2 * time.Hour
		if standing == "done" {
			checkerWaitMirrorChildren(t, r, r.issues[1:])
			checkerWaitDelegate(t, r, r.issues[0], r.issues[1:])
		}
		board = startScratchDispatchOn(t, scratchDispatchOptions{natsURL: r.natsURL, env: []string{"ENVOY_URL=" + r.listener.url}})
		dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/projects", map[string]any{"key": r.cfg.Project, "name": "Checker wait"}, nil, asPerson)
		for _, issue := range r.issues {
			var made struct {
				Key string `json:"key"`
			}
			dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": r.cfg.Project, "title": issue.name, "spec": issue.name + "\n", "force": true,
			}, &made, asPerson)
			if made.Key != issue.key {
				t.Fatalf("Dispatch made %s, want the rig's issue %s", made.Key, issue.key)
			}
		}
	}}, seeds...)
	cases := rig.issues
	if standing == "done" {
		rig.awaitChildrenWait(cases[0], cases[1:])
		cases = cases[1:]
	}

	var checksMu sync.Mutex
	checks := map[string]record.ProductionCheck{}
	run, wait := subtestsAtOnce(t)
	for _, issue := range cases {
		run(issue.name, func(t *testing.T) {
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
			checksMu.Lock()
			checks[issue.key] = snapshot
			checksMu.Unlock()
			receiver := rig.agents.role(issue.key, string(issue.role))
			encoded, err := json.Marshal(map[string]any{
				"session": receiver.Session, "session_file": receiver.SessionFile,
				"messages": receiver.Messages, "turns": receiver.Turns,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("checker wait receiver trace: %s", encoded)
		})
	}
	wait()

	var competing idleRigIssue
	if standing == "verifying" {
		competing = cases[0]
		extra := checkerWaitOpen(t, rig, competing, 3)
		wake := clock.Now().Add(time.Hour).Truncate(time.Microsecond)
		checkerWaitReport(t, rig, competing, extra, "pending", &wake)
		checks["extra"] = readCheckOpenedAt(t, rig.pool, rig.records, extra)
	}
	clock.ahead.Store(int64(61 * time.Minute))
	looked := map[string]record.ProductionCheck{}
	if !t.Run("named-looks", func(t *testing.T) {
		run, wait := subtestsAtOnce(t)
		if competing.key != "" {
			run(competing.name, func(t *testing.T) {
				first, second := checkerWaitCompetingLooks(t, rig, competing, checks[competing.key], checks["extra"])
				checkerWaitReport(t, rig, competing, first, "pending", &first.BoundAt)
				checkerWaitReport(t, rig, competing, second, "pending", &second.BoundAt)
				first, second = readCheckOpenedAt(t, rig.pool, rig.records, first), readCheckOpenedAt(t, rig.pool, rig.records, second)
				checksMu.Lock()
				looked[competing.key], looked["extra"] = first, second
				checksMu.Unlock()
			})
		}
		for key, check := range checks {
			if check.Issue == competing.key {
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
		for _, owner := range cases {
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
		for _, issue := range cases {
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
						c := checkerWaitClaim(t, rig, issue)
						return c.State == supervise.StateQueued && c.Locator == nil && !rig.kube.pod(issue.pod) && rig.kube.sandbox(issue.pod) == nil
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

func checkerWaitMirrorChildren(t *testing.T, r *idleWakeRig, children []idleRigIssue) {
	t.Helper()
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, child := range children {
			issue, err := r.records.Issue(ctx, tx, child.key)
			if err != nil {
				return err
			}
			if issue == nil {
				return fmt.Errorf("the rig did not seed child %s", child.key)
			}
			if err := r.records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: issue.Key, Project: issue.Project,
				Seq: issue.LastDispatchSeq, Status: record.Carry(issue.DispatchStatus), Parent: record.Carry(child.tree)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("mirror the waiting parent's children: %v", err)
	}
}

// checkerWaitDelegate writes what a tree holds once it hands work to its children, as Dispatch and the daemon wrote
// it: the tree's plan delegates each child's work by child_issue, which binds the child to that task of its parent;
// the tree's design gate is approved at its latest version; and the tree's architect and every worker of the tree,
// each started after that approval, have been told it (workflow.Engine.putGateTold's BaselineTold and a start's
// baselineTold).
func checkerWaitDelegate(t *testing.T, r *idleWakeRig, parent idleRigIssue, children []idleRigIssue) {
	t.Helper()
	tasks := make([]any, 0, len(children))
	members := []string{parent.key}
	for _, child := range children {
		tasks = append(tasks, map[string]any{
			"id": child.key, "role": string(claim.RoleImplementer), "type": "implementation", "child_issue": child.key, "merges": false,
		})
		members = append(members, child.key)
	}
	r.board.mu.Lock()
	setOnce(r.board.plans, parent.key, "checker-wait-plan-"+parent.key, map[string]any{"generation": 1, "source": "owner", "tasks": tasks})
	r.board.mu.Unlock()
	artifact, approved := "checker-wait-spec-"+parent.key, 1
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutGate(ctx, tx, record.DesignGate{Issue: parent.key, ArtifactID: artifact, LatestVersion: 1, ApprovedVersion: &approved}); err != nil {
			return err
		}
		now := time.Now()
		if err := r.records.BaselineTold(ctx, tx, parent.key, parent.key, now); err != nil {
			return err
		}
		for _, key := range members {
			if err := r.records.BaselineAgentTold(ctx, tx, key, record.ToldAgent{}, parent.key, now); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("record the approved design gate of %s and its told workers: %v", parent.key, err)
	}
	r.board.approve(artifact, approved, 1)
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
		r.board.place(issue.key, status, issue.tree, true)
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
			and kind = 'supervise' and payload->>'op' in ('retire_look', 'issue_close'))`, issue.key).Scan(&finished); err != nil {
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
			"anchor": map[string]string{"artifact": "spec", "quote": issue.name}, "body": message,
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

func checkerWaitDue(t *testing.T, r *idleWakeRig, check record.ProductionCheck, kind string) {
	t.Helper()
	moved, err := r.pool.Exec(t.Context(), `update outbox set next_at = now()
		where issue = $1 and kind = $2 and (payload->>'openedAt')::timestamptz = $3`, check.Issue, kind, check.OpenedAt)
	if err != nil || moved.RowsAffected() != 1 {
		t.Fatalf("bring %s of %s's check opened %s due: %d rows, %v", kind, check.Issue, check.OpenedAt, moved.RowsAffected(), err)
	}
}

func checkerWaitEffectsDue(t *testing.T, r *idleWakeRig, issue string) {
	t.Helper()
	clock, advancing := r.clock.(*checkerWaitClock)
	if !advancing || clock.ahead.Load() == 0 {
		return
	}
	if _, err := r.pool.Exec(t.Context(), `update outbox set next_at = now()
		where issue = $1 and attempts = 0 and lease_token = '' and next_at > now() and next_at <= $2
		and kind not in ('check_wake', 'check_bound', 'linger_close')`, issue, clock.Now()); err != nil {
		t.Fatalf("bring the immediate effects of %s due on the outbox's wall clock: %v", issue, err)
	}
}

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

func checkerWaitCompetingLooks(t *testing.T, r *idleWakeRig, issue idleRigIssue, first, second record.ProductionCheck) (record.ProductionCheck, record.ProductionCheck) {
	t.Helper()
	before := r.agents.role(issue.key, string(issue.role))
	baseline := len(before.Prompts)
	wireBaseline := len(before.WirePrompts)
	turnBaseline := len(before.Turns)
	r.agents.setPlan(issue.key, string(issue.role), idleRigPlan{TakeTurn: true, HoldTurn: true})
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
	r.agents.setPlan(issue.key, string(issue.role), idleRigPlan{TakeTurn: true})
	idleRigEventually(t, "both fresh look payloads reaching "+issue.key+"'s saved session exactly once and both turns retiring", func() bool {
		wire := wirePrompts()
		role := r.agents.role(issue.key, string(issue.role))
		prompts := role.Prompts[baseline:]
		if idleRigCount(wire, a.CurrentLookID()) != 1 || idleRigCount(wire, b.CurrentLookID()) != 1 ||
			idleRigCount(prompts, a.CurrentLookID()) != 1 || idleRigCount(prompts, b.CurrentLookID()) != 1 {
			return false
		}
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

func sameInstant(got, want *time.Time) bool {
	if got == nil || want == nil {
		return got == nil && want == nil
	}
	return got.Equal(*want)
}
