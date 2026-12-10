// Package heldstore holds the writer hold's test of `envoy-infra store restore --as operator`, a
// held command of the store-recovery workflow, on writerhold/holdtest's stack: the broker's real
// hold routes on a test Postgres, a cluster behind the real auth service, which reads the hold row,
// and the hub's Kubernetes objects. It is a package of its own under writerhold, since
// infra/store imports writerhold, so writerhold's own tests cannot import it, and since CI runs the
// tests that need Postgres under writerhold/... and infra/store's own without it.
package heldstore

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"

	"github.com/sjawhar/envoy/infra/store"
	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/holdrecord/holdrecordtest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// archiveBucket is the bucket the test's backup writes each archive to, the copy outside the lost
// region a restore reads.
const archiveBucket = "envoy-store-backup-us-central1"

// stackDisks is writerhold.Disks over holdtest's disks, by the disk's name.
type stackDisks struct{ *holdtest.Disks }

func (d stackDisks) DiskID(_ context.Context, disk writerhold.DiskRef) (uint64, error) {
	return d.ID(disk.Name)
}

// fakeStorage is Cloud Storage's JSON API as store.Storage calls it: an insert (POST
// /upload/storage/v1/b/<bucket>/o?uploadType=media&name=<object>&ifGenerationMatch=0) stores the
// body as a new generation and answers the bucket, the name and the generation, and a media read
// (GET /storage/v1/b/<bucket>/o/<object>?alt=media&generation=<n>) answers exactly that
// generation. Every other request is answered 400.
type fakeStorage struct {
	server  *httptest.Server
	mu      sync.Mutex
	objects map[string][]byte
	next    uint64
}

func newFakeStorage(t *testing.T) *fakeStorage {
	t.Helper()
	f := &fakeStorage{objects: map[string][]byte{}, next: 1796886923481029012}
	f.server = httptest.NewServer(f)
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeStorage) storage() *store.Storage {
	return &store.Storage{Endpoint: f.server.URL, Client: f.server.Client()}
}

func (f *fakeStorage) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path, query := r.URL.EscapedPath(), r.URL.Query()
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/upload/storage/v1/b/") && strings.HasSuffix(path, "/o"):
		bucket, err := url.PathUnescape(strings.TrimSuffix(strings.TrimPrefix(path, "/upload/storage/v1/b/"), "/o"))
		object := query.Get("name")
		body, readErr := io.ReadAll(r.Body)
		if err != nil || readErr != nil || object == "" || query.Get("uploadType") != "media" || query.Get("ifGenerationMatch") != "0" {
			http.Error(w, "not an insert this fake takes", http.StatusBadRequest)
			return
		}
		generation := strconv.FormatUint(f.next, 10)
		f.next++
		f.objects[bucket+"\x00"+object+"\x00"+generation] = body
		w.Header().Set("Content-Type", "application/json; charset=UTF-8")
		_ = json.NewEncoder(w).Encode(map[string]string{"bucket": bucket, "name": object, "generation": generation, "size": strconv.Itoa(len(body))})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/storage/v1/b/"):
		bucketPart, objectPart, named := strings.Cut(strings.TrimPrefix(path, "/storage/v1/b/"), "/o/")
		bucket, bucketErr := url.PathUnescape(bucketPart)
		object, objectErr := url.PathUnescape(objectPart)
		if !named || bucketErr != nil || objectErr != nil || query.Get("alt") != "media" {
			http.Error(w, "not a media read this fake takes", http.StatusBadRequest)
			return
		}
		data, ok := f.objects[bucket+"\x00"+object+"\x00"+query.Get("generation")]
		if !ok {
			http.Error(w, "no such object generation", http.StatusNotFound)
			return
		}
		_, _ = w.Write(data)
	default:
		http.Error(w, "a call this fake does not take", http.StatusBadRequest)
	}
}

// archives backs up, on a server of the test's own, every store the table marks for backup, as the
// lost hub held them, with n messages in each of written, and returns each store's receipt.
func archives(t *testing.T, fake *fakeStorage, written map[string]int) map[string]store.ArchiveRef {
	t.Helper()
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range topology.Declared() {
		if !row.BackedUp {
			continue
		}
		config := row.Config()
		config.Replicas, config.MaxBytes = 1, -1
		if config.Metadata == nil {
			config.Metadata = map[string]string{}
		}
		if config.Name == topology.Stream {
			config.Metadata[bus.StreamIDMetadataKey] = nuid.Next()
		}
		if _, err := js.AddStream(&config); err != nil {
			t.Fatalf("make %s: %v", config.Name, err)
		}
		for i := range written[config.Name] {
			subject := strings.Replace(strings.ReplaceAll(config.Subjects[0], "*", "w"), ">", fmt.Sprintf("k%d", i), 1)
			if _, err := js.Publish(subject, []byte(fmt.Sprintf("%s message %d", config.Name, i))); err != nil {
				t.Fatalf("store a message on %s: %v", subject, err)
			}
		}
	}
	receipts, err := store.Backup(testwait.Context(t), conn, fake.storage(),
		store.BackupOptions{Destinations: []string{archiveBucket}, Prefix: "envoy-store", Started: time.Now(), RunID: nuid.Next()}, io.Discard)
	if err != nil {
		t.Fatalf("the backup: %v", err)
	}
	refs := map[string]store.ArchiveRef{}
	for _, receipt := range receipts {
		refs[receipt.Store] = store.ArchiveRef{Bucket: receipt.Bucket, Object: receipt.Object, Generation: receipt.Generation}
	}
	return refs
}

// writeFile writes value to a file of its own under dir, readable only by this test, and returns
// its path.
func writeFile(t *testing.T, dir, name, value string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(value+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// `envoy-infra store restore --as operator` runs inside a store-recovery hold as the hold's
// operator and writes its journal. On holdtest's stack, whose auth service refuses a held
// operator connection whose client name lacks selection-ttl (BROKER_NATS_REQUIRE_SELECTION_TTL),
// the command reaches the hub through writerhold.NewOperator's own connect (ConnectOperator, the
// operator's one client name, operatorname.Name), with its archive read from a fake Cloud Storage:
//
//   - with no --hold, a restore with --replace-empty of the interest bucket, empty as the seeded
//     hub holds it, prepares and sets a store-recovery hold, writes its intent naming the store
//     and the archive, restores the archive's three messages under a new stream id, and writes its
//     done entry naming that id, which completes the record;
//   - the same restore again in that hold, the bucket now holding messages, is refused and writes
//     a stop recording that it left the hub unchanged;
//   - the notification stream's restore in that hold then completes the record again, and the hold
//     is released.
//
// The control is the operator connecting under the client name the store command presented before
// it ran in a hold, envoy-infra-store-restore: the auth service refuses it under the held grant,
// so its restore changes nothing and writes no entry. It fails when restore --as operator runs
// outside the hold (no hold set, no journal), when the table admits no `store restore`, or when the
// command's operator connection lacks the operator's name.
func TestAHeldStoreRestoreRunsAsTheOperatorAndWritesItsJournal(t *testing.T) {
	if strings.TrimSpace(os.Getenv("BROKER_TEST_DATABASE_URL")) == "" {
		t.Fatalf("heldstore: BROKER_TEST_DATABASE_URL is unset or empty; the hold tests require Postgres")
	}
	ctx := testwait.Context(t)
	broker, issuer := holdrecordtest.Start(t), oidctest.New(t)
	probeKey := issuer.PublishKey(t, "holdtest-probe-key")
	s := holdtest.StartWith(t, holdtest.StackDeps[*holdrecordtest.Broker, *oidctest.Issuer]{
		Broker: broker, Pool: broker.Pool, VerifyKey: broker.VerifyKey,
		HoldView: broker.HoldView, Client: broker.Client,
		OperatorAccount: holdrecordtest.OperatorAccount, OperatorToken: holdrecordtest.OperatorToken,
		ProbeIssuer: issuer,
		MintProbe: func(subject string, audience []string, expiry time.Time) string {
			return issuer.Mint(t, probeKey, map[string]any{"iss": issuer.URL(), "sub": subject, "aud": audience,
				"iat": time.Now().Add(-time.Minute).Unix(), "exp": expiry.Unix()})
		},
	}, holdtest.Options{RequireSelectionTTL: true})
	s.SeedProtectedStreams(t)

	interest := "KV_" + bus.InterestBucket
	fake := newFakeStorage(t)
	refs := archives(t, fake, map[string]int{interest: 3, topology.Stream: 2})

	dir := t.TempDir()
	hub := writerhold.HubFlags{NATS: s.Cluster.URLs(), TokenFile: writeFile(t, dir, "operator-token", holdrecordtest.OperatorToken),
		ProbeTokenFile: writeFile(t, dir, "probe-token", s.ProbeToken())}
	host := writerhold.KubeHub{Client: s.Kube.Client, Namespace: holdtest.Namespace, StatefulSet: holdtest.StatefulSet,
		ConfigMap: holdtest.ConfigMap, Forward: s.Kube, Disks: stackDisks{holdtest.NewDisks(len(s.Cluster.Servers))}}
	deps := func(op *writerhold.Operator) store.Deps {
		op.Kube, op.RestartLimit = s.Kube.Client, 3*time.Minute
		return store.Deps{
			Hold: writerhold.Deps{
				Records: func(context.Context, writerhold.HubFlags, bool) (*holdrecord.Client, error) {
					return s.Broker.Client(t), nil
				},
				Operator: func(context.Context, writerhold.HubFlags) (*writerhold.Operator, error) { return op, nil },
			},
			Storage: func(context.Context, string) (*store.Storage, error) { return fake.storage(), nil },
		}
	}
	operator := deps(writerhold.NewOperator(hub, host))
	restore := func(d store.Deps, ref store.ArchiveRef, extra ...string) (int, string, string) {
		args := append([]string{"restore", "--as", "operator", "--bucket", ref.Bucket, "--object", ref.Object, "--generation", ref.Generation,
			"--replace-empty", "--reason", "the store is lost", "--broker-url", "https://broker.holdtest", "--token-file", hub.TokenFile,
			"--verify-keys", "AAAA", "--signing-key-secret", "projects/holdtest/secrets/" + writerhold.SigningKeySecret,
			"--nats", s.Cluster.URL()}, extra...)
		var stdout, stderr bytes.Buffer
		code := store.Command(ctx, args, &stdout, &stderr, d)
		t.Logf("envoy-infra store %s: exit %d\n%s%s", strings.Join(args, " "), code, stdout.String(), stderr.String())
		return code, stdout.String(), stderr.String()
	}
	journal := func(id string) holdrecord.Done {
		t.Helper()
		d, _, err := s.Records.Journal(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	streamInfo := func(name string) *nats.StreamInfo {
		t.Helper()
		nc, err := s.ConnectOperator(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer nc.Close()
		js, err := nc.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		info, err := js.StreamInfo(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		return info
	}

	code, stdout, _ := restore(operator, refs[interest], "--probe-token-file", hub.ProbeTokenFile)
	if code != 0 {
		t.Fatalf("store restore --as operator with no --hold = %d, want 0", code)
	}
	row, err := s.Records.Row(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if row.Phase != natsgrant.OperatorPhaseHeld || !strings.Contains(stdout, "prepared hold "+row.HoldID+" ("+string(holdrecord.WorkflowStoreRecovery)+")") {
		t.Fatalf("the row is %s under hold %q after the restore, and its output does not name that store-recovery hold as prepared", row.Phase, row.HoldID)
	}
	id := row.HoldID
	d := journal(id)
	if d.Workflow != holdrecord.WorkflowStoreRecovery || !d.Complete || len(d.Ops) != 4 {
		t.Fatalf("hold %s's journal is %s, complete %v, with %d entries, want a complete store-recovery record of hold set and store restore: %+v", id, d.Workflow, d.Complete, len(d.Ops), d.Ops)
	}
	intent, done := d.Ops[2], d.Ops[3]
	wantInputs := map[string]string{"store": interest, "bucket": refs[interest].Bucket, "object": refs[interest].Object,
		"generation": refs[interest].Generation, "replace_empty": "true"}
	if intent.Command != store.CommandRestore || intent.State != holdrecord.StateIntent || !maps.Equal(intent.Inputs, wantInputs) {
		t.Fatalf("the restore's intent is %+v, want store restore's intent with inputs %v", intent, wantInputs)
	}
	if done.Command != store.CommandRestore || done.State != holdrecord.StateDone || done.Outputs["messages"] != "3" || done.Outputs["last_seq"] != "3" {
		t.Fatalf("the restore's last entry is %+v, want its done entry naming 3 messages to seq 3", done)
	}
	info := streamInfo(interest)
	if info.State.Msgs != 3 || info.Config.Metadata[bus.StreamIDMetadataKey] == "" || info.Config.Metadata[bus.StreamIDMetadataKey] != done.Outputs["stream_id"] {
		t.Fatalf("%s holds %d messages under stream id %q, and the done entry names stream id %q: want the archive's 3 under that id",
			interest, info.State.Msgs, info.Config.Metadata[bus.StreamIDMetadataKey], done.Outputs["stream_id"])
	}

	code, _, stderr := restore(operator, refs[interest], "--hold", id)
	if code != 1 || !strings.Contains(stderr, "refusing to restore "+interest+": it holds 3 messages") {
		t.Fatalf("the restore over a store holding messages = %d, want 1 naming the refusal", code)
	}
	d = journal(id)
	stop := d.Ops[len(d.Ops)-1]
	if d.Complete || stop.Command != store.CommandRestore || stop.State != holdrecord.StateStop || stop.Outputs["left"] != holdrecord.LeftUnchanged ||
		!strings.Contains(stop.Outputs["reason"], "refusing to restore "+interest) {
		t.Fatalf("after the refused restore the journal is complete %v and ends %+v, want store restore's stop recording %q", d.Complete, stop, holdrecord.LeftUnchanged)
	}
	if info := streamInfo(interest); info.State.Msgs != 3 {
		t.Fatalf("the refused restore left %s holding %d messages, not 3", interest, info.State.Msgs)
	}
	entries := len(d.Ops)

	t.Run("control: the operator under the store command's former name", func(t *testing.T) {
		misnamed := writerhold.NewOperator(hub, host)
		misnamed.Connect = func(context.Context) (*nats.Conn, error) {
			return nats.Connect(s.Cluster.URL(), nats.UserInfo("service", holdrecordtest.OperatorToken), nats.CustomInboxPrefix(natsgrant.OperatorInbox),
				nats.Name("envoy-infra-store-restore"), nats.Timeout(10*time.Second), nats.MaxReconnects(0))
		}
		code, _, stderr := restore(deps(misnamed), refs[topology.Stream], "--hold", id)
		if code == 0 || !strings.Contains(stderr, "connect to the hub as the operator") {
			t.Fatalf("the restore whose operator lacks the operator's name = %d, want refused at its connect", code)
		}
		if got := len(journal(id).Ops); got != entries {
			t.Fatalf("the refused connect wrote %d journal entries", got-entries)
		}
		if info := streamInfo(topology.Stream); info.State.Msgs != 0 {
			t.Fatalf("the refused connect restored %s: it holds %d messages", topology.Stream, info.State.Msgs)
		}
	})

	if code, _, _ := restore(operator, refs[topology.Stream], "--hold", id); code != 0 {
		t.Fatalf("the notification stream's restore in hold %s = %d, want 0", id, code)
	}
	d = journal(id)
	done = d.Ops[len(d.Ops)-1]
	if !d.Complete || done.Command != store.CommandRestore || done.State != holdrecord.StateDone || done.Outputs["store"] != topology.Stream {
		t.Fatalf("after the notification stream's restore the journal is complete %v and ends %+v, want its done entry", d.Complete, done)
	}
	info = streamInfo(topology.Stream)
	if info.State.Msgs != 2 || info.Config.Metadata[bus.StreamIDMetadataKey] != done.Outputs["stream_id"] ||
		done.Outputs["stream_id"] == done.Outputs["previous_stream_id"] || done.Outputs["previous_stream_id"] == "" {
		t.Fatalf("%s holds %d messages under %q, and the done entry names %q after %q: want the archive's 2 under a new id",
			topology.Stream, info.State.Msgs, info.Config.Metadata[bus.StreamIDMetadataKey], done.Outputs["stream_id"], done.Outputs["previous_stream_id"])
	}
	s.Release(t, id)
}
