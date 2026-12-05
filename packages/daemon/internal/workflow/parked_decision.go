package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// relayParkedDecision hands a person's answer, resolution or reply on ask of key to the one rule
// for a decision nobody in its tree hears (record.RelayParkedDecision), and logs one line for what
// became of it: relayed to the project's controller, which decides whether the tree runs again
// (skill://legion-controller/references/parked-decisions.md); kept alone for the next architect
// start of a root that waits for its slot, whose tree already runs again; not relayed, for a
// session's write on a parked tree or on a root waiting for its slot, or for a root out of Legion's
// work whose status someone moved back into work. A decision on a tree that runs, which hears it
// itself, and
// an ask of an issue Legion does not record log nothing: that is every ordinary ask. The writes are
// in the event's own transaction, which ApplyFact keys by the Dispatch event's id, so a replay
// writes none of them again.
func (e *Engine) relayParkedDecision(ctx context.Context, tx pgx.Tx, key, ask string, decision record.ParkedDecision) error {
	root, err := e.treeRoot(ctx, tx, key)
	if err != nil || root == nil {
		return err
	}
	outcome, err := record.RelayParkedDecision(ctx, tx, e.store, key, *root, !record.InLegionsWork(*root),
		decision, record.Notice{}, e.cfg.Steps)
	if err != nil {
		return err
	}
	args := []any{"issue", key, "root", root.Key, "ask", ask, "decision", decision.Decision, "ref", decision.Ref, "actor", decision.Actor}
	switch outcome {
	case record.RelaySent:
		e.logOnCommit(ctx, "workflow: a person's decision on a parked tree goes to the controller", args...)
	case record.RelayKept:
		e.logOnCommit(ctx, "workflow: a person's decision on a tree waiting for its slot is kept for its architect's start", args...)
	case record.RelayNoPerson:
		if decision.Decision == record.DecisionAskReply {
			e.logOnCommit(ctx, "workflow: a session's reply on a parked tree is not relayed", args...)
		} else {
			e.logOnCommit(ctx, "workflow: a session's answer or resolution on a parked tree is not relayed", args...)
		}
	case record.RelayNoPersonWaiting:
		e.logOnCommit(ctx, "workflow: a session's decision on a tree waiting for its slot is not kept", args...)
	case record.RelayNotParked:
		e.logOnCommit(ctx, "workflow: a decision on a root out of Legion's work whose status someone moved back into work is not relayed", args...)
	}
	return nil
}

// treeRoot is the record of key's gate root on the Dispatch chain (gateRootOf), nil when key is not
// recorded: key's own row when it holds its own gate.
func (e *Engine) treeRoot(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return issue, err
	}
	root, err := e.gateRootOf(ctx, tx, *issue)
	if err != nil {
		return nil, err
	}
	return &root, nil
}

// ParkedDecisionTask is what root's architect is told at its start when the daemon kept a person's
// decision on an issue of its tree while nobody in the tree could hear it (relayParkedDecision,
// the outbox's parkDecision): each decision's ref, kind and author, newest first, so the architect
// reads what brought it back, as ResumeAwaitedRoot names an answered root's answer. Admission's
// start carries it as its task; every later launch's ready (claimReady: a relaunch, `legion claims
// retry`) adds what was kept since to its catch-up. When the new run found the root's spec
// approved at a version below its latest (Store.KeepReadmittedApproval: a person approved a
// version the spec has since moved past), it also names both versions, so the
// architect requests approval of the latest. It first forgets what is no longer the person's word,
// and the kept approval once it stood on an open gate (ForgetSuperseded), then renders what is left
// (KeptDecisionsTask).
//
// What it may name is what root's architect is owed now: every row of an issue whose gate root on
// the Dispatch chain is root (record.KeptMembers, R18 of dispatch://INFRA-3320) that no counting
// claim or hold holds (Store.UnclaimedKeptOf). A claim or a hold an issue left behind under
// another gate root counts for nothing, so a change of parent, a park and a return each bring
// what was decided on an issue to this task with nothing moved, in whatever order their
// admissions run.
//
// The text names no generation: a start's task waits on its claim and is prompted whenever that
// claim is next ready, which can be generations later, and the one architect session of the root
// reads it then as what a person decided on its tree. It deletes only the rows ForgetSuperseded
// forgets: the caller enqueues the task with the record of what it named (record.KeptDecisions)
// and claims those rows for it in the same transaction (EnqueueNaming). A catch-up that published
// tells what it named (Store.ForgetKeptDecisionsOf) and a start's task tells it at the
// confirmation of the delivery the claim queued it as, each but a kept approval that the told
// standing alone withholds from the text the architect is given (KeptApprovalWithheld), whose row
// stays kept; one that reached no architect hands it over (HandOverKept). Both results are zero
// when there is nothing to name.
func ParkedDecisionTask(ctx context.Context, tx pgx.Tx, store record.Store, steps []record.DesignStep, root record.Issue) (string, *record.KeptDecisions, error) {
	members, err := record.KeptMembers(ctx, tx, store, root.Key)
	if err != nil {
		return "", nil, err
	}
	decisions, approval, err := store.UnclaimedKeptOf(ctx, tx, root.Key, members)
	if err != nil {
		return "", nil, err
	}
	owed := record.KeptDecisions{KeptApproval: approval}
	for _, d := range decisions {
		owed.Decisions = append(owed.Decisions, d.Mark())
	}
	gates, err := ForgetSuperseded(ctx, tx, store, steps, root.Key, owed)
	if err != nil {
		return "", nil, err
	}
	task, kept := KeptDecisionsTask(gates, steps, root.Key, owed)
	if task == "" {
		return "", nil, nil
	}
	return task, &kept, nil
}

// KeptGates is the gates a list of kept decisions is asked of: those of each issue a decision was
// made on, and the tree's own for its kept approval, by issue.
type KeptGates map[string]map[record.DesignStep]record.DesignGate

// ReadKeptGates reads in tx the gates owed is asked of (KeptGates), in one read
// (record.Store.Gates), and writes nothing: a delivery's read-only transaction reads them so (the
// daemon's readNoticeTree). An issue with no gate has no entry, which gateOf reads as no gate.
func ReadKeptGates(ctx context.Context, tx pgx.Tx, store record.Store, tree string, owed record.KeptDecisions) (KeptGates, error) {
	var issues []string
	for _, d := range owed.Decisions {
		if !slices.Contains(issues, d.Issue) {
			issues = append(issues, d.Issue)
		}
	}
	if owed.Approved > 0 && !slices.Contains(issues, tree) {
		issues = append(issues, tree)
	}
	return store.Gates(ctx, tx, issues)
}

// ForgetSuperseded reads the gates owed is asked of (ReadKeptGates) and deletes in tx the row of
// every decision of owed that is no longer the person's word (keptSuperseded, SupersedingApproval)
// and the row of the approval a re-admission kept once it stood on an open gate, and returns the
// gates it read, for the caller to render the task from (KeptDecisionsTask). It is the write half
// of a kept-decisions task, and every caller that renders one at a start, a ready or a send calls
// it first; the delivery of a catch-up, whose read is read-only, renders from ReadKeptGates and
// deletes nothing.
//
// A decision that is no longer the person's word is forgotten: a changes request that a later
// approval followed, or an approval the gate no longer holds, since a later changes request or
// approval took its place. Nothing of the decision is left to tell. If the row stays KEPT, every
// later start, catch-up and hand-over asks it again. Also, a later changes request that clears the
// gate's approval on a tree that runs, which keeps nothing, would make an old changes request read
// as the person's word again. A row a claim still holds is not this caller's to delete, and it
// stays (Store.ForgetKeptDecisionsOf, asked for no outbox row). The rows are deleted over the
// issues the decisions were made on: owed is what the caller read as owed to tree on the Dispatch
// chain (the members record.KeptMembers reads for a start, a ready or a send, the cleared issue
// for a clear), so no stored tree is asked again which architect a row is owed to. A kept
// approval that is superseded still stays in its row (Store.KeepReadmittedApproval replaces it at
// the next new run). A kept approval that still stands (keptApprovalStands) while the step's gate
// stands open (record.GateOpen) is forgotten, and that is final. The gate holds it while the step
// stands open, whichever approval opened the step: the person's approval itself, or an ancestor's
// approval on a basis, beside which the gate keeps the person's apart
// (record.DesignGate.KeptPerson). Nothing is owed for an approval on which the step stood open, so
// the row goes: kept, it would ask the architect to request approval again once the step's told
// standing reads closed (record.ToldStanding), as after a newer version's digest reads that
// approval not current, in hash mode, or after a newer version is written, in version mode; either
// also ends a basis. The gates a decision is asked of go when a generation is cleared, so each
// clear runs this forget first, over the decisions kept on the issue it clears
// (Engine.ClearGeneration hands it to record.Store.ClearGeneration, which builds that set), and
// asks what every start and catch-up asks.
func ForgetSuperseded(ctx context.Context, tx pgx.Tx, store record.Store, steps []record.DesignStep, tree string,
	owed record.KeptDecisions) (KeptGates, error) {
	gates, err := ReadKeptGates(ctx, tx, store, tree, owed)
	if err != nil {
		return nil, err
	}
	var spent record.KeptDecisions
	var made []string
	for _, d := range owed.Decisions {
		if keptSuperseded(gates[d.Issue], steps, d) != nil {
			spent.Decisions = append(spent.Decisions, d)
			if !slices.Contains(made, d.Issue) {
				made = append(made, d.Issue)
			}
		}
	}
	if keptApprovalStands(gates, steps, tree, owed.KeptApproval) && record.GateOpen(gates[tree][owed.Step.OrSpec()]) {
		spent.KeptApproval = owed.KeptApproval
	}
	if len(spent.Decisions) > 0 || spent.Approved > 0 {
		if err := store.ForgetKeptDecisionsOf(ctx, tx, tree, made, spent, 0); err != nil {
			return nil, err
		}
	}
	return gates, nil
}

// KeptDecisionsTask is the text that names owed to the architect of tree, and the part of owed it
// names (kept), rendered from gates (ReadKeptGates) and writing nothing. It is the one wording a
// start task and a catch-up both use (ParkedDecisionTask), the one a held task is written back to
// when the task waits to be sent (supervise's Deps.RootTask, the daemon's rootTask, NarrowRootTask),
// beside the roots that rest on the root's approval (ArchitectStart.Resting), and the one a
// catch-up is written again in when it is delivered (the daemon's readNoticeTree): a task that
// names nothing is "", which is retired rather than sent.
//
// Each decision is asked in the loop that writes it whether it is still the person's word
// (SupersedingApproval), so no task can name a kept decision that nobody asked about. A kept
// decision is asked as its relay is: at the version reviewed, at its own place in Dispatch's log
// and of the document reviewed (record.DecisionMark.Version, Seq, At and Artifact, which the
// outbox's parkDecision keeps from the notice's Version, Review and Artifact). The approval is
// the root's own, and it is named only while a person approves its step (record.TakesStep:
// gates.design off asks no person, and a step the deployment stopped gating asks no person either,
// unless it is criteria the root registered beside a deployment that gates spec and not criteria),
// on the document of that step (record.DesignStep.Document), which is the document the person
// reviewed and the one whose approval the architect requests again. It is asked through the one
// ask the news makes of an approval it tells (StepApprovalStands, SupersedingApproval), as a
// person's approval: of the document the new run kept it of (record.KeptApproval's Artifact;
// a pair kept before that field is asked of whichever document the gate holds), at the version the
// person approved, with no mark. It stands while the step has no gate, which records nothing
// later, or while the gate holds that version of that document approved by a person. It is not
// named once a later approval replaced it, which is the person's
// word in its place, so the sentence would ask them again for what they already decided; nor once
// a later changes request cleared it, which is the person's word against that version; nor once
// the step's gate holds another document.
//
// Before the new generation registers the step there is no gate row, since the new run's clear
// deleted it (Engine.ClearGeneration), so the kept approval stands and is named. What the
// registration records then depends on the mode (intake.ReadApproval, which the api's
// gateRegister calls). In version mode it records only an approval of the latest version
// (dispatch.Approval.Stands, which is ApprovedLatest where Dispatch sends no digest_owed), and
// carries an older one only from a stored gate of the same document (gateRegistered), which the
// clear deleted, so the gate holds no approval below the latest. The kept approval is below the
// latest, so it is no longer named unless a person approves that same version of that document
// again. In hash mode it records the approval Dispatch shows, of whatever version, so the gate
// can hold the kept approval below the latest.
//
// The kept approval is named only while the step's told standing is closed (record.ToldStanding):
// a step told open on an approval that stands needs no request to approve the latest version
// again (R5 of dispatch://INFRA-6065), and while a version owes its digest the daemon tells no
// step closed (R3). A step with no gate row reads closed, so its kept approval is named.
// ForgetSuperseded forgets the pair's row only where the step's gate stands open
// (record.GateOpen), so where the gate of a step told open reads closed while a newer version owes
// its digest, the kept approval is neither named here nor forgotten by ForgetSuperseded: the told
// standing alone withholds it (KeptApprovalWithheld), and kept is without it.
//
// In version mode the told standing is record.GateOpen, since the row stores none, so the kept
// approval is named while the gate reads closed. The gate stands open on the kept approval there
// only for a step open on an ancestor's basis whose person's approval
// (record.DesignGate.KeptPerson) is the kept version, and for a pair kept before
// record.KeptApproval named its document, which is asked of whichever document the gate holds, so
// a gate of another document approved at its latest version, the kept version, holds it: neither
// is named. A newer version closes the gate and ends a basis, so the kept approval is then named.
//
// In hash mode the told standing is the one the daemon last told (record.DesignGate.ToldOpen),
// which a version that owes its digest (record.DigestOwed) leaves as it was. A step told open,
// where Dispatch's verdict reports the kept approval current for the latest version, names
// nothing, and stays told open while a newer version owes its digest, so that fill window names
// nothing either. A step told closed, where the verdict reports the kept approval not current,
// names it, and stays told closed while a newer version owes its digest, so the kept approval is
// named then too. Once the digest of the newer version settles the step, the told standing is
// what the verdict at that version reads (record.ToldOpenAfter): closed where it reports the kept
// approval not current, which names it, and open where it reports it current, which names
// nothing.
//
// In hash mode a step that a basis opened at its latest version reads the version rule
// (record.GateOpen) and is told open there (record.ToldOpenAfter reads such a step open, also
// while a digest is owed), so the person's approval it holds apart (KeptPerson) is not named. A
// version written after the basis opened, which owes its digest, ends no basis and leaves that
// told standing, so that fill window names nothing either. The digest that settles that version
// ends the basis (classify.ApplyGateFact, record.CloseBasis): the step falls back to the person's
// approval it held apart, and its told standing is what the verdict at that version reads of
// that approval, so the kept approval is named where the verdict is not current, and not where it
// is current.
//
// The sentence names as the latest version the higher of the pair's and the one the step's gate
// records, so a version written since the new run, one that owes its digest included, is the one
// the architect requests approval of; a step with no gate row names the pair's. kept is the pair
// as it was kept all the same: the store claims and forgets the row by both its versions.
//
// The approval kept is a person's approval of an earlier version of the root's own document,
// never the version an ancestor's approval opened a step at (Engine.keepStaleApproval reads
// record.DesignGate.ApprovedByPerson), and it is asked as a person's (StepApprovalStands with no
// basis), so the task names no approval of the root's document that a basis gave
// (dispatch://INFRA-3320, R2 and R3). Beside the request of the latest version it names R1's path:
// a registration on an approved ancestor's approval, where the root is written as a view on that
// ancestor.
func KeptDecisionsTask(gates KeptGates, steps []record.DesignStep, tree string, owed record.KeptDecisions) (string, record.KeptDecisions) {
	var kept record.KeptDecisions
	named := make([]string, 0, len(owed.Decisions))
	for _, d := range owed.Decisions {
		if keptSuperseded(gates[d.Issue], steps, d) != nil {
			continue
		}
		kept.Decisions = append(kept.Decisions, d)
		named = append(named, fmt.Sprintf("%s (%s by %s)", d.Ref, d.Decision, d.Actor))
	}
	step := owed.Step.OrSpec()
	if keptApprovalStands(gates, steps, tree, owed.KeptApproval) && !record.ToldStanding(gates[tree][step]) {
		kept.KeptApproval = owed.KeptApproval
	}
	var parts []string
	if len(named) > 0 {
		parts = append(parts, fmt.Sprintf("While nobody in %s's tree could hear it, a person decided on the tree: %s. Read each before you continue.",
			tree, strings.Join(named, "; ")))
	}
	if kept.Approved > 0 {
		document, latest := kept.Step.Document(), kept.Latest
		if gate, held := gates[tree][step]; held {
			latest = max(latest, gate.LatestVersion)
		}
		parts = append(parts, fmt.Sprintf("A person approved version %d of the %s, and the %s is now at version %d. "+
			"Request approval of version %d, as skill://legion-architect/references/design-gate.md (\"The armed gate\") says. "+
			"The other way is to write %s as a view on an approved ancestor and register the step on that ancestor's approval, as the same page says.",
			kept.Approved, document, document, latest, latest, tree))
	}
	return strings.Join(parts, " "), kept
}

// keptApprovalStands is whether the approval a new run kept for tree (owed) is still the person's
// word, asked of tree's gates in gates under steps, the steps the deployment gates: a
// person approves its step (record.TakesStep), and the one predicate answers that the step's gate
// still holds it, asked as a person's approval (StepApprovalStands with no basis). It reads no
// standing of the step (record.GateOpen, record.ToldStanding): an approval the gate holds is the
// person's word whether the step stands open on it or not.
func keptApprovalStands(gates KeptGates, steps []record.DesignStep, tree string, owed record.KeptApproval) bool {
	step := owed.Step.OrSpec()
	return owed.Approved > 0 && record.TakesStep(steps, step) &&
		StepApprovalStands(gates[tree], step, owed.Artifact, owed.Approved, false)
}

// KeptApprovalWithheld is whether the told standing alone withholds the approval a new run kept
// for tree (owed), asked of tree's gates in gates under steps, the steps the deployment
// gates: the approval is still the person's word (keptApprovalStands), the step's gate does not
// stand open (record.GateOpen), and the step is told open (record.ToldStanding). The two
// standings differ only in hash mode while a version owes its digest (record.ToldOpenAfter), so
// this is a fill window: the step was told open, on the approval or on an ancestor's approval
// beside which the gate keeps it apart, and a newer version owes its digest. KeptDecisionsTask
// names no such approval and ForgetSuperseded forgets no such row, and neither thing that ends a
// kept approval's row has happened: no later decision superseded the approval, and the gate does
// not stand open on it. So it is the one test a delivery makes before it lets go of the row of a
// kept approval its text does not name: where it answers true the row stays kept, as a compose
// leaves it (ParkedDecisionTask), for the next start or ready to name once the owed digest
// reports the approval not current and the step is told closed. The send of a held task asks it
// of the gates it writes the task from (the daemon's rootTask), and the delivery of a catch-up of
// the gates it writes Decided from (the daemon's readNoticeTree).
func KeptApprovalWithheld(gates KeptGates, steps []record.DesignStep, tree string, owed record.KeptApproval) bool {
	gate := gates[tree][owed.Step.OrSpec()]
	return keptApprovalStands(gates, steps, tree, owed) && !record.GateOpen(gate) && record.ToldStanding(gate)
}

// keptSuperseded is what took the place of the kept decision mark (SupersedingApproval), nil while
// it stands, asked of gates, the gates of the issue it was made on, under steps, the steps the
// deployment gates. It is asked of the step whose document its reference names (RefSuperseded),
// at the version reviewed, at the review's place in Dispatch's log and of the document reviewed,
// as the relay of the same decision is asked (NoticeSuperseded): an approval of a later version
// is the person's word in a changes request's place whichever of the two Dispatch marked first,
// the approval of a document the step's gate has moved to answers no review of the one it left,
// and a kept approval stands only while the gate still holds it. A row kept with no version (an
// earlier release's, or a notice's that carried none) is asked at the version its gate holds
// approved, and one kept with no document is asked of whichever document the gate holds. A
// reference that names no step's document is asked of no gate, and stands.
func keptSuperseded(gates map[record.DesignStep]record.DesignGate, steps []record.DesignStep, mark record.DecisionMark) *Supersession {
	return RefSuperseded(gates, steps, mark.Issue, mark.Ref, Decision{Kind: mark.Decision, Artifact: mark.Artifact,
		Version: mark.Version, Mark: record.EventMark{Seq: mark.Seq, At: mark.At}})
}

// ParkedDecisionTask is ParkedDecisionTask over the engine's store and gated steps.
func (e *Engine) ParkedDecisionTask(ctx context.Context, tx pgx.Tx, root record.Issue) (string, *record.KeptDecisions, error) {
	return ParkedDecisionTask(ctx, tx, e.store, e.cfg.Steps, root)
}

// EnqueueNaming enqueues payload for issue, due at, a root-architect start or a catch-up notice
// whose task names kept of what issue's architect is owed (ParkedDecisionTask), and claims those
// rows for that outbox row in the same transaction (Store.ClaimKeptDecisionsOf), over the members
// of issue's own key (record.KeptMembers), the key ParkedDecisionTask composed kept over, so no
// other start or catch-up of that gate root names them until that row settles them: a catch-up
// that published tells them, a start whose task the claim queued leaves them to that delivery's
// confirmation, each but a kept approval that the told standing alone withholds from the text the
// architect is given, which it leaves KEPT (KeptApprovalWithheld), and a row that reached no
// architect hands them over (HandOverKept). A nil kept enqueues payload as enqueueAt does.
func EnqueueNaming(ctx context.Context, tx pgx.Tx, store record.Store, issue string, payload record.OutboxPayload,
	kept *record.KeptDecisions, at time.Time) error {
	if kept == nil {
		row, err := queuedRow(ctx, tx, store, issue, payload, at)
		if err != nil {
			return err
		}
		return store.Enqueue(ctx, tx, row)
	}
	_, err := enqueueNamingID(ctx, tx, store, issue, payload, kept, at)
	return err
}

// enqueueNamingID is EnqueueNaming for a caller that needs the id of the row it writes: the row
// is always written with that id kept (Store.EnqueueID), which refuses another project's key where
// Store.Enqueue skips it, and kept, where it is not nil, is claimed for that row.
func enqueueNamingID(ctx context.Context, tx pgx.Tx, store record.Store, issue string, payload record.OutboxPayload,
	kept *record.KeptDecisions, at time.Time) (int64, error) {
	row, err := queuedRow(ctx, tx, store, issue, payload, at)
	if err != nil {
		return 0, err
	}
	id, err := store.EnqueueID(ctx, tx, row)
	if err != nil {
		return 0, err
	}
	if kept != nil {
		members, err := record.KeptMembers(ctx, tx, store, issue)
		if err != nil {
			return 0, err
		}
		if err := store.ClaimKeptDecisionsOf(ctx, tx, issue, members, *kept, id); err != nil {
			return 0, err
		}
	}
	return id, nil
}

// EnqueueNaming is EnqueueNaming over the engine's store.
func (e *Engine) EnqueueNaming(ctx context.Context, tx pgx.Tx, issue string, payload record.OutboxPayload, kept *record.KeptDecisions, at time.Time) error {
	return EnqueueNaming(ctx, tx, e.store, issue, payload, kept, at)
}

// HandOverKept is the one rule a release of kept decisions follows: a release never leaves a kept
// decision unclaimed while the gate root it is owed to has an architect to tell. It unclaims
// everything outbox row from holds (Store.ReleasedKeptIssues) — from told no architect what it
// named — and writes a fresh catch-up to the architect of each gate root the released rows are
// owed to now on the Dispatch chain (record.KeptOwedTo, CatchUpTheTreesOwed). That is read from
// the rows rather than from the row's own issue, because an issue the row named can have moved
// under another gate root since the row was composed: that root is what owes the person an
// answer, and its architect is the one told
// at once. A row that holds nothing returns at once, so a row whose settle committed and whose
// finish did not writes no second catch-up when it runs again.
//
// Four finishes hand over, and only four: an architect start whose task reached no claim (the
// outbox's settleKept), a catch-up a newer one supersedes (catchUpSuperseded, the outbox's
// notice), a receipt timeout on a catch-up the re-hold finds superseded, which queues no copy
// to carry its claims on (the daemon's reholdNotice, through the same supersededKept), and a
// receipt timeout on a catch-up whose re-holds are spent, which queues no copy either while its
// architect still holds its launch (reholdNotice, through spentKept). Every other
// undelivered finish keeps the older rule — the row's deletion releases what it claimed, and the
// architect's next ready names every unclaimed decision in its catch-up. Each of those endings is
// one where the architect can take no notice at all now — it is unroutable, its architect stopped
// with its finished tree or will not hold its role again, its holder refused the delivery or the
// listener's grant denied it — so a fresh catch-up would reach nobody either, and what the ending
// releases waits for that architect's next launch, whose ready names every unclaimed decision. A
// receipt timeout that draws a copy neither tells nor hands over: the re-held copy carries the
// claims on (Store.MoveKeptClaims). It runs in the caller's transaction, over the engine's store
// and design-gate steps.
func (e *Engine) HandOverKept(ctx context.Context, tx pgx.Tx, from int64, now time.Time) error {
	issues, err := e.store.ReleasedKeptIssues(ctx, tx, from)
	if err != nil || len(issues) == 0 {
		return err
	}
	trees, err := record.KeptOwedTo(ctx, tx, e.store, issues)
	if err != nil || len(trees) == 0 {
		return err
	}
	return e.CatchUpTheTreesOwed(ctx, tx, trees, now)
}

// CatchUpTheTreesOwed writes a fresh catch-up to the architect of each of trees that has one to
// hear it now (ArchitectHears), naming everything that tree is owed and nothing claims, for the
// launch its architect claim stands at (Store.ArchitectLaunchesOf), so a failed forward of an older
// catch-up is not queued again behind it. A tree with no architect to hear it — no record, no
// gate root, out of Legion's work, or waiting in `todo` for its slot — is written
// nothing, and what it is owed waits KEPT for its next start or ready to name, since a catch-up
// queued for nobody would only be dropped by the ready that follows. No catch-up of a hand-over
// is paced: it answers a person who is waiting, and it reaches an architect the daemon did not
// wake, so it is due at once: it is written at now and no hold of the wake pacing takes it
// (queueCatchUpOn's hold is nil). Nor does one carry the
// sentence of what a relaunch ended, which only a launch's ready knows: the prompt the claim's
// own machine sends carries that sentence whatever becomes of a catch-up. Each catch-up tells the
// owner its owed acceptance after it by the ready's one rule (tellOwedAfterCatchUp), so a
// hand-over to a session the owner-step did not reach queues one owner-step with the whole task,
// and none while an owner-step of the run is queued.
func (e *Engine) CatchUpTheTreesOwed(ctx context.Context, tx pgx.Tx, trees []string, now time.Time) error {
	launches, err := e.store.ArchitectLaunchesOf(ctx, tx, trees)
	if err != nil {
		return err
	}
	var roots []record.Issue
	for _, key := range trees {
		root, err := e.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if root != nil && record.InLegionsWork(*root) {
			roots = append(roots, *root)
		}
	}
	// One read of the chains of each project, every root of it named, answers every question of
	// each root and of its tree: a catch-up writes outbox and kept rows, which no answer of the
	// chains reads.
	read := map[string]*record.Chains{}
	for _, root := range roots {
		chains := read[root.Project]
		if chains == nil {
			var keys []string
			for _, named := range roots {
				if named.Project == root.Project {
					keys = append(keys, named.Key)
				}
			}
			if chains, err = record.ReadChains(ctx, tx, e.store, root.Project, keys); err != nil {
				return err
			}
			read[root.Project] = chains
		}
		hears, err := architectHearsOn(ctx, tx, e.store, chains, root, e.cfg.Steps)
		if err != nil {
			return err
		}
		if !hears {
			continue
		}
		if err := queueCatchUpOn(ctx, tx, e.store, e.cfg.Steps, chains, root, launches[root.Key], "", now, nil); err != nil {
			return err
		}
		if err := e.tellOwedAfterCatchUp(ctx, tx, root, launches[root.Key], toldByTreeCatchUp); err != nil {
			return err
		}
	}
	return nil
}

// ArchitectHears says whether root has an architect to hear a person's decision now: it holds its
// own design gate on the Dispatch chain (record.Chains.HoldsOwnGate), it is in Legion's work
// (record.InLegionsWork), and it does not wait in `todo` for an admission slot (record.WaitsForSlot,
// read with steps, the design-gate steps the deployment gates). It is the one reading of that
// question the daemon has, so the hand-over of what a row named (HandOverKept) and the hold of a
// root architect's task that names decisions (supervise's Deps.RootHears, the daemon's rootHears)
// never drift: a root that hears is told at once, and one that does not keeps what it is owed
// until it runs again. Each question is of root alone, so one read of root's own chain answers
// both (record.ReadChainsOf), and a root out of Legion's work, which hears nothing, reads none.
func ArchitectHears(ctx context.Context, tx pgx.Tx, store record.Store, root record.Issue, steps []record.DesignStep) (bool, error) {
	if !record.InLegionsWork(root) {
		return false, nil
	}
	chains, err := record.ReadChainsOf(ctx, tx, store, root.Project, []string{root.Key})
	if err != nil {
		return false, err
	}
	return architectHearsOn(ctx, tx, store, chains, root, steps)
}

// architectHearsOn is ArchitectHears over chains a caller has already read with root's chain in
// them, for a root in Legion's work (CatchUpTheTreesOwed).
func architectHearsOn(ctx context.Context, tx pgx.Tx, store record.Store, chains *record.Chains, root record.Issue, steps []record.DesignStep) (bool, error) {
	if !ArchitectHearsSlotted(root, chains.HoldsOwnGate(root.Key)) {
		return false, nil
	}
	waits, err := record.WaitsForSlotOn(ctx, tx, store, chains, root, steps)
	return !waits, err
}

// ArchitectHearsSlotted is ArchitectHears for a root the caller already knows waits for no
// admission slot, given whether it holds its own design gate on the chain the caller read
// (holdsGate), which reads nothing: record.WaitsForSlot answers false for such a root, so what is
// left is the rest of that one reading. Admission asks it of the roots its selection holds
// (admit's readSlotHolders, through architectServed), over its pass's own chains: each holds a
// slot, stands in accepting, retro or merging in a tree that runs, or was released for a wait in
// a tree that runs, and no queued root is one of those.
func ArchitectHearsSlotted(root record.Issue, holdsGate bool) bool {
	return holdsGate && record.InLegionsWork(root)
}

// GatedSteps is the design-gate steps the deployment gates, in the order it names them, which
// admission reads for its line facts (record.ReadLineFacts) and a new run reads to decide the
// approval it keeps (Engine.keepStaleApproval).
func (e *Engine) GatedSteps() []record.DesignStep { return e.cfg.Steps }

// stepRef is the Dispatch reference of the document a design-gate step reviews on issue key: the
// issue's spec for the spec step, which is the reference every design decision carried before a
// deployment could gate more than one step, and the slug Dispatch files the document under for
// the other two. A person's decision is kept and relayed under it (record.ParkedDecision.Ref,
// the outbox's parkDecision), and the newest decision per reference is the one kept, so two
// steps of one root must answer to two references or each person's decision would replace the
// other's.
func stepRef(key string, step record.DesignStep) string {
	switch step {
	case record.DesignStepDecisions:
		return dispatch.DocumentRef(key, false, dispatch.DecisionsSlug)
	case record.DesignStepCriteria:
		return dispatch.DocumentRef(key, false, dispatch.VerificationSlug)
	}
	return dispatch.DocumentRef(key, true, "")
}

// refStep is the design-gate step whose document ref names on issue key, the one stepRef gives
// it, and false for a reference that names no step's document (an ask's or a comment's). It is
// how a sender that holds only a decision's reference (record.ParkedDecision.Ref,
// record.Notice.Ref) finds the step SupersedingApproval asks of (RefSuperseded).
func refStep(key, ref string) (record.DesignStep, bool) {
	for _, step := range record.DesignSteps {
		if stepRef(key, step) == ref {
			return step, true
		}
	}
	return "", false
}

// ChangesSuperseded says whether notice, a design-changes-requested notice on issue, is no longer
// the changes request the gate of its document records as told, issue's gates being gates: the
// gate records another (record.DesignGate.ToldChangesVersion and ToldChangesReason). The gate
// records every changes request it applies as told (applyArtifact), and tells one a newer review
// already replaced without recording it, as the person's words, when no approval followed it; so a
// notice the gate's record does not match is of a request the person has since replaced. The
// outbox's parkDecision relays no such notice to the controller: kept, it would take the place of
// the newer decision kept under the same document's ref, and of the claim a start holds on it. A
// gate that records no request, or no gate of the notice's document, says nothing against it.
// It does not decide whether the request is still the person's word, which SupersedingApproval
// decides and parkDecision asks first (NoticeSuperseded): a request a newer one replaced
// still is, and the workflow tells it. It decides only which request holds the document's place
// among what is kept and relayed.
func ChangesSuperseded(gates map[record.DesignStep]record.DesignGate, issue string, notice record.Notice) bool {
	for step, gate := range gates {
		if stepRef(issue, step) == notice.Ref {
			return gate.ToldChangesVersion != nil && (*gate.ToldChangesVersion != notice.Version || gate.ToldChangesReason != notice.Reason)
		}
	}
	return false
}

// itemRef is the Dispatch reference of an ask or comment of an issue.
func itemRef(key, kind, id string) string { return "dispatch://" + key + "/" + kind + "/" + id }
