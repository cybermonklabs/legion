package daemon

import (
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// slotCheckWaits is, by the claim token of an issue's owner, the act told to that owner that waits
// because the launcher of the owner's slot in the issue's pod cannot answer a credential check: an
// owner-step or a merge-forward message whose App is another role's than the owner's own, which
// slotHoldsApp holds on runtime.ErrAwaitsPodUpdate. Such a row holds the pod from its idle release
// (a notice and a merge-forward message are kinds the idle rule waits for), and only a pod whose
// launchers answer the check lets it go on, so the walk opens the pod's update round for it
// (ownerCheckDrift), as it does for a start that waits on a launcher built before the credential
// wait (waitingStartDrift). The row's every ask renews its wait, and any other answer of the check
// ends it. A wait no ask renewed within slotCheckWaitFresh is no wait: its row has ended, or waits
// on something else first. Only the daemon's memory holds it, so a restart forgets every wait, and
// the row's next ask, at most a backoff's cap later, records it again.
type slotCheckWaits struct {
	mu    sync.Mutex
	waits map[claim.Token]slotCheckWait
}

// slotCheckWait is one owner's wait (slotCheckWaits): when its first ask met the launcher that
// cannot check, which the walk dates the wait by (waitBegan), and when its last did.
type slotCheckWait struct {
	since, asked time.Time
}

// slotCheckWaitFresh is how long after its last ask an owner's wait on its slot's launcher still
// stands (slotCheckWaits): twice the cap of the row's backoff (record.RetryBackoffMost), so a row
// that waits on it asks again within the bound whatever its attempts.
const slotCheckWaitFresh = 2 * record.RetryBackoffMost

// asked records an ask of owner's slot at at: waits is whether it met a launcher that cannot answer
// a credential check for an act of another App than the owner's own. Such an ask renews the wait,
// which keeps the moment it began; any other ends it.
func (w *slotCheckWaits) asked(owner claim.Token, waits bool, at time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !waits {
		delete(w.waits, owner)
		return
	}
	if w.waits == nil {
		w.waits = map[claim.Token]slotCheckWait{}
	}
	held, ok := w.waits[owner]
	if !ok {
		held.since = at
	}
	held.asked = at
	w.waits[owner] = held
}

// of is each owner of issue whose wait stands at now (slotCheckWaitFresh), with the moment it
// began, in token order. A wait past the bound is forgotten here.
func (w *slotCheckWaits) of(issue string, now time.Time) []ownerCheckWait {
	w.mu.Lock()
	defer w.mu.Unlock()
	var waits []ownerCheckWait
	for owner, held := range w.waits {
		if key, ok := owner.IssueKey(); !ok || key != issue {
			continue
		}
		if now.Sub(held.asked) > slotCheckWaitFresh {
			delete(w.waits, owner)
			continue
		}
		waits = append(waits, ownerCheckWait{owner: owner, since: held.since})
	}
	slices.SortFunc(waits, func(a, b ownerCheckWait) int { return strings.Compare(string(a.owner), string(b.owner)) })
	return waits
}

// clockNow is the moment of the plan's clock, which the walk dates and judges its waits by, and the
// wall clock where the plan names none, as the daemon's own plan does (supervise.RealClock).
func (s *supervision) clockNow() time.Time {
	if s.plan.clock == nil {
		return time.Now()
	}
	return s.plan.clock.Now()
}

// at is the moment of the outbox's own clock (now), which the waits it records and reads are dated
// by, and the wall clock where a test that builds the outbox by hand leaves it unset.
func (r *outbox) at() time.Time {
	if r.now == nil {
		return time.Now()
	}
	return r.now()
}

// ownerCheckWait is one owner's wait that stands, as slotCheckWaits.of answers it.
type ownerCheckWait struct {
	owner claim.Token
	since time.Time
}

// ownerCheckWaitsOn is each wait of an owner of issue that stands (slotCheckWaits.of) where the
// runtime still says the launcher of the owner's slot in pod, the issue's live pod, answers no
// credential check (runtime.SlotCredentialChecks), with the slot it is read in (waitSlot, the
// owner's own slot, the architect's). It is the one reading of whether an owner's act waits on the
// pod, which the drift (ownerCheckDrift), the date of the waits on the pod (waitBegan) and the
// controller's notice of a wait a decline holds back (ownerCheckWaiters) read, each at now, its own
// reader's clock, which judges how fresh each wait is. A runtime with no pods, and no pod, answer
// none.
func ownerCheckWaitsOn(rt runtime.Runtime, sup *supervisor, issue, pod string, now time.Time) []ownerCheckWait {
	checks, ok := rt.(runtime.SlotCredentialChecks)
	if !ok || pod == "" || sup == nil {
		return nil
	}
	var on []ownerCheckWait
	for _, held := range sup.slotChecks.of(issue, now) {
		live, checking, err := checks.SlotChecksCredential(issue, waitSlot(held.owner, claim.RoleArchitect))
		if err == nil && !checking && live == pod {
			on = append(on, held)
		}
	}
	return on
}

// ownerCheckDrift is a reason of runtime.DriftCredentialCheck for each act told to an owner of
// issue that waits on pod, issue's pod, whose launcher of the owner's slot answers no credential
// check (ownerCheckWaitsOn). It is one of the drifts the daemon decides itself, beside
// waitingStartDrift: such an act's row makes no claim and holds the pod, so nothing else reads the
// pod for it. The kind drains and opens a round at once (runtime.DriftReasons.OpensRound): the
// round asks each role to push first, its read of the workspace keeps a pod that holds work that
// origin does not hold (roundKeeps), and the pod that replaces it has launchers that answer the
// check, so the act's next ask is answered.
func ownerCheckDrift(rt runtime.Runtime, sup *supervisor, issue, pod string, now time.Time) runtime.DriftReasons {
	var reasons runtime.DriftReasons
	for _, held := range ownerCheckWaitsOn(rt, sup, issue, pod, now) {
		reasons = append(reasons, runtime.DriftReason{Kind: runtime.DriftCredentialCheck,
			Text: credentialCheckReason(waitSlot(held.owner, claim.RoleArchitect), pod)})
	}
	return reasons
}

// ownerCheckWaiters is each act told to an owner of issue that waits on pod's launcher of the
// owner's slot, which answers no credential check (ownerCheckWaitsOn), as the controller is told of
// it while a decline holds back the pod's round (tellWaitHeld): under a key of its own, the owner's
// token with ownerCheckWaitKey, so it is told once for each decline and apart from any claim that
// waits; the owner's role, the architect; and how the pod was made, before its launchers answered a
// credential check. The owner's claim runs, so the wait is of its act (podWaiter.act).
func ownerCheckWaiters(rt runtime.Runtime, sup *supervisor, issue, pod string, now time.Time) []podWaiter {
	var waiters []podWaiter
	for _, held := range ownerCheckWaitsOn(rt, sup, issue, pod, now) {
		waiters = append(waiters, podWaiter{key: string(held.owner) + ownerCheckWaitKey, role: claim.RoleArchitect,
			made: "before " + launchersAnsweredCredentialCheck, act: true})
	}
	return waiters
}

// ownerCheckWaitKey ends the key of an owner's act that waits on its slot's launcher
// (ownerCheckWaiters), which a claim token never ends in, so the act is told apart from a wait of
// the same claim.
const ownerCheckWaitKey = "#credential-check"

// launchersAnsweredCredentialCheck is how the words of an owner's act that waits on its slot's
// launcher say the pod was made: the reason of runtime.DriftCredentialCheck the act adds to the
// pod's round (credentialCheckReason), and the controller's notice of the wait (ownerCheckWaiters).
const launchersAnsweredCredentialCheck = "its launchers answered a credential check"

// credentialCheckReason is the text of the reason of runtime.DriftCredentialCheck that
// ownerCheckDrift adds to a round, read as credentialWaitReason is: the owner's slot whose act
// waits, and the pod it waits for.
func credentialCheckReason(slot claim.Agent, pod string) string {
	return "an act of the owner in the slot " + string(slot) + " waits for pod " + pod +
		", built before " + launchersAnsweredCredentialCheck
}
