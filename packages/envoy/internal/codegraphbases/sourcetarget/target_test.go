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

// Record holds a target only when the bucket of the pair's first region creates it or returns
// its record: when that bucket refuses the create, Record fails and writes nothing to the other
// bucket. When only the other bucket refuses, the first bucket's record holds. Record fails when
// neither bucket creates or returns a record, when the two buckets already hold different
// commits, where it returns the first bucket's record with the integrity error, and when it is
// given one bucket and not the pair.
func TestRecordNeedsOneBucketAndOneCommit(t *testing.T) {
	t.Parallel()
	first := attemptTarget(firstCommit, "cgb-full-1", "00000000-0000-4000-8000-000000000001")
	second := attemptTarget(secondCommit, "cgb-full-2", "00000000-0000-4000-8000-000000000002")
	regions := targetBuckets.Regions()
	t.Run("first region's bucket refuses", func(t *testing.T) {
		t.Parallel()
		fake, store := newFakeBuckets(t)
		fake.writeFail[targetBuckets[regions[0]]] = http.StatusServiceUnavailable
		if got, err := Record(t.Context(), store, targetBuckets, targetRepo, targetEngine, first); err == nil {
			t.Fatalf("Record = %+v, %v; want an error when %s refuses the create", got, err, regions[0])
		}
		if stored, _, ok := fake.stored(t, targetBuckets[regions[1]]); ok {
			t.Fatalf("%s holds %+v after %s refused the create; want no record", regions[1], stored, regions[0])
		}
	})
	t.Run("second region's bucket refuses", func(t *testing.T) {
		t.Parallel()
		fake, store := newFakeBuckets(t)
		fake.writeFail[targetBuckets[regions[1]]] = http.StatusServiceUnavailable
		got, err := Record(t.Context(), store, targetBuckets, targetRepo, targetEngine, first)
		if err != nil || got.Commit != first.Commit {
			t.Fatalf("Record = %+v, %v; want commit %s from %s", got, err, first.Commit, regions[0])
		}
		if stored, _, ok := fake.stored(t, targetBuckets[regions[0]]); !ok || stored.Commit != first.Commit {
			t.Fatalf("%s holds %+v (present %t); want commit %s", regions[0], stored, ok, first.Commit)
		}
	})
	t.Run("one bucket", func(t *testing.T) {
		t.Parallel()
		fake, store := newFakeBuckets(t)
		if got, err := Record(t.Context(), store, codegraphbases.BucketPair{"us-west1": targetWest}, targetRepo, targetEngine, first); err == nil {
			t.Fatalf("Record of one bucket = %+v; want an error", got)
		}
		if stored, _, ok := fake.stored(t, targetWest); ok {
			t.Fatalf("Record of one bucket wrote %+v", stored)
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
		if err == nil || !errors.Is(err, codegraphbases.ErrObjectIntegrity) || got.Commit != first.Commit {
			t.Fatalf("Record = %+v, %v; want an integrity error with the first region's commit %s", got, err, first.Commit)
		}
	})
}

// Review finding 1: two attempts of a run both read no record, then record different commits
// while buckets refuse the first attempt's creates and recover for the second attempt, which
// records after the first attempt or between its two creates. Whatever the buckets refuse, the
// two buckets never hold two commits, the next Read finds one target, every Record that
// returned no error returned that target, and the second attempt records.
func TestRecordLeavesOneTargetAcrossBucketOutages(t *testing.T) {
	t.Parallel()
	first := attemptTarget(firstCommit, "cgb-full-1", "00000000-0000-4000-8000-000000000001")
	second := attemptTarget(secondCommit, "cgb-full-2", "00000000-0000-4000-8000-000000000002")
	regions := targetBuckets.Regions()
	for _, refused := range [][]string{nil, {regions[0]}, {regions[1]}, regions} {
		for _, between := range []bool{false, true} {
			t.Run(fmt.Sprintf("first attempt refused in %v, second attempt between its creates %t", refused, between), func(t *testing.T) {
				t.Parallel()
				fake, store := newFakeBuckets(t)
				ctx := t.Context()
				for attempt := range 2 {
					if got, found, err := Read(ctx, store, targetBuckets, targetRepo, targetRepositoryID, targetEngine, targetRun); err != nil || found {
						t.Fatalf("attempt %d's Read = %+v, found %t, %v; want no record", attempt+1, got, found, err)
					}
				}
				outage := func(on bool) {
					fake.mu.Lock()
					defer fake.mu.Unlock()
					for _, region := range refused {
						if on {
							fake.writeFail[targetBuckets[region]] = http.StatusForbidden
						} else {
							delete(fake.writeFail, targetBuckets[region])
						}
					}
				}
				var later Target
				var laterErr error
				recorded := make(chan struct{})
				recordLater := func() {
					outage(false)
					later, laterErr = Record(ctx, store, targetBuckets, targetRepo, targetEngine, second)
					outage(true)
					close(recorded)
				}
				key := fakeKey{targetBuckets[regions[1]], targetObject(t)}
				if between {
					fake.mu.Lock()
					fake.before[key] = recordLater
					fake.mu.Unlock()
				}
				outage(true)
				earlier, earlierErr := Record(ctx, store, targetBuckets, targetRepo, targetEngine, first)
				fake.mu.Lock()
				delete(fake.before, key)
				fake.mu.Unlock()
				select {
				case <-recorded:
				default:
					recordLater()
				}
				outage(false)
				stored := map[string]string{}
				for _, region := range regions {
					if target, _, ok := fake.stored(t, targetBuckets[region]); ok {
						stored[region] = target.Commit
					}
				}
				if len(stored) == 2 && stored[regions[0]] != stored[regions[1]] {
					t.Fatalf("%s holds commit %s and %s holds commit %s; first Record = %s, %v; second Record = %s, %v",
						regions[0], stored[regions[0]], regions[1], stored[regions[1]], earlier.Commit, earlierErr, later.Commit, laterErr)
				}
				got, found, err := Read(ctx, store, targetBuckets, targetRepo, targetRepositoryID, targetEngine, targetRun)
				if err != nil || !found {
					t.Fatalf("the next Read = %+v, found %t, %v with records %v; want one target", got, found, err, stored)
				}
				if earlierErr == nil && earlier.Commit != got.Commit {
					t.Errorf("the first Record returned commit %s, but the run's target is %s", earlier.Commit, got.Commit)
				}
				if laterErr != nil || later.Commit != got.Commit {
					t.Errorf("the second Record = %s, %v; want the run's target %s", later.Commit, laterErr, got.Commit)
				}
			})
		}
	}
}

// Review finding 3: after a create lost with HTTP 412, Record reads the record that holds. A
// record that does not decode, in either bucket, is an integrity error, and a read-back that
// fails is an error. Record returns no commit it did not see recorded: a lost create in the first
// region's bucket returns no commit, and a lost create in the other bucket returns the record
// that holds in the first region's bucket with the error (ruling 213 re-review), so the caller
// can name the run's target.
func TestRecordRefusesARecordItCannotReadAfterALostCreate(t *testing.T) {
	t.Parallel()
	first := attemptTarget(firstCommit, "cgb-full-1", "00000000-0000-4000-8000-000000000001")
	second := attemptTarget(secondCommit, "cgb-full-2", "00000000-0000-4000-8000-000000000002")
	regions := targetBuckets.Regions()
	for _, tc := range []struct {
		name      string
		region    string
		body      string
		integrity bool
	}{
		{name: "malformed record in the second region", region: regions[1], body: `{"extra":"a record that does not decode"}`, integrity: true},
		{name: "malformed record in the first region", region: regions[0], body: `{"extra":"a record that does not decode"}`, integrity: true},
		{name: "unreadable record in the second region", region: regions[1]},
	} {
		held := Target{}
		if tc.region != regions[0] {
			held = first
		}
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake, store := newFakeBuckets(t)
			bucket := targetBuckets[tc.region]
			key := fakeKey{bucket, targetObject(t)}
			fake.mu.Lock()
			fake.before[key] = func() {
				if tc.body != "" {
					fake.putBody(t, bucket, []byte(tc.body))
					return
				}
				fake.put(t, bucket, second)
				fake.mu.Lock()
				fake.readFail[bucket] = http.StatusForbidden
				fake.mu.Unlock()
			}
			fake.mu.Unlock()
			got, err := Record(t.Context(), store, targetBuckets, targetRepo, targetEngine, first)
			fake.mu.Lock()
			conflicts := fake.refused[key]
			fake.mu.Unlock()
			if conflicts != 1 {
				t.Fatalf("control: %s refused %d creates with HTTP 412, want 1", tc.region, conflicts)
			}
			if err == nil || got != held {
				t.Fatalf("Record after the %s create was lost = %+v, %v; want an error and the first region's record %+v", tc.region, got, err, held)
			}
			if tc.integrity && !errors.Is(err, codegraphbases.ErrObjectIntegrity) {
				t.Fatalf("Record after the %s create was lost to a record that does not decode = %v; want ErrObjectIntegrity", tc.region, err)
			}
		})
	}
}
