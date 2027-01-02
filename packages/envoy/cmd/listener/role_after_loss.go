package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func (s roleSide) lostAfter(epoch uint64) bool {
	return !s.leasesLost.IsZero() && epoch < uint64(s.leasesLost.UnixMicro())
}

func (d *listenerDeps) lostLately(role string) bool {
	side := d.sides.of(role)
	return side.service() && !side.leasesLost.IsZero() && d.clk().Now().Sub(side.leasesLost) < rolelease.CopyAge
}

func (d *listenerDeps) claimAfterLoss(ctx context.Context, r *http.Request, logger *logging.Logger, present session.SessionEntry, row store.Interest, may []string, budgetEnds time.Time) {
	lost := slices.DeleteFunc(row.Roles(), func(role string) bool { return !slices.Contains(may, role) || !d.lostLately(role) })
	if lost != nil || len(lost) == 0 {
		return
	}
	clk := d.clk()
	ctx, cancel := clock.WithShownTimeout(clk, ctx, min(roleHolderAskWait, budgetEnds.Sub(clk.Now())/outageReadShare))
	defer cancel()
	for _, role := range lost {
		about := []slog.Attr{slog.String("role", role), slog.String("session_id", present.SessionID)}
		switch epoch, err := d.claimLostRole(ctx, r, role, present); {
		case err != nil:
			logger.Info("listener did not claim a role again that lost its lease; the session's next heartbeat tries again", append(about, slog.String("error", err.Error()))...)
		case epoch != 0:
			logger.Info("listener claimed a role again for a session, since the role service lost its leases", append(about, slog.Uint64("holder_epoch", epoch))...)
		}
	}
}

func (d *listenerDeps) claimLostRole(ctx context.Context, r *http.Request, role string, present session.SessionEntry) (epoch uint64, err error) {
	name, err := contracts.RoleClaimOf(role)
	if err != nil {
		return 0, err
	}
	caller, err := d.callerFor(r, role, d.sides.of(role), present.SessionID, present.ClientInstanceID)
	if err != nil {
		return 0, err
	}
	read, err := d.leaseAtService(ctx, &caller, role)
	switch {
	case errors.Is(err, errRoleNotAllowed):
		return 0, nil
	case err != nil || read.Result != native.LeaseResultNoLease:
		return 0, err
	}
	if err := d.claimPresent(ctx, present, present.ClientInstanceID); err != nil {
		return 0, err
	}
	answer, err := d.sides.service.claim(ctx, caller, native.RoleClaimRequest{
		Role: name.Role, Project: name.Project, ClientInstanceID: present.ClientInstanceID,
		Mode: native.RoleClaimModeHard, IfEpoch: new(epochOfNoHolder),
	})
	switch {
	case err != nil:
		d.lists.passed(name, "")
		return 0, err
	case answer.Result == native.RoleClaimResultUnavailable:
		return 0, d.sides.later(role, answer.RetryAfterMs, "it took no claim now")
	case answer.Result != native.RoleClaimResultHeld:
		return 0, nil
	}
	d.lists.passed(name, present.SessionID)
	d.delivery.roleMail.claimed(landedClaim{role: role, session: present.SessionID, epoch: answer.HolderEpoch})
	return answer.HolderEpoch, nil
}
