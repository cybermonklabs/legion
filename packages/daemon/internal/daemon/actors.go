package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/actortoken"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/actorstart"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/sandboxmove"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/stream/transport"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The worker image's legion and gh, which every role's start in an actor runs.
const (
	workerLegion = "/opt/legion/bin/legion"
	workerGH     = "/usr/local/bin/gh"
)

// actorReplayBound bounds the finish of each transition an earlier daemon recorded, at the actor runtime's build.
const actorReplayBound = time.Minute

// actorReads are what the actor runtime reads at boot, before the store opens: the verifier of
// each launcher's actor token and what every role's start is told.
type actorReads struct {
	block     *config.Actors
	verifier  *actortoken.Verifier
	start     actorstart.Input
	operators *actorOperators // the operator route's admission and a rescue's; nil when the block names none
	gitCA     []byte          // the git origin's CA bundle from the launch secrets, which the reader of origin's refs trusts
	// move is the old cluster of runtime.actors.move_from; nil when the block names none.
	move *sandboxmove.Kubernetes
}

// readActors reads the `runtime: actors:` block into what the runtime needs at its build.
func readActors(cfg config.Config) (actorReads, error) {
	block := cfg.Runtime.Actors
	if block == nil {
		return actorReads{}, errors.New("runtime actors names no runtime.actors block")
	}
	issuers := make([]actortoken.Issuer, len(block.ActorTokenIssuers))
	for i, issuer := range block.ActorTokenIssuers {
		issuers[i] = actortoken.Issuer{URL: issuer.URL, CAFile: issuer.CAFile}
	}
	verifier, err := actortoken.New(issuers)
	if err != nil {
		return actorReads{}, fmt.Errorf("runtime.actors.actor_token_issuers: %w", err)
	}
	operators, err := readActorOperators(block.Operators)
	if err != nil {
		return actorReads{}, err
	}
	start := actorStartInput(cfg, block)
	if start.OMPModels, err = readActorModelRoutes(block); err != nil {
		return actorReads{}, err
	}
	return actorReads{block: block, verifier: verifier, start: start, operators: operators}, nil
}

// readActorModelRoutes reads the operator's Oh My Pi model-routes file that the block names, which
// each Oh My Pi start in an actor copies. Config refuses an actors block that names none; a block
// built in code with none gets none, and its Oh My Pi starts write no models.yml.
func readActorModelRoutes(block *config.Actors) (actorstart.OMPModels, error) {
	if block.ModelRoutesFile == "" {
		return actorstart.OMPModels{}, nil
	}
	data, err := os.ReadFile(block.ModelRoutesFile)
	if err != nil {
		return actorstart.OMPModels{}, fmt.Errorf("runtime.actors.model_routes_file: %w", err)
	}
	models, err := actorstart.ParseOMPModels(data, block.Egress.ModelGateway.Origin())
	if err != nil {
		return actorstart.OMPModels{}, fmt.Errorf("runtime.actors.model_routes_file %s: %w", block.ModelRoutesFile, err)
	}
	return models, nil
}

// actorStartInput is what every role's start in an actor is told, from the daemon's config; the
// runtime fills each start's spec, actor, workspace and session. The operator's variables are the
// block's env, by name, as a pod's are its pod.env. Each role enrolls with Cipher, the secrets broker
// at the block's egress.cipher_api, and keeps its broker key where a pod's enrolled role keeps it.
// The addresses a role is told are the ones an actor reaches through the egress gateway, from the
// block: the daemon's config names the daemon's own addresses (daemon_url, envoy_url, nats_urls,
// dispatch_url), which are cluster-local and which no actor reaches.
func actorStartInput(cfg config.Config, block *config.Actors) actorstart.Input {
	operator := make([]string, 0, len(block.Env))
	for _, name := range slices.Sorted(maps.Keys(block.Env)) {
		operator = append(operator, name+"="+block.Env[name])
	}
	return actorstart.Input{
		Connect:               actorWorkerStream(block),
		Legion:                workerLegion,
		GH:                    workerGH,
		BootTimeout:           cfg.WorkerBootTimeout,
		RegistrationIntervals: cfg.WorkerBootRegistrationDeadlineIntervals,
		DaemonURL:             actorDaemonURL(block),
		EnvoyURL:              block.Egress.EnvoyListener.Origin(),
		NATSURLs:              []string{"wss://" + block.Egress.EnvoyWSS.String()},
		DispatchURL:           block.Egress.Dispatch.Origin(),
		LeakCheck:             cfg.LeakCheck,
		AgentSecretsURL:       block.CipherAudience(),
		AgentSecretsKeyDir:    launcher.FixedRoot + "/" + launcher.RoleAgentSecretsDir,
		DispatchBroker:        cfg.DispatchTokenBroker,
		OMPRules:              true,
		ModelToken:            actorstart.ModelToken{Route: block.TokenRoutes.ModelGateway},
		StreamCAFile:          block.WorkerStreamCAFile,
		SessionDSNFile:        block.SessionDSNFile,
		Operator:              operator,
		RoleConfigFiles:       cfg.RoleConfigFiles,
		Codex:                 actorstart.Codex{BaseURL: block.Env[runtime.CodexURLVariable], Model: block.Env[runtime.CodexModelVariable]},
	}
}

// actorDaemonURL is the daemon's API as a role in an actor calls it: HTTPS to the worker stream's
// DNS name, which the egress gateway passes through to the daemon's API server, where the daemon
// serves its API and its worker stream on one TLS listener. A role's clients trust the system's
// roots, so the certificate at that name must chain to them.
func actorDaemonURL(block *config.Actors) string {
	return "https://" + block.WorkerStreamHost
}

// actorRolesDaemonURL is the daemon's API as roles in actors call it, or empty when the daemon runs
// no actors: the API takes an agent's proof signed for it as for the daemon's own address.
func actorRolesDaemonURL(cfg config.Config) string {
	if cfg.Runtime.Name != config.RuntimeActors || cfg.Runtime.Actors == nil {
		return ""
	}
	return actorDaemonURL(cfg.Runtime.Actors)
}

// actorWorkerStream is the worker stream's address as an actor dials it: WSS to the stream's DNS
// name, at the TLS port the egress gateway passes through.
func actorWorkerStream(block *config.Actors) string {
	return "wss://" + net.JoinHostPort(block.WorkerStreamHost, strconv.Itoa(443)) + transport.Path
}

// prepareActors makes the plan run the actor runtime: the factory dials Agent Substrate when the
// supervision opens, and the runtime verifies each launcher's hello on the worker stream. It returns
// the factory, or nil when an override builds the runtime.
func prepareActors(cfg config.Config, o overrides, reads actorReads, log *slog.Logger, p *plan) *actorFactory {
	p.stream = "tcp://" + net.JoinHostPort(cfg.Bind, strconv.Itoa(cfg.WorkerStreamPort))
	if o.runtime != nil {
		p.newRuntime, p.probe = o.runtime, o.probe
		return nil
	}
	p.actorOperators = reads.operators
	p.releaseMove = &releaseMove{}
	factory := &actorFactory{cfg: cfg, reads: reads, project: p.project, log: log, ownJob: p.ownJobPods, serving: p.repositories.serving,
		githubAPI: o.githubAPI, served: p.repositories.servesRepository, installed: p.installed, left: p.left, launchReads: p.launchReads,
		moveRead: p.releaseMove}
	p.setAgentRuns = func(runs *taskwayRuns) {
		factory.agentRuns = nil
		if runs != nil {
			factory.agentRuns = runs
		}
	}
	p.newRuntime = factory.build
	return factory
}

// actorFactory builds the actor runtime when the supervision opens.
type actorFactory struct {
	cfg         config.Config
	reads       actorReads
	project     string // the daemon's project token, which MergedHeads reads the project by
	log         *slog.Logger
	agentRuns   *taskwayRuns
	ownJob      *ownJobPods // the daemon's one read of own-job waits, which holds an actor from a suspend
	serving     func(ghrepo.Repository) ghrepo.Repository
	tokens      actors.ProvisionTokens
	originTips  workspace.OriginTips
	githubAPI   string
	leakCheck   actors.LeakCheckReader
	served      func(ghrepo.Repository) bool
	installed   *appauth.Installed
	left        *appauth.LeftOut
	launchReads *appauth.LaunchReads
	github      actors.GitHubCredentials
	roleApps    appauth.RoleApps
	move        *actorMove   // the move of the project's old Sandboxes; nil when the block names no move_from
	moveRead    *releaseMove // the move `legion project move` reads
}

type actorGitHub struct {
	bundles    func() *appauth.Bundles
	controller runtime.ControllerCredential
	repository appauth.RepositoryCredential
}

func (g actorGitHub) Role(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
	return g.bundles().Bundle(ctx, issue, role, repo)
}

func (g actorGitHub) Controller(ctx context.Context, defaultOwner string) (ghconfig.Bundle, error) {
	return g.controller(ctx, defaultOwner)
}

func (g actorGitHub) Repository(ctx context.Context, role runtime.TaskGitHubRole, repo ghrepo.Repository) (ghconfig.Bundle, error) {
	return g.repository(ctx, appauth.RepositoryLeaseRole{App: appauth.AppRole(role.App), Profile: role.Profile}, repo)
}

func (g actorGitHub) OutsideTask(ctx context.Context, loc runtime.Locator) (*appauth.OutsideTaskLease, error) {
	return g.bundles().ReadOutsideTask(ctx, loc)
}

func (g actorGitHub) OutsideTaskBundle(ctx context.Context, lease appauth.OutsideTaskLease) (ghconfig.Bundle, error) {
	return g.bundles().OutsideTaskBundle(ctx, lease)
}

func (f *actorFactory) build(ctx context.Context, listener *stream.Listener, _ string, apps appauth.Source, roleApps appauth.RoleApps,
	_ func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, _ func() []ghrepo.Repository,
	_ func() bool) (runtime.Runtime, error) {
	client, conn, err := substrate.DialControl(substrate.Control{Origin: f.reads.block.APIAddress, TokenFile: f.reads.block.APITokenFile})
	if err != nil {
		return nil, fmt.Errorf("dial Agent Substrate at runtime.actors.api_address %s: %w", f.reads.block.APIAddress, err)
	}
	go func() {
		<-ctx.Done()
		_ = conn.Close()
	}()
	f.roleApps = roleApps
	if apps != nil {
		if err := f.implementLeases(apps); err != nil {
			return nil, err
		}
		f.leakCheck = leakCheckSource(apps, f.githubAPI, f.cfg.LeakCheck)
		renames := f.cfg.RepositoryRenames
		f.github = actorGitHub{
			bundles:    appauth.GitHubBundles(apps, f.served, renames, f.installed, f.left, roleApps, f.log),
			controller: f.launchReads.ControllerCredential(apps, f.served, renames, f.installed, f.left, f.log),
			repository: appauth.GitHubRepositoryCredential(apps, f.serving),
		}
	}
	if err := refuseUnfinishedMove(ctx, st, f.cfg.Project, f.reads.block); err != nil {
		return nil, err
	}
	if f.reads.move != nil {
		if f.move, err = newActorMove(f.cfg, f.reads.move, st, f.tokens, f.log); err != nil {
			return nil, fmt.Errorf("%s: %w", actorMoveKey, err)
		}
		f.moveRead.set(f.move.mover, nil)
	}
	alerts, err := alertRouteFromEnvironment(ctx, f.log, f.cfg.Project)
	if err != nil {
		return nil, err
	}
	rt, err := f.runtime(client, st, alerts)
	if err != nil {
		return nil, err
	}
	listener.SetLauncherResolver(rt.LauncherResolver())
	// After the resolver: a resume that an earlier daemon recorded ends once the actor's launcher connects. A
	// transition left is logged, and the actor's next step finishes it.
	_ = rt.ReplayTransitions(ctx, actorReplayBound)
	if f.move != nil {
		go f.move.sweep(ctx)
	}
	return rt, nil
}

// implementLeases gives the runtime what the implement App's read leases serve, as the Agent
// Sandbox runtime's implementLeases does: the token each issue actor's workspace provision clones
// with, and the reader of origin's refs, with which a workspace read leaves out what origin holds.
func (f *actorFactory) implementLeases(apps appauth.Tokens) error {
	tokens := newImplementTokens(apps, f.serving)
	originTips, err := workspace.NewOriginTips(procgroup.NoReaper, workspace.GitOrigin{Base: f.cfg.GitOrigin.Base}, f.reads.gitCA, tokens.Token)
	if err != nil {
		return fmt.Errorf("the reader of origin's refs: %w", err)
	}
	f.tokens, f.originTips = tokens, originTips
	return nil
}

// runtime is the actor runtime over the Agent Substrate client and the daemon's store.
func (f *actorFactory) runtime(client substrate.Client, st *store.Store, alerts actors.AlertSender) (*actors.Runtime, error) {
	return actors.New(f.options(client, st, alerts))
}

// options are the actor runtime's options over the Agent Substrate client and the daemon's store.
func (f *actorFactory) options(client substrate.Client, st *store.Store, alerts actors.AlertSender) actors.Options {
	opts := actors.Options{
		Project:   f.cfg.Project,
		Substrate: client,
		Owners:    actorOwners{st: st, project: f.cfg.Project},
		Verifier:  f.reads.verifier,
		Actors:    f.reads.block,
		Start:     f.reads.start,
		StopGrace: f.cfg.WorkerStopTimeout,
		MergedHeads: func(ctx context.Context, issue string) ([]string, error) {
			return st.MergedHeads(ctx, f.project, issue)
		},
		OwnJobWaits:       f.ownJob.holds,
		Alerts:            alerts,
		ProbeInterval:     f.cfg.ProbeInterval,
		Log:               f.log,
		Tokens:            f.tokens,
		OriginTips:        f.originTips,
		LeakCheck:         f.leakCheck,
		GitHub:            f.github,
		RepositoryRenames: f.cfg.RepositoryRenames,
		PlanAgents: func(ctx context.Context, issue string) (map[claim.Agent]claim.Role, error) {
			return st.PlanAgents(ctx, f.project, issue)
		},
		HeldSlots: func(ctx context.Context, issue string) (map[claim.Agent]claim.Role, error) {
			claims, err := st.IssueClaims(ctx, f.project, issue)
			if err != nil {
				return nil, err
			}
			return heldSlots(claims), nil
		},
		TaskBranches: func(ctx context.Context, issue string) ([]string, error) {
			return st.RunningTaskBranches(ctx, f.project, issue)
		},
		ClaimProcess: func(ctx context.Context, token claim.Token) (actors.StoredProcess, bool, error) {
			return storedProcess(st.ReadClaim(ctx, token))
		},
		RoleApps: f.roleApps,
	}
	if f.agentRuns != nil {
		opts.AgentRuns = f.agentRuns
	}
	if f.reads.operators != nil {
		opts.Rescue = f.reads.operators.rescue
	}
	if f.move != nil {
		opts.MoveIn = f.move
	}
	return opts
}

func heldSlots(claims []supervise.Claim) map[claim.Agent]claim.Role {
	held := map[claim.Agent]claim.Role{}
	for _, c := range claims {
		if slot, ok := c.Token.Slot(); ok && c.Role != "" && !supervise.ClaimOver(&c) {
			held[slot] = c.Role
		}
	}
	return held
}

func storedProcess(c supervise.Claim, found bool, err error) (actors.StoredProcess, bool, error) {
	if err != nil || !found || c.Locator == nil || !c.ProcessEndedAt().IsZero() {
		return actors.StoredProcess{}, false, err
	}
	process := actors.StoredProcess{Locator: *c.Locator, Role: c.Role}
	if c.WorkingRepository != nil {
		process.Repository = *c.WorkingRepository
	}
	return process, true, nil
}

// actorOwners is the actor runtime's owner store over the daemon's store: the records of the
// daemon's project, keyed by the project in capitals as issues.project holds it, which is also the
// key of the project's controller.
type actorOwners struct {
	st      *store.Store
	project string
}

var _ actors.Owners = actorOwners{}

// OweResume writes a wake of the quiet key, an issue or the controller's claim token, into the live owner record of its
// actor in the wake's transaction tx, and answers whether the record owes the actor's resume now
// (store.OweActorResume).
func (a actorOwners) OweResume(ctx context.Context, tx pgx.Tx, key string) (bool, error) {
	kind, owner := store.ActorOwnerIssue, key
	if claim.Token(key).IsController() {
		kind, owner = store.ActorOwnerController, a.project
	}
	return a.st.OweActorResume(ctx, tx, a.project, kind, owner)
}

func (a actorOwners) Reserve(ctx context.Context, owner actors.Owner) (actors.Owner, bool, error) {
	reserved, inserted, err := a.st.ReserveActorOwner(ctx, store.ActorOwner{
		Atespace: owner.Atespace, Name: owner.Name, Project: a.project, Kind: store.ActorOwnerKind(owner.Kind), Key: owner.Key,
		CreateRequestID: owner.RequestID,
		ActorOwnerState: store.ActorOwnerState{Template: owner.Template, IntendedState: store.ActorRunning},
	})
	if err != nil {
		return actors.Owner{}, false, ownerError(err)
	}
	return ownerOf(reserved), inserted, nil
}

func (a actorOwners) Bind(ctx context.Context, atespace, name, uid string) (actors.Owner, error) {
	bound, err := a.st.BindActorUID(ctx, a.project, atespace, name, uid)
	if err != nil {
		return actors.Owner{}, ownerError(err)
	}
	return ownerOf(bound), nil
}

func (a actorOwners) ByUID(ctx context.Context, uid string) (actors.Owner, bool, error) {
	found, ok, err := a.st.ActorOwnerByUID(ctx, a.project, uid)
	if err != nil || !ok || found.DeletedAt != nil {
		return actors.Owner{}, false, ownerError(err)
	}
	return ownerOf(found), true, nil
}

func (a actorOwners) Live(ctx context.Context, kind actors.OwnerKind, key string) (actors.Owner, bool, error) {
	found, ok, err := a.st.LiveActorOwner(ctx, a.project, store.ActorOwnerKind(kind), key)
	if err != nil || !ok {
		return actors.Owner{}, false, ownerError(err)
	}
	return ownerOf(found), true, nil
}

func (a actorOwners) List(ctx context.Context) ([]actors.Owner, error) {
	found, err := a.st.ActorOwners(ctx, a.project)
	return ownersOf(found), ownerError(err)
}

func (a actorOwners) Tree(ctx context.Context, tree string) ([]actors.Owner, error) {
	found, err := a.st.TreeActorOwners(ctx, a.project, tree)
	return ownersOf(found), ownerError(err)
}

func (a actorOwners) MarkDeleting(ctx context.Context, uid string, revision int64, reason actors.DeleteReason) (actors.Owner, error) {
	changed, err := a.st.ChangeActorOwner(ctx, a.project, uid, revision, func(state store.ActorOwnerState) (store.ActorOwnerState, error) {
		state.IntendedState, state.DeleteReason = store.ActorDeleted, store.ActorDeleteReason(reason)
		return state, nil
	})
	if err != nil {
		return actors.Owner{}, ownerError(err)
	}
	return ownerOf(changed), nil
}

// MarkDeleted closes the record for reason. The store closes a record for the reason it holds, which
// no write changes once it is intended deleted, so the reason is read first and a record that holds
// another one is left as it is.
func (a actorOwners) MarkDeleted(ctx context.Context, uid string, reason actors.DeleteReason) (actors.Owner, error) {
	found, ok, err := a.st.ActorOwnerByUID(ctx, a.project, uid)
	switch {
	case err != nil:
		return actors.Owner{}, ownerError(err)
	case !ok:
		return actors.Owner{}, fmt.Errorf("close the record of actor %s: %w", uid, actors.ErrNoOwner)
	case found.IntendedState != store.ActorDeleted:
		return actors.Owner{}, fmt.Errorf("close the record of actor %s: %w", uid, actors.ErrNotDeleting)
	case found.DeleteReason != store.ActorDeleteReason(reason):
		return actors.Owner{}, fmt.Errorf("close the record of actor %s for %q: %w: it holds %q", uid, reason, actors.ErrDeleteReason, found.DeleteReason)
	}
	closed, err := a.st.MarkActorDeleted(ctx, a.project, uid)
	if err != nil {
		return actors.Owner{}, ownerError(err)
	}
	return ownerOf(closed), nil
}

// RecordActor writes what the record is to hold of the actor's lifecycle responses, at revision: its activation, the
// names of its volumes and the WorkerPool of its last worker.
func (a actorOwners) RecordActor(ctx context.Context, uid string, revision int64, answer actors.Answer) (actors.Owner, error) {
	changed, err := a.st.ChangeActorOwner(ctx, a.project, uid, revision, func(state store.ActorOwnerState) (store.ActorOwnerState, error) {
		state.ActivationUID, state.Volumes, state.WorkerPool = answer.Activation, slices.Clone(answer.Volumes), answer.WorkerPool
		return state, nil
	})
	if err != nil {
		return actors.Owner{}, ownerError(err)
	}
	return ownerOf(changed), nil
}

func (a actorOwners) CloseUnbound(ctx context.Context, atespace, name string) (actors.Owner, error) {
	closed, err := a.st.CloseUnboundActorOwner(ctx, a.project, atespace, name)
	if err != nil {
		return actors.Owner{}, ownerError(err)
	}
	return ownerOf(closed), nil
}

func ownerOf(o store.ActorOwner) actors.Owner {
	reason := actors.DeleteReason("")
	if o.IntendedState == store.ActorDeleted {
		reason = actors.DeleteReason(o.DeleteReason)
	}
	return actors.Owner{
		Atespace: o.Atespace, Name: o.Name, UID: o.UID, RequestID: o.CreateRequestID, Kind: actors.OwnerKind(o.Kind), Key: o.Key,
		Template: o.Template, Activation: o.ActivationUID, Volumes: slices.Clone(o.Volumes), WorkerPool: o.WorkerPool,
		DeleteReason: reason, Revision: o.Revision, CreatedAt: o.CreatedAt,
	}
}

func ownersOf(found []store.ActorOwner) []actors.Owner {
	if found == nil {
		return nil
	}
	out := make([]actors.Owner, len(found))
	for i, o := range found {
		out[i] = ownerOf(o)
	}
	return out
}

// ownerStoreErrors maps each refusal of the store onto the actor runtime's, which the runtime
// reads with errors.Is; the store's error stays in the chain.
var ownerStoreErrors = []struct{ store, actors error }{
	{store.ErrNoActorOwner, actors.ErrNoOwner},
	{store.ErrActorNameTaken, actors.ErrNameTaken},
	{store.ErrActorOwnerDeleting, actors.ErrOwnerDeleting},
	{store.ErrActorIssueNotInProject, actors.ErrIssueNotInProject},
	{store.ErrActorUIDBound, actors.ErrUIDBound},
	{store.ErrActorUIDTaken, actors.ErrUIDTaken},
	{store.ErrActorOwnerChanged, actors.ErrOwnerChanged},
	{store.ErrActorDeleted, actors.ErrOwnerClosed},
	{store.ErrActorDeleteReason, actors.ErrDeleteReason},
	{store.ErrActorNotIntendedDeleted, actors.ErrNotDeleting},
}

func ownerError(err error) error {
	if err == nil {
		return nil
	}
	for _, m := range ownerStoreErrors {
		if errors.Is(err, m.store) {
			return fmt.Errorf("%w: %w", m.actors, err)
		}
	}
	return err
}
