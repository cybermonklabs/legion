package supervise

import "context"

// The built-in reviewer and every deployment TypeReview role work in role-private clones.
// Each launch provisions its clone at the task PR head in runtime.SpawnSpec.ReviewHead.
// Tmux uses daemon.specs.ensureReviewClone. Pod role-init uses launcher.roleWorkspace.
// Nothing moves the clone while that process runs.
//
// Review processes can outlive a round. A later task or held message must not reach a clone at
// an earlier head. The machine compares Deps.ReviewHead with its persisted ReviewLaunchHead
// and ReviewLaunchGeneration, then relaunches on the same session when they differ.
// The launch must provision the current task head or refuse to start.
//
// Relaunch uses replaceProcess and ordinary wake pacing. A suspension still holds it.
// The ended process records endReviewHead, which the next process is told.
// An in-flight turn can finish before replacement. Legacy processes without current launch
// evidence still protect the shared checkout from writer adoption (ClaimUsesSharedWorkspace).

// reviewAt is a head the record held, at a generation of the claim's, as reviewRaisedFor keeps the
// one a relaunch was raised for; known is false while none was raised.
type reviewAt struct {
	generation uint64
	head       string
	known      bool
}

// launchedAt checks whether current-generation launch evidence places this review role at head.
func (m *Machine) launchedAt(head string) bool {
	return m.claim.ReviewLaunchGeneration != 0 && m.claim.ReviewLaunchGeneration == m.claim.Generation &&
		m.claim.ReviewLaunchHead == head
}

// reviewHeadHolds gates tasks and held messages for every isolated review role.
// Roles without private clones, a nil head callback and an empty recorded head pass unchanged.
// Otherwise the process needs current-generation launch evidence at the recorded task head.
// A ready or idle process raises a relaunch. An in-flight turn may finish, but receives no delivery.
// A relaunch is raised once per head. If it still receives no head, delivery remains refused until
// the record changes. A launch given another nonempty head read a moved record and clears that
// refusal (spawnSpec). A read error prevents delivery. The caller holds mu.
func (m *Machine) reviewHeadHolds(ctx context.Context) (bool, error) {
	if !RoleReviewsInOwnClone(m.deps.RoleCommits, m.claim.Role) || m.deps.ReviewHead == nil {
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
		m.raiseReviewRelaunch(head)
	}
	return false, nil
}

// raiseReviewRelaunch posts ReviewHeadMoved to this machine, on a goroutine of its own, so the
// relaunch is decided by the table under the lock the caller is about to give up, and is counted
// with the sends Wait waits for. A relaunch already raised and not yet decided raises none.
func (m *Machine) raiseReviewRelaunch(head string) {
	if m.reviewRaising {
		return
	}
	m.reviewRaising = true
	m.reviewRaisedFor = reviewAt{generation: m.claim.Generation, head: head, known: true}
	ev := ReviewHeadMoved{Claim: m.claim.Token, Generation: m.claim.Generation, Head: head}
	m.log.Info("supervise: the reviewer's process works at another head than its record's; it is started again at the record's head before it is handed anything",
		"launchedAt", m.claim.ReviewLaunchHead, "launchGeneration", m.claim.ReviewLaunchGeneration, "head", head, "generation", ev.Generation)
	m.goroutines++
	go func() {
		if err := m.Handle(m.worker(), ev); err != nil {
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
// and where the launch since gave this review role that head.
func relaunchAtReviewHead(m *Machine, ctx context.Context, ev Event) error {
	moved := ev.(ReviewHeadMoved)
	if moved.Generation != m.claim.Generation || !RoleReviewsInOwnClone(m.deps.RoleCommits, m.claim.Role) || m.launchWaits() ||
		m.launchedAt(moved.Head) {
		return nil
	}
	_, err := m.replaceProcess(ctx, "the reviewer's process is started again at the head under review", ordinaryEnd, endReviewHead)
	return err
}

// ReviewHeadHolds applies reviewHeadHolds to an isolated review role's held Envoy message
// (daemon.deliverHeld), rather than a task sent through this machine.
// A review process must be ready, idle or working. An unfinished launch waits.
// TryLock returns ErrMachineBusy rather than making the outbox wait on a launch decision.
func (m *Machine) ReviewHeadHolds(ctx context.Context) (bool, error) {
	if !m.mu.TryLock() {
		return false, ErrMachineBusy
	}
	defer m.unlock()
	m.section = "ReviewHeadHolds"
	switch m.claim.State {
	case StateReady, StateIdle, StateWorking:
		return m.reviewHeadHolds(ctx)
	}
	return !RoleReviewsInOwnClone(m.deps.RoleCommits, m.claim.Role), nil
}
