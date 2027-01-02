package workkit

import (
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

func HiddenHolder(viewer model.Viewer, holder model.Actor) model.Actor {
	kind, id := sightkit.ActorToldTo(viewer, holder.Kind, holder.ID)
	return model.Actor{Kind: kind, ID: id}
}

var HolderRefusals = []apicode.Code{apicode.IssueClaimed, apicode.ClaimContended}

type ClaimConflict struct {
	Claim      model.IssueClaim `json:"-" dispatch:"private"`
	LiveTitle  string           `json:"-" dispatch:"private"`
	State      string           `json:"-" dispatch:"private"`
	LastSeen   time.Time        `json:"-" dispatch:"private"`
	TakeableAt time.Time        `json:"-" dispatch:"private"`
	Forcible   bool             `json:"-" dispatch:"private"`
}

func (c *ClaimConflict) Error() string {
	return c.Said(c.Claim.Actor, false)
}

func (c *ClaimConflict) Said(by model.Actor, hidden bool) string {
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

type ClaimTakeability struct {
	LastSeen   time.Time `json:"-" dispatch:"private"`
	TakeableAt time.Time `json:"-" dispatch:"private"`
	Takeable   bool      `json:"-" dispatch:"private"`
}

func JudgeClaim(state string, lastSeenMilli int64, now time.Time) ClaimTakeability {
	var judged ClaimTakeability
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
