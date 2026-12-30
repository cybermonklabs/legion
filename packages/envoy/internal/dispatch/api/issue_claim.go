package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type issueClaimedError struct {
	Claim *model.IssueClaim `json:"claim"`
	Code  string            `json:"code"`
	Error string            `json:"error"`
}

func (s *server) writeClaimError(w http.ResponseWriter, r *http.Request, err error) {
	var conflict *core.ClaimConflict
	if errors.As(err, &conflict) {
		code, status := core.RefusalPair(r, apicode.IssueClaimed)
		core.WriteJSON(w, status, issueClaimedError{
			Claim: &conflict.Claim,
			Code:  code,
			Error: conflict.Error(),
		})
		return
	}
	s.WriteHandlerError(w, r, err)
}

func issueClaimSession(claim *model.IssueClaim) string {
	if claim == nil || claim.Actor.Kind != "session" {
		return ""
	}
	return claim.Actor.ID
}

func (s *server) judgeHolder(
	ctx context.Context, key string, actor model.Actor, rule core.PersonRule,
) (core.Judgement, error) {
	holder, err := s.readIssueClaim(ctx, key)
	if err != nil {
		return core.Judgement{}, err
	}
	judged := core.Judgement{Holder: holder}
	if !errors.Is(core.ClaimBlockedBy(holder, actor, rule, judged, time.Now()), core.ErrHolderUnjudged) {
		return judged, nil
	}
	judged.Live, err = s.FetchHolderLiveness(ctx, *holder)
	if err != nil {
		return core.Judgement{}, err
	}
	return judged, nil
}

func (s *server) readIssueClaim(ctx context.Context, key string) (*model.IssueClaim, error) {
	var claim core.ClaimScan
	if err := s.Deps.Store.Pool.QueryRow(ctx, `
		select `+core.IssueClaimColumns+` from issues i where i.key = $1
	`, key).Scan(claim.Targets()...); err != nil {
		return nil, err
	}
	return claim.Resolve(key)
}

func queueIssueClaim(b *store.WriteBatch, key string, holder *model.Actor, at time.Time, markOwner *string, stored *time.Time) error {
	sql, args, err := core.IssueClaimStatement(key, holder, at, markOwner)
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

const claimWalkTimeout = 500 * time.Millisecond

func (s *server) boundClaimWalk() string {
	bound := cmp.Or(s.ClaimWalkBound, claimWalkTimeout)
	return fmt.Sprintf("set local statement_timeout = '%dms'", store.AtLeastMilliseconds(bound))
}

func (s *server) claimLegionManagedStatus(ctx context.Context, tx pgx.Tx, key string) *bool {
	walkCtx := context.WithoutCancel(ctx)
	var managed bool
	readErr, lostErr := core.ReadOnSavepoint(walkCtx, tx, core.ReadUnderBound(walkCtx, s.boundClaimWalk(), func(walk pgx.Tx) error {
		var err error
		managed, err = core.LegionManagedStatusBy(walkCtx, walk, cmp.Or(s.ClaimWalkStatement, core.LegionManagedStatusSQL), key)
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
	tx, err := s.Begin(ctx)
	if err != nil {
		return claimApplied{}, err
	}
	defer tx.Rollback(ctx)
	mutation := core.GoingMutation(ctx)
	if err := mutation.PrepareIssueWrite(ctx, tx); err != nil {
		return claimApplied{}, err
	}
	if err := store.LockOwner(ctx, tx, store.IssueOwner(key)); err != nil {
		return claimApplied{}, err
	}
	before, err := s.LoadIssue(ctx, tx, key)
	if err != nil {
		return claimApplied{}, err
	}
	if err := mutation.CheckIssue(before); err != nil {
		return claimApplied{}, err
	}
	change, err := decide(before)
	if errors.Is(err, core.ErrHolderUnjudged) {
		return claimApplied{}, core.ErrStaleResolution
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
		ancestors, err := core.IssueAncestors(ctx, tx, before)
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
		event := core.ClaimEvent(change.eventType, key, actor, after, change.previous, change.reason, ancestors)
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			if err := queueIssueClaim(b, key, change.holder, now, change.markOwner, &after.UpdatedAt); err != nil {
				return err
			}
			return s.Deps.Events.QueueAppend(b, event, func(written model.Event) { *appended = written })
		}); err != nil {
			return claimApplied{}, err
		}
		applied = claimApplied{issue: after, legionManagedStatus: managed, event: *appended}
	} else if change.holder != nil {
		if _, err := tx.Exec(ctx, core.RenewIssueClaimMarkOwner, key, change.markOwner); err != nil {
			return claimApplied{}, err
		}
	}
	if err := mutation.KeepIssue(ctx, tx, "claim", before, applied.issue, http.StatusOK); err != nil {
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
	rule core.PersonRule,
	decide func(before model.Issue, judged core.Judgement) (claimChange, error),
) {
	applied, err := core.ResolveThenLock(r.Context(),
		func(ctx context.Context) (core.Judgement, error) {
			return s.judgeHolder(ctx, key, actor, rule)
		},
		func(ctx context.Context, judged core.Judgement) (claimApplied, error) {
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
		s.Publish(r.Context(), applied.event)
	}
	core.ProjectWrittenIssue(r.Context(), s.Deps.Store.Pool, &applied.issue)
	core.WriteJSON(w, http.StatusOK, core.ClaimAnswer{Issue: applied.issue, LegionManagedStatus: applied.legionManagedStatus})
}

type claimIssueInput struct {
	Actor *model.Actor `json:"actor"`
	Force bool         `json:"force"`
}

func (s *server) claimIssue(w http.ResponseWriter, r *http.Request) {
	var input claimIssueInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.claimIssueAs(w, r, input)
}

func (s *server) claimIssueAs(w http.ResponseWriter, r *http.Request, input claimIssueInput) {
	actor, ok := s.RequireActor(w, r, input.Actor)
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
	rule := core.PersonRule{Override: input.Force, Forcible: true}
	s.claimCycle(w, r, key, actor, rule, func(before model.Issue, judged core.Judgement) (claimChange, error) {
		if before.ClosedAt != nil {
			return claimChange{}, core.Errorf(apicode.IssueClosed, "issue is closed")
		}
		if blocked := core.ClaimBlockedBy(before.Claim, actor, rule, judged, time.Now()); blocked != nil {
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
	current, err := s.readIssueClaim(r.Context(), key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	message := "the claim on " + key + " changed twice while this request ran, so nothing was applied; read the issue and try again"
	if current != nil {
		message = core.ClaimHolder(current.Actor, "") + " holds the claim on " + key +
			" as of this read; it changed twice while this request ran, so nothing was applied — read the issue and try again"
	}
	code, status := core.RefusalPair(r, apicode.ClaimContended)
	core.WriteJSON(w, status, issueClaimedError{
		Claim: current,
		Code:  code,
		Error: message,
	})
}

func (s *server) releaseIssueClaim(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	if !human {
		var input core.ActorInput
		if err := core.DecodeJSON(r, &input); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		var err error
		if actor, err = s.BearerSessionActor(r, actor, input.Actor); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	s.releaseIssueClaimAs(w, r, actor)
}

func (s *server) releaseIssueClaimAs(w http.ResponseWriter, r *http.Request, actor model.Actor) {
	key := r.PathValue("key")
	rule := core.PersonRule{Override: s.CallerHoldsScope(r, model.ScopePerson)}
	s.claimCycle(w, r, key, actor, rule, func(before model.Issue, judged core.Judgement) (claimChange, error) {
		if before.Claim == nil {
			return claimChange{}, nil
		}
		if blocked := core.ClaimBlockedBy(before.Claim, actor, rule, judged, time.Now()); blocked != nil {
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
