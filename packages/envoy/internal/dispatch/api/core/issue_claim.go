package core

import (
	"context"
	"encoding/json"

	"fmt"
	"net/http"
	"slices"

	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func ClaimHolder(actor model.Actor, liveTitle string) string {
	if actor.Kind != "session" {
		return actor.Kind + " " + actor.ID
	}
	title := strings.TrimSpace(liveTitle)
	if title == "" && actor.Origin != nil {
		title = strings.TrimSpace(actor.Origin.SessionTitle)
	}
	if title == "" {
		return "session " + actor.ID
	}
	return "session " + actor.ID + " (" + title + ")"
}

// ClaimHolderFor is ClaimHolder in an answer to viewer, without the title of a session that the list of agents does not show them.
func (s *Server) ClaimHolderFor(ctx context.Context, q Queryer, viewer model.Viewer, holder model.Actor, liveTitle string) string {
	if holder.Kind == "session" && !s.seesHolder(ctx, q, viewer, holder.ID) {
		holder.Origin, liveTitle = nil, ""
	}
	return ClaimHolder(holder, liveTitle)
}

// ClaimHolderInAnswer is ClaimHolderFor the caller of r, whose handler holds no transaction open.
func (s *Server) ClaimHolderInAnswer(r *http.Request, holder model.Actor, liveTitle string) string {
	if !s.callerSeesHolder(r, holder) {
		holder.Origin, liveTitle = nil, ""
	}
	return ClaimHolder(holder, liveTitle)
}

func (s *Server) callerSeesHolder(r *http.Request, holder model.Actor) bool {
	if holder.Kind != "session" {
		return true
	}
	r, viewer, resolved, err := s.RequestViewerOf(r)
	if err != nil {
		s.logUnjudgedHolder(r.Context(), err)
		return false
	}
	return !resolved || s.seesHolder(r.Context(), s.Database(), viewer, holder.ID)
}

func (s *Server) seesHolder(ctx context.Context, q Queryer, viewer model.Viewer, session string) bool {
	seen, err := s.ProjectVisibleSessions(ctx, q, []string{session}, viewer)
	if err != nil {
		s.logUnjudgedHolder(ctx, err)
	}
	return seen[session]
}

func (s *Server) logUnjudgedHolder(ctx context.Context, err error) {
	s.Log().WarnContext(ctx, "dispatch: the refusal of a claim leaves without its holder's title and state, since it could not be read whether its caller sees that agent",
		append([]any{"operation", RouteName(ctx)}, apirefusal.LogFields(err)...)...)
}

var HolderRefusals = []apicode.Code{apicode.IssueClaimed, apicode.ClaimContended}

func (s *Server) withoutHiddenHolder(r *http.Request, body []byte) ([]byte, error) {
	var refused struct {
		Code  string            `json:"code"`
		Claim *model.IssueClaim `json:"claim"`
	}
	if json.Unmarshal(body, &refused) != nil || refused.Claim == nil ||
		!slices.ContainsFunc(HolderRefusals, func(code apicode.Code) bool { return code.Name() == refused.Code }) ||
		s.callerSeesHolder(r, refused.Claim.Actor) {
		return body, nil
	}
	body, err := replaceMember(body, "error", func([]byte) ([]byte, error) { return json.Marshal(keptRefusalText) })
	if err != nil {
		return nil, err
	}
	return apirefusal.RestatedProblem(body)
}

type ClaimConflict struct {
	Claim      model.IssueClaim `json:"-" dispatch:"private"`
	LiveTitle  string           `json:"-" dispatch:"private"`
	State      string           `json:"-" dispatch:"private"`
	LastSeen   time.Time        `json:"-" dispatch:"private"`
	TakeableAt time.Time        `json:"-" dispatch:"private"`
	Forcible   bool             `json:"-" dispatch:"private"`
}

func (c *ClaimConflict) Error() string {
	return c.said(false)
}

func (c *ClaimConflict) said(holderHidden bool) string {
	holder, at := ClaimHolder(c.Claim.Actor, c.LiveTitle), c.Claim.At.UTC().Format(time.RFC3339)
	alternative := "or any human can"
	if c.Forcible {
		alternative = "or a human can force the claim"
	}
	if c.Claim.Actor.Kind != "session" {
		return fmt.Sprintf("%s claimed this issue at %s; ask %s to release it, %s",
			holder, at, c.Claim.Actor.ID, alternative)
	}
	if holderHidden {
		return fmt.Sprintf("session %s claimed this issue at %s and still holds it; ask that session to release it, %s",
			c.Claim.Actor.ID, at, alternative)
	}
	switch {
	case c.State == envoy.StateUnresponsive && c.LastSeen.IsZero():
		return fmt.Sprintf(
			"%s claimed this issue at %s and is unresponsive, not gone; ask that session to release it, %s",
			holder, at, alternative,
		)
	case c.State == envoy.StateUnresponsive:
		return fmt.Sprintf(
			"%s claimed this issue at %s and is unresponsive since %s, not gone: it keeps the claim until %s; "+
				"ask that session to release it, %s",
			holder, at,
			c.LastSeen.UTC().Format(time.RFC3339), c.TakeableAt.UTC().Format(time.RFC3339), alternative,
		)
	}
	return fmt.Sprintf(
		"%s claimed this issue at %s and is still running; ask that session to release it, %s",
		holder, at, alternative,
	)
}

type IssueClaimedError struct {
	Claim *model.IssueClaim `json:"claim"`
	Code  string            `json:"code"`
	Error string            `json:"error"`
}

type claimTakeability struct {
	LastSeen   time.Time `json:"-" dispatch:"private"`
	TakeableAt time.Time `json:"-" dispatch:"private"`
	Takeable   bool      `json:"-" dispatch:"private"`
}

func JudgeClaim(state string, lastSeenMilli int64, now time.Time) claimTakeability {
	var judged claimTakeability
	if lastSeenMilli > 0 {
		judged.LastSeen = time.UnixMilli(lastSeenMilli).UTC()
	}
	switch state {
	case envoy.StateGone:
		judged.Takeable, judged.TakeableAt = true, now.UTC()
	case envoy.StateUnresponsive:
		if judged.LastSeen.IsZero() {
			break
		}
		judged.TakeableAt = judged.LastSeen.Add(contracts.IssueClaimUnresponsiveGrace)
		judged.Takeable = now.After(judged.TakeableAt)
	}
	return judged
}

type ClaimAnswer struct {
	model.Issue
	LegionManagedStatus *bool `json:"legion_managed_status,omitempty"`
}
