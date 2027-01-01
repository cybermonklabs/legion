package sourcetarget

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"google.golang.org/api/option"
)

const (
	targetRepo         = "github.com/example/widget"
	targetRepositoryID = int64(123456789)
	targetRun          = "example-run-7"
	targetWest         = "example-targets-west"
	targetCentral      = "example-targets-central"
	targetPlanted      = "planted-store-error-text"
)

var (
	targetEngine  = strings.Repeat("e", 64)
	targetBuckets = codegraphbases.BucketPair{"us-west1": targetWest, "us-central1": targetCentral}
	firstCommit   = strings.Repeat("1", 40)
	secondCommit  = strings.Repeat("2", 40)
)

type fakeKey struct{ bucket, name string }

type fakeObject struct {
	generation int64
	body       []byte
}

type fakeBuckets struct {
	mu        sync.Mutex
	sequence  int64
	objects   map[fakeKey]fakeObject
	creates   map[fakeKey]int
	refused   map[fakeKey]int
	readFail  map[string]int
	writeFail map[string]int
	before    map[fakeKey]func()
}

func newFakeBuckets(t *testing.T) (*fakeBuckets, *codegraphbases.Store) {
	t.Helper()
	fake := &fakeBuckets{
		objects: map[fakeKey]fakeObject{}, creates: map[fakeKey]int{}, refused: map[fakeKey]int{},
		readFail: map[string]int{}, writeFail: map[string]int{}, before: map[fakeKey]func(){},
	}
	server := httptest.NewServer(http.HandlerFunc(fake.serve))
	t.Cleanup(server.Close)
	client, err := codegraphbases.NewClient(t.Context(), option.WithEndpoint(server.URL+"/storage/v1/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return fake, &codegraphbases.Store{Client: client}
}

func (f *fakeBuckets) serve(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.EscapedPath(), "/upload")
	bucket, objectPath, _ := strings.Cut(strings.TrimPrefix(path, "/storage/v1/b/"), "/")
	name, err := url.PathUnescape(strings.TrimPrefix(objectPath, "o/"))
	if err != nil {
		fakeError(w, http.StatusBadRequest)
		return
	}
	var body []byte
	if r.Method == http.MethodPost {
		if name, body, err = readUpload(r); err != nil {
			fakeError(w, http.StatusBadRequest)
			return
		}
	}
	key := fakeKey{bucket, name}
	f.mu.Lock()
	if hook := f.before[key]; hook != nil && r.Method == http.MethodPost {
		delete(f.before, key)
		f.mu.Unlock()
		hook()
		f.mu.Lock()
	}
	defer f.mu.Unlock()
	obj, exists := f.objects[key]
	switch r.Method {
	case http.MethodPost:
		if status := f.writeFail[bucket]; status != 0 {
			fakeError(w, status)
			return
		}
		if r.URL.Query().Has("ifGenerationMatch") && r.URL.Query().Get("ifGenerationMatch") != strconv.FormatInt(obj.generation, 10) {
			f.refused[key]++
			fakeError(w, http.StatusPreconditionFailed)
			return
		}
		f.sequence++
		obj = fakeObject{generation: f.sequence, body: body}
		f.objects[key] = obj
		f.creates[key]++
		writeFakeJSON(w, fakeAttrs(key, obj))
	case http.MethodGet:
		if status := f.readFail[bucket]; status != 0 {
			fakeError(w, status)
			return
		}
		if !exists {
			fakeError(w, http.StatusNotFound)
			return
		}
		if r.URL.Query().Get("alt") == "media" {
			w.Header().Set("X-Goog-Generation", strconv.FormatInt(obj.generation, 10))
			w.Header().Set("Content-Length", strconv.Itoa(len(obj.body)))
			_, _ = w.Write(obj.body)
			return
		}
		writeFakeJSON(w, fakeAttrs(key, obj))
	default:
		fakeError(w, http.StatusBadRequest)
	}
}

func fakeError(w http.ResponseWriter, status int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"error":{"code":%d,"message":%q}}`, status, targetPlanted)
}

func writeFakeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func fakeAttrs(key fakeKey, obj fakeObject) map[string]string {
	var crc [4]byte
	binary.BigEndian.PutUint32(crc[:], crc32.Checksum(obj.body, crc32.MakeTable(crc32.Castagnoli)))
	return map[string]string{
		"name": key.name, "bucket": key.bucket, "generation": strconv.FormatInt(obj.generation, 10),
		"size": strconv.Itoa(len(obj.body)), "crc32c": base64.StdEncoding.EncodeToString(crc[:]),
	}
}

func readUpload(r *http.Request) (string, []byte, error) {
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return "", nil, err
	}
	parts := multipart.NewReader(r.Body, params["boundary"])
	metadata, err := parts.NextPart()
	if err != nil {
		return "", nil, err
	}
	var attrs struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(metadata).Decode(&attrs); err != nil {
		return "", nil, err
	}
	media, err := parts.NextPart()
	if err != nil {
		return "", nil, err
	}
	body, err := io.ReadAll(io.LimitReader(media, 1<<20))
	return attrs.Name, body, err
}

func (f *fakeBuckets) put(t *testing.T, bucket string, target Target) {
	t.Helper()
	body, err := json.Marshal(target)
	if err != nil {
		t.Fatal(err)
	}
	f.putBody(t, bucket, body)
}

func (f *fakeBuckets) putBody(t *testing.T, bucket string, body []byte) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sequence++
	f.objects[fakeKey{bucket, targetObject(t)}] = fakeObject{generation: f.sequence, body: body}
}

func (f *fakeBuckets) stored(t *testing.T, bucket string) (Target, int, bool) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	key := fakeKey{bucket, targetObject(t)}
	obj, ok := f.objects[key]
	if !ok {
		return Target{}, f.creates[key], false
	}
	var target Target
	if err := json.Unmarshal(obj.body, &target); err != nil {
		t.Fatalf("stored record in %s: %v", bucket, err)
	}
	return target, f.creates[key], true
}

func targetObject(t *testing.T) string {
	t.Helper()
	name, err := ObjectName(targetRepo, targetRepositoryID, targetEngine, targetRun)
	if err != nil {
		t.Fatal(err)
	}
	return name
}

func attemptTarget(commit, job, pod string) Target {
	return Target{
		Commit: commit, DefaultBranch: "main", RepositoryID: targetRepositoryID, Run: targetRun,
		Job: job, PodUID: pod, RecordedAt: time.Date(2027, 1, 1, 6, 0, 0, 0, time.UTC),
	}
}

// A run's target record is one object per run: its key is the repository's run prefix, the
// engine hash and the run, so two pods of one run name the same object and two runs name two
// objects. Keys outside the repository's run prefix, and unsafe or empty parts, are refused.
func TestObjectNameIsOneObjectPerRun(t *testing.T) {
	t.Parallel()
	prefix, err := codegraphbases.RepositoryObjectPrefix("runs", targetRepo, targetRepositoryID)
	if err != nil {
		t.Fatal(err)
	}
	name, err := ObjectName(targetRepo, targetRepositoryID, targetEngine, targetRun)
	if err != nil || name != prefix+targetEngine+"/"+targetRun+".target.json" {
		t.Fatalf("ObjectName = %q, %v; want %q", name, err, prefix+targetEngine+"/"+targetRun+".target.json")
	}
	other, err := ObjectName(targetRepo, targetRepositoryID, targetEngine, targetRun+"-next")
	if err != nil || other == name {
		t.Fatalf("a second run names %q, %v; want an object of its own", other, err)
	}
	for _, tc := range []struct {
		name, repo, engine, run string
		id                      int64
	}{
		{"repository", "list/example/widget", targetEngine, targetRun, targetRepositoryID},
		{"repository ID", targetRepo, targetEngine, targetRun, 0},
		{"engine hash", targetRepo, "fetch-probe", targetRun, targetRepositoryID},
		{"empty run", targetRepo, targetEngine, "", targetRepositoryID},
		{"run with a slash", targetRepo, targetEngine, "a/b", targetRepositoryID},
		{"run with a parent step", targetRepo, targetEngine, "../run", targetRepositoryID},
		{"run with capitals", targetRepo, targetEngine, "Run", targetRepositoryID},
	} {
		if got, err := ObjectName(tc.repo, tc.id, tc.engine, tc.run); err == nil {
			t.Errorf("%s: ObjectName accepted %q", tc.name, got)
		}
	}
}

// Read answers not found only when both buckets answer not found. A record in one bucket, or the
// same record in both, is found. Two records with different commits, a non-404 answer from
// either bucket (also beside a found record; a transient answer once the client's retries end at
// the caller's deadline), a record of another run or repository ID, and a record that does not
// decode are errors, and none of them reads as not found.
func TestReadIsNotFoundOnlyWhenBothBucketsSayNotFound(t *testing.T) {
	t.Parallel()
	first := attemptTarget(firstCommit, "cgb-full-1", "00000000-0000-4000-8000-000000000001")
	second := attemptTarget(secondCommit, "cgb-full-2", "00000000-0000-4000-8000-000000000002")
	otherRun, otherRepository := first, first
	otherRun.Run = targetRun + "-other"
	otherRepository.RepositoryID = targetRepositoryID + 1
	for _, tc := range []struct {
		name      string
		west      *Target
		central   *Target
		readFail  map[string]int
		body      string
		wantFound bool
		wantErr   bool
	}{
		{name: "not found in both"},
		{name: "found in west only", west: &first, wantFound: true},
		{name: "found in central only", central: &first, wantFound: true},
		{name: "found in both with one commit", west: &first, central: &first, wantFound: true},
		{name: "different commits", west: &first, central: &second, wantErr: true},
		{name: "west unavailable, central not found", readFail: map[string]int{targetWest: http.StatusServiceUnavailable}, wantErr: true},
		{name: "west forbidden, central found", central: &first, readFail: map[string]int{targetWest: http.StatusForbidden}, wantErr: true},
		{name: "central unavailable, west found", west: &first, readFail: map[string]int{targetCentral: http.StatusInternalServerError}, wantErr: true},
		{name: "other run", west: &otherRun, wantErr: true},
		{name: "other repository ID", central: &otherRepository, wantErr: true},
		{name: "undecodable record", body: `{"commit":"` + firstCommit + `","extra":1}`, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake, store := newFakeBuckets(t)
			if tc.west != nil {
				fake.put(t, targetWest, *tc.west)
			}
			if tc.central != nil {
				fake.put(t, targetCentral, *tc.central)
			}
			if tc.body != "" {
				fake.putBody(t, targetWest, []byte(tc.body))
			}
			for bucket, status := range tc.readFail {
				fake.readFail[bucket] = status
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			got, found, err := Read(ctx, store, targetBuckets, targetRepo, targetRepositoryID, targetEngine, targetRun)
			if tc.wantErr {
				if err == nil || found {
					t.Fatalf("Read = %+v, found %t, %v; want an error and not found", got, found, err)
				}
				return
			}
			if err != nil || found != tc.wantFound {
				t.Fatalf("Read = %+v, found %t, %v; want found %t and no error", got, found, err, tc.wantFound)
			}
			if tc.wantFound && (!got.RecordedAt.Equal(first.RecordedAt) || got.Commit != first.Commit || got.DefaultBranch != first.DefaultBranch ||
				got.RepositoryID != first.RepositoryID || got.Run != first.Run || got.Job != first.Job || got.PodUID != first.PodUID) {
				t.Fatalf("Read returned %+v, want %+v", got, first)
			}
		})
	}
	t.Run("one bucket", func(t *testing.T) {
		t.Parallel()
		_, store := newFakeBuckets(t)
		if _, _, err := Read(t.Context(), store, codegraphbases.BucketPair{"us-west1": targetWest}, targetRepo, targetRepositoryID, targetEngine, targetRun); err == nil {
			t.Fatal("Read of one bucket answered; want an error")
		}
	})
}

// The first attempt's record holds: a later attempt's create is refused in each bucket, the
// later attempt reads the first record and returns it, and each bucket holds the first record,
// created once. Attempts that race, in either order around the first attempt's second create,
// return one commit and leave one record per bucket.
func TestRecordKeepsTheFirstAttemptsTarget(t *testing.T) {
	t.Parallel()
	first := attemptTarget(firstCommit, "cgb-full-1", "00000000-0000-4000-8000-000000000001")
	second := attemptTarget(secondCommit, "cgb-full-2", "00000000-0000-4000-8000-000000000002")
	regions := targetBuckets.Regions()
	firstBucket, secondBucket := targetBuckets[regions[0]], targetBuckets[regions[1]]
	for _, tc := range []struct {
		name string
		race func(t *testing.T, fake *fakeBuckets, store *codegraphbases.Store) chan Target
		want Target
	}{
		{name: "sequential", want: first},
		{name: "second attempt between the first attempt's two creates", want: first, race: func(t *testing.T, fake *fakeBuckets, store *codegraphbases.Store) chan Target {
			return raceBefore(t, fake, store, secondBucket, second)
		}},
		{name: "second attempt before the first attempt's first create", want: second, race: func(t *testing.T, fake *fakeBuckets, store *codegraphbases.Store) chan Target {
			return raceBefore(t, fake, store, firstBucket, second)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake, store := newFakeBuckets(t)
			var raced chan Target
			if tc.race != nil {
				raced = tc.race(t, fake, store)
			}
			got, err := Record(t.Context(), store, targetBuckets, targetRepo, targetEngine, first)
			if err != nil || got.Commit != tc.want.Commit {
				t.Fatalf("first attempt's Record = %+v, %v; want commit %s", got, err, tc.want.Commit)
			}
			var later Target
			if raced != nil {
				later = <-raced
			} else if later, err = Record(t.Context(), store, targetBuckets, targetRepo, targetEngine, second); err != nil {
				t.Fatal(err)
			}
			if later.Commit != tc.want.Commit {
				t.Fatalf("second attempt's Record = %+v; want commit %s", later, tc.want.Commit)
			}
			for _, bucket := range []string{firstBucket, secondBucket} {
				stored, creates, ok := fake.stored(t, bucket)
				if !ok || stored.Commit != tc.want.Commit || stored.Job != tc.want.Job || creates != 1 {
					t.Errorf("%s holds %+v (present %t) after %d creates; want the record of %s created once", bucket, stored, ok, creates, tc.want.Job)
				}
			}
		})
	}
}

func raceBefore(t *testing.T, fake *fakeBuckets, store *codegraphbases.Store, bucket string, target Target) chan Target {
	t.Helper()
	raced := make(chan Target, 1)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.before[fakeKey{bucket, targetObject(t)}] = func() {
		got, err := Record(t.Context(), store, targetBuckets, targetRepo, targetEngine, target)
		if err != nil {
			t.Errorf("racing Record: %v", err)
		}
		raced <- got
	}
	return raced
}

// Record holds a target when one bucket refuses the create and the other creates it. It fails
// when neither bucket creates or returns a record, and when the two buckets already hold
// different commits.
func TestRecordNeedsOneBucketAndOneCommit(t *testing.T) {
	t.Parallel()
	first := attemptTarget(firstCommit, "cgb-full-1", "00000000-0000-4000-8000-000000000001")
	second := attemptTarget(secondCommit, "cgb-full-2", "00000000-0000-4000-8000-000000000002")
	regions := targetBuckets.Regions()
	t.Run("first bucket refuses", func(t *testing.T) {
		t.Parallel()
		fake, store := newFakeBuckets(t)
		fake.writeFail[targetBuckets[regions[0]]] = http.StatusServiceUnavailable
		got, err := Record(t.Context(), store, targetBuckets, targetRepo, targetEngine, first)
		if err != nil || got.Commit != first.Commit {
			t.Fatalf("Record = %+v, %v; want commit %s from the second bucket", got, err, first.Commit)
		}
		if stored, _, ok := fake.stored(t, targetBuckets[regions[1]]); !ok || stored.Commit != first.Commit {
			t.Fatalf("second bucket holds %+v (present %t)", stored, ok)
		}
	})
	t.Run("both buckets refuse", func(t *testing.T) {
		t.Parallel()
		fake, store := newFakeBuckets(t)
		fake.writeFail[targetWest], fake.writeFail[targetCentral] = http.StatusForbidden, http.StatusServiceUnavailable
		if got, err := Record(t.Context(), store, targetBuckets, targetRepo, targetEngine, first); err == nil {
			t.Fatalf("Record = %+v with no bucket written; want an error", got)
		}
	})
	t.Run("buckets hold different commits", func(t *testing.T) {
		t.Parallel()
		fake, store := newFakeBuckets(t)
		fake.put(t, targetBuckets[regions[0]], first)
		fake.put(t, targetBuckets[regions[1]], second)
		got, err := Record(t.Context(), store, targetBuckets, targetRepo, targetEngine, attemptTarget(strings.Repeat("3", 40), "cgb-full-3", "00000000-0000-4000-8000-000000000003"))
		if err == nil || !errors.Is(err, codegraphbases.ErrObjectIntegrity) {
			t.Fatalf("Record = %+v, %v; want an integrity error", got, err)
		}
	})
}
