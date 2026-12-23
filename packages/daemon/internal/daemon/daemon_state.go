package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/api"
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
	"github.com/sjawhar/legion/daemon/internal/workflow"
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
	return nil
}

func publishRecordStates(workflow *workflowRuntime, run string) {
	lane := projectRecords{project: workflow.dispatchProject, wake: workflow.wakeOutbox, log: workflow.log}
	workflow.recordStore.PublishState(run, func(ctx context.Context) { lane.wakeOnCommit(ctx, lane.stateLane()) })
}

func publishClaimStates(st *store.Store, workflow *workflowRuntime, run string) {
	st.PublishState(workflow.dispatchProject, run, workflow.recordStore.EnqueueStateChange, func() {
		workflow.wakeOutbox(workflow.dispatchProject, record.OutboxKindStateChange)
	})
}

func pacedCatchUps(ctx context.Context, tx pgx.Tx, records record.Store, project, dispatchProject string, now time.Time, pacing *catchUpPacing) ([]api.WakeWaiting, error) {
	waiting, err := records.WaitingNotices(ctx, tx, dispatchProject, now)
	if err != nil {
		return nil, err
	}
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
	catchUps        *catchUpPacing
	repositories    *repositories
	caches          func() []sandbox.CacheStatus
	gatedSteps      []record.DesignStep
	experiments     []config.Experiment
	settings        api.Settings
	noPluginInstall func(c supervise.Claim) bool
	architectStalls architectStallReader
	flowReasons     func(context.Context, pgx.Tx, time.Time) (map[string][]string, error)
	flowVersion     func() [2]uint64
	flowTargets     map[string]*big.Rat
	stateRun        string
}

type architectStallReader interface {
	ArchitectStallArms(ctx context.Context, tx pgx.Tx) (map[string][]record.ArchitectStallArm, error)
	ArchitectStallArmsOf(ctx context.Context, tx pgx.Tx, key string) ([]record.ArchitectStallArm, error)
}

func stateSource(cfg config.Config, st *store.Store, records record.Store, startedAt time.Time, s *supervision, p plan,
	architectStalls architectStallReader, catchUps *catchUpPacing,
	stateRun string,
) *source {
	return &source{
		store:           st,
		records:         records,
		project:         cfg.Project,
		projectToken:    p.project,
		runtime:         cfg.Runtime.Name,
		admissionCap:    cfg.AdmissionCap,
		p0Bound:         cfg.AdmissionP0Bound,
		flowTargets:     cfg.Projects[cfg.Project].FlowTargetHours,
		startedAt:       startedAt,
		now:             p.clock.Now,
		secretsLogin:    p.secretsLogin,
		deployment:      s.deploymentWith,
		reports:         s.capabilityReports,
		wakes:           s.waitingWakes,
		catchUps:        catchUps,
		repositories:    p.repositories,
		caches:          s.cacheStatuses,
		gatedSteps:      cfg.Gates.Steps(),
		experiments:     cfg.ExperimentsDeclared(),
		settings:        api.SettingsOf(cfg),
		noPluginInstall: noPluginInstall(cfg),
		architectStalls: architectStalls,
		stateRun:        stateRun,
		dispatchSession: dispatch.DaemonSession(cfg.Project),
		dispatchTokens:  dispatchTokensOf(cfg, s.runtime),
	}
}

// State is the project's state through tx, and the project's claims it read through tx to build
// it (api.StateSource): the route reads the caller's plugin contract from those claims, so the
// body and the contract it is cut to come from one snapshot.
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
	claims, err := s.store.ShownClaimsTx(ctx, tx, s.projectToken, s.project, now)
	if err != nil {
		return api.State{}, nil, err
	}
	records := projectRecords{Store: s.records, project: s.project}
	resumes, err := strandedReleaseWakes(ctx, s.store, tx, s.projectToken, claims, now)
	if err != nil {
		return api.State{}, nil, err
	}
	stranded, err := workflow.Stranded(ctx, tx, records, s.project, s.gatedSteps, claims, resumes, now)
	if err != nil {
		return api.State{}, nil, err
	}
	paced, err := pacedCatchUps(ctx, tx, records, s.projectToken, s.project, now, s.catchUps)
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
	state, err := projection.Project(ctx, projection.Inputs{
		Tx: tx, Store: records, Project: s.project, Cap: s.admissionCap, Steps: s.gatedSteps,
		Experiments: s.experiments, Claims: claims, Stranded: stranded, Reports: s.reports(),
		Wakes: api.WakesWaitingOf(held, paced), Now: now, HolderClaims: holderClaims,
	})
	if err != nil {
		return api.State{}, nil, err
	}
	state.StrandedClaims = api.StrandedClaimsOf(stranded)
	if s.architectStalls != nil {
		stalls, err := s.architectStalls.ArchitectStallArms(ctx, tx)
		if err != nil {
			return api.State{}, nil, err
		}
		for key, arms := range stalls {
			if view, shown := state.Issues[key]; shown {
				view.ArchitectStalls = arms
				state.Issues[key] = view
			}
		}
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
	releases, err := store.WorkspaceReleaseRecordsOfProjectTx(ctx, tx, s.projectToken)
	if err != nil {
		return api.State{}, nil, err
	}
	for key, records := range releases {
		if view, shown := state.Issues[key]; shown {
			view.PodReleaseRecords = new(api.PodReleaseRecordsViewOf(records))
			state.Issues[key] = view
		}
	}
	keys := make([]string, 0, len(state.Issues))
	for key := range state.Issues {
		keys = append(keys, key)
	}
	submitted, err := s.records.SubmittedReviewsOf(ctx, tx, keys)
	if err != nil {
		return api.State{}, nil, err
	}
	for key, reviews := range submitted {
		if view, shown := state.Issues[key]; shown {
			view.SubmittedReviews = api.SubmittedReviewViewsOf(reviews)
			state.Issues[key] = view
		}
	}
	state.ClaimsToRefresh = claimsToRefresh(claims, s.noPluginInstall)
	if state.Paused, state.LastPause, err = api.PauseStateTx(ctx, tx, s.project, now); err != nil {
		return api.State{}, nil, err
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
	return state, claims, nil
}

// Record is the state one issue's record route answers (api.StateSource), built through tx as
// State builds the whole state, from only the claims key's entry needs: the project's live claims,
// and every claim of key and, where its tree is live, of each member of its tree
// (record.TreeMember), in one statement (store.RecordClaimsTx), read once the admission judgement
// has named the live trees (projection.Inputs.ClaimsOf). The live claims are what the entry's slot
// and line come from; the members' claims are what its tree's quiet measure counts, by each
// member's record, so a child carried into the tree keeps the claims of the tree it left in the
// count. Its slot state reads key's own holder claims
// (record.Store.HolderClaimsOfIssue), its stranded reading key's own claims, and, where key is a
// tree's root, its architect stall arms key's own architect
// (architectStallReader.ArchitectStallArmsOf), which answers none for any other issue.
//
// The claims it answers beside the state are the ones that place caller, a caller in a pod that
// states no contract: the claims of the pod's issue in any state, or the controller's claim for
// the controller's pod, read in tx; nil, where caller is nil, answers none.
func (s *source) Record(ctx context.Context, tx pgx.Tx, key string, caller *runtime.CallerPod) (api.State, []supervise.Claim, error) {
	now := time.Now().UTC()
	if s.now != nil {
		now = s.now().UTC()
	}
	records := projectRecords{Store: s.records, project: s.project}
	issueClaims, err := s.store.IssueClaimsTx(ctx, tx, s.projectToken, key)
	if err != nil {
		return api.State{}, nil, err
	}
	resumes, err := strandedReleaseWakes(ctx, s.store, tx, s.projectToken, issueClaims, now)
	if err != nil {
		return api.State{}, nil, err
	}
	stranded, err := workflow.Stranded(ctx, tx, records, s.project, s.gatedSteps, issueClaims, resumes, now)
	if err != nil {
		return api.State{}, nil, err
	}
	paced, err := pacedCatchUps(ctx, tx, records, s.projectToken, s.project, now, s.catchUps)
	if err != nil {
		return api.State{}, nil, err
	}
	var held []supervise.WaitingWake
	if s.wakes != nil {
		held = s.wakes()
	}
	holderClaims, err := records.HolderClaimsOfIssue(ctx, tx, s.projectToken, s.project, key)
	if err != nil {
		return api.State{}, nil, err
	}
	state, err := projection.Project(ctx, projection.Inputs{
		Tx: tx, Store: records, Project: s.project, Issue: key, Cap: s.admissionCap, Steps: s.gatedSteps,
		Experiments: s.experiments, Stranded: stranded, Reports: s.reports(),
		Wakes: api.WakesWaitingOf(held, paced), Now: now, HolderClaims: holderClaims,
		ClaimsOf: func(issues []record.Issue, live map[string]struct{}) ([]supervise.Claim, error) {
			return s.store.RecordClaimsTx(ctx, tx, s.projectToken, s.project, now, s.recordIssues(key, issues, live))
		},
	})
	if err != nil {
		return api.State{}, nil, err
	}
	view, shown := state.Issues[key]
	if !shown {
		return state, nil, nil
	}
	if s.architectStalls != nil && claim.IsTreeRoot(key, view.Tree) {
		if view.ArchitectStalls, err = s.architectStalls.ArchitectStallArmsOf(ctx, tx, key); err != nil {
			return api.State{}, nil, err
		}
	}
	hold, standing, err := s.store.StandingPodHoldTx(ctx, tx, s.projectToken, key)
	if err != nil {
		return api.State{}, nil, err
	}
	if standing {
		view.PodHold = api.PodHoldViewOf(hold)
	}
	releases, err := store.WorkspaceReleaseRecordsTx(ctx, tx, s.projectToken, key)
	if err != nil {
		return api.State{}, nil, err
	}
	if len(releases.Observations) > 0 || len(releases.Confirmations) > 0 {
		view.PodReleaseRecords = new(api.PodReleaseRecordsViewOf(releases))
	}
	submitted, err := s.records.SubmittedReviewsOf(ctx, tx, []string{key})
	if err != nil {
		return api.State{}, nil, err
	}
	view.SubmittedReviews = api.SubmittedReviewViewsOf(submitted[key])
	state.Issues[key] = view
	placing, err := s.placingClaims(ctx, tx, caller)
	if err != nil {
		return api.State{}, nil, err
	}
	return state, placing, nil
}

func (s *source) recordIssues(key string, issues []record.Issue, live map[string]struct{}) []string {
	keys := []string{key}
	tree := ""
	for _, issue := range issues {
		if issue.Key == key {
			tree = issue.Tree
		}
	}
	if _, running := live[tree]; tree == "" || !running {
		return keys
	}
	for _, issue := range issues {
		if issue.Key != key && issue.Project == s.project && issue.Tree == tree && record.TreeMember(issue) {
			keys = append(keys, issue.Key)
		}
	}
	return keys
}

func (s *source) placingClaims(ctx context.Context, tx pgx.Tx, caller *runtime.CallerPod) ([]supervise.Claim, error) {
	switch {
	case caller == nil:
		return nil, nil
	case caller.Issue != "":
		return s.store.IssueClaimsTx(ctx, tx, s.projectToken, caller.Issue)
	case caller.Controller:
		c, found, err := s.store.ClaimOfProjectTx(ctx, tx, s.projectToken, claim.ControllerToken(s.projectToken))
		if err != nil || !found {
			return nil, err
		}
		return []supervise.Claim{c}, nil
	}
	return nil, nil
}

// Claim is the stored claim of token in this project, in any state, read in tx, and false where
// the project holds none (api.StateSource): the claim one issue's record request names, read in
// the record's own snapshot (store.Store.ClaimOfProjectTx).
func (s *source) Claim(ctx context.Context, tx pgx.Tx, token claim.Token) (supervise.Claim, bool, error) {
	return s.store.ClaimOfProjectTx(ctx, tx, s.projectToken, token)
}

// ObservedState is the part of the project's state that the observed view reads, through tx, and
// the project's claims it read through tx to build it (api.StateSource): the daemon block and the
// settings State serves, and the admission block and the issues projection.Observe builds, all
// read in tx's one snapshot, so the view's stateSeq is the sequence of the newest state event its
// issues and its admission block hold, as the full state's is. The route reads the caller's plugin
// contract from the claims, as it does for State, so the view and the contract it is cut to come
// from one snapshot. It reads only what the view needs: the schema version, the boots, the state
// publication, the project's claims and the P0 bound in force (`p0BoundView`) here, and what
// projection.Observe reads there; it judges nothing the view does not serve: no stranded claims,
// no stalled architects, no paced wakes.
func (s *source) ObservedState(ctx context.Context, tx pgx.Tx) (api.State, []supervise.Claim, error) {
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
	claims, err := s.store.ShownClaimsTx(ctx, tx, s.projectToken, s.project, now)
	if err != nil {
		return api.State{}, nil, err
	}
	observed, err := projection.Observe(ctx, projection.ObservedInputs{
		Tx: tx, Store: projectRecords{Store: s.records, project: s.project}, Project: s.project,
		Cap: s.admissionCap, Steps: s.gatedSteps, Claims: claims, Now: now,
	})
	if err != nil {
		return api.State{}, nil, err
	}
	observed.Daemon = s.daemonInfo(version, boots, firstBootAt, published)
	observed.Settings = s.settings
	if observed.Admission.P0Bound, err = s.p0BoundView(ctx, tx); err != nil {
		return api.State{}, nil, err
	}
	if observed.Admission.Flow, err = s.flowState(ctx, tx, now); err != nil {
		return api.State{}, nil, err
	}
	return observed, claims, nil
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
	snapshot, err := s.records.FlowReadingsTx(ctx, tx, s.project, at, reasons)
	if err != nil {
		return nil, err
	}
	if snapshot.Runs == nil {
		snapshot.Runs = []record.FlowRun{}
	}
	snapshot.SetTargetHours(s.flowTargets)
	holds, err := store.FlowHoldsTx(ctx, tx, s.project)
	if err != nil {
		return nil, err
	}
	since, err := record.FlowHeldSinceTx(ctx, tx, s.project)
	if err != nil {
		return nil, err
	}
	for i := range snapshot.Readings {
		reading := &snapshot.Readings[i]
		reading.Holding = holds && len(reading.Reasons) == 0 && reading.Limit != nil && reading.InFlight >= *reading.Limit
		if at, ok := since[reading.Repo]; reading.Holding && ok {
			reading.Since = &at
		}
	}
	entries, err := record.FlowEntriesTx(ctx, tx, s.project, at)
	if err != nil {
		return nil, err
	}
	return &api.FlowAdmission{Holds: holds, Repositories: snapshot.Readings, Runs: snapshot.Runs, Entries: entries}, nil
}

func (s *source) StateSnapshotVersion() [2]uint64 {
	if s.flowVersion == nil {
		return [2]uint64{}
	}
	return s.flowVersion()
}
