package workflow

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func Unresumable(ctx context.Context, store record.Store, tx pgx.Tx, project string, issue record.Issue) (string, error) {
	switch {
	case !issue.HandedOver:
		return "the legion label was removed", nil
	case issue.Lingers() || !record.InWorkflow(issue):
		return "it left the workflow", nil
	}
	claimedBy, err := store.DispatchClaim(ctx, tx, issue.Key)
	if err != nil || claimedBy == "" {
		return "", err
	}
	kind, id, found := strings.Cut(claimedBy, ":")
	if !found || kind == "" || id == "" {
		return fmt.Sprintf("its Dispatch claim is held by %q", claimedBy), nil
	}
	if kind == "session" && id == dispatch.DaemonSession(project) {
		return "", nil
	}
	if kind == "session" {
		ofTree, err := store.SessionOfTree(ctx, tx, issue.Tree, id)
		if err != nil || ofTree {
			return "", err
		}
	}
	return fmt.Sprintf("its Dispatch claim is held by %s", claimedBy), nil
}

func (e *Engine) armed() bool { return len(e.cfg.Steps) > 0 }

func (e *Engine) declare(ctx context.Context, tx pgx.Tx, root record.Issue, mark record.EventMark, what string) error {
	if mark.Seq <= root.HandoutSeq {
		e.logOnCommit(ctx, "workflow: a hand-back at or below the root's last handout declares nothing", "issue", root.Key,
			"what", what, "seq", mark.Seq, "handout_seq", root.HandoutSeq)
		return nil
	}
	return e.store.Declare(ctx, tx, root.Key, mark)
}

type declaredAnswersKey struct{}

type DeclaredAnswer struct {
	Revision int64
	Answered int64
}

type declaredAnswers struct {
	issue string
	asks  map[string]DeclaredAnswer
}

func WithDeclaredAnswers(ctx context.Context, issue string, asks map[string]DeclaredAnswer) context.Context {
	if len(asks) == 0 {
		return ctx
	}
	return context.WithValue(ctx, declaredAnswersKey{}, declaredAnswers{issue: issue, asks: asks})
}

func declaredAnswer(ctx context.Context, issue, ask string, mark record.EventMark) bool {
	owned, ok := ctx.Value(declaredAnswersKey{}).(declaredAnswers)
	if !ok || owned.issue != issue {
		return false
	}
	wait, ok := owned.asks[ask]
	return ok && wait.Revision < mark.Seq && mark.Seq <= wait.Answered
}

func (e *Engine) personAnswered(ctx context.Context, tx pgx.Tx, root record.Issue, ask string, mark record.EventMark, decline *record.AskDecline) error {
	if !root.AwaitingPerson() || root.Awaiting.AnsweredAt != nil {
		return nil
	}
	if declaredAnswer(ctx, root.Key, ask, mark) {
		return e.leaveToDeclaredWait(ctx, tx, root, ask, mark)
	}
	answer, by := "workflow: a person acted on an ask of a root waiting on them", record.AnsweredByReply
	switch {
	case decline != nil:
		answer, by = "workflow: a person declined to answer an ask of a root waiting on them", record.AnsweredByDecline
	case root.Awaiting.Ask == ask:
		answer, by = "workflow: an architect ask was answered", record.AnsweredByAsk
	}
	if !placedAfter(root, mark) {
		e.logOnCommit(ctx, "workflow: a person's act recorded before the wait began answers no wait", "issue", root.Key,
			"ask", ask, "act_seq", mark.Seq, "since_seq", root.Awaiting.Since.Seq)
		return nil
	}
	e.logOnCommit(ctx, answer, "issue", root.Key, "ask", ask)
	return e.answerWait(ctx, tx, root, waitAnswer{by: by, detail: ask})
}

func (e *Engine) leaveToDeclaredWait(ctx context.Context, tx pgx.Tx, root record.Issue, ask string, mark record.EventMark) error {
	if root.Awaiting.Ask != ask || !placedAfter(root, mark) {
		e.logOnCommit(ctx, "workflow: the architect's declared wait owns a person's answer, which answers no other wait of the root", "issue", root.Key,
			"ask", ask, "act_seq", mark.Seq, "waiting_on", root.Awaiting.Ask, "version", root.Awaiting.GateVersion)
		return nil
	}
	e.logOnCommit(ctx, "workflow: the architect's declared wait owns the answer of the ask the root waits on; the root's wait ends, and only the declared wait tells the architect",
		"issue", root.Key, "ask", ask, "act_seq", mark.Seq, "since_seq", root.Awaiting.Since.Seq)
	root.Awaiting = nil
	if err := e.WriteIssue(ctx, tx, root); err != nil {
		return err
	}
	if err := e.store.TakeInThrough(ctx, tx, root.Key, mark.Seq); err != nil {
		return err
	}
	return e.store.MarkIssueMoved(ctx, tx, root.Key, e.now())
}

func (e *Engine) itemLeft(ctx context.Context, tx pgx.Tx, root record.Issue, before, after record.RootAsk, by record.Answer, detail string) error {
	if !root.AwaitingPerson() || root.Awaiting.AnsweredAt != nil || !before.WithHuman() || after.WithHuman() {
		return nil
	}
	gates, err := e.store.GatesOf(ctx, tx, root.Key)
	if err != nil {
		return err
	}
	isRequest := after.GateRequestOf(gateRequestArtifact(e.cfg.Steps, gates))
	if !isRequest && (!before.ByTree || !before.Question()) {
		return nil
	}
	asks, err := e.store.RootAsks(ctx, tx, []string{root.Key})
	if err != nil {
		return err
	}
	onSubject := root.Awaiting.Ask == before.Ask || isRequest && root.Awaiting.GateVersion != 0
	next, ok := waitSubject(asks[root.Key], e.cfg.Steps, gates, root.Awaiting.Since)
	if questions, _ := withHuman(asks[root.Key], nil); !ok && len(questions) > 0 {
		handed := questions[0].WaitingOnSeq
		if handed == 0 {
			handed = questions[0].Seq
		}
		if handed <= max(root.DeclaredSeq, root.Awaiting.Since.Seq) {
			next, ok = record.Awaiting{Ask: questions[0].Ask, Since: root.Awaiting.Since}, true
		}
	}
	if ok {
		if !onSubject {
			return nil
		}
		e.logOnCommit(ctx, "workflow: the item a root waits on left the person, and its wait moves to what is still with them",
			"issue", root.Key, "ask", before.Ask, "next_ask", next.Ask, "next_version", next.GateVersion, "left_by", by)
		root.Awaiting.Ask, root.Awaiting.GateVersion, root.Awaiting.Artifact = next.Ask, next.GateVersion, next.Artifact
		return e.WriteIssue(ctx, tx, root)
	}
	e.logOnCommit(ctx, "workflow: an item of a root's wait left the person, and nothing else is with them", "issue", root.Key,
		"ask", before.Ask, "left_by", by, "detail", detail)
	if root.Awaiting.GateVersion != 0 {
		root.Awaiting = &record.Awaiting{Ask: before.Ask, Since: root.Awaiting.Since}
	}
	return e.answerWait(ctx, tx, root, waitAnswer{by: by, detail: detail})
}

func (e *Engine) catchUpApplied(ctx context.Context, tx pgx.Tx, fact intake.CatchUpApplied) (intake.Result, error) {
	if fact.Through <= 0 {
		return intake.Result{}, nil
	}
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.store.SetCaughtUp(ctx, tx, issue.Key, fact.Through)
}

type waitAnswer struct {
	by       record.Answer
	detail   string
	document record.AnsweredDocument
}

func (e *Engine) answerWait(ctx context.Context, tx pgx.Tx, root record.Issue, a waitAnswer) error {
	at := e.now()
	root.Awaiting.AnsweredAt, root.Awaiting.AnsweredBy, root.Awaiting.AnsweredDetail = &at, a.by, a.detail
	root.Awaiting.AnsweredDocument = nil
	if a.document != (record.AnsweredDocument{}) {
		root.Awaiting.AnsweredDocument = &a.document
	}
	return e.WriteIssue(ctx, tx, root)
}
