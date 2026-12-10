package supervise

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// podRefusedReport is how often the issue and the controller are told, while the pod a claim's
// launch was refused on still stands, that the claim cannot start (tellPodRefused).
const podRefusedReport = time.Hour

// podRefused is a launch the runtime refused with refusal (runtime.PodRefusal), cause being the
// error that carries it, which is no wait for the pod's round (runtime.AwaitingPodRound): the
// claim's issue pod cannot run the launch until that pod's update round or its release replaces
// it, since the launcher of the claim's slot is one runtime.DriftCredentialWait names. Nothing of
// the claim failed, so nothing is charged. A claim left launching would be live, which keeps both
// release rules off the pod (workflow's IdleRelease and UnownedPodRelease), and its retries would
// write it at every try, so the pod would never be quiet. So the process the launch let go is
// stopped, the claim is suspended as the daemon's, in one write, and the pod the refusal names is
// remembered: while it stands, no launch is tried and the claim's state is unchanged
// (podStillRefuses). The issue and the controller are told at once and hourly after, and the
// daemon, told, queues a start of the claim wherever its outbox holds none that brings the claim
// back (workflow's podRefusedLaunch), so that whatever replaces the pod resumes it through the
// outbox's start. Which way the launch came is no part of that: an outbox start's own launch,
// whose row then waits for the pod, or one that runs after its start's row has finished — the turn
// of a launch the wake pacing held, the retry of a launch whose write failed — or one no start
// raised, the machine's own relaunch or an operator's resume.
//
// The refusing pod is also the pod the claim's launch now waits on (Claim.AwaitsPod), from the
// refusal on, as a launch refused for want of the pod's round keeps its pod
// (startWaitsForPodRound): the suspension lets go every wait the claim had (letGo), and the
// refusal's locator (runtime.PodRefusal.Locator) is kept after it, for the end of the decision to
// publish. The daemon's update round reads it as it reads that other wait: it opens over the pod
// and replaces it through that locator where no claim records a process there, and it reads a
// project pause's hold that only such claims keep as unused (internal/daemon's podHolds.awaited).
// The claim is suspended, so the round passes it over and waits on no answer of it. The wait ends
// as that other wait does, at a later suspension, retirement or failure, or at a launch's try
// once another pod stands (launchTries), and also once podStillRefuses finds the pod gone.
func (m *Machine) podRefused(ctx context.Context, cause error, refusal runtime.PodRefusal) error {
	err := errors.Join(cause, m.stopPrevious(ctx))
	m.setRefusedPod(refusal.Pod)
	m.logFarSideError(ctx, slog.LevelWarn, "supervise: the claim's pod cannot run this launch until its update round or its release replaces it; the claim is suspended, charged nothing, until another pod stands",
		err, "generation", m.claim.Generation, "pod", m.refusedPod)
	m.podRefusedTold = time.Time{}
	m.tellPodRefused(cause)
	err = errors.Join(err, m.suspended(ctx, SuspendedByDaemon, nil, stopOwed))
	m.awaitsPod = &podRoundWait{pod: refusal.Locator, since: m.deps.Clock.Now()}
	return err
}

// podStillRefuses is the fence of every launch and resume of a claim whose last launch was refused
// on refusedPod (podRefused): while that pod is still the issue's pod (runtime.IssuePodReader), it
// answers that refusal again (runtime.PodRefusal) before the launch or the resume writes anything,
// so the claim's state is unchanged, and the issue and the controller are told at most hourly. A
// delivery that resumes the claim is queued and admitted before this fence (deliverResuming's queue
// and revive), so those writes are made all the same. A runtime that cannot say which pod the
// issue's Sandbox holds now (read false) has not said that pod is gone, so no answer is read as the
// pod still standing, as an update round over a pod reads it (runtime.IssuePodReader): forgetting
// the pod would launch into it at each try, be refused there again, write the claim and tell the
// issue and the controller every time. Once another pod stands, or none, the record is dropped,
// with the wait on that pod it kept (Claim.AwaitsPod, podRefused), and the launch goes on, and so it
// does for a runtime whose processes run in no pod, which reads none.
func (m *Machine) podStillRefuses() error {
	if m.refusedPod == "" {
		return nil
	}
	if reader, ok := m.deps.Runtime.(runtime.IssuePodReader); ok {
		pod, read := reader.IssuePod(m.claim.Issue)
		if !read {
			err := runtime.PodRefusal{Pod: m.refusedPod, Reason: fmt.Sprintf("launch %s: the pod %s of %s refused its last launch, and which pod the issue holds now cannot be read",
				m.claim.Token, m.refusedPod, m.claim.Issue)}
			m.tellPodRefused(err)
			return err
		}
		if pod == m.refusedPod {
			err := runtime.PodRefusal{Pod: pod, Reason: fmt.Sprintf("launch %s: the pod %s of %s, which refused its last launch, still stands",
				m.claim.Token, pod, m.claim.Issue)}
			m.tellPodRefused(err)
			return err
		}
	}
	if m.awaitsPod != nil && locatorPod(&m.awaitsPod.pod) == m.refusedPod {
		m.awaitsPod = nil
	}
	m.setRefusedPod("")
	return nil
}

// tellPodRefused tells the issue and the controller that the claim cannot start until its pod is
// replaced (Deps.PodRefused), at the first refusal and at most once an hour after it, as
// tellStoreFault reports a store fault.
func (m *Machine) tellPodRefused(cause error) {
	if m.deps.PodRefused == nil {
		return
	}
	now := m.deps.Clock.Now()
	if !reportDue(m.podRefusedTold, now, podRefusedReport) {
		return
	}
	m.podRefusedTold = now
	m.deps.PodRefused(m, m.current(), m.refusedPod, storetext.FarSideError(cause.Error()))
}

// RefusedPod is the uid of the issue pod the claim's last launch was refused on, for want of that
// pod's update round or its release (podRefused), and "" where no launch was refused since the one
// tried last (podStillRefuses drops it once another pod stands). It waits for the decision in
// flight, as Claim does, so a refusal is read either whole or not yet made: the outbox reads it once
// a start row of the claim has finished (internal/daemon's startRowEnded), and each try of a fact
// about the refusal reads it before it applies (internal/daemon's applyRefusalFact). A refusal the
// row's end does not read is one whose own report reads the outbox after that finish.
func (m *Machine) RefusedPod() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.refusedPod
}

// setRefusedPod records pod as the issue pod that refuses the claim's launches, "" for none, and
// drops the mark of every unrecorded fact about another pod's refusal (Claim.UnrecordedRefusal):
// such a fact will not be applied, so the claim no longer waits on it. It runs under mu, as every
// write of refusedPod does.
func (m *Machine) setRefusedPod(pod string) {
	m.refusedPod = pod
	m.refusalFacts.keepOnly(pod)
}

// UnrecordedRefusal is a refused launch's fact the store has not taken (Claim.UnrecordedRefusal):
// Since is when the first failed try of it failed, Attempts how many tries of it have failed, and
// Error the last failed try's error, kept as a far side's text is (storetext.FarSideError).
type UnrecordedRefusal struct {
	Since    time.Time
	Attempts int
	Error    string
}

// unrecordedFact is one fact of a refused launch the store has not taken (refusalFacts.unrecorded):
// the pod whose refusal it reports, and the mark the claim shows for it.
type unrecordedFact struct {
	pod string
	UnrecordedRefusal
}

// refusalFacts is the machine's record of the daemon's tries of the facts of a refused launch of
// its claim, which the daemon makes on goroutines of its own (internal/daemon's applyRefusalFact):
// unrecorded is each fact the store has not taken, by the fact's event id, with the pod whose
// refusal it reports (Claim.UnrecordedRefusal shows the oldest), and reporting is the pod of each
// refusal whose report is being tried now (BeginRefusalReport). The machine holds it as one field
// (Machine.refusalFacts).
//
// Its lock, mu, is its own and not the machine's, so View reads the marks without waiting on a
// decision. The two locks are taken in one order, the machine's first: a mark is set under the
// machine's lock too, only while refusedPod names its pod (RefusalNotRecorded), and each write of
// refusedPod drops the marks of every other pod under the machine's lock (setRefusedPod), so a mark
// stands only while the refusal it names does. No method of refusalFacts takes the machine's lock.
type refusalFacts struct {
	mu         sync.Mutex
	unrecorded map[string]unrecordedFact
	reporting  map[string]bool
}

// mark marks the fact id about pod's refusal as one the store did not take, err being the failed
// try's error and now its moment: the fact's first failed try sets when, and each failed try of it
// counts one more attempt (RefusalNotRecorded).
func (f *refusalFacts) mark(id, pod string, now time.Time, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	mark := unrecordedFact{pod: pod, UnrecordedRefusal: UnrecordedRefusal{Since: now, Attempts: 1}}
	if held, ok := f.unrecorded[id]; ok {
		mark.Since, mark.Attempts = held.Since, held.Attempts+1
	}
	mark.Error = storetext.FarSideError(err.Error())
	if f.unrecorded == nil {
		f.unrecorded = map[string]unrecordedFact{}
	}
	f.unrecorded[id] = mark
}

// clear clears the mark of the fact id alone (RefusalRecorded).
func (f *refusalFacts) clear(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.unrecorded, id)
}

// keepOnly drops the mark of every fact about another pod's refusal than pod (setRefusedPod).
func (f *refusalFacts) keepOnly(pod string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, mark := range f.unrecorded {
		if mark.pod != pod {
			delete(f.unrecorded, id)
		}
	}
}

// oldest is a copy of the mark of the oldest fact marked, the one whose first failed try failed
// first (the smaller event id between two of one moment), nil while none stands: what the claim
// shows (Claim.UnrecordedRefusal, current, View).
func (f *refusalFacts) oldest() *UnrecordedRefusal {
	f.mu.Lock()
	defer f.mu.Unlock()
	var oldest *UnrecordedRefusal
	var oldestID string
	for id, mark := range f.unrecorded {
		if oldest == nil || mark.Since.Before(oldest.Since) || (mark.Since.Equal(oldest.Since) && id < oldestID) {
			held := mark.UnrecordedRefusal
			oldest, oldestID = &held, id
		}
	}
	return oldest
}

// begin records that a report of pod's refusal is being tried, and is false where one already is
// (BeginRefusalReport).
func (f *refusalFacts) begin(pod string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.reporting[pod] {
		return false
	}
	if f.reporting == nil {
		f.reporting = map[string]bool{}
	}
	f.reporting[pod] = true
	return true
}

// end ends the record begin made (EndRefusalReport).
func (f *refusalFacts) end(pod string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.reporting, pod)
}

// RefusalNotRecorded marks the fact id about the refusal of the claim's launch by the issue pod pod
// as one the store did not take, err being the failed try's error (Claim.UnrecordedRefusal): the
// fact's first failed try sets when, and each failed try of it counts one more attempt. Each fact
// has a mark of its own, the refusal's report and each re-check at the end of a start row alike, so
// a try of one fact that is taken clears that fact's mark alone (RefusalRecorded). Where the
// machine no longer reports pod's refusal nothing is marked, since that fact will not be applied
// (internal/daemon's applyRefusalFact). It waits for the decision in flight, as RefusedPod does,
// so a mark is never set after the refusal it names was dropped (setRefusedPod). It publishes
// nothing: the claim reads the marks where it is reported (current, View).
func (m *Machine) RefusalNotRecorded(id, pod string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.refusedPod != pod {
		return
	}
	m.refusalFacts.mark(id, pod, m.deps.Clock.Now(), err)
}

// RefusalRecorded clears the mark of the fact id that RefusalNotRecorded set: a try of that fact
// was taken, or the fact was dropped because the machine no longer reports the refusal it names.
// Every other fact keeps its mark.
func (m *Machine) RefusalRecorded(id string) {
	m.refusalFacts.clear(id)
}

// BeginRefusalReport records that a report of pod's refusal of the claim's launch is being tried,
// and is false where one already is: the daemon then starts no second report of the same refusal,
// whose tries would each tell the issue and the controller again once the store took them
// (internal/daemon's podRefused). Its caller ends the record when its tries end (EndRefusalReport).
func (m *Machine) BeginRefusalReport(pod string) bool {
	return m.refusalFacts.begin(pod)
}

// EndRefusalReport ends the record BeginRefusalReport made: the report of pod's refusal was taken,
// dropped or stopped, so the next report of it may start.
func (m *Machine) EndRefusalReport(pod string) {
	m.refusalFacts.end(pod)
}
