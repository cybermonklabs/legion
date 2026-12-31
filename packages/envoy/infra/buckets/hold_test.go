package buckets

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/jsm.go"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/fixtureenv"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/holdrecord/holdrecordtest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func startHoldStack(t testing.TB, opts holdtest.Options) *holdtest.Stack[*holdrecordtest.Broker, *oidctest.Issuer] {
	t.Helper()
	if strings.TrimSpace(os.Getenv("BROKER_TEST_DATABASE_URL")) == "" {
		t.Fatalf("buckets: BROKER_TEST_DATABASE_URL is unset or empty; the hold tests require Postgres")
	}
	broker, issuer := holdrecordtest.Start(t), oidctest.New(t)
	probeKey := issuer.PublishKey(t, "holdtest-probe-key")
	return holdtest.StartWith(t, holdtest.StackDeps[*holdrecordtest.Broker, *oidctest.Issuer]{
		Broker: broker, Pool: broker.Pool, VerifyKey: broker.VerifyKey,
		HoldView: broker.HoldView, Client: broker.Client,
		OperatorAccount: holdrecordtest.OperatorAccount, OperatorToken: holdrecordtest.OperatorToken,
		ProbeIssuer: issuer,
		MintProbe: func(subject string, audience []string, expiry time.Time) string {
			return issuer.Mint(t, probeKey, map[string]any{"iss": issuer.URL(), "sub": subject, "aud": audience,
				"iat": time.Now().Add(-time.Minute).Unix(), "exp": expiry.Unix()})
		},
	}, opts)
}

// heldBuckets is a buckets hold row's surrounding: holdtest's whole stack (the broker's real hold
// routes on a test Postgres, the callout cluster, the real auth service reading the row, the hub's
// Kubernetes objects with the chart's render), the Operator the command reaches both through,
// the Deps that hand both to the command, and the command's waits.
type heldBuckets struct {
	t     *testing.T
	s     *holdtest.Stack[*holdrecordtest.Broker, *oidctest.Issuer]
	op    *writerhold.Operator
	d     writerhold.Deps
	waits waits
}

// stackDisks is writerhold.Disks over holdtest's disks, by the disk's name.
type stackDisks struct{ *holdtest.Disks }

func (d stackDisks) DiskID(_ context.Context, disk writerhold.DiskRef) (uint64, error) {
	return d.ID(disk.Name)
}

func newHeldBuckets(t *testing.T) *heldBuckets {
	t.Helper()
	t.Setenv(bus.ReplicasEnvVar, "3")
	s := startHoldStack(t, holdtest.Options{})
	op := &writerhold.Operator{
		Hub: writerhold.Hub{Host: writerhold.KubeHub{Client: s.Kube.Client, Namespace: holdtest.Namespace, StatefulSet: holdtest.StatefulSet,
			ConfigMap: holdtest.ConfigMap, Forward: s.Kube, Disks: stackDisks{holdtest.NewDisks(len(s.Cluster.Servers))}}},
		Kube:         s.Kube.Client,
		URLs:         s.Cluster.URLs(),
		Connect:      s.ConnectOperator,
		ProbeToken:   func() (string, error) { return s.ProbeToken(), nil },
		RestartLimit: 3 * time.Minute,
	}
	h := &heldBuckets{t: t, s: s, op: op, waits: productionWaits(clock.Real())}
	h.d = writerhold.Deps{
		Records: func(context.Context, writerhold.HubFlags, bool) (*holdrecord.Client, error) {
			return s.Broker.Client(t), nil
		},
		Operator: func(context.Context, writerhold.HubFlags) (*writerhold.Operator, error) { return op, nil },
	}
	s.SeedProtectedStreams(t)
	return h
}

// run runs `envoy-infra buckets <args>` with the hold's flags, which the row's Deps stand in for.
// A restore given no --hold while the row is held runs in that hold: the backup's (backupNow).
func (h *heldBuckets) run(args ...string) (int, string, string) {
	h.t.Helper()
	full := append(append([]string{}, args...), "--broker-url", "https://broker.holdtest", "--token-file", "/dev/null",
		"--verify-keys", "AAAA", "--signing-key-secret", "projects/holdtest/secrets/"+writerhold.SigningKeySecret,
		"--nats", h.s.Cluster.URL(), "--reason", "the row's "+args[0])
	if args[0] == "restore" && !slices.Contains(args, "--hold") {
		if row := h.row(); row.Phase == natsgrant.OperatorPhaseHeld {
			full = append(full, "--hold", row.HoldID)
		}
	}
	if !slices.Contains(full, "--hold") {
		full = append(full, "--probe-token-file", "/dev/null")
	}
	code, stdout, stderr := runCommandWaiting(h.t, h.waits, os.LookupEnv, h.d, nil, full...)
	h.t.Logf("envoy-infra buckets %s: exit %d\n%s%s", strings.Join(args, " "), code, stdout, stderr)
	return code, stdout, stderr
}

// row reads the hold row.
func (h *heldBuckets) row() holdrecord.Row {
	h.t.Helper()
	row, err := h.s.Records.Row(context.Background())
	if err != nil {
		h.t.Fatal(err)
	}
	return row
}

// release ends the row's hold and awaits stream leaders.
// Unlike `hold release`, this helper does not remove barrier keys.
func (h *heldBuckets) release() {
	h.t.Helper()
	row := h.row()
	if row.Phase != natsgrant.OperatorPhaseHeld {
		h.t.Fatalf("the row is %s, not held", row.Phase)
	}
	h.s.Release(h.t, row.HoldID)
	h.s.AwaitStreamLeaders(h.t, protected())
}

// protected are the protected streams the hold's preflight reads.
func protected() []string {
	names := []string{bus.Stream}
	for _, bucket := range holdtest.ProtectedBuckets() {
		names = append(names, "KV_"+bucket)
	}
	return names
}

// writer is a listener of machine that writes key after key into bucket until stopped, as a
// listener does, reconnecting; it records each write the hub acknowledged, each write it finished,
// acknowledged or not, and when the hub refused its reconnect. It stops at end, or when the test
// ends.
type writer struct {
	nc      *natsgo.Conn
	refused chan struct{}
	once    sync.Once
	acked   atomic.Int64
	lastAck atomic.Int64 // unix nano of the latest acknowledged write
	// attempts counts the writes whose publish has returned, acknowledged or refused, each counted
	// after acked has counted it if it was acknowledged.
	attempts atomic.Int64
	// refusedAt is when the hub first refused the writer's reconnect, unix nano.
	refusedAt atomic.Int64
	stop      chan struct{}
	stopOnce  sync.Once
	finished  chan struct{}
}

func (h *heldBuckets) startWriter(machine, name, bucket string) *writer {
	h.t.Helper()
	w := &writer{refused: make(chan struct{}), stop: make(chan struct{}), finished: make(chan struct{})}
	nc, err := natsgo.Connect(h.s.Cluster.URL(), h.s.ListenerCredential(machine), natsgo.Name(name),
		natsgo.MaxReconnects(-1), natsgo.ReconnectWait(100*time.Millisecond), natsgo.Timeout(10*time.Second),
		natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
			if errors.Is(err, natsgo.ErrAuthorization) {
				w.once.Do(func() { w.refusedAt.Store(time.Now().UnixNano()); close(w.refused) })
			}
		}))
	if err != nil {
		h.t.Fatalf("the writer %s was refused before the hold: %v", name, err)
	}
	w.nc = nc
	h.t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	if err != nil {
		h.t.Fatal(err)
	}
	go func() {
		defer close(w.finished)
		for i := 0; ; i++ {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			if _, err := js.Publish(ctx, "$KV."+bucket+"."+name+"-"+fmt.Sprint(i), []byte("written")); err == nil {
				w.acked.Add(1)
				w.lastAck.Store(time.Now().UnixNano())
			}
			cancel()
			w.attempts.Add(1)
			// The listener's own pace between two writes, a span of the stand-in's (Within), which
			// its stop cuts short.
			if _, stopped := testwait.Within(w.stop, 50*time.Millisecond); stopped {
				return
			}
		}
	}()
	h.t.Cleanup(w.end)
	testwait.Eventually(h.t, "the writer's first acknowledged write", func() bool { return w.acked.Load() > 0 })
	return w
}

// end stops the writer and waits for its last write; a second end returns at once.
func (w *writer) end() {
	w.stopOnce.Do(func() { close(w.stop) })
	<-w.finished
}

// An acknowledged write of the writer's after its server's restart disconnected it, and the hub
// refused its reconnect, is a write the bucket's change can lose: the change runs after hold set's
// report, which comes after every server's restart, so the writer's last ack must precede its
// refusal. A write acknowledged before its server restarted lands before the change and is the
// command's to replace, as a recreate replaces every key.
func (h *heldBuckets) noAckAfter(w *writer, since time.Time) {
	h.t.Helper()
	if last := time.Unix(0, w.lastAck.Load()); last.After(since) {
		h.t.Fatalf("the writer's write was acknowledged at %s, after the hub refused its reconnect at %s", last.Format(time.RFC3339Nano), since.Format(time.RFC3339Nano))
	}
}

// refusedTime is when the hub first refused the writer's reconnect.
func (w *writer) refusedTime() time.Time { return time.Unix(0, w.refusedAt.Load()) }

// The old fence's first bypass, a writer on a machine nobody listed: a listener connected before the
// hold is disconnected by its server's restart, its reconnect is refused, and `buckets recreate`
// loses no acknowledged write, since none is acknowledged from the hold's move to held to its
// release. The control is the same recreate's change under a hold whose steps never ran
// (HoldWithoutTheSteps: the row held, no server restarted), on the operator's connection, beside
// the same listener: the listener's writes are acknowledged by the new bucket throughout, so a
// writer connected before the row turned held gets past a hold that restarted no server.
func TestHoldBypassUnlistedMachine(t *testing.T) {
	h := newHeldBuckets(t)
	w := h.startWriter(holdtest.ListenerMachines[2], "envoy-listener", bus.SessionBucket)

	code, stdout, _ := h.recreateHeld(bus.SessionBucket)
	if code != 0 || !strings.Contains(stdout, "buckets recreate done") {
		t.Fatalf("buckets recreate = %d\n%s", code, stdout)
	}
	select {
	case <-w.refused:
	case <-time.After(30 * time.Second):
		t.Fatal("the listener's reconnect during the hold was not refused")
	}
	h.noAckAfter(w, w.refusedTime())
	// The absence of an acknowledgment during the hold, read once the writer has finished a write it
	// began after the reading of acked: the attempt that ends at attempts+1 may have begun before
	// that reading, and the one that ends at attempts+2 began after it.
	acked := w.acked.Load()
	attempts := w.attempts.Load()
	testwait.Eventually(t, "a write of the listener's begun and finished during the hold", func() bool { return w.attempts.Load() >= attempts+2 })
	if w.acked.Load() != acked {
		t.Fatal("the listener's writes were acknowledged during the hold")
	}
	w.end()
	h.release()

	// The control: the change under a hold whose steps never ran, beside a running listener.
	w = h.startWriter(holdtest.ListenerMachines[2], "envoy-listener", bus.SessionBucket)
	nc, err := h.s.ConnectOperator(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	before := w.acked.Load()
	// Under the released grant the operator cannot delete; the change runs as the test's own
	// operator under a hold of no steps (HoldWithoutTheSteps), which restarts nothing.
	id := h.s.Prepare(t, holdrecord.WorkflowBucketsRecreate)
	h.s.HoldWithoutTheSteps(t, id)
	nc.Close()
	nc, err = h.s.ConnectOperator(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := recreate(context.Background(), productionWaits(clock.Real()), nc, &bytes.Buffer{}, []string{bus.SessionBucket}, 3, 0); err != nil {
		t.Fatalf("control: the change with nothing held: %v", err)
	}
	testwait.Eventually(t, "the listener's writes acknowledged by the new bucket", func() bool { return w.acked.Load() > before+3 })
	t.Logf("control: with nothing held, the listener's writes kept being acknowledged through the recreate (%d acks)", w.acked.Load()-before)
	w.end()
}

// The old fence's second bypass, a renamed binary: a listener whose connection is named /tmp/worker,
// which the old fence's process-name filter missed, is disconnected by the hold's restart and its
// reconnect refused, as any client but the operator is. The control is that it is a writer: before
// the hold its writes are acknowledged.
func TestHoldBypassRenamedBinary(t *testing.T) {
	h := newHeldBuckets(t)
	w := h.startWriter(holdtest.ListenerMachines[1], "/tmp/worker", bus.SessionBucket)
	t.Logf("control: the renamed writer's writes are acknowledged before the hold (%d)", w.acked.Load())

	code, stdout, _ := h.recreateHeld(bus.SessionBucket)
	if code != 0 {
		t.Fatalf("buckets recreate = %d\n%s", code, stdout)
	}
	select {
	case <-w.refused:
	case <-time.After(30 * time.Second):
		t.Fatal("the renamed writer's reconnect during the hold was not refused")
	}
	h.noAckAfter(w, w.refusedTime())
	w.end()
}

// The old fence's third bypass, a writer that starts after the proof: during the hold, after its
// report, a listener's connect is refused, so it creates and writes nothing until the release; then
// it connects and writes, which is the control that it is a writer.
func TestHoldBypassWriterAfterTheProof(t *testing.T) {
	h := newHeldBuckets(t)
	code, stdout, _ := h.recreateHeld(bus.RoleClaimBucket)
	if code != 0 {
		t.Fatalf("buckets recreate = %d\n%s", code, stdout)
	}
	for _, machine := range holdtest.ListenerMachines {
		nc, err := natsgo.Connect(h.s.Cluster.URL(), h.s.ListenerCredential(machine), natsgo.NoReconnect(), natsgo.Timeout(10*time.Second))
		if err == nil {
			nc.Close()
			t.Fatalf("listener %s connected during the hold", machine)
		}
		if !errors.Is(err, natsgo.ErrAuthorization) {
			t.Fatalf("listener %s's connect during the hold failed for another reason: %v", machine, err)
		}
	}
	h.release()
	w := h.startWriter(holdtest.ListenerMachines[0], "envoy-listener", bus.RoleClaimBucket)
	t.Logf("control: after the release the listener writes (%d acks)", w.acked.Load())
	w.end()
}

// backupNow backs up buckets as `buckets backup --workflow restore`, which prepares and sets a
// buckets-restore hold and backs up as its first command, and returns the backup's directory. The
// hold stays set for the restore that follows (run's restore with no --hold runs in it).
func (h *heldBuckets) backupNow(buckets ...string) string {
	h.t.Helper()
	return h.backupInto("restore", buckets...)
}

// backupInto backs up buckets as `buckets backup --workflow <workflow>` (recreate or restore),
// which prepares and sets that hold and backs up as its first command, and returns the backup's
// directory. The hold stays set for the command that follows.
func (h *heldBuckets) backupInto(workflow string, buckets ...string) string {
	h.t.Helper()
	dir := filepath.Join(h.t.TempDir(), "backup-"+workflow)
	args := []string{"backup", "--workflow", workflow, "--to", dir}
	for _, bucket := range buckets {
		args = append(args, "--bucket", bucket)
	}
	if code, stdout, stderr := h.run(args...); code != 0 {
		h.t.Fatalf("buckets backup = %d\n%s%s", code, stdout, stderr)
	}
	return dir
}

// recreateHeld runs `buckets recreate` as the table admits it: first `buckets backup --workflow
// recreate` of the same buckets, which sets the buckets-recreate hold, then the recreate in it.
func (h *heldBuckets) recreateHeld(buckets ...string) (int, string, string) {
	h.t.Helper()
	h.backupInto("recreate", buckets...)
	args := []string{"recreate", "--hold", h.row().HoldID}
	for _, bucket := range buckets {
		args = append(args, "--bucket", bucket)
	}
	return h.run(args...)
}

// `buckets recreate` deletes only a bucket its hold's backup covered: before any delete it reads
// the hold's done `buckets backup` entry and that backup's manifest, and refuses, naming the
// bucket, unless the manifest hashes to the sha256 that signed entry records, the entry records
// the bucket's archive sha256, and the archive is there, of the bucket's stream, hashing to it
// (backupCovers). A backup of envoy_roles alone, then a recreate of envoy_roles and
// envoy_interests: refused naming envoy_interests, and neither bucket is deleted (each keeps its
// created time). A manifest that is gone refuses every bucket. The control is the recreate of the
// bucket the backup covered, which is done; a recreate that does not check its backup deletes
// envoy_interests, which no backup held.
func TestHoldRecreateDeletesOnlyWhatItsBackupCovered(t *testing.T) {
	h := newHeldBuckets(t)
	ctx := context.Background()
	created := func(bucket string) time.Time {
		t.Helper()
		nc, err := h.s.ConnectOperator(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer nc.Close()
		js, _ := jetstream.New(nc)
		s, err := js.Stream(ctx, "KV_"+bucket)
		if err != nil {
			t.Fatalf("read KV_%s: %v", bucket, err)
		}
		return s.CachedInfo().Created
	}
	roles, interests := created(bus.RoleClaimBucket), created(bus.InterestBucket)
	dir := h.backupInto("recreate", bus.RoleClaimBucket)
	id := h.row().HoldID

	code, _, stderr := h.run("recreate", "--hold", id, "--bucket", bus.RoleClaimBucket, "--bucket", bus.InterestBucket)
	if code != 1 || !strings.Contains(stderr, bus.InterestBucket) || !strings.Contains(stderr, "backup") {
		t.Fatalf("a recreate of a bucket the backup did not cover = %d, want 1 naming %s\n%s", code, bus.InterestBucket, stderr)
	}
	if got := created(bus.InterestBucket); !got.Equal(interests) {
		t.Fatalf("the refused recreate deleted KV_%s (created %s, was %s)", bus.InterestBucket, got, interests)
	}
	if got := created(bus.RoleClaimBucket); !got.Equal(roles) {
		t.Fatalf("the refused recreate deleted KV_%s, which it should not have reached (created %s, was %s)", bus.RoleClaimBucket, got, roles)
	}

	manifest := filepath.Join(dir, ManifestFile)
	raw, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(manifest); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = h.run("recreate", "--hold", id, "--bucket", bus.RoleClaimBucket)
	if code != 1 || !strings.Contains(stderr, "manifest") {
		t.Fatalf("a recreate whose backup's manifest is gone = %d, want 1 naming the manifest\n%s", code, stderr)
	}
	if got := created(bus.RoleClaimBucket); !got.Equal(roles) {
		t.Fatalf("the recreate with no manifest deleted KV_%s", bus.RoleClaimBucket)
	}

	// The control: the manifest back, the recreate of the bucket it covered is done.
	if err := os.WriteFile(manifest, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr := h.run("recreate", "--hold", id, "--bucket", bus.RoleClaimBucket); code != 0 {
		t.Fatalf("control: the recreate of the covered bucket = %d\n%s%s", code, stdout, stderr)
	}
	if got := created(bus.RoleClaimBucket); got.Equal(roles) {
		t.Fatalf("control: the recreate left KV_%s as it was", bus.RoleClaimBucket)
	}
}

// The old fence's fourth bypass, an unheld restore: `buckets restore --from <backup>` runs inside its
// hold, and a listener started during it is refused; the restore completes with the backup's
// messages. The control is that the listener is a writer: after the release it writes.
func TestHoldBypassUnheldRestore(t *testing.T) {
	h := newHeldBuckets(t)
	w := h.startWriter(holdtest.ListenerMachines[0], "envoy-listener", bus.SessionBucket)
	w.end()
	w.nc.Close()
	dir := h.backupNow(bus.SessionBucket)

	// The backup's hold is set already, so every operator connect from here is the restore's own;
	// a listener connects beside each of them.
	if row := h.row(); row.Phase != natsgrant.OperatorPhaseHeld {
		t.Fatalf("the row is %s after the backup, not held", row.Phase)
	}
	refusedDuring := make(chan error, 1)
	op := *h.op
	h.d.Operator = func(context.Context, writerhold.HubFlags) (*writerhold.Operator, error) {
		o := op
		connect := o.Connect
		o.Connect = func(ctx context.Context) (*natsgo.Conn, error) {
			_, err := natsgo.Connect(h.s.Cluster.URL(), h.s.ListenerCredential(holdtest.ListenerMachines[1]), natsgo.NoReconnect(), natsgo.Timeout(10*time.Second))
			select {
			case refusedDuring <- err:
			default:
			}
			return connect(ctx)
		}
		return &o, nil
	}
	code, stdout, _ := h.run("restore", "--bucket", bus.SessionBucket, "--from", dir)
	if code != 0 || !strings.Contains(stdout, "restored "+bus.SessionBucket) {
		t.Fatalf("buckets restore = %d\n%s", code, stdout)
	}
	select {
	case err := <-refusedDuring:
		if !errors.Is(err, natsgo.ErrAuthorization) {
			t.Fatalf("a listener that connected during the restore was not refused: %v", err)
		}
	default:
		t.Fatal("no listener connected during the restore")
	}
	h.release()
	w = h.startWriter(holdtest.ListenerMachines[1], "envoy-listener", bus.SessionBucket)
	t.Logf("control: after the release the listener writes (%d acks)", w.acked.Load())
	w.end()
}

// Backup and restore through jsm.go, inside one buckets-restore hold: `buckets backup` runs as its
// first command under exactly Operator(OperatorPhaseHeld), its done entry naming the archive's
// sha256, and `buckets restore --from` in the same hold, and the backup's every message comes back.
// No snapshot runs under the released grant. The control, on a server of the test's own: a user
// holding exactly the held grant restores the backup, and the same user without
// $JS.SNAPSHOT.RESTORE.KV_<B>.* is refused, naming the bucket.
func TestHoldBackupAndRestoreThroughJsm(t *testing.T) {
	h := newHeldBuckets(t)
	w := h.startWriter(holdtest.ListenerMachines[0], "envoy-listener", bus.InterestBucket)
	w.end()
	w.nc.Close()
	acked := w.acked.Load()

	dir := h.backupNow(bus.InterestBucket)
	m, err := ReadManifest(dir, []string{bus.InterestBucket})
	if err != nil || m.Buckets[bus.InterestBucket].Messages != uint64(acked) {
		t.Fatalf("the backup's manifest: %v %+v, want %d messages", err, m, acked)
	}
	backupHold := h.row().HoldID
	d, _, err := h.s.Records.Journal(context.Background(), backupHold)
	if err != nil {
		t.Fatal(err)
	}
	last := d.Ops[len(d.Ops)-1]
	if d.Workflow != holdrecord.WorkflowBucketsRestore || last.Command != CommandBackup || last.State != "done" || last.Outputs["sha256."+bus.InterestBucket] != m.Buckets[bus.InterestBucket].SHA256 {
		t.Fatalf("the backup's hold %s ends with %+v, want buckets backup done naming the archive's sha256", d.Workflow, last)
	}
	code, stdout, _ := h.run("restore", "--bucket", bus.InterestBucket, "--from", dir)
	if code != 0 {
		t.Fatalf("buckets restore = %d\n%s", code, stdout)
	}
	nc, err := h.s.ConnectOperator(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	js, _ := jetstream.New(nc)
	stream, err := js.Stream(context.Background(), "KV_"+bus.InterestBucket)
	if err != nil || stream.CachedInfo().State.Msgs != uint64(acked) {
		t.Fatalf("the restored stream: %v, want %d messages", err, acked)
	}
	h.release()

	// The control: on a server of the test's own, an operator user holding the held grant restores
	// the backup; the same user without the restore's chunk subject is refused, and its run names
	// the bucket.
	restoreAs := func(publish []string, w waits) error {
		seed, public := testnats.User(t)
		everything := core.Rules{Allow: []string{">"}}
		_, watcher := testnats.User(t)
		config, err := core.Authorization{Users: []core.User{
			{Name: "operator", NKey: public, Publish: &core.Rules{Allow: publish}, Subscribe: &core.Rules{Allow: []string{natsgrant.OperatorInbox + ".>"}}, HasSeed: true},
			{Name: "watcher", NKey: watcher, Publish: &everything, Subscribe: &everything},
		}, NoAuthUser: "watcher"}.Render(nil)
		if err != nil {
			t.Fatal(err)
		}
		// Three members, as the backup's stream has three copies.
		uri := holdtest.StartClusterConfig(t, 3, config).Servers[0].URL()
		nc, err := testnats.ConnectSeed(t, uri, seed, natsgo.CustomInboxPrefix(natsgrant.OperatorInbox))
		if err != nil {
			t.Fatal(err)
		}
		defer nc.Close()
		_, _, err = restoreAll(context.Background(), w, nc, &bytes.Buffer{}, dir, m, []string{bus.InterestBucket}, 0)
		return err
	}
	held := natsgrant.Operator(natsgrant.OperatorPhaseHeld).Publish
	if err := restoreAs(held, productionWaits(clock.Real())); err != nil {
		t.Fatalf("control: the restore under exactly the held grant, on a server of the test's own: %v", err)
	}
	var less []string
	for _, s := range held {
		if s != "$JS.SNAPSHOT.RESTORE.KV_"+bus.InterestBucket+".*" {
			less = append(less, s)
		}
	}
	// JetStream answers no chunk the grant refuses, so each of the two runs waits out its request.
	refused := shortLeftover()
	refused.request = 3 * time.Second
	err = restoreAs(less, refused)
	if err == nil || !strings.Contains(err.Error(), bus.InterestBucket) {
		t.Fatalf("control: the restore without $JS.SNAPSHOT.RESTORE.KV_%s.* = %v, want refused naming the bucket", bus.InterestBucket, err)
	}
	t.Logf("control: without the chunk subject the restore is refused: %v", err)
}

// cutDialer dials as nats.go does and closes a connection once it has sent the restore's second
// chunk ($JS.SNAPSHOT.RESTORE.<stream>.<n>), cuts times in all: a restore cut part way.
type cutDialer struct {
	cuts atomic.Int32
	// logf records each cut, the test's own log.
	logf func(format string, args ...any)
}

func (d *cutDialer) Dial(network, address string) (net.Conn, error) {
	conn, err := (&net.Dialer{Timeout: 10 * time.Second}).Dial(network, address)
	if err != nil {
		return nil, err
	}
	return &cutConn{Conn: conn, d: d}, nil
}

type cutConn struct {
	net.Conn
	d      *cutDialer
	chunks int
	// cut says this connection is cut: each later write fails, and spends no further cut.
	cut bool
}

func (c *cutConn) Write(p []byte) (int, error) {
	if c.cut {
		return 0, net.ErrClosed
	}
	c.chunks += bytes.Count(p, []byte("PUB $JS.SNAPSHOT.RESTORE."))
	if c.chunks >= 2 && c.d.cuts.Load() > 0 {
		c.cut = true
		left := c.d.cuts.Add(-1)
		if c.d.logf != nil {
			c.d.logf("cut a connection after %d restore chunks (%d cuts left)", c.chunks, left)
		}
		_ = c.Conn.Close()
		return 0, net.ErrClosed
	}
	return c.Conn.Write(p)
}

// bigBucket writes keys of 4 KiB each into bucket as a listener, enough for a restore of several
// 64 KiB chunks, and returns how many were acknowledged.
func (h *heldBuckets) bigBucket(bucket string, keys int) uint64 {
	h.t.Helper()
	nc, err := natsgo.Connect(h.s.Cluster.URL(), h.s.ListenerCredential(holdtest.ListenerMachines[0]), natsgo.Timeout(10*time.Second))
	if err != nil {
		h.t.Fatal(err)
	}
	defer nc.Close()
	js, _ := jetstream.New(nc)
	value := make([]byte, 4096)
	for i := range keys {
		// Random bytes, so the archive does not compress to one chunk.
		if _, err := rand.Read(value); err != nil {
			h.t.Fatal(err)
		}
		if _, err := js.Publish(context.Background(), fmt.Sprintf("$KV.%s.k%d", bucket, i), value); err != nil {
			h.t.Fatalf("write key %d: %v", i, err)
		}
	}
	return uint64(keys)
}

// cutRestore is a held stack whose operator connects through cut, with a backup of the known-session
// bucket of keys messages in dir. Its hold is set without hold set's steps, which no restore reads.
type cutRestore struct {
	*heldBuckets
	cut  *cutDialer
	dir  string
	keys uint64
}

func newCutRestore(t *testing.T) *cutRestore {
	t.Helper()
	h := newHeldBuckets(t)
	keys := h.bigBucket(bus.KnownSessionBucket, 120)
	id := h.s.Prepare(t, holdrecord.WorkflowBucketsRestore)
	h.s.HoldWithoutTheSteps(t, id)
	dir := filepath.Join(t.TempDir(), "backup")
	if code, _, _ := h.run("backup", "--hold", id, "--to", dir, "--bucket", bus.KnownSessionBucket); code != 0 {
		t.Fatalf("buckets backup = %d", code)
	}
	m, err := ReadManifest(dir, []string{bus.KnownSessionBucket})
	if err != nil || m.Buckets[bus.KnownSessionBucket].Messages != keys {
		t.Fatalf("the backup: %v %+v, want %d messages", err, m, keys)
	}
	cut := &cutDialer{logf: t.Logf}
	op := *h.op
	op.Connect = func(context.Context) (*natsgo.Conn, error) {
		return natsgo.Connect(h.s.Cluster.URL(), append(h.s.OperatorCredential(), natsgo.SetCustomDialer(cut),
			natsgo.MaxReconnects(-1), natsgo.ReconnectWait(100*time.Millisecond), natsgo.Timeout(10*time.Second))...)
	}
	h.d.Operator = func(context.Context, writerhold.HubFlags) (*writerhold.Operator, error) { return &op, nil }
	h.waits = shortLeftover()
	return &cutRestore{heldBuckets: h, cut: cut, dir: dir, keys: keys}
}

// messages is how many messages the restored bucket's stream holds, and whether it is there.
func (r *cutRestore) messages() (uint64, bool) {
	r.t.Helper()
	nc, err := r.s.ConnectOperator(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	defer nc.Close()
	js, _ := jetstream.New(nc)
	s, err := js.Stream(context.Background(), "KV_"+bus.KnownSessionBucket)
	if errors.Is(err, jetstream.ErrStreamNotFound) {
		return 0, false
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return s.CachedInfo().State.Msgs, true
}

// The restore's one rerun: a restore cut part way (its connection closed after its second chunk)
// is run again from the first chunk once the cut's leftover is gone, and completes with every
// message. The row watches for the leftover for 2 s (shortLeftover); a start that still meets it is
// TestARestoresStartRefusedForALeftoverDeletesItAndStartsAgain's.
// TestHoldARestoreCutTwiceStopsNamingBothRuns is this row's control.
func TestHoldARestoreCutOnceCompletesOnItsRerun(t *testing.T) {
	h := newCutRestore(t)
	stream := "KV_" + bus.KnownSessionBucket

	// One cut: the rerun completes with every message.
	h.cut.cuts.Store(1)
	code, stdout, stderr := h.run("restore", "--bucket", bus.KnownSessionBucket, "--from", h.dir)
	if code != 0 || h.cut.cuts.Load() != 0 {
		t.Fatalf("a restore cut once = %d (cuts left %d)\n%s%s", code, h.cut.cuts.Load(), stdout, stderr)
	}
	if n, ok := h.messages(); !ok || n != h.keys {
		t.Fatalf("after the rerun %s holds %d messages (present %t), want %d", stream, n, ok, h.keys)
	}
	h.release()
}

// A restore cut on its rerun too is run no third time: the command stops, naming the bucket and
// both runs' errors, and leaves no stream. It is the control of
// TestHoldARestoreCutOnceCompletesOnItsRerun: a cut on the last run leaves the bucket missing, as
// one cut would with no rerun (shown red by a go test -overlay copy of restore.go with restoreRuns 1).
// That no stream is left covers this row's short watch alone (shortLeftover).
func TestHoldARestoreCutTwiceStopsNamingBothRuns(t *testing.T) {
	h := newCutRestore(t)
	stream := "KV_" + bus.KnownSessionBucket

	h.cutTwice()
	if _, ok := h.messages(); ok {
		t.Fatalf("a restore cut twice left %s", stream)
	}
}

// cutTwice runs a restore that is cut on both its runs, and fails unless it stops naming the bucket
// and each run.
func (r *cutRestore) cutTwice() {
	r.t.Helper()
	r.cut.cuts.Store(2)
	code, stdout, stderr := r.run("restore", "--bucket", bus.KnownSessionBucket, "--from", r.dir)
	if code == 0 || r.cut.cuts.Load() != 0 || !strings.Contains(stderr, "restore "+bus.KnownSessionBucket+" stopped") || !strings.Contains(stderr, "run 1") || !strings.Contains(stderr, "run 2") {
		r.t.Fatalf("a restore cut twice = %d (cuts left %d), want it stopped naming the bucket and both runs\n%s%s", code, r.cut.cuts.Load(), stdout, stderr)
	}
}

// A restore that stopped with its bucket deleted records what it left, so release is refused and
// abort is the way out, its intent naming what is left. The control is a restore's intent with no
// stop after it, a run cut and gone: abort is refused ErrBusy until that restore's rerun, which
// completes, and the hold then releases.
func TestHoldARestoreStoppedWithItsBucketDeletedIsAborted(t *testing.T) {
	h := newCutRestore(t)
	ctx := context.Background()
	stream := "KV_" + bus.KnownSessionBucket
	h.cutTwice()

	id := h.row().HoldID
	d, _, err := h.s.Records.Journal(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	last := d.Ops[len(d.Ops)-1]
	if last.Command != CommandRestore || last.State != "stop" || last.Outputs["left"] != stream+" deleted, its restore stopped" {
		t.Fatalf("the stopped restore's last entry is %+v, want a stop recording %q", last, stream+" deleted, its restore stopped")
	}
	if _, err := h.s.Records.Admit(ctx, id, holdrecord.Request{Command: holdrecord.CommandRelease}, nil); err == nil {
		t.Fatal("release was admitted after a stop that left a bucket deleted")
	}
	if _, err := h.s.Records.Admit(ctx, id, holdrecord.Request{Command: holdrecord.CommandAbort}, nil); err != nil {
		t.Fatalf("abort after the stopped restore: %v", err)
	}
	d, _, err = h.s.Records.Journal(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	intent := d.Ops[len(d.Ops)-1]
	found := false
	for key, value := range intent.Inputs {
		found = found || (strings.HasPrefix(key, "left.") && value == CommandRestore+": "+stream+" deleted, its restore stopped")
	}
	if intent.Command != holdrecord.CommandAbort || !found {
		t.Fatalf("abort's intent %+v does not name what the restore left", intent)
	}
	row := h.row()
	if _, err := h.s.Records.MoveRow(ctx, row.Gen, natsgrant.OperatorPhaseReleased, id, "abort after the stopped restore"); err != nil {
		t.Fatal(err)
	}
	if err := h.s.Records.AppendDone(ctx, id, holdrecord.CommandAbort, nil); err != nil {
		t.Fatal(err)
	}
	h.s.AwaitStreamLeaders(t, slicesWithout(protected(), stream))

	pending := h.s.Prepare(t, holdrecord.WorkflowBucketsRestore)
	h.s.HoldWithoutTheSteps(t, pending)
	if _, err := h.s.Records.Admit(ctx, pending, holdrecord.Request{Command: CommandRestore}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := h.s.Records.Admit(ctx, pending, holdrecord.Request{Command: holdrecord.CommandAbort}, nil); !errors.Is(err, holdrecord.ErrBusy) {
		t.Fatalf("control: abort over a pending restore = %v, want ErrBusy", err)
	}
	code, stdout, stderr := h.run("restore", "--hold", pending, "--bucket", bus.KnownSessionBucket, "--from", h.dir)
	if n, ok := h.messages(); code != 0 || !ok || n != h.keys {
		t.Fatalf("the pending restore's rerun = %d, %d messages (present %t), want %d\n%s%s", code, n, ok, h.keys, stdout, stderr)
	}
	h.release()
}

// An interrupted bucket restore: `buckets restore` killed after it removed its target,
// then run again under the same hold. Its reading records the target's absence as expected, the
// restore completes, and release succeeds. The control is another stream's absence beside a
// restore of the same target in a buckets-restore hold the restore sets itself, which stops the
// hold naming the absent stream.
func TestHoldPreflightAnInterruptedRestore(t *testing.T) {
	h := newHeldBuckets(t)
	ctx := context.Background()
	h.bigBucket(bus.SessionBucket, 5)
	dir := h.backupNow(bus.SessionBucket)
	m, err := ReadManifest(dir, []string{bus.SessionBucket})
	if err != nil {
		t.Fatal(err)
	}
	stream := "KV_" + bus.SessionBucket

	// The restore, in the backup's buckets-restore hold, killed after it removed its target: its
	// intent, the target gone, and no entry after.
	id := h.row().HoldID
	if _, err := h.s.Records.Admit(ctx, id, holdrecord.Request{Command: CommandRestore}, map[string]string{"bucket." + bus.SessionBucket: bus.SessionBucket, "sha256." + bus.SessionBucket: m.Buckets[bus.SessionBucket].SHA256}); err != nil {
		t.Fatal(err)
	}
	nc, err := h.s.ConnectOperator(ctx)
	if err != nil {
		t.Fatal(err)
	}
	js, _ := jetstream.New(nc)
	if err := js.DeleteStream(ctx, stream); err != nil {
		t.Fatalf("delete %s: %v", stream, err)
	}
	nc.Close()
	// The rerun under the same hold, with the target absent: its reading records the absence as
	// expected, and it restores.
	code, stdout, stderr := h.run("restore", "--hold", id, "--bucket", bus.SessionBucket, "--from", dir)
	if code != 0 || !strings.Contains(stdout, "restored "+bus.SessionBucket) {
		t.Fatalf("the restore's rerun under the same hold = %d\n%s%s", code, stdout, stderr)
	}
	d, _, err := h.s.Records.Journal(ctx, id)
	if err != nil || !d.Complete {
		t.Fatalf("the rerun did not complete the record: %v %+v", err, d)
	}
	h.release()

	// The control: KV_envoy_roles absent beside a restore of KV_envoy_sessions alone, in a
	// buckets-restore hold the restore prepares and sets itself, stops the restore, naming it: its
	// reading records only the restore's own target as possibly absent.
	id = h.s.Prepare(t, holdrecord.WorkflowBucketsRecreate)
	h.s.HoldWithoutTheSteps(t, id)
	nc, err = h.s.ConnectOperator(ctx)
	if err != nil {
		t.Fatal(err)
	}
	js, _ = jetstream.New(nc)
	for _, s := range []string{stream, "KV_" + bus.RoleClaimBucket} {
		if err := js.DeleteStream(ctx, s); err != nil {
			t.Fatalf("delete %s: %v", s, err)
		}
	}
	nc.Close()
	h.s.Release(t, id)
	roles := "KV_" + bus.RoleClaimBucket
	code, _, stderr = h.run("restore", "--bucket", bus.SessionBucket, "--from", dir)
	if code == 0 || !strings.Contains(stderr, roles) {
		t.Fatalf("control: a buckets-restore hold of %s beside an absent %s = %d, want it stopped naming it\n%s", stream, roles, code, stderr)
	}
}

// A buckets command that stops having changed nothing lets `hold release` end its hold. In a set
// buckets-restore hold, KV_legion_agents goes missing, a protected stream the restore does not
// name: `buckets restore --hold` validates its backup, writes its intent, and its reading of the
// protected streams stops at that absence, before any change, so the bucket it names is left as it
// was and its stop records holdrecord.LeftUnchanged. Release is then admitted, as for a hold in
// which nothing changed. The backup is the operator's own snapshot in the same hold (Backup), which
// writes no journal entry: release is admitted only on a complete record or on one whose every
// entry but hold set's is a stop that changed nothing or that stop's intent, so a done `buckets
// backup` entry (backupNow) would refuse it for another reason. The control is
// TestHoldARestoreStoppedWithItsBucketDeletedIsAborted.
func TestHoldAStoppedRestoreThatChangedNothingReleases(t *testing.T) {
	h := newHeldBuckets(t)
	ctx := context.Background()
	h.bigBucket(bus.InterestBucket, 3)
	id := h.s.Prepare(t, holdrecord.WorkflowBucketsRestore)
	h.s.HoldWithoutTheSteps(t, id)
	nc, err := h.s.ConnectOperator(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	dir := t.TempDir()
	if _, err := Backup(ctx, nc, dir, []string{bus.InterestBucket}, &bytes.Buffer{}); err != nil {
		t.Fatalf("setup: the backup: %v", err)
	}
	if _, err := ReadManifest(dir, []string{bus.InterestBucket}); err != nil {
		t.Fatalf("setup: the backup's manifest: %v", err)
	}
	js, _ := jetstream.New(nc)
	target := "KV_" + bus.InterestBucket
	s, err := js.Stream(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	before := s.CachedInfo()
	if err := js.DeleteStream(ctx, "KV_"+bus.LegionAgentBucket); err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr := h.run("restore", "--hold", id, "--bucket", bus.InterestBucket, "--from", dir)
	if code == 0 || !strings.Contains(stderr, "KV_"+bus.LegionAgentBucket) || strings.Contains(stdout, "restored ") {
		t.Fatalf("a restore beside an absent KV_%s = %d, want it stopped naming it, nothing restored\n%s%s", bus.LegionAgentBucket, code, stdout, stderr)
	}
	s, err = js.Stream(ctx, target)
	if err != nil {
		t.Fatalf("the stopped restore left no %s: %v", target, err)
	}
	if after := s.CachedInfo(); !after.Created.Equal(before.Created) || after.State.Msgs != before.State.Msgs || after.State.LastSeq != before.State.LastSeq {
		t.Fatalf("the stopped restore changed %s: created %s, %d messages, last sequence %d; was created %s, %d messages, last sequence %d",
			target, after.Created, after.State.Msgs, after.State.LastSeq, before.Created, before.State.Msgs, before.State.LastSeq)
	}
	d, _, err := h.s.Records.Journal(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	last := d.Ops[len(d.Ops)-1]
	if last.Command != CommandRestore || last.State != "stop" || last.Outputs["left"] != holdrecord.LeftUnchanged {
		t.Fatalf("the stopped restore's last entry is %+v, want a stop recording %q", last, holdrecord.LeftUnchanged)
	}
	h.s.Release(t, id)
	if row := h.row(); row.Phase != natsgrant.OperatorPhaseReleased {
		t.Fatalf("the row is %s after the release", row.Phase)
	}
}

// Under a hold a create makes no bucket. With no credential, and by a seed, it reaches the held
// hub, which lists no static user for either: the hold's render check refuses every static user
// but the auth service's own, and the stack's members list only that one and the fixture's
// readiness user (testnats.StartClusterWithCallout), whose seed no run holds, and name no
// no_auth_user, so the member hands the connect to the auth service, which refuses it while the
// row is held; the run exits 1 naming the refused connect. With the operator's own token, which
// the auth service answers with the held grant and its copied buckets' create, the run refuses
// before it connects, naming NATS_SERVICE_TOKEN_FILE, and no member takes its connection.
// KV_envoy_sessions, which the hold's operator deleted, is missing after each.
func TestCreateUnderAHoldMakesNoBucket(t *testing.T) {
	h := newHeldBuckets(t)
	ctx := context.Background()
	id := h.s.Prepare(t, holdrecord.WorkflowBucketsRecreate)
	h.s.HoldWithoutTheSteps(t, id)
	stream := "KV_" + bus.SessionBucket
	nc, err := h.s.ConnectOperator(ctx)
	if err != nil {
		t.Fatal(err)
	}
	js, _ := jetstream.New(nc)
	if err := js.DeleteStream(ctx, stream); err != nil {
		t.Fatal(err)
	}
	missing := func(after string) {
		t.Helper()
		if _, err := js.Stream(ctx, stream); !errors.Is(err, jetstream.ErrStreamNotFound) {
			t.Fatalf("%s: %s is not missing: %v", after, stream, err)
		}
	}
	connections := func() int {
		taken := 0
		for _, server := range h.s.Cluster.Servers {
			for _, c := range server.Connections(t) {
				if c.Name == connectionName {
					taken++
				}
			}
		}
		return taken
	}
	create := []string{"create", "--bucket", bus.SessionBucket, "--nats", h.s.Cluster.Servers[0].URL()}

	fixtureenv.Unset(t, "NATS_NKEY_SEED_FILE", bus.NkeySeedEnvVar, bus.ServiceTokenFileEnvVar, bus.ServiceGoogleAudienceEnvVar)
	code, stdout, stderr := runCreate(t, create...)
	if code != 1 || !strings.Contains(stderr, "connect to ") || !strings.Contains(strings.ToLower(stderr), "authorization violation") {
		t.Fatalf("create with no credential under the hold = %d, want 1 naming the refused connect\n%s%s", code, stdout, stderr)
	}
	t.Logf("the run with no credential under the hold: %s", strings.TrimSpace(stderr))
	missing("the run with no credential")

	seed, _ := testnats.User(t)
	t.Setenv(bus.NkeySeedEnvVar, seed)
	code, stdout, stderr = runCreate(t, create...)
	if code != 1 || !strings.Contains(stderr, "connect to ") || !strings.Contains(strings.ToLower(stderr), "authorization violation") {
		t.Fatalf("create by a seed under the hold = %d, want 1 naming the refused connect\n%s%s", code, stdout, stderr)
	}
	t.Logf("the seed's run under the hold: %s", strings.TrimSpace(stderr))
	missing("the seed's run")

	fixtureenv.Unset(t, bus.NkeySeedEnvVar)
	tokenFile := filepath.Join(t.TempDir(), "operator-token")
	if err := os.WriteFile(tokenFile, []byte(holdrecordtest.OperatorToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(bus.ServiceTokenFileEnvVar, tokenFile)
	before := connections()
	code, stdout, stderr = runCreate(t, create...)
	if code != 1 || !strings.Contains(stderr, "envoy-infra buckets create: refused: the environment sets "+bus.ServiceTokenFileEnvVar+", through which the run would present a platform token") {
		t.Fatalf("create with the operator's token under the hold = %d, want 1 naming %s\n%s%s", code, bus.ServiceTokenFileEnvVar, stdout, stderr)
	}
	if after := connections(); after != before {
		t.Fatalf("create with the operator's token connected to the hub (%d connections named %s, %d before)", after, connectionName, before)
	}
	missing("the token's run")
	nc.Close()
}

// A restore whose manifest or archive meta file names another stream, or whose archive does not read
// to its end, is refused by ReadManifest before any hold entry is written, and the target bucket
// stays with all its messages.
func TestARestoreThatRefusesItsArchiveLeavesTheBucketAsItWas(t *testing.T) {
	h := newHeldBuckets(t)
	ctx := context.Background()
	const wantKeys = 3
	h.bigBucket(bus.SessionBucket, wantKeys)
	h.bigBucket(bus.InterestBucket, 2)
	srcDir := h.backupNow(bus.InterestBucket, bus.SessionBucket)
	cutArchive(t, srcDir, bus.SessionBucket)
	srcManifest, err := ReadManifest(srcDir, []string{bus.InterestBucket})
	if err != nil {
		t.Fatal(err)
	}
	id := h.row().HoldID
	interestArchive := srcManifest.Buckets[bus.InterestBucket]

	makeBadDir := func(manifestStream string) string {
		dir := t.TempDir()
		dstBucket := filepath.Join(dir, bus.SessionBucket)
		if err := os.MkdirAll(dstBucket, 0o700); err != nil {
			t.Fatal(err)
		}
		srcBucket := filepath.Join(srcDir, bus.InterestBucket)
		entries, err := os.ReadDir(srcBucket)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			body, err := os.ReadFile(filepath.Join(srcBucket, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dstBucket, e.Name()), body, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		arch := interestArchive
		arch.Stream = manifestStream
		raw, err := json.Marshal(Manifest{Buckets: map[string]Archive{bus.SessionBucket: arch}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ManifestFile), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	sessionMsgs := func() (uint64, bool) {
		nc, err := h.s.ConnectOperator(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer nc.Close()
		js, err := jetstream.New(nc)
		if err != nil {
			t.Fatal(err)
		}
		s, err := js.Stream(ctx, "KV_"+bus.SessionBucket)
		if err != nil {
			return 0, false
		}
		info, err := s.Info(ctx)
		if err != nil {
			return 0, false
		}
		return info.State.Msgs, true
	}

	for _, tc := range []struct {
		name string
		dir  string
		want []string
	}{
		{"manifest entry names another stream", makeBadDir("KV_" + bus.InterestBucket), []string{"KV_" + bus.InterestBucket, "KV_" + bus.SessionBucket}},
		{"archive meta file names another stream", makeBadDir("KV_" + bus.SessionBucket), []string{"KV_" + bus.InterestBucket, "KV_" + bus.SessionBucket}},
		{"archive does not read to its end", srcDir, []string{bus.SessionBucket + "'s archive cannot be restored: it does not read to its end"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, _, stderr := h.run("restore", "--hold", id, "--bucket", bus.SessionBucket, "--from", tc.dir)
			if code == 0 {
				t.Fatalf("restore with %s succeeded", tc.name)
			}
			for _, want := range tc.want {
				if !strings.Contains(stderr, want) {
					t.Fatalf("the restore's refusal does not say %q:\n%s", want, stderr)
				}
			}
			msgs, present := sessionMsgs()
			if !present || msgs != wantKeys {
				t.Fatalf("KV_%s after refused restore: present=%t msgs=%d, want present=true msgs=%d (stderr: %s)", bus.SessionBucket, present, msgs, wantKeys, stderr)
			}
			d, _, err := h.s.Records.Journal(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if _, ran := d.Latest(CommandRestore, holdrecord.StateIntent); ran {
				t.Fatalf("restore wrote an intent before validating the archive stream: %+v", d.Ops)
			}
		})
	}
}

// cutArchive drops the last half of bucket's archive in dir, and records the rest's sha256 in the
// manifest, as a backup that did not read its archive would have.
func cutArchive(t *testing.T, dir, bucket string) {
	t.Helper()
	path, err := jsm.SnapshotDataPath(filepath.Join(dir, bucket))
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, info.Size()/2); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(dir, ManifestFile)
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	archive := m.Buckets[bucket]
	if archive.SHA256, err = fileSHA256(path); err != nil {
		t.Fatal(err)
	}
	m.Buckets[bucket] = archive
	if raw, err = json.Marshal(m); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// slicesWithout is names less each of drop.
func slicesWithout(names []string, drop ...string) []string {
	var out []string
	for _, name := range names {
		if !slices.Contains(drop, name) {
			out = append(out, name)
		}
	}
	return out
}
