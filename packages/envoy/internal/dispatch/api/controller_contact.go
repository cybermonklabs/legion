package api

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func personContact(actor model.Actor) bool {
	return actor.Kind == "user" && (actor.Act == nil || actor.Act.Session == "")
}

func isControllerRole(role string) bool {
	claim, err := contracts.RoleClaimOf(role)
	return err == nil && claim.Project != contracts.NoProject &&
		claim.Role == contracts.ControllerRoleToken(strings.ToLower(claim.Project))
}

func controllerContactRefusal(target string) error {
	return errorf(apicode.ControllerContactForbidden, "Agents cannot send Dispatch messages to %s. Publish a board request to your project's controller role in Envoy. You can also set a priority you may set or contact the issue's architect.", target)
}

func (s *server) preflightControllerMessage(ctx context.Context, target string) error {
	route, err := model.ParseRoute(target)
	if err != nil {
		return nil
	}
	if route.Kind != "role" || isControllerRole(route.ID) || s.deps.Envoy == nil {
		return s.checkControllerContact(ctx, target, "")
	}
	holder, _ := s.deps.Envoy.Role(ctx, route.ID)
	return s.checkControllerContact(ctx, target, holder.SessionID)
}

// The daemon's current binding still identifies a controller whose session is absent from the
// listener. Dispatch can queue that session directly without calling the listener's send route.
// A live controller can hold a role even without a Dispatch binding. The session's watched roles
// name candidates, but only the per-role claim lookup proves that a candidate still holds a role.
func (s *server) checkControllerContact(ctx context.Context, target, session string) error {
	route, err := model.ParseRoute(target)
	if err != nil {
		return nil
	}
	if route.Kind == "role" && isControllerRole(route.ID) {
		return controllerContactRefusal(target)
	}
	if route.Kind == "session" {
		session = route.ID
	}
	if session == "" {
		return nil
	}
	pool, err := s.readyPool()
	if err != nil {
		return err
	}
	var bound bool
	if err := pool.QueryRow(ctx, `select exists (select 1 from project_controllers where session = $1)`, session).Scan(&bound); err != nil {
		return fmt.Errorf("read controller binding for %s: %w", session, err)
	}
	if bound {
		return controllerContactRefusal(target)
	}
	if s.deps.Envoy == nil {
		return nil
	}
	entry, _ := s.deps.Envoy.Session(ctx, session)
	for _, role := range entry.Roles {
		if !isControllerRole(role) {
			continue
		}
		holder, err := s.deps.Envoy.Role(ctx, role)
		if err == nil && holder.SessionID == session {
			return controllerContactRefusal(target)
		}
	}
	// An unreadable Envoy lookup does not prove the session has no claim. The listener checks
	// the current claim at delivery, including when a queued session registers again.
	return nil
}

func (s *server) sendAuthoredDelivery(ctx context.Context, author model.Actor, delivery resolvedDelivery) sendOutcome {
	if !personContact(author) {
		if err := s.checkControllerContact(ctx, delivery.route, delivery.target.attemptSessionID); err != nil {
			return sendOutcome{failure: err.Error()}
		}
	}
	return s.sendResolvedDelivery(ctx, delivery)
}
