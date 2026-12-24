package actors

import (
	"context"
	"errors"
	"testing"
	"time"

	ateapi "go.ate.dev/substrate/api/ateapi/v1"
)

func TestMaintenanceClassifiesLostSuspendReplyFromDurableSnapshot(t *testing.T) {
	held := time.Now()
	read := &ateapi.Actor{Status: &ateapi.ActorStatus{State: ateapi.ActorState_ACTOR_STATE_SUSPENDED, Snapshots: []*ateapi.Snapshot{{Uuid: "saved", Fidelity: ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY, DurableSnapshot: &ateapi.SnapshotStorage{State: ateapi.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_COMPLETED}}}}}
	var deadline time.Time
	save := func(ctx context.Context) error {
		deadline, _ = ctx.Deadline()
		return errors.New("transport cut after commit")
	}
	outcome := saveForMaintenance(t.Context(), held, save, func(context.Context) (*ateapi.Actor, error) { return read, nil })
	if !deadline.Equal(held.Add(20*time.Minute)) || outcome.Result != MaintenanceSaved {
		t.Fatalf("deadline=%v outcome=%+v", deadline, outcome)
	}
	read.Status.State = ateapi.ActorState_ACTOR_STATE_RUNNING
	outcome = saveForMaintenance(t.Context(), held, save, func(context.Context) (*ateapi.Actor, error) { return read, nil })
	if outcome.Result != MaintenanceRestart {
		t.Fatalf("older durable snapshot incorrectly recorded as a save: %+v", outcome)
	}
}

func TestReleaseUsesFinalHourAndNeverExtendsDeadline(t *testing.T) {
	published := time.Now()
	release := ImageRelease{PublishedAt: published, Template: &ateapi.ObjectRef{Atespace: "issue", Name: "v2"}}
	if got := release.action(published.Add(23*time.Hour-time.Second), ateapi.ActorState_ACTOR_STATE_RUNNING); got != releaseWait {
		t.Fatalf("early action: %v", got)
	}
	if got := release.action(published.Add(23*time.Hour), ateapi.ActorState_ACTOR_STATE_RUNNING); got != releaseForce {
		t.Fatalf("final hour action: %v", got)
	}
	if got := release.action(published, ateapi.ActorState_ACTOR_STATE_SUSPENDED); got != releaseUpdate {
		t.Fatalf("suspended action: %v", got)
	}
	if got := release.deadline(); !got.Equal(published.Add(24 * time.Hour)) {
		t.Fatalf("deadline: %v", got)
	}
}
