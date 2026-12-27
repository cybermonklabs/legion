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

const hiddenClaimHolder = "a session that you may not see"

type claimConflict struct {
	claim      model.IssueClaim
	liveTitle  string
	state      string
	lastSeen   time.Time
	takeableAt time.Time
	forcible   bool
	hidden     bool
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
	if c.hidden {
		remedy := "any human can release it"
		if c.forcible {
			remedy = "a human can force the claim"
		}
		return fmt.Sprintf("%s claimed this issue at %s; %s", hiddenClaimHolder, at, remedy)
	}
	switch {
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

func contendedClaimText(holder, issue string) string {
	return holder + " holds the claim on " + issue +
		" as of this read; it changed twice while this request ran, so nothing was applied — read the issue and try again"
}

type issueClaimedError struct {
	Claim *model.IssueClaim `json:"claim"`
	Code  string            `json:"code"`
	Error string            `json:"error"`
}

// withHiddenHolder is the claim for a reader who may not see the session that holds it. An actor names its
// project only where its token was held to one, so the reader's own judgement of the session decides here.
func withHiddenHolder(claim model.IssueClaim) *model.IssueClaim {
	claim.Actor = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
	return &claim
}

func (s *server) writeClaimError(w http.ResponseWriter, r *http.Request, err error) {
	var conflict *claimConflict
	if errors.As(err, &conflict) {
		claim := &conflict.claim
		if conflict.hidden {
			claim = withHiddenHolder(conflict.claim)
		} else if sessionID := issueClaimSession(claim); sessionID != "" {
			noteRefusalItem(r.Context(), refusalItem{Table: "agent_sessions", ID: sessionID})
		}
		code, status := refusalPair(r, apicode.IssueClaimed)
		passJudgedClaims(w)
		WriteJSON(w, status, issueClaimedError{
			Claim: claim,
			Code:  code,
			Error: conflict.Error(),
		})
		return
	}
	s.writeHandlerError(w, r, err)
}

type holderLiveness struct {
	fetched bool
	holder  *envoy.Session
	hidden  bool
}

var errHolderUnjudged = errors.New("claim holder was not covered by the liveness snapshot")

// fetchHolderLiveness reads what the viewer sees on q, because a plan judges inside its own
// transaction, where the pool refuses a second connection.
func (s *server) fetchHolderLiveness(ctx context.Context, q store.Queryer, viewer model.Viewer, holder model.IssueClaim) (holderLiveness, error) {
	live, err := s.readHolderLiveness(ctx, holder)
	if err == nil && live.holder == nil {
		return live, nil
	}
	seen, seenErr := visibleSessions(ctx, q, []string{holder.Actor.ID}, viewer)
	switch {
	case seenErr != nil:
		return holderLiveness{}, seenErr
	case seen[holder.Actor.ID]:
		return live, err
	case err != nil:
		s.log().WarnContext(ctx, "dispatch: could not read a hidden claim holder's session", "session", holder.Actor.ID, "error", err)
		return holderLiveness{}, errorf(apicode.EnvoyUnavailable,
			"Dispatch could not reach the Envoy listener, so it cannot tell whether %s is still working", hiddenClaimHolder)
	}
	live.hidden = true
	return live, nil
}

func (s *server) readHolderLiveness(ctx context.Context, holder model.IssueClaim) (holderLiveness, error) {
	if s.deps.Envoy == nil {
		return holderLiveness{}, errorf(apicode.EnvoyUnavailable,
			"ENVOY_URL is not configured, so Dispatch cannot tell whether %s is still working", claimHolder(holder.Actor, ""))
	}
	session, err := s.deps.Envoy.Session(ctx, holder.Actor.ID)
	if errors.Is(err, envoy.ErrNotFound) {
		return holderLiveness{fetched: true}, nil
	}
	if err != nil {
		if errors.Is(err, envoy.ErrUnavailable) {
			return holderLiveness{}, errorf(apicode.EnvoyUnavailable, "%s", err.Error())
		}
		return holderLiveness{}, err
	}
	return holderLiveness{fetched: true, holder: &session}, nil
}

type personRule struct {
	override bool
	forcible bool
}

type judgement struct {
	holder *model.IssueClaim
	live   holderLiveness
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
		hidden: judged.live.hidden,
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
	holder, err := s.readIssueClaim(ctx, key)
	if err != nil {
		return judgement{}, err
	}
	judged := judgement{holder: holder}
	if !errors.Is(claimBlockedBy(holder, actor, rule, judged, time.Now()), errHolderUnjudged) {
		return judged, nil
	}
	viewer, err := s.currentViewer(ctx)
	if err != nil {
		return judgement{}, err
	}
	judged.live, err = s.fetchHolderLiveness(ctx, s.deps.Store.Pool, viewer, *holder)
	if err != nil {
		return judgement{}, err
	}
	return judged, nil
}

func (s *server) readIssueClaim(ctx context.Context, key string) (*model.IssueClaim, error) {
	var claim claimScan
	if err := s.deps.Store.Pool.QueryRow(ctx, `
		select `+issueClaimColumns+` from issues i where i.key = $1
	`, key).Scan(claim.targets()...); err != nil {
		return nil, err
	}
	return claim.resolve(key)
}

const issueClaimedNow = "greatest(updated_at, now())"

func issueClaimStatement(key string, holder *model.Actor, at time.Time) (string, []any, error) {
	var actor any
	claimedAt := "null"
	if holder != nil {
		encoded, err := encodeJSON(*holder)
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
	sql, args, err := issueClaimStatement(key, holder, time.Time{})
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, sql, args...)
	return err
}

func queueIssueClaim(b *store.WriteBatch, key string, holder *model.Actor, at time.Time, stored *time.Time) error {
	sql, args, err := issueClaimStatement(key, holder, at)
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
	return fmt.Sprintf("set local statement_timeout = '%dms'", int64((bound+time.Millisecond-1)/time.Millisecond))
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
			if err := queueIssueClaim(b, key, change.holder, now, &after.UpdatedAt); err != nil {
				return err
			}
			return s.deps.Events.QueueAppend(b, event, func(written model.Event) { *appended = written })
		}); err != nil {
			return claimApplied{}, err
		}
		if change.holder != nil {
			if err := s.refuseStoredRecipients(ctx, tx, "issues", key, sessionTarget(*change.holder), "claim this issue"); err != nil {
				return claimApplied{}, err
			}
		}
		applied = claimApplied{issue: after, legionManagedStatus: managed, event: *appended}
	}
	if err := mutation.keepIssue(ctx, tx, "claim", before, applied.issue, http.StatusOK); err != nil {
		return claimApplied{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return claimApplied{}, err
	}
	return applied, nil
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
			return s.claimWrite(ctx, key, actor, func(before model.Issue) (claimChange, error) {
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
	key := r.PathValue("key")
	if actor.Kind == "session" {
		if r, ok = s.prepareRecipientRequest(w, r, sessionTarget(actor)); !ok {
			return
		}
		if err := s.refuseStoredRecipients(r.Context(), s.deps.Store.Pool, "issues", key, []string{"session:" + actor.ID}, "claim this issue"); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	rule := personRule{override: input.Force, forcible: true}
	s.claimCycle(w, r, key, actor, rule, func(before model.Issue, judged judgement) (claimChange, error) {
		if before.ClosedAt != nil {
			return claimChange{}, errorf(apicode.IssueClosed, "issue is closed")
		}
		if blocked := claimBlockedBy(before.Claim, actor, rule, judged, time.Now()); blocked != nil {
			return claimChange{}, blocked
		}
		if before.Claim != nil && before.Claim.Actor.SameAs(actor) {
			return claimChange{}, nil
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
			eventType: "issue.claimed",
			previous:  previous,
			reason:    reason,
			changed:   true,
		}, nil
	})
}

func (s *server) answerContendedClaim(w http.ResponseWriter, r *http.Request, key string) {
	current, err := s.readIssueClaim(r.Context(), key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	message := "the claim on " + key + " changed twice while this request ran, so nothing was applied; read the issue and try again"
	if current != nil {
		message = contendedClaimText(claimHolder(current.Actor, ""), key)
		if sessionID := issueClaimSession(current); sessionID != "" {
			viewer, err := s.currentViewer(r.Context())
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			seen, err := visibleSessions(r.Context(), s.deps.Store.Pool, []string{sessionID}, viewer)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			if !seen[sessionID] {
				current, message = withHiddenHolder(*current), contendedClaimText(hiddenClaimHolder, "this issue")
			} else {
				noteRefusalItem(r.Context(), refusalItem{Table: "agent_sessions", ID: sessionID})
			}
		}
	}
	code, status := refusalPair(r, apicode.ClaimContended)
	passJudgedClaims(w)
	WriteJSON(w, status, issueClaimedError{
		Claim: current,
		Code:  code,
		Error: message,
	})
}

func (s *server) releaseIssueClaim(w http.ResponseWriter, r *http.Request) {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if !human {
		var input actorInput
		if err := decodeJSON(r, &input); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		actor, err = s.bearerSessionActor(r, actor, input.Actor)
		if err != nil {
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
