package issues

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"

	"github.com/sjawhar/envoy/internal/dispatch/checkins"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TakeRule(force bool) issuekit.PersonRule {
	return issuekit.PersonRule{Override: force, Forcible: true}
}

func ReleaseRule(holdsPerson bool) issuekit.PersonRule {
	return issuekit.PersonRule{Override: holdsPerson}
}

func IssueClaimSession(claim *model.IssueClaim) string {
	if claim == nil || claim.Actor.Kind != "session" {
		return ""
	}
	return claim.Actor.ID
}

func (s *Server) judgeHolder(
	ctx context.Context, key string, actor model.Actor, rule issuekit.PersonRule,
) (issuekit.Judgement, error) {
	holder, err := s.readIssueClaim(ctx, key)
	if err != nil {
		return issuekit.Judgement{}, err
	}
	judged := issuekit.Judgement{Holder: holder}
	if !errors.Is(issuekit.ClaimBlockedBy(holder, actor, rule, judged, time.Now()), issuekit.ErrHolderUnjudged) {
		return judged, nil
	}
	if held, asked := issuekit.HeldJudgement(ctx); asked {
		return held, nil
	}
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return issuekit.Judgement{}, err
	}
	judged.Live, err = issuekit.Of(s.Server).FetchHolderLiveness(ctx, s.Database(), *holder, viewer)
	if err != nil {
		return issuekit.Judgement{}, err
	}
	return judged, nil
}

func (s *Server) readIssueClaim(ctx context.Context, key string) (*model.IssueClaim, error) {
	var claim issuekit.ClaimScan
	if err := s.Deps.Store.Pool.QueryRow(ctx, `
		select `+issuekit.IssueClaimColumns+` from issues i where i.key = $1
	`, key).Scan(claim.Targets()...); err != nil {
		return nil, err
	}
	return claim.Resolve(key)
}

func queueIssueClaim(b *store.WriteBatch, key string, holder *model.Actor, at time.Time, stored *time.Time) error {
	sql, args, err := issuekit.IssueClaimStatement(key, holder, at)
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
	holder   *model.Actor
	kind     model.EventPayload[model.IssueClaimEventPayload]
	previous *model.IssueClaim
	reason   string
	changed  bool
}

type claimApplied struct {
	issue               model.Issue
	legionManagedStatus *bool
	advice              *displaymodel.WriteAdvice
	event               model.Event
	checkInEvents       []model.Event
}

const claimWalkTimeout = 500 * time.Millisecond

func (s *Server) boundClaimWalk() string {
	return store.StatementTimeoutSetting(cmp.Or(s.ClaimWalkBound, claimWalkTimeout))
}

func (s *Server) claimLegionManagedStatus(ctx context.Context, tx pgx.Tx, key string) *bool {
	walkCtx := context.WithoutCancel(ctx)
	var managed bool
	readErr, lostErr := documentkit.ReadOnSavepoint(walkCtx, tx, documentkit.ReadUnderBound(walkCtx, s.boundClaimWalk(), func(walk pgx.Tx) error {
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

func (s *Server) claimWrite(
	ctx context.Context,
	key string,
	actor model.Actor,
	form claimForm,
	decide func(before model.Issue) (claimChange, error),
) (claimApplied, error) {
	mutation := core.GoingMutation(ctx)
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := mutation.PrepareIssueWrite(ctx, tx); err != nil {
			return err
		}
		return store.LockOwner(ctx, tx, store.IssueOwner(key))
	})
	if err != nil {
		return claimApplied{}, err
	}
	defer tx.Rollback(ctx)
	before, err := issuekit.Of(s.Server).LoadIssue(ctx, tx, key)
	if err != nil {
		return claimApplied{}, err
	}
	if err := mutation.CheckIssue(before); err != nil {
		return claimApplied{}, err
	}
	change, err := decide(before)
	if errors.Is(err, issuekit.ErrHolderUnjudged) {
		return claimApplied{}, core.ErrStaleResolution
	}
	if err != nil {
		return claimApplied{}, err
	}
	managed := s.claimLegionManagedStatus(ctx, tx, key)
	applied := claimApplied{issue: before, legionManagedStatus: managed}
	if form.advises {
		applied.advice = s.claimAdvice(ctx, tx, before, actor, managed)
	}
	if change.changed {
		var now time.Time
		if err := tx.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
			return claimApplied{}, err
		}
		ancestors, err := issuekit.IssueAncestors(ctx, tx, before)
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
		event := issuekit.ClaimEvent(change.kind, key, actor, after, change.previous, change.reason, ancestors)
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			if err := queueIssueClaim(b, key, change.holder, now, &after.UpdatedAt); err != nil {
				return err
			}
			return s.Deps.Events.QueueAppend(b, event, func(written model.Event) { *appended = written })
		}); err != nil {
			return claimApplied{}, err
		}
		moved, err := s.moveCheckInsOnTakeover(ctx, tx, key, actor, change)
		if err != nil {
			return claimApplied{}, err
		}
		last := *appended
		if len(moved) > 0 {
			last = moved[len(moved)-1]
		}
		after.LastSeq = last.Seq
		if last.CreatedAt.After(after.UpdatedAt) {
			after.UpdatedAt = last.CreatedAt
		}
		applied.issue, applied.event, applied.checkInEvents = after, *appended, moved
	}
	if err := mutation.KeepIssue(ctx, tx, "claim", before, applied.issue, http.StatusOK); err != nil {
		return claimApplied{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return claimApplied{}, err
	}
	return applied, nil
}

func (s *Server) moveCheckInsOnTakeover(ctx context.Context, tx pgx.Tx, key string, actor model.Actor, change claimChange) ([]model.Event, error) {
	if change.reason != "takeover" && change.reason != "forced" || change.holder == nil {
		return nil, nil
	}
	previous, next := IssueClaimSession(change.previous), core.SessionOf(*change.holder)
	if previous == "" || next == "" || previous == next {
		return nil, nil
	}
	changes, err := checkins.Reassign(ctx, tx, access.PersonReachesSessionSQL, key, previous, next, s.CheckInClock().Now())
	if err != nil {
		return nil, err
	}
	return s.AppendCheckInChanges(ctx, tx, actor, key, changes...)
}

var errClaimContended = errors.New("the issue's claim changed under every attempt")

func (s *Server) claimCycle(
	w http.ResponseWriter,
	r *http.Request,
	key string,
	actor model.Actor,
	rule issuekit.PersonRule,
	decide func(before model.Issue, judged issuekit.Judgement) (claimChange, error),
	form claimForm,
) {
	applied, err := core.ResolveThenLock(r.Context(),
		func(ctx context.Context) (issuekit.Judgement, error) {
			return s.judgeHolder(ctx, key, actor, rule)
		},
		func(ctx context.Context, judged issuekit.Judgement) (claimApplied, error) {
			return s.claimWrite(ctx, key, actor, form, func(before model.Issue) (claimChange, error) {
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
		s.WriteHandlerError(w, r, err)
		return
	}
	if applied.event.ID != 0 {
		s.Publish(r.Context(), append([]model.Event{applied.event}, applied.checkInEvents...)...)
	}
	issuekit.ProjectWrittenIssue(r.Context(), s.Deps.Store.Pool, &applied.issue)
	routing.WriteJSON(w, http.StatusOK, form.answer(applied))
}

type claimForm struct {
	advises bool
	answer  func(claimApplied) any
}

var claimAddressForm = claimForm{answer: func(applied claimApplied) any {
	return core.ClaimAnswer{Issue: applied.issue, LegionManagedStatus: applied.legionManagedStatus}
}}

type ClaimIssueInput struct {
	Actor *model.Actor `json:"actor"`
	Force bool         `json:"force"`
}

func (s *Server) claimIssue(w http.ResponseWriter, r *http.Request) {
	var input ClaimIssueInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.claimIssueAs(w, r, input, claimAddressForm)
}

func (s *Server) claimIssueAs(w http.ResponseWriter, r *http.Request, input ClaimIssueInput, form claimForm) {
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	if input.Force && !s.requireCallerScope(w, r, model.ScopePerson) {
		return
	}
	key := r.PathValue("key")
	rule := TakeRule(input.Force)
	s.claimCycle(w, r, key, actor, rule, func(before model.Issue, judged issuekit.Judgement) (claimChange, error) {
		if err := ClaimTakeRefusal(before, actor, rule, judged, time.Now()); err != nil {
			return claimChange{}, err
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
			holder:   &actor,
			kind:     model.IssueClaimed,
			previous: previous,
			reason:   reason,
			changed:  true,
		}, nil
	}, form)
}

func ClaimTakeRefusal(before model.Issue, actor model.Actor, rule issuekit.PersonRule, judged issuekit.Judgement, now time.Time) error {
	if before.ClosedAt != nil {
		return core.Errorf(apicode.IssueClosed, "issue is closed")
	}
	return issuekit.ClaimBlockedBy(before.Claim, actor, rule, judged, now)
}

func (s *Server) answerContendedClaim(w http.ResponseWriter, r *http.Request, key string) {
	current, err := s.readIssueClaim(r.Context(), key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	message := "the claim on " + key + " changed twice while this request ran, so nothing was applied; read the issue and try again"
	if current != nil {
		message = s.ClaimHolderInAnswer(r, current.Actor, "") + " holds the claim on " + key +
			" as of this read; it changed twice while this request ran, so nothing was applied — read the issue and try again"
	}
	core.WriteBody(w, r, apicode.ClaimContended, 0, func(name string) any {
		return core.IssueClaimedError{
			Claim: current,
			Code:  name,
			Error: message,
		}
	})
}

func (s *Server) releaseIssueClaim(w http.ResponseWriter, r *http.Request) {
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
	s.releaseIssueClaimAs(w, r, actor, claimAddressForm)
}

func (s *Server) releaseIssueClaimAs(w http.ResponseWriter, r *http.Request, actor model.Actor, form claimForm) {
	key := r.PathValue("key")
	rule := ReleaseRule(s.CallerHoldsScope(r, model.ScopePerson))
	s.claimCycle(w, r, key, actor, rule, func(before model.Issue, judged issuekit.Judgement) (claimChange, error) {
		if before.Claim == nil {
			return claimChange{}, nil
		}
		if blocked := issuekit.ClaimBlockedBy(before.Claim, actor, rule, judged, time.Now()); blocked != nil {
			return claimChange{}, blocked
		}
		return claimChange{
			kind:     model.IssueReleased,
			previous: before.Claim,
			reason:   "released",
			changed:  true,
		}, nil
	}, form)
}
