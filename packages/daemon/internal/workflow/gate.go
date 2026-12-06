package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// gatesStep says whether a person must approve step's document before the tree works: a step the
// deployment gates, or the one that joins the tree whose root registers it (record.TakesStep:
// criteria, under a deployment that gates spec and not criteria). It reads no rows, so the step
// being registered counts as gated in its own registration: a rule over the tree's rows
// (record.TreeSteps) would find no criteria row before the registration writes one, approve it at
// once (gateRegistered's ungated branch), and let the spec's approval alone open a tree whose
// Verification document a person has still to approve. The two answers are the same rule, since a
// criteria row exists only by such a registration. A row of any other step is kept and holds
// nothing: its registration opens it at once and no artifact event moves it (artifactIgnored).
func (e *Engine) gatesStep(step record.DesignStep) bool {
	return record.TakesStep(e.cfg.Steps, step)
}

// gateOfDocument is the gate of gates registered on document, nil when none is: the row an event
// of that document names. Each step binds to a document of its own, so at most one row answers.
func gateOfDocument(gates map[record.DesignStep]record.DesignGate, document string) *record.DesignGate {
	for _, gate := range gates {
		if gate.ArtifactID == document {
			return &gate
		}
	}
	return nil
}

// gateRegistered records the gate an architect registered for its root, and logs it. The row it
// writes is the one of the step the registration names, which register_gate bound to the document
// it carries. On a step no person approves (gatesStep) it is approved at once, whatever the gate
// held before; a criteria row a deployment that gates spec and not criteria takes is written
// closed, like a gated step's, and holds the tree from then on. Once every step the tree is gated
// on is open the registration advances the admitted tree. What register_gate read of Dispatch's
// approval travels with the registration, so a person's review given before the architect
// registered is applied here: an approval of the latest version (ApprovedVersion) records the gate
// open, and the root starts the first step of its plan (gateOpened; planning on today's default
// steps), keeping its slot unless it waits on another issue (blockers.waitsOf), since the gate has
// now opened; a changes request on it (ChangesRequestedVersion) records it closed with the
// architect told, unless the gate already records that same review as told, and the root keeps its
// slot at admitted to revise. The architect is told the version the gate opened at, which an
// approval carried to a later version makes the later one, and is not told it again when the gate
// of that document was already open at that version.
//
// A read that carries Dispatch's verdict (fact.DigestOwed, dispatch://INFRA-6065 R3 and R5) is
// applied as one fact of the document to the row of it the record holds (registeredVerdict): the
// approval Dispatch shows records its own version as approved, whatever the latest version, and
// the gate opens on the verdict at the latest version; a read that owes the digest of a newer
// version raises the latest version, opens nothing and leaves the standing last told as it
// was. Whether the registration tells an opening reads that told standing (record.ToldStanding): a
// step told open before it, which no basis holds, was already open, whatever version the verdict
// moved it to, so a registration across a prose edit tells nobody.
//
// The approval request the registration's read found open is mirrored as the read found it
// (mirrorRegisteredRequest), before anything decides whether the registration changes the gate:
// the row is the request's, not the gate's, and its write is fenced by the sequence the read began
// at, so a registration that changes no gate still records what its read saw, and an older one
// rolls nothing back. When that row, an approval request of the registered document, then stands
// open on the person's turn as the read left it and the gate the registration leaves is closed and
// armed, the registration is the architect handing the spec to the person, so it declares that
// hand-back at the sequence its read began at (fact.Since), whatever the root's last handout: it
// is a live call, made in the architect's turn (declareRegistration). One whose request Dispatch
// shows waiting on the agent (RequestWaitsOnAgent: a reply or a newer version since the request)
// hands nothing back, since the person is not asked to act. Whether the root then waits on the
// person is admission's next pass (ReconcileAwaiting).
//
// A root already waiting on that gate — its architect, still in the turn the wait began in,
// registered the version anew — is answered by what the read found (answerRegisteredGate), since
// the live event and the gate seed that follow find the gate as the registration left it and
// answer nothing. A changes request whose answer resumes the root with a task naming it is not
// told as well, and one the read shows with no sequence, on a root waiting from a sequenced start,
// is neither told nor recorded as told (unplaceable): its sequenced event, still to come, decides
// whether it answers the wait or reaches the architect.
//
// A registration on a basis (fact.Basis, dispatch://INFRA-3320 R1 to R3) rests the step on an
// ancestor's approval rather than on a person's approval of the root's own document, which
// register_gate found absent at this version, with no changes request as the newest review: what
// that read shows of the root's own document opens and closes nothing here. register_gate read the
// ancestor outside any transaction, so the registration reads it again here before it writes
// anything (acceptedBasis): an ancestor accepted since, by a sign-off or a close_root this fact's
// lock ordered before it, refuses the registration as register_gate refuses one, recording
// nothing. The engine stamps the basis with its own time of the registration, or keeps the first
// one's where the step already stands on that basis (registeredBasis). An approved basis writes
// the row open (record.OpenOnBasis), so the tree starts as after a person's approval at that
// version, and answers a root waiting on that gate as such an approval does; a pending one writes
// it closed on the ancestor's open request (record.PendOnBasis) and declares no hand-back, so the
// root keeps its slot, its phase and any wait it holds. What each tells, and to whom, is
// tellRegisteredBasis's. A registration with no basis writes a row with none, so it ends any
// basis the step stood or waited on: the step waits for a person's approval of the root's own
// document, as it did before the basis (R3).
//
// A root out of the workflow, or whose tree lingers (record.Stopped, of the root as this
// transaction reads it), takes no basis, standing or pending: the registration drops the basis
// before anything reads it, so it refuses nothing and is written as one with no basis. Its
// architect can still be in the turn its leave suspends, so its registration can land after the
// leave, which told the ancestor's architect that the root left and ended any wait of its steps
// on an ancestor's request (leaveBases). A basis taken then would tell that architect the root
// rests on it again, post the basis on the root's issue, and open the step, or let a later
// approval open it, on a root nobody runs (R3, R8). The fact is a copy, so the drop is this
// registration's alone.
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
	// The row the registration writes is the step's, and the step is register_gate's, which
	// resolved it against the deployment's list and bound it to the document (api's
	// gateRegister). A fact naming no step is of the spec step, as a row naming none is
	// (record.Store.PutGate). A step whose row holds another document — a carried root's, whose
	// architect registers this issue's own — is registered afresh.
	step := fact.Step.OrSpec()
	held, registered := gates[step]
	var stored *record.DesignGate
	if registered && held.ArtifactID == fact.ArtifactID {
		stored = &held
	}
	// A step no person approves (gatesStep) asks no person: its registration opens it at once, as
	// every registration did under `gates.design: off`, and no artifact event moves it
	// (artifactIgnored). A criteria row a deployment that gates spec and not criteria takes is
	// gated from this, its first write.
	ungated := !e.gatesStep(step)
	sameDocument := stored != nil
	// The view fact is what this registration read of the root's documents (R4), so each
	// registration of the spec step writes it, whatever the gate does with the registration.
	if err := e.recordViewOf(ctx, tx, issue, step, fact.ViewOf); err != nil {
		return intake.Result{}, err
	}
	// The version the gate is registered at is the newest either side knows of: the caller's, or
	// Dispatch's latest as register_gate's read found it (register_gate refuses a caller's version
	// above Dispatch's). A same-document registration older than the gate's newest observation (a
	// later artifact event applied first) changes nothing, so it neither rolls the gate back nor
	// drops the changes request recorded as told; it still queues the gate seed at the gate's
	// version, whose read of Dispatch catches a review whose own event was lost, and which resets a
	// gate recorded above the version Dispatch holds (gateAboveDispatch). With the design gate off
	// neither early return applies: the registration approves the gate whatever it held.
	version := max(fact.Version, fact.DispatchVersion)
	if !ungated && sameDocument && stored.LatestVersion > version {
		e.logOnCommit(ctx, "workflow: a registration whose read predates the gate's newest version changes nothing", "issue", issue.Key,
			"artifact", fact.ArtifactID, "version", version, "gate_version", stored.LatestVersion)
		return intake.Result{}, e.enqueue(ctx, tx, fact.Issue, record.GateSeed{ArtifactID: fact.ArtifactID, Step: step, Version: stored.LatestVersion, Generation: issue.ArchitectGeneration()})
	}
	// A review the daemon applied at this version after the registration's read began is newer
	// than anything that read could show: the person acted after it. The gate keeps it, so a read
	// that predates a told changes request does not tell the architect again, and one that predates
	// an approval does not close the gate the approval opened.
	if !ungated && sameDocument && classify.ReviewAfter(*stored, version, fact.Since) {
		e.logOnCommit(ctx, "workflow: a registration read Dispatch before the review the gate already holds", "issue", issue.Key,
			"artifact", fact.ArtifactID, "version", version, "open", classify.DesignGateOpen(*stored), "since_seq", fact.Since.Seq)
		return intake.Result{}, e.enqueue(ctx, tx, fact.Issue, record.GateSeed{ArtifactID: fact.ArtifactID, Step: step, Version: version, Generation: issue.ArchitectGeneration()})
	}
	basis := e.registeredBasis(fact, ungated, stored, version)
	// A row that joins a tree its gate has already released — the Verification document an
	// architect registers as criteria once the spec opened the tree — did not hold that release,
	// so it is written as ever opened (record.DesignGate.EverOpened): the tree still reads as
	// released (record.TreeGate.EverOpened) while the new row holds its gate closed. The rows are
	// read before this one exists, so a row registered before the first opening finds the tree
	// never opened and is written as never opened, and holds that answer until a person approves
	// it. Any other row's mark is the one it already holds, which the write keeps
	// (record.Store.PutGate).
	gate := record.DesignGate{Issue: fact.Issue, Step: step, ArtifactID: fact.ArtifactID, LatestVersion: version,
		EverOpened: record.TreeGate{Steps: e.cfg.Steps, Rows: gates}.EverOpened()}
	// An approval of an older version the gate of this document holds is kept, as a version event
	// keeps it (classify.ApplyDesignGateEvent): a late changes request it answered stays answered.
	// It is the person's approval the gate holds (ApprovedByPerson), never the version a basis
	// opened the step at, which no person approved.
	if sameDocument {
		if kept := stored.ApprovedByPerson(); kept != nil && kept.Version < version {
			gate.ApprovedVersion, gate.ApprovedMark = &kept.Version, kept.Mark
		}
	}
	// The approval the gate already holds at that version, read again, keeps the fuller mark, so a
	// read that gave only its time never takes the sequence the live event gave.
	mark := fact.ApprovedMark
	if sameDocument {
		if approved := stored.ApprovedByPerson(); approved != nil && approved.Version == fact.ApprovedVersion && approved.Mark.Same(mark) {
			mark = mark.Merged(approved.Mark)
		}
	}
	changesRequested := false
	// Who reviewed, named on the design-approved notice the registration sends: the person whose
	// approval the registration carries, and no person under gates.design off, which opens the gate
	// whatever Dispatch shows.
	var reviewer string
	switch {
	case ungated:
		gate = classify.ApplyDesignGateEvent(gate, classify.DesignGateApproved, version, record.EventMark{})
	case fact.DigestOwed != nil:
		gate = registeredVerdict(gate, stored, fact, version, mark)
		// The standing told before the registration: the record's row of this document, else the
		// read's row, which entered hash mode at the version registered.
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
		// The told standing is set after the basis move, by its one write rule: a basis that
		// opens the step at the version registered is told open at once, also while a digest is
		// owed, and otherwise an owed digest leaves what was told as it was.
		gate.ToldOpen = record.ToldOpenAfter(told, gate)
	// register_gate recorded a basis only where no person approved the root's own document at
	// this version and its newest review is no changes request, so what its read shows of that
	// document opens and closes nothing here: an approval there is no person's.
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
	// A registration whose read predates a review the live event already told keeps that record,
	// whatever version it was told at: it rebuilds the gate from Dispatch, and the gate seed or a
	// late live event that follows may carry the same review again. A read that carries the
	// verdict was applied over that record already (registeredVerdict).
	if !record.ToldStanding(gate) && sameDocument && stored.ToldChangesVersion != nil {
		gate = classify.RecordChangesTold(gate, *stored.ToldChangesVersion, stored.ToldChangesReason, stored.ToldChangesMark)
	}
	// The changes request the read shows is the review its live event carries, so it meets a root
	// waiting on a person by the same rules (applyArtifact): unplaceable, it is neither told nor
	// recorded as told; placed after the wait began, it is named by the resume task alone, whether
	// it answered the wait or another act did (tellChangesOnce).
	review := intake.DispatchArtifact{Key: fact.Issue, ArtifactID: fact.ArtifactID, Kind: intake.DispatchArtifactChangesRequested,
		Version: gate.LatestVersion, Reason: fact.ChangesReason, Mark: fact.ChangesRequestedMark, Actor: fact.ReviewedBy}
	answered, err := e.answerRegisteredGate(ctx, tx, fact, gate, changesRequested)
	if err != nil {
		return intake.Result{}, err
	}
	tell := false
	if changesRequested && !unplaceable(*issue, fact.ChangesRequestedMark) {
		// The gates as the record held them before this registration are asked whether an
		// approval of this document followed the review (SupersedingApproval): one did, and the
		// person's word is that approval, so the request is recorded and told to nobody.
		tell = !classify.DesignGateChangesTold(gate, gate.LatestVersion, fact.ChangesReason, fact.ChangesRequestedMark) &&
			SupersedingApproval(gateOf(gates, step), e.gatesStep(step), Decision{Kind: record.DecisionDesignChangesRequested, Step: step,
				Artifact: fact.ArtifactID, Version: fact.ChangesRequestedVersion, Mark: fact.ChangesRequestedMark}) == nil
		gate = classify.RecordChangesTold(gate, gate.LatestVersion, fact.ChangesReason, fact.ChangesRequestedMark)
	}
	if err := e.putGateTold(ctx, tx, gate, gate.LatestVersion); err != nil {
		return intake.Result{}, err
	}
	// The registration is the path that binds a step to a document, so it is the one that most
	// often moves the issue's pairs; a re-registration of the document the step already names
	// queues nothing (record.PublishChangedGates). Its read of the issue's gates is made after
	// the write in this transaction, so the set it publishes is the one the registration leaves.
	if err := record.PublishChangedGates(ctx, e.store, tx, e.cfg.Steps, fact.Issue, gates, e.now()); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: design gate registered", "issue", issue.Key, "artifact", fact.ArtifactID, "step", step,
		"version", version, "open", classify.DesignGateOpen(gate), "changes_requested", changesRequested, "gated_steps", e.cfg.Steps)
	if err := e.enqueue(ctx, tx, fact.Issue, record.GateSeed{ArtifactID: fact.ArtifactID, Step: step, Version: version, Generation: issue.ArchitectGeneration()}); err != nil {
		return intake.Result{}, err
	}
	if err := e.declareRegistration(ctx, tx, *issue, fact, request, gate); err != nil {
		return intake.Result{}, err
	}
	// The step was already open at this version: a registration that read the same again, whose
	// opening the architect was told of then. One that stood on this same basis also had its
	// basis recorded on the root's issue then. In hash mode a step no basis holds that was told
	// open before was already open at whatever version: Dispatch's verdict carried its approval
	// to the version registered, and only a change of the standing told is told.
	alreadyOpen := sameDocument && record.ToldStanding(*stored) &&
		(stored.LatestVersion == gate.LatestVersion || gate.Verdict != nil && gate.Basis == nil)
	var before *record.DesignGate
	if registered {
		before = &held
	}
	if err := e.tellRegisteredBasis(ctx, tx, *issue, before, gate, alreadyOpen && sameBasis(stored.Basis, gate.Basis)); err != nil {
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
	// The gate of this document was already open at this version: the architect was told then, so
	// the registration tells it nothing again. A root waiting on a person is told by its resume,
	// which says how its spec stands (answerOpenGates), so it gets no notice now as well. This
	// path writes nothing about a slot: a root keeps the row it was started with through its
	// whole wait (record.KeepsSlot), so its resume takes no new one (admit's slotFor), and where
	// it stands in the line is the `waitingLine` on its own state, which the projection writes
	// (api.WaitingLineView). An architect reads the rule in its role prompt,
	// packages/daemon/internal/prompts/roles/architect-root.md. The members
	// the opening releases are started by admission's own pass over this same fact, which gives
	// each the slot its first phase needs (record.Waiting's LineFirstPhase).
	switch {
	case issue.AwaitingPerson():
		e.logOnCommit(ctx, "workflow: a root waiting on a person is told its open gate by its resume", "issue", issue.Key, "version", gate.LatestVersion)
	case !alreadyOpen:
		if err := e.tellOpened(ctx, tx, fact.Issue, gate, reviewer); err != nil {
			return intake.Result{}, err
		}
	default:
		e.logOnCommit(ctx, "workflow: a registration of a gate already open at its version tells the architect nothing", "issue", issue.Key, "version", gate.LatestVersion)
	}
	return intake.Result{}, nil
}

// registeredVerdict is the row a registration of the root's own document writes when its read
// carries Dispatch's verdict (fact.DigestOwed, dispatch://INFRA-6065 R3): the read applied as one
// fact of the document (classify.ApplyGateFact) to the row of that document as the record holds it
// (stored), or, for a document the step did not hold, to built, the row at the version registered
// that holds nothing. The record's row lends its latest version, the person's approval it holds,
// the changes request it records as told, its verdict and the standing it last told, so a read
// that owes the digest of a newer version raises the latest version and leaves what was told as it
// was, and a verdict it gives is ordered against the verdict the row holds. The read records the
// approval Dispatch shows (fact.ApprovedVersion, at mark, whatever the latest version), else a
// changes request of the version registered, else neither.
//
// A row a basis held lends the standing that basis told as any other row lends its own, though the
// row this builds holds no basis: the basis the registration names is set over it all the same,
// since record.OpenOnBasis and record.PendOnBasis read whether the person's own approval holds the
// step, never the standing told, and gateRegistered sets the told standing after the basis move
// (record.ToldOpenAfter).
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

// tellChanges tells key's architect a changes request on artifact at version, once per review: in
// the notice's own transaction it marks the review processed under its issue, generation, document,
// version and place in the issue's Dispatch event log, and a review already marked is told nothing.
// The place is Dispatch's time of the review, which every carrier has (the live event's created_at
// and the approval read's at are one transaction's now()), else its sequence; the told record holds
// only the newest review, so it alone cannot recognise a request a later review replaced. A new
// generation is told the request again, as its architect was not.
//
// The notice is work the daemon hands the running architect, so it is a handout whatever slot the
// root holds: the cap counts the issues the daemon has started, and a root whose gate has opened
// once keeps the row it was started with while its architect revises the spec (record.KeepsSlot),
// except while it waits on another issue — an unfinished blocked_by link, or under an open gate an
// open child of its own — when it has given that row back (blockers.waitsOf, admit's
// releaseSlotsForWaits) and is told the request all the same. What that architect handed back at
// or before the review is part of the spec it is now asked to revise, and only a hand-back after
// the review starts the next wait (record.Store.TakeInThrough). A hand-back newer than the
// review, applied first, still stands.
// A review with no sequence cannot be placed, so it takes in everything the record holds
// (record.Store.StartHandout), as the notice did before hand-backs were placed.
//
// With notify false the review is marked processed and nothing is sent: a root waiting on a person
// has the review named by the task that resumes it, and the mark keeps a redelivery after that
// resume from telling it again. reviewer is the person who asked the changes, named on the notice:
// the decision a parked tree's undelivered notice carries goes to the controller (the outbox's
// parkDecision), which needs to know who made it.
//
// Before anything is marked or sent, the gates as the record holds them now are asked whether an
// approval of the document followed the review (SupersedingApproval), whichever path carried the review
// here: one did, and the review is not the person's word any more, so it is neither told nor
// marked; the processed mark stays the second guard, against telling one review twice. The
// notice this queues is asked again at its delivery (the daemon's readNoticeTree), since an
// approval can follow while the row waits for its architect.
func (e *Engine) tellChanges(ctx context.Context, tx pgx.Tx, key string, step record.DesignStep, artifact string, version int, reason, reviewer string, mark record.EventMark, notify bool) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return err
	}
	gates, err := e.store.GatesOf(ctx, tx, key)
	if err != nil {
		return err
	}
	if superseded := SupersedingApproval(gateOf(gates, step), e.gatesStep(step), Decision{Kind: record.DecisionDesignChangesRequested, Step: step,
		Artifact: artifact, Version: version, Mark: mark}); superseded != nil {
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

// unplaceable says whether an act or review at mark cannot be placed against root's wait: the root
// waits from a sequenced start and the mark has no sequence (a read of a Dispatch that predates
// it). It is the one placement rule every answer of a wait and every changes notice read (the
// wait's start carries the hand-back's time too, for display, and a time is no placement): such a
// review answers no wait and is neither told nor recorded as told, since its own sequenced event,
// still to come, decides whether it answers the wait or reaches the architect; acted on now, it
// would be told again by that event. An approval needs no event of its own: the open gate it
// leaves answers a question wait (answerOpenGates), and an approval that opens the gate a root
// waits on answers that gate wait wherever it is placed (answerAwaitedGate).
func unplaceable(root record.Issue, mark record.EventMark) bool {
	return root.AwaitingPerson() && root.Awaiting.Since.Seq > 0 && mark.Seq == 0
}

// placedAfter says whether mark is placed after the start of root's wait (record.EventMark.After),
// by the one placement rule (unplaceable): an unsequenced mark against a sequenced start never is.
func placedAfter(root record.Issue, mark record.EventMark) bool {
	return !unplaceable(root, mark) && mark.After(root.Awaiting.Since)
}

// answerAwaitedGate answers a root waiting on a person with an event of its spec document that
// reaches its gate, the row of gate.Issue that holds the event's document, and reports whether it
// answered one. gateUnchanged says the event changed no gate state: a review the person already
// followed with another, or an approval of a gate already open. The answer records the step of
// that row beside the document (waitAnswer.step).
//
// A root waiting on its design gate (Awaiting.GateVersion, on the document Awaiting.Artifact, whose
// events alone answer it, since another document's versions count from one) is answered by the
// person's approval or changes request of the version it waits on or a later one, and by a later
// document version, which hands the approval request back to the architect: the root resumes with
// that version recorded, keeping where its wait began. A version Dispatch recorded at or before
// the wait's start answers nothing: the architect wrote it before it handed the request back, its
// event reached the daemon late, and the person is asked to review it, so the wait moves to that
// version and goes on. A version the gate seed read from Dispatch carries no mark, and answers only
// when that read showed the request waiting on the agent (RequestWaitsOnAgent), as a newer version
// leaves it. A review of a version below the one waited on is an older review the daemon applied
// late, and answers nothing.
//
// A root waiting on its architect's question is answered by any review of its own spec that
// reaches its gate — an approval or a changes request, of the latest version or of an older one the
// daemon applied late — with no check of the version: the person has decided what the root's work
// depends on, and the resume task says how the spec stands now. A new version answers no question
// (it is the architect's own act), and neither does a carried copy's event, whose document is
// another tree's.
//
// A review Dispatch recorded at or before the wait's start answers nothing: the person gave it
// before the work was handed back to them, so it is the review the architect revised against, or
// one the gate seed or the boot catch-up re-read. Only an approval that opens the gate a root waits
// on is exempt, on purpose: a gate wait can begin after an approval whose own event was lost, and
// every later read of that approval finds the gate already open, so nothing else would answer it
// and the root would keep waiting with its gate open. An approval that changes no gate state has
// no such claim, and answers only a wait it follows.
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
	// The act that answers records the document it is of (answerWait), the event's, and a review
	// the version it is of: the one a changes request reviewed or an approval approved. A newer
	// version is no review, and records no version.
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

// moveAwaitedGate runs, for fact, a version of the document gate holds that leaves the row owing
// Dispatch's digest (record.DigestOwed), the one branch of answerAwaitedGate such a version runs
// while it owes it (dispatch://INFRA-6065 R3): a version the person is still asked to review moves
// a root's gate wait to it with no answer (waitMovedBy). Every other effect on the wait comes when
// the digest settles the version (applyArtifact).
func (e *Engine) moveAwaitedGate(ctx context.Context, tx pgx.Tx, gate record.DesignGate, fact intake.DispatchArtifact) error {
	issue, err := e.store.Issue(ctx, tx, gate.Issue)
	if err != nil || issue == nil || !issue.AwaitingPerson() || issue.Awaiting.AnsweredAt != nil || !waitMovedBy(*issue, fact) {
		return err
	}
	return e.moveWait(ctx, tx, *issue, fact)
}

// waitMovedBy says whether fact, a version of a document, moves root's wait on its gate to it with
// no answer: the wait is on that document at an older version, Dispatch recorded the version at or
// before the wait's start, and the read that carried it, if any, does not show the approval
// request waiting on the agent (RequestWaitsOnAgent). The architect wrote it before it handed the
// request back, its event reached the daemon late, and the person is asked to review it.
func waitMovedBy(root record.Issue, fact intake.DispatchArtifact) bool {
	waiting := root.Awaiting
	return waiting.GateVersion != 0 && (waiting.Artifact == "" || waiting.Artifact == fact.ArtifactID) &&
		fact.Kind == intake.DispatchArtifactVersion && fact.Version > waiting.GateVersion && !fact.RequestWaitsOnAgent && !placedAfter(root, fact.Mark)
}

// moveWait moves root's gate wait to fact's version with no answer (waitMovedBy).
func (e *Engine) moveWait(ctx context.Context, tx pgx.Tx, root record.Issue, fact intake.DispatchArtifact) error {
	e.logOnCommit(ctx, "workflow: a version the person is still asked to review moves the wait to it and answers nothing", "issue", root.Key,
		"version", fact.Version, "version_seq", fact.Mark.Seq, "since_seq", root.Awaiting.Since.Seq)
	root.Awaiting.GateVersion = fact.Version
	return e.WriteIssue(ctx, tx, root)
}

// answerVerdictOpening answers a root waiting on gate, the row of its document that Dispatch's
// verdict has just opened with no new approval (dispatch://INFRA-6065 R3), as an approval answers
// it, and reports whether it answered: a wait on that gate, at the version the verdict opened it at
// or an older one, as today's opening on a carried approval answers it. The answer names the
// approval the row holds, which the verdict reports standing, and records it as the version
// reviewed; a row that holds none names the latest version and records no version reviewed. A
// question wait is admission's to answer once every gated step is open (answerOpenGates).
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

// answerRegisteredGate answers a root waiting on a person with what the registration's read of
// Dispatch found, and reports whether it answered. register_gate reads Dispatch, so a review given
// between the architect's hand-back and that read, or a version written then whose event the daemon
// never applied, arrives with the registration: the live event and the gate seed that follow find
// the gate as the registration left it and answer nothing, so without this only another act by the
// person would resume the root. Only what Dispatch showed counts, never the version the caller
// named: a document version Dispatch shows newer than the one a gate wait waits on
// (DispatchVersion) answers it when Dispatch shows the approval request waiting on the agent
// (RequestWaitsOnAgent), as a newer version leaves it. With the request still waiting on the person,
// that version came before the request was handed back — the architect wrote it, then asked for its
// review, and its own event reached the daemon late — so it answers nothing, and the wait moves to
// it. The person's approval of Dispatch's latest version answers a gate wait whenever it was given
// (a wait can begin after an approval whose event was lost), and a question wait only when Dispatch
// recorded it after the wait began. The person's changes request answers either only when Dispatch
// recorded it after the wait began. A request Dispatch shows waiting on the agent with no newer
// version carries no author, and a session's note can put it there, so it answers nothing.
//
// A step the registration opens on an ancestor's approval (record.DesignGate.OnBasis) answers a
// gate wait as an approval of the version registered does; that approval is a place in another
// issue's event log, so it is never placed against the wait's start, and a question wait is left
// to admission's pass, which answers it once every gated step is open (answerOpenGates). A step
// that waits on an ancestor's open request is closed, and keeps the wait.
//
// A read that carries Dispatch's verdict (dispatch://INFRA-6065 R3) answers by the verdict. A gate
// it opens answers as the approval Dispatch reports standing does, whatever version that approval
// is of, since the gate opens at the latest version. While the registered step owes its digest
// (record.DigestOwed), a newer version Dispatch shows answers no wait for a person, and the wait
// does not move to it: the answer comes when the digest settles that version (applyArtifact). A
// version with the request still on the person's turn moves the wait as it does today.
//
// A registration of another document is the architect choosing a new spec for the root: a gate
// wait on the old document moves to the new one at the version Dispatch shows, and that document's
// own review answers it, since comparing versions of two documents would wait on a number the new
// one may never reach.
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
	// The version a person's approval answers at: the version approved in version mode, and in hash
	// mode the latest version, which the verdict the gate opens on is for.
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
		// An ancestor's approval opened the step: no person reviewed the root's version, so the
		// answer records no version reviewed (resumeTask asks no person's word of it).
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
	// Every act a registration answers with is of the document it registered.
	return true, e.answerWait(ctx, tx, *issue, waitAnswer{by: by, detail: detail,
		document: record.AnsweredDocument{Artifact: fact.ArtifactID, Step: gate.Step, Version: reviewed}})
}

// changesDetail is how a changes request is named to the architect it resumes: its version and the
// reason the person gave. It is display text only: the version is recorded beside it
// (record.AnsweredDocument.Version), and nothing reads it back out of the text.
func changesDetail(version int, reason string) string {
	return fmt.Sprintf("version %d: %q", version, reason)
}

// untellUnresumedChanges clears, on each gate root holds, the record that its architect was told
// a changes request placed after the start of root's wait, when root leaves the workflow before
// it resumed. The request was recorded as told because the resume task would name it
// (tellChangesOnce), whether it answered the wait or came after another act did, and that task
// was never written: a root swept for a lost label or a foreign claim, or moved out by a person,
// never resumed. Cleared, the request reaches the architect when the root is admitted anew,
// through its registration, the gate seed or the boot catch-up, rather than staying silent. Each
// step's row records the review of its own document, so each is read and cleared on its own. A
// wait the end of a step's wait on an ancestor's request answered (basisEndedWait) was answered by
// no changes request of the root's own document, so only the requests placed after its start are.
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
	// Every gate write asks the same question of the issue's pairs, this one included: these
	// writes clear a review mark and leave each step on the document it named, so the answer is
	// that nothing is published.
	err = record.PublishChangedGates(ctx, e.store, tx, e.cfg.Steps, root.Key, gates, e.now())
	return err
}

// mirrorRegisteredRequest writes the mirror row of the approval request a registration read open
// on the registered document, as the read found it: an approval request of that document, open, on
// the turn RequestWaitsOnAgent names. The read's state is written at the issue's sequence the read
// began at (fact.Since), because Dispatch's approval read gives no sequence of its own. Every event
// at or below Since is one the read reflects, so it never overwrites the read; every turn or state
// the request took between Since and the read is an event of the request itself (an opening, a
// reply, a hand-back, the ask.edited of a version that moved it, its close), which overwrites the
// read whenever it arrives, and the newest of them is the state the read showed. So once they have
// all arrived the row is the read's or newer. A fence placed above Since could instead refuse, for
// good, an event newer than the read. Only a root's asks are mirrored.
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

// gateAboveDispatch resets a gate recorded above the version Dispatch holds for its document to
// that version, and applies the review the gate seed read there. The seed reads Dispatch after the
// daemon applied every observation that moved the gate, and Dispatch's versions only rise, so a
// gate above the seed's read is one no Dispatch version ever matched: a daemon that registered the
// caller's version unchecked recorded it. Left there, every review of the document's real latest
// version would be dropped as a review of an older one. The row it resets is the one the read's
// document names. A step no person approves (gatesStep) has its reset row approved, as its
// registration would leave it; a criteria row under a deployment that gates spec and not criteria
// is reset closed, as a gated step's is. Dispatch's version is the read's latest version: a read
// that carries Dispatch's verdict (dispatch://INFRA-6065) shows the approval at its own version and
// the latest beside it (intake.DispatchArtifact.Latest). Such a read is applied whatever it shows,
// its digest fields with it, so a read of no review still gives the verdict, or owes it, at
// Dispatch's version; a read of a Dispatch that sends none applies only the review it shows. A
// carried copy stays one (record.DesignGate.Carried).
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
	// The reset keeps the step on the document it named, so the pairs stand as they were and
	// nothing is published; the question is asked of every gate write.
	if err := record.PublishChangedGates(ctx, e.store, tx, e.cfg.Steps, issue.Key, gates, e.now()); err != nil {
		return intake.Result{}, err
	}
	if !ungated && (fact.Read.Kind != intake.DispatchArtifactVersion || fact.Read.DigestOwed != nil) {
		return intake.Result{}, e.applyArtifact(ctx, tx, reset, fact.Read, false)
	}
	return intake.Result{}, nil
}

// declareRegistration declares the hand-back a registration makes (gateRegistered): when the
// request row it mirrored (request) is an approval request of the gate's document that stands open
// on the person's turn as the read left it — no event newer than the read has given it another
// turn — and the gate is closed on a step the deployment gates, it records the hand-back at the
// read's sequence (Store.Declare), whatever the root's last handout. A row an event newer than
// the read already moved is that event's to declare. A step that waits on an ancestor's open
// approval request (record.DesignGate.PendingOnBasis) declares nothing: its architect registered
// on that request rather than handing the root's own document to the person, so the root keeps
// its slot and its phase, and the wait the request of the root's own document may raise is
// admission's to read from the record as it stands (R1).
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

// gateRequestFound mirrors the approval request the boot catch-up read open on a root's
// registered document, as a registration's read is mirrored, when the mirror holds no row of that
// request: a gate a daemon of an earlier release registered, before the mirror existed, or one
// whose request the daemon never saw an event of. When the gate is closed on a step the
// deployment gates and the request waits on the person, that is the architect's hand-back of
// that document, declared at the read's sequence as a registration would declare it
// (declareRegistration), so a root already waiting on its approval at the deploy is recorded as
// waiting, keeping its slot, rather than standing at admitted until its architect registers again. A request the mirror already holds
// is the mirror's; a gate of another generation or document is left as it is.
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

// dispatchArtifact applies an artifact event to the gates registered on that document: the root
// that owns it, by whose key Dispatch sends its events, takes every event (applyArtifact), and each
// copy a hand-over carried to a child of its tree, now a root of its own (admit's readmit), takes
// only an approval, or a verdict of Dispatch, that opens it or keeps it open (copyTakes).
// register_gate refuses a document of another issue, so no other gate names it as its own. Every
// kind of event goes the same way: a review, a version, Dispatch's verdict on a version
// (artifact.digest, intake.DispatchArtifactDigest) and the gate seed's read of Dispatch, with the
// hash-gate fields each carries (dispatch://INFRA-6065).
//
// The steps of other roots that name the document as their basis, an ancestor's approval
// (dispatch://INFRA-3320), take the event first, apart from everything below (basisArtifact):
// the ancestor may be in a live tree, on the backlog, re-admitted by this very approval, or
// recorded nowhere, and a step of a root waiting on that ancestor's request opens or ends on it
// whichever it is.
//
// An artifact event comes to one of three outcomes as the handover of its root (personHandover).
// A person's approval of the primary document of a labelled root parked on the backlog or the
// icebox, whose tree is not live, is that person's handover of the root: it queues the root
// (handoverQueued), or a change of the root's status after it refuses it (handoverRefused, below).
// Every other event is no handover (handoverNone), and its gates take it as above. For a queued
// handover the daemon queues the root's todo itself, as admission does for a person's legion label
// on a root in triage (admit's queuePersonHandover): a dispatch_status row observed at the status
// the approval found, so its delivery writes nothing once the status moved, marked as a person's
// handover so that one such row at a time is pending for the issue
// (record.Store.PersonHandoverPending) — a redelivery of the event, or a second approval while the
// row waits, queues nothing, since the pending row carries the same write, and the issue's other
// status rows suppress nothing. The root's own gate takes the approval quietly (recordHandover): it
// records the version approved, so the re-admission the todo brings keeps no stale approval pair
// for the new architect's start (admit's keepStaleApproval), and it writes no notice and answers no
// wait, since the tree has no architect. The re-admission then clears the gate, and the new
// architect's register_gate reads the approval from Dispatch, as it does for any approval Dispatch
// already shows. Every carried copy of the gate is applied as today, since the carried tree is its
// own. The queue is logged once it commits, under admission's message for a person's handover with
// source approval, so the proof reads which path queued a root from that field.
//
// A refused handover is an approval that would be a queued one but for a change of the root's
// status after it, which the issue's Dispatch event log showed when the fact was prepared
// (fact.StatusChangedSeq). It queues nothing, and is no silent drop: the root's own gate takes it
// as quietly (recordHandover), and the controller is told (refuseHandover). Through applyArtifact
// the root's own gate would write a design-approved notice that nobody in the parked tree hears,
// which the outbox would relay to the controller (its parkDecision) with no word of the refusal,
// so the gate's quiet record is what leaves refuseHandover's relay the one parked-decision of the
// approval.
func (e *Engine) dispatchArtifact(ctx context.Context, tx pgx.Tx, fact intake.DispatchArtifact) (intake.Result, error) {
	if err := e.basisArtifact(ctx, tx, fact); err != nil {
		return intake.Result{}, err
	}
	if err := e.verificationChanged(ctx, tx, fact); err != nil {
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
	// The step of the root's own gate of the document names the decision relayed for a refused
	// approval (stepRef); a root that registered none has its primary document under the spec's.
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
		pending, err := e.store.PersonHandoverPending(ctx, tx, fact.Key)
		if err != nil || pending {
			return intake.Result{}, err
		}
		if err := e.enqueue(ctx, tx, fact.Key, record.PersonHandoverStatusWrite("todo", fact.Issue.Status)); err != nil {
			return intake.Result{}, err
		}
		e.logOnCommit(ctx, "admission: queued a person's handover", "issue", fact.Key, "source", "approval")
	}
	return intake.Result{}, nil
}

// refuseHandover tells of a refused handover (handoverRefused): a person's approval that a later
// change of its parked root's status kept from queuing the root (fact.StatusChangedSeq). It logs
// a warning once the fact commits, naming the approval's sequence and the sequence of the Dispatch
// event that changed the root's status after it, and hands the approval to the one rule for a
// decision nobody in its tree hears (record.RelayParkedDecision): the controller is sent the
// parked-decision a person's approval on a parked tree takes, under the reference of the
// document's step (stepRef), whose reason says the approval came before a change of the root's
// status and that todo on the root brings it back, and the approval is kept for the root's next
// architect start. It is kept at Dispatch's time of the approval (decidedAt), so it replaces no
// newer decision kept under the same reference. It is relayed only while it is still the person's
// word, which the one predicate decides as it does for the outbox's relay of any other person's
// decision (RefSuperseded, SupersedingApproval): the root's own gate took the approval just now
// (recordHandover) unless it ignored a stale one, and an approval the gate no longer holds, since
// a later review took its place, is warned of and not relayed. A root the daemon does not record
// has no tree to relay for, as the rule's other callers find, so it is told by the warning alone.
// The writes are the event's own transaction's, which ApplyFact keys by the Dispatch event's id,
// so a replay writes neither again.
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
	e.warnOnCommit(ctx, "workflow: a person's approval of a parked root is older than a change of the root's status; the root is not queued as their handover",
		"issue", fact.Key, "artifact", fact.ArtifactID, "version", fact.Version, "actor", fact.Actor.Name(),
		"approval_seq", fact.Mark.Seq, "status_change_seq", fact.StatusChangedSeq, "controller_told", outcome == record.RelaySent)
	return nil
}

// relayRefusedHandover hands the refused handover's approval, which still stands, to the one rule
// for a decision nobody in its tree hears (refuseHandover), under ref, the reference of the
// document's step, with the reason that says why it queued nothing.
func (e *Engine) relayRefusedHandover(ctx context.Context, tx pgx.Tx, fact intake.DispatchArtifact, root record.Issue, ref string) (record.RelayOutcome, error) {
	reason := fmt.Sprintf("the approval, at Dispatch event %d, came before a change of %s's status: its status changed after the approval, by event %d, "+
		"so Legion did not queue %s as the person's handover; set %s to todo to bring it back", fact.Mark.Seq, fact.Key, fact.StatusChangedSeq, fact.Key, fact.Key)
	return record.RelayParkedDecision(ctx, tx, e.store, fact.Key, root, true,
		record.ParkedDecision{Ref: ref, Decision: record.DecisionDesignApproved, Actor: fact.Actor.Name(), At: e.decidedAt(fact.Mark),
			Seq: fact.Mark.Seq, Artifact: fact.ArtifactID, Version: fact.Version},
		record.Notice{Version: fact.Version, Reason: reason}, e.cfg.Steps)
}

// recordHandover records on a parked root's own gate the person's approval that is their handover
// of the root (personHandover), whether it queues the root (handoverQueued) or a later change of
// the root's status refuses it (handoverRefused), with nothing else applyArtifact does: no notice,
// no answered wait, no log of a gate opened, since the tree has no architect to hear any of it.
// What reads the gate before the new architect registers is everything that reads a gate: among
// them the re-admission the queued todo brings, whose keepStaleApproval would otherwise find the
// approval the gate held before the spec's last revision and have the new architect told to
// request approval of the version the person has just approved, and a later review of the same
// document, whose artifactIgnored reads the approval's mark. An event artifactIgnored ignores
// records nothing here either. The approval applies as any fact of the document does
// (classify.ApplyGateFact): on a row in hash mode it gives the verdict as well.
func (e *Engine) recordHandover(ctx context.Context, tx pgx.Tx, gate record.DesignGate, fact intake.DispatchArtifact) error {
	if ungated, stale := e.artifactIgnored(gate, fact); ungated || stale {
		return nil
	}
	// The gate's own issue holds the row (dispatchArtifact gives the carried copies to
	// applyArtifact), so the pairs read and compared are that issue's.
	before, err := e.store.GatesOf(ctx, tx, gate.Issue)
	if err != nil {
		return err
	}
	if err := e.store.PutGate(ctx, tx, classify.ApplyGateFact(gate, gateFactOf(fact)).Gate); err != nil {
		return err
	}
	err = record.PublishChangedGates(ctx, e.store, tx, e.cfg.Steps, gate.Issue, before, e.now())
	return err
}

// artifactIgnored says why an artifact event changes no gate state, if it does not: ungated when
// no person approves the row's step (gatesStep), so no artifact event moves that row, and stale
// for a review of a version older than the gate's latest, or one the gate has already seen
// superseded (classify.StaleReview). A version event is never stale, and neither is Dispatch's
// verdict on a version (artifact.digest), which classify.ApplyGateFact orders against the verdict
// the row holds. The approval a read of Dispatch shows beside its verdict (readsVerdict) is not
// stale either, whatever its version (dispatch://INFRA-6065, A5): it is the approval Dispatch
// reports standing, or not, for the read's latest version, and classify.ApplyGateFact applies the
// review only where the row holds none newer. applyArtifact and recordHandover both read it, so
// the two never disagree on which events a gate takes.
//
// Under a deployment that gates no step, every row is ungated, which is what `gates.design: off`
// has always done: the registration approves the gate, and no review or version of its document
// closes it. A row of a step a deployment gated before and does not gate now is ignored the same
// way, and is kept, so gating that step again reads its true state. A criteria row under a
// deployment that gates spec and not criteria is gated (record.JoinsByRegistration), so a new
// version of the Verification document closes it and a person's approval opens it.
func (e *Engine) artifactIgnored(gate record.DesignGate, fact intake.DispatchArtifact) (ungated, stale bool) {
	ungated = !e.gatesStep(gate.Step)
	review := fact.Kind == intake.DispatchArtifactApproved || fact.Kind == intake.DispatchArtifactChangesRequested
	stale = review && !(fact.Kind == intake.DispatchArtifactApproved && readsVerdict(fact)) &&
		(fact.Version < gate.LatestVersion || classify.StaleReview(gate, fact.Version, fact.Mark))
	return ungated, stale
}

// readsVerdict says whether fact is a read of Dispatch's approval (the gate seed's: it carries
// Dispatch's latest version, intake.DispatchArtifact.Latest) from a Dispatch that gives its verdict
// on the document, which sends digest_owed (dispatch://INFRA-6065 R3).
func readsVerdict(fact intake.DispatchArtifact) bool {
	return fact.IsRead() && fact.DigestOwed != nil
}

// gateFactOf is fact, an artifact event or the gate seed's read of Dispatch, as the one rule of a
// gated document applies it (classify.ApplyGateFact): a read is a fact that carries Dispatch's
// latest version (Latest), and the digest its verdict is for is the one Dispatch named for it, an
// artifact.digest's content_sha256 or a read's current_sha256, never an artifact.version's, whose
// content_sha256 is the digest of the version's text.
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

// personHandover says which of three outcomes fact comes to as a person's handover of its root
// (handoverDecision). A person's handover is an approval (not a changes request or a version) that
// Dispatch names a person as having made (Actor.Person()), of the primary document of a root (an
// issue with no Dispatch parent) or of an issue at the top of a tree of its own (one whose parent is
// of another project, whose own daemon runs that parent's tree), that carries the legion label and
// is parked (backlog or icebox) in Dispatch's view (intake.DispatchArtifact.MayQueueHandover),
// whose tree is not live: it queues the issue (handoverQueued) unless its status changed after it,
// which refuses it (handoverRefused, below). Every other fact is no handover (handoverNone). The
// approval is the person's newer act
// than the park: a person who approves a parked labelled root's spec wants it run, whoever parked
// it and whether or not it ran before. An unrecorded root is queued by the write; a recorded root
// whose tree finished is re-admitted by it as a new generation, as a person's own todo re-admits
// one today, and its tree lingering or long closed makes no difference. A root whose tree is live
// — its lifecycle stands open under the workflow, or it waits in the line for its tree to be
// opened, or it waits on a person — is no handover, whatever Dispatch shows: its gate takes the
// approval as today, and the park's own event, when the daemon applies it, takes the tree out
// (leave).
//
// The decision reads Dispatch's view of the issue (fact.Issue), which the daemon's prepare stage
// sets for a person's non-carried approval of an issue Dispatch lists parked and labelled, and
// nothing else: a nil view — the gate seed's or the boot catch-up's fact, a version event, a
// session's or Dispatch's own review, a person's approval of an issue that is not parked or carries
// no label — queues nothing, since the daemon reads the issue only when a person's own act could
// queue it. A carried approval (CarriedApproval) queues nothing either: it is the review Dispatch
// writes in the person's name at a later version that holds nothing they have not agreed to, such
// as one whose text is the approved version's, Dispatch's bookkeeping of an earlier approval and
// not a new act of theirs. A person's answer, resolve or decline of an ask writes one version.
// When the answer, resolve or decline is that version's whole change (changesAskAttributesAlone
// in packages/envoy/internal/dispatch/docs: text a person was editing in the browser can settle
// into the same version), the version changes only the server-owned attributes of the ask's
// block, and Dispatch's carry of the approval across it is a carried approval like any other, so
// it queues nothing either.
//
// The controller's parked-root walk (skill://legion-controller/references/parked-decisions.md,
// "The walk", step 3) repeats this decision in prose to skip the approvals it queues, on an issue
// with no parent or with a parent of another project: a change to what queues changes that step
// too.
//
// The view is Dispatch's issue as it is when the fact is prepared, not as it was at the approval,
// so it cannot say whether the park it shows came before the approval or after it. Dispatch's own
// event log of the issue says, and the preparation reads it for an approval that may queue its
// root (intake.DispatchArtifact.NeedsEventLog): the first event after the approval that changed
// the issue's status (fact.StatusChangedSeq). An approval after which the status changed —
// delivered late, or replayed from a message the intake gave up on, however late — queues
// nothing: a person who approved and then parked the root again keeps it parked. The log is read
// when the fact is prepared, so a replay reads Dispatch at replay time, and the order in which the
// daemon applies the issue's other events changes nothing. It is refused rather than dropped
// (handoverRefused), so dispatchArtifact tells the controller of it, and only for a root the
// approval would otherwise queue: a live tree's gate hears the approval itself. Any other later
// event, a rename say, changes no status and leaves the approval queuing the root, as the walk
// expects.
//
// dispatchArtifact ties its skip of the root's own gate to this decision, any outcome but
// handoverNone, rather than to the tree being live: a lingering root that is not parked — closed
// as done, or still in triage — is no handover and keeps today's behaviour, its gate taking the
// event, so a reopen inside the linger sees the approvals given while it lingered.
func (e *Engine) personHandover(ctx context.Context, tx pgx.Tx, fact intake.DispatchArtifact) (handoverDecision, error) {
	if !fact.MayQueueHandover() {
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
	if fact.StatusChangedSeq > 0 {
		return handoverDecision{kind: handoverRefused, root: stored}, nil
	}
	return handoverDecision{kind: handoverQueued, root: stored}, nil
}

// handoverDecision is personHandover's decision: its outcome (kind) and the root's record. The
// zero value is handoverNone.
type handoverDecision struct {
	kind handoverKind
	// root is the root's record, nil for a root the daemon does not record and for handoverNone.
	root *record.Issue
}

// handoverKind is which of three outcomes an artifact event comes to as a person's handover of
// its parked root (personHandover).
type handoverKind int

const (
	// handoverNone is an event that is no person's handover: anything but a person's approval of
	// a parked labelled root's primary document, or such an approval of a root whose tree is live.
	handoverNone handoverKind = iota
	// handoverQueued is a person's approval of a parked labelled root's primary document, whose
	// tree is not live, with no change of the root's status after it: the root's own gate takes it
	// quietly (recordHandover), and dispatchArtifact queues the root's todo as the person's
	// handover.
	handoverQueued
	// handoverRefused is such an approval after which the root's status changed
	// (intake.DispatchArtifact.StatusChangedSeq): the root's own gate takes it as quietly
	// (recordHandover), the root is not queued, and the controller is told (refuseHandover).
	handoverRefused
)

// copyTakes says whether a carried copy of another root's gate takes an event of that root's
// document. The carried work was approved under the design the copy carries, and the document
// belongs to the old tree now, so nothing on it closes the copy: not a new version, a changes
// request, an approval of a version older than the copy's (which ApplyDesignGateEvent would
// record as the approved version, closing it), or a verdict of Dispatch that the approval does
// not stand. Only what opens a copy carried closed applies: an approval of the copy's version or
// a later one, and, as such an approval, Dispatch's verdict that the approval stands
// (dispatch://INFRA-6065 R5) for the copy's version or a later one, an artifact.digest's or a
// read's at its latest version (readsVerdict). A read that owes the digest shows no verdict, and
// is not taken.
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

// applyArtifact applies an artifact event to one gate, for the issue that holds it: an approval
// opens it and advances that issue's admitted tree, and a changes request or a new version closes
// it. Each open or close is
// logged, and a changes request that finds the gate closed has a line of its own. The architect is
// told an opening as design-approved, which starts its tree's work, except for a carried copy
// (carried): that tree's design was approved before the carry, so its architect is told
// carried-gate-opened, which says only what the opening released.
//
// One rule governs the design-changes-requested notice here and at a registration: the architect
// is told a changes request unless the gate already records that same review as told (the same
// version, the same reason and the same place in the issue's Dispatch event log, so a later review
// that repeats an earlier one's version and wording still reaches it). Every changes request the
// gate applies is recorded as told, completing the record of the same review with what this read
// adds of its mark, so the registration and the gate seed, which both re-read Dispatch, never tell
// it twice and never stay silent about a request nothing else carried.
//
// A review the person has already followed with another changes no gate state: one of a version
// below the gate's latest (the person has a newer version to review), or one at that version whose
// mark is not past the review the gate applied last (classify.StaleReview). The daemon applied the
// newer state first, and this review reached it late, so it does not move the gate or its told
// record. That is an approval delivered after the changes request that superseded it, which would
// otherwise reopen the gate; a changes request delivered after a newer approval, which would
// otherwise close it; and an approval or changes request of an older version, which would
// otherwise clear the told record or close a gate open at the newer one. A stale changes request
// is still the person's words: it is told, with its own version and reason, unless an approval came
// after it (SupersedingApproval, asked of the gate as the event found it, since the review applied
// clears the approval that would answer it), which the person gave in its place. Every changes
// notice asks that same function, here, at a registration, where it is queued (tellChanges) and
// where it is delivered (the daemon's readNoticeTree).
//
// Every design-changes-requested notice goes through tellChanges, which sends it once per review
// whatever carries it (the live event, a registration's read, the gate seed's read) and in whatever
// order: the told record holds only the newest review, so it alone cannot recognise a request a
// later review replaced, and the key per review can.
//
// On a row of a step no person approves (gatesStep), no artifact event moves the gate: the row is
// approved at registration (gateRegistered), and a review or a version of the document it names
// must not close it. Under a deployment that gates no step that is every row, which is what
// `gates.design: off` has always done. The same return keeps an approval from opening a carried
// copy that was closed before the step stopped being gated; nobody requests an approval for an
// ungated step, and the copy's registration approves it. A changes request's live event is still
// told, as the person's words, without closing the gate.
//
// An event of the root's own spec also answers a root waiting on a person (answerAwaitedGate): a
// review answers a wait on its question or on its gate, a stale one included when Dispatch recorded
// it after the wait began, and a newer version answers a wait on its gate. A changes request on a
// waiting root is told once, by the resume task or by a notice, never both (tellChangesOnce). A
// changes request that cannot be placed against that wait (unplaceable) is neither told nor
// recorded as told.
//
// A step on an ancestor's approval (dispatch://INFRA-3320, R1 to R3) takes these events as a step
// a person approved at the version registered takes them (classify.ApplyDesignGateEvent): a newer
// version closes a step a basis opened, telling the tree as any close does; a person's changes
// request closes it and is told as design-changes-requested; and a person's approval of the
// version registered or a later one opens it on that approval, with no basis left. A step that
// waited, closed, on the ancestor's request ends that wait on any of them, and the end is told
// besides (tellPendingEnded): basis-ended to the root's architect, naming the act, beside the
// design-approved or design-changes-requested the act sends, and resting-root to the ancestor's
// architect.
//
// Every fact applies through the one rule of a gated document (classify.ApplyGateFact), which is
// today's rule (classify.ApplyDesignGateEvent) for a fact that carries no hash-gate field on a row
// in version mode, and otherwise follows Dispatch's verdict (dispatch://INFRA-6065 R3):
//
//   - A fact that leaves the row owing Dispatch's digest of its latest version (record.DigestOwed)
//     defers its effects to that digest: a version the person is still asked to review moves a
//     root's gate wait to it with no answer (moveAwaitedGate), and nothing else is told, queued or
//     answered. The standing last told (record.ToldStanding) stays as it was, so putGateTold tells
//     nobody.
//   - A fact that settles the row (classify.GateFactResult.Settled) runs what the owed version
//     deferred, by today's rules, whatever standing it settled at: the answer of a root's wait as
//     a version fact at the settled version (answerArtifact), and the end of a basis that a newer
//     version of the root's own document ends, which the function has made and this tells
//     (tellPendingEnded, and the close putGateTold tells). A step it leaves pending on an
//     ancestor's request takes it as a cue that reads the ancestor again (readBasisLater), as R5
//     takes a digest of the basis document, so an approval of the request the window held back
//     opens the step.
//   - The opening is told on a change of the row's told standing from closed to open, as the
//     close is told by putGateTold. An opening that Dispatch's verdict gives with no new approval
//     (Departure D6) answers a root's wait on that gate as an approval does (answerVerdictOpening),
//     and is told with the kinds today's openings use, naming the approval the row holds and no
//     actor: the digest's actor is Dispatch's fill. Either opening is told only while the approval
//     it names is still the person's word (tellArtifactOpening, through SupersedingApproval).
//   - In hash mode a review of a version below the latest gives no verdict, and queues the gate
//     seed, whose read of Dispatch does (classify.GateFactResult.SeedWanted).
//
// A carried copy is marked as one (record.DesignGate.Carried) whenever it takes a fact.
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
		if stale && classify.SeedWanted(gate, gateFactOf(fact)) {
			if err := e.seedOlderReview(ctx, tx, gate, fact); err != nil {
				return err
			}
		}
		// While a digest is owed no wait for a person is answered.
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
		args := []any{"issue", key, "artifact", fact.ArtifactID, "event", fact.Kind, "version", fact.Version}
		// In hash mode the line says as well whether a digest is owed and what is told, since a
		// gate that reads closed while a digest is owed tells nobody (dispatch://INFRA-6065 R3).
		if updated.Verdict != nil {
			args = append(args, "digest_owed", record.DigestOwed(updated), "told_open", isTold)
		}
		e.logOnCommit(ctx, "workflow: design gate "+verb, args...)
	case fact.Kind == intake.DispatchArtifactChangesRequested:
		e.logOnCommit(ctx, "workflow: design gate changes requested", "issue", key, "artifact", fact.ArtifactID, "version", fact.Version)
	}
	// The opening a fact gives with the person's approval it carries, as today's openings all are,
	// or that Dispatch's verdict gives with none (Departure D6).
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
	// The pairs as the event found them: it moves a version, a review mark or the opened mark and
	// leaves every step on the document it named, so the comparison queues nothing, which is what
	// keeps every review and version of every gated tree from costing a Dispatch write.
	if err := e.putGatePublished(ctx, tx, key, updated, updated.LatestVersion); err != nil {
		return err
	}
	// What the tree does next is the whole issue's question, not this row's, and nothing here
	// asks it: every step the deployment gates must be open before a member starts
	// (classify.DesignGatesOpen), and the members an opening releases take their first phase from
	// admission's own pass over this same fact, each at the slot that phase needs (the waiting
	// line, where record.Waiting classes such a member LineFirstPhase and StartFirstPhase runs
	// it).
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
		// A root waiting on a person is told the opening by its resume (answerAwaitedGate,
		// answerVerdictOpening, answerOpenGates), which says how its spec stands: a notice as well
		// would say it twice. This opening writes nothing about a slot: a root keeps the row it
		// was started with through its whole wait (record.KeepsSlot), so its resume takes no new
		// one (admit's slotFor), and where it stands in the line is the `waitingLine` on its own
		// state, which the projection writes (api.WaitingLineView). An architect reads the rule in
		// its role prompt, packages/daemon/internal/prompts/roles/architect-root.md.
		if issue.AwaitingPerson() {
			e.logOnCommit(ctx, "workflow: a root waiting on a person is told its gate's opening by its resume", "issue", key, "version", fact.Version)
		} else if err := e.tellArtifactOpening(ctx, tx, gate, updated, fact, carried, withApproval); err != nil {
			return err
		}
		// The members the opening releases take their first phase from admission's pass over this
		// same fact, each at the slot that phase needs (record.Waiting's LineFirstPhase).
	}
	// "An artifact.digest of the basis document is a cue that reads again" (R5 of
	// dispatch://INFRA-6065, pendingBasisCue): a read made while that version owed its digest
	// decided nothing. The digest that ends the root's own fill window, or any fact that settles
	// the row (classify.GateFactResult.Settled), is the same kind of cue for a step it leaves
	// pending on an ancestor's request: inside the window a read decided nothing either, since the
	// person's own approval at the verdict's version held the step (record.OpenOnBasis), so an
	// approval of the ancestor's request that the window held back opens the step once the seed
	// reads it again.
	if result.Settled && updated.PendingOnBasis() {
		root, err := e.store.Issue(ctx, tx, key)
		if err != nil || root == nil {
			return err
		}
		return e.readBasisLater(ctx, tx, *root, updated)
	}
	if gate.PendingOnBasis() && !updated.PendingOnBasis() && !carried {
		// Dispatch's fill is the actor of a digest, and no person.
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

// answerArtifact answers a root waiting on a person with fact, an event or read of the document of
// gate that applying it left as updated, at most once for the fact, in this order:
//
//   - A fact that leaves updated owing Dispatch's digest answers nothing. A version it raised
//     moves a gate wait the person is still asked to review (moveAwaitedGate), as today's rule
//     moves it with no answer.
//   - The fact itself, by today's rule (answerAwaitedGate), unless it is a digest: Dispatch's
//     verdict is no review and no version of the document, so it answers only as what follows.
//   - A fact that settled the row (settled) answers as a version fact at the settled version with
//     the fact's own mark would (deferredVersion), which is the answer the owed version deferred;
//     a version placed before the wait moved it already, so that answers nothing. A version fact
//     settled itself, and its own rule above was that answer.
//   - An opening Dispatch's verdict gave with no new approval (byVerdict) answers a wait on that
//     gate as an approval does (answerVerdictOpening).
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
		// An approval of a gate already open changes no gate state, and answers only a wait it follows.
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

// deferredVersion is fact as the version fact of version it carries or settles: a live event's
// own mark places it against a root's wait, and a read of Dispatch carries no mark of a version,
// as the gate seed's version fact never did, nor its reads' answer of the request's turn.
func deferredVersion(fact intake.DispatchArtifact, version int) intake.DispatchArtifact {
	mark := fact.Mark
	if fact.IsRead() {
		mark = record.EventMark{}
	}
	return intake.DispatchArtifact{Key: fact.Key, ArtifactID: fact.ArtifactID, Kind: intake.DispatchArtifactVersion, Version: version, Mark: mark,
		RequestWaitsOnAgent: fact.RequestWaitsOnAgent}
}

// seedOlderReview queues the gate seed of gate's step for fact, a review of a version below the
// latest that a row in hash mode gives no verdict for (classify.GateFactResult.SeedWanted): only a
// read of Dispatch can say whether that approval covers the latest version's digest. A seed of the
// step still pending is that read, so a second such review queues none (record.EnqueueGateSeed).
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

// tellArtifactOpening queues the notice of an opening of gate, the row of its issue's step, that
// fact left as updated: design-approved to the tree's architect, or, for a carried copy,
// carried-gate-opened, which says only what the opening released. An opening with the person's
// approval fact carries (withApproval) names that approval's version, the person and Dispatch's
// mark of it, as every opening did before the hash gate. One that Dispatch's verdict gives with
// no new approval (Departure D6 of dispatch://INFRA-6065) names the approval the row holds, its
// version and mark, and no actor, since the row stores no reviewer and the digest's actor is
// Dispatch's fill; a carried copy's reason names the verdict where it would name a human's
// approval. On a parked tree an actor that is no person relays nothing to the controller
// (record.RelayParkedDecision).
//
// The notice tells a person's approval, so it is asked first whether that approval is still the
// person's word (SupersedingApproval), as every sender of one asks and as the relay of the notice
// asks it again (NoticeSuperseded, the outbox's parkDecision): of updated, the row as this fact
// writes it, under whether a person approves the step (gatesStep), for the version the notice
// names and Dispatch's mark of that approval. One that is no longer their word is told to nobody:
// an opening Dispatch's verdict gives on a row that records no person's approval would name a
// version no person approved. The tree is still told the opening (putGateTold).
func (e *Engine) tellArtifactOpening(ctx context.Context, tx pgx.Tx, gate, updated record.DesignGate, fact intake.DispatchArtifact,
	carried, withApproval bool) error {
	key := gate.Issue
	// Who approved is named on the notice, since nobody in a parked tree hears it and the decision
	// then goes to the controller instead (the outbox's parkDecision).
	version, review, actor := fact.Version, fact.Mark, fact.Actor.Name()
	if !withApproval {
		version, review, actor = updated.LatestVersion, record.EventMark{}, ""
		if approval := updated.ApprovedByPerson(); approval != nil {
			version, review = approval.Version, approval.Mark
		}
	}
	notice := record.Notice{Kind: "design-approved", Version: version, Actor: actor, Ref: stepRef(key, gate.Step), Review: review, Artifact: gate.ArtifactID}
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

// artifactReview is the changes request fact carries, on the document of step, as SupersedingApproval
// asks it.
func artifactReview(step record.DesignStep, fact intake.DispatchArtifact) Decision {
	return Decision{Kind: record.DecisionDesignChangesRequested, Step: step, Artifact: fact.ArtifactID, Version: fact.Version, Mark: fact.Mark}
}

// tellGateMoved tells every worker holding a phase in tree, the gated tree as the move read it
// (readGatedTree), and the tree's root architect, that the design gate closed at version, or opened
// on the approval of version approved, which Dispatch reports current for version where the two
// differ (dispatch://INFRA-6065 R3): one message per role topic (record.RoleMessage), the way the
// daemon reaches a role holder with something to read rather than work to do (tellChecks). A new
// version of an approved spec closes the gate under workers already running on the old one, and
// until now it told none of them: they went on building to a design the person was being asked
// about again
// (dispatch://INFRA-714/spec R5). The opening is told the same way, so a worker that was told to
// expect a change hears that it landed.
//
// opening is what an opening reads once for every holder it reaches (gateOpening, putGateTold):
// every gated step that stands open on an ancestor's approval (basisStepsOf), and what the tree
// owes of its approved design as this transaction leaves the record; the zero gateOpening for a
// close. No person approved the root's version of a step on a basis (dispatch://INFRA-3320, R2),
// so the opening then says which approval each such step stands on, and never that a person
// approved it: gateOpenedMessage writes the opening either way.
//
// No phase is moved and no turn is interrupted: the gate holds the merger's phase work while it
// is closed (the outbox's fence on a merger's phase start, internal/daemon's
// mergerWaitsForTheDesignGate) and releases it at the opening, and every other worker decides
// for itself what the version means for the work in hand. A phase no worker holds names nobody.
// The gate is the root's, so the root's architect is told, once. A member in accepting is passed
// over, since that phase is an architect's own: the root's is the root's architect, told once as
// such, and a child's own architect is sent no message of the root's gate (the opening reaches it
// only by the news it is owed, settleChildArchitectOpenings); that gate's merge hold reaches the
// child's merger once it holds merging.
//
// Linger holds a member of a closed tree where it stood (record.Issue.Lingers): every role of it
// is suspended there, so a gate that moves then tells nobody, as a CI settlement tells nobody.
//
// A merger of a member in merging is sent the move's message only when its one delivery of the
// move is that message (mergers, which deliverGateMove answers by claim token: true for a live
// session whose pod no release is taking, false for every other merger, which gets the task that
// carries the news it is owed at an opening, a queued start of its own that carries a task, the
// gate's own start, or nothing; dispatch://INFRA-2040 R8). A merger's closing message is what every
// task of the hold tells it (mergerClosedNote): the closed gate, to merge nothing, and to take a
// queued pull request back out of the merge queue.
//
// Every other holder is sent the closed message alike. The opening is decided for each holder by
// openingDelivery, over what the tree owes of its approved design as this transaction leaves the
// record (record.OwedNews): a holder owed news is sent no message, and its told row records the
// opening as owed, so the task that carries its news leads with the opening; every other holder is
// sent the opened message, which says as well that nothing its issue holds changed since the
// version its phase took, but a merger whose delivery of the opening is a start or nothing. So
// each holder is told the opening once. A member in accepting that a child's architect holds is
// told the opening by its news alone (settleChildArchitectOpenings).
//
// Each of those deliveries settles the told row's owed opening here, in the transaction that moves
// the gate, through the one rule every writer of the owed opening calls (the SQL function
// design_news_opening_settled, through record.Store.SettleOpening and CloseOpenings): the opening a
// holder owed news is owed (owed), the opening the opened message told (not owed), and the close,
// which settles every told row of the tree, linger or not, since an opening owed before a close is
// never told. Each moves the row's opening number, so a task that carried an earlier opening never
// clears a later one at its confirmation, and an opened message never leaves a holder owed an
// opening it was told: a later version that changes ask blocks alone then sends that holder
// nothing (the daemon's settlementOf).
//
// A holder whose message token cannot be built is logged and skipped, and the rest are told. The
// gate's state is the record this transaction writes; a message is what the record is worth
// telling, and secondary to it. Aborting here would roll the gate's own move back for a name the
// daemon could not spell - a tree whose root key is not an issue key is one such - which would
// leave the gate closed under workers the message existed to warn.
func (e *Engine) tellGateMoved(ctx context.Context, tx pgx.Tx, tree gatedTree, step record.DesignStep,
	document string, approved, version int, open bool, opening gateOpening, mergers map[claim.Token]bool) error {
	gated := tree.gated
	if gated.Key == "" {
		return nil
	}
	if !open {
		if err := e.store.CloseOpenings(ctx, tx, gated.Tree); err != nil {
			return err
		}
	}
	if tree.root.Lingers() {
		return nil
	}
	// The members first, then the root's architect, since the gate is the root's. The workers told
	// are the workers of each member's steps that take work (OpenStepsOf), each with the agent whose
	// record of the news its opening settles, so a held step names nobody, and neither does a
	// member's step of the architect, since accepting is an architect's own.
	recipients := make([]roleRecipient, 0, len(tree.members)+1)
	for _, member := range tree.members {
		for _, running := range OpenStepsOf(member) {
			recipients = append(recipients, roleRecipient{issue: member.Key, role: running.Role, row: member.Key, agent: running.Agent})
		}
	}
	recipients = append(recipients, roleRecipient{issue: gated.Tree, role: claim.RoleArchitect, row: gated.Tree})
	addressed, err := e.addressRoles(ctx, tx, gated.Project, recipients,
		e.logUnnamable(ctx, "workflow: the design gate moved and this holder could not be named, so it is not told",
			"tree", gated.Tree, "step", string(step), "version", version, "open", open), nil)
	if err != nil {
		return err
	}
	// The step and its own document, never "spec version": under more than one gated step the
	// version this event carries is that step's document's, and a message naming the spec would
	// send a reader to the wrong one (INFRA-1272). Both texts speak of every gated step that someone
	// registered, because that is what moves the standing gate (standingGateTold): a gated step
	// nobody registered names no document and holds no merger (R9 of dispatch://INFRA-2040).
	if !open {
		body := gateClosedSentence(gated.Tree, step, document, version)
		told := 0
		for _, to := range addressed {
			text := body
			if byMessage, merger := mergers[to.token]; merger {
				if !byMessage {
					continue
				}
				text = mergerClosedNote(gated.Tree, step, document, version)
			}
			if err := e.enqueue(ctx, tx, to.issue, record.RoleMessage{Role: string(to.token), Body: text}); err != nil {
				return err
			}
			told++
		}
		e.logOnCommit(ctx, "workflow: the design gate moved and every phase worker of the tree and the root's architect are told", "issue", gated.Key, "tree", gated.Tree,
			"step", string(step), "version", version, "open", open, "told", told)
		return nil
	}
	opened := gateOpenedMessage(gated.Tree, step, document, approved, version, opening.onBasis)
	messages, byNews := 0, 0
	for _, to := range addressed {
		audience := record.AudienceHolder
		if to.role == claim.RoleArchitect {
			audience = record.AudienceArchitect
		}
		way := openingDelivery(opening.owed, opening.told, to.issue, audience, to.agent, opened, step, approved)
		if err := e.store.SettleOpening(ctx, tx, to.issue, audience, to.agent, way.byNews); err != nil {
			return err
		}
		if way.byNews {
			byNews++
			continue
		}
		// A merger whose one delivery of the opening is a start of its own or nothing is sent no
		// message beside it (deliverGateMove): that start's send gives the opening.
		if byMessage, merger := mergers[to.token]; merger && !byMessage {
			continue
		}
		if err := e.enqueue(ctx, tx, to.issue, record.RoleMessage{Role: string(to.token), Body: way.message}); err != nil {
			return err
		}
		messages++
	}
	// A member in accepting below the root that is owed news may be held by a child's architect,
	// whose opening that news carries (settleChildArchitectOpenings).
	var owedByNews []record.Issue
	for _, member := range tree.members {
		if member.Phase == phase.Accepting && !claim.IsTreeRoot(member.Key, member.Tree) &&
			openingDelivery(opening.owed, opening.told, member.Key, record.AudienceHolder, acceptingStepAgent(member), opened, step, approved).byNews {
			owedByNews = append(owedByNews, member)
		}
	}
	settled, err := e.settleChildArchitectOpenings(ctx, tx, gated, tree.members, owedByNews)
	if err != nil {
		return err
	}
	byNews += settled
	e.logOnCommit(ctx, "workflow: the design gate moved and every phase worker of the tree and the root's architect are told", "issue", gated.Key, "tree", gated.Tree,
		"step", string(step), "version", version, "open", open, "told", messages)
	if byNews > 0 {
		e.logOnCommit(ctx, "workflow: the opening is owed to each phase worker and each architect owed news, and the task carrying their news tells it",
			"issue", gated.Key, "tree", gated.Tree, "step", string(step), "version", version, "holders", byNews)
	}
	return nil
}

// gateOpenedMessage is the message of an opening of tree's standing gate at the approval of
// version approved of step's document, and the one writer of its words for each of its senders:
// the role message at the opening (tellGateMoved), the news task that carries the opening in its
// place (RenderNews, gateAtSend), and the gate's own task of a merger while the gate stands open at
// its send (MergerGateMessage), so a merger reads one opening message whether it was live at the
// opening or not. current is the version the opening stands at: where a person approved an older
// version than that, which Dispatch reports current for it (dispatch://INFRA-6065 R3), the approval
// is named with the clause `, which Dispatch reports current for version <current>,` after it.
// onBasis is the gated steps that stand open on an ancestor's approval. Every opening keeps the two
// parts that roles/merger.md quotes as the release of a merge: `The design gate of <tree> opened:`
// and `every gated step that someone registered now stands open`, and the person's clause keeps the
// words it quotes before them (`a person approved version <n> of its <step> document (<id>)`). It
// speaks of every gated step that someone registered, because that is what moves the standing gate
// (standingGateTold): a gated step nobody registered names no document and holds no merger (R9 of
// dispatch://INFRA-2040). Where the step whose move opened the gate stands on a person's approval,
// that approval is named first, as the person's clause. Where onBasis is empty, that clause is the
// whole cause of the opening, and the message says the design worked to is the approved one.
// Otherwise each step on a basis is named after it with the ancestor's approval it stands on, and
// with the root's version that no person approved.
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
	body.WriteString("every gated step that someone registered now stands open")
	if len(onBasis) == 0 {
		body.WriteString(", so the design you are working to is the approved one")
	}
	body.WriteString(". A merge the closed gate held is released.")
	for _, gate := range onBasis {
		body.WriteString(" " + basisSentence(gate))
	}
	return body.String()
}

// basisSentence is what every text that names a step standing open on an ancestor's approval
// (record.DesignGate.OnBasis) says of it: the ancestor's approval it stands on (basisApproval), and
// that no person approved the root's version of its document. The opened message
// (gateOpenedMessage) and the news of a version that stands approved on a basis (RenderNews,
// basisWords) say it in these words.
func basisSentence(gate record.DesignGate) string {
	return fmt.Sprintf("The %s step stands open on an ancestor's approval: %s. No person approved version %d of its %s document (%s).",
		gate.Step.OrSpec(), basisApproval(gate), gate.LatestVersion, gate.Step.OrSpec(), gate.ArtifactID)
}

// basisApproval names the ancestor's approval gate stands open on (record.DesignGate.OnBasis): the
// ancestor's document for the step, and the version Dispatch reported that person's approval
// standing for when the root registered (record.GateBasis.Version). With a Dispatch that sends a
// digest verdict that version can be above the one the person approved (dispatch://INFRA-6065,
// R5), so the words name it as the version the approval stands for, never as one a person
// approved, and are true in either mode. It is the one wording of that approval that the gate's
// messages and the resume task share, and it names a person's approval of the ancestor's document
// only, never of the root's. A wait's answered detail stores it (approvalDetail), and the resume
// reads it back with the words a release before stored as well (namesBasisApproval).
func basisApproval(gate record.DesignGate) string {
	return fmt.Sprintf("a person's approval of %s stands for its version %d", documentOf(gate.Basis.Issue, gate.Step.OrSpec()), gate.Basis.Version)
}

// namesBasisApproval says whether named, the approval a wait's answered detail names after
// basisOpenedAnswer, is the approval gate stands open on: basisApproval's words for it, or the
// words a release before dispatch://INFRA-6065 stored for the same approval, which named
// Basis.Version as the version a person approved. The detail outlives a deploy (gateOffAnswer),
// so the resume reads both.
func namesBasisApproval(named string, gate record.DesignGate) bool {
	return named == basisApproval(gate) ||
		named == fmt.Sprintf("a person approved version %d of %s", gate.Basis.Version, documentOf(gate.Basis.Issue, gate.Step.OrSpec()))
}

// basisStepsOf is every step the tree's work waits on (record.TreeGate.Required over steps, the
// deployment's, and gates: a criteria row the root registered beside a deployment that gates spec
// and not criteria among them) that stands open on an ancestor's approval in gates, in the tree's
// order. The opened role message (putGateTold, for tellGateMoved) and the gate sentence a task of
// news leads with (gateAtSend) both read it, so neither says a person approved such a step.
func basisStepsOf(steps []record.DesignStep, gates map[record.DesignStep]record.DesignGate) []record.DesignGate {
	var onBasis []record.DesignGate
	for _, step := range (record.TreeGate{Steps: steps, Rows: gates}).Required() {
		if gate, ok := gates[step]; ok && gate.OnBasis() {
			onBasis = append(onBasis, gate)
		}
	}
	return onBasis
}

// settleChildArchitectOpenings settles the gate's opening as owed on the record of the accepting
// step's agent of each member of owedByNews that a child's architect holds (acceptingStepAgent).
// owedByNews is the members of root's tree (members, as tellGateMoved read them in tx) that stand
// in accepting below the root and are owed news (openingDelivery). A child's architect holds such
// a member where the owner walk from the member itself (record.OwningIssue) ends at an architect
// other than the tree root's. That is the walk the reviewer's approval that moved the member there
// was routed by, and the architect sign_off accepts it from. That architect holds the member's
// phase as the root's architect holds a member it owns, so the task that carries the member's news
// to it leads with the opening, as a phase worker's does, and it is sent no opened message
// (tellGateMoved). A member the tree root's architect holds is passed over, since that architect is
// told the opening once, on its own row. It answers how many records it settled, and reads the
// architect claims the store records (record.ArchitectRuns) only where owedByNews holds a member.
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

// acceptingStepAgent is the agent of member's accepting step (record.Issue.RunningAt of accepting,
// RunningStep.Agent): the record the architect that holds member in the holder form is told on,
// "" for a step of the key owner, whose agent has no name on the issue, and for a member at no
// accepting step.
func acceptingStepAgent(member record.Issue) claim.Agent {
	if at := member.RunningAt(phase.Accepting); len(at) > 0 {
		return at[0].Agent
	}
	return ""
}

// openingWay is how the opening of a tree's design gate reaches one holder (openingDelivery): by
// the task that carries the news the holder is owed (byNews), or as the opened role message, whose
// whole text is message.
type openingWay struct {
	byNews  bool
	message string
}

// openingDelivery is the one place the opening of a tree's design gate is decided for each holder
// it reaches (tellGateMoved): an agent of a step of a member (audience holder, issue the member,
// agent the step's agent), a child's architect holding a member in accepting among them
// (settleChildArchitectOpenings), or the tree's root architect (audience architect, issue the tree
// root). So a merger's opening is decided here too: one delivery of the opening per holder, decided
// in one function, which is condition 1 of dispatch://INFRA-3522's R1 (spec v6).
//
// A holder owed news (owed, record.OwedNews over the record the opening leaves: the agent's own
// record, or the root architect's own row) is told the opening by the task that carries that news,
// which leads with the opened sentence (RenderNews), so it is sent no role message beside it: for a
// merger owed news, that task is its one delivery of the opening, and nothing else of the opening
// reaches it. Every other holder is sent the opened role message (opened, gateOpenedMessage) with
// one clause more: that nothing its issue holds changed since the version of step's document its
// phase took (nothingChangedSince), or, for the architect, that nothing the tree holds changed
// since the version it took. The clause is said only where the record shows it. For a member, that
// is the reason OwedNews gives for owing it nothing (owed.Untold): its agents took every approved
// version that concerns it (record.UntoldTaken), or every one they have not taken is of criteria,
// whose checks are the root's alone (record.UntoldNotConcerned), and the agent's record knows a
// version of step to name. For the architect, its row knows a version of step at or above the one
// approved now (version). A holder the record shows no such thing of — its pull request merged, its
// status out of the workflow, the version it took unknown to the record — is sent the opened
// message alone.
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

// nothingChangedSince is the sentence that tells a phase holder that nothing its issue holds
// changed since version took, the version of the step's document its phase took. It is written
// once, here, for its two senders: the opened role message to a holder owed nothing
// (openingDelivery), and the news of a version that changes nothing of the work, its ask blocks
// alone or nothing at all (RenderNews).
func nothingChangedSince(took int) string {
	return fmt.Sprintf("Nothing your issue holds changed since version %d, which your phase took.", took)
}

// gateClosedSentence is the sentence that tells a phase holder the design gate of tree closed at
// version of step's document, now with its reviewer: the closed gate's words (gateClosedWords),
// then that the merge waits until every gated step that someone registered stands open again. Its
// two senders are gateOpenedMessage's: the role message at the close, and a news task composed
// while the gate stood open and sent after a later version closed it (RenderNews), which says
// closed rather than an opening that no longer stands. The merger's prompt quotes its opening
// words as what holds a merge; a merger is sent its own closing message (mergerClosedNote).
func gateClosedSentence(tree string, step record.DesignStep, document string, version int) string {
	return gateClosedWords(tree, step, document, version) +
		", so the design you are working to may change. Your phase goes on; the merge waits until every gated step " +
		"that someone registered stands open again."
}

// putGateTold writes gate's row and, when that write moves the standing gate of its tree, tells
// every phase worker of the tree and the root's architect (tellGateMoved). It is the one way a
// gate row that can move the standing gate is written, so that no path writes one silently: the
// artifact event's own apply (applyArtifact), the registration (gateRegistered) and the reset of a
// gate recorded above the version Dispatch holds (gateAboveDispatch) all go through it, and the
// gate seed reaches it through the last two, since what the seed reads is applied as one of those
// facts (the outbox's seedGate). A registration alone can take the standing gate either way — it
// writes a row at a new version, which closes it, or carries the approval its read found, which
// opens it — and before this helper only the artifact path told anyone, so a merger could be left
// merging under a document nobody had approved, or waiting for an opening it was never told of
// (dispatch://INFRA-714/spec R5).
//
// A write that closes the standing gate also ends, in the same transaction, the wait of every
// merger the closing now holds (endHeldMergersWaits): the closing is that end's own event (R3's
// seventh end of dispatch://INFRA-2040), so the end names the fact that closed the gate. Every
// write that moves it gives each merger of the tree in merging its one delivery of the move, in
// the same transaction (deliverGateMove, R8): the move's role message reaches only the mergers
// that delivery names it for.
//
// Two writes of a gate row stay outside it, each because its tree has nobody to tell: the record
// of a person's approval on a parked root (recordHandover), whose roles are suspended and whose
// decision goes to the controller instead, and the carry of a gate onto a re-admitted orphan
// (admit's own write), which is a tree that has not started. The clearing of a told changes
// request (untellUnresumedChanges) writes a row that cannot move the standing gate at all, since
// that record is no part of whether a gate is open.
//
// version and the row's own document are what the message names, so a reader is sent to the
// document that moved rather than to the spec. An opening names the person's approval the row
// holds (approvedNamed), which in hash mode can be of a version below version. The gated tree is
// read once for the move (readGatedTree) and handed to the end of the mergers' waits, the mergers'
// deliveries and the message, since none of them writes an issue; an opening also reads once what
// it owes each holder (gateOpening), which the mergers' deliveries and the message both decide by,
// from the tree's news facts newsDue read where it read them.
//
// What it compares, and tells, is the standing the tree last told (standingGateTold, over
// record.ToldStanding), not the standing that holds work (classify.StandingGate, which the
// merger's start hold reads): the two differ only while a version of some row owes Dispatch's
// digest (dispatch://INFRA-6065 R3), when the row reads closed to every reader that holds work on
// it and the tree is told nothing. The row is written with the standing told that the one write
// rule of it gives (record.ToldOpenAfter, from the standing the row carries), so a move made beside
// classify.ApplyGateFact, a basis opened, pended or closed, is told as any other: GateOpen once no
// digest is owed, and at once for a step a basis opened at its latest version. A gate told closed
// at a verdict and opened at a later one tells each of the two once, and a fill window in between
// tells nothing.
//
// The write that first tells the tree's gate open — every step the tree is gated on reading open
// as told (record.TreeGate.ToldOpen), where no step had held the tree's first release before it
// (record.TreeGate.EverOpened) — also takes the baseline of the root architect's row of what it
// took of the design (record.Store.BaselineTold), at the versions that release approves: nothing
// of the tree's work has started before it, so nothing of those versions is news to its architect
// (record.OwedNews). A later opening leaves the row as it stands, so the architect is owed what
// each later approval changed.
//
// Some writes queue the reconcile of the tree's news (record.QueueDesignNews, newsDue), which
// queues nothing beside one still to run: that reconcile reads what each holder is owed when it
// runs, records what changed between the versions each took and the one approved now, and sends
// each its news. A write that closes the gate queues none, since a closed gate owes nobody
// anything (record.OwedNews).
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
	tree, err := e.readGatedTree(ctx, tx, gate.Issue)
	if err != nil {
		return err
	}
	var opening gateOpening
	if stands {
		if opening, err = e.readGateOpening(ctx, tx, tree, gates, facts); err != nil {
			return err
		}
	} else if err := e.endHeldMergersWaits(ctx, tx, tree, gates); err != nil {
		return err
	}
	mergers, err := e.deliverGateMove(ctx, tx, tree, stands, opening.owed)
	if err != nil {
		return err
	}
	return e.tellGateMoved(ctx, tx, tree, step, gate.ArtifactID, approvedNamed(gate, version), version, stands, opening, mergers)
}

// gateOpening is what an opening of the tree's standing gate reads once (putGateTold, through
// readGateOpening) and hands to each delivery of it: every gated step that stands open on an
// ancestor's approval (onBasis, basisStepsOf), the told rows of the tree as this transaction leaves
// them (told), and what the tree owes of its approved design over that record (owed,
// record.OwedNews), which a merger's delivery (deliverGateMove) and every holder's
// (openingDelivery) both decide by. The zero gateOpening is a close's, and an opening's over a
// tree that tells nobody: one the record does not hold, or one that lingers (tellGateMoved).
type gateOpening struct {
	onBasis []record.DesignGate
	told    []record.DesignTold
	owed    record.TreeNews
}

// readGateOpening reads the gateOpening of tree, the gated tree as the move read it, whose gate
// rows are gates after the write that opened its standing gate. read, where the caller has it
// (putGateTold's newsDue), is the news facts of the tree the gated issue roots, read in this
// transaction with no write since to what they hold, so they are what a read here would find; a
// gated issue whose tree is another's is read here.
func (e *Engine) readGateOpening(ctx context.Context, tx pgx.Tx, tree gatedTree,
	gates map[record.DesignStep]record.DesignGate, read *record.NewsFacts) (gateOpening, error) {
	if tree.gated.Key == "" || tree.root.Lingers() {
		return gateOpening{}, nil
	}
	var facts record.NewsFacts
	if read != nil && tree.gated.Tree == tree.gated.Key {
		facts = *read
	} else {
		var err error
		if facts, err = record.TreeNewsFacts(ctx, e.store, tx, e.cfg.Steps, tree.gated.Tree); err != nil {
			return gateOpening{}, err
		}
	}
	return gateOpening{onBasis: basisStepsOf(e.cfg.Steps, gates), told: facts.Told, owed: record.OwedNews(facts)}, nil
}

// gateChoice is the one delivery a move of the tree's standing design gate gives one merger of
// the tree in merging (gateDelivery, dispatch://INFRA-2040 R8, D16 of its plan).
type gateChoice int

const (
	// gateNothing: the merger runs nothing now — no claim, a failed or retired claim, or one whose
	// suspension holds — and the start that runs it next carries the gate's note at its send.
	gateNothing gateChoice = iota
	// gateRoleMessage: a live session, told by the move's role message (tellGateMoved).
	gateRoleMessage
	// gateQueuedStart: a start of the merger already queued carries a task and runs first, so its
	// send carries the gate's note (MergerGateNote), and no start of the gate's own is written.
	gateQueuedStart
	// gateOwnStart: the gate's own start (writeGateStart), whose send carries the gate's whole
	// message (MergerGateMessage).
	gateOwnStart
	// gateNews: at an opening, a merger owed news of the approved design (openingDelivery): the task
	// that carries that news leads with the opening, and is its one delivery of the move.
	gateNews
)

// String is the choice's name in the log line of the delivery (deliverGateMove).
func (c gateChoice) String() string {
	switch c {
	case gateRoleMessage:
		return "role message"
	case gateQueuedStart:
		return "queued start"
	case gateOwnStart:
		return "gate start"
	case gateNews:
		return "news"
	default:
		return "nothing"
	}
}

// gateDelivery is the one delivery a move of the design gate gives the merger whose run is run
// (its claim and its queued supervise rows, record.RoleRun), and the queued row that is the
// delivery when that is one. releasing says whether an idle release of the merger's pod is in
// progress (Pods.IssueReleasing), open whether the move opened the gate, and news whether the
// opening reaches the merger by the task that carries the news it is owed (openingDelivery). It is
// the one place that decides (dispatch://INFRA-2040 R8, D16 of its plan):
//
//  0. at an opening, a merger owed news: that news, whatever its claim, since the task that
//     carries it leads with the opening (dispatch://INFRA-3522 R1: one delivery of the opening);
//  1. no claim, a failed or retired claim, or one whose suspension holds (an operator's or the
//     project's controller's, supervise.SuspendSource.Holds): nothing. None of them runs
//     now, and the start that runs it next carries the gate's note at its send (MergerGateNote);
//  2. a live session — ready, idle or working — with no release of its pod in progress: the move's
//     role message, which the live session reads as it arrives;
//  3. every other claim — released, a release in progress, suspended by the daemon or by its own
//     exit, launching, connecting or registered — has no session a role message reaches
//     (internal/daemon's roleMessage ends a released role's row before any publish), so it gets a
//     start: a queued start of the merger that carries a task runs first and carries the gate's
//     note at its send, and then no start of the gate's own is written; otherwise the gate's own
//     start (writeGateStart). At the close only a queued start that names no phase counts, since
//     the outbox's fence holds the merger's phase work until the opening; at the opening any
//     queued start that carries a task counts, the gate's own start of the close among them. A
//     queued start that carries no task (the resume of a cancelled idle release) and a task the
//     claim holds and has not taken count for nothing: the gate's start waits behind such a task
//     (supervise's queue), so the merger's next task gives the gate's state, and the gate's start
//     follows it with the gate's message.
func gateDelivery(run record.RoleRun, releasing, open, news bool) (gateChoice, int64) {
	if open && news {
		return gateNews, 0
	}
	held := run.Claim
	if held == nil {
		return gateNothing, 0
	}
	switch held.State {
	case supervise.StateFailed, supervise.StateRetired:
		return gateNothing, 0
	case supervise.StateSuspended:
		if held.SuspendedBy.Holds() {
			return gateNothing, 0
		}
	case supervise.StateReady, supervise.StateIdle, supervise.StateWorking:
		if !releasing {
			return gateRoleMessage, 0
		}
	}
	for _, queued := range run.Queued {
		if start := queued.Request; start.Op == "start" && start.Task != "" && (open || start.Phase == "") {
			return gateQueuedStart, queued.ID
		}
	}
	return gateOwnStart, 0
}

// treeMerger is a member of a tree that stands in merging, the claim token of the worker on its
// merger's step (record.WorkerClaimOf, the claim addressRoles names for the merger's role
// message), and the agent of that step (OpenRoleSteps), whose record the news of the approved
// design is owed on (record.TreeNews.MemberOf).
type treeMerger struct {
	issue record.Issue
	token claim.Token
	agent claim.Agent
}

// gatedTree is the tree of the issue that holds a design gate's rows, as a move of the gate reads
// it once (putGateTold): the issue whose rows moved (gated), the tree's root as the record holds
// it among the tree's members (the zero issue when it is not), every member, and every member
// that stands in merging with its merger's claim token and step's agent (treeMerger). The tree of
// an issue the record does not hold is the zero tree.
type gatedTree struct {
	gated   record.Issue
	root    record.Issue
	members []record.Issue
	mergers []treeMerger
}

// readGatedTree reads the tree of key, the issue whose gate rows moved (gatedTree). Each merger's
// token is read from the phases rows of the members in merging, in one statement, by the rule
// every role message of the move is addressed by (record.WorkerClaimOf), so the deliveries and the
// message name one claim. A member whose key yields no claim token has no claim
// (phaseWorkerRecord), so no wait and no delivery, and is passed over as a merger. An issue the
// record does not hold is the zero tree.
func (e *Engine) readGatedTree(ctx context.Context, tx pgx.Tx, key string) (gatedTree, error) {
	gated, err := e.store.Issue(ctx, tx, key)
	if err != nil || gated == nil {
		return gatedTree{}, err
	}
	members, err := e.store.TreeIssues(ctx, tx, gated.Tree)
	if err != nil {
		return gatedTree{}, err
	}
	project, err := claim.ProjectToken(e.cfg.Project)
	if err != nil {
		return gatedTree{}, err
	}
	read := gatedTree{gated: *gated, members: members}
	var merging []string
	for _, member := range members {
		if member.Key == gated.Tree {
			read.root = member
		}
		if member.Phase == phase.Merging {
			merging = append(merging, member.Key)
		}
	}
	if len(merging) == 0 {
		return read, nil
	}
	entries, err := e.store.PhaseEntries(ctx, tx, merging)
	if err != nil {
		return gatedTree{}, err
	}
	for _, member := range members {
		if member.Phase != phase.Merging {
			continue
		}
		token, err := record.WorkerClaimOf(project, member.Key, claim.RoleMerger, entries)
		if err != nil {
			continue
		}
		merger := treeMerger{issue: member, token: token}
		if step, ok := openStepIn(OpenRoleSteps(member), claim.RoleMerger); ok {
			merger.agent = step.Agent
		}
		read.mergers = append(read.mergers, merger)
	}
	return read, nil
}

// deliverGateMove gives every merger of tree in merging, the gated tree as the move read it
// (readGatedTree), its one delivery of a move of the tree's standing design gate, in the
// transaction of the fact that moved it (putGateTold), and answers, by the merger's claim token,
// whether that delivery is the move's role message (tellGateMoved tells those mergers alone):
// dispatch://INFRA-2040 R8, D16 of its plan. Each merger's delivery is gateDelivery's choice,
// read from its run (record.Store.RoleRuns), from whether its pod's release is in progress
// (Pods.IssueReleasing) and, at an opening, from whether its step's agent is owed news of the
// approved design (owed, the tree's record.OwedNews as the opening read it, gateOpening, asked as
// openingDelivery asks it), and the gate's own start is written here (writeGateStart). A gate that
// moves over a lingering tree tells nobody
// (tellGateMoved), and delivers nothing either.
//
// At the opening the backstop of every merger of the tree in merging is cancelled too, whatever
// its delivery (Pods.CancelPodBackstopsOfRole): the opening's one delivery is the merger's task
// for the opening, so no backstop of its release gives it a second one. The gate's own wake
// cancels the woken merger's backstop as every wake does (Pods.TakePodWake), and the cancel here
// reaches the merger whose delivery is no wake.
//
// Each choice is logged once the fact commits, `workflow: a held merger's gate delivery` with the
// merger, the move and the choice, and the row the delivery is.
func (e *Engine) deliverGateMove(ctx context.Context, tx pgx.Tx, tree gatedTree, open bool, owed record.TreeNews) (map[claim.Token]bool, error) {
	if len(tree.mergers) == 0 || tree.root.Lingers() {
		return nil, nil
	}
	keys := make([]record.RoleRunKey, 0, len(tree.mergers))
	for _, m := range tree.mergers {
		keys = append(keys, record.RunKey(m.token, m.issue, claim.RoleMerger))
	}
	runs, err := e.store.RoleRuns(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	move := "closed"
	if open {
		move = "opened"
	}
	told := make(map[claim.Token]bool, len(tree.mergers))
	for _, m := range tree.mergers {
		releasing := false
		if e.cfg.Pods != nil {
			if releasing, err = e.cfg.Pods.IssueReleasing(ctx, tx, m.issue.Key); err != nil {
				return nil, err
			}
			if open {
				if err := e.cfg.Pods.CancelPodBackstopsOfRole(ctx, tx, m.issue.Key, claim.RoleMerger); err != nil {
					return nil, err
				}
			}
		}
		_, news := owed.MemberOf(m.issue.Key, m.agent)
		choice, queued := gateDelivery(runs[m.token], releasing, open, news)
		told[m.token] = choice == gateRoleMessage
		fields := []any{"issue", m.issue.Key, "claim", m.token, "move", move, "choice", choice.String(), "releasing", releasing}
		switch choice {
		case gateQueuedStart:
			fields = append(fields, "row", queued)
		case gateOwnStart:
			row, woke, err := e.writeGateStart(ctx, tx, m.issue)
			if err != nil {
				return nil, err
			}
			fields = append(fields, "row", row, "wake", woke)
		}
		e.logOnCommit(ctx, "workflow: a held merger's gate delivery", fields...)
	}
	return told, nil
}

// writeGateStart writes the design gate's own start of the merger of issue (gateOwnStart), and
// answers the outbox row it wrote and whether that row is a wake: a wake of kind
// pods.WakeDesignGate for a claim an idle release took whose wake is taken, and otherwise a start
// that names no phase, through the one helper the task of a wait's time is written with
// (wakeOrStart). Such a start overtakes a release of the merger's pod still in progress, and it
// brings back a claim suspended by the time it runs, as the wait's start does. Its task says only
// that the gate moved (gateMovedTask), and the row carries the mark that its send puts the gate's
// whole message in front of it, built as the gate stands then (record.SuperviseRequest.GateMessage,
// MergerGateMessage): a start the close wrote and the opening overtook says that the gate opened.
// The task names no phase, so the outbox's fence lets it through the hold.
func (e *Engine) writeGateStart(ctx context.Context, tx pgx.Tx, issue record.Issue) (int64, bool, error) {
	task := gateMovedTask(issue.Tree)
	return e.wakeOrStart(ctx, tx, issue, pods.WakeDesignGate, record.SuperviseRequest{Op: "start",
		Tree: issue.Tree, Role: claim.RoleMerger, Generation: issue.GenerationOf("start", claim.RoleMerger), Task: task, GateMessage: true})
}

// gateMovedTask is the task of the design gate's own start of a merger on tree: that the gate
// moved, and that the text in front of it gives the gate's state at the send (MergerGateMessage).
// A woken merger reads it behind the wake's own preamble (WakeTask, pods.WakeDesignGate).
func gateMovedTask(tree string) string {
	return fmt.Sprintf("The design gate of %s moved. The text at the start of this task gives the state of the gate "+
		"at the time the daemon sent you this task. Do what that text says.", tree)
}

// newsDue says whether writing after over before — the row the issue held for the step, when
// held — queues the reconcile of the tree's news; opened says the write told the standing gate
// open. A row that owes Dispatch's digest (record.DigestOwed) queues none: its effects wait for the
// digest (dispatch://INFRA-6065 R3). Otherwise a write that raises the approved version of a step
// the tree is gated on (raisesApproval) queues it, as it always has. A row in version mode queues
// it besides on an opening, today's rule. A row in hash mode queues it on an opening, and on the
// fact that settles a digest the row owed (whatever standing it settles at, since a raise the owed
// digest held back is due then), only where record.OwedNews, over the record as this write leaves
// it, shows some holder owed news: an opening by Dispatch's verdict with no new approval owes
// nobody anything, and a holder owed news from before a close still gets its reconcile. The tree's
// news facts it read for that are returned, nil where it read none, so the opening it tells reads
// them again only where it must (tellGateMoved).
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

// approvedNamed is the version of the approval an opening of gate at version names: in hash mode,
// the person's approval the row holds where it is of an older version, which Dispatch's verdict
// reports current for version (dispatch://INFRA-6065 R3); otherwise version itself, which a step
// on an ancestor's basis, and every opening in version mode, opens at.
func approvedNamed(gate record.DesignGate, version int) int {
	if gate.Verdict == nil || gate.OnBasis() {
		return version
	}
	if approval := gate.ApprovedByPerson(); approval != nil && approval.Version < version {
		return approval.Version
	}
	return version
}

// approvedAtWords is how a text says where gate, a row that reads open as told
// (record.ToldStanding), is approved, after "approved": "at version <n>", the version the gate
// stands open at; or, where a person approved an older version that Dispatch's verdict reports
// current for that one (dispatch://INFRA-6065 R3), "at version <a>, which Dispatch reports current
// for version <n>,", whose closing comma the sentence goes on after. The version the gate stands
// at is the verdict's in hash mode, so a version that owes its digest is not named before its
// digest settles it, and the latest in version mode. The resume task (resumeTask) and the
// architect's start (gateStanding) say it in these words.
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

// putGatePublished writes gate's row as putGateTold does, and then publishes the documents key's
// steps record where that write changed them (record.PublishChangedGates), against the rows key
// held before the write. It is the whole write of a row that no read before it has given the
// caller the issue's rows for: an artifact event's own apply (applyArtifact) and the opening or
// the end of a step's wait on an ancestor's request (openPendingBasis, endPendingBasis).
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

// raisesApproval says whether writing after over before — the row the issue held for the step,
// when held — raises the step's approved version: after holds an approval, and before held none,
// held one of another document, or held a lower one. An approval given again after a changes
// request cleared it is a raise: what each holder took is weighed against it anew.
func raisesApproval(before record.DesignGate, held bool, after record.DesignGate) bool {
	switch {
	case after.ApprovedVersion == nil:
		return false
	case !held || before.ArtifactID != after.ArtifactID || before.ApprovedVersion == nil:
		return true
	}
	return *after.ApprovedVersion > *before.ApprovedVersion
}

// standingGateTold is whether the tree's work stands released under gates, the rows an issue
// holds by step, as the tree was last told it: no step the tree is gated on (record.TreeSteps: the
// deployment's, and a criteria row its architect registered beside a deployment that gates spec
// and not criteria) is closed as told with a row of its own (classify.StandingGateTold). So a new
// version of a registered Verification document closes it as a new spec version does. Every
// reader that tells the tree's standing reads it (putGateTold), so a fill window tells nobody. The
// merger's start hold reads classify.StandingGate over the same rows (the outbox's
// readGateSnapshot, and HeldByDesignGate, which asks it of a claim), which is the same answer
// except while a row owes Dispatch's digest (dispatch://INFRA-6065 R3): the hold then holds the
// merger, and the message says nothing until the digest settles the row. A step the deployment
// gates that nothing has registered holds the tree's work (FirstClosedStep) but names no document,
// so nobody can be asked about it and nothing can be said of it: it is why the message reads
// StandingGate's rule rather than DesignGatesOpen, and the one difference between them.
func (e *Engine) standingGateTold(gates map[record.DesignStep]record.DesignGate) bool {
	_, held := classify.StandingGateTold(e.cfg.Steps, gates)
	return !held
}

// HeldByDesignGate is the closed gate that holds role's work on issue, and whether one does: only
// the merger of an issue in merging is held, and only while a step the deployment gates holds a
// row no approval has opened (classify.StandingGate over gate's steps and rows). The gate
// answered is that row, which names the step, the document and its version.
//
// It is the test the outbox's fence on a merger's phase start reads (internal/daemon's
// mergerHeld, for mergerWaitsForTheDesignGate), asked of a claim rather than of a start row: a
// merger in merging is held exactly while the fence would hold its phase start. The message reads
// the standing told (standingGateTold), the same answer but while a row owes Dispatch's digest.
// A step the deployment gates that nothing has registered holds no merger,
// although it holds the tree's work (record.TreeGate.Open reads it closed): it names no document,
// so the fence lets the merger's start through. Nor does an empty gates.design, which asks no
// person about anything, whatever rows the root holds.
func HeldByDesignGate(issue record.Issue, role claim.Role, gate record.TreeGate) (record.DesignGate, bool) {
	if role != claim.RoleMerger || issue.Phase != phase.Merging {
		return record.DesignGate{}, false
	}
	return classify.StandingGate(gate.Steps, gate.Rows)
}

// gateClosedWords are the words every text that tells of a closed design gate opens with: the
// tree, the gated step whose document moved, that document and its version, and that a reviewer
// holds that version (withItsReviewer). The closing message (tellGateMoved) and the note a held
// merger's task carries (MergerGateNote) both open with them, and so does the form the merger
// prompt quotes (roles/merger.md, "A closed design gate"), so a merger reads the two texts as one
// state.
func gateClosedWords(tree string, step record.DesignStep, document string, version int) string {
	return "The design gate of " + tree + " closed: " + withItsReviewer(step, document, version)
}

// withItsReviewer is how every text of the daemon's that tells of a closed design gate names the
// document version that closes it: version of step's document (document) is with its reviewer.
// The closed gate's words (gateClosedWords), the declaration's refusal for a held merger
// (recordRefusal) and the outbox's waits on the hold (internal/daemon's
// mergerWaitsForTheDesignGate and deliverHeld, through GateWithItsReviewer) all say it so.
func withItsReviewer(step record.DesignStep, document string, version int) string {
	return fmt.Sprintf("version %d of its %s document (%s) is with its reviewer", version, step, document)
}

// GateWithItsReviewer is withItsReviewer of gate, the closed gate's row that holds a merger
// (HeldByDesignGate): its step, named as the spec where it names none, its document and the
// version with its reviewer.
func GateWithItsReviewer(gate record.DesignGate) string {
	return withItsReviewer(gate.Step.OrSpec(), gate.ArtifactID, gate.LatestVersion)
}

// mergerClosedNote is what a merger is told of a closed design gate: the closed gate's words, then
// what the merger must do until the gate opens. It is the note of every task a held merger is
// sent (MergerGateNote), the closing message a live merger is sent (tellGateMoved) and the
// closing message the gate's own task carries (MergerGateMessage), so every text the merger reads
// during the hold says the same (dispatch://INFRA-2040 R7, R8).
func mergerClosedNote(tree string, step record.DesignStep, document string, version int) string {
	return gateClosedWords(tree, step, document, version) +
		". Merge nothing, enqueue nothing, and take a pull request you queued back out of the merge queue."
}

// MergerGateNote is the design gate's state that role's task on issue carries at its send
// (dispatch://INFRA-2040 R7, D15 of its plan), built from gate as it stands at that send and
// from the one hold rule (HeldByDesignGate). The merger of an issue in merging the gate holds
// reads that the gate closed, which document version is with its reviewer, and what it must do
// until the gate opens: the closing message's words, then its own (mergerClosedNote). The merger
// of an issue in merging on a tree that has a registered row of a gated step, none of them held,
// reads that the gate stands open, which says the gate's state and nothing more, so it is true of
// a gate that never closed. Every other task carries no note: another role's, another phase's,
// and a merger's whose tree has no registered row of a gated step or whose deployment gates no
// step, since no gate holds it and no document could be named.
//
// For the open note, the step and version the send's line names are those of the registered
// gated step whose approval stands newest (newestApproval).
func MergerGateNote(issue record.Issue, role claim.Role, gate record.TreeGate) supervise.GateNote {
	if closed, held := HeldByDesignGate(issue, role, gate); held {
		step := closed.Step.OrSpec()
		return supervise.GateNote{Text: mergerClosedNote(issue.Tree, step, closed.ArtifactID, closed.LatestVersion),
			State: supervise.GateClosed, Step: string(step), Version: closed.LatestVersion}
	}
	newest, found := newestApproval(issue, role, gate)
	if !found {
		return supervise.GateNote{}
	}
	return supervise.GateNote{Text: fmt.Sprintf("The design gate of %s stands open: every gated step that someone registered is approved.", issue.Tree),
		State: supervise.GateOpen, Step: string(newest.Step.OrSpec()), Version: newest.LatestVersion}
}

// MergerGateMessage is the design gate's whole message that the gate's own task of role on issue
// carries at its send (record.SuperviseRequest.GateMessage, dispatch://INFRA-2040 R8, D16 of its
// plan), built from gate as it stands at that send, as the note of every other task is
// (MergerGateNote): while the gate holds the merger, the closing message, which is the closed
// note; while it stands open, the opening message, naming the registered gated step whose
// approval stands newest, its document and the version approved, and every gated step that stands
// open on an ancestor's approval (gateOpenedMessage, basisStepsOf). So the task the gate's close
// wrote and the opening overtook says that the gate opened, and the reverse. A task that carries
// no note carries no message either.
func MergerGateMessage(issue record.Issue, role claim.Role, gate record.TreeGate) supervise.GateNote {
	note := MergerGateNote(issue, role, gate)
	if note.State != supervise.GateOpen {
		return note
	}
	newest, _ := newestApproval(issue, role, gate)
	note.Text = gateOpenedMessage(issue.Tree, newest.Step.OrSpec(), newest.ArtifactID, approvedNamed(newest, newest.LatestVersion),
		newest.LatestVersion, basisStepsOf(gate.Steps, gate.Rows))
	return note
}

// newestApproval is, for the merger of an issue in merging under a deployment that gates steps,
// the registered row of a gated step whose approval stands newest (record.EventMark.After, the
// later step in the deployment's order where the marks cannot say), and whether there is one. The
// open note and the opening message the merger's task carries name it (MergerGateNote,
// MergerGateMessage).
func newestApproval(issue record.Issue, role claim.Role, gate record.TreeGate) (record.DesignGate, bool) {
	if role != claim.RoleMerger || issue.Phase != phase.Merging || len(gate.Steps) == 0 {
		return record.DesignGate{}, false
	}
	var newest *record.DesignGate
	for _, step := range gate.Required() {
		if row, registered := gate.Rows[step]; registered && (newest == nil || row.ApprovedMark.After(newest.ApprovedMark)) {
			newest = &row
		}
	}
	if newest == nil {
		return record.DesignGate{}, false
	}
	return *newest, true
}

// tellChangesOnce tells fact's changes request to its issue's architect once, by a notice or by the
// task that resumes it, never both. A request that answered the root's wait is named by that task.
// So is one placed after the wait began that the gate records as told (recorded), whatever
// answered the wait: the resume task carries the current gate state, and an earlier changes notice
// would make a later approval's design-approved wake read as superseded. Otherwise the notice tells
// it. step is the gate step the document fact names is registered for, which keys the decision the
// notice carries (stepRef).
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
	}
	return e.tellChanges(ctx, tx, fact.Key, step, fact.ArtifactID, fact.Version, fact.Reason, fact.Actor.Name(), fact.Mark, !byResume)
}

// placeable says whether a changes request can be placed against key's wait, and so may be told
// and recorded as told (unplaceable). Every other event is placeable.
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
