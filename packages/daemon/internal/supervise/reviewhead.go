package supervise

import (
	"context"
	"errors"

	"github.com/sjawhar/legion/daemon/internal/wait"
)

type reviewAt struct {
	generation uint64
	head       string
	known      bool
}

func (m *Machine) launchedAt(head string) bool {
	return m.claim.ReviewLaunchGeneration != 0 && m.claim.ReviewLaunchGeneration == m.claim.Generation &&
		m.claim.ReviewLaunchHead == head
}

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
		m.finishGoroutine()
	}()
}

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

func (m *Machine) reviewTurnEnded(ctx context.Context) {
	if _, err := m.reviewHeadHolds(ctx, true); err != nil {
		m.log.Warn("supervise: the store did not answer whether this claim's role reviews a recorded head, or the record did not answer which head the reviewer's turn ended at; the next send asks again", "error", err)
	}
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
	if m.evicted.Load() {
		return false, ErrEvicted
	}
	m.section = "ReviewHeadHolds"
	switch m.claim.State {
	case StateReady, StateIdle, StateWorking:
		return m.reviewHeadHolds(ctx, false)
	}
	reviews, err := m.reviewsRecordedHead(ctx)
	return err == nil && !reviews, err
}
