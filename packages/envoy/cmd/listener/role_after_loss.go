package main

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/roles"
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
	return side.service() && !side.leasesLost.IsZero() && d.clk().Now().Sub(side.leasesLost) < rolelease.CopyAge && !d.sides.leasedSince(role, side)
}

func (s *roleSides) leasedSince(role string, side roleSide) bool {
	lost, leased := s.leased.Load(role)
	return leased && lost.(time.Time).Equal(side.leasesLost)
}

func (s *roleSides) sawLease(role string, side roleSide, epoch uint64) {
	if !side.leasesLost.IsZero() && !side.lostAfter(epoch) {
		s.leased.Store(role, side.leasesLost)
	}
}

func (d *listenerDeps) claimAfterLoss(ctx context.Context, r *http.Request, logger *logging.Logger, present session.SessionEntry, row store.Interest, may []string, budgetEnds time.Time) {
	lost := slices.DeleteFunc(row.Roles(), func(role string) bool {
		name, err := contracts.RoleClaimOf(role)
		return err != nil || roles.ClaimRefusal(name.Role) != "" || !slices.Contains(may, role) || !d.lostLately(role)
	})
	if len(lost) == 0 {
		return
	}
	rand.Shuffle(len(lost), func(i, j int) { lost[i], lost[j] = lost[j], lost[i] })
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
	side := d.sides.of(role)
	caller, err := d.callerFor(r, role, side, present.SessionID, present.ClientInstanceID)
	if err != nil {
		return 0, err
	}
	read, err := d.leaseAtService(ctx, &caller, role)
	switch {
	case errors.Is(err, errRoleNotAllowed):
		return 0, nil
	case err != nil:
		return 0, err
	case read.Result != native.LeaseResultNoLease:
		d.sides.sawLease(role, side, read.HolderEpoch)
		return 0, nil
	}
	if err := d.claimPresent(ctx, present, present.ClientInstanceID); err != nil {
		return 0, err
	}
	answer, err := d.sides.service.claim(ctx, caller, native.RoleClaimRequest{
		Role: name.Role, Project: name.Project, ClientInstanceID: present.ClientInstanceID,
		Mode: native.RoleClaimModeHard, IfEpoch: new(epochOfNoHolder),
	})
	if err != nil || answer.Result != native.RoleClaimResultHeld {
		d.lists.passed(name, "")
	}
	switch {
	case err != nil:
		return 0, err
	case answer.Result == native.RoleClaimResultUnavailable:
		return 0, d.sides.later(role, answer.RetryAfterMs, "it took no claim now")
	case answer.Result != native.RoleClaimResultHeld:
		return 0, nil
	}
	d.sides.sawLease(role, side, answer.HolderEpoch)
	d.lists.passed(name, present.SessionID)
	d.delivery.roleMail.claimed(landedClaim{role: role, session: present.SessionID, epoch: answer.HolderEpoch})
	return answer.HolderEpoch, nil
}
