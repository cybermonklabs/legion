package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

type registrationStep uint8

const (
	registrationUndecided registrationStep = iota
	registrationDecided
	registrationRowWon
	registrationRefused
	registrationWinning
	registrationWon
)

type registrationLifecycle struct {
	d             *listenerDeps
	ctx           context.Context
	budgetEnds    time.Time
	w             http.ResponseWriter
	r             *http.Request
	logger        *logging.Logger
	hold          *edgeTopicHold
	sessionID     string
	order         uint64
	knownWrites   bus.Sent
	known         session.Admission
	replaced      session.EntryCredential
	decision      store.InterestDecision
	snapshot      store.RoleReleaseSnapshot
	admissions    *edgeAdmissions
	token         []string
	found         []string
	foundProjects []string
	foundStanding map[string][]string
	admitted      bool
	written       *session.EntryCredential
	keptWritten   bool
	released      []string
	keepsClaims   bool
	step          registrationStep
	stored        func()
}

func (d *listenerDeps) registration(ctx context.Context, budgetEnds time.Time, w http.ResponseWriter, r *http.Request, logger *logging.Logger, body listenerwire.SubscribeRequest, hold *edgeTopicHold) *registrationLifecycle {
	return &registrationLifecycle{
		d: d, ctx: ctx, budgetEnds: budgetEnds, w: w, r: r, logger: logger, hold: hold,
		sessionID: body.SessionID, order: body.InterestOrder,
		knownWrites: sentSeries(d.checkCounters.FullRegistrationWrites, "bucket", "known_sessions"),
	}
}

func (l *registrationLifecycle) numbered() bool { return l.order > 0 }

func (l *registrationLifecycle) refuse() {
	l.unstage()
	l.step = registrationRefused
}

func (l *registrationLifecycle) superseded(err error) bool {
	var superseded *store.InterestOrderSuperseded
	if !errors.As(err, &superseded) {
		return false
	}
	l.refuse()
	writeOrderSuperseded(l.w, l.r, l.d.registrationRefusals, l.logger, l.sessionID, superseded)
	return true
}

func (l *registrationLifecycle) renewsInOutage() bool {
	if !l.numbered() {
		return true
	}
	row, _, err := l.d.registry.FromLeader(l.ctx, l.sessionID)
	if err == nil {
		return !l.superseded(store.SupersededOrder(l.sessionID, row.InterestOrder, l.order))
	}
	l.logger.Warn("listener could not read the interest order the session's row stores, which a numbered registration needs before it renews anything through an outage; the registration is answered 503",
		slog.String("session_id", l.sessionID), slog.String("error", err.Error()))
	l.w.Header().Set("Retry-After", "1")
	l.d.registrationRefusals.writeStoreError(l.ctx, l.w, l.r, refusedStoreUnavailable, fmt.Errorf("read the interest order session %s's row stores: %w", l.sessionID, err), http.StatusServiceUnavailable)
	return false
}

func (l *registrationLifecycle) answerRefusal(refusal *deliveryRefusal) {
	if refusal.status == http.StatusConflict {
		l.refuse()
	}
	l.logger.Warn("listener refused a registration it can give no session consumer",
		slog.String("session_id", l.sessionID), slog.String("reason", string(refusal.Reason)), slog.Int("status", refusal.status))
	answer := listenerwire.DeliveryRefusal{Error: refusal.Error, Reason: string(refusal.Reason)}
	if refusal.status == http.StatusServiceUnavailable {
		answer.Code = string(refusal.Reason)
	}
	l.d.registrationRefusals.writeJSON(l.w, l.r, refusal.Reason, refusal.status, answer)
}

func (l *registrationLifecycle) admit(principal string, beforeClear func(session.Admission) error) error {
	var err error
	if l.numbered() {
		l.known, err = l.d.known.AdmitRegistrationUncleared(l.ctx, l.sessionID, principal, beforeClear)
	} else {
		l.known, err = l.d.known.AdmitRegistration(l.ctx, l.sessionID, principal, l.knownWrites, beforeClear)
	}
	return err
}

func (l *registrationLifecycle) decides(releases bool) bool {
	l.keepsClaims = !releases
	if l.numbered() {
		return l.decide(true)
	}
	if !releases {
		return true
	}
	released, err := l.hold.releaseRefusedRoles(l.ctx, l.d.registry)
	l.released = released
	if err != nil {
		l.logger.Warn("listener could not release a role claim of a project the session's token does not list; the registration is refused 503",
			slog.String("session_id", l.sessionID), slog.String("error", err.Error()))
		writeEdgeReleaseRefusal(l.ctx, l.w, l.r, l.d.registrationRefusals, err)
		return false
	}
	return true
}

func (l *registrationLifecycle) decide(counted bool) bool {
	decision, snapshot, replaced, err := l.read(l.ctx)
	if err == nil {
		l.decided(decision, snapshot, replaced)
		return true
	}
	var superseded *store.InterestOrderSuperseded
	if counted && errors.As(err, &superseded) && !l.known.ClearTried() {
		l.d.checkCounters.Registrations.Inc([2]string{"path", "full"})
	}
	if !l.superseded(err) {
		l.d.registrationRefusals.writeStoreError(l.ctx, l.w, l.r, refusedStoreUnavailable, err, http.StatusServiceUnavailable)
	}
	return false
}

func (l *registrationLifecycle) decided(decision store.InterestDecision, snapshot store.RoleReleaseSnapshot, replaced session.EntryCredential) {
	l.decision, l.snapshot, l.replaced = decision, snapshot, replaced
	if l.shared() {
		l.found = replaced.Reaches()
	}
}

func (l *registrationLifecycle) shared() bool { return l.hold != nil && l.hold.private != nil }

func (l *registrationLifecycle) read(ctx context.Context) (store.InterestDecision, store.RoleReleaseSnapshot, session.EntryCredential, error) {
	var snapshot store.RoleReleaseSnapshot
	var replaced session.EntryCredential
	cached, _ := l.d.registry.Cached(l.sessionID)
	if err := l.snapshotRefusedRoles(ctx, cached.Topics, true, &snapshot); err != nil {
		return store.InterestDecision{}, snapshot, replaced, err
	}
	decision, err := l.d.registry.DecideInterest(ctx, l.sessionID)
	if err != nil {
		return decision, snapshot, replaced, err
	}
	if err := store.SupersededOrder(l.sessionID, decision.Interest.InterestOrder, l.order); err != nil {
		return decision, snapshot, replaced, err
	}
	if err := l.snapshotRefusedRoles(ctx, decision.Interest.Topics, false, &snapshot); err != nil {
		return decision, snapshot, replaced, err
	}
	if l.shared() {
		if replaced, err = l.d.sessions.ReadCredential(ctx, l.sessionID); err != nil {
			return decision, snapshot, replaced, err
		}
	}
	return decision, snapshot, replaced, nil
}

func (l *registrationLifecycle) snapshotRefusedRoles(ctx context.Context, topics []string, withView bool, snapshot *store.RoleReleaseSnapshot) error {
	if l.keepsClaims {
		return nil
	}
	return l.hold.snapshotRefusedRoles(ctx, l.d.registry, topics, withView, snapshot)
}

func (l *registrationLifecycle) stage() {
	if !l.numbered() {
		l.stored = l.d.consumers.admitHeld(l.r, l.sessionID)
		return
	}
	l.step = registrationDecided
	token, held := heldProjects(l.r)
	if l.d.consumers == nil || !held {
		return
	}
	l.admissions = &l.d.consumers.admissions
	projects, _, standing, admitted := l.admissions.heldOf(l.sessionID)
	live, _ := liveStanding(l.d.registry, l.sessionID, standing)
	l.token, l.admitted = token, admitted
	l.foundProjects, l.foundStanding = slices.Clone(projects), standing
	l.found = slices.Concat(projects, live)
	l.admissions.stage(l.sessionID, slices.DeleteFunc(slices.Clone(token), func(project string) bool { return slices.Contains(l.foundProjects, project) }))
}

func (l *registrationLifecycle) settleAdmission(projects []string, standing map[string][]string) {
	if l.admissions == nil {
		return
	}
	l.admissions.settle(l.sessionID, projects, standing)
	l.admissions = nil
}

func (l *registrationLifecycle) unstage() {
	if l.admissions == nil {
		return
	}
	l.admissions.unstage(l.sessionID)
	l.admissions = nil
}

func (l *registrationLifecycle) standingOf(stood []string) map[string][]string {
	var standing map[string][]string
	for _, role := range stood {
		projects := slices.DeleteFunc(slices.Clone(legionclaim.RoleProjects(role)), func(project string) bool { return !slices.Contains(l.found, project) })
		if len(projects) == 0 {
			continue
		}
		if standing == nil {
			standing = map[string][]string{}
		}
		standing[role] = projects
	}
	return standing
}

func (l *registrationLifecycle) admitToken(stood []string) {
	l.settleAdmission(l.token, l.standingOf(stood))
}

func (l *registrationLifecycle) admitFoundWithToken() {
	projects := slices.Clone(l.foundProjects)
	for _, project := range l.token {
		if !slices.Contains(projects, project) {
			projects = append(projects, project)
		}
	}
	l.settleAdmission(projects, l.foundStanding)
}

func (l *registrationLifecycle) narrowFound(stood []string) {
	if !l.admitted {
		l.unstage()
		return
	}
	l.settleAdmission(slices.DeleteFunc(slices.Clone(l.found), func(project string) bool { return !slices.Contains(l.token, project) }), l.standingOf(stood))
}

func (l *registrationLifecycle) end() {
	if l.stored != nil {
		l.stored()
	}
	switch l.step {
	case registrationDecided:
	case registrationRowWon:
		l.admitFoundWithToken()
		return
	default:
		l.unstage()
		return
	}
	releaseCtx, cancel := clock.WithShownTimeout(l.d.clk(), context.WithoutCancel(l.r.Context()), knownRecordWriteBound())
	defer cancel()
	_, stood, err := l.hold.releaseSnapshot(releaseCtx, l.d.registry, l.snapshot, l.order)
	if err != nil {
		l.logger.Warn("listener could not release a role claim of a project the session's token does not list from a registration that failed after its decision read; the admission stays as found",
			slog.String("session_id", l.sessionID), slog.String("error", err.Error()))
		l.unstage()
		return
	}
	l.narrowFound(stood)
	if !l.shared() {
		return
	}
	if err := l.d.sessions.NarrowAccessWithin(releaseCtx, l.sessionID, l.replaced, registeringProjects(l.r), l.standingOf(stood)); err != nil && !errors.Is(err, session.ErrCredentialReplaced) {
		l.logger.Warn("listener could not narrow the session's entry to the token of a registration that failed after its decision read; the entry keeps the credential it held",
			slog.String("session_id", l.sessionID), slog.String("error", err.Error()))
	}
}

func (l *registrationLifecycle) plan(ctx context.Context, planned []string, first bool) (store.InterestPlan, error) {
	var plan store.InterestPlan
	var err error
	switch {
	case first && l.numbered():
		plan, err = l.d.registry.PlanDecided(ctx, l.sessionID, planned, l.decision)
	case l.numbered():
		decision, snapshot, replaced, readErr := l.read(ctx)
		if readErr != nil {
			return plan, readErr
		}
		l.decided(decision, snapshot, replaced)
		plan, err = l.d.registry.PlanDecided(ctx, l.sessionID, planned, decision)
	case first:
		plan, err = l.d.registry.PlanOrderedInterest(ctx, l.sessionID, planned, l.order)
	default:
		plan, err = l.d.registry.PlanInterestAfterConflict(ctx, l.sessionID, planned)
	}
	if err != nil {
		return plan, err
	}
	return plan, store.SupersededOrder(l.sessionID, plan.Order, l.order)
}

func (l *registrationLifecycle) settleUnansweredFilter(ctx context.Context, added []string) {
	if l.numbered() {
		_ = l.d.consumers.settleWidenedFilter(ctx, l.d.registry, l.d.sessions, l.sessionID, added)
		return
	}
	_ = l.d.consumers.storedFilterWrite(ctx, l.d.registry, l.d.sessions, l.sessionID, filterAfterUnansweredRegistration)
}

func (l *registrationLifecycle) consumerAnswered(notice *registrationGap, gap bool) {
	if gap && !l.numbered() {
		notice.found()
	}
}

func (l *registrationLifecycle) rowStored(notice *registrationGap, gap bool) {
	if !l.numbered() {
		return
	}
	if l.step == registrationDecided {
		l.step = registrationRowWon
	}
	if gap {
		notice.found()
	}
}

func (l *registrationLifecycle) entry(entry session.SessionEntry, admissionToken string) session.SessionEntry {
	entry.AdmissionToken = admissionToken
	entry.InterestOrder = l.order
	if l.shared() && !l.snapshot.Empty() && l.step != registrationWon {
		entry.Kept = l.replaced.KeptBeside(entry.TokenProjects(), entry.AdmissionToken)
	}
	written := session.CredentialOf(entry)
	l.written, l.keptWritten = &written, entry.Kept != nil
	return entry
}

func (l *registrationLifecycle) confirmsInPass(ctx context.Context, budgetEnds time.Time, outcome sessionDeliveryOutcome, unlock *func(), rowRevision uint64) bool {
	if l.numbered() || !outcome.relayed() || outcome.creating {
		return false
	}
	confirmCtx, cancel := withoutCancel(ctx, l.d.clk(), budgetEnds)
	defer cancel()
	repair := l.d.consumers.confirmRegistered(confirmCtx, l.d, l.sessionID, outcome.ackFloor, unlock)
	return repair.err == nil && repair.confirmed && repair.revision == rowRevision
}

func (l *registrationLifecycle) wins() bool {
	if !l.numbered() || l.step == registrationWon {
		return true
	}
	l.step = registrationWinning
	cleared, err := l.d.known.ClearOwedPrincipal(l.ctx, l.sessionID, l.known, l.knownWrites)
	if err != nil && !errors.Is(err, session.ErrKnownSessionsUnavailable) {
		l.admitFoundWithToken()
		l.logger.Warn("listener could not clear the principal of the session's known-session record, which names another, after the registration's write won; the registration is answered 503",
			slog.String("session_id", l.sessionID), slog.String("error", err.Error()))
		l.w.Header().Set("Retry-After", "1")
		l.d.registrationRefusals.writeJSON(l.w, l.r, refusedKnownRecordUnreadable, http.StatusServiceUnavailable,
			listenerwire.APIError{Code: listenerwire.CodeKnownRecordUnreadable, Error: err.Error()})
		return false
	}
	l.known = cleared
	freed, stood, err := l.hold.releaseSnapshot(l.ctx, l.d.registry, l.snapshot, l.order)
	l.released = freed
	if err != nil {
		l.admitFoundWithToken()
		l.logger.Warn("listener could not release a role claim of a project the session's token does not list after the registration's write won; the registration is answered 503",
			slog.String("session_id", l.sessionID), slog.String("error", err.Error()))
		writeEdgeReleaseAfterWinRefusal(l.ctx, l.w, l.r, l.d.registrationRefusals, err)
		return false
	}
	l.admitToken(stood)
	if standing := l.standingOf(stood); l.shared() && l.written != nil && (l.keptWritten || len(standing) > 0) {
		err := l.d.sessions.NarrowKeptWithin(l.ctx, l.sessionID, *l.written, standing)
		if err != nil && !errors.Is(err, session.ErrCredentialReplaced) {
			l.logger.Error("listener session registry put failed", slog.String("session_id", l.sessionID), slog.String("error", err.Error()))
			l.d.registrationRefusals.writeStoreError(l.ctx, l.w, l.r, refusedRegistryUnavailable, fmt.Errorf("session registry unavailable: %w", err), http.StatusServiceUnavailable)
			return false
		}
	}
	l.step = registrationWon
	return true
}

func (l *registrationLifecycle) renewalWarnings(renewal store.RoleRenewal) []string {
	if !l.numbered() {
		return nil
	}
	lost := slices.Clone(renewal.Failed)
	for _, dropped := range renewal.Dropped {
		lost = append(lost, dropped.Role)
	}
	warnings := make([]string, 0, len(lost))
	for _, role := range lost {
		warnings = append(warnings, fmt.Sprintf("role %s may be lost: this registration's interest order did not land on the role's claim, so the release of an older registration of the session can still free it; register again", role))
	}
	return warnings
}

func (l *registrationLifecycle) recorded(registered *registeredSession) {
	if !l.numbered() || l.d.consumers == nil {
		return
	}
	consumers := l.d.consumers
	if !registered.delivery.relayed() || registered.delivery.creating {
		if registered.delivery.wider {
			settleCtx, cancel := withoutCancel(l.ctx, l.d.clk(), l.budgetEnds)
			defer cancel()
			_ = consumers.storedFilterWrite(withLeaderRowReads(settleCtx), l.d.registry, l.d.sessions, l.sessionID, filterAfterNumberedRegistration)
		}
		registered.repairSettled = false
		return
	}
	lockCtx, cancelLock := clock.WithShownTimeout(consumers.clk(), l.ctx, consumers.registrationCallBudgetOr())
	unlock, err := consumers.locks.lockWithin(lockCtx, l.sessionID)
	cancelLock()
	if err != nil {
		consumers.filterUnconfirmed(l.sessionID)
		registered.repairSettled = false
		return
	}
	confirmCtx, cancel := withoutCancel(bus.WithLockHeld(l.ctx), l.d.clk(), l.budgetEnds)
	defer cancel()
	repair := consumers.confirmRegistered(withLeaderRowReads(confirmCtx), l.d, l.sessionID, registered.delivery.ackFloor, &unlock)
	unlock()
	registered.repairSettled = repair.err == nil && repair.confirmed && repair.revision == registered.rowRevision
}

func (l *registrationLifecycle) releaseBeforeDrop(ctx context.Context) (context.Context, error) {
	if l.numbered() {
		return withLeaderRowReads(ctx), nil
	}
	_, err := l.hold.releaseRefusedRoles(ctx, l.d.registry)
	return ctx, err
}

func (l *registrationLifecycle) removeRefused(ctx context.Context, refused []string) (store.InterestRemoval, error) {
	sent := sentSeries(l.d.checkCounters.RecordWrites, "term", "registration_refused")
	if !l.numbered() {
		return l.d.registry.Remove(ctx, l.sessionID, refused, store.RoleReleaseAuthority{}, sent)
	}
	return store.InterestRemoval{Removed: refused}, l.d.registry.RemoveTopicsOrdered(ctx, l.sessionID, refused, l.order, sent)
}

func (l *registrationLifecycle) releaseAfterDrop(ctx context.Context) error {
	if !l.numbered() {
		return nil
	}
	_, _, err := l.hold.releaseSnapshot(ctx, l.d.registry, l.snapshot, l.order)
	return err
}
