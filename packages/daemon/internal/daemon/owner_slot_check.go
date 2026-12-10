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
// slotHoldsApp holds on runtime.ErrAwaitsPodUpdate. Each wait belongs to the pod whose launcher
// answered no check: the live pod the runtime named for the owner's slot at the ask
// (runtime.SlotCredentialChecks, waitPod). Such a row holds the pod from its idle release (a notice
// and a merge-forward message are kinds the idle rule waits for), and only a pod whose launchers
// answer the check lets it go on, so the walk opens that pod's update round for it
// (ownerCheckDrift), as it does for a start that waits on a launcher built before the credential
// wait. The pod that replaces it carries none of its waits: a wait counts only on its own pod. The
// row's every ask renews its wait, and any other answer of the check ends it. A wait no ask
// renewed within slotCheckWaitFresh is no wait: its row has ended, or waits on something else
// first. Only the daemon's memory holds it, so a restart forgets every wait, and the row's next
// ask, at most a backoff's cap later, records it again.
type slotCheckWaits struct {
	mu    sync.Mutex
	waits map[claim.Token]slotCheckWait
}

// slotCheckWait is one owner's wait (slotCheckWaits): pod, the uid of the pod whose launcher of the
// owner's slot answered no check; when the first ask that met that launcher was made, which the
// walk dates the wait by (waitBegan); and when the last was.
type slotCheckWait struct {
	pod          string
	since, asked time.Time
}

// ownerCheckWait is one owner's wait that stands, as slotCheckWaits.of answers it: the owner, the
// pod the wait belongs to, and when it began.
type ownerCheckWait struct {
	owner claim.Token
	pod   string
	since time.Time
}

// slotCheckWaitFresh is how long after its last ask an owner's wait on its slot's launcher still
// stands (slotCheckWaits): twice the cap of the row's backoff (record.RetryBackoffMost), so a row
// that waits on it asks again within the bound whatever its attempts.
const slotCheckWaitFresh = 2 * record.RetryBackoffMost

// launchersAnsweredCredentialCheck is how the words of an owner's act that waits on its slot's
// launcher say the pod was made: the reason of runtime.DriftCredentialCheck the act adds to the
// pod's round (credentialCheckReason).
const launchersAnsweredCredentialCheck = "its launchers answered a credential check"

// asked records an ask of owner's slot at at that met a launcher of pod, the live pod the runtime
// named for the slot, that cannot answer a credential check, for an act of another App than the
// owner's own. It renews a wait on the same pod, which keeps the moment it began; a wait recorded
// on another pod is replaced by one on pod that begins at at.
func (w *slotCheckWaits) asked(owner claim.Token, pod string, at time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.waits == nil {
		w.waits = map[claim.Token]slotCheckWait{}
	}
	held, found := w.waits[owner]
	if !found || held.pod != pod {
		held = slotCheckWait{pod: pod, since: at}
	}
	held.asked = at
	w.waits[owner] = held
}

// answered ends owner's wait: an ask of its slot met a launcher that answers the check, or was for
// an act of the owner's own App, which waits for no check.
func (w *slotCheckWaits) answered(owner claim.Token) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.waits, owner)
}

// of is each owner of issue whose wait stands at now (slotCheckWaitFresh), with the moment it
// began, in token order. A wait past the bound is forgotten here, whichever issue it is of.
func (w *slotCheckWaits) of(issue string, now time.Time) []ownerCheckWait {
	w.mu.Lock()
	defer w.mu.Unlock()
	var waits []ownerCheckWait
	for token, held := range w.waits {
		if now.Sub(held.asked) > slotCheckWaitFresh {
			delete(w.waits, token)
			continue
		}
		if key, ok := token.IssueKey(); ok && key == issue {
			waits = append(waits, ownerCheckWait{owner: token, pod: held.pod, since: held.since})
		}
	}
	slices.SortFunc(waits, func(a, b ownerCheckWait) int { return strings.Compare(string(a.owner), string(b.owner)) })
	return waits
}

// ownerCheckWaitsOn is each wait of an owner of issue that stands (slotCheckWaits.of) on pod, the
// issue's live pod: a wait recorded on pod, where the runtime still names pod as the live pod of the
// owner's slot and says its launcher answers no credential check (runtime.SlotCredentialChecks),
// read in the owner's own slot. A wait recorded on an earlier pod is no wait on pod, so a pod built
// to replace the one whose launcher answered no check is not read as waiting before its own
// launcher has answered an ask. It is the one reading of whether an owner's act waits on the pod,
// which the drift (ownerCheckDrift), the date of the waits on the pod (waitBegan) and the pod's
// waiters a decline holds back (podkeep's waiters) read, each at now, its own reader's clock, which
// judges how fresh each wait is. The walk takes the pod-update path for it and keeps that path's
// read of the workspace. A runtime with no pods, and no pod, answer none.
func ownerCheckWaitsOn(rt runtime.Runtime, sup *supervisor, issue, pod string, now time.Time) []ownerCheckWait {
	checks, available := rt.(runtime.SlotCredentialChecks)
	if !available || sup == nil || pod == "" {
		return nil
	}
	var waiting []ownerCheckWait
	for _, held := range sup.slotChecks.of(issue, now) {
		if held.pod != pod {
			continue
		}
		slot, _ := held.owner.Slot()
		live, answers, err := checks.SlotChecksCredential(issue, slot)
		if err == nil && live == pod && !answers {
			waiting = append(waiting, held)
		}
	}
	return waiting
}

// waitPod is the live pod the runtime names for owner's slot (runtime.SlotCredentialChecks), the pod
// an ask that met a launcher that answers no check waits on; "" where the runtime holds no pods,
// the read fails or it names no pod, and then no wait is recorded.
func waitPod(rt runtime.Runtime, owner claim.Token) string {
	checks, available := rt.(runtime.SlotCredentialChecks)
	issue, keyed := owner.IssueKey()
	slot, slotted := owner.Slot()
	if !available || !keyed || !slotted {
		return ""
	}
	pod, _, err := checks.SlotChecksCredential(issue, slot)
	if err != nil {
		return ""
	}
	return pod
}

// ownerCheckDrift is a reason of runtime.DriftCredentialCheck for each act told to an owner of
// issue that waits on pod, issue's pod, whose launcher of the owner's slot answers no credential
// check (ownerCheckWaitsOn). It is one of the drifts the daemon decides itself: such an act's row
// makes no claim and holds the pod, so nothing else reads the pod for it. The kind drains and opens
// a round at once (runtime.DriftReasons.OpensRound): the round asks each role to push first, its
// read of the workspace keeps a pod that holds work that origin does not hold, and the pod that
// replaces it has launchers that answer the check, so the act's next ask is answered.
func ownerCheckDrift(rt runtime.Runtime, sup *supervisor, issue, pod string, now time.Time) runtime.DriftReasons {
	var reasons runtime.DriftReasons
	for _, held := range ownerCheckWaitsOn(rt, sup, issue, pod, now) {
		slot, _ := held.owner.Slot()
		reasons = append(reasons, runtime.DriftReason{Kind: runtime.DriftCredentialCheck, Text: credentialCheckReason(slot, pod)})
	}
	return reasons
}

// credentialCheckReason is the text of the reason of runtime.DriftCredentialCheck that
// ownerCheckDrift adds to a round: the owner's slot whose act waits, and the pod it waits for.
func credentialCheckReason(slot claim.Agent, pod string) string {
	return "an act of the owner in slot " + string(slot) + " waits for pod " + pod + ", built before " + launchersAnsweredCredentialCheck
}

// ownerCheckWaits is ownerCheckWaitsOn for s's runtime and supervisor at the clock of s's plan
// (planNow); nil without a supervisor.
func (s *supervision) ownerCheckWaits(issue, pod string) []ownerCheckWait {
	if s.supervisor == nil {
		return nil
	}
	return ownerCheckWaitsOn(s.runtime, s.supervisor, issue, pod, s.planNow())
}

// planNow is the time by the clock of s's plan, the wall clock where it has none: the clock every
// reading of an owner's wait on its slot's launcher judges how fresh the wait is by (ownerCheckWaits,
// and the drift groupDrift and bootIssuePodDrift add through ownerCheckDrift).
func (s *supervision) planNow() time.Time {
	if s.plan.clock != nil {
		return s.plan.clock.Now()
	}
	return time.Now()
}
