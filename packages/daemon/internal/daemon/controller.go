package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/controller"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const ControllerStartMessage = "Legion controller start: read your open records and the live state, as step 1 of your role's Workflow says. Then end the turn."

const ControllerStartCommand = "/legion-controller-start"

const (
	controllerRetryFirst = time.Minute
	controllerRetryMax   = 30 * time.Minute
)

type controllerKeeper struct {
	supervisor             *supervisor
	project                string
	ctx                    context.Context
	log                    *slog.Logger
	now                    func() time.Time
	retryFirst             time.Duration
	retryAt                time.Time
	backoff                time.Duration
	release                *projectRelease
	heldLogged, heldReason string
	confirm                func(ctx context.Context, c supervise.Claim) error
	launchProfile          func(ctx context.Context, token claim.Token, generation uint64) (string, error)
	sameProfile            uint64
	ticks                  <-chan time.Time
	reads                  *appauth.LaunchReads
	queued                 bool
	byCommand              *controllerByCommand
	// sendStart sends the start message to the session of a controller whose launcher runs its program: the
	// supervisor delivers nothing to such a program (supervise.ErrTaskByCommand), so it goes over Envoy.
	sendStart func(ctx context.Context, c supervise.Claim) error
}

func newControllerKeeper(ctx context.Context, sup *supervisor, project string, retryFirst time.Duration, log *slog.Logger) *controllerKeeper {
	return &controllerKeeper{supervisor: sup, project: project, ctx: ctx, log: log, now: time.Now, retryFirst: retryFirst}
}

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

func (k *controllerKeeper) run(ctx context.Context, every time.Duration) {
	ticks := k.ticks
	if ticks == nil {
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		ticks = ticker.C
	}
	for {
		if err := k.keep(); err != nil && ctx.Err() == nil {
			k.log.Error("controller: keep the daemon's controller running", "claim", k.token(), "error", err)
		}
		var opened <-chan struct{}
		var again <-chan time.Time
		if k.byCommand != nil {
			opened = k.byCommand.opened
			if k.byCommand.again > 0 {
				again = time.After(k.byCommand.again)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticks:
		case <-opened:
		case <-again:
		}
	}
}

func (k *controllerKeeper) keep() error {
	if k.byCommand != nil {
		k.byCommand.again = 0
	}
	if k.release.held() {
		return nil
	}
	ctx := pg.Worker(k.ctx, pg.ClassSupervise)
	token := k.token()
	m, release, created, err := k.supervisor.Create(ctx, supervise.Claim{
		Token: token, Project: k.project, Role: claim.RoleController, State: supervise.StateQueued,
	})
	if err != nil {
		return fmt.Errorf("create the controller's claim: %w", err)
	}
	defer release()
	if created {
		k.log.Info("controller: the daemon launches this project's controller", "claim", token)
	}
	if k.byCommand != nil {
		k.byCommand.look(m.Claim())
	}
	var request supervise.Event
	state := m.Claim().State
	wasQueued := k.queued
	k.queued = state == supervise.StateQueued
	if !supervise.IsGone(state) {
		k.leaveHeld()
	}
	switch state {
	case supervise.StateQueued:
		if created || !wasQueued {
			k.reads.Spawn()
		}
		request = supervise.RequestSpawn{Claim: token}
	case supervise.StateFailed, supervise.StateExhausted:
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
		} else if parked := k.reads.Parked(); parked != "" {
			retrying = append(retrying, "reason", parked)
		}
		k.log.Warn("controller: retrying the daemon's controller", retrying...)
		k.reads.Relaunch()
		request = supervise.RequestRetry{Claim: token}
	case supervise.StateReady, supervise.StateWorking, supervise.StateIdle:
		k.retryAt, k.backoff = time.Time{}, 0
		k.reads.Running()
		return errors.Join(k.openByCommand(ctx, m), k.compareProfile(ctx, m))
	default:
		return nil
	}
	err = m.Handle(ctx, request)
	if supervise.IsSessionHeldElsewhere(err) {
		request = supervise.RequestRetry{Claim: token, FreshSession: true}
		if state == supervise.StateQueued {
			request = supervise.RequestFreshSession{Claim: token, By: supervise.AskedByDaemon}
		}
		err = m.Handle(ctx, request)
	}
	var refusedLookup *notify.RoleLookupRefused
	var unreadableLookup *notify.UnreadableRoleLookup
	switch {
	case errors.As(err, &unreadableLookup):
		k.held(slog.LevelError, "controller: the retry of the daemon's controller waits for a readable Envoy role lookup answer", token, err,
			"status", unreadableLookup.Status)
		return nil
	case err != nil && errors.Is(err, supervise.ErrForgetWaitsForRole):
		k.held(slog.LevelWarn, "controller: the retry of the daemon's controller waits until its role is free, or until an answer says who holds it", token, err)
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

func (k *controllerKeeper) held(level slog.Level, msg string, token claim.Token, err error, args ...any) {
	k.heldReason = err.Error()
	if k.heldLogged == msg {
		return
	}
	k.heldLogged = msg
	k.log.Log(k.ctx, level, msg, append([]any{"claim", token, "reason", err}, args...)...)
}

func (k *controllerKeeper) leaveHeld() { k.heldLogged, k.heldReason = "", "" }

func (k *controllerKeeper) ready(c supervise.Claim) {
	m, ok := k.supervisor.Machine(c.Token)
	if !ok || m.TakesTasksByCommand() {
		return
	}
	k.confirmLaunch(c)
	if m.TakesTasksByCommand() {
		k.startOverEnvoy(m, c)
		return
	}
	err := m.Handle(pg.Worker(k.ctx, pg.ClassSupervise), supervise.RequestDeliver{Claim: c.Token, ClaimGeneration: c.Generation,
		Task: ControllerStartMessage})
	var refused *supervise.RefusedError
	switch {
	case err == nil:
	case errors.Is(err, claim.StaleGeneration):
		k.log.Info("controller: the claim began another generation before its start message, which went nowhere", "claim", c.Token, "generation", c.Generation)
	case errors.Is(err, supervise.ErrDeliveryPending):
		k.log.Info("controller: the start message waits behind the controller's pending delivery", "claim", c.Token)
	case errors.As(err, &refused):
		k.log.Info(startMessageRefusedLine, "claim", c.Token, "reason", err)
	default:
		k.log.Error("controller: hand the daemon's controller its start message", "claim", c.Token, "error", err)
	}
}

// controllerStartRetry is the first wait before a start message that Envoy did not take is tried again; each later
// wait doubles (backoff.Wait).
const controllerStartRetry = 5 * time.Second

// startOverEnvoy gives a controller whose launcher runs its program the start message in its session over Envoy, as
// the daemon gives an issue agent's start its words (outbox.agentMessage). It tries again until Envoy takes it, or
// until the claim leaves the ready of that generation. Each try names the same idempotency key (sendStart).
func (k *controllerKeeper) startOverEnvoy(m *supervise.Machine, c supervise.Claim) {
	if k.sendStart == nil {
		k.log.Error("controller: the daemon has no Envoy sender for the start message of the controller's program", "claim", c.Token)
		return
	}
	go func() {
		for failures := 0; ; failures++ {
			if failures > 0 && backoff.Sleep(k.ctx, backoff.Wait(controllerStartRetry, failures)) != nil {
				return
			}
			held := m.Claim()
			if held.Generation != c.Generation || !supervise.SaidReady(held.State) || held.Session == "" {
				k.log.Info("controller: the claim left the ready of its start message, or names no session, so the message went nowhere",
					"claim", c.Token, "generation", c.Generation)
				return
			}
			err := k.sendStart(pg.Worker(k.ctx, pg.ClassSupervise), held)
			if err == nil {
				return
			}
			k.log.Warn("controller: Envoy did not take the start message of the controller's program; trying again", "claim", c.Token, "error", err)
		}
	}()
}

// controllerStartSender sends the start message to the controller's session with the workflow's Envoy sender, as
// the daemon's session, under one idempotency key for each generation of the controller.
func controllerStartSender(w *workflowRuntime, dispatchProject string) func(context.Context, supervise.Claim) error {
	return func(ctx context.Context, c supervise.Claim) error {
		if w.outbox == nil || w.outbox.reportSender == nil {
			return errors.New("the workflow has no Envoy sender")
		}
		return w.outbox.reportSender(ctx, notify.Message{Target: c.Session, SourceSession: dispatch.DaemonSession(dispatchProject),
			Text: ControllerStartMessage, IdempotencyKey: fmt.Sprintf("controller-start:%s:%d", c.Token, c.Generation), LiveOnly: true})
	}
}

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

const startMessageRefusedLine = "controller: the start message is not sent: the controller left its ready before it"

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
	if c := m.Claim(); !c.RunsNothing() {
		state := c.State
		s.log.Warn("controller: stopping the controller an earlier boot under controller: daemon launched; this daemon leaves the controller to its operator",
			"claim", token, "state", state)
		stopping, endStopping := s.plan.claimCall(ctx, stopControllerCall(token))
		err := m.Handle(stopping, supervise.RequestStop{Claim: token, By: supervise.AskedByDaemon})
		endStopping()
		if err != nil {
			return fmt.Errorf("stop %s, the controller an earlier boot under controller: daemon launched, since this daemon leaves the controller to its operator (controller: operator): %w", token, err)
		}
	}
	return s.endLaunchedRegistration(ctx, m.Claim())
}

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

const controllerNotRegistered = "controller not registered; run legion controller start"

func controllerProber(cfg config.Config, p plan, pool *store.Pool, log *slog.Logger) *controller.Prober {
	options := controller.ProberOptions{EnvoyURL: cfg.EnvoyURL, EnvoyToken: p.listener.bearer, Transport: p.listener.transport, Project: p.project, Log: log}
	if p.roleService != nil {
		options.RoleHolder = p.roleHolder(cfg.EnvoyURL, pool, log)
	}
	return controller.NewProber(options)
}

func watchController(ctx context.Context, st *store.Store, cfg config.Config, p plan, log *slog.Logger) {
	launched := cfg.ControllerLaunch == config.ControllerLaunchDaemon
	log = log.With("mode", string(cfg.ControllerLaunch))
	prober := controllerProber(cfg, p, st.Pool(), log)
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

const launchedControllerLine = controllerNotRegistered + " only under controller: operator; this daemon launches its own controller and relaunches it"

func launchedController(ctx context.Context, st *store.Store, project string) (supervise.Claim, error) {
	c, _, err := st.ReadClaim(ctx, claim.ControllerToken(project))
	if err != nil {
		return supervise.Claim{}, err
	}
	return c, nil
}

func claimReadyHook(keeper *controllerKeeper, workflow func(supervise.Claim)) func(supervise.Claim) {
	if keeper == nil {
		return workflow
	}
	return func(c supervise.Claim) {
		if c.Role == claim.RoleController {
			keeper.ready(c)
			return
		}
		if workflow != nil {
			workflow(c)
		}
	}
}
