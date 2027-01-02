package main

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/verification"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

// recordingVerificationWriter stands in for the writer: it records each catch-up and the run, and
// fails its first catch-ups.
type recordingVerificationWriter struct {
	failures int

	mu     sync.Mutex
	calls  []string
	times  []time.Time
	now    func() time.Time
	leases duty.Leases
	wake   <-chan struct{}
	ran    chan struct{}
}

func (w *recordingVerificationWriter) CatchUp(context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls = append(w.calls, "catch-up")
	w.times = append(w.times, w.now())
	if w.failures > 0 {
		w.failures--
		return errors.New("the catch-up's read failed")
	}
	return nil
}

func (w *recordingVerificationWriter) Run(ctx context.Context, leases duty.Leases, wake <-chan struct{}) {
	w.mu.Lock()
	w.calls = append(w.calls, "run")
	w.leases, w.wake = leases, wake
	w.mu.Unlock()
	close(w.ran)
	<-ctx.Done()
}

// verificationWriterState is a worker's start with DISPATCH_VERIFICATION and
// DISPATCH_VERIFICATION_REPOS as given, its wakes configured and its lease callers reserved.
// Every reservation hands out the one lease pool, so each job that reserved a caller gets a lease
// value of its own here: a run handed another job's lease, or none, is told from the writer's.
func verificationWriterState(t *testing.T, database *store.Store, on bool, repos verification.RepoEntries) *startupState {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	callers := store.NewLeaseCallers(workerRole)
	leases, err := reserveBootLeases(workerRole, callers)
	if err != nil {
		t.Fatalf("reserve the worker's lease callers: %v", err)
	}
	for id, lease := range leases.jobs {
		if lease != nil {
			leases.jobs[id] = new(store.LeasePool)
		}
	}
	state := &startupState{
		ctx: ctx, cancel: cancel, database: database, met: metrics.New(),
		listenerHub: &pglisten.Hub{}, natsClient: &bus.Client{}, appCtx: &routes.AppContext{},
		runner: jobRunner{roles: workerRole}, leaseCallers: callers, leases: leases,
		boot: bootConfig{deliveryBootConfig: deliveryBootConfig{Verification: on, VerificationRepos: repos}},
	}
	state.configureWakes()
	return state
}

// TestTheVerificationWriterStartsOnlyWithItsEntries: with DISPATCH_VERIFICATION off, or on with no
// entry in DISPATCH_VERIFICATION_REPOS, the boot builds no writer, starts no job and listens on no
// owed channel, whatever App client it holds. On with an entry it listens on the owed channel and
// builds the writer on the merge window's primary App client and its App id, with the named check
// publisher of Dispatch verification; its job catches up once and then runs under its own lease,
// woken by that channel. A catch-up that fails runs again after a second, and the run starts only
// after a catch-up succeeds. With an entry but no App key, or an App client that names no App id,
// the boot builds no writer and says why.
func TestTheVerificationWriterStartsOnlyWithItsEntries(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, pem := githubtest.Key(t)
	gitHub, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.verification-writer", ID: 5341305, PEM: pem}, "http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	noID, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.verification-writer-no-id", PEM: pem}, "http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	entries := verification.RepoEntries{{Repo: "acme/widgets", Project: "ACME"}}
	name := jobs[jobVerificationWriter].name

	for _, tc := range []struct {
		name  string
		on    bool
		repos verification.RepoEntries
	}{
		{name: "the setting off", repos: entries},
		{name: "on with no entry", on: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state := verificationWriterState(t, database, tc.on, tc.repos)
			if state.wakes.verificationOwed != nil {
				t.Errorf("the boot listens on %s", verification.OwedChannel)
			}
			if writer, off := state.verificationWriter(gitHub); writer != nil || off != "" {
				t.Errorf("the boot built the writer %+v (off %q); want none, and no reason to log", writer, off)
			}
			state.startVerificationWriter()
			if slices.Contains(state.runner.started, name) {
				t.Errorf("the boot started %q: %q", name, state.runner.started)
			}
		})
	}

	t.Run("on with an entry", func(t *testing.T) {
		t.Parallel()
		state := verificationWriterState(t, database, true, entries)
		if state.wakes.verificationOwed == nil {
			t.Fatalf("the boot listens on no %s", verification.OwedChannel)
		}
		writer, off := state.verificationWriter(gitHub)
		if writer == nil {
			t.Fatalf("the boot built no writer: %s", off)
		}
		publisher, ok := writer.Publisher.(*mergewindow.CheckPublisher)
		if !ok || publisher.Pool != database.Pool || publisher.GitHub != gitHub || publisher.CheckName != checknames.DispatchVerificationCheck ||
			publisher.Tables != mergewindow.CheckRunTables || publisher.Log == nil || publisher.Clock == nil {
			t.Errorf("the writer's publisher is %#v; want the named check publisher of %q on the primary App client and the check run tables",
				writer.Publisher, checknames.DispatchVerificationCheck)
		}
		if ok && publisher.LogPrefix != "" {
			t.Errorf("the publisher logs under %q; want its own prefix, since the writer logs each post with its pull request and the writer's prefix there logs the post twice",
				publisher.LogPrefix)
		}
		if writer.AppID != 5341305 || writer.Pool != database.Pool || writer.Reader == nil || !slices.Equal(writer.Repos, entries) ||
			writer.Log == nil || writer.Clock == nil {
			t.Errorf("the writer is %+v; want App 5341305, the database's pool, a reader and the entries %v", writer, entries)
		}

		fake := clocktest.New(time.Date(2027, 1, 2, 6, 0, 0, 0, time.UTC))
		fake.MoveAtEachArm(t)
		recording := &recordingVerificationWriter{failures: 1, now: fake.Now, ran: make(chan struct{})}
		state.runVerificationWriter(recording, fake)
		testwait.Receive(t, "the writer's run to start", recording.ran)
		recording.mu.Lock()
		defer recording.mu.Unlock()
		if want := []string{"catch-up", "catch-up", "run"}; !slices.Equal(recording.calls, want) {
			t.Errorf("the writer's job called %q; want %q", recording.calls, want)
		}
		if len(recording.times) == 2 && recording.times[1].Sub(recording.times[0]) != time.Second {
			t.Errorf("the catch-up ran again %s after it failed; want 1s", recording.times[1].Sub(recording.times[0]))
		}
		if row := jobs[jobVerificationWriter]; !slices.Equal(row.callers, []string{"verification writer"}) || !slices.Equal(row.duties, []string{"verification-writer"}) {
			t.Errorf("the writer's job declares the callers %q and the leases %q; want the caller %q for the writer's lease %q",
				row.callers, row.duties, "verification writer", "verification-writer")
		}
		reserved := 0
		for _, caller := range state.leaseCallers.Reserved() {
			if caller == "verification writer" {
				reserved++
			}
		}
		if reserved != 1 {
			t.Errorf("the worker reserved %d lease callers named %q; want one", reserved, "verification writer")
		}
		if lease := state.leases.jobs[jobVerificationWriter]; lease == nil {
			t.Error("the writer's job holds no lease of its own")
		} else if recording.leases != duty.Leases(lease) {
			took := "no job's lease"
			for id, other := range state.leases.jobs {
				if other != nil && duty.Leases(other) == recording.leases {
					took = "the lease of " + jobs[id].name
				}
			}
			t.Errorf("the run took %s; want the writer's own", took)
		}
		if recording.wake != state.wakes.verificationOwed {
			t.Error("the run is woken by another channel than the owed channel's")
		}
		if !slices.Contains(state.runner.started, name) {
			t.Errorf("the boot did not record %q among its jobs: %q", name, state.runner.started)
		}
	})

	t.Run("an entry without the App", func(t *testing.T) {
		t.Parallel()
		state := verificationWriterState(t, database, true, entries)
		for _, client := range []*githubapp.Client{nil, noID} {
			if writer, off := state.verificationWriter(client); writer != nil || off == "" {
				t.Errorf("with the App client %v the boot built %+v (off %q); want no writer and a reason", client, writer, off)
			}
		}
		state.startVerificationWriter()
		if slices.Contains(state.runner.started, name) {
			t.Errorf("the boot started %q with no App key: %q", name, state.runner.started)
		}
	})
}
