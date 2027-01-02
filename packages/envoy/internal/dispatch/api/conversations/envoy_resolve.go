package conversations

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"

	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

func (s *Server) ResolveDeliveryTarget(ctx context.Context, route model.Route, delivery string) DeliveryTarget {
	if s.Deps.Envoy == nil {
		return DeliveryTarget{resolveError: listenerNotConfiguredText}
	}
	var target dispatchenvoy.Session
	var err error
	if route.Kind == "role" {
		target, err = s.Deps.Envoy.Role(ctx, route.ID)
		if errors.Is(err, dispatchenvoy.ErrNoRoleHolder) {
			return unheldRoleTarget(route.ID, err)
		}
	} else {
		target, err = s.Deps.Envoy.SessionIncludingStopped(ctx, route.ID)
		if errors.Is(err, dispatchenvoy.ErrNotFound) {
			return unknownSessionTarget(route.ID, err)
		}
	}
	if err != nil {
		return DeliveryTarget{resolveError: deliveryErrorText(err)}
	}
	found := DeliveryTarget{sessionID: target.SessionID, title: target.Title, holderEpoch: target.HolderEpoch,
		stoppedAnswer: target.State == dispatchenvoy.StateStopped}
	switch {
	case target.State == dispatchenvoy.StateGone:
		found.resolveError = contracts.NoLiveSession + " " + target.SessionID
	case !apiaccess.AdvertisesDelivery(target, delivery):
		found.resolveError = modeRefusalText(target.SessionID, target.Title, delivery)
	}
	return found
}

func modeRefusalText(sessionID, title, delivery string) string {
	return fmt.Sprintf("session %s (%s) does not advertise %s", sessionID, title, delivery)
}

type DeliveryTarget struct {
	sessionID, title, resolveError string
	holderEpoch                    uint64
	redirect                       *handoffRedirect[DeliveryTarget]
	unheldRole                     string
	nobodyHolds                    bool
	// stoppedAnswer is a target that a stopped Legion agent may receive: a stopped session, a session
	// the listener hands off, or a role that its project answers for. The listener names the agent and
	// its registration principal (StoppedAnswerRegistration), if any, before a send.
	stoppedAnswer bool
}

type handoffRedirect[A any] struct {
	keepForRole    string
	listenerAnswer A
}

func unknownSessionTarget(sessionID string, err error) DeliveryTarget {
	answer := DeliveryTarget{sessionID: sessionID, resolveError: contracts.NoLiveSession + " " + sessionID}
	if !dispatchenvoy.HandsOff(err) {
		return answer
	}
	return DeliveryTarget{sessionID: sessionID, stoppedAnswer: true, redirect: &handoffRedirect[DeliveryTarget]{listenerAnswer: answer}}
}

func unheldRoleTarget(roleToken string, err error) DeliveryTarget {
	answer := DeliveryTarget{resolveError: deliveryErrorText(err), nobodyHolds: true}
	if !dispatchenvoy.RoleAnswers(err) {
		if _, _, _, ok := legionclaim.CutClaimToken(roleToken); ok {
			answer.unheldRole = roleToken
		}
		return answer
	}
	return DeliveryTarget{nobodyHolds: true, stoppedAnswer: true,
		redirect: &handoffRedirect[DeliveryTarget]{keepForRole: roleToken, listenerAnswer: answer}}
}

// unheldRoleText is what the listener answers for a role that no session holds.
func unheldRoleText(role string) string { return "no holder for role " + role }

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

type AttemptClaim struct {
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
