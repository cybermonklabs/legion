package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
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

// ClaimHolderFor is ClaimHolder in an answer to viewer, without the title of a session that the list of agents does not show them.
func (s *Server) ClaimHolderFor(ctx context.Context, q Queryer, viewer model.Viewer, holder model.Actor, liveTitle string) string {
	if holder.Kind == "session" && !s.seesHolder(ctx, q, viewer, holder.ID) {
		holder.Origin, liveTitle = nil, ""
	}
	return ClaimHolder(holder, liveTitle)
}

// ClaimHolderInAnswer is ClaimHolderFor the caller of r, whose handler holds no transaction open.
func (s *Server) ClaimHolderInAnswer(r *http.Request, holder model.Actor, liveTitle string) string {
	if holder.Kind == "session" && !s.callerSeesHolder(r, holder.ID) {
		holder.Origin, liveTitle = nil, ""
	}
	return ClaimHolder(holder, liveTitle)
}

func (s *Server) callerSeesHolder(r *http.Request, session string) bool {
	r, viewer, resolved, err := s.RequestViewerOf(r)
	if err != nil {
		s.logUnjudgedHolder(r.Context(), err)
		return false
	}
	return !resolved || s.seesHolder(r.Context(), s.Database(), viewer, session)
}

func (s *Server) callerSeesEveryRow(r *http.Request) bool {
	r, viewer, resolved, err := s.RequestViewerOf(r)
	if err != nil {
		s.Log().WarnContext(r.Context(), "dispatch: the repeated refusal of a broadcast leaves without its agents, since it could not be read which agents its caller sees",
			append([]any{"operation", RouteName(r.Context())}, apirefusal.LogFields(err)...)...)
		return false
	}
	return !resolved || access.SeesEveryRow(viewer)
}

func (s *Server) seesHolder(ctx context.Context, q Queryer, viewer model.Viewer, session string) bool {
	seen, err := s.ProjectVisibleSessions(ctx, q, []string{session}, viewer)
	if err != nil {
		s.logUnjudgedHolder(ctx, err)
	}
	return seen[session]
}

func (s *Server) logUnjudgedHolder(ctx context.Context, err error) {
	s.Log().WarnContext(ctx, "dispatch: the refusal of a claim leaves without its holder's title, since it could not be read whether its caller sees that agent",
		append([]any{"operation", RouteName(ctx)}, apirefusal.LogFields(err)...)...)
}

var holderRefusals = []apicode.Code{apicode.IssueClaimed, apicode.ClaimContended}

func (s *Server) withoutHiddenAgent(r *http.Request, body []byte) ([]byte, error) {
	var refused struct {
		Code  string            `json:"code"`
		Claim *model.IssueClaim `json:"claim"`
	}
	if json.Unmarshal(body, &refused) != nil {
		return body, nil
	}
	hidden := false
	switch {
	case refused.Code == apicode.BroadcastEmpty.Name():
		hidden = !s.callerSeesEveryRow(r)
	case slices.ContainsFunc(holderRefusals, func(code apicode.Code) bool { return code.Name() == refused.Code }):
		hidden = refused.Claim != nil && refused.Claim.Actor.Kind == "session" && !s.callerSeesHolder(r, refused.Claim.Actor.ID)
	}
	if !hidden {
		return body, nil
	}
	body, err := replaceMember(body, "error", func([]byte) ([]byte, error) { return json.Marshal(keptRefusalText) })
	if err != nil {
		return nil, err
	}
	return apirefusal.RestatedProblem(body)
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
	return c.saidOf(ClaimHolder(c.claim.Actor, c.liveTitle))
}

func (c *claimConflict) saidOf(holder string) string {
	at := c.claim.At.UTC().Format(time.RFC3339)
	alternative := "or any human can"
	if c.forcible {
		alternative = "or a human can force the claim"
	}
	if c.claim.Actor.Kind != "session" {
		return fmt.Sprintf("%s claimed this issue at %s; ask %s to release it, %s",
			holder, at, c.claim.Actor.ID, alternative)
	}
	switch {
	case c.state == envoy.StateUnresponsive && c.lastSeen.IsZero():
		return fmt.Sprintf(
			"%s claimed this issue at %s and is unresponsive, not gone; ask that session to release it, %s",
			holder, at, alternative,
		)
	case c.state == envoy.StateUnresponsive:
		return fmt.Sprintf(
			"%s claimed this issue at %s and is unresponsive since %s, not gone: it keeps the claim until %s; "+
				"ask that session to release it, %s",
			holder, at,
			c.lastSeen.UTC().Format(time.RFC3339), c.takeableAt.UTC().Format(time.RFC3339), alternative,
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

type holderLiveness struct {
	fetched bool
	holder  *envoy.Session
}

var ErrHolderUnjudged = errors.New("claim holder was not covered by the liveness snapshot")

func (s *Server) FetchHolderLiveness(ctx context.Context, q Queryer, holder model.IssueClaim, viewer model.Viewer) (holderLiveness, error) {
	if s.Deps.Envoy == nil {
		return holderLiveness{}, Errorf(apicode.EnvoyUnavailable,
			"ENVOY_URL is not configured, so Dispatch cannot tell whether %s is still working",
			s.ClaimHolderFor(ctx, q, viewer, holder.Actor, ""))
	}
	session, err := s.Deps.Envoy.Session(ctx, holder.Actor.ID)
	if errors.Is(err, envoy.ErrNotFound) {
		return holderLiveness{fetched: true}, nil
	}
	if err != nil {
		if errors.Is(err, envoy.ErrUnavailable) {
			s.Log().Warn("dispatch: the Envoy listener did not say whether a claim's holder is still working",
				append([]any{"code", apicode.EnvoyUnavailable.Name(), "operation", RouteName(ctx)}, apirefusal.LogFields(err)...)...)
			return holderLiveness{}, Errorf(apicode.EnvoyUnavailable,
				"the Envoy listener did not say whether %s is still working", s.ClaimHolderFor(ctx, q, viewer, holder.Actor, ""))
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
