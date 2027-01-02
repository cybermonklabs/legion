package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

type serviceClaim struct {
	role, session, process, replaced string
	soft, conditional                bool
}

type serviceGrant struct {
	epoch  uint64
	former string
}

type roleHeld struct {
	role, holder string
	epoch        uint64
	condition    bool
}

func (e *roleHeld) Error() string {
	if e.condition {
		return "role held by another session"
	}
	return (&store.ErrRoleHeld{Role: e.role, Holder: e.holder, HolderEpoch: e.epoch}).Error()
}

const epochOfNoHolder uint64 = 1

func (d *listenerDeps) claimAtService(ctx context.Context, caller roleCaller, claim serviceClaim) (serviceGrant, error) {
	defer d.roleCleanup.unsettle(claim.session)
	name, err := contracts.RoleClaimOf(claim.role)
	if err != nil {
		return serviceGrant{}, err
	}
	isOutright := !claim.soft && !claim.conditional
	for tested, unnamed := false, false; ; {
		read, err := d.leaseAtService(ctx, &caller, claim.role)
		if err != nil && !(isOutright && read.HolderEpoch > 0) {
			return serviceGrant{}, err
		}
		former := ""
		if read.Holder != nil {
			former = read.Holder.Session
		}
		if claim.conditional && former != "" && former != claim.session && former != claim.replaced {
			return serviceGrant{}, &roleHeld{role: claim.role, holder: former, epoch: read.HolderEpoch, condition: true}
		}
		ask := native.RoleClaimRequest{
			Role: name.Role, Project: name.Project, ClientInstanceID: claim.process,
			Mode: native.RoleClaimModeSoft, PreviousSessionID: claim.replaced,
		}
		if isOutright || former != "" && !claim.soft {
			ask.Mode = native.RoleClaimModeHard
			if read.HolderEpoch > 0 || !unnamed {
				ask.IfEpoch = new(max(read.HolderEpoch, epochOfNoHolder))
			}
		}
		if former == "" && (err != nil || unnamed) {
			former = d.lists.holderOf(ctx, contracts.RoleClaimKey(name.Project, name.Role))
		}
		answer, err := d.sides.service.claim(ctx, caller, ask)
		switch {
		case err != nil:
			d.lists.passed(name, "")
			return serviceGrant{}, d.sides.unsure(claim.role, err)
		case answer.Result == native.RoleClaimResultUnavailable:
			later := d.sides.later(claim.role, answer.RetryAfterMs, "it took no claim now")
			later.maybeDone = !claim.conditional
			d.lists.passed(name, "")
			return serviceGrant{}, later
		case answer.Result == native.RoleClaimResultHeld:
			if former == claim.session {
				former = ""
			}
			d.lists.passed(name, claim.session)
			return serviceGrant{epoch: answer.HolderEpoch, former: former}, nil
		case answer.Reason == native.RoleClaimRefusalNotAllowed:
			return serviceGrant{}, errRoleNotAllowed
		case !claim.soft && !tested:
			tested, unnamed = claim.conditional, isOutright && answer.Holder == nil
			continue
		}
		held := &roleHeld{role: claim.role}
		if answer.Holder != nil {
			held.holder = answer.Holder.Session
			if held.holder == former {
				held.epoch = read.HolderEpoch
			}
		}
		return serviceGrant{}, held
	}
}

func (d *listenerDeps) claimPresent(ctx context.Context, entry session.SessionEntry, process string) error {
	if d.presence == nil {
		return errors.New("this listener writes no presence records, and the role service gives a role to no session without one")
	}
	return d.presence.write(ctx, entry, process, d.clk().Now().Add(requestBoundAtLeast(presenceCallTimeout)))
}

type landedClaim struct {
	role, session    string
	replaced, former string
	registration     session.ClaimRegistration
	records          bool
	item             store.Interest
	epoch            uint64
	roleWarning      string
	knownUnavailable bool
	drains           bool
}

func (d *listenerDeps) claimPassed(ctx context.Context, w http.ResponseWriter, r *http.Request, logger *logging.Logger, caller roleCaller, claim serviceClaim, present session.SessionEntry, landed landedClaim) (bool, error) {
	caller.Process = claim.process
	if err := d.claimPresent(ctx, present, claim.process); err != nil {
		writeRoleClaimNotWritten(w, fmt.Sprintf("%s: the role service serves role %s and gives it to no session without a presence record, which was not written: %s", busUnansweredPrefix, claim.role, err))
		return false, nil
	}
	granted, err := d.claimAtService(ctx, caller, claim)
	var held *roleHeld
	switch {
	case errors.As(err, &held):
		d.answerRoleHeld(ctx, w, r, logger, held)
		return false, nil
	case err != nil:
		return false, err
	}
	landed.former, landed.epoch = granted.former, granted.epoch
	sent := sentSeries(d.checkCounters.RecordWrites, "term", "role_claim")
	landed.item, err = d.registry.FollowRole(ctx, claim.session, landed.registration.MachineID, claim.role, granted.former, sent)
	recordFollowedTopics(ctx, d, claim.session, sent, false, logger)
	if granted.former != "" && granted.former != claim.session {
		narrowFormerHolder(ctx, d, logger, claim.role, claim.session, granted.former)
	}
	if err != nil {
		logger.Warn("listener role claim landed at the role service, but the role's topic was not written on the claimant's interest record; the claim is answered as it stands",
			slog.String("role", claim.role), slog.String("session_id", claim.session), slog.String("error", err.Error()))
		row, held := d.registry.Cached(claim.session)
		if !held {
			row = store.Interest{SessionID: claim.session, MachineID: landed.registration.MachineID}
		}
		landed.item = row
	}
	d.answerLandedClaim(ctx, w, r, logger, landed)
	return true, nil
}

func (d *listenerDeps) answerRoleHeld(ctx context.Context, w http.ResponseWriter, r *http.Request, logger *logging.Logger, held *roleHeld) {
	if held.holder == "" {
		writeJSON(w, http.StatusConflict, roleHeldElsewhere(held.role))
		return
	}
	named, err := holderNamed(ctx, r, d, held.holder)
	if err != nil {
		writeHolderUnchecked(w, logger, held.role, held.holder, err)
		return
	}
	if !named {
		writeJSON(w, http.StatusConflict, roleHeldElsewhere(held.role))
		return
	}
	answer := map[string]any{"error": held.Error(), "role": held.role, "holder": held.holder}
	if held.condition {
		answer["code"] = listenerwire.CodeHolderConditionFailed
	}
	withHolderEpoch(answer, held.epoch)
	writeJSON(w, http.StatusConflict, answer)
}

type roleReleaser = func(ctx context.Context, role string, epoch uint64, handsBack bool) (store.ReleaseElsewhere, error)

func (d *listenerDeps) roleReleaserFor(r *http.Request, sessionID, process string, force bool) roleReleaser {
	leaves := func(stands bool) store.ReleaseElsewhere {
		return func(context.Context) (bool, error) { return stands, nil }
	}
	asked := func(ctx context.Context, role string, epoch uint64, handsBack bool) (store.ReleaseElsewhere, error) {
		side, err := d.sides.route(ctx, rolelease.ActRelease, role, false)
		d.sides.reached(rolelease.ActRelease, side)
		if err != nil || side.listener() {
			return nil, err
		}
		caller, err := d.callerFor(r, role, side, sessionID, process)
		if err != nil {
			return nil, err
		}
		if token, proved := brokerCaller(r); !proved || token.Session != sessionID {
			if err := d.registeredHere(ctx, sessionID); err != nil {
				return nil, err
			}
		}
		name, err := contracts.RoleClaimOf(role)
		if err != nil {
			return nil, err
		}
		read, err := d.leaseAtService(ctx, &caller, role)
		if errors.Is(err, errRoleNotAllowed) && !d.sides.service.serves(name.Project) {
			if force {
				return nil, err
			}
			return leaves(true), nil
		}
		switch {
		case errors.Is(err, errRoleNotAllowed):
			return leaves(false), nil
		case err != nil:
			return nil, err
		case read.Holder == nil || read.Holder.Session != sessionID:
			return leaves(false), nil
		case !force && !handsBack && (process == "" || read.Holder.ClientInstanceID != process):
			return leaves(true), nil
		case epoch != 0 && side.lostAfter(epoch) && read.Holder.ClientInstanceID == process:
			epoch = read.HolderEpoch
		}
		return func(ctx context.Context) (bool, error) {
			stands, err := d.releaseAtService(ctx, caller, role, read.HolderEpoch, epoch, handsBack)
			if d.sides.movedSince(ctx, role, side, err) {
				err = fmt.Errorf("%w: %w", store.ErrRoleMoved, err)
			}
			return stands, err
		}, nil
	}
	return func(ctx context.Context, role string, epoch uint64, handsBack bool) (store.ReleaseElsewhere, error) {
		release, err := asked(ctx, role, epoch, handsBack)
		if errors.Is(err, errRoleSideChanged) {
			d.sides.freshKeys(ctx)
			return asked(ctx, role, epoch, handsBack)
		}
		return release, err
	}
}

func (d *listenerDeps) releaseAtService(ctx context.Context, caller roleCaller, role string, held, stated uint64, handsBack bool) (bool, error) {
	if stated != 0 && stated < held {
		return true, store.ErrReleaseSuperseded
	}
	name, err := contracts.RoleClaimOf(role)
	if err != nil {
		return false, err
	}
	ask := native.RoleReleaseRequest{HeldRole: native.HeldRole{Role: name.Role, Project: name.Project, HolderEpoch: held}, Mode: native.RoleReleaseModeRelease}
	if handsBack {
		ask.Mode = native.RoleReleaseModeHandBack
	}
	answer, err := d.sides.service.release(ctx, caller, ask)
	d.lists.passed(name, "")
	switch {
	case err != nil:
		return false, d.sides.unsure(role, err)
	case answer.Result == native.RoleEndResultUnavailable:
		later := d.sides.later(role, answer.RetryAfterMs, "it took no release now")
		later.maybeDone = true
		return false, later
	case answer.Result == native.RoleEndResultSuperseded && stated != 0:
		return true, store.ErrReleaseSuperseded
	}
	return handsBack && answer.Result == native.RoleEndResultDone, nil
}

func (d *listenerDeps) registeredHere(ctx context.Context, sessionID string) error {
	_, err := d.sessions.Get(sessionID)
	if errors.Is(err, nats.ErrKeyNotFound) {
		readCtx, cancel := clock.WithShownTimeout(d.clk(), ctx, sendRequestBound(roleHolderReadTimeout))
		_, err = d.sessions.RefreshFromLeader(readCtx, sessionID)
		cancel()
	}
	if errors.Is(err, nats.ErrKeyNotFound) {
		return errRoleSessionUnknown
	}
	return err
}
