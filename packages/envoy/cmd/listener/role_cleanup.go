package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	roleCleanupPause = roleListServes
	roleCleanupWait  = 5 * time.Second
	roleCleanServes  = 5 * time.Minute
)

// roleCleanup gives back, at the role service, each role that its session may no longer hold: one of a private
// project that the session's token does not name, or on an edge listener one of a project that the token does not
// list. Such a holder gets no mail. A registration only notes its session here, so a service that is away costs no
// session its heartbeat.
//
// What cannot be given back now waits for the session's next registration: only a session of which nothing is left
// to give back counts as clean. All those marks end together, since each session whose mark has ended costs a list
// of the held roles, and marks that end one by one would have the service list them without a pause.
type roleCleanup struct {
	d      *listenerDeps
	logger *logging.Logger
	wake   chan struct{}
	passes atomic.Int64

	mu         sync.Mutex
	noted      map[string]notedSession
	clean      map[string]roleJudgement
	cleanSince time.Time
}

type notedSession struct {
	hold   *edgeTopicHold
	judged roleJudgement
}

type roleJudgement struct {
	projects    string
	small, rest uint64
}

func newRoleCleanup(d *listenerDeps, logger *logging.Logger) *roleCleanup {
	return &roleCleanup{d: d, logger: logger, wake: make(chan struct{}, 1), noted: map[string]notedSession{}, clean: map[string]roleJudgement{}}
}

func (c *roleCleanup) note(hold *edgeTopicHold) {
	if c == nil || hold == nil || c.d.sides.listenerServesAll() {
		return
	}
	projects := hold.projects
	if hold.private != nil {
		unnamed, err := hold.private.unnamed()
		if err != nil || len(unnamed) == 0 {
			return
		}
		projects = unnamed
	}
	keys := c.d.sides.now()
	judged := roleJudgement{projects: strings.Join(projects, ","), small: keys.small.group.Number, rest: keys.rest.group.Number}
	c.mu.Lock()
	defer c.mu.Unlock()
	if now := c.d.clk().Now(); now.Sub(c.cleanSince) >= roleCleanServes {
		clear(c.clean)
		c.cleanSince = now
	}
	if c.clean[hold.sessionID] == judged {
		return
	}
	c.noted[hold.sessionID] = notedSession{hold: hold, judged: judged}
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *roleCleanup) start(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-c.wake:
			}
			c.pass(ctx)
			c.passes.Add(1)
			if c.d.clk().Sleep(ctx, roleCleanupPause) != nil {
				return
			}
		}
	}()
	return done
}

func (c *roleCleanup) pass(ctx context.Context) {
	c.mu.Lock()
	noted := c.noted
	c.noted = map[string]notedSession{}
	c.mu.Unlock()
	if len(noted) == 0 {
		return
	}
	held, err := c.d.lists.of(ctx, slices.Collect(maps.Keys(noted)))
	if err != nil {
		c.logger.Warn("listener could not list the held roles, so it gave back none that a session may no longer hold; the next registration of each session tries again",
			slog.Int("sessions", len(noted)), slog.String("error", err.Error()))
		return
	}
	for sessionID, note := range noted {
		if ctx.Err() != nil {
			return
		}
		if c.settle(ctx, note.hold, held[sessionID]) {
			c.mu.Lock()
			c.clean[sessionID] = note.judged
			c.mu.Unlock()
		}
	}
}

func (c *roleCleanup) settle(ctx context.Context, hold *edgeTopicHold, held []string) bool {
	rule, settled := hold.roleRule(), true
	for _, role := range held {
		holds, err := rule(role)
		if err == nil && (holds || c.d.sides.of(role).listener()) {
			continue
		}
		done := false
		if err == nil {
			done, err = c.giveBack(ctx, hold, role)
		}
		if err != nil {
			c.logger.Warn("listener did not finish giving a role back that its session may no longer hold; the session's next registration tries again",
				slog.String("session_id", hold.sessionID), slog.String("role", role), slog.String("error", err.Error()))
		}
		settled = settled && done
	}
	return settled
}

// giveBack releases role unless the session's stored entry names the role's project, and answers whether the
// session is left with nothing to give back. The holder epoch does not tell a claim that a newer registration made
// since, because a session that claims again keeps its epoch. So the entry is read again after the release, also
// after one whose answer was lost, and a newer registration that names the project gets the role back.
func (c *roleCleanup) giveBack(ctx context.Context, hold *edgeTopicHold, role string) (bool, error) {
	d := c.d
	if side := d.sides.of(role); !side.service() {
		return false, d.sides.away(role, side.away)
	}
	releasing, cancel := clock.WithShownTimeout(d.clk(), ctx, roleCleanupWait)
	defer cancel()
	if _, names, err := d.standingEntry(releasing, hold.sessionID, role); err != nil || names {
		return false, err
	}
	caller := roleCaller{
		Kind: native.RoleCallerSession, Identity: hold.sessionID, Session: hold.sessionID, Scope: publicScope(native.RoleUnverified),
	}
	read, err := d.leaseAtService(releasing, &caller, role)
	switch {
	case errors.Is(err, errRoleNotAllowed), err == nil && (read.Holder == nil || read.Holder.Session != hold.sessionID):
		return true, nil
	case err != nil:
		return false, err
	}
	_, err = d.releaseAtService(releasing, caller, role, read.HolderEpoch, read.HolderEpoch, false)
	lost, away := awayOf(err)
	switch {
	case errors.Is(err, store.ErrReleaseSuperseded):
		return false, nil
	case err != nil && !(away && lost.maybeDone):
		return false, err
	case err == nil:
		hold.logReleased([]string{role})
	}
	d.lists.forget()

	after, cancelAfter := clock.WithShownTimeout(d.clk(), context.WithoutCancel(ctx), roleCleanupWait)
	defer cancelAfter()
	entry, names, readErr := d.standingEntry(after, hold.sessionID, role)
	if readErr != nil || !names {
		return err == nil && readErr == nil, errors.Join(err, readErr)
	}
	if err := d.claimBack(after, entry, role); err != nil {
		return false, fmt.Errorf("the role was released, and it could not be claimed again for a newer registration that names its project: %w", err)
	}
	c.logger.Info("listener gave a session's role claim back, which it released as a newer registration of the session was stored",
		slog.String("session_id", hold.sessionID), slog.String("role", role))
	return false, nil
}

func (d *listenerDeps) standingEntry(ctx context.Context, sessionID, role string) (entry session.SessionEntry, names bool, err error) {
	entry, _, err = d.sessions.ReadEntry(ctx, sessionID)
	return entry, roleOfProjects(role, entry.TokenProjects().Received()), err
}

func (d *listenerDeps) claimBack(ctx context.Context, entry session.SessionEntry, role string) error {
	defer d.lists.forget()
	if err := d.claimPresent(ctx, entry, entry.ClientInstanceID); err != nil {
		return err
	}
	_, err := d.claimAtService(ctx, d.storedCaller(ctx, entry), serviceClaim{
		role: role, session: entry.SessionID, process: entry.ClientInstanceID, conditional: true,
	})
	if err != nil {
		return err
	}
	_, err = d.registry.FollowRole(ctx, entry.SessionID, entry.MachineID, role, "", sentSeries(d.checkCounters.RecordWrites, "term", "role_claim"))
	return err
}

// storedCaller is the session of entry with the rights that its registration stored. The recorded principal counts
// only where the entry's own registration made it: one that changes it clears the record before it stores the entry,
// and writes it again as it answers. In between nobody can say who is behind the session, so it stands for itself,
// and until it claims the role again no other session counts as the same person's.
//
// The service compares sessions by oauthwire.Principal of who is behind them, which leaves a recorded principal as
// it is; a person's own it leaves so only for the scope person.
func (d *listenerDeps) storedCaller(ctx context.Context, entry session.SessionEntry) roleCaller {
	scope := native.CanonicalScope{
		Scope: native.RoleScopeNamed, Projects: slices.Compact(slices.Sorted(slices.Values(entry.Projects))),
		OnBehalfOf: native.RoleServiceOnBehalfOf(native.RoleCallerSession, entry.SessionID),
	}
	record, _, err := d.known.Read(ctx, entry.SessionID)
	if err == nil && entry.OwnerFor(record.Principal, "") == session.OwnerCaller {
		scope.OnBehalfOf = record.Principal
		if strings.HasPrefix(record.Principal, "person:") {
			scope.Scope = native.RoleScopePerson
		}
	}
	return roleCaller{Kind: native.RoleCallerSession, Identity: entry.SessionID, Session: entry.SessionID, Process: entry.ClientInstanceID, Scope: scope}
}
