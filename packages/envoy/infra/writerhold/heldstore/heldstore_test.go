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
	"slices"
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
// lost hub held them, with n messages in each of written (archivedSubject), the notification
// stream and the CI events stream each under a stream id of its own, which a restore replaces, and
// returns each store's receipt.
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
		if config.Name == topology.Stream || config.Name == topology.CIEventsStream {
			config.Metadata[bus.StreamIDMetadataKey] = nuid.Next()
		}
		if _, err := js.AddStream(&config); err != nil {
			t.Fatalf("make %s: %v", config.Name, err)
		}
		for i := range written[config.Name] {
			subject := archivedSubject(config.Subjects[0], i)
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
	return &heldStore{t: t, ctx: ctx, s: s, fake: newFakeStorage(t),
		hub: writerhold.HubFlags{NATS: s.Cluster.URLs(), TokenFile: writeFile(t, dir, "operator-token", holdrecordtest.OperatorToken),
			ProbeTokenFile: writeFile(t, dir, "probe-token", s.ProbeToken())},
		host: writerhold.KubeHub{Client: s.Kube.Client, Namespace: holdtest.Namespace, StatefulSet: holdtest.StatefulSet,
			ConfigMap: holdtest.ConfigMap, Forward: s.Kube, Disks: stackDisks{holdtest.NewDisks(len(s.Cluster.Servers))}},
	}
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

// restore runs `envoy-infra store restore --as operator --replace-empty` of the archive ref names
// on d, with the hold's flags and then extra, and returns its exit code, its stdout and its stderr.
func (h *heldStore) restore(d store.Deps, ref store.ArchiveRef, extra ...string) (int, string, string) {
	return h.restoreWith(d, io.Discard, ref, extra...)
}

// restoreWith is restore with each write of the command's stdout written to stdout too, as the
// command writes it.
func (h *heldStore) restoreWith(d store.Deps, stdout io.Writer, ref store.ArchiveRef, extra ...string) (int, string, string) {
	args := append([]string{"restore", "--as", "operator", "--bucket", ref.Bucket, "--object", ref.Object, "--generation", ref.Generation,
		"--replace-empty", "--reason", "the store is lost", "--broker-url", "https://broker.holdtest", "--token-file", h.hub.TokenFile,
		"--verify-keys", "AAAA", "--signing-key-secret", "projects/holdtest/secrets/" + writerhold.SigningKeySecret,
		"--nats", h.s.Cluster.URL()}, extra...)
	var out, stderr bytes.Buffer
	code := store.Command(h.ctx, args, io.MultiWriter(&out, stdout), &stderr, d)
	h.t.Logf("envoy-infra store %s: exit %d\n%s%s", strings.Join(args, " "), code, out.String(), stderr.String())
	return code, out.String(), stderr.String()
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
	mu    sync.Mutex
	phase natsgrant.OperatorPhase
	sent  []spiedRequest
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
				c.skip = size + 2
			}
		}
	}
	c.spy.mu.Unlock()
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
	h := startHeldStore(t)
	interest := "KV_" + bus.InterestBucket
	refs := archives(t, h.fake, map[string]int{interest: 3, topology.Stream: 2})
	operator := h.deps(writerhold.NewOperator(h.hub, h.host))

	code, stdout, _ := h.restore(operator, refs[interest], "--probe-token-file", h.hub.ProbeTokenFile)
	if code != 0 {
		t.Fatalf("store restore --as operator with no --hold = %d, want 0", code)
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
	wantInputs := map[string]string{"store": interest, "bucket": refs[interest].Bucket, "object": refs[interest].Object,
		"generation": refs[interest].Generation, "replace_empty": "true"}
	if intent.Command != store.CommandRestore || intent.State != holdrecord.StateIntent || !maps.Equal(intent.Inputs, wantInputs) {
		t.Fatalf("the restore's intent is %+v, want store restore's intent with inputs %v", intent, wantInputs)
	}
	if done.Command != store.CommandRestore || done.State != holdrecord.StateDone || done.Outputs["messages"] != "3" || done.Outputs["last_seq"] != "3" {
		t.Fatalf("the restore's last entry is %+v, want its done entry naming 3 messages to seq 3", done)
	}
	info := h.streamInfo(interest)
	if info.State.Msgs != 3 || info.Config.Metadata[bus.StreamIDMetadataKey] == "" || info.Config.Metadata[bus.StreamIDMetadataKey] != done.Outputs["stream_id"] {
		t.Fatalf("%s holds %d messages under stream id %q, and the done entry names stream id %q: want the archive's 3 under that id",
			interest, info.State.Msgs, info.Config.Metadata[bus.StreamIDMetadataKey], done.Outputs["stream_id"])
	}

	code, _, stderr := h.restore(operator, refs[interest], "--hold", id)
	if code != 1 || !strings.Contains(stderr, "refusing to restore "+interest+": it holds 3 messages") {
		t.Fatalf("the restore over a store holding messages = %d, want 1 naming the refusal", code)
	}
	d = h.journal(id)
	stop := d.Ops[len(d.Ops)-1]
	if d.Complete || stop.Command != store.CommandRestore || stop.State != holdrecord.StateStop || stop.Outputs["left"] != holdrecord.LeftUnchanged ||
		!strings.Contains(stop.Outputs["reason"], "refusing to restore "+interest) {
		t.Fatalf("after the refused restore the journal is complete %v and ends %+v, want store restore's stop recording %q", d.Complete, stop, holdrecord.LeftUnchanged)
	}
	if info := h.streamInfo(interest); info.State.Msgs != 3 {
		t.Fatalf("the refused restore left %s holding %d messages, not 3", interest, info.State.Msgs)
	}
	entries := len(d.Ops)

	t.Run("control: the operator under the store command's former name", func(t *testing.T) {
		misnamed := writerhold.NewOperator(h.hub, h.host)
		misnamed.Connect = func(context.Context) (*nats.Conn, error) {
			return nats.Connect(h.s.Cluster.URL(), nats.UserInfo("service", holdrecordtest.OperatorToken), nats.CustomInboxPrefix(natsgrant.OperatorInbox),
				nats.Name("envoy-infra-store-restore"), nats.Timeout(10*time.Second), nats.MaxReconnects(0))
		}
		code, _, stderr := h.restore(h.deps(misnamed), refs[topology.Stream], "--hold", id)
		if code == 0 || !strings.Contains(stderr, "connect to the hub as the operator") {
			t.Fatalf("the restore whose operator lacks the operator's name = %d, want refused at its connect", code)
		}
		if got := len(h.journal(id).Ops); got != entries {
			t.Fatalf("the refused connect wrote %d journal entries", got-entries)
		}
		if info := h.streamInfo(topology.Stream); info.State.Msgs != 0 {
			t.Fatalf("the refused connect restored %s: it holds %d messages", topology.Stream, info.State.Msgs)
		}
	})

	if code, _, _ := h.restore(operator, refs[topology.Stream], "--hold", id); code != 0 {
		t.Fatalf("the notification stream's restore in hold %s = %d, want 0", id, code)
	}
	d = h.journal(id)
	done = d.Ops[len(d.Ops)-1]
	if !d.Complete || done.Command != store.CommandRestore || done.State != holdrecord.StateDone || done.Outputs["store"] != topology.Stream {
		t.Fatalf("after the notification stream's restore the journal is complete %v and ends %+v, want its done entry", d.Complete, done)
	}
	info = h.streamInfo(topology.Stream)
	if info.State.Msgs != 2 || info.Config.Metadata[bus.StreamIDMetadataKey] != done.Outputs["stream_id"] ||
		done.Outputs["stream_id"] == done.Outputs["previous_stream_id"] || done.Outputs["previous_stream_id"] == "" {
		t.Fatalf("%s holds %d messages under %q, and the done entry names %q after %q: want the archive's 2 under a new id",
			topology.Stream, info.State.Msgs, info.Config.Metadata[bus.StreamIDMetadataKey], done.Outputs["stream_id"], done.Outputs["previous_stream_id"])
	}
	h.s.Release(t, id)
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
//     the stream's restore and then its info, the postcheck's reading; and no connection sends the
//     stream's create or update.
//
// The control is the same restore again in that hold, the restored stream deleted first, with a
// republish set on the stream as the held operator, through the spy, between the restore and its
// postcheck (at the restore's own line on stdout): the spy reads that update, so it would have read
// one the restore sent, and the postcheck refuses the stream for its republish, which no other step
// reads (the census refuses only a republish onto a protected subject), and writes a stop naming
// the restored stream. It fails when the restore refuses a store outside the preflight's streams,
// when the preflight reads the stream (the prepare grant refuses its info, so no hold is set), when
// the postcheck does not read it, or when the restore sends a stream update.
func TestAHeldStoreRestoreRestoresTheCIEventsStreamAsTheOperator(t *testing.T) {
	h := startHeldStore(t)
	ci := topology.CIEventsStream
	ref := archives(t, h.fake, map[string]int{ci: 3})[ci]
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

	code, stdout, _ := h.restore(operator, ref, "--probe-token-file", h.hub.ProbeTokenFile)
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
	wantInputs := map[string]string{"store": ci, "bucket": ref.Bucket, "object": ref.Object, "generation": ref.Generation, "replace_empty": "true"}
	if intent.Command != store.CommandRestore || intent.State != holdrecord.StateIntent || !maps.Equal(intent.Inputs, wantInputs) {
		t.Fatalf("the restore's intent is %+v, want store restore's intent with inputs %v", intent, wantInputs)
	}
	if done.Command != store.CommandRestore || done.State != holdrecord.StateDone || done.Outputs["store"] != ci ||
		done.Outputs["messages"] != "3" || done.Outputs["last_seq"] != "3" {
		t.Fatalf("the restore's last entry is %+v, want its done entry naming %s's 3 messages to seq 3", done, ci)
	}
	if done.Outputs["previous_stream_id"] == "" || done.Outputs["stream_id"] == "" || done.Outputs["stream_id"] == done.Outputs["previous_stream_id"] {
		t.Fatalf("the done entry names stream id %q after the archive's %q, want a new one", done.Outputs["stream_id"], done.Outputs["previous_stream_id"])
	}
	wantSubjects := map[string]uint64{}
	for i := range 3 {
		wantSubjects[archivedSubject(first, i)] = 1
	}
	info := h.streamInfo(ci, &nats.StreamInfoRequest{SubjectsFilter: ">"})
	if info.State.Msgs != 3 || info.State.FirstSeq != 1 || info.State.LastSeq != 3 || !maps.Equal(info.State.Subjects, wantSubjects) ||
		info.Config.Metadata[bus.StreamIDMetadataKey] != done.Outputs["stream_id"] {
		t.Fatalf("%s holds %d messages, seq %d to %d, per subject %v, under stream id %q: want the archive's %v, seq 1 to 3, under the done entry's %q",
			ci, info.State.Msgs, info.State.FirstSeq, info.State.LastSeq, info.State.Subjects, info.Config.Metadata[bus.StreamIDMetadataKey], wantSubjects, done.Outputs["stream_id"])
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

	// The control: the restored stream deleted, and the same restore in the hold, with a republish
	// of one of its subjects set on the restored stream before its postcheck.
	nc, err := h.s.ConnectOperator(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	js, err := nc.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := js.DeleteStream(ci); err != nil {
		t.Fatalf("delete %s as the held operator: %v", ci, err)
	}
	nc.Close()
	source, destination := archivedSubject(first, 0), "ciaudit.k0"
	var republished error
	republish := &atLine{line: `"event":"` + store.RestoreEvent + `"`, do: func() {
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
	code, _, stderr := h.restoreWith(operator, republish, ref, "--hold", id)
	if !republish.ran || republished != nil {
		t.Fatalf("control: the republish at the restore's line ran %v: %v", republish.ran, republished)
	}
	if !slices.ContainsFunc(spy.requests()[mark:], held("$JS.API.STREAM.UPDATE."+ci)) {
		t.Fatalf("control: the spy read no update of %s, which the republish sent through it", ci)
	}
	refusal := fmt.Sprintf("the protected stream %s has republish %q", ci, source+" -> "+destination)
	if code != 1 || !strings.Contains(stderr, refusal) {
		t.Fatalf("control: the restore whose stream republishes before its postcheck = %d, want 1 naming %q", code, refusal)
	}
	d = h.journal(id)
	stop := d.Ops[len(d.Ops)-1]
	if d.Complete || stop.Command != store.CommandRestore || stop.State != holdrecord.StateStop ||
		!strings.Contains(stop.Outputs["reason"], refusal) || !strings.Contains(stop.Outputs["left"], ci+" restored") {
		t.Fatalf("control: after the postcheck's refusal the journal is complete %v and ends %+v, want store restore's stop naming the refusal and the restored %s", d.Complete, stop, ci)
	}
}
