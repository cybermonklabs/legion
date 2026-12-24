package daemon

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestActorAttributionLookup(t *testing.T) {
	const uid = "actor-one"
	const key = "TEST-42"
	const running = ateapi.ActorState_ACTOR_STATE_RUNNING
	base := store.ActorOwnerRecord{
		Key:      store.ActorOwnerKey{Project: "test", Kind: "issue", Key: key},
		ActorUID: uid, IntendedState: "running", Revision: 5, LauncherGeneration: 2,
	}
	controller := base
	controller.Key.Kind = "controller"
	transition := base
	transition.Phase = "suspending"
	maintenance := base
	maintenance.MaintenanceOperation = new("repair")
	changed := base
	changed.Revision++
	foreign := base
	foreign.Key.Project = "other"
	deleted := base
	deleted.IntendedState = "deleted"
	for _, tc := range []struct {
		name        string
		row, reread store.ActorOwnerRecord
		state       ateapi.ActorState
		lookupErr   error
		liveErr     error
		class       runtime.GatewayClass
		want        api.ActorAttributionRecord
		wantErr     bool
	}{
		{name: "missing UID", lookupErr: pgx.ErrNoRows},
		{name: "foreign project", row: foreign},
		{name: "deleted", row: deleted},
		{name: "pending lifecycle transition", row: transition},
		{name: "maintenance", row: maintenance},
		{name: "suspended", row: base, state: ateapi.ActorState_ACTOR_STATE_SUSPENDED},
		{name: "actor gone", row: base, liveErr: status.Error(codes.NotFound, "actor gone")},
		{name: "actor replaced", row: base, liveErr: status.Error(codes.Aborted, "different UID")},
		{name: "RPC unavailable", row: base, liveErr: status.Error(codes.Unavailable, "RPC unavailable"), wantErr: true},
		{name: "ownership changed during live read", row: base, reread: changed, state: running, class: runtime.GatewayClass{Recorded: true, High: true}},
		{name: "issue has no class record", row: base, reread: base, state: running},
		{name: "inherited P0", row: base, reread: base, state: running, class: runtime.GatewayClass{Recorded: true, High: true, ResolvedKnown: true, ResolvedPriority: "P0", OwnPriority: "P1"}, want: api.ActorAttributionRecord{Issue: key, High: true}},
		{name: "normal", row: base, reread: base, state: running, class: runtime.GatewayClass{Recorded: true}, want: api.ActorAttributionRecord{Issue: key}},
		{name: "controller", row: controller, reread: controller, state: running, want: api.ActorAttributionRecord{Controller: true}},
		{name: "store unavailable", lookupErr: errors.New("store unavailable"), wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			lookup := actorAttributionLookup("test", attributionStoreStub{
				owner: func(project, got string) (store.ActorOwnerRecord, error) {
					if project != "test" || got != uid {
						t.Fatalf("wrong owner lookup: %q, %q", project, got)
					}
					reads++
					if reads == 1 {
						return tc.row, tc.lookupErr
					}
					return tc.reread, nil
				},
				class: func(project, got string) (runtime.GatewayClass, error) {
					if project != "test" || got != key || tc.row.Key.Kind != "issue" {
						t.Fatalf("wrong issue lookup: %q, %q for %q", project, got, tc.row.Key.Kind)
					}
					return tc.class, nil
				},
			}, func(_ context.Context, rec store.ActorOwnerRecord) (*ateapi.Actor, error) {
				if rec.ActorUID != uid || rec.Key.Project != "test" {
					t.Fatalf("wrong actor reference: %+v", rec)
				}
				return &ateapi.Actor{Status: &ateapi.ActorStatus{State: tc.state}}, tc.liveErr
			})
			got, err := lookup(t.Context(), uid)
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Fatalf("attribution = %+v, %v; want %+v, error=%v", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

type attributionStoreStub struct {
	owner func(project, uid string) (store.ActorOwnerRecord, error)
	class func(project, issue string) (runtime.GatewayClass, error)
}

func (s attributionStoreStub) ActorOwnerByUID(_ context.Context, project, uid string) (store.ActorOwnerRecord, error) {
	return s.owner(project, uid)
}

func (s attributionStoreStub) GatewayClass(_ context.Context, project, issue string) (runtime.GatewayClass, error) {
	return s.class(project, issue)
}
