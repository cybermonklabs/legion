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

// ReconcileAwaiting moves admitted roots that have handed an ordinary question to a person
// into awaiting_person, or resumes them in place if the person has already acted.
// held excludes roots whose Dispatch event log has not caught up.
func (e *Engine) ReconcileAwaiting(ctx context.Context, tx pgx.Tx, project string, issues []record.Issue, held func(string) bool) ([]string, bool, error) {
	changed, err := e.retireLegacyApprovalWaits(ctx, tx, issues, held)
	if err != nil {
		return nil, false, err
	}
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
		return nil, changed, nil
	}
	token, err := claim.ProjectToken(project)
	if err != nil {
		return nil, false, err
	}
	// A root whose key yields no claim token has no architect claim to read (record.RoleRun's
	// zero value), so it owes its start and keeps its slot.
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

func (e *Engine) retireLegacyApprovalWaits(ctx context.Context, tx pgx.Tx, issues []record.Issue, held func(string) bool) (bool, error) {
	var waits []string
	for _, root := range issues {
		if (held == nil || !held(root.Key)) && claim.IsTreeRoot(root.Key, root.Tree) &&
			root.AwaitingPerson() && root.Awaiting.AnsweredAt == nil && root.Awaiting.GateVersion != 0 {
			waits = append(waits, root.Key)
		}
	}
	if len(waits) == 0 {
		return false, nil
	}
	asks, err := e.store.RootAsks(ctx, tx, waits)
	if err != nil {
		return false, err
	}
	for _, root := range issues {
		if len(waits) == 0 {
			break
		}
		if root.Key != waits[0] {
			continue
		}
		waits = waits[1:]
		if next, ok := waitSubject(asks[root.Key], root.Awaiting.Since); ok {
			root.Awaiting = &next
			if err := e.WriteIssue(ctx, tx, root); err != nil {
				return false, err
			}
		} else if err := e.answerWait(ctx, tx, root, record.AnsweredByClosed, retiredDesignWait); err != nil {
			return false, err
		}
	}
	return true, nil
}

const retiredDesignWait = "Legion ended the design approval wait"

// Earlier releases stored distinctions between human approval, an ancestor's approval,
// and a wait ended without approval in the answer text.
const gateOffAnswer = ", answered with the design gate off"
const basisOpenedAnswer = ", opened on an ancestor's approval: "

// Stored detail delimiters allow a resume to describe the act that happened before the upgrade.
const basisEndedAnswer = "the wait on an ancestor's approval ended: "
const basisEndedAfter = "\n" + basisEndedAnswer

// answeredAct is the detail of the act that answered a wait, with what ended a step's wait on an
// ancestor's request after it (basisEndedAfter) left out. Every reader that compares or prints the
// act's detail reads this.
func answeredAct(detail string) string {
	act, _, _ := strings.Cut(detail, basisEndedAfter)
	return act
}

// basisEndsAfter is what ended a step's wait on an ancestor's request after the act that answered
// the wait, one entry for each end, oldest first; none for a detail that holds none
// (basisEndedAfter).
func basisEndsAfter(detail string) []string {
	return strings.Split(detail, basisEndedAfter)[1:]
}

// act is what ReconcileAwaiting does with one root.
type act int

const (
	// actStay leaves the root as it is.
	actStay act = iota
	// actEnter moves the root into awaiting_person.
	actEnter
	// actTellInPlace resumes the root's architect where it stands, its slot kept.
	actTellInPlace
	// actTakeIn clears what the root handed back (Store.ClearDeclared): none of it is still with
	// the person, and the running architect has the act that took it away, so no later change of
	// the record may start a wait from that hand-back.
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

// awaitDecision is decideAwait's answer: the act, why, the wait the root enters or is told of
// (Waiting), and for actTellInPlace the act that already answered it (Answer, Detail).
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
		return awaitDecision{Why: "it is not an admitted root of a tree in the workflow whose spec its architect is still writing"}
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

func questionsWithHuman(asks []record.RootAsk) []record.RootAsk {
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
	if questions := questionsWithHuman(asks); len(questions) > 0 {
		return record.Awaiting{Ask: questions[0].Ask, Since: since}, true
	}
	return record.Awaiting{}, false
}

// owed says whether the architect has not yet taken the work it was last given, and how: a start
// still queued for it, no claim yet, a claim still starting, or a task it has not confirmed.
//
// The daemon's own delivery of a relaunch's record is no work it was given (supervise.HoldsTask):
// it names no person's decision, only the sentence of what the relaunch ended, which the
// architect reads whether or not the root waits — entering the wait leaves the architect running.
// So it holds neither the wait nor the telling of a person's act, which would otherwise wait
// behind that sentence for as long as the agent's own turns kept it unread
// (dispatch://INFRA-3276 R3). Nor is news of the approved design alone, queued as a start
// (startsWork) or held as a task (supervise.HoldsWork): it hands the architect no work of the
// root's, and the start can wait on its backoff for as long as the architect's turn runs.
func owed(run record.RoleRun) (string, bool) {
	if queuedStart(run) {
		return "has a start still queued", true
	}
	held := run.Claim
	switch {
	case held == nil:
		return "has no claim yet", true
	case slices.Contains([]supervise.ClaimState{supervise.StateQueued, supervise.StateLaunchUncertain, supervise.StateLaunching,
		supervise.StateShimConnected, supervise.StateRegistered}, held.State):
		return fmt.Sprintf("is still starting (%s)", held.State), true
	case supervise.HoldsWork(held.Pending) && held.Pending.ConfirmedAt.IsZero():
		return "has not taken its task yet", true
	}
	return "", false
}

// The mirror can receive an answer after the architect hands work back but before
// the admission pass sees that hand-back.
func answeredSince(waiting record.Awaiting, asks []record.RootAsk) (record.Answer, string, bool) {
	since := waiting.Since.Seq
	for _, ask := range asks {
		if seq := ask.PersonActSeq(); ask.Kind != record.AskApproval && ask.Ask == waiting.Ask && seq > since {
			return answerOfAct(ask, seq, record.AnsweredByAsk), ask.Ask, true
		}
	}
	for _, ask := range asks {
		if seq := ask.PersonActSeq(); ask.Kind != record.AskApproval && seq > since {
			return answerOfAct(ask, seq, record.AnsweredByReply), ask.Ask, true
		}
	}
	return "", "", false
}

// answerOfAct is how the person's act at seq on ask answered the wait: their decline of it where
// that act is the ask's own close and the mirror records a decline, else otherwise, which is
// whether the ask is the one the wait names.
func answerOfAct(ask record.RootAsk, seq int64, otherwise record.Answer) record.Answer {
	if ask.Decline != nil && seq == ask.ClosedSeq {
		return record.AnsweredByDecline
	}
	return otherwise
}

// enterAwaiting moves root into awaiting_person on waiting, which keeps the slot the root holds:
// a root in awaiting_person keeps its row through that wait (record.KeepsSlot), even where it
// waits on another issue as well (blockers.waitsOf leaves it out). The architect stays live to
// read the person's answer. The controller is told nothing: its skill does nothing for the wait,
// and the state names it (`phase: awaiting_person`, `waitingOn`) to any reader who asks.
func (e *Engine) enterAwaiting(ctx context.Context, tx pgx.Tx, root record.Issue, waiting record.Awaiting, reason string) error {
	// The root's task keeps its place (moveTask): the wait comes before its first step, so the task
	// has not started, and awaiting_person, like admitted, is a phase of the architect before it.
	// The wait is the root's own state (record.Issue.Awaiting), which the one function reads over
	// that admitted (derivedStanding), so the write gives no phase.
	root.Awaiting = &waiting
	if err := e.WriteIssue(ctx, tx, root); err != nil {
		return err
	}
	// The root moves from admitted into awaiting_person here, which is a phase change and so a
	// movement (record.Store.MarkIssueMoved, the rule in dispatchIssue). The wait is reached
	// from a root standing at admitted (ReconcileAwaiting's own read), so this write never
	// re-asserts the phase the record carries, and no fact of its own brings it: the pass
	// decides it from the record on any fact at all, so nothing else would mark it. Unmarked,
	// a root that waits on a person carries the stamp of whatever last moved it before the
	// wait, and the stall rule would read the wait itself as stillness of that age.
	if err := e.store.MarkIssueMoved(ctx, tx, root.Key, e.now()); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: root waits on a person and keeps its admission slot", "issue", root.Key, "tree", root.Tree,
		"reason", reason, "since_seq", waiting.Since.Seq)
	return nil
}

// tellInPlace gives the architect of a root it would have released the resume task naming the act
// that already answered its hand-back. It moves nothing: the root stays in its phase, and its
// slot row is as admission left it.
func (e *Engine) tellInPlace(ctx context.Context, tx pgx.Tx, root record.Issue, decision awaitDecision) error {
	waiting := decision.Waiting
	at := e.now()
	waiting.AnsweredAt, waiting.AnsweredBy, waiting.AnsweredDetail = &at, decision.Answer, decision.Detail
	e.logOnCommit(ctx, "workflow: a person already acted on what the root handed back; its architect is told where it stands", "issue", root.Key,
		"answered_by", decision.Answer, "detail", decision.Detail, "since_seq", waiting.Since.Seq)
	return e.ResumeAwaitedRoot(ctx, tx, root, waiting)
}

// ResumeAwaitedRoot records a new architect entry so a lost delivery can be sent again.
// The entry keeps the answer; each send reads the current questions from the ask mirror.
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
	if err := e.enqueue(ctx, tx, root.Key, record.SuperviseRequest{
		Op: "start", Tree: root.Tree, Role: claim.RoleArchitect, Generation: root.GenerationOf("start", claim.RoleArchitect), Awaiting: &waiting, Entry: entry,
	}); err != nil {
		return err
	}
	return e.store.MarkIssueMoved(ctx, tx, root.Key, e.now())
}

func ResumeAwaitedRootTask(ctx context.Context, tx pgx.Tx, store record.Store, key string, waiting record.Awaiting) (string, error) {
	asks, err := store.RootAsks(ctx, tx, []string{key})
	if err != nil {
		return "", err
	}
	return resumeTask(key, waiting, asks[key]), nil
}

func resumeTask(key string, waiting record.Awaiting, asks []record.RootAsk) string {
	answer := answeredAct(waiting.AnsweredDetail)
	var task strings.Builder
	switch waiting.AnsweredBy {
	case record.AnsweredByApproval:
		version, noApproval := strings.CutSuffix(answer, gateOffAnswer)
		version, basis, fromAncestor := strings.Cut(version, basisOpenedAnswer)
		switch {
		case noApproval:
			fmt.Fprintf(&task, "Legion ended the design approval wait on %s without a person's approval.", key)
		case fromAncestor:
			fmt.Fprintf(&task, "An ancestor's approval answered the design wait on %s at %s: %s. No person approved your document at that version.", key, version, basis)
		default:
			fmt.Fprintf(&task, "An approval answered the design wait on %s at %s. Read the approval in Dispatch.", key, version)
		}
	case record.AnsweredByChanges:
		if reason, ended := strings.CutPrefix(answer, basisEndedAnswer); ended {
			fmt.Fprintf(&task, "Your wait on an ancestor's approval request ended: %s", reason)
		} else {
			fmt.Fprintf(&task, "A person requested changes to your document on %s at %s. Read the review and any later decisions in Dispatch.", key, answer)
		}
	case record.AnsweredByVersion:
		fmt.Fprintf(&task, "A newer document version on %s, %s, handed the approval request back to you. Read it and the request's thread.", key, answer)
	case record.AnsweredByRetraction:
		fmt.Fprintf(&task, "Your ask %s on %s was retracted when its ask block left the spec, so no person will answer it. "+
			"Read the spec as it stands; if you still need the decision, ask again.", waiting.Ask, key)
	case record.AnsweredByClosed:
		if waiting.GateVersion != 0 && answer == retiredDesignWait {
			fmt.Fprintf(&task, "%s on %s without recording an approval. Check Dispatch for any required approval before starting implementation.", retiredDesignWait, key)
		} else {
			fmt.Fprintf(&task, "Your ask %s on %s was closed by %s, so no person will answer it. Read its thread; if you still need the decision, ask again.", waiting.Ask, key, answer)
		}
	case record.AnsweredByAsk:
		fmt.Fprintf(&task, "A person answered your ask %s on %s, or replied in its thread; read it.", waiting.Ask, key)
	case record.AnsweredByReply:
		fmt.Fprintf(&task, "A person answered or replied in the thread of ask %s on %s; read that thread.", answer, key)
	case record.AnsweredByTurn:
		fmt.Fprintf(&task, "A session's reply handed your question %s on %s to your turn, so no person is asked anything there; read its thread.", answer, key)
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
	for _, ended := range basisEndsAfter(waiting.AnsweredDetail) {
		fmt.Fprintf(&task, " Your wait on an ancestor's approval request also ended: %s", ended)
	}
	var yours, still []string
	for _, ask := range asks {
		if ask.ByTree && ask.Question() && ask.Open && ask.WaitingOn == "agent" {
			yours = append(yours, "ask "+ask.Ask)
		}
	}
	for _, ask := range questionsWithHuman(asks) {
		still = append(still, "ask "+ask.Ask)
	}
	if len(yours) > 0 {
		fmt.Fprintf(&task, " Waiting on you: %s; read each thread and reply.", strings.Join(yours, ", "))
	}
	if len(still) > 0 {
		fmt.Fprintf(&task, " Still with the person: %s.", strings.Join(still, ", "))
	}
	task.WriteString(" Continue.")
	return task.String()
}

// recordedDecline is the decline the mirror holds for ask, nil where no person declined it: it
// carries the sentences Dispatch wrote for the asking agent and the person's own note, which the
// resume prints. A record holding no such row — a decline mirrored by a release before this one,
// or a row a later read has not reached — leaves the resume naming the ask alone.
func recordedDecline(asks []record.RootAsk, ask string) *record.AskDecline {
	for i := range asks {
		if asks[i].Ask == ask && asks[i].Decline != nil {
			return asks[i].Decline
		}
	}
	return nil
}
