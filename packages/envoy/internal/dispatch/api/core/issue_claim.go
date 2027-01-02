package core

import (
	"context"
	"encoding/json"

	"fmt"
	"net/http"
	"slices"

	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// ClaimHolderFor is ClaimHolder in an answer to viewer, without the title of a session of which they are told nothing
// (ListenerVisibleSessions).
func (s *Server) ClaimHolderFor(ctx context.Context, q Queryer, viewer model.Viewer, holder model.Actor, liveTitle string) string {
	if holder.Kind == "session" && !s.ToldOfHolder(ctx, q, viewer, holder.ID) {
		holder, liveTitle = hiddenHolder(viewer, holder), ""
	}
	return ClaimHolder(holder, liveTitle)
}

// ClaimHolderInAnswer is ClaimHolderFor the caller of r, whose handler holds no transaction open.
func (s *Server) ClaimHolderInAnswer(r *http.Request, holder model.Actor, liveTitle string) string {
	holder, hidden := s.holderInAnswer(r, holder)
	if hidden {
		liveTitle = ""
	}
	return ClaimHolder(holder, liveTitle)
}

func hiddenHolder(viewer model.Viewer, holder model.Actor) model.Actor {
	kind, id := ActorToldTo(viewer, holder.Kind, holder.ID)
	return model.Actor{Kind: kind, ID: id}
}

func (s *Server) holderInAnswer(r *http.Request, holder model.Actor) (told model.Actor, hidden bool) {
	if holder.Kind != "session" {
		return holder, false
	}
	r, viewer, resolved, err := s.RequestViewerOf(r)
	if err != nil {
		s.logUnjudgedHolder(r.Context(), err)
		return hiddenHolder(viewer, holder), true
	}
	if !resolved || s.ToldOfHolder(r.Context(), s.Database(), viewer, holder.ID) {
		return holder, false
	}
	return hiddenHolder(viewer, holder), true
}

// ToldOfHolder is whether viewer is told what the listener says of session. Where that cannot be read, they are not.
func (s *Server) ToldOfHolder(ctx context.Context, q Queryer, viewer model.Viewer, session string) bool {
	if namesHiddenDaemon(viewer, session) {
		return false
	}
	told, err := s.ListenerVisibleSessions(ctx, q, []string{session}, viewer)
	if err != nil {
		s.logUnjudgedHolder(ctx, err)
	}
	return told[session]
}

func (s *Server) logUnjudgedHolder(ctx context.Context, err error) {
	if store.EndedByClient(ctx, err) {
		return
	}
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
		!slices.ContainsFunc(HolderRefusals, func(code apicode.Code) bool { return code.Name() == refused.Code }) {
		return body, nil
	}
	if _, hidden := s.holderInAnswer(r, refused.Claim.Actor); !hidden {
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
	return c.said(c.Claim.Actor, false)
}

func (c *ClaimConflict) said(by model.Actor, hidden bool) string {
	holder, at := ClaimHolder(by, c.LiveTitle), c.Claim.At.UTC().Format(time.RFC3339)
	alternative := "or any human can"
	if c.Forcible {
		alternative = "or a human can force the claim"
	}
	if by.Kind == "system" {
		return fmt.Sprintf("%s claimed this issue at %s; %s", holder, at, strings.TrimPrefix(alternative, "or "))
	}
	if by.Kind != "session" {
		return fmt.Sprintf("%s claimed this issue at %s; ask %s to release it, %s",
			holder, at, by.ID, alternative)
	}
	if hidden {
		return fmt.Sprintf("session %s claimed this issue at %s and still holds it; ask that session to release it, %s",
			by.ID, at, alternative)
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
