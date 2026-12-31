package core

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// HeldClaim is the place in an answer of an issue's claim, and that of the state of its holder where
// the answer tells it.
type HeldClaim struct {
	Claim    **model.IssueClaim        `json:"-" dispatch:"private"`
	Liveness *model.IssueClaimLiveness `json:"-" dispatch:"private"`
}

// HideClaimHolders leaves out of the claims of an answer what the request's viewer may not be told of
// their holders, with one question for all of them. Where that is not read, it hides every holder and
// returns the error.
func HideClaimHolders(ctx context.Context, q Queryer, now time.Time, held ...HeldClaim) error {
	viewer, hides := viewerHidingAgents(ctx)
	if !hides {
		return nil
	}
	var agents []string
	for _, place := range held {
		agents = append(agents, claimAgents(*place.Claim)...)
	}
	if len(agents) == 0 {
		return nil
	}
	slices.Sort(agents)
	sight, err := ReadAgentSight(asof.WithoutCut(ctx), q, viewer, slices.Compact(agents))
	for _, place := range held {
		claim := *place.Claim
		if claim == nil {
			continue
		}
		if place.Liveness != nil && sight.HidesActor(claim.Actor) {
			*place.Liveness = livenessOfHidden(*place.Liveness, now)
		}
		*place.Claim = claimShownTo(claim, sight)
	}
	return err
}

// HideListedClaimHolders is HideClaimHolders for the rows of an issue list.
func HideListedClaimHolders(ctx context.Context, q Queryer, now time.Time, issues []displaymodel.IssueSummary) error {
	if _, hides := viewerHidingAgents(ctx); !hides {
		return nil
	}
	held := make([]HeldClaim, len(issues))
	for index := range issues {
		held[index] = HeldClaim{Claim: &issues[index].Claim, Liveness: issues[index].ClaimLiveness}
	}
	return HideClaimHolders(ctx, q, now, held...)
}

// HideWrittenClaimHolders is HideClaimHolders for the reply of a write that has been committed, which
// answers without the holders where what the viewer may be told of them is not read.
func HideWrittenClaimHolders(ctx context.Context, q Queryer, held ...HeldClaim) {
	if err := HideClaimHolders(ctx, q, time.Time{}, held...); err != nil {
		slog.WarnContext(ctx, "dispatch: omit unverified claim holders from a write reply", "route", RouteName(ctx), "error", err)
	}
}

// HideClaimants takes from the reaches of asks each session that claimed an issue and that the
// request's viewer may not be told of, with one question for all of them.
func HideClaimants(ctx context.Context, q Queryer, reaches ...*asks.Reach) error {
	viewer, hides := viewerHidingAgents(ctx)
	if !hides {
		return nil
	}
	var agents []string
	for _, reach := range reaches {
		if reach.Claimant != nil {
			agents = append(agents, reach.Claimant.ID)
		}
	}
	if len(agents) == 0 {
		return nil
	}
	slices.Sort(agents)
	sight, err := ReadAgentSight(asof.WithoutCut(ctx), q, viewer, slices.Compact(agents))
	if err != nil {
		return err
	}
	for _, reach := range reaches {
		if reach.Claimant != nil && sight.HidesActor(*reach.Claimant) {
			reach.Claimant = nil
		}
	}
	return nil
}

func viewerHidingAgents(ctx context.Context) (model.Viewer, bool) {
	viewer, read := newestViewer(ctx)
	if !read {
		viewer, read = ViewerFrom(ctx)
	}
	return viewer, read && !access.SeesEveryRow(viewer)
}

func claimAgents(claim *model.IssueClaim) []string {
	var agents []string
	if claim == nil {
		return agents
	}
	if claim.Actor.Kind == "session" {
		agents = append(agents, claim.Actor.ID)
	}
	if act := claim.Actor.Act; act != nil && act.Session != "" {
		agents = append(agents, act.Session)
	}
	return agents
}

func claimShownTo(claim *model.IssueClaim, sight AgentSight) *model.IssueClaim {
	if claim == nil {
		return nil
	}
	shown, holder := *claim, claim.Actor
	if sight.HidesActor(holder) {
		shown.Actor = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
		return &shown
	}
	hidesPlace := holder.Origin != nil && slices.ContainsFunc(claimAgents(claim), sight.HidesConversation)
	hidesAct := holder.Act != nil && holder.Act.Session != "" && sight.Hides(holder.Act.Session)
	if !hidesPlace && !hidesAct {
		return claim
	}
	shown.Actor.Origin = nil
	if hidesAct {
		act := *holder.Act
		act.Session, act.SessionProven = contracts.DispatchHiddenWorkflowActorID, false
		shown.Actor.Act = &act
	}
	return &shown
}

func livenessOfHidden(liveness model.IssueClaimLiveness, now time.Time) model.IssueClaimLiveness {
	switch {
	case liveness.HolderState == nil:
		return liveness
	case *liveness.HolderState == envoy.StateGone, liveness.TakeableAt != nil && now.After(*liveness.TakeableAt):
		return model.IssueClaimLiveness{HolderState: new(envoy.StateGone), TakeableAt: new(now.UTC())}
	}
	return model.IssueClaimLiveness{HolderState: new(model.ClaimHolderUnknown)}
}
