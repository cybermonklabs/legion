package api

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestAMissingReaderIsNoReaderOfEveryProject(t *testing.T) {
	t.Parallel()
	if _, err := callerMissesProject(context.Background(), nil); !errors.Is(err, errNoRequestViewer) {
		t.Errorf("a context that carries no reader: %v, want %v", err, errNoRequestViewer)
	}
	if misses, err := callerMissesProject(asServer(context.Background()), nil); misses || err != nil {
		t.Errorf("the server's own work misses a project: %t (%v), want none missed", misses, err)
	}
}

// TestTheRequestIsToldOfAProjectItMissesAsTheOwnerIs: the policy on projects hides a private project from the request of
// a person outside it, and the request is still told that it misses one. Control: make dispatch_projects_cover_all
// security invoker, and that request is told that it sees every project.
func TestTheRequestIsToldOfAProjectItMissesAsTheOwnerIs(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, fullOutsider, "full", "")
	rig.makePrivate(t)
	for _, reader := range []struct {
		login string
		every bool
	}{{brokerTestPerson, true}, {fullOutsider, false}} {
		caller := model.BrowserActor(reader.login)
		ctx := store.WithOwnerRules(withRequestViewer(rig.served.requestContext(t.Context()), caller),
			"both reads of whether the caller sees every project", []store.OwnerRule{store.OwnerReadsAccess})
		viewer, err := rig.served.viewerOf(ctx, caller)
		if err != nil {
			t.Fatal(err)
		}
		pool := rig.served.deps.Store.Pool
		var role string
		if err := pool.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil || role != store.RequestRole {
			t.Fatalf("the request reads as %q (%v), want %q", role, err, store.RequestRole)
		}
		if every, err := readSeesEveryProject(ctx, pool, viewer); err != nil || every != reader.every {
			t.Errorf("the request of %s sees every project: %t (%v), want %t", reader.login, every, err, reader.every)
		}
		if every, err := seesEveryProject(ctx, pool, viewer); err != nil || every != reader.every {
			t.Errorf("the owner says that %s sees every project: %t (%v), want %t", reader.login, every, err, reader.every)
		}
	}
}
