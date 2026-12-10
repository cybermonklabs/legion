package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The hand-over on Dispatch's side (R11 of dispatch://INFRA-8421): a replica started with
// DISPATCH_CI_LOOPS=intake runs none of the CI reconcile pass, the verify loop and the webhook
// redelivery sweep, holds their three session locks for as long as it runs, and once it holds
// them and the registry shows no live process that runs the loops it writes the stopped marker,
// the key stopped of envoy_webhook_redelivery, and again before its keys' age limit ends it. The
// tests run real envoy-dispatch processes, two of them on one test database where a row needs
// two, beside a NATS server of the test's own and the fake GitHub App webhook.

// ciLoopsSetting is the Dispatch setting of R11, and ciLoopsIntake its value that stops the loops.
const (
	ciLoopsSetting = "DISPATCH_CI_LOOPS"
	ciLoopsIntake  = "intake"
)

// ciLoopsMarkerInterval is the test's own interval of the stopped replica's rewrite of the marker,
// the setting a test gives in place of the 10 minutes production waits.
const ciLoopsMarkerInterval = "DISPATCH_TEST_CI_LOOPS_MARKER_INTERVAL"

// ciLoopsMachineID is ENVOY_MACHINE_ID of a replica under DISPATCH_CI_LOOPS=intake, which requires
// it: the machine id its NATS user is granted under, which names its coverage asks' replies.
const ciLoopsMachineID = "example-dispatch"

// ciLoopsClientID is the GitHub App the replicas sign in as, and the fake webhook's.
const ciLoopsClientID = "Iv1.ciloops"

// ciLoopsSigningKey is the one DISPATCH_SIGNING_KEY every replica of a row signs its cookies with,
// as every process serving one database must.
const ciLoopsSigningKey = "ci-loops-signing-key"

// webhookRedeliveryLease is the webhook redelivery sweep's lock (redeliver.Lease), written here as
// the string: the name is the contract between two envoy-dispatch processes of two builds.
const webhookRedeliveryLease = "webhook-redelivery"

// ciLoopLeases are the three loops' locks, in the order a stopped replica takes them.
var ciLoopLeases = []string{cireconcile.Lease, cireconcile.VerifyLease, webhookRedeliveryLease}

// ciLoopsBound is how long a row waits for a replica to take, or another to take over, the locks
// and the marker: far past a replica's start and the registry's live window.
const ciLoopsBound = 60 * time.Second

// ciLoopsRig is one row's test database, NATS server and fake GitHub App webhook.
type ciLoopsRig struct {
	database *store.Store
	natsURL  string
	pem      string
	github   *githubapptest.Webhook
}

func newCILoopsRig(t *testing.T) *ciLoopsRig {
	t.Helper()
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	makeCIStateBucket(t, natsURL)
	key, pem := githubapptest.Key(t)
	return &ciLoopsRig{database: database, natsURL: natsURL, pem: pem, github: githubapptest.NewWebhook(t, &key.PublicKey, ciLoopsClientID, nil)}
}

// replica starts an envoy-dispatch process on the rig with the GitHub App, so each of the three
// loops can run, each loop's interval a second, and loops as its DISPATCH_CI_LOOPS, unset where
// empty; env adds settings of the row's own.
func (r *ciLoopsRig) replica(t *testing.T, loops string, env map[string]string) *dispatchProcess {
	t.Helper()
	settings := map[string]string{
		"DISPATCH_APP_CLIENT_ID":              ciLoopsClientID,
		"DISPATCH_APP_PEM_B64":                r.pem,
		"DISPATCH_GITHUB_API_BASE":            r.github.URL(),
		"DISPATCH_TEST_CI_RECONCILE_INTERVAL": "1s",
		"DISPATCH_TEST_CI_RECONCILE_AT_START": "1",
		"DISPATCH_TEST_REDELIVERY_INTERVAL":   "1s",
	}
	if loops != "" {
		settings[ciLoopsSetting] = loops
	}
	if loops == ciLoopsIntake {
		settings["ENVOY_MACHINE_ID"] = ciLoopsMachineID
	}
	for name, value := range env {
		settings[name] = value
	}
	return startDispatchProcessWith(t, r.database.Pool.Config().ConnString(), dispatchOptions{NATSURL: r.natsURL, SigningKey: ciLoopsSigningKey, Env: settings})
}

// held reports whether every one of the three loops' locks is held, by any process.
func (r *ciLoopsRig) held(t *testing.T) bool {
	t.Helper()
	for _, name := range ciLoopLeases {
		held, err := duty.LeaseHeld(t.Context(), r.database.Pool, name)
		if err != nil {
			t.Fatalf("read the lock %s: %v", name, err)
		}
		if !held {
			return false
		}
	}
	return true
}

// marker is the stopped marker's revision, or 0 where envoy_webhook_redelivery holds none.
func (r *ciLoopsRig) marker(t *testing.T) uint64 {
	t.Helper()
	conn := testnats.Connect(t, r.natsURL)
	defer conn.Close()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}
	bucket, err := js.KeyValue(bus.WebhookRedeliveryBucket)
	if errors.Is(err, natsgo.ErrBucketNotFound) {
		return 0
	}
	if err != nil {
		t.Fatalf("open %s: %v", bus.WebhookRedeliveryBucket, err)
	}
	entry, err := bucket.Get("stopped")
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return 0
	}
	if err != nil {
		t.Fatalf("read the stopped marker: %v", err)
	}
	return entry.Revision()
}

// awaitLocksAndMarker waits until the three locks are held and the marker's revision is past
// after, and answers that revision.
func (r *ciLoopsRig) awaitLocksAndMarker(t *testing.T, what string, after uint64) uint64 {
	t.Helper()
	var revision uint64
	testwait.WithinPolling(t, ciLoopsBound, 200*time.Millisecond, what, func() bool {
		revision = r.marker(t)
		return r.held(t) && revision > after
	})
	return revision
}

// ranLine and skippedLine are the duty lines of a leased loop's pass that ran and one that found
// its lock held elsewhere (duty.Exclusive).
func ranLine(lease string) string { return `msg="dispatch duty: leased pass ran" lease=` + lease }
func skippedLine(lease string) string {
	return `msg="dispatch duty: leased pass skipped" lease=` + lease
}

// requireNoPassRan requires that process ran no pass of a loop a stopped replica holds the lock of.
func requireNoPassRan(t *testing.T, process *dispatchProcess) {
	t.Helper()
	for _, lease := range ciLoopLeases {
		if strings.Contains(process.Output.String(), ranLine(lease)) {
			t.Errorf("an old replica ran a pass of %s while a stopped replica held its lock:\n%s", lease, process.Output.String())
		}
	}
}

// A replica under DISPATCH_CI_LOOPS=intake holds each of the three loops' locks, so an old
// replica beside it, of the default setting, finds each held and skips its passes.
func TestAStoppedReplicaHoldsEachLoopsLock(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	rig := newCILoopsRig(t)
	stopped := rig.replica(t, ciLoopsIntake, nil)
	stopped.waitHealthy(t)
	testwait.WithinPolling(t, ciLoopsBound, 200*time.Millisecond, "the stopped replica to hold the three loops' locks", func() bool { return rig.held(t) })
	t.Run("each lock on its loop's reservation", func(t *testing.T) {
		// The replica started, so leaseCallers.Complete counted no fourth caller beside the
		// reservations it had in every configuration (store.LeasePoolSize stays 33); and its three
		// locks are held by three sessions, one connection of the lease pool each, the reservations
		// "CI reconcile", "CI verify" and "webhook redelivery" its loops hold in dispatch mode.
		if strings.Contains(stopped.Output.String(), "the lease pool's callers are not its connections") {
			t.Fatalf("the stopped replica's lease pool callers are not its connections:\n%s", stopped.Output.String())
		}
		var sessions int
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select count(distinct pid) from pg_locks
			where locktype = 'advisory' and granted and objsubid = 2
			  and database = (select oid from pg_database where datname = current_database())
			  and objid = any (select hashtext(name)::oid from unnest($1::text[]) name)`, ciLoopLeases).Scan(&sessions); err != nil {
			t.Fatalf("read the sessions that hold the three locks: %v", err)
		}
		if sessions != len(ciLoopLeases) {
			t.Errorf("the three locks are held by %d sessions, want one connection each (%d)", sessions, len(ciLoopLeases))
		}
		if store.LeasePoolSize != 33 || store.ConnectionsPerProcess != 124 {
			t.Errorf("store.LeasePoolSize = %d and store.ConnectionsPerProcess = %d, want 33 and 124: the holds take no reservation of their own", store.LeasePoolSize, store.ConnectionsPerProcess)
		}
	})
	old := rig.replica(t, "", nil)
	old.waitHealthy(t)
	old.WaitForOutput(t, skippedLine(cireconcile.Lease), skippedLine(webhookRedeliveryLease))
	requireNoPassRan(t, old)
}

// Two replicas under DISPATCH_CI_LOOPS=intake started together leave one of them holding all
// three locks, all three or none in order: so one writes the marker, which neither would where
// they split the locks.
func TestTwoStoppedReplicasLeaveOneHolderOfAllThreeLocks(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	rig := newCILoopsRig(t)
	first, second := rig.replica(t, ciLoopsIntake, nil), rig.replica(t, ciLoopsIntake, nil)
	first.waitHealthy(t)
	second.waitHealthy(t)
	rig.awaitLocksAndMarker(t, "one of two stopped replicas to hold the three locks and write the marker", 0)
}

// When the replica that holds the three locks dies, Postgres ends its session and its locks, and
// the other replica under DISPATCH_CI_LOOPS=intake takes all three and writes the marker again.
func TestTheOtherReplicaTakesTheLocksWhenTheHolderDies(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	rig := newCILoopsRig(t)
	holder := rig.replica(t, ciLoopsIntake, nil)
	holder.waitHealthy(t)
	written := rig.awaitLocksAndMarker(t, "the first stopped replica to hold the three locks and write the marker", 0)
	other := rig.replica(t, ciLoopsIntake, nil)
	other.waitHealthy(t)
	stopReplica(t, holder, syscall.SIGKILL)
	rig.awaitLocksAndMarker(t, "the other stopped replica to take the three locks and write the marker again", written)
}

// The stopped replica writes the marker only once the registry shows no live process that runs
// the loops: beside an old replica of the default setting it holds the locks it can take and
// writes no marker, and once that replica has stopped it writes one.
func TestTheMarkerWaitsForNoLiveProcessThatRunsTheLoops(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	rig := newCILoopsRig(t)
	old := rig.replica(t, "", nil)
	old.waitHealthy(t)
	old.WaitForOutput(t, ranLine(cireconcile.Lease))
	stopped := rig.replica(t, ciLoopsIntake, nil)
	stopped.waitHealthy(t)
	// A span, not an event: a marker written beside the live old replica comes within its first
	// attempts, each a second apart at most (the loops' intervals here).
	testwait.Span(t, 5*time.Second, "a stopped replica writes no marker while a live process runs the loops")
	if revision := rig.marker(t); revision != 0 {
		t.Fatalf("the stopped replica wrote the marker (revision %d) while the old replica, which runs the loops, was live:\n%s", revision, stopped.Output.String())
	}
	stopReplica(t, old, syscall.SIGTERM)
	rig.awaitLocksAndMarker(t, "the stopped replica to write the marker once no live process runs the loops", 0)
}

// Once the marker is written, an old replica of the default setting that starts beside the
// stopped one runs no pass of the three loops: each lock is held.
func TestNoOldLoopRunsAfterTheMarker(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	rig := newCILoopsRig(t)
	stopped := rig.replica(t, ciLoopsIntake, nil)
	stopped.waitHealthy(t)
	rig.awaitLocksAndMarker(t, "the stopped replica to hold the three locks and write the marker", 0)
	old := rig.replica(t, "", nil)
	old.waitHealthy(t)
	old.WaitForOutput(t, skippedLine(cireconcile.Lease), skippedLine(webhookRedeliveryLease))
	requireNoPassRan(t, old)
}

// The stopped replica writes the marker again while it holds the locks, every 10 minutes in
// production and every second here (ciLoopsMarkerInterval), so the bucket's 72-hour age limit
// never ends a marker a live replica keeps.
func TestTheStoppedReplicaRewritesTheMarkerBeforeItExpires(t *testing.T) {
	t.Parallel()
	rig := newCILoopsRig(t)
	stopped := rig.replica(t, ciLoopsIntake, map[string]string{ciLoopsMarkerInterval: "1s"})
	stopped.waitHealthy(t)
	first := rig.awaitLocksAndMarker(t, "the stopped replica to write the marker", 0)
	second := rig.awaitLocksAndMarker(t, "the stopped replica to write the marker again", first)
	rig.awaitLocksAndMarker(t, "the stopped replica to write the marker a third time", second)
}

// envoy-dispatch redeliver-webhooks, which writes the App sweep's records with no lock, refuses to
// run while the stopped marker exists, naming it, and asks GitHub for nothing.
func TestRedeliverWebhooksRefusesWhileTheMarkerExists(t *testing.T) {
	t.Parallel()
	rig := newCILoopsRig(t)
	conn := testnats.Connect(t, rig.natsURL)
	t.Cleanup(conn.Close)
	bucket := testnats.CreateKeyValueOn(t, conn, &natsgo.KeyValueConfig{Bucket: bus.WebhookRedeliveryBucket, TTL: 72 * time.Hour, Storage: natsgo.FileStorage})
	if _, err := bucket.Put("stopped", []byte(`{"replica":"example-replica","at":"2026-12-07T12:00:00Z"}`)); err != nil {
		t.Fatalf("write the stopped marker: %v", err)
	}
	var stdout, stderr bytes.Buffer
	code := runSubcommand(context.Background(), []string{"redeliver-webhooks", "--since", "1h"}, envGetter(map[string]string{
		"NATS_URLS":                rig.natsURL,
		"DATABASE_URL":             rig.database.Pool.Config().ConnString(),
		"XDG_CONFIG_HOME":          t.TempDir(),
		"DISPATCH_APP_CLIENT_ID":   ciLoopsClientID,
		"DISPATCH_APP_PEM_B64":     rig.pem,
		"DISPATCH_GITHUB_API_BASE": rig.github.URL(),
	}), &stdout, &stderr)
	written := stdout.String() + stderr.String()
	if code == 0 || !strings.Contains(written, "stopped") {
		t.Errorf("redeliver-webhooks beside the stopped marker: exit %d, output %q; want a refusal naming the marker", code, written)
	}
	if listings := rig.github.Listings(); listings != 0 {
		t.Errorf("redeliver-webhooks beside the stopped marker listed the App's deliveries %d times", listings)
	}
}

// A replica with the default setting, and one with DISPATCH_CI_LOOPS=dispatch, runs the three
// loops as today: each starts the CI reconcile pass with its verify loop and the webhook
// redelivery sweep, and runs passes of the reconcile and the sweep under their locks.
func TestTheDefaultSettingRunsTheThreeLoops(t *testing.T) {
	t.Parallel()
	rig := newCILoopsRig(t)
	for _, loops := range []string{"", "dispatch"} {
		replica := rig.replica(t, loops, nil)
		replica.waitHealthy(t)
		replica.WaitForOutput(t,
			`msg="dispatch: reconciling the CI records GitHub's webhook never delivered"`,
			`msg="dispatch: redelivering the GitHub App webhook's failed deliveries"`,
			ranLine(cireconcile.Lease),
			ranLine(webhookRedeliveryLease),
		)
		stopReplica(t, replica, syscall.SIGTERM)
	}
}

// stopReplica sends process sig, SIGKILL for a replica that dies with no chance to finish anything
// and SIGTERM for one that stops in order, and returns once it has exited.
func stopReplica(t *testing.T, process *dispatchProcess, sig syscall.Signal) {
	t.Helper()
	if err := process.Cmd.Process.Signal(sig); err != nil {
		t.Fatalf("send %v to the replica: %v", sig, err)
	}
	testwait.Receive(t, "the replica to exit", process.Exited)
}
