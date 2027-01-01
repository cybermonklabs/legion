package daemon

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// failingControllerApps is a review App whose installation list GitHub answers 502.
type failingControllerApps struct{ sends *atomic.Int64 }

func (a failingControllerApps) InstalledOwners(context.Context, appauth.AppRole) ([]string, error) {
	a.sends.Add(1)
	return nil, &appauth.TransientError{Err: errors.New("GitHub App installation discovery failed (502)")}
}

func (failingControllerApps) Token(context.Context, appauth.AppRole, string) (appauth.Lease, error) {
	return appauth.Lease{}, errors.New("no lease: the installation list never answered")
}

func (a failingControllerApps) ReadToken(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return a.Token(ctx, role, owner)
}

type keeperReadsRig struct {
	t          *testing.T
	keeper     *controllerKeeper
	sup        *supervisor
	reads      *appauth.LaunchReads
	sends      *atomic.Int64
	logs       *syncBuffer
	credential runtime.ControllerCredential
	clock      time.Time
}

func newKeeperReadsRig(t *testing.T, state supervise.ClaimState) *keeperReadsRig {
	t.Helper()
	r := &keeperReadsRig{t: t, sends: &atomic.Int64{}, logs: &syncBuffer{}, clock: time.Now()}
	r.sup, _ = newOutboxSupervisor(t, "legion", t.TempDir())
	if state != "" {
		if _, _, err := createPinnedForTest(t, r.sup, context.Background(), supervise.Claim{Token: claim.ControllerToken("legion"),
			Project: "legion", Role: claim.RoleController, Generation: 1, State: state}); err != nil {
			t.Fatalf("create the %s controller: %v", state, err)
		}
	}
	r.keeper = newControllerKeeper(context.Background(), r.sup, "legion", time.Minute, slog.New(slog.NewJSONHandler(r.logs, nil)))
	r.keeper.now = func() time.Time { return r.clock }
	r.reads = appauth.NewLaunchReads(func() time.Time { return r.clock }, quietLogger())
	r.keeper.reads = r.reads
	r.credential = r.reads.ControllerCredential(failingControllerApps{sends: r.sends}, func(ghrepo.Repository) bool { return true },
		ghrepo.Renames{}, appauth.NewInstalled(), nil, quietLogger())
	return r
}

func (r *keeperReadsRig) keep() {
	r.t.Helper()
	if err := r.keeper.keep(); err != nil {
		r.t.Fatalf("keep: %v", err)
	}
	if m, ok := r.sup.Machine(claim.ControllerToken("legion")); ok {
		testwait.Returns(r.t, "the controller's machine's decisions in flight to end", m.Wait)
	}
}

// launch tries the controller's credential tries times and returns the GitHub sends they made.
func (r *keeperReadsRig) launch(tries int) int64 {
	r.t.Helper()
	before := r.sends.Load()
	for range tries {
		if _, err := r.credential(context.Background(), ""); err == nil {
			r.t.Fatal("the controller's credential minted, want GitHub's failure or a park")
		}
	}
	return r.sends.Load() - before
}

func TestTheKeeperBoundsTheGitHubReadsOfTheControllerLaunchesItStarts(t *testing.T) {
	t.Parallel()

	t.Run("a credential no chain holds is not bounded", func(t *testing.T) {
		t.Parallel()
		r := newKeeperReadsRig(t, "")
		if sends := r.launch(10); sends != 10 {
			t.Fatalf("ten tries out of a launch chain sent %d reads, want 10", sends)
		}
	})

	t.Run("a spawn request begins the chain", func(t *testing.T) {
		t.Parallel()
		r := newKeeperReadsRig(t, "")
		r.keep()
		if sends := r.launch(10); sends != 6 {
			t.Fatalf("ten tries after the keeper's spawn request sent %d reads, want 6: one send and five more, then parked", sends)
		}
	})

	t.Run("a relaunch names the parked read and keeps its timer", func(t *testing.T) {
		t.Parallel()
		r := newKeeperReadsRig(t, supervise.StateFailed)
		r.reads.Spawn()
		if sends := r.launch(7); sends != 6 {
			t.Fatalf("the first launch's tries sent %d reads, want 6", sends)
		}
		r.keep()
		r.clock = r.clock.Add(time.Minute)
		r.keep()
		said := r.logs.String()
		retried := ""
		for _, line := range strings.Split(said, "\n") {
			if strings.Contains(line, "controller: retrying the daemon's controller") {
				retried = line
			}
		}
		if !strings.Contains(retried, "is parked after failed GitHub reads") || !strings.Contains(retried, "next try: ") ||
			!strings.Contains(retried, "GitHub App installation discovery failed (502)") {
			t.Fatalf("the keeper's retry was logged %q, want its reason to name the parked read, its failure and its next trigger", retried)
		}
		if sends := r.launch(3); sends != 0 {
			t.Fatalf("the relaunch's tries sent %d reads, want none: the read stays parked until its hourly try", sends)
		}
	})

	t.Run("past the hourly tries, the keeper's relaunch wakes one try", func(t *testing.T) {
		t.Parallel()
		r := newKeeperReadsRig(t, supervise.StateFailed)
		r.reads.Spawn()
		if sends := r.launch(7); sends != 6 {
			t.Fatalf("the first launch's tries sent %d reads, want 6", sends)
		}
		r.keep()
		for try := range 24 {
			r.clock = r.clock.Add(time.Hour)
			if sends := r.launch(1); sends != 1 {
				t.Fatalf("hourly try %d sent %d reads, want 1", try+1, sends)
			}
		}
		r.clock = r.clock.Add(time.Hour)
		if sends := r.launch(1); sends != 0 {
			t.Fatalf("a try an hour after the 24th hourly try sent %d reads, want none: the hourly tries are spent", sends)
		}
		r.keep()
		if sends := r.launch(2); sends != 1 {
			t.Fatalf("two tries after the keeper's relaunch sent %d reads, want 1: the relaunch wakes one try", sends)
		}
	})

	t.Run("a running controller ends the chain", func(t *testing.T) {
		t.Parallel()
		r := newKeeperReadsRig(t, supervise.StateIdle)
		r.reads.Spawn()
		if sends := r.launch(7); sends != 6 {
			t.Fatalf("the launch's tries sent %d reads, want 6", sends)
		}
		r.keep()
		if sends := r.launch(1); sends != 1 {
			t.Fatalf("a credential refresh of the running controller sent %d reads, want 1: it reads as before", sends)
		}
	})
}
