package workflow

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The handlers below keep the daemon's mirror of every ask of a root (record.RootAsk) current
// from Dispatch's ask events. Each row is written from its ask's own events alone, never from the
// state of the gate or any other record when the event is applied. Each part of a row (whether the
// ask is open, whose turn it is, its newest close) changes only for an event newer than the one
// that last gave that part, so the same events in any order leave the same row, and the facts of
// an ask (its kind, an approval request's document, whether the root's tree opened it) and a
// person's acts on it are kept whatever order its events arrive in. Only a tree root's asks are
// mirrored; an ask on any other issue changes nothing.
//
// They also record the architect's hand-backs to a person (declare), and they never move a root
// into awaiting_person themselves: admission's every pass decides that from the record alone
// (ReconcileAwaiting). A hand-back is an event that gives the person the turn of an ask the root can
// wait on (withHuman), newer than the turn the row held (handsTurn): a question a session of the
// root's tree opened, or a reply of such a session that leaves such a question, or an approval
// request of the root's closed, armed design gate's document, with the person (the gate's
// registration declares too, gateRegistered). A person's act still answers a wait it follows the moment it arrives (personAnswered): an answer is
// a durable fact, and the root resumes on the slot it holds. When an ask of the wait leaves the
// person by any other act, the wait moves to what is still with them, and is answered only once
// nothing is (itemLeft). These decisions read the record beside the row (the gate's document,
// gateArtifact); the row itself never does.

// recordedRoot is the record of key when it is a tree root, nil otherwise.
func (e *Engine) recordedRoot(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil || !claim.IsTreeRoot(issue.Key, issue.Tree) {
		return nil, err
	}
	return issue, nil
}

// askState is what an event says of whether an ask is open.
type askState int

const (
	askStateUnsaid askState = iota
	askOpen
	askClosed
)

// askChange is what one Dispatch event of an ask, or a registration's read of it, says of the ask,
// at the event's place in the issue's event log (seq). Each part is applied behind its own fence on
// the row (apply): state when seq is newer than the row's Seq, turn ("" for none) when newer than
// its WaitingOnSeq, and closer ("" when the event is no close) when newer than its ClosedSeq. The
// facts of the ask (kind, artifact, byTree, a person's decline) and a person's acts (personAct's
// answer and other) are kept from any event that carries them, however old.
type askChange struct {
	seq      int64
	kind     string
	artifact string
	byTree   bool
	state    askState
	turn     string
	closer   string
	answer   bool
	other    bool
	decline  *record.AskDecline
}

// apply merges the change into row.
func (c askChange) apply(row *record.RootAsk) {
	keepKind(row, c.kind)
	if c.artifact != "" {
		row.Artifact = c.artifact
	}
	row.ByTree = row.ByTree || c.byTree
	// A person's decline is the ask's own fact, kept like its kind: the question was closed with
	// no answer, and nothing later takes that back. An ask is declined at most once — Dispatch
	// refuses every transition of a resolved ask — so a decline the row already holds is the
	// same one any later event of that ask carries, and the row stands as it is.
	if row.Decline == nil {
		row.Decline = c.decline
	}
	if c.answer {
		row.PersonAnswerSeq = max(row.PersonAnswerSeq, c.seq)
	}
	if c.other {
		row.PersonSeq = max(row.PersonSeq, c.seq)
	}
	if c.state != askStateUnsaid && c.seq > row.Seq {
		row.Open, row.Seq = c.state == askOpen, c.seq
	}
	if c.turn != "" && c.seq > row.WaitingOnSeq {
		row.WaitingOn, row.WaitingOnSeq = c.turn, c.seq
	}
	if c.closer != "" && c.seq > row.ClosedSeq {
		row.ClosedBy, row.ClosedSeq = c.closer, c.seq
	}
}

// handsTurn says whether the change gives the person the turn of the ask whose row stood as before:
// it names the person's turn and is newer than the turn the row held (WaitingOnSeq), so the same
// event redelivered, or one a newer turn already superseded, hands nothing back.
func (c askChange) handsTurn(before record.RootAsk) bool {
	return c.turn == "human" && c.seq > before.WaitingOnSeq
}

// mirrorAsk applies change to the mirror row of ask on root, writing it when it moved. It returns
// the row as it stood before (zero for none) and after. A change with no sequence cannot be placed,
// and changes nothing.
func (e *Engine) mirrorAsk(ctx context.Context, tx pgx.Tx, root record.Issue, ask string, change askChange) (before, after record.RootAsk, err error) {
	if change.seq <= 0 {
		return before, before, nil
	}
	stored, err := e.store.RootAsk(ctx, tx, root.Key, ask)
	if err != nil {
		return before, before, err
	}
	after = record.RootAsk{Issue: root.Key, Ask: ask}
	if stored != nil {
		before, after = *stored, *stored
	}
	change.apply(&after)
	if stored != nil && after == before {
		return before, after, nil
	}
	return before, after, e.store.PutRootAsk(ctx, tx, after)
}

// keepKind records kind on row when the event names one the mirror knows: a row keeps the kind an
// earlier event named against an event that names none, and a kind the daemon does not know (the
// decoder reports it, intake's askKind) is no kind, so the ask is still mirrored.
func keepKind(row *record.RootAsk, kind string) {
	if kind == record.AskQuestion || kind == record.AskApproval {
		row.Kind = kind
	}
}

// personAct is the one rule for which acts on an ask are a person's acts that would answer a root
// waiting on that person, and the mirror records each on the ask's row: answer is a person's
// answer of the ask (RootAsk.PersonAnswerSeq), which answers such a root unless the ask is an
// approval request of the document the root's design gate is registered on, whose answer is a
// review that answers through its own artifact.* event (RootAsk.PersonActSeq leaves it out by the
// row's own document, so no binding is involved); other is a person's resolution of the ask, or a
// person's reply that does not leave the ask with the person — one handing it to the agent, or a
// comment on a closed ask (RootAsk.PersonSeq). A person's reply that leaves the ask on their own
// turn hands nothing to anyone. The live answer (personAnswered, through answersWait) and
// admission's reconcile (answeredSince, through PersonActSeq) both read only acts this rule names,
// so the same acts answer a wait whichever of the two sees them first.
func personAct(act intake.Fact) (answer, other bool) {
	switch act := act.(type) {
	case intake.DispatchAskClosed:
		if !act.Actor.Person() {
			return false, false
		}
		return act.State == "answered", act.State != "answered"
	case intake.DispatchAskReply:
		return false, act.Actor.Person() && act.WaitingOn != "human"
	}
	return false, false
}

// gateArtifacts is the document of each design gate root holds, empty when it holds none.
func (e *Engine) gateArtifacts(ctx context.Context, tx pgx.Tx, root record.Issue) ([]string, error) {
	gates, err := e.store.GatesOf(ctx, tx, root.Key)
	if err != nil {
		return nil, err
	}
	return gateDocuments(gates), nil
}

// answersWait says whether a person's act personAct named (answer, other) on the ask whose row is
// now after answers a root waiting on that person, by the rule RootAsk.PersonActSeq reads: every
// other act, and an answer unless the ask is an approval request of a gate's document.
func (e *Engine) answersWait(ctx context.Context, tx pgx.Tx, root record.Issue, after record.RootAsk, answer, other bool) (bool, error) {
	if other || !answer {
		return other, nil
	}
	artifacts, err := e.gateArtifacts(ctx, tx, root)
	if err != nil {
		return false, err
	}
	return !after.GateRequestOf(artifacts...), nil
}

// dispatchAskOpened opens the ask's mirror row on the person's turn, recording its kind, an
// approval request's document, and whether a session of the root's tree opened it. A question a
// session of the root's own tree opened is the architect handing work to the person (declare); an
// approval request hands back nothing a root waits on here, and a restored ask arrives as
// DispatchAskRestored instead.
func (e *Engine) dispatchAskOpened(ctx context.Context, tx pgx.Tx, fact intake.DispatchAskOpened) (intake.Result, error) {
	root, err := e.recordedRoot(ctx, tx, fact.Key)
	if err != nil || root == nil {
		return intake.Result{}, err
	}
	byTree := false
	if fact.AuthorSession != "" && !record.DaemonPersonAsk(fact.Ask) {
		if byTree, err = e.store.SessionClaimsTree(ctx, tx, root.Tree, fact.AuthorSession); err != nil {
			return intake.Result{}, err
		}
	}
	change := askChange{seq: fact.Mark.Seq, kind: fact.Kind, artifact: fact.Artifact, byTree: byTree, state: askOpen, turn: "human"}
	before, _, err := e.mirrorAsk(ctx, tx, *root, fact.Ask, change)
	if err != nil || fact.Kind != record.AskQuestion || !byTree || !change.handsTurn(before) {
		return intake.Result{}, err
	}
	return intake.Result{}, e.declare(ctx, tx, *root, fact.Mark, "question "+fact.Ask+" opened")
}

// dispatchAskRestored moves the mirror row of an ask Dispatch's settlement restored: open again on
// the turn it last had (a restore names none, and an open ask with none is the person's), or
// closed again with its earlier answer, a close by nobody who acted. Nobody acted, so it records no
// person's act and declares nothing; a close that takes an ask of the root's wait away from the
// person moves the wait (itemLeft).
func (e *Engine) dispatchAskRestored(ctx context.Context, tx pgx.Tx, fact intake.DispatchAskRestored) (intake.Result, error) {
	root, err := e.recordedRoot(ctx, tx, fact.Key)
	if err != nil || root == nil {
		return intake.Result{}, err
	}
	change := askChange{seq: fact.Mark.Seq, kind: fact.Kind, artifact: fact.Artifact, state: askOpen}
	if !fact.Open {
		change.state, change.closer = askClosed, record.ClosedByOther
	}
	before, after, err := e.mirrorAsk(ctx, tx, *root, fact.Ask, change)
	if err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.itemLeft(ctx, tx, *root, before, after, record.AnsweredByClosed, "Dispatch's settlement, which restored its earlier answer")
}

// dispatchAskClosed queues the pending-basis seed of every step of a root that waits, closed, on
// the ask as an ancestor's approval request, where the close is a cue for it (readBasisOnCue), so
// the seed's read of Dispatch opens or ends that wait, whatever issue the ask is on and whether or
// not the daemon records it; applies the close to the ask's mirror row
// and the root's wait (closeAsk); and relays a person's answer or resolution of a question on a
// tree Legion is not running to the controller (relayParkedDecision): nobody inside such a tree
// hears it. Which kinds of ask it relays is record.RelaysAskAnswer, the rule the answer loop reads
// too: an approval ask's answer arrives again as the document's review, which the gate relays, so
// it is not relayed as an ask.
//
// A question can close more than once — Dispatch's settlement restores a retracted one — and every
// close is kept under the one ref of its question, so the relay is the newest close's alone: a
// root's close is relayed only when the mirror row holds it as the question's newest
// (record.RootAsk.ClosedSeq), and the decision is kept at Dispatch's time of the close (decidedAt).
// An earlier close of a root's question reaching the daemon after a later one — late, or replayed
// from a message the intake gave up on, however late — then neither tells the controller of a
// decision the person has since replaced nor takes the newer decision's place, and its claim,
// among those kept. A child's question has no such row, so its late close is still relayed, and
// decidedAt keeps the newer decision in its place.
func (e *Engine) dispatchAskClosed(ctx context.Context, tx pgx.Tx, fact intake.DispatchAskClosed) (intake.Result, error) {
	if err := e.readBasisOnCue(ctx, tx, fact); err != nil {
		return intake.Result{}, err
	}
	if err := e.closeAsk(ctx, tx, fact); err != nil || !record.RelaysAskAnswer(fact.Kind) {
		return intake.Result{}, err
	}
	row, err := e.store.RootAsk(ctx, tx, fact.Key, fact.Ask)
	if err != nil || row != nil && row.ClosedSeq != fact.Mark.Seq {
		return intake.Result{}, err
	}
	decision := record.DecisionAskResolved
	if fact.State == "answered" {
		decision = record.DecisionAskAnswered
	}
	parked := record.ParkedDecision{Issue: fact.Key, Ref: itemRef(fact.Key, "ask", fact.Ask),
		Decision: decision, Actor: fact.Actor.Name(), At: e.decidedAt(fact.Mark), Seq: fact.Mark.Seq}
	if record.DaemonPersonAsk(fact.Ask) {
		if row == nil || row.Open || row.Seq != fact.Mark.Seq {
			return intake.Result{}, nil
		}
		root, err := e.recordedRoot(ctx, tx, fact.Key)
		if err != nil || root == nil {
			return intake.Result{}, err
		}
		return intake.Result{}, ApplyParkedDecision(ctx, tx, e.store, *root, parked, fact.SelectedOption, e.cfg.Steps, e.now())
	}
	return intake.Result{}, e.relayParkedDecision(ctx, tx, fact.Key, fact.Ask, parked)
}

// decidedAt is the time a person's decision at mark is kept at among the decisions of its ref
// (record.Store.AddParkedDecision keeps the latest): Dispatch's time of the event, so a decision
// the daemon applies after a newer one on the same ref stays the older, and the engine's now for
// an event that carries no time.
func (e *Engine) decidedAt(mark record.EventMark) time.Time {
	if mark.At.IsZero() {
		return e.now()
	}
	return mark.At
}

// closeAsk closes the ask's mirror row, keeping the turn it last had, records who closed it
// (closer), records a person's decline on the row as Dispatch recorded it, and records a person's
// act personAct names, which answers the root's wait when it would answer one (answersWait,
// personAnswered). A close by anyone else moves the wait when it takes an ask of the wait away
// from the person (itemLeft): settlement's is a retraction, any other a close the resume names.
//
// A decline is a resolution by a person, so personAct already counts it among the acts that
// answer a wait, and the close in hand is what says the answer was a decline (personAnswered).
// Admission's answeredSince reads the row instead, for a decline that falls before the pass that
// would put the root in the wait.
func (e *Engine) closeAsk(ctx context.Context, tx pgx.Tx, fact intake.DispatchAskClosed) error {
	root, err := e.recordedRoot(ctx, tx, fact.Key)
	if err != nil || root == nil {
		return err
	}
	closer, err := e.closer(ctx, tx, *root, fact.Actor)
	if err != nil {
		return err
	}
	answer, other := personAct(fact)
	before, after, err := e.mirrorAsk(ctx, tx, *root, fact.Ask, askChange{seq: fact.Mark.Seq, kind: fact.Kind, artifact: fact.Artifact,
		state: askClosed, closer: closer, answer: answer, other: other, decline: fact.Decline})
	if err != nil || record.DaemonPersonAsk(fact.Ask) {
		return err
	}
	answers, err := e.answersWait(ctx, tx, *root, after, answer, other)
	switch {
	case err != nil:
		return err
	case answers:
		return e.personAnswered(ctx, tx, *root, fact.Ask, fact.Mark, fact.Decline)
	case closer == record.ClosedByPerson:
		return nil
	case closer == record.ClosedBySettlement:
		return e.itemLeft(ctx, tx, *root, before, after, record.AnsweredByRetraction, "")
	case closer == record.ClosedByTree:
		return e.itemLeft(ctx, tx, *root, before, after, record.AnsweredByClosed, "a session of your tree")
	}
	return e.itemLeft(ctx, tx, *root, before, after, record.AnsweredByClosed, "someone outside your tree")
}

// closer names who closed an ask of root: a person, Dispatch's settlement, a session of the root's
// tree, or anyone else.
func (e *Engine) closer(ctx context.Context, tx pgx.Tx, root record.Issue, actor dispatch.Actor) (string, error) {
	switch {
	case actor.Person():
		return record.ClosedByPerson, nil
	case actor == dispatch.SettlementActor:
		return record.ClosedBySettlement, nil
	case actor.Kind == "session":
		inTree, err := e.store.SessionClaimsTree(ctx, tx, root.Tree, actor.ID)
		if err != nil || !inTree {
			return record.ClosedByOther, err
		}
		return record.ClosedByTree, nil
	}
	return record.ClosedByOther, nil
}

// dispatchAskReply applies the reply to the ask's mirror row and the root's wait (replyToAsk), and,
// on a tree Legion is not running, relays a person's reply that leaves the turn with the agent, or
// one under a closed ask, to the controller (relayParkedDecision): nobody inside such a tree hears
// it. A reply that leaves the turn with the human asks the person again, so it is no decision of
// theirs. A reply that names no comment is kept under its ask's ref, beside the ask's close, so
// it is kept at Dispatch's time of the reply (decidedAt): one the daemon applies after a newer
// decision on that ref takes nothing from it.
func (e *Engine) dispatchAskReply(ctx context.Context, tx pgx.Tx, fact intake.DispatchAskReply) (intake.Result, error) {
	if err := e.replyToAsk(ctx, tx, fact); err != nil || record.DaemonPersonAsk(fact.Ask) || fact.WaitingOn == "human" {
		return intake.Result{}, err
	}
	ref := itemRef(fact.Key, "ask", fact.Ask)
	if fact.Comment != "" {
		ref = itemRef(fact.Key, "comment", fact.Comment)
	}
	return intake.Result{}, e.relayParkedDecision(ctx, tx, fact.Key, fact.Ask, record.ParkedDecision{Ref: ref, Decision: record.DecisionAskReply,
		Actor: fact.Actor.Name(), At: e.decidedAt(fact.Mark), Seq: fact.Mark.Seq})
}

// replyToAsk applies a reply on an ask of the root, or Dispatch's hand-back of an approval
// request, to the ask's mirror row: a reply on an open ask (one with a turn) says it is open on
// that turn, and a reply on a closed ask (no turn) says only that it is closed — not who closed it
// or where, which its own close records whenever it arrives. A reply is the newest reply of its
// thread, and Dispatch takes an ask's turn from its newest reply, the person's when that reply
// records none, as one on a closed ask never does: so a reply on a closed ask leaves the person's
// turn, which is the turn the ask reopens on if Dispatch's settlement restores it. (Only a question
// is ever restored; a closed approval request never reopens, so the moved-request rule that could
// give it the agent's turn never applies here.) A person's act personAct names is recorded, and
// answers the root's wait (personAnswered) — as the reply it is, never as a decline, which only a
// close can be, so a person's reply in the thread of an ask they declined earlier resumes the
// architect on that reply. A session of the root's own tree leaving a question that
// tree opened, or an approval request of the root's closed, armed design gate's document, with the
// person hands it back (declare), unless a newer turn of the ask is already recorded (handsTurn). Any other reply that takes an ask of the root's wait away from the person —
// a session's progress note handing it to the agent's turn — moves the wait (itemLeft).
func (e *Engine) replyToAsk(ctx context.Context, tx pgx.Tx, fact intake.DispatchAskReply) error {
	root, err := e.recordedRoot(ctx, tx, fact.Key)
	if err != nil || root == nil {
		return err
	}
	inTree := false
	if fact.Actor.Kind == "session" {
		if inTree, err = e.store.SessionClaimsTree(ctx, tx, root.Tree, fact.Actor.ID); err != nil {
			return err
		}
	}
	answer, other := personAct(fact)
	change := askChange{seq: fact.Mark.Seq, kind: fact.Kind, artifact: fact.Artifact, state: askOpen, turn: fact.WaitingOn, answer: answer, other: other}
	if fact.WaitingOn == "" {
		change.state, change.turn = askClosed, "human"
	}
	before, after, err := e.mirrorAsk(ctx, tx, *root, fact.Ask, change)
	if err != nil || record.DaemonPersonAsk(fact.Ask) {
		return err
	}
	answers, err := e.answersWait(ctx, tx, *root, after, answer, other)
	switch {
	case err != nil:
		return err
	case answers:
		return e.personAnswered(ctx, tx, *root, fact.Ask, fact.Mark, nil)
	case fact.Actor.Person():
		return nil
	case inTree && fact.WaitingOn == "human" && after.ByTree && after.Question():
		if !change.handsTurn(before) {
			return nil
		}
		return e.declare(ctx, tx, *root, fact.Mark, "question "+fact.Ask+" handed back")
	case inTree && fact.WaitingOn == "human":
		gates, err := e.store.GatesOf(ctx, tx, root.Key)
		if err != nil || !after.GateRequestOf(gateRequestArtifact(e.cfg.Steps, gates)) || !change.handsTurn(before) {
			return err
		}
		return e.declare(ctx, tx, *root, fact.Mark, "approval request "+fact.Ask+" handed back")
	}
	return e.itemLeft(ctx, tx, *root, before, after, record.AnsweredByTurn, fact.Ask)
}

// dispatchApprovalMoved moves an approval request to its agent's turn for a version that moved it
// past the version handed to the person, as Dispatch does, from the request's own ask.edited event:
// whichever request of whichever document it is, bound by any registration or none, and whatever
// order it arrives in beside the request's other events and the gate's registration. It says
// nothing of whether the request is open, and records no person's act. It answers no wait here: the
// version's own artifact.version event answers a root waiting on its gate (answerAwaitedGate), and
// a root at admitted finds the request no longer with the person at the next pass (withHuman).
func (e *Engine) dispatchApprovalMoved(ctx context.Context, tx pgx.Tx, fact intake.DispatchApprovalMoved) (intake.Result, error) {
	root, err := e.recordedRoot(ctx, tx, fact.Key)
	if err != nil || root == nil {
		return intake.Result{}, err
	}
	_, _, err = e.mirrorAsk(ctx, tx, *root, fact.Ask, askChange{seq: fact.Mark.Seq, kind: record.AskApproval, artifact: fact.Artifact,
		turn: "agent"})
	return intake.Result{}, err
}
