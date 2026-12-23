package files_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"google.golang.org/api/option"
)

// gcsStore serves a fake bucket and opens the store over it with files.NewGCS, the constructor a
// deployment runs, pointed at the fake.
func gcsStore(t *testing.T, bucket string) (*files.GCS, *filestest.GCS) {
	t.Helper()
	fake := filestest.ServeGCS(t, testBucket)
	store, err := files.NewGCS(context.Background(), bucket, fake.ClientOptions()...)
	if err != nil {
		t.Fatalf("NewGCS: %v", err)
	}
	return store, fake
}

func writes(requests []string) []string {
	var posts []string
	for _, request := range requests {
		if strings.HasPrefix(request, "POST ") {
			posts = append(posts, request)
		}
	}
	return posts
}

func TestGCSUploadsABodyOverSixteenMiBInOneMultipartRequest(t *testing.T) {
	t.Parallel()
	store, fake := gcsStore(t, testBucket)
	body := bytes.Repeat([]byte("x"), 17<<20)
	sha := files.SHA256(body)
	if err := store.Put(t.Context(), sha, "text/plain", body); err != nil {
		t.Fatalf("Put: %v", err)
	}
	// The fake only accepts a POST with uploadType=multipart.
	if posts := writes(fake.Requests()); len(posts) != 1 {
		t.Fatalf("Put sent %d POSTs, want one: %q", len(posts), posts)
	}
	if _, stored, held := fake.Object(files.Key(sha)); !held || !bytes.Equal(stored, body) {
		t.Fatalf("the bucket holds %d bytes, want %d identical bytes", len(stored), len(body))
	}
}

const gcsTestToken = "dispatch-test-token"

// gcsTestKeyPEM is the one service-account key the credential tests share: an RSA key takes
// longer to make than the tests that use it, and no test reads which key it holds.
var gcsTestKeyPEM = sync.OnceValues(func() ([]byte, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), nil
})

// gcsTestCredentials gives ADC a local service account and records its token assertions.
func gcsTestCredentials(t *testing.T) func() []string {
	t.Helper()
	var mu sync.Mutex
	var assertions []string
	tokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertion := r.FormValue("assertion")
		mu.Lock()
		assertions = append(assertions, assertion)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": gcsTestToken, "token_type": "Bearer", "expires_in": 3600})
	}))
	t.Cleanup(tokenServer.Close)

	keyPEM, err := gcsTestKeyPEM()
	if err != nil {
		t.Fatal(err)
	}
	credential, err := json.Marshal(map[string]string{
		"type":         "service_account",
		"client_email": "dispatch-test@example.invalid",
		"private_key":  string(keyPEM),
		"token_uri":    tokenServer.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "adc.json")
	if err := os.WriteFile(path, credential, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", path)
	t.Setenv("CLOUDSDK_CONFIG", t.TempDir())
	t.Setenv("GOOGLE_API_USE_CLIENT_CERTIFICATE", "false")
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(assertions)
	}
}

func gcsAssertionScope(t *testing.T, assertion string) string {
	t.Helper()
	parts := strings.Split(assertion, ".")
	if len(parts) != 3 {
		t.Fatal("token request did not carry a JWT assertion")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims struct {
		Scope string `json:"scope"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatal(err)
	}
	return claims.Scope
}

func TestGCSKeepsItsCredentialRule(t *testing.T) {
	// Not parallel: t.Setenv changes the whole process's credential and emulator settings.
	var emulatorRequests atomic.Int32
	emulator := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		emulatorRequests.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(emulator.Close)
	for _, row := range []struct{ name, emulatorHost string }{
		{"no emulator", ""},
		{"emulator set", emulator.URL},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Setenv("STORAGE_EMULATOR_HOST", row.emulatorHost)
			assertions := gcsTestCredentials(t)
			fake := filestest.ServeGCS(t, testBucket)
			endpoint := option.WithEndpoint(fake.Endpoint())

			store, err := files.NewGCS(t.Context(), testBucket, endpoint)
			if err != nil {
				t.Fatalf("NewGCS: %v", err)
			}
			if exchanges, requests := len(assertions()), len(fake.Requests()); exchanges != 0 || requests != 0 {
				t.Fatalf("NewGCS made %d token exchanges and %d bucket requests, want neither", exchanges, requests)
			}
			if got := emulatorRequests.Load(); got != 0 {
				t.Fatalf("NewGCS reached the emulator %d times, want zero", got)
			}
			for call := 1; call <= 2; call++ {
				if err := store.Healthy(t.Context()); err != nil {
					t.Fatalf("Healthy call %d: %v", call, err)
				}
				if got := len(assertions()); got != 1 {
					t.Fatalf("after Healthy call %d: %d token exchanges, want one", call, got)
				}
				want := slices.Repeat([]string{"Bearer " + gcsTestToken}, call)
				if got := fake.Authorizations(); !slices.Equal(got, want) {
					t.Fatalf("after Healthy call %d: Authorization headers %q, want %q", call, got, want)
				}
			}
			const wantScope = "https://www.googleapis.com/auth/devstorage.read_write"
			if got := gcsAssertionScope(t, assertions()[0]); got != wantScope {
				t.Errorf("token request's scope = %q, want %q", got, wantScope)
			}

			path := filepath.Join(t.TempDir(), "not-a-credential")
			if err := os.WriteFile(path, []byte("not a credential"), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", path)
			if store, err := files.NewGCS(t.Context(), testBucket, endpoint); err == nil {
				t.Errorf("NewGCS with an invalid credential file answered %T, want an error", store)
			}
			if exchanges, requests := len(assertions()), len(fake.Requests()); exchanges != 1 || requests != 2 {
				t.Errorf("the invalid credential file changed the totals to %d token exchanges and %d bucket requests", exchanges, requests)
			}
			if got := emulatorRequests.Load(); got != 0 {
				t.Errorf("the emulator got %d requests, want zero", got)
			}
		})
	}
}

func TestNewGCSRefusesAMalformedEmulatorHost(t *testing.T) {
	// Not parallel: t.Setenv changes the whole process's credential and emulator settings.
	const malformedHost = "http://%"
	t.Setenv("STORAGE_EMULATOR_HOST", malformedHost)
	assertions := gcsTestCredentials(t)
	fake := filestest.ServeGCS(t, testBucket)

	store, err := files.NewGCS(t.Context(), testBucket, option.WithEndpoint(fake.Endpoint()))
	var parseErr *url.Error
	if store != nil || !errors.As(err, &parseErr) || parseErr.Op != "parse" || parseErr.URL != malformedHost {
		t.Errorf("NewGCS = (%v, %v), want a parse error for %q and no store", store, err, malformedHost)
	}
	if exchanges, requests := len(assertions()), len(fake.Requests()); exchanges != 0 || requests != 0 {
		t.Errorf("NewGCS made %d token exchanges and %d bucket requests, want neither", exchanges, requests)
	}
}

func TestGCSReadsCloudStoragesOwn404s(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, fixture, contentType string
		media, missingBucket       bool
	}{
		{"Get missing object", "object-media.txt", "text/html; charset=UTF-8", true, false},
		{"Get missing bucket", "bucket-media.txt", "text/html; charset=UTF-8", true, true},
		{"Healthy missing object", "object-metadata.json", "application/json; charset=UTF-8", false, false},
		{"Healthy missing bucket", "bucket-metadata.json", "application/json; charset=UTF-8", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			body, err := os.ReadFile(filepath.Join("filestest", "testdata", row.fixture))
			if err != nil {
				t.Fatal(err)
			}
			sha := strings.Repeat("ab", 32)
			key, alt := files.Key(strings.Repeat("0", 64)), "json"
			if row.media {
				key, alt = files.Key(sha), "media"
			}
			path := "/storage/v1/b/" + testBucket + "/o/" + key
			replay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != path || r.URL.Query().Get("alt") != alt {
					t.Errorf("request = %s %s, want GET %s with alt=%s", r.Method, r.URL, path, alt)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", row.contentType)
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write(body)
			}))
			t.Cleanup(replay.Close)
			store, err := files.NewGCS(t.Context(), testBucket, option.WithEndpoint(replay.URL+"/storage/v1/"), option.WithoutAuthentication())
			if err != nil {
				t.Fatal(err)
			}
			if row.media {
				object, getErr := store.Get(t.Context(), sha)
				if object != nil {
					_ = object.Body.Close()
					t.Fatal("Get returned a body for a 404")
				}
				err = getErr
			} else {
				err = store.Healthy(t.Context())
			}
			switch {
			case row.missingBucket:
				if err == nil || errors.Is(err, files.ErrNotFound) || !strings.Contains(err.Error(), "bucket does not exist") {
					t.Fatalf("missing bucket: %v, want a bucket failure, not ErrNotFound", err)
				}
			case row.media:
				if !errors.Is(err, files.ErrNotFound) {
					t.Fatalf("Get of a missing object: %v, want ErrNotFound", err)
				}
			default:
				if err != nil {
					t.Fatalf("Healthy with a missing object: %v, want nil", err)
				}
			}
		})
	}
}

func TestGCSRetriesATransientAnswerWithinItsBound(t *testing.T) {
	t.Parallel()
	body := []byte("the bytes")
	sha := files.SHA256(body)
	for _, row := range []struct {
		name, bucket, wantError string
		prepare                 func(*filestest.GCS)
		reads, uploads          int
	}{
		{"503", testBucket, "", func(f *filestest.GCS) { f.FailNext(http.StatusServiceUnavailable) }, 2, 1},
		// A write of one request keeps no copy of its body, so the library cannot send it again.
		{"503 on the upload", testBucket, "Service Unavailable", func(f *filestest.GCS) { f.FailNextUpload(http.StatusServiceUnavailable) }, 1, 1},
		{"403", testBucket, "storage.objects.get", func(f *filestest.GCS) { f.Grant() }, 1, 0},
		{"missing bucket 404", "no-such-bucket", "bucket does not exist", nil, 1, 0},
		{"412", testBucket, "", func(f *filestest.GCS) { f.RaceNextUpload("text/plain", []byte("other bytes")) }, 1, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			store, fake := gcsStore(t, row.bucket)
			if row.prepare != nil {
				row.prepare(fake)
			}
			err := store.Put(t.Context(), sha, "text/plain", body)
			if row.wantError == "" {
				if err != nil {
					t.Errorf("Put: %v, want nil", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), row.wantError) || errors.Is(err, files.ErrNotFound) {
				t.Errorf("Put: %v, want a failure containing %q, not ErrNotFound", err, row.wantError)
			}
			read := "GET /storage/v1/b/" + row.bucket + "/o/" + files.Key(sha)
			upload := "POST /upload/storage/v1/b/" + row.bucket + "/o"
			want := append(slices.Repeat([]string{read}, row.reads), slices.Repeat([]string{upload}, row.uploads)...)
			if got := fake.Requests(); !slices.Equal(got, want) {
				t.Errorf("requests = %q, want %q", got, want)
			}
		})
	}
}

// The store needs storage.objects.create and storage.objects.get and nothing more: the whole
// round trip runs with only those two granted.
func TestGCSStoresAFileOnceByItsHashAndReadsItBack(t *testing.T) {
	t.Parallel()
	store, fake := gcsStore(t, testBucket)
	fake.Grant("storage.objects.create", "storage.objects.get")
	ctx := context.Background()
	body := bytes.Repeat([]byte("dispatch "), 100_000)
	sha := files.SHA256(body)

	if err := store.Put(ctx, sha, "application/json; charset=utf-8", body); err != nil {
		t.Fatalf("Put: %v", err)
	}
	mime, stored, held := fake.Object(files.Key(sha))
	if !held {
		t.Fatalf("Put stored nothing under %s", files.Key(sha))
	}
	if mime != "application/json" {
		t.Errorf("stored content type = %q, want the media type alone, application/json", mime)
	}
	if !bytes.Equal(stored, body) {
		t.Fatalf("stored %d bytes, want %d identical bytes", len(stored), len(body))
	}
	if posts := writes(fake.Requests()); len(posts) != 1 {
		t.Fatalf("the first Put wrote %d times, want once: %q", len(posts), posts)
	}

	// A second upload of the same bytes reads the key's metadata and writes nothing.
	before := len(fake.Requests())
	if err := store.Put(ctx, sha, "application/json", body); err != nil {
		t.Fatalf("second Put: %v", err)
	}
	if posts := writes(fake.Requests()[before:]); len(posts) != 0 {
		t.Errorf("second Put of held bytes wrote them again: %q", posts)
	}

	object, err := store.Get(ctx, sha)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	got, err := io.ReadAll(object.Body)
	_ = object.Body.Close()
	if err != nil || object.Size != int64(len(body)) || !bytes.Equal(got, body) {
		t.Fatalf("Get read %d bytes (size %d, %v), want %d identical bytes", len(got), object.Size, err, len(body))
	}
	if err := store.Healthy(ctx); err != nil {
		t.Errorf("Healthy: %v", err)
	}
}

// Another writer storing the key between the store's metadata read and its write makes GCS
// refuse the write's ifGenerationMatch=0 with 412: the object is held, Put succeeds, and the
// object the other writer stored is not overwritten.
func TestGCSReadsAnObjectStoredInBetweenAsHeldAndNeverOverwritesIt(t *testing.T) {
	t.Parallel()
	store, fake := gcsStore(t, testBucket)
	body := []byte("the bytes")
	sha := files.SHA256(body)
	fake.RaceNextUpload("text/plain", []byte("the other writer's bytes"))
	if err := store.Put(context.Background(), sha, "text/plain", body); err != nil {
		t.Fatalf("Put that lost the race: %v, want nil", err)
	}
	if _, stored, _ := fake.Object(files.Key(sha)); string(stored) != "the other writer's bytes" {
		t.Fatalf("the bucket holds %q, want the other writer's object left as it was", stored)
	}
}

func TestGCSRefusesABodyThatIsNotItsHashBeforeAnyCall(t *testing.T) {
	t.Parallel()
	store, fake := gcsStore(t, testBucket)
	body := []byte("the bytes")
	wrong := files.SHA256([]byte("other bytes"))
	if err := store.Put(context.Background(), wrong, "text/plain", body); err == nil || !strings.Contains(err.Error(), "hashes to") {
		t.Fatalf("Put of a body under another body's hash: %v, want a refusal", err)
	}
	if requests := fake.Requests(); len(requests) != 0 {
		t.Fatalf("the refused Put reached the bucket: %q", requests)
	}
}

func TestGCSAnswersNotFoundForAHashItDoesNotHold(t *testing.T) {
	t.Parallel()
	store, _ := gcsStore(t, testBucket)
	_, err := store.Get(context.Background(), strings.Repeat("ab", 32))
	if !errors.Is(err, files.ErrNotFound) {
		t.Fatalf("Get of an absent hash: %v, want ErrNotFound", err)
	}
}

// GCS answers a missing bucket 404 notFound, as it answers a missing object: the store reads it
// as a failure, never as an absent file, which the version route would answer 500 FILE_MISSING
// and a backfill would read as a lost file.
func TestGCSReadsAMissingBucketAsAFailureNotAnAbsence(t *testing.T) {
	t.Parallel()
	store, fake := gcsStore(t, "no-such-bucket")
	ctx := context.Background()
	_, err := store.Get(ctx, strings.Repeat("ab", 32))
	if err == nil || errors.Is(err, files.ErrNotFound) {
		t.Fatalf("Get from a missing bucket: %v, want a failure that is not ErrNotFound", err)
	}
	if err := store.Healthy(ctx); err == nil || !strings.Contains(err.Error(), "bucket does not exist") {
		t.Fatalf("Healthy of a missing bucket: %v, want a failure naming it", err)
	}
	if err := store.Put(ctx, files.SHA256([]byte("x")), "text/plain", []byte("x")); err == nil {
		t.Fatal("Put into a missing bucket answered nil")
	}
	if posts := writes(fake.Requests()); len(posts) != 0 {
		t.Fatalf("Put wrote past a missing bucket: %q", posts)
	}
}

// A caller with no grant on the bucket gets 403 for every call: a store failure, never an absent
// object, and Put writes nothing past it.
func TestGCSReadsForbiddenAsAFailureNotAnAbsence(t *testing.T) {
	t.Parallel()
	store, fake := gcsStore(t, testBucket)
	fake.Grant()
	ctx := context.Background()
	sha := strings.Repeat("ab", 32)
	if _, err := store.Get(ctx, sha); err == nil || errors.Is(err, files.ErrNotFound) || !strings.Contains(err.Error(), "403") {
		t.Fatalf("Get under 403: %v, want a failure naming the refusal", err)
	}
	if err := store.Healthy(ctx); err == nil || !strings.Contains(err.Error(), "storage.objects.get") {
		t.Fatalf("Healthy under 403: %v, want a failure naming the missing permission", err)
	}
	if err := store.Put(ctx, files.SHA256([]byte("x")), "text/plain", []byte("x")); err == nil {
		t.Fatal("Put under 403 answered nil")
	}
	if posts := writes(fake.Requests()); len(posts) != 0 {
		t.Fatalf("Put wrote past a refused metadata read: %q", posts)
	}
}

// Healthy needs storage.objects.get alone: the probe's object does not exist, and GCS saying so
// is a healthy bucket. A grant without objects.create still fails the upload itself.
func TestGCSHealthyNeedsOnlyObjectsGet(t *testing.T) {
	t.Parallel()
	store, fake := gcsStore(t, testBucket)
	fake.Grant("storage.objects.get")
	ctx := context.Background()
	if err := store.Healthy(ctx); err != nil {
		t.Fatalf("Healthy with storage.objects.get alone: %v, want nil", err)
	}
	if err := store.Put(ctx, files.SHA256([]byte("x")), "text/plain", []byte("x")); err == nil || !strings.Contains(err.Error(), "storage.objects.create") {
		t.Fatalf("Put without storage.objects.create: %v, want the refusal named", err)
	}
}

func TestGCSRefusesAnObjectPastTheSizeLimit(t *testing.T) {
	t.Parallel()
	store, fake := gcsStore(t, testBucket)
	sha := strings.Repeat("cd", 32)
	fake.SetObject(files.Key(sha), "application/octet-stream", make([]byte, files.MaxObjectSize+1))
	if _, err := store.Get(context.Background(), sha); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("Get of an oversize object: %v, want a size error", err)
	}
	if err := store.Put(context.Background(), sha, "application/octet-stream", make([]byte, files.MaxObjectSize+1)); err == nil {
		t.Fatal("Put accepted an oversize body")
	}
}

// An object whose bytes are not what its key says reads with an error before its end, and the
// reader hands out fewer bytes than the object holds before it says so.
func TestGCSRefusesABodyThatDoesNotHashToItsKey(t *testing.T) {
	t.Parallel()
	store, fake := gcsStore(t, testBucket)
	same := bytes.Repeat([]byte("x"), 200_000)
	sha := files.SHA256(same)
	tampered := append(bytes.Repeat([]byte("x"), 199_999), 'y')
	fake.SetObject(files.Key(sha), "text/plain", tampered)
	for _, chunk := range []int{1, 4096, 1 << 20} {
		object, err := store.Get(context.Background(), sha)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		var delivered int64
		var readErr error
		buffer := make([]byte, chunk)
		for readErr == nil {
			n, err := object.Body.Read(buffer)
			delivered += int64(n)
			readErr = err
		}
		_ = object.Body.Close()
		if !strings.Contains(readErr.Error(), "reads back as") {
			t.Fatalf("reading a tampered object in %d-byte reads: %v, want a hash mismatch", chunk, readErr)
		}
		if delivered >= int64(len(tampered)) {
			t.Fatalf("reading a tampered object in %d-byte reads handed out %d of %d bytes before refusing; want fewer", chunk, delivered, len(tampered))
		}
	}
}

// Open reads gs://<bucket> as a Cloud Storage bucket and any other value as an S3 bucket's name,
// and refuses a gs:// value that names no bucket Cloud Storage could hold, with no store.
func TestOpenSelectsTheStoreBySetting(t *testing.T) {
	// Not parallel: it sets environment variables for the whole process.
	ctx := context.Background()
	// Application Default Credentials of their own, so the client finds a credential without the
	// developer's: construction reads the file and makes no call.
	dir := t.TempDir()
	credentials := filepath.Join(dir, "adc.json")
	if err := os.WriteFile(credentials, []byte(`{"type":"authorized_user","client_id":"test","client_secret":"test","refresh_token":"test"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", credentials)
	t.Setenv("CLOUDSDK_CONFIG", dir)
	t.Setenv("GOOGLE_API_USE_CLIENT_CERTIFICATE", "false")
	filestest.PointSDKAt(t, "http://127.0.0.1:1")

	store, err := files.Open(ctx, "gs://example-files-bucket")
	if err != nil {
		t.Fatalf("Open(gs://example-files-bucket): %v", err)
	}
	if _, ok := store.(*files.GCS); !ok {
		t.Fatalf("Open(gs://example-files-bucket) = %T, want *files.GCS", store)
	}
	store, err = files.Open(ctx, "example-files-bucket")
	if err != nil {
		t.Fatalf("Open(example-files-bucket): %v", err)
	}
	if _, ok := store.(*files.S3); !ok {
		t.Fatalf("Open(example-files-bucket) = %T, want *files.S3", store)
	}

	for _, setting := range []string{
		"",
		"gs://",
		"gs://ab",
		"gs://Example-Files",
		"gs://example-files/prefix",
		"gs://-example-files",
		"gs://example-files-",
		"gs://example..files",
		"gs://192.168.5.4",
		"gs://goog-files",
		"gs://my-google-files",
		"gs://" + strings.Repeat("a", 64),
	} {
		store, err := files.Open(ctx, setting)
		if err == nil {
			t.Errorf("Open(%q) answered %T, want a refusal", setting, store)
			continue
		}
		if store != nil {
			t.Errorf("Open(%q) refused with a non-nil store %T", setting, store)
		}
	}
	// A dotted name may be longer than 63 characters while each part is at most 63.
	long := strings.Repeat("a", 63) + "." + strings.Repeat("b", 63)
	if store, err := files.Open(ctx, "gs://"+long); err != nil {
		t.Errorf("Open(gs://%s): %v, want a GCS store", long, err)
	} else if _, ok := store.(*files.GCS); !ok {
		t.Errorf("Open(gs://%s) = %T, want *files.GCS", long, store)
	}
}
