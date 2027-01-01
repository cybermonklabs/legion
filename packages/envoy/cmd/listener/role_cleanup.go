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
	"github.com/sjawhar/envoy/internal/roleservice"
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
//
// A release can take a role from a newer registration that names its project: the holder epoch does not tell the
// two apart, because a session that claims again keeps its epoch, and the service can carry a release out as late
// as roleservice.ActLimit after the call. So each role is looked at from the moment when its release goes out, for
// that long, and until a look gets an answer. A release that gives the role up for the session ends this (leave).
type roleCleanup struct {
	d      *listenerDeps
	logger *logging.Logger
	wake   chan struct{}
	passes atomic.Int64

	mu         sync.Mutex
	noted      map[string]notedSession
	clean      map[string]roleJudgement
	cleanSince time.Time
	released   map[releasedRole]releasedClaim
}

type releasedRole struct{ session, role string }

type releasedClaim struct {
	epoch   uint64
	process string
	until   time.Time
}

type releaser struct {
	process string
	force   bool
}

func (r releaser) frees(process string) bool {
	return r.force || r.process != "" && r.process == process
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
	return &roleCleanup{d: d, logger: logger, wake: make(chan struct{}, 1), noted: map[string]notedSession{}, clean: map[string]roleJudgement{}, released: map[releasedRole]releasedClaim{}}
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
	c.wakeUp()
}

func (c *roleCleanup) wakeUp() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// unsettle ends the session's mark: it may hold a role that no clean-up has judged.
func (c *roleCleanup) unsettle(sessionID string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.clean, sessionID)
}

// leave ends the looks at these roles of the session, and at each of them where none is named, for a release that
// gives the role up, and answers whether it ended one. A process gives up the claim of its own that the clean-up
// released, and the one that a look would make for it. Another process of the session gives up neither.
func (c *roleCleanup) leave(sessionID string, by releaser, roles ...string) (ended bool) {
	if c == nil {
		return false
	}
	entry, _ := c.d.sessions.Get(sessionID)
	c.mu.Lock()
	defer c.mu.Unlock()
	maps.DeleteFunc(c.released, func(of releasedRole, claim releasedClaim) bool {
		ends := of.session == sessionID && (len(roles) == 0 || slices.Contains(roles, of.role)) &&
			(by.frees(claim.process) || by.frees(entry.ClientInstanceID))
		ended = ended || ends
		return ends
	})
	return ended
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
			if c.waits() {
				c.wakeUp()
			}
			c.passes.Add(1)
			if c.d.clk().Sleep(ctx, roleCleanupPause) != nil {
				return
			}
		}
	}()
	return done
}

func (c *roleCleanup) waits() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.noted)+len(c.released) > 0
}

// take gives the noted sessions and marks them as clean before they are judged, so that a claim which lands
// meanwhile ends the mark.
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

func (c *roleCleanup) watched() []releasedRole {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Collect(maps.Keys(c.released))
}

// pass leaves the other looks out after the first that used its whole time up, and the other sessions after the first
// role that did: a service that is silent would cost as much for each of them.
func (c *roleCleanup) pass(ctx context.Context) {
	for _, of := range c.watched() {
		if ctx.Err() != nil {
			return
		}
		if c.look(ctx, of) {
			break
		}
	}
	noted := c.take()
	if len(noted) == 0 {
		return
	}
	// A session that a kept list clears would stay marked for minutes, with a role that it took after that list.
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
	d := c.d
	if side := d.sides.of(role); !side.service() {
		return false, false, d.sides.away(role, side.away)
	}
	releasing, cancel := clock.WithShownTimeout(d.clk(), ctx, roleCleanupWait)
	defer cancel()
	sent, done, err := c.release(releasing, hold, role)
	late = err != nil && releasing.Err() != nil
	if sent {
		late = c.look(context.WithoutCancel(ctx), releasedRole{hold.sessionID, role}) || late
	}
	return done, late, err
}

// release releases role unless the session's stored entry names the role's project. It answers whether the service
// may carry a release out, also after an error, and whether the session is left without the role.
//
// It reads the lease before the entry. A process that registers with the project and claims the role in between gets
// a later epoch than the lease that was read, so the release does not reach its claim.
func (c *roleCleanup) release(ctx context.Context, hold *edgeTopicHold, role string) (sent, done bool, err error) {
	d := c.d
	name, err := contracts.RoleClaimOf(role)
	if err != nil {
		return false, false, err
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
		return false, true, nil
	case err != nil:
		return false, false, err
	}
	if _, names, err := d.standingEntry(ctx, hold.sessionID, role); err != nil || names {
		return false, false, err
	}
	c.mu.Lock()
	c.released[releasedRole{hold.sessionID, role}] = releasedClaim{
		epoch: read.HolderEpoch, process: read.Holder.ClientInstanceID, until: d.clk().Now().Add(roleCleanupWait + roleservice.ActLimit),
	}
	c.mu.Unlock()
	_, err = d.releaseAtService(ctx, caller, role, read.HolderEpoch, read.HolderEpoch, false)
	d.lists.forget()
	switch {
	case errors.Is(err, store.ErrReleaseSuperseded):
		c.leave(hold.sessionID, releaser{force: true}, role)
		return false, false, nil
	case err == nil:
		hold.logReleased([]string{role})
	}
	return true, err == nil, err
}

// look claims a released role back where its session may hold it and nobody does. It answers whether it used its
// whole time up.
func (c *roleCleanup) look(ctx context.Context, of releasedRole) (late bool) {
	claim, waits := c.watches(of)
	if !waits {
		return false
	}
	began := c.d.clk().Now()
	looking, cancel := clock.WithShownTimeout(c.d.clk(), ctx, roleCleanupWait)
	defer cancel()
	isOver, err := c.claimBack(looking, of, claim.epoch)
	if err != nil {
		c.logger.Warn("listener could not see whether a role that it released belongs to its session again; it looks again",
			slog.String("session_id", of.session), slog.String("role", of.role), slog.String("error", err.Error()))
		return looking.Err() != nil
	}
	if isOver || !began.Before(claim.until) {
		c.leave(of.session, releaser{force: true}, of.role)
	}
	return false
}

func (c *roleCleanup) watches(of releasedRole) (claim releasedClaim, waits bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	claim, waits = c.released[of]
	return claim, waits
}

// claimBack claims the role for its session where the session's stored entry names the project and nobody holds
// the role. The claim is a soft one, so a process or a session that took the role meanwhile keeps it.
//
// It answers that the looks are over where a claim later than released, the epoch that this listener released, has
// been given up: each grant raises the epoch and a release keeps it, so that release was not this listener's. Where
// no later epoch was granted, the service does not tell a release through another listener from this one's.
func (c *roleCleanup) claimBack(ctx context.Context, of releasedRole, released uint64) (isOver bool, err error) {
	d := c.d
	entry, names, err := d.standingEntry(ctx, of.session, of.role)
	if err != nil {
		return false, err
	}
	switch side := d.sides.of(of.role); {
	case !names, side.listener():
		return false, nil
	case !side.service():
		return false, d.sides.away(of.role, side.away)
	}
	caller := d.storedCaller(ctx, entry)
	read, err := d.leaseAtService(ctx, &caller, of.role)
	switch {
	case err != nil || read.Holder != nil:
		return false, err
	case read.HolderEpoch > released:
		return true, nil
	}
	if _, waits := c.watches(of); !waits {
		return true, nil
	}
	if err := d.claimPresent(ctx, entry, entry.ClientInstanceID); err != nil {
		return false, err
	}
	granted, err := d.claimAtService(ctx, caller, serviceClaim{role: of.role, session: of.session, process: entry.ClientInstanceID, soft: true})
	d.lists.forget()
	var held *roleHeld
	switch {
	case errors.As(err, &held):
		return false, nil
	case err != nil:
		return false, err
	}
	if _, waits := c.watches(of); !waits {
		// The session released the role itself, or ended, while this claim was on its way.
		_, err := d.releaseAtService(ctx, caller, of.role, granted.epoch, granted.epoch, false)
		return true, err
	}
	c.logger.Info("listener gave a session's role claim back, which it released as a newer registration of the session was stored",
		slog.String("session_id", of.session), slog.String("role", of.role))
	_, err = d.registry.FollowRole(ctx, entry.SessionID, entry.MachineID, of.role, "", sentSeries(d.checkCounters.RecordWrites, "term", "role_claim"))
	return false, err
}

func (d *listenerDeps) standingEntry(ctx context.Context, sessionID, role string) (entry session.SessionEntry, names bool, err error) {
	entry, _, err = d.sessions.ReadEntry(ctx, sessionID)
	return entry, roleOfProjects(role, entry.TokenProjects().Received()), err
}

// storedCaller is the session of entry with the rights that its registration stored. The recorded principal counts
// only where the entry's own registration made it: one that changes it clears the record before it stores the entry,
// and writes it again as it answers. In between nobody can say who is behind the session, so it stands for itself,
// and until it claims the role again no other session counts as the same person's.
//
// The service compares sessions by oauthwire.Principal of who is behind them, which leaves a recorded principal as
// it is; a person's own it leaves so only for the scope person. It refuses a caller who names a project that this
// listener does not serve, and a session can register with one at another listener.
func (d *listenerDeps) storedCaller(ctx context.Context, entry session.SessionEntry) roleCaller {
	served := slices.DeleteFunc(slices.Clone(entry.Projects), func(project string) bool { return !d.sides.service.serves(project) })
	scope := native.CanonicalScope{
		Scope: native.RoleScopeNamed, Projects: slices.Compact(slices.Sorted(slices.Values(served))),
		OnBehalfOf: native.RoleServiceOnBehalfOf(native.RoleCallerSession, entry.SessionID),
	}
	record, _, err := d.known.Read(ctx, entry.SessionID)
	if err == nil && record.Principal != "" && entry.OwnerFor(record.Principal, "") == session.OwnerCaller {
		scope.OnBehalfOf = record.Principal
		if strings.HasPrefix(record.Principal, "person:") {
			scope.Scope = native.RoleScopePerson
		}
	}
	return roleCaller{Kind: native.RoleCallerSession, Identity: entry.SessionID, Session: entry.SessionID, Process: entry.ClientInstanceID, Scope: scope}
}
