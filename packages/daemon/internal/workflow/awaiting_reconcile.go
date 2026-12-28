package workflow

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (e *Engine) ReconcileAwaiting(ctx context.Context, tx pgx.Tx, project string, issues []record.Issue, held func(string) bool) ([]string, bool, error) {
	var roots []record.Issue
	for _, issue := range issues {
		if held != nil && held(issue.Key) {
			continue
		}
		if claim.IsTreeRoot(issue.Key, issue.Tree) &&
			issue.Phase == phase.Admitted && issue.DeclaredSeq != 0 {
			roots = append(roots, issue)
		}
	}
	if len(roots) == 0 {
		return nil, false, nil
	}
	token, err := claim.ProjectToken(project)
	if err != nil {
		return nil, false, err
	}
	keys := make([]string, len(roots))
	tokens := make([]claim.Token, len(roots))
	var runKeys []record.RoleRunKey
	for i, root := range roots {
		keys[i] = root.Key
		architect, err := claim.NewToken(token, root.Key, claim.RoleArchitect)
		if err != nil {
			continue
		}
		tokens[i] = architect
		runKeys = append(runKeys, record.RunKey(architect, root, claim.RoleArchitect))
	}
	asks, err := e.store.RootAsks(ctx, tx, keys)
	if err != nil {
		return nil, false, err
	}
	runs, err := e.store.RoleRuns(ctx, tx, runKeys)
	if err != nil {
		return nil, false, err
	}
	slots, err := e.store.Slots(ctx, tx)
	if err != nil {
		return nil, false, err
	}
	slotted := make(map[string]struct{}, len(slots))
	for _, slot := range slots {
		slotted[slot.Issue] = struct{}{}
	}
	var entered []string
	changed := false
	for i, root := range roots {
		unresumable, err := Unresumable(ctx, e.store, tx, project, root)
		if err != nil {
			return nil, false, err
		}
		_, holds := slotted[root.Key]
		view := awaitView{Root: root, Slotted: holds, Unresumable: unresumable, Run: runs[tokens[i]], Asks: asks[root.Key]}
		for _, member := range issues {
			if member.Tree == root.Key && member.Key != root.Key {
				view.Members = append(view.Members, member)
			}
		}
		decision := decideAwait(view)
		switch decision.Act {
		case actEnter:
			if err := e.enterAwaiting(ctx, tx, root, decision.Waiting, decision.Why); err != nil {
				return nil, false, err
			}
			entered = append(entered, root.Key)
			changed = true
		case actTellInPlace:
			if err := e.tellInPlace(ctx, tx, root, decision); err != nil {
				return nil, false, err
			}
			changed = true
		case actTakeIn:
			if err := e.store.ClearDeclared(ctx, tx, root.Key); err != nil {
				return nil, false, err
			}
			e.logOnCommit(ctx, "workflow: what a root handed back is no longer with the person, so it starts no wait", "issue", root.Key,
				"declared_seq", root.DeclaredSeq)
			changed = true
		default:
			pg.OnCommit(ctx, func() {
				e.log.Debug("workflow: a root that handed work to a person starts no wait on that person", "issue", root.Key, "why", decision.Why)
			})
		}
	}
	return entered, changed, nil
}

type act int

const (
	actStay act = iota
	actEnter
	actTellInPlace
	actTakeIn
)

type awaitView struct {
	Root        record.Issue
	Slotted     bool
	Members     []record.Issue
	Unresumable string
	Run         record.RoleRun
	Asks        []record.RootAsk
}

type awaitDecision struct {
	Act     act
	Why     string
	Waiting record.Awaiting
	Answer  record.Answer
	Detail  string
}

func decideAwait(v awaitView) awaitDecision {
	root := v.Root
	switch {
	case !record.CanWaitOnPerson(root, v.Slotted):
		if !v.Slotted && root.ReleasedForWaitAt == nil {
			return awaitDecision{Why: "the daemon has not started it, so it holds no admission slot"}
		}
		return awaitDecision{Why: "it is not an admitted root of a tree in the workflow"}
	case root.DeclaredSeq == 0:
		return awaitDecision{Why: "its architect has handed nothing to a person since it was last given work"}
	}
	since := record.EventMark{Seq: root.DeclaredSeq, At: root.DeclaredAt}
	waiting, ok := waitSubject(v.Asks, since)
	if !ok {
		return awaitDecision{Act: actTakeIn, Why: "nothing it handed back is still with the person"}
	}
	for _, member := range v.Members {
		if record.InWorkflow(member) && member.Phase != phase.Admitted {
			return awaitDecision{Why: fmt.Sprintf("%s of its tree is in %s", member.Key, member.Phase)}
		}
	}
	if v.Unresumable != "" {
		return awaitDecision{Why: "it could not resume: " + v.Unresumable}
	}
	if why, ok := owed(v.Run); ok {
		return awaitDecision{Why: "its architect " + why}
	}
	if answer, detail, ok := answeredSince(waiting, v.Asks); ok {
		return awaitDecision{Act: actTellInPlace, Why: "a person already acted after its hand-back", Waiting: waiting, Answer: answer, Detail: detail}
	}
	return awaitDecision{Act: actEnter, Why: fmt.Sprintf("question %s is awaiting an answer", waiting.Ask), Waiting: waiting}
}

func withHuman(asks []record.RootAsk) []record.RootAsk {
	var questions []record.RootAsk
	for _, ask := range asks {
		if ask.ByTree && ask.Question() && ask.WithHuman() {
			questions = append(questions, ask)
		}
	}
	slices.SortFunc(questions, func(a, b record.RootAsk) int {
		return cmp.Or(cmp.Compare(a.WaitingOnSeq, b.WaitingOnSeq), cmp.Compare(a.Seq, b.Seq), cmp.Compare(a.Ask, b.Ask))
	})
	return questions
}

func waitSubject(asks []record.RootAsk, since record.EventMark) (record.Awaiting, bool) {
	questions := withHuman(asks)
	if len(questions) == 0 {
		return record.Awaiting{}, false
	}
	return record.Awaiting{Ask: questions[0].Ask, Since: since}, true
}

func owed(run record.RoleRun) (string, bool) {
	if run.StartQueued() {
		return "has a start still queued", true
	}
	held := run.Claim
	switch {
	case held == nil:
		return "has no claim yet", true
	case held.State == supervise.StateQueued && held.Launch == 0,
		slices.Contains([]supervise.ClaimState{supervise.StateLaunching,
			supervise.StateShimConnected, supervise.StateRegistered}, held.State):
		return fmt.Sprintf("is still starting (%s)", held.State), true
	case supervise.HoldsTask(held.Pending) && held.Pending.ConfirmedAt.IsZero():
		return "has not taken its task yet", true
	}
	return "", false
}

func answeredSince(waiting record.Awaiting, asks []record.RootAsk) (record.Answer, string, bool) {
	since := waiting.Since.Seq
	for _, ask := range asks {
		if seq := ask.PersonActSeq(); ask.Ask == waiting.Ask && seq > since {
			return answerOfAct(ask, seq, record.AnsweredByAsk), ask.Ask, true
		}
	}
	for _, ask := range asks {
		if seq := ask.PersonActSeq(); seq > since {
			return answerOfAct(ask, seq, record.AnsweredByReply), ask.Ask, true
		}
	}
	return "", "", false
}

func answerOfAct(ask record.RootAsk, seq int64, otherwise record.Answer) record.Answer {
	if ask.Decline != nil && seq == ask.ClosedSeq {
		return record.AnsweredByDecline
	}
	return otherwise
}

func (e *Engine) enterAwaiting(ctx context.Context, tx pgx.Tx, root record.Issue, waiting record.Awaiting, reason string) error {
	root.Awaiting = &waiting
	if err := e.WriteIssue(ctx, tx, root); err != nil {
		return err
	}
	if err := e.store.MarkIssueMoved(ctx, tx, root.Key, e.now()); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: root waits on a person and keeps its admission slot", "issue", root.Key, "tree", root.Tree,
		"reason", reason, "since_seq", waiting.Since.Seq)
	return nil
}

func (e *Engine) tellInPlace(ctx context.Context, tx pgx.Tx, root record.Issue, decision awaitDecision) error {
	waiting := decision.Waiting
	at := e.now()
	waiting.AnsweredAt, waiting.AnsweredBy, waiting.AnsweredDetail = &at, decision.Answer, decision.Detail
	e.logOnCommit(ctx, "workflow: a person already acted on what the root handed back; its architect is told where it stands", "issue", root.Key,
		"answered_by", decision.Answer, "detail", decision.Detail, "since_seq", waiting.Since.Seq)
	return e.ResumeAwaitedRoot(ctx, tx, root, waiting)
}

func (e *Engine) ResumeAwaitedRoot(ctx context.Context, tx pgx.Tx, root record.Issue, waiting record.Awaiting) error {
	if err := e.store.StartHandout(ctx, tx, root.Key); err != nil {
		return err
	}
	task, err := ResumeAwaitedRootTask(ctx, tx, e.store, root.Key, waiting)
	if err != nil {
		return err
	}
	entry, err := e.EnterArchitect(ctx, tx, root, task, &waiting)
	if err != nil {
		return err
	}
	stopped, err := e.architectStopped(ctx, tx, root)
	if err != nil {
		return err
	}
	if stopped {
		e.logOnCommit(ctx, "workflow: a person acted on what the root handed back, but a person or the controller stopped its architect; "+
			"the answer waits as the architect's task for the start that lifts the stop, and nothing starts now",
			"issue", root.Key, "answered_by", waiting.AnsweredBy, "entry", entry)
		return e.store.MarkIssueMoved(ctx, tx, root.Key, e.now())
	}
	if err := e.enqueue(ctx, tx, root.Key, record.SuperviseRequest{
		Op: "start", Tree: root.Tree, Role: claim.RoleArchitect, Generation: root.GenerationOf("start", claim.RoleArchitect), Awaiting: &waiting, Entry: entry,
	}); err != nil {
		return err
	}
	return e.store.MarkIssueMoved(ctx, tx, root.Key, e.now())
}

// architectStopped reports whether the stop mark of a person's or the controller's stop holds the root's
// architect (supervise.Claim.StopHolds). An engine with no claim reader sees no mark.
func (e *Engine) architectStopped(ctx context.Context, tx pgx.Tx, root record.Issue) (bool, error) {
	if e.cfg.Pods == nil {
		return false, nil
	}
	token, err := stepClaim(root, root.Key, claim.RoleArchitect)
	if err != nil {
		return false, err
	}
	held, found, err := e.cfg.Pods.ClaimByToken(ctx, tx, string(token))
	if err != nil || !found {
		return false, err
	}
	return held.StopHolds(), nil
}

func ResumeAwaitedRootTask(ctx context.Context, tx pgx.Tx, store record.Store, key string, waiting record.Awaiting) (string, error) {
	asks, err := store.RootAsks(ctx, tx, []string{key})
	if err != nil {
		return "", err
	}
	return resumeTask(key, waiting, asks[key]), nil
}

func resumeTask(key string, waiting record.Awaiting, asks []record.RootAsk) string {
	answer := waiting.AnsweredDetail
	var task strings.Builder
	switch waiting.AnsweredBy {
	case record.AnsweredByRetraction:
		fmt.Fprintf(&task, "Your ask %s on %s was retracted when its ask block left the spec, so no person will answer it. "+
			"Read the spec as it stands; if you still need the decision, ask again.", waiting.Ask, key)
	case record.AnsweredByClosed:
		fmt.Fprintf(&task, "Your ask %s on %s was closed by %s, so no person will answer it. Read its thread; if you still need the decision, ask again.",
			waiting.Ask, key, answer)
	case record.AnsweredByAsk:
		fmt.Fprintf(&task, "A person answered your ask %s on %s, or replied in its thread; read it.", waiting.Ask, key)
	case record.AnsweredByReply:
		fmt.Fprintf(&task, "A person answered or replied in the thread of ask %s on %s; read that thread.", answer, key)
	case record.AnsweredByTurn:
		fmt.Fprintf(&task, "A session's reply handed your question %s on %s to your turn, so no person is asked anything there; read its thread.",
			answer, key)
	case record.AnsweredByDecline:
		fmt.Fprintf(&task, "A person declined to answer your ask %s on %s.", answer, key)
		if decline := recordedDecline(asks, answer); decline != nil {
			if decline.Words != "" {
				fmt.Fprintf(&task, " %s", decline.Words)
			}
			if decline.Note != "" {
				fmt.Fprintf(&task, " Their note: %q", decline.Note)
			}
		}
	default:
		fmt.Fprintf(&task, "A person acted on %s; read the issue's asks and its spec.", key)
	}
	var still, yours []string
	for _, ask := range withHuman(asks) {
		still = append(still, "ask "+ask.Ask)
	}
	for _, ask := range asks {
		if ask.Open && ask.WaitingOn == "agent" && ask.ByTree && ask.Question() {
			yours = append(yours, "ask "+ask.Ask)
		}
	}
	if len(yours) > 0 {
		fmt.Fprintf(&task, " Waiting on you: %s; read each thread and reply.", strings.Join(yours, ", "))
	}
	if len(still) > 0 {
		fmt.Fprintf(&task, " Still with the person: %s. Hand each one back once you have done what the answer asks — a reply in its thread that "+
			"leaves the turn with the person — or close it if you no longer need it. Handing one back starts your next wait; then end your turn.",
			strings.Join(still, ", "))
	} else {
		task.WriteString(" Continue.")
	}
	return task.String()
}

func recordedDecline(asks []record.RootAsk, ask string) *record.AskDecline {
	for i := range asks {
		if asks[i].Ask == ask && asks[i].Decline != nil {
			return asks[i].Decline
		}
	}
	return nil
}
