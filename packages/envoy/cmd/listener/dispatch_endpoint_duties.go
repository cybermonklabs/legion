package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

// errBadEndpointRequest is a request that decodes and that its endpoint refuses for good.
type errBadEndpointRequest string

func (e errBadEndpointRequest) Error() string { return string(e) }

func serveDispatchEndpoint(ctx context.Context, d *listenerDeps, logger *logging.Logger, call endpointCall, data []byte) endpointCall {
	switch call.endpoint {
	case native.DispatchEndpointInterestsList:
		request, err := listenerwire.DecodeInterestsListRequest(data)
		if err != nil {
			return call.badRequest(err)
		}
		return call.settle(listInterests(d, request))
	case native.DispatchEndpointInterestsUnfollow:
		request, err := listenerwire.DecodeInterestsUnfollowRequest(data)
		if err != nil {
			return call.badRequest(err)
		}
		return call.settle(unfollow(ctx, d, request))
	case native.DispatchEndpointSendsResolve:
		form, err := listenerwire.DecodeSendsResolveForm(data)
		switch {
		case err != nil:
			return call.badRequest(err)
		case form.Read != nil:
			return call.settle(readSendSession(ctx, d, *form.Read))
		case form.Move != nil:
			return call.settle(readSessionMove(ctx, d, *form.Move))
		}
		return call.settle(resolveSend(ctx, d, logger, *form.Act))
	case native.DispatchEndpointSessionsSuccessors:
		request, err := listenerwire.DecodeSessionsSuccessorsRequest(data)
		if err != nil {
			return call.badRequest(err)
		}
		return call.settle(successorsForDispatch(ctx, d, logger, request))
	case native.DispatchEndpointSessionsRoles:
		request, err := listenerwire.DecodeSessionsRolesRequest(data)
		if err != nil {
			return call.badRequest(err)
		}
		return call.settle(sessionRoles(d, request))
	}
	return call.unavailable(listenerwire.DispatchUnavailableFailed, fmt.Errorf("this listener has no duty for the endpoint %s", call.endpoint))
}

// settle answers a duty's failure as unavailable, since its caller may ask again, but for a refusal
// of the request itself.
func (c endpointCall) settle(outcome string, body any, err error) endpointCall {
	var bad errBadEndpointRequest
	switch {
	case err == nil:
		return c.with(outcome, body)
	case errors.As(err, &bad):
		return c.badRequest(err)
	case errors.Is(err, kvwatch.ErrRefilling), errors.Is(err, store.ErrRoleViewNotReady), errors.Is(err, session.ErrKnownSessionsUnavailable):
		return c.unavailable(listenerwire.DispatchUnavailableRefilling, err)
	}
	return c.unavailable(listenerwire.DispatchUnavailableFailed, err)
}

func listInterests(d *listenerDeps, request listenerwire.InterestsListRequest) (string, any, error) {
	rows, err := listedInterests(d.registry, d.sessions, d.known, nil, request.Subject)
	const outcome = listenerwire.DispatchOutcomeInterests
	return outcome, listenerwire.InterestsListAnswer{RequestID: request.RequestID, Outcome: outcome, Interests: rows}, err
}

func unfollow(ctx context.Context, d *listenerDeps, request listenerwire.InterestsUnfollowRequest) (string, any, error) {
	if asker := request.Asker; asker.Kind == listenerwire.UnfollowAskerSession && asker.SessionID != request.SessionID {
		return "", nil, errBadEndpointRequest("a session asks for the removal of its own follows alone")
	}
	if slices.ContainsFunc(request.Topics, store.TopicOfRole) {
		return "", nil, errBadEndpointRequest("a role's topic is no follow: its removal hands the role back")
	}
	removal, err := removeInterests(ctx, d, request.SessionID, request.Topics, store.RoleReleaseAuthority{})
	switch {
	case errors.Is(err, bus.ErrRefused):
		removal, err = store.InterestRemoval{Removed: []string{}}, nil
	case err == nil && len(removal.Removed) != 0:
		err = recordRemoval(ctx, d, request.SessionID)
	}
	const outcome = listenerwire.DispatchOutcomeRemoved
	return outcome, listenerwire.InterestsUnfollowAnswer{RequestID: request.RequestID, Outcome: outcome, Removed: removal.Removed}, err
}

// recordRemoval fails where the known-session record can still name the removed topics: a publish
// counts its recipients by the record, and only a caller that hears of the failure asks again.
func recordRemoval(ctx context.Context, d *listenerDeps, sessionID string) error {
	// A store that has not opened its bucket writes nothing and answers no error.
	unopened := d.known.Unreadable()
	err := writeFollowedTopics(ctx, d, sessionID, sentSeries(d.checkCounters.RecordWrites, "term", "unsubscribe"), false)
	if err == nil && unopened {
		return fmt.Errorf("write the known-session record of session %s: %w", sessionID, session.ErrKnownSessionsUnavailable)
	}
	return err
}

// holdsProject reads the entry alone. The known-session record's projects are those of an earlier
// token, which the session may hold no longer.
func (t sendTarget) holdsProject(project *string) bool {
	return project == nil || slices.Contains(t.entry.Projects, *project)
}

func resolveSend(ctx context.Context, d *listenerDeps, logger *logging.Logger, request listenerwire.SendsResolveRequest) (string, any, error) {
	answered := func(outcome string, answer listenerwire.SendsResolveAnswer) (string, any, error) {
		answer.RequestID, answer.Outcome = request.RequestID, outcome
		return outcome, answer, nil
	}
	unknown := func() (string, any, error) {
		return answered(listenerwire.DispatchOutcomeUnknown, listenerwire.SendsResolveAnswer{Error: contracts.NoLiveSession + " " + request.SessionID})
	}
	switch {
	case isTaskSubagentAddress(request.SessionID):
		return "", nil, errBadEndpointRequest("a task subagent's address takes plain direct agent messages alone")
	case strings.HasPrefix(contracts.AgentSendDedupeKey(request.SessionID, ""), takenFrameKeyPrefix):
		return "", nil, errBadEndpointRequest("session_id is reserved for the listener's takeover copies")
	case !natsgrant.SessionToken(request.SessionID):
		return unknown()
	}
	target, err := readDispatchTarget(ctx, d, request.SessionID, sendRequestBound(sendSessionReadTimeout), request.Project)
	switch {
	case errors.Is(err, bus.ErrRefused):
		return unknown()
	case err != nil && !errors.Is(err, nats.ErrKeyNotFound):
		return "", nil, err
	case target.hasEntry && !target.holdsProject(request.Project):
		return answered(listenerwire.DispatchOutcomeOutsideProjects, listenerwire.SendsResolveAnswer{})
	}
	duty := sendDuty{address: request.SessionID, subject: request.Subject, payload: request.Envelope.Payload}
	var read legionEntryRead
	if request.Project == nil {
		duty.handOff = legionHandOff(d, request.SessionID, request.Envelope, !request.Handoff || request.ConnectedOnly, &read)
	}
	decision, err := decideSend(ctx, d, target, duty)
	if errors.Is(err, bus.ErrRefused) {
		return "", nil, errBadEndpointRequest(err.Error())
	}
	if err != nil {
		return "", nil, err
	}
	if decision.wakeOwed {
		reportAgentWake(d, logger, request.SessionID, bus.MsgIDKey(request.Envelope), read)
	}
	switch decision.outcome {
	case "":
	case listenerwire.DispatchOutcomeUnknown:
		return answered(decision.outcome, listenerwire.SendsResolveAnswer{
			Error: noLiveSession(d.sessions, request.SessionID, target.entry, target.state).Error,
		})
	default:
		return answered(decision.outcome, listenerwire.SendsResolveAnswer{Error: decision.refusal})
	}
	connection := target.connection(ctx, d, logger)
	var answer listenerwire.SendsResolveAnswer
	if epoch, streamID := directSendReceiver(ctx, d, target, request.Envelope, request.DirectSend, request.ConnectedOnly); epoch != "" {
		answer.DirectSend = &listenerwire.DirectSendReceiver{Epoch: epoch, StreamID: streamID}
	}
	return answered(connection, answer)
}

func readSendSession(ctx context.Context, d *listenerDeps, request listenerwire.SendsResolveReadRequest) (string, any, error) {
	target, err := readDispatchTarget(ctx, d, request.SessionID, sendRequestBound(roleHolderReadTimeout), request.Project)
	answer := listenerwire.SendsResolveAnswer{RequestID: request.RequestID}
	resolved := listenerwire.ResolvedSession{
		SessionID: request.SessionID, State: listenerwire.ResolvedUnknown,
		LastSeen: lastSeenOf(d.sessions, request.SessionID, target.entry),
		Title:    target.entry.Title, Capabilities: append([]string{}, target.entry.Capabilities...),
	}
	switch {
	case errors.Is(err, bus.ErrRefused):
	case err != nil && !errors.Is(err, nats.ErrKeyNotFound):
		return "", nil, err
	case target.hasEntry && !target.holdsProject(request.Project):
		answer.Outcome = listenerwire.DispatchOutcomeOutsideProjects
		return answer.Outcome, answer, nil
	case target.hasEntry:
		resolved.State = string(target.state)
	case target.recorded:
		resolved.State = listenerwire.ResolvedStopped
		resolved.Title, resolved.Capabilities = target.known.Title, append([]string{}, target.known.Capabilities...)
		resolved.LastSeen = stoppedLastSeen(d.sessions, request.SessionID, target.entry, target.known)
	default:
		if target.entry.UpdatedAt != 0 {
			resolved.State = listenerwire.ResolvedGone
		}
		resolved.Handoff = request.Project == nil && d.handoff.handsOffSession(ctx, request.SessionID, session.Gone, nil)
	}
	answer.Outcome, answer.Session = listenerwire.DispatchOutcomeSession, &resolved
	return answer.Outcome, answer, nil
}

func readSessionMove(ctx context.Context, d *listenerDeps, request listenerwire.SendsResolveMoveRequest) (string, any, error) {
	answer := listenerwire.SendsResolveAnswer{RequestID: request.RequestID}
	var missing *moveReadMissing
	var err error
	if request.ReadOnly == listenerwire.ResolveReadLiveMove {
		var registration listenerwire.LiveMoveRegistration
		registration, missing, err = liveMoveRegistration(ctx, d, request.SessionID)
		answer.Outcome, answer.Registration = listenerwire.DispatchOutcomeRegistration, &registration
	} else {
		var owner listenerwire.StoppedMoveOwner
		owner, missing, err = stoppedMoveOwner(ctx, d, request.SessionID)
		answer.Outcome, answer.Owner = listenerwire.DispatchOutcomeOwner, &owner
	}
	if errors.Is(err, bus.ErrRefused) {
		missing, err = missingMoveRead(contracts.NoLiveSession+" "+request.SessionID), nil
	}
	if missing != nil {
		answer = listenerwire.SendsResolveAnswer{RequestID: request.RequestID, Outcome: listenerwire.DispatchOutcomeNotFound, Error: missing.text}
	}
	return answer.Outcome, answer, err
}

func successorsForDispatch(ctx context.Context, d *listenerDeps, logger *logging.Logger, request listenerwire.SessionsSuccessorsRequest) (string, any, error) {
	successors, err := sessionSuccessors(ctx, d, request.SessionID, nil, nil, true, logger)
	var unchecked successorUnchecked
	if errors.Is(err, bus.ErrRefused) && !errors.As(err, &unchecked) {
		successors, err = listenerwire.SessionSuccessors{SessionID: request.SessionID, Successors: []string{}}, nil
	}
	const outcome = listenerwire.DispatchOutcomeSuccessors
	return outcome, listenerwire.SessionsSuccessorsAnswer{RequestID: request.RequestID, Outcome: outcome, Successors: &successors}, err
}

func sessionRoles(d *listenerDeps, request listenerwire.SessionsRolesRequest) (string, any, error) {
	held, err := d.registry.RolesBySession()
	sessions := make([]listenerwire.SessionRoles, 0, len(held))
	for sessionID, roles := range held {
		sessions = append(sessions, listenerwire.SessionRoles{SessionID: sessionID, Roles: roles})
	}
	slices.SortFunc(sessions, func(a, b listenerwire.SessionRoles) int { return strings.Compare(a.SessionID, b.SessionID) })
	const outcome = listenerwire.DispatchOutcomeRoles
	return outcome, listenerwire.SessionsRolesAnswer{RequestID: request.RequestID, Outcome: outcome, Sessions: sessions}, err
}
