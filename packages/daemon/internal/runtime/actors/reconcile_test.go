package actors

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store"
	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc"
)

type readActorControl struct {
	ateapi.ControlClient
	refs []*ateapi.ObjectRef
}

func (c *readActorControl) GetActor(ctx context.Context, req *ateapi.GetActorRequest, opts ...grpc.CallOption) (*ateapi.Actor, error) {
	c.refs = append(c.refs, req.GetActor())
	return c.ControlClient.GetActor(ctx, req, opts...)
}

func TestActorDaemonRestartReadsItsHeldActorAndAdvancesIdleGauge(t *testing.T) {
	rig := newSuspendRig(t, true, false, true, nil)
	control := &readActorControl{ControlClient: rig.client}
	var passes []string
	fresh := &Runtime{client: control, store: rig.rt.store, project: rig.rt.project, atespace: rig.rt.atespace,
		log: rig.rt.log, turns: make(map[store.ActorOwnerKey]*actorTurn), opts: Options{Ran: func(loop string) { passes = append(passes, loop) }}}
	if err := fresh.ReconcileOnce(rig.ctx); err != nil {
		t.Fatal(err)
	}
	if len(control.refs) != 1 || control.refs[0].GetName() != rig.initial.ActorName || control.refs[0].GetAtespace() != rig.initial.Atespace {
		t.Fatalf("restart read %v, want only the durably recorded actor", control.refs)
	}
	actors, err := rig.client.fake.ListActors(rig.ctx, &ateapi.ListActorsRequest{Atespace: rig.initial.Atespace})
	if err != nil || len(actors.GetActors()) != 1 || actors.GetActors()[0].GetMetadata().GetUid() != rig.initial.ActorUID {
		t.Fatalf("restart actors: %v, %v; want only UID %s", actors, err, rig.initial.ActorUID)
	}
	if len(passes) != 1 || passes[0] != "resume" {
		t.Fatalf("completed idle reconcile recorded %v, want one resume pass", passes)
	}
}
