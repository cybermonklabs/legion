package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) gatesStep(step record.DesignStep) bool {
	return record.TakesStep(e.cfg.Steps, step)
}

func gateOfDocument(gates map[record.DesignStep]record.DesignGate, document string) *record.DesignGate {
	for _, gate := range gates {
		if gate.ArtifactID == document {
			return &gate
		}
	}
	return nil
}

func (e *Engine) gateRegistered(ctx context.Context, tx pgx.Tx, fact intake.GateRegistered) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	if fact.Basis != nil && record.Stopped(*issue) {
		e.logOnCommit(ctx, "workflow: a registration on a basis of a root out of the workflow takes no basis", "issue", issue.Key,
			"step", fact.Step.OrSpec(), "ancestor", fact.Basis.Issue, "basis", fact.Basis.ArtifactID, "basis_version", fact.Basis.Version,
			"pending", fact.Basis.Pending != nil, "phase", issue.Phase, "status", issue.Status, "lingers", issue.Lingers())
		fact.Basis = nil
	}
	if refusal, err := e.acceptedBasis(ctx, tx, fact); err != nil || refusal.Refusal != nil {
		return refusal, err
	}
	request, err := e.mirrorRegisteredRequest(ctx, tx, *issue, fact)
	if err != nil {
		return intake.Result{}, err
	}
	gates, err := e.store.GatesOf(ctx, tx, fact.Issue)
	if err != nil {
		return intake.Result{}, err
	}
	step := fact.Step.OrSpec()
	held, registered := gates[step]
	var stored *record.DesignGate
	if registered && held.ArtifactID == fact.ArtifactID {
		stored = &held
	}
	ungated := !e.gatesStep(step)
	sameDocument := stored != nil
	if err := e.recordViewOf(ctx, tx, issue, step, fact.ViewOf); err != nil {
		return intake.Result{}, err
	}
	version := max(fact.Version, fact.DispatchVersion)
	if !ungated && sameDocument && stored.LatestVersion > version {
		e.logOnCommit(ctx, "workflow: a registration whose read predates the gate's newest version changes nothing", "issue", issue.Key,
			"artifact", fact.ArtifactID, "version", version, "gate_version", stored.LatestVersion)
		return intake.Result{}, e.enqueue(ctx, tx, fact.Issue, record.GateSeed{ArtifactID: fact.ArtifactID, Step: step, Version: stored.LatestVersion, Generation: issue.ArchitectGeneration()})
	}
	if !ungated && sameDocument && classify.ReviewAfter(*stored, version, fact.Since) {
		e.logOnCommit(ctx, "workflow: a registration read Dispatch before the review the gate already holds", "issue", issue.Key,
			"artifact", fact.ArtifactID, "version", version, "open", classify.DesignGateOpen(*stored), "since_seq", fact.Since.Seq)
		return intake.Result{}, e.enqueue(ctx, tx, fact.Issue, record.GateSeed{ArtifactID: fact.ArtifactID, Step: step, Version: version, Generation: issue.ArchitectGeneration()})
	}
	basis := e.registeredBasis(fact, ungated, stored, version)
	gate := record.DesignGate{Issue: fact.Issue, Step: step, ArtifactID: fact.ArtifactID, LatestVersion: version,
		EverOpened: record.TreeGate{Steps: e.cfg.Steps, Rows: gates}.EverOpened()}
	var storedApproval *record.PersonApproval
	if sameDocument {
		storedApproval = stored.ApprovedByPerson()
	}
	if kept := classify.KeptOlderApproval(storedApproval, fact.OlderApproval, fact.OlderChanges, version); kept != nil {
		gate.ApprovedVersion, gate.ApprovedMark = &kept.Version, kept.Mark
	}
	mark := fact.ApprovedMark
	if sameDocument {
		if approved := stored.ApprovedByPerson(); approved != nil && approved.Version == fact.ApprovedVersion && approved.Mark.Same(mark) {
			mark = mark.Merged(approved.Mark)
		}
	}
	changesRequested := false
	var reviewer string
	switch {
	case ungated:
		gate = classify.ApplyDesignGateEvent(gate, classify.DesignGateApproved, version, record.EventMark{})
	case fact.DigestOwed != nil:
		gate = registeredVerdict(gate, stored, fact, version, mark)
		told := record.ToldStanding(gate)
		if stored != nil {
			told = record.ToldStanding(*stored)
		}
		switch {
		case basis != nil && basis.Pending != nil:
			gate = record.PendOnBasis(gate, *basis, basis.Pending.Ask)
		case basis != nil:
			gate = record.OpenOnBasis(gate, *basis)
		case fact.ApprovedVersion > 0:
			reviewer = fact.ReviewedBy.Name()
		case fact.ChangesRequestedVersion >= version:
			changesRequested = true
		}
		gate.ToldOpen = record.ToldOpenAfter(told, gate)
	case basis != nil && basis.Pending != nil:
		gate = record.PendOnBasis(gate, *basis, basis.Pending.Ask)
	case basis != nil:
		gate = record.OpenOnBasis(gate, *basis)
	case fact.ApprovedVersion >= version:
		gate = classify.ApplyDesignGateEvent(gate, classify.DesignGateApproved, fact.ApprovedVersion, mark)
		reviewer = fact.ReviewedBy.Name()
	case fact.ChangesRequestedVersion >= version:
		gate = classify.ApplyDesignGateEvent(gate, classify.DesignGateChangesRequested, fact.ChangesRequestedVersion, fact.ChangesRequestedMark)
		changesRequested = true
	}
	if !record.ToldStanding(gate) && sameDocument && stored.ToldChangesVersion != nil &&
		e.changesSuperseded(&gate, step, fact.ArtifactID, *stored.ToldChangesVersion, stored.ToldChangesMark) == nil {
		gate = classify.RecordChangesTold(gate, *stored.ToldChangesVersion, stored.ToldChangesReason, stored.ToldChangesMark)
	}
	review := intake.DispatchArtifact{Key: fact.Issue, ArtifactID: fact.ArtifactID, Kind: intake.DispatchArtifactChangesRequested,
		Version: gate.LatestVersion, Reason: fact.ChangesReason, Mark: fact.ChangesRequestedMark, Actor: fact.ReviewedBy}
	answered, err := e.answerRegisteredGate(ctx, tx, fact, gate, changesRequested)
	if err != nil {
		return intake.Result{}, err
	}
	tell := false
	if changesRequested && !unplaceable(*issue, fact.ChangesRequestedMark) {
		tell = !classify.DesignGateChangesTold(gate, gate.LatestVersion, fact.ChangesReason, fact.ChangesRequestedMark) &&
			e.changesSuperseded(gateOf(gates, step), step, fact.ArtifactID, fact.ChangesRequestedVersion, fact.ChangesRequestedMark) == nil
		gate = classify.RecordChangesTold(gate, gate.LatestVersion, fact.ChangesReason, fact.ChangesRequestedMark)
	}
	if err := e.putGateTold(ctx, tx, gate, gate.LatestVersion); err != nil {
		return intake.Result{}, err
	}
	if err := record.PublishChangedGates(ctx, e.store, tx, e.cfg.Steps, fact.Issue, gates, e.now()); err != nil {
		return intake.Result{}, err
	}
	seq := int64(0)
	if fact.ApprovedVersion > 0 {
		seq = mark.Seq
	}
	e.logOnCommit(ctx, "workflow: design gate registered", "issue", issue.Key, "artifact", fact.ArtifactID, "step", step,
		"version", version, "open", classify.DesignGateOpen(gate), "was_open", registered && classify.DesignGateOpen(held), "seq", seq,
		"changes_requested", changesRequested, "gated_steps", e.cfg.Steps)
	if err := e.enqueue(ctx, tx, fact.Issue, record.GateSeed{ArtifactID: fact.ArtifactID, Step: step, Version: version, Generation: issue.ArchitectGeneration()}); err != nil {
		return intake.Result{}, err
	}
	if err := e.declareRegistration(ctx, tx, *issue, fact, request, gate); err != nil {
		return intake.Result{}, err
	}
	alreadyOpen := sameDocument && record.ToldStanding(*stored) &&
		(stored.LatestVersion == gate.LatestVersion || gate.Verdict != nil && gate.Basis == nil)
	if err := e.tellRegisteredBasis(ctx, tx, *issue, gate, alreadyOpen && sameBasis(stored.Basis, gate.Basis)); err != nil {
		return intake.Result{}, err
	}
	switch {
	case changesRequested && !tell:
		e.logOnCommit(ctx, "workflow: the registration read a changes request the architect hears of otherwise", "issue", issue.Key,
			"version", gate.LatestVersion, "answered", answered)
		return intake.Result{}, nil
	case changesRequested:
		return intake.Result{}, e.tellChangesOnce(ctx, tx, step, review, true)
	case !record.ToldStanding(gate) && fact.RequestWaitsOnAgent:
		e.logOnCommit(ctx, "workflow: a registration whose approval request waits on the agent hands nothing to the person", "issue", issue.Key,
			"version", gate.LatestVersion)
		return intake.Result{}, nil
	case !record.ToldStanding(gate):
		return intake.Result{}, nil
	}
	switch {
	case issue.AwaitingPerson():
		e.logOnCommit(ctx, "workflow: a root waiting on a person is told its open gate by its resume", "issue", issue.Key, "version", gate.LatestVersion)
		return intake.Result{}, e.store.KeepIssue(ctx, tx, *issue)
	case !alreadyOpen:
		if err := e.tellOpened(ctx, tx, fact.Issue, gate, reviewer); err != nil {
			return intake.Result{}, err
		}
	default:
		e.logOnCommit(ctx, "workflow: a registration of a gate already open at its version tells the architect nothing", "issue", issue.Key, "version", gate.LatestVersion)
	}
	return intake.Result{}, nil
}

func (e *Engine) changesSuperseded(gate *record.DesignGate, step record.DesignStep, artifact string, version int, mark record.EventMark) *Supersession {
	return SupersedingApproval(gate, e.gatesStep(step), Decision{Kind: record.DecisionDesignChangesRequested, Step: step,
		Artifact: artifact, Version: version, Mark: mark})
}

func registeredVerdict(built record.DesignGate, stored *record.DesignGate, fact intake.GateRegistered, version int, mark record.EventMark) record.DesignGate {
	gate := built
	if stored != nil {
		gate.LatestVersion, gate.Verdict, gate.ToldOpen = stored.LatestVersion, stored.Verdict, stored.ToldOpen
		gate.ApprovedVersion, gate.ApprovedMark = nil, record.EventMark{}
		if approval := stored.ApprovedByPerson(); approval != nil {
			gate.ApprovedVersion, gate.ApprovedMark = &approval.Version, approval.Mark
		}
		gate.ToldChangesVersion, gate.ToldChangesReason, gate.ToldChangesMark = stored.ToldChangesVersion, stored.ToldChangesReason, stored.ToldChangesMark
	}
	read := classify.GateFact{Kind: classify.DesignGateVersion, Version: version, Read: true, Latest: version, DigestOwed: fact.DigestOwed,
		Verdict: fact.Verdict, VerdictMark: fact.VerdictMark, Digest: fact.CurrentSHA256}
	switch {
	case fact.ApprovedVersion > 0:
		read.Kind, read.Version, read.Mark = classify.DesignGateApproved, fact.ApprovedVersion, mark
	case fact.ChangesRequestedVersion >= version:
		read.Kind, read.Version, read.Mark = classify.DesignGateChangesRequested, fact.ChangesRequestedVersion, fact.ChangesRequestedMark
	}
	return classify.ApplyGateFact(gate, read).Gate
}

func (e *Engine) tellChanges(ctx context.Context, tx pgx.Tx, key string, step record.DesignStep, artifact string, version int, reason, reviewer string, mark record.EventMark, notify bool) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return err
	}
	gates, err := e.store.GatesOf(ctx, tx, key)
	if err != nil {
		return err
	}
	if superseded := e.changesSuperseded(gateOf(gates, step), step, artifact, version, mark); superseded != nil {
		e.logOnCommit(ctx, "workflow: a changes request an approval followed is not told", "issue", key, "version", version,
			"approved", superseded.By.Version)
		return nil
	}
	fresh, err := e.store.MarkProcessed(ctx, tx, "design-changes-told", fmt.Sprintf("%s:%d:%s:%d:%s", key, issue.Generation, artifact, version, reviewPlace(mark)))
	if err != nil || !fresh {
		if err == nil {
			e.logOnCommit(ctx, "workflow: a changes request the architect was already told of is not told again", "issue", key, "version", version)
		}
		return err
	}
	if !notify {
		return nil
	}
	if err := e.notice(ctx, tx, key, record.Notice{Kind: "design-changes-requested", Version: version, Reason: reason, Actor: reviewer, Ref: stepRef(key, step),
		Review: mark, Artifact: artifact}); err != nil {
		return err
	}
	if issue.Phase != phase.Admitted || !claim.IsTreeRoot(issue.Key, issue.Tree) {
		return nil
	}
	if mark.Seq > 0 {
		return e.store.TakeInThrough(ctx, tx, issue.Key, mark.Seq)
	}
	return e.store.StartHandout(ctx, tx, issue.Key)
}

func unplaceable(root record.Issue, mark record.EventMark) bool {
	return root.AwaitingPerson() && root.Awaiting.Since.Seq > 0 && mark.Seq == 0
}

func placedAfter(root record.Issue, mark record.EventMark) bool {
	return !unplaceable(root, mark) && mark.After(root.Awaiting.Since)
}

func (e *Engine) answerAwaitedGate(ctx context.Context, tx pgx.Tx, gate record.DesignGate, fact intake.DispatchArtifact, carried, gateUnchanged bool) (bool, error) {
	issue, err := e.store.Issue(ctx, tx, gate.Issue)
	if err != nil || issue == nil || !issue.AwaitingPerson() || issue.Awaiting.AnsweredAt != nil {
		return false, err
	}
	waiting := issue.Awaiting
	onGate := waiting.GateVersion != 0
	if onGate && waiting.Artifact != "" && waiting.Artifact != fact.ArtifactID {
		return false, nil
	}
	before := !placedAfter(*issue, fact.Mark)
	by, detail := record.AnsweredByApproval, fmt.Sprintf("version %d", fact.Version)
	switch {
	case !onGate && (fact.Kind == intake.DispatchArtifactVersion || carried):
		return false, nil
	case !onGate && before, gateUnchanged && fact.Kind == intake.DispatchArtifactApproved && before:
		e.logOnCommit(ctx, "workflow: a review given before the wait began answers no wait", "issue", issue.Key,
			"version", fact.Version, "review_seq", fact.Mark.Seq, "since_seq", waiting.Since.Seq)
		return false, nil
	case !onGate:
	case fact.Kind == intake.DispatchArtifactVersion && fact.Version <= waiting.GateVersion:
		return false, nil
	case waitMovedBy(*issue, fact):
		return false, e.moveWait(ctx, tx, *issue, fact)
	case fact.Kind == intake.DispatchArtifactVersion:
		waiting.GateVersion, by = fact.Version, record.AnsweredByVersion
	case fact.Version < waiting.GateVersion:
		return false, nil
	case fact.Kind == intake.DispatchArtifactChangesRequested && before:
		e.logOnCommit(ctx, "workflow: a changes request given before the wait began answers no wait", "issue", issue.Key,
			"version", fact.Version, "review_seq", fact.Mark.Seq, "since_seq", waiting.Since.Seq)
		return false, nil
	}
	reviewed := 0
	switch fact.Kind {
	case intake.DispatchArtifactChangesRequested:
		by, detail, reviewed = record.AnsweredByChanges, changesDetail(fact.Version, fact.Reason), fact.Version
	case intake.DispatchArtifactApproved:
		reviewed = fact.Version
	}
	e.logOnCommit(ctx, "workflow: a person's review or a newer spec version answered a root's wait", "issue", issue.Key,
		"version", fact.Version, "event", fact.Kind, "ask", waiting.Ask, "waited_version", waiting.GateVersion)
	return true, e.answerWait(ctx, tx, *issue, waitAnswer{by: by, detail: detail,
		document: record.AnsweredDocument{Artifact: fact.ArtifactID, Step: gate.Step, Version: reviewed}})
}

func (e *Engine) moveAwaitedGate(ctx context.Context, tx pgx.Tx, gate record.DesignGate, fact intake.DispatchArtifact) error {
	issue, err := e.store.Issue(ctx, tx, gate.Issue)
	if err != nil || issue == nil || !issue.AwaitingPerson() || issue.Awaiting.AnsweredAt != nil || !waitMovedBy(*issue, fact) {
		return err
	}
	return e.moveWait(ctx, tx, *issue, fact)
}

func waitMovedBy(root record.Issue, fact intake.DispatchArtifact) bool {
	waiting := root.Awaiting
	return waiting.GateVersion != 0 && (waiting.Artifact == "" || waiting.Artifact == fact.ArtifactID) &&
		fact.Kind == intake.DispatchArtifactVersion && fact.Version > waiting.GateVersion && !fact.RequestWaitsOnAgent && !placedAfter(root, fact.Mark)
}

func (e *Engine) moveWait(ctx context.Context, tx pgx.Tx, root record.Issue, fact intake.DispatchArtifact) error {
	e.logOnCommit(ctx, "workflow: a version the person is still asked to review moves the wait to it and answers nothing", "issue", root.Key,
		"version", fact.Version, "version_seq", fact.Mark.Seq, "since_seq", root.Awaiting.Since.Seq)
	root.Awaiting.GateVersion = fact.Version
	return e.WriteIssue(ctx, tx, root)
}

func (e *Engine) answerVerdictOpening(ctx context.Context, tx pgx.Tx, gate record.DesignGate) (bool, error) {
	issue, err := e.store.Issue(ctx, tx, gate.Issue)
	if err != nil || issue == nil || !issue.AwaitingPerson() || issue.Awaiting.AnsweredAt != nil {
		return false, err
	}
	waiting := issue.Awaiting
	if waiting.GateVersion == 0 || waiting.Artifact != "" && waiting.Artifact != gate.ArtifactID || gate.LatestVersion < waiting.GateVersion {
		return false, nil
	}
	version, reviewed := gate.LatestVersion, 0
	if approval := gate.ApprovedByPerson(); approval != nil {
		version, reviewed = approval.Version, approval.Version
	}
	e.logOnCommit(ctx, "workflow: Dispatch's verdict opened the gate a root waits on, which answers its wait as an approval does", "issue", issue.Key,
		"version", gate.LatestVersion, "approved", reviewed, "waited_version", waiting.GateVersion)
	return true, e.answerWait(ctx, tx, *issue, waitAnswer{by: record.AnsweredByApproval, detail: fmt.Sprintf("version %d", version),
		document: record.AnsweredDocument{Artifact: gate.ArtifactID, Step: gate.Step, Version: reviewed}})
}

func (e *Engine) answerRegisteredGate(ctx context.Context, tx pgx.Tx, fact intake.GateRegistered, gate record.DesignGate, changesRequested bool) (bool, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || !issue.AwaitingPerson() || issue.Awaiting.AnsweredAt != nil {
		return false, err
	}
	waiting := issue.Awaiting
	onGate := waiting.GateVersion != 0
	if onGate && waiting.Artifact != "" && waiting.Artifact != fact.ArtifactID {
		e.logOnCommit(ctx, "workflow: a registration of another document moves the wait to it", "issue", issue.Key,
			"artifact", fact.ArtifactID, "was", waiting.Artifact, "version", gate.LatestVersion)
		waiting.Artifact, waiting.GateVersion = fact.ArtifactID, gate.LatestVersion
		if err := e.WriteIssue(ctx, tx, *issue); err != nil {
			return false, err
		}
	}
	waited := waiting.GateVersion
	if waited == 0 {
		waited = gate.LatestVersion
	}
	opensAt := fact.ApprovedVersion
	if gate.Verdict != nil {
		opensAt = gate.LatestVersion
	}
	owed := record.DigestOwed(gate)
	var by record.Answer
	version, detail, reviewed := 0, "", 0
	switch {
	case onGate && fact.DispatchVersion > waited && fact.RequestWaitsOnAgent && !owed:
		by, version = record.AnsweredByVersion, fact.DispatchVersion
	case gate.OnBasis() && onGate && gate.LatestVersion >= waited:
		by, version, detail = record.AnsweredByApproval, gate.LatestVersion, approvalDetail(gate.LatestVersion, &gate)
	case !gate.OnBasis() && classify.DesignGateOpen(gate) && fact.ApprovedVersion > 0 && opensAt >= waited && (onGate || placedAfter(*issue, fact.ApprovedMark)):
		by, version, reviewed = record.AnsweredByApproval, fact.ApprovedVersion, fact.ApprovedVersion
	case changesRequested && fact.ChangesRequestedVersion >= waited && !placedAfter(*issue, fact.ChangesRequestedMark):
		e.logOnCommit(ctx, "workflow: a registration read a changes request given before the wait began, which answers no wait", "issue", issue.Key,
			"version", fact.ChangesRequestedVersion, "review_seq", fact.ChangesRequestedMark.Seq, "since_seq", waiting.Since.Seq)
		return false, nil
	case changesRequested && fact.ChangesRequestedVersion >= waited:
		by, version, detail = record.AnsweredByChanges, fact.ChangesRequestedVersion, changesDetail(fact.ChangesRequestedVersion, fact.ChangesReason)
		reviewed = version
	default:
		if fact.RequestWaitsOnAgent {
			e.logOnCommit(ctx, "workflow: a registration shows the request waiting on the agent, which answers no wait", "issue", issue.Key,
				"version", gate.LatestVersion, "digest_owed", owed)
		}
		if onGate && gate.LatestVersion > waiting.GateVersion && !(owed && fact.RequestWaitsOnAgent) {
			e.logOnCommit(ctx, "workflow: a registration of a version the person is asked to review moves the wait to it", "issue", issue.Key,
				"version", gate.LatestVersion, "waited", waiting.GateVersion)
			waiting.GateVersion = gate.LatestVersion
			return false, e.WriteIssue(ctx, tx, *issue)
		}
		return false, nil
	}
	if onGate {
		waiting.GateVersion = max(waiting.GateVersion, version)
	}
	if detail == "" {
		detail = fmt.Sprintf("version %d", version)
	}
	e.logOnCommit(ctx, "workflow: a registration answered a root's wait", "issue", issue.Key, "version", version, "event", by, "ask", waiting.Ask)
	return true, e.answerWait(ctx, tx, *issue, waitAnswer{by: by, detail: detail,
		document: record.AnsweredDocument{Artifact: fact.ArtifactID, Step: gate.Step, Version: reviewed}})
}

func changesDetail(version int, reason string) string {
	return fmt.Sprintf("version %d: %q", version, reason)
}

func (e *Engine) untellUnresumedChanges(ctx context.Context, tx pgx.Tx, root record.Issue) error {
	if !root.AwaitingPerson() || root.Awaiting.AnsweredAt == nil {
		return nil
	}
	gates, err := e.store.GatesOf(ctx, tx, root.Key)
	if err != nil {
		return err
	}
	byChanges := root.Awaiting.AnsweredBy == record.AnsweredByChanges && !basisEndedWait(*root.Awaiting)
	wrote := false
	for _, gate := range gates {
		if gate.ToldChangesVersion == nil {
			continue
		}
		if !byChanges && !placedAfter(root, gate.ToldChangesMark) {
			continue
		}
		e.logOnCommit(ctx, "workflow: a changes request whose resume never ran is no longer recorded as told", "issue", root.Key,
			"step", gate.Step, "version", *gate.ToldChangesVersion)
		gate.ToldChangesVersion, gate.ToldChangesReason, gate.ToldChangesMark = nil, "", record.EventMark{}
		if err := e.store.PutGate(ctx, tx, gate); err != nil {
			return err
		}
		wrote = true
	}
	if !wrote {
		return nil
	}
	err = record.PublishChangedGates(ctx, e.store, tx, e.cfg.Steps, root.Key, gates, e.now())
	return err
}

func (e *Engine) mirrorRegisteredRequest(ctx context.Context, tx pgx.Tx, root record.Issue, fact intake.GateRegistered) (record.RootAsk, error) {
	if fact.RequestAsk == "" || !claim.IsTreeRoot(root.Key, root.Tree) {
		return record.RootAsk{}, nil
	}
	turn := "human"
	if fact.RequestWaitsOnAgent {
		turn = "agent"
	}
	_, after, err := e.mirrorAsk(ctx, tx, root, fact.RequestAsk, askChange{seq: fact.Since.Seq, kind: record.AskApproval, artifact: fact.ArtifactID,
		state: askOpen, turn: turn})
	return after, err
}

func (e *Engine) gateAboveDispatch(ctx context.Context, tx pgx.Tx, fact intake.GateAboveDispatch) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Read.Key)
	if err != nil || issue == nil || issue.ArchitectGeneration() != fact.Generation {
		return intake.Result{}, err
	}
	gates, err := e.store.GatesOf(ctx, tx, issue.Key)
	if err != nil {
		return intake.Result{}, err
	}
	dispatched := max(fact.Read.Version, fact.Read.Latest)
	gate := gateOfDocument(gates, fact.Read.ArtifactID)
	if gate == nil || gate.LatestVersion <= dispatched {
		return intake.Result{}, nil
	}
	e.logOnCommit(ctx, "workflow: a gate above the version Dispatch holds is reset to it", "issue", issue.Key,
		"artifact", gate.ArtifactID, "step", gate.Step, "gate_version", gate.LatestVersion, "dispatch_version", dispatched)
	reset := record.DesignGate{Issue: issue.Key, Step: gate.Step, ArtifactID: gate.ArtifactID, LatestVersion: dispatched, Carried: gate.Carried}
	ungated := !e.gatesStep(gate.Step)
	if ungated {
		reset = classify.ApplyDesignGateEvent(reset, classify.DesignGateApproved, dispatched, record.EventMark{})
	}
	if err := e.putGateTold(ctx, tx, reset, reset.LatestVersion); err != nil {
		return intake.Result{}, err
	}
	if err := record.PublishChangedGates(ctx, e.store, tx, e.cfg.Steps, issue.Key, gates, e.now()); err != nil {
		return intake.Result{}, err
	}
	if !ungated && (fact.Read.Kind != intake.DispatchArtifactVersion || fact.Read.DigestOwed != nil) {
		return intake.Result{}, e.applyArtifact(ctx, tx, reset, fact.Read, false)
	}
	return intake.Result{}, nil
}

func (e *Engine) declareRegistration(ctx context.Context, tx pgx.Tx, root record.Issue, fact intake.GateRegistered, request record.RootAsk, gate record.DesignGate) error {
	if gate.PendingOnBasis() {
		e.logOnCommit(ctx, "workflow: a registration pending on an ancestor's request hands nothing to the person", "issue", root.Key,
			"step", gate.Step, "version", gate.LatestVersion, "basis", gate.Basis.ArtifactID, "ask", gate.Basis.Pending.Ask)
		return nil
	}
	since := fact.Since.Seq
	if fact.RequestAsk == "" || since <= 0 || !claim.IsTreeRoot(root.Key, root.Tree) || request.WaitingOnSeq > since || request.Seq > since ||
		!request.WithHuman() || !request.GateRequestOf(gateRequestOf(gate, e.gatesStep(gate.Step))) {
		return nil
	}
	e.logOnCommit(ctx, "workflow: a registration hands a design document to the person", "issue", root.Key, "step", gate.Step,
		"version", gate.LatestVersion, "since_seq", since)
	return e.store.Declare(ctx, tx, root.Key, fact.Since)
}

func (e *Engine) gateRequestFound(ctx context.Context, tx pgx.Tx, fact intake.GateRequestFound) (intake.Result, error) {
	root, err := e.recordedRoot(ctx, tx, fact.Issue)
	if err != nil || root == nil || root.TreeRun() != fact.Generation || fact.RequestAsk == "" {
		return intake.Result{}, err
	}
	gates, err := e.store.GatesOf(ctx, tx, root.Key)
	if err != nil {
		return intake.Result{}, err
	}
	gate := gateOfDocument(gates, fact.ArtifactID)
	if gate == nil {
		return intake.Result{}, nil
	}
	if stored, err := e.store.RootAsk(ctx, tx, root.Key, fact.RequestAsk); err != nil || stored != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: the boot catch-up mirrors the approval request open on a gate's document", "issue", root.Key,
		"artifact", gate.ArtifactID, "ask", fact.RequestAsk, "waits_on_agent", fact.WaitsOnAgent)
	registered := intake.GateRegistered{Issue: root.Key, ArtifactID: gate.ArtifactID, Version: gate.LatestVersion,
		Since: record.EventMark{Seq: fact.Since}, RequestAsk: fact.RequestAsk, RequestWaitsOnAgent: fact.WaitsOnAgent}
	request, err := e.mirrorRegisteredRequest(ctx, tx, *root, registered)
	if err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.declareRegistration(ctx, tx, *root, registered, request, *gate)
}

func (e *Engine) dispatchArtifact(ctx context.Context, tx pgx.Tx, fact intake.DispatchArtifact) (intake.Result, error) {
	if fact.Kind == intake.DispatchArtifactApproved && !fact.OpensGate() {
		e.logOnCommit(ctx, intake.NotAPersonsApprovalLine, fact.NotAPersonsAttrs()...)
		return intake.Result{}, nil
	}
	if err := e.basisArtifact(ctx, tx, fact); err != nil {
		return intake.Result{}, err
	}
	handover, err := e.personHandover(ctx, tx, fact)
	if err != nil {
		return intake.Result{}, err
	}
	gates, err := e.store.GatesForArtifact(ctx, tx, fact.ArtifactID)
	if err != nil {
		return intake.Result{}, err
	}
	if !slices.ContainsFunc(gates, func(gate record.DesignGate) bool { return gate.Issue == fact.Key }) {
		if err := e.refreshHeldFirstSpecReview(ctx, tx, fact, false); err != nil {
			return intake.Result{}, err
		}
	}
	var step record.DesignStep
	for _, gate := range gates {
		carried := gate.Issue != fact.Key
		if handover.kind != handoverNone && !carried {
			step = gate.Step
			if err := e.recordHandover(ctx, tx, gate, fact); err != nil {
				return intake.Result{}, err
			}
			continue
		}
		if carried && !copyTakes(gate, fact) {
			continue
		}
		if err := e.applyArtifact(ctx, tx, gate, fact, carried); err != nil {
			return intake.Result{}, err
		}
	}
	switch handover.kind {
	case handoverRefused:
		return intake.Result{}, e.refuseHandover(ctx, tx, fact, handover, step)
	case handoverQueued:
		pending, err := e.store.PersonHandoverPending(ctx, tx, fact.Key, fact.Mark.Seq)
		if err != nil || pending {
			return intake.Result{}, err
		}
		landed, err := record.OwnWriteLanded(ctx, e.store, tx, fact.Key, "todo", fact.Issue.LastSeq)
		if err != nil || landed {
			return intake.Result{}, err
		}
		write := record.PersonHandoverStatusWrite("todo", fact.Issue.Status)
		write.ApprovalSeq = fact.Mark.Seq
		if err := e.enqueue(ctx, tx, fact.Key, write); err != nil {
			return intake.Result{}, err
		}
		e.logOnCommit(ctx, "admission: queued a person's handover", "issue", fact.Key, "source", "approval")
	}
	return intake.Result{}, nil
}

func (e *Engine) refreshHeldFirstSpecReview(ctx context.Context, tx pgx.Tx, fact intake.DispatchArtifact, personTodo bool) error {
	if fact.Mark.Seq <= 0 || !dispatch.ByPerson(fact.Actor, fact.ReviewKind) {
		return nil
	}
	var decision record.DecisionKind
	switch fact.Kind {
	case intake.DispatchArtifactApproved:
		if !fact.PersonApproval() {
			return nil
		}
		decision = record.DecisionDesignApproved
	case intake.DispatchArtifactChangesRequested:
		decision = record.DecisionDesignChangesRequested
	default:
		return nil
	}
	if fact.LabelStopSeq > 0 {
		return e.keepLabelStoppedSpecReview(ctx, tx, fact, decision)
	}
	root, err := e.recordedRoot(ctx, tx, fact.Key)
	if err != nil || root == nil || root.Status != "todo" || root.StoppedBy != "" {
		return err
	}
	if root.Generation != 1 {
		readmitted := root.Readmitted()
		if readmitted == nil || readmitted.Seq <= 0 || (!personTodo && readmitted.Seq >= fact.Mark.Seq) {
			return nil
		}
		if err := e.store.KeepIssue(ctx, tx, *root); err != nil {
			return err
		}
		waiting, err := record.WaitsForSlot(ctx, tx, e.store, *root, e.cfg.Steps)
		if err != nil || !waiting {
			return err
		}
		rows, err := e.store.Phases(ctx, tx, root.Key)
		if err != nil || record.ArchitectRow(rows).EntryTask != "" {
			return err
		}
	}
	allowNew := false
	if personTodo {
		retained, err := e.store.ParkedDecisions(ctx, tx, root.Key)
		if err != nil {
			return err
		}
		ref := dispatch.DocumentRef(root.Key, true, "")
		allowNew = !slices.ContainsFunc(retained, func(kept record.ParkedDecision) bool {
			return kept.Issue == root.Key && kept.Ref == ref
		})
	}
	return e.keepFirstSpecReview(ctx, tx, *root, fact, decision, allowNew)
}

// RefreshReadmittedSpecReview keeps the outstanding primary spec review before the checked
// admission gives the root its first architect. A proven person Todo can owe a first review.
func (e *Engine) RefreshReadmittedSpecReview(ctx context.Context, tx pgx.Tx, expected record.Readmission, fact intake.DispatchArtifact, personTodo bool) error {
	root, err := e.recordedRoot(ctx, tx, fact.Key)
	if err != nil || root == nil {
		return err
	}
	if resume := root.Readmitted(); resume == nil || *resume != expected {
		return nil
	}
	gates, err := e.store.Gates(ctx, tx, []string{root.Key})
	if err != nil || len(gates[root.Key]) != 0 {
		return err
	}
	return e.refreshHeldFirstSpecReview(ctx, tx, fact, personTodo)
}

func (e *Engine) keepFirstSpecReview(ctx context.Context, tx pgx.Tx, root record.Issue, fact intake.DispatchArtifact,
	decision record.DecisionKind, allowNew bool,
) error {
	ref := dispatch.DocumentRef(fact.Key, true, "")
	decisions, _, err := e.store.UnclaimedKept(ctx, tx, root.Key)
	if err != nil {
		return err
	}
	for _, kept := range decisions {
		if kept.Issue == root.Key && kept.Ref == ref && kept.Artifact == fact.ArtifactID && kept.Seq > 0 &&
			(kept.Decision == record.DecisionDesignApproved || kept.Decision == record.DecisionDesignChangesRequested) {
			if kept.Seq >= fact.Mark.Seq {
				return nil
			}
			forgotten, err := e.store.ForgetKeptDecisions(ctx, tx, root.Key, record.KeptDecisions{
				Decisions: []record.DecisionMark{kept.Mark()},
			}, 0)
			if err != nil || len(forgotten.Decisions) != 1 {
				return err
			}
			allowNew = true
			break
		}
	}
	if allowNew {
		return e.store.AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: root.Key, Ref: ref,
			Decision: decision, Actor: fact.Actor.Name(), At: e.decidedAt(fact.Mark),
			Seq: fact.Mark.Seq, Artifact: fact.ArtifactID, Version: fact.Version})
	}
	return nil
}

func (e *Engine) keepLabelStoppedSpecReview(ctx context.Context, tx pgx.Tx, fact intake.DispatchArtifact, decision record.DecisionKind) error {
	if fact.Carry() || fact.Mark.Seq <= fact.LabelStopSeq || fact.Mark.At.IsZero() {
		return nil
	}
	root, err := e.recordedRoot(ctx, tx, fact.Key)
	if err != nil || root == nil || root.StoppedBy != root.Key || root.StopSeq != fact.LabelStopSeq {
		return err
	}
	if err := e.store.KeepIssue(ctx, tx, *root); err != nil {
		return err
	}
	return e.keepFirstSpecReview(ctx, tx, *root, fact, decision, true)
}

func (e *Engine) refuseHandover(ctx context.Context, tx pgx.Tx, fact intake.DispatchArtifact, handover handoverDecision, step record.DesignStep) error {
	outcome := record.RelayNone
	ref := stepRef(fact.Key, step)
	if handover.root != nil {
		gates, err := e.store.GatesOf(ctx, tx, fact.Key)
		if err != nil {
			return err
		}
		approval := Decision{Kind: record.DecisionDesignApproved, Artifact: fact.ArtifactID, Version: fact.Version, Mark: fact.Mark}
		if RefSuperseded(gates, e.cfg.Steps, fact.Key, ref, approval) == nil {
			if outcome, err = e.relayRefusedHandover(ctx, tx, fact, *handover.root, ref); err != nil {
				return err
			}
		}
	}
	reason := "workflow: a person's approval of a stopped root queues no handover"
	if fact.StatusChangedSeq > 0 {
		reason = "workflow: a person's approval of a parked root is older than a change of the root's status; the root is not queued as their handover"
	}
	e.warnOnCommit(ctx, reason, "issue", fact.Key, "artifact", fact.ArtifactID, "version", fact.Version, "actor", fact.Actor.Name(),
		"approval_seq", fact.Mark.Seq, "status_change_seq", fact.StatusChangedSeq, "stop_seq", fact.HandoverStopSeq,
		"kept", outcome == record.RelayKeptParked || outcome == record.RelayKept)
	return nil
}

func (e *Engine) relayRefusedHandover(ctx context.Context, tx pgx.Tx, fact intake.DispatchArtifact, root record.Issue, ref string) (record.RelayOutcome, error) {
	return record.RelayParkedDecision(ctx, tx, e.store, fact.Key, root, true,
		record.ParkedDecision{Ref: ref, Decision: record.DecisionDesignApproved, Actor: fact.Actor.Name(), At: e.decidedAt(fact.Mark),
			Seq: fact.Mark.Seq, Artifact: fact.ArtifactID, Version: fact.Version},
		e.cfg.Steps)
}

func (e *Engine) recordHandover(ctx context.Context, tx pgx.Tx, gate record.DesignGate, fact intake.DispatchArtifact) error {
	if ungated, stale := e.artifactIgnored(gate, fact); ungated || stale {
		return nil
	}
	before, err := e.store.GatesOf(ctx, tx, gate.Issue)
	if err != nil {
		return err
	}
	updated := classify.ApplyGateFact(gate, gateFactOf(fact)).Gate
	if err := e.store.PutGate(ctx, tx, updated); err != nil {
		return err
	}
	if !classify.DesignGateOpen(gate) && classify.DesignGateOpen(updated) {
		e.logOnCommit(ctx, "workflow: design gate opened", gateMovedArgs(gate.Issue, fact, updated)...)
	}
	err = record.PublishChangedGates(ctx, e.store, tx, e.cfg.Steps, gate.Issue, before, e.now())
	return err
}

func (e *Engine) artifactIgnored(gate record.DesignGate, fact intake.DispatchArtifact) (ungated, stale bool) {
	ungated = !e.gatesStep(gate.Step)
	review := fact.Kind == intake.DispatchArtifactApproved || fact.Kind == intake.DispatchArtifactChangesRequested
	stale = review && !(fact.Kind == intake.DispatchArtifactApproved && readsVerdict(fact)) &&
		(fact.Version < gate.LatestVersion || classify.StaleReview(gate, fact.Version, fact.Mark))
	return ungated, stale
}

// withdrawsUnderDraft is a changes request on the version a gate holds approved, given after a later
// version: it withdraws the approval that keeps the published gate open under that draft.
func withdrawsUnderDraft(gate record.DesignGate, fact intake.DispatchArtifact) bool {
	return fact.Kind == intake.DispatchArtifactChangesRequested && gate.Verdict == nil && gate.Basis == nil && !gate.Carried &&
		gate.ApprovedVersion != nil && *gate.ApprovedVersion == fact.Version && fact.Version < gate.LatestVersion &&
		!classify.StaleReview(gate, fact.Version, fact.Mark) && !gate.ApprovedMark.After(fact.Mark)
}

func readsVerdict(fact intake.DispatchArtifact) bool {
	return fact.IsRead() && fact.DigestOwed != nil
}

func gateFactOf(fact intake.DispatchArtifact) classify.GateFact {
	read := fact.IsRead()
	digest := ""
	switch {
	case fact.Kind == intake.DispatchArtifactDigest:
		digest = fact.ContentSHA256
	case read:
		digest = fact.CurrentSHA256
	}
	return classify.GateFact{Kind: classify.DesignGateEventKind(fact.Kind), Version: fact.Version, Mark: fact.Mark, Read: read, Latest: fact.Latest,
		DigestOwed: fact.DigestOwed, Verdict: fact.Verdict, VerdictMark: fact.VerdictMark, Digest: digest, ApprovedSHA256: fact.ApprovedSHA256}
}

func (e *Engine) personHandover(ctx context.Context, tx pgx.Tx, fact intake.DispatchArtifact) (handoverDecision, error) {
	if !fact.MayQueueHandover() || fact.Mark.Seq <= 0 {
		return handoverDecision{}, nil
	}
	stored, err := e.store.Issue(ctx, tx, fact.Key)
	if err != nil {
		return handoverDecision{}, err
	}
	if stored != nil {
		if live, err := record.TreeLive(ctx, e.store, tx, *stored, e.cfg.Steps); err != nil || live {
			return handoverDecision{}, err
		}
	}
	if fact.StatusChangedSeq > 0 || fact.HandoverStopSeq > 0 || stored != nil && stored.StoppedBy != "" {
		return handoverDecision{kind: handoverRefused, root: stored}, nil
	}
	return handoverDecision{kind: handoverQueued, root: stored}, nil
}

type handoverDecision struct {
	kind handoverKind
	root *record.Issue
}

type handoverKind int

const (
	handoverNone handoverKind = iota
	handoverQueued
	handoverRefused
)

func copyTakes(gate record.DesignGate, fact intake.DispatchArtifact) bool {
	standing := fact.Verdict != nil && *fact.Verdict
	switch {
	case fact.Kind == intake.DispatchArtifactDigest:
		return standing && fact.Version >= gate.LatestVersion
	case readsVerdict(fact):
		return standing && !*fact.DigestOwed && fact.Latest >= gate.LatestVersion
	}
	return fact.Kind == intake.DispatchArtifactApproved && fact.Version >= gate.LatestVersion
}

func (e *Engine) applyArtifact(ctx context.Context, tx pgx.Tx, gate record.DesignGate, fact intake.DispatchArtifact, carried bool) error {
	key := gate.Issue
	ungated, stale := e.artifactIgnored(gate, fact)
	if ungated || stale {
		why := "workflow: a review the person has already followed with another changes no gate state"
		if ungated {
			why = "workflow: the deployment gates no step of this document, so an artifact event changes no gate"
		}
		e.logOnCommit(ctx, why, "issue", key, "artifact", fact.ArtifactID, "event", fact.Kind, "version", fact.Version,
			"gate_version", gate.LatestVersion, "review_seq", fact.Mark.Seq)
		if fact.Kind == intake.DispatchArtifactVersion || fact.Kind == intake.DispatchArtifactDigest || carried {
			return nil
		}
		if !ungated && withdrawsUnderDraft(gate, fact) {
			withdrawn := gate
			withdrawn.ApprovedVersion, withdrawn.ApprovedMark = nil, record.EventMark{}
			if err := e.putGatePublished(ctx, tx, key, withdrawn, withdrawn.LatestVersion); err != nil {
				return err
			}
		}
		if stale && classify.SeedWanted(gate, gateFactOf(fact)) {
			if err := e.seedOlderReview(ctx, tx, gate, fact); err != nil {
				return err
			}
		}
		if !record.DigestOwed(gate) {
			if _, err := e.answerAwaitedGate(ctx, tx, gate, fact, carried, true); err != nil {
				return err
			}
		}
		if fact.Kind != intake.DispatchArtifactChangesRequested {
			return nil
		}
		if stale && SupersedingApproval(&gate, e.gatesStep(gate.Step), artifactReview(gate.Step, fact)) != nil {
			return nil
		}
		if !ungated {
			e.logOnCommit(ctx, "workflow: the architect is told a changes request no approval followed", "issue", key, "version", fact.Version)
		}
		return e.tellChangesOnce(ctx, tx, gate.Step, fact, false)
	}
	result := classify.ApplyGateFact(gate, gateFactOf(fact))
	updated := result.Gate
	if carried {
		updated.Carried = true
	}
	wasOpen, isOpen := classify.DesignGateOpen(gate), classify.DesignGateOpen(updated)
	wasTold, isTold := record.ToldStanding(gate), record.ToldStanding(updated)
	switch {
	case isOpen != wasOpen:
		verb := "closed"
		if isOpen {
			verb = "opened"
		}
		e.logOnCommit(ctx, "workflow: design gate "+verb, gateMovedArgs(key, fact, updated)...)
	case fact.Kind == intake.DispatchArtifactChangesRequested:
		e.logOnCommit(ctx, "workflow: design gate changes requested", "issue", key, "artifact", fact.ArtifactID, "version", fact.Version)
	}
	approval := updated.ApprovedByPerson()
	withApproval := fact.Kind == intake.DispatchArtifactApproved && approval != nil && approval.Version == fact.Version
	byVerdict := !wasTold && isTold && !withApproval && updated.Verdict != nil
	if err := e.answerArtifact(ctx, tx, gate, updated, fact, carried, result.Settled, byVerdict); err != nil {
		return err
	}
	placeable, err := e.placeable(ctx, tx, key, fact)
	if err != nil {
		return err
	}
	tell := fact.Kind == intake.DispatchArtifactChangesRequested && placeable &&
		!classify.DesignGateChangesTold(gate, fact.Version, fact.Reason, fact.Mark) &&
		SupersedingApproval(&gate, e.gatesStep(gate.Step), artifactReview(gate.Step, fact)) == nil
	if fact.Kind == intake.DispatchArtifactChangesRequested && placeable {
		updated = classify.RecordChangesTold(updated, fact.Version, fact.Reason, fact.Mark)
	}
	if err := e.putGatePublished(ctx, tx, key, updated, updated.LatestVersion); err != nil {
		return err
	}
	if tell {
		if err := e.tellChangesOnce(ctx, tx, gate.Step, fact, true); err != nil {
			return err
		}
	}
	if !wasTold && isTold {
		issue, err := e.store.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return err
		}
		if issue.AwaitingPerson() {
			e.logOnCommit(ctx, "workflow: a root waiting on a person is told its gate's opening by its resume", "issue", key, "version", fact.Version)
			if err := e.store.KeepIssue(ctx, tx, *issue); err != nil {
				return err
			}
		} else if err := e.tellArtifactOpening(ctx, tx, gate, updated, fact, carried, withApproval); err != nil {
			return err
		}
	}
	if result.Settled && updated.PendingOnBasis() {
		root, err := e.store.Issue(ctx, tx, key)
		if err != nil || root == nil {
			return err
		}
		return e.readBasisLater(ctx, tx, *root, updated)
	}
	if gate.PendingOnBasis() && !updated.PendingOnBasis() && !carried {
		actor := fact.Actor.Name()
		if fact.Kind == intake.DispatchArtifactDigest {
			actor = ""
		}
		return e.tellPendingEnded(ctx, tx, key, gate.Step.OrSpec(), *gate.Basis, ownDocumentEnded(key, gate, updated, fact), actor, endedByOwnDocument)
	}
	if gate.OnBasis() && !updated.OnBasis() {
		e.logOnCommit(ctx, "workflow: an act on the root's own document ended the basis its step stood open on", "issue", key,
			"artifact", fact.ArtifactID, "event", fact.Kind, "version", fact.Version, "basis", gate.Basis.ArtifactID, "open", isOpen)
	}
	return nil
}

func gateMovedArgs(key string, fact intake.DispatchArtifact, updated record.DesignGate) []any {
	args := []any{"issue", key, "artifact", fact.ArtifactID, "event", fact.Kind, "version", fact.Version, "seq", fact.Mark.Seq}
	if updated.Verdict != nil {
		args = append(args, "digest_owed", record.DigestOwed(updated), "told_open", record.ToldStanding(updated))
	}
	return args
}

func (e *Engine) answerArtifact(ctx context.Context, tx pgx.Tx, gate, updated record.DesignGate, fact intake.DispatchArtifact, carried, settled, byVerdict bool) error {
	if record.DigestOwed(updated) {
		if updated.LatestVersion > gate.LatestVersion && fact.Kind != intake.DispatchArtifactDigest {
			e.logOnCommit(ctx, "workflow: a version owes Dispatch's digest, so its effects wait for the digest", "issue", gate.Issue,
				"artifact", fact.ArtifactID, "version", updated.LatestVersion, "verdict_version", updated.Verdict.Version)
			return e.moveAwaitedGate(ctx, tx, gate, deferredVersion(fact, updated.LatestVersion))
		}
		return nil
	}
	if fact.Kind != intake.DispatchArtifactDigest {
		answered, err := e.answerAwaitedGate(ctx, tx, gate, fact, carried, fact.Kind == intake.DispatchArtifactApproved && classify.DesignGateOpen(gate))
		if err != nil || answered {
			return err
		}
	}
	if settled && fact.Kind != intake.DispatchArtifactVersion {
		answered, err := e.answerAwaitedGate(ctx, tx, gate, deferredVersion(fact, updated.LatestVersion), carried, false)
		if err != nil || answered {
			return err
		}
	}
	if !byVerdict {
		return nil
	}
	_, err := e.answerVerdictOpening(ctx, tx, updated)
	return err
}

func deferredVersion(fact intake.DispatchArtifact, version int) intake.DispatchArtifact {
	mark := fact.Mark
	if fact.IsRead() {
		mark = record.EventMark{}
	}
	return intake.DispatchArtifact{Key: fact.Key, ArtifactID: fact.ArtifactID, Kind: intake.DispatchArtifactVersion, Version: version, Mark: mark,
		RequestWaitsOnAgent: fact.RequestWaitsOnAgent}
}

func (e *Engine) seedOlderReview(ctx context.Context, tx pgx.Tx, gate record.DesignGate, fact intake.DispatchArtifact) error {
	issue, err := e.store.Issue(ctx, tx, gate.Issue)
	if err != nil || issue == nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a review of a version older than the gate's latest gives no verdict, so the gate seed reads Dispatch", "issue", gate.Issue,
		"artifact", gate.ArtifactID, "step", gate.Step.OrSpec(), "version", fact.Version, "gate_version", gate.LatestVersion)
	_, err = record.EnqueueGateSeed(ctx, tx, e.store, gate.Issue,
		record.GateSeed{ArtifactID: gate.ArtifactID, Step: gate.Step.OrSpec(), Version: gate.LatestVersion, Generation: issue.Generation}, e.now())
	return err
}

func (e *Engine) tellArtifactOpening(ctx context.Context, tx pgx.Tx, gate, updated record.DesignGate, fact intake.DispatchArtifact,
	carried, withApproval bool) error {
	key := gate.Issue
	version, review, actor := fact.Version, fact.Mark, fact.Actor.Name()
	if !withApproval {
		version, review, actor = updated.LatestVersion, record.EventMark{}, ""
		if approval := updated.ApprovedByPerson(); approval != nil {
			version, review = approval.Version, approval.Mark
		}
	}
	notice := e.designApproved(record.Notice{Kind: "design-approved", Version: version, Actor: actor, Ref: stepRef(key, gate.Step), Review: review, Artifact: gate.ArtifactID})
	if carried {
		var reason string
		if withApproval {
			reason = fmt.Sprintf("a human approved %s's spec document at version %d, which opens the gate %s carried; any child waiting on it starts", fact.Key, fact.Version, key)
		} else {
			reason = fmt.Sprintf("Dispatch reports the approval of %s's spec document current for version %d, which opens the gate %s carried; any child waiting on it starts",
				fact.Key, updated.LatestVersion, key)
		}
		notice = record.Notice{Kind: "carried-gate-opened", Version: version, Actor: actor, Ref: stepRef(fact.Key, gate.Step), Reason: reason}
	}
	opening := Decision{Kind: record.DecisionDesignApproved, Step: gate.Step, Artifact: gate.ArtifactID, Version: version, Mark: review}
	if SupersedingApproval(&updated, e.gatesStep(gate.Step), opening) != nil {
		e.logOnCommit(ctx, "workflow: an opening whose approval is no longer the person's word is not told", "issue", key,
			"step", gate.Step.OrSpec(), "artifact", gate.ArtifactID, "event", fact.Kind, "version", version)
		return nil
	}
	return e.notice(ctx, tx, key, notice)
}

const ownsTheWork = "You now own this work: your goal is to deliver it as fast as you can without compromising the spec's goals."

func (e *Engine) designApproved(notice record.Notice) record.Notice {
	notice.Reason = strings.TrimSpace(notice.Reason + " " + ownsTheWork)
	return notice
}

func artifactReview(step record.DesignStep, fact intake.DispatchArtifact) Decision {
	return Decision{Kind: record.DecisionDesignChangesRequested, Step: step, Artifact: fact.ArtifactID, Version: fact.Version, Mark: fact.Mark}
}

func (e *Engine) tellGateMoved(ctx context.Context, tx pgx.Tx, key string, step record.DesignStep,
	document string, approved, version int, open bool, onBasis []record.DesignGate, read *record.NewsFacts) error {
	root, err := e.store.Issue(ctx, tx, key)
	if err != nil || root == nil {
		return err
	}
	if !open {
		if err := e.store.CloseOpenings(ctx, tx, root.Tree); err != nil {
			return err
		}
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, root.Tree); err != nil || lingers {
		return err
	}
	members, err := e.store.TreeIssues(ctx, tx, root.Tree)
	if err != nil {
		return err
	}
	project, err := claim.ProjectToken(root.Project)
	if err != nil {
		return err
	}
	memberKeys := make([]string, len(members))
	for i, member := range members {
		memberKeys[i] = member.Key
	}
	runs, err := e.store.OpenRuns(ctx, tx, memberKeys)
	if err != nil {
		return err
	}
	unnamable := e.logUnnamable(ctx, "workflow: the design gate moved and this holder could not be named, so it is not told",
		"tree", root.Tree, "step", string(step), "version", version, "open", open)
	recipients := make([]roleRecipient, 0, len(members)+1)
	for _, member := range members {
		for _, running := range OpenStepsOf(member) {
			to := roleRecipient{issue: member.Key, role: running.Role, row: member.Key, agent: running.RunsAsAgent}
			if to.worker, err = StepWorker(project, member.Key, running, runs); err != nil {
				if err := unnamable(to, err); err != nil {
					return err
				}
				continue
			}
			if to.agent != "" {
				to.agent = tokenAgent(to.worker)
			}
			recipients = append(recipients, to)
		}
	}
	recipients = append(recipients, roleRecipient{issue: root.Tree, role: claim.RoleArchitect, row: root.Tree})
	addressed, err := e.addressRoles(ctx, tx, root.Project, recipients, unnamable, runs)
	if err != nil {
		return err
	}
	if !open {
		closed := gateClosedSentence(root.Tree, step, document, version, false)
		mergerClosed := gateClosedSentence(root.Tree, step, document, version, true)
		for _, to := range addressed {
			body := closed
			if to.role == claim.RoleMerger {
				body = mergerClosed
			}
			if err := e.enqueue(ctx, tx, to.issue, record.RoleMessage{Role: string(to.token), Body: body}); err != nil {
				return err
			}
		}
		e.logOnCommit(ctx, "workflow: the design gate moved and every phase worker of the tree and the root's architect are told", "issue", key, "tree", root.Tree,
			"step", string(step), "version", version, "open", open, "told", len(addressed))
		return nil
	}
	var facts record.NewsFacts
	if read != nil && root.Tree == key {
		facts = *read
	} else if facts, err = record.TreeNewsFacts(ctx, e.store, tx, e.cfg.Steps, root.Tree); err != nil {
		return err
	}
	owed := record.OwedNews(facts)
	opened := gateOpenedMessage(root.Tree, step, document, approved, version, onBasis)
	messages, byNews := 0, 0
	for _, to := range addressed {
		audience := record.AudienceHolder
		if to.role == claim.RoleArchitect {
			audience = record.AudienceArchitect
		}
		way := openingDelivery(owed, facts.Told, to.issue, audience, to.agent, opened, step, approved)
		if err := e.store.SettleOpening(ctx, tx, to.issue, audience, to.agent, way.byNews); err != nil {
			return err
		}
		if way.byNews {
			byNews++
			continue
		}
		if err := e.enqueue(ctx, tx, to.issue, record.RoleMessage{Role: string(to.token), Body: way.message}); err != nil {
			return err
		}
		messages++
	}
	var owedByNews []record.Issue
	for _, member := range members {
		if member.Phase == phase.Accepting && !claim.IsTreeRoot(member.Key, member.Tree) &&
			openingDelivery(owed, facts.Told, member.Key, record.AudienceHolder, acceptingStepAgent(member), opened, step, approved).byNews {
			owedByNews = append(owedByNews, member)
		}
	}
	settled, err := e.settleChildArchitectOpenings(ctx, tx, *root, members, owedByNews)
	if err != nil {
		return err
	}
	byNews += settled
	e.logOnCommit(ctx, "workflow: the design gate moved and every phase worker of the tree and the root's architect are told", "issue", key, "tree", root.Tree,
		"step", string(step), "version", version, "open", open, "told", messages)
	if byNews > 0 {
		e.logOnCommit(ctx, "workflow: the opening is owed to each phase worker and each architect owed news, and the task carrying their news tells it",
			"issue", key, "tree", root.Tree, "step", string(step), "version", version, "holders", byNews)
	}
	return nil
}

func gateOpenedMessage(tree string, step record.DesignStep, document string, approved, current int, onBasis []record.DesignGate) string {
	var body strings.Builder
	fmt.Fprintf(&body, "The design gate of %s opened: ", tree)
	if !slices.ContainsFunc(onBasis, func(gate record.DesignGate) bool { return gate.Step.OrSpec() == step }) {
		fmt.Fprintf(&body, "a person approved version %d of its %s document (%s)", approved, step, document)
		if approved < current {
			fmt.Fprintf(&body, ", which Dispatch reports current for version %d", current)
		}
		body.WriteString(", and ")
	}
	body.WriteString("every step the deployment gates now stands open")
	if len(onBasis) == 0 {
		body.WriteString(", so the design you are working to is the approved one")
	}
	body.WriteString(". A merge the closed gate held is released.")
	for _, gate := range onBasis {
		body.WriteString(" " + basisSentence(gate))
	}
	return body.String()
}

func basisSentence(gate record.DesignGate) string {
	return fmt.Sprintf("The %s step stands open on an ancestor's approval: %s. No person approved version %d of its %s document (%s).",
		gate.Step.OrSpec(), basisApproval(gate), gate.LatestVersion, gate.Step.OrSpec(), gate.ArtifactID)
}

func basisApproval(gate record.DesignGate) string {
	return fmt.Sprintf("a person's approval of %s stands for its version %d", documentOf(gate.Basis.Issue, gate.Step.OrSpec()), gate.Basis.Version)
}

func namesBasisApproval(named string, gate record.DesignGate) bool {
	return named == basisApproval(gate) ||
		named == fmt.Sprintf("a person approved version %d of %s", gate.Basis.Version, documentOf(gate.Basis.Issue, gate.Step.OrSpec()))
}

func basisStepsOf(steps []record.DesignStep, gates map[record.DesignStep]record.DesignGate) []record.DesignGate {
	var onBasis []record.DesignGate
	for _, step := range (record.TreeGate{Steps: steps, Rows: gates}).Required() {
		if gate, ok := gates[step]; ok && gate.OnBasis() {
			onBasis = append(onBasis, gate)
		}
	}
	return onBasis
}

func (e *Engine) settleChildArchitectOpenings(ctx context.Context, tx pgx.Tx, root record.Issue,
	members, owedByNews []record.Issue) (int, error) {
	if len(owedByNews) == 0 {
		return 0, nil
	}
	project, err := claim.ProjectToken(root.Project)
	if err != nil {
		return 0, err
	}
	tree := record.TreeByKey(members)
	runs, err := record.ArchitectRuns(ctx, e.store, tx, project, tree)
	if err != nil {
		return 0, err
	}
	settled := 0
	for _, member := range owedByNews {
		if record.OwningIssue(project, tree, member, false, runs) == root.Tree {
			continue
		}
		if err := e.store.SettleOpening(ctx, tx, member.Key, record.AudienceHolder, acceptingStepAgent(member), true); err != nil {
			return 0, err
		}
		settled++
	}
	return settled, nil
}

func acceptingStepAgent(member record.Issue) claim.Agent {
	if at := member.RunningAt(phase.Accepting); len(at) > 0 {
		return at[0].RunsAsAgent
	}
	return ""
}

type openingWay struct {
	byNews  bool
	message string
}

func openingDelivery(owed record.TreeNews, told []record.DesignTold, issue string, audience record.DesignAudience, agent claim.Agent,
	opened string, step record.DesignStep, version int) openingWay {
	took, known := record.ToldRow(told, issue, audience, agent).Took(step)
	if audience == record.AudienceArchitect {
		switch {
		case owed.ArchitectOwed():
			return openingWay{byNews: true}
		case known && took >= version:
			return openingWay{message: fmt.Sprintf("%s Nothing the tree holds changed since version %d, which you took.", opened, took)}
		}
		return openingWay{message: opened}
	}
	if _, owes := owed.MemberOf(issue, agent); owes {
		return openingWay{byNews: true}
	}
	if reason := owed.Untold[issue]; known && (reason == record.UntoldTaken || reason == record.UntoldNotConcerned) {
		return openingWay{message: opened + " " + nothingChangedSince(took)}
	}
	return openingWay{message: opened}
}

func nothingChangedSince(took int) string {
	return fmt.Sprintf("Nothing your issue holds changed since version %d, which your phase took.", took)
}

func gateClosedSentence(tree string, step record.DesignStep, document string, version int, merger bool) string {
	end := "Your phase goes on; a merger that has not started waits until every gated step stands open again."
	if merger {
		end = "Your phase goes on."
	}
	return fmt.Sprintf("The design gate of %s closed: version %d of its %s document (%s) is with its reviewer, "+
		"so the design you are working to may change. %s", tree, version, step, document, end)
}

func (e *Engine) putGateTold(ctx context.Context, tx pgx.Tx, gate record.DesignGate, version int) error {
	gate.ToldOpen = record.ToldOpenAfter(record.ToldStanding(gate), gate)
	step := gate.Step.OrSpec()
	gates, err := e.store.GatesOf(ctx, tx, gate.Issue)
	if err != nil {
		return err
	}
	released := record.TreeGate{Steps: e.cfg.Steps, Rows: gates}.EverOpened()
	stood := e.standingGateTold(gates)
	before, held := gates[step]
	if err := e.store.PutGate(ctx, tx, gate); err != nil {
		return err
	}
	gates[step] = gate
	if !released && (record.TreeGate{Steps: e.cfg.Steps, Rows: gates}).ToldOpen() {
		if err := e.store.BaselineTold(ctx, tx, gate.Issue, gate.Issue, e.now()); err != nil {
			return err
		}
	}
	stands := e.standingGateTold(gates)
	due, facts, err := e.newsDue(ctx, tx, before, held, gate, stands && !stood)
	if err != nil {
		return err
	}
	if due {
		if err := record.QueueDesignNews(ctx, e.store, tx, gate.Issue, e.now()); err != nil {
			return err
		}
	}
	if stands == stood {
		return nil
	}
	var onBasis []record.DesignGate
	if stands {
		onBasis = basisStepsOf(e.cfg.Steps, gates)
	}
	return e.tellGateMoved(ctx, tx, gate.Issue, step, gate.ArtifactID, approvedNamed(gate, version), version, stands, onBasis, facts)
}

func (e *Engine) newsDue(ctx context.Context, tx pgx.Tx, before record.DesignGate, held bool, after record.DesignGate, opened bool) (bool, *record.NewsFacts, error) {
	switch {
	case record.DigestOwed(after):
		return false, nil, nil
	case e.gatesStep(after.Step.OrSpec()) && raisesApproval(before, held, after):
		return true, nil, nil
	case after.Verdict == nil:
		return opened, nil, nil
	case !opened && !(held && record.DigestOwed(before)):
		return false, nil, nil
	}
	facts, err := record.TreeNewsFacts(ctx, e.store, tx, e.cfg.Steps, after.Issue)
	if err != nil {
		return false, nil, err
	}
	owed := record.OwedNews(facts)
	return len(owed.Members) > 0 || owed.ArchitectOwed(), &facts, nil
}

func approvedNamed(gate record.DesignGate, version int) int {
	if gate.Verdict == nil || gate.OnBasis() {
		return version
	}
	if approval := gate.ApprovedByPerson(); approval != nil && approval.Version < version {
		return approval.Version
	}
	return version
}

func approvedAtWords(gate record.DesignGate) string {
	current := gate.LatestVersion
	if gate.Verdict != nil && !gate.OnBasis() {
		current = gate.Verdict.Version
	}
	if approved := approvedNamed(gate, current); approved < current {
		return fmt.Sprintf("at version %d, which Dispatch reports current for version %d,", approved, current)
	}
	return fmt.Sprintf("at version %d", current)
}

func (e *Engine) putGatePublished(ctx context.Context, tx pgx.Tx, key string, gate record.DesignGate, version int) error {
	before, err := e.store.GatesOf(ctx, tx, key)
	if err != nil {
		return err
	}
	if err := e.putGateTold(ctx, tx, gate, version); err != nil {
		return err
	}
	return record.PublishChangedGates(ctx, e.store, tx, e.cfg.Steps, key, before, e.now())
}

func raisesApproval(before record.DesignGate, held bool, after record.DesignGate) bool {
	switch {
	case after.ApprovedVersion == nil:
		return false
	case !held || before.ArtifactID != after.ArtifactID || before.ApprovedVersion == nil:
		return true
	}
	return *after.ApprovedVersion > *before.ApprovedVersion
}

func (e *Engine) standingGateTold(gates map[record.DesignStep]record.DesignGate) bool {
	_, held := classify.StandingGateTold(e.cfg.Steps, gates)
	return !held
}

func (e *Engine) tellChangesOnce(ctx context.Context, tx pgx.Tx, step record.DesignStep, fact intake.DispatchArtifact, recorded bool) error {
	issue, err := e.store.Issue(ctx, tx, fact.Key)
	if err != nil || issue == nil {
		return err
	}
	byResume := issue.AwaitingPerson() && placedAfter(*issue, fact.Mark) &&
		(recorded || issue.Awaiting.AnsweredBy == record.AnsweredByChanges && answeredAct(issue.Awaiting.AnsweredDetail) == changesDetail(fact.Version, fact.Reason))
	if byResume {
		e.logOnCommit(ctx, "workflow: a changes request on a root waiting on a person is named by its resume, not by a notice",
			"issue", fact.Key, "version", fact.Version)
		if err := e.store.KeepIssue(ctx, tx, *issue); err != nil {
			return err
		}
	}
	return e.tellChanges(ctx, tx, fact.Key, step, fact.ArtifactID, fact.Version, fact.Reason, fact.Actor.Name(), fact.Mark, !byResume)
}

func (e *Engine) placeable(ctx context.Context, tx pgx.Tx, key string, fact intake.DispatchArtifact) (bool, error) {
	if fact.Kind != intake.DispatchArtifactChangesRequested {
		return true, nil
	}
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return true, err
	}
	if unplaceable(*issue, fact.Mark) {
		e.logOnCommit(ctx, "workflow: a changes request with no sequence cannot be placed against a root's wait, and is neither told nor recorded",
			"issue", key, "version", fact.Version, "since_seq", issue.Awaiting.Since.Seq)
		return false, nil
	}
	return true, nil
}
