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

func (e *Engine) recordedRoot(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil || !claim.IsTreeRoot(issue.Key, issue.Tree) {
		return nil, err
	}
	return issue, nil
}

type askState int

const (
	askStateUnsaid askState = iota
	askOpen
	askClosed
)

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

func (c askChange) apply(row *record.RootAsk) {
	keepKind(row, c.kind)
	if c.artifact != "" {
		row.Artifact = c.artifact
	}
	row.ByTree = row.ByTree || c.byTree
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

func (c askChange) handsTurn(before record.RootAsk) bool {
	return c.turn == "human" && c.seq > before.WaitingOnSeq
}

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

func keepKind(row *record.RootAsk, kind string) {
	if kind == record.AskQuestion || kind == record.AskApproval {
		row.Kind = kind
	}
}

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

func (e *Engine) gateArtifacts(ctx context.Context, tx pgx.Tx, root record.Issue) ([]string, error) {
	gates, err := e.store.GatesOf(ctx, tx, root.Key)
	if err != nil {
		return nil, err
	}
	return gateDocuments(gates), nil
}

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

func (e *Engine) dispatchAskOpened(ctx context.Context, tx pgx.Tx, fact intake.DispatchAskOpened) (intake.Result, error) {
	if err := e.forgetUndoneDecision(ctx, tx, fact.Key, fact.Ask, fact.Mark, fact.WithdrawnAnswerAt); err != nil {
		return intake.Result{}, err
	}
	if err := e.forgetWithdrawnApproval(ctx, tx, fact); err != nil {
		return intake.Result{}, err
	}
	root, err := e.recordedRoot(ctx, tx, fact.Key)
	if err != nil || root == nil {
		return intake.Result{}, err
	}
	byTree := false
	if fact.AuthorSession != "" {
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

func (e *Engine) dispatchAskRestored(ctx context.Context, tx pgx.Tx, fact intake.DispatchAskRestored) (intake.Result, error) {
	if fact.Open {
		if err := e.forgetUndoneDecision(ctx, tx, fact.Key, fact.Ask, fact.Mark, nil); err != nil {
			return intake.Result{}, err
		}
	}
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

func (e *Engine) dispatchAskClosed(ctx context.Context, tx pgx.Tx, fact intake.DispatchAskClosed) (intake.Result, error) {
	if err := e.readBasisOnCue(ctx, tx, fact); err != nil {
		return intake.Result{}, err
	}
	if err := e.closeAsk(ctx, tx, fact); err != nil || !record.RelaysAskAnswer(fact.Kind) {
		return intake.Result{}, err
	}
	row, err := e.store.RootAsk(ctx, tx, fact.Key, fact.Ask)
	if err != nil || row != nil && (row.ClosedSeq != fact.Mark.Seq || row.Open) {
		return intake.Result{}, err
	}
	decision := record.DecisionAskResolved
	if fact.State == "answered" {
		decision = record.DecisionAskAnswered
	}
	return intake.Result{}, e.relayParkedDecision(ctx, tx, fact.Key, fact.Ask, record.ParkedDecision{Ref: itemRef(fact.Key, "ask", fact.Ask),
		Decision: decision, Actor: fact.Actor.Name(), At: e.decidedAt(fact.Mark), Seq: fact.Mark.Seq})
}

func (e *Engine) decidedAt(mark record.EventMark) time.Time {
	if mark.At.IsZero() {
		return e.now()
	}
	return mark.At
}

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
	if err != nil {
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

func (e *Engine) dispatchAskReply(ctx context.Context, tx pgx.Tx, fact intake.DispatchAskReply) (intake.Result, error) {
	if err := e.replyToAsk(ctx, tx, fact); err != nil || fact.WaitingOn == "human" {
		return intake.Result{}, err
	}
	ref := itemRef(fact.Key, "ask", fact.Ask)
	if fact.Comment != "" {
		ref = itemRef(fact.Key, "comment", fact.Comment)
	}
	return intake.Result{}, e.relayParkedDecision(ctx, tx, fact.Key, fact.Ask, record.ParkedDecision{Ref: ref, Decision: record.DecisionAskReply,
		Actor: fact.Actor.Name(), At: e.decidedAt(fact.Mark), Seq: fact.Mark.Seq})
}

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
	if err != nil {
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

func (e *Engine) dispatchApprovalMoved(ctx context.Context, tx pgx.Tx, fact intake.DispatchApprovalMoved) (intake.Result, error) {
	root, err := e.recordedRoot(ctx, tx, fact.Key)
	if err != nil || root == nil {
		return intake.Result{}, err
	}
	_, _, err = e.mirrorAsk(ctx, tx, *root, fact.Ask, askChange{seq: fact.Mark.Seq, kind: record.AskApproval, artifact: fact.Artifact,
		turn: "agent"})
	return intake.Result{}, err
}
