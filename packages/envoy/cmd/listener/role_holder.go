package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

// holderSessions is the session registry a role's resolution reads its holder from, with the
// known-session store (envoy_known_sessions) it reads a lapsed holder's last-seen time from.
type holderSessions struct {
	*session.SessionRegistry
	known *session.KnownSessions
}

func (s holderSessions) LastSeenEntry(ctx context.Context, sessionID string) session.SessionEntry {
	return s.SessionRegistry.LastSeenEntry(ctx, s.known, sessionID)
}

type roleHolderSessions struct {
	holderSessions
	clock clock.Timeouts
}

// Holder reads a holder whose registration is not live in the pod's copy from the copy's bucket,
// and from its leader where that answer is none: the copy of a replica can miss a registration its
// leader holds, and a holder answered as having none is answered as gone.
func (s roleHolderSessions) Holder(ctx context.Context, sessionID string) (session.SessionEntry, error) {
	return holderRecord(ctx, s.clock, s.SessionRegistry, sessionID, s.copyThenLeader)
}

func (s roleHolderSessions) copyThenLeader(ctx context.Context, sessionID string) (session.SessionEntry, error) {
	entry, err := s.Refresh(ctx, sessionID)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return s.RefreshFromLeader(ctx, sessionID)
	}
	return entry, err
}

type cachedThenLeaderHolderSessions struct {
	holderSessions
	clock clock.Timeouts
}

func (s cachedThenLeaderHolderSessions) Holder(ctx context.Context, sessionID string) (session.SessionEntry, error) {
	return holderRecord(ctx, s.clock, s.SessionRegistry, sessionID, s.RefreshFromLeader)
}

func holderRecord(ctx context.Context, clk clock.Timeouts, sessions *session.SessionRegistry, sessionID string, read func(context.Context, string) (session.SessionEntry, error)) (session.SessionEntry, error) {
	if entry, state := sessions.Lookup(sessionID); state == session.Live {
		return entry, nil
	}
	readCtx, cancel := clock.WithShownTimeout(clk, ctx, sendRequestBound(roleHolderReadTimeout))
	defer cancel()
	return readHolderRegistration(read(readCtx, sessionID))
}

// readHolderRegistration answers a read of a holder's registration that shows none though the bucket
// can hold one (session.EntryUnread) as the failed read it is: a holder whose registration this
// listener cannot read is not a holder with none, which roles.ResolveHolder answers as gone.
func readHolderRegistration(entry session.SessionEntry, err error) (session.SessionEntry, error) {
	if unread, ok := errors.AsType[*session.EntryUnread](err); ok {
		return session.SessionEntry{}, fmt.Errorf("read the holder's registration: %w", unread.Err)
	}
	return entry, err
}

type leaderHolderSessions struct {
	holderSessions
	clock clock.Timeouts
}

func (s leaderHolderSessions) Holder(ctx context.Context, sessionID string) (session.SessionEntry, error) {
	return readHolderRegistration(bucketSessionEntry(ctx, s.clock, s.SessionRegistry, sessionID, sendRequestBound(roleHolderReadTimeout)))
}

func resolveRoleHolderFromLeaders(ctx context.Context, d *listenerDeps, role string) (roles.Resolution, error) {
	return roles.ResolveHolder(ctx, leaderRoleClaims{d.registry}, leaderHolderSessions{holderSessions{d.sessions, d.known}, d.clk()}, role)
}

func writeRoleHolderError(w http.ResponseWriter, role string, result roles.Resolution, held []string) {
	writeJSON(w, http.StatusNotFound, roleHolderRefusal(role, result, held))
}

// roleHolderRefusal is the refusal of a message to role as result found it. held are the topics on which other projects'
// roles of that name are held.
func roleHolderRefusal(role string, result roles.Resolution, held []string) listenerwire.RoleRefusal {
	response := listenerwire.RoleRefusal{
		Reason:        result.State,
		ClaimRevision: result.ClaimRevision,
	}
	switch result.State {
	case roles.Unclaimed:
		response.Error = fmt.Sprintf("no holder for role %s", role)
		if len(held) > 0 {
			response.Error += "; a role of this name is held as " + strings.Join(held, " and as ")
		}
	case roles.Lapsed:
		response.Holder = result.Holder
		response.HolderEpoch = result.HolderEpoch
		response.ClaimedAt = result.HolderClaimedAt
		response.HolderState = result.HolderState
		response.ClientInstanceID = result.HolderClientInstanceID
		response.HandedBack = result.HolderHandedBack
		lastSeen := " (last seen unavailable)"
		if result.LastSeen != 0 {
			response.LastSeen = &result.LastSeen
			lastSeen = fmt.Sprintf(" (last seen %d)", result.LastSeen)
		}
		claimReleased := false
		response.ClaimReleased = &claimReleased
		response.Error = fmt.Sprintf(
			"role %s holder %s lapsed; claim retained%s",
			role,
			result.Holder,
			lastSeen,
		)
	}
	return response
}

func roleLookupRefusal(ctx context.Context, d *listenerDeps, role string, result roles.Resolution) listenerwire.RoleRefusal {
	refusal := roleHolderRefusal(role, result, nil)
	refusal.Answering = d.handoff.roleAnswers(ctx, role)
	return refusal
}

func writeRoleClaimUnreadable(w http.ResponseWriter, role string, err error) int {
	writeJSONError(w, listenerwire.FaultStatus, fmt.Sprintf(
		"envoy: the claim record of role %s is unreadable: %s", role, err,
	))
	return listenerwire.FaultStatus
}

func liveSessionEntry(
	ctx context.Context,
	clk clock.Timeouts,
	sessions *session.SessionRegistry,
	sessionID string,
	bound time.Duration,
	accept func(session.State) bool,
	read func(context.Context, string) (session.SessionEntry, error),
) (session.SessionEntry, session.State, error) {
	if entry, state := sessions.Lookup(sessionID); accept(state) {
		return entry, state, nil
	}
	return readSessionEntry(ctx, clk, sessions, sessionID, bound, accept, read)
}

func readSessionEntry(
	ctx context.Context,
	clk clock.Timeouts,
	sessions *session.SessionRegistry,
	sessionID string,
	bound time.Duration,
	accept func(session.State) bool,
	read func(context.Context, string) (session.SessionEntry, error),
) (session.SessionEntry, session.State, error) {
	readCtx, cancel := clock.WithShownTimeout(clk, ctx, bound)
	defer cancel()
	entry, err := read(readCtx, sessionID)
	if err != nil {
		return session.SessionEntry{}, session.Gone, err
	}
	state := sessions.EntryState(entry)
	if !accept(state) {
		return entry, state, nats.ErrKeyNotFound
	}
	return entry, state, nil
}

func bucketSessionEntry(ctx context.Context, clk clock.Timeouts, sessions *session.SessionRegistry, sessionID string, bound time.Duration) (session.SessionEntry, error) {
	readCtx, cancel := clock.WithShownTimeout(clk, ctx, bound)
	defer cancel()
	return sessions.RefreshFromLeader(readCtx, sessionID)
}

type roleSupersession uint8

const (
	roleStaysWithHolder roleSupersession = iota
	roleTakenFromHolder
	roleTakenFromUnidentifiedPredecessor
	roleHeldByAnotherProcess
	roleHolderUnread
	roleGrantGuarded
	roleUnclaimed
)

func roleOwnSessionVerdict(ctx context.Context, registry *store.Registry, role string, claim store.RoleClaim, claimantInstanceID string, liveWindow time.Duration) (roleSupersession, error) {
	if claim.HeldByProcess(claimantInstanceID) {
		return roleTakenFromHolder, nil
	}
	if registry.ClaimRenewedWithin(claim, liveWindow) {
		return roleHeldByAnotherProcess, nil
	}
	if viewErr := registry.RoleViewErr(); viewErr != nil {
		return roleHolderUnread, fmt.Errorf("read role claim view: %w", viewErr)
	}
	if repairErr := registry.RoleClaimRepair().Err(); repairErr != nil {
		return roleGrantGuarded, fmt.Errorf("role claim repair: %w", repairErr)
	}
	if registry.RoleClaimUnread(role) {
		return roleGrantGuarded, fmt.Errorf("role claim view: role %s: %w", role, bus.ErrUnreadableSubject)
	}
	failure, failed, err := registry.RenewalFailedFor(ctx, role, claim.HolderSessionID, liveWindow)
	switch {
	case err != nil:
		return roleHolderUnread, err
	case failed:
		return roleGrantGuarded, fmt.Errorf("role %s's renewal for %s failed at %s, inside the %s live window: %v",
			role, claim.HolderSessionID, failure.At.UTC().Format(time.RFC3339), liveWindow, failure.Err)
	}
	return roleTakenFromHolder, nil
}

func roleSupersessionVerdict(ctx context.Context, clk clock.Timeouts, sessions *session.SessionRegistry, holder, previous, claimantInstanceID string) (roleSupersession, error) {
	if previous == "" || holder != previous {
		_, _, err := liveSessionEntry(ctx, clk, sessions, holder, sendRequestBound(roleHolderReadTimeout), sessionIsLive, sessions.RefreshFromLeader)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound):
			return roleTakenFromHolder, nil
		case err != nil:
			return roleHolderUnread, &holderSessionUnread{read: "read role holder liveness", holder: holder, err: err}
		default:
			return roleStaysWithHolder, nil
		}
	}
	predecessor, err := bucketSessionEntry(ctx, clk, sessions, holder, sendRequestBound(roleHolderReadTimeout))
	switch {
	case errors.Is(err, nats.ErrKeyNotFound):
		return roleTakenFromHolder, nil
	case err != nil:
		return roleHolderUnread, &holderSessionUnread{read: "read role predecessor registration", holder: holder, err: err}
	case !sessionIsLive(sessions.EntryState(predecessor)):
		return roleTakenFromHolder, nil
	case !session.InstanceMatches(predecessor.ClientInstanceID, claimantInstanceID):
		return roleStaysWithHolder, nil
	case predecessor.ClientInstanceID == "" || claimantInstanceID == "":
		return roleTakenFromUnidentifiedPredecessor, nil
	default:
		return roleTakenFromHolder, nil
	}
}

type holderSessionUnread struct {
	read   string
	holder string
	err    error
}

func (e *holderSessionUnread) Error() string { return e.read + ": " + e.err.Error() }

func (e *holderSessionUnread) Unwrap() error { return e.err }

func notGone(state session.State) bool { return state != session.Gone }

func sessionIsLive(state session.State) bool { return state == session.Live }

const roleHolderReadTimeout = 2 * time.Second

func roleHolderReadBound() time.Duration {
	return storeRequestWaitOr(roleHolderReadTimeout)
}

var claimReadTimeoutBuild string

var listenerClaimReadTimeout = listenerBuildDuration("claimReadTimeoutBuild", claimReadTimeoutBuild, roleHolderReadBound())
