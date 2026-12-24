// Package actors runs Legion roles in one Agent Substrate actor per owner.
package actors

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ownergauge"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const reconcileInterval = 30 * time.Second

const (
	phaseCreate   = "create"
	phasePolicy   = "policy"
	phaseActivate = "activate"
	phaseToken    = "token"
	phaseStart    = "start"
	phaseDelete   = "delete"
)

type Options struct {
	Config          config.Actors
	Project         string
	Client          ateapi.ControlClient
	Store           *store.Store
	WriteStartToken StartTokens
	Log             *slog.Logger
	RoleList        func(store.ActorOwnerRecord) []claim.Role
	BuildStart      func(context.Context, store.ActorOwnerRecord, runtime.SpawnSpec) (shimwire.LauncherStart, error)
	PrepareRole     func(context.Context, store.ActorOwnerRecord, runtime.SpawnSpec, *shimwire.LauncherStart) error
	ResolveLauncher func(context.Context, shimwire.LauncherHello) (store.ActorOwnerRecord, error)
	LauncherDrain   func(store.ActorOwnerRecord)
	Reconcile       func(context.Context, *Runtime, store.ActorOwnerRecord, *ateapi.Actor) (handled bool, err error)
	Ran             func(string)
	ProjectHeld     func() bool
}

type Runtime struct {
	client                 ateapi.ControlClient
	store                  *store.Store
	log                    *slog.Logger
	project, atespace      string
	opts                   Options
	launchers              launcherRegistry
	afterActorSuspend      func(context.Context, store.ActorOwnerRecord) error
	restartActorRoles      func(context.Context, store.ActorOwnerRecord) error
	bootstrap              *ActorBootstrap
	controllerStopEvidence func(context.Context, Execution) (StopConfirmation, error)

	mu       sync.Mutex
	turns    map[store.ActorOwnerKey]*actorTurn
	locators map[claim.Token]runtime.Locator
}

type actorTurn struct {
	token chan struct{}
	users int
}

func New(opts Options) (*Runtime, error) {
	if err := opts.Config.Validate(); err != nil {
		return nil, err
	}
	if opts.Project == "" || opts.Config.Atespace != "legion-"+opts.Project || opts.Client == nil || opts.Store == nil ||
		opts.WriteStartToken == nil || opts.RoleList == nil || opts.BuildStart == nil {
		return nil, errors.New("actor runtime needs the project's atespace, API client, owner store, start-token Job, roles and launcher command")
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.Ran == nil {
		opts.Ran = ownergauge.Ran
	}
	return &Runtime{client: opts.Client, store: opts.Store, project: opts.Project, atespace: opts.Config.Atespace,
		log: opts.Log, opts: opts, turns: make(map[store.ActorOwnerKey]*actorTurn)}, nil
}

func (r *Runtime) QuietMinutes() int { return r.opts.Config.QuietMinutes }

func (r *Runtime) ActorOwner(ctx context.Context, key store.ActorOwnerKey) (store.ActorOwnerRecord, error) {
	if key.Project != r.project {
		return store.ActorOwnerRecord{}, errors.New("actor owner key belongs to another project")
	}
	return r.store.ActorOwner(ctx, key)
}

func (r *Runtime) UpdateActorOwner(ctx context.Context, write func(context.Context, pgx.Tx) error) error {
	return store.Transact(ctx, r.store.Pool(), write)
}

// WithActor serializes lifecycle calls within the project's daemon. The
// daemon's existing PostgreSQL project hold excludes a second daemon.
func (r *Runtime) WithActor(ctx context.Context, key store.ActorOwnerKey, fn func(context.Context) error) error {
	if key.Project != r.project {
		return errors.New("actor owner key belongs to another project")
	}
	r.mu.Lock()
	turn := r.turns[key]
	if turn == nil {
		turn = &actorTurn{token: make(chan struct{}, 1)}
		r.turns[key] = turn
	}
	turn.users++
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		turn.users--
		if turn.users == 0 {
			delete(r.turns, key)
		}
	}()
	select {
	case turn.token <- struct{}{}:
		defer func() { <-turn.token }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn(ctx)
}
func (r *Runtime) issueKey(issue string) store.ActorOwnerKey {
	return store.ActorOwnerKey{Project: r.project, Kind: "issue", Key: issue}
}

func (r *Runtime) resolveOwnerKey(token claim.Token) (store.ActorOwnerKey, error) {
	if token.IsController() {
		if token != claim.ControllerToken(r.project) {
			return store.ActorOwnerKey{}, errors.New("controller claim belongs to another project")
		}
		return r.ControllerKey(), nil
	}
	issue, _, ok := token.Cut()
	if !ok {
		return store.ActorOwnerKey{}, fmt.Errorf("claim %s does not identify an issue", token)
	}
	return r.issueKey(issue), nil
}

func (r *Runtime) reserve(ctx context.Context, key store.ActorOwnerKey, tree string) (store.ActorOwnerRecord, error) {
	row, err := r.ActorOwner(ctx, key)
	if !errors.Is(err, pgx.ErrNoRows) {
		return row, err
	}
	name, err := uuid.NewRandom()
	if err != nil {
		return row, err
	}
	return r.store.ReserveActorOwner(ctx, store.ActorOwnerRecord{Key: key, Tree: tree, Atespace: r.atespace, ActorName: name.String(),
		IntendedState: "running", TransitionID: name.String(), Phase: phaseCreate, RecoveryGeneration: 1, LauncherGeneration: 1})
}

func (r *Runtime) advanceStart(ctx context.Context, row store.ActorOwnerRecord) (store.ActorOwnerRecord, error) {
	for {
		next := row
		switch row.Phase {
		case phaseCreate:
			actor, err := r.createReservedActor(ctx, row)
			if err != nil {
				return row, err
			}
			next.ActorUID, next.Phase = actor.GetMetadata().GetUid(), phasePolicy
		case phasePolicy:
			if err := r.writePolicy(ctx, row); err != nil {
				return row, err
			}
			next.Phase = phaseActivate
		case phaseActivate:
			if row.MaintenanceOperation != nil || (r.opts.ProjectHeld != nil && r.opts.ProjectHeld()) {
				return row, errors.New("actor activation is held")
			}
			a, err := r.GetActor(ctx, row)
			if err != nil {
				return row, err
			}
			if a.GetStatus().GetState() != ateapi.ActorState_ACTOR_STATE_RUNNING {
				if err := r.ResumeActor(ctx, row); err != nil {
					return row, err
				}
			}
			// PID 1 waits for the start token; first activation provisions the
			// ExternalVolume before the issuer can identify its exact claim.
			next.Phase = phaseToken
		case phaseToken:
			actor, err := r.GetActor(ctx, row)
			if err != nil {
				return row, err
			}
			if actor.GetStatus().GetState() != ateapi.ActorState_ACTOR_STATE_RUNNING || len(row.StartTokenHash) != 0 {
				return row, errors.New("the held launcher is not waiting for its first token")
			}
			var secret [32]byte
			if _, err := rand.Read(secret[:]); err != nil {
				return row, err
			}
			token := base64.RawURLEncoding.EncodeToString(secret[:])
			hash, err := r.opts.WriteStartToken.Write(ctx, actor, token)
			if err != nil {
				return row, err
			}
			next.StartTokenHash, next.Phase = hash[:], phaseStart
		case phaseStart:
			if row.MaintenanceOperation != nil {
				return row, errors.New("actor activation held for maintenance")
			}
			if err := r.opts.WriteStartToken.RemoveJob(ctx, row.ActorUID); err != nil {
				return row, err
			}
			next.Phase, next.TransitionID = "", ""
		default:
			return row, nil
		}
		if err := r.store.ChangeActorOwner(ctx, row, next); err != nil {
			return row, err
		}
		next.Revision++
		row = next
	}
}

func (r *Runtime) createReservedActor(ctx context.Context, row store.ActorOwnerRecord) (*ateapi.Actor, error) {
	ref, err := r.ref(row, false)
	if err != nil {
		return nil, err
	}
	template := r.opts.Config.IssueTemplate
	if row.Key.Kind == "controller" {
		template = r.opts.Config.ControllerTemplate
	}
	ctx, cancel := lifecycleContext(ctx)
	defer cancel()
	actor, err := r.client.CreateActor(ctx, &ateapi.CreateActorRequest{Actor: &ateapi.Actor{
		Metadata:      &ateapi.ResourceMetadata{Atespace: ref.Atespace, Name: ref.Name},
		ActorTemplate: &ateapi.ObjectRef{Atespace: ref.Atespace, Name: template},
	}})
	if status.Code(err) == codes.AlreadyExists {
		// Only the UUID allocated by this durable reservation can be taken back.
		actor, err = r.client.GetActor(ctx, &ateapi.GetActorRequest{Actor: ref})
	}
	if err != nil {
		return nil, err
	}
	m, t := actor.GetMetadata(), actor.GetActorTemplate()
	if m.GetUid() == "" || m.GetName() != ref.Name || m.GetAtespace() != ref.Atespace || t.GetName() != template || t.GetAtespace() != ref.Atespace {
		return nil, errors.New("Agent Substrate did not return the reserved actor and template")
	}
	return actor, nil
}

func (r *Runtime) writePolicy(ctx context.Context, row store.ActorOwnerRecord) error {
	if _, err := r.GetActor(ctx, row); err != nil {
		return err
	}
	ref, err := r.ref(row, true)
	if err != nil {
		return err
	}
	policy := EgressPolicy(r.opts.Config, ref)
	old, err := r.client.GetActorEgressPolicy(ctx, &ateapi.GetActorEgressPolicyRequest{Actor: ref, Name: "default"})
	if status.Code(err) == codes.NotFound {
		_, err = r.client.CreateActorEgressPolicy(ctx, &ateapi.CreateActorEgressPolicyRequest{Actor: ref, EgressPolicy: policy})
		return err
	}
	if err != nil {
		return err
	}
	policy.Metadata.Uid, policy.Metadata.Version = old.GetMetadata().GetUid(), old.GetMetadata().GetVersion()
	_, err = r.client.UpdateActorEgressPolicy(ctx, &ateapi.UpdateActorEgressPolicyRequest{Actor: ref, EgressPolicy: policy})
	return err
}

// ReconcileOnce reads every held actor, even when it has no work. A failed
// pass leaves the gauge unchanged and each unfinished transition durable.
func (r *Runtime) ReconcileOnce(ctx context.Context) error {
	rows, err := r.store.ActorOwners(ctx, r.project)
	if err != nil {
		return err
	}
	var failed error
	if r.bootstrap != nil {
		failed = store.ActorLauncherProofs{Store: r.store}.Sweep(ctx)
	}
	for _, row := range rows {
		if r.bootstrap != nil {
			if err := r.bootstrap.Reconcile(ctx, row.Key); err != nil {
				failed = errors.Join(failed, err)
				continue
			}
		}
		handled, err := r.ReconcileSuspend(ctx, row.Key)
		if handled || err != nil {
			failed = errors.Join(failed, err)
			continue
		}
		if err := r.WithActor(ctx, row.Key, func(ctx context.Context) error {
			current, err := r.ActorOwner(ctx, row.Key)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			return r.reconcileHeld(ctx, current)
		}); err != nil {
			failed = errors.Join(failed, fmt.Errorf("reconcile actor of %s: %w", row.Key.Key, err))
		}
	}
	if failed == nil {
		r.opts.Ran("resume")
	}
	return failed
}

func (r *Runtime) reconcileHeld(ctx context.Context, row store.ActorOwnerRecord) error {
	if row.Phase == phaseDelete {
		return r.finishDelete(ctx, row)
	}
	if row.Key == r.ControllerKey() {
		_, err := r.reconcileHeldController(ctx, row)
		return err
	}
	if row.ActorUID != "" {
		actor, err := r.GetActor(ctx, row)
		if err != nil {
			return err
		}
		if r.opts.Reconcile != nil {
			handled, err := r.opts.Reconcile(ctx, r, row, actor)
			if handled || err != nil {
				return err
			}
		}
	}
	_, err := r.advanceStart(ctx, row)
	return err
}

func (r *Runtime) Run(ctx context.Context) {
	tick := time.NewTicker(reconcileInterval)
	defer tick.Stop()
	for {
		if err := r.ReconcileOnce(ctx); err != nil && ctx.Err() == nil {
			r.log.Error("actor owner pass failed", "legion.project", r.project, "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
