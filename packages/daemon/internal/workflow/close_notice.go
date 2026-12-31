package workflow

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

const closedTurnStops = "The phase work of this turn stops: do no more work for its phase, complete no phase, and end this turn."

const closedTurnSparesRetroAndLook = "This notice does not stop a task of this issue's retro or of a look of its production check: if you hold one, in this turn or a later one, do it and report it."

func closedTurnNotice(key, status, by string, at time.Time, retro bool) string {
	body := fmt.Sprintf("%s left the workflow: %s moved it to %s at %s. %s", key, by, status, at.UTC().Format(time.RFC3339), closedTurnStops)
	if retro {
		body += fmt.Sprintf(" The retro of %s follows as a task of its own: Legion keeps this role's claim for it.", key)
	}
	return body + " " + closedTurnSparesRetroAndLook
}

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

func (e *Engine) keepClosed(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) error {
	if err := e.keepStatus(ctx, tx, issue, fact); err != nil || stopSeq(fact) == 0 {
		return err
	}
	retro, err := e.keptRetroAgents(ctx, tx, issue, retroClosePlan{})
	if err != nil {
		return err
	}
	return e.tellKeptTurns(ctx, tx, issue, fact.Status, movedBy(fact), retro, "", "")
}

func movedBy(fact intake.DispatchIssue) string {
	switch {
	case fact.PersonActor != "":
		return "the person " + fact.PersonActor
	case fact.Requester != "" && fact.ActorSession != "":
		return "the " + string(fact.Requester) + " through session " + fact.ActorSession
	case fact.Requester != "":
		return "the " + string(fact.Requester) + " (through Legion)"
	case fact.StatusRole != "":
		return "the " + string(fact.StatusRole) + " (session " + fact.ActorSession + ")"
	case fact.ActorSession != "":
		return "session " + fact.ActorSession
	case fact.DaemonActor:
		return "Legion"
	}
	return "an actor Dispatch did not name"
}
