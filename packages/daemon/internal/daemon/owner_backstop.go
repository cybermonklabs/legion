package daemon

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// armMissedOwnerBackstops arms, due at now, the backstop of each owner of an acceptance whose
// claim a release released with none (store.Store.ReleasedOwnersWithNoBackstop): the release
// before this one armed no backstop for an architect, so such an owner has nothing that wakes it,
// and an operator need not act for it. The same tick fires each one, and its fire tells the owner
// its acceptance and wakes it where the owner is silent, or arms it again where the owner is not
// silent yet (workflow's ownerBackstopFired). A failed read or arm is logged, and the owner's
// catch-up at its next launch still tells it.
func (w *workflowRuntime) armMissedOwnerBackstops(ctx context.Context, now time.Time) {
	owners, err := w.idleStore.ReleasedOwnersWithNoBackstop(ctx, w.projectID)
	if err != nil {
		w.log.Warn("wake: could not read the released owners of an acceptance with no backstop; none is armed now", "error", err)
		return
	}
	for _, owner := range owners {
		owner.ArmedAt, owner.DueAt = now, now
		if err := w.idleStore.ArmPodBackstop(ctx, owner); err != nil {
			w.log.Warn("wake: could not arm the backstop of a released owner of an acceptance", "issue", owner.Issue, "claim", owner.Claim, "error", err)
			continue
		}
		w.log.Info("wake: the boot arms the backstop of a released owner of an acceptance that a release before armed none for",
			"issue", owner.Issue, "role", owner.Role, "claim", owner.Claim, "due", now.Format(time.RFC3339))
	}
}

// armOwnerBackstop arms the backstop of owner, the owner of issue's step, the issue's own architect
// (record.OwnerClaim), where the release left its claim released: the owner's step waits on it,
// and nothing else wakes a released owner whose step's notices reached no turn. Its fire tells the
// owner the step and wakes it only where the owner is silent by the rule the periodic pass reads,
// and arms it again otherwise (workflow's ownerBackstopFired), so an owner whose report explains
// its wait is not woken for nothing. A claim with an open resume gets none, as a worker's does not.
func (r *outbox) armOwnerBackstop(ctx context.Context, issue string, owner claim.Token) error {
	released, err := r.trees.ReleasedClaimsIn(ctx, r.project, issue)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(released, func(c supervise.Claim) bool { return c.Token == owner }) {
		return nil
	}
	return r.armReleasedBackstop(ctx, issue, owner, claim.RoleArchitect,
		"wake: the release of an issue's pod arms no backstop: a wake is already bringing the owner of its step back",
		"wake: the release of an issue's pod arms the backstop of the owner of its step")
}

// armReleasedBackstop arms the backstop of issue's claim token, which holds role, due
// backstop_minutes after the outbox's now, and logs armedLine; where a wake is already bringing
// that claim back (an open resume of it, which refuses a second wake), it arms none and logs
// resumedLine. It is the one arm of a released claim's backstop, a phase worker's (armBackstops)
// and an owner's (armOwnerBackstop).
func (r *outbox) armReleasedBackstop(ctx context.Context, issue string, token claim.Token, role claim.Role, resumedLine, armedLine string) error {
	if _, _, open, err := r.trees.OpenPodResume(ctx, r.project, issue, token); err != nil || open {
		if open {
			r.log.Info(resumedLine, "issue", issue, "role", role)
		}
		return err
	}
	armed := r.now().UTC()
	due := armed.Add(r.backstop)
	r.log.Info(armedLine, "issue", issue, "role", role, "claim", token, "due", due.Format(time.RFC3339))
	return r.trees.ArmPodBackstop(ctx, store.PodWakeBackstop{Project: r.project, Issue: issue,
		Claim: token, Role: role, ArmedAt: armed, DueAt: due})
}

// keptRetroOwner is the owner's claim (record.OwnerClaim) where the open retro after issue's close
// is the owner's (workflow.RetroBackstopTarget), "" where it is not or the read fails, which is
// logged: the claim whose backstop an issue's close keeps (forgetIdleRelease).
func (r *outbox) keptRetroOwner(ctx context.Context, issue string) claim.Token {
	if r.pool == nil || r.records == nil {
		return ""
	}
	kept, err := store.ReadOnly(ctx, r.pool, "read the owner of the open retro after an issue's close",
		func(ctx context.Context, tx pgx.Tx) (claim.Token, error) {
			stored, err := r.records.Issue(ctx, tx, issue)
			if err != nil || stored == nil {
				return "", err
			}
			return workflow.RetroBackstopTarget(ctx, r.records, tx, *stored)
		})
	if err != nil {
		r.log.Warn("wake: could not read the owner of an open retro after a close; every backstop of the issue goes", "issue", issue, "error", err)
		return ""
	}
	return kept
}
