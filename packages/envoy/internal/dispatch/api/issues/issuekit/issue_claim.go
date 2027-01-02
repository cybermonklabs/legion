package issuekit

import (
	"context"

	"errors"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type HolderLiveness struct {
	fetched bool
	holder  *envoy.Session
}

var ErrHolderUnjudged = errors.New("claim holder was not covered by the liveness snapshot")

func (s *Server) FetchHolderLiveness(ctx context.Context, q core.Queryer, holder model.IssueClaim, viewer model.Viewer) (HolderLiveness, error) {
	if s.Deps.Envoy == nil {
		return HolderLiveness{}, core.Errorf(apicode.EnvoyUnavailable,
			"ENVOY_URL is not configured, so Dispatch cannot tell whether %s is still working",
			s.ClaimHolderFor(ctx, q, viewer, holder.Actor, ""))
	}
	session, err := s.Deps.Envoy.Session(ctx, holder.Actor.ID)
	if errors.Is(err, envoy.ErrNotFound) {
		return HolderLiveness{fetched: true}, nil
	}
	absenceUnknown := errors.Is(err, envoy.ErrAbsenceUnknown)
	// While no absence is known, a viewer who is not told of the holder gets what they get of a live one. Any other
	// answer would tell them that it does not run.
	if !viewer.Open && (err == nil || absenceUnknown) {
		_, named, err := s.ListenerVisibleSessions(ctx, q, []string{holder.Actor.ID}, viewer)
		if err != nil {
			return HolderLiveness{}, err
		}
		if named[holder.Actor.ID] {
			return HolderLiveness{fetched: true}, nil
		}
	}
	if absenceUnknown && !s.SeesHolder(ctx, q, viewer, holder.Actor.ID) {
		return HolderLiveness{fetched: true, holder: &envoy.Session{SessionID: holder.Actor.ID, State: envoy.StateLive}}, nil
	}
	if err != nil {
		if errors.Is(err, envoy.ErrUnavailable) {
			refusal := core.Errorf(apicode.EnvoyUnavailable,
				"Envoy did not say whether %s is still working", s.ClaimHolderFor(ctx, q, viewer, holder.Actor, ""))
			return HolderLiveness{}, core.DependencyRefusal(ctx, err, refusal, func() {
				s.Log().Warn("dispatch: Envoy did not say whether a claim's holder is still working",
					append([]any{"code", apicode.EnvoyUnavailable.Name(), "operation", core.RouteName(ctx)}, apirefusal.LogFields(err)...)...)
			})
		}
		return HolderLiveness{}, err
	}
	return HolderLiveness{fetched: true, holder: &session}, nil
}

type PersonRule struct {
	Override bool `json:"-" dispatch:"private"`
	Forcible bool `json:"-" dispatch:"private"`
}

type Judgement struct {
	Holder *model.IssueClaim `json:"-" dispatch:"private"`
	Live   HolderLiveness    `json:"-" dispatch:"private"`
}

type heldJudgementKey struct{}

// WithHeldJudgement returns a context under which a claim write does not ask the listener whether the
// holder still works, because its caller has a transaction open and asked before it. judged is the answer
// to that question, and is zero where the caller had no question.
func WithHeldJudgement(ctx context.Context, judged Judgement) context.Context {
	return context.WithValue(ctx, heldJudgementKey{}, judged)
}

// HeldJudgement is the judgement that WithHeldJudgement gave ctx, if it did.
func HeldJudgement(ctx context.Context) (Judgement, bool) {
	judged, held := ctx.Value(heldJudgementKey{}).(Judgement)
	return judged, held
}

func ClaimBlockedBy(
	current *model.IssueClaim, actor model.Actor, rule PersonRule, judged Judgement, now time.Time,
) error {
	if judged.Live.fetched && !SameHolder(judged.Holder, current) {
		return ErrHolderUnjudged
	}
	if current == nil || current.Actor.SameAs(actor) {
		return nil
	}
	if rule.Override {
		return nil
	}
	if current.Actor.Kind != "session" {
		return &core.ClaimConflict{Claim: *current, Forcible: rule.Forcible}
	}
	if !judged.Live.fetched {
		return ErrHolderUnjudged
	}
	if judged.Live.holder == nil {
		return nil
	}
	holder := *judged.Live.holder
	taking := core.JudgeClaim(holder.State, holder.LastSeen, now)
	if taking.Takeable {
		return nil
	}
	return &core.ClaimConflict{
		Claim: *current, LiveTitle: holder.Title, State: holder.State,
		LastSeen: taking.LastSeen, TakeableAt: taking.TakeableAt, Forcible: rule.Forcible,
	}
}

// SameHolder is whether left and right are one claim: the same actor, who took it at the same time. An
// answer about the holder of one says nothing about a claim that the same session made anew.
func SameHolder(left, right *model.IssueClaim) bool {
	if left == nil || right == nil {
		return left == right
	}
	return left.Actor.SameAs(right.Actor) && left.At.Equal(right.At)
}

const issueClaimedNow = "greatest(updated_at, now())"

func IssueClaimStatement(key string, holder *model.Actor, at time.Time) (string, []any, error) {
	var actor any
	claimedAt := "null"
	if holder != nil {
		encoded, err := core.EncodeJSON(*holder)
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

func clearIssueClaim(ctx context.Context, tx pgx.Tx, key string) error {
	sql, args, err := IssueClaimStatement(key, nil, time.Time{})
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
	return kind.New(core.IssueOwner(key).Event(actor), actor, model.IssueClaimEventPayload{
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
