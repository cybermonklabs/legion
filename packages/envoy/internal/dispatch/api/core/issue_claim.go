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
	alternative := "or any human can"
	if c.forcible {
		alternative = "or a human can force the claim"
	}
	if c.claim.Actor.Kind != "session" {
		return fmt.Sprintf("%s claimed this issue at %s; ask %s to release it, %s",
			ClaimHolder(c.claim.Actor, ""), at, c.claim.Actor.ID, alternative)
	}
	switch {
	case c.state == envoy.StateUnresponsive && c.lastSeen.IsZero():
		return fmt.Sprintf(
			"%s claimed this issue at %s and is unresponsive, not gone; ask that session to release it, %s",
			ClaimHolder(c.claim.Actor, c.liveTitle), at, alternative,
		)
	case c.state == envoy.StateUnresponsive:
		return fmt.Sprintf(
			"%s claimed this issue at %s and is unresponsive since %s, not gone: it keeps the claim until %s; "+
				"ask that session to release it, %s",
			ClaimHolder(c.claim.Actor, c.liveTitle), at,
			c.lastSeen.UTC().Format(time.RFC3339), c.takeableAt.UTC().Format(time.RFC3339), alternative,
		)
	}
	return fmt.Sprintf(
		"%s claimed this issue at %s and is still running; ask that session to release it, %s",
		ClaimHolder(c.claim.Actor, c.liveTitle), at, alternative,
	)
}

type IssueClaimedError struct {
	Claim *model.IssueClaim `json:"claim"`
	Code  string            `json:"code"`
	Error string            `json:"error"`
}

const hiddenHolder = "a session that you may not see"

// claimRefusalShown writes the refusal of a claim or of a release as its caller may read it. Where the
// caller may not be told of the holder, the refusal still says that the issue is claimed, since when,
// and who can free it.
func (s *Server) claimRefusalShown(r *http.Request, encoded []byte) []byte {
	if !bytes.Contains(encoded, []byte(`"claim":{`)) {
		return encoded
	}
	var refusal struct {
		Claim model.IssueClaim `json:"claim"`
		Error string           `json:"error"`
	}
	claimAt, claimEnd, claimed := TopLevelMember(encoded, "claim")
	errorAt, errorEnd, worded := TopLevelMember(encoded, "error")
	if !claimed || !worded || json.Unmarshal(encoded, &refusal) != nil {
		return encoded
	}
	agents, err := contracts.FindDispatchAgents(encoded[claimAt:claimEnd])
	if err != nil {
		return encoded
	}
	var named []string
	agents.Hide(func(agent contracts.DispatchWorkflowActor) bool {
		named = append(named, agent.ID)
		return false
	})
	if len(named) == 0 {
		return encoded
	}
	sight := s.requestAgentSight(r, named)
	claim, _ := agents.Hide(func(agent contracts.DispatchWorkflowActor) bool { return sight.Hides(agent.ID) })
	sentence, holder := refusal.Error, refusal.Claim.Actor
	switch {
	case holder.Kind == "session" && sight.Hides(holder.ID):
		sentence = hiddenHolder + claimWithoutLiveness(claimSaid(sentence))
	case slices.ContainsFunc(named, sight.HidesTitle):
		if holder.Kind == "session" {
			sentence = "session " + holder.ID + claimSaid(sentence)
		}
		claim = claimWithoutOrigin(claim)
	default:
		return encoded
	}
	text, _ := json.Marshal(sentence)
	return withChanges(encoded, []textChange{{textSpan{claimAt, claimEnd}, claim}, {textSpan{errorAt, errorEnd}, text}})
}

// claimSaid is what a claim refusal says after it named the holder, whose title can hold any words.
func claimSaid(sentence string) string {
	at := max(strings.LastIndex(sentence, " claimed this issue at "), strings.LastIndex(sentence, " holds the claim on "))
	if at < 0 {
		return " holds the claim"
	}
	return sentence[at:]
}

func claimWithoutLiveness(said string) string {
	claimed, rest, live := strings.Cut(said, " and is ")
	alternative := strings.LastIndex(rest, ", or ")
	if !live || alternative < 0 {
		return said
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
	if sight.Hides(holder.ID) {
		return Errorf(apicode.EnvoyUnavailable,
			"Dispatch could not reach the Envoy listener, so it cannot tell whether %s is still working", hiddenHolder)
	}
	if sight.HidesTitle(holder.ID) {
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
	eventType string, key string, actor model.Actor, after model.Issue,
	previous *model.IssueClaim, reason string, ancestors []string,
) model.Event {
	return IssueOwner(key).Event(eventType, actor, model.IssueClaimEventPayload{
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
