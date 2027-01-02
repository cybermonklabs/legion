package workflow

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (e *Engine) ReconcileAwaiting(ctx context.Context, tx pgx.Tx, project string, issues []record.Issue, held func(string) bool) ([]string, bool, error) {
	changed, err := e.answerOpenGates(ctx, tx, issues, held)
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
		gates, err := e.store.GatesOf(ctx, tx, root.Key)
		if err != nil {
			return nil, false, err
		}
		unresumable, err := Unresumable(ctx, e.store, tx, project, root)
		if err != nil {
			return nil, false, err
		}
		_, holds := slotted[root.Key]
		view := awaitView{Root: root, Slotted: holds, Unresumable: unresumable, Run: runs[tokens[i]], Asks: asks[root.Key],
			Steps: e.cfg.Steps, Gates: gates}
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

func (e *Engine) answerOpenGates(ctx context.Context, tx pgx.Tx, issues []record.Issue, held func(string) bool) (bool, error) {
	answered := false
	for _, root := range issues {
		if (held != nil && held(root.Key)) || !claim.IsTreeRoot(root.Key, root.Tree) ||
			!root.AwaitingPerson() || root.Awaiting.AnsweredAt != nil {
			continue
		}
		ended, err := e.endQuestionWait(ctx, tx, root)
		if err != nil {
			return answered, err
		}
		if ended {
			answered = true
			continue
		}
		gates, err := e.store.GatesOf(ctx, tx, root.Key)
		if err != nil {
			return answered, err
		}
		if waitGateOpen(e.cfg.Steps, gates, root.Awaiting.Artifact) {
			version, reviewed := root.Awaiting.GateVersion, 0
			var step record.DesignStep
			gate := gateOfDocument(gates, root.Awaiting.Artifact)
			if gate != nil {
				version, step = gate.LatestVersion, gate.Step
			} else {
				gate = gateOf(gates, stepInQuestion(e.cfg.Steps, gates))
			}
			if gate == nil || !gate.OnBasis() {
				reviewed = version
			}
			e.logOnCommit(ctx, "workflow: the design gate of a root waiting on a person is open, which answers its wait", "issue", root.Key,
				"version", version, "ask", root.Awaiting.Ask)
			if err := e.answerWait(ctx, tx, root, waitAnswer{by: record.AnsweredByApproval, detail: approvalDetail(version, gate),
				document: record.AnsweredDocument{Artifact: root.Awaiting.Artifact, Step: step, Version: reviewed}}); err != nil {
				return answered, err
			}
			answered = true
			continue
		}
		if root.Awaiting.GateVersion != 0 && !e.armed() {
			if err := e.leaveGateOff(ctx, tx, root, gates); err != nil {
				return answered, err
			}
			answered = true
		}
	}
	return answered, nil
}

func (e *Engine) endQuestionWait(ctx context.Context, tx pgx.Tx, root record.Issue) (bool, error) {
	if root.Awaiting.GateVersion != 0 || root.Awaiting.Ask == "" {
		return false, nil
	}
	asks, err := e.store.RootAsks(ctx, tx, []string{root.Key})
	if err != nil {
		return false, err
	}
	if !slices.ContainsFunc(asks[root.Key], func(ask record.RootAsk) bool { return ask.Ask == root.Awaiting.Ask && ask.Question() }) {
		return false, nil
	}
	e.logOnCommit(ctx, "workflow: a question starts no wait, so a root's wait on its question ends, and its architect is told to declare the wait it needs",
		"issue", root.Key, "ask", root.Awaiting.Ask, "since_seq", root.Awaiting.Since.Seq)
	return true, e.answerWait(ctx, tx, root, waitAnswer{by: record.AnsweredByTurn, detail: root.Awaiting.Ask + questionWaitEnded})
}

const questionWaitEnded = ", a wait on a question that the daemon no longer keeps"

func (e *Engine) leaveGateOff(ctx context.Context, tx pgx.Tx, root record.Issue, gates map[record.DesignStep]record.DesignGate) error {
	e.logOnCommit(ctx, "workflow: the deployment gates no step, which answers a root's wait on its gate", "issue", root.Key,
		"version", root.Awaiting.GateVersion)
	var step record.DesignStep
	if gate := gateOfDocument(gates, root.Awaiting.Artifact); gate != nil {
		step = gate.Step
	}
	return e.answerWait(ctx, tx, root, waitAnswer{by: record.AnsweredByApproval,
		detail:   fmt.Sprintf("version %d", root.Awaiting.GateVersion) + gateOffAnswer,
		document: record.AnsweredDocument{Artifact: root.Awaiting.Artifact, Step: step}})
}

const gateOffAnswer = ", answered with the design gate off"

const basisOpenedAnswer = ", opened on an ancestor's approval: "

func approvalDetail(version int, gate *record.DesignGate) string {
	if gate == nil || !gate.OnBasis() {
		return fmt.Sprintf("version %d", version)
	}
	return fmt.Sprintf("version %d", gate.LatestVersion) + basisOpenedAnswer + basisApproval(*gate)
}

const basisEndedAfter = "\n" + basisEndedAnswer

func answeredAct(detail string) string {
	act, _, _ := strings.Cut(detail, basisEndedAfter)
	return act
}

func basisEndsAfter(detail string) []string {
	return strings.Split(detail, basisEndedAfter)[1:]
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
	Steps       []record.DesignStep
	Gates       map[record.DesignStep]record.DesignGate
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
	case !record.CanWaitOnPerson(root, record.TreeGate{Steps: v.Steps, Rows: v.Gates}, v.Slotted):
		if !v.Slotted && root.ReleasedForWaitAt == nil {
			return awaitDecision{Why: "the daemon has not started it, so it holds no admission slot"}
		}
		return awaitDecision{Why: "it is not an admitted root of a tree in the workflow whose spec its architect is still writing"}
	case root.DeclaredSeq == 0:
		return awaitDecision{Why: "its architect has handed nothing to a person since it was last given work"}
	}
	since := record.EventMark{Seq: root.DeclaredSeq, At: root.DeclaredAt}
	waiting, ok := waitSubject(v.Asks, v.Steps, v.Gates, since)
	if !ok {
		return awaitDecision{Act: actTakeIn, Why: "no approval request it handed back is still with the person, and a question starts no wait"}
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
	if answer, detail, ok := answeredSince(waiting, v.Asks, gateDocuments(v.Gates)); ok {
		return awaitDecision{Act: actTellInPlace, Why: "a person already acted after its hand-back", Waiting: waiting, Answer: answer, Detail: detail}
	}
	return awaitDecision{Act: actEnter, Why: fmt.Sprintf("spec version %d is awaiting a person's review", waiting.GateVersion), Waiting: waiting}
}

func withHuman(asks []record.RootAsk, gate *record.DesignGate) (questions []record.RootAsk, request bool) {
	for _, ask := range asks {
		switch {
		case gate != nil && ask.GateRequestOf(gate.ArtifactID):
			request = request || ask.WithHuman() && requestStands(*gate, ask)
		case ask.ByTree && ask.Question() && ask.WithHuman():
			questions = append(questions, ask)
		}
	}
	slices.SortFunc(questions, func(a, b record.RootAsk) int {
		return cmp.Or(cmp.Compare(a.WaitingOnSeq, b.WaitingOnSeq), cmp.Compare(a.Seq, b.Seq), cmp.Compare(a.Ask, b.Ask))
	})
	return questions, request
}

func requestStands(gate record.DesignGate, ask record.RootAsk) bool {
	if gate.ApprovedVersion == nil {
		return true
	}
	return !classify.ReviewSuperseded(gate, *gate.ApprovedVersion, record.EventMark{Seq: max(ask.Seq, ask.WaitingOnSeq)})
}

func gateRequestArtifact(steps []record.DesignStep, gates map[record.DesignStep]record.DesignGate) string {
	gate, standing := classify.StandingGate(steps, gates)
	if !standing {
		return ""
	}
	return gate.ArtifactID
}

func gateRequestOf(gate record.DesignGate, gated bool) string {
	if !gated || classify.DesignGateOpen(gate) {
		return ""
	}
	return gate.ArtifactID
}

func gateDocuments(gates map[record.DesignStep]record.DesignGate) []string {
	documents := make([]string, 0, len(gates))
	for _, gate := range gates {
		documents = append(documents, gate.ArtifactID)
	}
	return documents
}

func waitGateOpen(steps []record.DesignStep, gates map[record.DesignStep]record.DesignGate, document string) bool {
	if document == "" {
		return classify.DesignGatesOpen(steps, gates)
	}
	gate := gateOfDocument(gates, document)
	return gate != nil && classify.DesignGateOpen(*gate)
}

func waitSubject(asks []record.RootAsk, steps []record.DesignStep, gates map[record.DesignStep]record.DesignGate, since record.EventMark) (record.Awaiting, bool) {
	standsOn, standing := classify.StandingGate(steps, gates)
	if !standing {
		return record.Awaiting{}, false
	}
	if _, request := withHuman(asks, &standsOn); !request {
		return record.Awaiting{}, false
	}
	return record.Awaiting{GateVersion: standsOn.LatestVersion, Artifact: standsOn.ArtifactID, Since: since}, true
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
	case supervise.HoldsWork(held.Pending) && held.Pending.ConfirmedAt.IsZero():
		return "has not taken its task yet", true
	}
	return "", false
}

func answeredSince(waiting record.Awaiting, asks []record.RootAsk, gateArtifacts []string) (record.Answer, string, bool) {
	since := waiting.Since.Seq
	for _, ask := range asks {
		if seq := ask.PersonActSeq(gateArtifacts...); ask.Ask == waiting.Ask && seq > since {
			return answerOfAct(ask, seq, record.AnsweredByAsk), ask.Ask, true
		}
	}
	for _, ask := range asks {
		if seq := ask.PersonActSeq(gateArtifacts...); seq > since {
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
	task, err := ResumeAwaitedRootTask(ctx, tx, e.store, root.Key, waiting, e.cfg.Steps)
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

func ResumeAwaitedRootTask(ctx context.Context, tx pgx.Tx, store record.Store, key string, waiting record.Awaiting, steps []record.DesignStep) (string, error) {
	gates, err := store.GatesOf(ctx, tx, key)
	if err != nil {
		return "", err
	}
	asks, err := store.RootAsks(ctx, tx, []string{key})
	if err != nil {
		return "", err
	}
	return resumeTaskFor(key, waiting, steps, gates, asks[key]), nil
}

func resumeTaskFor(key string, waiting record.Awaiting, steps []record.DesignStep, gates map[record.DesignStep]record.DesignGate,
	asks []record.RootAsk) string {
	step := stepInQuestion(steps, gates)
	task := resumeTask(key, waiting, step, gates, asks, len(steps) > 0)
	if designApprovedAt(gateOf(gates, step)) {
		task += " " + ownsTheWork
	}
	return task
}

func stepInQuestion(steps []record.DesignStep, gates map[record.DesignStep]record.DesignGate) record.DesignStep {
	if gate, standing := classify.StandingGate(steps, gates); standing {
		return gate.Step
	}
	if step, _, closed := classify.FirstClosedStep(steps, gates); closed {
		return step
	}
	return record.TreeGate{Steps: steps, Rows: gates}.Required()[0]
}

const DesignApprovedWake = "this resume is your design-approved wake"

func designApprovedAt(gate *record.DesignGate) bool {
	return gate != nil && record.ToldStanding(*gate)
}

func resumeTask(key string, waiting record.Awaiting, step record.DesignStep, gates map[record.DesignStep]record.DesignGate,
	asks []record.RootAsk, armed bool) string {
	gate := gateOf(gates, step)
	document := step.Document()
	gateOpen := designApprovedAt(gate)
	gateClosed := gate != nil && !gateOpen
	onBasis := gateOpen && gate.OnBasis()
	pending := gate != nil && gate.PendingOnBasis()
	answer := answeredAct(waiting.AnsweredDetail)
	version, gateOff := strings.CutSuffix(answer, gateOffAnswer)
	gateOff = gateOff && waiting.AnsweredBy == record.AnsweredByApproval
	version, openedBy, openedOnBasis := strings.Cut(version, basisOpenedAnswer)
	openedOnBasis = openedOnBasis && waiting.AnsweredBy == record.AnsweredByApproval
	basisEnded, endedByBasis := strings.CutPrefix(answer, basisEndedAnswer)
	endedByBasis = endedByBasis && waiting.AnsweredBy == record.AnsweredByChanges
	endedQuestion, questionEnded := strings.CutSuffix(answer, questionWaitEnded)
	questionEnded = questionEnded && waiting.AnsweredBy == record.AnsweredByTurn
	act, actGate := answeredStep(waiting, step, gates)
	actDocument := act.Document()
	superseded := SupersedingApproval(actGate, armed, answeredDecision(act, waiting, actGate, gateOff || openedOnBasis || endedByBasis))
	approved := waiting.AnsweredBy == record.AnsweredByApproval && armed && !gateOff && !openedOnBasis
	var task strings.Builder
	switch waiting.AnsweredBy {
	case record.AnsweredByApproval:
		switch {
		case armed && gateOff:
			fmt.Fprintf(&task, "The design gate on %s was off when your wait was answered, so no person approved your %s %s then; the design gate is on again.",
				key, actDocument, version)
		case armed && openedOnBasis:
			fmt.Fprintf(&task, "An ancestor's approval opened the %s step of %s at %s: %s. No person approved your %s at that version.",
				act, key, version, openedBy, actDocument)
		case armed:
			fmt.Fprintf(&task, "Your %s %s on %s was approved.", actDocument, version, key)
			writeApprovalReplaced(&task, superseded, waiting, actGate, actDocument)
		case gateOpen:
			fmt.Fprintf(&task, "Your %s %s on %s is registered, and the design gate is off, so it needs no approval.", document, version, key)
		default:
			fmt.Fprintf(&task, "The design gate on %s is off, so no approval of your %s %s is asked for.", key, document, version)
		}
	case record.AnsweredByChanges:
		if endedByBasis {
			fmt.Fprintf(&task, "The wait of your %s step on an ancestor's approval request ended: %s", step, basisEnded)
			break
		}
		other, replaced := documentReplaced(waiting, actGate)
		switch {
		case superseded != nil:
			fmt.Fprintf(&task, "A person's review answered your wait on %s, and the %s was "+
				"approved at version %d after it, so the review asks for no revision now.",
				key, actDocument, superseded.By.Version)
		case armed && !replaced && actGate != nil && actGate.OnBasis():
			fmt.Fprintf(&task, "A person requested changes to your %s on %s at %s. An ancestor's approval opened the %s step after that review, "+
				"so it asks for no revision now; read it.", actDocument, key, answer, act)
		default:
			fmt.Fprintf(&task, "A person requested changes to your %s on %s at %s. Read the review, and revise the %s as they ask.",
				actDocument, key, answer, actDocument)
			if replaced {
				fmt.Fprintf(&task, " The review was of a document since replaced: another document, %s, is now registered as your %s.",
					other, actDocument)
			}
		}
	case record.AnsweredByVersion:
		fmt.Fprintf(&task, "A newer version of your %s on %s, %s, handed the approval request back to you. Read it and the request's thread.", actDocument, key, answer)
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
		if questionEnded {
			fmt.Fprintf(&task, "Your wait on question %s of %s ended with no answer: a question starts no wait, so the daemon no longer waits on a person for it. "+
				"To wait for the answer of a question still with the person, call declare_wait with the legion tool, "+
				"giving wait_id, ask_id, ask_revision and wake_at, unless you have declared that wait already.", endedQuestion, key)
			break
		}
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
	for _, ended := range basisEndsAfter(waiting.AnsweredDetail) {
		fmt.Fprintf(&task, " The wait of your %s step on an ancestor's approval request also ended: %s", step, ended)
	}
	switch {
	case gate == nil:
	case gateOpen && !armed:
		fmt.Fprintf(&task, " The design gate is open at version %d: %s, so act on it as on design-approved.",
			gate.LatestVersion, DesignApprovedWake)
	case onBasis && openedOnBasis && namesBasisApproval(openedBy, *gate):
		fmt.Fprintf(&task, " The step stands open on that approval at version %d, and the design gate is open: %s, so act on it as on design-approved.",
			gate.LatestVersion, DesignApprovedWake)
	case onBasis:
		fmt.Fprintf(&task, " Your %s step stands open at version %d on an ancestor's approval: %s. No person approved that version of your %s. "+
			"The design gate is open: %s, so act on it as on design-approved.", step, gate.LatestVersion, basisApproval(*gate), document, DesignApprovedWake)
	case gateOpen:
		fmt.Fprintf(&task, " Your %s is approved %s and the design gate is open: %s, so act on it as on design-approved.",
			document, approvedAtWords(*gate), DesignApprovedWake)
	case !armed:
		fmt.Fprintf(&task, " The design gate is off, so it holds nothing at version %d, and there is nothing to register: Dispatch reads the %s itself.",
			gate.LatestVersion, document)
	case pending:
		fmt.Fprintf(&task, " Your %s step is closed at version %d. It waits on approval request %s of version %d of %s. "+
			"A person's approval of that version opens the step. Do not request approval of your own %s.",
			step, gate.LatestVersion, gate.Basis.Pending.Ask, gate.Basis.Version, documentOf(gate.Basis.Issue, step), document)
	case approved && superseded == nil && act == step && gate.ApprovedVersion != nil && gate.Verdict != nil:
		fmt.Fprintf(&task, " The approval of version %d stands, and the %s is now at version %d, for which Dispatch does not report that approval current.",
			*gate.ApprovedVersion, document, gate.LatestVersion)
	case approved && superseded == nil && act == step && gate.ApprovedVersion != nil:
		fmt.Fprintf(&task, " The approval of version %d stands, and the %s is now at version %d, which is not approved.",
			*gate.ApprovedVersion, document, gate.LatestVersion)
	case openedOnBasis:
		fmt.Fprintf(&task, " That opening no longer stands: the %s is at version %d, and the step is closed.", document, gate.LatestVersion)
	default:
		fmt.Fprintf(&task, " Your %s is not approved at version %d.", document, gate.LatestVersion)
	}
	if gate != nil && gate.ToldChangesVersion != nil && !(waiting.Since.Seq > 0 && gate.ToldChangesMark.Seq == 0) &&
		gate.ToldChangesMark.After(waiting.Since) && SupersedingApproval(gate, armed, Decision{Kind: record.DecisionDesignChangesRequested,
		Step: step, Version: *gate.ToldChangesVersion, Mark: gate.ToldChangesMark}) == nil {
		detail := changesDetail(*gate.ToldChangesVersion, gate.ToldChangesReason)
		if waiting.AnsweredBy != record.AnsweredByChanges || act != step || answer != detail {
			fmt.Fprintf(&task, " A person then requested changes to your %s at %s. Read the review, and revise the %s as they ask.", document, detail, document)
		}
	}
	var requestOf *record.DesignGate
	if gate != nil && gateRequestOf(*gate, armed) != "" {
		requestOf = gate
	}
	questions, request := withHuman(asks, requestOf)
	var still, yours []string
	if request {
		still = append(still, fmt.Sprintf("the approval request for %s version %d", document, gate.LatestVersion))
	}
	for _, ask := range questions {
		still = append(still, "ask "+ask.Ask)
	}
	requestOpen := false
	for _, ask := range asks {
		isRequest := gate != nil && ask.GateRequestOf(gate.ArtifactID) && requestStands(*gate, ask)
		if isRequest && ask.Open {
			requestOpen = true
		}
		if ask.Open && ask.WaitingOn == "agent" && (isRequest && gateClosed || ask.ByTree && ask.Question()) {
			yours = append(yours, "ask "+ask.Ask)
		}
	}
	if len(yours) > 0 {
		fmt.Fprintf(&task, " Waiting on you: %s; read each thread and reply.", strings.Join(yours, ", "))
	}
	switch {
	case len(still) > 0 && !gateOpen:
		fmt.Fprintf(&task, " Still with the person: %s. Hand each one back once you have done what the answer asks — a reply in its thread that "+
			"leaves the turn with the person", strings.Join(still, ", "))
		if armed && gateClosed && !pending {
			task.WriteString(", or request approval again")
		}
		task.WriteString(" — or close it if you no longer need it.")
		if request || armed && gateClosed && !pending {
			task.WriteString(" An approval request you hand to the person starts your next wait.")
		}
		if len(questions) > 0 && !questionEnded {
			task.WriteString(" A question you hand back starts no wait by itself: to wait for its answer, call declare_wait with the legion tool, " +
				"giving wait_id, ask_id, ask_revision and wake_at.")
		}
		task.WriteString(" Then end your turn.")
	case len(still) > 0:
		fmt.Fprintf(&task, " Still with the person: %s. Continue.", strings.Join(still, ", "))
	case pending && armed:
		task.WriteString(" The daemon tells you when the step opens or its wait ends. Continue.")
	case gateClosed && armed && endedByBasis:
		fmt.Fprintf(&task, " Read that document. Then you can request approval of your own %s. "+
			"A request you hand to the person starts your next wait. Then end your turn.", document)
	case gateClosed && armed:
		fmt.Fprintf(&task, " When the %s is ready, hand the request back to the person: request approval again", document)
		if requestOpen {
			task.WriteString(", or answer in the request's thread")
		}
		task.WriteString(". Handing it back starts your next wait; then end your turn.")
	default:
		task.WriteString(" Continue.")
	}
	return task.String()
}

func answeredDecision(step record.DesignStep, waiting record.Awaiting, gate *record.DesignGate, noReview bool) Decision {
	decision := Decision{Step: step, Artifact: answeredDocument(waiting)}
	if waiting.AnsweredDocument != nil {
		decision.Version = waiting.AnsweredDocument.Version
	}
	if noReview {
		return decision
	}
	switch waiting.AnsweredBy {
	case record.AnsweredByApproval:
		decision.Kind = record.DecisionDesignApproved
	case record.AnsweredByChanges:
		decision.Kind, decision.Mark = record.DecisionDesignChangesRequested, waiting.Since
		if decision.Mark == (record.EventMark{}) && gate != nil {
			decision.Mark = gate.ApprovedMark
		}
	}
	return decision
}

func writeApprovalReplaced(task *strings.Builder, replaced *Supersession, waiting record.Awaiting, actGate *record.DesignGate,
	actDocument string) {
	if replaced == nil {
		return
	}
	if other, ok := documentReplaced(waiting, actGate); ok {
		fmt.Fprintf(task, " That approval no longer stands: another document, %s, is now registered as your %s.", other, actDocument)
		return
	}
	if replaced.By != nil {
		fmt.Fprintf(task, " That approval no longer stands: a later approval, of version %d, replaced it.", replaced.By.Version)
		return
	}
	task.WriteString(" That approval no longer stands: a later changes request cleared it.")
}

func documentReplaced(waiting record.Awaiting, actGate *record.DesignGate) (string, bool) {
	document := answeredDocument(waiting)
	if actGate == nil || document == "" || actGate.ArtifactID == document {
		return "", false
	}
	return actGate.ArtifactID, true
}

func answeredStep(waiting record.Awaiting, step record.DesignStep, gates map[record.DesignStep]record.DesignGate) (record.DesignStep, *record.DesignGate) {
	if answered := waiting.AnsweredDocument; answered != nil && answered.Step != "" {
		return answered.Step, gateOf(gates, answered.Step)
	}
	if document := answeredDocument(waiting); document != "" {
		if gate := gateOfDocument(gates, document); gate != nil {
			return gate.Step, gate
		}
	}
	return step, gateOf(gates, step)
}

func answeredDocument(waiting record.Awaiting) string {
	if answered := waiting.AnsweredDocument; answered != nil && answered.Artifact != "" {
		return answered.Artifact
	}
	return waiting.Artifact
}

func recordedDecline(asks []record.RootAsk, ask string) *record.AskDecline {
	for i := range asks {
		if asks[i].Ask == ask && asks[i].Decline != nil {
			return asks[i].Decline
		}
	}
	return nil
}
