// Command s4l7harness drives a real codegraph-bases binary against a fake Cloud Storage, a fake
// metadata server and a fake engine release server, for the s4 tester surfaces of INFRA-6812.
// Tester scratch only, never merged.
//
// Rulings 102 and 145: every repository, path and value here is invented. The harness never
// prints a planted value itself: it prints sizes, digests, booleans and base64 of stored objects,
// so a planted value found as plain text in the pod log came from the binary under test.
package main

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"hash/crc32"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"google.golang.org/api/option"
)

const (
	repo               = "github.com/example/widget"
	repoID       int64 = 123456789
	west               = "example-bases-west"
	central            = "example-bases-central"
	prodWest           = "example-prod-west"
	prodCentral        = "example-prod-central"
	sourceBucket       = "example-source"
	engineJSON         = `{"cli":"1.0.0","extraction":9,"schema":8,"search":1,"resolutionInputs":3,"overlay":2,"ambiguousNameCeiling":64,"parseTimeoutMs":1000,"valueReferences":true}`
	release            = "v99-fixture"
	runID              = "00000000-0000-4000-8000-000000000031"
	podUID             = "5a16a63c-aea1-4da0-92ae-1beaaeda77e1"
	olderGen           = "00000000-0000-4000-8000-000000000002"
	withdrawnGen       = "00000000-0000-4000-8000-000000000003"
	fixtureGen1        = "00000000-0000-4000-8000-000000000011"
	fixtureGen2        = "00000000-0000-4000-8000-000000000012"
	emptyDigest        = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

	// Planted values (ruling 145 surfaces). The harness prints none of them.
	plantedPath   = "planted-private-path/src/secret-file.ts"
	plantedDigits = "98765432109876543210987654321"
	plantedStderr = "fatal: could not parse planted-private-path/src/secret-file.ts: unexpected token\n"
)

var planted = []string{plantedPath, plantedDigits, plantedStderr}

func main() {
	bin := flag.String("bin", "", "codegraph-bases binary under test")
	scenario := flag.String("scenario", "", "scenario name")
	flag.Parse()
	if err := runScenario(*scenario, *bin); err != nil {
		fmt.Printf("S4T HARNESS-ERROR scenario=%s: %v\n", *scenario, err)
		os.Exit(1)
	}
}

// ---------------------------------------------------------------------------------------------
// Fake Cloud Storage (JSON API), after publicationStorage in builder/publish_storage_test.go.

type objKey struct{ bucket, name string }

type storedObject struct {
	generation int64
	created    time.Time
	body       []byte
}

type fakeStorage struct {
	mu         sync.Mutex
	sequence   int64
	objects    map[objKey]storedObject
	requests   int
	writes     []string
	mediaReads map[objKey]int
	// events, when set, is a file that gets one line per object write and delete, in order. The
	// fixture engine appends its own start lines to the same file (surface 10's order check).
	events string
}

func newFakeStorage() *fakeStorage {
	return &fakeStorage{objects: make(map[objKey]storedObject), mediaReads: make(map[objKey]int)}
}

func (f *fakeStorage) serve(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.EscapedPath(), "/upload")
	bucket, objectPath, _ := strings.Cut(strings.TrimPrefix(path, "/storage/v1/b/"), "/")
	name, err := url.PathUnescape(strings.TrimPrefix(objectPath, "o/"))
	if err != nil {
		storageError(w, http.StatusBadRequest)
		return
	}
	query := r.URL.Query()
	var body []byte
	if r.Method == http.MethodPost {
		name, body, err = readUpload(r)
		if err != nil {
			storageError(w, http.StatusBadRequest)
			return
		}
	}
	key := objKey{bucket, name}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++
	obj, exists := f.objects[key]
	switch r.Method {
	case http.MethodPost:
		if query.Has("ifGenerationMatch") && query.Get("ifGenerationMatch") != strconv.FormatInt(obj.generation, 10) {
			storageError(w, http.StatusPreconditionFailed)
			return
		}
		f.writes = append(f.writes, "write "+bucket+"/"+name)
		writeJSON(w, objectAttrs(key, f.putLocked(key, body)))
	case http.MethodGet:
		if objectPath == "o" {
			items := []map[string]string{}
			for _, k := range sortedKeys(f.objects) {
				if k.bucket == bucket && strings.HasPrefix(k.name, query.Get("prefix")) {
					items = append(items, objectAttrs(k, f.objects[k]))
				}
			}
			writeJSON(w, map[string]any{"items": items})
			return
		}
		if !exists || query.Has("generation") && query.Get("generation") != strconv.FormatInt(obj.generation, 10) {
			storageError(w, http.StatusNotFound)
			return
		}
		if query.Get("alt") == "media" {
			f.mediaReads[key]++
			w.Header().Set("X-Goog-Generation", strconv.FormatInt(obj.generation, 10))
			w.Header().Set("Content-Length", strconv.Itoa(len(obj.body)))
			_, _ = w.Write(obj.body)
			return
		}
		writeJSON(w, objectAttrs(key, obj))
	case http.MethodDelete:
		if !exists {
			storageError(w, http.StatusNotFound)
			return
		}
		if query.Has("ifGenerationMatch") && query.Get("ifGenerationMatch") != strconv.FormatInt(obj.generation, 10) {
			storageError(w, http.StatusPreconditionFailed)
			return
		}
		if query.Has("generation") && query.Get("generation") != strconv.FormatInt(obj.generation, 10) {
			storageError(w, http.StatusNotFound)
			return
		}
		f.writes = append(f.writes, "delete "+bucket+"/"+name)
		f.eventLocked(fmt.Sprintf("store-delete %s/%s ns=%d", bucket, name, time.Now().UnixNano()))
		delete(f.objects, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		storageError(w, http.StatusBadRequest)
	}
}

func sortedKeys(objects map[objKey]storedObject) []objKey {
	keys := slices.Collect(maps.Keys(objects))
	slices.SortFunc(keys, func(a, b objKey) int {
		if c := strings.Compare(a.bucket, b.bucket); c != 0 {
			return c
		}
		return strings.Compare(a.name, b.name)
	})
	return keys
}

func storageError(w http.ResponseWriter, status int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"error":{"code":%d,"message":%q}}`, status, http.StatusText(status))
}

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func objectAttrs(key objKey, obj storedObject) map[string]string {
	return map[string]string{
		"name": key.name, "bucket": key.bucket, "generation": strconv.FormatInt(obj.generation, 10),
		"size": strconv.Itoa(len(obj.body)), "crc32c": crcOf(obj.body),
		"timeCreated": obj.created.Format(time.RFC3339Nano), "updated": obj.created.Format(time.RFC3339Nano),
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
		Name   string `json:"name"`
		CRC32C string `json:"crc32c"`
	}
	if err := json.NewDecoder(metadata).Decode(&attrs); err != nil {
		return "", nil, err
	}
	media, err := parts.NextPart()
	if err != nil {
		return "", nil, err
	}
	body, err := io.ReadAll(io.LimitReader(media, 8<<20))
	if err == nil && strings.Contains(attrs.Name, "/generations/") && attrs.CRC32C != crcOf(body) {
		err = fmt.Errorf("missing or mismatched upload CRC32C for %s", attrs.Name)
	}
	return attrs.Name, body, err
}

func crcOf(body []byte) string {
	var crc [4]byte
	binary.BigEndian.PutUint32(crc[:], crc32.Checksum(body, crc32.MakeTable(crc32.Castagnoli)))
	return base64.StdEncoding.EncodeToString(crc[:])
}

func (f *fakeStorage) putLocked(key objKey, body []byte) storedObject {
	f.sequence++
	obj := storedObject{generation: f.sequence, created: time.Now().UTC(), body: body}
	f.objects[key] = obj
	f.eventLocked(fmt.Sprintf("store-write %s/%s gen=%d ns=%d", key.bucket, key.name, obj.generation, obj.created.UnixNano()))
	return obj
}

func (f *fakeStorage) eventLocked(line string) {
	if f.events == "" {
		return
	}
	file, err := os.OpenFile(f.events, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		panic(err)
	}
	defer file.Close()
	if _, err := io.WriteString(file, line+"\n"); err != nil {
		panic(err)
	}
}

func (f *fakeStorage) put(bucket, name string, body []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.putLocked(objKey{bucket, name}, body)
}

func (f *fakeStorage) get(bucket, name string) (storedObject, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	obj, ok := f.objects[objKey{bucket, name}]
	return obj, ok
}

func (f *fakeStorage) remove(bucket, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.objects, objKey{bucket, name})
}

// mark starts a new request window and returns the request count and write log length at its start.
func (f *fakeStorage) mark() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests, len(f.writes)
}

func (f *fakeStorage) since(requests, writes int) (int, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests - requests, slices.Clone(f.writes[writes:])
}

// ---------------------------------------------------------------------------------------------
// Harness state.

type harness struct {
	bin, work, job  string
	pod             string
	extraEnv        []string
	events          string
	failMark        string
	fetchLog        string
	gh              *githubFixture
	fake            *fakeStorage
	server          *httptest.Server
	store           codegraphbases.Store
	engine          codegraphbases.Engine
	archive         []byte
	releaseRequests atomic.Int32
	origin          string
	first, commit   string
	firstTree, tree string
	latest          string
	latestTree      string
	bundle          []byte
	rec, bstdout    string
	bstderr         string
}

func newHarness(bin, job string) (*harness, error) {
	work, err := os.MkdirTemp("", "s4l7-")
	if err != nil {
		return nil, err
	}
	h := &harness{bin: bin, work: work, job: job, pod: podUID, fake: newFakeStorage()}
	h.rec, h.bstdout, h.bstderr = filepath.Join(work, "engine.rec"), filepath.Join(work, "builder.stdout"), filepath.Join(work, "builder.stderr")
	h.events, h.failMark = filepath.Join(work, "events.log"), filepath.Join(work, "engine-fail")
	h.fake.events = h.events
	h.server = httptest.NewServer(http.HandlerFunc(h.serve))
	client, err := codegraphbases.NewClient(context.Background(), option.WithEndpoint(h.server.URL+"/storage/v1/"), option.WithoutAuthentication())
	if err != nil {
		return nil, err
	}
	h.store = codegraphbases.Store{Client: client, Now: func() time.Time { return time.Now().UTC() }}
	hash, err := codegraphbases.ManifestEngineHash(json.RawMessage(engineJSON))
	if err != nil {
		return nil, err
	}
	h.engine = codegraphbases.Engine{Hash: hash, Release: release,
		Settings: map[string]string{"CODEGRAPH_PARSE_TIMEOUT_MS": "1000", "CODEGRAPH_VALUE_REFS": "1"}}
	if err := h.makeSource(); err != nil {
		return nil, fmt.Errorf("source fixture: %w", err)
	}
	return h, nil
}

func (h *harness) close() {
	h.server.Close()
	if h.gh != nil {
		h.gh.proxy.Close()
		h.gh.api.Close()
	}
	_ = os.RemoveAll(h.work)
}

func (h *harness) serve(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasPrefix(r.URL.Path, "/computeMetadata/v1/"):
		w.Header().Set("Metadata-Flavor", "Google")
		switch strings.TrimPrefix(r.URL.Path, "/computeMetadata/v1/") {
		case "instance/attributes/cluster-name":
			_, _ = io.WriteString(w, "us-west1")
		case "instance/zone":
			_, _ = io.WriteString(w, "projects/123/zones/us-west1-b")
		case "instance/service-accounts/default/email":
			_, _ = io.WriteString(w, "builder@example.invalid")
		default:
			http.NotFound(w, r)
		}
	case strings.HasPrefix(r.URL.Path, "/release/"):
		h.releaseRequests.Add(1)
		switch r.URL.Path {
		case "/release/" + release + "/codegraph-linux-x64.tar.gz":
			_, _ = w.Write(h.archive)
		case "/release/" + release + "/SHA256SUMS":
			_, _ = fmt.Fprintf(w, "%s  codegraph-linux-arm64.tar.gz\n%x  codegraph-linux-x64.tar.gz\n", strings.Repeat("0", 64), sha256.Sum256(h.archive))
		default:
			http.NotFound(w, r)
		}
	default:
		h.fake.serve(w, r)
	}
}

func gitRun(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "LC_ALL=C"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

// makeSource is sourceFixture of builder/source_test.go: three commits on main, the second also
// on branch requested, and a bundle of refs/heads/requested.
func (h *harness) makeSource() error {
	h.origin = filepath.Join(h.work, "origin")
	if err := os.MkdirAll(h.origin, 0700); err != nil {
		return err
	}
	steps := [][]string{{"init", "-q", "-b", "main"}, {"config", "user.name", "Source Fixture"}, {"config", "user.email", "fixture@example.com"}}
	for _, step := range steps {
		if _, err := gitRun(h.origin, step...); err != nil {
			return err
		}
	}
	commit := func(body string) (string, error) {
		if err := os.WriteFile(filepath.Join(h.origin, "tracked"), []byte(body), 0600); err != nil {
			return "", err
		}
		if _, err := gitRun(h.origin, "add", "tracked"); err != nil {
			return "", err
		}
		if _, err := gitRun(h.origin, "commit", "-qm", body); err != nil {
			return "", err
		}
		return gitRun(h.origin, "rev-parse", "HEAD")
	}
	var err error
	if h.first, err = commit("initial\n"); err != nil {
		return err
	}
	if h.commit, err = commit("requested\n"); err != nil {
		return err
	}
	if _, err := gitRun(h.origin, "branch", "requested", h.commit); err != nil {
		return err
	}
	if h.latest, err = commit("latest\n"); err != nil {
		return err
	}
	if h.latestTree, err = gitRun(h.origin, "rev-parse", h.latest+"^{tree}"); err != nil {
		return err
	}
	if h.firstTree, err = gitRun(h.origin, "rev-parse", h.first+"^{tree}"); err != nil {
		return err
	}
	if h.tree, err = gitRun(h.origin, "rev-parse", h.commit+"^{tree}"); err != nil {
		return err
	}
	bundle := filepath.Join(h.work, "source.bundle")
	if _, err := gitRun(h.origin, "bundle", "create", bundle, "refs/heads/requested"); err != nil {
		return err
	}
	h.bundle, err = os.ReadFile(bundle)
	return err
}

func bundleObject() string {
	return "acceptance/" + runID + "/v1/" + repo + "/repositories/" + strconv.FormatInt(repoID, 10) + "/source.bundle"
}

func (h *harness) indexName() string {
	name, err := codegraphbases.IndexObjectName(repo, repoID, h.engine.Hash)
	if err != nil {
		panic(err)
	}
	return name
}

func (h *harness) markTest(buckets ...string) {
	for _, bucket := range buckets {
		h.fake.put(bucket, "v1/bucket-role.json", []byte(`{"role":"test"}`))
	}
}

func (h *harness) initIndex(buckets ...string) error {
	for _, bucket := range buckets {
		if err := h.store.InitializeIndex(context.Background(), bucket, repo, repoID, h.engine); err != nil {
			return fmt.Errorf("initialize index in %s: %w", bucket, err)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------------------------
// Fixture engine.

type engineParams struct {
	mode       string // ok, stderr-fail, invariant, abort134
	tree       string // tree the sealed manifest names (mode ok)
	writeBytes string // value of a write_bytes record on stderr (mode ok), or ""
	invariant  string // invariant string (mode invariant)
}

// engineScript is the release bundle's Node runtime: bin/codegraph execs it as
// `node <bundle dir> base <verb> ...`. It records each invocation's arguments and environment in
// h.rec, and whether the builder's stderr already held the memory bound line when it started.
// It appends a start line to the storage event file first, so that surface 10 can order the
// engine's start against the target record's creation. Mode target (surface 10) records the
// commit argument and the checkout's HEAD, fails while h.failMark exists, and seals the tree of
// the commit argument.
func (h *harness) engineScript(p engineParams) string {
	script := `#!/bin/sh
set -u
rec='@REC@'
shift
verb=${2:-}
printf 'engine %s ns=%s\n' "$verb" "$(date +%s%N)" >> '@EVENTS@'
{
  printf 'invocation %s\n' "$verb"
  env | LC_ALL=C sort
  if grep -q '^codegraph memory bound: ' '@BSTDERR@' 2>/dev/null; then echo 'bound-line-before-engine=yes'; else echo 'bound-line-before-engine=no'; fi
  printf 'args'; for a in "$@"; do printf ' %s' "$a"; done; printf '\n'
  echo end
} >> "$rec"
if [ "$verb" = engine-id ]; then
  printf '%s\n' '{"hash":"@HASH@"}'
  exit 0
fi
case '@MODE@' in
stderr-fail) printf '@STDERR@' >&2; exit 1;;
invariant) printf '{"invariant":"%s"}\n' '@INVARIANT@'; exit 4;;
abort134) exit 134;;
target)
  clone=$(sed -n 's/.*"sourceClone":"\([^"]*\)".*/\1/p' "$CODEGRAPH_SHARED_CONFIG")
  printf 'target-build %s %s %s\n' "$verb" "$6" "$(git -C "$clone" rev-parse HEAD)" >> "$rec"
  if [ -e '@FAILMARK@' ]; then printf 'fixture engine: injected build failure\n' >&2; exit 1; fi;;
esac
repo=$4
gen=$8
if [ "$verb" = build ]; then commit=$6; parent=null; else commit='@COMMIT@'; parent="\"$6\""; fi
tree='@TREE@'
if [ "$tree" = from-clone ]; then tree=$(git -C "$clone" rev-parse "$commit^{tree}"); fi
if [ -n "${CODEGRAPH_TRACE_SHARED_PHASES:-}" ]; then
  printf '%s\n' '{"event":"start","phase":"parse","wallMs":0}' '{"phase":"parse","wallMs":5}' >> "$CODEGRAPH_TRACE_SHARED_PHASES"
fi
if [ -n "${CODEGRAPH_TRACE_PARSE:-}" ]; then
  printf 'Zcodegraph-parse-complete 0 @EMPTY@\n' | tr Z '\000' > "$CODEGRAPH_TRACE_PARSE"
fi
store=$(sed -n 's/.*"store":"\([^"]*\)".*/\1/p' "$CODEGRAPH_SHARED_CONFIG")
dir="$store/$repo/bases/$gen"
mkdir -p "$dir"
printf 'sealed data\n' > "$dir/codegraph.db"
chmod 400 "$dir/codegraph.db"
: > "$dir/lease"
printf '{"repo":"%s","repositoryId":@ID@,"generation":"%s","parent":%s,"commit":"%s","tree":"%s","engine":@ENGINE@,"extractionInputs":[],"resolutionInputs":[],"files":[]}\n' "$repo" "$gen" "$parent" "$commit" "$tree" > "$dir/manifest.json"
cat "$dir/manifest.json"
if [ -n '@WRITEBYTES@' ]; then printf '{"write_bytes":%s}\n' '@WRITEBYTES@' >&2; fi
exit 0
`
	stderrFormat := strings.ReplaceAll(plantedStderr, "\n", `\n`)
	return strings.NewReplacer(
		"@REC@", h.rec, "@BSTDERR@", h.bstderr, "@HASH@", h.engine.Hash, "@MODE@", p.mode,
		"@STDERR@", stderrFormat, "@INVARIANT@", p.invariant, "@COMMIT@", h.commit, "@EMPTY@", emptyDigest,
		"@ID@", strconv.FormatInt(repoID, 10), "@ENGINE@", engineJSON, "@TREE@", p.tree, "@WRITEBYTES@", p.writeBytes,
		"@EVENTS@", h.events, "@FAILMARK@", h.failMark,
	).Replace(script)
}

func releaseArchive(runtime string) ([]byte, error) {
	var compressed bytes.Buffer
	zw := gzip.NewWriter(&compressed)
	tw := tar.NewWriter(zw)
	items := []struct {
		name, data string
		mode       int64
	}{
		{"codegraph-linux-x64/bin/codegraph", "#!/bin/sh\nbase=$(cd \"$(dirname \"$0\")/..\" && pwd)\nexec \"$base/node\" \"$base\" \"$@\"\n", 0755},
		{"codegraph-linux-x64/node", runtime, 0755},
		{"codegraph-linux-x64/lib/fixture-data", "used by the fixture runtime", 0644},
	}
	for _, item := range items {
		if err := tw.WriteHeader(&tar.Header{Name: item.name, Mode: item.mode, Size: int64(len(item.data)), Typeflag: tar.TypeReg}); err != nil {
			return nil, err
		}
		if _, err := tw.Write([]byte(item.data)); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return compressed.Bytes(), nil
}

func (h *harness) setEngine(p engineParams) error {
	archive, err := releaseArchive(h.engineScript(p))
	h.archive = archive
	return err
}

// ---------------------------------------------------------------------------------------------
// Builder requests and runs.

func (h *harness) request(kind string) map[string]any {
	buckets := map[string]string{"us-west1": west, "us-central1": central}
	req := map[string]any{
		"repo": repo, "repositoryId": repoID, "attempt": 1, "engine": h.engine,
		"sources": map[string]any{"revision": 1, "sources": []any{
			map[string]any{"repo": repo, "repositoryId": repoID, "defaultBranch": "main"},
		}},
		"buckets": buckets, "test": true, "testBuckets": buckets,
		"productionBuckets": map[string]string{"us-west1": prodWest, "us-central1": prodCentral},
		"defaultBranch":     "main", "run": runID,
	}
	switch kind {
	case "full", "update":
		req["commit"], req["runSequence"] = h.commit, 1
		req["archiveSHA256"] = fmt.Sprintf("%x", sha256.Sum256(h.archive))
		req["releaseBaseURL"] = h.server.URL + "/release/"
		req["bundle"] = map[string]any{"bucket": sourceBucket, "object": bundleObject(), "repositoryId": repoID}
	case "withdraw":
		req["withdrawGeneration"] = withdrawnGen
	}
	return req
}

func (h *harness) writeRequest(req map[string]any) (string, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return "", err
	}
	path := filepath.Join(h.work, "request.json")
	return path, os.WriteFile(path, body, 0600)
}

// runBinary runs the binary under test with the fake endpoints. Its stdout and stderr go to
// files first (so that the fixture engine can read the builder's stderr as it was when the
// engine started), then whole and unchanged to this process's stdout and stderr, that is the
// pod log, between marker lines.
func (h *harness) runBinary(args ...string) (int, error) {
	stdout, err := os.Create(h.bstdout)
	if err != nil {
		return 0, err
	}
	defer stdout.Close()
	stderr, err := os.Create(h.bstderr)
	if err != nil {
		return 0, err
	}
	defer stderr.Close()
	cmd := exec.Command(h.bin, args...)
	cmd.Env = append(os.Environ(),
		"STORAGE_EMULATOR_HOST="+h.server.URL, "GCE_METADATA_HOST="+strings.TrimPrefix(h.server.URL, "http://"),
		"POD_JOB_NAME="+h.job, "POD_NAMESPACE=builds", "POD_SERVICE_ACCOUNT=example-builder", "POD_UID="+h.pod,
		"CODEGRAPH_BASES_FAULT=")
	// Surface 10's transport seams (the Git wrapper's PATH, the GitHub proxy and its CA); a later
	// duplicate key wins in os/exec.
	cmd.Env = append(cmd.Env, h.extraEnv...)
	cmd.Dir = h.work
	cmd.Stdout, cmd.Stderr = stdout, stderr
	fmt.Printf("S4T RUN %s\n", strings.Join(args[:min(len(args), 2)], " "))
	runErr := cmd.Run()
	code := 0
	var exit *exec.ExitError
	if errors.As(runErr, &exit) {
		code = exit.ExitCode()
	} else if runErr != nil {
		return 0, runErr
	}
	for _, stream := range []struct {
		label, path string
		to          *os.File
	}{{"stderr", h.bstderr, os.Stderr}, {"stdout", h.bstdout, os.Stdout}} {
		body, err := os.ReadFile(stream.path)
		if err != nil {
			return code, err
		}
		fmt.Fprintf(stream.to, "S4T BINARY-%s BEGIN (%d bytes)\n", strings.ToUpper(stream.label), len(body))
		_, _ = stream.to.Write(body)
		if len(body) > 0 && body[len(body)-1] != '\n' {
			fmt.Fprintln(stream.to)
		}
		fmt.Fprintf(stream.to, "S4T BINARY-%s END\n", strings.ToUpper(stream.label))
		fmt.Printf("S4T BINARY-%s planted=%v\n", strings.ToUpper(stream.label), containsPlanted(body))
	}
	fmt.Printf("S4T EXIT %d\n", code)
	return code, nil
}

func containsPlanted(body []byte) bool {
	for _, value := range planted {
		if bytes.Contains(body, []byte(value)) {
			return true
		}
	}
	return false
}

// report prints the engine record, the fake servers' counters and every stored object: name,
// size, SHA-256 and whether it holds a planted value, with base64 of each run object and index.
func (h *harness) report(requestsAt, writesAt int) {
	if rec, err := os.ReadFile(h.rec); err == nil {
		fmt.Printf("S4T ENGINE-RECORD BEGIN planted=%v\n", containsPlanted(rec))
		for line := range strings.SplitSeq(strings.TrimSpace(string(rec)), "\n") {
			if strings.HasPrefix(line, "invocation ") || strings.HasPrefix(line, "args") || strings.HasPrefix(line, "bound-line") ||
				strings.HasPrefix(line, "NODE_OPTIONS=") || strings.HasPrefix(line, "CODEGRAPH_") || strings.HasPrefix(line, "PATH=") || line == "end" ||
				strings.HasPrefix(line, "target-build ") {
				fmt.Println("S4T REC " + line)
			}
		}
		fmt.Println("S4T ENGINE-RECORD END")
	} else {
		fmt.Printf("S4T ENGINE-RECORD none (%v)\n", errors.Is(err, os.ErrNotExist))
	}
	requests, writes := h.fake.since(requestsAt, writesAt)
	fmt.Printf("S4T COUNTS release-requests=%d storage-requests-during-run=%d writes-during-run=%d bundle-media-reads=%d\n",
		h.releaseRequests.Load(), requests, len(writes), h.fake.mediaReads[objKey{sourceBucket, bundleObject()}])
	for _, write := range writes {
		fmt.Println("S4T WRITE " + write)
	}
	h.fake.mu.Lock()
	keys := sortedKeys(h.fake.objects)
	objects := maps.Clone(h.fake.objects)
	h.fake.mu.Unlock()
	scanned, holding := 0, 0
	for _, key := range keys {
		obj := objects[key]
		scanned++
		has := containsPlanted(obj.body)
		if has {
			holding++
		}
		fmt.Printf("S4T OBJ %s/%s gen=%d size=%d sha256=%x planted=%v\n", key.bucket, key.name, obj.generation, len(obj.body), sha256.Sum256(obj.body), has)
		if strings.HasPrefix(key.name, "runs/") || strings.HasSuffix(key.name, "/index.json") || strings.Contains(key.name, "/seed-receipts/") {
			fmt.Printf("S4T B64 %s/%s %s\n", key.bucket, key.name, base64.StdEncoding.EncodeToString(obj.body))
		}
		if strings.HasPrefix(key.name, "runs/") && strings.HasSuffix(key.name, "/"+h.pod+".json") {
			var result struct {
				Outcome      string                                 `json:"outcome"`
				Reason       string                                 `json:"reason"`
				Generation   string                                 `json:"generation"`
				Parent       *codegraphbases.RunParent              `json:"parent"`
				Buckets      map[string]codegraphbases.BucketResult `json:"buckets"`
				TargetCommit string                                 `json:"targetCommit"`
			}
			if err := json.Unmarshal(obj.body, &result); err != nil {
				fmt.Printf("S4T RESULT %s undecodable\n", key.bucket)
				continue
			}
			parent := "none"
			if result.Parent != nil {
				parent = result.Parent.Generation + "@" + result.Parent.Bucket
			}
			buckets, _ := json.Marshal(result.Buckets)
			fmt.Printf("S4T RESULT %s outcome=%q parent=%s generation=%s target=%s buckets=%s reason_b64=%s reason_planted=%v\n", key.bucket,
				result.Outcome, parent, result.Generation, cmp.Or(result.TargetCommit, "none"), buckets,
				base64.StdEncoding.EncodeToString([]byte(result.Reason)), containsPlanted([]byte(result.Reason)))
		}
		if strings.HasSuffix(key.name, "/index.json") {
			var index struct {
				Entries []struct {
					Generation string  `json:"generation"`
					Parent     *string `json:"parent"`
					Tree       string  `json:"tree"`
					Withdrawn  *bool   `json:"withdrawn"`
					Sequence   int64   `json:"runSequence"`
				} `json:"entries"`
				Withdrawn []string `json:"withdrawn"`
			}
			if err := json.Unmarshal(obj.body, &index); err != nil {
				fmt.Printf("S4T INDEX %s undecodable\n", key.bucket)
				continue
			}
			var entries []string
			for _, e := range index.Entries {
				p := "null"
				if e.Parent != nil {
					p = *e.Parent
				}
				w := "absent"
				if e.Withdrawn != nil {
					w = strconv.FormatBool(*e.Withdrawn)
				}
				entries = append(entries, fmt.Sprintf("%s(seq=%d,parent=%s,withdrawn=%s,tree_is_commit_tree=%v,tree_planted=%v)",
					e.Generation, e.Sequence, p, w, e.Tree == h.tree, containsPlanted([]byte(e.Tree))))
			}
			fmt.Printf("S4T INDEX %s entries=[%s] withdrawn=%v\n", key.bucket, strings.Join(entries, " "), index.Withdrawn)
		}
	}
	fmt.Printf("S4T OBJECTS scanned=%d holding-planted=%d\n", scanned, holding)
}

// buildScenario runs `build <kind>` with a fixture engine after seeding both test buckets.
func (h *harness) buildScenario(kind string, p engineParams, settings map[string]string, measurements bool) error {
	if settings != nil {
		h.engine.Settings = settings
	}
	h.markTest(west, central)
	h.fake.put(sourceBucket, bundleObject(), h.bundle)
	seedEngine := h.engine
	if _, bad := seedEngine.Settings["PATH"]; bad {
		seedEngine.Settings = map[string]string{"CODEGRAPH_PARSE_TIMEOUT_MS": "1000", "CODEGRAPH_VALUE_REFS": "1"}
	}
	if _, bad := seedEngine.Settings["NODE_OPTIONS"]; bad {
		seedEngine.Settings = map[string]string{"CODEGRAPH_PARSE_TIMEOUT_MS": "1000", "CODEGRAPH_VALUE_REFS": "1"}
	}
	for _, bucket := range []string{west, central} {
		if err := h.store.InitializeIndex(context.Background(), bucket, repo, repoID, seedEngine); err != nil {
			return fmt.Errorf("initialize index in %s: %w", bucket, err)
		}
	}
	if err := h.setEngine(p); err != nil {
		return err
	}
	path, err := h.writeRequest(h.request(kind))
	if err != nil {
		return err
	}
	args := []string{"build", kind, "--request", path}
	if measurements {
		args = append(args, "--measurements")
	}
	requests, writes := h.fake.mark()
	if _, err := h.runBinary(args...); err != nil {
		return err
	}
	h.report(requests, writes)
	return nil
}

// sealedDir writes a sealed generation of the fixture repository under root and returns its directory.
func sealedDir(root, generation, commit, tree string, parent *string, database string) (string, error) {
	dir := filepath.Join(root, repo, "bases", generation)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	p := "null"
	if parent != nil {
		p = strconv.Quote(*parent)
	}
	manifest := fmt.Sprintf(`{"repo":%q,"repositoryId":%d,"generation":%q,"parent":%s,"commit":%q,"tree":%q,"engine":%s,"extractionInputs":[],"resolutionInputs":[],"files":[]}`,
		repo, repoID, generation, p, commit, tree, engineJSON)
	for name, data := range map[string]string{"manifest.json": manifest, "codegraph.db": database} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// seedParents publishes two parent generations into both buckets: olderGen at run sequence 2 and
// withdrawnGen at 3, so that without a withdrawal selection picks withdrawnGen.
func (h *harness) seedParents() error {
	ctx := context.Background()
	root := filepath.Join(h.work, "parents")
	// The store skips a publication whose commit an earlier entry already has, so each parent
	// names its own commit.
	commits := map[string][2]string{olderGen: {h.first, h.firstTree}, withdrawnGen: {h.latest, h.latestTree}}
	for i, gen := range []string{olderGen, withdrawnGen} {
		dir, err := sealedDir(root, gen, commits[gen][0], commits[gen][1], nil, "parent database "+gen)
		if err != nil {
			return err
		}
		prepared, err := codegraphbases.PrepareGeneration(ctx, dir)
		if err != nil {
			return err
		}
		entry := codegraphbases.Entry{RepositoryID: repoID, Generation: gen, Commit: commits[gen][0], Tree: commits[gen][1],
			Created: time.Now().UTC(), Run: fmt.Sprintf("cgb-full-%d", i+2), RunSequence: int64(i + 2), Kind: "full"}
		for _, bucket := range []string{west, central} {
			status, _, err := h.store.PublishPreparedGeneration(ctx, bucket, repo, h.engine, entry, prepared, nil)
			if err != nil || status != "ok" {
				return fmt.Errorf("seed parent %s in %s: %s, %v", gen, bucket, status, err)
			}
		}
		if err := prepared.Close(); err != nil {
			return err
		}
	}
	return nil
}

// candidates prints what the store library's ReadParentCandidates offers from each bucket.
func (h *harness) candidates() {
	for _, bucket := range []string{west, central} {
		index, err := h.store.ReadParentCandidates(context.Background(), bucket, repo, repoID, h.engine.Hash)
		var entries []string
		for _, e := range index.Entries {
			entries = append(entries, fmt.Sprintf("%s(withdrawn=%v)", e.Generation, e.Withdrawn))
		}
		errText := "none"
		if err != nil {
			errText = err.Error()
		}
		fmt.Printf("S4T CANDIDATES %s entries=%v withdrawn=%v read_error=%q\n", bucket, entries, index.Withdrawn, errText)
	}
}

func (h *harness) rawIndex(bucket string) (map[string]any, error) {
	obj, ok := h.fake.get(bucket, h.indexName())
	if !ok {
		return nil, errors.New("no index")
	}
	var index map[string]any
	if err := json.Unmarshal(obj.body, &index); err != nil {
		return nil, err
	}
	return index, nil
}

func (h *harness) updateScenario(name string) error {
	h.markTest(west, central)
	h.fake.put(sourceBucket, bundleObject(), h.bundle)
	if err := h.initIndex(west, central); err != nil {
		return err
	}
	if err := h.seedParents(); err != nil {
		return err
	}
	switch name {
	case "s4a-withdrawn":
		if err := h.store.WithdrawFromExistingIndex(context.Background(), central, repo, repoID, h.engine, withdrawnGen); err != nil {
			return err
		}
	case "s4a-control":
	case "s4b-partial", "s4b-partial-other":
		// Central's withdrawal list parses, and one entry lacks "withdrawn", so the consumer read
		// of central skips that entry and is partial. s4b-partial removes the member from the
		// withdrawn generation's own entry (so only the list withdraws it); s4b-partial-other
		// removes it from the other entry and marks the withdrawn generation's entry withdrawn.
		index, err := h.rawIndex(central)
		if err != nil {
			return err
		}
		for _, raw := range index["entries"].([]any) {
			entry := raw.(map[string]any)
			switch {
			case name == "s4b-partial" && entry["generation"] == withdrawnGen:
				delete(entry, "withdrawn")
			case name == "s4b-partial-other" && entry["generation"] == olderGen:
				delete(entry, "withdrawn")
			case name == "s4b-partial-other" && entry["generation"] == withdrawnGen:
				entry["withdrawn"] = true
			}
		}
		index["withdrawn"] = []string{withdrawnGen}
		body, err := json.Marshal(index)
		if err != nil {
			return err
		}
		h.fake.put(central, h.indexName(), body)
	case "s4-outright":
		// Central's index text names withdrawnGen in its withdrawal list, before the entries, and
		// is cut off inside the entries, so the whole read fails.
		index, err := h.rawIndex(central)
		if err != nil {
			return err
		}
		engine, _ := json.Marshal(index["engine"])
		entries, _ := json.Marshal(index["entries"])
		text := fmt.Sprintf(`{"withdrawn":[%q],"retired":[],"engine":%s,"entries":%s}`, withdrawnGen, engine, entries)
		h.fake.put(central, h.indexName(), []byte(text[:len(text)-60]))
	default:
		return fmt.Errorf("unknown update scenario %s", name)
	}
	h.candidates()
	if err := h.setEngine(engineParams{mode: "ok", tree: h.tree}); err != nil {
		return err
	}
	req := h.request("update")
	req["runSequence"] = 4
	path, err := h.writeRequest(req)
	if err != nil {
		return err
	}
	requests, writes := h.fake.mark()
	if _, err := h.runBinary("build", "update", "--request", path); err != nil {
		return err
	}
	h.report(requests, writes)
	return nil
}

// seedReceiptOnly publishes a fixture generation into bucket alone through the store library,
// which leaves a seed receipt, then removes that bucket's index as if it was lost.
func (h *harness) seedReceiptOnly(bucket string) error {
	root := filepath.Join(h.work, "seed-store")
	if _, err := sealedDir(root, fixtureGen1, strings.Repeat("a", 40), strings.Repeat("b", 40), nil, "seed database"); err != nil {
		return err
	}
	engine := h.engine
	seeder := codegraphbases.Consumer{Objects: h.store, Buckets: codegraphbases.BucketPair{"us-west1": bucket}}
	if _, err := seeder.PublishFixture(context.Background(), repo, root, fixtureGen1, &engine); err != nil {
		return fmt.Errorf("seed fixture: %w", err)
	}
	receipts, err := h.store.ReadSeedReceipts(context.Background(), bucket, repo, repoID, h.engine.Hash)
	if err != nil || len(receipts) == 0 {
		return fmt.Errorf("seed receipts after the seed fixture: %v, %v", receipts, err)
	}
	h.fake.remove(bucket, h.indexName())
	fmt.Printf("S4T SEEDED %s seed-receipts=%d index-removed=true\n", bucket, len(receipts))
	return nil
}

func (h *harness) bucketState(label string) {
	for _, bucket := range []string{west, central} {
		obj, ok := h.fake.get(bucket, h.indexName())
		receipts, err := h.store.ReadSeedReceipts(context.Background(), bucket, repo, repoID, h.engine.Hash)
		fmt.Printf("S4T STATE %s %s index-present=%v index-gen=%d index-sha256=%x seed-receipts=%d receipt-read-error=%v\n",
			label, bucket, ok, obj.generation, sha256.Sum256(obj.body), len(receipts), err != nil)
	}
}

func (h *harness) initializeIndexScenario(name string) error {
	h.markTest(west, central)
	kind := "initialize-index"
	switch name {
	case "s6-init":
		if err := h.initIndex(central); err != nil {
			return err
		}
	case "s6-seeded":
		if err := h.seedReceiptOnly(west); err != nil {
			return err
		}
	case "s6-badsetting":
		h.engine.Settings = map[string]string{"CODEGRAPH_PARSE_TIMEOUT_MS": "1000", "PATH": "/usr/bin"}
	case "s6-ctl-withdraw":
		kind = "withdraw"
	case "s6-ctl-update":
		kind = "update"
		h.fake.put(sourceBucket, bundleObject(), h.bundle)
		if err := h.setEngine(engineParams{mode: "ok", tree: h.tree}); err != nil {
			return err
		}
	}
	h.bucketState("before")
	req := h.request(kind)
	if kind == "update" {
		req["runSequence"] = 2
	}
	path, err := h.writeRequest(req)
	if err != nil {
		return err
	}
	requests, writes := h.fake.mark()
	if _, err := h.runBinary("build", kind, "--request", path); err != nil {
		return err
	}
	h.bucketState("after")
	h.report(requests, writes)
	return nil
}

func (h *harness) renderScenario() error {
	path, err := h.writeRequest(h.request("initialize-index"))
	if err != nil {
		return err
	}
	profile := filepath.Join(h.work, "disk-profile.json")
	body, err := json.Marshal(map[string]any{"version": 1, "repositoryId": repoID, "engineHash": h.engine.Hash, "mode": "initialize-index",
		"computeClass": "fixture-spot", "requestBytes": 2147483648, "limitBytes": 3221225472, "requiredBytes": 1073741824, "availableBytes": 4294967296})
	if err != nil {
		return err
	}
	if err := os.WriteFile(profile, body, 0600); err != nil {
		return err
	}
	_, err = h.runBinary("build", "render", "--kind", "initialize-index", "--request", path, "--job-name", "example-initialize-index",
		"--namespace", "builds", "--image", "example.test/builder@sha256:"+strings.Repeat("0", 64), "--disk-profile", profile,
		"--service-account", "example-builder", "--chain", "fixture", "--spot-class", "fixture-spot", "--on-demand-class", "fixture-ondemand")
	return err
}

// fixtureScenario drives `codegraph-bases publish` (PublishFixture). s9-mixed: west holds a seed
// receipt and no index, central holds neither. s9-fresh: both hold neither.
func (h *harness) fixtureScenario(name string) error {
	h.markTest(west, central)
	if name == "s9-mixed" {
		if err := h.seedReceiptOnly(west); err != nil {
			return err
		}
	}
	root := filepath.Join(h.work, "engine-store")
	if _, err := sealedDir(root, fixtureGen2, strings.Repeat("c", 40), strings.Repeat("d", 40), nil, "fixture database bytes"); err != nil {
		return err
	}
	row, err := json.Marshal(h.engine)
	if err != nil {
		return err
	}
	rowFile := filepath.Join(h.work, "engine-row.json")
	if err := os.WriteFile(rowFile, append(row, '\n'), 0600); err != nil {
		return err
	}
	h.bucketState("before")
	pair := "us-west1=" + west + ",us-central1=" + central
	requests, writes := h.fake.mark()
	if _, err := h.runBinary("publish", "--test", "--buckets", pair, "--test-buckets", pair,
		"--production-buckets", "w="+prodWest+",c="+prodCentral, "--repo", repo, "--engine-store", root,
		"--generation", fixtureGen2, "--engine-row", rowFile); err != nil {
		return err
	}
	h.bucketState("after")
	h.report(requests, writes)
	return nil
}

func fileSHA(path string) string {
	body, err := os.ReadFile(path)
	if err != nil {
		return "unreadable"
	}
	return hex.EncodeToString(func() []byte { s := sha256.Sum256(body); return s[:] }())
}

func runScenario(name, bin string) error {
	if !filepath.IsAbs(bin) {
		return errors.New("-bin must be an absolute path")
	}
	h, err := newHarness(bin, "example-"+strings.ReplaceAll(name, "-", ""))
	if err != nil {
		return err
	}
	defer h.close()
	fmt.Printf("S4T BEGIN scenario=%s bin=%s bin_sha256=%s engine_hash=%s commit=%s commit_tree=%s first_tree=%s\n",
		name, bin, fileSHA(bin), h.engine.Hash, h.commit, h.tree, h.firstTree)
	for i, value := range planted {
		fmt.Printf("S4T PLANTED %d bytes=%d sha256=%x\n", i, len(value), sha256.Sum256([]byte(value)))
	}
	defaults := map[string]string{"CODEGRAPH_PARSE_TIMEOUT_MS": "1000", "CODEGRAPH_VALUE_REFS": "1"}
	defer fmt.Printf("S4T END scenario=%s\n", name)
	switch name {
	case "s1-stderr":
		return h.buildScenario("full", engineParams{mode: "stderr-fail"}, nil, false)
	case "s1-stderr-update":
		h.markTest(west, central)
		h.fake.put(sourceBucket, bundleObject(), h.bundle)
		if err := h.initIndex(west, central); err != nil {
			return err
		}
		if err := h.seedParents(); err != nil {
			return err
		}
		if err := h.setEngine(engineParams{mode: "stderr-fail"}); err != nil {
			return err
		}
		req := h.request("update")
		req["runSequence"] = 4
		path, err := h.writeRequest(req)
		if err != nil {
			return err
		}
		requests, writes := h.fake.mark()
		if _, err := h.runBinary("build", "update", "--request", path); err != nil {
			return err
		}
		h.report(requests, writes)
		return nil
	case "s2a-writebytes":
		return h.buildScenario("full", engineParams{mode: "ok", tree: h.tree, writeBytes: plantedDigits}, nil, false)
	case "s2b-invariant-planted":
		return h.buildScenario("full", engineParams{mode: "invariant", invariant: plantedPath}, nil, false)
	case "s2b-invariant-code":
		return h.buildScenario("full", engineParams{mode: "invariant", invariant: "extraction_context"}, nil, false)
	case "s3-bound-ok":
		return h.buildScenario("full", engineParams{mode: "ok", tree: h.tree}, nil, true)
	case "s3-bound-134":
		return h.buildScenario("full", engineParams{mode: "abort134"}, nil, true)
	case "s4a-withdrawn", "s4a-control", "s4b-partial", "s4b-partial-other", "s4-outright":
		return h.updateScenario(name)
	case "s5-path":
		s := maps.Clone(defaults)
		s["PATH"] = "/usr/bin"
		return h.buildScenario("full", engineParams{mode: "ok", tree: h.tree}, s, false)
	case "s5-nodeoptions":
		s := maps.Clone(defaults)
		s["NODE_OPTIONS"] = "--max-old-space-size=64"
		return h.buildScenario("full", engineParams{mode: "ok", tree: h.tree}, s, false)
	case "s5-accepted":
		s := maps.Clone(defaults)
		s["CODEGRAPH_AMBIGUOUS_NAME_CEILING"] = "64"
		return h.buildScenario("full", engineParams{mode: "ok", tree: h.tree}, s, false)
	case "s6-render":
		return h.renderScenario()
	case "s6-init", "s6-seeded", "s6-badsetting", "s6-ctl-withdraw", "s6-ctl-update":
		return h.initializeIndexScenario(name)
	case "s8-other-tree":
		return h.buildScenario("full", engineParams{mode: "ok", tree: h.firstTree}, nil, false)
	case "s8-planted-tree":
		return h.buildScenario("full", engineParams{mode: "ok", tree: plantedPath}, nil, false)
	case "s8-own-tree":
		return h.buildScenario("full", engineParams{mode: "ok", tree: h.tree}, nil, false)
	case "s9-mixed", "s9-fresh":
		return h.fixtureScenario(name)
	case "s10-target":
		return h.targetScenario(false)
	case "s10-supplied":
		return h.targetScenario(true)
	}
	return fmt.Errorf("unknown scenario %q", name)
}
