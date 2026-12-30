package core

import (
	"context"
	"errors"
	"fmt"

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

type ClaimConflict struct {
	Claim      model.IssueClaim `json:"-" dispatch:"private"`
	liveTitle  string
	state      string
	lastSeen   time.Time
	takeableAt time.Time
	forcible   bool
}

func (c *ClaimConflict) Error() string {
	at := c.Claim.At.UTC().Format(time.RFC3339)
	alternative := "or any human can"
	if c.forcible {
		alternative = "or a human can force the claim"
	}
	if c.Claim.Actor.Kind != "session" {
		return fmt.Sprintf("%s claimed this issue at %s; ask %s to release it, %s",
			ClaimHolder(c.Claim.Actor, ""), at, c.Claim.Actor.ID, alternative)
	}
	switch {
	case c.state == envoy.StateUnresponsive && c.lastSeen.IsZero():
		return fmt.Sprintf(
			"%s claimed this issue at %s and is unresponsive, not gone; ask that session to release it, %s",
			ClaimHolder(c.Claim.Actor, c.liveTitle), at, alternative,
		)
	case c.state == envoy.StateUnresponsive:
		return fmt.Sprintf(
			"%s claimed this issue at %s and is unresponsive since %s, not gone: it keeps the claim until %s; "+
				"ask that session to release it, %s",
			ClaimHolder(c.Claim.Actor, c.liveTitle), at,
			c.lastSeen.UTC().Format(time.RFC3339), c.takeableAt.UTC().Format(time.RFC3339), alternative,
		)
	}
	return fmt.Sprintf(
		"%s claimed this issue at %s and is still running; ask that session to release it, %s",
		ClaimHolder(c.Claim.Actor, c.liveTitle), at, alternative,
	)
}

type holderLiveness struct {
	fetched bool
	holder  *envoy.Session
}

var ErrHolderUnjudged = errors.New("claim holder was not covered by the liveness snapshot")

func (s *Server) FetchHolderLiveness(ctx context.Context, holder model.IssueClaim) (holderLiveness, error) {
	if s.Deps.Envoy == nil {
		return holderLiveness{}, Errorf(apicode.EnvoyUnavailable,
			"ENVOY_URL is not configured, so Dispatch cannot tell whether %s is still working", ClaimHolder(holder.Actor, ""))
	}
	session, err := s.Deps.Envoy.Session(ctx, holder.Actor.ID)
	if errors.Is(err, envoy.ErrNotFound) {
		return holderLiveness{fetched: true}, nil
	}
	if err != nil {
		if errors.Is(err, envoy.ErrUnavailable) {
			return holderLiveness{}, Errorf(apicode.EnvoyUnavailable, "%s", err.Error())
		}
		return holderLiveness{}, err
	}
	return holderLiveness{fetched: true, holder: &session}, nil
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
		return &ClaimConflict{Claim: *current, forcible: rule.Forcible}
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
	return &ClaimConflict{
		Claim: *current, liveTitle: holder.Title, state: holder.State,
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

const updateIssueClaim = `update issues set claimed_by = $2,
	claimed_at = case when $2::jsonb is not null then coalesce($3::timestamptz, now()) end,
	updated_at = greatest(updated_at, coalesce($3::timestamptz, now()))
	where key = $1 returning key, claimed_by, claimed_at, updated_at`

const insertIssueClaimMarkOwner = `insert into issue_claim_mark_owners (key, claimed_by, claimed_at, mark_owner)`

const replaceIssueClaimMarkOwner = `on conflict (key) do update set
	claimed_by = excluded.claimed_by, claimed_at = excluded.claimed_at, mark_owner = excluded.mark_owner`

const RenewIssueClaimMarkOwner = insertIssueClaimMarkOwner + `
	select key, claimed_by, claimed_at, $2 from issues where key = $1 for no key update
	` + replaceIssueClaimMarkOwner

func IssueClaimStatement(key string, holder *model.Actor, at time.Time, markOwner *string) (string, []any, error) {
	var timestamp *time.Time
	if !at.IsZero() {
		timestamp = &at
	}
	const written = `with written as (` + updateIssueClaim + `), recorded as (`
	const result = `) select updated_at from written`
	if holder == nil {
		return written + `delete from issue_claim_mark_owners m using written where m.key = written.key` + result,
			[]any{key, nil, timestamp}, nil
	}
	actor, err := EncodeJSON(*holder)
	if err != nil {
		return "", nil, err
	}
	return written + insertIssueClaimMarkOwner + `
		select key, claimed_by, claimed_at, $4 from written
		` + replaceIssueClaimMarkOwner + result, []any{key, actor, timestamp, markOwner}, nil
}

func writeIssueClaim(ctx context.Context, tx pgx.Tx, key string, holder *model.Actor) error {
	sql, args, err := IssueClaimStatement(key, holder, time.Time{}, nil)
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
