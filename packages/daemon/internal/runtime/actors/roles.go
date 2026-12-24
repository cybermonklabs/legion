package actors

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var _ runtime.Runtime = (*Runtime)(nil)

func (r *Runtime) ProvisionBound() time.Duration { return 20 * time.Minute }
func (r *Runtime) LaunchBound() time.Duration    { return 2 * time.Minute }
func (r *Runtime) ProvisionsWorkspaces() bool    { return true }

func (r *Runtime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	return r.startRole(ctx, spec)
}

func (r *Runtime) Resume(ctx context.Context, _ *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	return r.startRole(ctx, spec)
}

func (r *Runtime) startRole(ctx context.Context, spec runtime.SpawnSpec) (loc runtime.Locator, err error) {
	key, err := r.resolveOwnerKey(spec.Claim)
	if err != nil {
		return loc, err
	}
	if spec.Project != r.project || (key.Kind == "issue" && key.Key != spec.Issue) || spec.Generation == 0 {
		return loc, errors.New("role launch does not identify this project's claim generation")
	}
	var reserved store.ActorOwnerRecord
	err = r.WithActor(ctx, key, func(ctx context.Context) error {
		if r.opts.ProjectHeld != nil && r.opts.ProjectHeld() {
			return runtime.ErrProjectReleased
		}
		row, err := r.reserve(ctx, key, spec.Tree)
		if err != nil {
			return err
		}
		if !slices.Contains(r.opts.RoleList(row), spec.Role) {
			return fmt.Errorf("actor template has no launcher for role %s", spec.Role)
		}
		reserved, err = r.advanceStart(ctx, row)
		return err
	})
	if err != nil {
		return loc, err
	}
	// Bootstrap must be able to register before it opens the authenticated
	// launcher stream. Wait without holding the actor transition lock.
	launchCtx, cancel := context.WithTimeout(ctx, r.LaunchBound())
	defer cancel()
	launcher, err := r.Launcher(launchCtx, reserved)
	if err != nil {
		return loc, err
	}
	if _, err := launcher.wait(launchCtx, spec.Role); err != nil {
		return loc, err
	}
	err = r.WithActor(launchCtx, key, func(ctx context.Context) error {
		if r.opts.ProjectHeld != nil && r.opts.ProjectHeld() {
			return runtime.ErrProjectReleased
		}
		row, err := r.ActorOwner(ctx, key)
		if err != nil {
			return err
		}
		if row.ActorUID != reserved.ActorUID || row.LauncherGeneration != reserved.LauncherGeneration {
			return store.ErrActorOwnerChanged
		}
		if row.MaintenanceOperation != nil || (row.Phase != "resume-cold" && (row.IntendedState != "running" || row.Phase != "")) {
			return fmt.Errorf("the actor of %s holds role starts in phase %q", key.Key, row.Phase)
		}
		a, err := r.GetActor(ctx, row)
		if err != nil {
			return err
		}
		if a.GetStatus().GetState() != ateapi.ActorState_ACTOR_STATE_RUNNING {
			return fmt.Errorf("the actor of %s does not report running", key.Key)
		}
		start, err := r.opts.BuildStart(ctx, row, spec)
		if err != nil {
			return err
		}
		if start.Generation != spec.Generation {
			return errors.New("launcher command names a different role generation")
		}
		if r.opts.PrepareRole != nil {
			if err := r.opts.PrepareRole(ctx, row, spec, &start); err != nil {
				return err
			}
		}
		result, err := launcher.Start(ctx, spec.Role, start)
		if err != nil {
			return err
		}
		if !result.OK || result.RunningGeneration != spec.Generation {
			return fmt.Errorf("actor launcher refused generation %d: %s", spec.Generation, result.Error)
		}
		loc = runtime.Locator{Runtime: runtime.RuntimeActors, Claim: spec.Claim,
			Incarnation: runtime.ActorIncarnation(row.ActorUID, spec.Generation),
			Actor:       &runtime.ActorLocator{Atespace: row.Atespace, UID: row.ActorUID, Role: spec.Role, RoleGeneration: spec.Generation}}
		return loc.Validate()
	})
	if err == nil {
		r.remember(loc)
	}
	return loc, err
}

func (r *Runtime) located(ctx context.Context, loc runtime.Locator) (store.ActorOwnerRecord, error) {
	if err := loc.Validate(); err != nil {
		return store.ActorOwnerRecord{}, err
	}
	if loc.Actor == nil {
		return store.ActorOwnerRecord{}, errors.New("locator does not name an actor")
	}
	key, err := r.resolveOwnerKey(loc.Claim)
	if err != nil {
		return store.ActorOwnerRecord{}, err
	}
	row, err := r.ActorOwner(ctx, key)
	if err != nil {
		return row, err
	}
	if row.ActorUID != loc.Actor.UID || row.Atespace != loc.Actor.Atespace {
		return row, runtime.ErrLaunchRecordMovedOn
	}
	return row, nil
}

func (r *Runtime) Suspend(ctx context.Context, loc runtime.Locator) error {
	key, err := r.resolveOwnerKey(loc.Claim)
	if err != nil {
		return err
	}
	return r.WithActor(ctx, key, func(ctx context.Context) error {
		row, err := r.located(ctx, loc)
		if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, runtime.ErrLaunchRecordMovedOn) {
			return nil
		}
		if err != nil {
			return err
		}
		launcher, err := r.Launcher(ctx, row)
		if err != nil {
			return err
		}
		gen := loc.Actor.RoleGeneration
		return launcher.Stop(ctx, loc.Actor.Role, shimwire.LauncherStop{ID: "stop-" + strconv.FormatUint(gen, 10), Generation: gen, GraceMs: 10000})
	})
}

func (r *Runtime) Release(ctx context.Context, known runtime.Known) error {
	if err := known.Validate(); err != nil {
		return err
	}
	if known.Locator == nil {
		return nil
	}
	if known.Claim == claim.ControllerToken(r.project) && known.Locator.Actor != nil {
		return r.ReleaseController(ctx, known.Claim, known.Locator.Actor.UID, known.Locator.Actor.RoleGeneration)
	}
	return r.Suspend(ctx, *known.Locator)
}

func (r *Runtime) Probe(ctx context.Context, loc runtime.Locator) (runtime.Observation, error) {
	o := runtime.Observation{Locator: loc, Kind: runtime.Uncertain, At: time.Now()}
	row, err := r.located(ctx, loc)
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, runtime.ErrLaunchRecordMovedOn) {
		o.Kind = runtime.StaleAddress
		return o, nil
	}
	if err != nil {
		return o, err
	}
	o.Frozen = actorFrozen(row)
	a, err := r.GetActor(ctx, row)
	if status.Code(err) == codes.NotFound || status.Code(err) == codes.Aborted {
		o.Kind = runtime.StaleAddress
		return o, nil
	}
	if err != nil {
		return o, err
	}
	if row.IntendedState == "suspended" || row.Phase != "" || a.GetStatus().GetState() != ateapi.ActorState_ACTOR_STATE_RUNNING {
		// Suspend and crash recovery belong to the actor owner. The supervisor
		// must not infer a dead process from an unreachable launcher.
		return o, nil
	}
	launcher, err := r.Launcher(ctx, row)
	if err != nil {
		return o, nil
	}
	state, ok := launcher.State(loc.Actor.Role)
	if !ok {
		return o, nil
	}
	switch {
	case state.Child != nil && state.Child.Generation == loc.Actor.RoleGeneration:
		o.Kind = runtime.Alive
	case state.Child != nil && state.Child.Generation > loc.Actor.RoleGeneration:
		o.Kind = runtime.NotRecordedProcess
	case state.LastExit != nil && state.LastExit.Generation == loc.Actor.RoleGeneration:
		o.Kind = runtime.Gone
	}
	return o, nil
}

func actorFrozen(row store.ActorOwnerRecord) bool {
	if row.IntendedState == "suspended" {
		return true
	}
	switch row.Phase {
	case "suspend-freeze", "suspend-call", "suspended", "suspend-abort", "suspend-reopen", "resume-call", "resume-open", "resume-cold":
		return true
	}
	return false
}

func (r *Runtime) ActorFrozen(ctx context.Context, loc runtime.Locator) (bool, error) {
	row, err := r.located(ctx, loc)
	return err == nil && actorFrozen(row), err
}

func (r *Runtime) ActorThawedAt(ctx context.Context, loc runtime.Locator) (time.Time, error) {
	row, err := r.located(ctx, loc)
	if err != nil || row.ThawedAt == nil {
		return time.Time{}, err
	}
	return *row.ThawedAt, nil
}

func (r *Runtime) remember(loc runtime.Locator) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.locators == nil {
		r.locators = make(map[claim.Token]runtime.Locator)
	}
	if prior := r.locators[loc.Claim]; prior.Actor == nil || prior.Actor.UID != loc.Actor.UID || prior.Actor.RoleGeneration <= loc.Actor.RoleGeneration {
		r.locators[loc.Claim] = loc
	}
}

func (r *Runtime) Observe(ctx context.Context) (<-chan runtime.Observation, error) {
	updates := make(chan runtime.Observation)
	go func() {
		defer close(updates)
		tick := time.NewTicker(reconcileInterval)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			r.mu.Lock()
			locators := make([]runtime.Locator, 0, len(r.locators))
			for _, loc := range r.locators {
				locators = append(locators, loc)
			}
			r.mu.Unlock()
			for _, loc := range locators {
				read, cancel := context.WithTimeout(ctx, 3*time.Second)
				observation, err := r.Probe(read, loc)
				cancel()
				if err != nil || (observation.Kind == runtime.Uncertain && !observation.Frozen) {
					continue
				}
				select {
				case <-ctx.Done():
					return
				case updates <- observation:
				}
			}
		}
	}()
	return updates, nil
}

func (r *Runtime) ReconcileOrphans(_ context.Context, known []runtime.Known, _ time.Duration) error {
	// The owner record, not the set of connected roles, owns the volume.
	// Recover the recorded role locators and leave actor deletion to CleanupTree.
	for _, k := range known {
		if k.Locator == nil || k.Locator.Actor == nil {
			continue
		}
		if err := k.Validate(); err != nil {
			return err
		}
		r.remember(*k.Locator)
	}
	return nil
}

func (r *Runtime) PodDrift(ctx context.Context, k runtime.Known) (runtime.DriftReasons, error) {
	if k.Locator == nil {
		return nil, nil
	}
	row, err := r.located(ctx, *k.Locator)
	if err != nil {
		return nil, err
	}
	_, err = r.GetActor(ctx, row)
	// The ordinary Sandbox replacement path does not own actor image moves.
	return nil, err
}

func (r *Runtime) PodRepository(ctx context.Context, k runtime.Known) (string, error) {
	if k.Locator == nil {
		return "", nil
	}
	row, err := r.located(ctx, *k.Locator)
	if err != nil {
		return "", err
	}
	return r.store.ActorOwnerRepository(ctx, row.Key)
}

func (r *Runtime) ReplacePod(_ context.Context, _ runtime.Known, _ func(context.Context) error) error {
	return errors.New("actor image changes run through the actor owner, not the Sandbox replacement path")
}

func (r *Runtime) IssuePod(issue string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	row, err := r.ActorOwner(ctx, r.issueKey(issue))
	if errors.Is(err, pgx.ErrNoRows) {
		return "", true
	}
	if err != nil {
		return "", false
	}
	return row.ActorUID, true
}

func (r *Runtime) IssueSandbox(issue string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	row, err := r.ActorOwner(ctx, r.issueKey(issue))
	return row.ActorName, err == nil
}

func (r *Runtime) IssueKeepsVolume(issue string, _ time.Time) bool {
	_, held := r.IssueSandbox(issue)
	return held
}

func (r *Runtime) IssuePodImage(issue string) runtime.PodImage {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	row, err := r.ActorOwner(ctx, r.issueKey(issue))
	if err != nil {
		return runtime.PodImageUnread
	}
	a, err := r.GetActor(ctx, row)
	if err != nil {
		return runtime.PodImageUnread
	}
	if a.GetActorTemplate().GetName() != r.opts.Config.IssueTemplate {
		return runtime.PodImageOther
	}
	return runtime.PodImageConfigured
}
