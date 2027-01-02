package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const roleProjectsTries = 10 * time.Minute

func (d *listenerDeps) passProjects(r *http.Request, sessionID, process string, registered registeredSession, logger *logging.Logger) {
	if !registered.rescoped || d.sides.listenerServesAll() {
		return
	}
	caller, err := callerForRoleService(r, sessionID, process)
	if err != nil || caller.Kind != native.RoleCallerSession {
		return
	}
	projects := registeringProjects(r).Received()
	d.delivery.roleKeepDrains.run(func(ctx context.Context) {
		if err := d.untilPassed(ctx, func() error { return d.claimWithProjects(ctx, caller, projects) }); err != nil {
			logger.Warn("the role service did not hear which projects a session may read now, so it can leave the session without word of a role's message that names a new one until the session claims the role again",
				slog.String("session_id", sessionID), slog.String("error", err.Error()))
		}
	})
}

func (d *listenerDeps) untilPassed(ctx context.Context, pass func() error) error {
	for ends := d.clk().Now().Add(roleProjectsTries); ; {
		err := pass()
		if err == nil || ctx.Err() != nil {
			return nil
		}
		wait := roleAwayRetry
		if away, is := awayOf(err); is {
			wait = max(wait, away.retry)
		}
		if d.clk().Now().Add(wait).After(ends) {
			return err
		}
		if d.clk().Sleep(ctx, wait) != nil {
			return nil
		}
	}
}

func (d *listenerDeps) claimWithProjects(ctx context.Context, caller roleCaller, projects []string) error {
	entry, registered, err := d.sessions.ReadEntry(ctx, caller.Session)
	if err != nil {
		return err
	}
	if !registered || entry.ClientInstanceID != caller.Process || !sameProjects(entry.TokenProjects().Received(), projects) {
		return nil
	}
	held, err := d.lists.heldBy(ctx, caller.Session)
	if err != nil {
		return err
	}
	var failed error
	for _, role := range held {
		failed = errors.Join(failed, d.claimRoleWithProjects(ctx, caller, role))
	}
	return failed
}

func (d *listenerDeps) claimRoleWithProjects(ctx context.Context, caller roleCaller, role string) error {
	side, err := d.sides.route(ctx, rolelease.ActClaim, role, false)
	switch {
	case err != nil || side.listener():
		return err
	case !side.service():
		return d.sides.away(role, side.away)
	}
	read, err := d.leaseAtService(ctx, &caller, role)
	if err != nil {
		return unlessDecided(err)
	}
	if h := read.Holder; h == nil || h.Session != caller.Session || h.ClientInstanceID != caller.Process || h.HandedBack {
		return nil
	}
	granted, err := d.claimAtService(ctx, caller, serviceClaim{role: role, session: caller.Session, process: caller.Process, conditional: true})
	if err != nil {
		return unlessDecided(err)
	}
	d.delivery.roleMail.claimed(landedClaim{role: role, session: caller.Session, epoch: granted.epoch})
	return nil
}

func unlessDecided(err error) error {
	if _, other := errors.AsType[*roleHeld](err); other || errors.Is(err, errRoleNotAllowed) {
		return nil
	}
	return err
}
