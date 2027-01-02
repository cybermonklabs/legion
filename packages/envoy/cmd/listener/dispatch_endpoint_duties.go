package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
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

type errBadEndpointRequest string

func (e errBadEndpointRequest) Error() string { return string(e) }

// withDispatchAuthorization gives ctx the authorization that a request of Dispatch's verified principal has on the HTTP
// routes: a hub admits Dispatch's NATS user alone to the endpoints' subjects.
func withDispatchAuthorization(ctx context.Context, d *listenerDeps) context.Context {
	request := (&http.Request{}).WithContext(context.WithValue(ctx, dispatchPrivateKey{}, true))
	return authorizeMailRequest(request, d).Context()
}

func serveDispatchEndpoint(ctx context.Context, d *listenerDeps, logger *logging.Logger, call endpointCall, data []byte) endpointCall {
	ctx = withDispatchAuthorization(ctx, d)
	switch call.endpoint {
	case native.DispatchEndpointInterestsList:
		request, err := listenerwire.DecodeInterestsListRequest(data)
		if err != nil {
			return call.badRequest(err)
		}
		return call.settle(listInterests(ctx, d, request))
	case native.DispatchEndpointInterestsUnfollow:
		request, err := listenerwire.DecodeInterestsUnfollowRequest(data)
		if err != nil {
			return call.badRequest(err)
		}
		return call.settle(unfollow(ctx, d, logger, request))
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
		return call.settle(sessionRoles(ctx, d, request))
	}
	return call.unavailable(listenerwire.DispatchUnavailableFailed, fmt.Errorf("this listener has no duty for the endpoint %s", call.endpoint))
}

func (c endpointCall) settle(outcome string, body any, err error) endpointCall {
	var bad errBadEndpointRequest
	switch {
	case err == nil:
		return c.with(outcome, body)
	case errors.As(err, &bad):
		return c.badRequest(err)
	case c.acts && leavesStoreUnsettled(err):
		return c.unavailable(listenerwire.DispatchUnavailableMaybeStored, err)
	case errors.Is(err, kvwatch.ErrRefilling), errors.Is(err, store.ErrRoleViewNotReady), errors.Is(err, session.ErrKnownSessionsUnavailable),
		errors.Is(err, errPrivateProjectsUnknown):
		return c.unavailable(listenerwire.DispatchUnavailableRefilling, err)
	case errors.Is(err, errListenerStopping):
		return c.unavailable(listenerwire.DispatchUnavailableBusy, err)
	}
	return c.unavailable(listenerwire.DispatchUnavailableFailed, err)
}

func listInterests(ctx context.Context, d *listenerDeps, request listenerwire.InterestsListRequest) (string, any, error) {
	rows, err := listedInterests(ctx, d.registry, d.sessions, d.known, nil, request.Subject)
	const outcome = listenerwire.DispatchOutcomeInterests
	return outcome, listenerwire.InterestsListAnswer{RequestID: request.RequestID, Outcome: outcome, Interests: rows}, err
}

func unfollow(ctx context.Context, d *listenerDeps, logger *logging.Logger, request listenerwire.InterestsUnfollowRequest) (string, any, error) {
	if asker := request.Asker; asker.Kind == listenerwire.UnfollowAskerSession && asker.SessionID != request.SessionID {
		return "", nil, errBadEndpointRequest("a session asks for the removal of its own follows alone")
	}
	if slices.ContainsFunc(request.Topics, store.TopicOfRole) {
		return "", nil, errBadEndpointRequest("a role's topic is no follow: its removal hands the role back")
	}
	unopened := d.known.Unreadable()
	removal, unrecorded, err := removeInterests(ctx, d, request.SessionID, request.Topics, store.RoleReleaseAuthority{})
	switch {
	case errors.Is(err, bus.ErrRefused):
		removal, err = store.InterestRemoval{Removed: []string{}}, nil
	case err != nil || len(removal.Removed) == 0:
		warnTopicsUnrecorded(logger, request.SessionID, unrecorded)
	case unrecorded == nil && unopened:
		err = fmt.Errorf("write the known-session record of session %s: %w", request.SessionID, session.ErrKnownSessionsUnavailable)
	default:
		err = unrecorded
	}
	const outcome = listenerwire.DispatchOutcomeRemoved
	return outcome, listenerwire.InterestsUnfollowAnswer{RequestID: request.RequestID, Outcome: outcome, Removed: removal.Removed}, err
}

func (t sendTarget) holdsProject(project *string) bool {
	return project == nil || slices.Contains(entryScope(t.entry).mail().receives, *project)
}

func resolveSend(ctx context.Context, d *listenerDeps, logger *logging.Logger, request listenerwire.SendsResolveRequest) (string, any, error) {
	answered := func(outcome string, answer listenerwire.SendsResolveAnswer) (string, any, error) {
		answer.RequestID, answer.Outcome = request.RequestID, outcome
		return outcome, answer, nil
	}
	unknown := func() (string, any, error) {
		return answered(listenerwire.DispatchOutcomeUnknown, listenerwire.SendsResolveAnswer{
			Error: fmt.Sprintf("%s %.*s", contracts.NoLiveSession, native.LegacySessionIDMaxBytes, request.SessionID),
		})
	}
	if request.Project != nil {
		if refusal := sendProjectRefusal(request.Envelope.Source, *request.Project); refusal != "" {
			return "", nil, errBadEndpointRequest(refusal)
		}
	}
	if contracts.TakeoverTarget(request.SessionID) {
		return "", nil, errBadEndpointRequest("session_id is reserved for the listener's takeover copies")
	}
	if err := taskSubagentRefusal(request.Envelope.SourceSession, request.SessionID, false); err != nil {
		return "", nil, d.refusedSend(err)
	}
	switch {
	case request.Envelope.Role != "":
		return "", nil, errBadEndpointRequest("envelope.role is refused: no send for a role goes through this endpoint")
	case !natsgrant.SessionToken(request.SessionID):
		return unknown()
	}
	if refusal := blankSenderRefusal(request.Envelope.SourceSession); refusal != "" {
		return "", nil, errBadEndpointRequest(refusal)
	}
	msgID := bus.KeyedMsgID(request.Envelope, contracts.LegacyAgentSubject(request.SessionID))
	if err := sendRefusal(d, request.Envelope, request.Subject, msgID, nil); err != nil {
		return "", nil, d.refusedSend(err)
	}
	classed := request.Envelope
	classed.ControllerDelivery, classed.DispatchDeliberate = classed.DispatchDeliveryClass(), 0
	class, err := d.classifySend(&classed, msgID, sendClassAsk{controllerDelivery: classed.ControllerDelivery})
	if err != nil {
		return "", nil, d.refusedSend(err)
	}
	if class.automatic {
		request.Handoff = false
		request.DirectSend = nil
	}
	ended, err := beginReports(d)
	if err != nil {
		return "", nil, err
	}
	defer ended()
	target, err := readDispatchTarget(ctx, d, request.SessionID, sendRequestBound(sendSessionReadTimeout), request.Project)
	switch {
	case errors.Is(err, bus.ErrRefused):
		return unknown()
	case err != nil && !errors.Is(err, nats.ErrKeyNotFound):
		return "", nil, err
	case target.namesProjects() && !target.holdsProject(request.Project):
		return answered(listenerwire.DispatchOutcomeOutsideProjects, listenerwire.SendsResolveAnswer{})
	}
	target.repeat, err = storedRepeat(ctx, d, logger, request.Envelope, msgID, false)
	if err == nil {
		err = answeredByRepeat(ctx, d, request.Envelope, target.repeat)
	}
	var read legionEntryRead
	var decision sendDecision
	if err == nil {
		duty := sendDuty{address: request.SessionID, subject: request.Subject, item: request.Envelope, connectedOnly: request.ConnectedOnly, probe: d.probeOf(request.SessionID)}
		if request.Project == nil && request.Handoff && !request.ConnectedOnly {
			duty.handOff = legionHandOff(d, request.SessionID, request.Subject, request.Envelope, msgID, &read)
		}
		decision, err = decideSend(ctx, d, &target, duty)
	}
	switch {
	case errors.Is(err, errSendAnswered):
		return answered(listenerwire.DispatchOutcomeHandedOff, listenerwire.SendsResolveAnswer{})
	case err != nil:
		return "", nil, d.refusedSend(err)
	}
	if decision.wakeOwed {
		woken, agent := target.away.woken(request.SessionID, read)
		reportAgentWake(d, logger, woken, bus.MsgIDKey(request.Envelope), agent)
	}
	switch decision.outcome {
	case "":
	case listenerwire.DispatchOutcomeUnknown:
		return answered(decision.outcome, listenerwire.SendsResolveAnswer{
			Error: noLiveSession(ctx, d.sessions, nil, request.SessionID, target.entry, target.state).Error,
		})
	default:
		return answered(decision.outcome, listenerwire.SendsResolveAnswer{Error: decision.refusal})
	}
	connection := target.connection(ctx, d, logger, request.ConnectedOnly && target.repeat == nil)
	var answer listenerwire.SendsResolveAnswer
	if epoch, streamID := directSendReceiver(ctx, d, logger, target, request.Envelope, request.DirectSend, request.ConnectedOnly, d.clk().Now().Add(directSendProofWriteBudget)); epoch != "" {
		answer.DirectSend = &listenerwire.DirectSendReceiver{Epoch: epoch, StreamID: streamID}
	}
	return answered(connection, answer)
}

// refusedSend makes err the request's own fault where the send route answers it with a 400, a 403 or a 413.
// A refusal after an earlier try of the same publish went unanswered is no such fault: that try may be stored.
func (d *listenerDeps) refusedSend(err error) error {
	var refused *errSendRefused
	if errors.As(err, &refused) {
		if refused.status == http.StatusServiceUnavailable {
			return err
		}
		return errBadEndpointRequest(refused.text)
	}
	if leavesStoreUnsettled(err) || !errors.Is(err, bus.ErrRefused) && !errors.Is(err, bus.ErrTooLarge) {
		return err
	}
	var finished *finishedBodyLimitError
	if errors.As(err, &finished) {
		d.finishedBodyRefused.Inc()
	}
	return errBadEndpointRequest(err.Error())
}

func readSendSession(ctx context.Context, d *listenerDeps, request listenerwire.SendsResolveReadRequest) (string, any, error) {
	bound := sendRequestBound(roleHolderReadTimeout)
	readCtx, cancel := clock.WithShownTimeout(d.clk(), ctx, bound)
	defer cancel()
	target, err := readDispatchTarget(readCtx, d, request.SessionID, bound, request.Project)
	answer := listenerwire.SendsResolveAnswer{RequestID: request.RequestID}
	resolved := listenerwire.ResolvedSession{
		SessionID: request.SessionID, State: listenerwire.ResolvedUnknown,
		LastSeen: lastSeenOf(ctx, d.sessions, nil, request.SessionID, target.entry),
		Title:    target.entry.Title, Capabilities: append([]string{}, target.entry.Capabilities...),
	}
	switch {
	case errors.Is(err, bus.ErrRefused):
	case err != nil && !errors.Is(err, nats.ErrKeyNotFound):
		return "", nil, err
	case target.namesProjects() && !target.holdsProject(request.Project):
		answer.Outcome = listenerwire.DispatchOutcomeOutsideProjects
		return answer.Outcome, answer, nil
	case target.hasEntry:
		resolved.State = string(target.state)
	case target.onNewPath():
		if resolved.State = sessionStateStopped; target.away.runs {
			resolved.State = string(target.state)
		}
		resolved.Title, resolved.Capabilities = target.known.Title, append([]string{}, target.known.Capabilities...)
		resolved.LastSeen, resolved.FromRecord = recordedLastSeen(target.entry, target.known), !target.away.runs
	case target.recorded:
		heard, probeErr := d.probeOf(request.SessionID)(readCtx)
		verdict := judgeSession(sessionReading{heard: heard})
		if verdict == sessionUnread {
			return "", nil, &sessionUnreadError{sessionID: request.SessionID, err: probeErr}
		}
		resolved.State = verdict.viewState()
		resolved.Title, resolved.Capabilities = target.known.Title, append([]string{}, target.known.Capabilities...)
		resolved.LastSeen, resolved.FromRecord = recordedLastSeen(target.entry, target.known), true
	case target.away.path == pathNotKnown:
		return "", nil, target.away.err
	default:
		if target.entry.UpdatedAt != 0 {
			resolved.State = listenerwire.ResolvedGone
		}
		if request.Project == nil {
			if _, resolved.Handoff, err = d.handoff.readHandsOff(ctx, request.SessionID, target.soughtSession, nil); err != nil {
				return "", nil, fmt.Errorf("%w: %w", errLegionEntryUnread, err)
			}
		}
	}
	answer.Outcome, answer.Session = listenerwire.DispatchOutcomeSession, &resolved
	return answer.Outcome, answer, nil
}

func readSessionMove(ctx context.Context, d *listenerDeps, request listenerwire.SendsResolveMoveRequest) (string, any, error) {
	answer := listenerwire.SendsResolveAnswer{RequestID: request.RequestID}
	var missing *moveReadMissing
	var err error
	switch request.ReadOnly {
	case listenerwire.ResolveReadLiveMove:
		var registration listenerwire.LiveMoveRegistration
		registration, missing, err = liveMoveRegistration(ctx, d, nil, request.SessionID)
		answer.Outcome, answer.Registration = listenerwire.DispatchOutcomeRegistration, &registration
	case listenerwire.ResolveReadStoppedMoveRegistration:
		var registration listenerwire.StoppedMoveRegistration
		registration, missing, err = stoppedMoveRegistration(ctx, d, request.SessionID)
		answer.Outcome, answer.StoppedRegistration = listenerwire.DispatchOutcomeStoppedRegistration, &registration
	default:
		var owner listenerwire.StoppedMoveOwner
		owner, missing, err = stoppedMoveOwner(ctx, d, request.SessionID)
		answer.Outcome, answer.Owner = listenerwire.DispatchOutcomeOwner, &owner
	}
	if errors.Is(err, bus.ErrRefused) {
		missing, err = missingMoveRead(contracts.NoLiveSession+" "+request.SessionID), nil
	}
	if missing != nil {
		answer = listenerwire.SendsResolveAnswer{RequestID: request.RequestID, Outcome: listenerwire.DispatchOutcomeNotFound, Error: missing.text}
		if missing.status == http.StatusConflict {
			answer.Outcome = listenerwire.DispatchOutcomeStillRegistered
		}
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

func sessionRoles(ctx context.Context, d *listenerDeps, request listenerwire.SessionsRolesRequest) (string, any, error) {
	records := d.known.Look()
	if records.BucketMissing() {
		return "", nil, fmt.Errorf("%s: %w", bus.KnownSessionBucket, bus.ErrBucketMissing)
	}
	if err := records.Err(); err != nil && !errors.Is(err, kvwatch.ErrRefilling) {
		return "", nil, err
	}
	query := listenerwire.SessionsQuery{IncludeUnresponsive: true}
	var gone []session.ListEntry
	entries, err := listedSessions(d.registry, d.sessions, d.sessions.List, append(slices.Clip(sessionsListing), session.IncludeUnresponsive(), session.WithGone(&gone))...)
	if err != nil {
		return "", nil, err
	}
	held, err := d.registry.RolesBySession()
	if err != nil {
		return "", nil, err
	}
	readCtx, cancel := clock.WithShownTimeout(d.clk(), ctx, sendRequestBound(roleHolderReadTimeout))
	defer cancel()
	running, err := listedWithoutEntry(readCtx, d, records, nil, held, query, gone, nil)
	if err != nil {
		return "", nil, err
	}
	answer := listenerwire.SessionsRolesAnswer{
		RequestID: request.RequestID, Outcome: listenerwire.DispatchOutcomeRoles,
		Registered: make([]listenerwire.SessionRoles, 0, len(entries)), Unregistered: make([]listenerwire.UnregisteredSession, 0, len(running)),
	}
	for _, entry := range entries {
		answer.Registered = append(answer.Registered, listenerwire.SessionRoles{SessionID: entry.SessionID, Roles: append([]string{}, held[entry.SessionID]...)})
	}
	for _, row := range running {
		answer.Unregistered = append(answer.Unregistered, listenerwire.UnregisteredSession{
			SessionID: row.SessionID, Title: row.Title, Capabilities: row.Capabilities, LastSeen: row.LastSeen, Roles: row.Roles,
		})
	}
	return answer.Outcome, answer, nil
}
