package actors

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	ateapi "go.ate.dev/substrate/api/ateapi/v1"
)

func TestControllerQuietRespectsTurnWorkReminderAndWake(t *testing.T) {
	now := time.Now()
	ready := supervise.Claim{Role: claim.RoleController, State: supervise.StateIdle, LastTurnEnd: now.Add(-20 * time.Minute)}
	if !controllerQuiet(ready, store.ActorOwnerRecord{}, now, 10*time.Minute) {
		t.Fatal("an idle controller did not qualify")
	}
	for _, tc := range []struct {
		name   string
		modify func(*supervise.Claim, *store.ActorOwnerRecord)
	}{
		{"open turn", func(c *supervise.Claim, _ *store.ActorOwnerRecord) { c.LastTurnStart = now.Add(-time.Minute) }},
		{"background", func(c *supervise.Claim, _ *store.ActorOwnerRecord) { c.ActivityBackground = true }},
		{"due timer", func(c *supervise.Claim, _ *store.ActorOwnerRecord) { c.ActivityNextReminderAt = now.Add(-time.Second) }},
		{"pending task", func(c *supervise.Claim, _ *store.ActorOwnerRecord) { c.Pending = &supervise.Delivery{} }},
		{"owed wake", func(_ *supervise.Claim, o *store.ActorOwnerRecord) { o.OwedWake = true }},
		{"recent thaw", func(_ *supervise.Claim, o *store.ActorOwnerRecord) { at := now.Add(-time.Minute); o.ThawedAt = &at }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, o := ready, store.ActorOwnerRecord{}
			tc.modify(&c, &o)
			if controllerQuiet(c, o, now, 10*time.Minute) {
				t.Fatal("controller qualified despite " + tc.name)
			}
		})
	}
}

func TestReleasedControllerKeepsUnpushedVolumeUntilRescued(t *testing.T) {
	r := newSuspendRig(t, true, false, true, nil)
	controller := claim.ControllerToken(r.initial.Key.Project)
	rescueFailed := errors.New("the rescue destination did not confirm its copy")
	if err := r.rt.ReleaseController(r.ctx, controller, r.initial.ActorUID, 1); !errors.Is(err, ErrActorHoldsWork) {
		t.Fatalf("dirty controller release: %v", err)
	}
	if _, err := r.rt.GetActor(r.ctx, r.initial); err != nil {
		t.Fatalf("the actor disappeared after its work was found: %v", err)
	}
	r.rt.SetControllerStopEvidence(func(_ context.Context, old Execution) (StopConfirmation, error) {
		old.ActorUID = "foreign"
		return StopConfirmation{Execution: old, Source: ChildrenStopped}, nil
	})
	copied := false
	if err := r.rt.rescueController(r.ctx, r.initial.ActorUID, func(context.Context, string, string) (string, error) { copied = true; return "unbound-copy", nil }); err == nil || copied {
		t.Fatal("a foreign activation's stopped report authorized a controller rescue")
	}
	r.rt.SetControllerStopEvidence(func(_ context.Context, old Execution) (StopConfirmation, error) {
		return StopConfirmation{Execution: old, Source: ChildrenStopped}, nil
	})
	if err := r.rt.rescueController(r.ctx, r.initial.ActorUID, func(context.Context, string, string) (string, error) { return "", rescueFailed }); !errors.Is(err, rescueFailed) {
		t.Fatalf("incomplete rescue: %v", err)
	}
	if _, err := r.rt.GetActor(r.ctx, r.initial); err != nil {
		t.Fatalf("the actor disappeared after failed rescue: %v", err)
	}
	if err := r.rt.rescueController(r.ctx, r.initial.ActorUID, func(_ context.Context, space, uid string) (string, error) {
		if space != r.initial.Atespace || uid != r.initial.ActorUID {
			return "", errors.New("rescue selected another actor")
		}
		return "rescue-fixture-confirmed", nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.rt.GetActor(r.ctx, r.initial); err == nil {
		t.Fatal("a confirmed rescue left the actor allocated")
	}
	if found, err := r.rt.store.ControllerRescued(r.ctx, r.initial.ActorUID); err != nil || !found {
		t.Fatalf("rescue record missing: %t, %v", found, err)
	}
}

func TestControllerWorkspaceReadCannotBeAnIssueRead(t *testing.T) {
	if err := (shimwire.WorkspaceWork{ID: "proof", AllHeads: true, TimeoutMs: 50, Controller: true}).Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (shimwire.WorkspaceWork{ID: "proof", AllHeads: true, TimeoutMs: 50, Controller: true, Issue: "INFRA-1"}).Validate(); err == nil {
		t.Fatal("controller workspace proof accepted an issue workspace")
	}
}

func TestControllerLauncherRefusesAuthenticatedWrongActorUID(t *testing.T) {
	r := newSuspendRig(t, true, false, true, nil)
	hello := shimwire.LauncherHello{Role: string(claim.RoleController), Sandbox: r.initial.ActorName, PodUID: r.initial.ActorUID}
	if handler, _, why := r.rt.LauncherResolver()(hello); handler == nil || why != "" {
		t.Fatalf("held controller was refused: %s", why)
	}
	hello.PodUID = "another-actor"
	if handler, _, _ := r.rt.LauncherResolver()(hello); handler != nil {
		t.Fatal("wrong actor UID opened the controller launcher stream")
	}
}

func TestControllerOwnerRestartDoesNotCreateSecondActor(t *testing.T) {
	r := newSuspendRig(t, true, false, true, nil)
	cold := &Runtime{client: r.client, store: r.rt.store, log: r.rt.log, project: r.rt.project, atespace: r.rt.atespace, opts: r.rt.opts, turns: make(map[store.ActorOwnerKey]*actorTurn)}
	cold.opts.Config.ControllerTemplate = "test"
	rec, err := cold.reserve(r.ctx, cold.ControllerKey(), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cold.reconcileHeldController(r.ctx, rec); err != nil {
		t.Fatal(err)
	}
	actors, err := r.client.fake.ListActors(r.ctx, &ateapi.ListActorsRequest{Atespace: r.initial.Atespace})
	if err != nil || len(actors.GetActors()) != 1 || actors.GetActors()[0].GetMetadata().GetUid() != r.initial.ActorUID {
		t.Fatalf("restarted daemon did not keep exactly its recorded controller: %+v %v", actors, err)
	}
}
