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

const (
	idleRigOperatorRetry = "operator-retry"
	idleRigFreshSession  = "fresh-session-retry"
	idleRigQueuedStart   = "queued-phase-start"
)

const idleRigUnownedTeardown = "outbox: released the pod of an issue no role can use; the release suspended no role"

const idleRigUnownedFoundNothing = "outbox: the release found no Sandbox of the issue to release and released nothing"

const (
	idleRigSessionForgotten = "api: a fresh session left the claim's recorded session behind"
	idleRigFreshSessionLeft = "supervise: a fresh session of the agent: its session is left behind and a new agent launched"
)

// A start made after the release of a pod no claim owns makes that pod again, with everything
// the release took: the Sandbox, the pod and its disk. This is INFRA-1341's second release rule
// over the whole daemon — the Sandbox runtime on a fake
// Kubernetes API that starts a real `legion launcher` per pod, scripted role processes and a
// real Envoy listener (idle_rig_test.go says where each part comes from).
//
// Each subtest takes one issue of the rig and runs the same three acts on it: an operator stops
// its one role, which leaves a pod and its reservation (2 CPU and 8 GiB at
// the defaults) with nobody in it; the daemon's own pass releases that pod, changing no claim; and
// one of the starts that build such a pod again is made. The three subtests are the three of them
// the daemon has: the operator's retry, which resumes the claim's recorded session; the same retry
// with `--fresh-session`, which leaves that session behind; and the start the daemon queues for a
// phase worker itself.
//
// Each pass
// asserted on is read twice over: the unowned pod goes, and the rig's other pods — made quiet,
// each holding a live claim ready or idle — stand
// with their claims untouched.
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

func idleRigOtherIssues(rig *idleWakeRig, except idleRigIssue) []idleRigIssue {
	var others []idleRigIssue
	for _, issue := range rig.issues {
		if issue.key != except.key {
			others = append(others, issue)
		}
	}
	return others
}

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

func idleRigIdleCandidatesStand(t *testing.T, rig *idleWakeRig, issues []idleRigIssue) {
	t.Helper()
	broken, inTurn := "", ""
	defer func() {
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

func idleRigReleasable(c api.OperatorClaim) bool {
	return claimHeldIn(c, supervise.StateReady, nil)
}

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
