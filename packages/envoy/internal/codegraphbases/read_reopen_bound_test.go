package codegraphbases

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"google.golang.org/api/option"
)

const (
	reopenBoundCeiling     = 8
	reopenBoundJob         = "cgb-update-7f3a9c"
	reopenBoundLarge       = 256 << 10
	reopenBoundOutage      = "two_unavailable_then_one_mid_body_cut"
	reopenBoundRecovery    = "two_unavailable_then_whole"
	reopenBoundUnavailable = "every_response_unavailable"
)

var reopenBoundFaults = []string{"cut_before_first_byte", "repeated_mid_body_cut"}

var reopenBoundControls = []struct {
	mode     string
	requests int32
}{{"normal", 1}, {"one_mid_body_cut", 2}}

type reopenBoundStore struct {
	t           *testing.T
	fake        *objectTestServer
	store       Store
	fixture     objectTestGenerationFixture
	podVersion  int64
	listVersion int64
	requests    atomic.Int32
}

func newReopenBoundStore(t *testing.T) *reopenBoundStore {
	t.Helper()
	fake, store := newObjectTestStore(t)
	s := &reopenBoundStore{t: t, fake: fake, store: store, fixture: seedObjectTestGeneration(t, fake)}
	prepareFixtureIndex(t, fake, s.fixture, s.fixture.entry)
	fake.putJSON(SourcesObjectName, Sources{Revision: 1, Sources: []Source{}})
	s.podVersion = fake.putJSON(reopenBoundPodReceipt(t), RunResult{
		RepositoryID: objectTestRepositoryID, Job: reopenBoundJob, PodUID: objectTestPodUID,
		Attempt: 2, Generation: objectTestGeneration, Reason: "listed",
	})
	s.listVersion = fake.put(listReceiptKey, readObjectGolden(t, "list-run-result"))
	return s
}

func reopenBoundPodReceipt(t *testing.T) string {
	t.Helper()
	name, err := RunResultObjectName(objectTestRepo, objectTestRepositoryID, objectTestEngineHash, reopenBoundJob, objectTestPodUID)
	if err != nil {
		t.Fatal(err)
	}
	return name
}

func reopenBoundPayload(t *testing.T) []byte {
	t.Helper()
	payload := make([]byte, reopenBoundLarge)
	if _, err := rand.NewChaCha8([32]byte{}).Read(payload); err != nil {
		t.Fatal(err)
	}
	return payload
}

func (s *reopenBoundStore) stored(object string) (int64, []byte) {
	s.fake.mu.Lock()
	defer s.fake.mu.Unlock()
	generation := s.fake.live[object]
	return generation, s.fake.objects[object][generation]
}

func (s *reopenBoundStore) serveMedia(object, mode string) {
	path := "/storage/v1/b/" + objectTestBucket + "/o/" + object
	s.fake.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != path || r.URL.Query().Get("alt") != "media" {
			return false
		}
		serving, available := reopenBoundServing(w, mode, s.requests.Add(1))
		if !available {
			return true
		}
		generation, raw := s.stored(object)
		w.Header().Set("X-Goog-Generation", strconv.FormatInt(generation, 10))
		serveReopenBoundBody(w, r, serving, raw)
		return true
	}
}

func (s *reopenBoundStore) serveMetadata(object, mode string) {
	path := "/storage/v1/b/" + objectTestBucket + "/o/" + object
	s.fake.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != path || r.URL.Query().Get("alt") == "media" {
			return false
		}
		serving, available := reopenBoundServing(w, mode, s.requests.Add(1))
		if !available {
			return true
		}
		generation, raw := s.stored(object)
		attrs := httptest.NewRecorder()
		s.fake.writeAttrs(attrs, object, generation, raw, false)
		w.Header().Set("Content-Type", "application/json")
		serveReopenBoundBody(w, r, serving, attrs.Body.Bytes())
		return true
	}
}

func (s *reopenBoundStore) serveListing(mode string) {
	path := "/storage/v1/b/" + objectTestBucket + "/o"
	s.fake.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != path {
			return false
		}
		serving, available := reopenBoundServing(w, mode, s.requests.Add(1))
		if !available {
			return true
		}
		w.Header().Set("Content-Type", "application/json")
		serveReopenBoundBody(w, r, serving, []byte(`{"items":[]}`+"\n"))
		return true
	}
}

func reopenBoundServing(w http.ResponseWriter, mode string, request int32) (string, bool) {
	switch {
	case mode == reopenBoundUnavailable, mode == reopenBoundOutage && request <= 2, mode == reopenBoundRecovery && request <= 2:
		storageTestHTTPError(w, http.StatusServiceUnavailable, "fixture outage")
		return "", false
	case mode == reopenBoundOutage:
		mode, request = "one_mid_body_cut", request-2
	case mode == reopenBoundRecovery:
		mode = "normal"
	}
	if request > 1 && mode == "one_mid_body_cut" {
		return "normal", true
	}
	return mode, true
}

func serveReopenBoundBody(w http.ResponseWriter, r *http.Request, mode string, raw []byte) {
	start := 0
	if spec, ranged := strings.CutPrefix(r.Header.Get("Range"), "bytes="); ranged {
		first, _, _ := strings.Cut(spec, "-")
		offset, err := strconv.Atoi(first)
		if err != nil || offset < 0 || offset >= len(raw) {
			storageTestHTTPError(w, http.StatusRequestedRangeNotSatisfiable, "fixture cannot serve the requested range")
			return
		}
		start = offset
	}
	body := raw[start:]
	status := http.StatusOK
	if start > 0 {
		status = http.StatusPartialContent
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(raw)-1, len(raw)))
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	switch mode {
	case "cut_before_first_byte":
		body = nil
	case "repeated_mid_body_cut":
		body = body[:1]
	case "one_mid_body_cut":
		if start == 0 {
			body = body[:len(body)/2]
		}
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
	_ = http.NewResponseController(w).Flush()
}

type reopenBoundRead struct {
	name    string
	object  func(s *reopenBoundStore) string
	enlarge func(s *reopenBoundStore, payload []byte)
	read    func(ctx context.Context, s *reopenBoundStore) (string, error)
	reasons map[string]string
}

func reopenBoundReads() []reopenBoundRead {
	object := "gs://" + objectTestBucket + "/" + objectTestIndexName()
	return []reopenBoundRead{
		{
			name:    "index",
			object:  func(*reopenBoundStore) string { return objectTestIndexName() },
			enlarge: func(s *reopenBoundStore, payload []byte) { s.fake.put(objectTestIndexName(), payload) },
			read: func(ctx context.Context, s *reopenBoundStore) (string, error) {
				indexes, err := s.store.ReadRepositoryIndexes(ctx, BucketPair{fixtureTestRegion: objectTestBucket}, objectTestRepo, objectTestRepositoryID, objectTestEngineHash)
				if err != nil {
					return "", err
				}
				read := indexes.Buckets[objectTestBucket]
				if read.Err == nil && len(read.Index.Entries) != 1 {
					return "", fmt.Errorf("index read kept %d entries, want 1", len(read.Index.Entries))
				}
				return strings.Join(indexes.Withdrawals.Unread, "\n"), read.Err
			},
			reasons: map[string]string{
				"cut_before_first_byte": "index-unreadable: " + object,
				"repeated_mid_body_cut": partialIndexLine(objectTestBucket, objectTestIndexName()),
			},
		},
		{
			name:    "sources",
			object:  func(*reopenBoundStore) string { return SourcesObjectName },
			enlarge: func(s *reopenBoundStore, payload []byte) { s.fake.put(SourcesObjectName, payload) },
			read: func(ctx context.Context, s *reopenBoundStore) (string, error) {
				_, _, err := s.store.ReadSources(ctx, objectTestBucket)
				return "", err
			},
		},
		{
			name:   "pod_receipt",
			object: func(s *reopenBoundStore) string { return reopenBoundPodReceipt(s.t) },
			enlarge: func(s *reopenBoundStore, payload []byte) {
				s.podVersion = s.fake.put(reopenBoundPodReceipt(s.t), payload)
			},
			read: func(ctx context.Context, s *reopenBoundStore) (string, error) {
				_, err := s.store.ReadRunResultVersion(ctx, objectTestBucket, objectTestRepo, objectTestRepositoryID, objectTestEngineHash, reopenBoundJob, objectTestPodUID, s.podVersion)
				return "", err
			},
		},
		{
			name:    "list_receipt",
			object:  func(*reopenBoundStore) string { return listReceiptKey },
			enlarge: func(s *reopenBoundStore, payload []byte) { s.listVersion = s.fake.put(listReceiptKey, payload) },
			read: func(ctx context.Context, s *reopenBoundStore) (string, error) {
				_, err := s.store.ReadListRunResult(ctx, objectTestBucket, listReceiptRun, listReceiptJob, objectTestPodUID, s.listVersion)
				return "", err
			},
		},
		{
			name:   "manifest",
			object: func(s *reopenBoundStore) string { return s.fixture.entry.Manifest.Object },
			enlarge: func(s *reopenBoundStore, payload []byte) {
				s.fixture.entry.Manifest = s.fixture.putObject(s.fake, "manifest.json", payload)
			},
			read: func(ctx context.Context, s *reopenBoundStore) (string, error) {
				_, err := s.store.ReadManifest(ctx, objectTestBucket, objectTestRepo, objectTestRepositoryID, objectTestEngineHash, s.fixture.entry)
				return "", err
			},
		},
		{
			name:   "database",
			object: func(s *reopenBoundStore) string { return s.fixture.entry.Database.Object },
			enlarge: func(s *reopenBoundStore, payload []byte) {
				encoder, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
				if err != nil {
					s.t.Fatal(err)
				}
				compressed := encoder.EncodeAll(payload, nil)
				if err := encoder.Close(); err != nil {
					s.t.Fatal(err)
				}
				s.fixture.entry.Database = s.fixture.putObject(s.fake, "codegraph.db.zst", compressed)
				s.fixture.entry.Raw = objectTestDigest(payload)
			},
			read: func(ctx context.Context, s *reopenBoundStore) (string, error) {
				stage := filepath.Join(s.t.TempDir(), objectTestGeneration)
				if err := os.MkdirAll(stage, 0700); err != nil {
					return "", err
				}
				_, err := s.store.Download(ctx, objectTestBucket, objectTestRepo, objectTestRepositoryID, objectTestEngineHash, s.fixture.entry, stage)
				return "", err
			},
		},
	}
}

type reopenBoundRetried struct {
	name  string
	serve func(s *reopenBoundStore, mode string)
	read  func(ctx context.Context, s *reopenBoundStore) error
}

func reopenBoundRetriedReads() []reopenBoundRetried {
	return []reopenBoundRetried{
		{
			name:  "metadata",
			serve: func(s *reopenBoundStore, mode string) { s.serveMetadata(s.fixture.entry.Manifest.Object, mode) },
			read: func(ctx context.Context, s *reopenBoundStore) error {
				return s.store.CheckEntry(ctx, objectTestBucket, objectTestRepo, objectTestRepositoryID, objectTestEngineHash, s.fixture.entry)
			},
		},
		{
			name:  "listing",
			serve: (*reopenBoundStore).serveListing,
			read: func(ctx context.Context, s *reopenBoundStore) error {
				consumer := Consumer{Objects: s.store, Buckets: BucketPair{fixtureTestRegion: objectTestBucket}}
				err := consumer.WithdrawFixture(ctx, "", "", objectTestOtherGeneration)
				switch {
				case err == nil:
					return errors.New("withdrawal found a fixture in an empty listing")
				case strings.Contains(err.Error(), "no index found for generation"):
					return nil
				}
				return err
			},
		},
	}
}

type reopenBoundRun struct {
	requests int32
	reason   string
	err      error
	elapsed  time.Duration
}

func reopenBoundAt(t *testing.T, deadlines [2]time.Duration, start func(t *testing.T) (*reopenBoundStore, func(context.Context) (string, error))) [2]reopenBoundRun {
	t.Helper()
	var runs [2]reopenBoundRun
	var group sync.WaitGroup
	for i, deadline := range deadlines {
		s, read := start(t)
		group.Go(func() {
			ctx, cancel := context.WithTimeout(t.Context(), deadline)
			defer cancel()
			began := time.Now()
			reason, err := read(ctx)
			runs[i] = reopenBoundRun{requests: s.requests.Load(), reason: reason, err: err, elapsed: time.Since(began)}
		})
	}
	group.Wait()
	return runs
}

func checkReopenBound(t *testing.T, what string, deadlines [2]time.Duration, runs [2]reopenBoundRun) {
	t.Helper()
	t.Logf("%s: %d requests before a %s deadline (ended after %s), %d before a %s deadline (ended after %s): %v",
		what, runs[0].requests, deadlines[0], runs[0].elapsed.Round(time.Millisecond), runs[1].requests, deadlines[1], runs[1].elapsed.Round(time.Millisecond), runs[1].err)
	failedAlone := func(run reopenBoundRun) bool {
		return run.err != nil && !errors.Is(run.err, context.DeadlineExceeded)
	}
	if runs[0].requests != runs[1].requests || runs[1].requests > reopenBoundCeiling || !failedAlone(runs[0]) || !failedAlone(runs[1]) {
		t.Errorf("%s sent %d requests before a %s deadline (ended after %s: %v) and %d before a %s deadline (ended after %s: %v); want the same small count, at most %d, and a failure before each deadline",
			what, runs[0].requests, deadlines[0], runs[0].elapsed.Round(time.Millisecond), runs[0].err,
			runs[1].requests, deadlines[1], runs[1].elapsed.Round(time.Millisecond), runs[1].err, reopenBoundCeiling)
	}
}

// TestReopenBoundMediaReads fails if an object read of the index, the source list,
// a pod receipt, a list receipt, a manifest or a database keeps sending requests
// until its deadline when each response ends before its first body byte, or after
// one more body byte: the request count must be the same small number at a 1 s and
// a 3 s deadline, and the read must fail on its own before either deadline. An index
// read keeps its reason: index-unreadable without body bytes, index-partial after
// some.
func TestReopenBoundMediaReads(t *testing.T) {
	deadlines := [2]time.Duration{time.Second, 3 * time.Second}
	payload := reopenBoundPayload(t)
	for _, kind := range reopenBoundReads() {
		for _, fault := range reopenBoundFaults {
			t.Run(kind.name+"/"+fault, func(t *testing.T) {
				runs := reopenBoundAt(t, deadlines, func(t *testing.T) (*reopenBoundStore, func(context.Context) (string, error)) {
					s := newReopenBoundStore(t)
					kind.enlarge(s, payload)
					s.serveMedia(kind.object(s), fault)
					return s, func(ctx context.Context) (string, error) { return kind.read(ctx, s) }
				})
				checkReopenBound(t, kind.name+" read", deadlines, runs)
				for i, run := range runs {
					if want := kind.reasons[fault]; run.reason != want {
						t.Errorf("%s read at a %s deadline gave the reason %q, want %q", kind.name, deadlines[i], run.reason, want)
					}
				}
			})
		}
	}
}

// TestReopenBoundMediaReadControl fails if an object read of any kind does not
// succeed in one request when the response is whole, or in two requests when the
// first response breaks off in the middle of the body and the resumed range read
// returns the rest.
func TestReopenBoundMediaReadControl(t *testing.T) {
	for _, kind := range reopenBoundReads() {
		for _, control := range reopenBoundControls {
			t.Run(kind.name+"/"+control.mode, func(t *testing.T) {
				s := newReopenBoundStore(t)
				s.serveMedia(kind.object(s), control.mode)
				reason, err := kind.read(t.Context(), s)
				if requests := s.requests.Load(); err != nil || reason != "" || requests != control.requests {
					t.Errorf("%s read with a %s response gave the reason %q and %v after %d requests, want success after %d",
						kind.name, control.mode, reason, err, requests, control.requests)
				}
			})
		}
	}
}

// TestReopenBoundRetriedReads fails if a metadata read (CheckEntry) or the fixture
// index listing (WithdrawFixture) keeps retrying until its deadline when each
// response ends before its first body byte: the request count must be the same small
// number at a 10 s and a 20 s deadline, and the read must fail on its own before
// either deadline.
func TestReopenBoundRetriedReads(t *testing.T) {
	deadlines := [2]time.Duration{10 * time.Second, 20 * time.Second}
	for _, kind := range reopenBoundRetriedReads() {
		t.Run(kind.name+"/cut_before_first_byte", func(t *testing.T) {
			runs := reopenBoundAt(t, deadlines, func(t *testing.T) (*reopenBoundStore, func(context.Context) (string, error)) {
				s := newReopenBoundStore(t)
				kind.serve(s, "cut_before_first_byte")
				return s, func(ctx context.Context) (string, error) { return "", kind.read(ctx, s) }
			})
			checkReopenBound(t, kind.name+" read", deadlines, runs)
		})
	}
}

// TestReopenBoundRetriedReadControl fails if a metadata read or the fixture index
// listing does not succeed in one request when the response is whole, or in two
// requests when the first response breaks off in the middle of the body.
func TestReopenBoundRetriedReadControl(t *testing.T) {
	for _, kind := range reopenBoundRetriedReads() {
		for _, control := range reopenBoundControls {
			t.Run(kind.name+"/"+control.mode, func(t *testing.T) {
				s := newReopenBoundStore(t)
				kind.serve(s, control.mode)
				err := kind.read(t.Context(), s)
				if requests := s.requests.Load(); err != nil || requests != control.requests {
					t.Errorf("%s read with a %s response = %v after %d requests, want success after %d", kind.name, control.mode, err, requests, control.requests)
				}
			})
		}
	}
}

// TestReopenBoundOutageControl fails if error responses spend the request budget of
// an object read of any kind: the read must still succeed in four requests when two
// 503 responses come before a response that breaks off in the middle of the body. A
// metadata read, which has a bounded number of attempts, must still succeed in three
// requests when two 503 responses come before a whole one.
func TestReopenBoundOutageControl(t *testing.T) {
	check := func(t *testing.T, what, mode string, s *reopenBoundStore, reason string, err error, want int32) {
		t.Helper()
		if requests := s.requests.Load(); err != nil || reason != "" || requests != want {
			t.Errorf("%s read with %s gave the reason %q and %v after %d requests, want success after %d", what, mode, reason, err, requests, want)
		}
	}
	for _, kind := range reopenBoundReads() {
		t.Run(kind.name+"/"+reopenBoundOutage, func(t *testing.T) {
			s := newReopenBoundStore(t)
			s.serveMedia(kind.object(s), reopenBoundOutage)
			reason, err := kind.read(t.Context(), s)
			check(t, kind.name, reopenBoundOutage, s, reason, err, 4)
		})
	}
	for _, kind := range reopenBoundRetriedReads() {
		if kind.name != "metadata" {
			continue
		}
		t.Run(kind.name+"/"+reopenBoundRecovery, func(t *testing.T) {
			s := newReopenBoundStore(t)
			kind.serve(s, reopenBoundRecovery)
			check(t, kind.name, reopenBoundRecovery, s, "", kind.read(t.Context(), s), 3)
		})
	}
}

func reopenBoundRefusedStore(t *testing.T) Store {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(t.Context(), option.WithEndpoint("http://"+address+"/storage/v1/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return Store{Client: client}
}

// TestReopenBoundOutageEndsWithoutDeadline fails if a metadata read (CheckEntry)
// under a context with no deadline keeps retrying an outage: when every response is
// a 503, or every connection is refused, the read must fail on its own within 20 s,
// after at most a few requests. The context is cancelled only after the 20 s wait.
func TestReopenBoundOutageEndsWithoutDeadline(t *testing.T) {
	const wait = 20 * time.Second
	for _, outage := range []string{reopenBoundUnavailable, "connection_refused"} {
		t.Run("metadata/"+outage, func(t *testing.T) {
			s := newReopenBoundStore(t)
			s.serveMetadata(s.fixture.entry.Manifest.Object, reopenBoundUnavailable)
			if outage == "connection_refused" {
				s.store = reopenBoundRefusedStore(t)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			began := time.Now()
			go func() {
				done <- s.store.CheckEntry(ctx, objectTestBucket, objectTestRepo, objectTestRepositoryID, objectTestEngineHash, s.fixture.entry)
			}()
			half := time.NewTimer(wait / 2)
			defer half.Stop()
			midway := int32(-1)
			var err error
			ended := true
		waiting:
			for {
				select {
				case err = <-done:
					break waiting
				case <-half.C:
					if midway < 0 {
						midway = s.requests.Load()
						half.Reset(wait / 2)
						continue
					}
					ended = false
					cancel()
					err = <-done
					break waiting
				}
			}
			requests := s.requests.Load()
			t.Logf("metadata read with %s and no deadline: ended on its own=%t after %s; %d requests at %s (-1 = ended before), %d in all: %v",
				outage, ended, time.Since(began).Round(time.Millisecond), midway, wait/2, requests, err)
			if !ended || err == nil || requests > reopenBoundCeiling {
				t.Errorf("metadata read with %s and no deadline ended on its own=%t after %d requests (%v); want a failure on its own within %s after at most %d requests",
					outage, ended, requests, err, wait, reopenBoundCeiling)
			}
		})
	}
}
