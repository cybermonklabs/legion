package sessionlog

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestADirectoryRetiresOnceAndOnlyWithoutClaims(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	taker := event.Person("operator@example.com")
	claimed, _ := registeredToolWorkspace(t, l, "retire-exec")
	head, err := l.Head(ctx, claimed)
	if err != nil || head.Spec.Workspace == nil {
		t.Fatalf("the claimed workspace: %+v, %v", head.Spec.Workspace, err)
	}
	dir := head.Spec.Workspace.Dir

	_, err = l.RetireDirectory(ctx, taker, "retire-exec", dir)
	if !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), claimed.String()) {
		t.Fatalf("retiring a claimed directory: %v; want ErrBusy naming %s", err, claimed)
	}
	if _, err := l.RetireDirectory(ctx, event.SessionActor(claimed), "retire-exec", dir+"/other"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a session retiring a directory: %v, want ErrForbidden", err)
	}

	free := dir + "-gone"
	id, err := l.RetireDirectory(ctx, taker, "retire-exec", free)
	if err != nil || id == 0 {
		t.Fatalf("retire an unclaimed directory: %d, %v", id, err)
	}
	if _, err := l.RetireDirectory(ctx, taker, "retire-exec", free); !errors.Is(err, ErrDirectoryRetiring) {
		t.Fatalf("a second retirement of the same directory: %v, want ErrDirectoryRetiring", err)
	}
	open, err := l.OpenRetirements(ctx, "retire-exec")
	if err != nil || len(open) != 1 || open[0].ID != id || open[0].Directory != free || open[0].Taker != taker {
		t.Fatalf("the open retirements are %+v, %v; want one of %s by %s", open, err, free, taker)
	}
	if err := l.FinishRetire(ctx, event.Person("other@example.com"), id, true); !errors.Is(err, ErrForbidden) {
		t.Fatalf("another person finishing the retirement: %v, want ErrForbidden", err)
	}
	if err := l.FinishRetire(ctx, taker, id, true); err != nil {
		t.Fatalf("finish the retirement: %v", err)
	}
	after, err := l.OpenRetirements(ctx, "retire-exec")
	if err != nil || len(after) != 0 {
		t.Fatalf("after the finish the open retirements are %+v, %v; want none", after, err)
	}
	if _, err := l.RetireDirectory(ctx, taker, "retire-exec", free); err != nil {
		t.Fatalf("retiring the directory again once the first ended: %v", err)
	}
	for _, bad := range []string{"srv/legion", "/srv//legion", "/srv/legion/", "/srv/../legion"} {
		if _, err := l.RetireDirectory(ctx, taker, "retire-exec", bad); !errors.Is(err, ErrWriter) {
			t.Fatalf("retiring %q: %v; want the log to refuse an unclean directory", bad, err)
		}
		var made int64
		direct := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
			return tx.QueryRow(ctx, pg.Write(`select public.agentsession_retire_directory($1, $2, $3)`,
				"retire-exec", bad, taker.String())).Scan(&made)
		})
		if direct == nil {
			t.Fatalf("the database took %q directly as retirement %d; want it refused there too", bad, made)
		}
	}
}

func TestAPlacementIsReadBackOrMissing(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	reg := testRegistration(Executor{ID: "placement-exec", URL: "http://127.0.0.1:1", Token: "test"})
	if _, err := l.RegisterExecutor(ctx, reg); err != nil {
		t.Fatal(err)
	}
	got, err := l.IncarnationPlacement(ctx, reg.Executor.ID, reg.Incarnation)
	if err != nil || got.HostRef != reg.HostRef || got.RecordDirID != reg.RecordDirID {
		t.Fatalf("the placement is %+v, %v; want host %s and record dir %s", got, err, reg.HostRef, reg.RecordDirID)
	}
	if _, err := l.IncarnationPlacement(ctx, reg.Executor.ID, uuid.New()); !errors.Is(err, ErrNoExecutor) {
		t.Fatalf("an incarnation the log never registered: %v, want ErrNoExecutor", err)
	}
	state, err := l.FinalState(ctx, "no-such-pod-uid")
	if err != nil || state != nil {
		t.Fatalf("the final state of an unknown pod: %s, %v; want none", state, err)
	}
}

// The fencer reads a placement and a pod's final state through its own login, and no other role
// does: an owner's connection proves nothing about either grant.
func TestTheFencerReadsPlacementsAndFinalStates(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	dsn := testdb.Database(t, "legion_sessionlog")
	l, _ := openLogAt(t, dsn, time.Minute)
	reg := testRegistration(Executor{ID: "fencer-read-exec", URL: "http://127.0.0.1:1", Token: "secret-token"})
	reg.HostRef = "pod:legion/worker-1"
	reg.Pod = &PodPlacement{Namespace: "legion", Name: "worker-1", Container: "agent"}
	if _, err := l.RegisterExecutor(ctx, reg); err != nil {
		t.Fatal(err)
	}
	fencer := OpenFencerForTest(t, ctx, l, dsn)
	final := json.RawMessage(`{"metadata":{"uid":"pod-uid-1"},"status":{"phase":"Succeeded"}}`)
	if err := fencer.RecordFinalState(ctx, "pod-uid-1", final); err != nil {
		t.Fatalf("the fencer recorded a final state: %v", err)
	}
	got, err := fencer.IncarnationPlacement(ctx, reg.Executor.ID, reg.Incarnation)
	if err != nil || got.HostRef != reg.HostRef || got.Pod == nil || got.Pod.Name != "worker-1" {
		t.Fatalf("the fencer read the placement as %+v, %v; want host %s and pod worker-1", got, err, reg.HostRef)
	}
	state, err := fencer.FinalState(ctx, "pod-uid-1")
	if err != nil || !strings.Contains(string(state), `"Succeeded"`) {
		t.Fatalf("the fencer read the final state as %s, %v", state, err)
	}
	for _, role := range []string{"agentsession_gateway", "agentsession_driver", "agentsession_executor"} {
		other := OpenLoginForTest(t, ctx, l, dsn, role)
		if _, err := other.FinalState(ctx, "pod-uid-1"); err == nil {
			t.Fatalf("%s read a pod's final state; want the database to refuse it", role)
		}
		if err := other.RecordFinalState(ctx, "pod-uid-1", final); err == nil {
			t.Fatalf("%s recorded a pod's final state; want the fencer role required", role)
		}
	}
}
