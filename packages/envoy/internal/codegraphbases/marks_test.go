package codegraphbases

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/storage"
	"google.golang.org/api/option"
)

func marksFixture(t *testing.T, handler http.HandlerFunc) *storage.Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := storage.NewClient(context.Background(), option.WithEndpoint(server.URL+"/storage/v1/"), option.WithoutAuthentication(), storage.WithJSONReads())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	return client
}

func writeMarksIndex(w http.ResponseWriter, engine, withdrawn string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Goog-Generation", "42")
	fmt.Fprintf(w, `{"engine":{"hash":%q,"release":"v1.2.3","settings":{}},"entries":[],"withdrawn":[%q],"retired":[]}`, engine, withdrawn)
}

func marksClock(t *testing.T, root, engine string) map[string]int64 {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, engine, "marks-read"))
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]int64
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestMarksUsesEachGenerationsSupplyingBucket(t *testing.T) {
	root := t.TempDir()
	engine := strings.Repeat("a", 64)
	primary := filepath.Join(root, engine, lifecycleRepo, "bases", lifecycleGeneration)
	fallback := filepath.Join(root, engine, lifecycleRepo, "bases", lifecycleOtherGeneration)
	lifecycleWrite(t, filepath.Join(primary, "source-bucket"), "fixture-west\n")
	lifecycleWrite(t, filepath.Join(fallback, "source-bucket"), "fixture-central")
	client := marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/o/v1/forge.example/team/project/engines/"+engine+"/index.json") || r.Method != http.MethodGet {
			t.Errorf("unexpected index request %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected index", http.StatusBadRequest)
			return
		}
		switch {
		case strings.Contains(r.URL.Path, "/b/fixture-west/"):
			writeMarksIndex(w, engine, "00000000-0000-4000-8000-000000000099")
		case strings.Contains(r.URL.Path, "/b/fixture-central/"):
			writeMarksIndex(w, engine, lifecycleGeneration)
		default:
			t.Errorf("unexpected bucket in %s", r.URL.Path)
			http.Error(w, "unexpected bucket", http.StatusBadRequest)
		}
	})
	c := Consumer{Root: root, Objects: Store{Client: client}}
	before := time.Now().UnixMilli()
	if err := c.Marks(context.Background()); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, filepath.Join(primary, "withdrawn"), false)
	lifecycleExists(t, filepath.Join(fallback, "withdrawn"), false)
	clock := marksClock(t, root, engine)
	for _, bucket := range []string{"fixture-west", "fixture-central"} {
		if clock[bucket] < before || clock[bucket] > time.Now().UnixMilli() {
			t.Errorf("%s clock = %d, want a recent Unix millisecond timestamp", bucket, clock[bucket])
		}
	}

	client = marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/b/fixture-central/") {
			writeMarksIndex(w, engine, "00000000-0000-4000-8000-000000000099")
			return
		}
		writeMarksIndex(w, engine, lifecycleOtherGeneration)
	})
	c.Objects.Client = client
	lease, err := lockRepo(context.Background(), root, lifecycleRepo)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	if err := c.applyMarks(context.Background(), engine, lifecycleRepo); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, filepath.Join(primary, "withdrawn"), false)
	lifecycleExists(t, filepath.Join(fallback, "withdrawn"), true)
	if after := marksClock(t, root, engine); after["fixture-west"] != clock["fixture-west"] || after["fixture-central"] != clock["fixture-central"] {
		t.Fatalf("single-repo read advanced the engine clock from %v to %v", clock, after)
	}
}

func TestMarksAdvancesClockDespiteMissingNonsupplyingIndexes(t *testing.T) {
	root := t.TempDir()
	engine := strings.Repeat("a", 64)
	const otherRepo = "forge.example/team/other"
	lifecycleWrite(t, filepath.Join(root, engine, lifecycleRepo, "bases", lifecycleGeneration, "source-bucket"), "fixture-west\n")
	lifecycleWrite(t, filepath.Join(root, engine, otherRepo, "bases", lifecycleGeneration, "source-bucket"), "fixture-central\n")
	lifecycleWrite(t, filepath.Join(root, engine, "marks-read"), `{"fixture-west":1234,"fixture-central":5678}`)

	client := marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/b/fixture-west/o/v1/"+lifecycleRepo+"/") ||
			strings.Contains(r.URL.Path, "/b/fixture-central/o/v1/"+otherRepo+"/") {
			writeMarksIndex(w, engine, lifecycleOtherGeneration)
			return
		}
		http.NotFound(w, r)
	})
	buckets := BucketPair{"us-west1": "fixture-west", "us-central1": "fixture-central"}
	c := Consumer{Root: root, Objects: Store{Client: client}, Buckets: buckets}
	before := time.Now().UnixMilli()
	if err := c.Marks(t.Context()); err != nil {
		t.Fatal(err)
	}
	clock := marksClock(t, root, engine)
	for _, bucket := range buckets {
		if clock[bucket] < before || clock[bucket] > time.Now().UnixMilli() {
			t.Errorf("%s clock = %d, want a recent Unix millisecond timestamp", bucket, clock[bucket])
		}
	}
}

func TestMarksReadsLaterSupplierBeforeOptionalIndexTimeout(t *testing.T) {
	root := t.TempDir()
	engine := strings.Repeat("a", 64)
	const laterRepo = "forge.example/team/zz-later"
	for _, repo := range []string{lifecycleRepo, laterRepo} {
		lifecycleWrite(t, filepath.Join(root, engine, repo, "bases", lifecycleGeneration, "source-bucket"), "fixture-west")
	}
	var optionalStarted atomic.Bool
	client := marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/b/fixture-east/o/v1/"+lifecycleRepo+"/"):
			optionalStarted.Store(true)
			<-r.Context().Done()
		case strings.Contains(r.URL.Path, "/b/fixture-west/o/v1/"+laterRepo+"/"):
			writeMarksIndex(w, engine, lifecycleGeneration)
		case strings.Contains(r.URL.Path, "/b/fixture-west/o/v1/"+lifecycleRepo+"/"):
			writeMarksIndex(w, engine, lifecycleOtherGeneration)
		default:
			http.NotFound(w, r)
		}
	})
	buckets := BucketPair{"us-west1": "fixture-west", "us-central1": "fixture-east"}
	c := Consumer{Root: root, Objects: Store{Client: client}, Buckets: buckets}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := c.Marks(ctx); err != nil {
		t.Fatal(err)
	}
	if !optionalStarted.Load() {
		t.Fatal("the timed-out optional index was never attempted")
	}
	lifecycleExists(t, filepath.Join(root, engine, laterRepo, "bases", lifecycleGeneration, "withdrawn"), true)
}

func TestMarksAppliesReachableWithdrawalWhileOtherSuppliersTimeOut(t *testing.T) {
	root := t.TempDir()
	engine := strings.Repeat("a", 64)
	const reachable = "forge.example/team/zz-reachable"
	for _, repo := range []string{"forge.example/team/a", "forge.example/team/b", "forge.example/team/c", reachable} {
		lifecycleWrite(t, filepath.Join(root, engine, repo, "bases", lifecycleGeneration, "source-bucket"), "fixture-west")
	}
	lifecycleWrite(t, filepath.Join(root, engine, "marks-read"), `{"fixture-west":1234}`)
	var unreachableAttempts atomic.Int32
	client := marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/o/v1/"+reachable+"/") {
			writeMarksIndex(w, engine, lifecycleGeneration)
			return
		}
		unreachableAttempts.Add(1)
		<-r.Context().Done()
	})
	c := Consumer{Root: root, Objects: Store{Client: client}}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := c.Marks(ctx); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, filepath.Join(root, engine, reachable, "bases", lifecycleGeneration, "withdrawn"), true)
	if got := unreachableAttempts.Load(); got != 3 {
		t.Errorf("attempted %d unreachable supplying reads, want three", got)
	}
	if clock := marksClock(t, root, engine); clock["fixture-west"] != 1234 {
		t.Errorf("failed supplying reads changed the shared bucket clock to %v", clock)
	}
}

func TestMarksLogsEachFailedReadAndPreservesMarksAndClock(t *testing.T) {
	root := t.TempDir()
	engine := strings.Repeat("a", 64)
	otherRepo := "forge.example/team/other"
	thirdRepo := "forge.example/team/third"
	base := filepath.Join(root, engine, lifecycleRepo, "bases", lifecycleGeneration)
	other := filepath.Join(root, engine, otherRepo, "bases", lifecycleGeneration)
	third := filepath.Join(root, engine, thirdRepo, "bases", lifecycleGeneration)
	for _, dir := range []string{base, other, third} {
		lifecycleWrite(t, filepath.Join(dir, "source-bucket"), "fixture-west\n")
	}
	lifecycleWrite(t, filepath.Join(other, "withdrawn"), "")
	lifecycleWrite(t, filepath.Join(root, engine, "marks-read"), `{"fixture-west":1234,"fixture-central":5678}`)
	client := marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/team/project/") {
			writeMarksIndex(w, engine, lifecycleGeneration)
			return
		}
		http.Error(w, "index outage", http.StatusForbidden)
	})
	var log bytes.Buffer
	c := Consumer{Root: root, Objects: Store{Client: client}, Log: &log}
	if err := c.Marks(context.Background()); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, filepath.Join(base, "withdrawn"), true)
	lifecycleExists(t, filepath.Join(other, "withdrawn"), true)
	lifecycleExists(t, filepath.Join(third, "withdrawn"), false)
	if clock := marksClock(t, root, engine); clock["fixture-west"] != 1234 || clock["fixture-central"] != 5678 {
		t.Fatalf("failed index reads changed the stored clock to %v", clock)
	}
	for _, repo := range []string{otherRepo, thirdRepo} {
		if !strings.Contains(log.String(), repo) || !strings.Contains(log.String(), "fixture-west") || !strings.Contains(log.String(), "index outage") {
			t.Errorf("missing failed read of %s from fixture-west in %s", repo, log.String())
		}
	}
	c.Objects.Client = marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
		writeMarksIndex(w, engine, lifecycleOtherGeneration)
	})
	if err := c.Marks(context.Background()); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, filepath.Join(base, "withdrawn"), true)
	lifecycleExists(t, filepath.Join(other, "withdrawn"), true)
}

func TestMarksPersistsWithdrawalAfterTheBaseIsGone(t *testing.T) {
	root := t.TempDir()
	engine := strings.Repeat("a", 64)
	repoDir := filepath.Join(root, engine, lifecycleRepo)
	base := filepath.Join(repoDir, "bases", lifecycleGeneration)
	lifecycleWrite(t, filepath.Join(base, "source-bucket"), "example-west\n")
	var next atomic.Value
	next.Store(lifecycleGeneration)
	client := marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/b/example-west/") {
			http.NotFound(w, r)
			return
		}
		writeMarksIndex(w, engine, next.Load().(string))
	})
	c := Consumer{Root: root, Objects: Store{Client: client}, Buckets: BucketPair{"west": "example-west", "east": "example-east"}}
	if err := c.Marks(t.Context()); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, filepath.Join(base, "withdrawn"), true)
	if err := os.RemoveAll(base); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, filepath.Join(repoDir, "withdrawn", lifecycleGeneration), true)

	next.Store(lifecycleOtherGeneration)
	if err := c.Marks(t.Context()); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, filepath.Join(repoDir, "withdrawn", lifecycleGeneration), true)
	lifecycleExists(t, filepath.Join(repoDir, "withdrawn", lifecycleOtherGeneration), true)
	lifecycleExists(t, filepath.Join(repoDir, "bases", lifecycleOtherGeneration), false)
}
