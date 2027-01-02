package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

func (w *workflowRuntime) queueStateBoot(ctx context.Context, tx pgx.Tx, run string, settings api.Settings, schemaVersion int64,
	moved []record.GatesMoved) error {
	encoded, err := json.Marshal(settings)
	if err != nil {
		return fmt.Errorf("encode the settings of the boot event of %s: %w", w.dispatchProject, err)
	}
	payloads := make([]record.OutboxPayload, 0, 1+len(moved))
	payloads = append(payloads, record.StateBoot{Project: w.dispatchProject, Run: run, Settings: encoded, SchemaVersion: schemaVersion})
	for _, gates := range moved {
		payloads = append(payloads, record.StateChange{Project: w.dispatchProject, Run: run, Issue: gates.Issue, Changes: gates.Changes})
	}
	now := time.Now().UTC()
	for _, payload := range payloads {
		row, err := record.NewOutboxRow(w.dispatchProject, payload, now)
		if err == nil {
			err = w.records.Enqueue(ctx, tx, row)
		}
		if err != nil {
			return fmt.Errorf("queue the %s row of %s's boot: %w", payload.OutboxKind(), w.dispatchProject, err)
		}
	}
	return record.NewStore().BindSelectedClaimsAtBoot(ctx, tx, run)
}

func publishRecordStates(workflow *workflowRuntime, run string) {
	lane := projectRecords{project: workflow.dispatchProject, wake: workflow.wakeOutbox, log: workflow.log}
	workflow.recordStore.PublishState(run, func(ctx context.Context) { lane.wakeOnCommit(ctx, lane.stateLane()) })
}

func pacedCatchUps(waiting []record.OutboxRow, project string, now time.Time, pacing *catchUpPacing) ([]api.WakeWaiting, error) {
	var wakes []api.WakeWaiting
	for _, row := range waiting {
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			return nil, fmt.Errorf("decode waiting notice row %d: %w", row.ID, err)
		}
		notice, ok := payload.(record.Notice)
		if !ok || !notice.PacedAt.After(now) {
			continue
		}
		architect, err := claim.NewToken(project, row.Issue, claim.RoleArchitect)
		if err != nil {
			return nil, fmt.Errorf("the architect of the catch-up on row %d: %w", row.ID, err)
		}
		due := row.NextAt.UTC()
		if record.CatchUpIsHeld(due) {
			due = pacing.estimate(row.ID)
			if due.IsZero() {
				continue
			}
		}
		wakes = append(wakes, api.WakeWaiting{
			Claim: architect, Issue: row.Issue, Role: claim.RoleArchitect, Kind: supervise.WakeCatchUp, DueAt: due,
		})
	}
	return wakes, nil
}

func (s *supervision) registrationWatches() []supervise.RegistrationWatch {
	if s.supervisor == nil {
		return nil
	}
	var watched []supervise.RegistrationWatch
	for _, m := range s.supervisor.supervised() {
		if watch, watching := m.RegistrationWatch(); watching {
			watched = append(watched, watch)
		}
	}
	return watched
}

type source struct {
	store           *store.Store
	records         record.Store
	project         string
	projectToken    string
	runtime         string
	admissionCap    int
	p0Bound         *int
	startedAt       time.Time
	now             func() time.Time
	secretsLogin    *cipher.Client
	dispatchSession string
	dispatchTokens  func() sandbox.DispatchTokens
	deployment      func([]sandbox.CacheStatus) capabilities.Deployment
	reports         func() map[claim.Token]capabilities.Report
	wakes           func() []supervise.WaitingWake
	capacityHold    func() *wakepace.CapacityHold
	catchUps        *catchUpPacing
	registrations   func() []supervise.RegistrationWatch
	repositories    *repositories
	caches          func() []sandbox.CacheStatus
	keptVolumes     func() (sandbox.KeptVolumes, bool)
	gatedSteps      []record.DesignStep
	experiments     []config.Experiment
	settings        api.Settings
	noPluginInstall func(c supervise.Claim) bool
	flowReasons     func(context.Context, pgx.Tx, time.Time) (map[string][]string, error)
	flowVersion     func() [2]uint64
	childWaits      blockers.ChildWaits
	stateRun        string
	standalone      bool
}

func providerCapacityState(hold wakepace.CapacityHold, state api.State) *api.CapacityHoldView {
	view := &api.CapacityHoldView{Until: hold.Until, HeldWakes: hold.HeldWakes,
		Cause: make([]api.CapacityRefusalView, 0, len(hold.Cause))}
	for _, refusal := range hold.Cause {
		view.Cause = append(view.Cause, api.CapacityRefusalView(refusal))
	}
	if state.Paused != nil {
		return view
	}
	admission := state.Admission
	inUse := len(admission.Active)
	if admission.P0Holders != nil {
		inUse -= *admission.P0Holders
	}
	free := max(admission.Cap-inUse, 0)
	for _, key := range admission.Waiting {
		if view.HeldAdmissions == free {
			break
		}
		issue := state.Issues[key]
		if issue.WaitingLine != nil && issue.Slot == nil && issue.WaitingLine.WaitingOn == "" &&
			!slices.ContainsFunc(admission.Blocked, func(block api.BlockedIssue) bool { return block.Issue == key }) {
			view.HeldAdmissions++
		}
	}
	return view
}

func stateSource(cfg config.Config, st *store.Store, records record.Store, startedAt time.Time, s *supervision, p plan,
	catchUps *catchUpPacing, stateRun string, standalone bool,
) *source {
	return &source{
		store:           st,
		records:         records,
		project:         cfg.Project,
		projectToken:    p.project,
		runtime:         cfg.Runtime.Name,
		admissionCap:    cfg.AdmissionCap,
		p0Bound:         cfg.AdmissionP0Bound,
		startedAt:       startedAt,
		now:             p.clock.Now,
		secretsLogin:    p.secretsLogin,
		deployment:      s.deploymentWith,
		reports:         s.capabilityReports,
		wakes:           s.waitingWakes,
		catchUps:        catchUps,
		registrations:   s.registrationWatches,
		repositories:    p.repositories,
		caches:          s.cacheStatuses,
		keptVolumes:     keptVolumesOf(s.runtime),
		gatedSteps:      cfg.Gates.Steps(),
		experiments:     cfg.ExperimentsDeclared(),
		settings:        api.SettingsOf(cfg),
		noPluginInstall: noPluginInstallWithAdmission(cfg, s.plan.codexIssues),
		stateRun:        stateRun,
		standalone:      standalone,
		dispatchSession: dispatch.DaemonSession(cfg.Project),
		dispatchTokens:  dispatchTokensOf(cfg, s.runtime),
	}
}

func (s *source) claimsVisibleAt(published record.StatePublication, now time.Time) (time.Time, error) {
	if s.standalone {
		return now, nil
	}
	if published.ClaimsVisibleAt.IsZero() {
		return time.Time{}, fmt.Errorf("read the claims that the state of %s shows: its publication has no cutoff", s.project)
	}
	return published.ClaimsVisibleAt, nil
}

func (s *source) State(ctx context.Context, tx pgx.Tx) (api.State, []supervise.Claim, error) {
	version, err := s.store.SchemaVersionTx(ctx, tx)
	if err != nil {
		return api.State{}, nil, err
	}
	boots, firstBootAt, err := s.store.BootsTx(ctx, tx, s.project)
	if err != nil {
		return api.State{}, nil, err
	}
	published, err := s.records.StatePublication(ctx, tx, s.project)
	if err != nil {
		return api.State{}, nil, err
	}
	now := time.Now().UTC()
	if s.now != nil {
		now = s.now().UTC()
	}
	visibleAt, err := s.claimsVisibleAt(published, now)
	if err != nil {
		return api.State{}, nil, err
	}
	records := projectRecords{Store: s.records, project: s.project}
	claims, err := s.store.ShownClaimsTx(ctx, tx, s.projectToken, s.project, visibleAt)
	if err != nil {
		return api.State{}, nil, err
	}
	notices, err := records.WaitingNotices(ctx, tx, s.project, now)
	if err != nil {
		return api.State{}, nil, err
	}
	paced, err := pacedCatchUps(notices, s.projectToken, now, s.catchUps)
	if err != nil {
		return api.State{}, nil, err
	}
	var held []supervise.WaitingWake
	if s.wakes != nil {
		held = s.wakes()
	}
	holderClaims, err := records.HolderClaims(ctx, tx, s.projectToken, s.project)
	if err != nil {
		return api.State{}, nil, err
	}
	paused, lastPause, err := api.PauseStateTx(ctx, tx, s.project, now)
	if err != nil {
		return api.State{}, nil, err
	}
	state, err := projection.Project(ctx, projection.Inputs{
		Tx: tx, Store: records, Project: s.project, Cap: s.admissionCap, Steps: s.gatedSteps,
		Experiments: s.experiments, Claims: claims, Reports: s.reports(),
		Wakes: api.WakesWaitingOf(held, paced), Now: now, HolderClaims: holderClaims,
		Paused: paused != nil, ChildWaits: s.childWaits,
	})
	if err != nil {
		return api.State{}, nil, err
	}
	if s.registrations != nil {
		state = api.WithRegistrations(state, claims, s.registrations())
	}
	holds, err := s.store.StandingPodHoldsTx(ctx, tx, s.projectToken)
	if err != nil {
		return api.State{}, nil, err
	}
	for key, hold := range holds {
		if view, shown := state.Issues[key]; shown {
			view.PodHold = api.PodHoldViewOf(hold)
			state.Issues[key] = view
		}
	}
	state.ClaimsToRefresh = claimsToRefresh(claims, s.noPluginInstall)
	state.Paused, state.LastPause = paused, lastPause
	if s.capacityHold != nil {
		if hold := s.capacityHold(); hold != nil {
			state.CapacityHold = providerCapacityState(*hold, state)
		}
	}
	state.Daemon = s.daemonInfo(version, boots, firstBootAt, published)
	state.Settings = s.settings
	if state.Admission.P0Bound, err = s.p0BoundView(ctx, tx); err != nil {
		return api.State{}, nil, err
	}
	if state.Admission.Flow, err = s.flowState(ctx, tx, now); err != nil {
		return api.State{}, nil, err
	}
	controller, _, err := s.store.ControllerTx(ctx, tx, s.projectToken)
	if err != nil {
		return api.State{}, nil, err
	}
	state.ControllerLocator = api.ControllerLocatorOf(s.runtime, controller)
	if s.secretsLogin != nil {
		state.AgentSecretsLogin = &api.AgentSecretsLoginView{State: s.secretsLogin.LoginStatus().State}
	}
	if s.dispatchTokens != nil {
		tokens := s.dispatchTokens()
		credential := &api.DispatchCredentialView{
			Session: s.dispatchSession, TransitionLaunches: tokens.TransitionLaunches,
			LiveLaunchesWithDispatchToken: tokens.LiveLaunches, LiveLaunchesComplete: new(tokens.Complete),
		}
		if !tokens.LastTransitionLaunch.IsZero() {
			at := tokens.LastTransitionLaunch.UTC()
			credential.LastTransitionLaunchAt = &at
		}
		state.DispatchCredential = credential
	}
	var caches []sandbox.CacheStatus
	if s.caches != nil {
		caches = s.caches()
	}
	state.Capabilities = api.CapabilityStatesOf(s.deployment(caches).Report())
	if s.repositories != nil {
		issues, err := s.records.LiveIssues(ctx, tx, s.project)
		if err != nil {
			return api.State{}, nil, err
		}
		live, err := repositoriesOf(issues)
		if err != nil {
			return api.State{}, nil, err
		}
		state.Repositories = s.repositories.view(live, caches)
	}
	release, found, err := s.store.ReadProjectReleaseTx(ctx, tx, s.projectToken)
	if err != nil {
		return api.State{}, nil, err
	}
	if found {
		view, err := api.ProjectReleaseResponseOf(release)
		if err != nil {
			return api.State{}, nil, err
		}
		state.ProjectRelease = &view
	}
	state.KeptVolumes = s.keptVolumesView()
	return state, claims, nil
}

func (s *source) keptVolumesView() *api.KeptVolumesView {
	if s.keptVolumes == nil {
		return nil
	}
	kept, keeps := s.keptVolumes()
	if !keeps {
		return nil
	}
	return &api.KeptVolumesView{Claims: kept.Claims, Limit: kept.Limit, Refusals: kept.Refusals}
}

func (s *source) Record(ctx context.Context, tx pgx.Tx, key string) (api.State, error) {
	now := time.Now().UTC()
	if s.now != nil {
		now = s.now().UTC()
	}
	published, err := s.records.StatePublication(ctx, tx, s.project)
	if err != nil {
		return api.State{}, err
	}
	visibleAt, err := s.claimsVisibleAt(published, now)
	if err != nil {
		return api.State{}, err
	}
	records := projectRecords{Store: s.records, project: s.project}
	notices, err := records.WaitingNoticesOfIssue(ctx, tx, s.project, key, now)
	if err != nil {
		return api.State{}, err
	}
	paced, err := pacedCatchUps(notices, s.projectToken, now, s.catchUps)
	if err != nil {
		return api.State{}, err
	}
	var held []supervise.WaitingWake
	if s.wakes != nil {
		held = s.wakes()
	}
	holderClaims, err := records.HolderClaimsOfIssue(ctx, tx, s.projectToken, s.project, key)
	if err != nil {
		return api.State{}, err
	}
	var entryClaims []supervise.Claim
	pause, found, err := store.OpenOrLastPauseTx(ctx, tx, s.project)
	if err != nil {
		return api.State{}, err
	}
	state, err := projection.ProjectIssue(ctx, projection.Inputs{
		Tx: tx, Store: records, Project: s.project, Cap: s.admissionCap, Steps: s.gatedSteps,
		Experiments: s.experiments, Reports: s.reports(),
		Wakes: api.WakesWaitingOf(held, paced), Now: now, HolderClaims: holderClaims,
		Paused: found && !pause.Ended(), ChildWaits: s.childWaits,
	}, key, func(issues []string, workers []claim.Token) (claims []supervise.Claim, err error) {
		claims, err = s.store.RecordClaimsTx(ctx, tx, s.projectToken, s.project, visibleAt, issues, workers)
		entryClaims = claims
		return claims, err
	})
	if err != nil {
		return api.State{}, err
	}
	if s.registrations != nil {
		state = api.WithRegistrations(state, entryClaims, s.registrations())
	}
	view, shown := state.Issues[key]
	if !shown {
		return state, nil
	}
	hold, standing, err := s.store.StandingPodHoldTx(ctx, tx, s.projectToken, key)
	if err != nil {
		return api.State{}, err
	}
	if standing {
		view.PodHold = api.PodHoldViewOf(hold)
	}
	state.Issues[key] = view
	return state, nil
}

func (s *source) Claim(ctx context.Context, tx pgx.Tx, token claim.Token) (supervise.Claim, bool, error) {
	return s.store.ClaimOfProjectTx(ctx, tx, s.projectToken, token)
}

func (s *source) ObservedState(ctx context.Context, tx pgx.Tx) (api.State, error) {
	version, err := s.store.SchemaVersionTx(ctx, tx)
	if err != nil {
		return api.State{}, err
	}
	boots, firstBootAt, err := s.store.BootsTx(ctx, tx, s.project)
	if err != nil {
		return api.State{}, err
	}
	published, err := s.records.StatePublication(ctx, tx, s.project)
	if err != nil {
		return api.State{}, err
	}
	now := time.Now().UTC()
	if s.now != nil {
		now = s.now().UTC()
	}
	visibleAt, err := s.claimsVisibleAt(published, now)
	if err != nil {
		return api.State{}, err
	}
	claims, err := s.store.ShownClaimsTx(ctx, tx, s.projectToken, s.project, visibleAt)
	if err != nil {
		return api.State{}, err
	}
	observed, err := projection.Observe(ctx, projection.ObservedInputs{
		Tx: tx, Store: projectRecords{Store: s.records, project: s.project}, Project: s.project,
		Cap: s.admissionCap, Steps: s.gatedSteps, Claims: claims, Now: now, ChildWaits: s.childWaits,
	})
	if err != nil {
		return api.State{}, err
	}
	observed.Daemon = s.daemonInfo(version, boots, firstBootAt, published)
	observed.Settings = s.settings
	if observed.Admission.P0Bound, err = s.p0BoundView(ctx, tx); err != nil {
		return api.State{}, err
	}
	if observed.Admission.Flow, err = s.flowState(ctx, tx, now); err != nil {
		return api.State{}, err
	}
	return observed, nil
}

func (s *source) p0BoundView(ctx context.Context, tx pgx.Tx) (*api.P0BoundView, error) {
	bound, err := api.P0BoundStateTx(ctx, tx, s.project, s.p0Bound)
	if err != nil {
		return nil, err
	}
	return &bound, nil
}

func (s *source) daemonInfo(version, boots int, firstBootAt time.Time, published record.StatePublication) api.DaemonInfo {
	return api.DaemonInfo{
		Project:       s.project,
		SchemaVersion: version,
		Boots:         boots,
		FirstBootAt:   firstBootAt,
		StartedAt:     s.startedAt,
		StateSeq:      &published.Seq,
		StateID:       published.StateID,
		StateRun:      s.stateRun,
	}
}

func repositoryCachesOf(rt runtime.Runtime) func() []sandbox.CacheStatus {
	if keeper, ok := rt.(*sandbox.Runtime); ok {
		return keeper.RepositoryCaches
	}
	return nil
}

func keptVolumesOf(rt runtime.Runtime) func() (sandbox.KeptVolumes, bool) {
	if kept, ok := rt.(*sandbox.Runtime); ok {
		return kept.KeptVolumes
	}
	return nil
}

func dispatchTokensOf(cfg config.Config, rt runtime.Runtime) func() sandbox.DispatchTokens {
	if counter, ok := rt.(*sandbox.Runtime); ok && cfg.DispatchTokenBroker {
		return counter.DispatchTokens
	}
	return nil
}

func (s *source) flowState(ctx context.Context, tx pgx.Tx, at time.Time) (*api.FlowAdmission, error) {
	var reasons map[string][]string
	var err error
	if s.flowReasons != nil {
		reasons, err = s.flowReasons(ctx, tx, at)
		if err != nil {
			return nil, err
		}
	}
	if reasons == nil {
		w := workflowRuntime{pool: s.store.Pool(), dispatchProject: s.project}
		reasons, err = w.flowReadingReasons(ctx, tx, at)
		if err != nil {
			return nil, err
		}
	}
	runs, readings, err := s.records.FlowReadingsTx(ctx, tx, s.project, at, reasons)
	if err != nil {
		return nil, err
	}
	if runs == nil {
		runs = []record.FlowRun{}
	}
	return &api.FlowAdmission{Repositories: readings, Runs: runs}, nil
}

func (s *source) StateSnapshotVersion() [2]uint64 {
	if s.flowVersion == nil {
		return [2]uint64{}
	}
	return s.flowVersion()
}
