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
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// ReconcileAwaiting moves each admitted root of project that now waits only on a person into
// awaiting_person, or, when a person already acted after its wait would begin, gives its
// architect the resume task where it stands. It reads only the record, so the same record gives
// the same decision, and admission calls it on every pass (admit.operation.promoteHolds): a guard
// that clears on any path — a member leaving, a claim released, the label put back, the
// architect's start taken — is seen at the next fact. issues is the caller's snapshot of
// project's records (admission's LiveIssues, which names the project), and held names each root
// the caller still holds for the Dispatch consumer to catch up (nil holds none): a root whose
// listing is ahead of the record decides nothing until the consumer has reached it, so a question
// already answered on Dispatch does not start a wait here first. It returns the roots that entered
// awaiting_person, which keep the slots they hold, and whether it wrote any issue of the snapshot,
// which the caller then reads again.
//
// It reads the slot rows once for the pass, because a root waits on a person only while the
// daemon has started it, which is what its slot row says (record.CanWaitOnPerson,
// decideAwait's rule 0); the wait itself keeps that row (record.KeepsSlot). For an admitted
// root the work it hands over is the architect writing the design, before its design is complete
// (its plan given, record.ReadDesigned). That is the spec's own condition, and the boot's catch-up
// reads the roots this pass can move (record.CatchesUp) by that same predicate.
func (e *Engine) ReconcileAwaiting(ctx context.Context, tx pgx.Tx, project string, issues []record.Issue, held func(string) bool) ([]string, bool, error) {
	changed := false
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
	designed, err := record.ReadDesigned(ctx, tx, e.store, roots)
	if err != nil {
		return nil, false, err
	}
	var entered []string
	for i, root := range roots {
		documents, err := e.designDocuments(ctx, tx, root)
		if err != nil {
			return nil, false, err
		}
		unresumable, err := Unresumable(ctx, e.store, tx, project, root)
		if err != nil {
			return nil, false, err
		}
		_, holds := slotted[root.Key]
		_, complete := designed[root.Key]
		view := awaitView{Root: root, Slotted: holds, Designed: complete, Unresumable: unresumable, Run: runs[tokens[i]], Asks: asks[root.Key],
			Documents: documents}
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
			store.OnCommit(ctx, func() {
				e.log.Debug("workflow: a root that handed work to a person starts no wait on that person", "issue", root.Key, "why", decision.Why)
			})
		}
	}
	return entered, changed, nil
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

// awaitView is what decideAwait reads of one root: its record, whether it holds an admission slot
// (Slotted, read from the slot rows by ReconcileAwaiting), whether its design is complete
// (Designed, record.ReadDesigned), the other members of its tree, why it could not resume
// (Unresumable, "" when it could), its architect's run at the root's generation, its asks' mirror
// rows, and the document of each of its design documents the record caches (Documents): the
// answer of an approval request of one of them is a review rather than a person's act on an ask
// (RootAsk.PersonActSeq).
type awaitView struct {
	Root        record.Issue
	Slotted     bool
	Designed    bool
	Members     []record.Issue
	Unresumable string
	Run         record.RoleRun
	Asks        []record.RootAsk
	Documents   []string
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

// decideAwait is the rule for whether a root waits on a person, checked cheapest first:
//
//  0. a root not at admitted, lingering, out of the workflow, or one that holds no admission
//     slot — one the daemon has not started, or one that gave its slot back to wait on another
//     issue (record.CanWaitOnPerson) — stays;
//  1. one whose architect handed nothing back since it was last given work (DeclaredSeq) stays;
//  2. one with nothing still with the person (withHuman) takes in what it handed back
//     (actTakeIn): that was answered or closed first, and the running architect has that act;
//  3. one whose tree has a member in a phase stays, since its tree is at work and the root does
//     not wait only on a person;
//  4. one that could not resume (Unresumable) stays, since released, nothing could resume it;
//  5. one whose architect still owes the work it was given — a start queued, a claim still
//     starting, a task not yet taken (owed) — stays: the wait begins only after that task is taken;
//  6. otherwise the wait begins at the newest hand-back (DeclaredSeq), on the oldest question still
//     with the person. When a person's act Dispatch recorded after that start is already in the
//     record (answeredSince), the architect is told of it where it stands (actTellInPlace);
//     otherwise the root enters awaiting_person (actEnter).
//
// Rule 0 is the spec's own condition (dispatch://INFRA-980, "Which issue needs a slot"): a root
// enters awaiting_person only while it holds a slot, which now says the daemon has started it
// and it stands in a phase that keeps a slot (record.KeepsSlot); a root at admitted keeps that slot
// through a wait on another issue (blockers.waitsOf). It is read as the root's own slot row
// (awaitView.Slotted). A root still waiting in line for its first slot holds none, so it starts no
// wait however its architect's hand-back stands — a re-admitted root the old architect declared
// on again before the linger's suspend ran is kept out by this rule, not by rule 1. The boot's
// catch-up of the roots this pass can move calls the same predicate (record.CatchesUp).
//
// The predicate reads whether the root's design is complete as well, because a root whose plan is
// given has its tasks and children do the work: the row says the daemon started the root and
// nothing about work it has now, so the row alone would let such a root wait on a person.
// Entering the wait there would stop nothing and free nothing; its own architect stays live to
// answer the person either way; and it would take every first-phase member of the tree out of the
// line (record.Waiting), stopping the children it waits for.
func decideAwait(v awaitView) awaitDecision {
	root := v.Root
	switch {
	// Rule 0 is record.CanWaitOnPerson alone: it tests the phase, the linger and the workflow,
	// and through AtWork that the issue is a tree root whose design is not complete, so every
	// standing a second case here could reject it rejects already. Only what to say of a
	// rejection is decided here, and whether the daemon started the root is what divides the
	// two: a root it has never started, and one it started whose own standing no longer lets it
	// wait. Two facts say it started the root: the slot row, and the mark of a row a pass took
	// back for a wait on another issue (record.Issue.ReleasedForWaitAt, blockers.waitsOf), since
	// such a root holds no row and was started all the same. blockers.startedIssues counts a
	// third, an owed start (record.LineFacts.Owed), and rule 0 does not read it: this rule
	// divides by what the record holds of the root's present standing, its row or the mark of the
	// row it gave back, and an owed start is a start its worker still waits to be given, not a
	// standing. A root at admitted that owes one and holds neither reads the never-started reason;
	// the decision is actStay either way, so only the reason could differ.
	case !record.CanWaitOnPerson(root, v.Designed, v.Slotted):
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
	if answer, detail, ok := answeredSince(waiting, v.Asks, v.Documents); ok {
		return awaitDecision{Act: actTellInPlace, Why: "a person already acted after its hand-back", Waiting: waiting, Answer: answer, Detail: detail}
	}
	return awaitDecision{Act: actEnter, Why: fmt.Sprintf("question %s is awaiting an answer", waiting.Ask), Waiting: waiting}
}

// withHuman is the questions of a root's tree still with the person: its tree's open questions
// that wait on the person, the one on the person's turn longest first (the turn's own place,
// WaitingOnSeq; an open ask no event gave a turn is the person's since it opened, so it sorts
// first). An approval request asks the person for nothing a root waits on.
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

// waitSubject is the wait a root starts from since on what is still with the person: the oldest
// question of its tree (withHuman); false when none is.
func waitSubject(asks []record.RootAsk, since record.EventMark) (record.Awaiting, bool) {
	questions := withHuman(asks)
	if len(questions) == 0 {
		return record.Awaiting{}, false
	}
	return record.Awaiting{Ask: questions[0].Ask, Since: since}, true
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

// answeredSince names a person's act the record already holds that Dispatch recorded after waiting
// began: their act on the subject question, or on any other ask of the root the mirror recorded one
// on (record.RootAsk.PersonActSeq against designDocuments, the root's design documents the record
// caches, read from the acts the ask handlers record under one rule, personAct). A review of one of
// those documents is not read here: the architect is already live, and the daemon's own
// design-changes-requested notice is the work that reaches it (a handout of its own).
//
// A decline is named only where the act that answered is the decline itself: a decline closes the
// ask, so the row's ClosedSeq is that close's own sequence (askChange.apply writes ClosedBy and
// ClosedSeq from it), while a later act of the person's — a reply in the thread of the ask they
// declined — raises PersonSeq above it and answers as the reply it is. The row is all this path
// has to read, because a decline reaches it when it falls between the architect's hand-back and
// the pass that would put the root in the wait, and there is no event in hand; the live path has
// the close itself and reads the decline from that (personAnswered), since the row's decline
// never comes off it.
func answeredSince(waiting record.Awaiting, asks []record.RootAsk, designDocuments []string) (record.Answer, string, bool) {
	since := waiting.Since.Seq
	for _, ask := range asks {
		if seq := ask.PersonActSeq(designDocuments...); ask.Ask == waiting.Ask && seq > since {
			return answerOfAct(ask, seq, record.AnsweredByAsk), ask.Ask, true
		}
	}
	for _, ask := range asks {
		if seq := ask.PersonActSeq(designDocuments...); seq > since {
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

// ResumeAwaitedRoot gives the architect's live claim a task telling it what answered its wait and
// what of the root is still with the person or waits on it. It is a handout (Store.StartHandout):
// what the architect handed back before it is answered or listed here, and only a hand-back after
// it starts the next wait.
//
// The start carries the wait it answers (record.SuperviseRequest.Awaiting) and no text: the task
// is rendered where it is sent (ResumeAwaitedRootTask, through the daemon's rootTask), from the
// record's approvals and the asks as the record holds them then, because a person can review the
// document again between this write and that send, and every send of a held task is that moment
// again.
//
// The resume hands the architect work it was not on, so it raises the architect's phase entry and
// writes the task as the work of that entry (EnterArchitect), rendered now by the same rule
// (ResumeAwaitedRootTask), and the start carries the number (record.SuperviseRequest.Entry) as a
// phase worker's start does. That is what makes a resume survivable: the entry and its work live
// on the record, so a start row that reaches no claim leaves the architect's claim below that
// entry, and the entry sweep sends it that entry's work. The raise keeps on the entry the wait it
// answers (record.PhaseRow.EntryAwaiting), which is what this start is built from, and the sweep's
// send builds the same start from it (SendArchitectStart), so that send renders the task at its
// send as this start's does. The text the entry holds is the record as it stands at this raise,
// and is never sent again by this release: a person who approves the reviewed version after this
// raise has answered the changes request it names. It is rendered and written all the same for its
// one reader, a rollback to the release before this change's entry, 20261125181104: the rollback
// block in docs/kubernetes.md (contract entry 20261125181104) marks each entry that holds a wait,
// and that release sends a marked entry's task as written (record.PhaseRow.EntryTask), so the
// render goes only with that block. The root's own record cannot stand in for the kept wait,
// since it holds the wait no longer once the root resumes (the promotion clears it, and
// tellInPlace never writes one). Both callers get it — the promotion of an answered root (admit's
// record.LineAnswered branch) and tellInPlace, which gives a live architect this task where it
// stands.
//
// The resume starts the root's architect, which is a movement of the issue
// (record.Store.MarkIssueMoved, the rule in dispatchIssue). It is marked here rather than at
// either caller, so that both of them carry it: the promotion of a root a person answered
// (admit's promoteHolds) and the root whose person had already acted, which keeps its phase and
// is told where it stands (tellInPlace). Nothing else writes the mark for either of them. The
// act that answered the wait was recorded on Dispatch and is read from the record rather than
// carried by a fact of this issue; the start below is queued through Engine.enqueue, which waits
// for no slot and so never reaches StartOrOwe, where a phase worker's start marks one; and the
// architect's claim stands idle through the resume, which the quiet measure counts as no work
// (record's restingStates). Unmarked, the root would keep the moved_at of its last real
// movement, which is where it stood when it handed the question to the person, while it stands
// at admitted holding a slot: the next pass would read that stamp, find no wait of the daemon's
// own and tell the controller that a tree the daemon has just resumed has stopped. The resume
// and that rule run in the one admission pass (admit's ReconcileAwaiting and tellStalledTrees),
// so the pass that resumes the root is itself a pass that could tell it stopped.
func (e *Engine) ResumeAwaitedRoot(ctx context.Context, tx pgx.Tx, root record.Issue, waiting record.Awaiting) error {
	if err := e.store.StartHandout(ctx, tx, root.Key); err != nil {
		return err
	}
	// The text is for the release a rollback returns to, which sends it as written; this release
	// renders the entry's task again at each send (record.PhaseRow.EntryTask says why it stays).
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

// ResumeAwaitedRootTask is the resume task of root key's architect for the wait waiting it
// answers, as tx reads the record now: the root's cached approvals (record.DesignApproval) and its
// ask mirror rows (resumeTaskFor). The daemon's rootTask renders it at each send of the task
// ResumeAwaitedRoot queued, and ResumeAwaitedRoot renders it once for the entry it raises; the
// reads are here so that every caller reads the rows the same way.
func ResumeAwaitedRootTask(ctx context.Context, tx pgx.Tx, store record.Store, key string, waiting record.Awaiting) (string, error) {
	approvals, err := store.ApprovalsOf(ctx, tx, key)
	if err != nil {
		return "", err
	}
	asks, err := store.RootAsks(ctx, tx, []string{key})
	if err != nil {
		return "", err
	}
	return resumeTaskFor(key, waiting, approvals, asks[key]), nil
}

// resumeTaskFor is the root architect's resume task, from the approvals and asks the caller read.
// A resume a person's approval answered stands for the design-approved notice that approval sends
// no root it answers (rootDocument), so it ends with the message that the architect now owns the
// work, as that notice does.
func resumeTaskFor(key string, waiting record.Awaiting, approvals map[record.DesignStep]record.DesignApproval, asks []record.RootAsk) string {
	task := resumeTask(key, waiting, approvals, asks)
	if waiting.AnsweredBy == record.AnsweredByApproval {
		task += " " + ownsTheWork
	}
	return task
}

// resumeTask is the task an answered root's architect resumes with: what answered its wait
// (Awaiting.AnsweredBy) and that act's own detail (Awaiting.AnsweredDetail, recorded when the wait
// was answered, so a later act of the same kind does not rename it); then what waits on the
// architect (a tree question on the agent's turn) and what is still with the person (withHuman).
//
// A person's review that answered is asked whether it is still their word (SupersedingApproval, of
// the record's approval of the step whose document the review was of, answeredStep): an approval a
// later approval replaced, or whose step holds another document now, is said to stand no longer
// (writeApprovalReplaced); a changes request a later approval superseded asks for no revision; and
// one of a document its step no longer holds is said to be of a document since replaced
// (documentReplaced). Every sentence about the review names the document it was of
// (record.DesignStep.Document).
func resumeTask(key string, waiting record.Awaiting, approvals map[record.DesignStep]record.DesignApproval, asks []record.RootAsk) string {
	act, actApproval := answeredStep(waiting, approvals)
	actDocument := act.Document()
	answer := waiting.AnsweredDetail
	superseded := SupersedingApproval(actApproval, answeredDecision(act, waiting, actApproval))
	var task strings.Builder
	switch waiting.AnsweredBy {
	case record.AnsweredByApproval:
		fmt.Fprintf(&task, "Your %s %s on %s was approved.", actDocument, answer, key)
		writeApprovalReplaced(&task, superseded, waiting, actApproval, actDocument)
	case record.AnsweredByChanges:
		// A review the record's approval followed is not named: the person's word is that
		// approval. Only a person's approval replaces a changes request, so the sentence names its
		// version (Supersession.By).
		other, replaced := documentReplaced(waiting, actApproval)
		switch {
		case superseded != nil:
			fmt.Fprintf(&task, "A person's review answered your wait on %s, and the %s was "+
				"approved at version %d after it, so the review asks for no revision now.",
				key, actDocument, superseded.By.Version)
		default:
			fmt.Fprintf(&task, "A person requested changes to your %s on %s at %s. Read the review, and revise the %s as they ask.",
				actDocument, key, answer, actDocument)
			if replaced {
				fmt.Fprintf(&task, " The review was of a document since replaced: another document, %s, is now your %s.",
					other, actDocument)
			}
		}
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
		// The sentences and the note are Dispatch's record of the decline, printed as the mirror
		// row holds them (record.RootAsk.Decline): the daemon writes neither, so the architect
		// reads the person's words and not the daemon's paraphrase of them. The note is quoted,
		// as a review's reason is (changesDetail), so the architect reads where the person's own
		// words begin and end. A decline the person wrote no note with ends after the sentences.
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

// answeredDecision is the act that answered waiting as the resume asks SupersedingApproval about
// it, once for every answer: its kind is the person's review the answer names (AnsweredBy), an
// approval or a changes request, and none for every other answer, so the predicate answers nil.
// The review is of step's document, the document it was of (answeredDocument), at the version the
// answer recorded beside its detail (record.AnsweredDocument.Version).
//
// An approval is asked at no mark: a person who approves the same version again gives the same
// word again. A changes request is asked at a mark of its own. The wait records no mark of the
// review itself, so it is asked at the wait's start: the review answered the wait, so Dispatch
// recorded it after that start, and an approval of its version recorded after that start came after
// the review too. A wait whose start has no mark is asked at the record's approval itself.
func answeredDecision(step record.DesignStep, waiting record.Awaiting, approval *record.DesignApproval) Decision {
	decision := Decision{Step: step, Artifact: answeredDocument(waiting)}
	if waiting.AnsweredDocument != nil {
		decision.Version = waiting.AnsweredDocument.Version
	}
	switch waiting.AnsweredBy {
	case record.AnsweredByApproval:
		decision.Kind = record.DecisionDesignApproved
	case record.AnsweredByChanges:
		decision.Kind, decision.Mark = record.DecisionDesignChangesRequested, waiting.Since
		if decision.Mark == (record.EventMark{}) && approval != nil {
			decision.Mark = approval.ApprovedMark
		}
	}
	return decision
}

// writeApprovalReplaced writes to task what took the place of the approval that answered waiting,
// where the predicate holds that approval no longer the person's word (replaced, SupersedingApproval
// asked of actApproval; nil while it stands, which writes nothing): another document the step holds
// now (documentReplaced), or a later approval (Supersession.By). actDocument is the step's
// document, as the sentence before names it.
func writeApprovalReplaced(task *strings.Builder, replaced *Supersession, waiting record.Awaiting, actApproval *record.DesignApproval,
	actDocument string) {
	if replaced == nil {
		return
	}
	if other, ok := documentReplaced(waiting, actApproval); ok {
		fmt.Fprintf(task, " That approval no longer stands: another document, %s, is now your %s.", other, actDocument)
		return
	}
	if replaced.By != nil {
		fmt.Fprintf(task, " That approval no longer stands: a later approval, of version %d, replaced it.", replaced.By.Version)
	}
}

// documentReplaced is the document actApproval holds in place of the one the review that answered
// waiting was of (answeredDocument), and true; false where actApproval holds that document or is
// nil, and where the answer names no document.
func documentReplaced(waiting record.Awaiting, actApproval *record.DesignApproval) (string, bool) {
	document := answeredDocument(waiting)
	if actApproval == nil || document == "" || actApproval.ArtifactID == document {
		return "", false
	}
	return actApproval.ArtifactID, true
}

// answeredStep is the step whose document the review that answered waiting was of, and the
// record's approval of it now: the step the answer recorded (record.AnsweredDocument.Step), else
// the step of the approval that holds its document, else the spec's.
func answeredStep(waiting record.Awaiting, approvals map[record.DesignStep]record.DesignApproval) (record.DesignStep, *record.DesignApproval) {
	if answered := waiting.AnsweredDocument; answered != nil && answered.Step != "" {
		return answered.Step, approvalOfStep(approvals, answered.Step)
	}
	if document := answeredDocument(waiting); document != "" {
		for step, approval := range approvals {
			if approval.ArtifactID == document {
				return step, &approval
			}
		}
	}
	return record.DesignStepSpec, approvalOfStep(approvals, record.DesignStepSpec)
}

// answeredDocument is the document the review that answered waiting was of
// (record.AnsweredDocument.Artifact), "" for an answer of no document.
func answeredDocument(waiting record.Awaiting) string {
	if answered := waiting.AnsweredDocument; answered != nil {
		return answered.Artifact
	}
	return ""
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
