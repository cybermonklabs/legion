package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestEndingAProcessQueuesItsEventWithTheClaimWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := migratedStore(t)
	c := stateClaim(t, "LEGION-301", claim.RoleImplementer, supervise.StateReady)
	c.Session = "session-1"
	c.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: c.Token, Incarnation: "12:34", Tmux: &runtime.TmuxLocator{Window: "w", Pane: "p"}}
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	fail := true
	s.PublishWorkerEvents(stateProject, func(ctx context.Context, tx pgx.Tx, item supervise.WorkerEvent) error {
		if fail {
			return errors.New("outbox unavailable")
		}
		payload := record.WorkerEvent{Project: stateProject, Run: stateRun, At: time.Now(), Events: []record.WorkerEventItem{{Kind: item.Kind, Issue: item.Issue, Role: item.Role, Session: item.Session}}}
		row, err := record.NewOutboxRow(stateProject, payload, time.Now())
		if err != nil {
			return err
		}
		return record.NewStore().Enqueue(ctx, tx, row)
	}, nil)
	c.State, c.Locator = supervise.StateSuspended, nil
	if err := s.PutClaim(ctx, c); err == nil {
		t.Fatal("claim write succeeded although its end event could not be queued")
	}
	got, found, err := s.ReadClaim(ctx, c.Token)
	if err != nil || !found || got.Locator == nil {
		t.Fatalf("after failed queue, claim = %+v, found %v, error %v", got, found, err)
	}
	fail = false
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := s.pool.QueryRow(ctx, `select count(*) from outbox where kind = 'worker_event'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("end events = %d, want one after retry and duplicate write", count)
	}
}

func TestRegisteringAProcessQueuesOneLaunchEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := migratedStore(t)
	c := stateClaim(t, "LEGION-302", claim.RoleImplementer, supervise.StateShimConnected)
	c.SessionRun.WorkerRelease = "v1"
	c.SessionRun.WorkerModel = "@default"
	c.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: c.Token, Incarnation: "12:35", Tmux: &runtime.TmuxLocator{Window: "w", Pane: "p"}}
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	var events []supervise.WorkerEvent
	s.PublishWorkerEvents(stateProject, func(_ context.Context, _ pgx.Tx, item supervise.WorkerEvent) error {
		events = append(events, item)
		return nil
	}, nil)
	c.State, c.Session = supervise.StateRegistered, "session-2"
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Kind != "launch" || events[0].Session != c.Session ||
		events[0].Start != "fresh" || events[0].Model != "@default" || events[0].Release != "v1" {
		t.Fatalf("launch events = %+v, want one fresh launch with its metadata for %s", events, c.Session)
	}
	c.State = supervise.StateShimConnected
	c.Generation++
	c.SessionRun.WorkerRelease, c.SessionRun.WorkerImage = "v2", "worker:v2"
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	c.State = supervise.StateRegistered
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[1].Start != "resume" || events[1].Resumes != c.Session ||
		events[1].Image != "worker:v2" || events[1].Release != "v2" {
		t.Fatalf("launch events = %+v, want the resumed session and its pod image", events)
	}
}

func TestAProcessStartedBeforeTheUpgradeCanRegisterWithoutInventingALaunch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := migratedStore(t)
	c := stateClaim(t, "LEGION-303", claim.RoleImplementer, supervise.StateShimConnected)
	c.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: c.Token, Incarnation: "12:36", Tmux: &runtime.TmuxLocator{Window: "w", Pane: "p"}}
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	events := 0
	s.PublishWorkerEvents(stateProject, func(context.Context, pgx.Tx, supervise.WorkerEvent) error {
		events++
		return errors.New("a prior release has no launch metadata")
	}, nil)
	c.State, c.Session = supervise.StateRegistered, "session-3"
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatalf("register the earlier process: %v", err)
	}
	if events != 0 {
		t.Fatalf("queued %d launches for a process started before capture", events)
	}
}

func TestRegistrationBeforeHelloStillQueuesItsLaunch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := migratedStore(t)
	c := stateClaim(t, "LEGION-304", claim.RoleImplementer, supervise.StateLaunching)
	c.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: c.Token, Incarnation: "12:37", Tmux: &runtime.TmuxLocator{Window: "w", Pane: "p"}}
	c.SessionRun.WorkerModel, c.SessionRun.WorkerRelease = "@default", "v1"
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	var events []supervise.WorkerEvent
	s.PublishWorkerEvents(stateProject, func(_ context.Context, _ pgx.Tx, item supervise.WorkerEvent) error {
		events = append(events, item)
		return nil
	}, nil)
	c.State, c.Session = supervise.StateRegistered, "session-4"
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Kind != "launch" || events[0].Session != c.Session {
		t.Fatalf("launch events = %+v, want exactly one for registration before hello", events)
	}
}

func TestRecordedReleaseKeepsSessionForgottenAfterSuspension(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := migratedStore(t)
	openRunningTree(t, s)
	c := supervise.Claim{Token: rootToken(claim.RoleImplementer), Project: "legion", Tree: rootIssue,
		Issue: rootIssue, Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1,
		State: supervise.StateReady, Session: "session-before-forget"}
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	var events []supervise.WorkerEvent
	s.PublishWorkerEvents("LEGION", func(_ context.Context, _ pgx.Tx, event supervise.WorkerEvent) error {
		events = append(events, event)
		return nil
	}, nil)
	_, boundary, _ := releaseRoleThroughTheStore(t, s, rootIssue, claim.RoleImplementer)
	c.State, c.SuspendedBy = supervise.StateSuspended, supervise.SuspendedByReleased
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := s.ReleaseSuspendedClaim(ctx, "legion", rootIssue, c.Token, boundary); err != nil {
		t.Fatal(err)
	}
	c.Session = ""
	if err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	var release int64
	if err := s.Pool().QueryRow(ctx, `select id from issue_releases where project = 'legion' and issue = $1`, rootIssue).Scan(&release); err != nil {
		t.Fatal(err)
	}
	_, wrote, err := s.RecordPodRelease(ctx, PodRelease{Project: "legion", Issue: rootIssue, Release: release,
		Claims: []string{string(c.Token)}, Roles: []string{"implementer"}, PodUID: "pod-1", At: time.Now()})
	if err != nil || !wrote {
		t.Fatalf("record release: wrote=%t err=%v", wrote, err)
	}
	if len(events) != 1 || events[0].Kind != "release" || events[0].Session != "session-before-forget" {
		t.Fatalf("release events = %+v; want the session suspended by the release", events)
	}
}
