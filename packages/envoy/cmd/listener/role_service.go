package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/rolelease"
)

var (
	errRoleServiceAbsent  = errors.New("no role service took the call, so nothing was done")
	errRoleServiceSilent  = errors.New("the role service gave no answer that can be read")
	errRoleCallTooLarge   = errors.New("the call is larger than the role service's hub takes")
	errRoleNotAllowed     = errors.New("the role service does not let this caller act on the role")
	errRoleSessionUnknown = errors.New("session is not registered")
	errCallerUnproved     = errors.New("the caller's token does not say what it may do in the form that the role service reads")
)

type roleCallRefused struct {
	status  int
	message string
}

func (e *roleCallRefused) Error() string {
	return fmt.Sprintf("the role service refused the call with %d: %s", e.status, e.message)
}

type roleCaller = native.VerifiedDelegatedCaller

type roleService struct {
	conn      func() *nats.Conn
	identity  string
	scope     native.CanonicalScope
	contextID string
	replies   string
}

func newRoleService(conn func() *nats.Conn, machineID string, projects []string) (*roleService, error) {
	scope, err := natsgrant.RoleListenerScope(machineID, len(projects) == 0, projects)
	if err != nil {
		return nil, err
	}
	s := &roleService{conn: conn, identity: bus.ListenerSpelling(machineID), scope: scope}
	if s.contextID, err = native.ListenerContextID(s.identity, scope); err != nil {
		return nil, err
	}
	s.replies, err = native.RoleServiceReplyPrefix(native.RoleCallerListener, s.identity, s.contextID)
	return s, err
}

// granted fails only where the hub refuses this listener the service's answers. Any other error can be an outage,
// and an outage ends no listener.
func (s *roleService) granted(ctx context.Context, client *bus.Client) error {
	answers := s.replies + ".>"
	taken, err := client.SubscribeAccepted(ctx, s.conn, answers, func() (*nats.Subscription, error) { return s.conn().SubscribeSync(answers) })
	if taken != nil {
		_ = taken.Unsubscribe()
	}
	if errors.Is(err, bus.ErrSubscriptionRefused) {
		return fmt.Errorf("the entry of this listener at the auth service gives it another scope at the role service than its own settings do (%s and ENVOY_MACHINE_ID), so the listener ends: %w", config.EdgeProjectsEnvVar, err)
	}
	return nil
}

func (s *roleService) serves(project string) bool {
	return s.scope.Scope == native.RoleScopeAll || slices.Contains(s.scope.Projects, project)
}

func (s *roleService) authority(caller *roleCaller) native.RoleRequestAuthority {
	return native.RoleRequestAuthority{Ceiling: &s.scope, Delegated: caller}
}

func (s *roleService) ask(ctx context.Context, verb string, caller *roleCaller, body []byte) ([]byte, error) {
	if s == nil {
		return nil, errRoleServiceAbsent
	}
	subject, err := native.RoleServiceSubject(verb, native.RoleCallerListener, s.identity, s.contextID)
	if err != nil {
		return nil, err
	}
	call := nats.NewMsg(subject)
	call.Data = body
	if verb != native.RoleSendVerb {
		authority, err := native.EncodeRoleRequestAuthority(s.authority(caller))
		if err != nil {
			return nil, fmt.Errorf("%w: %w", errCallerUnproved, err)
		}
		call.Header.Set(native.RoleAuthorityHeader, string(authority))
	}
	return s.request(ctx, call)
}

func (s *roleService) request(ctx context.Context, call *nats.Msg) ([]byte, error) {
	call.Reply = s.replies + "." + id.New()
	conn := s.conn()
	if conn == nil || !conn.IsConnected() {
		return nil, fmt.Errorf("%w: %w", errRoleServiceAbsent, nats.ErrDisconnected)
	}
	answers, err := conn.SubscribeSync(call.Reply)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errRoleServiceAbsent, err)
	}
	defer func() { _ = answers.Unsubscribe() }()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("%w: %w", errRoleServiceAbsent, context.Cause(ctx))
	}
	switch err := conn.PublishMsg(call); {
	case errors.Is(err, nats.ErrMaxPayload):
		return nil, errRoleCallTooLarge
	case err != nil:
		return nil, fmt.Errorf("%w: %w", errRoleServiceAbsent, err)
	}
	answer, err := answers.NextMsgWithContext(ctx)
	switch {
	case errors.Is(err, nats.ErrNoResponders):
		return nil, fmt.Errorf("%w: %w", errRoleServiceAbsent, err)
	case err != nil:
		return nil, fmt.Errorf("%w: %w", errRoleServiceSilent, err)
	}
	if _, changed := native.ParseRoleGroupNumber(answer.Header.Get(native.RoleSideChangedHeader)); changed {
		return nil, errRoleSideChanged
	}
	if code := answer.Header.Get(micro.ErrorCodeHeader); code != "" {
		status, err := strconv.Atoi(code)
		if err != nil || status >= http.StatusInternalServerError {
			return nil, fmt.Errorf("%w: it answered %s", errRoleServiceSilent, code)
		}
		return nil, &roleCallRefused{status: status, message: answer.Header.Get(micro.ErrorHeader)}
	}
	return answer.Data, nil
}

func askRoleService[Q, A any](ctx context.Context, s *roleService, verb string, caller *roleCaller, call Q,
	encode func(Q) ([]byte, error), decode func([]byte) (A, error)) (answer A, err error) {
	body, err := encode(call)
	if err != nil {
		return answer, &roleCallRefused{status: http.StatusBadRequest, message: err.Error()}
	}
	raw, err := s.ask(ctx, verb, caller, body)
	if err != nil {
		return answer, err
	}
	if answer, err = decode(raw); err != nil {
		return answer, fmt.Errorf("%w: %w", errRoleServiceSilent, err)
	}
	return answer, nil
}

func (s *roleService) holder(ctx context.Context, caller *roleCaller, role contracts.RoleClaimName) (native.RoleLeaseRead, error) {
	return askRoleService(ctx, s, native.RoleCallVerbRead, caller, native.RoleLeaseReadRequest{Role: role.Role, Project: role.Project},
		native.EncodeRoleLeaseReadRequest, native.DecodeRoleLeaseRead)
}

func (s *roleService) claim(ctx context.Context, caller roleCaller, claim native.RoleClaimRequest) (native.RoleClaimAnswer, error) {
	return askRoleService(ctx, s, native.RoleCallVerbClaim, &caller, claim, native.EncodeRoleClaimRequest, native.DecodeRoleClaimAnswer)
}

func (s *roleService) release(ctx context.Context, caller roleCaller, release native.RoleReleaseRequest) (native.RoleEndAnswer, error) {
	return askRoleService(ctx, s, native.RoleCallVerbRelease, &caller, release, native.EncodeRoleReleaseRequest, native.DecodeRoleEndAnswer)
}

func (s *roleService) holders(ctx context.Context, after string) (native.RoleHoldersAnswer, error) {
	return askRoleService(ctx, s, native.RoleHoldersVerb, nil, native.RoleHoldersRequest{After: after},
		native.EncodeRoleHoldersRequest, native.DecodeRoleHoldersAnswer)
}

func (s *roleService) replacedBy(ctx context.Context, session string) ([]string, error) {
	if !native.ValidNativeSessionID(session) {
		return nil, nil
	}
	subject, err := native.RoleChainSubject(native.RoleChainCallerListener, s.identity)
	if err != nil {
		return nil, err
	}
	var successors []string
	for ask := (native.RoleChainRequest{Kind: native.RoleChainKindReplacedBy, Session: session}); ; {
		call := nats.NewMsg(subject)
		if call.Data, err = native.EncodeRoleChainRequest(ask); err != nil {
			return nil, err
		}
		raw, err := s.request(ctx, call)
		if err != nil {
			return nil, err
		}
		page, err := native.DecodeRoleChainAnswer(raw, ask)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", errRoleServiceSilent, err)
		}
		switch page.Outcome {
		case native.RoleChainOutcomePage:
		case native.RoleChainOutcomeRestart:
			successors, ask.Continuation = nil, ""
			continue
		default:
			return nil, fmt.Errorf("%w: it answered %s", errRoleServiceSilent, strings.TrimSpace(page.Outcome+" "+page.Reason))
		}
		for _, row := range page.Rows {
			if row.Predecessor == session {
				successors = append(successors, row.Successor)
			}
		}
		if ask.Continuation = page.Continuation; ask.Continuation == "" {
			return successors, nil
		}
	}
}

// tooLarge says whether the service refuses send for its size, by the limit of its request or by what it stores.
func (s *roleService) tooLarge(caller roleCaller, send native.RoleSendRequest, public rolelease.Public) bool {
	send.Authority = s.authority(&caller)
	size := native.RoleSendRequestBytes(send)
	if size > native.RoleServiceRequestMaxBytes {
		return true
	}
	conn := s.conn()
	if conn == nil || conn.MaxPayload() <= 0 {
		return false
	}
	origin, err := native.RoleSendSubject(native.RoleCallerListener, s.identity, s.contextID)
	if err != nil {
		return false
	}
	by := rolelease.Caller{Kind: rolelease.CallerKind(caller.Kind), Principal: caller.Identity, Session: caller.Session}
	if caller.Kind != native.RoleCallerDaemon {
		by.Principal = roleservice.PrincipalOf(caller.Scope)
	}
	needed, err := rolestore.SendBytes(by, roleservice.SendRequest{
		Role: send.Role, Project: send.Project, ID: send.PublicationID, Origin: origin, Mode: send.DeliveryMode, Envelope: send.Envelope,
	}, public)
	return int64(size) > conn.MaxPayload() || err == nil && int64(needed) > conn.MaxPayload()
}

func (s *roleService) send(ctx context.Context, caller roleCaller, send native.RoleSendRequest) (native.RoleSendAnswer, error) {
	send.Authority = s.authority(&caller)
	answer, err := askRoleService(ctx, s, native.RoleSendVerb, &caller, send, native.EncodeRoleSendRequest, native.DecodeRoleSendAnswer)
	if err != nil && native.RoleSendRequestBytes(send) > native.RoleServiceRequestMaxBytes {
		err = errRoleCallTooLarge
	}
	return answer, err
}

func publicScope(onBehalfOf string) native.CanonicalScope {
	return native.CanonicalScope{Scope: native.RoleScopePublic, Projects: []string{}, OnBehalfOf: onBehalfOf}
}

func callerForRoleService(r *http.Request, sessionID, process string) (roleCaller, error) {
	token, proved := brokerCaller(r)
	if project := provedDaemonProject(r); project != "" {
		name, err := listenerwire.LegionProjectToken(project)
		return roleCaller{Kind: native.RoleCallerDaemon, Identity: name, Scope: native.CanonicalScope{
			Scope: native.RoleScopeNamed, Projects: []string{project}, OnBehalfOf: native.RoleServiceOnBehalfOf(native.RoleCallerDaemon, name),
		}}, err
	}
	caller := roleCaller{Kind: native.RoleCallerSession, Identity: sessionID, Session: sessionID, Process: process}
	switch principal := verifiedPrincipal(r); {
	case proved:
		if token.Authority == nil {
			return roleCaller{}, errCallerUnproved
		}
		caller.Scope = *token.Authority
		caller.Scope.Member = ""
	case principal != "":
		caller.Scope = publicScope("oidc:" + principal)
	default:
		caller.Scope = publicScope(native.RoleUnverified)
	}
	if sessionID == "" {
		caller.Kind, caller.Identity, caller.Process = native.RoleCallerUnnamed, native.RoleUnnamedIdentity, ""
	}
	return caller, nil
}

func (d *listenerDeps) callerFor(r *http.Request, role string, side roleSide, sessionID, process string) (roleCaller, error) {
	switch {
	case fromDispatch(r, d.dispatchPrincipal):
		return roleCaller{}, d.sides.away(role, roleDispatchLate)
	case !side.service():
		return roleCaller{}, d.sides.away(role, side.away)
	}
	return callerForRoleService(r, sessionID, process)
}

func (d *listenerDeps) callerForLookup(r *http.Request, role string, side roleSide) (*roleCaller, error) {
	token, _ := brokerCaller(r)
	caller, err := d.callerFor(r, role, side, token.Session, "")
	if _, away := awayOf(err); !away && token.Session == "" {
		return nil, nil
	}
	return &caller, err
}

func (d *listenerDeps) lookUpRole(ctx context.Context, r *http.Request, role string) (roles.Resolution, error) {
	var held roles.Resolution
	err := d.sides.atSide(ctx, rolelease.ActReadHolder, role, false, func() (err error) {
		if held, err = roles.ResolveHolder(ctx, leaderRoleClaims{d.registry}, roleHolderSessions{d.sessions, d.clk()}, role); err != nil {
			return err
		}
		return d.sides.stillServes(ctx, rolelease.ActReadHolder, role)
	}, func(side roleSide) error {
		caller, err := d.callerForLookup(r, role, side)
		if err == nil {
			held, err = d.resolveAtService(ctx, caller, role, side)
		}
		return err
	})
	if err != nil {
		return roles.Resolution{}, err
	}
	return held, nil
}

func (d *listenerDeps) leaseAtService(ctx context.Context, caller *roleCaller, role string) (native.RoleLeaseRead, error) {
	name, err := contracts.RoleClaimOf(role)
	if err != nil {
		return native.RoleLeaseRead{}, err
	}
	read, err := d.sides.service.holder(ctx, caller, name)
	switch {
	case err != nil:
		return native.RoleLeaseRead{}, d.sides.silent(role, err)
	case read.Result == native.LeaseResultNotAllowed:
		return native.RoleLeaseRead{}, errRoleNotAllowed
	case read.Result == native.LeaseResultUnavailable:
		return read, d.sides.later(role, read.RetryAfterMs, "it cannot say now who holds the role")
	}
	return read, nil
}

func (d *listenerDeps) resolveAtService(ctx context.Context, caller *roleCaller, role string, side roleSide) (roles.Resolution, error) {
	read, err := d.leaseAtService(ctx, caller, role)
	if err != nil {
		return roles.Resolution{}, err
	}
	if read.Holder == nil {
		if live, _ := d.sessions.Windows(); d.clk().Now().Sub(side.leasesLost) < live {
			return roles.Resolution{}, d.sides.later(role, 0, "it lost its leases a moment ago, so the holder may not have claimed again yet")
		}
		return roles.Resolution{State: roles.Unclaimed}, nil
	}
	held := roles.Resolution{
		State: roles.Lapsed, Holder: read.Holder.Session, HolderState: session.State(read.Holder.HolderState),
		HolderClientInstanceID: read.Holder.ClientInstanceID, HolderHandedBack: read.Holder.HandedBack, HolderEpoch: read.HolderEpoch,
	}
	if held.HolderState == session.Live {
		held.State = roles.Live
	}
	registration, err := (roleHolderSessions{d.sessions, d.clk()}).Holder(ctx, held.Holder)
	switch {
	case err == nil:
		held.Entry = registration
	case errors.Is(err, nats.ErrKeyNotFound):
		registration = d.sessions.LastSeenEntry(ctx, held.Holder)
	default:
		return roles.Resolution{}, &roles.ReadError{Step: roles.SessionRead, Holder: held.Holder, Err: err}
	}
	if registration.MachineID != "" && registration.ClientInstanceID == held.HolderClientInstanceID {
		held.LastSeenEntry = registration
	}
	held.LastSeen = cmp.Or(held.Entry.UpdatedAt, held.LastSeenEntry.UpdatedAt)
	if read.Holder.LastSeen != nil {
		held.LastSeen = *read.Holder.LastSeen
	}
	return held, nil
}

// ownHold is caller with the right to project that its session's last registration or claim stored, where there is
// one: the service can refuse to tell a caller without a right to the project of its own hold. It is for a question
// whose answer says nothing of another holder than that session.
func (s *roleSides) ownHold(caller roleCaller, project string) roleCaller {
	entry, err := s.sessions.Get(caller.Session)
	if err == nil && s.service.serves(project) && slices.Contains(entry.TokenProjects().Received(), project) {
		caller.Scope = native.CanonicalScope{
			Scope: native.RoleScopeNamed, Projects: []string{project}, OnBehalfOf: native.RoleServiceOnBehalfOf(native.RoleCallerSession, caller.Session),
		}
	}
	return caller
}

// namesHolder has a limit of its own: the relay asks it between two messages of a session, and its context ends only
// with the relay; a registration asks it twice within its own few seconds.
func (s *roleSides) namesHolder(ctx context.Context, role, sessionID string) (bool, error) {
	side := s.of(role)
	if !side.service() {
		return false, s.away(role, side.away)
	}
	name, err := contracts.RoleClaimOf(role)
	if err != nil {
		return false, err
	}
	ctx, cancel := clock.WithShownTimeout(s.clk, ctx, roleHolderAskWait)
	defer cancel()
	caller := s.ownHold(roleCaller{
		Kind: native.RoleCallerSession, Identity: sessionID, Session: sessionID, Scope: publicScope(native.RoleUnverified),
	}, name.Project)
	read, err := s.service.holder(ctx, &caller, name)
	switch {
	case err != nil:
		return false, s.silent(role, err)
	case read.Result == native.LeaseResultUnavailable:
		return false, s.later(role, read.RetryAfterMs, "it cannot say now who holds the role")
	}
	return read.Holder != nil && read.Holder.Session == sessionID, nil
}

func (s *roleSides) away(role string, why roleAway) *roleAwayError {
	return &roleAwayError{role: role, why: why, retry: roleAwayRetry, counted: s.tryAgain}
}

func (s *roleSides) later(role string, retryAfterMs uint64, why string) *roleAwayError {
	away := s.away(role, roleServiceMutes)
	away.cause = errors.New(why)
	if retryAfterMs != 0 {
		away.retry = time.Duration(retryAfterMs) * time.Millisecond
	}
	return away
}

func (s *roleSides) silent(role string, err error) error {
	var refused *roleCallRefused
	if errors.As(err, &refused) || errors.Is(err, errRoleCallTooLarge) || errors.Is(err, errCallerUnproved) {
		return err
	}
	away := s.away(role, roleServiceMutes)
	away.cause = err
	return away
}

func (s *roleSides) unsure(role string, err error) error {
	failed := s.silent(role, err)
	if away, ok := awayOf(failed); ok {
		away.maybeDone = errors.Is(err, errRoleServiceSilent)
	}
	return failed
}

type roleActKind uint8

const (
	roleActOther roleActKind = iota
	roleActSend
	roleActClaim
)

func writeRoleAway(w http.ResponseWriter, away *roleAwayError, act roleActKind) int {
	if away.counted != nil {
		away.counted.Inc([2]string{"cause", string(away.why)})
	}
	seconds := max(1, int(away.retry/time.Second))
	text := fmt.Sprintf("%s. Nothing was stored or changed. Try again in %d seconds.", away.Error(), seconds)
	if away.maybeDone {
		text = fmt.Sprintf("%s. The call may have been carried out: send the same call again in %d seconds.", away.Error(), seconds)
	}
	code := listenerwire.CodeBusUnanswered
	switch {
	case act == roleActClaim && !away.maybeDone:
		code = listenerwire.CodeRoleClaimNotWritten
	case act == roleActSend && away.maybeDone:
		code = listenerwire.CodeMaybeStored
	case act == roleActSend:
		code, text = listenerwire.CodeNotSent, notSentPrefix+": "+text
	}
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	away.nameSideChange(w.Header())
	writeOutage(w, code, text)
	return http.StatusServiceUnavailable
}

func writeRoleActRefused(w http.ResponseWriter, err error, act roleActKind) (int, bool) {
	var refused *roleCallRefused
	if away, ok := awayOf(err); ok {
		told := *away
		told.maybeDone = told.maybeDone || errors.Is(err, store.ErrReleasedInPart)
		return writeRoleAway(w, &told, act), true
	}
	status := 0
	switch {
	case errors.As(err, &refused):
		status = refused.status
	case errors.Is(err, errRoleCallTooLarge):
		status = http.StatusRequestEntityTooLarge
	case errors.Is(err, errRoleNotAllowed), errors.Is(err, errCallerUnproved):
		status = http.StatusForbidden
	case errors.Is(err, errRoleSessionUnknown):
		status = http.StatusNotFound
	default:
		return 0, false
	}
	writeJSONError(w, status, err.Error())
	return status, true
}

func writeRolesUnread(w http.ResponseWriter, err error) {
	if _, ok := writeRoleActRefused(w, err, roleActOther); !ok {
		writeBusUnavailable(w, err)
	}
}
