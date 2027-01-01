package main

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	roleCleanupPause = roleListServes
	roleCleanupWait  = 5 * time.Second
	roleCleanServes  = 5 * time.Minute
)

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
		if err != nil {
			return
		}
		if len(unnamed) == 0 {
			c.unsettle(hold.sessionID)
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

func (c *roleCleanup) unsettle(sessionID string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.clean, sessionID)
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

func (c *roleCleanup) take() map[string]notedSession {
	c.mu.Lock()
	defer c.mu.Unlock()
	noted := c.noted
	c.noted = map[string]notedSession{}
	for sessionID, note := range noted {
		c.clean[sessionID] = note.judged
	}
	return noted
}

func (c *roleCleanup) pass(ctx context.Context) {
	noted := c.take()
	if len(noted) == 0 {
		return
	}
	c.d.lists.forget()
	held, err := c.d.lists.of(ctx, slices.Collect(maps.Keys(noted)))
	if err != nil {
		c.logger.Warn("listener could not list the held roles, so it gave back none that a session may no longer hold; the next registration of each session tries again",
			slog.Int("sessions", len(noted)), slog.String("error", err.Error()))
	}
	ends := err != nil
	for sessionID, note := range noted {
		settled := false
		if !ends && ctx.Err() == nil {
			settled, ends = c.settle(ctx, note.hold, held[sessionID])
		}
		if !settled {
			c.unsettle(sessionID)
		}
	}
}

func (c *roleCleanup) settle(ctx context.Context, hold *edgeTopicHold, held []string) (settled, late bool) {
	rule := hold.roleRule()
	settled = true
	for _, role := range held {
		holds, err := rule(role)
		if err == nil && (holds || c.d.sides.of(role).listener()) {
			continue
		}
		done := false
		if err == nil {
			done, late, err = c.giveBack(ctx, hold, role)
		}
		if err != nil {
			c.logger.Warn("listener did not finish giving a role back that its session may no longer hold; the session's next registration tries again",
				slog.String("session_id", hold.sessionID), slog.String("role", role), slog.String("error", err.Error()))
		}
		settled = settled && done
		if late {
			return false, true
		}
	}
	return settled, false
}

func (c *roleCleanup) giveBack(ctx context.Context, hold *edgeTopicHold, role string) (done, late bool, err error) {
	if side := c.d.sides.of(role); !side.service() {
		return false, false, c.d.sides.away(role, side.away)
	}
	releasing, cancel := clock.WithShownTimeout(c.d.clk(), ctx, roleCleanupWait)
	defer cancel()
	done, err = c.release(releasing, hold, role)
	return done, err != nil && releasing.Err() != nil, err
}

func (c *roleCleanup) release(ctx context.Context, hold *edgeTopicHold, role string) (done bool, err error) {
	d := c.d
	name, err := contracts.RoleClaimOf(role)
	if err != nil {
		return false, err
	}
	// The worker asks with a right to the role's project, which the session no longer has: the service can refuse to
	// tell a session without one of its own hold. The answer stays in this listener, which serves the project.
	caller := roleCaller{
		Kind: native.RoleCallerSession, Identity: hold.sessionID, Session: hold.sessionID, Scope: native.CanonicalScope{
			Scope: native.RoleScopeNamed, Projects: []string{name.Project}, OnBehalfOf: native.RoleServiceOnBehalfOf(native.RoleCallerSession, hold.sessionID),
		},
	}
	read, err := d.leaseAtService(ctx, &caller, role)
	switch {
	case errors.Is(err, errRoleNotAllowed), err == nil && (read.Holder == nil || read.Holder.Session != hold.sessionID):
		return true, nil
	case err != nil:
		return false, err
	}
	entry, _, err := d.sessions.ReadEntry(ctx, hold.sessionID)
	movedFromEdge := hold.private == nil && entry.MachineID != d.delivery.machineID
	if err != nil || movedFromEdge || roleOfProjects(role, entry.TokenProjects().Received()) {
		return false, err
	}
	_, err = d.releaseAtService(ctx, caller, role, read.HolderEpoch, read.HolderEpoch, false)
	switch {
	case errors.Is(err, store.ErrReleaseSuperseded):
		return false, nil
	case err != nil:
		return false, err
	}
	hold.logReleased([]string{role})
	return true, nil
}
