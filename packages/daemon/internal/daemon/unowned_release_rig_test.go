package daemon

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The issues of this rig, one pod each and one per subtest: each subtest has its own issue's pod
// released and made again, so no subtest reads a pod another one drove. They are launched and
// released one rig boot at a time, because this rig is the whole daemon over nine processes and
// a boot of it per subtest is three of them.
const (
	idleRigOperatorRetry = "operator-retry"
	idleRigFreshSession  = "fresh-session-retry"
	idleRigQueuedStart   = "queued-phase-start"
)

// idleRigUnownedTeardown is what the daemon logs once the teardown of a pod no role can use has
// taken that pod (outbox.releaseIssue).
const idleRigUnownedTeardown = "outbox: released the pod of an issue no role can use; the release suspended no role"

// idleRigUnownedFoundNothing is what the daemon logs in its place when the runtime found no
// Sandbox of the issue to release, and the teardown took nothing (outbox.releaseIssue).
const idleRigUnownedFoundNothing = "outbox: the release found no Sandbox of the issue to release and released nothing"

// idleRigSessionForgotten is what the daemon logs when a retry in a new session drops the session
// a failed claim recorded, before the restart that brings that claim back in a new one (api's
// retryStart), and idleRigFreshSessionLeft what it logs when a fresh session leaves the session a
// claim that runs nothing or runs an agent recorded behind, before it launches the claim in a new
// one (supervise's freshSessionOf): a queued claim, which a stop leaves, takes the second. The
// rig's role process derives its session id from its pod and its role, so the id a relaunched
// process registers is the same string either way: these lines and the claim's own record are
// what tell a retry that resumed the recorded session from one that left it behind.
const (
	idleRigSessionForgotten = "api: a fresh session left the claim's recorded session behind"
	idleRigFreshSessionLeft = "supervise: a fresh session of the agent: its session is left behind and a new agent launched"
)

// A start made after the release of a pod no claim owns makes that pod again, with everything
// the release took: the Sandbox, the pod and its disk. This is INFRA-1341's second release rule
// over the whole daemon — the idle wake rig (newIdleWakeRig), the Sandbox runtime on a fake
// Kubernetes API that starts a real `legion launcher` per pod, scripted role processes and a
// real Envoy listener (idle_rig_test.go says where each part comes from).
//
// Each subtest takes one issue of the rig and runs the same three acts on it: an operator stops
// its one role, which ends its session and leaves the claim queued, and a pod and its reservation
// (2 CPU and 8 GiB at the defaults) with nobody in it; the daemon's own pass releases that pod,
// changing no claim; and
// one of the starts that build such a pod again is made. The three subtests are the three of them
// the daemon has: the operator's retry, which resumes the claim's recorded session; the same retry
// with `--fresh-session`, which leaves that session behind; and the start the daemon queues for a
// phase worker itself. Each pass asserted on is read twice over: the unowned pod goes, and the
// rig's other pods — made quiet, each holding a live claim ready or idle — stand with their claims
// untouched.
func TestAStartAfterTheReleaseOfAnIssueWithNoLiveClaimMakesThePodAgain(t *testing.T) {
	t.Parallel()
	rig := newIdleWakeRig(t, nil, idleRigOperatorRetry, idleRigFreshSession, idleRigQueuedStart)

	t.Run("TheOperatorsRetryMakesThePodAgainInTheClaimsOwnSession", func(t *testing.T) {
		issue := rig.issue(idleRigOperatorRetry)
		token := rig.token(issue)
		started, registered := rig.pods.starts(issue.pod), rig.agents.role(issue.key, string(issue.role)).Registered
		session := rig.api.claim(token).Session
		if session == "" {
			t.Fatalf("%s's claim records no session before its role is stopped; there is nothing for the retry to resume", issue.key)
		}
		rig.stopRole(issue)

		releasedWithNoLiveClaim(t, rig, issue)

		rig.retry(issue, false)
		idleRigPodMadeAgain(t, rig, issue, registered+1)

		if made := rig.pods.starts(issue.pod); made != started+1 {
			t.Errorf("the pod of %s has been started %d times, want the %d it had and the one the retry made", issue.key, made, started+1)
		}
		// The claim's own recorded session, the one the stop left on it: a plain retry resumes
		// it, and nothing dropped it. The process that registered reports the same, which is the
		// session the pod is running.
		if got := rig.api.claim(token).Session; got != session {
			t.Errorf("%s's claim records session %q after the retry, want the %q it recorded before its pod was released", issue.key, got, session)
		}
		if got := rig.agents.role(issue.key, string(issue.role)).Session; got != session {
			t.Errorf("%s's role registered session %q, want the claim's own %q", issue.key, got, session)
		}
		for _, forgot := range []string{idleRigSessionForgotten, idleRigFreshSessionLeft} {
			if forgotten := rig.logged(forgot, map[string]string{"claim": string(token)}); forgotten != 0 {
				t.Errorf("the daemon logged %q of %s %d times, want none: a retry without --fresh-session resumes the recorded session", forgot, token, forgotten)
			}
		}
	})

	t.Run("TheOperatorsFreshSessionRetryMakesThePodAgainInANewSession", func(t *testing.T) {
		issue := rig.issue(idleRigFreshSession)
		token := rig.token(issue)
		started, registered := rig.pods.starts(issue.pod), rig.agents.role(issue.key, string(issue.role)).Registered
		session := rig.api.claim(token).Session
		if session == "" {
			t.Fatalf("%s's claim records no session before its role is stopped; there is none for --fresh-session to leave behind", issue.key)
		}
		rig.stopRole(issue)

		releasedWithNoLiveClaim(t, rig, issue)

		rig.retry(issue, true)
		idleRigPodMadeAgain(t, rig, issue, registered+1)

		if made := rig.pods.starts(issue.pod); made != started+1 {
			t.Errorf("the pod of %s has been started %d times, want the %d it had and the one the retry made", issue.key, made, started+1)
		}
		// What makes it a new session is the record: the fresh session left the session the claim
		// recorded behind before it launched anything, and the process the start made recorded its
		// own. The id itself cannot say so here — this rig's role process derives it from its pod
		// and its role (idleRigRoleProcess), so a pod of the same claim registers the same string
		// whether it resumed or spawned — and the line the daemon wrote when it left the one the
		// claim held behind is what can. The stopped claim is queued, so the machine's own fresh
		// session leaves it (idleRigFreshSessionLeft).
		if forgotten := rig.logged(idleRigFreshSessionLeft,
			map[string]string{"claim": string(token), "session": session}); forgotten != 1 {
			t.Errorf("the daemon left %s's recorded session %s behind %d times, want the once --fresh-session leaves it",
				token, session, forgotten)
		}
		registration := rig.agents.role(issue.key, string(issue.role)).Session
		if got := rig.api.claim(token).Session; got == "" || got != registration {
			t.Errorf("%s's claim records session %q, want the %q the process the start made registered", issue.key, got, registration)
		}
	})

	t.Run("TheDaemonsOwnPhaseStartMakesThePodAgain", func(t *testing.T) {
		issue := rig.issue(idleRigQueuedStart)
		token := rig.token(issue)
		started, registered := rig.pods.starts(issue.pod), rig.agents.role(issue.key, string(issue.role)).Registered
		rig.stopRole(issue)

		releasedWithNoLiveClaim(t, rig, issue)

		// The other start that makes such a pod again: the row the daemon queues for a phase
		// worker, written through the record store the daemon writes it through. It is queued
		// after the release and not before, because a row waiting for delivery to a role of the
		// issue is a conjunct of the rule itself (workflow.IdleHoldUnownedDelivery), save a start
		// that waits for its pod, which the next pod serves — a release taken under any other
		// start would leave it to find its pod gone — so the start of a pod this rule released is
		// a start made after it, or one that waited for that pod.
		enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, issue.key, record.SuperviseRequest{
			Op: "start", Tree: issue.key, Role: issue.role, Generation: 1, Phase: phase.Implementing,
			Task: "Continue " + issue.key + ". Phase: implementing.",
		}, time.Now().UTC()))

		idleRigPodMadeAgain(t, rig, issue, registered+1)

		if made := rig.pods.starts(issue.pod); made != started+1 {
			t.Errorf("the pod of %s has been started %d times, want the %d it had and the one the start made", issue.key, made, started+1)
		}
		if got := rig.api.claim(token).Session; got == "" {
			t.Errorf("%s's claim records no session after the start, want the one its role registered", issue.key)
		}
	})

	rig.kube.requireServed(t)
}

// releasedWithNoLiveClaim is the pass each subtest asserts on: the daemon's own tick releases the
// pod of the issue whose claim is stopped, and the rig's other pods — each holding a live claim
// ready or idle — stand as they were.
//
// The order is the whole of what it reads. The other pods are waited for as pods that stand quiet
// first, because a pod in a turn stands for a reason of its own; the count of the line the daemon
// logs at each pass's end is taken after that wait, so the lines read after the release belong to
// the passes that made it. The teardown's own line is written only after the runtime has deleted
// the pod, its Sandbox and its disk (the outbox's ReleaseIssue, then its line), which is what the
// release wait reads, so the line is waited for rather than read once: read at once, a release
// that has deleted everything and not yet written its line reads as no release at all, which a
// loaded run of the whole package met. Two pass lines more are waited for too: the outbox's own
// goroutine does the teardown, so the pass that marked the release can log its end after the
// teardown's line, and the pass after it read the pods with the release done.
func releasedWithNoLiveClaim(t *testing.T, rig *idleWakeRig, issue idleRigIssue) {
	t.Helper()
	others := idleRigOtherIssues(rig, issue)
	idleRigAwaitIdleCandidates(t, rig, others)
	passes := rig.logged(idleRigUnownedPass, nil)
	teardowns := rig.logged(idleRigUnownedTeardown, map[string]string{"issue": issue.key})

	rig.awaitUnownedReleased(issue)
	idleRigEventually(t, "the daemon's line of the teardown of "+issue.key+"'s pod", func() bool {
		return rig.logged(idleRigUnownedTeardown, map[string]string{"issue": issue.key}) > teardowns
	})

	if now := rig.logged(idleRigUnownedTeardown, map[string]string{"issue": issue.key}); now != teardowns+1 {
		t.Errorf("the daemon logged the teardown of %s's pod %d times, want the %d it had and this release's one",
			issue.key, now, teardowns+1)
	}
	idleRigEventually(t, "two passes of the release of the pods no claim owns after the release of "+issue.key+"'s pod (its line \""+idleRigUnownedPass+"\")", func() bool {
		return rig.logged(idleRigUnownedPass, nil) > passes+1
	})
	idleRigIdleCandidatesStand(t, rig, others)
}

// idleRigOtherIssues is every issue of the rig but one.
func idleRigOtherIssues(rig *idleWakeRig, except idleRigIssue) []idleRigIssue {
	var others []idleRigIssue
	for _, issue := range rig.issues {
		if issue.key != except.key {
			others = append(others, issue)
		}
	}
	return others
}

// idleRigAwaitIdleCandidates waits until each of these pods stands quiet (idleRigCandidate). It is
// a wait and not a reading because a role the start of an earlier subtest brought back holds the
// task that start gave it until the turn of that task ends. The claim reads ready while the task
// still waits for its delivery, which needs the role's process to answer on the worker stream: in
// a loaded run its `negotiate_protocol` missed its deadline, and the task reached the role five
// seconds after the claim read ready.
func idleRigAwaitIdleCandidates(t *testing.T, rig *idleWakeRig, issues []idleRigIssue) {
	t.Helper()
	stood := "never read"
	defer func() {
		if t.Failed() {
			t.Logf("the rig's other pods, as the wait last read them: %s", stood)
		}
	}()
	idleRigEventually(t, "the rig's other pods standing as pods the idle release would take", func() bool {
		claims := rig.api.claims()
		for _, issue := range issues {
			if candidate, _, read := idleRigCandidate(t, rig, claims, issue); !candidate {
				stood = read
				return false
			}
		}
		return true
	})
}

// idleRigIdleCandidatesStand reads that each of those pods stands as the wait above left it: the
// pass released the pod no role can use and left every pod a live claim holds alone.
//
// A phase task can reach a ready claim after the candidates wait. Wait only for that turn, owed
// or running, to end. A missing pod or Sandbox, or any state other than ready, idle or working,
// is a failure even on the first reading.
func idleRigIdleCandidatesStand(t *testing.T, rig *idleWakeRig, issues []idleRigIssue) {
	t.Helper()
	broken, inTurn := "", ""
	defer func() {
		// Each poll clears inTurn, and a poll that holds reads it empty, so a reading is left
		// here only by a wait that gave up.
		if broken == "" && inTurn != "" {
			t.Logf("the rig's other pods in a turn, as the wait last read them: %s", inTurn)
		}
	}()
	idleRigEventually(t, "the rig's other pods standing ready or idle, holding no task, after the release", func() bool {
		claims := rig.api.claims()
		inTurn = ""
		for _, issue := range issues {
			switch candidate, turn, read := idleRigCandidate(t, rig, claims, issue); {
			case candidate:
			case turn:
				if inTurn != "" {
					inTurn += "; "
				}
				inTurn += read
			default:
				broken = read
				return true
			}
		}
		return inTurn == ""
	})
	if broken != "" {
		t.Errorf("after the release %s, want the claim ready or idle holding no task, in the pod it stood in: a live claim owns the pod",
			broken)
	}
}

// idleRigCandidate is whether the issue's pod stands quiet, and what it read: a live claim ready
// or idle that holds no task (api.OperatorClaim.Pending, held from its queueing until the turn it
// starts ends), standing in its pod and its Sandbox. inTurn is whether the pod stands with a turn
// owed or running instead: the claim working, or ready or idle holding a task.
func idleRigCandidate(t *testing.T, rig *idleWakeRig, claims []api.OperatorClaim, issue idleRigIssue) (candidate, inTurn bool, read string) {
	t.Helper()
	listed := listedClaim(t, claims, rig.token(issue))
	pod, sandbox := rig.kube.pod(issue.pod), rig.kube.sandbox(issue.pod) != nil
	task := "no task"
	if listed.Pending != nil {
		task = fmt.Sprintf("task %s, queued %s", listed.Pending.ID, listed.Pending.QueuedAt.Format(time.RFC3339Nano))
	}
	read = fmt.Sprintf("%s is %s (inTurn %t) holding %s, with pod %t and sandbox %t", issue.key, listed.State, listed.InTurn, task, pod, sandbox)
	standing := pod && sandbox
	releasable := idleRigReleasable(listed)
	candidate = standing && releasable && listed.Pending == nil
	inTurn = standing && (claimHeldIn(listed, supervise.StateWorking, nil) || (releasable && listed.Pending != nil))
	return candidate, inTurn, read
}

// idleRigReleasable is whether a claim is an agent waiting for work or one between turns, ready or
// idle, which the operator's view serves as one word out of a turn. Every other live state is a
// process in a turn or a launch.
func idleRigReleasable(c api.OperatorClaim) bool {
	return claimHeldIn(c, supervise.StateReady, nil)
}

// idleRigPodMadeAgain waits for the start to have made the issue's pod again: the same Sandbox,
// the same pod and a disk, with the role registered for the registrations-th time and its claim
// live. The pod's name is the claim's (sandbox.SandboxName), so a pod made again is the pod
// whose name the release deleted.
func idleRigPodMadeAgain(t *testing.T, rig *idleWakeRig, issue idleRigIssue, registrations int) {
	t.Helper()
	token := rig.token(issue)
	defer func() {
		if t.Failed() {
			t.Log(rig.diagnose())
		}
	}()
	idleRigEventually(t, "the pod of "+issue.key+" made again with its role registered", func() bool {
		return rig.agents.role(issue.key, string(issue.role)).Registered >= registrations &&
			idleRigWorking(rig.api.claim(token))
	})
	if !rig.kube.pod(issue.pod) || rig.kube.sandbox(issue.pod) == nil || !rig.kube.disk(issue.pod) {
		t.Fatalf("%s's role is registered again with pod %t, sandbox %t, disk %t; want the Sandbox, the pod and the disk the release took all made again",
			issue.key, rig.kube.pod(issue.pod), rig.kube.sandbox(issue.pod) != nil, rig.kube.disk(issue.pod))
	}
}

// stopRole stops the issue's role as an operator does — POST
// /legion/v1/operator/claims/{token}/stop, which `legion claims stop` posts — and waits until
// the claim reads queued holding no process. That leaves the pod this rule is for: its one
// claim runs nothing, and nothing of the daemon's starts that worker again until a boot of the
// daemon, which starts a queued claim that owns its issue's phase. The pod, its disk and its
// Sandbox stand, with the pod's reservation (2 CPU and 8 GiB at the defaults) held and nobody in
// them, which is what the release takes.
func (r *idleWakeRig) stopRole(issue idleRigIssue) {
	r.t.Helper()
	token := r.token(issue)
	status, body := r.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil, true)
	if status != http.StatusOK && status != http.StatusAccepted {
		r.t.Fatalf("the operator's stop of %s = %d %s", token, status, body)
	}
	idleRigEventually(r.t, "the stopped role of "+issue.key+" recording no process", func() bool {
		stopped := r.api.claim(token)
		return claimHeldIn(stopped, supervise.StateQueued, nil) && stopped.Locator == nil
	})
	if !r.kube.pod(issue.pod) || r.kube.sandbox(issue.pod) == nil {
		r.t.Fatalf("the pod of %s reads pod %t and sandbox %t after its role was stopped, want the pod a stop leaves standing with nobody in it",
			issue.key, r.kube.pod(issue.pod), r.kube.sandbox(issue.pod) != nil)
	}
}
