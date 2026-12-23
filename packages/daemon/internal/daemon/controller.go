package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/controller"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Oh My Pi runs the positional command after startup, when the terminal can accept input.
const ControllerStartCommand = "/legion-controller-start"

// The waits before a failed or retired controller is retried: the first (plan.controllerRetry,
// controllerRetryFirst unless a test replaces it), then doubled at each retry that fails again, up
// to the last. A controller that reaches ready resets them.
const (
	controllerRetryFirst = time.Minute
	controllerRetryMax   = 30 * time.Minute
)

// controllerKeeper retries the daemon's controller because no issue workflow owns its claim.
// It enforces the turn bound and waits for a turn to end before replacing a stale launch profile.
type controllerKeeper struct {
	supervisor *supervisor
	// project is the project token the claim is filed under.
	project string
	// ctx bounds each decision the keeper hands a machine: supervision's lifetime, as a machine's
	// own work is bounded. It carries no hold mark: the keeper is reached from its own loop (keep)
	// and from the ready route (ready), so each call that reaches the pool takes a fresh one.
	ctx context.Context
	log *slog.Logger
	now func() time.Time
	// retryFirst is the first wait before a failed or retired controller is retried.
	retryFirst time.Duration
	// retryAt is when a failed or retired controller is next retried, zero while none is waiting,
	// and backoff the wait that set it.
	retryAt time.Time
	backoff time.Duration
	// release is the daemon's project release mark: while it holds, the keeper does nothing, and
	// the controller a release stopped is resumed by the keeper of the daemon's next boot. Nil
	// holds nothing.
	release *projectRelease
	// heldLogged is the line keep last wrote for a retry the hold refused, and heldReason that
	// refusal, for the episode the refused retry holds the claim in (keep, held): the line is
	// written once per episode and cause, and the reason rides each later retry's Warn. Both are
	// cleared at one point, leaveHeld, at each way out of the episode.
	heldLogged, heldReason string
	// turnBound is `controller_turn_bound_minutes`, 0 for the rule off
	// (config.Config.ControllerTurnBound).
	turnBound time.Duration
	// Use the Sandbox launch record or the tmux claim_launches row, so a ready can only
	// confirm its own generation. Nil confirms nothing.
	confirm func(ctx context.Context, c supervise.Claim) error
	// launchProfile is the role profile a generation of the controller was launched on, as its
	// claim_launches row names it ("" for none, which reads as legacy), where the runtime keeps no
	// record of its own (tmux): the record the keeper compares with rebuilt (compareProfile).
	// nil where the runtime compares the profile itself (the Sandbox runtime's address record).
	launchProfile func(ctx context.Context, token claim.Token, generation uint64) (string, error)
	// sameProfile is the generation whose row named rebuilt at a look (compareProfile), so a
	// generation's row is read until it matches and never again after; 0 for none.
	sameProfile uint64
}

// newControllerKeeper is the keeper of project's controller, with the wait before its first retry
// and the bound of its turn rule (turnBound, 0 for the rule off), so no keeper is built with the
// rule silently off.
func newControllerKeeper(ctx context.Context, sup *supervisor, project string, retryFirst, turnBound time.Duration, log *slog.Logger) *controllerKeeper {
	return &controllerKeeper{supervisor: sup, project: project, ctx: ctx, log: log, now: time.Now, retryFirst: retryFirst,
		turnBound: turnBound}
}

// recordLaunchesIn chooses the record of each of the controller's launches that the keeper
// confirms at its ready and compares with the current role catalog: the Sandbox runtime's address
// record on the controller's Sandbox, which the runtime compares itself (rt is a
// runtime.LaunchConfirmer), or, under a runtime that keeps no record of its own (tmux), the
// generation's claim_launches row in st, which the keeper compares (compareProfile).
func (k *controllerKeeper) recordLaunchesIn(rt runtime.Runtime, st *store.Store) {
	if confirmer, ok := rt.(runtime.LaunchConfirmer); ok {
		k.confirm = func(ctx context.Context, c supervise.Claim) error {
			if c.Locator == nil {
				return nil
			}
			return confirmer.ConfirmLaunch(ctx, *c.Locator)
		}
		return
	}
	if st == nil {
		return
	}
	k.confirm = func(ctx context.Context, c supervise.Claim) error {
		_, err := st.ConfirmLaunch(ctx, c.Token, c.Generation)
		return err
	}
	k.launchProfile = st.LaunchProfile
}

func (k *controllerKeeper) token() claim.Token { return claim.ControllerToken(k.project) }

// run keeps the controller at once and then every interval until ctx is done.
func (k *controllerKeeper) run(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		if err := k.keep(); err != nil && ctx.Err() == nil {
			k.log.Error("controller: keep the daemon's controller running", "claim", k.token(), "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// keep is one look at the controller's claim, and the one request its state calls for.
func (k *controllerKeeper) keep() error {
	if k.release.held() {
		return nil
	}
	// Each look is a fresh call on k.ctx, beside the ready route, so it takes a hold mark of its
	// own, which its create and its request share as they run one after another.
	ctx := pg.Worker(k.ctx, pg.ClassSupervise)
	token := k.token()
	m, release, created, err := k.supervisor.Create(ctx, supervise.Claim{
		Token: token, Project: k.project, Role: claim.RoleController, State: supervise.StateQueued,
	}, "")
	if err != nil {
		return fmt.Errorf("create the controller's claim: %w", err)
	}
	defer release()
	if created {
		k.log.Info("controller: the daemon launches this project's controller", "claim", token)
	}
	var request supervise.Event
	state := m.Claim().State
	if state != supervise.StateFailed && state != supervise.StateRetired {
		// The claim left the state a refused retry holds it in, whatever it moved to.
		k.leaveHeld()
	}
	switch state {
	case supervise.StateQueued:
		// No request of this keeper marks itself exempt from the wake pacing, this spawn
		// included: the machine exempts the controller's claim by identity, which covers the
		// launches no request raises as well (supervise's reserveWake, claim.IsController). The
		// controller is the one session the operator's own read of a running wave relies on, so
		// it comes up ahead of the queue it is reading: holding it behind a wave of workers
		// would leave nobody able to say what that wave is doing.
		request = supervise.RequestSpawn{Claim: token}
	case supervise.StateSuspended:
		// The daemon keeps its controller running by rule, which holds an operator's suspension:
		// only the operator's resume runs a controller the operator suspended.
		request = supervise.RequestRuleResume{Claim: token, Reason: "the daemon keeps its controller running"}
	case supervise.StateFailed, supervise.StateRetired:
		now := k.now()
		if k.retryAt.IsZero() {
			k.backoff = k.retryFirst
			k.retryAt = now.Add(k.backoff)
			k.log.Error("controller: the daemon's controller stopped; retrying it with fresh budgets", "claim", token,
				"state", state, "retryAt", k.retryAt)
			return nil
		}
		if now.Before(k.retryAt) {
			return nil
		}
		k.backoff = min(2*k.backoff, controllerRetryMax)
		k.retryAt = now.Add(k.backoff)
		retrying := []any{"claim", token, "state", state, "nextRetryAt", k.retryAt}
		if k.heldReason != "" {
			retrying = append(retrying, "reason", k.heldReason)
		}
		k.log.Warn("controller: retrying the daemon's controller", retrying...)
		request = supervise.RequestRetry{Claim: token}
	case supervise.StateReady, supervise.StateWorking, supervise.StateIdle:
		k.retryAt, k.backoff = time.Time{}, 0
		return k.mind(ctx, m)
	default:
		// Launching, connected, registered, or a launch the previous daemon left uncertain: the
		// machine and boot's reconciliation own those.
		return nil
	}
	err = m.Handle(ctx, request)
	// A retry resumes the recorded session (R5 of dispatch://INFRA-4508): the run of refused turns
	// no longer starts a new one, and the machine starts one only after the session's launches keep
	// ending (supervise's SessionRun, dispatch://INFRA-2045 R1) or when the session is older than
	// its age (supervise's replaceAgedSession, R3: the keeper's retry is no operator's, so it is not
	// exempt from that rule). The keeper asks for a new session in a retry in one case alone: the
	// resume is refused because one of the recorded session's names is held for another
	// claim, or for none (supervise.IsSessionHeldElsewhere, claim.SessionHeldRefusal). Such a resume
	// would be refused at every retry, and nobody else retries this claim, so the keeper asks the
	// retry again in a new session, as an operator's `legion claims retry --fresh-session` does,
	// and the answer to that is the one judged below: the hold's wait on the role, a lookup the
	// listener refuses, or the retry admitted. The resume's other refusals — a session name the
	// daemon cannot hold, a claim at the cap of held names — are answered as before: no new session
	// is asked for.
	if retry, ok := request.(supervise.RequestRetry); ok && !retry.FreshSession && supervise.IsSessionHeldElsewhere(err) {
		request = supervise.RequestRetry{Claim: token, FreshSession: true}
		err = m.Handle(ctx, request)
	}
	// The keeper's backoff asks again without returning anything its loop would log at Error.
	// A held role or a lookup without an answer logs at Warn. An unreadable 404 or a lookup
	// the listener refuses logs at Error with the status so an operator can see why the retry
	// is held. Each later retry's Warn carries the reason until the episode ends.
	var refusedLookup *notify.RoleLookupRefused
	var unreadableLookup *notify.UnreadableRoleLookup
	switch {
	case errors.As(err, &unreadableLookup):
		k.held(slog.LevelError, "controller: the retry of the daemon's controller waits for a readable Envoy role lookup answer", token, err,
			"status", unreadableLookup.Status)
		return nil
	case err != nil && errors.Is(err, supervise.ErrForgetWaitsForRole):
		k.held(slog.LevelWarn, "controller: the retry of the daemon's controller waits for the Envoy listener to free its role, or to answer who holds it", token, err)
		return nil
	case err != nil && errors.As(err, &refusedLookup):
		k.held(slog.LevelError, "controller: the retry of the daemon's controller is refused: the Envoy listener refuses the lookup of its role's holder", token, err,
			"status", refusedLookup.Status)
		return nil
	}
	k.leaveHeld()
	if err != nil {
		return fmt.Errorf("%T for the controller's claim: %w", request, err)
	}
	return nil
}

// held records a retry the hold refused (keep): its reason, for each later retry's Warn, and one
// line at level, written once per episode and cause.
func (k *controllerKeeper) held(level slog.Level, msg string, token claim.Token, err error, args ...any) {
	k.heldReason = err.Error()
	if k.heldLogged == msg {
		return
	}
	k.heldLogged = msg
	k.log.Log(k.ctx, level, msg, append([]any{"claim", token, "reason", err}, args...)...)
}

// leaveHeld ends a held episode (keep, held): the one reset of what a refused retry recorded,
// called at each way out of it — a request admitted, a refusal of another cause, and the claim in
// any state but failed or retired, running or not — so the next refused retry is written again,
// and no later retry's Warn names a reason that is no longer the claim's.
func (k *controllerKeeper) leaveHeld() { k.heldLogged, k.heldReason = "", "" }

// confirmLaunch confirms the record of c's generation (confirm), c being the claim as the ready
// route read it once its machine took the ready. The route reads the claim after the machine let
// it go, so a relaunch can have moved it on in between: only a claim that reads ready, working or
// idle is the one whose ready was taken at its generation, and a claim launching at a later
// generation confirms nothing, since that generation's own ready is still to come. The record
// itself is written only while it names that generation (runtime.ErrLaunchRecordMovedOn, a
// claim_launches row keyed on the generation), so a ready the machine took of an earlier
// generation never confirms a newer record. A failed write is logged and costs the controller
// nothing: the next launch's ready confirms that launch.
func (k *controllerKeeper) confirmLaunch(c supervise.Claim) {
	if k.confirm == nil {
		return
	}
	switch c.State {
	case supervise.StateReady, supervise.StateWorking, supervise.StateIdle:
	default:
		return
	}
	switch err := k.confirm(pg.Worker(k.ctx, pg.ClassSupervise), c); {
	case err == nil:
	case errors.Is(err, runtime.ErrLaunchRecordMovedOn):
		k.log.Info("controller: the launch record names a later generation; the ready confirms nothing", "claim", c.Token, "generation", c.Generation, "reason", err)
	default:
		k.log.Error("controller: confirm the launch of the daemon's controller", "claim", c.Token, "generation", c.Generation, "error", err)
	}
}

// stopLaunchedController ends the daemon's own controller on a daemon that leaves the controller to
// its operator (`controller: operator`). A claim an earlier boot under `controller: daemon` stored
// would otherwise be re-adopted and relaunched at every death, its pod contending with the
// operator's `legion controller start` for the one controller record, which the register route
// refuses it on this daemon. First it stops the claim, unless it is retired already: the stop
// releases its process (its Sandbox, under the Sandbox runtime) and retires it before anything
// relaunches it. Then it ends the claim's registration (endLaunchedRegistration), for a claim
// retired before this boot too. The stop comes first: a stop that fails refuses the boot with the
// record untouched, so a daemon switched to `controller: daemon` again re-adopts a controller whose
// registration, grants and wakes still work, where a record ended ahead of a pod that kept running
// would leave that pod unable to act until it died. Each step reads the state it repairs at every
// boot, so a boot that fails partway leaves nothing the next one does not finish: a registration
// ending that fails after the stop is retried, since the retired claim still names its session.
// Either failure refuses the boot, naming the claim, rather than leave this daemon supervising a
// controller it does not run. When it returns nil the controller's claim is absent or retired. The
// boot builds no machine for a retired claim, so the claim is read through Supervisor.MachineOf,
// which builds its machine from the row for as long as this decision holds it.
func (s *supervision) stopLaunchedController(ctx context.Context) error {
	token := claim.ControllerToken(s.plan.project)
	reading, endReading := s.plan.claimCall(ctx, readControllerClaimCall)
	m, release, ok, err := s.supervisor.MachineOf(reading, token)
	endReading()
	if err != nil {
		return fmt.Errorf("read %s, the controller an earlier boot under controller: daemon may have launched: %w", token, err)
	}
	if !ok {
		return nil
	}
	defer release()
	if state := m.Claim().State; state != supervise.StateRetired {
		s.log.Warn("controller: stopping the controller an earlier boot under controller: daemon launched; this daemon leaves the controller to its operator",
			"claim", token, "state", state)
		stopping, endStopping := s.plan.claimCall(ctx, stopControllerCall(token))
		err := m.Handle(stopping, supervise.RequestStop{Claim: token, By: supervise.SuspendedByOperator})
		endStopping()
		if err != nil {
			return fmt.Errorf("stop %s, the controller an earlier boot under controller: daemon launched, since this daemon leaves the controller to its operator (controller: operator): %w", token, err)
		}
	}
	return s.endLaunchedRegistration(ctx, m.Claim())
}

// endLaunchedRegistration mints the controller record controller.UnheldCapability while the record
// still names c's session, the stopped controller's registration: the state's controllerLocator
// then names no dead pod's session, no grant mints for it, and no capability a launch registered
// under survives the switch. A record naming any other session, the operator's controller's after a
// `legion controller start`, or none, is left as it is. A record with no registration is left as it
// is even though a claim whose agent never registered has no session either: that record can hold
// the capability `legion controller start` minted for an
// operator's controller that has not registered yet, and matching the two empty sessions would
// replace it, so that controller's registration would then be refused. The guard on the record's
// registration is correct only beside the session comparison, in one condition: alone it would let
// a claim with no session through against a record naming one, which the comparison refuses, and
// alone the comparison would let the two empty sessions through, which the guard refuses. It runs
// at boot, before the API serves, so no registration can come between the read and the mint.
func (s *supervision) endLaunchedRegistration(ctx context.Context, c supervise.Claim) error {
	reading, endReading := s.plan.claimCall(ctx, readControllerRecordCall)
	record, found, err := s.supervisor.store.Controller(reading, s.plan.project)
	endReading()
	if err != nil {
		return fmt.Errorf("read the controller record to end the registration of %s, the controller an earlier boot under controller: daemon launched: %w", c.Token, err)
	}
	if !found || !record.Registered() || record.Session != c.Session {
		return nil
	}
	s.log.Warn("controller: ending the registration of the controller an earlier boot under controller: daemon launched; this daemon leaves the controller to its operator",
		"claim", c.Token, "session", c.Session)
	minting, endMinting := s.plan.claimCall(ctx, mintControllerCall)
	_, err = s.supervisor.store.MintController(minting, s.plan.project, controller.UnheldCapability())
	endMinting()
	if err != nil {
		return fmt.Errorf("end the registration of %s, the controller an earlier boot under controller: daemon launched, since this daemon leaves the controller to its operator (controller: operator): %w", c.Token, err)
	}
	return nil
}

// controllerNotRegistered is the liveness sweep's line while no live controller holds the record:
// the whole line under `controller: operator`, and its leading phrase under `controller: daemon`,
// so one log query on it counts either mode.
const controllerNotRegistered = "controller not registered; run legion controller start"

// controllerProber is the sweep's read of the controller role at the Envoy listener, presenting
// the credential every call of the daemon's to the listener presents (plan.listener): the bearer,
// or the daemon's own broker token through its transport.
func controllerProber(cfg config.Config, p plan, log *slog.Logger) *controller.Prober {
	return controller.NewProber(controller.ProberOptions{
		EnvoyURL: cfg.EnvoyURL, EnvoyToken: p.listener.bearer, Transport: p.listener.transport, Project: p.project, Log: log,
	})
}

// watchController is the daemon's liveness sweep over the project's controller, under either
// runtime and either `controller` mode: every sweep interval it reads the project's controller
// record, and when no session holds it, or the Envoy role registry says the session is gone, it says
// so at most once per worker boot timeout, naming the remedy for its mode: `legion controller
// start` for the operator's controller and the keeper's relaunch for the daemon's
// (launchedControllerLine), with the state of its claim as the store holds it, so a launch in
// flight or a backoff reads apart from a death. It reads only the store and the role registry,
// never the controller's machine, whose lock
// a launch holds for as long as the launch takes, so the keeper's loop and the controller's
// launches never hold it up. The Prober logs why each Gone or Unknown verdict was reached; Unknown
// is never a death verdict, so it says nothing more. Every line the sweep and its Prober write
// names the mode, and both modes write the same lines on the same cadence.
func watchController(ctx context.Context, st *store.Store, cfg config.Config, p plan, log *slog.Logger) {
	launched := cfg.ControllerLaunch == config.ControllerLaunchDaemon
	log = log.With("mode", string(cfg.ControllerLaunch))
	prober := controllerProber(cfg, p, log)
	ticker := time.NewTicker(p.orphanSweep)
	defer ticker.Stop()
	var logged time.Time
	for {
		record, _, err := st.Controller(ctx, p.project)
		liveness := controller.Gone
		switch {
		case err != nil:
			liveness = controller.Unknown
			if ctx.Err() == nil {
				log.Warn("controller: read its record", "error", err)
			}
		case record.Registered():
			liveness = prober.Probe(ctx, record.Session)
		}
		switch liveness {
		case controller.Live:
			logged = time.Time{}
		case controller.Gone:
			if logged.IsZero() || time.Since(logged) >= cfg.WorkerBootTimeout {
				if launched {
					c, err := launchedController(ctx, st, p.project)
					attrs := []any{"project", cfg.Project, "registered", record.Registered(), "claimState", c.State}
					if err != nil {
						attrs = append(attrs, "claimError", err.Error())
					}
					log.Warn(launchedControllerLine, attrs...)
				} else {
					log.Warn(controllerNotRegistered, "project", cfg.Project, "registered", record.Registered())
				}
				logged = time.Now()
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// launchedControllerLine is the liveness sweep's line for the daemon's own controller while no
// live session holds the record (watchController). It names the remedy, the keeper's relaunch of
// the controller, which the sweep's reader waits for.
const launchedControllerLine = controllerNotRegistered + " only under controller: operator; this daemon launches its own controller and relaunches it"

// launchedController is the daemon's own controller's claim as the store holds it, read by its
// token alone (store.ReadClaim), the zero claim before the daemon has created one.
func launchedController(ctx context.Context, st *store.Store, project string) (supervise.Claim, error) {
	c, _, err := st.ReadClaim(ctx, claim.ControllerToken(project))
	if err != nil {
		return supervise.Claim{}, err
	}
	return c, nil
}

// claimReadyHook is the ready route's hook: the daemon's controller's ready goes to its keeper, and
// every other claim's to the workflow's (nil for a daemon with no workflow).
func claimReadyHook(keeper *controllerKeeper, workflow func(supervise.Claim)) func(supervise.Claim) {
	if keeper == nil {
		return workflow
	}
	return func(c supervise.Claim) {
		if c.Role == claim.RoleController {
			keeper.confirmLaunch(c)
			return
		}
		if workflow != nil {
			workflow(c)
		}
	}
}
