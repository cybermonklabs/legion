package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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

const (
	claimedWords     = " claimed this issue at "
	livenessWords    = " and is "
	alternativeWords = ", or "

	// HoldsClaimWords stands between the holder and the issue in the refusal of a contended claim.
	HoldsClaimWords = " holds the claim on "
)

type claimConflict struct {
	claim      model.IssueClaim
	liveTitle  string
	state      string
	lastSeen   time.Time
	takeableAt time.Time
	forcible   bool
}

func (c *claimConflict) Error() string {
	at := c.claim.At.UTC().Format(time.RFC3339)
	alternative := alternativeWords + "any human can"
	if c.forcible {
		alternative = alternativeWords + "a human can force the claim"
	}
	if c.claim.Actor.Kind != "session" {
		return ClaimHolder(c.claim.Actor, "") + claimedWords + at + "; ask " + c.claim.Actor.ID + " to release it" + alternative
	}
	liveness := "still running"
	switch {
	case c.state == envoy.StateUnresponsive && c.lastSeen.IsZero():
		liveness = "unresponsive, not gone"
	case c.state == envoy.StateUnresponsive:
		liveness = fmt.Sprintf("unresponsive since %s, not gone: it keeps the claim until %s",
			c.lastSeen.UTC().Format(time.RFC3339), c.takeableAt.UTC().Format(time.RFC3339))
	}
	return ClaimHolder(c.claim.Actor, c.liveTitle) + claimedWords + at + livenessWords + liveness +
		"; ask that session to release it" + alternative
}

type IssueClaimedError struct {
	Claim *model.IssueClaim `json:"claim"`
	Code  string            `json:"code"`
	Error string            `json:"error"`
}

const hiddenHolder = "a session that you may not see"

func (s *Server) claimRefusalShown(r *http.Request, encoded []byte) []byte {
	claimAt, claimEnd, claimed := TopLevelMember(encoded, "claim")
	errorAt, errorEnd, worded := TopLevelMember(encoded, "error")
	if !claimed || !worded || bytes.Equal(encoded[claimAt:claimEnd], []byte("null")) {
		return encoded
	}
	tells := func(claim []byte, sentence string) []byte {
		text, _ := json.Marshal(sentence)
		return withChanges(encoded, []textChange{{textSpan{claimAt, claimEnd}, claim}, {textSpan{errorAt, errorEnd}, text}})
	}
	var refusal struct {
		Claim model.IssueClaim `json:"claim"`
		Error string           `json:"error"`
	}
	agents, err := contracts.FindDispatchAgents(encoded[claimAt:claimEnd])
	if err = errors.Join(err, json.Unmarshal(encoded, &refusal)); err != nil {
		slog.Error("dispatch: a claim's refusal names no holder, since it was not read", "error", err)
		return tells([]byte("null"), hiddenHolder+" holds the claim")
	}
	var named []string
	_, unread := agents.Hide(func(agent contracts.DispatchWorkflowActor) bool {
		named = append(named, agent.ID)
		return false
	})
	if len(named) == 0 && !unread {
		return encoded
	}
	sight, holder := s.requestAgentSight(r, named), refusal.Claim.Actor
	holderHidden := sight.HidesActor(holder)
	claim, _ := agents.Hide(func(agent contracts.DispatchWorkflowActor) bool {
		if agent.Alone {
			return sight.Hides(agent.ID)
		}
		return holderHidden
	})
	switch {
	case holderHidden:
		return tells(claim, hiddenHolder+claimWithoutLiveness(claimSaid(refusal.Error)))
	case holder.Kind == "session" && sight.HidesConversation(holder.ID):
		return tells(claimWithoutOrigin(claim), "session "+holder.ID+claimSaid(refusal.Error))
	case slices.ContainsFunc(named, sight.HidesConversation):
		return tells(claimWithoutOrigin(claim), refusal.Error)
	}
	return encoded
}

func claimSaid(sentence string) string {
	at := max(strings.LastIndex(sentence, claimedWords), strings.LastIndex(sentence, HoldsClaimWords))
	if at < 0 {
		return " holds the claim"
	}
	return sentence[at:]
}

func claimWithoutLiveness(said string) string {
	claimed, rest, live := strings.Cut(said, livenessWords)
	if !live {
		return said
	}
	alternative := strings.LastIndex(rest, alternativeWords)
	if alternative < 0 {
		return claimed
	}
	return claimed + "; it can release the claim" + rest[alternative:]
}

func claimWithoutOrigin(encoded []byte) []byte {
	var claim model.IssueClaim
	if json.Unmarshal(encoded, &claim) != nil {
		return []byte("null")
	}
	claim.Actor.Origin = nil
	shown, _ := json.Marshal(claim)
	return shown
}

type holderLiveness struct {
	fetched bool
	holder  *envoy.Session
}

var ErrHolderUnjudged = errors.New("claim holder was not covered by the liveness snapshot")

func (s *Server) FetchHolderLiveness(ctx context.Context, q Queryer, viewer model.Viewer, holder model.IssueClaim) (holderLiveness, error) {
	if s.Deps.Envoy == nil {
		return holderLiveness{}, holderUnread(ctx, q, viewer, holder.Actor, func(name string) string {
			return "ENVOY_URL is not configured, so Dispatch cannot tell whether " + name + " is still working"
		})
	}
	session, err := s.Deps.Envoy.Session(ctx, holder.Actor.ID)
	if errors.Is(err, envoy.ErrNotFound) {
		return holderLiveness{fetched: true}, nil
	}
	if err != nil {
		if errors.Is(err, envoy.ErrUnavailable) {
			return holderLiveness{}, holderUnread(ctx, q, viewer, holder.Actor, func(string) string { return err.Error() })
		}
		return holderLiveness{}, err
	}
	return holderLiveness{fetched: true, holder: &session}, nil
}

func holderUnread(ctx context.Context, q Queryer, viewer model.Viewer, holder model.Actor, words func(name string) string) error {
	sight, err := ReadAgentSight(ctx, q, viewer, []string{holder.ID})
	if err != nil {
		slog.Warn("dispatch: a claim's refusal names no holder", "error", err)
	}
	if sight.HidesActor(holder) {
		return Errorf(apicode.EnvoyUnavailable,
			"Dispatch could not reach the Envoy listener, so it cannot tell whether %s is still working", hiddenHolder)
	}
	if sight.HidesConversation(holder.ID) {
		holder.Origin = nil
	}
	return Errorf(apicode.EnvoyUnavailable, "%s", words(ClaimHolder(holder, "")))
}

type PersonRule struct {
	Override bool `json:"-" dispatch:"private"`
	Forcible bool `json:"-" dispatch:"private"`
}

type Judgement struct {
	Holder *model.IssueClaim `json:"-" dispatch:"private"`
	Live   holderLiveness    `json:"-" dispatch:"private"`
}

func ClaimBlockedBy(
	current *model.IssueClaim, actor model.Actor, rule PersonRule, judged Judgement, now time.Time,
) error {
	if judged.Live.fetched && !sameHolder(judged.Holder, current) {
		return ErrHolderUnjudged
	}
	if current == nil || current.Actor.SameAs(actor) {
		return nil
	}
	if rule.Override {
		return nil
	}
	if current.Actor.Kind != "session" {
		return &claimConflict{claim: *current, forcible: rule.Forcible}
	}
	if !judged.Live.fetched {
		return ErrHolderUnjudged
	}
	if judged.Live.holder == nil {
		return nil
	}
	holder := *judged.Live.holder
	taking := judgeClaim(holder.State, holder.LastSeen, now)
	if taking.takeable {
		return nil
	}
	return &claimConflict{
		claim: *current, liveTitle: holder.Title, state: holder.State,
		lastSeen: taking.lastSeen, takeableAt: taking.takeableAt, forcible: rule.Forcible,
	}
}

type claimTakeability struct {
	lastSeen   time.Time
	takeableAt time.Time
	takeable   bool
}

func judgeClaim(state string, lastSeenMilli int64, now time.Time) claimTakeability {
	var judged claimTakeability
	if lastSeenMilli > 0 {
		judged.lastSeen = time.UnixMilli(lastSeenMilli).UTC()
	}
	switch state {
	case envoy.StateGone:
		judged.takeable, judged.takeableAt = true, now.UTC()
	case envoy.StateUnresponsive:
		if judged.lastSeen.IsZero() {
			break
		}
		judged.takeableAt = judged.lastSeen.Add(contracts.IssueClaimUnresponsiveGrace)
		judged.takeable = now.After(judged.takeableAt)
	}
	return judged
}

func sameHolder(left, right *model.IssueClaim) bool {
	if left == nil || right == nil {
		return left == right
	}
	return left.Actor.SameAs(right.Actor)
}

const issueClaimedNow = "greatest(updated_at, now())"

func IssueClaimStatement(key string, holder *model.Actor, at time.Time) (string, []any, error) {
	var actor any
	claimedAt := "null"
	if holder != nil {
		encoded, err := EncodeJSON(*holder)
		if err != nil {
			return "", nil, err
		}
		actor, claimedAt = encoded, "now()"
	}
	updated := issueClaimedNow
	args := []any{key, actor}
	if !at.IsZero() {
		updated, args = "greatest(updated_at, $3)", append(args, at)
		if holder != nil {
			claimedAt = "$3"
		}
	}
	return `update issues set claimed_by = $2, claimed_at = ` + claimedAt + `, updated_at = ` + updated +
		` where key = $1 returning updated_at`, args, nil
}

func writeIssueClaim(ctx context.Context, tx pgx.Tx, key string, holder *model.Actor) error {
	sql, args, err := IssueClaimStatement(key, holder, time.Time{})
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, sql, args...)
	return err
}

func ClaimEvent(
	kind model.EventPayload[model.IssueClaimEventPayload], key string, actor model.Actor, after model.Issue,
	previous *model.IssueClaim, reason string, ancestors []string,
) model.Event {
	return kind.New(IssueOwner(key).Event("", actor, nil), actor, model.IssueClaimEventPayload{
		Key:          key,
		Status:       after.Status,
		Repo:         after.Repo,
		ResolvedRepo: after.ResolvedRepo,
		Claim:        after.Claim,
		Previous:     previous,
		Reason:       reason,
		Ancestors:    ancestors,
	})
}

type ClaimAnswer struct {
	model.Issue
	LegionManagedStatus *bool `json:"legion_managed_status,omitempty"`
}
