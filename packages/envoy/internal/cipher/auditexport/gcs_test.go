package auditexport_test

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/auditexport"
	"github.com/sjawhar/envoy/internal/gcstest"
	"github.com/sjawhar/envoy/internal/testwait"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
)

const testBucket = "example-audit-bucket"

// Real HTTP connections cannot run on synctest's clock, so only these clients use a shorter bound.
const shortGCSRequestTimeout = time.Second

func archiveBucket(t *testing.T) (*auditexport.GCS, *gcstest.GCS) {
	t.Helper()
	bucket := gcstest.ServeGCS(t, testBucket)
	bucket.Grant("storage.objects.create", "storage.objects.get")
	client, err := auditexport.NewGCS(t.Context(), testBucket, bucket.ClientOptions()...)
	if err != nil {
		t.Fatal(err)
	}
	return client, bucket
}

func readObject(t *testing.T, client *auditexport.GCS, key string) (auditexport.ObjectInfo, []byte) {
	t.Helper()
	object, err := client.Open(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	defer object.Body.Close()
	body, err := io.ReadAll(object.Body)
	if err != nil {
		t.Fatal(err)
	}
	return object.ObjectInfo, body
}

func TestGCSCreatesAndStreamsExactBytesAndMetadata(t *testing.T) {
	t.Parallel()
	client, bucket := archiveBucket(t)
	key := "audit/v1/generation/x-00000000000000000123-0000000000000000042.ndjson"
	body := bytes.Repeat([]byte("{\"id\":42,\"text\":\"archive\"}\n"), 20_000)
	metadata := map[string]string{"generation": "generation", "projection": "1", "digest": "sample-digest"}
	created, err := client.Create(t.Context(), key, "application/x-ndjson", metadata, body)
	if err != nil {
		t.Fatal(err)
	}
	var crc [4]byte
	binary.BigEndian.PutUint32(crc[:], crc32.Checksum(body, crc32.MakeTable(crc32.Castagnoli)))
	sum := md5.Sum(body)
	wantCRC := base64.StdEncoding.EncodeToString(crc[:])
	wantMD5 := base64.StdEncoding.EncodeToString(sum[:])
	if created.Key != key || created.ContentType != "application/x-ndjson" || created.Size != int64(len(body)) || created.Generation <= 0 ||
		created.CRC32C != wantCRC || created.MD5 != wantMD5 || !maps.Equal(created.Metadata, metadata) {
		t.Fatalf("creation metadata = %+v", created)
	}
	stored, held := bucket.Inspect(key)
	if !held || !bytes.Equal(stored.Body, body) || !maps.Equal(stored.Metadata, metadata) || stored.CRC32C != wantCRC || stored.MD5 != wantMD5 {
		t.Fatalf("stored object does not match the upload: held=%v, size=%d, metadata=%v, CRC32C=%q, MD5=%q", held, len(stored.Body), stored.Metadata, stored.CRC32C, stored.MD5)
	}
	created.Metadata["projection"] = "changed by caller"
	metadata["projection"] = "also changed by caller"
	opened, got := readObject(t, client, key)
	if !bytes.Equal(got, body) || opened.Metadata["projection"] != "1" || opened.Size != int64(len(body)) || opened.Generation != created.Generation ||
		opened.CRC32C != wantCRC || opened.MD5 != wantMD5 {
		t.Fatalf("roundtrip = %+v, %d bytes; want identical bytes and original metadata", opened, len(got))
	}
	if requests := bucket.Requests(); len(requests) != 3 || !strings.HasPrefix(requests[0], "POST /upload/") {
		t.Fatalf("roundtrip requests = %q; want one create, metadata read, media read", requests)
	}
}

func TestGCSCollisionNeverConfirmsOrOverwritesAnExistingPositionalKey(t *testing.T) {
	t.Parallel()
	for _, same := range []bool{false, true} {
		t.Run(map[bool]string{false: "different bytes", true: "identical bytes"}[same], func(t *testing.T) {
			client, bucket := archiveBucket(t)
			key := "audit/v1/generation/parts/row/00000001"
			candidate := []byte("candidate")
			existing := []byte("other writer's bytes")
			if same {
				existing = candidate
			}
			bucket.SeedObject(key, gcstest.Seed{ContentType: "application/octet-stream", Body: existing, Metadata: map[string]string{"writer": "winner"}})
			created, err := client.Create(t.Context(), key, "application/octet-stream", map[string]string{"writer": "loser"}, candidate)
			var apiErr *googleapi.Error
			if !errors.Is(err, auditexport.ErrCollision) || !errors.As(err, &apiErr) || apiErr.Code != http.StatusPreconditionFailed || created.Generation != 0 {
				t.Fatalf("existing key: info=%+v, error=%v; want unconfirmed collision with code 412", created, err)
			}
			got, stored := readObject(t, client, key)
			if !bytes.Equal(stored, existing) || got.Metadata["writer"] != "winner" {
				t.Fatalf("collision replaced the winner: metadata=%v, body=%q", got.Metadata, stored)
			}
		})
	}
}

func TestGCSLostCreateResponseRequiresReadingTheStoredObject(t *testing.T) {
	t.Parallel()
	client, bucket := archiveBucket(t)
	bucket.LoseNextUploadResponse()
	body := []byte("created before the response was lost")
	created, err := client.Create(t.Context(), "lost-response", "text/plain", map[string]string{"attempt": "first"}, body)
	if err == nil || errors.Is(err, auditexport.ErrCollision) || created.Generation != 0 {
		t.Fatalf("lost response: info=%+v, error=%v; want uncertain, not confirmed or collision", created, err)
	}
	opened, got := readObject(t, client, "lost-response")
	if !bytes.Equal(got, body) || opened.Metadata["attempt"] != "first" || opened.MD5 == "" || opened.CRC32C == "" {
		t.Fatalf("reconciliation read: %+v, body=%q", opened, got)
	}
	if _, err := client.Create(t.Context(), "lost-response", "text/plain", nil, []byte("retry")); !errors.Is(err, auditexport.ErrCollision) {
		t.Fatalf("retry = %v; want collision requiring reconciliation", err)
	}
}

func TestGCSFailedCreateLeavesNoObject(t *testing.T) {
	t.Parallel()
	client, bucket := archiveBucket(t)
	bucket.FailNextUpload()
	_, err := client.Create(t.Context(), "failed-create", "text/plain", nil, []byte("not stored"))
	var apiErr *googleapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != http.StatusServiceUnavailable || errors.Is(err, auditexport.ErrCollision) {
		t.Fatalf("failed create = %v; want code 503, not collision", err)
	}
	if _, _, held := bucket.Object("failed-create"); held {
		t.Fatal("failed create stored an object")
	}
	if _, err := client.Open(t.Context(), "failed-create"); !errors.As(err, &apiErr) || apiErr.Code != http.StatusNotFound {
		t.Fatalf("open after failed create = %v; want code 404", err)
	}
	if _, err := client.Create(t.Context(), "failed-create", "text/plain", nil, []byte("stored on retry")); err != nil {
		t.Fatal(err)
	}
}

func TestGCSHeldUploadAllowsOtherRequestsAndHonorsCancellation(t *testing.T) {
	t.Parallel()
	client, bucket := archiveBucket(t)
	bucket.SetObject("readable", "text/plain", []byte("still readable"))
	hold := bucket.HoldNextUpload()
	t.Cleanup(hold.Release)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := client.Create(ctx, "held", "text/plain", nil, []byte("held upload"))
		result <- err
	}()
	testwait.Receive(t, "held upload entering barrier", hold.Entered())
	// These complete before release: neither the barrier nor network writes may hold
	// the stand's global state lock.
	if _, got := readObject(t, client, "readable"); string(got) != "still readable" {
		t.Fatalf("unrelated read = %q", got)
	}
	if requests := bucket.Requests(); len(requests) < 3 {
		t.Fatalf("request inspection while held = %q", requests)
	}
	if _, err := client.Create(t.Context(), "unrelated-upload", "text/plain", nil, []byte("not held")); err != nil {
		t.Fatalf("unrelated upload while held: %v", err)
	}
	cancel()
	if err := testwait.Receive(t, "the cancelled upload's return", result); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled upload = %v", err)
	}
	testwait.Receive(t, "server observing request cancellation", hold.Done())
	if !hold.Abandoned() {
		t.Fatal("held upload was not abandoned on cancellation")
	}
	if _, _, held := bucket.Object("held"); held {
		t.Fatal("cancelled held upload created an object")
	}
	hold.Release()
	if _, err := client.Create(t.Context(), "held", "text/plain", nil, []byte("retry after cancellation")); err != nil {
		t.Fatal(err)
	}
}

func TestGCSHeldUploadEndsAtItsRequestDeadline(t *testing.T) {
	t.Parallel()
	client, bucket := archiveBucket(t)
	auditexport.SetGCSRequestTimeoutForTest(client, shortGCSRequestTimeout)
	hold := bucket.HoldNextUpload()
	t.Cleanup(hold.Release)
	result := make(chan error, 1)
	started := time.Now()
	go func() {
		_, err := client.Create(t.Context(), "held", "text/plain", nil, []byte("held upload"))
		result <- err
	}()
	testwait.Receive(t, "the upload entering the barrier", hold.Entered())
	err := testwait.Receive(t, "the upload's request deadline", result)
	if !errors.Is(err, context.DeadlineExceeded) || t.Context().Err() != nil {
		t.Fatalf("held upload = %v, caller = %v; want its own request deadline", err, t.Context().Err())
	}
	requireGCSDeadlineElapsed(t, started)
	testwait.Receive(t, "the server abandoning the timed-out upload", hold.Done())
	if !hold.Abandoned() {
		t.Fatal("the timed-out upload was not abandoned")
	}
	if _, _, held := bucket.Object("held"); held {
		t.Fatal("the timed-out upload created an object")
	}
	hold.Release()
	if _, err := client.Create(t.Context(), "held", "text/plain", nil, []byte("retry")); err != nil {
		t.Fatalf("the caller could not retry after the request deadline: %v", err)
	}
}

func requireGCSDeadlineElapsed(t *testing.T, started time.Time) {
	t.Helper()
	if elapsed := time.Since(started); elapsed < shortGCSRequestTimeout || elapsed > 5*shortGCSRequestTimeout {
		t.Fatalf("storage request ended after %s; want about %s", elapsed, shortGCSRequestTimeout)
	}
}

func TestGCSReleasedBarrierCreatesTheHeldObject(t *testing.T) {
	t.Parallel()
	client, bucket := archiveBucket(t)
	hold := bucket.HoldNextUpload()
	t.Cleanup(hold.Release)
	result := make(chan error, 1)
	go func() {
		_, err := client.Create(t.Context(), "released", "text/plain", nil, []byte("released upload"))
		result <- err
	}()
	testwait.Receive(t, "held upload entering barrier", hold.Entered())
	if _, _, held := bucket.Object("released"); held {
		t.Fatal("upload created the object before barrier release")
	}
	hold.Release()
	hold.Release()
	if err := testwait.Receive(t, "the released upload's return", result); err != nil {
		t.Fatal(err)
	}
	if hold.Abandoned() {
		t.Fatal("released upload was abandoned")
	}
	if _, got := readObject(t, client, "released"); string(got) != "released upload" {
		t.Fatalf("released upload = %q", got)
	}
}

func TestGCSCreateRejectsOversizedBodyWithoutARequest(t *testing.T) {
	t.Parallel()
	client, bucket := archiveBucket(t)
	if _, err := client.Create(t.Context(), "oversized", "application/octet-stream", nil, make([]byte, auditexport.MaxObjectSize+1)); !errors.Is(err, auditexport.ErrTooLarge) {
		t.Fatalf("oversized create = %v", err)
	}
	if requests := bucket.Requests(); len(requests) != 0 {
		t.Fatalf("oversized body reached storage: %q", requests)
	}
}

func TestGCSCreateAcceptsTheExactSizeBound(t *testing.T) {
	t.Parallel()
	client, _ := archiveBucket(t)
	body := bytes.Repeat([]byte{0x7f}, auditexport.MaxObjectSize)
	if _, err := client.Create(t.Context(), "at-limit", "application/octet-stream", nil, body); err != nil {
		t.Fatal(err)
	}
	if _, got := readObject(t, client, "at-limit"); !bytes.Equal(got, body) {
		t.Fatalf("at-limit roundtrip returned %d different bytes", len(got))
	}
}

// observingTransport wraps the real SDK transport. It does not supply responses:
// reads and closure are observed on the actual HTTP body from the shared stand.
type observingTransport struct {
	base        http.RoundTripper
	reads       atomic.Int64
	closed      atomic.Bool
	pinned      atomic.Bool
	metadataCtx context.Context
	mediaCtx    context.Context
}

func (t *observingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL.Query().Get("alt") == "media" {
		t.mediaCtx = request.Context()
	} else {
		t.metadataCtx = request.Context()
	}
	response, err := t.base.RoundTrip(request)
	if err == nil && request.URL.Query().Get("alt") == "media" {
		t.pinned.Store(request.URL.Query().Get("generation") != "")
		response.Body = &observingBody{ReadCloser: response.Body, transport: t}
	}
	return response, err
}

type observingBody struct {
	io.ReadCloser
	transport *observingTransport
}

func (b *observingBody) Read(p []byte) (int, error) {
	b.transport.reads.Add(1)
	return b.ReadCloser.Read(p)
}

func (b *observingBody) Close() error {
	b.transport.closed.Store(true)
	return b.ReadCloser.Close()
}

// stalledMediaWriter sends one byte of the stand's real response and holds the rest until
// the request ends. Flushing lets Open return before the object's body stalls.
type stalledMediaWriter struct {
	http.ResponseWriter
	ctx     context.Context
	entered chan struct{}
}

func (w stalledMediaWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p[:1])
	if err != nil {
		return n, err
	}
	w.ResponseWriter.(http.Flusher).Flush()
	close(w.entered)
	<-w.ctx.Done()
	return n, w.ctx.Err()
}

func TestGCSOpenDoesNotReadTheBodyAndCallerOwnsClosure(t *testing.T) {
	t.Parallel()
	bucket := gcstest.ServeGCS(t, testBucket)
	// Malformed archive bytes remain available to higher-level reconciliation;
	// the storage adapter does not accept them as a valid archive on metadata alone.
	bucket.SeedObject("malformed", gcstest.Seed{ContentType: "application/x-ndjson", Body: []byte("not an archive"), Metadata: map[string]string{"projection": "unknown"}})
	base := &http.Transport{}
	t.Cleanup(base.CloseIdleConnections)
	transport := &observingTransport{base: base}
	opts := append(bucket.ClientOptions(), option.WithHTTPClient(&http.Client{Transport: transport}))
	client, err := auditexport.NewGCS(t.Context(), testBucket, opts...)
	if err != nil {
		t.Fatal(err)
	}
	object, err := client.Open(t.Context(), "malformed")
	if err != nil {
		t.Fatal(err)
	}
	defer object.Body.Close()
	if transport.reads.Load() != 0 || transport.closed.Load() || !transport.pinned.Load() {
		t.Fatal("Open consumed or closed media, or did not pin it to the described generation")
	}
	if !errors.Is(transport.metadataCtx.Err(), context.Canceled) || transport.mediaCtx.Err() != nil {
		t.Fatalf("after Open: metadata context = %v, media context = %v; want only metadata released", transport.metadataCtx.Err(), transport.mediaCtx.Err())
	}
	metadataDeadline, metadataBounded := transport.metadataCtx.Deadline()
	mediaDeadline, mediaBounded := transport.mediaCtx.Deadline()
	if !metadataBounded || !mediaBounded || !mediaDeadline.After(metadataDeadline) || time.Until(mediaDeadline) > 60*time.Second {
		t.Fatalf("metadata deadline = %v (%t), media deadline = %v (%t); want independent 60-second deadlines", metadataDeadline, metadataBounded, mediaDeadline, mediaBounded)
	}
	got, err := io.ReadAll(object.Body)
	if err != nil || string(got) != "not an archive" || object.Metadata["projection"] != "unknown" {
		t.Fatalf("streamed malformed object = %q, metadata=%v, error=%v", got, object.Metadata, err)
	}
	if err := object.Body.Close(); err != nil || !transport.closed.Load() {
		t.Fatalf("caller closing stream: %v, closed=%v", err, transport.closed.Load())
	}
	if !errors.Is(transport.mediaCtx.Err(), context.Canceled) {
		t.Fatalf("closing the body left its request context at %v", transport.mediaCtx.Err())
	}
}

func TestGCSReadPastTheBodyDeadlineNeverReturnsEOF(t *testing.T) {
	t.Parallel()
	bucket := gcstest.ServeGCS(t, testBucket)
	bucket.SetObject("complete", "text/plain", []byte("complete"))
	base := &http.Transport{}
	t.Cleanup(base.CloseIdleConnections)
	transport := &observingTransport{base: base}
	opts := append(bucket.ClientOptions(), option.WithHTTPClient(&http.Client{Transport: transport}))
	client, err := auditexport.NewGCS(t.Context(), testBucket, opts...)
	if err != nil {
		t.Fatal(err)
	}
	auditexport.SetGCSRequestTimeoutForTest(client, shortGCSRequestTimeout)
	object, err := client.Open(t.Context(), "complete")
	if err != nil {
		t.Fatal(err)
	}
	defer object.Body.Close()
	if body, err := io.ReadAll(object.Body); err != nil || string(body) != "complete" {
		t.Fatalf("reading before the deadline = %q, %v", body, err)
	}
	testwait.Receive(t, "the fully read body's deadline", transport.mediaCtx.Done())
	var extra [1]byte
	if _, err := object.Body.Read(extra[:]); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.EOF) {
		t.Fatalf("reading a complete body past its deadline = %v; want the deadline, never EOF", err)
	}
}

func TestGCSOpenBodyStallEndsAtItsRequestDeadline(t *testing.T) {
	t.Parallel()
	bucket := gcstest.ServeGCS(t, testBucket)
	bucket.SetObject("stalled", "text/plain", []byte("the rest never arrives"))
	entered := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("alt") == "media" {
			bucket.ServeHTTP(stalledMediaWriter{ResponseWriter: w, ctx: r.Context(), entered: entered}, r)
			return
		}
		bucket.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	client, err := auditexport.NewGCS(ctx, testBucket, option.WithEndpoint(server.URL+"/storage/v1/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	auditexport.SetGCSRequestTimeoutForTest(client, shortGCSRequestTimeout)
	started := time.Now()
	object, err := client.Open(ctx, "stalled")
	if err != nil {
		t.Fatal(err)
	}
	defer object.Body.Close()
	testwait.Receive(t, "the media response stalling after its first byte", entered)
	var first [1]byte
	if _, err := io.ReadFull(object.Body, first[:]); err != nil || first[0] != 't' {
		t.Fatalf("the response's first byte = %q, %v", first, err)
	}
	result := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, object.Body)
		result <- err
	}()
	err = testwait.Receive(t, "the stalled body's request deadline", result)
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.EOF) || ctx.Err() != nil {
		t.Fatalf("stalled body read = %v, caller = %v; want its own non-EOF deadline error", err, ctx.Err())
	}
	requireGCSDeadlineElapsed(t, started)
	if _, err := object.Body.Read(first[:]); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a read past the body's deadline = %v; want the deadline, never EOF", err)
	}
}

func TestGCSOpenRequestStallsEndAtTheirDeadlines(t *testing.T) {
	t.Parallel()
	for _, media := range []bool{false, true} {
		t.Run(map[bool]string{false: "metadata", true: "media headers"}[media], func(t *testing.T) {
			t.Parallel()
			bucket := gcstest.ServeGCS(t, testBucket)
			bucket.SetObject("stalled", "text/plain", []byte("object"))
			entered := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if (r.URL.Query().Get("alt") == "media") == media {
					close(entered)
					<-r.Context().Done()
					return
				}
				bucket.ServeHTTP(w, r)
			}))
			t.Cleanup(server.Close)
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			client, err := auditexport.NewGCS(ctx, testBucket, option.WithEndpoint(server.URL+"/storage/v1/"), option.WithoutAuthentication())
			if err != nil {
				t.Fatal(err)
			}
			auditexport.SetGCSRequestTimeoutForTest(client, shortGCSRequestTimeout)
			result := make(chan error, 1)
			started := time.Now()
			go func() {
				object, err := client.Open(ctx, "stalled")
				if object != nil {
					object.Body.Close()
				}
				result <- err
			}()
			testwait.Receive(t, "the read request stalling", entered)
			err = testwait.Receive(t, "the stalled read request's deadline", result)
			if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
				t.Fatalf("stalled Open = %v, caller = %v; want its own request deadline", err, ctx.Err())
			}
			requireGCSDeadlineElapsed(t, started)
		})
	}
}

func TestGCSOpenRetainsHTTPErrorCodes(t *testing.T) {
	t.Parallel()
	client, bucket := archiveBucket(t)
	for _, status := range []int{http.StatusNotFound, http.StatusForbidden} {
		if status == http.StatusForbidden {
			bucket.Grant()
		}
		_, err := client.Open(t.Context(), "absent")
		var apiErr *googleapi.Error
		if !errors.As(err, &apiErr) || apiErr.Code != status {
			t.Fatalf("open under %d = %v", status, err)
		}
	}
}
