//go:build testhooks

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type loadHold struct {
	holding atomic.Pointer[string]
	reached chan struct{}
	let     func()
}

func holdIssueLoad(t *testing.T, serving *testServerOptions) *loadHold {
	t.Helper()
	release, let := heldUntilReleased(t)
	hold := &loadHold{reached: make(chan struct{}), let: let}
	reach := sync.OnceFunc(func() { close(hold.reached) })
	serving.testHooks = true
	serving.afterIssueLoad = func(ctx context.Context, key string) {
		held := hold.holding.Load()
		if held == nil || *held != key || !hold.holding.CompareAndSwap(held, nil) {
			return
		}
		reach()
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	return hold
}

func (hold *loadHold) on(key string) { hold.holding.Store(&key) }

func awaitAnswerOrQueueBehindIssuePatch(t *testing.T, rig *legionStatusRig, pid uint32, what string, answered <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	return testwait.UntilPolling(t, 5*time.Millisecond, what+" (what was last read)", func() (*httptest.ResponseRecorder, bool) {
		select {
		case answer := <-answered:
			return answer, true
		default:
		}
		var queued bool
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select exists (
				select 1 from pg_stat_activity a
				where a.datname = current_database() and a.application_name = $2 and a.pid = any(pg_blocking_pids($1::int))
			)`, int64(pid), IssuePatchApplicationName).Scan(&queued); err != nil {
			t.Fatalf("read what blocks backend %d: %v", pid, err)
		}
		return nil, queued
	})
}

// TestWithProvenSessionsAnArchitectsMoveHoldsItsTreeUntilItCommits (R38: custody at commit): in a
// project whose proven sessions are on and that the parent-status rule does not list, the managing
// architect's move of a grandchild under another child of its root is held once it has read the
// grandchild under its locks, and the daemon's publication of a new architect for the root is sent
// beside it on a backend of its own (oneConnectionHandler): that backend must queue behind the
// move's own transaction, and the publication must not answer, until the move is released. The
// move then commits on the architect's custody and the publication follows. The wait ends on the
// publication's answer, which fails the row, or on its backend queueing behind the move; no clock
// bounds it.
func TestWithProvenSessionsAnArchitectsMoveHoldsItsTreeUntilItCommits(t *testing.T) {
	t.Parallel()
	serving := unlistedProject.serving
	hold := holdIssueLoad(t, &serving)
	rig := provenSessionsRigOn(t, serving)
	root := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, root, architectOf(childStatusArchitect))
	middle := rig.issue(t, nil, root, "todo")
	grandchild := rig.issue(t, nil, middle, "in_progress")
	sibling := rig.issue(t, nil, root, "todo")
	architect := rig.provenSession(t, childStatusArchitect)
	publisher, pid := oneConnectionHandler(t, rig.deps)
	caller := newBrokerCaller(t)
	const daemonToken = "the-daemon-token-on-its-own-backend"
	rig.broker.Says(daemonToken, liveDaemonToken(caller.jkt))
	var running sync.WaitGroup
	testcleanup.Add(t, func() {
		hold.let()
		running.Wait()
	})
	hold.on(grandchild)
	moved := make(chan *httptest.ResponseRecorder, 1)
	running.Go(func() {
		moved <- architect.send(t, http.MethodPatch, "/api/v2/issues/"+grandchild, map[string]any{"parent": sibling})
	})
	testwait.Receive(t, "the architect's move to reach its hold, once it has read the grandchild under its locks", hold.reached)
	published := make(chan *httptest.ResponseRecorder, 1)
	running.Go(func() {
		response := httptest.NewRecorder()
		publisher.ServeHTTP(response, caller.presenting(t, http.MethodPut, "/api/v1/issues/"+root+"/role-holders",
			daemonToken, map[string]any{"holders": []issueRoleHolder{architectOf("ses-new-managing-architect")}}))
		published <- response
	})
	early := awaitAnswerOrQueueBehindIssuePatch(t, rig, pid, "the publication's backend to queue behind the architect's move, or the publication to answer", published)
	if early != nil {
		t.Errorf("the publication of a new architect for %s answered %d before its backend queued behind the move, while the architect's move of %s was held after its locks: the move does not hold the root it takes its authority from",
			root, early.Code, grandchild)
	}
	hold.let()
	requireTaken(t, "the architect's move inside its tree", testwait.Receive(t, "the architect's move to answer once released", moved), http.StatusOK)
	(ruleRig{database: rig.database}).requireIssue(t, grandchild, "in_progress", sibling)
	second := early
	if second == nil {
		second = testwait.Receive(t, "the publication to answer once the move committed", published)
	}
	requireTaken(t, "the publication of the new architect", second, http.StatusOK)
}

// TestTurningOnProvenSessionsWaitsForAWriteJudgedWithProofOff (R38: the caller is judged at
// commit): in a project that the parent-status rule does not list and whose proven sessions are
// off, an unproven session naming the managing architect on the shared token clears a Legion
// child's parent and is held once it has read the child under its locks. A person's turn-on of
// proven sessions through the v2 project PATCH, sent on a backend of its own, must queue behind
// that transaction and not answer until the clear is released. (The turn-off test drives the v1
// route.) The clear then commits, the turn-on follows, and the same clear of
// a second child is refused 403 STATUS_WRITE_NOT_PERMITTED. The wait ends on the turn-on's answer,
// which fails the row, or on its backend queueing behind the clear; no clock bounds it.
func TestTurningOnProvenSessionsWaitsForAWriteJudgedWithProofOff(t *testing.T) {
	t.Parallel()
	serving := unlistedProject.serving
	serving.settle = time.Hour
	hold := holdIssueLoad(t, &serving)
	rig := newLegionStatusRigOn(t, serving)
	tree := rig.managedTree(t, workingChild)
	second := rig.managedTree(t, workingChild)
	shared := unprovenArchitect(rig).as
	enabler, pid := oneConnectionHandler(t, rig.deps)
	var running sync.WaitGroup
	testcleanup.Add(t, func() {
		hold.let()
		running.Wait()
	})
	hold.on(tree.child)
	cleared := make(chan *httptest.ResponseRecorder, 1)
	running.Go(func() {
		cleared <- shared.send(t, http.MethodPatch, "/api/v2/issues/"+tree.child, map[string]any{"parent": nil})
	})
	testwait.Receive(t, "the clear to reach its hold, once it has read the child under its locks", hold.reached)
	enabled := make(chan *httptest.ResponseRecorder, 1)
	running.Go(func() {
		enabled <- dispatchRequest(t, enabler, http.MethodPatch, "/api/v2/projects/"+brokerTestProject, map[string]any{"proven_sessions": true}, brokerTestPerson)
	})
	early := awaitAnswerOrQueueBehindIssuePatch(t, rig, pid, "the turn-on's backend to queue behind the clear, or the turn-on to answer", enabled)
	if early != nil {
		t.Errorf("the turn-on of proven sessions answered %d before its backend queued behind the held clear of %s: a write judged with proof off can commit after proof is on",
			early.Code, tree.child)
	}
	hold.let()
	requireTaken(t, "the clear judged with proof off", testwait.Receive(t, "the clear to answer once released", cleared), http.StatusOK)
	(ruleRig{database: rig.database}).requireIssue(t, tree.child, "in_progress", "")
	turnedOn := early
	if turnedOn == nil {
		turnedOn = testwait.Receive(t, "the turn-on to answer once the clear committed", enabled)
	}
	requireTaken(t, "the turn-on of proven sessions", turnedOn, http.StatusOK)
	before := childStatusSnapshotOf(t, rig, second.keys()...)
	requireChildStatusRefusal(t, shared.send(t, http.MethodPatch, "/api/v2/issues/"+second.child, map[string]any{"parent": nil}),
		"STATUS_WRITE_NOT_PERMITTED", "only a person or the project's controller")
	requireChildStatusUnchanged(t, rig, before, second.keys()...)
}

// TestTurningOffProvenSessionsWaitsForAWriteJudgedWithProofOn (R38: one setting for the whole
// judgement): in a project that the parent-status rule does not list, the shared token publishes
// the managing architect on a Legion root while proven sessions are off, and a person then turns
// them on, so that holder is no longer eligible. The architect's park of its working child is held
// once it has read the child under its locks. A person's turn-off, sent on a backend of its own,
// must queue behind the park and not answer until it is released; the released park is judged with
// proof on, by the guard and by both role reads, and is refused 403 STATUS_WRITE_NOT_PERMITTED,
// changing nothing; then the turn-off answers. The wait ends on the turn-off's answer, which fails
// the row, or on its backend queueing behind the park; no clock bounds it.
func TestTurningOffProvenSessionsWaitsForAWriteJudgedWithProofOn(t *testing.T) {
	t.Parallel()
	serving := unlistedProject.serving
	serving.settle = time.Hour
	hold := holdIssueLoad(t, &serving)
	rig := newLegionStatusRigOn(t, serving)
	root := rig.issue(t, []string{"legion"}, "", "in_progress")
	child := rig.issue(t, nil, root, "in_progress")
	requireTaken(t, "the shared token publishes the architect while proven sessions are off", rig.credential(t, legionSharedToken).send(t, http.MethodPut,
		"/api/v2/issues/"+root+"/role-holder-session-set", map[string]any{
			"actor": daemonSessionOf(brokerTestProject), "holders": []issueRoleHolderSetEntry{{Role: "architect", Session: childStatusArchitect}},
		}), http.StatusOK)
	provenSessions := "/api/v1/projects/" + brokerTestProject + "/proven-sessions"
	requireTaken(t, "turn proven sessions on", rig.asPerson(t, http.MethodPut, provenSessions, map[string]any{}), http.StatusOK)
	architect := rig.provenSession(t, childStatusArchitect)
	disabler, pid := oneConnectionHandler(t, rig.deps)
	var running sync.WaitGroup
	testcleanup.Add(t, func() {
		hold.let()
		running.Wait()
	})
	before := childStatusSnapshotOf(t, rig, root, child)
	hold.on(child)
	parked := make(chan *httptest.ResponseRecorder, 1)
	running.Go(func() {
		parked <- architect.send(t, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"status": "backlog"})
	})
	testwait.Receive(t, "the park to reach its hold, once it has read the child under its locks", hold.reached)
	disabled := make(chan *httptest.ResponseRecorder, 1)
	running.Go(func() {
		disabled <- dispatchRequest(t, disabler, http.MethodDelete, provenSessions, nil, brokerTestPerson)
	})
	early := awaitAnswerOrQueueBehindIssuePatch(t, rig, pid, "the turn-off's backend to queue behind the park, or the turn-off to answer", disabled)
	if early != nil {
		t.Errorf("the turn-off of proven sessions answered %d before its backend queued behind the held park of %s", early.Code, child)
	}
	hold.let()
	requireChildStatusRefusal(t, testwait.Receive(t, "the park to answer once released", parked), "STATUS_WRITE_NOT_PERMITTED", "only a person or the project's controller")
	requireChildStatusUnchanged(t, rig, before, root, child)
	turnedOff := early
	if turnedOff == nil {
		turnedOff = testwait.Receive(t, "the turn-off to answer once the park was refused", disabled)
	}
	requireTaken(t, "the turn-off of proven sessions", turnedOff, http.StatusOK)
}

// TestAHeldStatusWriteLeavesIssueCreatesInItsProjectFree (R38's setting lock is its own key): in a
// project that the parent-status rule does not list and whose proven sessions are off, a person's
// status write of a Legion child is held once it has read the child under its locks. A person's
// issue create in the same project, sent on a backend of its own, must answer while the write is
// held: the write's lock on the proven-sessions setting is not the project's owner lock, which the
// create takes for its number. The wait ends on the create's answer or on its backend queueing
// behind the write, which fails the row; no clock bounds it.
func TestAHeldStatusWriteLeavesIssueCreatesInItsProjectFree(t *testing.T) {
	t.Parallel()
	serving := unlistedProject.serving
	serving.settle = time.Hour
	hold := holdIssueLoad(t, &serving)
	rig := newLegionStatusRigOn(t, serving)
	tree := rig.managedTree(t, workingChild)
	creator, pid := oneConnectionHandler(t, rig.deps)
	var running sync.WaitGroup
	testcleanup.Add(t, func() {
		hold.let()
		running.Wait()
	})
	hold.on(tree.child)
	written := make(chan *httptest.ResponseRecorder, 1)
	running.Go(func() {
		written <- rig.credential(t, "a personal token holding person").send(t, http.MethodPatch, "/api/v2/issues/"+tree.child, map[string]any{"status": "testing"})
	})
	testwait.Receive(t, "the status write to reach its hold, once it has read the child under its locks", hold.reached)
	created := make(chan *httptest.ResponseRecorder, 1)
	running.Go(func() {
		created <- dispatchRequest(t, creator, http.MethodPost, "/api/v1/issues", map[string]any{"project": brokerTestProject, "title": "Created beside a held status write", "force": true}, brokerTestPerson)
	})
	answer := awaitAnswerOrQueueBehindIssuePatch(t, rig, pid, "the create to answer, or its backend to queue behind the held status write", created)
	if answer == nil {
		t.Errorf("the issue create queued behind the held status write of %s: a status write holds the project's owner lock", tree.child)
	} else {
		requireTaken(t, "the create beside a held status write", answer, http.StatusCreated)
	}
	hold.let()
	requireTaken(t, "the held status write", testwait.Receive(t, "the status write to answer once released", written), http.StatusOK)
	if answer == nil {
		requireTaken(t, "the create once the status write committed", testwait.Receive(t, "the create to answer", created), http.StatusCreated)
	}
}
