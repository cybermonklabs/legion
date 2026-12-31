package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type serviceClaim struct {
	role, session, process, replaced string
	soft, conditional                bool
}

type serviceGrant struct {
	epoch  uint64
	former string
}

type roleHeldAtService struct {
	role, holder string
	epoch        uint64
	condition    bool
}

func (e *roleHeldAtService) Error() string {
	if e.condition {
		return "role held by another session"
	}
	return (&store.ErrRoleHeld{Role: e.role, Holder: e.holder, HolderEpoch: e.epoch}).Error()
}

func (d *listenerDeps) claimAtService(ctx context.Context, caller roleCaller, claim serviceClaim) (serviceGrant, error) {
	name, err := contracts.RoleClaimOf(claim.role)
	if err != nil {
		return serviceGrant{}, err
	}
	for again := claim.conditional; ; again = false {
		read, err := d.leaseAtService(ctx, &caller, claim.role)
		if err != nil {
			return serviceGrant{}, err
		}
		ask := native.RoleClaimRequest{
			Role: name.Role, Project: name.Project, ClientInstanceID: claim.process,
			Mode: native.RoleClaimModeHard, PreviousSessionID: claim.replaced,
		}
		former := ""
		if read.Holder != nil {
			former = read.Holder.Session
		}
		if claim.conditional && former != "" && former != claim.session && former != claim.replaced {
			return serviceGrant{}, &roleHeldAtService{role: claim.role, holder: former, epoch: read.HolderEpoch, condition: true}
		}
		switch {
		case claim.soft || claim.conditional && former == "":
			ask.Mode = native.RoleClaimModeSoft
		case claim.conditional:
			ask.IfEpoch = &read.HolderEpoch
		}
		answer, err := d.sides.service.claim(ctx, caller, ask)
		switch {
		case err != nil:
			return serviceGrant{}, d.sides.unsure(claim.role, err)
		case answer.Result == native.RoleClaimResultUnavailable:
			return serviceGrant{}, d.sides.later(claim.role, answer.RetryAfterMs, "it took no claim now")
		case answer.Result == native.RoleClaimResultHeld:
			if former == claim.session {
				former = ""
			}
			return serviceGrant{epoch: answer.HolderEpoch, former: former}, nil
		case answer.Reason == native.RoleClaimRefusalNotAllowed:
			return serviceGrant{}, errRoleNotAllowed
		case again:
			continue
		}
		held := &roleHeldAtService{role: claim.role}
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

func (d *listenerDeps) claimPassed(ctx context.Context, w http.ResponseWriter, r *http.Request, logger *logging.Logger, claim serviceClaim, present session.SessionEntry, landed landedClaim) bool {
	caller, err := callerForRoleService(r, claim.session, claim.process)
	if err != nil {
		writeRoleActRefused(w, err, roleActClaim)
		return false
	}
	if err := d.claimPresent(ctx, present, claim.process); err != nil {
		writeRoleClaimNotWritten(w, fmt.Sprintf("%s: the role service serves role %s and gives it to no session without a presence record, which was not written: %s", busUnansweredPrefix, claim.role, err))
		return false
	}
	granted, err := d.claimAtService(ctx, caller, claim)
	d.lists.forget()
	var held *roleHeldAtService
	switch {
	case errors.As(err, &held):
		d.answerRoleHeld(ctx, w, r, logger, held)
		return false
	case err != nil:
		if _, ok := writeRoleActRefused(w, err, roleActClaim); !ok {
			writeRoleClaimNotWritten(w, fmt.Sprintf("%s: %s", busUnansweredPrefix, err))
		}
		return false
	}
	landed.former, landed.epoch = granted.former, granted.epoch
	landed.item, err = d.registry.FollowRole(ctx, claim.session, landed.registration.MachineID, claim.role, sentSeries(d.checkCounters.RecordWrites, "term", "role_claim"))
	if err != nil {
		writeStoreError(ctx, w, hideClaimant(logger, "listener role claim landed at the role service, but the role's topic was not written on the claimant's interest record; its answer names no session",
			claim.role, claim.session, "write the topic of role "+claim.role+" on the claimant's interest record", err), http.StatusServiceUnavailable)
		return true
	}
	d.answerLandedClaim(ctx, w, r, logger, landed)
	return true
}

func (d *listenerDeps) answerRoleHeld(ctx context.Context, w http.ResponseWriter, r *http.Request, logger *logging.Logger, held *roleHeldAtService) {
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

type roleReleaser = func(ctx context.Context, role string, epoch uint64, handsBack bool) (bool, error)

func (d *listenerDeps) roleReleaserFor(r *http.Request, sessionID, process string, force bool) roleReleaser {
	return func(ctx context.Context, role string, epoch uint64, handsBack bool) (bool, error) {
		side := d.sides.of(role)
		if !side.service() {
			return false, d.sides.away(role, side.away)
		}
		caller, err := callerForRoleService(r, sessionID, process)
		if err != nil {
			return false, err
		}
		if token, proved := brokerCaller(r); !proved || token.Session != sessionID {
			if err := d.registeredHere(ctx, sessionID); err != nil {
				return false, err
			}
		}
		read, err := d.leaseAtService(ctx, &caller, role)
		if err != nil {
			return false, err
		}
		switch {
		case read.Holder == nil || read.Holder.Session != sessionID:
			return false, nil
		case !force && process != "" && read.Holder.ClientInstanceID != process:
			return true, nil
		}
		defer d.lists.forget()
		return d.releaseAtService(ctx, caller, role, read.HolderEpoch, epoch, handsBack)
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
	switch {
	case err != nil:
		return false, d.sides.unsure(role, err)
	case answer.Result == native.RoleEndResultUnavailable:
		return false, d.sides.later(role, answer.RetryAfterMs, "it took no release now")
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
