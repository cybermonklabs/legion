package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolefence"
)

const replyForbiddenSession = "session may reply only to its own delivery, to one sent for a role it holds while it is live, or to one the listener handed it from a session it replaced"

func attemptIsFor(attemptSession, session string) bool {
	return attemptSession != "" && attemptSession == session
}

type roleHolderReply struct {
	route string
	named bool
	epoch uint64
}

func (r roleHolderReply) allows(route string) bool {
	return r.named && r.route == route
}

func (s *server) roleHolderReplyOf(ctx context.Context, q core.Queryer, actor model.Actor, actsFor, id, query string, args ...any) (roleHolderReply, error) {
	if _, err := uuid.Parse(id); err != nil {
		return roleHolderReply{}, nil
	}
	var route string
	var attemptSession *string
	err := q.QueryRow(ctx, query, append([]any{id}, args...)...).Scan(&route, &attemptSession)
	if errors.Is(err, pgx.ErrNoRows) {
		return roleHolderReply{}, nil
	}
	if err != nil {
		return roleHolderReply{}, fmt.Errorf("read the route and the attempt that the reply to %s answers: %w", id, err)
	}
	return s.lookUpRoleHolderReply(ctx, route, attemptSession, actor, actsFor)
}

// roleReplier is what Envoy says of a session that answers an attempt: whether it may answer another
// session's, and whether it takes one that was kept for nobody. again marks the answer to a second
// question, which stands in for the epoch that the attempt itself holds.
type roleReplier struct {
	reply roleHolderReply
	kept  keptRoleReplier
	again bool
}

// epochFor is the epoch under which session answers the attempt, 0 for none, and whether it takes a kept one.
func (by roleReplier) epochFor(target, attemptSession, state, session string, stored uint64) (epoch uint64, takesKept bool) {
	switch {
	case by.kept.takes(target, attemptSession, state, session):
		return by.kept.epoch, true
	case !by.again && attemptIsFor(attemptSession, session):
		return stored, false
	}
	return by.reply.epoch, false
}

func (s *server) callerPrincipal(r *http.Request) (string, error) {
	actor, resolved, err := s.BrokerCredentialActor(r)
	if err != nil {
		return "", err
	}
	if !resolved || actor.Credential == nil {
		return "", nil
	}
	return actor.Credential.Principal, nil
}

func (s *server) lookUpRoleHolderReply(ctx context.Context, route string, attemptSession *string, actor model.Actor, actsFor string) (roleHolderReply, error) {
	verdict := roleHolderReply{route: route}
	parsed, err := model.ParseRoute(route)
	if err != nil || s.Deps.Envoy == nil || (attemptSession != nil && *attemptSession == actor.ID) {
		return verdict, nil
	}
	switch parsed.Kind {
	case "role":
		holder, err := s.Deps.Envoy.Role(ctx, parsed.ID)
		if errors.Is(err, dispatchenvoy.ErrUnavailable) {
			return verdict, roleHolderUnread(route, err)
		}
		verdict.named = err == nil && holder.SessionID == actor.ID && holder.State == dispatchenvoy.StateLive
		if verdict.named {
			verdict.epoch = holder.HolderEpoch
		}
	case "session":
		if attemptSession == nil {
			return verdict, nil
		}
		successors, err := s.Deps.Envoy.Successors(ctx, *attemptSession)
		if errors.Is(err, dispatchenvoy.ErrUnavailable) {
			return verdict, core.Errorf(apicode.EnvoyUnavailable,
				"the Envoy listener did not say which sessions replaced %s, so Dispatch cannot tell whether this session may answer this delivery: %s", *attemptSession, err.Error())
		}
		if err == nil && successors.ReadPending {
			return verdict, core.Errorf(apicode.EnvoyUnavailable,
				"the Envoy listener cannot yet read which sessions replaced %s, so Dispatch cannot tell whether this session may answer this delivery", *attemptSession)
		}
		verdict.named = err == nil && slices.Contains(successors.Successors, actor.ID) && actsForSuccessorPrincipal(actor, actsFor, successors.Principal)
	}
	return verdict, nil
}

func roleHolderUnread(route string, err error) error {
	return core.Errorf(apicode.EnvoyUnavailable,
		"Envoy did not say who holds %s, so Dispatch cannot tell whether this session may answer this delivery: %s", route, err.Error())
}

// answerForRole runs answer, and once more where a later holder has acted for the role and actor holds
// it again by now. Its error is the refusal of a former holder, or answer's own.
func (s *server) answerForRole(ctx context.Context, actor model.Actor, by roleReplier, answer func(by roleReplier) (superseded string, err error)) error {
	role, err := answer(by)
	if role == "" || err != nil {
		return err
	}
	route := "role:" + role
	holder, err := s.Deps.RoleHolders.Holder(ctx, role)
	switch {
	case err == nil && holder.SessionID == actor.ID && holder.State == dispatchenvoy.StateLive:
		role, err = answer(roleReplier{
			reply: roleHolderReply{route: route, named: true, epoch: holder.Epoch},
			kept:  keptRoleReplier{target: route, holder: actor.ID, epoch: holder.Epoch},
			again: true,
		})
		if role == "" || err != nil {
			return err
		}
	case err != nil && !errors.Is(err, dispatchenvoy.ErrNoRoleHolder):
		return roleHolderUnread(route, err)
	}
	return core.Errorf(apicode.RoleHolderSuperseded,
		"another session has held %s and acted for it since this session did, so this answer is not the role's", route)
}

// servedRole is the role that target names where Envoy's role service says who holds it, and "" otherwise.
func (s *server) servedRole(target string) string {
	if s.Deps.RoleHolders == nil {
		return ""
	}
	return routeRole(target)
}

func (s *server) raiseRole(ctx context.Context, tx pgx.Tx, target string, epoch uint64) (superseded string, err error) {
	return s.fenceRole(target, epoch, func(role string) error { return rolefence.Raise(ctx, tx, role, epoch) })
}

func (s *server) checkRole(ctx context.Context, q core.Queryer, target string, epoch uint64) (superseded string, err error) {
	return s.fenceRole(target, epoch, func(role string) error { return rolefence.Check(ctx, q, role, epoch) })
}

func (s *server) fenceRole(target string, epoch uint64, fence func(role string) error) (superseded string, err error) {
	role := s.servedRole(target)
	if role == "" || epoch == 0 {
		return "", nil
	}
	err = fence(role)
	if errors.Is(err, rolefence.ErrSuperseded) {
		return role, nil
	}
	return "", err
}

// unansweredAtCall leaves a question that Envoy did not answer to the call, which asks again.
func unansweredAtCall(err error) (*core.RuleAtCall, error) {
	var refusal *apicode.Refused
	if errors.As(err, &refusal) && refusal.Code == apicode.EnvoyUnavailable {
		return core.RuleAtCallOf(refusal.Code, refusal.Message), nil
	}
	return nil, err
}

func actsForSuccessorPrincipal(actor model.Actor, actsFor, principal string) bool {
	if !actor.Proven {
		return true
	}
	return actsFor != "" && actsFor == principal
}
