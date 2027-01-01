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

// claimAtService claims under the holder that it has just read, so a claim that is long on its way takes the role
// from nobody who came later: with that holder's epoch, or soft where the read names nobody. A hard claim takes the
// role also from a live holder whom its caller may not see, and of such a one neither the read nor the refusal says
// a word: it goes once more then, with no epoch.
func (d *listenerDeps) claimAtService(ctx context.Context, caller roleCaller, claim serviceClaim) (serviceGrant, error) {
	defer d.roleCleanup.unsettle(claim.session)
	name, err := contracts.RoleClaimOf(claim.role)
	if err != nil {
		return serviceGrant{}, err
	}
	for tested := false; ; {
		read, err := d.leaseAtService(ctx, &caller, claim.role)
		if err != nil {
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
		if former != "" && !claim.soft {
			ask.Mode, ask.IfEpoch = native.RoleClaimModeHard, &read.HolderEpoch
		}
		answer, err := d.sides.service.claim(ctx, caller, ask)
		if hidden := answer.Reason == native.RoleClaimRefusalHeldByOther && answer.Holder == nil; hidden && former == "" && !claim.soft && !claim.conditional {
			former, ask.Mode = d.lists.holderOf(ctx, contracts.RoleClaimKey(name.Project, name.Role)), native.RoleClaimModeHard
			answer, err = d.sides.service.claim(ctx, caller, ask)
		}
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
			tested = claim.conditional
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

func (d *listenerDeps) claimPassed(ctx context.Context, w http.ResponseWriter, r *http.Request, logger *logging.Logger, caller roleCaller, claim serviceClaim, present session.SessionEntry, landed landedClaim) bool {
	caller.Process = claim.process
	if err := d.claimPresent(ctx, present, claim.process); err != nil {
		writeRoleClaimNotWritten(w, fmt.Sprintf("%s: the role service serves role %s and gives it to no session without a presence record, which was not written: %s", busUnansweredPrefix, claim.role, err))
		return false
	}
	granted, err := d.claimAtService(ctx, caller, claim)
	var held *roleHeld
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
	return true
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

// roleReleaserFor ends the clean-up's looks at a role only for a release that gives the role up: before one goes out,
// and where the role is free. A claim of the clean-up can land between the read that finds the role free and the end of
// the looks, so the lease is read once more then.
func (d *listenerDeps) roleReleaserFor(r *http.Request, sessionID, process string, force bool) roleReleaser {
	leaves := func(stands bool) store.ReleaseElsewhere {
		return func(context.Context) (bool, error) { return stands, nil }
	}
	return func(ctx context.Context, role string, epoch uint64, handsBack bool) (store.ReleaseElsewhere, error) {
		caller, err := d.callerFor(r, role, d.sides.of(role), sessionID, process)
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
		asks, by := d.sides.ownHold(caller, name.Project), releaser{process: process, force: force || handsBack}
		read, err := d.leaseAtService(ctx, &asks, role)
		isFree := func() bool {
			return errors.Is(err, errRoleNotAllowed) || err == nil && (read.Holder == nil || read.Holder.Session != sessionID)
		}
		if isFree() && d.roleCleanup.leave(sessionID, by, role) {
			read, err = d.leaseAtService(ctx, &asks, role)
		}
		switch {
		case isFree():
			return leaves(false), nil
		case err != nil:
			return nil, err
		case !by.frees(read.Holder.ClientInstanceID):
			return leaves(true), nil
		}
		return func(ctx context.Context) (bool, error) {
			if epoch != 0 && epoch < read.HolderEpoch {
				return true, store.ErrReleaseSuperseded
			}
			d.roleCleanup.leave(sessionID, releaser{force: true}, role)
			return d.releaseAtService(ctx, caller, role, read.HolderEpoch, epoch, handsBack)
		}, nil
	}
}

func (d *listenerDeps) releaseAtService(ctx context.Context, caller roleCaller, role string, held, stated uint64, handsBack bool) (bool, error) {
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
