package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/roleholder"
)

var errStaleResolution = errors.New("listener resolution is stale")

const resolutionAttempts = 2

func resolveThenLock[R, T any](
	ctx context.Context,
	resolve func(context.Context) (R, error),
	write func(context.Context, R) (T, error),
	stale error,
) (T, error) {
	var zero T
	for range resolutionAttempts {
		resolved, err := resolve(ctx)
		if err != nil {
			return zero, err
		}
		result, err := write(ctx, resolved)
		if !errors.Is(err, errStaleResolution) {
			return result, err
		}
	}
	return zero, stale
}

func (s *server) resolveDeliveryTarget(ctx context.Context, route model.Route, delivery string) deliveryTarget {
	if s.deps.Envoy == nil {
		return deliveryTarget{resolveError: listenerNotConfiguredText}
	}
	var target dispatchenvoy.Session
	var err error
	if route.Kind == "role" {
		target, err = s.deps.Envoy.Role(ctx, route.ID)
		if errors.Is(err, dispatchenvoy.ErrNoRoleHolder) {
			return unheldRoleTarget(route.ID, err)
		}
	} else {
		target, err = s.deps.Envoy.SessionIncludingStopped(ctx, route.ID)
		if errors.Is(err, dispatchenvoy.ErrNotFound) {
			return unknownSessionTarget(route.ID, err)
		}
	}
	if err != nil {
		return deliveryTarget{resolveError: deliveryErrorText(err)}
	}
	if target.State == dispatchenvoy.StateGone {
		return deliveryTarget{
			sessionID: target.SessionID, title: target.Title, resolveError: contracts.NoLiveSession + " " + target.SessionID,
		}
	}
	if !advertisesDelivery(target, delivery) {
		return deliveryTarget{sessionID: target.SessionID, title: target.Title,
			resolveError: fmt.Sprintf("session %s (%s) does not advertise %s", target.SessionID, target.Title, delivery)}
	}
	return deliveryTarget{sessionID: target.SessionID, title: target.Title}
}

var (
	errDeliveryReachDenied = errors.New("delivery target is outside the writer's reach")
	errDeliveryReachUnread = errors.New("could not read the writer's delivery reach")
)

func (s *server) resolveReachedDelivery(
	ctx context.Context, judge func(model.Route) (bool, error), address, target, delivery string,
) (ResolvedMention, error) {
	route, err := model.ParseRoute(target)
	if err != nil {
		return ResolvedMention{Target: target, Delivery: delivery, ResolveError: err.Error()}, nil
	}
	var pinned string
	if route.Kind == "session" {
		pinned = route.ID
	}
	if err := s.requireDeliveryReach(ctx, judge, address, pinned); err != nil {
		return ResolvedMention{}, err
	}
	resolved := resolvedMention(target, delivery, s.resolveDeliveryTarget(ctx, route, delivery))
	if holder := resolved.attemptSessionID; holder != "" && holder != pinned {
		if err := s.requireDeliveryReach(ctx, judge, address, holder); err != nil {
			return ResolvedMention{}, err
		}
	}
	return resolved, nil
}

func (s *server) requireDeliveryReach(ctx context.Context, judge func(model.Route) (bool, error), address, session string) error {
	allowed, err := s.deliveryReach(ctx, judge, address, session)
	if err != nil {
		return fmt.Errorf("%w: %w", errDeliveryReachUnread, err)
	}
	if !allowed {
		return errDeliveryReachDenied
	}
	return nil
}

func (s *server) deliveryReach(
	ctx context.Context, judge func(model.Route) (bool, error), address, session string,
) (bool, error) {
	route, err := model.ParseRoute(address)
	if err != nil {
		return false, err
	}
	if allowed, err := judge(route); err != nil {
		return false, err
	} else if !allowed {
		if allowed, err := s.deliveryAddressesController(ctx, route, ""); err != nil || !allowed {
			return false, err
		}
	}
	if session == "" || (route.Kind == "session" && route.ID == session) {
		return true, nil
	}
	if allowed, err := judge(model.Route{Kind: "session", ID: session}); err != nil || allowed {
		return allowed, err
	}
	return s.deliveryAddressesController(ctx, route, session)
}

func (s *server) deliveryAddressesController(ctx context.Context, route model.Route, session string) (bool, error) {
	if s.deps.Envoy == nil {
		return false, nil
	}
	if route.Kind == "session" {
		if session != "" && session != route.ID {
			return false, nil
		}
		session = route.ID
	}
	controllers, err := s.readFollowerControllerRoles(ctx)
	if err != nil {
		return false, err
	}
	if route.Kind == "role" {
		if _, configured := controllers[route.ID]; !configured || session == "" {
			return configured, nil
		}
		return s.isDeliveryControllerHolder(ctx, route.ID, session)
	}
	var unread error
	for controller := range controllers {
		holds, err := s.isDeliveryControllerHolder(ctx, controller, session)
		if holds {
			return true, nil
		}
		if err != nil && unread == nil {
			unread = err
		}
	}
	return false, unread
}

func (s *server) isDeliveryControllerHolder(ctx context.Context, controller, session string) (bool, error) {
	holder, err := s.deps.Envoy.Role(ctx, controller)
	if errors.Is(err, dispatchenvoy.ErrNoRoleHolder) {
		return false, nil
	}
	return err == nil && holder.SessionID == session && roleholder.HoldsControllerRole(holder.State, holder.HolderHandedBack), err
}

type deliveryTarget struct {
	sessionID, title, resolveError string
	redirect                       *handoffRedirect[deliveryTarget]
	unheldRole                     string
}

type handoffRedirect[A any] struct {
	keepForRole    string
	listenerAnswer A
}

func unknownSessionTarget(sessionID string, err error) deliveryTarget {
	answer := deliveryTarget{sessionID: sessionID, resolveError: contracts.NoLiveSession + " " + sessionID}
	if !dispatchenvoy.HandsOff(err) {
		return answer
	}
	return deliveryTarget{sessionID: sessionID, redirect: &handoffRedirect[deliveryTarget]{listenerAnswer: answer}}
}

func unheldRoleTarget(roleToken string, err error) deliveryTarget {
	answer := deliveryTarget{resolveError: deliveryErrorText(err)}
	if !dispatchenvoy.RoleAnswers(err) {
		if _, _, _, ok := legionclaim.CutClaimToken(roleToken); ok {
			answer.unheldRole = roleToken
		}
		return answer
	}
	return deliveryTarget{redirect: &handoffRedirect[deliveryTarget]{keepForRole: roleToken, listenerAnswer: answer}}
}

func advertisesDelivery(target dispatchenvoy.Session, delivery string) bool {
	if target.State == dispatchenvoy.StateStopped && len(target.Capabilities) == 0 {
		return true
	}
	return hasCapability(target.Capabilities, delivery)
}

func hasCapability(capabilities []string, value string) bool {
	for _, capability := range capabilities {
		if capability == value {
			return true
		}
	}
	return false
}

const listenerNotConfiguredText = "envoy listener: ENVOY_URL is not configured"

const listenerUnreachablePrefix = "envoy listener: "

const listenerAnsweredPrefix = "envoy listener answered: "

const listenerAccountTokenPrefix = "envoy listener account token: "

func deliveryErrorText(err error) string {
	reason := strings.TrimPrefix(err.Error(), "envoy listener unavailable: ")
	switch {
	case errors.Is(err, dispatchenvoy.ErrAccountToken):
		return listenerAccountTokenPrefix + err.Error()
	case errors.Is(err, dispatchenvoy.ErrUnreachable):
		return listenerUnreachablePrefix + reason
	case errors.Is(err, dispatchenvoy.ErrUnavailable):
		return listenerAnsweredPrefix + reason
	}
	return err.Error()
}

const listenerTakeoverWindow = 12 * time.Second

func retryableDeliveryFailure(failure string) bool {
	switch {
	case failure == listenerNotConfiguredText:
		return false
	case failure == receiptTimeoutText,
		failure == storeUnconfirmedText,
		strings.HasPrefix(failure, listenerUnreachablePrefix),
		strings.HasPrefix(failure, listenerAccountTokenPrefix),
		strings.HasPrefix(failure, contracts.NoLiveSession):
		return true
	}
	return false
}

type attemptClaim struct {
	attempt   int
	claimedAt time.Time
}

func deliveryOutcome(deliveryError string, queued bool) (string, *string) {
	switch {
	case deliveryError != "":
		return model.DeliveryStateFailed, &deliveryError
	case queued:
		return model.DeliveryStateQueued, nil
	}
	return model.DeliveryStateSent, nil
}

func receiptError(failure *string) string {
	if failure == nil {
		return ""
	}
	return *failure
}

func settleDeliveryAttempt[T any](
	ctx context.Context,
	s *server,
	reported T,
	settle func(context.Context, pgx.Tx) (T, error),
	answered func(context.Context, pgx.Tx) (row T, mine bool, replyID *string, err error),
	receiptOf func(T) model.Event,
	stated func(b *store.WriteBatch, attempt T) error,
) (T, error) {
	var zero T
	tx, err := s.begin(ctx)
	if err != nil {
		return zero, err
	}
	defer tx.Rollback(ctx)
	if err := s.deps.Events.LockOwners(ctx, tx, receiptOf(reported)); err != nil {
		return zero, err
	}
	var attempt T
	wrote := false
	if settle != nil {
		attempt, err = settle(ctx, tx)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return zero, err
		}
		wrote = err == nil
	}
	if !wrote {
		settled, mine, replyID, err := answered(ctx, tx)
		if err != nil {
			return zero, err
		}
		if !mine || replyID == nil {
			if err := tx.Commit(ctx); err != nil {
				return zero, err
			}
			return settled, nil
		}
		attempt = settled
	}
	var event model.Event
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		if err := s.deps.Events.QueueAppend(b, receiptOf(attempt), func(written model.Event) { event = written }); err != nil {
			return err
		}
		if stated == nil || !wrote {
			return nil
		}
		return stated(b, attempt)
	}); err != nil {
		return zero, err
	}
	if err := tx.Commit(ctx); err != nil {
		return zero, err
	}
	s.publish(ctx, event)
	return attempt, nil
}
