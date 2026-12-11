package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A live process of a build before the CI loops side table, a server_processes row with no row
// in server_process_ci_loops, reads as one that runs the loops: a replica under
// DISPATCH_CI_LOOPS=intake beside it holds the three locks and writes no marker while that row
// heartbeats, and writes the marker once the row has lapsed. The earlier build's row is written as
// that build writes it, with the signing key every replica of the row signs with, so the replica's
// registration shares its keys.
func TestAnOlderBuildsRowReadsAsOneThatRunsTheLoops(t *testing.T) {
	t.Parallel()
	rig := newCILoopsRig(t)
	keys, err := auth.ParseSigningKeys(ciLoopsSigningKey)
	if err != nil {
		t.Fatal(err)
	}
	var earlier string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		insert into server_processes (instance, commit, signing_keys, schema_version, schema_creatable)
		values (gen_random_uuid(), 'earlier-build', $1, 3, 3)
		returning instance::text`, keys.Fingerprints()).Scan(&earlier); err != nil {
		t.Fatalf("insert the earlier build's registry row: %v", err)
	}
	heartbeating, stopHeartbeat := context.WithCancel(t.Context())
	defer stopHeartbeat()
	go func() {
		for heartbeating.Err() == nil {
			_, _ = rig.database.Pool.Exec(heartbeating, `update server_processes set heartbeat_at = now() where instance = $1`, earlier)
			select {
			case <-heartbeating.Done():
			case <-time.After(time.Second):
			}
		}
	}()
	stopped := rig.replica(t, ciLoopsIntake, nil)
	stopped.waitHealthy(t)
	testwait.WithinPolling(t, ciLoopsBound, 200*time.Millisecond, "the stopped replica to hold the three loops' locks", func() bool { return rig.held(t) })
	// A span, not an event: a marker written beside the earlier build's live row comes within the
	// replica's first registry checks, ciLoopsRegistryCheck apart.
	testwait.Span(t, 5*time.Second, "a stopped replica writes no marker while an earlier build's row is live")
	if revision := rig.marker(t); revision != 0 {
		t.Fatalf("the stopped replica wrote the marker (revision %d) beside a live earlier build's row:\n%s", revision, stopped.Output.String())
	}
	stopHeartbeat()
	rig.awaitLocksAndMarker(t, "the stopped replica to write the marker once the earlier build's row lapsed", 0)
}

// Without the App reader there is no reconcile or verify work to gate on coverage. The replica
// still holds all three locks and writes the stopped marker, but publishes no coverage ask.
func TestDispatchAsksForNoCoverageWithoutAReconciler(t *testing.T) {
	t.Parallel()
	rig := newCILoopsRig(t)
	conn := testnats.Connect(t, rig.natsURL)
	var asks atomic.Int64
	sub, err := conn.Subscribe(bus.IntakeCoverageAskSubject, func(*natsgo.Msg) { asks.Add(1) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	process := startDispatchProcessWith(t, rig.database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL:    rig.natsURL,
		SigningKey: ciLoopsSigningKey,
		Env:        map[string]string{ciLoopsSetting: ciLoopsIntake, "ENVOY_MACHINE_ID": ciLoopsMachineID},
	})
	process.waitHealthy(t)
	rig.awaitLocksAndMarker(t, "the replica with no App reader to hold the locks and write the marker", 0)
	testwait.Span(t, coverageAnswerWindow, "a replica with no reconcile or verify reader sends no first coverage ask")
	if got := asks.Load(); got != 0 {
		t.Fatalf("the replica with no App reader sent %d unused coverage asks", got)
	}
}

// The repair of missed CI-results runs runs under DISPATCH_CI_LOOPS=intake, within the
// ci-reconcile lock the replica holds and takes no second time: a completed CI-results run that no
// event delivered is listed and read from a fake GitHub, and its read recorded in Dispatch's
// Postgres (spec_check_run_reads), while the open head of the repository the processor covers,
// which the stub answerer names covered, is neither read from GitHub nor written in envoy_ci_state.
func TestTheCIResultsRepairRunsUnderIntake(t *testing.T) {
	t.Parallel()
	rig := newCILoopsRig(t)
	if _, err := rig.database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee, default_repo)
		values ('ACME', 'Acme', 'alice', $1)`, strings.ToLower(ciReconcileRepository)); err != nil {
		t.Fatalf("store the project that defaults to %s: %v", ciReconcileRepository, err)
	}
	seedCIReconcileHead(t, rig.database)
	var headReads atomic.Int64
	const runID = 4242
	run := map[string]any{
		"id": runID, "run_attempt": 1, "status": "completed", "conclusion": "success",
		"created_at": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), "updated_at": time.Now().Add(-50 * time.Minute).UTC().Format(time.RFC3339),
		"head_sha": ciReconcileHeadSHA, "head_branch": "main", "event": "workflow_dispatch", "path": contracts.CIResultsPath,
		"repository": map[string]any{"full_name": ciReconcileRepository},
	}
	write := func(w http.ResponseWriter, status int, payload any) {
		body, _ := json.Marshal(payload)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusOK, map[string]any{"id": 1, "app_slug": "ciloops", "permissions": map[string]string{"checks": "read", "actions": "read", "contents": "read"}})
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusCreated, map[string]any{"token": "ghs_ciloops", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/actions/workflows/{workflow...}", func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "ci-results.yaml") && !strings.Contains(r.URL.Path, "ci-results-push.yaml") {
			write(w, http.StatusOK, map[string]any{"total_count": 1, "workflow_runs": []any{run}})
			return
		}
		write(w, http.StatusOK, map[string]any{"total_count": 0, "workflow_runs": []any{}})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/actions/runs/{id}", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusOK, run)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/{objects}", func(w http.ResponseWriter, _ *http.Request) {
		headReads.Add(1)
		write(w, http.StatusOK, map[string]any{"total_count": 0, "check_runs": []any{}, "check_suites": []any{}})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app/hook/deliveries" {
			write(w, http.StatusOK, []any{})
			return
		}
		write(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
	})
	github := githubtest.Serve(t, githubtest.Spec{Handle: mux.ServeHTTP})
	_, pemText := githubapptest.Key(t)
	stub := newStubAnswerer(t, rig.natsURL)
	stub.covers([]string{strings.ToLower(ciReconcileRepository)}, nil)
	stopped := startDispatchProcessWith(t, rig.database.Pool.Config().ConnString(), dispatchOptions{NATSURL: rig.natsURL, SigningKey: ciLoopsSigningKey, Env: map[string]string{
		"DISPATCH_APP_CLIENT_ID":              ciLoopsClientID,
		"DISPATCH_APP_PEM_B64":                pemText,
		"DISPATCH_GITHUB_API_BASE":            github.URL,
		"DISPATCH_TEST_CI_RECONCILE_INTERVAL": "1s",
		"DISPATCH_TEST_CI_RECONCILE_AT_START": "1",
		// A pass bound at the 1-second interval ends before it reads the run.
		"DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE": clock.DeadlineAt(testwait.GiveUpAt(t)).String(),
		ciLoopsSetting:     ciLoopsIntake,
		"ENVOY_MACHINE_ID": ciLoopsMachineID,
	}})
	stopped.waitHealthy(t)
	runKey := specresults.RunKey{Repository: ciReconcileRepository, RunID: runID, Attempt: 1}
	testwait.Until(t, "the replica under intake to record the read of the CI-results run no event delivered", func() (string, bool) {
		_, found, err := specresults.ReadOf(t.Context(), rig.database.Pool, runKey)
		return fmt.Sprintf("found %t, %v\n%s", found, err, stopped.Output.String()), found
	})
	waitForCIReconcilePasses(t, stopped, "a pass that left the covered repository's head to the processor", func(passes []map[string]string) bool {
		for _, pass := range passes {
			if pass["heads_covered"] == "1" {
				return true
			}
		}
		return false
	})
	if n := headReads.Load(); n != 0 {
		t.Errorf("the replica under intake read the covered repository's head from GitHub %d times", n)
	}
	conn := testnats.Connect(t, rig.natsURL)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	bucket, err := js.KeyValue(bus.CIStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bucket.Get(cistore.Key(ciReconcileOwner, ciReconcileName, "7", ciReconcileHeadSHA)); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Errorf("the replica under intake wrote the covered repository's head in %s (%v)", bus.CIStateBucket, err)
	}
	if processes.CILoopsIntake != ciLoopsIntake {
		t.Fatalf("the test's setting %q is not processes.CILoopsIntake %q", ciLoopsIntake, processes.CILoopsIntake)
	}
}
