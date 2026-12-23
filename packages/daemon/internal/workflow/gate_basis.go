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
)

const basisOpenedLine = "Design gate opened on an ancestor's approval."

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

func standsOn(gate record.DesignGate, basis record.GateBasis) bool {
	switch {
	case !sameBasis(gate.Basis, &basis):
		return false
	case basis.Pending == nil:
		return gate.OnBasis()
	}
	return gate.PendingOnBasis() && gate.Basis.Pending.Ask == basis.Pending.Ask
}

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

func ancestorLeft(ancestor, why, status string, labelled bool) string {
	switch {
	case why != "":
		return fmt.Sprintf("%s, so %s is accepted.", why, ancestor)
	case record.AcceptedStatus(status):
		return fmt.Sprintf("Dispatch shows %s %s, so %s is accepted.", ancestor, status, ancestor)
	case !labelled:
		return fmt.Sprintf("%s no longer carries the %s label.", ancestor, dispatch.LegionLabel)
	}
	return ""
}

func movedAccepted(key string, to phase.Phase) string {
	return ancestorLeft(key, fmt.Sprintf("The daemon moved %s into %s", key, to), "", true)
}

func (e *Engine) recordViewOf(ctx context.Context, tx pgx.Tx, root *record.Issue, step record.DesignStep, viewOf string) error {
	if step != record.DesignStepSpec || root.ViewOf == viewOf {
		return nil
	}
	root.ViewOf = viewOf
	return e.WriteIssue(ctx, tx, *root)
}

func sameBasis(a, b *record.GateBasis) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Issue == b.Issue && a.ArtifactID == b.ArtifactID && a.Version == b.Version
}

const ancestorOpenedStep = "An ancestor's approval opened the %s step of %s."

func (e *Engine) tellOpened(ctx context.Context, tx pgx.Tx, root string, gate record.DesignGate, reviewer string) error {
	step := gate.Step.OrSpec()
	notice := record.Notice{Kind: "design-approved", Version: approvedNamed(gate, gate.LatestVersion), Actor: reviewer, Ref: stepRef(root, step),
		Review: gate.ApprovedMark, Artifact: gate.ArtifactID}
	if gate.OnBasis() {
		basis := gate.Basis
		notice = record.Notice{Kind: "design-approved", Version: basis.Version, Actor: basis.Approver, Ref: stepRef(basis.Issue, step),
			Reason: fmt.Sprintf(ancestorOpenedStep+" A person's approval of the %s of %s stands for its version %d. "+
				"%s registered version %d of its own %s on that approval. No person approved that version.",
				step, root, step.Document(), basis.Issue, basis.Version, root, gate.LatestVersion, step.Document())}
	}
	gates := map[record.DesignStep]record.DesignGate{step: gate}
	if superseded := NoticeSuperseded(gates, e.cfg.Steps, root, notice, record.DecisionDesignApproved); superseded != nil {
		e.logOnCommit(ctx, "workflow: an opening whose approval is no longer the person's word is not told", "issue", root,
			"step", step, "version", notice.Version)
		return nil
	}
	return e.notice(ctx, tx, root, e.designApproved(notice))
}

func (e *Engine) tellRegisteredBasis(ctx context.Context, tx pgx.Tx, root record.Issue, before *record.DesignGate, gate record.DesignGate, stood bool) error {
	step := gate.Step.OrSpec()
	if before != nil && before.PendingOnBasis() && (gate.Basis == nil || gate.Basis.Issue != before.Basis.Issue) {
		ended := *before.Basis
		if record.Stopped(root) {
			e.logEndedUntold(ctx, root.Key, step, ended)
		} else {
			what := fmt.Sprintf("%s registered its %s step again with no basis on %s. The step no longer waits on approval request %s of version %d of the %s of %s.",
				root.Key, step, ended.Issue, ended.Pending.Ask, ended.Version, step.Document(), ended.Issue)
			if err := e.queueRestingRoot(ctx, tx, root, step, ended, restingEnded(ended.Pending.Ask), what); err != nil {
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
		what := fmt.Sprintf("%s registered its %s step on version %d of %s. The step stays closed until a person answers approval request %s of that version. %s rests on %s while the step waits.",
			root.Key, step, basis.Version, documentOf(basis.Issue, step), basis.Pending.Ask, root.Key, basis.Issue)
		return e.queueRestingRoot(ctx, tx, root, step, basis, restingPending(basis.Pending.Ask), what)
	case gate.OnBasis():
		basis := *gate.Basis
		if !stood {
			if err := e.enqueue(ctx, tx, root.Key, record.MessagePost{Body: basisOpenedMessage(root.Key, gate)}); err != nil {
				return err
			}
		}
		e.logOnCommit(ctx, "workflow: a design gate step opened on an ancestor's approval", "issue", root.Key, "step", step,
			"version", gate.LatestVersion, "ancestor", basis.Issue, "basis", basis.ArtifactID, "basis_version", basis.Version, "recorded_before", stood)
		what := fmt.Sprintf(ancestorOpenedStep+" A person's approval of %s stands for its version %d. %s rests on this approval.",
			step, root.Key, documentOf(basis.Issue, step), basis.Version, root.Key)
		return e.queueRestingRoot(ctx, tx, root, step, basis, restingOpened, what)
	}
	return nil
}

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

type restingRootEvent string

const restingOpened restingRootEvent = "opened"

func restingPending(ask string) restingRootEvent { return "pending:" + restingRootEvent(ask) }

func restingEnded(ask string) restingRootEvent { return "ended:" + restingRootEvent(ask) }

const (
	restingClosed restingRootEvent = "closed"
	restingLeft   restingRootEvent = "left"
)

func (e *Engine) queueRestingRoot(ctx context.Context, tx pgx.Tx, root record.Issue, step record.DesignStep, basis record.GateBasis, event restingRootEvent, what string) error {
	live, err := e.ancestorInLiveTree(ctx, tx, basis.Issue)
	if err != nil {
		return err
	}
	if !live {
		e.logOnCommit(ctx, "workflow: the daemon records the ancestor in no live tree, so no resting-root notice is queued", "issue", root.Key,
			"ancestor", basis.Issue, "event", string(event))
		return nil
	}
	return e.tellRestingRoot(ctx, tx, root, step, basis, event, what)
}

func (e *Engine) queueRestingEnded(ctx context.Context, tx pgx.Tx, root record.Issue, step record.DesignStep, basis record.GateBasis, what string) error {
	event := restingEnded(basis.Pending.Ask)
	if e.ofAnotherProject(basis.Issue) {
		return e.queueRestingRoot(ctx, tx, root, step, basis, event, what)
	}
	lingers, err := record.TreeLingers(ctx, e.store, tx, basis.Issue)
	if err != nil {
		return err
	}
	if !lingers {
		return e.queueRestingRoot(ctx, tx, root, step, basis, event, what)
	}
	e.logOnCommit(ctx, "workflow: the ancestor is the root of a tree that lingers after its close, and its architect is told the end of the wait on its request as the outbox delivers any notice keyed by it",
		"issue", root.Key, "ancestor", basis.Issue, "event", string(event))
	return e.tellRestingRoot(ctx, tx, root, step, basis, event, what)
}

func (e *Engine) tellRestingRoot(ctx context.Context, tx pgx.Tx, root record.Issue, step record.DesignStep, basis record.GateBasis, event restingRootEvent, what string) error {
	fresh, err := e.store.MarkProcessed(ctx, tx, "resting-root-told", fmt.Sprintf("%s:%d:%s:%s", root.Key, root.Generation, basis.Issue, event))
	if err != nil || !fresh {
		if err == nil {
			e.logOnCommit(ctx, "workflow: the ancestor's architect was already told this of a resting root", "issue", root.Key,
				"ancestor", basis.Issue, "event", string(event))
		}
		return err
	}
	return e.notice(ctx, tx, basis.Issue, record.Notice{Kind: "resting-root", Role: claim.RoleArchitect, Version: basis.Version,
		Ref: stepRef(basis.Issue, step), Reason: what + " " + servesSentence(root.Key, basis.Issue, basis.Serves)})
}

func servesSentence(root, ancestor string, serves []string) string {
	if len(serves) == 0 {
		return fmt.Sprintf("The daemon records no requirement of %s that the checks of %s serve.", ancestor, root)
	}
	return servesOpening(root, ancestor) + ": " + strings.Join(serves, ", ") + "."
}

func servesOpening(root, ancestor string) string {
	return fmt.Sprintf("The checks of %s serve these requirements of %s", root, ancestor)
}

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

func (e *Engine) ofAnotherProject(key string) bool {
	return e.cfg.Project != "" && !claim.KeyOfProject(e.cfg.Project, key)
}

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

func (e *Engine) tellRestingLeft(ctx context.Context, tx pgx.Tx, root record.Issue, gates map[record.DesignStep]record.DesignGate, status string) error {
	type rest struct {
		steps []record.DesignStep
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
		event, what := restingLeft, fmt.Sprintf("%s left the workflow: its status is %s.", root.Key, status)
		if status == "done" {
			event, what = restingClosed, fmt.Sprintf("%s is done.", root.Key)
		}
		verb := "rests"
		if len(at.steps) > 1 {
			verb = "rest"
		}
		what += fmt.Sprintf(" Its %s %s on the approval of %s. The sign-off and the close of %s, and its retro where its task has no acceptance step, no longer wait for %s.",
			stepsPhrase(at.steps), verb, ancestor, ancestor, root.Key)
		if err := e.queueRestingRoot(ctx, tx, root, at.step, at.basis, event, what); err != nil {
			return err
		}
	}
	return nil
}

func restingRootsTask(ctx context.Context, tx pgx.Tx, store record.Store, ancestor string) (string, error) {
	roots, err := record.RestingRoots(ctx, tx, store, ancestor)
	if err != nil || len(roots) == 0 {
		return "", err
	}
	return fmt.Sprintf("These roots rest on the approval of %s and are still in the workflow: %s. "+
		"The daemon refuses the sign-off and the close of %s, and holds its retro where its task has no acceptance step, while any of them is in the workflow (%s). "+
		"Each root's own architect, or a person, moves it.", ancestor, restingNames(roots), ancestor, signOffRestingRoot), nil
}

func restingClause(ancestor string, roots []record.RestingRoot) string {
	return fmt.Sprintf("; resting on the approval of %s and still in the workflow: %s (the daemon refuses the sign-off and the close of %s, and holds its retro where its task has no acceptance step, while any of them is; each root's own architect, or a person, moves it)",
		ancestor, restingNames(roots), ancestor)
}

func restingNames(roots []record.RestingRoot) string {
	names := make([]string, len(roots))
	for i, root := range roots {
		names[i] = fmt.Sprintf("%s (its %s, in %s)", root.Key, stepsPhrase(root.Steps), root.Phase)
	}
	return strings.Join(names, ", ")
}

func stepsPhrase(steps []record.DesignStep) string {
	names := record.StepNames(steps)
	if len(names) == 1 {
		return names[0] + " step"
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1] + " steps"
}

const basisEndedAnswer = "the wait on an ancestor's approval ended: "

func basisEndedWait(waiting record.Awaiting) bool {
	return waiting.AnsweredBy == record.AnsweredByChanges && strings.HasPrefix(waiting.AnsweredDetail, basisEndedAnswer)
}

func reviewPlace(mark record.EventMark) string {
	switch {
	case !mark.At.IsZero():
		return fmt.Sprint(mark.At.UnixNano())
	case mark.Seq > 0:
		return fmt.Sprintf("s%d", mark.Seq)
	}
	return "none"
}

func documentOf(issue string, step record.DesignStep) string {
	return fmt.Sprintf("the %s of %s (%s)", step.Document(), issue, stepRef(issue, step))
}

func waitEnded(root string, step record.DesignStep, basis record.GateBasis) string {
	return fmt.Sprintf("The %s step of %s no longer waits on approval request %s of version %d of %s.",
		step, root, basis.Pending.Ask, basis.Version, documentOf(basis.Issue, step))
}

func stepClosed(root string, step record.DesignStep) string {
	return fmt.Sprintf("The step stays closed, registered on %s with no basis.", documentOf(root, step))
}

func changesAct(actor dispatch.Actor, version int, document, reason string) string {
	if reason == "" {
		return fmt.Sprintf("%s requested changes on version %d of %s.", cmp.Or(actor.Name(), "A person"), version, document)
	}
	return fmt.Sprintf("%s requested changes on version %d of %s: %q.", cmp.Or(actor.Name(), "A person"), version, document, reason)
}

func newerVersionAct(newer int, document string, asked int) string {
	return fmt.Sprintf("Version %d of %s is newer than version %d, which the request asks a person to approve.", newer, document, asked)
}

func ownDocumentEnded(root string, gate, updated record.DesignGate, fact intake.DispatchArtifact) string {
	step := gate.Step.OrSpec()
	own := documentOf(root, step)
	ended := waitEnded(root, step, *gate.Basis)
	switch {
	case fact.Kind == intake.DispatchArtifactApproved:
		return fmt.Sprintf("%s approved version %d of %s, the root's own document. That approval opened the %s step of %s and ended its wait on the ancestor's request. %s",
			cmp.Or(fact.Actor.Name(), "A person"), fact.Version, own, step, root, ended)
	case fact.Kind == intake.DispatchArtifactChangesRequested:
		return changesAct(fact.Actor, fact.Version, own+", the root's own document", fact.Reason) + " " + ended + " " + stepClosed(root, step)
	case record.GateOpen(updated):
		approved := "the approval of " + own
		if approval := updated.ApprovedByPerson(); approval != nil {
			approved = fmt.Sprintf("the approval of version %d of %s", approval.Version, own)
		}
		return fmt.Sprintf("Dispatch reports %s, the root's own document, current for version %d. That approval opened the %s step of %s and ended its wait on the ancestor's request. %s",
			approved, updated.LatestVersion, step, root, ended)
	}
	return fmt.Sprintf("Version %d of %s, the root's own document, is newer than version %d, which the step was registered at. %s %s",
		updated.LatestVersion, own, record.RegisteredRootVersion(gate), ended, stepClosed(root, step))
}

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

func (e *Engine) endOpenBasis(ctx context.Context, tx pgx.Tx, root record.Issue, gate record.DesignGate, fact intake.DispatchArtifact) error {
	step := gate.Step.OrSpec()
	basis := *gate.Basis
	closed := record.CloseBasis(gate)
	if err := e.putGatePublished(ctx, tx, root.Key, closed, closed.LatestVersion); err != nil {
		return err
	}
	verdict := fmt.Sprintf("Dispatch reports that the approval of %s that stood for its version %d does not stand for its latest version %d.",
		documentOf(basis.Issue, step), basis.Version, fact.Latest)
	if fact.Kind == intake.DispatchArtifactDigest {
		verdict = fmt.Sprintf("Dispatch's verdict on version %d of %s is that the approval that stood for its version %d no longer stands.",
			fact.Version, documentOf(basis.Issue, step), basis.Version)
	}
	what := fmt.Sprintf("%s The %s step of %s stood open on that approval, so it no longer does. %s", verdict, step, root.Key, stepClosed(root.Key, step))
	e.logOnCommit(ctx, "workflow: Dispatch's verdict that the ancestor's approval no longer stands closed a step open on it", "issue", root.Key,
		"step", step, "ancestor", basis.Issue, "basis", basis.ArtifactID, "basis_version", basis.Version, "event", fact.Kind, "version", fact.Version)
	if record.Stopped(root) {
		e.logOnCommit(ctx, "workflow: a step's basis ended with its root out of the workflow, and nobody is told", "issue", root.Key, "step", step,
			"ancestor", basis.Issue, "basis", basis.ArtifactID, "basis_version", basis.Version)
		return nil
	}
	return e.notice(ctx, tx, root.Key, record.Notice{Kind: "basis-ended", Role: claim.RoleArchitect, Version: basis.Version,
		Ref: stepRef(basis.Issue, step), Reason: what})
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

type basisVerdictKind int

const (
	basisUnchanged basisVerdictKind = iota
	basisOpens
	basisEnds
)

type basisVerdict struct {
	kind     basisVerdictKind
	text     string
	actor    string
	approval record.EventMark
	approver string
}

func judgeBasisRead(gate record.DesignGate, read intake.BasisRead, accepted func() (string, error)) (basisVerdict, error) {
	basis := *gate.Basis
	document := documentOf(basis.Issue, gate.Step.OrSpec())
	approval := read.Approval
	if approval.OwesDigest() {
		return basisVerdict{text: "Dispatch owes the digest of the ancestor's latest version, so its read neither opens nor ends the step waiting on it"}, nil
	}
	left := func() (string, error) {
		why, err := accepted()
		return ancestorLeft(basis.Issue, why, read.Ancestor.Status, read.Ancestor.HandedOver), err
	}
	ends := func(act, actor string) basisVerdict { return basisVerdict{kind: basisEnds, text: act, actor: actor} }
	approved := approvesVersion(approval, basis.Version)
	approvedByPerson := approved && approval.ByPerson()
	carried, _ := dispatch.CarryOpens(approval, read.Reviews, basis.Version)
	changes, _ := approval.ChangesRequestedLatest()
	switch {
	case approval.LatestVersion > basis.Version && !approvedByPerson && !carried:
		return ends(newerVersionAct(approval.LatestVersion, document, basis.Version), ""), nil
	case changes == basis.Version:
		reason := ""
		if approval.Reason != nil {
			reason = *approval.Reason
		}
		return ends(changesAct(approval.By, basis.Version, document, reason), approval.By.Name()), nil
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
		if act != "" {
			sentence = act + " " + sentence
		}
		return ends(sentence, closer), nil
	case act != "":
		return ends(act, ""), nil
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

func approvesVersion(approval dispatch.Approval, version int) bool {
	return approval.Stands() && approval.Version != nil && *approval.Version == version
}

func (e *Engine) readBasisLater(ctx context.Context, tx pgx.Tx, root record.Issue, gate record.DesignGate) error {
	basis := *gate.Basis
	e.logOnCommit(ctx, "workflow: an event is a cue for a step waiting on an ancestor's request, so the step's pending-basis seed reads Dispatch",
		"issue", root.Key, "step", gate.Step.OrSpec(), "basis", basis.ArtifactID, "basis_version", basis.Version, "ask", basis.Pending.Ask)
	return e.enqueue(ctx, tx, root.Key, record.PendingBasisSeedOf(gate, root.Generation))
}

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

type pendingEnd int

const (
	endedByRead pendingEnd = iota
	endedByMove
	endedByOwnDocument
)

func (e *Engine) endPendingBasis(ctx context.Context, tx pgx.Tx, root record.Issue, gate record.DesignGate, act, actor string, by pendingEnd) error {
	step := gate.Step.OrSpec()
	basis := *gate.Basis
	ended := record.EndPendingBasis(gate)
	if err := e.putGatePublished(ctx, tx, root.Key, ended, ended.LatestVersion); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a step's wait on an ancestor's approval request ended", "issue", root.Key, "step", step,
		"ancestor", basis.Issue, "basis", basis.ArtifactID, "basis_version", basis.Version, "ask", basis.Pending.Ask, "act", act)
	return e.tellPendingEnded(ctx, tx, root.Key, step, basis, act+" "+waitEnded(root.Key, step, basis)+" "+stepClosed(root.Key, step), actor, by)
}

func (e *Engine) endPendingUntold(ctx context.Context, tx pgx.Tx, root record.Issue, gate record.DesignGate) (record.DesignGate, error) {
	ended := record.EndPendingBasis(gate)
	if err := e.putGateTold(ctx, tx, ended, ended.LatestVersion); err != nil {
		return ended, err
	}
	e.logEndedUntold(ctx, root.Key, gate.Step.OrSpec(), *gate.Basis)
	return ended, nil
}

func (e *Engine) logEndedUntold(ctx context.Context, key string, step record.DesignStep, basis record.GateBasis) {
	e.logOnCommit(ctx, "workflow: a step's wait on an ancestor's approval request ended with its root out of the workflow, and nobody is told", "issue", key,
		"step", step, "ancestor", basis.Issue, "basis", basis.ArtifactID, "basis_version", basis.Version, "ask", basis.Pending.Ask)
}

func (e *Engine) tellPendingEnded(ctx context.Context, tx pgx.Tx, key string, step record.DesignStep, basis record.GateBasis, what, actor string, by pendingEnd) error {
	root, err := e.store.Issue(ctx, tx, key)
	if err != nil || root == nil {
		return err
	}
	if record.Stopped(*root) {
		e.logEndedUntold(ctx, key, step, basis)
		return nil
	}
	e.restEnded(ctx, basis.Issue)
	if by == endedByRead {
		err = e.queueRestingEnded(ctx, tx, *root, step, basis, what)
	} else {
		err = e.queueRestingRoot(ctx, tx, *root, step, basis, restingEnded(basis.Pending.Ask), what)
	}
	if err != nil {
		return err
	}
	switch {
	case root.AwaitingPerson() && root.Awaiting.AnsweredAt == nil:
		e.logOnCommit(ctx, "workflow: the end of a step's wait on an ancestor's request answers the root's wait on a person", "issue", key,
			"step", step, "ask", basis.Pending.Ask)
		return e.answerWait(ctx, tx, *root, waitAnswer{by: record.AnsweredByChanges, detail: basisEndedAnswer + what})
	case root.AwaitingPerson() && by == endedByOwnDocument:
		e.logOnCommit(ctx, "workflow: a root waiting on a person is told by its resume of the act on its own document that ended its step's wait", "issue", key,
			"step", step, "ask", basis.Pending.Ask)
		root.Awaiting.AnsweredDetail += basisEndedAfter + what
		return e.WriteIssue(ctx, tx, *root)
	}
	return e.notice(ctx, tx, key, record.Notice{Kind: "basis-ended", Role: claim.RoleArchitect, Version: basis.Version, Actor: actor,
		Ref: stepRef(basis.Issue, step), Reason: what})
}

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
	asked := fmt.Sprintf("%s requested changes on version %d of %s, after the approval that the %s step of %s stands open on.",
		cmp.Or(review.Actor.Name(), "A person"), basis.Version, documentOf(basis.Issue, step), step, root.Key)
	reason := "The daemon's read of Dispatch gave no reason; read the review on the document."
	if review.Reason != "" {
		reason = fmt.Sprintf("The person's reason: %q", review.Reason)
	}
	e.logOnCommit(ctx, "workflow: a person requested changes on the ancestor's version a step stands open on; the step stays open", "issue", root.Key,
		"step", step, "ancestor", basis.Issue, "basis", basis.ArtifactID, "basis_version", basis.Version, "review_seq", review.Mark.Seq)
	told := record.Notice{Kind: "basis-changes-requested", Role: claim.RoleArchitect, Version: basis.Version, Actor: review.Actor.Name(),
		Ref: stepRef(basis.Issue, step), Review: review.Mark, Artifact: basis.ArtifactID, Reason: asked + " The step stays open. " + reason}
	if err := e.notice(ctx, tx, root.Key, told); err != nil {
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
	if superseded := NoticeSuperseded(gates, e.cfg.Steps, basis.Issue, told, record.DecisionDesignChangesRequested); superseded != nil {
		e.logOnCommit(ctx, "workflow: the person's approval followed the changes request on the ancestor's document, so its architect is not told it",
			"issue", root.Key, "step", step, "ancestor", basis.Issue, "basis", basis.ArtifactID, "version", basis.Version,
			"approved", superseded.By.Version)
		return nil
	}
	told.Reason = asked + " The step of " + root.Key + " stays open. " + reason + " " + servesSentence(root.Key, basis.Issue, basis.Serves)
	return e.notice(ctx, tx, basis.Issue, told)
}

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
		if ancestorLeft(fact.Key, "", fact.Status, fact.HandedOver) == "" {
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
	act := ancestorLeft(fact.Key, "", shown, true)
	ended := 0
	if err := e.eachWaitingRoot(ctx, tx, gates, func(root record.Issue, gate record.DesignGate) error {
		ended++
		return e.endPendingBasis(ctx, tx, root, gate, act, "", endedByRead)
	}); err != nil {
		return true, err
	}
	if ended > 0 {
		e.logOnCommit(ctx, "workflow: an event no session made, of an ancestor the copy of Dispatch shows in retro, ended the steps waiting on its requests at once",
			"ancestor", fact.Key, "seq", fact.Seq, "status", fact.Status, "ended", ended)
	}
	return true, nil
}

func signOffWriteAhead(recorded *record.Issue, fact intake.DispatchIssue) bool {
	return fact.DaemonActor && fact.Status == PhaseStatus(phase.Retro) && recorded != nil && record.InWorkflow(*recorded) && !record.Accepted(*recorded)
}

func (e *Engine) endPendingOn(ctx context.Context, tx pgx.Tx, ancestor, act string) error {
	pending, err := PendingOn(ctx, e.store, tx, ancestor)
	if err != nil {
		return err
	}
	return e.eachWaitingRoot(ctx, tx, pending, func(root record.Issue, gate record.DesignGate) error {
		return e.endPendingBasis(ctx, tx, root, gate, act, "", endedByMove)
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

func (e *Engine) pendingBasisRead(ctx context.Context, tx pgx.Tx, fact intake.PendingBasisRead) (intake.Result, error) {
	seed := record.PendingBasisSeed{Step: fact.Step, ArtifactID: fact.ArtifactID, BasisArtifactID: fact.BasisArtifactID, BasisVersion: fact.BasisVersion,
		Ask: fact.Ask, Generation: fact.Generation, RegisteredAt: fact.RegisteredAt}
	root, gate, waits, err := seedWait(ctx, e.store, tx, fact.Issue, seed)
	if err != nil || root == nil {
		return intake.Result{}, err
	}
	step := fact.Step.OrSpec()
	if !waits || !e.gatesStep(step) {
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
	verdict, err := judgeBasisRead(gate, read, func() (string, error) {
		return record.SeedAcceptance(ctx, e.store, tx, basis.Issue, reasserted)
	})
	if err != nil {
		return intake.Result{}, err
	}
	switch verdict.kind {
	case basisOpens:
		_, err = e.openPendingBasis(ctx, tx, *root, gate, verdict.approval, verdict.approver)
	case basisEnds:
		err = e.endPendingBasis(ctx, tx, *root, gate, verdict.text, verdict.actor, endedByRead)
	default:
		e.logOnCommit(ctx, "workflow: "+verdict.text, "issue", root.Key, "step", step, "basis", basis.ArtifactID, "basis_version", basis.Version,
			"ask", basis.Pending.Ask, "state", fact.Read.Approval.State, "latest_version", fact.Read.Approval.LatestVersion,
			"ancestor_status", fact.Read.Ancestor.Status, "set_back", suppressed)
		return intake.Result{Unspent: suppressed}, nil
	}
	return intake.Result{}, err
}

// PendingBasisSeedWaits says whether seed, a pending-basis seed of the root key, reads a wait its
// fact could still open or end: the fence pendingBasisRead applies before it judges, short of the
// deployment's gated steps, which the outbox does not hold. Where it answers false the read would
// change nothing, so the leave drops such a seed that waits to run (dropUnreadRows) and the
// outbox finishes one without reading Dispatch: while Dispatch fails, such a read would retry for
// ever, since no event waits on it.
func PendingBasisSeedWaits(ctx context.Context, store record.Store, tx pgx.Tx, key string, seed record.PendingBasisSeed) (bool, error) {
	_, _, waits, err := seedWait(ctx, store, tx, key, seed)
	return waits, err
}

func seedWait(ctx context.Context, store record.Store, tx pgx.Tx, key string, seed record.PendingBasisSeed) (*record.Issue, record.DesignGate, bool, error) {
	root, err := store.Issue(ctx, tx, key)
	if err != nil || root == nil || root.Generation != seed.Generation {
		return nil, record.DesignGate{}, false, err
	}
	gates, err := store.GatesOf(ctx, tx, root.Key)
	if err != nil {
		return nil, record.DesignGate{}, false, err
	}
	gate, ok := gates[seed.Step.OrSpec()]
	return root, gate, ok && gate.WaitsOnSeed(seed), nil
}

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
