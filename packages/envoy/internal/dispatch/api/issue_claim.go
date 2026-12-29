package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/marks"
)

func claimHolder(actor model.Actor, liveTitle string) string {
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
	// withheld is set for a caller who may not see the holder's current fields.
	withheld bool
}

func (c *claimConflict) Error() string {
	at := c.claim.At.UTC().Format(time.RFC3339)
	alternative := "or any human can"
	if c.forcible {
		alternative = "or a human can force the claim"
	}
	if c.claim.Actor.Kind != "session" {
		return fmt.Sprintf("%s claimed this issue at %s; ask %s to release it, %s",
			claimHolder(c.claim.Actor, ""), at, c.claim.Actor.ID, alternative)
	}
	switch {
	case c.withheld:
		return fmt.Sprintf("%s claimed this issue at %s and keeps the claim; ask that session to release it, %s",
			claimHolder(c.claim.Actor, ""), at, alternative)
	case c.state == envoy.StateSuspended:
		return fmt.Sprintf("%s claimed this issue at %s and is suspended; ask that session to release it, %s",
			claimHolder(c.claim.Actor, ""), at, alternative)
	case c.state == envoy.StateUnresponsive && c.lastSeen.IsZero():
		return fmt.Sprintf(
			"%s claimed this issue at %s and is unresponsive, not gone; ask that session to release it, %s",
			claimHolder(c.claim.Actor, c.liveTitle), at, alternative,
		)
	case c.state == envoy.StateUnresponsive:
		return fmt.Sprintf(
			"%s claimed this issue at %s and is unresponsive since %s, not gone: it keeps the claim until %s; "+
				"ask that session to release it, %s",
			claimHolder(c.claim.Actor, c.liveTitle), at,
			c.lastSeen.UTC().Format(time.RFC3339), c.takeableAt.UTC().Format(time.RFC3339), alternative,
		)
	}
	return fmt.Sprintf(
		"%s claimed this issue at %s and is still running; ask that session to release it, %s",
		claimHolder(c.claim.Actor, c.liveTitle), at, alternative,
	)
}

type issueClaimedError struct {
	Claim *model.IssueClaim `json:"claim"`
	Code  string            `json:"code"`
	Error string            `json:"error"`
}

func (s *server) writeClaimError(w http.ResponseWriter, r *http.Request, err error) {
	var conflict *claimConflict
	if errors.As(err, &conflict) {
		shown := s.shownClaimConflict(r.Context(), *conflict)
		code, status := refusalPair(r, apicode.IssueClaimed)
		WriteJSON(w, status, issueClaimedError{
			Claim: &shown.claim,
			Code:  code,
			Error: shown.Error(),
		})
		return
	}
	s.writeHandlerError(w, r, err)
}

// The decision stands for every caller. How its session holder is doing is a current field, so
// the refusal takes it from a roster row this caller may see, and only where that row agrees with
// the state the decision read; otherwise it names the holder alone.
func (s *server) shownClaimConflict(ctx context.Context, conflict claimConflict) claimConflict {
	if conflict.claim.Actor.Kind != "session" {
		return conflict
	}
	id := conflict.claim.Actor.ID
	roster := s.issueRouteRoster(ctx, nil, &conflict.claim)
	index, listed := roster.entries[id]
	if !roster.answered || !listed || !roster.fieldsVisible[id] || roster.state(id) != conflict.state {
		return claimConflict{claim: conflict.claim, forcible: conflict.forcible, withheld: true}
	}
	row := roster.sessions[index]
	taking := judgeClaim(row.State, row.LastSeen, time.Now())
	conflict.liveTitle, conflict.lastSeen, conflict.takeableAt = row.Title, taking.lastSeen, taking.takeableAt
	return conflict
}

type holderLiveness struct {
	fetched bool
	holder  *envoy.Session
}

var errHolderUnjudged = errors.New("claim holder was not covered by the liveness snapshot")

func (s *server) fetchHolderLiveness(ctx context.Context, holder model.IssueClaim, owner *string) (holderLiveness, error) {
	if s.deps.Envoy == nil {
		return holderLiveness{}, errorf(apicode.EnvoyUnavailable,
			"ENVOY_URL is not configured, so Dispatch cannot tell whether %s is still working", claimHolder(holder.Actor, ""))
	}
	session, err := s.deps.Envoy.Session(ctx, holder.Actor.ID)
	if err != nil && !errors.Is(err, envoy.ErrNotFound) {
		if errors.Is(err, envoy.ErrUnavailable) {
			return holderLiveness{}, errorf(apicode.EnvoyUnavailable, "%s", err.Error())
		}
		return holderLiveness{}, err
	}
	if session.State != envoy.StateLive {
		switch s.claimMarkStanding(ctx, holder.Actor.ID, owner) {
		case marks.Stands:
			return holderLiveness{fetched: true, holder: &envoy.Session{SessionID: holder.Actor.ID, State: envoy.StateSuspended}}, nil
		case marks.Unknown:
			return holderLiveness{}, errorf(apicode.EnvoyUnavailable, "Dispatch could not read whether the claim holder is suspended")
		}
	}
	if errors.Is(err, envoy.ErrNotFound) {
		return holderLiveness{fetched: true}, nil
	}
	return holderLiveness{fetched: true, holder: &session}, nil
}

func (s *server) claimMarkStanding(ctx context.Context, session string, owner *string) marks.Standing {
	if !s.readsClaimMarks() || owner != nil && *owner == "" {
		return marks.Absent
	}
	ctx, cancel := s.clock().WithTimeout(ctx, routeRosterTimeout)
	defer cancel()

	if owner != nil {
		return s.readMarkStanding(ctx, *owner, session, s.deps.MarkOwners)
	}
	standing := marks.Absent
	for candidate := range s.deps.MarkOwners {
		// An older claim has no evidence of its owner. Absence is enough here even
		// when an owner has yet to restore its marks, but a spoiled mark still matters.
		switch s.readMarkStanding(ctx, candidate, session, nil) {
		case marks.Stands:
			return marks.Stands
		case marks.Unknown:
			standing = marks.Unknown
		}
	}
	return standing
}

func (s *server) readsClaimMarks() bool {
	return len(s.deps.MarkOwners) > 0 && s.deps.ReadMark != nil
}

func (s *server) readMarkStanding(ctx context.Context, owner, session string, owners marks.Owners) marks.Standing {
	reading, err := s.deps.ReadMark(ctx, owner, session)
	if err != nil {
		return marks.Unknown
	}
	standing, _ := reading.Judge(owners)
	return standing
}

type personRule struct {
	override bool
	forcible bool
}

type judgement struct {
	holder    *model.IssueClaim
	markOwner *string
	live      holderLiveness
}

func claimBlockedBy(
	current *model.IssueClaim, actor model.Actor, rule personRule, judged judgement, now time.Time,
) error {
	if judged.live.fetched && !sameHolder(judged.holder, current) {
		return errHolderUnjudged
	}
	if current == nil || current.Actor.SameAs(actor) {
		return nil
	}
	if rule.override {
		return nil
	}
	if current.Actor.Kind != "session" {
		return &claimConflict{claim: *current, forcible: rule.forcible}
	}
	if !judged.live.fetched {
		return errHolderUnjudged
	}
	if judged.live.holder == nil {
		return nil
	}
	holder := *judged.live.holder
	taking := judgeClaim(holder.State, holder.LastSeen, now)
	if taking.takeable {
		return nil
	}
	return &claimConflict{
		claim: *current, liveTitle: holder.Title, state: holder.State,
		lastSeen: taking.lastSeen, takeableAt: taking.takeableAt, forcible: rule.forcible,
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

func issueClaimSession(claim *model.IssueClaim) string {
	if claim == nil || claim.Actor.Kind != "session" {
		return ""
	}
	return claim.Actor.ID
}

func (s *server) judgeHolder(
	ctx context.Context, key string, actor model.Actor, rule personRule,
) (judgement, error) {
	holder, markOwner, err := readIssueClaim(ctx, s.deps.Store.Pool, key, s.readsClaimMarks())
	if err != nil {
		return judgement{}, err
	}
	return s.judgeClaimHolder(ctx, holder, markOwner, actor, rule)
}

func (s *server) judgeClaimHolder(ctx context.Context, holder *model.IssueClaim, markOwner *string, actor model.Actor, rule personRule) (judgement, error) {
	judged := judgement{holder: holder, markOwner: markOwner}
	if !errors.Is(claimBlockedBy(holder, actor, rule, judged, time.Now()), errHolderUnjudged) {
		return judged, nil
	}
	live, err := s.fetchHolderLiveness(ctx, *holder, markOwner)
	if err != nil {
		return judgement{}, err
	}
	judged.live = live
	return judged, nil
}

const currentClaimMarkOwner = `
	select m.mark_owner from issue_claim_mark_owners m
	where m.key = i.key and m.claimed_by = i.claimed_by and m.claimed_at = i.claimed_at`

func readIssueClaim(ctx context.Context, db queryer, key string, readOwner bool) (*model.IssueClaim, *string, error) {
	var claim claimScan
	columns := issueClaimColumns
	var owner *string
	targets := claim.targets()
	if readOwner {
		columns += ", (" + currentClaimMarkOwner + ")"
		targets = append(targets, &owner)
	}
	if err := db.QueryRow(ctx, `select `+columns+` from issues i where i.key = $1`, key).Scan(targets...); err != nil {
		return nil, nil, err
	}
	holder, err := claim.resolve(key)
	return holder, owner, err
}

const updateIssueClaim = `update issues set claimed_by = $2,
	claimed_at = case when $2::jsonb is not null then coalesce($3::timestamptz, now()) end,
	updated_at = greatest(updated_at, coalesce($3::timestamptz, now()))
	where key = $1 returning key, claimed_by, claimed_at, updated_at`

const insertIssueClaimMarkOwner = `insert into issue_claim_mark_owners (key, claimed_by, claimed_at, mark_owner)`

const replaceIssueClaimMarkOwner = `on conflict (key) do update set
	claimed_by = excluded.claimed_by, claimed_at = excluded.claimed_at, mark_owner = excluded.mark_owner`

const renewIssueClaimMarkOwner = insertIssueClaimMarkOwner + `
	select key, claimed_by, claimed_at, $2 from issues where key = $1 for no key update
	` + replaceIssueClaimMarkOwner

func issueClaimStatement(key string, holder *model.Actor, at time.Time, markOwner *string) (string, []any, error) {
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
	actor, err := encodeJSON(*holder)
	if err != nil {
		return "", nil, err
	}
	return written + insertIssueClaimMarkOwner + `
		select key, claimed_by, claimed_at, $4 from written
		` + replaceIssueClaimMarkOwner + result, []any{key, actor, timestamp, markOwner}, nil
}

func writeIssueClaim(ctx context.Context, tx pgx.Tx, key string, holder *model.Actor) error {
	sql, args, err := issueClaimStatement(key, holder, time.Time{}, nil)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, sql, args...)
	return err
}

func queueIssueClaim(b *store.WriteBatch, key string, holder *model.Actor, at time.Time, markOwner *string, stored *time.Time) error {
	sql, args, err := issueClaimStatement(key, holder, at, markOwner)
	if err != nil {
		return err
	}
	b.Queue("", sql, args...).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(stored); err != nil {
			return fmt.Errorf("write issue %s claim: %w", key, err)
		}
		return nil
	})
	return nil
}

func claimEvent(
	eventType string, key string, actor model.Actor, after model.Issue,
	previous *model.IssueClaim, reason string, ancestors []string,
) model.Event {
	return issueOwner(key).event(eventType, actor, model.IssueClaimEventPayload{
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

type claimChange struct {
	holder    *model.Actor
	markOwner *string
	eventType string
	previous  *model.IssueClaim
	reason    string
	changed   bool
}

type claimApplied struct {
	issue               model.Issue
	legionManagedStatus *bool
	event               model.Event
}

type claimAnswer struct {
	model.Issue
	LegionManagedStatus *bool `json:"legion_managed_status,omitempty"`
}

const claimWalkTimeout = 500 * time.Millisecond

func (s *server) boundClaimWalk() string {
	bound := cmp.Or(s.claimWalkBound, claimWalkTimeout)
	return fmt.Sprintf("set local statement_timeout = '%dms'", store.AtLeastMilliseconds(bound))
}

func (s *server) claimLegionManagedStatus(ctx context.Context, tx pgx.Tx, key string) *bool {
	walkCtx := context.WithoutCancel(ctx)
	var managed bool
	readErr, lostErr := readOnSavepoint(walkCtx, tx, readUnderBound(walkCtx, s.boundClaimWalk(), func(walk pgx.Tx) error {
		var err error
		managed, err = legionManagedStatusBy(walkCtx, walk, cmp.Or(s.claimWalkStatement, legionManagedStatusSQL), key)
		return err
	}))
	if err := errors.Join(readErr, lostErr); err != nil {
		slog.Warn("dispatch: claim legion_managed_status omitted", "issue", key, "error", err)
		return nil
	}
	return &managed
}

func (s *server) claimWrite(
	ctx context.Context,
	key string,
	actor model.Actor,
	judged judgement,
	decide func(before model.Issue) (claimChange, error),
) (claimApplied, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return claimApplied{}, err
	}
	defer tx.Rollback(ctx)
	mutation := goingMutation(ctx)
	if err := mutation.prepareIssueWrite(ctx, tx); err != nil {
		return claimApplied{}, err
	}
	if err := store.LockOwner(ctx, tx, store.IssueOwner(key)); err != nil {
		return claimApplied{}, err
	}
	before, err := s.loadIssue(ctx, tx, key)
	if err != nil {
		return claimApplied{}, err
	}
	if err := mutation.checkIssue(before); err != nil {
		return claimApplied{}, err
	}
	// A renewal can replace the mark owner without changing the holder or claim time.
	if judged.live.fetched && s.readsClaimMarks() {
		if !sameHolder(judged.holder, before.Claim) || !judged.holder.At.Equal(before.Claim.At) {
			return claimApplied{}, errStaleResolution
		}
		var owner *string
		if err := tx.QueryRow(ctx, `select (`+currentClaimMarkOwner+`) from issues i where i.key = $1`, key).Scan(&owner); err != nil {
			return claimApplied{}, err
		}
		if !sameClaimMarkOwner(judged.markOwner, owner) {
			return claimApplied{}, errStaleResolution
		}
	}
	change, err := decide(before)
	if errors.Is(err, errHolderUnjudged) {
		return claimApplied{}, errStaleResolution
	}
	if err != nil {
		return claimApplied{}, err
	}
	managed := s.claimLegionManagedStatus(ctx, tx, key)
	applied := claimApplied{issue: before, legionManagedStatus: managed}
	if change.changed {
		var now time.Time
		if err := tx.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
			return claimApplied{}, err
		}
		ancestors, err := issueAncestors(ctx, tx, before)
		if err != nil {
			return claimApplied{}, err
		}
		var claim *model.IssueClaim
		if change.holder != nil {
			claim = &model.IssueClaim{Actor: *change.holder, At: now}
		}
		after := before
		after.Claim = claim
		after.LastSeq++
		appended := new(model.Event)
		event := claimEvent(change.eventType, key, actor, after, change.previous, change.reason, ancestors)
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			if err := queueIssueClaim(b, key, change.holder, now, change.markOwner, &after.UpdatedAt); err != nil {
				return err
			}
			return s.deps.Events.QueueAppend(b, event, func(written model.Event) { *appended = written })
		}); err != nil {
			return claimApplied{}, err
		}
		applied = claimApplied{issue: after, legionManagedStatus: managed, event: *appended}
	} else if change.holder != nil {
		if _, err := tx.Exec(ctx, renewIssueClaimMarkOwner, key, change.markOwner); err != nil {
			return claimApplied{}, err
		}
	}
	if err := mutation.keepIssue(ctx, tx, "claim", before, applied.issue, http.StatusOK); err != nil {
		return claimApplied{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return claimApplied{}, err
	}
	return applied, nil
}

func sameClaimMarkOwner(left, right *string) bool {
	if left == nil || right == nil {
		return left == right
	}
	return *left == *right
}

var errClaimContended = errors.New("the issue's claim changed under every attempt")

func (s *server) claimCycle(
	w http.ResponseWriter,
	r *http.Request,
	key string,
	actor model.Actor,
	rule personRule,
	decide func(before model.Issue, judged judgement) (claimChange, error),
) {
	applied, err := resolveThenLock(r.Context(),
		func(ctx context.Context) (judgement, error) {
			return s.judgeHolder(ctx, key, actor, rule)
		},
		func(ctx context.Context, judged judgement) (claimApplied, error) {
			return s.claimWrite(ctx, key, actor, judged, func(before model.Issue) (claimChange, error) {
				return decide(before, judged)
			})
		},
		errClaimContended,
	)
	if errors.Is(err, errClaimContended) {
		s.answerContendedClaim(w, r, key)
		return
	}
	if err != nil {
		s.writeClaimError(w, r, err)
		return
	}
	if applied.event.ID != 0 {
		s.publish(r.Context(), applied.event)
	}
	projectWrittenIssue(r.Context(), s.deps.Store.Pool, &applied.issue)
	WriteJSON(w, http.StatusOK, claimAnswer{Issue: applied.issue, LegionManagedStatus: applied.legionManagedStatus})
}

type claimIssueInput struct {
	Actor *model.Actor `json:"actor"`
	Force bool         `json:"force"`
}

func (s *server) claimIssue(w http.ResponseWriter, r *http.Request) {
	var input claimIssueInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.claimIssueAs(w, r, input)
}

func (s *server) claimIssueAs(w http.ResponseWriter, r *http.Request, input claimIssueInput) {
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	if input.Force && !s.requireCallerScope(w, r, model.ScopePerson) {
		return
	}
	var markOwner *string
	authenticated, _, _ := admittedCallerOf(r)
	if credentialProvesSession(authenticated) && authenticated.Credential != nil {
		markOwner = authenticated.Credential.MarkOwner
	}
	key := r.PathValue("key")
	rule := personRule{override: input.Force, forcible: true}
	s.claimCycle(w, r, key, actor, rule, func(before model.Issue, judged judgement) (claimChange, error) {
		if before.ClosedAt != nil {
			return claimChange{}, errorf(apicode.IssueClosed, "issue is closed")
		}
		if blocked := claimBlockedBy(before.Claim, actor, rule, judged, time.Now()); blocked != nil {
			return claimChange{}, blocked
		}
		if before.Claim != nil && before.Claim.Actor.SameAs(actor) {
			return claimChange{holder: &actor, markOwner: markOwner}, nil
		}
		reason := "claimed"
		previous := before.Claim
		if previous != nil {
			reason = "takeover"
			if input.Force {
				reason = "forced"
			}
		}
		return claimChange{
			holder:    &actor,
			markOwner: markOwner,
			eventType: "issue.claimed",
			previous:  previous,
			reason:    reason,
			changed:   true,
		}, nil
	})
}

func (s *server) answerContendedClaim(w http.ResponseWriter, r *http.Request, key string) {
	current, _, err := readIssueClaim(r.Context(), s.deps.Store.Pool, key, false)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	message := "the claim on " + key + " changed twice while this request ran, so nothing was applied; read the issue and try again"
	if current != nil {
		message = claimHolder(current.Actor, "") + " holds the claim on " + key +
			" as of this read; it changed twice while this request ran, so nothing was applied — read the issue and try again"
	}
	code, status := refusalPair(r, apicode.ClaimContended)
	WriteJSON(w, status, issueClaimedError{
		Claim: current,
		Code:  code,
		Error: message,
	})
}

func (s *server) releaseIssueClaim(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.admittedCaller(w, r)
	if !ok {
		return
	}
	if !human {
		var input actorInput
		if err := decodeJSON(r, &input); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		var err error
		if actor, err = s.bearerSessionActor(r, actor, input.Actor); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	s.releaseIssueClaimAs(w, r, actor)
}

func (s *server) releaseIssueClaimAs(w http.ResponseWriter, r *http.Request, actor model.Actor) {
	key := r.PathValue("key")
	rule := personRule{override: s.callerHoldsScope(r, model.ScopePerson)}
	s.claimCycle(w, r, key, actor, rule, func(before model.Issue, judged judgement) (claimChange, error) {
		if before.Claim == nil {
			return claimChange{}, nil
		}
		if blocked := claimBlockedBy(before.Claim, actor, rule, judged, time.Now()); blocked != nil {
			return claimChange{}, blocked
		}
		return claimChange{
			eventType: "issue.released",
			previous:  before.Claim,
			reason:    "released",
			changed:   true,
		}, nil
	})
}
