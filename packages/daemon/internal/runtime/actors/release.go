package actors

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/store"
	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/protobuf/proto"
)

const imageReleaseBound = 24 * time.Hour

type releaseAction uint8

const (
	releaseWait releaseAction = iota
	releaseUpdate
	releaseForce
)

// ImageRelease comes from the published template record, not daemon startup.
// Restarting a daemon therefore does not grant old images another day.
type ImageRelease struct {
	PublishedAt time.Time
	Template    *ateapi.ObjectRef
}

func (r ImageRelease) deadline() time.Time { return r.PublishedAt.Add(imageReleaseBound) }

func (r ImageRelease) action(now time.Time, state ateapi.ActorState) releaseAction {
	if state == ateapi.ActorState_ACTOR_STATE_SUSPENDED {
		return releaseUpdate
	}
	if state == ateapi.ActorState_ACTOR_STATE_RUNNING && !now.Before(r.deadline().Add(-time.Hour)) {
		return releaseForce
	}
	return releaseWait
}

// ReleaseActor reads and updates the same actor with its UID and resource
// version guards. StopAndRecover must stop and independently confirm the old
// execution before returning it to recovery; install runs before resume.
type ReleaseActor struct {
	Read           func(context.Context) (*ateapi.Actor, error)
	Update         func(context.Context, *ateapi.Actor) (*ateapi.Actor, error)
	Suspend        func(context.Context) error
	Resume         func(context.Context) error
	StopAndRecover func(context.Context, func(context.Context) error) error
	Alert          func(string, error)
}

func (r ImageRelease) validate() error {
	if r.PublishedAt.IsZero() || r.Template.GetName() == "" {
		return errors.New("image release requires publication time and template")
	}
	return nil
}

// AfterSuspend runs under the owner operation lock, after a suspend commits
// and before any wake can resume the actor.
func (r ImageRelease) AfterSuspend(ctx context.Context, actor ReleaseActor) error {
	if err := r.validate(); err != nil {
		return err
	}
	a, err := actor.Read(ctx)
	if err != nil {
		return err
	}
	if a.GetStatus().GetState() != ateapi.ActorState_ACTOR_STATE_SUSPENDED {
		return fmt.Errorf("cannot update image in actor state %s", a.GetStatus().GetState())
	}
	if proto.Equal(a.GetActorTemplate(), r.Template) {
		return nil
	}
	uid := a.GetMetadata().GetUid()
	if uid == "" {
		return errors.New("refusing image update without actor UID")
	}
	next := proto.CloneOf(a)
	next.ActorTemplate = r.Template
	updated, callErr := actor.Update(ctx, next)
	if callErr != nil {
		updated, err = actor.Read(ctx)
	}
	if err != nil || updated.GetMetadata().GetUid() != uid || !proto.Equal(updated.GetActorTemplate(), r.Template) {
		return errors.Join(callErr, err, errors.New("new actor template not confirmed"))
	}
	return nil
}

// Reconcile does not force a running actor to suspend until the final hour.
// The save gets at most the maintenance bound, leaving time for fenced
// recovery when the save fails. The suspend path must keep activation fenced
// until AfterSuspend can apply the new template.
func (r ImageRelease) Reconcile(ctx context.Context, now time.Time, actor ReleaseActor) error {
	if err := r.validate(); err != nil {
		return err
	}
	a, err := actor.Read(ctx)
	if err != nil {
		return err
	}
	if proto.Equal(a.GetActorTemplate(), r.Template) {
		return nil
	}
	switch r.action(now, a.GetStatus().GetState()) {
	case releaseUpdate:
		return r.AfterSuspend(ctx, actor)
	case releaseWait:
		return nil
	}
	deadline := r.deadline()
	if !now.Before(deadline) {
		actor.Alert("actor image release deadline missed", nil)
		// The deadline is an alert boundary, not permission to leave an
		// obsolete actor running forever after a daemon outage.
		deadline = now.Add(maintenanceBound)
	}
	saveUntil := now.Add(maintenanceBound)
	if latest := deadline.Add(-time.Minute); latest.Before(saveUntil) {
		saveUntil = latest
	}
	if now.Before(saveUntil) {
		saveCtx, cancel := context.WithDeadline(ctx, saveUntil)
		_ = actor.Suspend(saveCtx) // Read back an ambiguous suspend before deciding to stop.
		cancel()
		current, err := actor.Read(ctx)
		if err == nil && current.GetMetadata().GetUid() == a.GetMetadata().GetUid() && current.GetStatus().GetState() == ateapi.ActorState_ACTOR_STATE_SUSPENDED {
			if err := r.AfterSuspend(ctx, actor); err != nil {
				return err
			}
			return actor.Resume(ctx)
		}
	}
	recoverCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if err := actor.StopAndRecover(recoverCtx, func(ctx context.Context) error { return r.AfterSuspend(ctx, actor) }); err != nil {
		actor.Alert("actor image release could not stop and recover old execution", err)
		return err
	}
	return nil
}

type ReleaseOptions struct {
	Current  func(context.Context, store.ActorOwnerRecord) (ImageRelease, error)
	Recovery RecoveryOptions
}

func (o ReleaseOptions) Install(rt *Runtime) {
	rt.SetAfterActorSuspend(func(ctx context.Context, rec store.ActorOwnerRecord) error {
		return o.BeforeResume(ctx, rt, rec)
	})
}

func (o ReleaseOptions) BeforeResume(ctx context.Context, rt *Runtime, rec store.ActorOwnerRecord) error {
	release, err := o.Current(ctx, rec)
	if err != nil || release.Template == nil {
		return err
	}
	a, err := rt.GetActor(ctx, rec)
	if err != nil {
		return err
	}
	if proto.Equal(a.GetActorTemplate(), release.Template) {
		return nil
	}
	if a.GetStatus().GetState() == ateapi.ActorState_ACTOR_STATE_RESUMING {
		return errors.New("resume in flight before image update was recorded")
	}
	return release.AfterSuspend(ctx, bindReleaseActor(rt, rec))
}

func (o ReleaseOptions) Run(ctx context.Context, rt *Runtime) {
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	var active sync.Map
	var jobs sync.WaitGroup
	defer jobs.Wait()
	for {
		rows, err := rt.store.ActorOwners(ctx, rt.project)
		if err != nil {
			rt.log.Error("list actor image releases", "error", err)
		}
		for _, row := range rows {
			if row.MaintenanceOperation != nil || row.ActorUID == "" {
				continue
			}
			if _, exists := active.LoadOrStore(row.Key, struct{}{}); exists {
				continue
			}
			jobs.Go(func() {
				defer active.Delete(row.Key)
				if err := o.reconcileActor(ctx, rt, row); err != nil {
					rt.log.Error("apply actor image release", "actor_uid", row.ActorUID, "error", err)
				}
			})
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func bindReleaseActor(rt *Runtime, rec store.ActorOwnerRecord) ReleaseActor {
	return ReleaseActor{
		Read:   func(ctx context.Context) (*ateapi.Actor, error) { return rt.GetActor(ctx, rec) },
		Update: func(ctx context.Context, a *ateapi.Actor) (*ateapi.Actor, error) { return rt.UpdateActor(ctx, rec, a) },
		Alert:  func(message string, err error) { rt.log.Error(message, "actor_uid", rec.ActorUID, "error", err) },
	}
}

func (o ReleaseOptions) reconcileActor(ctx context.Context, rt *Runtime, row store.ActorOwnerRecord) error {
	release, err := o.Current(ctx, row)
	if err != nil || release.Template == nil {
		return err
	}
	actor := bindReleaseActor(rt, row)
	actor.Suspend = func(ctx context.Context) error {
		return rt.SuspendPlace(ctx, row.Key, SuspendOptions{Maintenance: true, ActivationUID: row.OldExecution})
	}
	actor.Resume = func(ctx context.Context) error { return rt.ResumePlace(ctx, row.Key) }
	actor.StopAndRecover = func(ctx context.Context, install func(context.Context) error) error {
		recovery := o.Recovery
		recovery.BeforeResume = func(ctx context.Context, _ *Runtime, _ store.ActorOwnerRecord) error { return install(ctx) }
		return recovery.forceRecovery(ctx, rt, row.Key, "template change", false)
	}
	// Pending normal wakes share this lock with the initial suspended update.
	// A forced suspend takes the lock itself, so do not hold it in that case.
	a, err := actor.Read(ctx)
	if err != nil {
		return err
	}
	if a.GetStatus().GetState() == ateapi.ActorState_ACTOR_STATE_SUSPENDED {
		return rt.WithActor(ctx, row.Key, func(ctx context.Context) error { return release.AfterSuspend(ctx, actor) })
	}
	return release.Reconcile(ctx, time.Now(), actor)
}
