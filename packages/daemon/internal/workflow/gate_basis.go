package workflow

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// What a registration on an ancestor's approval does beyond a person's approval of the root's own
// document (dispatch://INFRA-3320, R1, R2 and R8): the record of the basis on the root's issue, the
// design-approved notice that names it, the pending wait's seed, and the resting-root notice to the
// ancestor's architect. gateRegistered writes the row; this file says what the row tells.

// basisOpenedLine is the first line of the message posted on a root's issue for each step an
// ancestor's approval opens (R2), by which a reader counts such messages.
const basisOpenedLine = "Design gate opened on an ancestor's approval."

// registeredBasis is the basis fact rests the step on, stamped with the engine's own time of the
// registration (record.GateBasis.RegisteredAt, the waiting line's moment for a step a basis
// opens), or nil for a registration with none. A registration of a step that already stands on
// this same basis at this version (stored, the step's row of this document, nil for none),
// standing open or pending on the same request, is the same registration made again, and keeps
// the first one's time: the moment the step opened, or opens once the person answers, does not
// move when the architect registers it again (R2). A step the deployment does not gate asks
// nobody and opens at its registration, as every registration did under `gates.design: off`, so
// it takes no basis either. The value is a copy: the fact is the API's.
func (e *Engine) registeredBasis(fact intake.GateRegistered, ungated bool, stored *record.DesignGate, version int) *record.GateBasis {
	if fact.Basis == nil || ungated {
		return nil
	}
	basis := *fact.Basis
	basis.RegisteredAt = e.now()
	if stored != nil && stored.LatestVersion == version && standsOn(*stored, basis) {
		basis.RegisteredAt = stored.Basis.RegisteredAt
	}
	return &basis
}

// standsOn says whether gate already stands on basis as it would register: open on the same
// document of the same ancestor at the same version, or pending on that version through the same
// request.
func standsOn(gate record.DesignGate, basis record.GateBasis) bool {
	switch {
	case !sameBasis(gate.Basis, &basis):
		return false
	case basis.Pending == nil:
		return gate.OnBasis()
	}
	return gate.PendingOnBasis() && gate.Basis.Pending.Ask == basis.Pending.Ask
}

// acceptedBasis refuses fact, a registration on a basis, when the daemon's own store shows its
// ancestor accepted now (record.BasisAcceptance), as register_gate refuses an accepted ancestor
// (BASIS_ACCEPTED, R1's first condition), and answers that refusal, or a result that refuses
// nothing. register_gate read the ancestor outside any transaction, and an ancestor's sign-off,
// or its close_root, can commit between that read and this one. Each applies as a fact, under the
// one lock every fact takes (intake.SerializeFacts), so the two apply in one order: a sign-off or
// close applied first is read here, the close by the status it wrote on the ancestor's record
// before Dispatch's event of it comes back, and refuses the registration; one applied after reads
// the row the registration wrote among the roots that rest on the ancestor (record.RestingRoots)
// and is refused itself (SIGNOFF_RESTING_ROOT_IN_WORKFLOW). The refusal writes nothing and leaves
// the fact unspent (intake.Result.Unspent): its cause can clear, as a move of the ancestor back out
// of its retro clears it, and a call made again is then judged afresh rather than answered as one
// already applied. A step the deployment does not gate takes no basis (registeredBasis), so it
// refuses nothing, and neither does a registration on a root out of the workflow, whose basis
// gateRegistered drops before it asks.
func (e *Engine) acceptedBasis(ctx context.Context, tx pgx.Tx, fact intake.GateRegistered) (intake.Result, error) {
	if fact.Basis == nil || !e.gatesStep(fact.Step.OrSpec()) {
		return intake.Result{}, nil
	}
	ancestor := fact.Basis.Issue
	why, _, err := record.BasisAcceptance(ctx, e.store, tx, ancestor)
	if err != nil || why == "" {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: a registration on a basis whose ancestor was accepted since register_gate read it records nothing", "issue", fact.Issue,
		"step", fact.Step.OrSpec(), "ancestor", ancestor, "accepted", why)
	result := refused("BASIS_ACCEPTED", fmt.Sprintf("%s, so %s has been accepted since this registration read it; %s", why, ancestor, record.BasisNotYetAccepted))
	result.Unspent = true
	return result, nil
}

// ancestorLeft is the act by which ancestor left R1's first condition, as the end of a pending
// step's wait names it, or no act (basisAct.none) where it has not: accepted, what the daemon's own
// store shows (record.BasisAccepted), comes first, then the ancestor's Dispatch status, "" for none
// read, and whether it carries the legion label (labelled). The pending-basis seed's read of
// Dispatch gives the status and the label (judgeBasisRead), an event of the ancestor's issue gives
// its own to say whether it can be a cue at all (readBasisOnCue), and the daemon's own move of the
// ancestor gives the phase it moved it into (movedAccepted).
func ancestorLeft(ancestor string, accepted record.Acceptance, status string, labelled bool) basisAct {
	switch {
	case accepted != (record.Acceptance{}):
		return basisAct{end: texts.BasisEnd{EndedBy: texts.EndedByAncestorAccepted, AcceptedBy: accepted.By, AncestorStatus: accepted.Status,
			AncestorPhase: accepted.Phase}, text: fmt.Sprintf("%s, so %s is accepted.", accepted.Sentence(ancestor), ancestor)}
	case record.AcceptedStatus(status):
		return basisAct{end: texts.BasisEnd{EndedBy: texts.EndedByAncestorAccepted, AcceptedBy: texts.AcceptedByDispatch, AncestorStatus: status},
			text: fmt.Sprintf("Dispatch shows %s %s, so %s is accepted.", ancestor, status, ancestor)}
	case !labelled:
		return basisAct{end: texts.BasisEnd{EndedBy: texts.EndedByAncestorUnlabelled},
			text: fmt.Sprintf("%s no longer carries the %s label.", ancestor, dispatch.LegionLabel)}
	}
	return basisAct{}
}

// movedAccepted is the act by which the daemon's own move of key into to, retro or merging,
// accepted it (record.Accepted), as the end of a step's wait on key's approval request names it:
// "The daemon moved LEGION-100 into retro, so LEGION-100 is accepted." The pass of a step into
// either phase (transition) and the release of a parent held before its retro (StartHeldRetro) end
// such waits with it.
func movedAccepted(key string, to phase.Phase) basisAct {
	return basisAct{end: texts.BasisEnd{EndedBy: texts.EndedByAncestorAccepted, AcceptedBy: texts.AcceptedByMove, AncestorPhase: to},
		text: fmt.Sprintf("The daemon moved %s into %s, so %s is accepted.", key, to, key)}
}

// basisAct is an act that ended a step's wait on an ancestor's approval request, as the notices of
// that end name it (texts.BasisEndedRecord, texts.RestingRootRecord): what ended it with its facts
// (end), who made it ("" for nobody), the person's words of a changes request that ended it and
// Dispatch's time of that request (reason, at), and the act's sentence (text), which a root waiting
// on a person keeps as its answer's detail (basisEndedAnswer), its resume reads back, and the log
// lines name.
type basisAct struct {
	end    texts.BasisEnd
	actor  string
	reason string
	at     time.Time
	text   string
}

// none says whether a is no act: ancestorLeft's answer for an ancestor that has not left.
func (a basisAct) none() bool { return a.text == "" }

// then is a with sentences after its own: the sentences each telling of a pending step's end says
// after the act that ended it (waitEnded, stepClosed).
func (a basisAct) then(sentences ...string) basisAct {
	a.text = strings.Join(append([]string{a.text}, sentences...), " ")
	return a
}

// endedNews is the resting-root notice's news of a, the end of a root's step's wait on the
// ancestor's request ask (tellRestingRoot fills in the rest): the event, the request, what ended
// it and who, and the person's words of a changes request that ended it.
func (a basisAct) endedNews(ask string) texts.RestingRootRecord {
	news := texts.RestingRootRecord{Change: texts.RestingEnded, GateDecision: texts.GateDecision{Actor: a.actor}, Ask: ask, BasisEnd: a.end}
	news.Reason, news.Words = reasonWords(a.reason, a.actor, a.at)
	return news
}

// endedNotice is the basis-ended notice of a, the end of the wait of root key's step on basis's
// request, or of the step's standing open on basis's approval (basis.Pending is nil then, and the
// notice names no request): the version the request asked a person to approve or the approval stood
// for, who made the act, the ancestor's document for the step, the ancestor, the request, what
// ended it, and the person's words of a changes request that ended it.
func (a basisAct) endedNotice(key string, step record.DesignStep, basis record.GateBasis) texts.BasisEndedRecord {
	notice := texts.BasisEndedRecord{NoticeHead: texts.NoticeHead{Kind: texts.BasisEnded, Issue: key},
		GateDecision: gateDecision(basis.Issue, step, basis.Version, a.actor, time.Time{}),
		Ancestor:     basis.Issue, BasisEnd: a.end}
	if basis.Pending != nil {
		notice.Ask = basis.Pending.Ask
	}
	notice.Reason, notice.Words = reasonWords(a.reason, a.actor, a.at)
	return notice
}

// recordViewOf writes the view fact a registration of root's spec step carries (Issue.ViewOf, R4):
// the ancestor whose requirement blocks the root's documents read as a view on, "" for none. It is
// what that registration read of the root's documents, so the newest registration's fact stands;
// a registration of another step reads no view and leaves the fact as it is. root is updated in
// place, so the caller's copy stays the row.
func (e *Engine) recordViewOf(ctx context.Context, tx pgx.Tx, root *record.Issue, step record.DesignStep, viewOf string) error {
	if step != record.DesignStepSpec || root.ViewOf == viewOf {
		return nil
	}
	root.ViewOf = viewOf
	return e.WriteIssue(ctx, tx, *root)
}

// sameBasis says whether a and b rest a step on one ancestor's approval: the same document of the
// same ancestor at the same version, or no basis at all.
func sameBasis(a, b *record.GateBasis) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Issue == b.Issue && a.ArtifactID == b.ArtifactID && a.Version == b.Version
}

// openedOnBasis is the design-approved notice (texts.DesignApprovedRecord) of gate, a step of root
// an ancestor's approval opened (R1, R2): that approval as the decision (the version of the
// ancestor's document that approval stands for, which names no version a person approved, that
// person, Dispatch's time of the approval and the ancestor's document for the step as the
// reference), the ancestor, and the version of the root's own document the step was registered
// at, which no person approved.
func openedOnBasis(root string, gate record.DesignGate) texts.DesignApprovedRecord {
	basis := gate.Basis
	return texts.DesignApprovedRecord{NoticeHead: texts.NoticeHead{Kind: texts.DesignApproved, Issue: root},
		GateDecision: gateDecision(basis.Issue, gate.Step.OrSpec(), basis.Version, basis.Approver, basis.Approval.At),
		Ancestor:     basis.Issue, UnapprovedVersion: gate.LatestVersion}
}

// tellOpened queues the design-approved notice of a registration, or of the opening of a step that
// waited on an ancestor's request, that opened gate on root. For a step a person's approval of the
// root's own document opened, the notice is the design-approved record (DesignApprovedNotice): the
// version registered and reviewer, the person whose approval the read carried, as it always has,
// with Dispatch's mark of that approval and the document approved (texts.DesignApprovedRecord's
// Review and Artifact), so a decision kept from it is asked by Dispatch's order and of its own
// document (SupersedingApproval). In hash mode the gate opens on Dispatch's verdict for the version
// registered whatever version the approval is of (dispatch://INFRA-6065 R5), and the notice names
// the version the person approved (Departure D6), which is the approval the gate holds and so the
// one the predicate finds standing. For a step an ancestor's approval opened it names that basis
// (openedOnBasis): the approval and its document, the ancestor, the version that person's approval
// stands for (record.GateBasis.Version, which names no version a person approved;
// dispatch://INFRA-6065 R5), and the root's version, which no person approved (R1, R2).
//
// The notice tells a person's decision, so it is asked first whether that decision is still the
// person's word, as every sender of one asks and as the relay of this notice asks it again
// (NoticeSuperseded, the outbox's parkDecision): of gate as the opening leaves it, under the steps
// the deployment gates. One that is no longer their word is told to nobody. A basis names the
// ancestor's document, which no gate of root holds, so it is asked of no gate and stands
// (RefSuperseded).
func (e *Engine) tellOpened(ctx context.Context, tx pgx.Tx, root string, gate record.DesignGate, reviewer string) error {
	step := gate.Step.OrSpec()
	var notice record.Notice
	var err error
	if gate.OnBasis() {
		notice, err = record.NoticeOf(openedOnBasis(root, gate))
	} else {
		approved := DesignApprovedNotice(root, step, approvedNamed(gate, gate.LatestVersion), reviewer, gate.ApprovedMark.At)
		approved.Review, approved.Artifact = texts.ReviewMark(gate.ApprovedMark), gate.ArtifactID
		notice, err = record.NoticeOf(approved)
	}
	if err != nil {
		return err
	}
	gates := map[record.DesignStep]record.DesignGate{step: gate}
	if superseded := NoticeSuperseded(gates, e.cfg.Steps, root, notice, record.DecisionDesignApproved); superseded != nil {
		e.logOnCommit(ctx, "workflow: an opening whose approval is no longer the person's word is not told", "issue", root,
			"step", step, "version", notice.Version)
		return nil
	}
	return e.enqueue(ctx, tx, root, notice)
}

// tellRegisteredBasis tells what a registration on a basis does beyond a person's approval of the
// root's own document, given the step's row before the registration (before, nil for none) and the
// gate the registration wrote. stood says the step already stood open at this version on this
// same basis, so its record on the root's issue was posted then. The opening of a step that waited
// on the ancestor's request, by the person's answer, tells the same as a registration on that
// approval would (openPendingBasis), with the pending row as before.
//
// An approved basis posts one message on the root's issue that records which approval opened the
// step (basisOpenedMessage), unless it stood, and tells the ancestor's architect of the root's first
// rest on it (queueRestingRoot, once per root, generation and ancestor). A pending basis queues the
// pending-basis seed, whose read of the ancestor's request opens or ends the wait when that
// request's event came between register_gate's read and this commit, or never came, and tells the
// ancestor's architect of the pending registration. A registration that leaves no basis on the
// ancestor a pending row of the step waited on ends that wait, and the ancestor's architect is told;
// the root's own architect made that registration, so no basis-ended notice tells it what it did.
// A root out of the workflow, or whose tree lingers, takes no basis (gateRegistered), and its
// leave told each ancestor's architect that it left, so the end of such a wait on it is told to
// nobody, as at the leave (endPendingUntold), and only logged.
func (e *Engine) tellRegisteredBasis(ctx context.Context, tx pgx.Tx, root record.Issue, before *record.DesignGate, gate record.DesignGate, stood bool) error {
	step := gate.Step.OrSpec()
	if before != nil && before.PendingOnBasis() && (gate.Basis == nil || gate.Basis.Issue != before.Basis.Issue) {
		ended := *before.Basis
		if record.Stopped(root) {
			e.logEndedUntold(ctx, root.Key, step, ended)
		} else {
			news := texts.RestingRootRecord{Change: texts.RestingEnded, Ask: ended.Pending.Ask,
				BasisEnd: texts.BasisEnd{EndedBy: texts.EndedByRegisteredAgain}}
			if err := e.queueRestingRoot(ctx, tx, root, step, ended, restingEnded(ended.Pending.Ask), news); err != nil {
				return err
			}
		}
	}
	switch {
	case gate.PendingOnBasis():
		basis := *gate.Basis
		if err := e.enqueue(ctx, tx, root.Key, record.PendingBasisSeedOf(gate, root.Generation)); err != nil {
			return err
		}
		e.logOnCommit(ctx, "workflow: a design gate step waits on an ancestor's approval request", "issue", root.Key, "step", step,
			"version", gate.LatestVersion, "ancestor", basis.Issue, "basis", basis.ArtifactID, "basis_version", basis.Version, "ask", basis.Pending.Ask)
		return e.queueRestingRoot(ctx, tx, root, step, basis, restingPending(basis.Pending.Ask),
			texts.RestingRootRecord{Change: texts.RestingPending, Ask: basis.Pending.Ask})
	case gate.OnBasis():
		basis := *gate.Basis
		if !stood {
			if err := e.enqueue(ctx, tx, root.Key, record.MessagePost{Body: basisOpenedMessage(root.Key, gate)}); err != nil {
				return err
			}
		}
		e.logOnCommit(ctx, "workflow: a design gate step opened on an ancestor's approval", "issue", root.Key, "step", step,
			"version", gate.LatestVersion, "ancestor", basis.Issue, "basis", basis.ArtifactID, "basis_version", basis.Version, "recorded_before", stood)
		return e.queueRestingRoot(ctx, tx, root, step, basis, restingOpened, texts.RestingRootRecord{Change: texts.RestingOpened})
	}
	return nil
}

// basisOpenedMessage is the message posted on root's Dispatch issue for a step an ancestor's
// approval opened (R2): its first line (basisOpenedLine), then one fact to a sentence: the step;
// the root's document and the version registered, which no person approved; the ancestor, its
// document and the version a person's approval of it stands for (record.GateBasis.Version); that
// person and Dispatch's time of the approval; the ancestor's requirements the root's checks serve;
// the architect session that registered it; and, quoted, the architect's reason. It asks nothing.
func basisOpenedMessage(root string, gate record.DesignGate) string {
	step := gate.Step.OrSpec()
	basis := gate.Basis
	var body strings.Builder
	line := func(format string, args ...any) {
		body.WriteString("- ")
		fmt.Fprintf(&body, format, args...)
		body.WriteString("\n")
	}
	body.WriteString(basisOpenedLine + "\n\n")
	line("The step is %s.", step)
	line("The %s of %s for this step is %s (%s).", step.Document(), root, stepRef(root, step), gate.ArtifactID)
	line("The architect of %s registered version %d of this document.", root, gate.LatestVersion)
	line("No person approved version %d of this document.", gate.LatestVersion)
	line("The ancestor is %s.", basis.Issue)
	line("The %s of %s for this step is %s (%s).", step.Document(), basis.Issue, stepRef(basis.Issue, step), basis.ArtifactID)
	line("A person's approval of this document stands for its version %d.", basis.Version)
	line("The person is %s.", basis.Approver)
	if basis.Approval.At.IsZero() {
		line("Dispatch gave no time for this approval.")
	} else {
		line("Dispatch recorded this approval at %s.", basis.Approval.At.UTC().Format(time.RFC3339))
	}
	if len(basis.Serves) == 0 {
		line("%s", servesSentence(root, basis.Issue, nil))
	} else {
		line("%s:", servesOpening(root, basis.Issue))
		for _, served := range basis.Serves {
			body.WriteString("  - " + served + "\n")
		}
	}
	if basis.Session == "" {
		line("The daemon does not know the architect session that registered this step.")
	} else {
		line("The architect session %s registered this step.", basis.Session)
	}
	body.WriteString("\nThe reason of the architect:\n\n")
	for reason := range strings.SplitSeq(basis.Reason, "\n") {
		body.WriteString(strings.TrimRight("> "+reason, " ") + "\n")
	}
	return strings.TrimSuffix(body.String(), "\n")
}

// restingRootEvent names one event a resting-root notice tells (R8), and keys the record that it
// was told (queueRestingRoot): each is told once per root, generation and ancestor, and the events
// of a pending wait once per request as well, so a registration read again, a redelivered event
// and a seed that reads the same again tell the ancestor's architect nothing new.
type restingRootEvent string

// restingOpened is the root's first rest on the ancestor's approval in its generation: a basis on
// the ancestor opened the step, at a registration or at a person's answer to the request a pending
// step waited on.
const restingOpened restingRootEvent = "opened"

// restingPending is a registration whose step waits on the ancestor's open approval request ask.
func restingPending(ask string) restingRootEvent { return "pending:" + restingRootEvent(ask) }

// restingEnded is the end, with no opening, of a step's wait on the ancestor's request ask.
func restingEnded(ask string) restingRootEvent { return "ended:" + restingRootEvent(ask) }

// restingClosed is a resting root's close as done, and restingLeft its leave of the workflow any
// other way: a move to backlog, icebox or triage, or admission's leave of a root it found with
// neither a slot nor a place in the line (tellRestingLeft). Either ends the wait of the ancestor's
// sign-off and close for that root (record.RestingRoots).
const (
	restingClosed restingRootEvent = "closed"
	restingLeft   restingRootEvent = "left"
)

// queueRestingRoot tells the architect that owns the ancestor basis names that root's step rests
// on, or waits on, that ancestor's approval: a resting-root notice keyed by the ancestor's issue,
// so it reaches that architect as any notice keyed by an issue does (the outbox's
// owningArchitect). news is the event's own facts (the event word, the request, the root's status
// at its leave, the steps that rest, what ended a wait), and the notice names the root, the
// ancestor's document for the step as its reference, the version the step rests or waits on, and
// the ancestor's requirements the root's checks serve (basis.Serves) beside them
// (tellRestingRoot). A
// registration (tellRegisteredBasis), the end of a pending wait, and a resting root's close or its
// leaving the workflow each call it with the event it tells; the end of a pending wait that
// Dispatch's state made (endedByRead: the pending-basis seed's read, or an event of the ancestor's
// issue while the copy shows it in retro) calls it through queueRestingEnded, the one caller that
// tells an ancestor outside a live tree.
//
// Where the daemon records the ancestor in no live tree (ancestorInLiveTree) it queues nothing
// and records nothing as told: no architect of the ancestor would hear it, and the ancestor's start
// task at its admission names the roots that rest on it. Otherwise each event is told once
// (tellRestingRoot).
func (e *Engine) queueRestingRoot(ctx context.Context, tx pgx.Tx, root record.Issue, step record.DesignStep, basis record.GateBasis, event restingRootEvent, news texts.RestingRootRecord) error {
	live, err := e.ancestorInLiveTree(ctx, tx, basis.Issue)
	if err != nil {
		return err
	}
	if !live {
		e.logOnCommit(ctx, "workflow: the daemon records the ancestor in no live tree, so no resting-root notice is queued", "issue", root.Key,
			"ancestor", basis.Issue, "event", string(event))
		return nil
	}
	return e.tellRestingRoot(ctx, tx, root, step, basis, event, news)
}

// queueRestingEnded tells the architect of basis's ancestor that Dispatch's state ended root's
// step's wait on the ancestor's request (endedByRead: pendingBasisRead or endPendingOnLeave), as
// queueRestingRoot tells it, and in one case more (dispatch://INFRA-3320, open-items item 43):
// the daemon records the ancestor as the root of its own tree, and that tree lingers after its
// close (record.TreeLingers, asked of the tree the ancestor is the root of, since a linger
// deadline is a root's alone). An ancestor root set done closes its tree, so the seed its close
// queued reads Dispatch once that tree lingers, and the end of the wait is the last notice its
// architect gets of the root. The notice goes out as any notice keyed by the ancestor does: an
// architect that has ended never gets it, and the outbox finishes the row undelivered; nothing is
// started or woken for it. An ancestor the daemon records in no tree, or does not record, is told
// nothing, and every other notice keeps queueRestingRoot's rule, an ancestor of another project
// than the daemon's own among them (ancestorInLiveTree): that project's daemon runs its tree.
func (e *Engine) queueRestingEnded(ctx context.Context, tx pgx.Tx, root record.Issue, step record.DesignStep, basis record.GateBasis, news texts.RestingRootRecord) error {
	event := restingEnded(basis.Pending.Ask)
	if e.ofAnotherProject(basis.Issue) {
		return e.queueRestingRoot(ctx, tx, root, step, basis, event, news)
	}
	lingers, err := record.TreeLingers(ctx, e.store, tx, basis.Issue)
	if err != nil {
		return err
	}
	if !lingers {
		return e.queueRestingRoot(ctx, tx, root, step, basis, event, news)
	}
	e.logOnCommit(ctx, "workflow: the ancestor is the root of a tree that lingers after its close, and its architect is told the end of the wait on its request as the outbox delivers any notice keyed by it",
		"issue", root.Key, "ancestor", basis.Issue, "event", string(event))
	return e.tellRestingRoot(ctx, tx, root, step, basis, event, news)
}

// tellRestingRoot queues the resting-root notice queueRestingRoot and queueRestingEnded tell,
// once for each event (restingRootEvent), marked in the notice's own transaction: news as the
// ancestor's architect reads it (restingRootNotice).
func (e *Engine) tellRestingRoot(ctx context.Context, tx pgx.Tx, root record.Issue, step record.DesignStep, basis record.GateBasis, event restingRootEvent, news texts.RestingRootRecord) error {
	fresh, err := e.store.MarkProcessed(ctx, tx, "resting-root-told", fmt.Sprintf("%s:%d:%s:%s", root.Key, root.Generation, basis.Issue, event))
	if err != nil || !fresh {
		if err == nil {
			e.logOnCommit(ctx, "workflow: the ancestor's architect was already told this of a resting root", "issue", root.Key,
				"ancestor", basis.Issue, "event", string(event))
		}
		return err
	}
	return e.notice(ctx, tx, basis.Issue, restingRootNotice(root.Key, step, basis, news))
}

// restingRootNotice is news, the resting-root notice of root's step that rests on basis, keyed by
// the ancestor: with the root, the step where news names no steps, the ancestor's document for the
// step, the version the basis names (none where it names none) and the requirements the root's
// checks serve.
func restingRootNotice(root string, step record.DesignStep, basis record.GateBasis, news texts.RestingRootRecord) texts.RestingRootRecord {
	news.NoticeHead, news.RestingRoot = texts.NoticeHead{Kind: texts.RestingRoot, Issue: basis.Issue}, root
	if len(news.Steps) == 0 {
		news.Steps = record.StepNames([]record.DesignStep{step})
	}
	news.Version, news.Ref, news.Serves = basis.Version, stepRef(basis.Issue, step), basis.Serves
	return news
}

// servesSentence names the ancestor's requirements the checks of root serve, as a basis recorded
// them.
func servesSentence(root, ancestor string, serves []string) string {
	if len(serves) == 0 {
		return fmt.Sprintf("The daemon records no requirement of %s that the checks of %s serve.", ancestor, root)
	}
	return servesOpening(root, ancestor) + ": " + strings.Join(serves, ", ") + "."
}

// servesOpening is the opening of each sentence that names the ancestor's requirements the checks
// of root serve: servesSentence's, and the basis-opened message's line above the list of them
// (basisOpenedMessage).
func servesOpening(root, ancestor string) string {
	return fmt.Sprintf("The checks of %s serve these requirements of %s", root, ancestor)
}

// ancestorInLiveTree says whether the daemon records key in a live tree: key is recorded, and the
// root of the tree its record names is live (record.TreeLive). It is where a notice keyed by key
// reaches an architect, and every notice of a root's rest on key asks it (queueRestingRoot,
// tellBasisChanges) but the end of a pending wait that Dispatch's state made (endedByRead), which
// reaches an ancestor root whose tree lingers as well (queueRestingEnded). An issue of another
// project than the daemon's own is in none, whatever a record shared with that project's daemon
// says: that daemon runs its tree, and this daemon's outbox takes no row keyed by it, so the
// ancestor's architect hears no notice of a root of this project (no resting-root, no
// basis-changes-requested). The ancestor's own daemon still reads such a root's record on the
// database the daemons share, so the root holds the ancestor's sign-off and close, whose refusals
// name it, and the ancestor's architect's catch-up names it (record.RestingRoots); where the root is a
// Dispatch child of the ancestor, its open-child count names it too.
func (e *Engine) ancestorInLiveTree(ctx context.Context, tx pgx.Tx, key string) (bool, error) {
	if e.ofAnotherProject(key) {
		return false, nil
	}
	ancestor, err := e.store.Issue(ctx, tx, key)
	if err != nil || ancestor == nil || ancestor.Tree == "" {
		return false, err
	}
	root := ancestor
	if !claim.IsTreeRoot(ancestor.Key, ancestor.Tree) {
		if root, err = e.store.Issue(ctx, tx, ancestor.Tree); err != nil || root == nil {
			return false, err
		}
	}
	return record.TreeLive(ctx, e.store, tx, *root, e.cfg.Steps)
}

// ofAnotherProject says whether key is an issue of another project than the daemon's own, where
// the daemon names one, by the one rule for the project of a key (claim.KeyOfProject).
func (e *Engine) ofAnotherProject(key string) bool {
	return e.cfg.Project != "" && !claim.KeyOfProject(e.cfg.Project, key)
}

// leaveBases is what root's leave of the workflow for status (leave) does to its steps that rest
// or wait on an ancestor's approval (R8): the architect of each such ancestor is told that root
// left (tellRestingLeft), and then each step that waits, closed, on an ancestor's open approval
// request ends that wait with nobody told (endPendingUntold). The leave is the last that
// architect hears of root in this generation. A wait left standing would open the step on the
// person's approval of the ancestor's version, by the pending-basis seed's read of it, which its
// live event queues and the boot queues for every step still waiting: the ancestor's architect
// would hear that root rests on it again, root's issue would get the message of the basis, and
// root's architect design-approved, which a lingering tree parks as a person's decision for its
// next start, though a re-admission keeps nothing of the basis (R3). Any other act that ends a
// wait would tell both architects of a step nobody runs, but for the check each end makes of the
// root (openPendingBasis, tellPendingEnded), which ends a wait a release that ended none at the
// leave left standing on such a root with nobody told. A row of a step the deployment does not
// gate holds nothing and takes no event, as basisArtifact rules, so it is left as it is. The
// root's steps are read once for both.
func (e *Engine) leaveBases(ctx context.Context, tx pgx.Tx, root record.Issue, status string) error {
	gates, err := e.store.GatesOf(ctx, tx, root.Key)
	if err != nil || len(gates) == 0 {
		return err
	}
	if err := e.tellRestingLeft(ctx, tx, root, gates, status); err != nil {
		return err
	}
	for _, step := range record.DesignSteps {
		gate, ok := gates[step]
		if !ok || !e.gatesStep(step) || !gate.PendingOnBasis() {
			continue
		}
		if _, err := e.endPendingUntold(ctx, tx, root, gate); err != nil {
			return err
		}
	}
	return nil
}

// tellRestingLeft tells the architect of each ancestor that root rests on (R8) that root has left
// the workflow for status (leaveBases): closed as done (restingClosed), or out of the workflow any
// other way (restingLeft). gates is root's steps as the leave read them. The ancestor's sign-off
// and close wait for a resting root while it is in the workflow (record.RestingRoots), so this
// tells the end of that wait. A step rests on each ancestor a basis opened it on (RestsOn) and on
// the ancestor its basis names now, standing or pending (record.DesignGate.RestsOnIssue), so one
// notice goes to each such ancestor, once per root, generation, ancestor and event
// (queueRestingRoot), naming each step that rests there and the requirements the root's checks
// serve, each once. The document and the version the notice names are one step's: the ancestor's
// document for the first step whose basis names the ancestor now, and the version that basis
// names. A step whose basis a new version of the root's own document ended, or a later
// registration moved to another ancestor, keeps only the rest, so where no step's basis names the
// ancestor the notice names the ancestor's document for the first step that rests there, no
// version and no requirement. Each ancestor is named to the fact's settle too, which starts the
// retro of one held before it that nothing holds any longer (restEnded).
func (e *Engine) tellRestingLeft(ctx context.Context, tx pgx.Tx, root record.Issue, gates map[record.DesignStep]record.DesignGate, status string) error {
	type rest struct {
		steps []record.DesignStep
		// step is the step whose document of the ancestor the notice names, and basis.Version
		// is the version that step's basis names, if any.
		step  record.DesignStep
		basis record.GateBasis
	}
	rests := map[string]*rest{}
	var ancestors []string
	for _, step := range record.DesignSteps {
		gate, ok := gates[step]
		if !ok {
			continue
		}
		named := slices.Clone(gate.RestsOn)
		if gate.Basis != nil {
			named = append(named, gate.Basis.Issue)
		}
		for _, ancestor := range named {
			if !gate.RestsOnIssue(ancestor) {
				continue
			}
			at, ok := rests[ancestor]
			if !ok {
				at = &rest{step: step, basis: record.GateBasis{Issue: ancestor}}
				rests[ancestor] = at
				ancestors = append(ancestors, ancestor)
			}
			if slices.Contains(at.steps, step) {
				continue
			}
			at.steps = append(at.steps, step)
			if gate.Basis != nil && gate.Basis.Issue == ancestor {
				if at.basis.Version == 0 {
					at.step, at.basis.Version = step, gate.Basis.Version
				}
				for _, served := range gate.Basis.Serves {
					if !slices.Contains(at.basis.Serves, served) {
						at.basis.Serves = append(at.basis.Serves, served)
					}
				}
			}
		}
	}
	for _, ancestor := range ancestors {
		e.restEnded(ctx, ancestor)
		at := rests[ancestor]
		news := texts.RestingRootRecord{Change: texts.RestingLeft, Steps: record.StepNames(at.steps), Status: status}
		event := restingLeft
		if status == "done" {
			event, news.Change, news.Status = restingClosed, texts.RestingClosed, ""
		}
		if err := e.queueRestingRoot(ctx, tx, root, at.step, at.basis, event, news); err != nil {
			return err
		}
	}
	return nil
}

// restingRootsTask is what the architect of ancestor is told of the roots that rest on its
// approval and are still in the workflow (record.RestingRoots), "" for none: the resting-roots
// record (texts.RestingRootsRecord), one row for each root and each of its steps that rests there,
// with the phase the root stands in. That the daemon refuses the ancestor's sign-off and close,
// and holds its retro where its task has no acceptance step (workflow's retroHeld), while any of
// them is in the workflow, since the checks of the issues under the ancestor prove its
// requirements together (R8), is the architect's prompt's. Its one reader is ArchitectStartOf
// (ArchitectStart.Resting).
func restingRootsTask(ctx context.Context, tx pgx.Tx, store record.Store, ancestor string) (string, error) {
	roots, err := record.RestingRoots(ctx, tx, store, ancestor)
	if err != nil || len(roots) == 0 {
		return "", err
	}
	resting := texts.RestingRootsRecord{TaskHead: texts.TaskHead{Kind: texts.RestingRoots, Issue: ancestor}}
	for _, root := range roots {
		for _, step := range record.StepNames(root.Steps) {
			resting.Resting = append(resting.Resting, texts.RestingRootStep{Root: root.Key, Step: step, Phase: root.Phase})
		}
	}
	return taskText(resting), nil
}

// restingNames names each of roots with its steps that rest and the phase it stands in, as the
// refusals name them.
func restingNames(roots []record.RestingRoot) string {
	names := make([]string, len(roots))
	for i, root := range roots {
		names[i] = fmt.Sprintf("%s (its %s, in %s)", root.Key, stepsPhrase(root.Steps), root.Phase)
	}
	return strings.Join(names, ", ")
}

// stepsPhrase names steps as a sentence does: "spec step", "criteria and spec steps".
func stepsPhrase(steps []record.DesignStep) string {
	names := record.StepNames(steps)
	if len(names) == 1 {
		return names[0] + " step"
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1] + " steps"
}

// What a step on an ancestor's approval takes after its registration (R1, R3). A step that waits,
// closed, on the ancestor's open approval request opens or ends that wait on Dispatch's state as
// Dispatch shows it now, which the step's pending-basis seed reads and the workflow judges by one
// verdict (pendingBasisRead, judgeBasisRead): each event that can change that state
// (pendingBasisCue) queues the seed. Other ends happen in the transaction of the act that makes
// them, and queue no seed: an event no session made, of the ancestor's issue, while the copy of
// Dispatch shows the ancestor in retro (endPendingOnLeave); a parent's move to awaiting its
// children over an accepting status, which ends the waits on it before its write
// (awaiting_children.go's endsAcceptedBases); the daemon's own move of the ancestor into retro or
// merging (endPendingOn); and a newer version or review of the root's own document
// (applyArtifact). The person's approval of the version, as the latest review of the latest
// version, opens the step, as a registration on that approval would; a changes request on that
// version, a newer version of the ancestor's document, the request closed with no approval of
// that version, and the ancestor leaving R1's first condition end the wait.
// A step that stands open on an ancestor's approval changes on nothing done to the ancestor's
// document, and passes on one act alone: a person's changes request on the version it rests on,
// made after that approval.

// basisEndedAnswer opens the detail of a root's wait on a person that the end of its step's wait
// on an ancestor's request answered (tellPendingEnded). The wait is answered as a changes request
// answers it (record.AnsweredByChanges), since the contract's answeredBy enum, which refuses a
// value it does not list, has no value of its own for it; but no person asked for changes on the
// root's own document, so the detail is what ended the wait instead, naming the act, the
// ancestor's document and its version, after this prefix, by which a resume tells it from a
// person's changes request. The prefix is stored in the wait's answered detail and parsed back
// from it at the resume (resumeTask) and at a leave before the resume (basisEndedWait, read by
// untellUnresumedChanges), either of which can come after a deploy, so a release that changes its
// words must go on reading the words a release before it stored as well, as gateOffAnswer says of
// every such mark.
const basisEndedAnswer = "the wait on an ancestor's approval ended: "

// basisEndedWait says whether waiting was answered by the end of a step's wait on an ancestor's
// request (basisEndedAnswer) rather than by a person's changes request on the root's own
// document.
func basisEndedWait(waiting record.Awaiting) bool {
	return waiting.AnsweredBy == record.AnsweredByChanges && strings.HasPrefix(waiting.AnsweredDetail, basisEndedAnswer)
}

// reviewPlace is where a review stands in its issue's Dispatch event log, as a told-once mark keys
// it (tellChanges, tellBasisChanges): Dispatch's time of the review, which every carrier has (the
// live event's created_at, the approval read's at and the review list's created_at are one
// transaction's now()), else its sequence, else none. The time comes first because a read that
// gives no sequence, as the review list gives none, must key a review as its live event does.
func reviewPlace(mark record.EventMark) string {
	switch {
	case !mark.At.IsZero():
		return fmt.Sprint(mark.At.UnixNano())
	case mark.Seq > 0:
		return fmt.Sprintf("s%d", mark.Seq)
	}
	return "none"
}

// documentOf names issue's document for step as a sentence names it: the document, its issue and
// its reference.
func documentOf(issue string, step record.DesignStep) string {
	return fmt.Sprintf("the %s of %s (%s)", step.Document(), issue, stepRef(issue, step))
}

// waitEnded says that root's step no longer waits on basis's request, which every telling of a
// pending step's end says after the act that ended it.
func waitEnded(root string, step record.DesignStep, basis record.GateBasis) string {
	return fmt.Sprintf("The %s step of %s no longer waits on approval request %s of version %d of %s.",
		step, root, basis.Pending.Ask, basis.Version, documentOf(basis.Issue, step))
}

// stepClosed says how a step whose wait ended without opening stands: closed, and registered on
// the root's own document with no basis (record.EndPendingBasis).
func stepClosed(root string, step record.DesignStep) string {
	return fmt.Sprintf("The step stays closed, registered on %s with no basis.", documentOf(root, step))
}

// changesAct is a changes request on version of document by actor, with the reason the read gave,
// as the act that ends a pending step's wait.
func changesAct(actor dispatch.Actor, version int, document, reason string) string {
	if reason == "" {
		return fmt.Sprintf("%s requested changes on version %d of %s.", cmp.Or(actor.Name(), "A person"), version, document)
	}
	return fmt.Sprintf("%s requested changes on version %d of %s: %q.", cmp.Or(actor.Name(), "A person"), version, document, reason)
}

// newerVersionAct is a version of document newer than asked, the version a pending step's request
// asks a person to approve, as the act that ends the step's wait.
func newerVersionAct(newer int, document string, asked int) basisAct {
	return basisAct{end: texts.BasisEnd{EndedBy: texts.EndedByNewerVersion, NewerVersion: newer},
		text: fmt.Sprintf("Version %d of %s is newer than version %d, which the request asks a person to approve.", newer, document, asked)}
}

// ownDocumentEnded is what ended gate's wait on its ancestor's request when fact, an event of the
// root's own document at the version registered or a later one, ended it and left the row as
// updated (applyArtifact): a person's approval, which opened the step on that approval; a person's
// changes request; Dispatch's verdict that the approval of the root's own document stands, which
// opened the step on it (dispatch://INFRA-6065); or a newer version, once it settled. Dispatch's
// fill is the actor of a digest, and no person, so the act of a digest names no actor.
func ownDocumentEnded(root string, gate, updated record.DesignGate, fact intake.DispatchArtifact) basisAct {
	step := gate.Step.OrSpec()
	own := documentOf(root, step)
	ended := waitEnded(root, step, *gate.Basis)
	actor := fact.Actor.Name()
	if fact.Kind == intake.DispatchArtifactDigest {
		actor = ""
	}
	switch {
	case fact.Kind == intake.DispatchArtifactApproved:
		return basisAct{end: texts.BasisEnd{EndedBy: texts.EndedByOwnApproved, OwnVersion: fact.Version}, actor: actor,
			text: fmt.Sprintf("%s approved version %d of %s, the root's own document. That approval opened the %s step of %s and ended its wait on the ancestor's request. %s",
				cmp.Or(fact.Actor.Name(), "A person"), fact.Version, own, step, root, ended)}
	case fact.Kind == intake.DispatchArtifactChangesRequested:
		return basisAct{end: texts.BasisEnd{EndedBy: texts.EndedByOwnChangesRequested, OwnVersion: fact.Version}, actor: actor,
			reason: fact.Reason, at: fact.Mark.At,
			text: changesAct(fact.Actor, fact.Version, own+", the root's own document", fact.Reason)}.then(ended, stepClosed(root, step))
	case record.GateOpen(updated):
		end := texts.BasisEnd{EndedBy: texts.EndedByOwnVerdict, OwnCurrentFor: updated.LatestVersion}
		approved := "the approval of " + own
		if approval := updated.ApprovedByPerson(); approval != nil {
			end.OwnVersion = approval.Version
			approved = fmt.Sprintf("the approval of version %d of %s", approval.Version, own)
		}
		return basisAct{end: end, actor: actor,
			text: fmt.Sprintf("Dispatch reports %s, the root's own document, current for version %d. That approval opened the %s step of %s and ended its wait on the ancestor's request. %s",
				approved, updated.LatestVersion, step, root, ended)}
	}
	return basisAct{end: texts.BasisEnd{EndedBy: texts.EndedByOwnNewerVersion, OwnVersion: updated.LatestVersion, RegisteredVersion: record.RegisteredRootVersion(gate)},
		actor: actor,
		text: fmt.Sprintf("Version %d of %s, the root's own document, is newer than version %d, which the step was registered at. %s %s",
			updated.LatestVersion, own, record.RegisteredRootVersion(gate), ended, stepClosed(root, step))}
}

// basisArtifact applies an event of an ancestor's document to the steps of other roots that name
// that document as their basis (Store.GatesForBasisArtifact), whatever tree the ancestor is in or
// none, which is why dispatchArtifact runs it before and apart from the ancestor's own gates. To a
// step that waits on the ancestor's request the event is a cue (pendingBasisCue), and it queues
// that step's pending-basis seed, whose read of Dispatch opens or ends the wait (readBasisLater):
// the event itself opens and ends nothing. A step that stands open on the ancestor's approval
// changes on nothing done to that document (R3) but two acts: it passes on a person's changes
// request on the version it rests on, made after that approval (tellBasisChanges), and stays open;
// and it closes on Dispatch's verdict that the ancestor's approval no longer stands
// (ancestorVerdictEndsBasis, dispatch://INFRA-6065 R5), which endOpenBasis tells. A row of a step
// the deployment does not gate holds nothing and takes no event, as artifactIgnored rules for a
// root's own document (eachWaitingRoot). Every other step takes nothing from the event, and its
// root is not read: most events on a basis document change nothing for a step that stands open on
// it, a version that owes its digest (a prose edit of the ancestor's document) and a verdict that
// the approval stands among them.
func (e *Engine) basisArtifact(ctx context.Context, tx pgx.Tx, fact intake.DispatchArtifact) error {
	gates, err := e.store.GatesForBasisArtifact(ctx, tx, fact.ArtifactID)
	if err != nil {
		return err
	}
	changes := fact.Kind == intake.DispatchArtifactChangesRequested
	gates = slices.DeleteFunc(gates, func(gate record.DesignGate) bool {
		return !pendingBasisCue(gate, fact) && !BasisChangesRequest(gate, changes, fact.Version, fact.Actor, fact.Mark) && !ancestorVerdictEndsBasis(gate, fact)
	})
	return e.eachWaitingRoot(ctx, tx, gates, func(root record.Issue, gate record.DesignGate) error {
		switch {
		case pendingBasisCue(gate, fact):
			return e.readBasisLater(ctx, tx, root, gate)
		case ancestorVerdictEndsBasis(gate, fact):
			return e.endOpenBasis(ctx, tx, root, gate, fact)
		}
		return e.tellBasisChanges(ctx, tx, root, gate, intake.BasisReview{Mark: fact.Mark, Actor: fact.Actor, Reason: fact.Reason})
	})
}

// ancestorVerdictEndsBasis says whether fact, an event or read of an ancestor's document, ends
// gate, a step that stands open on that document (record.DesignGate.OnBasis), by Dispatch's
// verdict that the ancestor's approval no longer stands (dispatch://INFRA-6065 R5): an
// artifact.digest of the basis version or a later one whose approval_current is false, or a read
// of the document (the gate seed's, readsVerdict) that owes no digest and shows the approval not
// standing (dispatch.Approval.Stands). A verdict that the approval stands, a version that owes its
// digest, and every fact of a Dispatch that gives no verdict end nothing.
//
// Only a verdict marked after the approval the basis rests on (GateBasis.Approval) ends it: the
// digest's own mark, or the read's verdict mark (VerdictMark), each a place in the ancestor's own
// event log, as BasisChangesRequest compares a changes request. Dispatch fills a version before a
// person approves it, so the fill's digest of the basis version that says the approval is not
// current comes before that approval, and one delivered late or again, by the intake's lag, a
// replay or the boot catch-up, or a seed's read taken before the approval and applied after the
// registration, is older than the approval and changes nothing a newer fact decided (R3).
func ancestorVerdictEndsBasis(gate record.DesignGate, fact intake.DispatchArtifact) bool {
	if !gate.OnBasis() || fact.ArtifactID != gate.Basis.ArtifactID || fact.Verdict == nil || *fact.Verdict {
		return false
	}
	switch {
	case fact.Kind == intake.DispatchArtifactDigest:
		return fact.Version >= gate.Basis.Version && fact.Mark.After(gate.Basis.Approval)
	case readsVerdict(fact):
		return !*fact.DigestOwed && fact.VerdictMark.After(gate.Basis.Approval)
	}
	return false
}

// endOpenBasis closes gate, a step of root that stood open on an ancestor's approval, on fact,
// Dispatch's verdict that the approval no longer stands (ancestorVerdictEndsBasis): the step falls
// back to the person's own approval it kept, or to none (record.CloseBasis), and is written as any
// gate is (putGatePublished), which tells the tree the close. The root's architect is told the end
// as a basis-ended notice that names the ancestor's document, the version and the verdict, and no
// actor: the verdict is Dispatch's, no person's. The step still rests on the ancestor (RestsOn),
// so the ancestor's architect is told nothing. A root out of the workflow, or whose tree lingers
// (record.Stopped), has nobody to tell, so the end is only logged, as tellPendingEnded logs it.
func (e *Engine) endOpenBasis(ctx context.Context, tx pgx.Tx, root record.Issue, gate record.DesignGate, fact intake.DispatchArtifact) error {
	step := gate.Step.OrSpec()
	basis := *gate.Basis
	closed := record.CloseBasis(gate)
	if err := e.putGatePublished(ctx, tx, root.Key, closed, closed.LatestVersion); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: Dispatch's verdict that the ancestor's approval no longer stands closed a step open on it", "issue", root.Key,
		"step", step, "ancestor", basis.Issue, "basis", basis.ArtifactID, "basis_version", basis.Version, "event", fact.Kind, "version", fact.Version)
	if record.Stopped(root) {
		e.logOnCommit(ctx, "workflow: a step's basis ended with its root out of the workflow, and nobody is told", "issue", root.Key, "step", step,
			"ancestor", basis.Issue, "basis", basis.ArtifactID, "basis_version", basis.Version)
		return nil
	}
	verdictVersion := fact.Latest
	if fact.Kind == intake.DispatchArtifactDigest {
		verdictVersion = fact.Version
	}
	ended := basisAct{end: texts.BasisEnd{EndedBy: texts.EndedByAncestorVerdict, VerdictVersion: verdictVersion}}
	return e.notice(ctx, tx, root.Key, ended.endedNotice(root.Key, step, basis))
}

// BasisChangesRequest says whether a review of an ancestor's document is the one act on it that
// gate, a step standing open on that document, passes on (R3): a changes request (changes) by a
// person on the version the basis names, which Dispatch recorded after the approval the step
// opened on. Both marks are places in the ancestor's own event log, so they compare. The live
// event (basisArtifact), the gate seed's read (basisChangesRead) and the gate seed's choice of the
// reviews it reads (the outbox's seedGateBasis) all ask it. A step a read opened on the person's
// approval (judgeBasisRead) took the place of that approval, the latest review then, so no changes
// request older than it passes.
func BasisChangesRequest(gate record.DesignGate, changes bool, version int, actor dispatch.Actor, mark record.EventMark) bool {
	return gate.OnBasis() && changes && version == gate.Basis.Version && actor.Person() && mark.After(gate.Basis.Approval)
}

// pendingBasisCue says whether fact, an event of an ancestor's document, of its approval request
// or of its issue, is a cue for gate: a step that waits, closed, on that request
// (record.DesignGate.PendingOnBasis), for which such an event queues the step's pending-basis seed
// (readBasisLater), whose read of Dispatch opens or ends the wait (pendingBasisRead,
// judgeBasisRead), or ends the wait itself (endPendingOnLeave). The cues are an event of the basis
// document at the basis version or a newer one, other than the basis version's own version event;
// a close of the pending request; and an event of the ancestor's issue. Dispatch's verdict on a
// version of the basis document (artifact.digest) is such an event: a read made while that version
// owed its digest decided nothing, so the digest that settles it reads again. It is the one place
// an event of the ancestor's is judged a cue for a particular step. A step has one cue more, as
// readBasisLater names it: a fact that settles the root's own row while the step still waits
// (applyArtifact), since a read made while the root's own fill window held the step decided
// nothing either.
func pendingBasisCue(gate record.DesignGate, fact intake.Fact) bool {
	if !gate.PendingOnBasis() {
		return false
	}
	basis := *gate.Basis
	switch fact := fact.(type) {
	case intake.DispatchArtifact:
		return fact.ArtifactID == basis.ArtifactID &&
			(fact.Version > basis.Version || fact.Version == basis.Version && fact.Kind != intake.DispatchArtifactVersion)
	case intake.DispatchAskClosed:
		return fact.Ask == basis.Pending.Ask
	case intake.DispatchIssue:
		return fact.Key == basis.Issue
	}
	return false
}

// basisVerdictKind is what a basisVerdict does to a step's wait on an ancestor's request: nothing
// (basisUnchanged), open the step (basisOpens), or end the wait (basisEnds).
type basisVerdictKind int

const (
	basisUnchanged basisVerdictKind = iota
	basisOpens
	basisEnds
)

// basisVerdict is what Dispatch's state now does to a step waiting, closed, on an ancestor's
// request for a person's approval of a version (judgeBasisRead), as kind says: open the step on
// the person's approval, at approval in the ancestor's event log and by approver; end the wait,
// act being what ended it; or change nothing, text being why.
type basisVerdict struct {
	kind     basisVerdictKind
	text     string
	act      basisAct
	approval record.EventMark
	approver string
}

// judgeBasisRead is the one verdict on read, the pending-basis seed's read of Dispatch
// (pendingBasisRead), for gate, a step that waits, closed, on the ancestor's request for a
// person's approval of the basis version (dispatch://INFRA-3320, R1). Dispatch's state now decides
// it, and never the event that queued the seed. accepted is what the daemon's own store shows of
// the ancestor's acceptance, read only where the verdict asks it.
//
//   - A version of the document newer than the basis version ends the wait, unless a person's
//     approval of the basis version stands for it (approvesVersion, below), or the read is
//     Dispatch's carry of a person's approval that it carried onto the basis version
//     (dispatch.CarryOpens), which opens the step as that approval would.
//   - With the basis version the latest, its latest review decides. A person's approval of it
//     (dispatch.Approval.ByPerson) opens the step at that review's place in the ancestor's event
//     log, on an ancestor that still meets R1's first condition as the store and the read show
//     it, and ends the wait on one that has left it. A changes request on it ends the wait,
//     whoever made it. An approval that is no person's — a session's, an App's, Dispatch's own, a
//     plan review, or one that names nobody — decides nothing: the ancestor's leaving R1's first
//     condition ends the wait, and nothing else changes anything.
//   - With no such review, the request no longer open, closed or replaced by another
//     (RequestClosed), ends the wait. The seed read the request's close from Dispatch by its id
//     (intake.BasisRead.Closed), and the end names who closed it (the actor the close names, or
//     someone Dispatch does not name) and the state Dispatch shows it in, and takes that actor as
//     its own. Where the ancestor has left R1's first condition, the end names that leave first
//     and then the close. A read in this case that carries no close is no read the seed makes,
//     and is an error rather than an end that names nobody.
//   - With the request still open, the ancestor's leaving R1's first condition ends the wait, and
//     nothing else changes anything.
//
// In hash mode (a read whose approval carries digest_owed, dispatch://INFRA-6065 R5), the basis
// version is approved where Dispatch reports the approval of that version standing
// (dispatch.Approval.Stands), whatever the latest version: such an approval of the basis version
// decides as above, and a newer version ends the wait unless the standing approval is a person's
// or Dispatch's carry of one. A read that shows the digest owed decides nothing, the ancestor's
// leave included: Dispatch's verdict on that version is still to come, and its artifact.digest is
// a cue that reads again (pendingBasisCue).
// A read of a Dispatch that sends no digest_owed keeps the rules above exactly.
//
// So an event delivered late or replayed changes nothing that Dispatch no longer shows: an approval
// a later changes request superseded opens nothing, a changes request older than the request ends
// nothing, and the close of a request the issue's reopen opened again ends nothing.
func judgeBasisRead(gate record.DesignGate, read intake.BasisRead, accepted func() (record.Acceptance, error)) (basisVerdict, error) {
	basis := *gate.Basis
	document := documentOf(basis.Issue, gate.Step.OrSpec())
	approval := read.Approval
	if approval.OwesDigest() {
		return basisVerdict{text: "Dispatch owes the digest of the ancestor's latest version, so its read neither opens nor ends the step waiting on it"}, nil
	}
	left := func() (basisAct, error) {
		acceptance, err := accepted()
		return ancestorLeft(basis.Issue, acceptance, read.Ancestor.Status, read.Ancestor.HandedOver), err
	}
	approved := approvesVersion(approval, basis.Version)
	approvedByPerson := approved && approval.ByPerson()
	carried, _ := dispatch.CarryOpens(approval, read.Reviews, basis.Version)
	changes, _ := approval.ChangesRequestedLatest()
	switch {
	case approval.LatestVersion > basis.Version && !approvedByPerson && !carried:
		return basisVerdict{kind: basisEnds, act: newerVersionAct(approval.LatestVersion, document, basis.Version)}, nil
	case changes == basis.Version:
		return basisVerdict{kind: basisEnds, act: changesRequestEnded(approval, basis.Version, document)}, nil
	}

	closed := RequestClosed(approval, basis.Version, basis.Pending.Ask)
	if closed && read.Closed == nil {
		return basisVerdict{}, fmt.Errorf("the read of approval request %s of version %d of %s shows it closed and carries no read of its close",
			basis.Pending.Ask, basis.Version, document)
	}
	act, err := left()
	if err != nil {
		return basisVerdict{}, err
	}
	switch {
	case closed:
		closer := read.Closed.Actor.Name()
		sentence := fmt.Sprintf("%s closed approval request %s of version %d of %s, as %s, with no approval of that version.",
			cmp.Or(closer, "Someone Dispatch does not name"), basis.Pending.Ask, basis.Version, document, read.Closed.State)
		end := texts.BasisEnd{EndedBy: texts.EndedByRequestClosed}
		if !act.none() {
			end = act.end
			sentence = act.text + " " + sentence
		}
		end.RequestState = read.Closed.State
		return basisVerdict{kind: basisEnds, act: basisAct{end: end, actor: closer, text: sentence}}, nil
	case !act.none():
		return basisVerdict{kind: basisEnds, act: act}, nil
	case approvedByPerson || carried:
		return basisVerdict{kind: basisOpens, approval: record.EventMark{Seq: approval.Seq, At: approval.At}, approver: approval.By.Name()}, nil
	case approved && approval.By == (dispatch.Actor{}):
		return basisVerdict{text: "an approval of the ancestor's version that names nobody opens and ends no step waiting on it"}, nil
	case approved:
		return basisVerdict{text: fmt.Sprintf("an approval of the ancestor's version by %s that Dispatch does not record as a person's (of kind %s) opens and ends no step waiting on it",
			approval.By.Name(), dispatch.ReviewKindNamed(approval.Kind))}, nil
	}
	return basisVerdict{text: "Dispatch shows the ancestor's request still open on its version, so the step waiting on it neither opens nor ends"}, nil
}

// changesRequestEnded is the act of approval, a person's changes request on version of document,
// the version an approval request of a step that waits on it asks them to approve, as the end of
// that wait (judgeBasisRead): the person, Dispatch's time of the request and their reason, where
// Dispatch gave one.
func changesRequestEnded(approval dispatch.Approval, version int, document string) basisAct {
	reason := ""
	if approval.Reason != nil {
		reason = *approval.Reason
	}
	return basisAct{end: texts.BasisEnd{EndedBy: texts.EndedByChangesRequested}, actor: approval.By.Name(),
		reason: reason, at: approval.At, text: changesAct(approval.By, version, document, reason)}
}

// ChangesRequestEndedNotices are what the daemon tells where approval, a person's changes request
// on the version that the approval request of gate, a step of root key, asks them to approve, ends
// the step's wait on that request (judgeBasisRead, tellPendingEnded): the basis-ended notice to the
// root's architect (basisAct.endedNotice) and the resting-root notice to the ancestor's
// (basisAct.endedNews, restingRootNotice), each with the person's reason cut to texts.OneAct
// (reasonWords). It is the builder the daemon's own samples of the two kinds are made with
// (internal/daemon's golden file).
func ChangesRequestEndedNotices(key string, gate record.DesignGate, approval dispatch.Approval) (texts.BasisEndedRecord, texts.RestingRootRecord) {
	basis, step := *gate.Basis, gate.Step.OrSpec()
	act := changesRequestEnded(approval, basis.Version, documentOf(basis.Issue, step))
	return act.endedNotice(key, step, basis), restingRootNotice(key, step, basis, act.endedNews(basis.Pending.Ask))
}

// RequestClosed says whether approval, Dispatch's approval of an ancestor's document, shows ask,
// the request for a person's approval of version that a step waits on, no longer open with no
// approval of that version: version is the latest, its latest review neither approves it nor asks
// for changes on it, and the document holds no open request or another one. A read that owes the
// digest of its latest version shows none of that yet (dispatch://INFRA-6065 R5), and an approval
// of version that Dispatch reports standing for a later one approves it (approvesVersion). It is
// judgeBasisRead's closed case, and the pending-basis seed asks it of its own read to decide
// whether to read the request's close from Dispatch as well (the outbox's readBasis), so the seed
// reads the close in that case alone and the verdict finds the close on every read that asks for
// it.
func RequestClosed(approval dispatch.Approval, version int, ask string) bool {
	if approval.OwesDigest() {
		return false
	}
	changes, _ := approval.ChangesRequestedLatest()
	return approval.LatestVersion <= version && !approvesVersion(approval, version) && changes != version &&
		(approval.State != "awaiting" || approval.AskID != ask)
}

// approvesVersion says whether approval, Dispatch's approval of a document, approves version of
// it, as the pending-basis judge reads it (judgeBasisRead, RequestClosed): an approval of version
// that Dispatch reports standing (dispatch.Approval.Stands, dispatch://INFRA-6065 R5), which from
// a Dispatch that sends digest_owed is whatever the latest version, and from one that sends none
// an approval of the latest version, today's rule. Both callers pass a basis version, which is
// never 0 (record.Store.PutGate and the pending-basis seed refuse one).
func approvesVersion(approval dispatch.Approval, version int) bool {
	return approval.Stands() && approval.Version != nil && *approval.Version == version
}

// readBasisLater queues the pending-basis seed of gate, a step of root that waits, closed, on an
// ancestor's request, for an event that is a cue for it (pendingBasisCue), or for a fact that
// settles the root's own row while the step still waits (applyArtifact). The seed reads Dispatch,
// and that read opens or ends the wait (pendingBasisRead), so an event delivered late or replayed
// is judged by what Dispatch shows when the seed runs. An event no session made, of the ancestor's
// issue, while the copy of Dispatch shows the ancestor in retro ends the wait itself instead
// (endPendingOnLeave), as a parent's move to awaiting_children does (endsAcceptedBases), and queues
// no seed.
func (e *Engine) readBasisLater(ctx context.Context, tx pgx.Tx, root record.Issue, gate record.DesignGate) error {
	basis := *gate.Basis
	e.logOnCommit(ctx, "workflow: an event is a cue for a step waiting on an ancestor's request, so the step's pending-basis seed reads Dispatch",
		"issue", root.Key, "step", gate.Step.OrSpec(), "basis", basis.ArtifactID, "basis_version", basis.Version, "ask", basis.Pending.Ask)
	return e.enqueue(ctx, tx, root.Key, record.PendingBasisSeedOf(gate, root.Generation))
}

// openPendingBasis opens gate, a step of root that waited on the ancestor's request, on the
// person's answer to it: their approval of the version, at approval in the ancestor's event log
// and by approver (record.OpenPendingBasis). It does what a registration on that approval would
// (gateRegistered): the tree starts as after a person's approval at the version registered, the
// gate seed is queued, the root's issue gets the message that records the basis and the
// ancestor's architect the root's first rest on it (tellRegisteredBasis), and the root's
// architect the design-approved notice that names the basis. A root waiting on a person keeps
// that wait beside its step's, so the opening answers it as an approval does, wherever the open
// steps answer it (answerOpenGates), with no notice beside it: its resume says how the step
// stands. It returns the step as it opened.
//
// The step opens at the version of the root's own document its pending registration stood at
// (record.OpenPendingBasis). Inside a fill window, where a newer version of the root's own
// document than that one owes its digest (record.DigestOwed), it does not open: it stays pending
// and the approval is only logged. That digest ends the wait, as a newer version ends it today
// before an approval could open it, and the existing pending path tells the end
// (applyArtifact, basis-ended): a step opened there would read closed, and an opening told
// to the root's architect would be followed by an end of the basis that nobody is told. A
// pending step that the person's own approval of the root's document holds through a fill window
// (record.OpenOnBasis) stays pending too, and the fact that settles that window queues the seed
// again (applyArtifact), whose read then opens it.
//
// A root out of the workflow, or whose tree lingers (record.Stopped), opens nothing: its leave
// ended the waits of its steps (leaveBases), and a registration after the leave takes no basis
// (gateRegistered). A step that still waits there, written before a leave ended such waits, ends
// its wait as the leave would have, with nobody told (endPendingUntold), and is returned as it
// ended.
func (e *Engine) openPendingBasis(ctx context.Context, tx pgx.Tx, root record.Issue, gate record.DesignGate, approval record.EventMark, approver string) (record.DesignGate, error) {
	if gate.PendingOnBasis() && !record.Stopped(root) && record.DigestOwed(gate) && gate.LatestVersion > record.RegisteredRootVersion(gate) {
		e.logOnCommit(ctx, "workflow: a person's approval of the ancestor's version opens no step while a newer version of the root's own document owes its digest, which ends the wait",
			"issue", root.Key, "step", gate.Step.OrSpec(), "version", gate.LatestVersion, "registered_at", record.RegisteredRootVersion(gate),
			"ancestor", gate.Basis.Issue, "basis", gate.Basis.ArtifactID, "basis_version", gate.Basis.Version, "ask", gate.Basis.Pending.Ask)
		return gate, nil
	}
	opened := record.OpenPendingBasis(gate, approval, approver)
	if !opened.OnBasis() {
		return opened, nil
	}
	if record.Stopped(root) {
		return e.endPendingUntold(ctx, tx, root, gate)
	}
	step := opened.Step.OrSpec()
	if err := e.putGatePublished(ctx, tx, root.Key, opened, opened.LatestVersion); err != nil {
		return opened, err
	}
	e.logOnCommit(ctx, "workflow: a person's approval of the ancestor's version opened a step that waited on it", "issue", root.Key, "step", step,
		"version", opened.LatestVersion, "ancestor", opened.Basis.Issue, "basis", opened.Basis.ArtifactID, "basis_version", opened.Basis.Version,
		"ask", gate.Basis.Pending.Ask)
	if err := e.enqueue(ctx, tx, root.Key, record.GateSeed{ArtifactID: opened.ArtifactID, Step: step, Version: opened.LatestVersion, Generation: root.Generation}); err != nil {
		return opened, err
	}
	if err := e.tellRegisteredBasis(ctx, tx, root, &gate, opened, false); err != nil {
		return opened, err
	}
	current, err := e.store.Issue(ctx, tx, root.Key)
	if err != nil || current == nil {
		return opened, err
	}
	if current.AwaitingPerson() {
		e.logOnCommit(ctx, "workflow: a root waiting on a person is told its step's opening on the ancestor's approval by its resume", "issue", root.Key)
		_, err := e.answerOpenGates(ctx, tx, []record.Issue{*current}, nil)
		return opened, err
	}
	return opened, e.tellOpened(ctx, tx, root.Key, opened, "")
}

// pendingEnd is what ended a step's wait on an ancestor's request, as tellPendingEnded tells the
// end: Dispatch's state as the pending-basis seed's read finds it, or as an event no session made,
// of the ancestor's issue, finds it in the copy of Dispatch (endedByRead, pendingBasisRead and
// endPendingOnLeave), the daemon's own move of the ancestor into retro or merging (endedByMove,
// endPendingOn), or an act on the root's own document (endedByOwnDocument, applyArtifact).
type pendingEnd int

const (
	endedByRead pendingEnd = iota
	endedByMove
	endedByOwnDocument
)

// endPendingBasis ends gate's wait on the ancestor's request without opening it, act being what
// ended it and by how it ended (endedByRead or endedByMove): the step stays closed and registered
// on the root's own document with no basis (record.EndPendingBasis), and the end is told
// (tellPendingEnded).
func (e *Engine) endPendingBasis(ctx context.Context, tx pgx.Tx, root record.Issue, gate record.DesignGate, act basisAct, by pendingEnd) error {
	step := gate.Step.OrSpec()
	basis := *gate.Basis
	ended := record.EndPendingBasis(gate)
	if err := e.putGatePublished(ctx, tx, root.Key, ended, ended.LatestVersion); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a step's wait on an ancestor's approval request ended", "issue", root.Key, "step", step,
		"ancestor", basis.Issue, "basis", basis.ArtifactID, "basis_version", basis.Version, "ask", basis.Pending.Ask, "act", act.text)
	return e.tellPendingEnded(ctx, tx, root.Key, step, basis, act.then(waitEnded(root.Key, step, basis), stepClosed(root.Key, step)), by)
}

// endPendingUntold ends gate's wait, a step of root that waits on an ancestor's request, with
// nobody told, as root's leave of the workflow ends it (leaveBases): the step stays closed and
// registered on the root's own document with no basis (record.EndPendingBasis), as any end leaves
// it. The leave told the ancestor's architect that root left, and root's tree runs nothing, so
// neither architect has a step to hear of. The end moves no document of the step and leaves it
// closed as it stood, so it publishes nothing and putGateTold tells nothing. It returns the step
// as it ended.
func (e *Engine) endPendingUntold(ctx context.Context, tx pgx.Tx, root record.Issue, gate record.DesignGate) (record.DesignGate, error) {
	ended := record.EndPendingBasis(gate)
	if err := e.putGateTold(ctx, tx, ended, ended.LatestVersion); err != nil {
		return ended, err
	}
	e.logEndedUntold(ctx, root.Key, gate.Step.OrSpec(), *gate.Basis)
	return ended, nil
}

// logEndedUntold logs the end of root key's step's wait on basis's request with nobody told, the
// end of such a wait on a root out of the workflow (endPendingUntold, tellPendingEnded, and
// tellRegisteredBasis for a registration with no basis on that root).
func (e *Engine) logEndedUntold(ctx context.Context, key string, step record.DesignStep, basis record.GateBasis) {
	e.logOnCommit(ctx, "workflow: a step's wait on an ancestor's approval request ended with its root out of the workflow, and nobody is told", "issue", key,
		"step", step, "ancestor", basis.Issue, "basis", basis.ArtifactID, "basis_version", basis.Version, "ask", basis.Pending.Ask)
}

// tellPendingEnded tells the end of root key's step's wait on basis's request: act is what ended
// it, with the facts of the act (basisAct), and by how it ended. The ancestor's architect is told
// as a resting-root notice, once per request (queueRestingRoot): where the pending-basis seed's
// read ended the wait (endedByRead), also when the ancestor is a root whose tree lingers after its
// close (queueRestingEnded). A root waiting on a person keeps that wait beside its step's, so the
// end answers it, as a changes request does, with no notice beside it: the answer's detail says
// what ended the step's wait (basisEndedAnswer). An act on the root's own document
// (endedByOwnDocument) that meets a wait already answered is named by the resume as well: the
// act's sentence is joined to the answer's detail (basisEndedAfter), and the resume names it after
// the act that answered the wait. Every other end reaches the root's architect as a basis-ended
// notice (basisAct.endedNotice) that names what ended the wait, the ancestor's document and the
// version, and who made the act. The step no longer rests on the ancestor through that wait, so
// the ancestor is named to the fact's settle, which starts the retro of one held before it that
// nothing holds any longer (restEnded).
//
// The end of the wait of a root out of the workflow, or whose tree lingers (record.Stopped), is
// told to nobody, as the end the root's leave makes (endPendingUntold): the leave ended every such
// wait, so one still standing there was left by a release that ended none at a leave (a rollback,
// then this release again), and the root's tree runs nothing for either architect to hear of.
func (e *Engine) tellPendingEnded(ctx context.Context, tx pgx.Tx, key string, step record.DesignStep, basis record.GateBasis, act basisAct, by pendingEnd) error {
	root, err := e.store.Issue(ctx, tx, key)
	if err != nil || root == nil {
		return err
	}
	if record.Stopped(*root) {
		e.logEndedUntold(ctx, key, step, basis)
		return nil
	}
	e.restEnded(ctx, basis.Issue)
	news := act.endedNews(basis.Pending.Ask)
	if by == endedByRead {
		err = e.queueRestingEnded(ctx, tx, *root, step, basis, news)
	} else {
		err = e.queueRestingRoot(ctx, tx, *root, step, basis, restingEnded(basis.Pending.Ask), news)
	}
	if err != nil {
		return err
	}
	switch {
	case root.AwaitingPerson() && root.Awaiting.AnsweredAt == nil:
		e.logOnCommit(ctx, "workflow: the end of a step's wait on an ancestor's request answers the root's wait on a person", "issue", key,
			"step", step, "ask", basis.Pending.Ask)
		// The act is of the ancestor's document and no review of the root's own, so the answer
		// records no document (waitAnswer): the resume asks no person's word of it (answeredDecision).
		return e.answerWait(ctx, tx, *root, waitAnswer{by: record.AnsweredByChanges, detail: basisEndedAnswer + act.text})
	case root.AwaitingPerson() && by == endedByOwnDocument:
		e.logOnCommit(ctx, "workflow: a root waiting on a person is told by its resume of the act on its own document that ended its step's wait", "issue", key,
			"step", step, "ask", basis.Pending.Ask)
		root.Awaiting.AnsweredDetail += basisEndedAfter + act.text
		return e.WriteIssue(ctx, tx, *root)
	}
	return e.notice(ctx, tx, key, act.endedNotice(key, step, basis))
}

// tellBasisChanges passes on review, a person's changes request on the version of the ancestor's
// document that gate, a step of root, stands open on, made after the approval the step opened on
// (R3): basis-changes-requested to the root's architect, naming the ancestor's document, the
// version, the person and their reason, and, where the daemon records the ancestor in a live tree
// (ancestorInLiveTree), the same keyed by the ancestor, so it reaches the architect that owns the
// ancestor (the outbox's owningArchitect), naming the root and the requirements it serves. The step
// stays open. Each review is told once, whatever carries it (the live event, a seed's read) and in
// whatever order: the told-once mark is keyed by the review's place in the ancestor's event log
// (reviewPlace), as tellChanges marks a changes request on the root's own document, so a second
// changes request on the same version is told as well.
//
// Each copy carries Dispatch's mark of the review and the document reviewed (record.Notice.Review
// and Artifact), so the one predicate orders it against a person's approval by Dispatch's order
// and asks it of its own document (SupersedingApproval) wherever it is asked: here, of the
// ancestor's copy, and of either copy at its delivery and at a clear of its generation
// (record.ChangesRequest). The copy keyed by the ancestor names the ancestor's own document, so it
// is a person's decision that the ancestor's gates can answer (dispatch://INFRA-3136/spec R2): it
// is asked first, as tellOpened asks, of the ancestor's gates under the steps the deployment gates
// (NoticeSuperseded), and one the person's approval already followed, as where a seed's read or a
// late event carries the review after the person approved a later version of the ancestor's
// document, is queued for nobody and only logged. The root's copy names another issue's document
// than the root's own, which no gate of the root holds, so asked there it stands (RefSuperseded),
// and it is queued as before.
func (e *Engine) tellBasisChanges(ctx context.Context, tx pgx.Tx, root record.Issue, gate record.DesignGate, review intake.BasisReview) error {
	basis := *gate.Basis
	step := gate.Step.OrSpec()
	fresh, err := e.store.MarkProcessed(ctx, tx, "basis-changes-told",
		fmt.Sprintf("%s:%d:%s:%s:%d:%s", root.Key, root.Generation, step, basis.ArtifactID, basis.Version, reviewPlace(review.Mark)))
	if err != nil || !fresh {
		if err == nil {
			e.logOnCommit(ctx, "workflow: a changes request on the ancestor's version a step stands open on was already told", "issue", root.Key,
				"step", step, "basis", basis.ArtifactID, "basis_version", basis.Version)
		}
		return err
	}
	e.logOnCommit(ctx, "workflow: a person requested changes on the ancestor's version a step stands open on; the step stays open", "issue", root.Key,
		"step", step, "ancestor", basis.Issue, "basis", basis.ArtifactID, "basis_version", basis.Version, "review_seq", review.Mark.Seq)
	told := BasisChangesNotice(root.Key, gate, review)
	notice, err := record.NoticeOf(told)
	if err != nil {
		return err
	}
	if err := e.enqueue(ctx, tx, root.Key, notice); err != nil {
		return err
	}
	live, err := e.ancestorInLiveTree(ctx, tx, basis.Issue)
	if err != nil || !live {
		if err == nil {
			e.logOnCommit(ctx, "workflow: the daemon records the ancestor in no live tree, so its architect is not told the changes request", "issue", root.Key,
				"ancestor", basis.Issue)
		}
		return err
	}
	gates, err := e.store.GatesOf(ctx, tx, basis.Issue)
	if err != nil {
		return err
	}
	if superseded := NoticeSuperseded(gates, e.cfg.Steps, basis.Issue, notice, record.DecisionDesignChangesRequested); superseded != nil {
		e.logOnCommit(ctx, "workflow: the person's approval followed the changes request on the ancestor's document, so its architect is not told it",
			"issue", root.Key, "step", step, "ancestor", basis.Issue, "basis", basis.ArtifactID, "version", basis.Version,
			"approved", superseded.By.Version)
		return nil
	}
	told.Issue, told.Serves = basis.Issue, basis.Serves
	return e.notice(ctx, tx, basis.Issue, told)
}

// BasisChangesNotice is the basis-changes-requested notice of review, a person's changes request
// on the version of the ancestor's document that gate, a step of root, stands open on, as
// tellBasisChanges queues it for the root's architect: the ancestor's document, the version, the
// person and Dispatch's mark of the review, the document reviewed, the ancestor, the root, and the
// person's reason cut to texts.OneAct (reasonWords). The ancestor's copy is this notice keyed by
// the ancestor, with the requirements the root serves. It is the builder the daemon's own samples
// of the kind are made with (internal/daemon's golden file).
func BasisChangesNotice(root string, gate record.DesignGate, review intake.BasisReview) texts.BasisChangesRequestedRecord {
	basis := *gate.Basis
	told := texts.BasisChangesRequestedRecord{NoticeHead: texts.NoticeHead{Kind: texts.BasisChangesRequested, Issue: root},
		GateDecision: gateDecision(basis.Issue, gate.Step.OrSpec(), basis.Version, review.Actor.Name(), review.Mark.At),
		Review:       texts.ReviewMark(review.Mark), Artifact: basis.ArtifactID, Ancestor: basis.Issue, RestingRoot: root}
	told.Reason, told.Words = reasonWords(review.Reason, review.Actor.Name(), review.Mark.At)
	return told
}

// readBasisOnCue queues the pending-basis seed of every step of another root that fact, the close
// of an approval request or an event of an issue, is a cue for (pendingBasisCue, readBasisLater),
// whatever tree the ancestor is in or none: the seed's read of Dispatch opens or ends the wait. A
// close reaches the steps that wait on that request as an ancestor's (Store.GatesByPendingAsk,
// since the root-only ask mirror records no ancestor's ask). A person's answer of an approval
// request is no cue: it is a review, which Dispatch writes in the answer's transaction and whose
// artifact.* event, appended after the ask's, is the cue (basisArtifact), and a question is no
// request a step waits on (an ask whose kind an older Dispatch does not say is read). An event of
// an issue that shows it leaving R1's first condition (Dispatch shows it done or retro, or it no
// longer carries the legion label) reaches the steps that wait on a request of that issue
// (Store.GatesRestingOn). Most events that reach here are of issues nothing waits on, and most
// issue events show no leave, so the steps are read only for an event that can be a cue. A row of
// a step the deployment does not gate holds nothing and takes no event (eachWaitingRoot).
//
// A person's issue event whose ancestor the daemon's copy of Dispatch now shows in retro ends those
// waits itself, in its own transaction (endPendingOnLeave), rather than leaving the end to a seed
// that reads Dispatch later: by then a status write of the daemon's own may have put the ancestor
// back.
func (e *Engine) readBasisOnCue(ctx context.Context, tx pgx.Tx, fact intake.Fact) error {
	var gates []record.DesignGate
	var err error
	switch fact := fact.(type) {
	case intake.DispatchAskClosed:
		if fact.State == "answered" || fact.Kind == record.AskQuestion {
			return nil
		}
		gates, err = e.store.GatesByPendingAsk(ctx, tx, fact.Ask)
	case intake.DispatchIssue:
		if ancestorLeft(fact.Key, record.Acceptance{}, fact.Status, fact.HandedOver).none() {
			return nil
		}
		gates, err = e.store.GatesRestingOn(ctx, tx, fact.Key)
	default:
		return nil
	}
	if err != nil {
		return err
	}
	gates = slices.DeleteFunc(gates, func(gate record.DesignGate) bool { return !pendingBasisCue(gate, fact) })
	if issue, ok := fact.(intake.DispatchIssue); ok && len(gates) != 0 {
		ended, err := e.endPendingOnLeave(ctx, tx, issue, gates)
		if err != nil || ended {
			return err
		}
	}
	return e.eachWaitingRoot(ctx, tx, gates, func(root record.Issue, gate record.DesignGate) error {
		return e.readBasisLater(ctx, tx, root, gate)
	})
}

// endPendingOnLeave ends gates, the steps that wait, closed, on a request of fact's issue, when
// fact, an event no session made, of that issue and showing it leaving R1's first condition, comes
// while the daemon's copy of Dispatch shows the issue in retro, and answers whether it ended them.
// It ends each wait with the act the seed's verdict names for that status ("Dispatch shows
// LEGION-100 retro, so LEGION-100 is accepted."), told as that verdict's end is (endedByRead). The
// daemon's own acceptance of the ancestor already ended these waits when the daemon made it
// (endPendingOn).
//
// Retro is the one accepting status that a write of the daemon's own can put back: the status
// repair, at boot or on its tick, writes the phase's status over a person's retro the record holds,
// and so does the move to awaiting_children, whose waits endsAcceptedBases ends before that write.
// A seed the outbox runs after such a write reads the ancestor back in its phase's status, finds
// what the registration's seed found, and ends nothing, and nothing cues the step again. Ending
// here takes the order of those rows out of the person's move. Done takes the issue out of the
// workflow and drops every status write queued for it (dispatchIssue), so no write of the
// daemon's own undoes it, and the seed ends its waits as it reads Dispatch: by the close of the
// request Dispatch withdraws at the done, naming who closed it, or by the done itself. A leave by
// the label alone, which no write of the daemon's own undoes either, stays with the seed too.
//
// The copy is the first handler of every fact, so in this transaction it already holds the event's
// status where the event is the newest reading of the issue; each of its values is the one its
// newest reading carried (record.DispatchIssueRow). That is the freshness check this end needs,
// since this handler runs before the engine's sequence fence (dispatchIssue): an event delivered
// late or replayed, after the issue moved on, finds the copy showing the newer status, ends
// nothing, and leaves the wait to the seed, whose verdict reads the same copy first
// (record.SeedAcceptance).
//
// It ends nothing on a session's write (intake.DispatchIssue.ActorSession), which the daemon may
// set back (sessionStatusWrite) later in this transaction. The daemon's own retro needs no rule
// here: a sign_off's write ahead of its fact is no cue at all (signOffWriteAhead), and every other
// retro the daemon writes is of an issue its record holds accepted, whose move ended these waits.
// Nor does it end them while the daemon has a set-back over retro queued
// (record.ReassertedStatuses): a session's write queues one, and so does a sign_off's route before
// it writes retro ahead of its fact (api's queueSetBack), so an event no session made, of the
// issue, in either window finds no acceptance, and the seed takes no such status as acceptance
// either: a move the daemon refuses accepts nothing. A later status change that the daemon did not
// make retires such a set-back first, in its own transaction (dispatchIssue's
// retireSupersededSetBacks), so a person's retro after a session's is not held to the set-back of
// the session's write.
//
// It ends them only on the event that moves the issue into retro, not on an edit made while retro
// stood. Every fact's own status must be the copy's retro, whether or not the fact changed the
// status. So a person's changed done, and an edit of a done issue, stay on the seed path, whose
// verdict names whoever closed the request, even where a later reading has put the copy at retro.
// For an event that Dispatch's changed list says moved the status
// (intake.DispatchIssue.StatusChanged), its sequence must also be at least the one the record last
// took from Dispatch (record.Issue.LastDispatchSeq), where the daemon records the issue. The
// sequence leaves an older or replayed change to the seed, and lets through the change a listing
// recorded at this very sequence before its event arrived. Such a change ends the waits even where
// the record holds retro from an earlier event, because a status event between the two, a write of
// the daemon's own among them, has not been applied. For every fact without that bit, the record's
// Dispatch status is the second test: where the record already holds retro as what Dispatch last
// showed (record.Issue.DispatchStatus), the retro came by an earlier event, perhaps a sign_off's
// write ahead of a fact since refused, whose write back and the set-back it retired can both come
// before this edit's event reaches the daemon; the seed reads Dispatch instead.
func (e *Engine) endPendingOnLeave(ctx context.Context, tx pgx.Tx, fact intake.DispatchIssue, gates []record.DesignGate) (bool, error) {
	if fact.ActorSession != "" {
		return false, nil
	}
	shown, _, err := record.CopyAcceptance(ctx, e.store, tx, fact.Key)
	if err != nil || shown != PhaseStatus(phase.Retro) {
		return false, err
	}
	reasserted, err := record.ReassertedStatuses(ctx, e.store, tx, fact.Key)
	if err != nil || reasserted[shown] {
		return false, err
	}
	recorded, err := e.store.Issue(ctx, tx, fact.Key)
	if err != nil {
		return false, err
	}
	if fact.Status != shown {
		return false, nil
	}
	if fact.StatusChanged {
		if recorded != nil && fact.Seq < recorded.LastDispatchSeq {
			return false, nil
		}
	} else if recorded != nil && recorded.DispatchStatus == shown {
		return false, nil
	}
	act := ancestorLeft(fact.Key, record.Acceptance{}, shown, true)
	ended := 0
	if err := e.eachWaitingRoot(ctx, tx, gates, func(root record.Issue, gate record.DesignGate) error {
		ended++
		return e.endPendingBasis(ctx, tx, root, gate, act, endedByRead)
	}); err != nil {
		return true, err
	}
	if ended > 0 {
		e.logOnCommit(ctx, "workflow: an event no session made, of an ancestor the copy of Dispatch shows in retro, ended the steps waiting on its requests at once",
			"ancestor", fact.Key, "seq", fact.Seq, "status", fact.Status, "ended", ended)
	}
	return true, nil
}

// signOffWriteAhead says whether fact is the event of the retro write a sign_off that accepts the
// issue makes, which the daemon has not recorded as an acceptance: the daemon wrote it
// (intake.DispatchIssue.DaemonActor), and the record holds the issue in the workflow and not
// accepted (record.Accepted). A sign_off its plan moves to a later step writes nothing ahead, and
// every other retro the daemon writes, an outbox row or the status repair, is of an issue the
// record holds accepted already. Such an event is no cue for the pending-basis seed
// (dispatchIssue's readBasisOnCue): the write reaches Dispatch before the sign-off's fact and is
// written back when the fact is refused. The fact the workflow takes moves the issue into retro,
// or into merging on the line of the retro beside the merge, and that move ends the waits on it
// (startMove's endPendingOn); a seed read in the window before a refused sign-off's write back
// would end them on an ancestor nobody accepted. A
// registration on the issue is refused all the same from the write on, since register_gate reads
// the retro Dispatch shows (record.BasisAcceptance).
func signOffWriteAhead(recorded *record.Issue, fact intake.DispatchIssue) bool {
	return fact.DaemonActor && fact.Status == PhaseStatus(phase.Retro) && recorded != nil && record.InWorkflow(*recorded) && !record.Accepted(*recorded)
}

// endPendingOn ends every step of another root that waits, closed, on a request of ancestor
// (PendingOn), act being what ended it (endPendingBasis). A step standing open on ancestor's
// approval stays open (R3).
func (e *Engine) endPendingOn(ctx context.Context, tx pgx.Tx, ancestor string, act basisAct) error {
	pending, err := PendingOn(ctx, e.store, tx, ancestor)
	if err != nil {
		return err
	}
	return e.eachWaitingRoot(ctx, tx, pending, func(root record.Issue, gate record.DesignGate) error {
		return e.endPendingBasis(ctx, tx, root, gate, act, endedByMove)
	})
}

// PendingOn is every step of another root, of every tree, that waits, closed, on a request of
// ancestor (Store.GatesRestingOn, with the steps that rest on it alone left out), in issue and then
// step order. The daemon's own move of the ancestor ends them (endPendingOn), the status repair
// waits on their queued seeds (correctStatuses' rule 8), and the outbox queues their seeds where a
// set-back of the ancestor finishes without writing under a person's accepting move (the daemon's
// finishUnwritten).
func PendingOn(ctx context.Context, store record.Store, tx pgx.Tx, ancestor string) ([]record.DesignGate, error) {
	gates, err := store.GatesRestingOn(ctx, tx, ancestor)
	if err != nil {
		return nil, err
	}
	var pending []record.DesignGate
	for _, gate := range gates {
		if gate.PendingOnBasis() && gate.Basis.Issue == ancestor {
			pending = append(pending, gate)
		}
	}
	return pending, nil
}

// eachWaitingRoot calls do for each of gates, steps on an ancestor's approval (waiting on its
// request, or, for basisArtifact, standing open on it), with the root it is a step of, in order,
// and stops at do's first error. A row of a step the deployment does not gate holds nothing and
// takes no event, as artifactIgnored rules for a root's own document, and a step of a root the
// daemon no longer records has no root to act on, so neither is done.
func (e *Engine) eachWaitingRoot(ctx context.Context, tx pgx.Tx, gates []record.DesignGate, do func(root record.Issue, gate record.DesignGate) error) error {
	for _, gate := range gates {
		if !e.gatesStep(gate.Step) {
			continue
		}
		root, err := e.store.Issue(ctx, tx, gate.Issue)
		if err != nil {
			return err
		}
		if root == nil {
			continue
		}
		if err := do(*root, gate); err != nil {
			return err
		}
	}
	return nil
}

// pendingBasisRead applies the pending-basis seed's read of Dispatch for a step waiting on an
// ancestor's request (intake.PendingBasisRead), the one place that opens such a wait on what
// Dispatch shows, and one of the ends of such a wait on what Dispatch shows (another: a person's
// event of the ancestor's issue while the copy of Dispatch shows it in retro, endPendingOnLeave):
// by the one verdict (judgeBasisRead), it opens the step on the person's approval the read shows
// (openPendingBasis), whose place in the ancestor's event log the open step keeps as its approval,
// so a changes request older than it passes nothing on (BasisChangesRequest); it ends the wait
// (endPendingBasis), and the end reaches the ancestor's architect even where the ancestor is a
// root whose tree lingers (queueRestingEnded); or it logs why it changes nothing. The daemon's own
// store is read for the ancestor's acceptance only where the verdict asks it, as the seed reads it
// (record.SeedAcceptance), and a status the daemon has queued a set-back of its own over accepts
// nothing, as Dispatch's read of it or as the copy's (record.ReassertedStatuses): the daemon
// refused that move, or wrote it ahead of an act's fact that may still refuse it. A read that
// changes nothing while the read's own ancestor status is such a status is left unspent
// (intake.Result.Unspent): that set-back alone may have decided it, so the same read, once the
// set-back is gone, is judged again rather than taken for a duplicate. Every other read that
// changes nothing is spent, so the same read again is a duplicate, and so is every read that
// opens or ends the wait. The fact names the registration it reads for, at the precision the store
// keeps (record.PendingBasisSeedOf normalized it once), so it compares with the stored step's
// registration as it is. A read of a root of another generation, or of a step that no longer waits
// on that request at that version under that same registration, changes nothing: a read applied
// first opened or ended it, an act of the root's own document, an event of the ancestor's issue or
// the daemon's own move of the ancestor ended it, or a registration since replaced it.
func (e *Engine) pendingBasisRead(ctx context.Context, tx pgx.Tx, fact intake.PendingBasisRead) (intake.Result, error) {
	root, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || root == nil || root.Generation != fact.Generation {
		return intake.Result{}, err
	}
	gates, err := e.store.GatesOf(ctx, tx, root.Key)
	if err != nil {
		return intake.Result{}, err
	}
	step := fact.Step.OrSpec()
	gate, ok := gates[step]
	if !ok || !e.gatesStep(step) || !gate.PendingOnBasis() || gate.ArtifactID != fact.ArtifactID || gate.Basis.ArtifactID != fact.BasisArtifactID ||
		gate.Basis.Version != fact.BasisVersion || gate.Basis.Pending.Ask != fact.Ask ||
		!gate.Basis.RegisteredAt.Equal(fact.RegisteredAt) {
		e.logOnCommit(ctx, "workflow: the pending-basis seed read a wait that has opened or ended since, and changes nothing", "issue", root.Key,
			"step", step, "basis", fact.BasisArtifactID, "basis_version", fact.BasisVersion, "ask", fact.Ask)
		return intake.Result{}, nil
	}
	basis := *gate.Basis
	reasserted, err := record.ReassertedStatuses(ctx, e.store, tx, basis.Issue)
	if err != nil {
		return intake.Result{}, err
	}
	read := fact.Read
	suppressed := reasserted[read.Ancestor.Status]
	if suppressed {
		read.Ancestor.Status = ""
	}
	verdict, err := judgeBasisRead(gate, read, func() (record.Acceptance, error) {
		return record.SeedAccepted(ctx, e.store, tx, basis.Issue, reasserted)
	})
	if err != nil {
		return intake.Result{}, err
	}
	switch verdict.kind {
	case basisOpens:
		_, err = e.openPendingBasis(ctx, tx, *root, gate, verdict.approval, verdict.approver)
	case basisEnds:
		err = e.endPendingBasis(ctx, tx, *root, gate, verdict.act, endedByRead)
	default:
		e.logOnCommit(ctx, "workflow: "+verdict.text, "issue", root.Key, "step", step, "basis", basis.ArtifactID, "basis_version", basis.Version,
			"ask", basis.Pending.Ask, "state", fact.Read.Approval.State, "latest_version", fact.Read.Approval.LatestVersion,
			"ancestor_status", fact.Read.Ancestor.Status, "set_back", suppressed)
		return intake.Result{Unspent: suppressed}, nil
	}
	return intake.Result{}, err
}

// basisChangesRead applies the gate seed's read of a person's changes request on the ancestor's
// version a step stands open on (intake.BasisChangesRead): it is passed on as its live event
// would pass it on (tellBasisChanges, once per review), and only for a root of that generation
// whose step still stands open on that same basis and whose approval Dispatch recorded before the
// changes request.
func (e *Engine) basisChangesRead(ctx context.Context, tx pgx.Tx, fact intake.BasisChangesRead) (intake.Result, error) {
	root, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || root == nil || root.Generation != fact.Generation {
		return intake.Result{}, err
	}
	gates, err := e.store.GatesOf(ctx, tx, root.Key)
	if err != nil {
		return intake.Result{}, err
	}
	step := fact.Step.OrSpec()
	gate, ok := gates[step]
	if !ok || !e.gatesStep(step) || gate.Basis == nil || gate.Basis.ArtifactID != fact.BasisArtifactID ||
		!BasisChangesRequest(gate, true, fact.BasisVersion, fact.Changes.Actor, fact.Changes.Mark) {
		e.logOnCommit(ctx, "workflow: the gate seed read a changes request on an ancestor's version no open step of this root rests on", "issue", root.Key,
			"step", step, "basis", fact.BasisArtifactID, "basis_version", fact.BasisVersion)
		return intake.Result{}, nil
	}
	return intake.Result{}, e.tellBasisChanges(ctx, tx, *root, gate, fact.Changes)
}
