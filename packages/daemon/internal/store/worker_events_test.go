package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

func TestEndingAProcessQueuesItsEventWithTheClaimWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := migratedStore(t)
	c := stateClaim(t, "LEGION-301", claim.RoleImplementer, supervise.StateReady)
	c.Session = "session-1"
	c.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: c.Token, Incarnation: "12:34", Tmux: &runtime.TmuxLocator{Window: "w", Pane: "p"}}
	if _, err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	fail := true
	s.PublishWorkerEvents(func(ctx context.Context, tx pgx.Tx, item workerevent.Event) error {
		if fail {
			return errors.New("outbox unavailable")
		}
		payload := record.WorkerEvent{Project: stateProject, Run: stateRun, At: time.Now(), Events: []workerevent.Event{{Kind: item.Kind, Issue: item.Issue, Role: item.Role, Session: item.Session}}}
		row, err := record.NewOutboxRow(stateProject, payload, time.Now())
		if err != nil {
			return err
		}
		return record.NewStore().Enqueue(ctx, tx, row)
	})
	c.State, c.Locator = supervise.StateQueued, nil
	if _, err := s.PutClaim(ctx, c); err == nil {
		t.Fatal("claim write succeeded although its end event could not be queued")
	}
	got, found, err := s.ReadClaim(ctx, c.Token)
	if err != nil || !found || got.Locator == nil {
		t.Fatalf("after failed queue, claim = %+v, found %v, error %v", got, found, err)
	}
	fail = false
	if _, err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutClaim(ctx, c); err != nil {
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
	if _, err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	var events []workerevent.Event
	s.PublishWorkerEvents(func(_ context.Context, _ pgx.Tx, item workerevent.Event) error {
		events = append(events, item)
		return nil
	})
	c.State, c.Session = supervise.StateRegistered, "session-2"
	if _, err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Kind != "launch" || events[0].Session != c.Session ||
		events[0].Start != "fresh" || events[0].Model != "@default" || events[0].Release != "v1" {
		t.Fatalf("launch events = %+v, want one fresh launch with its metadata for %s", events, c.Session)
	}
	c.State = supervise.StateShimConnected
	c.Generation++
	c.SessionRun.WorkerRelease, c.SessionRun.WorkerImage = "v2", "worker:v2"
	if _, err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	c.State = supervise.StateRegistered
	if _, err := s.PutClaim(ctx, c); err != nil {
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
	if _, err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	events := 0
	s.PublishWorkerEvents(func(context.Context, pgx.Tx, workerevent.Event) error {
		events++
		return errors.New("a prior release has no launch metadata")
	})
	c.State, c.Session = supervise.StateRegistered, "session-3"
	if _, err := s.PutClaim(ctx, c); err != nil {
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
	if _, err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	var events []workerevent.Event
	s.PublishWorkerEvents(func(_ context.Context, _ pgx.Tx, item workerevent.Event) error {
		events = append(events, item)
		return nil
	})
	c.State, c.Session = supervise.StateRegistered, "session-4"
	if _, err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Kind != "launch" || events[0].Session != c.Session {
		t.Fatalf("launch events = %+v, want exactly one for registration before hello", events)
	}
}

// The daemon keys every worker row by its own project and runs a claim of another project's issue
// that the operator spawned, so that claim's launch and end are queued as its own issue's are.
func TestAClaimOfAnotherProjectsIssueQueuesItsLaunchAndEnd(t *testing.T) {
	t.Parallel()
	for _, issue := range []string{"LEGION-901", "INFRA-901"} {
		t.Run(issue, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			s := migratedStore(t)
			c := stateClaim(t, issue, claim.RoleImplementer, supervise.StateShimConnected)
			c.SessionRun.WorkerModel, c.SessionRun.WorkerRelease = "@default", "v1"
			c.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: c.Token, Incarnation: "12:38", Tmux: &runtime.TmuxLocator{Window: "w", Pane: "p"}}
			if _, err := s.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}
			var events []string
			s.PublishWorkerEvents(func(_ context.Context, _ pgx.Tx, event workerevent.Event) error {
				events = append(events, event.Kind+":"+event.Issue)
				return nil
			})
			c.State, c.Session = supervise.StateRegistered, "session-901"
			if _, err := s.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}
			c.State, c.Locator = supervise.StateQueued, nil
			if _, err := s.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}
			if want := []string{"launch:" + issue, "end:" + issue}; !slices.Equal(events, want) {
				t.Fatalf("worker events = %v, want %v", events, want)
			}
		})
	}
}

// A resumed process that dies before it registers ran no session the lane saw it launch, so the
// lane carries one end for the process that registered and then the launch of the resume that did.
func TestAResumeThatDiesBeforeItRegistersQueuesNoSecondEnd(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := migratedStore(t)
	c := stateClaim(t, "LEGION-305", claim.RoleImplementer, supervise.StateReady)
	locator := func(incarnation string) *runtime.Locator {
		return &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: c.Token, Incarnation: incarnation, Tmux: &runtime.TmuxLocator{Window: "w", Pane: "p"}}
	}
	c.Session, c.Locator = "session-5", locator("12:40")
	c.SessionRun.WorkerModel, c.SessionRun.WorkerRelease = "@default", "v1"
	if _, err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	var events []string
	s.PublishWorkerEvents(func(_ context.Context, _ pgx.Tx, event workerevent.Event) error {
		events = append(events, event.Kind+":"+event.Session)
		return nil
	})
	writes := []func(){
		func() { c.State, c.Locator = supervise.StateQueued, nil },
		func() { c.State, c.Generation, c.Locator = supervise.StateLaunching, 2, locator("12:41") },
		func() { c.Locator = nil },
		func() { c.State, c.Generation, c.Locator = supervise.StateShimConnected, 3, locator("12:42") },
		func() { c.State = supervise.StateRegistered },
	}
	for _, write := range writes {
		write()
		if _, err := s.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"end:session-5", "launch:session-5"}; !slices.Equal(events, want) {
		t.Fatalf("worker events = %v, want %v", events, want)
	}
}
