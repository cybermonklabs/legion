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
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// ControllerStartMessage starts the rebuilt controller prompt's Workflow.
// `legion controller start` carries it to the operator's Oh My Pi
// as LEGION_CONTROLLER_START_MESSAGE, and pi-legion's ControllerStartCommand claims the controller
// and sends it as the session's first turn, ahead of any Envoy card or Legion notice (LEGION-392:
// that command, which runs after Oh My Pi's startup, sends it once the controller is registered,
// right before the controller role's Envoy claim and the live Envoy subscription a wake could
// arrive on). The daemon delivers it to its own controller (`controller: daemon`) as an RPC prompt
// each time that controller reports ready, after its claims.
const ControllerStartMessage = "Legion controller start: read your open records and the live state, as step 1 of your role's Workflow says. Then end the turn."

// ControllerStartCommand is the positional word `legion controller start` passes to the operator's
// Oh My Pi, which runs command-line words as prompts once its startup is over and its TUI listens.
// pi-legion's extension command of that name claims the controller and sends
// ControllerStartMessage as the session's first turn. A claim from pi-legion's session_start
// handler instead would run inside Oh My Pi's startup, which drains every send made there at its
// end: the start turn would run inside the startup wait, with no TUI and no input, and a card on
// the controller role's lane could start its own turn first.
const ControllerStartCommand = "/legion-controller-start"

// The waits before a failed or retired controller is retried: the first (plan.controllerRetry,
// controllerRetryFirst unless a test replaces it), then doubled at each retry that fails again, up
// to the last. A controller that reaches ready resets them.
const (
	controllerRetryFirst = time.Minute
	controllerRetryMax   = 30 * time.Minute
)

// controllerKeeper keeps the daemon's own controller running (`controller: daemon`). The controller
// is one claim, on the controller role with no issue, which its machine supervises as any claim's:
// a death relaunches the same session, within the launch failure budget, the launch after the
// session's second end in a row with no finished turn between starts a fresh session (supervise's
// SessionRun, dispatch://INFRA-2045 R1), and a daemon-driven relaunch of a session older than
// `controller_session_max_age_hours` starts a fresh one too (supervise's replaceAgedSession, R3).
// What the machine leaves to its caller is the keeper's: the claim is created when the store holds
// none, launched while queued, resumed when suspended, and, when its budget ran out (failed) or its
// agent ended it (retired), retried with fresh budgets after a wait that doubles while it keeps
// failing, whatever failed it. At each ready it sends ControllerStartMessage and confirms the
// record of the generation whose ready it was (confirm).
// At each look of a working controller it ends a turn open longer than turnBound (TurnPastBound,
// R2). At each look of a live controller whose runtime keeps no record of its launch (tmux), it
// compares that generation's recorded catalog with rebuilt (launchProfile), and a legacy
// controller is relaunched in its session once
// its turn is over, as the Sandbox runtime's address record has it relaunched there. It stops no
// live controller for any other reason. The liveness sweep (watchController) says when the
// controller is not registered, from a loop of its own.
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
	// heldLogged is the line keep last wrote for a retry the hold refused, and heldReason that
	// refusal, for the episode the refused retry holds the claim in (keep, held): the line is
	// written once per episode and cause, and the reason rides each later retry's Warn. Both are
	// cleared at one point, leaveHeld, at each way out of the episode.
	heldLogged, heldReason string
	// turnBound is `controller_turn_bound_minutes`, 0 for the rule off
	// (config.Config.ControllerTurnBound).
	turnBound time.Duration
	// confirm records that the daemon accepted the ready of the controller's generation c records
	// (ready): on the Sandbox runtime's address record of that generation (runtime.LaunchConfirmer),
	// or, under a runtime that keeps none (tmux), on that generation's claim_launches row
	// (store.Store.ConfirmLaunch). Either writes only while its record still names that generation,
	// so a ready of an earlier generation never confirms a newer one. nil confirms nothing.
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
	// Each look is a fresh call on k.ctx, beside the ready route, so it takes a hold mark of its
	// own, which its create and its request share as they run one after another.
	ctx := store.ForConcurrentWorker(k.ctx)
	token := k.token()
	m, ok := k.supervisor.Machine(token)
	if !ok {
		created, _, err := k.supervisor.Create(ctx, supervise.Claim{
			Token: token, Project: k.project, Role: claim.RoleController, State: supervise.StateQueued,
		}, "")
		if err != nil {
			return fmt.Errorf("create the controller's claim: %w", err)
		}
		k.log.Info("controller: the daemon launches this project's controller", "claim", token)
		m = created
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
	err := m.Handle(ctx, request)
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
	// A retry in a new session the hold refuses is no fault of the keeper's, and its own backoff
	// asks again, so it returns nothing its loop logs at Error; the keeper says why once per
	// episode, at the level the cause asks for. A role held under the recorded session by another
	// claim's live process waits for an operator's suspend of that claim, which the reason names,
	// with the bound: Warn (supervise.ErrForgetWaitsForRole). A lookup the listener refuses the
	// same way every time is a fault no suspend fixes: Error, with the listener's status
	// (notify.RoleLookupRefused). Each later retry's Warn carries the reason. Any other answer, an
	// admitted request among them, ends the episode.
	var refusedLookup *notify.RoleLookupRefused
	switch {
	case err != nil && errors.Is(err, supervise.ErrForgetWaitsForRole):
		// The wait covers both of forgetWait's causes, a role held under the recorded session and
		// a lookup the listener did not answer; the reason says which (review round 16 of #4220,
		// #63).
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

// ready hands the controller the start message once its agent says it is ready, at every launch, so
// each one runs its controller start step before any wake (ControllerStartMessage).
// A start message still pending from an
// earlier launch — its turn interrupted by the death this launch replaced — is sent on this ready
// instead, so none is queued behind it. The message is the daemon's own and resumes nothing
// (RequestDeliver.ResumesNothing): a claim an operator suspended at or after this ready — between
// the ready and the message, or while it was launching, the suspension held until this ready and
// ended there — refuses it and stays suspended, and the next launch's ready sends it again.
//
// First it confirms the record of the generation whose ready the machine took (confirmLaunch),
// which a deployment reads as the profile its controller came up on.
func (k *controllerKeeper) ready(c supervise.Claim) {
	m, ok := k.supervisor.Machine(c.Token)
	if !ok {
		return
	}
	k.confirmLaunch(c)
	// The ready route calls this on its own goroutine, beside the keeper's loop, so the decision
	// takes a fresh hold mark at the call.
	err := m.Handle(store.ForConcurrentWorker(k.ctx), supervise.RequestDeliver{Claim: c.Token, Task: ControllerStartMessage, ResumesNothing: true})
	var refused *supervise.RefusedError
	switch {
	case err == nil:
	case errors.Is(err, supervise.ErrDeliveryPending):
		k.log.Info("controller: the start message waits behind the controller's pending delivery", "claim", c.Token)
	case errors.As(err, &refused):
		k.log.Info(startMessageRefusedLine, "claim", c.Token, "reason", err)
	default:
		k.log.Error("controller: hand the daemon's controller its start message", "claim", c.Token, "error", err)
	}
}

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
	switch err := k.confirm(store.ForConcurrentWorker(k.ctx), c); {
	case err == nil:
	case errors.Is(err, runtime.ErrLaunchRecordMovedOn):
		k.log.Info("controller: the launch record names a later generation; the ready confirms nothing", "claim", c.Token, "generation", c.Generation, "reason", err)
	default:
		k.log.Error("controller: confirm the launch of the daemon's controller", "claim", c.Token, "generation", c.Generation, "error", err)
	}
}

// startMessageRefusedLine is the keeper's Info line for a start message the machine refused with a
// *RefusedError (ready): a controller that left its ready before the message — suspended, by an
// operator at or after this ready or by anyone else (supervise.RequestDeliver.ResumesNothing), or
// failed, retired or launch-uncertain, each of which ignores a delivery. The next launch's ready
// sends the message again.
const startMessageRefusedLine = "controller: the start message is not sent: the controller left its ready before it"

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
// controller it does not run. When it returns nil the controller's claim is absent or retired.
func (s *supervision) stopLaunchedController(ctx context.Context) error {
	token := claim.ControllerToken(s.plan.project)
	m, ok := s.supervisor.Machine(token)
	if !ok {
		return nil
	}
	if state := m.Claim().State; state != supervise.StateRetired {
		s.log.Warn("controller: stopping the controller an earlier boot under controller: daemon launched; this daemon leaves the controller to its operator",
			"claim", token, "state", state)
		if err := m.Handle(ctx, supervise.RequestStop{Claim: token, By: supervise.SuspendedByOperator}); err != nil {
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
	record, found, err := s.supervisor.store.Controller(ctx, s.plan.project)
	if err != nil {
		return fmt.Errorf("read the controller record to end the registration of %s, the controller an earlier boot under controller: daemon launched: %w", c.Token, err)
	}
	if !found || !record.Registered() || record.Session != c.Session {
		return nil
	}
	s.log.Warn("controller: ending the registration of the controller an earlier boot under controller: daemon launched; this daemon leaves the controller to its operator",
		"claim", c.Token, "session", c.Session)
	if _, err := s.supervisor.store.MintController(ctx, s.plan.project, controller.UnheldCapability()); err != nil {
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

// claimReadyHook is the ready route's hook (api.Options.ClaimReady): the daemon's controller's
// ready goes to its keeper, which hands the controller its start message (controllerKeeper.ready);
// every other ready goes nowhere, and a daemon with no keeper (`controller: operator`) has no hook.
// It releases no outbox row. The rows that wait for a ready, the controller's notices among them,
// are released by the claims' change hook (workflow's claimChanged, outbox.releaseChanged) when
// the claim's count of readies (supervise.ClaimView.Readies, as supervise's countReady counts
// them) moves in a state that says it is ready (supervise.SaidReady). That is at the end of the
// decision that counts the ready, which is not always the ready's own; a second release here would
// make the same rows due a second time.
//
// So the controller notices waiting for the controller can be made due before its keeper hands it
// the start message, and nothing in this order holds them behind it. What holds each notice is
// its read of the role's holder before it publishes (the outbox's controllerHolds): it is
// published only once the controller's registered session holds the controller's role live at the
// Envoy listener, and a launched session takes its role's name at its first turn, or at the
// pane's first-turn bound (roleNameBound), not at its ready.
func claimReadyHook(keeper *controllerKeeper) func(supervise.Claim) {
	if keeper == nil {
		return nil
	}
	return func(c supervise.Claim) {
		if c.Role == claim.RoleController {
			keeper.ready(c)
		}
	}
}
