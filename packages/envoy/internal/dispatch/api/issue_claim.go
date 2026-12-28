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

var hiddenClaimHolder = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}

func claimHolder(actor model.Actor, liveTitle string) string {
<<<<<<< OURS
	if actor.SameAs(hiddenClaimHolder) {
		return "system " + actor.ID + ", a session that you may not see,"
	}
	if actor.Kind != "session" {
||||||| BASE
	if actor.Kind != "session" {
=======
	switch actor.Kind {
	case "session":
	case "system":
		return "another session"
	default:
>>>>>>> THEIRS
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
	remedy, alternative := "any human can release it", "or any human can"
	if c.forcible {
		remedy, alternative = "a human can force the claim", "or a human can force the claim"
	}
	if c.claim.Actor.SameAs(hiddenClaimHolder) {
		return fmt.Sprintf("%s claimed this issue at %s; %s", claimHolder(c.claim.Actor, ""), at, remedy)
	}
	switch c.claim.Actor.Kind {
	case "session":
	case "system":
		return fmt.Sprintf("%s claimed this issue at %s; it has to release the claim, %s",
			claimHolder(c.claim.Actor, ""), at, alternative)
	default:
		return fmt.Sprintf("%s claimed this issue at %s; ask %s to release it, %s",
			claimHolder(c.claim.Actor, ""), at, c.claim.Actor.ID, alternative)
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

type issueClaimedError struct {
	Claim *model.IssueClaim `json:"claim"`
	Code  string            `json:"code"`
	Error string            `json:"error"`
}

func (s *server) writeClaimError(w http.ResponseWriter, r *http.Request, err error) {
	var conflict *claimConflict
	if errors.As(err, &conflict) {
		named, failed := s.namedClaimConflict(r.Context(), *conflict)
		if failed != nil {
			s.writeHandlerError(w, r, failed)
			return
		}
		code, status := refusalPair(r, apicode.IssueClaimed)
		WriteJSON(w, status, issueClaimedError{
			Claim: &named.claim,
			Code:  code,
			Error: named.Error(),
		})
		return
	}
	s.writeHandlerError(w, r, err)
}

func (s *server) namedClaimConflict(ctx context.Context, conflict claimConflict) (claimConflict, error) {
	var err error
	if conflict.claim.Actor, err = s.namedActor(ctx, conflict.claim.Actor); err != nil {
		return claimConflict{}, err
	}
	session := issueClaimSession(&conflict.claim)
	if session == "" || conflict.liveTitle == "" {
		return conflict, nil
	}
	titles, err := s.visibleSessionTitles(ctx, []string{session})
	if err != nil {
		return claimConflict{}, err
	}
	if title, decided := titles[session]; decided {
		conflict.liveTitle = title
	}
	if conflict.liveTitle != "" {
		noteRefusalItem(ctx, refusalItem{Table: "session_titles", ID: session})
	}
	return conflict, nil
}

type holderLiveness struct {
	fetched bool
	holder  *envoy.Session
}

var errHolderUnjudged = errors.New("claim holder was not covered by the liveness snapshot")

// fetchHolderLiveness judges whom its failure may name on q, because a plan judges inside its own
// transaction, where the pool refuses a second connection.
func (s *server) fetchHolderLiveness(ctx context.Context, q store.Queryer, viewer model.Viewer, holder model.IssueClaim) (holderLiveness, error) {
	live, err := s.readHolderLiveness(ctx, holder)
	if err == nil {
		return live, nil
	}
	agent := workflowActor(holder.Actor)
	hides, failed := hiddenAgents(ctx, q, viewer, []contracts.DispatchWorkflowActor{agent})
	if failed != nil {
		return holderLiveness{}, failed
	}
	if !hides(agent) {
		noteRefusalItem(ctx, refusalItem{Table: "agents", ID: holder.Actor.ID, Agent: agent})
		return holderLiveness{}, err
	}
	s.log().WarnContext(ctx, "dispatch: could not read a hidden claim holder's session", "session", holder.Actor.ID, "error", err)
	return holderLiveness{}, errorf(apicode.EnvoyUnavailable,
		"Dispatch could not reach the Envoy listener, so it cannot tell whether %s is still working", claimHolder(hiddenClaimHolder, ""))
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
	err := s.deps.Store.Pool.QueryRow(ctx, `
		select `+issueClaimColumns+` from issues i where i.key = $1
	`, key).Scan(claim.targets()...)
	if errors.Is(err, pgx.ErrNoRows) {
		if listed := admittedIssueWriteProject(ctx); listed != "" {
			err = store.AsOwnerIn(ctx, s.deps.Store.Pool, store.OwnerRecordsIssueWrites, func(q store.Queryer) error {
				return q.QueryRow(ctx, `
					select `+issueClaimColumns+` from issues i where i.key = $1 and i.project_key = $2
				`, key, listed).Scan(claim.targets()...)
			})
		}
	}
	if err != nil {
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
	before, err = s.ownerIssueRead(ctx, tx, before)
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
		if current.Actor, err = s.namedActor(r.Context(), current.Actor); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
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
