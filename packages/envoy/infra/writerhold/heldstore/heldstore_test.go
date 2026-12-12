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
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	"github.com/sjawhar/envoy/internal/streamset"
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
// generation. objects.list returns only matching manifest names. Every other request is answered 400.
type fakeStorage struct {
	server  *httptest.Server
	mu      sync.Mutex
	objects map[string][]byte
	reads   map[string]int
	next    uint64
}

func newFakeStorage(t *testing.T) *fakeStorage {
	t.Helper()
	f := &fakeStorage{objects: map[string][]byte{}, reads: map[string]int{}, next: 1796886923481029012}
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
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/storage/v1/b/") && strings.HasSuffix(path, "/o"):
		bucket, err := url.PathUnescape(strings.TrimSuffix(strings.TrimPrefix(path, "/storage/v1/b/"), "/o"))
		prefix := query.Get("prefix")
		if err != nil || bucket == "" || prefix == "" {
			http.Error(w, "a list needs a bucket and prefix", http.StatusBadRequest)
			return
		}
		latest := map[string]map[string]string{}
		for key := range f.objects {
			parts := strings.Split(key, "\x00")
			if parts[0] != bucket || !strings.HasPrefix(parts[1], prefix) {
				continue
			}
			old, _ := strconv.ParseUint(latest[parts[1]]["generation"], 10, 64)
			generation, _ := strconv.ParseUint(parts[2], 10, 64)
			if generation > old {
				latest[parts[1]] = map[string]string{"bucket": bucket, "name": parts[1], "generation": parts[2]}
			}
		}
		items := make([]map[string]string, 0, len(latest))
		for _, name := range slices.Sorted(maps.Keys(latest)) {
			items = append(items, latest[name])
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/storage/v1/b/"):
		bucketPart, objectPart, named := strings.Cut(strings.TrimPrefix(path, "/storage/v1/b/"), "/o/")
		bucket, bucketErr := url.PathUnescape(bucketPart)
		object, objectErr := url.PathUnescape(objectPart)
		if !named || bucketErr != nil || objectErr != nil || query.Get("alt") != "media" {
			http.Error(w, "not a media read this fake takes", http.StatusBadRequest)
			return
		}
		key := bucket + "\x00" + object + "\x00" + query.Get("generation")
		f.reads[key]++
		data, ok := f.objects[key]
		if !ok {
			http.Error(w, "no such object generation", http.StatusNotFound)
			return
		}
		_, _ = w.Write(data)
	default:
		http.Error(w, "a call this fake does not take", http.StatusBadRequest)
	}
}

// archivedRun names a real complete backup and the fault time after its captures.
type archivedRun struct {
	receipt  store.ManifestReceipt
	manifest store.Manifest
	lostAt   time.Time
}

// archives backs up every marked store on a real server, with written's message counts, and
// returns the complete manifest and a fault time after every capture.
func archives(t *testing.T, fake *fakeStorage, written map[string]int) archivedRun {
	t.Helper()
	_, uri := testnats.Start(t)
	return archivesOn(t, fake, written, uri, 1)
}

// archivesOn captures real stores at replicas copies on uri. A three-member source produces
// three-copy archives, so the held target must restore and verify actual Raft-group tenures.
// decorate may add a per-record TTL without changing the declared stream configuration.
func archivesOn(t *testing.T, fake *fakeStorage, written map[string]int, uri string, replicas int, decorate ...func(*nats.Msg)) archivedRun {
	t.Helper()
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
		config.Replicas, config.MaxBytes = replicas, -1
		if config.Metadata == nil {
			config.Metadata = map[string]string{}
		}
		if config.Name == topology.Stream || config.Name == topology.CIEventsStream {
			config.Metadata[bus.StreamIDMetadataKey] = nuid.Next()
		}
		if _, err := js.AddStream(&config); err != nil {
			t.Fatalf("make %s: %v", config.Name, err)
		}
		for i := range written[config.Name] {
			subject := archivedSubject(config.Subjects[0], i)
			msg := nats.NewMsg(subject)
			msg.Data = []byte(fmt.Sprintf("%s message %d", config.Name, i))
			for _, change := range decorate {
				change(msg)
			}
			if _, err := js.PublishMsg(msg); err != nil {
				t.Fatalf("store a message on %s: %v", subject, err)
			}
		}
	}
	var out bytes.Buffer
	_, err = store.Backup(testwait.Context(t), conn, fake.storage(),
		store.BackupOptions{Destinations: []string{archiveBucket}, Prefix: "envoy-store", Started: time.Now(), RunID: nuid.Next()}, &out)
	if err != nil {
		t.Fatalf("the backup: %v", err)
	}
	run := archivedRun{lostAt: time.Now().UTC()}
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var receipt store.ManifestReceipt
		if err := json.Unmarshal([]byte(line), &receipt); err != nil {
			t.Fatal(err)
		}
		if receipt.Event == store.ManifestEvent {
			run.receipt = receipt
		}
	}
	if run.receipt.Generation == "" {
		t.Fatal("the backup printed no complete-run receipt")
	}
	fake.mu.Lock()
	raw := fake.objects[run.receipt.Bucket+"\x00"+run.receipt.Object+"\x00"+run.receipt.Generation]
	fake.mu.Unlock()
	if err := json.Unmarshal(raw, &run.manifest); err != nil {
		t.Fatal(err)
	}
	return run
}

// inputs is the complete-run intent the command must record, including each capture and reference.
func (r archivedRun) inputs(t *testing.T) map[string]string {
	t.Helper()
	earliest, err := time.Parse(time.RFC3339Nano, r.receipt.EarliestCapturedAt)
	if err != nil {
		t.Fatal(err)
	}
	inputs := map[string]string{
		"run_id": r.manifest.RunID, "bucket": r.receipt.Bucket, "manifest": r.receipt.Object,
		"manifest_generation": r.receipt.Generation, "lost_at": r.lostAt.Format(time.RFC3339Nano),
		"recovery_point": r.receipt.EarliestCapturedAt, "age": r.lostAt.Sub(earliest).String(), "replace_empty": "true",
	}
	for _, entry := range r.manifest.Archives {
		inputs["object."+entry.Store] = entry.Object
		inputs["generation."+entry.Store] = entry.Generation
		inputs["captured_at."+entry.Store] = entry.CapturedAt
	}
	return inputs
}

// archivedSubject is the subject archives stores message i of a stream on, from first, the
// stream's first subject: each `*` token w, and its `>` k<i>.
func archivedSubject(first string, i int) string {
	return strings.Replace(strings.ReplaceAll(first, "*", "w"), ">", fmt.Sprintf("k%d", i), 1)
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

// heldStore is holdtest's stack, whose auth service refuses a held operator connection whose
// client name lacks selection-ttl (BROKER_NATS_REQUIRE_SELECTION_TTL), with its protected streams
// seeded (holdtest.Stack.SeedProtectedStreams); a fake Cloud Storage the test's archives are
// written to and a restore reads; and the hold's flags (hub) and the hub's Kubernetes objects
// (host) a store command run --as operator takes on that stack.
type heldStore struct {
	t    *testing.T
	ctx  context.Context
	s    *holdtest.Stack[*holdrecordtest.Broker, *oidctest.Issuer]
	fake *fakeStorage
	hub  writerhold.HubFlags
	host writerhold.KubeHub
}

// startHeldStore starts the stack of a held store test, failing t when BROKER_TEST_DATABASE_URL
// names no Postgres for the broker's hold routes.
func startHeldStore(t *testing.T) *heldStore {
	t.Helper()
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

	dir := t.TempDir()
	h := &heldStore{t: t, ctx: ctx, s: s, fake: newFakeStorage(t),
		hub: writerhold.HubFlags{NATS: s.Cluster.URLs(), TokenFile: writeFile(t, dir, "operator-token", holdrecordtest.OperatorToken),
			ProbeTokenFile: writeFile(t, dir, "probe-token", s.ProbeToken())},
		host: writerhold.KubeHub{Client: s.Kube.Client, Namespace: holdtest.Namespace, StatefulSet: holdtest.StatefulSet,
			ConfigMap: holdtest.ConfigMap, Forward: s.Kube, Disks: stackDisks{holdtest.NewDisks(len(s.Cluster.Servers))}},
	}
	h.seedRecoveryIdentities()
	return h
}

// The general hold fixture creates buckets without runtime IDs. Plant readable identities for
// this recovery fixture through the existing held grant, before any recovery journal exists.
func (h *heldStore) seedRecoveryIdentities() {
	h.t.Helper()
	id := h.s.Prepare(h.t, holdrecord.WorkflowStreamsUpdate)
	h.s.HoldWithoutTheSteps(h.t, id)
	nc, err := h.s.ConnectOperator(h.ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	defer nc.Close()
	js, err := nc.JetStream(testnats.MaxWait(h.t))
	if err != nil {
		h.t.Fatal(err)
	}
	for _, name := range store.BackedUpStores() {
		info, err := js.StreamInfo(name)
		if err == nats.ErrStreamNotFound {
			continue
		}
		if err != nil {
			h.t.Fatal(err)
		}
		if info.Config.Metadata[bus.StreamIDMetadataKey] != "" {
			continue
		}
		if info.Config.Metadata == nil {
			info.Config.Metadata = map[string]string{}
		}
		info.Config.Metadata[bus.StreamIDMetadataKey] = nuid.Next()
		if _, err := js.UpdateStream(&info.Config); err != nil {
			h.t.Fatalf("plant readable recovery identity for %s: %v", name, err)
		}
	}
	if _, err := h.s.Records.Admit(h.ctx, id, holdrecord.Request{Command: "streams update"}, nil); err != nil {
		h.t.Fatal(err)
	}
	if err := h.s.Records.AppendDone(h.ctx, id, "streams update", nil); err != nil {
		h.t.Fatal(err)
	}
	h.s.Release(h.t, id)
}

// deps are the store command's Deps whose hold's operator is op, given the stack's Kubernetes
// client and a restart limit of three minutes: the stack broker's hold routes and the fake Cloud
// Storage.
func (h *heldStore) deps(op *writerhold.Operator) store.Deps {
	op.Kube, op.RestartLimit = h.s.Kube.Client, 3*time.Minute
	return store.Deps{
		Hold: writerhold.Deps{
			Records: func(context.Context, writerhold.HubFlags, bool) (*holdrecord.Client, error) {
				return h.s.Broker.Client(h.t), nil
			},
			Operator: func(context.Context, writerhold.HubFlags) (*writerhold.Operator, error) { return op, nil },
		},
		Storage: func(context.Context, string) (*store.Storage, error) { return h.fake.storage(), nil },
	}
}

// restore runs one complete-run restore with the hold's flags and then extra.
func (h *heldStore) restore(d store.Deps, run archivedRun, extra ...string) (int, string, string) {
	return h.restoreWith(d, io.Discard, run, extra...)
}

// restoreWith is restore with each write of the command's stdout written to stdout too, as the
// command writes it.
func (h *heldStore) restoreWith(d store.Deps, stdout io.Writer, run archivedRun, extra ...string) (int, string, string) {
	args := append([]string{"restore", "--as", "operator", "--bucket", run.receipt.Bucket,
		"--manifest-prefix", "envoy-store/manifests/", "--lost-at", run.lostAt.Format(time.RFC3339Nano),
		"--replace-empty", "--reason", "the store is lost", "--broker-url", "https://broker.holdtest", "--token-file", h.hub.TokenFile,
		"--verify-keys", "AAAA", "--signing-key-secret", "projects/holdtest/secrets/" + writerhold.SigningKeySecret,
		"--nats", h.s.Cluster.URL()}, extra...)
	var out, stderr bytes.Buffer
	code := store.Command(h.ctx, args, io.MultiWriter(&out, stdout), &stderr, d)
	h.t.Logf("envoy-infra store %s: exit %d\n%s%s", strings.Join(args, " "), code, out.String(), stderr.String())
	return code, out.String(), stderr.String()
}

// restoreRestart runs one complete-run restore-restart in an existing store-recovery hold.
func (h *heldStore) restoreRestart(d store.Deps, run archivedRun, holdID string, extra ...string) (int, string, string) {
	return h.restoreRestartWith(d, io.Discard, run, holdID, extra...)
}

// restoreRestartWith observes the real restart's stdout between its steps, as restoreWith does.
func (h *heldStore) restoreRestartWith(d store.Deps, stdout io.Writer, run archivedRun, holdID string, extra ...string) (int, string, string) {
	args := append([]string{"restore-restart", "--as", "operator", "--hold", holdID, "--bucket", run.receipt.Bucket,
		"--manifest-prefix", "envoy-store/manifests/", "--lost-at", run.lostAt.Format(time.RFC3339Nano),
		"--reason", "restart unresolved restore", "--broker-url", "https://broker.holdtest", "--token-file", h.hub.TokenFile,
		"--verify-keys", "AAAA", "--signing-key-secret", "projects/holdtest/secrets/" + writerhold.SigningKeySecret,
		"--nats", h.s.Cluster.URL()}, extra...)
	var out, stderr bytes.Buffer
	code := store.Command(h.ctx, args, io.MultiWriter(&out, stdout), &stderr, d)
	h.t.Logf("envoy-infra store %s: exit %d\n%s%s", strings.Join(args, " "), code, out.String(), stderr.String())
	return code, out.String(), stderr.String()
}

// newEpoch runs store new-epoch --as operator in an existing store-recovery hold.
func (h *heldStore) newEpoch(d store.Deps, holdID string) (int, string, string) {
	args := []string{"new-epoch", "--as", "operator", "--hold", holdID,
		"--reason", "new epoch", "--broker-url", "https://broker.holdtest", "--token-file", h.hub.TokenFile,
		"--verify-keys", "AAAA", "--signing-key-secret", "projects/holdtest/secrets/" + writerhold.SigningKeySecret,
		"--nats", h.s.Cluster.URL()}
	var out, stderr bytes.Buffer
	code := store.Command(h.ctx, args, &out, &stderr, d)
	h.t.Logf("envoy-infra store %s: exit %d\n%s%s", strings.Join(args, " "), code, out.String(), stderr.String())
	return code, out.String(), stderr.String()
}

// requireRestoreInputs checks every base input plus a non-empty planned_stream_id.<store> for
// every backed-up store.
func requireRestoreInputs(t *testing.T, got, base map[string]string) {
	t.Helper()
	for k, v := range base {
		if got[k] != v {
			t.Fatalf("intent input %q = %q, want %q (all=%v)", k, got[k], v, got)
		}
	}
	stores := store.BackedUpStores()
	for _, name := range stores {
		if got["planned_stream_id."+name] == "" {
			t.Fatalf("intent omitted planned_stream_id.%s: %v", name, got)
		}
	}
	preflight := 0
	for key, id := range got {
		if strings.HasPrefix(key, "preflight_empty_stream_id.") {
			if id == "" {
				t.Fatalf("intent records an unreadable empty-target identity: %v", got)
			}
			preflight++
		}
	}
	if len(got) != len(base)+len(stores)+preflight {
		t.Fatalf("intent has %d keys, want %d: %v", len(got), len(base)+len(stores)+preflight, got)
	}
}

// row is the hold row as the stack's broker answers it.
func (h *heldStore) row() holdrecord.Row {
	h.t.Helper()
	row, err := h.s.Records.Row(h.ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	return row
}

// journal is hold id's journal.
func (h *heldStore) journal(id string) holdrecord.Done {
	h.t.Helper()
	d, _, err := h.s.Records.Journal(h.ctx, id)
	if err != nil {
		h.t.Fatal(err)
	}
	return d
}

// streamInfo is stream name's info, with opts, as the operator reads it under the row's phase now.
func (h *heldStore) streamInfo(name string, opts ...nats.JSOpt) *nats.StreamInfo {
	h.t.Helper()
	nc, err := h.s.ConnectOperator(h.ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	defer nc.Close()
	js, err := nc.JetStream(testnats.MaxWait(h.t))
	if err != nil {
		h.t.Fatal(err)
	}
	info, err := js.StreamInfo(name, opts...)
	if err != nil {
		h.t.Fatalf("read %s: %v", name, err)
	}
	return info
}

// requestSpy dials as nats.go does, and reads from what the client writes on each connection it
// dials the subject of every publish (PUB and HPUB): the operator's requests, as the server reads
// them, each with the hold row's phase its connection was dialed under (at), the grant the auth
// service answers that connection with. A connection made with a spied connection's options, as a
// restore's own is (store's restoreRun), takes the same spy.
type requestSpy struct {
	mu     sync.Mutex
	phase  natsgrant.OperatorPhase
	sent   []spiedRequest
	before func(spiedRequest) error
}

// spiedRequest is one publish a spied connection sent: its subject, and the row's phase its
// connection was dialed under.
type spiedRequest struct {
	phase   natsgrant.OperatorPhase
	subject string
}

// at sets the row's phase each connection dialed from now on is read under.
func (s *requestSpy) at(phase natsgrant.OperatorPhase) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.phase = phase
}

// requests are the publishes the spied connections sent so far, in the order their clients wrote
// them.
func (s *requestSpy) requests() []spiedRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sent)
}

func (s *requestSpy) Dial(network, address string) (net.Conn, error) {
	conn, err := (&net.Dialer{Timeout: 10 * time.Second}).Dial(network, address)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return &spiedConn{Conn: conn, spy: s, phase: s.phase}, nil
}

// spiedConn is one connection requestSpy dialed: the phase it was dialed under, what its client
// wrote that is no whole protocol line yet (pending), and how many bytes of a publish's payload and
// the CRLF after it are still to pass unread (skip), so no payload byte is read as a line.
type spiedConn struct {
	net.Conn
	spy     *requestSpy
	phase   natsgrant.OperatorPhase
	pending []byte
	skip    int
}

func (c *spiedConn) Write(p []byte) (int, error) {
	var requests []spiedRequest
	c.spy.mu.Lock()
	c.pending = append(c.pending, p...)
	for {
		if c.skip > 0 {
			n := min(c.skip, len(c.pending))
			c.pending, c.skip = c.pending[n:], c.skip-n
			if c.skip > 0 {
				break
			}
		}
		end := bytes.Index(c.pending, []byte("\r\n"))
		if end < 0 {
			break
		}
		fields := strings.Fields(string(c.pending[:end]))
		c.pending = c.pending[end+2:]
		// PUB <subject> [reply] <size> and HPUB <subject> [reply] <header size> <total size>, each
		// followed by its payload of the last size's bytes and a CRLF.
		if len(fields) >= 3 && (fields[0] == "PUB" || fields[0] == "HPUB") {
			if size, err := strconv.Atoi(fields[len(fields)-1]); err == nil {
				c.spy.sent = append(c.spy.sent, spiedRequest{phase: c.phase, subject: fields[1]})
				if c.spy.before != nil {
					requests = append(requests, spiedRequest{phase: c.phase, subject: fields[1]})
				}
				c.skip = size + 2
			}
		}
	}
	c.spy.mu.Unlock()
	for _, request := range requests {
		if err := c.spy.before(request); err != nil {
			_ = c.Conn.Close()
			return 0, err
		}
	}
	return c.Conn.Write(p)
}

// atLine is a writer that drops what it is written and runs do, once, at the first write that
// holds line: a command's stdout, which runs do between two of its steps.
type atLine struct {
	line string
	do   func()
	ran  bool
}

func (w *atLine) Write(p []byte) (int, error) {
	if !w.ran && bytes.Contains(p, []byte(w.line)) {
		w.ran = true
		w.do()
	}
	return len(p), nil
}

// One held command restores a complete run, records every capture/reference and every new stream
// id, and refuses a repeated run over live stores without changing any target. The misnamed
// operator control cannot connect or write a journal entry. Recovery starts again from empty
// stores, not at the next archive of a partially completed command.
func TestAHeldStoreRestoreRunsAsTheOperatorAndWritesItsJournal(t *testing.T) {
	h := startHeldStore(t)
	interest := "KV_" + bus.InterestBucket
	run := archives(t, h.fake, map[string]int{interest: 3, topology.Stream: 2})
	operator := h.deps(writerhold.NewOperator(h.hub, h.host))

	code, stdout, stderr := h.restore(operator, run, "--probe-token-file", h.hub.ProbeTokenFile)
	if code != 0 {
		t.Fatalf("whole-run restore = %d, want 0\n%s%s", code, stdout, stderr)
	}
	row := h.row()
	if row.Phase != natsgrant.OperatorPhaseHeld || !strings.Contains(stdout, "prepared hold "+row.HoldID+" ("+string(holdrecord.WorkflowStoreRecovery)+")") {
		t.Fatalf("the row/output does not name the held store-recovery operation: %+v\n%s", row, stdout)
	}
	id := row.HoldID
	d := h.journal(id)
	if d.Workflow != holdrecord.WorkflowStoreRecovery || !d.Complete || len(d.Ops) != 4 {
		t.Fatalf("want one complete restore operation after hold set: %+v", d)
	}
	intent, done := d.Ops[2], d.Ops[3]
	if intent.Command != store.CommandRestore || intent.State != holdrecord.StateIntent {
		t.Fatalf("the restore intent is %+v, want store restore intent", intent)
	}
	requireRestoreInputs(t, intent.Inputs, run.inputs(t))
	if done.Command != store.CommandRestore || done.State != holdrecord.StateDone || done.Outputs["run_id"] != run.manifest.RunID {
		t.Fatalf("want the whole-run done entry: %+v", done)
	}
	for _, name := range store.BackedUpStores() {
		info := h.streamInfo(name)
		want := uint64(0)
		if name == interest {
			want = 3
		} else if name == topology.Stream {
			want = 2
		}
		newID := done.Outputs["stream_id."+name]
		plannedID := intent.Inputs["planned_stream_id."+name]
		if info.State.Msgs != want || newID == "" || newID != plannedID || newID == done.Outputs["previous_stream_id."+name] ||
			info.Config.Metadata[bus.StreamIDMetadataKey] != newID ||
			done.Outputs["messages."+name] != strconv.FormatUint(want, 10) || done.Outputs["last_seq."+name] != strconv.FormatUint(want, 10) {
			t.Fatalf("%s's state/id do not match its planned/done entry: planned=%q info=%+v done=%+v", name, plannedID, info, done)
		}
	}
	notificationID := done.Outputs["stream_id."+topology.Stream]
	code, _, stderr = h.restore(operator, run, "--hold", id)
	if code != 1 || !strings.Contains(stderr, "refusing to restore "+interest+": it holds 3 messages") {
		t.Fatalf("restore over live stores = %d, want refusal: %s", code, stderr)
	}
	afterRefusal := h.journal(id)
	if !afterRefusal.Complete || len(afterRefusal.Ops) != len(d.Ops) {
		t.Fatalf("a pre-intent refusal changed the completed journal: before=%+v after=%+v", d, afterRefusal)
	}
	if h.streamInfo(interest).State.Msgs != 3 || h.streamInfo(topology.Stream).Config.Metadata[bus.StreamIDMetadataKey] != notificationID {
		t.Fatal("the refused whole-run preflight changed an earlier target")
	}
	entries := len(d.Ops)
	t.Run("control: the operator under the store command's former name", func(t *testing.T) {
		misnamed := writerhold.NewOperator(h.hub, h.host)
		misnamed.Connect = func(context.Context) (*nats.Conn, error) {
			return nats.Connect(h.s.Cluster.URL(), nats.UserInfo("service", holdrecordtest.OperatorToken), nats.CustomInboxPrefix(natsgrant.OperatorInbox),
				nats.Name("envoy-infra-store-restore"), nats.Timeout(10*time.Second), nats.MaxReconnects(0))
		}
		code, _, stderr := h.restore(h.deps(misnamed), run, "--hold", id)
		if code == 0 || !strings.Contains(stderr, "connect to the hub as the operator") {
			t.Fatalf("want refusal at the operator connect: %d %s", code, stderr)
		}
		if len(h.journal(id).Ops) != entries || h.streamInfo(topology.Stream).State.Msgs != 2 ||
			h.streamInfo(topology.Stream).Config.Metadata[bus.StreamIDMetadataKey] != notificationID {
			t.Fatal("the refused connect changed a stream or wrote a journal entry")
		}
	})
	if code, _, stderr := h.restoreRestart(operator, run, id); code != 0 {
		t.Fatalf("restore restarted from empty stores = %d: %s", code, stderr)
	}
	d = h.journal(id)
	done = d.Ops[len(d.Ops)-1]
	if !d.Complete || done.State != holdrecord.StateDone || done.Outputs["stream_id."+topology.Stream] == notificationID {
		t.Fatalf("want another complete whole-run restore with new ids: %+v", d)
	}
	h.s.Release(t, id)
}

// emptyBackedUpStores restarts the store-loss procedure from absent targets under the held grant.
func (h *heldStore) emptyBackedUpStores() {
	h.t.Helper()
	nc, err := h.s.ConnectOperator(h.ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	defer nc.Close()
	js, err := nc.JetStream(testnats.MaxWait(h.t))
	if err != nil {
		h.t.Fatal(err)
	}
	for _, name := range store.BackedUpStores() {
		if err := js.DeleteStream(name); err != nil && err != nats.ErrStreamNotFound {
			h.t.Fatalf("delete %s: %v", name, err)
		}
	}
}

// `envoy-infra store restore --as operator` restores the CI events stream (topology.CIEventsStream)
// inside a store-recovery hold, though the hold's preflight does not read that stream: its info is
// the held operator's grant's alone (natsgrant.Operator), so it is the restore's extra stream
// (writerhold.HeldCommand.ExtraStreams), read under the held grant right before the restore and
// again in the postcheck. On holdtest's stack, which holds no CI events stream, a spy on the
// operator's connections (requestSpy: the command's own, and its restore's, which takes the same
// dialer) reads every request each sends, with the row's phase at its connect:
//
//   - with no --hold, the restore of the stream's archive of three messages prepares and sets a
//     store-recovery hold, writes its intent naming the stream and the archive, restores the
//     archive's three messages, one on each of its subjects, to seq 3 under a new stream id, and
//     writes its done entry naming that id, which completes the record;
//   - the prepare phase's connection sends the info of every stream the preflight reads
//     (streamset.HoldStreams) and no request that names the CI events stream; a held one sends
//     the stream's restore, verification snapshots and their STREAM.INFO bracket reads; no connection sends the
//     stream's create or update.
//
// The control is the same restore again in that hold, the restored stream deleted first, with a
// republish set on the stream as the held operator, through the spy, between the restore and its
// postcheck (at the restore's own line on stdout): the spy reads that update, so it would have read
// one the restore sent. The postcheck's verifier refuses the changed configuration against its
// immediate verification baseline and writes a stop naming the restored stream. It fails when the
// restore refuses a store outside the preflight's streams,
// when the preflight reads the stream (the prepare grant refuses its info, so no hold is set), when
// the postcheck does not read it, or when the restore sends a stream update.
func TestAHeldStoreRestoreRestoresTheCIEventsStreamAsTheOperator(t *testing.T) {
	h := startHeldStore(t)
	ci := topology.CIEventsStream
	run := archives(t, h.fake, map[string]int{ci: 3})
	first := topology.CIEventsSubjectPrefix + ">"
	spy := &requestSpy{}
	op := writerhold.NewOperator(h.hub, h.host)
	op.Connect = func(ctx context.Context) (*nats.Conn, error) {
		row, err := h.s.Records.Row(ctx)
		if err != nil {
			return nil, err
		}
		spy.at(row.Phase)
		return nats.Connect(strings.Join(h.hub.NATS, ","), append(h.s.OperatorCredential(),
			nats.Timeout(10*time.Second), nats.MaxReconnects(-1), nats.SetCustomDialer(spy))...)
	}
	operator := h.deps(op)
	held := func(subject string) func(spiedRequest) bool {
		return func(r spiedRequest) bool { return r.phase == natsgrant.OperatorPhaseHeld && r.subject == subject }
	}

	code, stdout, _ := h.restore(operator, run, "--probe-token-file", h.hub.ProbeTokenFile)
	if code != 0 {
		t.Fatalf("store restore --as operator of %s with no --hold = %d, want 0", ci, code)
	}
	row := h.row()
	if row.Phase != natsgrant.OperatorPhaseHeld || !strings.Contains(stdout, "prepared hold "+row.HoldID+" ("+string(holdrecord.WorkflowStoreRecovery)+")") {
		t.Fatalf("the row is %s under hold %q after the restore, and its output does not name that store-recovery hold as prepared", row.Phase, row.HoldID)
	}
	id := row.HoldID
	d := h.journal(id)
	if d.Workflow != holdrecord.WorkflowStoreRecovery || !d.Complete || len(d.Ops) != 4 {
		t.Fatalf("hold %s's journal is %s, complete %v, with %d entries, want a complete store-recovery record of hold set and store restore: %+v", id, d.Workflow, d.Complete, len(d.Ops), d.Ops)
	}
	intent, done := d.Ops[2], d.Ops[3]
	if intent.Command != store.CommandRestore || intent.State != holdrecord.StateIntent {
		t.Fatalf("the restore's intent is %+v, want store restore's intent", intent)
	}
	requireRestoreInputs(t, intent.Inputs, run.inputs(t))
	if done.Command != store.CommandRestore || done.State != holdrecord.StateDone || done.Outputs["run_id"] != run.manifest.RunID ||
		done.Outputs["messages."+ci] != "3" || done.Outputs["last_seq."+ci] != "3" {
		t.Fatalf("the restore's last entry is %+v, want its whole-run done entry naming %s's 3 messages to seq 3", done, ci)
	}
	if done.Outputs["previous_stream_id."+ci] == "" || done.Outputs["stream_id."+ci] == "" || done.Outputs["stream_id."+ci] == done.Outputs["previous_stream_id."+ci] {
		t.Fatalf("the done entry must name a new CI stream id: %+v", done)
	}
	for _, name := range store.BackedUpStores() {
		if done.Outputs["stream_id."+name] == "" {
			t.Fatalf("the whole-run done entry omits %s", name)
		}
	}
	for _, name := range store.BackedUpStores() {
		if done.Outputs["stream_id."+name] != intent.Inputs["planned_stream_id."+name] {
			t.Fatalf("done stream_id.%s = %q, want intent planned_stream_id %q", name, done.Outputs["stream_id."+name], intent.Inputs["planned_stream_id."+name])
		}
	}
	wantSubjects := map[string]uint64{}
	for i := range 3 {
		wantSubjects[archivedSubject(first, i)] = 1
	}
	info := h.streamInfo(ci, &nats.StreamInfoRequest{SubjectsFilter: ">"})
	if info.State.Msgs != 3 || info.State.FirstSeq != 1 || info.State.LastSeq != 3 || !maps.Equal(info.State.Subjects, wantSubjects) ||
		info.Config.Metadata[bus.StreamIDMetadataKey] != done.Outputs["stream_id."+ci] {
		t.Fatalf("%s holds %d messages, seq %d to %d, per subject %v, under stream id %q: want the archive's %v, seq 1 to 3, under the done entry's %q",
			ci, info.State.Msgs, info.State.FirstSeq, info.State.LastSeq, info.State.Subjects, info.Config.Metadata[bus.StreamIDMetadataKey], wantSubjects, done.Outputs["stream_id."+ci])
	}

	sent := spy.requests()
	var prepared []string
	restoredAt := -1
	for i, request := range sent {
		if request.phase != natsgrant.OperatorPhaseHeld && strings.Contains(request.subject, ci) {
			t.Fatalf("the operator's connection under the %s phase sent %s: only the held grant reads %s", request.phase, request.subject, ci)
		}
		if request.subject == "$JS.API.STREAM.CREATE."+ci || request.subject == "$JS.API.STREAM.UPDATE."+ci {
			t.Fatalf("the restore sent %s", request.subject)
		}
		if request.phase == natsgrant.OperatorPhasePrepare {
			prepared = append(prepared, request.subject)
		}
		if held("$JS.API.STREAM.RESTORE." + ci)(request) {
			restoredAt = i
		}
	}
	for _, name := range streamset.HoldStreams() {
		if !slices.Contains(prepared, "$JS.API.STREAM.INFO."+name) {
			t.Fatalf("the prepare phase's connection sent no info of %s, which the preflight reads: the spy is blind to the preflight (it read %v)", name, prepared)
		}
	}
	if restoredAt < 0 {
		t.Fatalf("no held connection sent %s's restore: the spy is blind to the restore", ci)
	}
	if !slices.ContainsFunc(sent[restoredAt+1:], held("$JS.API.STREAM.INFO."+ci)) {
		t.Fatalf("no held connection sent %s's info after its restore: the postcheck did not read it", ci)
	}
	t.Logf("the spy read %d requests: %d under the prepare grant, none naming %s, and %s's info after its restore", len(sent), len(prepared), ci, ci)

	// The control restarts from empty targets, then sets a republish on CI between that store's
	// restore and the whole-run postcheck. Other restored stores must also appear in the stop.
	h.emptyBackedUpStores()
	source, destination := archivedSubject(first, 0), "ciaudit.k0"
	var republished error
	republish := &atLine{line: `"event":"` + store.RestoreEvent + `","store":"` + ci + `"`, do: func() {
		republished = func() error {
			nc, err := op.Connect(h.ctx)
			if err != nil {
				return err
			}
			defer nc.Close()
			js, err := nc.JetStream(testnats.MaxWait(t))
			if err != nil {
				return err
			}
			info, err := js.StreamInfo(ci)
			if err != nil {
				return err
			}
			config := info.Config
			config.RePublish = &nats.RePublish{Source: source, Destination: destination}
			_, err = js.UpdateStream(&config)
			return err
		}()
	}}
	mark := len(spy.requests())
	code, _, stderr := h.restoreWith(operator, republish, run, "--hold", id)
	if !republish.ran || republished != nil {
		t.Fatalf("control: the republish at the restore's line ran %v: %v", republish.ran, republished)
	}
	if !slices.ContainsFunc(spy.requests()[mark:], held("$JS.API.STREAM.UPDATE."+ci)) {
		t.Fatalf("control: the spy read no update of %s, which the republish sent through it", ci)
	}
	refusal := fmt.Sprintf("the reading of %s shows another configuration than T_r's", ci)
	if code != 1 || !strings.Contains(stderr, refusal) {
		t.Fatalf("control: the restore whose stream republishes before its postcheck = %d, want 1 naming %q", code, refusal)
	}
	d = h.journal(id)
	stop := d.Ops[len(d.Ops)-1]
	if d.Complete || stop.Command != store.CommandRestore || stop.State != holdrecord.StateStop ||
		!strings.Contains(stop.Outputs["reason"], refusal) || !strings.Contains(stop.Outputs["left"], ci+" restored") {
		t.Fatalf("control: after the postcheck's refusal the journal is complete %v and ends %+v, want store restore's stop naming the refusal and the restored %s", d.Complete, stop, ci)
	}
	for _, name := range store.BackedUpStores() {
		newID := h.streamInfo(name).Config.Metadata[bus.StreamIDMetadataKey]
		if newID == "" || !strings.Contains(stop.Outputs["left"], name+" restored under the new stream id "+newID) ||
			!strings.Contains(stop.Outputs["left"], name+" restored with 0 writes") {
			t.Fatalf("postcheck stop lost %s's id or the existing change account: %+v", name, stop)
		}
	}
	h.requireReleaseRefused(id)
}

func (h *heldStore) requireReleaseRefused(id string) {
	h.t.Helper()
	if _, err := h.s.Records.Admit(h.ctx, id, holdrecord.Request{Command: holdrecord.CommandRelease}, nil); err == nil {
		h.t.Fatal("release was admitted after a stopped whole-run restore")
	}
	if h.row().Phase != natsgrant.OperatorPhaseHeld {
		h.t.Fatal("a stopped whole-run restore left the held phase")
	}
}

// A journal write failure after the real all-store restore and Postcheck must retain every new
// id, supplementing rather than replacing RunHeld's original stream-kind/write account.
func TestAHeldStoreRestoreKeepsIDsWhenDoneCannotBeRecorded(t *testing.T) {
	h := startHeldStore(t)
	run := archives(t, h.fake, nil)
	var refused atomic.Bool
	h.s.Broker.Intercept(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPut || r.URL.Path != "/v1/nats-hold/records" {
			return false
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return true
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		var body struct {
			Kind  string          `json:"kind"`
			Value holdrecord.Done `json:"value"`
		}
		if json.Unmarshal(raw, &body) != nil || body.Kind != holdrecord.JournalKind || len(body.Value.Ops) == 0 {
			return false
		}
		last := body.Value.Ops[len(body.Value.Ops)-1]
		if last.Command != store.CommandRestore || last.State != holdrecord.StateDone || refused.Swap(true) {
			return false
		}
		http.Error(w, "the complete-run done write was refused", http.StatusServiceUnavailable)
		return true
	})
	operator := h.deps(writerhold.NewOperator(h.hub, h.host))
	code, stdout, stderr := h.restore(operator, run, "--probe-token-file", h.hub.ProbeTokenFile)
	if code == 0 || !refused.Load() {
		t.Fatalf("want failure at the whole-run done write: %d %s%s", code, stdout, stderr)
	}
	if strings.Contains(stdout, `"event":"`+store.RestoreRunEvent+`"`) {
		t.Fatal("a failed done write printed whole-run completion")
	}
	id := h.row().HoldID
	d := h.journal(id)
	stop := d.Ops[len(d.Ops)-1]
	if d.Complete || stop.State != holdrecord.StateStop {
		t.Fatalf("want an incomplete stopped journal: %+v", d)
	}
	for _, name := range store.BackedUpStores() {
		newID := h.streamInfo(name).Config.Metadata[bus.StreamIDMetadataKey]
		if newID == "" || !strings.Contains(stop.Outputs["left"], name+" restored under the new stream id "+newID) ||
			!strings.Contains(stop.Outputs["left"], name+" restored with 0 writes") {
			t.Fatalf("done-write stop lost %s's id or change account: %+v", name, stop)
		}
	}
	h.requireReleaseRefused(id)
}

// failingReceipt is a consumer that loses its output at one store's real restore result.
type failingReceipt struct{ store string }

func (w failingReceipt) Write(p []byte) (int, error) {
	var result store.Restored
	if json.Unmarshal(p, &result) == nil && result.Event == store.RestoreEvent && result.Store == w.store {
		return 0, io.ErrClosedPipe
	}
	return len(p), nil
}

// A failure between stores stops the actual command, records every new id including the store
// whose result could not be printed, records every unstarted store, and refuses release.
func TestAHeldStoreRestoreRecordsPartialProgressAndRefusesRelease(t *testing.T) {
	h := startHeldStore(t)
	run := archives(t, h.fake, nil)
	names := store.BackedUpStores()
	if len(names) < 3 {
		t.Fatal("partial-progress control needs at least three backed-up stores")
	}
	operator := h.deps(writerhold.NewOperator(h.hub, h.host))
	code, stdout, stderr := h.restoreWith(operator, failingReceipt{store: names[1]}, run, "--probe-token-file", h.hub.ProbeTokenFile)
	if code != 1 || !strings.Contains(stderr, "closed pipe") {
		t.Fatalf("want the second store's output failure: %d %s%s", code, stdout, stderr)
	}
	if strings.Contains(stdout, `"event":"`+store.RestoreRunEvent+`"`) {
		t.Fatal("a partial restore printed whole-run completion")
	}
	id := h.row().HoldID
	d := h.journal(id)
	stop := d.Ops[len(d.Ops)-1]
	if d.Complete || len(d.Ops) != 4 || stop.State != holdrecord.StateStop {
		t.Fatalf("want one incomplete restore operation: %+v", d)
	}
	for _, name := range names[:2] {
		newID := h.streamInfo(name).Config.Metadata[bus.StreamIDMetadataKey]
		if newID == "" || !strings.Contains(stop.Outputs["left"], name+" restored under the new stream id "+newID) {
			t.Fatalf("partial stop lost the restored %s/%s: %+v", name, newID, stop)
		}
	}
	if !strings.Contains(stop.Outputs["left"], "not started: "+strings.Join(names[2:], ", ")) {
		t.Fatalf("partial stop omitted an unstarted store: %+v", stop)
	}
	h.requireReleaseRefused(id)
}

// TestAHeldStoreRestoreRestartOwnershipAndCorruptRestage proves on the real authenticated stack:
//   - planned_stream_id.<store> values are durably recorded in intent before hub mutation and used;
//   - a failed restore/verification fences release, new-epoch and ordinary restore;
//   - a corrupt restage deletes nothing and keeps the failure unresolved;
//   - an unowned present target (including an empty unowned target) refuses before any delete and
//     never records LeftUnchanged;
//   - an intent-owned store restore-restart deletes owned non-empty targets, restores all stores
//     under fresh planned IDs, verifies records immediately and in postcheck, discharges the fence
//     in the same journal, and lets hold release succeed.
func TestAHeldStoreRestoreRestartOwnershipAndCorruptRestage(t *testing.T) {
	h := startHeldStore(t)
	interest := "KV_" + bus.InterestBucket
	run := archives(t, h.fake, map[string]int{interest: 3, topology.Stream: 2})
	names := store.BackedUpStores()
	if len(names) < 3 {
		t.Fatal("restart ownership test requires at least three backed-up stores")
	}
	operator := h.deps(writerhold.NewOperator(h.hub, h.host))

	// 1. Trigger a real partial-restore stop after restoring names[0] and names[1].
	code, stdout, stderr := h.restoreWith(operator, failingReceipt{store: names[1]}, run, "--probe-token-file", h.hub.ProbeTokenFile)
	if code != 1 || strings.Contains(stdout, `"event":"`+store.RestoreRunEvent+`"`) {
		t.Fatalf("want partial restore stop: %d %s%s", code, stdout, stderr)
	}
	id := h.row().HoldID
	d := h.journal(id)
	firstIntent := d.Ops[2]
	for _, name := range names[:2] {
		liveID := h.streamInfo(name).Config.Metadata[bus.StreamIDMetadataKey]
		if liveID == "" || liveID != firstIntent.Inputs["planned_stream_id."+name] {
			t.Fatalf("%s live id %q != first intent planned_stream_id %q", name, liveID, firstIntent.Inputs["planned_stream_id."+name])
		}
	}

	// 2. While unresolved, release, new-epoch and ordinary restore are all fenced.
	h.requireReleaseRefused(id)
	if code, _, stderr := h.newEpoch(operator, id); code == 0 || !strings.Contains(stderr, "unresolved") {
		t.Fatalf("new-epoch while unresolved = %d, want fenced refusal: %s", code, stderr)
	}
	if code, _, stderr := h.restore(operator, run, "--hold", id); code == 0 || !strings.Contains(stderr, "unresolved") {
		t.Fatalf("ordinary restore while unresolved = %d, want fenced refusal: %s", code, stderr)
	}

	// 3. Corrupt an archive in storage: store restore-restart refuses before deleting any store and
	// keeps the failure unresolved.
	entry := run.manifest.Archives[0]
	archiveKey := entry.Bucket + "\x00" + entry.Object + "\x00" + entry.Generation
	h.fake.mu.Lock()
	origBytes := slices.Clone(h.fake.objects[archiveKey])
	h.fake.objects[archiveKey] = []byte("corrupt-archive-bytes")
	h.fake.mu.Unlock()
	code, _, stderr = h.restoreRestart(operator, run, id)
	if code != 1 || !strings.Contains(stderr, "archive_sha256") {
		t.Fatalf("corrupt restage = %d, want sha256 refusal: %s", code, stderr)
	}
	for _, name := range names[:2] {
		if got := h.streamInfo(name).Config.Metadata[bus.StreamIDMetadataKey]; got != firstIntent.Inputs["planned_stream_id."+name] {
			t.Fatalf("corrupt restage altered or deleted %s: got %q", name, got)
		}
	}
	h.requireReleaseRefused(id)
	h.fake.mu.Lock()
	h.fake.objects[archiveKey] = origBytes
	h.fake.mu.Unlock()

	// 4. Plant an unowned empty stream on names[2] (a preexisting empty target whose live ID is not
	// in any restore-family intent): restart must refuse BEFORE deleting owned names[0]/names[1]
	// and must not write LeftUnchanged.
	plantUnowned := func() {
		nc, err := h.s.ConnectOperator(h.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer nc.Close()
		js, err := nc.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		var unownedRow topology.Store
		for _, r := range topology.Declared() {
			if r.Name() == names[2] {
				unownedRow = r
				break
			}
		}
		cfg := unownedRow.Config()
		cfg.Replicas, cfg.MaxBytes = 1, -1
		if cfg.Metadata == nil {
			cfg.Metadata = map[string]string{}
		}
		cfg.Metadata[bus.StreamIDMetadataKey] = "foreign-unowned-empty-id"
		_ = js.DeleteStream(names[2])
		if _, err := js.AddStream(&cfg); err != nil {
			t.Fatalf("plant unowned empty %s: %v", names[2], err)
		}
	}
	plantUnowned()
	code, _, stderr = h.restoreRestart(operator, run, id)
	if code != 1 || !strings.Contains(stderr, "refusing to restart "+names[2]) {
		t.Fatalf("unowned empty target = %d, want refusal naming %s: %s", code, names[2], stderr)
	}
	for _, name := range names[:2] {
		if got := h.streamInfo(name).Config.Metadata[bus.StreamIDMetadataKey]; got != firstIntent.Inputs["planned_stream_id."+name] {
			t.Fatalf("unowned target refusal deleted %s: got %q", name, got)
		}
	}
	d = h.journal(id)
	if !holdrecord.UnresolvedRestore(d.Ops) || len(d.Ops) != 4 || d.Complete {
		t.Fatalf("pre-intent refusal must preserve the original unresolved stop: %+v", d)
	}
	h.requireReleaseRefused(id)

	// The unknown target grants no recovery authority. Abort ends this negative row without
	// deleting it or certifying recovery. The separate preflight-owned row proves success.
	h.abort(operator, id)
}

// abort drives the real hold command, retaining its journal and releasing without recovery.
func (h *heldStore) abort(deps store.Deps, id string) {
	h.t.Helper()
	args := []string{"abort", "--hold", id, "--reason", "recovery cannot complete",
		"--broker-url", "https://broker.holdtest", "--token-file", h.hub.TokenFile,
		"--verify-keys", "AAAA", "--signing-key-secret", "projects/holdtest/secrets/" + writerhold.SigningKeySecret,
		"--nats", h.s.Cluster.URL()}
	var out, stderr bytes.Buffer
	if code := writerhold.Command(h.ctx, args, &out, &stderr, deps.Hold); code != 0 {
		h.t.Fatalf("hold abort = %d: %s%s", code, out.String(), stderr.String())
	}
	d := h.journal(id)
	if d.Complete || h.row().Phase != natsgrant.OperatorPhaseReleased {
		h.t.Fatalf("abort certified recovery or did not release: %+v", d)
	}
	intent, ok := d.Latest(holdrecord.CommandAbort, holdrecord.StateIntent)
	if !ok {
		h.t.Fatal("abort has no intent")
	}
	for i, op := range d.Ops {
		if op.State != holdrecord.StateIntent || (op.Command != store.CommandRestore && op.Command != store.CommandRestoreRestart) {
			continue
		}
		for key, value := range op.Inputs {
			if strings.HasPrefix(key, "planned_stream_id.") || strings.HasPrefix(key, "preflight_empty_stream_id.") {
				if intent.Inputs["restore_intent."+strconv.Itoa(i)+"."+key] != value {
					h.t.Fatalf("abort lost restore identity %s from intent %d: %+v", key, i, intent)
				}
			}
		}
	}
}

type targetSnapshot struct {
	ID                    string
	Created               time.Time
	Messages, First, Last uint64
	Consumers             int
}

func (h *heldStore) targets() map[string]targetSnapshot {
	h.t.Helper()
	nc, err := h.s.ConnectOperator(h.ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	defer nc.Close()
	js, err := nc.JetStream(testnats.MaxWait(h.t))
	if err != nil {
		h.t.Fatal(err)
	}
	out := map[string]targetSnapshot{}
	for _, name := range store.BackedUpStores() {
		info, err := js.StreamInfo(name)
		if err == nats.ErrStreamNotFound {
			continue
		}
		if err != nil {
			h.t.Fatal(err)
		}
		out[name] = targetSnapshot{ID: info.Config.Metadata[bus.StreamIDMetadataKey], Created: info.Created,
			Messages: info.State.Msgs, First: info.State.FirstSeq, Last: info.State.LastSeq, Consumers: info.State.Consumers}
	}
	return out
}

func (h *heldStore) requireTargets(want map[string]targetSnapshot) {
	h.t.Helper()
	if got := h.targets(); !maps.Equal(got, want) {
		h.t.Fatalf("a refusal or crash changed targets: got %+v, want %+v", got, want)
	}
}

// The first store fails after its real restore. Every later pre-existing empty target remains
// intact, and its original preflight identity permits the same-journal restart, not a raw delete.
func TestAHeldStoreRestoreRestartsUntouchedPreflightEmptyTargets(t *testing.T) {
	h := startHeldStore(t)
	names := store.BackedUpStores()
	run := archives(t, h.fake, map[string]int{names[0]: 2})
	operator := h.deps(writerhold.NewOperator(h.hub, h.host))
	code, stdout, stderr := h.restoreWith(operator, failingReceipt{store: names[0]}, run, "--probe-token-file", h.hub.ProbeTokenFile)
	if code != 1 || !strings.Contains(stderr, "closed pipe") {
		t.Fatalf("earlier-store failure = %d: %s%s", code, stdout, stderr)
	}
	id := h.row().HoldID
	before := h.journal(id)
	intent := before.Ops[2]
	untouched := 0
	for name, state := range h.targets() {
		if name == names[0] {
			continue
		}
		if state.Messages != 0 || state.Consumers != 0 || intent.Inputs["preflight_empty_stream_id."+name] != state.ID || state.ID == "" {
			t.Fatalf("later target %s was not retained under its preflight identity: %+v, %+v", name, state, intent)
		}
		untouched++
	}
	if untouched == 0 {
		t.Fatal("the fixture has no untouched pre-existing empty target")
	}
	h.fake.mu.Lock()
	reads := maps.Clone(h.fake.reads)
	h.fake.mu.Unlock()
	code, stdout, stderr = h.restoreRestart(operator, run, id)
	if code != 0 || !strings.Contains(stdout, `"event":"`+store.RestoreRunEvent+`"`) {
		t.Fatalf("preflight-owned restart = %d: %s%s", code, stdout, stderr)
	}
	after := h.journal(id)
	if !after.Complete || holdrecord.UnresolvedRestore(after.Ops) || !reflect.DeepEqual(after.Ops[:len(before.Ops)], before.Ops) {
		t.Fatalf("restart lost original intents/accounts or did not discharge: %+v", after)
	}
	for _, entry := range run.manifest.Archives {
		key := entry.Bucket + "\x00" + entry.Object + "\x00" + entry.Generation
		h.fake.mu.Lock()
		count := h.fake.reads[key] - reads[key]
		h.fake.mu.Unlock()
		if count != 1 {
			t.Fatalf("restart read immutable archive %s %d times, want one complete staging", entry.Store, count)
		}
	}
	restartIntent, _ := after.Latest(store.CommandRestoreRestart, holdrecord.StateIntent)
	done, _ := after.Latest(store.CommandRestoreRestart, holdrecord.StateDone)
	for _, name := range names {
		live := h.streamInfo(name)
		planned := restartIntent.Inputs["planned_stream_id."+name]
		if planned == "" || live.Config.Metadata[bus.StreamIDMetadataKey] != planned || done.Outputs["stream_id."+name] != planned ||
			planned == intent.Inputs["planned_stream_id."+name] {
			t.Fatalf("restart lost exact fresh planned identity for %s: %+v", name, after)
		}
	}
	if h.streamInfo(names[0]).State.Msgs != 2 {
		t.Fatal("restart lost the archive's messages")
	}
	h.s.Release(t, id)
}

// cutNextRestoreIntent commits one signed intent and loses only its reply, before Change.
func (h *heldStore) cutNextRestoreIntent() <-chan map[string]targetSnapshot {
	h.t.Helper()
	snapshots := make(chan map[string]targetSnapshot, 1)
	var cut atomic.Bool
	h.s.Broker.Intercept(func(w http.ResponseWriter, req *http.Request) bool {
		if req.Method != http.MethodPut || req.URL.Path != "/v1/nats-hold/records" {
			return false
		}
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return true
		}
		req.Body = io.NopCloser(bytes.NewReader(raw))
		var body struct {
			Kind  string          `json:"kind"`
			Value holdrecord.Done `json:"value"`
		}
		if json.Unmarshal(raw, &body) != nil || body.Kind != holdrecord.JournalKind || len(body.Value.Ops) == 0 {
			return false
		}
		last := body.Value.Ops[len(body.Value.Ops)-1]
		if last.Command != store.CommandRestore || last.State != holdrecord.StateIntent || cut.Swap(true) {
			return false
		}
		before := h.targets()
		for name, state := range before {
			if state.Messages != 0 || state.Consumers != 0 || state.ID == "" || last.Inputs["preflight_empty_stream_id."+name] != state.ID {
				http.Error(w, "intent omitted a readable empty target", http.StatusBadRequest)
				return true
			}
		}
		answer := httptest.NewRecorder()
		h.s.Broker.Routes().ServeHTTP(answer, req)
		if answer.Code < 200 || answer.Code >= 300 {
			http.Error(w, answer.Body.String(), answer.Code)
			return true
		}
		snapshots <- before
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
		return true
	})
	return snapshots
}

// Losing the intent reply changes no target. The real crash rerun retains the first intent.
func TestAHeldStoreRestoreRerunsAfterDurablePreflightBeforeDelete(t *testing.T) {
	h := startHeldStore(t)
	run := archives(t, h.fake, nil)
	operator := h.deps(writerhold.NewOperator(h.hub, h.host))
	cut := h.cutNextRestoreIntent()
	code, stdout, stderr := h.restore(operator, run, "--probe-token-file", h.hub.ProbeTokenFile)
	if code == 0 {
		t.Fatalf("durable-preflight crash was not reached: %d %s%s", code, stdout, stderr)
	}
	h.s.Broker.Intercept(nil)
	beforeTargets := testwait.Receive(t, "the committed preflight intent before any deletion", cut)
	id := h.row().HoldID
	before := h.journal(id)
	if len(before.Ops) != 3 || before.Ops[2].State != holdrecord.StateIntent {
		t.Fatalf("crash did not retain its original pending intent: %+v", before)
	}
	h.requireTargets(beforeTargets)
	h.s.Broker.Restart()
	code, stdout, stderr = h.restore(operator, run, "--hold", id)
	if code != 0 {
		t.Fatalf("journaled crash rerun = %d: %s%s", code, stdout, stderr)
	}
	after := h.journal(id)
	if !after.Complete || !reflect.DeepEqual(after.Ops[:len(before.Ops)], before.Ops) {
		t.Fatalf("crash rerun replaced original intent/accounting: %+v", after)
	}
	h.s.Release(t, id)
}

// Each fault follows a durable preflight intent. Neither its crash rerun nor restart may adopt
// another identity or delete an empty-owned target that gained a message or consumer.
func TestAHeldStoreRestoreRestartRefusesChangedPreflightTargets(t *testing.T) {
	for _, fault := range []string{"identity", "unreadable identity", "message", "consumer"} {
		t.Run(fault, func(t *testing.T) {
			h := startHeldStore(t)
			run := archives(t, h.fake, nil)
			operator := h.deps(writerhold.NewOperator(h.hub, h.host))
			cut := h.cutNextRestoreIntent()
			if code, _, stderr := h.restore(operator, run, "--probe-token-file", h.hub.ProbeTokenFile); code == 0 {
				t.Fatalf("preflight crash = %d: %s", code, stderr)
			}
			h.s.Broker.Intercept(nil)
			testwait.Receive(t, "the durable preflight intent", cut)
			id := h.row().HoldID
			d := h.journal(id)
			target := "KV_" + bus.InterestBucket
			if fault == "consumer" {
				target = topology.Stream
			}
			oldID := d.Ops[2].Inputs["preflight_empty_stream_id."+target]
			if oldID == "" {
				t.Fatal("the empty target was not journaled")
			}
			nc, err := h.s.ConnectOperator(h.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer nc.Close()
			js, err := nc.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			info := h.streamInfo(target)
			switch fault {
			case "identity", "unreadable identity":
				if fault == "identity" {
					info.Config.Metadata[bus.StreamIDMetadataKey] = "replacement-empty-id"
				} else {
					delete(info.Config.Metadata, bus.StreamIDMetadataKey)
				}
				_, err = js.UpdateStream(&info.Config)
			case "message":
				_, err = js.Publish("$KV."+bus.InterestBucket+".hold.barrier", []byte("new data"))
			case "consumer":
				_, err = js.AddConsumer(target, &nats.ConsumerConfig{Durable: "preflight-fault", AckPolicy: nats.AckExplicitPolicy})
			}
			if err != nil {
				t.Fatal(err)
			}
			want := h.targets()
			// A failing pre-intent read must close the old pending run, without certifying
			// unchanged or writing a replacement intent that adopts its new live reading.
			code, stdout, stderr := h.restore(operator, run, "--hold", id)
			if code == 0 || !strings.Contains(stderr, target) {
				t.Fatalf("crash rerun accepted %s: %d %s%s", fault, code, stdout, stderr)
			}
			h.requireTargets(want)
			stopped := h.journal(id)
			if len(stopped.Ops) != 4 || stopped.Ops[3].State != holdrecord.StateStop ||
				stopped.Ops[3].Outputs["left"] == holdrecord.LeftUnchanged || !reflect.DeepEqual(stopped.Ops[:3], d.Ops) {
				t.Fatalf("failed preflight stranded or rewrote its old intent: %+v", stopped)
			}
			code, stdout, stderr = h.restoreRestart(operator, run, id)
			if code == 0 || !strings.Contains(stderr, target) {
				t.Fatalf("restart accepted changed %s: %d %s%s", fault, code, stdout, stderr)
			}
			h.requireTargets(want)
			after := h.journal(id)
			if !reflect.DeepEqual(stopped.Ops, after.Ops) || !holdrecord.UnresolvedRestore(after.Ops) {
				t.Fatalf("preflight refusal changed the journal or certified unchanged: %+v", after)
			}
			h.abort(operator, id)
		})
	}
}

// An older intent with planned IDs alone owns none of the pre-existing empty targets.
// This is also the omitted-preflight-record control for the successful same-journal restart.
func TestAHeldStoreRestoreRestartDoesNotAdoptAnUnrecordedEmptyTarget(t *testing.T) {
	h := startHeldStore(t)
	run := archives(t, h.fake, nil)
	id := h.s.Prepare(t, holdrecord.WorkflowStoreRecovery)
	h.s.HoldWithoutTheSteps(t, id)
	inputs := map[string]string{}
	for _, name := range store.BackedUpStores() {
		inputs["planned_stream_id."+name] = "unconfirmed-plan-" + name
	}
	if _, err := h.s.Records.Admit(h.ctx, id, holdrecord.Request{Command: store.CommandRestore}, inputs); err != nil {
		t.Fatal(err)
	}
	if err := h.s.Records.AppendStopLeft(h.ctx, id, store.CommandRestore, "older attempt failed", "a prior restore may have changed a target"); err != nil {
		t.Fatal(err)
	}
	before := h.journal(id)
	want := h.targets()
	for name, target := range want {
		if target.ID == "" || target.Messages != 0 || target.Consumers != 0 {
			t.Fatalf("omitted-record control needs readable empty targets: %s %+v", name, target)
		}
	}
	operator := h.deps(writerhold.NewOperator(h.hub, h.host))
	code, stdout, stderr := h.restoreRestart(operator, run, id)
	if code == 0 || !strings.Contains(stderr, "not recorded in this hold's restore intents") {
		t.Fatalf("restart adopted an unrecorded empty target: %d %s%s", code, stdout, stderr)
	}
	h.requireTargets(want)
	if after := h.journal(id); !reflect.DeepEqual(after.Ops, before.Ops) || !holdrecord.UnresolvedRestore(after.Ops) {
		t.Fatalf("unrecorded target refusal changed the original journal: %+v", after)
	}
	h.abort(operator, id)
}

func (h *heldStore) spiedOperator(spy *requestSpy) *writerhold.Operator {
	h.t.Helper()
	op := writerhold.NewOperator(h.hub, h.host)
	op.Connect = func(ctx context.Context) (*nats.Conn, error) {
		row, err := h.s.Records.Row(ctx)
		if err != nil {
			return nil, err
		}
		spy.at(row.Phase)
		return nats.Connect(strings.Join(h.hub.NATS, ","), append(h.s.OperatorCredential(),
			nats.Timeout(10*time.Second), nats.MaxReconnects(0), nats.SetCustomDialer(spy))...)
	}
	return op
}

// An unreadable held preflight closes the original pending run on its valid stop path. It
// acquires no replacement intent and does not certify unchanged after the earlier crash.
func TestAHeldStoreRestorePreflightReadFailureClosesPendingRun(t *testing.T) {
	h := startHeldStore(t)
	run := archives(t, h.fake, nil)
	operator := h.deps(writerhold.NewOperator(h.hub, h.host))
	cut := h.cutNextRestoreIntent()
	if code, _, stderr := h.restore(operator, run, "--probe-token-file", h.hub.ProbeTokenFile); code == 0 {
		t.Fatalf("preflight crash did not fail: %s", stderr)
	}
	h.s.Broker.Intercept(nil)
	want := testwait.Receive(t, "the durable original preflight intent", cut)
	id := h.row().HoldID
	before := h.journal(id)
	var fault atomic.Bool
	spy := &requestSpy{before: func(request spiedRequest) error {
		if request.subject == "$JS.API.STREAM.INFO."+topology.Stream && !fault.Swap(true) {
			return io.ErrUnexpectedEOF
		}
		return nil
	}}
	code, stdout, stderr := h.restore(h.deps(h.spiedOperator(spy)), run, "--hold", id)
	if code == 0 || !fault.Load() {
		t.Fatalf("unreadable preflight was not exercised: %d %s%s", code, stdout, stderr)
	}
	h.requireTargets(want)
	after := h.journal(id)
	if len(after.Ops) != len(before.Ops)+1 || !reflect.DeepEqual(after.Ops[:len(before.Ops)], before.Ops) ||
		after.Ops[len(before.Ops)].State != holdrecord.StateStop ||
		after.Ops[len(before.Ops)].Outputs["left"] == holdrecord.LeftUnchanged || !holdrecord.UnresolvedRestore(after.Ops) {
		t.Fatalf("unreadable preflight stranded, adopted, or certified unchanged: %+v", after)
	}
	h.abort(operator, id)
}

// The fourth held INFO is clearTarget's immediate read: the intent preflight, RunHeld's
// baseline, and the all-target restart preflight already passed. Each fault must stop deletion.
func TestAHeldStoreRestoreRestartRechecksPreflightTargetsBeforeDelete(t *testing.T) {
	for _, fault := range []string{"identity", "message", "consumer", "unreadable state"} {
		t.Run(fault, func(t *testing.T) {
			h := startHeldStore(t)
			run := archives(t, h.fake, nil)
			operator := h.deps(writerhold.NewOperator(h.hub, h.host))
			cut := h.cutNextRestoreIntent()
			if code, _, stderr := h.restore(operator, run, "--probe-token-file", h.hub.ProbeTokenFile); code == 0 {
				t.Fatalf("preflight crash did not fail: %s", stderr)
			}
			h.s.Broker.Intercept(nil)
			testwait.Receive(t, "the durable preflight intent", cut)
			id := h.row().HoldID
			// The failed connection takes the existing runner's pending-crash stop path.
			disconnected := writerhold.NewOperator(h.hub, h.host)
			disconnected.Connect = func(context.Context) (*nats.Conn, error) { return nil, io.ErrClosedPipe }
			if code, _, stderr := h.restore(h.deps(disconnected), run, "--hold", id); code == 0 {
				t.Fatalf("pending crash stop did not fail: %s", stderr)
			}
			beforeJournal := h.journal(id)
			before := h.targets()
			target := topology.Stream
			if fault == "message" {
				target = "KV_" + bus.InterestBucket
			}
			if beforeJournal.Ops[2].Inputs["preflight_empty_stream_id."+target] != before[target].ID {
				t.Fatal("the immediate-read fault target has no original preflight authority")
			}
			nc, err := h.s.ConnectOperator(h.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer nc.Close()
			js, err := nc.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			var infos atomic.Int32
			var planted atomic.Bool
			plantErrors := make(chan error, 1)
			spy := &requestSpy{before: func(request spiedRequest) error {
				if request.subject != "$JS.API.STREAM.INFO."+target || infos.Add(1) != 4 {
					return nil
				}
				planted.Store(true)
				if fault == "unreadable state" {
					plantErrors <- nil
					return io.ErrUnexpectedEOF
				}
				var err error
				switch fault {
				case "identity":
					var info *nats.StreamInfo
					info, err = js.StreamInfo(target)
					if err == nil {
						info.Config.Metadata[bus.StreamIDMetadataKey] = "changed-before-delete"
						_, err = js.UpdateStream(&info.Config)
					}
				case "message":
					_, err = js.Publish("$KV."+bus.InterestBucket+".hold.barrier", []byte("gained before deletion"))
				case "consumer":
					_, err = js.AddConsumer(target, &nats.ConsumerConfig{Durable: "gained-before-delete", AckPolicy: nats.AckExplicitPolicy})
				}
				plantErrors <- err
				return err
			}}
			code, stdout, stderr := h.restoreRestart(h.deps(h.spiedOperator(spy)), run, id)
			if code == 0 || !planted.Load() {
				t.Fatalf("immediate %s validation was not exercised: %d %s%s", fault, code, stdout, stderr)
			}
			if err := testwait.Receive(t, "the immediate-read fault plant", plantErrors); err != nil {
				t.Fatal(err)
			}
			after := h.targets()
			kept, ok := after[target]
			if !ok || kept.Created != before[target].Created {
				t.Fatalf("restart deleted or recreated the changed preflight target %s: %+v", target, after)
			}
			switch fault {
			case "identity":
				if kept.ID != "changed-before-delete" {
					t.Fatalf("restart replaced the changed identity: %+v", kept)
				}
			case "message":
				if kept.Messages != before[target].Messages+1 || kept.Last != before[target].Last+1 {
					t.Fatalf("restart lost the gained message: %+v", kept)
				}
			case "consumer":
				if kept.Consumers != before[target].Consumers+1 {
					t.Fatalf("restart lost the gained consumer: %+v", kept)
				}
			case "unreadable state":
				h.requireTargets(before)
			}
			d := h.journal(id)
			last := d.Ops[len(d.Ops)-1]
			if !reflect.DeepEqual(d.Ops[:len(beforeJournal.Ops)], beforeJournal.Ops) || d.Complete ||
				last.State != holdrecord.StateStop || last.Outputs["left"] == holdrecord.LeftUnchanged ||
				!holdrecord.UnresolvedRestore(d.Ops) {
				t.Fatalf("failed immediate read lost earlier accounting or certified unchanged: %+v", d)
			}
			h.abort(operator, id)
		})
	}
}

// With no earlier restore attempt, a failed input read must not create or strand an intent.
func TestAHeldStoreRestorePreflightReadFailureLeavesUnusedHoldReleasable(t *testing.T) {
	h := startHeldStore(t)
	run := archives(t, h.fake, nil)
	id := h.s.Prepare(t, holdrecord.WorkflowStoreRecovery)
	h.s.HoldWithoutTheSteps(t, id)
	before := h.journal(id)
	want := h.targets()
	var fault atomic.Bool
	spy := &requestSpy{before: func(request spiedRequest) error {
		if request.subject == "$JS.API.STREAM.INFO."+topology.Stream && !fault.Swap(true) {
			return io.ErrUnexpectedEOF
		}
		return nil
	}}
	code, stdout, stderr := h.restore(h.deps(h.spiedOperator(spy)), run, "--hold", id)
	if code == 0 || !fault.Load() {
		t.Fatalf("unused hold's failed preflight was not exercised: %d %s%s", code, stdout, stderr)
	}
	h.requireTargets(want)
	after := h.journal(id)
	if !reflect.DeepEqual(after.Ops, before.Ops) {
		t.Fatalf("failed input read created an intent or stop: %+v", after)
	}
	h.s.Release(t, id)
}
