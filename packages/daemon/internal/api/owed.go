package api

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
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
// LEGION-208", "the production check of LEGION-208", "the retro beside the merge of LEGION-208",
// "the retro after the close of LEGION-208". Work is empty exactly when Owes is false, so a
// reminder renders the phrase it is given and never one of its own.
//
// Architect is the architect claim that owns the claim now (owningArchitect): the issue's own
// architect while its claim holds its role, else the nearest one above it whose claim does, else
// the tree root's. It is named for a phase worker whose issue the workflow records, whether or not
// the claim owes, and left out for an architect, the controller, a failed claim, a retired claim
// and an issue the workflow does not record. The reminder's architect notice goes to it
// (`tellArchitect` in packages/pi-shared/src/phase-reminder.ts), and so does the stall watch's
// notice of a stuck call (packages/pi-legion/src/stall-evidence.ts), so both reach the architect
// the daemon's own notices of the issue reach, without a read of the daemon's whole state.
type OwedResponse struct {
	Owes      bool        `json:"owes"`
	Work      string      `json:"work"`
	Architect claim.Token `json:"architect,omitempty"`
	Wait      *WaitView   `json:"wait,omitempty"`
}

// claimOwed is a live role's session asking, at the end of its turn, what its claim owes now. It
// is what the end-of-turn reminder renders in both harnesses, so the session keeps no model of
// the issue's phase: a process restarted or replaced asks again and reads the same answer, which
// a reminder state held in the process cannot give (dispatch://INFRA-2746).
//
// It refuses a blank field by its name with 400, an unknown claim or a live claim's wrong secret
// with claim.InvalidSecret, and a stale plugin with the stale-contract 409. It holds the session
// to the one the claim records; activity reads the session no further than its field. A session
// the claim does not record gets claim.InvalidSecret too: the answer names the claim's work, and
// the route tells it to no process but the one whose turn it is for, nor to a caller that cannot
// prove it holds the claim. A claim the daemon holds no machine for is read from the store first,
// so an unknown claim is still refused claim.InvalidSecret, but a store read that fails answers 500
// where it answered 403; the plugins treat the two alike.
//
// A retired claim answers its recorded session that it owes nothing without checking the secret,
// even when the daemon has dropped its machine. An unregistered retired claim answers no such
// request. A failed claim in memory gives the same answer to its recorded session, or to any
// session when it records none.
//
// The failed claim's answer ends reminders that can no longer reach a running worker.
// The failure is the daemon's own word that the claim's work is its architect's to decide, and a
// reminder written into its session reaches nobody who can act on it. A failed claim holds no
// secret any more (supervise.NormalizeClaim drops the capability of every state that holds none),
// so its session cannot prove it holds the claim, and a refusal would read to the reminder as a
// read that failed. A failed read reminds no one (dispatch://INFRA-2746 R7), but it is no answer:
// the reminder reads it as a daemon that could not say what the claim owes (UNREAD_CHECK in
// packages/pi-shared/src/phase-reminder.ts), where this daemon can. So a claim this daemon holds
// failed, asked from the session it records, is answered that nothing is owed without the secret:
// the answer names no work or architect. That is the answer that ends the reminding of a session
// whose provider refuses its turns with a status that cannot clear: the daemon fails the claim on
// the first such turn, a reminder's own included, which it judges from the turn-outcome report
// (`POST /legion/v1/claims/turn-outcome`, dispatch://INFRA-4508), and the one delayed reminder
// each refused turn arms asks this route before it goes. A run of refusals that can clear fails
// no claim, so its reminders keep their pace.
//
// A daemon that reads no issue record (Options.Pool) answers a phase worker 500 rather than
// "nothing owed": the answer says only what the record says, and an empty answer would give a
// guess as the record's word. The reminder reads the 500 as a read that failed, which reminds no
// one and arms no reminder. A phase worker that owes its phase and goes quiet is sent its task
// again by the daemon's silence sweep (tellSilentPhaseWorkers in internal/daemon/silence.go), not
// by a reminder. An architect is answered nothing there, as the controller is everywhere: it works
// no phase, and the retro its owner does (owedBy) is a fact of that record.
func (s *server) claimOwed(w http.ResponseWriter, r *http.Request) {
	var req OwedRequest
	if !s.readBody(w, r, &req, s.claimSecretCheck) || !s.requireFields(w, r,
		field{"claimToken", string(req.ClaimToken)}, field{"sessionId", req.SessionID}, field{"secret", req.Secret},
	) {
		return
	}
	_, c, ok := s.authenticated(req.ClaimToken, req.Secret)
	if !ok {
		c, held, found, read := s.claimWithoutSecret(w, r, req.ClaimToken, "an owed request", "the owed request")
		if !read {
			return
		}
		failed := held && c.State == supervise.StateFailed && (c.Session == "" || c.HoldsSession(req.SessionID))
		retired := found && c.State == supervise.StateRetired && c.Session != "" && c.HoldsSession(req.SessionID)
		if failed || retired {
			s.writeAnswer(w, r, AnswerOwed, http.StatusOK, OwedResponse{})
			return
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
	// The controller works no phase of its own and does no retro, so it owes no phase's work and
	// no look of a check, and no architect above it is named: nothing is read for it. An architect
	// works no phase of its own either, but it owes the retro its owner does and the steps its
	// issue's plan keys to it (owedBy), which only the record holds: a daemon that reads no record
	// answers it nothing rather than failing.
	architect := c.Role == claim.RoleArchitect
	if (!isPhaseWorker(c.Role) && !architect) || (architect && s.pool == nil) {
		s.writeAnswer(w, r, AnswerOwed, http.StatusOK, OwedResponse{})
		return
	}
	if s.pool == nil {
		s.refuse(w, r, http.StatusInternalServerError, "the daemon reads no issue record, so it cannot say what this claim owes")
		return
	}
	var openedAt *time.Time
	if look := c.ServingCheck(); look.Look > 0 {
		openedAt = &look.OpenedAt
	}
	position, err := s.handoffPosition(r.Context(), c.Issue, c.Role, c.Token, openedAt, nil, true)
	if err != nil {
		s.logRequestFailure(r, err, "api: the record of a claim's issue could not be read for what it owes", "claim", req.ClaimToken)
		s.refuse(w, r, http.StatusInternalServerError, "read the issue record: "+err.Error())
		return
	}
	// An architect's own answer names no architect above it (OwedResponse.Architect).
	var owner claim.Token
	if position.issue != nil && !architect {
		if owner, err = s.owningArchitect(r.Context(), *position.issue); err != nil {
			s.logRequestFailure(r, err, "api: the architect that owns a claim could not be read for what it owes", "claim", req.ClaimToken)
			s.refuse(w, r, http.StatusInternalServerError, "read the architect that owns the claim: "+err.Error())
			return
		}
	}
	answer := owedBy(c, position, owner)
	if position.issue != nil && !architect {
		err := store.TransactWith(r.Context(), s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			run, found, err := s.records.RunOfClaim(ctx, tx, c.Issue, position.issue.Generation, c.Token)
			if err != nil || !found || run.Wait == nil || run.Wait.EndedAt != nil {
				return err
			}
			cause, err := record.WaitEndCause(ctx, s.records, tx, *position.issue, run)
			if err == nil && cause == "" {
				answer.Wait = WaitViewOf(run)
			}
			return err
		})
		if err != nil {
			s.writeFailure(w, r, http.StatusInternalServerError, "WAIT_READ_FAILED", "could not read the claim's wait")
			return
		}
	}
	s.writeAnswer(w, r, AnswerOwed, http.StatusOK, answer)
}

// owningArchitect is the architect claim that owns a phase worker on issue now (OwedResponse's
// Architect): the end of the owner walk from issue itself (record.OwnerWalk.Architect), over the
// architect claims of issue's tree as the store records them. That is the walk the daemon's own
// notices about a phase worker take (workflowRuntime.owningArchitect in
// internal/daemon/specs.go): the issue's own architect while its claim holds its role, else the
// nearest one above it that does, else the tree root's. It reads the tree's issues and their
// architect claims, so it grows with the tree and not with the deployment, in a read-only
// transaction of its own, which the completion route, sharing handoffPosition, does not pay for.
func (s *server) owningArchitect(ctx context.Context, issue record.Issue) (claim.Token, error) {
	var owner claim.Token
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		walk, err := record.ReadOwnerWalk(ctx, s.records, tx, s.project, issue.Tree)
		if err != nil {
			return err
		}
		owner, err = walk.Architect(issue, false)
		return err
	})
	return owner, err
}

// owedBy is what claim c owes with its issue's record standing at position, the roles that work
// the phase its completing task stands in, and owner the architect that owns c. An architect's
// own answer names no architect above it.
//
// The answer reads the record one way (dispatch://INFRA-2746 R1). Every claim it tells it owes a
// completion would have that completion taken by the completion route (answerCompletion), the
// work done, at the head the pull request stands at: it is never refused as of no run
// (HANDOFF_NO_RUN), of a run the issue has left (HANDOFF_STALE_GENERATION), of an entry the phase
// has moved past (HANDOFF_STALE_ENTRY), of a phase the role does not work
// (HANDOFF_NOT_CURRENT_PHASE), of a run a refused start the core owes supersedes
// (HANDOFF_RUN_SUPERSEDED: the workflow core's rule 7a, whose refused starts belong to a plan's
// task) or of a run that is not its task's own current run at the step the task stands at
// (HANDOFF_NOT_CURRENT_STEP: rule 9a, which can refuse only a plan's task at a step). The route
// reads rules 7a and 9a through the core's own test, coreworkflow.StepStands, where each can refuse
// (completionPosition.stands says why nowhere else). The other way does not hold, and it is not
// wanted: the route also records a completion that arrives after the daemon moved the issue out of
// the role's phase (the workflow core's left-phase rule), and a phase the daemon ended is not
// reminded (R8).
//
// A step is owed only by its stored run's claim. A keyed agent can work a run of another
// role, and an owner can work an implementer's retro; stepRole reads that immutable run role.
// The record decides, and not what the claim was handed or remembers. The pending delivery is a
// copy of the workflow's decision taken when the task was queued, and the process's memory of its
// turn is a copy taken later still; the record is what the workflow writes in the very transaction
// that takes a completion or moves a phase. The claim says only which kind of work its turn is on,
// and which run and entry it is on, each read exactly as the completion route reads it.
//
// The owner's work at a step its plan keys to it (completionPosition.ownerWork) holds no served
// task: the completion route takes its completion by the run it names (ownerStepServes). So the
// owner owes that step while the run is open, is the run of the place its task stands at, and no
// merge forward holds the step's role, and nothing once the run ends.
//
// The claim decides one thing first: whether its turn is on a look of a production check. A claim
// serving a look the record holds open — the check open, its look open, the look the claim serves
// being the check's current one of this check instance, and the check the claim's role's — owes
// that look. Every other claim owes a retro of no phase, its phase or nothing, by the rules
// below, and that includes a claim whose served look the check has left: a phase task leaves the
// served look in place (supervise's ServingCheck), so a tester that once served a look and holds
// testing work again, a root reopened in its linger, owes its testing phase, and the completion
// route takes that phase's completion from it, since only a report that names its check
// (checkOpenedAt) is taken on the check route. A look the record holds open for the claim's role
// while the claim serves none — its task not yet taken, or a testing turn still running behind a
// merged close — is not owed yet: the look's task comes as the next prompt. This reading is the
// owed route's alone. The check route reads no turn: it records a report that gives the current
// look's id, which only that look's task gives, whatever the claim serves (the completion route's
// checkReport).
//
// The retro Legion runs as a task of no phase, after the issue's close or beside its merge, is read
// the same way, after the look: a claim serving that retro (servedRetroRun, the rule the completion
// route takes the retro's report on: the retro's task the worker took, or the retro's own turn that
// was running at the close) owes it while the record holds it open, of the run the claim serves,
// and the claim is its agent (record.RunRetro.Agent). Its work is named by where the issue stands
// (record.RetroName). A done issue runs no phase, so that retro is the whole of what its agent can
// owe there, beside a look; a retro the record has ended, by its report, its bound or a todo, is
// owed by nobody, whatever the claim still serves.
//
// A claim that owes neither a look nor that retro owes its phase while the five terms of R1 all
// hold, and nothing otherwise. The second term is this function's own but for its last clause;
// that clause and the other four are record.PhaseOwed, the one rule the idle release's reminder
// hold and the idle backstop read too (workflow's IdleRelease, internal/daemon's getsBackstop), so
// a pod is held for a reminder only of a claim this route tells it owes its phase:
//
//   - The claim serves a run, and that run is the issue's current generation. The run and the
//     entry are claimServes's, the one function the completion route (answerCompletion) reads for
//     the run and the entry its completion names to the workflow core, and for its own
//     HANDOFF_STALE_GENERATION refusal, so the two routes read one rule; it reads them as the
//     reminder hold and the backstop read them too
//     (supervise.Claim.ServingAt). The daemon's own delivery of a relaunch's record
//     (supervise.HoldsTask) carries no run, no entry and no look, so a claim that holds it and was
//     left serving no run serves none, confirmed or not; and a wake's task names no phase, so a
//     claim that holds one unconfirmed and has served no run serves none either.
//   - The claim's role works the phase the issue stands on (a running step of the role there,
//     record.Issue.RunningAt, which at step is the role the plan names), the tree does not linger,
//     where a completion moves nothing, and the phase is not merging with its pull request merged
//     (record.MergedInMerging), which is what finishes merging (workflow.PhaseFinished) until the
//     merge moves the issue on to verifying (closeMerged), or for good where the merge went into
//     another issue's branch, which moves nothing (record.PullRequest.MergedIntoIssueBase). So a
//     role whose phase has ended owes nothing, whatever it was handed: the issue moved to another
//     role's phase or another step's role, to one no role works (awaiting_person,
//     awaiting_children, done, held), or its tree closed. A merger in merging whose pull request is
//     not merged owes the merge, since the merger merges.
//   - The claim is neither behind nor above the entry its role's phases row stands on
//     (record.PhaseRow.Entry), where both are set; where either is 0 nothing is compared. The
//     workflow core's entry rule compares the entry a completion names with its run's the same
//     way. A claim behind its entry owes nothing: the core refuses its completion
//     HANDOFF_STALE_ENTRY wherever its behind-entry clause gives one, and the daemon sends
//     that entry's task itself (the delivery it already queued, the owed-entry repair, the
//     silence sweep), so the claim stands level once a turn confirms that task. The entry read is
//     the one the claim serves, not the one it was given (supervise.Claim.GivenEntry): a task
//     queued and not yet confirmed leaves the claim behind for the route.
//   - The row does not record the claim's completion of that entry (record.PhaseRow.Completed). A
//     reviewer whose round waits for a review, or a merger whose completion the workflow recorded
//     without moving the issue, owes nothing, and the daemon sends a level claim no entry's work.
//   - No merge forward holds the claim's role (record.MergeForwardHolds): the daemon asked
//     another role to merge the base forward onto the head the pull request stands at, the pull
//     request is open, the merge has not landed, the role asked still owes it where the issue
//     stands, and the ask's hold told this role to stop and to wait for the new head: the
//     planner, the tester, the reviewer or the merger of the phase the issue stands in, or at step
//     the role of the open run of the pull request's task (record.MergeForwardWorker), for an ask
//     of the implementer made after implementing, in that phase or carried into it, one that
//     records no asked role included, and not once the implementer was told the ask is withdrawn.
//     The completion fence of a merge forward (the workflow core's merged-forward rule) reads that rule
//     too, and so does every start of the phase's worker, which holds that worker by it rather
//     than asking it (workflow's holdStartedWorker, mergeForwardOnEntry). The hold never reaches
//     the role the daemon asked to make the merge (record.MergeForward.Asked): the implementer, in
//     implementing or in retro, and the merger in merging (cybermonklabs/legion#4979), whose merge
//     forward is its own open work, which is what a reminder is for.
//
// A prompt of the task Oh My Pi acknowledged and has not answered (supervise's
// Machine.outstanding) makes a late turn the task's, so the confirmation it gives is what
// ServingCheck, ServingRetro and claimServes read here. The completion route reads a phase
// completion's run and entry through claimServes too, the retro's run through ServingRetro
// (servedRetroRun), and ServingCheck only to refuse, in verifying, a served look's completion that
// names no check (CHECK_LOOK_NOT_SERVED): a check report itself is held to its look id, never to
// what the claim serves (checkReport).
func owedBy(c supervise.Claim, position completionPosition, owner claim.Token) OwedResponse {
	issue := position.issue
	if issue == nil {
		return OwedResponse{}
	}
	nothing := OwedResponse{Architect: owner}
	if look := c.ServingCheck(); look.Look > 0 {
		if check := position.check; check != nil && check.Open() && check.LookOpen && check.Looks == look.Look &&
			check.NamedBy(look.OpenedAt) && check.Role == c.Role {
			return OwedResponse{Owes: true, Work: "the production check of " + issue.Key, Architect: owner}
		}
	}
	if run := servedRetroRun(c, c.Token, position.retro); run > 0 {
		if retro := position.retro; retro != nil && retro.Open() && retro.Generation == run && retro.Agent == c.Token {
			return OwedResponse{Owes: true, Work: "the " + record.RetroName(*issue, run) + " of " + issue.Key, Architect: owner}
		}
	}
	at := position.phase
	role := position.stepRole(c.Role)
	if position.ownerWork {
		run := position.run
		if position.lingers || run.Mark != record.RunOpen || position.completion != at || run.Ref.Place().TaskPlace() != position.at ||
			record.MergeForwardHolds(position.pullRequest, *issue, position.runs, at, role) {
			return nothing
		}
		return OwedResponse{Owes: true, Work: fmt.Sprintf("the %s phase of %s", at, issue.Key), Architect: owner}
	}
	if role == claim.RoleArchitect {
		return nothing
	}
	works := issue.RunsAt(at, role)
	notTheStepsWorker := position.stepClaim != "" && c.Token != "" && c.Token != position.stepClaim
	if position.lingers || !works || notTheStepsWorker {
		return nothing
	}
	entered := position.roleEntry(role).Entry.Entry
	if !position.stands(role, entered) {
		return nothing
	}
	serving, entry, _ := position.claimServes(c, role, entered)
	row := position.roleRow(role)
	if !record.PhaseOwed(serving, issue.Generation, entry, entered, row.Completed(),
		record.MergeForwardHolds(position.pullRequest, *issue, position.runs, at, role),
		record.MergedInMerging(position.pullRequest, at)) {
		return nothing
	}
	return OwedResponse{Owes: true, Work: fmt.Sprintf("the %s phase of %s", at, issue.Key), Architect: owner}
}
