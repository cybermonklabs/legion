package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestRetireIndexAndGCRecordTheQueueAndLastHolderTimes(t *testing.T) {
	bin := t.TempDir()
	driver := `#!/bin/sh
case "$*" in
  'base engine-id')
    printf '%s\n' '{"engine":{},"hash":"44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a"}'
    ;;
  'status --json')
    printf '{"indexPath":"%s","mode":"shared","state":"ready"}\n' "$R8_TEST_INDEX"
    ;;
  'retirement-verifier --native-root-fd 3')
    IFS= read -r request
    cd -P "/proc/$$/fd/3" || exit 11
    [ "$PWD/.codegraph" = "$R8_TEST_INDEX" ] || exit 13
    printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"unknown"}\n' "$R8_TEST_INDEX"
    ;;
  *) exit 12 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "codegraph"), []byte(driver), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CODEGRAPH_DIR", "")
	for _, name := range []string{"direct", "collector-after-close"} {
		t.Run(name, func(t *testing.T) {
			checkout, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), "git", "-C", checkout, "init", "--quiet")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git init: %v\n%s", err, out)
			}
			store := t.TempDir()
			index := filepath.Join(checkout, ".codegraph")
			t.Setenv("R8_TEST_INDEX", index)
			if err := os.Mkdir(index, 0700); err != nil {
				t.Fatal(err)
			}
			database := filepath.Join(index, "codegraph.db")
			if err := os.WriteFile(database, []byte("legacy index"), 0600); err != nil {
				t.Fatal(err)
			}
			retire := []string{"retire-index", "--checkout", checkout, "--store", store}
			collect := []string{"gc", "--store", store}
			pending := filepath.Join(store, "pending-index-deletions", fmt.Sprintf("%x.json", sha256.Sum256([]byte(checkout))))
			type receiptTimes struct {
				QueuedAt time.Time `json:"queuedAt"`
				Holders  map[string]struct {
					ObservedAt time.Time `json:"observedAt"`
				} `json:"holders"`
			}
			readReceipt := func() receiptTimes {
				t.Helper()
				body, err := os.ReadFile(pending)
				if err != nil {
					t.Fatal(err)
				}
				var times receiptTimes
				if err := json.Unmarshal(body, &times); err != nil {
					t.Fatal(err)
				}
				return times
			}
			invoke := func(args []string) {
				t.Helper()
				var diag bytes.Buffer
				if err := run(t.Context(), args, io.Discard, &diag); err != nil {
					t.Fatalf("%v: %v\n%s", args, err, &diag)
				}
			}
			within := func(at, from, to time.Time) bool { return !at.Before(from) && !at.After(to) }
			before := time.Now()
			if name == "collector-after-close" {
				reader, err := os.OpenFile(filepath.Join(index, "codegraph.db.flock"), os.O_CREATE|os.O_RDONLY, 0600)
				if err != nil {
					t.Fatal(err)
				}
				defer reader.Close()
				if err := syscall.Flock(int(reader.Fd()), syscall.LOCK_SH); err != nil {
					t.Fatal(err)
				}
				invoke(retire)
				collected := time.Now()
				invoke(collect)
				held := readReceipt()
				if !within(held.QueuedAt, before, collected) || !within(held.Holders[".codegraph"].ObservedAt, collected, time.Now()) {
					t.Fatalf("a collection under the reader left %+v, want the queue time of the enqueue and the holder time of the collection", held)
				}
				if err := reader.Close(); err != nil {
					t.Fatal(err)
				}
			} else {
				invoke(retire)
			}
			first := readReceipt()
			if !within(first.QueuedAt, before, time.Now()) || name == "direct" && !first.Holders[".codegraph"].ObservedAt.IsZero() {
				t.Fatalf("%s left %+v, want the queue time of the command and no holder", name, first)
			}
			invoke(collect)
			if again := readReceipt(); !again.QueuedAt.Equal(first.QueuedAt) || !again.Holders[".codegraph"].ObservedAt.Equal(first.Holders[".codegraph"].ObservedAt) {
				t.Fatalf("a collection with no holder changed the stored times: first %+v, now %+v", first, again)
			}
			if body, err := os.ReadFile(database); err != nil || string(body) != "legacy index" {
				t.Fatalf("UNKNOWN verifier result changed the legacy database: %q, %v", body, err)
			}
		})
	}
}

func TestPrepareRefusesEngineEntryOriginsBeforeRefresh(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/computeMetadata/v1/instance/zone" {
			w.Header().Set("Metadata-Flavor", "Google")
			_, _ = io.WriteString(w, "projects/1/zones/us-west1-a")
			return
		}
		requests.Add(1)
		west := r.URL.Path == "/storage/v1/b/example-west/o/v1/sources.json"
		central := r.URL.Path == "/storage/v1/b/example-central/o/v1/sources.json"
		if r.Method != http.MethodGet || (!west && !central) || r.URL.Query().Get("alt") != "media" {
			t.Errorf("unexpected Storage request %s %s", r.Method, r.URL.RequestURI())
			http.Error(w, "unexpected Storage request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Goog-Generation", "1")
		_, _ = io.WriteString(w, `{"revision":1,"sources":[]}`)
	}))
	t.Cleanup(server.Close)
	t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
	t.Setenv("GCE_METADATA_HOST", server.Listener.Addr().String())
	t.Setenv("CODEGRAPH_BASES_BUCKETS", "us-west1=example-west,us-central1=example-central")
	t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", filepath.Join(t.TempDir(), "absent.json"))
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

	bin := t.TempDir()
	const engine = `{"engine":{},"hash":"44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a"}`
	driver := "#!/bin/sh\n[ \"$*\" = 'base engine-id' ] || exit 64\nprintf '%s\\n' '" + engine + "'\n"
	if err := os.WriteFile(filepath.Join(bin, "codegraph"), []byte(driver), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	prepare := func(t *testing.T, origin string) (int32, error) {
		t.Helper()
		checkout := t.TempDir()
		for _, args := range [][]string{{"init", "--quiet"}, {"remote", "add", "origin", origin}} {
			cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", checkout}, args...)...)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v: %s", args, err, out)
			}
		}
		before := requests.Load()
		err := run(t.Context(), []string{"prepare", "--checkout", checkout, "--store", t.TempDir()}, io.Discard, io.Discard)
		return requests.Load() - before, err
	}
	for _, name := range []string{"marks-read", "marks-read.lock", "rebuild.lock", "build.lock"} {
		for _, host := range []string{name, strings.ToUpper(name)} {
			t.Run(host, func(t *testing.T) {
				reads, err := prepare(t, "https://"+host+"/owner/widget.git")
				if err == nil || !strings.Contains(err.Error(), `reserved repository host "`+name+`"`) || reads != 0 {
					t.Fatalf("prepare for %q: err=%v, bucket requests=%d, want reserved-host refusal before refresh", host, err, reads)
				}
			})
		}
	}
	t.Run("ordinary", func(t *testing.T) {
		reads, err := prepare(t, "https://mirror.lock/owner/widget.git")
		if err == nil || err.Error() != "unlisted: mirror.lock/owner/widget" || reads != 1 {
			t.Fatalf("prepare for ordinary unlisted origin: err=%v, bucket requests=%d, want one source-list read", err, reads)
		}
	})
	t.Run("scp", func(t *testing.T) {
		reads, err := prepare(t, "git@build.lock:owner/widget.git")
		if err == nil || !strings.Contains(err.Error(), `reserved repository host "build.lock"`) || reads != 0 {
			t.Fatalf("prepare for scp origin: err=%v, bucket requests=%d, want reserved-host refusal before refresh", err, reads)
		}
	})
	t.Run("scp-bracketed", func(t *testing.T) {
		reads, err := prepare(t, "git@[BUILD.LOCK]:owner/widget.git")
		if err == nil || !strings.Contains(err.Error(), `reserved repository host "build.lock"`) || reads != 0 {
			t.Fatalf("prepare for bracketed scp origin: err=%v, bucket requests=%d, want reserved-host refusal before refresh", err, reads)
		}
	})
	for _, tc := range []struct{ name, origin string }{
		{"local-path", "build.lock/widget.git"},
		{"local-path-with-colon", "build.lock/subdir:owner/widget.git"},
		{"remote-helper", "build.lock::owner/widget.git"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads, err := prepare(t, tc.origin)
			if err == nil || err.Error() != "unlisted" || reads != 1 {
				t.Fatalf("prepare for ordinary origin %q: err=%v, bucket requests=%d, want one source-list read", tc.origin, err, reads)
			}
		})
	}
}

func TestTestCommandsRefuseProductionBeforeOperating(t *testing.T) {
	const testPair = "west=example-bases-test,central=example-bases-test-central"
	const prodPair = "west=example-bases-prod,central=example-bases-prod-central"
	const generation = "00000000-0000-4000-8000-000000000001"
	commands := [][]string{
		{"guard", "--test"},
		{"publish", "--test", "--list", "source-list.json"},
		{"publish", "--test", "--engine-store", "/example", "--generation", generation, "--engine-row", "engine-row.json"},
		{"publish", "--test", "--withdraw", generation},
		{"fetch", "--test", "--repo", "github.com/example/widget", "--engine", strings.Repeat("a", 64), "--generation", generation, "--store", t.TempDir()},
	}
	for _, tc := range []struct {
		name, target, test, prod string
		marker                   string
		readCount                int32
		want                     string
	}{
		{"production not configured as test", prodPair, testPair, prodPair, "test", 0, "outside the configured test pair"},
		{"overlapping pairs", testPair, testPair, testPair, "test", 0, "overlap"},
		{"misconfigured production target", prodPair, prodPair, testPair, "production", 1, `has role "production"`},
		{"missing role marker", testPair, testPair, prodPair, "", 1, "test role"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads, operations atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/v1/bucket-role.json") {
					operations.Add(1)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				reads.Add(1)
				w.Header().Set("Content-Type", "application/json")
				if tc.marker == "" {
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `{"error":{"message":"not found","code":404}}`)
					return
				}
				_, _ = io.WriteString(w, `{"role":"`+tc.marker+`"}`)
			}))
			defer server.Close()
			t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
			for _, command := range commands {
				args := append(command[:len(command):len(command)], "--buckets", tc.target, "--test-buckets", tc.test, "--production-buckets", tc.prod)
				if err := run(t.Context(), args, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("%v returned %v, expected %q", command, err, tc.want)
				}
			}
			if got, expected := reads.Load(), tc.readCount*int32(len(commands)); got != expected || operations.Load() != 0 {
				t.Fatalf("got %d marker reads and %d other calls, wanted %d marker reads only", got, operations.Load(), expected)
			}
		})
	}
}

func TestEngineRowOnlyAllowedForTestSeeds(t *testing.T) {
	const generation = "00000000-0000-4000-8000-000000000001"
	var operations atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		operations.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(server.Close)
	t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--engine-store", "/example", "--generation", generation}, "--test is required"},
		{[]string{"--test", "--list", "sources.json"}, "choose one of"},
		{[]string{"--test", "--withdraw", generation}, "choose one of"},
	} {
		command := append([]string{"publish", "--engine-row", "engine-row.json"}, tc.args...)
		if err := run(t.Context(), command, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v returned %v, expected %q", command, err, tc.want)
		}
	}
	if got := operations.Load(); got != 0 {
		t.Fatalf("refused commands made %d Storage requests", got)
	}
}

func TestGuardChecksBothTestMarkers(t *testing.T) {
	var reads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/v1/bucket-role.json") {
			t.Errorf("unexpected method/path %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		reads.Add(1)
		_, _ = io.WriteString(w, `{"role":"test"}`)
	}))
	defer server.Close()
	t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
	buckets := []string{"--buckets", "w=example-bases-test,c=example-bases-test-central", "--test-buckets", "w=example-bases-test,c=example-bases-test-central", "--production-buckets", "w=example-bases-prod,c=example-bases-prod-central"}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"explicit test flag", []string{"guard", "--test"}},
		{"plain guard", []string{"guard"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := reads.Load()
			err := run(t.Context(), append(tc.args, buckets...), io.Discard, io.Discard)
			if got := reads.Load() - before; err != nil || got != 2 {
				t.Fatalf("test pair guard: %v (%d marker reads)", err, got)
			}
		})
	}
}

func TestSourcesPrintBindsTheConfiguredPair(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/v1/sources.json") {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		requests.Add(1)
		w.Header().Set("X-Goog-Generation", "1")
		_, _ = io.WriteString(w, `{"revision":15,"sources":[{"repo":"github.com/example/widget","repositoryId":123456789,"defaultBranch":"main"}]}`)
	}))
	t.Cleanup(server.Close)
	t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
	var output bytes.Buffer
	args := []string{"sources", "--print", "--buckets", "west=example-bases-test,central=example-bases-test-central"}
	if err := run(t.Context(), args, &output, io.Discard); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Revision int64             `json:"revision"`
		Buckets  map[string]string `json:"buckets"`
	}
	if err := json.Unmarshal(output.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"west": "example-bases-test", "central": "example-bases-test-central"}
	if got := requests.Load(); got < 1 || result.Revision != 15 || !maps.Equal(result.Buckets, want) {
		t.Fatalf("sources --print returned %s after %d storage reads, want revision 15 for %v", &output, got, want)
	}
}
