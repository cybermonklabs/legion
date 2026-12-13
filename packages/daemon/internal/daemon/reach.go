package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fleetalert"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/timewords"
)

const (
	refusedAfter = time.Hour
	notBackAfter = 20 * time.Minute
	silentListFor = fleetalert.ListSilentFor
)

var (
	errRelaunchedRecently = errors.New("the claim was relaunched less than " + timewords.Words(fleetalert.RelaunchAgainAfter) + " ago")
	errPodUnreachable = errors.New("every claim of the claim's pod is out of reach")
	relaunchedByDaemon = "Envoy could not reach its session for " + timewords.Words(supervise.UnreachableAfter) + ", so the daemon relaunched it on the same session"
)

type reachKeeperOptions struct {
	log *slog.Logger
	project string
	boot time.Time
	daemonController bool
	heartbeatContract int
	now func() time.Time
	list func(context.Context) ([]notify.ListedSession, error)
	put func(context.Context, claim.Token, supervise.Reach) (bool, error)
	operatorHolds func(claim.Token) bool
	paused func() bool
	alerts *fleetalert.Writer
	relaunch func(context.Context, supervise.Claim, time.Time) (supervise.Claim, error)
	step func(context.Context, claim.Token) (supervise.StepRecord, error)
	// The machine's coherent row supersedes the snapshot taken before the listener read.
	view func(context.Context, claim.Token) (supervise.RelaunchView, error)
	reconcile func(context.Context, claim.Token) error
}

type reachKeeper struct {
	reachKeeperOptions
	wg sync.WaitGroup
	mu sync.Mutex
	records map[claim.Token]supervise.Reach
	dirty map[claim.Token]bool
	seen map[string]time.Time
	sessions map[string]notify.ListedSession
	failingSince, failedAt time.Time
	noLiveSince, noLiveAt time.Time
	relaunching map[claim.Token]bool
}

func newReachKeeper(o reachKeeperOptions) (*reachKeeper, error) {
	if o.heartbeatContract <= 0 { return nil, errors.New("reach keeper heartbeatContract must be positive") }
	return &reachKeeper{reachKeeperOptions:o, records:map[claim.Token]supervise.Reach{}, dirty:map[claim.Token]bool{}, seen:map[string]time.Time{}, relaunching:map[claim.Token]bool{}}, nil
}

func (k *reachKeeper) wait() { k.wg.Wait(); if k.alerts != nil { k.alerts.Wait() } }

func (k *reachKeeper) registrationRead(session string, lastSeen time.Time) {
	if session == "" || lastSeen.IsZero() { return }
	k.mu.Lock(); defer k.mu.Unlock()
	if lastSeen.After(k.seen[session]) { k.seen[session] = lastSeen }
}

func (k *reachKeeper) stepOf(ctx context.Context, c supervise.Claim) (supervise.StepRecord, error) {
	if k.step != nil { return k.step(ctx, c.Token) }
	return c.Step, nil
}
func (k *reachKeeper) reachWatched(c supervise.Claim) bool {
	if c.Role == claim.RoleController { return k.daemonController }
	return claim.IsRole(c.Role)
}
func (k *reachKeeper) recordOf(c supervise.Claim) supervise.Reach {
	if rec, ok := k.records[c.Token]; ok { return rec }
	k.records[c.Token] = c.Reach
	return c.Reach
}
func relaunchTakenIn(c supervise.Claim, rec supervise.Reach) supervise.Reach {
	if !c.LastRelaunch.After(rec.RelaunchedAt) { return rec }
	rec.RelaunchedAt = c.LastRelaunch
	if rec.Unreachable() && !c.LastRelaunch.Before(rec.Since) {
		rec.Relaunched = true
		rec.RefusedAt, rec.SuspensionHeldAt = time.Time{}, time.Time{}
	}
	return rec
}
func relaunchGeneration(c supervise.Claim) uint64 {
	if c.LastRelaunchGeneration != 0 { return c.LastRelaunchGeneration }
	return c.Generation
}
func (k *reachKeeper) store(ctx context.Context, token claim.Token, next supervise.Reach) error {
	if k.records[token] == next && !k.dirty[token] { return nil }
	k.records[token] = next
	if k.put == nil { return nil }
	known, err := k.put(ctx, token, next)
	if err != nil { k.dirty[token] = true; return fmt.Errorf("write the reach record of %s: %w", token, err) }
	if !known { k.log.Info("reach: the store holds no claim to write a reach record onto", "claim", token) }
	delete(k.dirty, token)
	return nil
}
func (k *reachKeeper) storeEach(ctx context.Context, token claim.Token, next supervise.Reach) {
	if err := k.store(ctx, token, next); err != nil && ctx.Err() == nil { k.log.Error("reach: the store would not write a claim's reach record; writing it again at the next sweep", "claim", token, "error", err) }
}

func (k *reachKeeper) sweep(ctx context.Context, snapshot []supervise.Claim) {
	var sessions []notify.ListedSession
	var listErr error
	if k.list != nil { sessions, listErr = k.list(ctx) }
	now := k.now()
	claims := make([]supervise.Claim, 0, len(snapshot))
	blocked := make(map[claim.Token]bool)
	for _, c := range snapshot {
		if k.view != nil && (k.reachWatched(c) || c.RelaunchAttempt != nil) {
			view, err := k.view(ctx, c.Token)
			if err != nil {
				blocked[c.Token] = true
				if ctx.Err() == nil { k.log.Warn("reach: the coherent claim view could not be read; no new relaunch is requested", "claim", c.Token, "error", err) }
			} else {
				// A refusal that settled while this list was in flight ends this request, not the
				// allowance. A later sweep may ask for a genuinely new attempt.
				if old := c.RelaunchAttempt; old != nil && old.OwnsClaim() && (view.Attempt == nil || view.Attempt.ID != old.ID || !view.Attempt.OwnsClaim()) { blocked[c.Token] = true }
				c = view.Claim
				c.LastRelaunch, c.LastRelaunchGeneration, c.RelaunchAttempt = view.LastRelaunch, view.LastRelaunchGeneration, view.Attempt
			}
		}
		claims = append(claims, c)
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.forgetGone(claims)
	defer k.closeEndedClaimLines(claims)
	// Reconciliation owns a dispatched stop even when no reading can authorize a new one.
	for _, c := range claims {
		if a := c.RelaunchAttempt; a != nil && a.OwnsClaim() && !blocked[c.Token] && !k.relaunching[c.Token] && k.reconcile != nil {
			k.startReconcile(ctx, c, k.recordOf(c).Since, now)
		}
	}
	if k.list == nil {
		k.alerts.Close(fleetalert.NoLiveSession, "")
		k.alerts.Close(fleetalert.SessionListUnreadable, "")
		return
	}
	if listErr != nil {
		if k.failingSince.IsZero() { k.failingSince = now }
		k.failedAt = now
		if now.Sub(k.failingSince) >= silentListFor { k.alerts.Open(fleetalert.SessionListUnreadable, "", "since", k.failingSince, "error", listErr.Error()) }
		if ctx.Err() == nil { k.log.Warn("reach: Envoy's session list could not be read; no claim's mark changes", "error", listErr) }
		return
	}
	k.failingSince = time.Time{}
	k.alerts.Close(fleetalert.SessionListUnreadable, "")
	recorded := make(map[string]bool, len(claims))
	for _, c := range claims { if c.Session != "" && k.reachWatched(c) { recorded[c.Session] = true } }
	maps.DeleteFunc(k.seen, func(session string, _ time.Time) bool { return !recorded[session] })
	k.sessions = make(map[string]notify.ListedSession, len(recorded))
	live := false
	for _, s := range sessions {
		live = live || s.Live()
		if !recorded[s.Session] { continue }
		if s.LastSeen.After(k.seen[s.Session]) { k.seen[s.Session] = s.LastSeen }
		k.sessions[s.Session] = s
	}
	if live {
		k.noLiveSince = time.Time{}
		k.alerts.Close(fleetalert.NoLiveSession, "")
	} else {
		if k.noLiveSince.IsZero() { k.noLiveSince = now }
		k.noLiveAt = now
		if now.Sub(k.noLiveSince) >= silentListFor { k.alerts.Open(fleetalert.NoLiveSession, "", "since", k.noLiveSince) }
	}
	type reading struct { rec supervise.Reach; verdict reachVerdict }
	readings := make(map[claim.Token]reading, len(claims))
	for _, c := range claims {
		if !k.reachWatched(c) { continue }
		rec := k.recordOf(c)
		if k.relaunching[c.Token] {
			if k.registeredAgain(c, rec, now) { readings[c.Token] = reading{rec, reachRegistered} } else { readings[c.Token] = reading{rec, reachNotDue} }
			continue
		}
		var verdict reachVerdict
		rec, verdict = k.reading(c, now)
		readings[c.Token] = reading{rec, verdict}
	}
	pods := podsOf(claims)
	reaches := func(c supervise.Claim) bool { return readings[c.Token].verdict != reachMarked && k.sessions[c.Session].Live() }
	for _, c := range claims {
		if !k.reachWatched(c) { continue }
		r := readings[c.Token]
		if r.verdict == reachOver || r.verdict == reachRegistered {
			if !k.episodeGoesOn(c, r.rec, r.verdict) { k.closeClaimLines(c); r.rec = k.episodeOver(c, r.rec, r.verdict); k.storeEach(ctx, c.Token, r.rec); continue }
		}
		if !blocked[c.Token] && (r.verdict == reachMarked || k.episodeGoesOn(c, r.rec, r.verdict)) {
			r.rec = k.relaunchMarked(ctx, c, r.rec, pods.siblings(c), reaches, now, live)
		}
		k.storeEach(ctx, c.Token, r.rec)
	}
	for token := range k.dirty { k.storeEach(ctx, token, k.records[token]) }
}

func (k *reachKeeper) closeClaimLines(c supervise.Claim) {
	for _, kind := range linesOf(c) { k.alerts.Close(kind, string(c.Token)) }
}
func (k *reachKeeper) closeEndedClaimLines(claims []supervise.Claim) {
	marked := map[string]bool{}
	for _, c := range claims {
		if k.reachWatched(c) && k.recordOf(c).Unreachable() && !k.operatorHeld(c) && !(c.Role != claim.RoleController && k.paused != nil && k.paused()) { marked[string(c.Token)] = true }
	}
	for _, kind := range []fleetalert.Case{fleetalert.ControllerUnreachable, fleetalert.ControllerRelaunchRefused, fleetalert.ClaimUnreachable, fleetalert.ClaimRelaunchRefused} { k.alerts.CloseEnded(kind, func(token string) bool { return marked[token] }) }
}
func (k *reachKeeper) forgetGone(claims []supervise.Claim) {
	held := make(map[claim.Token]bool, len(claims)); for _, c := range claims { held[c.Token] = true }
	maps.DeleteFunc(k.records, func(token claim.Token, _ supervise.Reach) bool { return !held[token] })
	maps.DeleteFunc(k.dirty, func(token claim.Token, _ bool) bool { return !held[token] })
}

type reachVerdict int
const (
	reachOver reachVerdict = iota
	reachRegistered
	reachNotDue
	reachMarked
)

func (k *reachKeeper) reading(c supervise.Claim, now time.Time) (supervise.Reach, reachVerdict) {
	rec := relaunchTakenIn(c, k.recordOf(c))
	if k.carriesItsEpisode(c, rec) {
		if c.Session == "" { return rec, reachMarked }
		rec.Session, rec.FirstReady = c.Session, time.Time{}
	}
	if c.Session == "" || !holdsEpisode(c.State) { return rec, reachOver }
	if rec.Session != c.Session { rec = supervise.Reach{Session:c.Session, RelaunchedAt:rec.RelaunchedAt} }
	if rec.FirstReady.IsZero() {
		if supervise.SaidReady(c.State) && !c.LastReady.IsZero() { rec.FirstReady = c.LastReady } else if !rec.Unreachable() { return rec, reachNotDue }
	}
	lastSeen := k.seen[c.Session]
	if !lastSeen.IsZero() && now.Sub(lastSeen) <= supervise.UnreachableAfter { return rec, reachRegistered }
	countedFrom := latest(lastSeen, k.boot, rec.FirstReady, k.failedAt, k.noLiveAt)
	if !rec.Unreachable() {
		if now.Sub(countedFrom) <= supervise.UnreachableAfter || !supervise.SaidReady(c.State) { return rec, reachNotDue }
		rec.Since, rec.LastSeen = countedFrom, lastSeen
		k.log.Warn("reach: the claim's session has not registered with Envoy for "+timewords.Words(supervise.UnreachableAfter)+"; it is out of reach, and keeps its state", "claim", c.Token, "state", c.State, "since", countedFrom, "lastSeen", lastSeen, "discoveredAt", now)
	}
	return rec, reachMarked
}
func (k *reachKeeper) episodeOver(c supervise.Claim, rec supervise.Reach, verdict reachVerdict) supervise.Reach {
	ended := rec.EndEpisode()
	if rec.Unreachable() {
		if verdict == reachRegistered { k.log.Info("reach: the claim's session registered with Envoy again; it is reachable", "claim", c.Token, "lastSeen", k.seen[c.Session]) } else { k.log.Info("reach: the claim no longer runs on the session it was judged on; its mark is over", "claim", c.Token, "state", c.State) }
	}
	return ended
}
func (k *reachKeeper) episodeGoesOn(c supervise.Claim, rec supervise.Reach, verdict reachVerdict) bool {
	if c.Role != claim.RoleController || !rec.Relaunched { return false }
	if verdict == reachRegistered { return !k.controllerBack(c, rec) }
	return c.Session != "" && c.Session == rec.Session && c.State == supervise.StateFailed
}
func (k *reachKeeper) operatorHeld(c supervise.Claim) bool { return c.Holder() == supervise.SuspendedByOperator || k.operatorHolds != nil && k.operatorHolds(c.Token) }

func (k *reachKeeper) relaunchMarked(ctx context.Context, c supervise.Claim, rec supervise.Reach, siblings []supervise.Claim, reaches func(supervise.Claim) bool, now time.Time, mayRequest bool) supervise.Reach {
	if k.operatorHeld(c) { k.closeClaimLines(c); return k.suspensionHolds(c, rec, now) }
	if c.Role != claim.RoleController && k.paused != nil && k.paused() { k.closeClaimLines(c); rec.RefusedAt = time.Time{}; return rec }
	rec.SuspensionHeldAt = time.Time{}
	if a := c.RelaunchAttempt; a != nil && a.OwnsClaim() { return rec }
	lines, token := linesOf(c), string(c.Token)
	if rec.Relaunched {
		if now.Sub(rec.RelaunchedAt) >= notBackAfter { k.alerts.Open(lines[0], token, "relaunchedAt", rec.RelaunchedAt, "reason", notBack(c)) }
		return rec
	}
	if !mayRequest { return rec }
	switch err := refusalOf(c, rec, siblings, reaches, now); {
	case errors.Is(err, errRelaunchedRecently):
		k.alerts.Open(lines[0], token, "relaunchedAt", rec.RelaunchedAt, "reason", "it is out of reach a second time within "+timewords.Words(fleetalert.RelaunchAgainAfter)+" of its last relaunch")
	case err != nil:
		k.alerts.Open(lines[1], token, "reason", err.Error())
	case k.relaunching[c.Token] || k.relaunch == nil:
	default:
		if why := supervise.EvaluateRelaunchGuard(c, time.Time{}, now, k.heartbeatContract); why != "" { return k.refused(c, rec, "the relaunch guard refuses it: "+why, now) }
		k.relaunching[c.Token] = true; k.wg.Add(1)
		go k.relaunchClaim(ctx, c, rec.Since, now)
	}
	return rec
}
func linesOf(c supervise.Claim) [2]fleetalert.Case {
	if c.Role == claim.RoleController { return [2]fleetalert.Case{fleetalert.ControllerUnreachable, fleetalert.ControllerRelaunchRefused} }
	return [2]fleetalert.Case{fleetalert.ClaimUnreachable, fleetalert.ClaimRelaunchRefused}
}
func notBack(c supervise.Claim) string {
	if c.Role == claim.RoleController { return "the daemon's relaunch did not bring it back: in the "+timewords.Words(notBackAfter)+" since, it has not said ready with the controller's Envoy role held by its session" }
	return "its relaunch did not bring it back: its session has not registered with Envoy in the "+timewords.Words(notBackAfter)+" since, so the cause is in its pod or its connection, not in its process"
}
func (k *reachKeeper) refused(c supervise.Claim, rec supervise.Reach, why string, at time.Time) supervise.Reach {
	if rec.RefusedAt.IsZero() {
		rec.RefusedAt = at
		k.log.Info("reach: the daemon's relaunch of a claim Envoy cannot reach was refused; it asks again at each sweep", "claim", c.Token, "reason", why)
	}
	if at.Sub(rec.RefusedAt) >= refusedFor(c) { k.alerts.Open(linesOf(c)[1], string(c.Token), "since", rec.RefusedAt, "reason", why) }
	return rec
}
func refusedFor(c supervise.Claim) time.Duration { if c.Role == claim.RoleController { return 0 }; return refusedAfter }
func (k *reachKeeper) suspensionHolds(c supervise.Claim, rec supervise.Reach, at time.Time) supervise.Reach {
	if rec.SuspensionHeldAt.IsZero() { rec.SuspensionHeldAt = at; k.log.Info("reach: an operator's suspension holds the daemon's relaunch of a claim Envoy cannot reach; no line is written for a person's own act", "claim", c.Token) }
	rec.RefusedAt = time.Time{}
	return rec
}
func (k *reachKeeper) startReconcile(ctx context.Context, c supervise.Claim, since, at time.Time) {
	k.relaunching[c.Token] = true; k.wg.Add(1)
	go func() {
		defer k.wg.Done()
		err := k.reconcile(ctx, c.Token)
		if k.view != nil { if view, readErr := k.view(ctx, c.Token); readErr == nil { c = view.Claim; c.LastRelaunch, c.LastRelaunchGeneration, c.RelaunchAttempt = view.LastRelaunch, view.LastRelaunchGeneration, view.Attempt } else if err == nil { err = readErr } }
		k.finishRelaunch(ctx, c, c, since, at, err)
	}()
}
func (k *reachKeeper) relaunchClaim(ctx context.Context, c supervise.Claim, since, at time.Time) {
	defer k.wg.Done()
	updated, err := k.relaunch(ctx, c, at)
	k.finishRelaunch(ctx, c, updated, since, at, err)
}
func (k *reachKeeper) finishRelaunch(ctx context.Context, original, updated supervise.Claim, since, at time.Time, err error) {
	k.mu.Lock(); defer k.mu.Unlock()
	delete(k.relaunching, original.Token)
	rec, present := k.records[original.Token]
	if !present { return }
	if err == nil {
		if updated.LastRelaunch.After(rec.RelaunchedAt) {
			k.log.Warn("reach: the daemon relaunched a claim Envoy could not reach, on its same session", "claim", original.Token, "generation", updated.Generation)
			k.alerts.Close(linesOf(original)[1], string(original.Token))
			k.storeEach(ctx, original.Token, relaunchTakenIn(updated, rec))
		}
		return
	}
	if !rec.Unreachable() || !rec.Since.Equal(since) || ctx.Err() != nil { return }
	var refused *supervise.RefusedError
	switch {
	case errors.Is(err, supervise.ErrOperatorSuspensionHeld), k.operatorHeld(original):
		k.closeClaimLines(original); k.storeEach(ctx, original.Token, k.suspensionHolds(original, rec, at))
	case original.Role != claim.RoleController && k.paused != nil && k.paused():
	case errors.Is(err, supervise.ErrSuspensionWaiting):
	case errors.As(err, &refused) && refused.Err == nil && supervise.IsGone(refused.State):
	case errors.Is(err, runtime.ErrLauncherNotConnected), errors.Is(err, runtime.ErrRelaunchReplacesPod), errors.Is(err, runtime.ErrProcessOutlivedStop):
		k.alerts.Open(linesOf(original)[1], string(original.Token), "reason", err.Error())
	default:
		k.storeEach(ctx, original.Token, k.refused(original, rec, err.Error(), at))
	}
}
func (k *reachKeeper) controllerBack(c supervise.Claim, rec supervise.Reach) bool { return supervise.SaidReady(c.State) && c.LastReady.After(rec.RelaunchedAt) && k.sessions[c.Session].HoldsRole(string(c.Token)) }
func (k *reachKeeper) registeredAgain(c supervise.Claim, rec supervise.Reach, now time.Time) bool {
	last := k.seen[c.Session]
	return c.Role != claim.RoleController && c.Session != "" && c.Session == rec.Session && !last.IsZero() && now.Sub(last) <= supervise.UnreachableAfter
}
func (k *reachKeeper) carriesItsEpisode(c supervise.Claim, rec supervise.Reach) bool {
	return c.Role == claim.RoleController && rec.Relaunched && rec.Unreachable() && c.Session != rec.Session && c.LastRelaunch.Equal(rec.RelaunchedAt) && c.Generation == relaunchGeneration(c) && (holdsEpisode(c.State) || c.State == supervise.StateFailed)
}
func refusalOf(c supervise.Claim, rec supervise.Reach, siblings []supervise.Claim, reaches func(supervise.Claim) bool, now time.Time) error {
	if !rec.RelaunchedAt.IsZero() && now.Sub(rec.RelaunchedAt) < fleetalert.RelaunchAgainAfter { return fmt.Errorf("%w: at %s", errRelaunchedRecently, stamp(rec.RelaunchedAt)) }
	if len(siblings) < 2 { return nil }
	tokens := make([]claim.Token, 0, len(siblings))
	for _, other := range siblings { if other.Token != c.Token && reaches(other) { return nil }; tokens = append(tokens, other.Token) }
	slices.Sort(tokens)
	return fmt.Errorf("%w: pod %s holds %d live claims, and Envoy reaches none of them: %v", errPodUnreachable, c.Locator.Sandbox.PodUID, len(tokens), tokens)
}

type podClaims map[string][]supervise.Claim
func podsOf(claims []supervise.Claim) podClaims {
	pods := podClaims{}
	for _, c := range claims { if c.Locator != nil && c.Locator.Sandbox != nil && runsOnSession(c.State) { pods[c.Locator.Sandbox.PodUID] = append(pods[c.Locator.Sandbox.PodUID], c) } }
	return pods
}
func (p podClaims) siblings(c supervise.Claim) []supervise.Claim { if c.Role == claim.RoleController || c.Locator == nil || c.Locator.Sandbox == nil { return nil }; return p[c.Locator.Sandbox.PodUID] }
func runsOnSession(state supervise.ClaimState) bool {
	switch state { case supervise.StateLaunching, supervise.StateShimConnected, supervise.StateRegistered, supervise.StateReady, supervise.StateWorking, supervise.StateIdle: return true }; return false
}
func holdsEpisode(state supervise.ClaimState) bool { return runsOnSession(state) || state == supervise.StateLaunchUncertain || state == supervise.StateQueued }
func latest(moments ...time.Time) time.Time { var last time.Time; for _, at := range moments { if at.After(last) { last = at } }; return last }
func stamp(at time.Time) string { return at.UTC().Format(time.RFC3339) }
