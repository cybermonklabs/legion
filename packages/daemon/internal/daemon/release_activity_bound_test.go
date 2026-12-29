package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/poolguard"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type heldReleaseActivityRead struct {
	*releaseRecord
	began    chan error
	returned chan struct{}
	allow    <-chan struct{}
	report   supervise.ActivityReport
	db       *store.Store
}

func (r *heldReleaseActivityRead) ClaimActivity(ctx context.Context, _ claim.Token, _ uint64) (supervise.ActivityReport, bool, error) {
	if r.db != nil {
		tx, err := r.db.Pool().BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			r.began <- err
			return supervise.ActivityReport{}, false, err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if _, err := r.db.PodReplacements(ctx, "legion"); !errors.Is(err, poolguard.ErrNestedAcquire) {
			err = fmt.Errorf("the held activity connection must refuse a nested replacement read, got %v", err)
			r.began <- err
			return supervise.ActivityReport{}, false, err
		}
		if _, err := r.db.PodReplacements(pg.ForConcurrentWorker(ctx), "legion"); err != nil {
			r.began <- err
			return supervise.ActivityReport{}, false, err
		}
	}
	r.began <- nil
	<-r.allow
	close(r.returned)
	return r.report, !r.report.At.IsZero(), ctx.Err()
}

func (r *heldReleaseActivityRead) PodReplacements(ctx context.Context, project string) ([]store.PodReplacement, error) {
	if r.db != nil {
		return r.db.PodReplacements(ctx, project)
	}
	return r.releaseRecord.PodReplacements(ctx, project)
}

func TestProjectReleaseBoundDoesNotWaitForAnActivityReadToReturn(t *testing.T) {
	t.Parallel()
	testReleaseWithHeldActivityRead(t, false)
}

func TestProjectReleaseWaitsForATurnStartedDuringItsActivityRead(t *testing.T) {
	t.Parallel()
	testReleaseWithHeldActivityRead(t, true)
}

func testReleaseWithHeldActivityRead(t *testing.T, lateTurn bool) {
	t.Helper()
	const issue = "LEGION-208"
	const sandboxName = "legion-legion-legion-208"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	token := mustClaimToken(t, issue, claim.RoleImplementer)
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion",
		Tree: issue, Issue: issue, Role: claim.RoleImplementer, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatal(err)
	}
	generation, session := machine.Claim().Generation, "ses-implementer"
	for _, event := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: generation},
		supervise.RequestRegister{Claim: token, Generation: generation, Session: session, SessionFile: t.TempDir() + "/session.jsonl"},
		supervise.RequestReady{Claim: token, Generation: generation, Session: session},
	} {
		if err := machine.Handle(ctx, event); err != nil {
			t.Fatalf("handle %T: %v", event, err)
		}
	}
	testwait.Returns(t, "the worker's launch decisions to finish", machine.Wait)
	if c := machine.Claim(); c.State != supervise.StateReady || c.Locator == nil {
		t.Fatalf("the selected worker is %s with locator %+v, want it ready", c.State, c.Locator)
	}
	initialStops := len(rt.CallsOf("Stop"))
	clk := clocktest.New(time.Now())
	allow := make(chan struct{})
	releaseRead := sync.OnceFunc(func() { close(allow) })
	defer releaseRead()
	records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1),
		stop: []store.ProjectReleaseClaim{{Token: token, Issue: issue, Tree: issue, Role: claim.RoleImplementer,
			Session: session, State: supervise.StateReady}}}
	held := &heldReleaseActivityRead{releaseRecord: records, began: make(chan error, 1), returned: make(chan struct{}),
		allow: allow, report: supervise.ActivityReport{At: clk.Now()}}
	if !lateTurn {
		pool := isolatedOutboxPool(t)
		st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
		if err != nil {
			t.Fatal(err)
		}
		held.db = st
		t.Cleanup(st.Close)
	}
	pods := &releasePods{sandboxes: []runtime.ProjectSandbox{{Name: sandboxName, Kind: runtime.ProjectSandboxIssue,
		Issue: issue, Tree: issue, PodUID: "uid-208", ConfiguredImage: true}}}
	rel := &reportRelease{records: records, pods: pods}
	r := testReleaser(ctx, &projectRelease{}, held, sup, pods)
	r.boundClock, r.now = clk, clk.Now
	started, running, err := r.Start(ctx, time.Minute, false)
	if err != nil || !running {
		t.Fatalf("start release: running=%t, error %v", running, err)
	}
	if err := testwait.Receive(t, "the current claim's activity read to start", held.began); err != nil {
		t.Fatalf("the activity read could not hold its connection: %v", err)
	}
	if got := rel.deleted(); len(got) != 0 {
		t.Fatalf("the release deleted %v before its bound with a pending activity read", got)
	}
	if lateTurn {
		if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
			t.Fatalf("start the selected worker's foreground turn during the read: %v", err)
		}
		if c := machine.Claim(); c.State != supervise.StateWorking {
			t.Fatalf("late turn did not reach the claim machine: %+v", c)
		}
		releaseRead()
		testwait.Receive(t, "the earlier idle activity report to return", held.returned)
		select {
		case result := <-records.finished:
			t.Fatalf("the release ended the worker's foreground turn before its bound: %s", result)
		case <-time.After(2 * time.Second):
		}
		if c := machine.Claim(); c.State != supervise.StateWorking || len(rt.CallsOf("Stop")) != initialStops {
			t.Fatalf("before the bound the selected worker is %s and has %d extra stops", c.State, len(rt.CallsOf("Stop"))-initialStops)
		}
	}
	clk.Advance(started.BoundAt.Sub(clk.Now()))
	select {
	case raw := <-records.finished:
		var result api.ProjectReleaseResult
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err)
		}
		line := releaseLine(t, api.ProjectReleaseResponse{Result: result}, sandboxName)
		if line.Outcome != api.ReleaseDeleted || len(line.Asked) != 0 || !slices.Equal(rel.deleted(), []string{issue}) {
			t.Fatalf("release recorded %+v and deleted %v, want it to delete only %s without a worker request", line, rel.deleted(), issue)
		}
		if len(result.Claims) != 1 || result.Claims[0].Token != token || result.Claims[0].Ended != api.ReleasedClaimStopped {
			t.Fatalf("the release recorded %+v, want the exact stopped claim %s", result.Claims, token)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the release did not stop the selected claim and delete the exact Sandbox at its bound")
	}
	c, found, err := records.ReadClaim(ctx, token)
	if err != nil || !found || !c.ProjectReleased() || c.Generation != generation || c.Session != session || len(rt.CallsOf("Stop")) != initialStops+1 {
		t.Fatalf("after the bound the claim is %+v (found %t, error %v) with %d extra stops, want the original queued release claim and one stop",
			c, found, err, len(rt.CallsOf("Stop"))-initialStops)
	}
	if !lateTurn {
		select {
		case <-held.returned:
			t.Fatal("the activity read returned before the bound completed the release")
		default:
		}
	}
}
