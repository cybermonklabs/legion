package workflow

import (
	"context"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The work hold (`gates.hold: work`) as the workflow writes it. Under that hold a tree's closed
// standing design gate holds its running work as well as the first phase of each issue that has
// not started and every row of a merger not at work (MergerAtWork): at the close every phase
// worker of the tree but a merger at work is told to end its turn, each but a merger is stopped
// with its session kept, and at the opening each claim the hold stopped is started again with one
// task. No value of the hold stops a merger: a live merger at work is told "Your phase goes on.",
// as under `start`, and goes on, and a live merger that is not at work is told the close of the
// other phase workers, with no stop. The workflow writes the rows; the outbox runs them
// (internal/daemon's outbox, its suspend and start ops and its role message), and supervise holds
// the claim (supervise.SuspendedByHold, Machine.EndHold).
//
// The hold is the deployment's word (Config.Hold) over the one predicate the close message reads
// under `start` too (record.TreeGate.StandingTold, the told standing), which the hold asks under
// `work` alone (holdIsWork), while the fences read the record's standing (record.TreeGate.Standing,
// through GateHoldsWork). The record keeps the hold of each tree (record.WorkHold): the close
// writes it, and the boot reads it to tell a tree whose close was never applied from one whose
// drain is under way (workHoldBooted). The opening deletes the hold that stands and keeps it, with
// what ended it, as the record of the tree's last opening (record.Store.OpenWorkHold). Every start
// of a claim the hold stopped builds its task from that record (heldClaimOpening), so a claim the
// opening did not start gets the task the opening gave, and the outbox builds the task's
// sentences again from the record when the start runs (HeldClaimOpening), so a start queued at
// one opening gives the words of the latest.

// HoldStopGrace is how long after the work hold's close message reached a claim a turn still
// running is cut: long enough for a worker to end its turn at its next step. The outbox names
// each stop's deadline that far after the message reached the claim (internal/daemon's
// postHoldStop), the close names the deadline of the stop of a start under way that far after the
// close (workHoldClose), and the close message names it to the worker (workHoldSentence).
const HoldStopGrace = 2 * time.Minute

// The sentences of the hold's texts beside today's gate messages (gateClosedHead,
// gateOpenedMessage). Every one is a reader's words and part of the contract.
var (
	// workHoldSentence follows today's first sentence of the close under `work`, and every opening
	// task repeats it. The time it names is HoldStopGrace. No phase starts, merging included: every
	// row of a merger not at work waits, under either value (MergerAtWork, internal/daemon's
	// mergerWaitsForTheDesignGate), and the hold stops no merger (claim.HeldByWorkHold), at work
	// or not.
	workHoldSentence = fmt.Sprintf("The deployment holds the tree's work until every gated step stands open again: no phase "+
		"starts, and the daemon stops each phase worker but a merger, with its session kept, when its turn ends "+
		"or %d minutes after this message.", int(HoldStopGrace/time.Minute))
)

const (
	// workerCloseEnd ends the close message to a phase worker, and architectCloseEnd the one to an
	// architect, whom the hold does not stop: its own work goes on, and what it reports (a
	// sign-off, a move back) is recorded while the start that report makes waits for the opening.
	// phaseGoesOn ends the close message to a merger at work (MergerAtWork), under `start` and
	// under `work`: no value of the hold stops it. mergerWaits ends the close message under `start`
	// to every other phase worker, a merger that is not at work among them, and to the root's
	// architect: the start of a merger that has not started waits for the opening, under either
	// value (gateClosedSentence). Under `work` a merger that is not at work is told the close of the
	// other phase workers, which ends workerCloseEnd, and is stopped by nothing: every row of it
	// waits at the outbox's own fence (workHoldClose).
	workerCloseEnd    = "End your turn now."
	architectCloseEnd = "Your own work goes on, and a step that you report starts nothing until every gated step stands open again."
	phaseGoesOn       = "Your phase goes on."
	mergerWaits       = "Your phase goes on; a merger that has not started waits until every gated step stands open again."
	// holdStoppedSentence and checkTurnSentence frame today's open message in the opening task.
	holdStoppedSentence = "The work hold stopped your turn."
	checkTurnSentence   = "Check what your turn already did: a tool call may not have finished."
)

// gateClosedHead is today's first sentence of the close message: the tree whose gate closed, and
// the version, the step and the document that closed it. The step and its own document, never
// "spec version": under more than one gated step the version is that step's document's, and a
// message naming the spec would send a reader to the wrong one. The close message under `start`
// is this sentence and the ending of its recipient (gateClosedSentence).
func gateClosedHead(tree string, step record.DesignStep, document string, version int) string {
	return fmt.Sprintf("The design gate of %s closed: version %d of its %s document (%s) is with its reviewer, "+
		"so the design you are working to may change.", tree, version, step, document)
}

// workCloseMessage is the close message under `work`: today's first sentence, the hold's, and the
// ending of the recipient, an architect or a phase worker.
func workCloseMessage(hold record.WorkHold, architect bool) string {
	end := workerCloseEnd
	if architect {
		end = architectCloseEnd
	}
	return gateClosedHead(hold.Tree, hold.Step, hold.ArtifactID, hold.Version) + " " + workHoldSentence + " " + end
}

// bootOpenedSentence is what the boot's end of a tree's hold says in place of today's open
// message: the tree's gate still stands where it stood, and the deployment moved to `start` or
// turned the gate off. That is true at that end alone, so no other path says it.
func bootOpenedSentence(tree string) string {
	return "The deployment no longer holds the work of " + tree + "'s tree."
}

// unrecordedOpeningSentence is what a start of a claim the hold stopped says in place of what
// ended the hold where the daemon keeps no record of the hold it can use: a new tree run deleted
// it, the boot dropped an older tree run's record, the opening found no row to keep, or the record
// is of an older tree run, which no start uses (openStoppedClaims). The start cannot name the
// version that closed the gate, and says so.
func unrecordedOpeningSentence(tree string) string {
	return "The work hold of " + tree + "'s tree has ended, and the daemon keeps no record of the version that closed its gate."
}

// openingSentences is the opening sentences around ended, what ended the hold: the close message's
// two sentences, which name the version that closed the gate, that the hold stopped the turn,
// ended, and the check of what the turn already did, since a cut turn can leave a tool call
// unfinished. With no closing record, the hold's own sentence alone stands in front.
func openingSentences(closing *record.WorkHold, ended string) string {
	opening := workHoldSentence
	if closing != nil {
		opening = gateClosedHead(closing.Tree, closing.Step, closing.ArtifactID, closing.Version) + " " + opening
	}
	return opening + " " + holdStoppedSentence + " " + ended + " " + checkTurnSentence
}

// heldClaimOpening is what the one task of every start of a claim the hold stopped starts with:
// the opening's own start (endWorkHold), each start of a claim the opening did not start
// (openStoppedClaims), and each start the outbox runs against a claim the hold holds
// (HeldClaimOpening). opened is the record of the tree's last opening (record.WorkHold, not
// Standing), nil where the daemon keeps none. With the record, it is the opening's sentences
// around what ended the hold (WorkHold.Opening): today's open message, or the boot's sentence, so
// each start gives the words the opening gave. With none, it is the hold's own sentence and
// unrecordedOpeningSentence of tree.
func heldClaimOpening(opened *record.WorkHold, tree string) string {
	if opened == nil {
		return openingSentences(nil, unrecordedOpeningSentence(tree))
	}
	return openingSentences(opened, opened.Opening)
}

// HeldClaimOpening is the opening sentences of a start of a claim the hold stopped in root's tree,
// built when the start runs (internal/daemon's startOfAHeldClaim) from hold, the tree's record of
// its hold as it stands then (record.Store.TreeWorkHold), nil for none. It is heldClaimOpening of
// that record (lastOpening), so a start queued at one opening that runs after a later close and
// opening gives the words of the later opening: the version that closed the gate last, and what
// ended the hold last. standing reports a hold that stands in the record: the gate closed again,
// no start of a claim the hold stopped goes on, and opening is "".
func HeldClaimOpening(hold *record.WorkHold, root record.Issue) (opening string, standing bool) {
	hold = lastOpening(hold, root)
	if hold != nil && hold.Standing() {
		return "", true
	}
	return heldClaimOpening(hold, root.Tree), false
}

// OpeningTellsTheGate is whether the opening's sentences a start of a claim the hold stopped in
// root's tree gives now (HeldClaimOpening) carry today's open message, from hold, the tree's record
// of its hold as it stands then: a record of root's tree run (lastOpening) whose hold no longer
// stands, and whose opening tells the gate's opening (tellsOpening). Such a start is that holder's
// one delivery of the opening (internal/daemon's settleHeldOpening, openHeldClaims).
func OpeningTellsTheGate(hold *record.WorkHold, root record.Issue) bool {
	hold = lastOpening(hold, root)
	return hold != nil && !hold.Standing() && tellsOpening(hold, root)
}

// lastOpening is hold, the record of root's tree's hold, where a start of a claim the hold stopped
// may use it, and nil where the record is of an older tree run: the hold of a run
// that ended, which no start uses (openStoppedClaims, HeldClaimOpening).
func lastOpening(hold *record.WorkHold, root record.Issue) *record.WorkHold {
	if hold != nil && hold.RootGeneration != root.TreeRun() {
		return nil
	}
	return hold
}

// workHoldStands is whether the work hold of root's tree stands in the record (record.WorkHold):
// a hold of root's tree run that no opening has ended. The close writes it in the transaction
// that closes the gate under `work`, and the opening ends it in the transaction that opens the
// gate, so a reader of the record in a fact's transaction reads the hold as that fact moves it;
// under `start` no close writes one. root is the tree root as the caller read it in tx
// (TreeCatchUp), nil where the record does not hold it, and such a tree has no hold.
func workHoldStands(ctx context.Context, tx pgx.Tx, store record.Store, root *record.Issue) (bool, error) {
	if root == nil {
		return false, nil
	}
	hold, err := store.TreeWorkHold(ctx, tx, root.Tree)
	if err != nil {
		return false, err
	}
	hold = lastOpening(hold, *root)
	return hold != nil && hold.Standing(), nil
}

// TellsOwnersAcceptance reports whether the notice asks the architect to take up an acceptance
// the issue still stands in. This includes the phase-finished notice of the step before it,
// the owner's task (owner-step), and the awaiting-children notice of a return to accepting.
// The return's notice names awaiting_children as the phase it left; the notice of a move into
// that wait does not ask for acceptance.
//
// In this release accepting is always the owner's place: the step `acceptance:owner` of a plan and
// the accepting of today's line that an issue with no plan rows walks (plan.Supported takes
// acceptance with the key owner alone). Under `work`, while the tree's standing gate is closed, the
// outbox holds such a notice before it wakes the owner, and lets every later notice of the owner
// pass it (deliverNotice, earlierNoticeFor). A waiting notice also counts as a telling of the
// acceptance at the opening (tellAcceptancesAtTheOpening).
func TellsOwnersAcceptance(issue record.Issue, notice record.Notice) bool {
	if issue.Phase != phase.Accepting {
		return false
	}
	return notice.Kind == "phase-finished" || notice.Kind == record.OwnerStepNotice ||
		(notice.Kind == AwaitingChildrenNoticeKind && notice.Phase == phase.AwaitingChildren)
}

// holdReason is the reason a stop of the hold logs on the claim it stops.
func holdReason(hold record.WorkHold) string {
	return fmt.Sprintf("the work hold: version %d of the %s document (%s) of %s closed the design gate",
		hold.Version, hold.Step, hold.ArtifactID, hold.Tree)
}

// holdIsWork is whether the deployment's hold is `work` (Config.Hold).
func (e *Engine) holdIsWork() bool { return e.cfg.Hold == config.HoldWork }

// GateHoldsWork is the one rule of every reader that holds work of a tree on the gate as the
// record holds it under the work hold: the deployment's hold is `work` (config.HoldWork) and the
// tree's standing design gate stands closed on the record (record.TreeGate.Standing), which a
// version that owes Dispatch's digest closes too while the standing told stays open. It answers the
// closed row, whose version and document a wait names. Its readers are the outbox's start fence
// (internal/daemon's startWaitsForTheHold), the delivery of a notice, which holds every owner-step
// on it (readNoticeTree, heldForTheOwner), and the wakes of a released owner (holdsOwnersStep).
// A reader whose read of the gate serves this rule alone asks the hold first, so under `start` it
// reads no gate. Every reader that tells the tree's standing, or closes, opens or reconciles the
// hold by it, reads record.TreeGate.StandingTold instead (standingGateTold, workHoldBooted).
func GateHoldsWork(hold config.Hold, gate record.TreeGate) (record.DesignGate, bool) {
	if hold != config.HoldWork {
		return record.DesignGate{}, false
	}
	return gate.Standing()
}

// holdsOwnersStep reads in tx whether the work hold holds the owner-step of issue, a member in its
// owner's acceptance, and so every wake that would tell its released owner of that acceptance
// (GateHoldsWork over the gates of issue's tree root): the backstop's (ownerBackstopFired) and a
// CI settlement's (wakeOnSettlement). The outbox holds the owner-step itself by the same rule, so
// such an owner is woken for its acceptance by nothing while the gate is closed, and by that
// owner-step's delivery once it opens (internal/daemon's deliverNotice and wakeForDelivery). Under
// any other hold it reads nothing.
func (e *Engine) holdsOwnersStep(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	if !e.holdIsWork() {
		return false, nil
	}
	gates, err := e.store.GatesOf(ctx, tx, issue.Tree)
	if err != nil {
		return false, err
	}
	_, held := GateHoldsWork(e.cfg.Hold, record.TreeGate{Steps: e.cfg.Steps, Rows: gates})
	return held, nil
}

// treeClaim is one role of an in-workflow member of a tree as the hold reads it (treeClaims): the
// member, the role, the claim token and the role's queued rows and claim as the member's record
// stands (record.RunKey), whose Claim is nil for a role the daemon holds no claim of.
type treeClaim struct {
	issue record.Issue
	role  claim.Role
	token claim.Token
	run   record.RoleRun
	retro *record.RunRetro
}

// state is the claim as the rules of supervise read it, the zero claim for none.
func (c treeClaim) state() supervise.Claim {
	if c.run.Claim == nil {
		return supervise.Claim{}
	}
	return supervise.Claim{State: c.run.Claim.State, SuspendedBy: c.run.Claim.SuspendedBy}
}

// live is whether the claim holds its role now: its process has not been let go
// (supervise.IsGone), which a claim launching or queued for its launch has not either.
func (c treeClaim) live() bool {
	return c.run.Claim != nil && !supervise.IsGone(c.run.Claim.State)
}

// treeClaims reads the claims of every member of root's tree that is in the workflow
// (record.InWorkflow), members by key: each role of claim.Roles, in that order, the architect
// first; then the role of each of the member's steps that take work (OpenStepsOf) whose role the
// hold holds (claim.HeldByWorkHold) and claim.Roles does not name, a role the deployment defines,
// in task id order, each once; and then each other claim the store holds of the member whose role
// is one the hold holds, in token order (record.Store.StoredClaims), with the role's queued rows
// and claim as the member's record stands (record.RunKey), in batches (RoleRuns). A role of
// claim.Roles or of an open step is read by its own token (claim.NewToken), the claim a start of
// the role creates and a stop of it acts on (internal/daemon's supervise reads the claim a row
// names, else the role's own token, record.SuperviseRequest.ClaimOf), whether or not the store
// holds that claim, since a start under way or a holder owed
// news can have none yet (workHoldClose, heldOpeningMessage): a role the deployment defines
// usually works an issue once per task, so most of its starts are first starts, whose claim the
// start creates only after its fence read the gate open. So the close, the opening and the boot
// read one list, and each start under way the close stops (startUnderWay) is one the opening
// starts again. A stored claim is read by the token and role the store holds it under, so the hold
// tells, stops and starts every worker claim of a member, not the roles of one list alone: every
// role the hold holds, which is every role but the architect's, the controller's and the merger's,
// idle claims of finished steps among them. A merger of claim.Roles is read too, and told the
// close, which stops nothing of it.
//
// Members outside the workflow are left out. In verifying, treeClaims reads the architect,
// stopped claims the opening may recover, and the current run's open retro's recorded agent.
// That agent can owe a retro while serving a look, so the outbox and the claim's stop read the
// serving task before publishing a close or stopping a turn (holdsWorkOf, WorkHoldStands).
// Other verifying claims keep their exception. A token that cannot be built is logged and left
// out, as tellGateMoved leaves such a holder untold.
func (e *Engine) treeClaims(ctx context.Context, tx pgx.Tx, root record.Issue) ([]treeClaim, error) {
	members, err := e.store.TreeIssues(ctx, tx, root.Tree)
	if err != nil {
		return nil, err
	}
	project, err := claim.ProjectToken(root.Project)
	if err != nil {
		return nil, err
	}
	members = slices.DeleteFunc(members, func(member record.Issue) bool { return !record.InWorkflow(member) })
	keys := make([]string, len(members))
	for i, member := range members {
		keys[i] = member.Key
	}
	stored, err := e.store.StoredClaims(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	open, err := e.store.OpenRetrosOfTree(ctx, tx, root.Tree)
	if err != nil {
		return nil, err
	}
	type retroKey struct {
		issue      string
		generation uint64
	}
	retros := make(map[retroKey]*record.RunRetro, len(open))
	for i := range open {
		retros[retroKey{open[i].Issue, open[i].Generation}] = &open[i]
	}
	var claims []treeClaim
	listed := make(map[claim.Token]bool, len(claim.Roles))
	// list lists role of member by its own token, once.
	list := func(member record.Issue, role claim.Role, retro *record.RunRetro) {
		token, err := claim.NewToken(project, member.Key, role)
		if err != nil {
			e.logOnCommit(ctx, "workflow: the work hold cannot name this role, so it neither tells nor stops it",
				"tree", root.Tree, "issue", member.Key, "role", role, "error", err)
			return
		}
		if !listed[token] {
			claims = append(claims, treeClaim{issue: member, role: role, token: token, retro: retro})
			listed[token] = true
		}
	}
	for _, member := range members {
		retro := retros[retroKey{member.Key, member.Generation}]
		clear(listed)
		if record.RunsAgain(member) {
			for _, role := range claim.Roles {
				list(member, role, retro)
			}
			for _, step := range member.Running {
				if member.TakesWork(step) && claim.HeldByWorkHold(step.Role) && !claim.IsBuiltin(step.Role) {
					list(member, step.Role, retro)
				}
			}
		} else {
			list(member, claim.RoleArchitect, retro)
		}
		for _, held := range stored[member.Key] {
			if claim.HeldByWorkHold(held.Role) && !listed[held.Token] {
				claims = append(claims, treeClaim{issue: member, role: held.Role, token: held.Token, retro: retro})
			}
		}
	}
	for batch := range slices.Chunk(claims, strandedRoleRunBatchSize) {
		keys := make([]record.RoleRunKey, len(batch))
		for i, c := range batch {
			keys[i] = record.RunKey(c.token, c.issue, c.role)
		}
		runs, err := e.store.RoleRuns(ctx, tx, keys)
		if err != nil {
			return nil, err
		}
		for i := range batch {
			batch[i].run = runs[batch[i].token]
		}
	}
	return slices.DeleteFunc(claims, func(c treeClaim) bool {
		return claim.HeldByWorkHold(c.role) && !record.RunsAgain(c.issue) && !c.retro.HeldBy(c.issue, c.token) && !c.state().WorkHeld()
	}), nil
}

// workHoldClose is the work hold's close of root's tree at version of step's document: the gate's
// move to closed under `work` (tellGateMoved), and the boot's close of a tree it finds held with
// no record (workHoldBooted). It writes the record and tells each role of the tree what the hold
// does to it:
//
//   - every live architect, the root's and each member's own, the close and "Your own work goes
//     on, and a step that you report starts nothing until every gated step stands open again.":
//     the hold stops no architect;
//   - every live merger at work (MergerAtWork, read in this transaction by mergerAtWorkIn) the
//     close message a merger at work is told under `start`, today's first sentence and "Your
//     phase goes on." (gateClosedSentence), with no stop: no value of the hold stops a merger, so
//     a merger in a turn goes on with it;
//   - every other live merger, such as one whose issue moved back out of merging, the close
//     message of the other phase workers, which ends "End your turn now.", with no stop either
//     (claim.HeldByWorkHold): every row of a merger not at work waits at the outbox's own fence
//     (internal/daemon's mergerWaitsForTheDesignGate). A merger whose claim the idle release
//     suspended, or that runs nothing, is told nothing and woken for nothing, as a released role
//     is told no other message (record.RoleMessage);
//   - every live phase worker that is not a merger, a claim of every role the hold holds
//     (claim.HeldByWorkHold, treeClaims), idle claims of a finished phase among them, the close
//     and "End your turn now.", carrying its stop (record.RoleMessage.Stop), which the outbox
//     posts once the message reached the claim, with the deadline HoldStopGrace on;
//   - a released worker that is not a merger nothing: a wake would bring its pod back only to stop
//     it, so its stop is written at once, with the deadline HoldStopGrace after this close and no
//     turn, and the hold takes its `released` source over with its session and its pending task
//     kept. A wake that passed the fence before this close may launch the claim after it: the
//     stop then holds the launch until its ready, and cuts a turn at the deadline where a restart
//     or a failed attempt of the stop lets the ready come first;
//   - a phase worker that is not a merger, neither live nor released, and whose run holds a start
//     under way (startUnderWay), nothing, and its stop is written at once, with the deadline
//     HoldStopGrace after this close and no turn: the start read the gate open before this close,
//     and it may create, resume or retry the claim after it. The stop's row is newer than the
//     start's, so it still acts on the claim that start launches (StopActs), and the outbox runs
//     it once the start's lease ends: it stops the launching claim at its ready, before the claim
//     takes any task (supervise's holdSuspendUntilReady). That hold lives in memory alone, so
//     where a restart or a failed attempt of the stop lets the ready come first, the stop's next
//     attempt stops a ready or idle claim at once and cuts a turn at the deadline. A stop that
//     finds a claim with no launch yet, queued or with a launch a restart left uncertain, waits on
//     its row's backoff for the launch (internal/daemon's holdStop). Any other stop that finds no
//     launch makes nothing: a claim that runs nothing is not stopped again, and an operator's,
//     the controller's or the daemon's suspension stands;
//   - and any other claim an operator, the controller or the daemon suspended, or a failed or
//     retired one, nothing: those suspensions stand above the hold's (supervise's suspensionRank),
//     and the controller starts no phase worker of the tree but the merger while the hold stands
//     (supervise.Machine.WorkHoldRefusal).
//
// In verifying, only the current-run open retro's agent can hold work; the outbox and supervisor
// decide by the task it serves, not its role or a look token. Other claims are not newly stopped.
// Recovery of claims already stopped follows workHoldStopAfterLeave. Members outside the workflow
// are not read.
//
// Each stop names the version that closed the gate (record.SuperviseRequest.HoldVersion), and is
// one log line naming the issue, the role and the version. The stop a message carries names the
// step too (record.HoldStop.Step). Each message is marked as a close message
// (record.RoleMessage.Close), so the outbox publishes none of them once the gate opened again, or
// once a newer close stands, nor a worker's once it serves no held work (closeOutrun).
func (e *Engine) workHoldClose(ctx context.Context, tx pgx.Tx, root record.Issue, step record.DesignStep, document string, version int) error {
	hold := record.WorkHold{Project: root.Project, Tree: root.Tree, RootGeneration: root.TreeRun(), Step: step,
		ArtifactID: document, Version: version, ClosedAt: e.now()}
	if err := e.store.PutWorkHold(ctx, tx, hold); err != nil {
		return err
	}
	claims, err := e.treeClaims(ctx, tx, root)
	if err != nil {
		return err
	}
	reason, workerClose, architectClose := holdReason(hold), workCloseMessage(hold, false), workCloseMessage(hold, true)
	mergerClose := gateClosedSentence(hold.Tree, hold.Step, hold.ArtifactID, hold.Version, true)
	project, err := claim.ProjectToken(root.Project)
	if err != nil {
		return err
	}
	stopOf := func(c treeClaim) (record.HoldStop, error) {
		named, err := record.SuperviseClaimNamed(project, c.issue.Key, c.role, c.token)
		return record.HoldStop{Tree: c.issue.Tree, Role: c.role, Claim: named, Generation: c.issue.Generation,
			Step: hold.Step, Reason: reason, HoldVersion: hold.Version}, err
	}
	deadline := hold.ClosedAt.Add(HoldStopGrace)
	told, stopped := 0, 0
	for _, c := range claims {
		var how string
		switch {
		case !claim.HeldByWorkHold(c.role):
			if !c.live() {
				continue
			}
			body := architectClose
			if c.role == claim.RoleMerger {
				atWork, err := e.mergerAtWorkIn(ctx, tx, c.issue, c.token)
				if err != nil {
					return err
				}
				body = workerClose
				if atWork {
					body = mergerClose
				}
			}
			if err := e.enqueue(ctx, tx, c.issue.Key, record.RoleMessage{Role: string(c.token), Body: body, Close: true}); err != nil {
				return err
			}
			told++
			continue
		case !record.RunsAgain(c.issue) && !c.retro.HeldBy(c.issue, c.token):
			continue
		case c.live():
			how = "told to end its turn"
			stop, err := stopOf(c)
			if err != nil {
				return err
			}
			if err := e.enqueue(ctx, tx, c.issue.Key, record.RoleMessage{Role: string(c.token), Body: workerClose, Close: true, Stop: &stop}); err != nil {
				return err
			}
			told++
		case c.state().Released() || startUnderWay(c.run, root):
			how = "held at the ready of a start under way"
			if c.state().Released() {
				how = "held over its release at once"
			}
			stop, err := stopOf(c)
			if err != nil {
				return err
			}
			if err := e.enqueue(ctx, tx, c.issue.Key, stop.Suspend(deadline, time.Time{})); err != nil {
				return err
			}
		default:
			continue
		}
		stopped++
		e.logOnCommit(ctx, "workflow: the work hold stops a phase worker of the tree", "issue", c.issue.Key, "role", c.role,
			"version", version, "tree", root.Tree, "step", step, "how", how)
	}
	e.logOnCommit(ctx, "workflow: the work hold holds the tree's work", "tree", root.Tree, "step", step, "document", document,
		"version", version, "told", told, "stopped", stopped)
	return nil
}

// workHoldOpen is the work hold's end at the gate's move to open under `work`: a person's approval
// of version approved of step's document, which Dispatch can report current for a later version,
// current (dispatch://INFRA-6065 R3), Dispatch's carried approval after an exact undo, or a basis
// that opened the last closed step on an ancestor's approval. Each live architect and phase worker
// of the tree is told today's open message (gateOpenedMessage, which names each step of onBasis
// with the ancestor's approval it stands on and never as a person's approval of the root's
// document), a worker whose stop the outbox has not made among them, since that stop is not made
// now, as openingDelivery decides for a holder; then the hold ends (tellAndEndWorkHold).
func (e *Engine) workHoldOpen(ctx context.Context, tx pgx.Tx, root record.Issue, step record.DesignStep, document string, approved, current int,
	onBasis []record.DesignGate) error {
	fallback := record.WorkHold{Project: root.Project, Tree: root.Tree, Step: step, ArtifactID: document, Version: current}
	return e.tellAndEndWorkHold(ctx, tx, root, gateOpenedMessage(root.Tree, step, document, approved, current, onBasis), &gateOpening{step: step, version: approved},
		fallback, "workflow: the design gate opened and the work hold ends", "tree", root.Tree, "step", step, "document", document,
		"approved", approved, "version", current)
}

// gateOpening is the approval that opened a tree's standing gate under `work`: the step of the
// document approved and the version approved, which the opening decides each holder's opening by
// (openingDelivery), as tellGateMoved decides it under `start`.
type gateOpening struct {
	step    record.DesignStep
	version int
}

// tellAndEndWorkHold tells every live architect and phase worker of root's tree ended, what ended
// its work hold, logs line with args and the number told, and ends the hold (endWorkHold): the
// opening's end of it (workHoldOpen) and the boot's end of a hold the deployment no longer holds
// (workHoldBooted). fallback is the hold the end names where the tree holds no work_holds row.
//
// At the gate's opening (opened, nil at the boot's end, which opens no gate) each holder is told
// the opening once, as under `start` (heldOpening): a holder the hold did not stop by
// openingDelivery, live or not, a claim the hold stopped by the task that starts it, and a child's
// architect that holds a member owed news by that news (settleChildArchitectOpenings). Each
// architect whose member stands in its owner's acceptance is told that the acceptance is its own
// (tellAcceptancesAtTheOpening), which nothing told it while the hold stood.
//
// It takes the tree's work_holds row for update before it reads the tree's claims
// (record.Store.LockWorkHold), and the transaction deletes the row, keeps it as the record of the
// tree's last opening (record.Store.OpenWorkHold) and commits with that lock held. A claim's
// decision that may make the hold's stop reads the same row for share in a transaction of its own
// (supervise.Store.WorkHoldStands, supervise's readHoldForStop). So a decision that asks for the row
// while this holds it waits for the commit and then reads no row, and makes no stop, and this
// waits for no decision's runtime call. A stop can still be written after this read of the claims:
// the stop of a decision that read the row before this took it, and a stop held for a turn, a
// compaction or a ready whose decision's read failed. Once a stop is written, the claim's machine
// reads the row again (supervise's holdReadAfterStop), and that read waits for this commit. Where
// it finds the row gone, the daemon applies intake.WorkHoldOpened, which starts the claim with the
// task this opening gave (workHoldOpened).
func (e *Engine) tellAndEndWorkHold(ctx context.Context, tx pgx.Tx, root record.Issue, ended string, opened *gateOpening,
	fallback record.WorkHold, line string, args ...any) error {
	locked, err := e.store.LockWorkHold(ctx, tx, root.Tree)
	if err != nil {
		return err
	}
	closing := fallback
	if locked != nil {
		closing = *locked
	}
	claims, err := e.treeClaims(ctx, tx, root)
	if err != nil {
		return err
	}
	var opening *heldOpening
	if opened != nil {
		if opening, err = e.readHeldOpening(ctx, tx, root, ended, *opened); err != nil {
			return err
		}
	}
	told := 0
	for _, c := range claims {
		body := ended
		if opening != nil {
			if body, err = e.heldOpeningMessage(ctx, tx, opening, c, root); err != nil {
				return err
			}
		}
		if body == "" || !c.live() {
			continue
		}
		if err := e.enqueue(ctx, tx, c.issue.Key, record.RoleMessage{Role: string(c.token), Body: body}); err != nil {
			return err
		}
		told++
	}
	e.logOnCommit(ctx, line, append(args, "told", told)...)
	if opening != nil && opening.byNews > 0 {
		e.logOnCommit(ctx, "workflow: the opening is owed to each holder owed news, and the task carrying their news tells it",
			"tree", root.Tree, "step", string(opened.step), "version", opened.version, "holders", opening.byNews)
	}
	if err := e.tellAcceptancesAtTheOpening(ctx, tx, root); err != nil {
		return err
	}
	return e.endWorkHold(ctx, tx, root, claims, ended, closing, locked != nil)
}

// tellAcceptancesAtTheOpening tells the architect of each in-workflow member in accepting
// what the hold kept out of its notices and catch-ups. It queues the phase-finished notice
// unless a notice that tells acceptance is already waiting (TellsOwnersAcceptance).
// Independently, it queues the owner's task (tellOwner) for each open run that has no owner-step
// waiting (owedOwnersStep). This also tells owners whose ready resumed a session that had received
// an owner-step before the close and therefore queued no new one (tellOwedAfterCatchUp), so it is
// no telling again of a step no turn heard (tellOwedStep) and logs a line of its own.
func (e *Engine) tellAcceptancesAtTheOpening(ctx context.Context, tx pgx.Tx, root record.Issue) error {
	members, err := e.store.TreeIssues(ctx, tx, root.Tree)
	if err != nil {
		return err
	}
	byKey := record.TreeByKey(members)
	accepting := slices.DeleteFunc(members, func(member record.Issue) bool {
		return member.Phase != phase.Accepting || !record.InWorkflow(member)
	})
	if len(accepting) == 0 {
		return nil
	}
	waiting, err := e.store.EarlierNotices(ctx, tx, root.Tree, math.MaxInt64)
	if err != nil {
		return err
	}
	told := map[string]bool{}
	for _, row := range waiting {
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			continue
		}
		if notice, ok := payload.(record.Notice); ok && TellsOwnersAcceptance(byKey[row.Issue], notice) {
			told[row.Issue] = true
		}
	}
	for _, member := range accepting {
		if !told[member.Key] {
			notice, err := e.ownersAcceptanceNotice(ctx, tx, member)
			if err != nil {
				return err
			}
			if err := e.notice(ctx, tx, member.Key, notice); err != nil {
				return err
			}
			e.logOnCommit(ctx, "workflow: the work hold's end tells the architect of a member in its owner's acceptance that the acceptance is its own",
				"issue", member.Key, "tree", root.Tree, "role", notice.Role)
		}
		owed, ok, err := e.owedOwnersStep(ctx, tx, member)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if err := e.tellOwner(ctx, tx, member, owed.step, owed.run.Starts, owed.task); err != nil {
			return err
		}
		e.logOnCommit(ctx, "workflow: the work hold's end tells the owner of an acceptance its owner-step", "issue", member.Key,
			"tree", root.Tree, "task", owed.step.place.Task, "kind", owed.step.place.Kind, "place", owed.step.place.Place,
			"starts", owed.run.Starts)
	}
	return nil
}

// ownersAcceptanceNotice is the phase-finished notice that moved issue, standing in its owner's
// acceptance, there: the notice of the step before the acceptance on the walk of the task that
// stands where issue stands (standingScope, as owedOwnersStep reads it; acceptedRoleOn, the
// review on today's line), at the phase that step's role runs as (record.BuiltinDeployment, the
// roles a step of this release runs as), with the handoff that step's phases row keeps, as the
// move wrote it (noticeFor).
func (e *Engine) ownersAcceptanceNotice(ctx context.Context, tx pgx.Tx, issue record.Issue) (record.Notice, error) {
	s, err := e.standingScope(ctx, tx, issue)
	if err != nil {
		return record.Notice{}, err
	}
	role, err := acceptedRoleOn(s.issue, s.walk)
	if err != nil {
		return record.Notice{}, err
	}
	row, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, role)
	if err != nil {
		return record.Notice{}, err
	}
	return record.Notice{Kind: "phase-finished", Role: role, Phase: record.BuiltinDeployment.Roles[string(role)].Phase,
		Summary: row.Summary, Verdict: row.Verdict}, nil
}

// heldOpening is what the work hold's opening decides each claim's opening by: the opened
// sentence and the approval (gateOpening), what the tree owes of its approved design as the
// opening leaves the record (record.OwedNews) with its told rows, the issue of each child's
// architect whose news carries the opening (settleChildArchitectOpenings), and how many holders
// the news tells it (byNews).
type heldOpening struct {
	gateOpening
	opened string
	owed   record.TreeNews
	told   []record.DesignTold
	owners map[string]bool
	byNews int
}

// readHeldOpening reads heldOpening of root's tree in tx, after the write that opened the gate,
// and settles the opening of each member in accepting that a child's architect holds and that is
// owed news (settleChildArchitectOpenings).
func (e *Engine) readHeldOpening(ctx context.Context, tx pgx.Tx, root record.Issue, opened string, at gateOpening) (*heldOpening, error) {
	facts, err := record.TreeNewsFacts(ctx, e.store, tx, e.cfg.Steps, root.Tree)
	if err != nil {
		return nil, err
	}
	members, err := e.store.TreeIssues(ctx, tx, root.Tree)
	if err != nil {
		return nil, err
	}
	opening := &heldOpening{gateOpening: at, opened: opened, owed: record.OwedNews(facts), told: facts.Told, owners: map[string]bool{}}
	owners, err := e.settleChildArchitectOpenings(ctx, tx, root, members, opening.owed, opening.told, opened, at.step, at.version)
	if err != nil {
		return nil, err
	}
	for _, owner := range owners {
		opening.owners[owner] = true
	}
	opening.byNews = len(owners)
	return opening, nil
}

// heldOpeningMessage is the message the work hold's opening sends claim c of root's tree, "" for
// none, the caller sending nothing to a claim that is not live:
//
//   - a holder the hold did not stop, the root's architect or a worker of a step of its member that
//     takes work (HeldStep), is told as openingDelivery decides, as tellGateMoved decides for every
//     holder under `start`, on the record of the step's agent. Owed news, it is sent nothing and
//     its told row owes the opening, which the task carrying its news leads with, whether its
//     claim is live or not: a released claim, a claim that failed, retired or that an operator
//     suspended, and a role with no claim among them. A live holder owed no news is sent the
//     opened message, and its row is settled as told. A holder that is not live and owed no news
//     is sent nothing, and its row stays as the close left it;
//   - a child's architect whose news carries the opening is sent nothing
//     (settleChildArchitectOpenings);
//   - any other live claim, a child's architect or a worker of a phase its issue has left, is sent
//     the opened message, as it was sent the close.
//
// A holder the hold stopped is told the opening by the one task that starts it, which settles its
// row (openHeldClaims).
func (e *Engine) heldOpeningMessage(ctx context.Context, tx pgx.Tx, opening *heldOpening, c treeClaim, root record.Issue) (string, error) {
	audience := record.AudienceHolder
	step, holder := HeldStep(c.issue, c.role, c.token)
	if c.role == claim.RoleArchitect && c.issue.Key == root.Tree {
		audience, holder, step = record.AudienceArchitect, true, record.RunningStep{}
	}
	switch {
	case holder && !c.state().WorkHeld():
		way := openingDelivery(opening.owed, opening.told, c.issue.Key, audience, step.Agent, opening.opened, opening.step, opening.version)
		if !way.byNews && !c.live() {
			return "", nil
		}
		if err := e.store.SettleOpening(ctx, tx, c.issue.Key, audience, step.Agent, way.byNews); err != nil {
			return "", err
		}
		if way.byNews {
			opening.byNews++
			return "", nil
		}
		return way.message, nil
	case c.role == claim.RoleArchitect && opening.owners[c.issue.Key]:
		return "", nil
	}
	return opening.opened, nil
}

// HeldStep is the step of issue that the claim token of role works, as the workflow reads a
// step's worker: a step of role among issue's steps that take work (OpenStepsOf), the one whose
// agent names token's claim (claim.Token.Cut) where there is one, else the first in task id order
// that names no agent of its own (record.RunningStep.Agent empty: a step record.NameAgents left
// with no name, since another step of its role holds the role's name). ok is false for an
// architect, which works no step of its issue here (accepting is its own), for a role no such step
// names, where token's own agent stands on a held step (RunningStep.Held, task_held: it must not
// fall back to an unnamed step of another task), and where each open step of the role that token's
// agent does not work names an agent of its own: that step is its agent's, and so is the told
// record of that agent (record.Store.SettleOpening), which only the opening of that agent's claim
// settles, never a claim of another agent of the role. Such a claim, an idle one whose step
// finished among them, holds no phase at the opening. The opening tells and starts a holder by it
// (heldOpeningMessage, openHeldClaims), and a start that ends the hold of a claim settles the
// opening on the record of its step's agent by it (internal/daemon's settleHeldOpening), whatever
// role the plan gives the step, a role the deployment defines among them.
func HeldStep(issue record.Issue, role claim.Role, token claim.Token) (record.RunningStep, bool) {
	if role == claim.RoleArchitect {
		return record.RunningStep{}, false
	}
	_, agent, _ := token.Cut()
	var unnamed record.RunningStep
	var hasUnnamed bool
	for _, step := range issue.Running {
		if step.Role != role {
			continue
		}
		if step.Agent == agent {
			if !issue.TakesWork(step) {
				return record.RunningStep{}, false
			}
			return step, true
		}
		if step.Agent == "" && issue.TakesWork(step) && !hasUnnamed {
			unnamed, hasUnnamed = step, true
		}
	}
	return unnamed, hasUnnamed
}

// endWorkHold ends root's work hold at the engine's now: the tree's work_holds row goes, and the
// record keeps it, with ended, what ended the hold, as the record of the tree's last opening
// (record.Store.OpenWorkHold). Each claim the hold stopped is started (openHeldClaims) with the
// task built from that record (heldClaimOpening), which is the opening's sentences around ended.
// closing is the hold its caller read with the row locked (tellAndEndWorkHold), which names the
// version that closed the gate, or the caller's fallback where the row is gone already (stood is
// false). A fallback is no row, so the record keeps no opening of it. The start then builds the
// sentences of a hold no record keeps, which tell no opening of the gate (HeldClaimOpening), so
// the opening settles no holder row as told (openHeldClaims' told).
func (e *Engine) endWorkHold(ctx context.Context, tx pgx.Tx, root record.Issue, claims []treeClaim, ended string,
	closing record.WorkHold, stood bool) error {
	at := e.now()
	if err := e.store.OpenWorkHold(ctx, tx, root.Tree, at, ended); err != nil {
		return err
	}
	closing.OpenedAt, closing.Opening = at, ended
	return e.openHeldClaims(ctx, tx, root, claims, heldClaimOpening(&closing, root.Tree), closing.Version,
		stood && tellsOpening(&closing, root))
}

// tellsOpening is whether the opening's sentences built from opened, the record of root's tree's
// last opening (heldClaimOpening), tell the gate's opening: the record names what ended the hold,
// and that is today's open message, not the boot's sentence (bootOpenedSentence) of a gate that did
// not open. With no record, the sentences say only that the hold ended.
func tellsOpening(opened *record.WorkHold, root record.Issue) bool {
	return opened != nil && opened.Opening != "" && opened.Opening != bootOpenedSentence(root.Tree)
}

// openHeldClaims restores each claim the hold stopped with one task that starts with opening,
// never a second. An unread retro held on a live claim gets a taskless start instead: that
// sends its pending task without duplicating it (openHeldRetro). A stopped phase holder gets
// its phase's work built as the boot builds it (startSuspendedOwner):
// the work of the entry its phases row names where the claim stands behind that entry — a start
// written for the role while the gate was closed, a backward move's or an owed entry's, whose row
// this start is written in place of, so the role gets one task, the newest entry's
// (Store.EnqueueStart) — and the phase's resume task where it does not. A claim that holds no
// phase is told that the issue's other roles may ask it questions (record.NoPhaseOpeningStart);
// that start is no start of a phase worker, so no later start takes it out. A start of the phase
// holder that a later start of another role takes out, after a move of the phase, is written as
// such a start of the phase holder's role in its place (Store.EnqueueStart). The start carries
// opening apart (record.SuperviseRequest.Opening): where the claim kept a task of a run of its own,
// supervise puts those sentences in front of it instead. Where the claim kept an operator's task,
// the claim takes that task first, and this start's task follows it (Machine.EndHold). A claim
// with a queued start of the opening that stands over the start this would write
// (OpeningStartStands) is given no second: the queued start builds its words from the tree's
// record when it runs (internal/daemon's startOfAHeldClaim, HeldClaimOpening), so it gives this
// opening's words. A queued start that carries no phase work does not stand over the start of a
// claim that holds its phase now. Each start is one log line naming the issue, the role and
// version, the version that closed the gate, which is 0 where no record or stop names it.
//
// A verifying issue holds no phase (record.RunningOf). Its open retro's agent is recovered
// first, with its actual task and a durable restart that a shared-agent look cannot consume
// (openHeldRetro). Other stopped claims get the no-phase start, except the token of a look
// that holds (holdEndingLook): that look's start ends the hold with its own task, and a generic
// start beside it would give the claim a second task. See workHoldStopAfterLeave.
//
// Where opening tells the gate's opening (told, tellsOpening), the holder row of each such claim
// that holds its member's phase, the record of the agent of the step it works (HeldStep), is
// settled as told (record.Store.SettleOpening): the one task tells the opening, so the news its
// start carries leads with no second gate sentence, and no later task of news tells it again
// (openingDelivery's one delivery of the opening per holder). That holds for a claim the opening
// read live and whose stop was made after it too, whose row the opening left owing the opening
// (workHoldOpened).
func (e *Engine) openHeldClaims(ctx context.Context, tx pgx.Tx, root record.Issue, claims []treeClaim, opening string, version int, told bool) error {
	for _, c := range claims {
		if c.role == claim.RoleArchitect || !c.state().WorkHeld() && !unreadRetroTask(c.run) {
			continue
		}
		if retro, err := e.openHeldRetro(ctx, tx, c, version); err != nil || retro {
			if err != nil {
				return err
			}
			continue
		}
		if !c.state().WorkHeld() {
			continue
		}
		if !record.RunsAgain(c.issue) {
			_, token, err := e.holdEndingLook(ctx, tx, c.issue, nil)
			if err != nil {
				return err
			}
			if token == c.token {
				e.logOnCommit(ctx, "workflow: the work hold's opening leaves a claim it stopped to its production check's look, whose start ends that hold",
					"issue", c.issue.Key, "role", c.role, "version", version, "tree", root.Tree)
				continue
			}
		}
		step, holds := HeldStep(c.issue, c.role, c.token)
		if told && holds {
			if err := e.store.SettleOpening(ctx, tx, c.issue.Key, record.AudienceHolder, step.Agent, false); err != nil {
				return err
			}
		}
		if holds {
			finished, err := e.phaseFinished(ctx, tx, c.issue)
			if err != nil {
				return err
			}
			holds = !finished
		}
		var current phase.Phase
		if holds {
			current = step.Phase
		}
		if OpeningStartStands(c.run, root, current, 0) {
			continue
		}
		var err error
		switch {
		case holds:
			err = e.startHeldPhase(ctx, tx, c, step, opening)
		default:
			err = e.enqueue(ctx, tx, c.issue.Key, record.NoPhaseOpeningStart(c.issue.Tree, c.role, c.issue.Generation, opening))
		}
		if err != nil {
			return err
		}
		e.logOnCommit(ctx, "workflow: the work hold's opening starts a claim it stopped", "issue", c.issue.Key, "role", c.role,
			"version", version, "tree", root.Tree, "phase", holds)
	}
	return nil
}

// holdEndingLook reads issue's newest open production check and the token its look's start acts
// on. Where why is non-nil it receives the reason the current look does not hold
// (record.WhyLookDoesNotHold), empty for a look that holds. A nil why formats no reason.
// The look's claim is the worker of the check role's step, the claim lookStart names (stepWorker),
// else the check role's own token for an issue that records no steps (stepClaim). The check's own
// look and current look id must hold: an open check, its look open, with an id of its own. A check
// that is closed, a look that ended or a look with no id of its own returns no token: a queued
// start of such a look finishes at the outbox's look fence (checkLookHolds) without ending the
// hold.
func (e *Engine) holdEndingLook(ctx context.Context, tx pgx.Tx, issue record.Issue, why *string) (*record.ProductionCheck, claim.Token, error) {
	check, err := e.store.NewestOpenProductionCheck(ctx, tx, issue.Key)
	if err != nil {
		return nil, "", err
	}
	var look supervise.CheckLook
	var id string
	if check != nil {
		look, id = supervise.CheckLook{Look: check.Looks, OpenedAt: check.OpenedAt}, check.CurrentLookID()
	}
	if why != nil {
		*why = record.WhyLookDoesNotHold(&issue, check, look, id)
		if *why != "" {
			return check, "", nil
		}
	} else if !record.LookHolds(&issue, check, look, id) {
		return check, "", nil
	}
	token, err := e.stepWorker(ctx, tx, issue, check.Role, nil)
	if err != nil || token != "" {
		return check, token, err
	}
	token, err = stepClaim(issue, issue.Key, check.Role)
	return check, token, err
}

// startHeldPhase is the opening's start of c, a claim the hold stopped that holds its issue's
// phase on step (HeldStep): the work of the entry its phases row names where the claim stands
// behind it, and the phase's resume task where it does not, as ResumeTask composes it, each behind
// opening. Both are built on the scope of step's task, on the issue standing at the phase step runs
// as (scopeOfStepOn), as the boot's resume builds the start of a suspended owner of a step
// (suspendedPhaseOwners, startSuspendedOwner), so the start names step's plan task and its
// branch, as every start of that step does (startRequest, nameStartBranch). That scope is read
// once for both. A level claim receives an entry-zero resume: the opening must tell it about the
// stop and any owed design news even if it completed the entry before the stop.
func (e *Engine) startHeldPhase(ctx context.Context, tx pgx.Tx, c treeClaim, step record.RunningStep, opening string) error {
	stored, err := e.store.Plan(ctx, tx, c.issue.Key, c.issue.Generation)
	if err != nil {
		return err
	}
	s, err := scopeOfStepOn(c.issue, stored, step)
	if err != nil {
		return err
	}
	row, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, c.role)
	if err != nil {
		return err
	}
	if GivenEntry(c.run) < row.Entry {
		return e.sendOwedEntry(ctx, tx, s, c.role, row, nil, startMarks{opening: opening})
	}
	work, err := e.resumeTaskOn(ctx, tx, s, nil)
	if err != nil {
		return err
	}
	resume, err := e.withBaseMergeRun(ctx, tx, s.issue, work)
	if err != nil {
		return err
	}
	return e.started(ctx, tx, s, c.role, resume, 0, startMarks{resumeTask: true, opening: opening})
}

// workHoldBooted is the boot's reconcile of the work hold over the project's running trees
// (booted; owners is what the boot read, suspendedPhaseOwners). A lingering tree is left alone,
// since its linger suspended every claim of it, and so is a root still waiting for its tree to be
// opened. For each running tree:
//
//   - a hold that stands of an older tree run is dropped, with the record of the tree's last
//     opening: the hold of a run that ended holds no newer one. A record of an opening of an older
//     tree run with no hold that stands is not dropped here, and no start uses it
//     (openStoppedClaims);
//   - a tree that holds work (the hold is `work` and the tree's standing gate stands closed as the
//     tree was last told it, record.TreeGate.StandingTold, which the close and the opening are
//     told from, so a fill window closes no hold that no told opening would end) with no hold that
//     stands is closed now: the deployment moved from `start` to `work` while its gate stood
//     closed;
//   - a tree that holds work with its hold that stands starts nothing: its drain is under way,
//     and every stop stands as its row stored it;
//   - a tree that holds no work with its hold that stands has its hold ended: the deployment
//     moved to `start` or turned the gate off. Every live holder is told so, and each claim the
//     hold stopped starts with its task;
//   - and a tree that holds neither starts each claim the hold stopped that no start covers yet,
//     with no message (openStoppedClaims with 0): the task the tree's last opening gave, or the
//     task that says the daemon keeps no record of the hold where the record of that opening is
//     gone or is of an older tree run. The log line of each start names the version that record
//     names, else 0.
//
// It reads no gate of its own: the gate of each running tree is the one the boot's read holds
// (phaseOwners.gates), which nothing the boot writes before this moves, and under `start` no tree
// holds work whatever its gate. The trees whose claims a tree that holds neither may start are
// read once for the project (Store.WorkHeldTrees), so a tree with no claim the hold stopped reads
// nothing more.
func (e *Engine) workHoldBooted(ctx context.Context, tx pgx.Tx, owners phaseOwners) error {
	recorded, err := e.store.WorkHolds(ctx, tx, e.cfg.Project)
	if err != nil {
		return err
	}
	holds := make(map[string]record.WorkHold, len(recorded))
	for _, hold := range recorded {
		holds[hold.Tree] = hold
	}
	stopped, err := e.store.WorkHeldTrees(ctx, tx, e.cfg.Project)
	if err != nil {
		return err
	}
	for _, root := range owners.issues {
		if _, runs := owners.running[root.Key]; !runs {
			continue
		}
		hold, held := holds[root.Key]
		if held && hold.RootGeneration != root.TreeRun() {
			if err := e.store.DeleteWorkHold(ctx, tx, root.Key); err != nil {
				return err
			}
			e.logOnCommit(ctx, "workflow: the boot drops the work hold of an older tree run", "tree", root.Key,
				"held", hold.RootGeneration, "generation", root.TreeRun())
			held = false
		}
		closed, stands := owners.gates[root.Key].StandingTold()
		holdsWork := stands && e.holdIsWork()
		switch {
		case holdsWork && !held:
			e.logOnCommit(ctx, "workflow: the boot applies the work hold to a tree whose standing gate stands closed", "tree", root.Key,
				"step", closed.Step.OrSpec(), "version", closed.LatestVersion)
			if err := e.workHoldClose(ctx, tx, root, closed.Step.OrSpec(), closed.ArtifactID, closed.LatestVersion); err != nil {
				return err
			}
		case holdsWork:
		case held:
			if err := e.tellAndEndWorkHold(ctx, tx, root, bootOpenedSentence(root.Key), nil, hold,
				"workflow: the boot ends the work hold of a tree the deployment no longer holds", "tree", root.Key, "hold", e.cfg.Hold); err != nil {
				return err
			}
		default:
			if _, stops := stopped[root.Key]; !stops {
				continue
			}
			if err := e.openStoppedClaims(ctx, tx, root, 0, ""); err != nil {
				return err
			}
		}
	}
	return nil
}

// workHoldOpened is the work hold of a tree found ended under a claim it stopped
// (intake.WorkHoldOpened): the opening committed and may have started nothing of the claim
// (openHeldClaims starts only a claim stored stopped by the hold), and the claim stands stopped by
// the hold. A decision lets its lock on the tree's work hold row go as soon as it has read the
// row, so the opening can read the claim live and commit before the stop is written
// (tellAndEndWorkHold, supervise's readHoldForStop). A held stop made after a read that failed can
// follow the opening too. Once the stop is written, the claim's machine reads the row again, and
// where it finds the row gone, the daemon applies this fact at once (supervise's
// holdReadAfterStop, the daemon's workHoldEndedUnderStop). The daemon applies it at once too where
// the stop's outbox row asks again and its decision finds the row gone and the claim stopped
// (supervise's readHoldForStop). The claim is started now with the task the opening gave, as the
// boot starts a claim the hold stopped in a tree that holds no work (openStoppedClaims). The log
// line of its start names the version the record of the opening names, else the version the
// hold's stop named (intake.WorkHoldOpened.Version). A claim an opening start covers is not
// started again, so an opening that read the claim stopped and this fact never start it twice. A
// tree that lingers and a root the record does not hold are left alone, and so is a tree whose
// record shows a hold that stands again (openStoppedClaims), which reads that record in this
// transaction and no gate.
func (e *Engine) workHoldOpened(ctx context.Context, tx pgx.Tx, fact intake.WorkHoldOpened) (intake.Result, error) {
	return intake.Result{}, e.openStoppedClaimsIn(ctx, tx, fact.Tree, fact.Version, "")
}

// openStoppedClaimsIn is openStoppedClaims over the tree whose root is tree, read in tx, for the
// claims of member alone where member is not "": nothing for a root the record does not hold, or
// for a tree that lingers, whose linger suspended every claim of it.
func (e *Engine) openStoppedClaimsIn(ctx context.Context, tx pgx.Tx, tree string, version int, member string) error {
	root, err := e.store.Issue(ctx, tx, tree)
	if err != nil || root == nil || !claim.IsTreeRoot(root.Key, root.Tree) || root.Lingers() {
		return err
	}
	return e.openStoppedClaims(ctx, tx, *root, version, member)
}

// openStoppedClaims starts each claim of root's tree the hold stopped that no opening start
// covers yet (openHeldClaims), of member alone where member is not "", with no message, and with
// the task the tree's last opening gave: it reads the tree's record of its hold
// (record.Store.TreeWorkHold) in this transaction and builds the task from it (heldClaimOpening).
// Where no such claim stands it reads no record and does nothing. A record of an older tree run
// is the hold of a run that ended, so it is not used, and one line says so. A hold that stands
// there means the gate holds the tree's work, so it starts nothing and logs one line:
// the next opening starts the claim. Where the record keeps no hold of the tree it can use, the
// task says that the daemon keeps no record of the version that closed the gate. The log line of
// each start names the version the record names, else version: the version the hold's stop named
// (workHoldOpened, workHoldStopAfterLeave), or 0 from the boot (workHoldBooted, a tree that holds
// neither) and from a next change (StartNextChange).
//
// Its callers are each place where a claim can stand stopped by the hold after an opening that
// started nothing of it: the boot, for every member; a stop the opening read the claim before
// (workHoldOpened), for every member; a stop of a claim of a member waiting in verifying written
// after the opening read the claims, which supervise reports as a stop after the member's leave
// whatever the tree's record shows (workHoldStopAfterLeave), for that member; and a next change of
// a member, for that member (StartNextChange): a start of the opening queued at the generation the
// change leaves finishes at the outbox's generation fence without ending the hold
// (internal/daemon's supervise), and the change starts no role before that role's phase comes, so
// each start is written again at the new generation.
func (e *Engine) openStoppedClaims(ctx context.Context, tx pgx.Tx, root record.Issue, version int, member string) error {
	claims, err := e.treeClaims(ctx, tx, root)
	if err != nil {
		return err
	}
	claims = slices.DeleteFunc(claims, func(c treeClaim) bool {
		return (member != "" && c.issue.Key != member) || !c.state().WorkHeld()
	})
	if len(claims) == 0 {
		return nil
	}
	hold, err := e.store.TreeWorkHold(ctx, tx, root.Tree)
	if err != nil {
		return err
	}
	if hold != nil && lastOpening(hold, root) == nil {
		e.logOnCommit(ctx, "workflow: the record of the work hold is of an older tree run; the start of a claim it stopped names no version in its task",
			"tree", root.Tree, "held", hold.RootGeneration, "generation", root.TreeRun())
		hold = nil
	}
	if hold != nil && hold.Standing() {
		e.logOnCommit(ctx, "workflow: the work hold stands over the tree; a claim it stopped waits for the next opening", "tree", root.Tree,
			"step", hold.Step, "version", hold.Version)
		return nil
	}
	if hold != nil {
		version = hold.Version
	}
	return e.openHeldClaims(ctx, tx, root, claims, heldClaimOpening(hold, root.Tree), version, tellsOpening(hold, root))
}
