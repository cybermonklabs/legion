package workflow

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// closedTurnStops is the first fixed sentence of every notice a close publishes to a claim it
// keeps in a turn of the issue's phase work (closedTurnNotice).
const closedTurnStops = "The phase work of this turn stops: do no more work for its phase, complete no phase, and end this turn."

// closedTurnSparesRetroAndLook is the last fixed sentence of every notice. The outbox publishes
// the notice after the close commits, so it can reach a later turn, such as the retro's or a
// look's queued behind the phase turn.
const closedTurnSparesRetroAndLook = "This notice does not stop a task of this issue's retro or of a look of its production check: if you hold one, in this turn or a later one, do it and report it."

// closedTurnNotice is the body of the notice tellKeptTurns publishes to a kept claim's role topic:
// that key left the workflow, who moved it (by) to status and when (at, in RFC 3339 UTC), then
// closedTurnStops. retro adds that the issue's retro follows, for a claim the close keeps for a
// retro. closedTurnSparesRetroAndLook ends every body.
func closedTurnNotice(key, status, by string, at time.Time, retro bool) string {
	body := fmt.Sprintf("%s left the workflow: %s moved it to %s at %s. %s", key, by, status, at.UTC().Format(time.RFC3339), closedTurnStops)
	if retro {
		body += fmt.Sprintf(" The retro of %s follows as a task of its own: Legion keeps this role's claim for it.", key)
	}
	return body + " " + closedTurnSparesRetroAndLook
}

// phaseTurn says whether held is in a turn (supervise.StateWorking) whose work is neither a retro
// nor a production check's look. A confirmed pending task is the running turn's: a retro's
// (RetroRun, or the retro phase) or a look's is no phase work, and a phase's is. A task that
// carries no phase, no look and no retro (a wake's, an operator's, a relaunch record's) says
// nothing of the turn, as supervise's serving reads it, so such a turn is read as one with no task
// behind it: it serves what the claim retired last (a task queued behind a running turn retires
// that turn's task onto the claim, supervise's Machine.queue), and a turn an Envoy message starts
// has no task at all. That turn is no phase work where the claim was left serving a retro
// (ServingRetroRun) or one of openLooks, the issue's looks still open (ServingCheckLook); the look
// of a check that closed holds nothing back, since a tester does a look in every run.
func phaseTurn(held *record.RoleClaim, openLooks []supervise.CheckLook) bool {
	if held == nil || held.State != supervise.StateWorking {
		return false
	}
	if task := held.Pending; task != nil && !task.ConfirmedAt.IsZero() {
		switch {
		case task.RetroRun != 0 || task.Phase == phase.Retro || task.CheckLook != (supervise.CheckLook{}):
			return false
		case task.Phase != "":
			return true
		}
	}
	if held.ServingRetroRun != 0 {
		return false
	}
	return !slices.ContainsFunc(openLooks, func(look supervise.CheckLook) bool {
		return look.Look == held.ServingCheckLook.Look && look.OpenedAt.Equal(held.ServingCheckLook.OpenedAt)
	})
}

// tellKeptTurns tells each claim the close of issue at status keeps that is in a turn of the
// issue's phase work (phaseTurn) that the phase work of that turn stops: one record.RoleMessage to
// the claim's own role topic (the outbox's roleMessage publishes it under record.OutboxKey of its
// row, so a replay is one message), which names who moved the issue (by). The kept claims are
// retro, the agents of retros the close keeps (keptRetroAgents), each told that the retro follows,
// and checking, the checking role's worker that a merged child's close keeps, or its park while a
// check of it stands open (leave), or "". running, the agent of a retro running at the close
// (retroClosePlan.runningAgent), is told nothing: its turn is the retro. It reads nothing where no
// other claim is kept.
func (e *Engine) tellKeptTurns(ctx context.Context, tx pgx.Tx, issue record.Issue, status, by string,
	retro []claim.Token, running, checking claim.Token) error {
	kept := slices.DeleteFunc(spareClaim(slices.Clone(retro), checking), func(token claim.Token) bool {
		return token == running
	})
	if len(kept) == 0 {
		return nil
	}
	held, err := e.store.RoleClaims(ctx, tx, kept)
	if err != nil {
		return err
	}
	checks, err := e.store.OpenProductionChecksOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	var openLooks []supervise.CheckLook
	for _, check := range checks {
		if check.LookOpen {
			openLooks = append(openLooks, supervise.CheckLook{Look: check.Looks, OpenedAt: check.OpenedAt})
		}
	}
	at := e.now()
	for _, token := range kept {
		if !phaseTurn(held[token], openLooks) {
			continue
		}
		body := closedTurnNotice(issue.Key, status, by, at, slices.Contains(retro, token))
		if err := e.enqueue(ctx, tx, issue.Key, record.RoleMessage{Role: string(token), Body: body}); err != nil {
			return err
		}
		e.logOnCommit(ctx, "workflow: a close kept a claim in a turn of its phase work and told it the work stops",
			"issue", issue.Key, "claim", token, "status", status)
	}
	return nil
}

// movedBy names who moved the issue of fact out of the workflow, for the notice a close publishes
// to a kept turn (closedTurnNotice): the person who wrote the event (PersonActor), else the role
// that asked a route's own write (Requester), else the session that wrote it
// (intake.DispatchIssue.StatusSession), else a person who wrote it through a session's bearer
// (PersonScoped), whom Dispatch names by no name, else Legion itself (DaemonActor). An event
// that names none of them is said to name no actor.
func movedBy(fact intake.DispatchIssue) string {
	switch {
	case fact.PersonActor != "":
		return "the person " + fact.PersonActor
	case fact.Requester != "":
		return "the " + string(fact.Requester) + " (through Legion)"
	case fact.StatusSession() != "":
		return "session " + fact.StatusSession()
	case fact.PersonScoped && fact.ActorSession != "":
		return "a person (through session " + fact.ActorSession + ")"
	case fact.DaemonActor:
		return "Legion"
	}
	return "an actor Dispatch did not name"
}
