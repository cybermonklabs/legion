package supervise

import (
	"bytes"
	"context"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// AskedTask is what an ask of a claim's own session for its task is answered (AskTask): Task, the
// text of the pending task as the daemon's next send of it would carry it; DeliveryID, that
// task's delivery id; and Head, the head the delivery records it names, the merged head the
// `legion working-copy` line its text opens with starts the role's copy from (Delivery.StartAt,
// workingCopyLine), "" for every task that starts nothing, since no other delivery records a head.
// The zero value is no task to start.
type AskedTask struct {
	Task       string
	DeliveryID string
	Head       string
}

type askedTask struct {
	delivery string
	news     []byte
	carried  bool
}

// AskTask answers the claim's own session, which asks between its turns what task its agent should
// start (api's POST /legion/v1/claims/task, which the Legion plugin asks when its agent is between
// turns with no task), with the pending task the claim holds of the issue's run generation in
// phase at (HoldsTaskOf) that no turn has confirmed. The answer is the text of that task as the
// daemon's next send of it would carry it, and its delivery id; the zero answer is no task to
// start. It recovers a missed delivery without starting a new attempt: the answer is the same
// attempt as the daemon's prompt of the task, under the same id (Delivery), so the session's next
// turn, which the plugin starts with that text, is taken as the task's turn (turnByAsk), in no
// doubt, the task is retired at that turn's end, its completion is taken at the task's run and
// entry, and no prompt of it goes meanwhile (sendPending). It is a locked section of its own and
// ends in unlock.
//
// The decision is sendPending's, every hold, drop and rewrite of it (sendPendingBy): a task the
// daemon would not send now, because the project is paused, the claim is in a turn or holds a
// suspension, a reviewer's head moved, a provider error's wait runs, the wait for an acknowledged
// prompt's turn is armed, a send of it is in flight, or anything else that holds a send, is
// answered nothing, and a task its issue has left is dropped as the send drops it. The text is the
// send's own (startSend): the plan's current block (currentTaskText, Deps.TaskText), the news read
// again (currentNews), the working copy line of the claim's process (currentWorkingCopy), and the
// record's sentences and the `legion working-copy` line of a task that starts the role's copy in
// front of it (composePrompt, workingCopyLine). The send changes no working copy, so the session's
// turn on the answered text does all a prompt of it would.
//
// A restart's question still standing (askFirst) answers nothing too: the daemon asks the agent
// where it is before it acts on the task.
//
// asker is the claim as the route authenticated the request against it, a snapshot taken before
// the route read the record, and the live claim may have moved since: a relaunch, a session the
// claim now records in its place, or a re-registration that rotated the secret (register,
// reregister). Then the asking process is not the one whose next turn the mark would bind, so it
// is answered nothing and no mark is left, in the same locked section that would set it: an ask
// of an earlier launch's generation, of a session other than the one the live claim records where
// it records one, or of a capability hash other than the live claim's. This is
// fenceClaimRequest's rule for a claim route's own requests, with the capability hash added.
//
// askerGone, where given, says whether the asking request has ended (api's claimTask passes its
// request context's end; the decision itself runs on past it, api's server.decision). It is read
// in this locked section right before the mark would be left: an ask whose asker is gone is
// answered nothing and leaves no mark, so no turn is taken for the task by an answer nobody read,
// and the daemon's own sends of it go on. nil is an asker that cannot go.
func (m *Machine) AskTask(ctx context.Context, asker Claim, generation uint64, at phase.Phase, askerGone func() bool) (AskedTask, error) {
	m.mu.Lock()
	defer m.unlock()
	m.section = "AskTask"
	if err := m.rereadWait(); err != nil {
		return AskedTask{}, err
	}
	live := m.claim
	if askerMoved(live, asker) {
		m.log.Info("supervise: an ask for the claim's task was authenticated against a claim that has moved since; it is answered nothing",
			"issue", live.Issue, "asked_generation", asker.Generation, "generation", live.Generation)
		return AskedTask{}, nil
	}
	if p := m.claim.Pending; !HoldsTaskOf(p, generation, at) || !p.ConfirmedAt.IsZero() || m.askFirst {
		return AskedTask{}, nil
	}
	var answer AskedTask
	err := m.sendPendingBy(ctx, func(ctx context.Context, _ runtime.Conn) error {
		if err := m.currentWorkingCopy(ctx); err != nil {
			return err
		}
		if askerGone != nil && askerGone() {
			m.log.Info("supervise: the claim's own session gave up its ask for its task before it was answered; it is answered nothing and no mark is left",
				"delivery", m.claim.Pending.ID, "issue", m.claim.Issue)
			return nil
		}
		d := *m.claim.Pending
		answer = AskedTask{Task: m.composePrompt(d), DeliveryID: d.ID, Head: d.StartAt.MergedHead}
		m.asked = askedTask{delivery: d.ID, news: bytes.Clone(d.News)}
		m.log.Info("supervise: the claim's own session asked for its task between turns; it is answered the pending task, whose turn its plugin starts, and no prompt of it goes meanwhile",
			"delivery", d.ID, "issue", m.claim.Issue, "phase", d.Phase, "entry", d.Entry)
		return nil
	}, true)
	return answer, err
}

// ForgetAsk ends the mark an answered ask of the claim's own session left (Machine.asked,
// AskTask) where that mark names delivery id: the plugin could not put the answered text in front
// of its agent and says so (api's ClaimTaskRequest.Forget), so no turn is taken for the task by
// that ask. An ask whose asker was gone before its answer is left no mark in the first place
// (AskTask's askerGone). The pending task stays as it stands, unconfirmed: the daemon's own sends
// of it go on as they would (sendPending holds them only while the mark stands), and the next ask
// answers it again. A mark of another delivery is a newer ask's, and is left. asker is the claim
// the route authenticated the word against, fenced as AskTask and AskCarried fence theirs
// (askerMoved): a late forget of an earlier launch, of a session the live claim does not hold, or
// of a rotated capability ends no mark of the process the claim runs now. It is a locked section
// of its own.
func (m *Machine) ForgetAsk(asker Claim, id string) {
	m.mu.Lock()
	defer m.unlock()
	m.section = "ForgetAsk"
	if askerMoved(m.claim, asker) {
		m.log.Info("supervise: a forget of an answered ask was authenticated against a claim that has moved since; no mark is ended",
			"delivery", id, "issue", m.claim.Issue, "asked_generation", asker.Generation, "generation", m.claim.Generation)
		return
	}
	if id != "" && m.asked.delivery == id {
		m.asked = askedTask{}
		m.log.Info("supervise: an answered ask of the claim's own session did not reach its agent; its mark is ended, and the task stays pending",
			"delivery", id, "issue", m.claim.Issue)
	}
}

// AskCarried is the claim's own session saying that the text an answered ask gave it
// (Machine.asked, AskTask) is the input of its agent's turn: its plugin saw that text start or join
// a turn (api's ClaimTaskRequest.Carried). The answered delivery is confirmed on this word or on a
// turn start that names it (beginTurn), never on a turn that names nothing: a turn of another
// input that starts between the answer and the plugin's use of it is not taken for the task.
//
// In a turn, the pending delivery the mark names is confirmed now, in no doubt, as a turn the ask
// binds confirms it at its start: the wait for a result of the prompt no turn took ends, so the
// task is retired at this turn's end (settle, resultPending), and its completion is taken at its
// run and entry (ServingAt). Between turns, the word can come before the stream's start of the
// very turn it is about, so the mark is kept as carried, and the next turn's start is that text's
// turn. A word that names no standing mark of the pending, unconfirmed delivery changes nothing.
//
// asker is the claim as the route authenticated the word against it, fenced as AskTask fences an
// ask, in this locked section: a word of an earlier launch, of a session the live claim does not
// hold, or of a rotated capability (askerMoved) confirms nothing and leaves the mark as it stands.
// It is a locked section of its own.
func (m *Machine) AskCarried(ctx context.Context, asker Claim, id string) error {
	m.mu.Lock()
	defer m.unlock()
	m.section = "AskCarried"
	if askerMoved(m.claim, asker) {
		m.log.Info("supervise: a turn's carried word was authenticated against a claim that has moved since; nothing is confirmed",
			"delivery", id, "issue", m.claim.Issue, "asked_generation", asker.Generation, "generation", m.claim.Generation)
		return nil
	}
	p := m.claim.Pending
	if id == "" || m.asked.delivery != id || p == nil || p.ID != id || !p.ConfirmedAt.IsZero() {
		m.log.Info("supervise: the claim's own session says a turn carries a task no standing ask of it answered; nothing is confirmed",
			"delivery", id, "issue", m.claim.Issue)
		return nil
	}
	if m.claim.State != StateWorking {
		m.asked.carried = true
		return nil
	}
	news := bytes.Clone(m.asked.news)
	m.asked = askedTask{}
	m.forgetOutstanding()
	m.unansweredPrompt = unansweredSend{}
	m.askConfirmed = id
	m.log.Info("supervise: the claim's own session says its turn carries the task its ask was answered; the task is confirmed by that turn",
		"delivery", id, "issue", m.claim.Issue)
	return m.durableWrite(ctx, StateWorking, func(ctx context.Context) error { return m.confirmCarrying(ctx, news) })
}

func (m *Machine) askTakeBack(r RequestTurnOutcome) askBack {
	if r.Generation != m.claim.Generation || r.Carried == "" {
		return askBackNone
	}
	if p := m.claim.Pending; p != nil {
		if p.ID == r.Carried && p.ID == m.askConfirmed && !p.ConfirmedAt.IsZero() {
			return askBackPending
		}
		return askBackNone
	}
	if m.askRetired != nil && m.askRetired.ID == r.Carried {
		return askBackRetired
	}
	return askBackNone
}

type askBack int

const (
	askBackNone askBack = iota
	askBackPending
	askBackRetired
)

func (m *Machine) takeBackAsked(ctx context.Context, back askBack) error {
	switch back {
	case askBackPending:
		m.askConfirmed = ""
		return m.takeBackPending(ctx, taskRead)
	case askBackRetired:
		restored := *m.askRetired
		m.askRetired = nil
		if m.owedWrite != nil && m.owedWrite.retire == restored.ID {
			m.owedWrite.retire, m.owedWrite.completion = "", PhaseCompletion{}
		}
		restored.ConfirmedAt = time.Time{}
		restored.Ran = false
		m.claim.Pending = &restored
		return m.saved(m.writeFailed("PutClaimAndDelivery", m.putClaimAndPending(ctx)))
	}
	return nil
}

func askerMoved(live, asker Claim) bool {
	return live.Generation != asker.Generation || (live.Session != "" && !live.HoldsSession(string(asker.Session))) ||
		!bytes.Equal(live.CapabilityHash, asker.CapabilityHash)
}
