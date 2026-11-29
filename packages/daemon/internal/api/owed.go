package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// OwedRequest is the body of POST /legion/v1/claims/owed: the claim the asking session holds,
// that session, and the secret the claim's registration issued it — the three fields
// claims/activity carries, and no generation, since the question changes nothing.
type OwedRequest struct {
	ClaimToken claim.Token `json:"claimToken"`
	SessionID  string      `json:"sessionId"`
	Secret     string      `json:"secret"`
}

// OwedResponse is the body POST /legion/v1/claims/owed answers: whether the claim owes work now,
// and what that work is called, as a person reads it in a reminder — "the testing phase of
// LEGION-208", "the production check of LEGION-208", "the retro after the close of LEGION-208".
// Work is empty exactly when Owes is false, so a reminder renders the phrase it is given and never
// one of its own.
//
// Architect is the architect claim that owns the claim now (owedStandingOf): the issue's own
// architect while its claim holds its role, else the nearest one above it whose claim does, else
// the tree root's. It is named for a phase worker whose issue the workflow records, whether or not
// the claim owes, and left out for an architect, the controller, a failed claim and an issue the
// workflow does not record. The reminder's architect notice goes to it (`tellArchitect` in
// packages/pi-shared/src/phase-reminder.ts), and so does the stall watch's notice of a stuck call
// (packages/pi-legion/src/stall-evidence.ts), so both reach the architect the daemon's own notices
// of the issue reach, without a read of the daemon's whole state.
//
// Wait is the wait the claim's worker declared (POST /legion/v1/claims/wait) while it stands, with
// the four keys the declaration's answer named (WaitView). It is absent where no wait stands: none
// was declared, the wait ended, or the wait has no end and no longer stands — a fresh session, a
// phase that moved (workflow.WaitStands). Hold is the closed design gate that holds the claim
// (HoldView): only a merger in merging is held, while a step the deployment gates stands closed
// with a row of its own (workflow.HeldByDesignGate). It is absent once that gate opens, and on a
// tree with no registered gate row. Each is named as Architect is, whether or not the claim owes,
// so a reminder can tell a worker that waits, or a merger the gate holds, from a worker that
// stopped. A caller below the wait entry's number (entryNumber(waitContract)) is served the answer
// without either key (shapeAnswer's row of AnswerOwed).
type OwedResponse struct {
	Owes      bool        `json:"owes"`
	Work      string      `json:"work"`
	Architect claim.Token `json:"architect,omitempty"`
	Wait      *WaitView   `json:"wait,omitempty"`
	Hold      *HoldView   `json:"hold,omitempty"`
}

// claimOwed is a live role's session asking, at the end of its turn, what its claim owes now. It
// is what the end-of-turn reminder renders in both harnesses, so the session keeps no model of
// the issue's phase: a process restarted or replaced asks again and reads the same answer, which
// a reminder state held in the process cannot give (dispatch://INFRA-2746).
//
// It authenticates as claims/activity does — a blank field by its name with 400, a claim this
// daemon does not hold or a wrong secret with claim.InvalidSecret, a stale plugin with the
// stale-contract 409 — and holds the session to the one the claim records as well, which activity
// reads no further than its field. A session the claim does not record gets claim.InvalidSecret
// too: the answer names the claim's work, and the route tells it to no process but the one whose
// turn it is for, nor to a caller that cannot prove it holds the claim.
//
// A claim the daemon has failed is the one exception, and it is answered that it owes nothing.
// The failure is the daemon's own word that the claim's work is its architect's to decide, and a
// reminder written into its session reaches nobody who can act on it. A failed claim holds no
// secret any more (supervise.NormalizeClaim drops the capability of every state that holds none),
// so its session cannot prove it holds the claim, and a refusal would read to the reminder as a
// read that failed. A failed read reminds no one (dispatch://INFRA-2746 R7), but it is no answer:
// the reminder reads it as a daemon that could not say what the claim owes (UNREAD_CHECK in
// packages/pi-shared/src/phase-reminder.ts), where this daemon can. So a claim this daemon holds
// failed, asked from the session it records, is answered that nothing is owed without the secret:
// the answer names no work, and that the claim is failed is what the unauthenticated
// GET /legion/v1/state already serves. That is the answer that ends the reminding of a session
// whose provider refuses its turns with a status that cannot clear: the daemon fails the claim on
// the first such turn, a reminder's own included, which it judges from the turn-outcome report
// (`POST /legion/v1/claims/turn-outcome`, dispatch://INFRA-4508), and the one delayed reminder
// each refused turn arms asks this route before it goes. A run of refusals that can clear fails
// no claim, so its reminders keep their pace.
//
<<<<<<< cffbe2d4737e85e4d2b08531b086de9a51b9812f
// A daemon that reads no issue record, does not know which role works a phase, or holds no rule
// for a wait or a hold (Options.Pool, Options.RoleFor, Options.WaitStands, Options.Holds), answers
// 500 rather than "nothing owed": the reminder that reads a failure still nudges and says it
// could not read the record, where an empty answer would silence it on a guess.
||||||| 67bcd7c78
// A daemon that reads no issue record, or does not know which role works a phase
// (Options.Pool, Options.RoleFor), answers 500 rather than "nothing owed": the reminder that
// reads a failure still nudges and says it could not read the record, where an empty answer
// would silence it on a guess.
=======
// A daemon that reads no issue record, or does not know which role works a phase
// (Options.Pool, Options.RoleFor), answers 500 rather than "nothing owed": the answer says only
// what the record says, and an empty answer would give a guess as the record's word. The reminder
// reads the 500 as a read that failed, which reminds no one and arms no reminder
// (dispatch://INFRA-2746 R7). A phase worker that owes its phase and goes quiet is sent its task
// again by the daemon's silence sweep (tellSilentPhaseWorkers in internal/daemon/silence.go), not
// by a reminder.
>>>>>>> 4495a98e0a960bdd76539592e69cfa2f4e962761
func (s *server) claimOwed(w http.ResponseWriter, r *http.Request) {
	var req OwedRequest
	if !s.readBody(w, r, &req, s.claimSecretCheck) || !s.requireFields(w, r,
		field{"claimToken", string(req.ClaimToken)}, field{"sessionId", req.SessionID}, field{"secret", req.Secret},
	) {
		return
	}
	_, c, ok := s.authenticated(req.ClaimToken, req.Secret)
	if !ok {
		if failed, held := s.supervisor.Machine(req.ClaimToken); held {
			if c := failed.Claim(); c.State == supervise.StateFailed && (c.Session == "" || c.HoldsSession(req.SessionID)) {
				s.writeAnswer(w, r, AnswerOwed, http.StatusOK, OwedResponse{})
				return
			}
		}
		s.writeAnswer(w, r, AnswerRefusal, claim.InvalidSecret.Status, claim.InvalidSecret)
		return
	}
	// The claim is read once: the session it is held to, the stale check and the answer all come
	// from the claim the secret was checked against (authenticated). The claim holds its session as
	// the store keeps it, so the request's is compared as the store would keep it (HoldsSession).
	if c.Session != "" && !c.HoldsSession(req.SessionID) {
		s.writeAnswer(w, r, AnswerRefusal, claim.InvalidSecret.Status, claim.InvalidSecret)
		return
	}
	if s.refuseIfStaleClaim(w, r, c) {
		return
	}
	// The architect and the controller work no phase of their own, so they owe no phase's work
	// and no look of a check, and no architect above them is named: nothing is read for them.
	if !isPhaseWorker(c.Role) {
		s.writeAnswer(w, r, AnswerOwed, http.StatusOK, OwedResponse{})
		return
	}
	if s.pool == nil || s.roleFor == nil || s.waitStands == nil || s.holds == nil {
		s.refuse(w, r, http.StatusInternalServerError, "the daemon reads no issue record, wait or hold, so it cannot say what this claim owes")
		return
	}
	position, err := s.handoffPosition(r.Context(), c.Issue, c.Role)
	if err != nil {
		s.logRequestFailure(r, err, "api: the record of a claim's issue could not be read for what it owes", "claim", req.ClaimToken)
		s.refuse(w, r, http.StatusInternalServerError, "read the issue record: "+err.Error())
		return
	}
	var standing owedStanding
	if position.issue != nil {
		if standing, err = s.owedStandingOf(r.Context(), c, *position.issue); err != nil {
			s.logRequestFailure(r, err, "api: the architect, the wait or the hold of a claim could not be read for what it owes", "claim", req.ClaimToken)
			s.refuse(w, r, http.StatusInternalServerError, "read the architect that owns the claim, its wait and its hold: "+err.Error())
			return
		}
	}
	s.writeAnswer(w, r, AnswerOwed, http.StatusOK, owedBy(c, position, standing, s.roleFor))
}

// owedStanding is what the owed answer reads of the record beside the issue's position
// (handoffPosition): the architect that owns the claim, its wait while it stands, and the closed
// design gate that holds it (owedStandingOf).
type owedStanding struct {
	// owner is the architect claim that owns the claim now (OwedResponse.Architect).
	owner claim.Token
	// wait is the claim's wait while it stands, and nil otherwise (OwedResponse.Wait).
	wait *WaitView
	// hold is the closed design gate that holds the claim, and nil otherwise (OwedResponse.Hold).
	hold *HoldView
}

// owedStandingOf is what claim c on issue stands under beside the issue's position
// (owedStanding), read in a read-only transaction of its own, which the completion route,
// sharing handoffPosition, does not pay for.
//
// The owner is the end of the owner walk from issue itself (record.OwnerWalk.Architect), over the
// architect claims of issue's tree as the store records them. That is the walk the daemon's own
// notices about a phase worker take (workflowRuntime.owningArchitect in
// internal/daemon/specs.go): the issue's own architect while its claim holds its role, else the
// nearest one above it that does, else the tree root's. It reads the tree's issues and their
// architect claims, so it grows with the tree and not with the deployment.
//
// The wait and the hold are each read by the one rule every reader of it asks, which the daemon
// hands this package (Options.WaitStands, Options.Holds), under the deployment's design-gate steps
// (Options.Steps), so this answer, the state, the outbox's fence and the daemon's sends cannot
// part. The wait is workflow.WaitStandsNow's, which reads the claim with its wait row with no end
// first, so a claim with none costs that one read. The hold is workflow.HoldsNow's, over
// workflow.HeldByDesignGate, which reads nothing for a claim of any role but the merger. HoldsNow
// reads the issue again in this transaction, under the Dispatch project the record files it under
// (record.Issue.Project).
func (s *server) owedStandingOf(ctx context.Context, c supervise.Claim, issue record.Issue) (owedStanding, error) {
	var standing owedStanding
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		walk, err := record.ReadOwnerWalk(ctx, s.records, tx, s.project, issue.Tree)
		if err != nil {
			return err
		}
		if standing.owner, err = walk.Architect(issue, false); err != nil {
			return err
		}
		wait, stands, err := s.waitStands(ctx, tx, s.records, s.steps, c.Token)
		if err != nil {
			return err
		}
		if stands {
			standing.wait = WaitViewOf(wait)
		}
		holds, err := s.holds(ctx, tx, s.records, issue.Project, s.steps, []supervise.Claim{c})
		if err != nil {
			return err
		}
		if gate, held := holds[c.Token]; held {
			standing.hold = HoldViewOf(gate)
		}
		return nil
	})
	return standing, err
}

// owedBy is what claim c owes with its issue's record standing at position, roleFor naming the
<<<<<<< cffbe2d4737e85e4d2b08531b086de9a51b9812f
// role that works each phase (phase.RoleFor), and standing what c stands under beside it
// (owedStandingOf): the architect that owns c, its wait and its hold, which every answer about a
// recorded issue carries, owed or not. Three sources can each seem to say: the claim's pending
// delivery and what it was left serving
// (supervise.Claim.Pending, ServingCheck), the issue's phase with the role's own row of it
// (record.PhaseRow.Entry and Completed) against the entry the claim was given
// (supervise.Claim.GivenEntry), and the issue's production check. They disagree, and the rule is
// this.
||||||| 67bcd7c78
// role that works each phase (phase.RoleFor), and owner the architect that owns c
// (owningArchitect), which every answer about a recorded issue names, owed or not. Three sources
// can each seem to say: the claim's pending delivery and what it was left serving
// (supervise.Claim.Pending, ServingCheck), the issue's phase with the role's own row of it
// (record.PhaseRow.Entry and Completed) against the entry the claim was given
// (supervise.Claim.GivenEntry), and the issue's production check. They disagree, and the rule is
// this.
=======
// role that works each phase (phase.RoleFor), and owner the architect that owns c
// (owningArchitect), which every answer about a recorded issue names, owed or not.
>>>>>>> 4495a98e0a960bdd76539592e69cfa2f4e962761
//
// The answer reads the record one way (dispatch://INFRA-2746 R1). Every claim it tells it owes a
// completion would have that completion taken by the completion route (answerCompletion), the
// work done, at the head the pull request stands at: it is never refused as of no run
// (HANDOFF_NO_RUN), of a run the issue has left (HANDOFF_STALE_GENERATION), of an entry the phase
// has moved past (HANDOFF_STALE_ENTRY) or of a phase the role does not work
// (HANDOFF_NOT_CURRENT_PHASE). The other way does not hold, and it is not wanted: the route also
// records a completion that arrives after the daemon moved the issue out of the role's phase
// (workflow's leftItsPhase), and a phase the daemon ended is not reminded (R8).
//
// The record decides, and not what the claim was handed or remembers. The pending delivery is a
// copy of the workflow's decision taken when the task was queued, and the process's memory of its
// turn is a copy taken later still; the record is what the workflow writes in the very transaction
// that takes a completion or moves a phase. The claim says only which kind of work its turn is on,
// and which run and entry it is on, each read exactly as the completion route reads it.
//
// The claim decides one thing first: whether its turn is on a look of a production check. A claim
// serving a look the record holds open — the check open, its look open, the look the claim serves
// being the check's current one of this check instance, and the check the claim's role's — owes
// that look. Every other claim owes the retro after the close, its phase or nothing, by the rules
// below, and that includes a claim whose served look the check has left: a phase task leaves the
// served look in place (supervise's ServingCheck), so a tester that once served a look and holds
// testing work again, a root reopened in its linger, owes its testing phase, and the completion
// route takes that phase's completion from it, since only a report that names its check
// (checkOpenedAt) is taken on the check route. A look the record holds open for the claim's role
// while the claim serves none — its task not yet taken, or a testing turn still running behind a
// merged close — is not owed yet: a report sent from that turn is refused as no report on
// production (CHECK_LOOK_NOT_SERVED), and the look's task comes as the next prompt.
//
// The retro Legion runs after the issue's close is read the same way, after the look: a claim
// serving that retro (servedRetroRun, the rule the completion route takes the retro's report on:
// the retro's task the worker took, or the retro's own turn that was running at the close) owes it
// while the record holds it open, of the run the claim serves, and the claim is its agent
// (record.RunRetro.Agent). A done issue runs no phase, so that retro is the whole of what its agent
// can owe there, beside a look; a retro the record has ended, by its report, its bound or a todo,
// is owed by nobody, whatever the claim still serves.
//
// A claim that owes neither a look nor that retro owes its phase while the five terms of R1 all
// hold, and nothing otherwise. The second term is this function's own but for its last clause;
// that clause and the other four are record.PhaseOwed, the one rule the idle release's reminder
// hold and the idle backstop read too (workflow's IdleRelease, internal/daemon's getsBackstop), so
// a pod is held for a reminder only of a claim this route tells it owes its phase:
//
//   - The claim serves a run, and that run is the issue's current generation. The run and the
//     entry are claimServes's, the one function the completion route (answerCompletion) reads for
//     its HANDOFF_NO_RUN and HANDOFF_STALE_GENERATION refusals and for its entry fence, so the two
//     routes read one rule; it reads them as the reminder hold and the backstop read them too
//     (supervise.Claim.ServingAt). The daemon's own delivery of a relaunch's record
//     (supervise.HoldsTask) carries no run, no entry and no look, so a claim that holds it and was
//     left serving no run serves none, confirmed or not; and a wake's task names no phase, so a
//     claim that holds one unconfirmed and has served no run serves none either.
//   - The claim's role works the phase the issue stands on (roleFor), the tree does not linger,
//     where a completion moves nothing, and the phase is not merging with its pull request
//     merged (record.MergedInMerging), which is what finishes merging (workflow.PhaseFinished)
//     while a merged root stands in merging until the rest of its tree leaves. So a role whose
//     phase has ended owes nothing, whatever it was handed: the issue moved to another role's
//     phase, to one no role works (awaiting_person, awaiting_children, done, held), or its tree
//     closed. A merger in merging whose pull request is not merged owes the merge, since the
//     merger merges.
//   - The claim is neither behind nor above the entry its role's phases row stands on
//     (record.PhaseRow.Entry), where both are set; where either is 0 nothing is compared. The
//     route's entry fence (entryFence) reads the same predicate (record.EntriesDiffer). A claim
//     behind its entry owes nothing: the route refuses its completion HANDOFF_STALE_ENTRY
//     wherever behindEntryClause gives a clause, and the daemon sends that entry's task itself
//     (the delivery it already queued, the owed-entry repair, the silence sweep), so the claim
//     stands level once a turn confirms that task. The entry read is the one the claim serves, not
//     the one it was given (supervise.Claim.GivenEntry): a task queued and not yet confirmed
//     leaves the claim behind for the route.
//   - The row does not record the claim's completion of that entry (record.PhaseRow.Completed). A
//     reviewer whose round waits for a review, or a merger whose completion the workflow recorded
//     without moving the issue, owes nothing, and the daemon sends a level claim no entry's work.
//   - No merge forward holds the claim's role (record.MergeForwardHolds): the daemon asked
//     another role to merge the base forward onto the head the pull request stands at, the pull
//     request is open, the merge has not landed, the role asked still owes it where the issue
//     stands, and the ask's hold told this role to stop and to wait for the new head: the
//     planner, the tester, the reviewer or the merger of the phase the issue stands in, for an ask
//     of the implementer made after implementing, in that phase or carried into it, one that
//     records no asked role included, and not once the implementer was told the ask is withdrawn.
//     The completion fence of a merge forward (workflow's mergedForwardRefusal) reads that rule
//     too, and so does every start of the phase's worker, which holds that worker by it rather
//     than asking it (workflow's holdStartedWorker, mergeForwardOnEntry). The hold never reaches
//     the role the daemon asked to make the merge (record.MergeForward.Asked): the implementer, in
//     implementing or in retro, and the merger in merging (cybermonklabs/legion#4979), whose merge
//     forward is its own open work, which is what a reminder is for.
//
// A prompt of the task Oh My Pi acknowledged and has not answered (supervise's
// Machine.outstanding) makes a late turn the task's, so the confirmation it gives is what
<<<<<<< cffbe2d4737e85e4d2b08531b086de9a51b9812f
// ServingCheck reads here. The relaunch's delivery (supervise.HoldsTask) carries no run, no entry
// and no look, only the sentence of what the last let-go ended, so a claim holding it, confirmed
// or not, is answered as one holding nothing is: by the record, and by what it was left serving.
//
// The wait and the hold say nothing of what is owed. A held merger whose pull request is not
// merged still owes the merge, which the hold tells it not to make yet, and a waiting worker still
// owes its phase, which it waits to go on with: each key tells the reader why the owed work does
// not move, and the answer carries it as standing read it.
func owedBy(c supervise.Claim, position completionPosition, standing owedStanding, roleFor func(phase.Phase) claim.Role) OwedResponse {
||||||| 67bcd7c78
// ServingCheck reads here. The relaunch's delivery (supervise.HoldsTask) carries no run, no entry
// and no look, only the sentence of what the last let-go ended, so a claim holding it, confirmed
// or not, is answered as one holding nothing is: by the record, and by what it was left serving.
func owedBy(c supervise.Claim, position completionPosition, owner claim.Token, roleFor func(phase.Phase) claim.Role) OwedResponse {
=======
// ServingCheck, ServingRetro, ServingRun and ServingEntry, and the completion route with them,
// read here.
func owedBy(c supervise.Claim, position completionPosition, owner claim.Token, roleFor func(phase.Phase) claim.Role) OwedResponse {
>>>>>>> 4495a98e0a960bdd76539592e69cfa2f4e962761
	issue := position.issue
	if issue == nil {
		return OwedResponse{}
	}
	answer := OwedResponse{Architect: standing.owner, Wait: standing.wait, Hold: standing.hold}
	if look := c.ServingCheck(); look.Look > 0 {
		if check := position.check; check != nil && check.Open() && check.LookOpen && check.Looks == look.Look &&
			check.NamedBy(look.OpenedAt) && check.Role == c.Role {
			answer.Owes, answer.Work = true, "the production check of "+issue.Key
			return answer
		}
	}
<<<<<<< cffbe2d4737e85e4d2b08531b086de9a51b9812f
	if position.lingers || roleFor(issue.Phase) != c.Role || position.merged() {
		return answer
||||||| 67bcd7c78
	if position.lingers || roleFor(issue.Phase) != c.Role || position.merged() {
		return nothing
=======
	if run := servedRetroRun(c, c.Token, position.retro); run > 0 {
		if retro := position.retro; retro != nil && retro.Open() && retro.Generation == run && retro.Agent == c.Token {
			return OwedResponse{Owes: true, Work: "the retro after the close of " + issue.Key, Architect: owner}
		}
	}
	if position.lingers || roleFor(issue.Phase) != c.Role {
		return nothing
>>>>>>> 4495a98e0a960bdd76539592e69cfa2f4e962761
	}
<<<<<<< cffbe2d4737e85e4d2b08531b086de9a51b9812f
	if behind := c.GivenEntry < position.entry; !behind && position.completed {
		return answer
||||||| 67bcd7c78
	if behind := c.GivenEntry < position.entry; !behind && position.completed {
		return nothing
=======
	serving, entry, _ := claimServes(c, *issue)
	if !record.PhaseOwed(serving, issue.Generation, entry, position.entry, position.completed,
		record.MergeForwardHolds(position.pullRequest, issue.Phase, c.Role),
		record.MergedInMerging(position.pullRequest, issue.Phase)) {
		return nothing
>>>>>>> 4495a98e0a960bdd76539592e69cfa2f4e962761
	}
	answer.Owes, answer.Work = true, fmt.Sprintf("the %s phase of %s", issue.Phase, issue.Key)
	return answer
}
