package supervise

import (
	"context"
	"errors"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// A review role's process — the reviewer's, and that of every role of type review the deployment
// or the claim's issue's plan defines (Machine.reviewsRecordedHead) — reads the head supplied at
// launch without changing the shared checkout. A review role can outlive its round. Before sending
// its next task or held message, the daemon compares the launch head with the recorded head of the
// pull request of the task its step reviews, or, for a review role whose agent runs no step (a
// reviewer past its step, relaunched in accepting, merging and retro), the recorded head of the
// issue's pull request (Deps.ReviewHead). If they differ, it replaces the process on the same
// session and sends only after the new process is ready.
//
// A message can also reach a review role's session through Envoy with no send of the daemon's: a
// merger's or an architect's request on its role topic. The turn it starts runs in the process
// the review role has, launched for its recorded head. So the end of each turn of a review role asks
// the same question (reviewTurnEnded): where the record holds another head by then, the process is
// replaced on the same session, and the next process is told so (endReviewTurn) even where the
// turn left nothing running, so that process does at the recorded head what the turn left undone.
//
// The relaunch goes through the launch path every replacement takes (replaceProcess): it is paced
// as every launch is (reserveWake), a held suspension ends it in a suspension, and the process it
// lets go records what that ended (endReviewHead, endReviewTurn), which the next process is told.
//
// The claim stores the head and generation of its launch. A restarter can
// adopt a recorded process at the same head. A process with no recorded
// launch head must be replaced before it receives the next review task.

// reviewAt is a head the record held, at a generation of the claim's, as reviewRaisedFor keeps the
// one a relaunch was raised for; known is false while none was raised.
type reviewAt struct {
	generation uint64
	head       string
	known      bool
}

// launchedAt is whether the launch that started the process the claim records gave the reviewer
// head (Claim.ReviewLaunchHead): its record names the claim's own generation, which no launch
// before this release's wrote.
func (m *Machine) launchedAt(head string) bool {
	return m.claim.ReviewLaunchGeneration != 0 && m.claim.ReviewLaunchGeneration == m.claim.Generation &&
		m.claim.ReviewLaunchHead == head
}

// reviewHeadHolds is whether the review role's process works at the head the record holds now,
// which every send to a review role asks (sendPending), every message the daemon holds for one
// asks (ReviewHeadHolds), and the end of every turn of a review role asks (reviewTurnEnded, turn
// true). It holds for every role but a review role (reviewsRecordedHead), for a daemon that
// reads no head (Deps.ReviewHead nil) and for a claim whose record holds none. Where it does not
// hold, a ready or idle review role's relaunch at the record's head is raised
// (raiseReviewRelaunch); a review role in a turn is left to
// it, and the end of that turn asks again. A relaunch is raised once for each head the record
// holds: where the launch it made still gave the reviewer another head (the spec builder gave
// none, which it does for an issue whose repository it cannot read), a second would do the same,
// so the task is refused instead, unsent, with one error line, until the record holds another
// head. A launch that gave the reviewer some other head read a record that had moved on, and lifts
// that refusal (spawnSpec), so the head it was raised for raises a relaunch again when the record
// holds it again. An error is the record's read, or the read of the role's definition, and holds
// nothing. The caller holds mu.
func (m *Machine) reviewHeadHolds(ctx context.Context, turn bool) (bool, error) {
	if m.deps.ReviewHead == nil {
		return true, nil
	}
	reviews, err := m.reviewsRecordedHead(ctx)
	if err != nil {
		return false, err
	}
	if !reviews {
		return true, nil
	}
	head, err := m.deps.ReviewHead(ctx, m.claim.Issue, m.claim.Role, m.claim.Token)
	if err != nil {
		return false, err
	}
	if head == "" || m.launchedAt(head) {
		return true, nil
	}
	if raised := m.reviewRaisedFor; raised.known && raised.head == head && m.claim.Generation > raised.generation {
		if m.reviewRefused != head {
			m.reviewRefused = head
			m.log.Error("supervise: the reviewer was started again for the record's head and its launch gave it another; it is handed nothing until the record holds another head",
				"head", head, "launchedAt", m.claim.ReviewLaunchHead, "generation", m.claim.Generation)
		}
		return false, nil
	}
	if m.claim.State == StateReady || m.claim.State == StateIdle {
		m.raiseReviewRelaunch(head, turn)
	}
	return false, nil
}

// raiseReviewRelaunch posts ReviewHeadMoved to this machine, on a goroutine of its own, so the
// relaunch is decided by the table under the lock the caller is about to give up, and is counted
// with the sends Wait waits for. turn is whether a turn of the process ended while the record held
// head (ReviewHeadMoved.Turn). A relaunch already raised and not yet decided raises none.
func (m *Machine) raiseReviewRelaunch(head string, turn bool) {
	if m.reviewRaising {
		return
	}
	m.reviewRaising = true
	m.reviewRaisedFor = reviewAt{generation: m.claim.Generation, head: head, known: true}
	ev := ReviewHeadMoved{Claim: m.claim.Token, Generation: m.claim.Generation, Head: head, Turn: turn}
	m.log.Info("supervise: the reviewer's process works at another head than its record's; it is started again at the record's head before it is handed anything",
		"launchedAt", m.claim.ReviewLaunchHead, "launchGeneration", m.claim.ReviewLaunchGeneration, "head", head, "generation", ev.Generation)
	m.goroutines++
	go func() {
		if err := m.Handle(m.worker(), ev); errors.Is(err, wait.ErrWaiting) {
			m.log.Info("supervise: the relaunch at the reviewer's head waits", "head", head, "error", err)
		} else if err != nil {
			m.log.Error("supervise: the relaunch at the reviewer's head", "head", head, "error", err)
		}
		m.mu.Lock()
		m.goroutines--
		m.idle.Broadcast()
		m.mu.Unlock()
	}()
}

// relaunchAtReviewHead is ReviewHeadMoved's row: the process launched at generation is replaced
// on its session (replaceProcess), and the launch that replaces it builds its spec again, reading
// the record's head. It decides nothing where the claim has moved past that launch, where a launch
// is already waiting to replace the process (launchWaits), which reads the record's head itself,
// and where the launch since gave this review role that head. A relaunch raised at the end of a turn
// (ReviewHeadMoved.Turn) records endReviewTurn, which the next process is always told.
func relaunchAtReviewHead(m *Machine, ctx context.Context, ev Event) error {
	moved := ev.(ReviewHeadMoved)
	if moved.Generation != m.claim.Generation || m.launchWaits() || m.launchedAt(moved.Head) {
		return nil
	}
	if reviews, err := m.reviewsRecordedHead(ctx); err != nil || !reviews {
		return err
	}
	cause := endReviewHead
	if moved.Turn {
		cause = endReviewTurn
	}
	_, err := m.replaceProcess(ctx, "the reviewer's process is started again at the head under review", ordinaryEnd, cause)
	return err
}

// reviewTurnEnded asks, at the end of a turn of a review role, whether its process still reads the
// head the record holds (reviewHeadHolds, turn true), and raises its relaunch at the record's head
// where it does not: the turn may have answered a request for another head, which this process
// cannot read. Every other role, and a review role whose head holds, is left as it is. A read that
// does not answer, of the role's definition or of the record's head, raises nothing, and the next
// send asks again.
func (m *Machine) reviewTurnEnded(ctx context.Context) {
	if _, err := m.reviewHeadHolds(ctx, true); err != nil {
		m.log.Warn("supervise: the store did not answer whether this claim's role reviews a recorded head, or the record did not answer which head the reviewer's turn ended at; the next send asks again", "error", err)
	}
}

// leftReviewHead is whether the let-go of a reviewer holding no task, for cause, leaves a process
// launched at a head the record no longer holds: the relaunch raised for the record's head
// (endReviewHead), or any other end once the record has moved on, a death among them. The next
// process is launched at the record's head and handed no task, so the record of this end, which
// its ready hands it (queueRelaunch), is what carries the footer of that head (Delivery.message);
// without it the reviewer's newest footer names the old head. A record that does not answer is
// read as no move. A let-go at the head the record still holds records nothing here, and where the
// head moves before the next launch, that launch records it (launchedAtAnotherHead). The caller
// holds mu.
func (m *Machine) leftReviewHead(ctx context.Context, cause string) bool {
	if m.claim.Role != claim.RoleReviewer || HoldsTask(m.claim.Pending) {
		return false
	}
	if cause == endReviewHead {
		return true
	}
	if m.deps.ReviewHead == nil {
		return false
	}
	head, err := m.deps.ReviewHead(ctx, m.claim.Issue, m.claim.Role, m.claim.Token)
	return err == nil && head != "" && !m.launchedAt(head)
}

// launchedAtAnotherHead records, at a launch that gives a reviewer holding no task head, that the
// process before it was launched at another head (Claim.ReviewLaunchHead): the record of the
// last let-go (EndedWork, under endReviewHeadAway), which the ready hands the new process
// (queueRelaunch) and whose prompt ends with the footer of head (Delivery.message). It covers the
// let-go that found the record still at its process's head and recorded nothing (leftReviewHead),
// after which the head moved while no process ran: an idle release, a suspension or a pause, and
// the wake that started the reviewer again, which hands it no task. Without the record the newest
// footer the reviewer was given names the head it was let go at.
//
// A reviewer holding a task is given the footer with the task, and a record that still tells is
// told with it, so neither is recorded here; nor is a launch where either head is not a full
// commit, the first launch included, since no footer of a full head has to be replaced. The record
// is of the process before (EndedWork.Generation, its launch's), and it is written with nothing of
// that process's work: its let-go recorded none worth telling, or its record was told already. It
// writes nothing itself: the launch's write carries the record (launchNow). The caller holds mu.
func (m *Machine) launchedAtAnotherHead(head string) {
	before := m.claim.ReviewLaunchHead
	if m.claim.Role != claim.RoleReviewer || HoldsTask(m.claim.Pending) || m.claim.EndedWork.Tells() ||
		!reviewround.IsHead(before) || !reviewround.IsHead(head) || before == head {
		return
	}
	m.log.Info("supervise: the reviewer holding no task is launched at another head than the process before it; its ready gives it the footer of that head",
		"launchedAt", before, "launchGeneration", m.claim.ReviewLaunchGeneration, "head", head, "generation", m.claim.Generation)
	m.claim.EndedWork = EndedWork{At: m.deps.Clock.Now(), Cause: endReviewHeadAway, Generation: m.claim.ReviewLaunchGeneration,
		Reported: true, SentAgain: m.claim.EndedWork.SentAgain}
	m.unmarkCarried(sentences{ended: true})
}

// reviewLinked is each pull request a reviewer's task names beside its own, at the head the record
// holds for it now (Deps.ReviewLinked), whose footers the prompt sendPending is about to send
// gives (Delivery.message): none for every other role and for a daemon that reads none. An error
// is the record's read. The caller holds mu.
func (m *Machine) reviewLinked(ctx context.Context) ([]reviewround.Linked, error) {
	if m.claim.Role != claim.RoleReviewer || m.deps.ReviewLinked == nil {
		return nil, nil
	}
	return m.deps.ReviewLinked(ctx, m.claim.Issue, m.claim.Role, m.claim.Token)
}

// ReviewHeadHolds is reviewHeadHolds for a message the daemon holds for a review role outside its
// tasks (internal/daemon's deliverHeld: a merge forward's hold or landed message): such a message
// reaches the review role's session through Envoy, not through a send of this machine, and is
// published only while this holds. A review role that is not ready, idle or in a turn holds nothing:
// a process still launching is waited for, and the launch reads the record's head itself. It takes
// the lock only when the lock is free, and answers ErrMachineBusy otherwise, as PublishUpdateAsk
// does, so the outbox never waits on a launch in flight.
func (m *Machine) ReviewHeadHolds(ctx context.Context) (bool, error) {
	if !m.mu.TryLock() {
		return false, ErrMachineBusy
	}
	defer m.unlock()
	m.section = "ReviewHeadHolds"
	switch m.claim.State {
	case StateReady, StateIdle, StateWorking:
		return m.reviewHeadHolds(ctx, false)
	}
	reviews, err := m.reviewsRecordedHead(ctx)
	return err == nil && !reviews, err
}
