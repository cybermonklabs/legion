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

// queueStateBoot queues, in tx, the boot event of run (record.StateBoot): the settings the state
// route serves (api.SettingsOf), and schemaVersion (stateevent.Boot says what it is and why a
// reader compares it). The row carries the bare Dispatch project key in its issue column, as every
// state row does, so it runs on the project's one state lane (record.LaneState), and it takes the
// lane's next sequence when tx commits. The key is the project's own, so the records' scope always
// takes the row (projectRecords, claim.KeyOfProject).
//
// After the boot row it queues a state change of each issue whose design-gate answers this boot's
// reset moved (moved, record.GateReset.Moved): the reset rewrote those rows while the state events
// were off, and the lane's readers keep each step's answer from its designGate changes alone.
// recordBoot calls it in the boot's own transaction, after the reset, so the moves commit with the
// rows they moved or not at all, and the boot event commits with the boot's record. Nothing queues
// a state row before run turns the state events on, after openWorkflow returns, so the boot event
// and the moves take the run's first sequences, and the moves come before any fact's change. A
// boot that fails after its record leaves its boot event queued, and the next boot's event takes
// the sequence after it. Where two or more boots in a row fail after their record, each costs
// Dispatch one more whole read, logged with the reason boot (ReadReasonBoot), when a whole read the
// succeeding run serves lands between their boot messages.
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

// publishRecordStates turns the state events of the issue, slot and design-gate writes and of the
// admission block on (record.Postgres.PublishState) for run, the id of this daemon run, in the
// record store the workflow's records are built over (workflowRuntime.recordStore), whose switch
// the admission pass reads as well (record.Store.StatePublished). The store tells each write that
// queued a state row, and the project's state lane is woken once that write's transaction commits
// (projectRecords.wakeOnCommit), as publishClaimStates routes the claim writes' wake: every state
// row of the project names the lane by the bare project key in its issue column, which an issue,
// a slot or a gate write does not name.
func publishRecordStates(workflow *workflowRuntime, run string) {
	lane := projectRecords{project: workflow.dispatchProject, wake: workflow.wakeOutbox, log: workflow.log}
	workflow.recordStore.PublishState(run, func(ctx context.Context) { lane.wakeOnCommit(ctx, lane.stateLane()) })
}

// publishClaimStates turns the state events of the claim writes on (store.Store.PublishState) for
// run, the id of this daemon run, under the workflow's Dispatch project, through the record store's
// queue of a state change (record.Postgres.EnqueueStateChange), which checks and inserts each claim
// write's change as it does the changes of the issue and slot writes. Their wake is routed as the
// role-holder publication's is, not through the record store's call (publishRecordStates): once a
// claim write that queued a state row commits, the store tells it, and the project's state lane is
// woken (workflowRuntime.wakeOutbox), which every state row of the project names by the bare
// project key in its issue column. Only a daemon with a workflow calls it (run says why), and it is
// called before supervision restores a claim, as PublishRoleHolders is, so that no claim write of
// the boot goes without its event.
func publishClaimStates(st *store.Store, workflow *workflowRuntime, run string) {
	st.PublishState(workflow.dispatchProject, run, workflow.recordStore.EnqueueStateChange, func() {
		workflow.wakeOutbox(workflow.dispatchProject, record.OutboxKindStateChange)
	})
}

// pacedCatchUps is every catch-up the wake pacing is still holding, as the state names them beside
// the machines' own wakes (api.State.WakesWaiting): the notice a start writes to an architect
// already running in place of a launch waits on its row's next_at rather than in a machine
// (workflow's claimReady, record.Notice.PacedAt), so this lane of the wave is read from the store —
// in the state's own snapshot, with everything else the state reads, rather than from a second
// transaction that could see another instant.
//
// The rows are the ones a ready would otherwise release and the pacing holds back (the outbox's
// releaseWaiting reads the same set through the same WaitingNotices and leaves behind exactly the
// rows whose reserved moment is still ahead of now): a row whose moment has come is a wake that
// is running or about to, or one whose attempt failed and is waiting on a backoff of its own, and
// neither is a wake the pacing holds. Each goes to the architect of its own issue, a root's or a
// child's, whose token it is composed for exactly as the line that wake writes composes it (the
// outbox's wakeRan), since the row names the issue and the kind alone. A project whose outbox
// holds no such row allocates nothing.
//
// A row this daemon's pacer still holds in its queue carries no moment of its own
// (record.CatchUpIsHeld), so the state names it with the pacer's estimate for its place
// (catchUpPacing.estimate), and leaves out a held row that has no place yet, whose join is under
// way. A row with a moment of its own is one a release before the pacing's two queues reserved
// for it, named by that moment.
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

// source answers the state route out of one repeatable-read snapshot: the daemon itself, the cap
// it admits under, every stored claim filed under the issue it is on, and the project's controller.
// A machine persists its claim before it publishes it to supervision, so the durable snapshot
// prevents a claim view and strandedClaims from describing different instants.
type source struct {
	store        *store.Store
	records      record.Store
	project      string
	projectToken string
	runtime      string
	admissionCap int
	// p0Bound is legion.yaml's P0 bound (config.Config.AdmissionP0Bound), nil for none: the bound
	// in force while no value set while the daemon runs stands.
	p0Bound   *int
	startedAt time.Time
	// now is the daemon's one clock (overrides.clock, the wall clock in production), the moment
	// the state is read at; nil, in a source a test builds by hand, is the wall clock.
	now func() time.Time
	// secretsLogin is the daemon's own agent-secrets token login client (newSecretsLogin), read
	// through LoginStatus for the state route; nil when the deployment enrolls no pod.
	secretsLogin *cipher.Client
	// dispatchSession is the session the daemon's own Dispatch calls run under
	// (dispatch.DaemonSession), and dispatchTokens the Sandbox runtime's counts of the Dispatch
	// tokens its launches hand out (sandbox.Runtime.DispatchTokens), which State serves together
	// as `dispatchCredential`. dispatchTokens is nil without dispatch_token_broker
	// (dispatchTokensOf), and the state then carries no such key.
	dispatchSession string
	dispatchTokens  func() sandbox.DispatchTokens
	// deployment is the deployment's capabilities as this boot knows them with the repository
	// caches it is handed (supervision.deploymentWith), whose report the state carries.
	deployment func([]sandbox.CacheStatus) capabilities.Deployment
	// reports is each claim's latest capability report (supervision.capabilityReports), which the
	// projection shows on the claim's view whatever process reported it.
	reports func() map[claim.Token]capabilities.Report
	// wakes is every wake the daemon's machines hold, as each machine last published it
	// (supervision.waitingWakes); nil for a daemon that supervises nothing.
	wakes    func() []supervise.WaitingWake
	catchUps *catchUpPacing
	// repositories is the repository state the workflow fills, empty for a daemon with no
	// workflow, whose state serves no repository.
	repositories *repositories
	// caches is the Kubernetes runtime's repository caches with their last health reads
	// (supervision.cacheStatuses, sandbox.Runtime.RepositoryCaches); nil under a runtime that keeps
	// none. State reads it once and hands that read to deployment and to the repositories' view
	// alike, so the capability row and `repositories` describe one read.
	caches func() []sandbox.CacheStatus
	// gatedSteps are the design-gate steps the deployment gates (config.Gates.Steps). Every root
	// of the state answers the steps its tree is gated on, which these steps and the root's gate
	// rows make (record.TreeSteps); the empty list gates none.
	gatedSteps []record.DesignStep
	// experiments are the project's declared experiments (config.Project.ExperimentsDeclared),
	// whose order every issue's `assignments` ride in; the empty list declares none. It is read
	// once at boot for the reason settings is.
	experiments []config.Experiment
	// settings is the resolved configuration as the state shows it, built once here: Load reads
	// legion.yaml once and an edit to it restarts the daemon, so once-at-boot is live.
	settings api.Settings
	// noPluginInstall is whether a claim's launch installs no plugin at all (the package's
	// noPluginInstall over this daemon's configuration), the term of the stale-plugin lane's
	// rule that the claim itself does not carry and that State needs to count the lane's work
	// (api.State.ClaimsToRefresh). Nil is every launch installing a plugin, which only a source
	// a test builds by hand reads as: serve sets it over the daemon's own configuration.
	noPluginInstall func(c supervise.Claim) bool
	// architectStalls is the architect-stalled reading of the workflow's own admission
	// (admit.Admission): every arm that holds for each root's architect, by root key, which State
	// serves as each root's `architectStalls`, and one root's arms, which Record serves; nil for a
	// daemon with no workflow, which weighs no architect and serves no arm.
	architectStalls architectStallReader
	flowReasons     func(context.Context, pgx.Tx, time.Time) (map[string][]string, error)
	flowVersion     func() [2]uint64
	flowTargets     map[string]*big.Rat
	// stateRun is the id of this daemon run, the `run` every state message it publishes carries
	// (workflowRuntime.stateRun), which State serves as `daemon.stateRun`; empty for a daemon with
	// no workflow, which publishes no state event and serves no run.
	stateRun string
}

// architectStallReader is the architect-stalled reading of an admission (admit.Admission): every
// root's arms, which the whole state serves, and one root's, which that root's record serves.
type architectStallReader interface {
	ArchitectStallArms(ctx context.Context, tx pgx.Tx) (map[string][]record.ArchitectStallArm, error)
	ArchitectStallArmsOf(ctx context.Context, tx pgx.Tx, key string) ([]record.ArchitectStallArm, error)
}

// stateSource is the state route's source of this daemon (api.Options.State), as serve builds it
// over st and the records the route reads (records, the workflow's own where it runs one): the
// configuration's project, runtime, cap, gated steps, experiments and settings; the boot's
// start, clock and broker login (p); the supervision's deployment, capability reports, waiting
// wakes and repository caches (s); p's repository state; the session the daemon's own Dispatch
// calls run under and the Sandbox runtime's Dispatch token counts, under dispatch_token_broker
// alone (dispatchTokensOf); architectStalls, nil without a workflow; catchUps, the workflow's
// place of each held catch-up in the wake pacing, nil without a workflow (pacedCatchUps); and
// stateRun, the id of this daemon run that every state message it publishes carries, empty without
// a workflow (workflowRuntime.stateRun). It is the one place a source of a running daemon is
// built, so the state fixtures, which build theirs with it
// (TestTheStateFixturesAreTheDaemonsCompositionOfTheirSeeds), are what a daemon of the same
// configuration and memory serves.
func stateSource(cfg config.Config, st *store.Store, records record.Store, startedAt time.Time, s *supervision, p plan,
	architectStalls architectStallReader, catchUps *catchUpPacing,
	stateRun string,
) *source {
	return &source{
		store:        st,
		records:      records,
		project:      cfg.Project,
		projectToken: p.project,
		runtime:      cfg.Runtime.Name,
		admissionCap: cfg.AdmissionCap,
		p0Bound:      cfg.AdmissionP0Bound,
		flowTargets:  cfg.Projects[cfg.Project].FlowTargetHours,
		startedAt:    startedAt,
		now:          p.clock.Now,
		secretsLogin: p.secretsLogin,
		deployment:   s.deploymentWith,
		reports:      s.capabilityReports,
		wakes:        s.waitingWakes,
		catchUps:     catchUps,
		repositories: p.repositories,
		caches:       s.cacheStatuses,
		gatedSteps:   cfg.Gates.Steps(),
		experiments:  cfg.ExperimentsDeclared(),
		settings:     api.SettingsOf(cfg),
		// The same rule the lane itself reads, over the same configuration, so the count the state
		// serves and the claims the pass posts are one set (refreshStalePlugins, and serve's
		// NoPluginInstall option).
		noPluginInstall: noPluginInstall(cfg),
		architectStalls: architectStalls,
		stateRun:        stateRun,
		// Under dispatch_token_broker alone: without it the state carries no
		// `dispatchCredential` (dispatchTokensOf).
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
	// The state publication, read in this same snapshot as everything else the body holds: its
	// sequence and its store id are the body's `daemon.stateSeq` and `daemon.stateId`
	// (api.DaemonInfo.StateSeq and StateID say what each tells a reader). A project with no state
	// row reads 0 and no id, and the 0 is served too.
	published, err := s.records.StatePublication(ctx, tx, s.project)
	if err != nil {
		return api.State{}, nil, err
	}
	// The clock used for the claim selection is the same clock the projection sees.
	now := time.Now().UTC()
	if s.now != nil {
		now = s.now().UTC()
	}
	claims, err := s.store.ShownClaimsTx(ctx, tx, s.projectToken, s.project, now)
	if err != nil {
		return api.State{}, nil, err
	}
	records := projectRecords{Store: s.records, project: s.project}
	// What nothing will wake, judged before the projection and handed to it: an issue whose
	// claim is stranded carries that answer on its own view (api.WhyView), and the judgement is
	// the daemon's own over the store, the gated steps and the released wakes, which
	// internal/projection may not read. It is read through tx like every other durable fact
	// here, so the body is still one snapshot, and it is what the state serves as
	// `strandedClaims` below.
	resumes, err := strandedReleaseWakes(ctx, s.store, tx, s.projectToken, claims, now)
	if err != nil {
		return api.State{}, nil, err
	}
	stranded, err := workflow.Stranded(ctx, tx, records, s.project, s.gatedSteps, claims, resumes, now)
	if err != nil {
		return api.State{}, nil, err
	}
	// A wake waits in one of two places, and the state names both as one list (api.WakesWaitingOf):
	// a launch waits in its claim's machine, in memory alone, since no store holds one and a
	// restart raises the wave again through its own paths; a paced catch-up waits on its
	// outbox row, read here in the snapshot every other durable fact of this state is read from.
	//
	// The two are read before the projection and handed to it, so the state's `wakesWaiting` and
	// each claim view's own `wake` are set from one list, the state taking the part of it the
	// pacing holds (api.PacedWakes): a launch held out of the pacing for its claim's failed launches
	// is on that claim's view alone. Each read is of this one snapshot.
	paced, err := pacedCatchUps(ctx, tx, records, s.projectToken, s.project, now, s.catchUps)
	if err != nil {
		return api.State{}, nil, err
	}
	var held []supervise.WaitingWake
	if s.wakes != nil {
		held = s.wakes()
	}
	// The slots reading names the cap beside the slots in use, and reads each holder's roles
	// through the statement the tick's own reading reads them through, the one that holds when a
	// suspended or a retired claim stopped and what start of each claim is on its way: each start
	// row the outbox holds that names the claim, and a released pod's wake of it
	// (record.Store.HolderClaims).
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
	// Which arms of the architect-stalled reading hold for each root, read in the same snapshot
	// by the reading the admission pass wakes the controller from (admit's ArchitectStallArms),
	// and served on each root's own view whether or not the controller was told. It is the
	// daemon's judgement as strandedClaims is, over records internal/projection may not read, so
	// it is put on the views here, beside that report, rather than judged a second time anywhere.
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
	// The standing hold of each issue's pod, read from pod_holds in the same snapshot, one
	// statement for the whole project. The idle rule writes it to that table alone, so this is the
	// one surface that says why a quiet pod still runs. pod_holds is
	// keyed on the claim token's spelling of the project, as the idle pass writes it
	// (releaseUnownedPods says why the two spellings differ).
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
	// The records of each issue's pods that no path could read, read from their two tables in the
	// same snapshot, two statements for the whole project: each observation with the record of its
	// notices and each person's confirmation, which the idle rule and the update round write and
	// nothing deletes. They are keyed on the claim token's spelling of the project, as pod_holds is.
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
	// The reviews the daemon submitted for each shown issue's claims (record.SubmittedReview), one
	// statement for them all, so an issue's entry here equals its record (Record).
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
	// The project's pause, read through tx as every other durable fact here (api.PauseStateTx):
	// `paused` with the roles it waits on and the rows it holds while the project is paused, and
	// `lastPause` while it runs after a pause has ended.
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
		// The repositories the block lists are those of the live records this same transaction
		// reads, so the list and the issues the body shows agree by construction rather than
		// trailing a record committed since the refresher's last read of the records.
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
	// The project's newest release, read in the same snapshot as every other durable fact here,
	// so the body shows the release as its own GET answers it at that moment (a released daemon
	// still serves its API, and the state shows the release and its result).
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
	// The records of key's pods that no path could read, from their two tables in the same
	// snapshot, as State reads the project's: an issue with none carries none.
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

// recordIssues is the issues whose every claim one issue's record reads (store.RecordClaimsTx):
// key itself and, where its tree's root is one of live, each issue of this project in that tree
// that is a member of it (record.TreeMember), which its quiet measure counts. A done child is no
// member, so another issue's record reads none of its claims; its own record names its key.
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

// placingClaims is the claims that place caller, read in tx: those of its pod's issue in any state
// for an issue pod, the controller's claim for the controller's pod, and none for no caller or a
// pod of neither kind (api's placingClaims, read in the record's own snapshot).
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
	// The observed view's admission block is the full state's (api.ObservedState), the P0 bound in
	// force included, and its slots reading alone left out: only the full state serves that.
	if observed.Admission.P0Bound, err = s.p0BoundView(ctx, tx); err != nil {
		return api.State{}, nil, err
	}
	if observed.Admission.Flow, err = s.flowState(ctx, tx, now); err != nil {
		return api.State{}, nil, err
	}
	return observed, claims, nil
}

// p0BoundView is the P0 bound in force both views of the state serve under `admission`, read
// through tx as every admission pass reads it (api.P0BoundStateTx). The route reads it beside the
// admission judgement, so it is no part of the block a state event carries (record.AdmissionBlock).
func (s *source) p0BoundView(ctx context.Context, tx pgx.Tx) (*api.P0BoundView, error) {
	bound, err := api.P0BoundStateTx(ctx, tx, s.project, s.p0Bound)
	if err != nil {
		return nil, err
	}
	return &bound, nil
}

// daemonInfo is the daemon block both views of the state serve (api.DaemonInfo), from what each
// read in its snapshot: the store's schema version, the project's boots and the state publication.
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

// repositoryCachesOf is rt's repository caches when rt is the Sandbox runtime, the one runtime that
// keeps them, and nil under any other.
func repositoryCachesOf(rt runtime.Runtime) func() []sandbox.CacheStatus {
	if keeper, ok := rt.(*sandbox.Runtime); ok {
		return keeper.RepositoryCaches
	}
	return nil
}

// dispatchTokensOf is rt's counts of the Dispatch tokens its launches hand out
// (sandbox.Runtime.DispatchTokens) when the deployment runs under dispatch_token_broker and rt is
// the Sandbox runtime, the one runtime the loader takes that setting under, and nil otherwise, as
// repositoryCachesOf is: a deployment without the setting serves no `dispatchCredential`.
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
