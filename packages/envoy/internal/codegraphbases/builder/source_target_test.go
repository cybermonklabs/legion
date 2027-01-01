package builder

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
	"github.com/sjawhar/envoy/internal/codegraphbases/sourcetarget"
)

const (
	targetTestRun     = "cgb-full-target"
	targetTestPlanted = "planted-target-store-error"
	targetFirstPod    = "0f9d1c2e-3b4a-4c5d-8e6f-7a8b9c0d1e2f"
	targetSecondPod   = "1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"
)

type targetFixture struct {
	fake    *publicationStorage
	store   *codegraphbases.Store
	engine  codegraphbases.Engine
	req     Request
	origin  string
	commits []string
	buildLog,
	failMark,
	fetchLog,
	sealMark string
	github atomic.Int32
	mu     sync.Mutex
	refuse map[string]map[string]int
}

func targetEngine(hash, buildLog, failMark, sealMark string) string {
	return `#!/bin/sh
set -eu
shift
if [ "$2" = engine-id ]; then
  printf '%s\n' '{"hash":"` + hash + `"}'
  exit
fi
clone=$(sed -n 's/.*"sourceClone":"\([^"]*\)".*/\1/p' "$CODEGRAPH_SHARED_CONFIG")
head=$(git -C "$clone" rev-parse HEAD)
printf '%s %s %s\n' "$2" "$6" "$head" >> '` + buildLog + `'
[ ! -e '` + failMark + `' ]
[ "$2" = build ] && [ "$#" = 8 ] && [ "$7" = --generation ]
tree=$(git -C "$clone" rev-parse "$6^{tree}")
sealed=$6
if [ -e '` + sealMark + `' ]; then sealed=$(cat '` + sealMark + `'); fi
printf '%s\n' '{"event":"start","phase":"parse","wallMs":0}' '{"phase":"parse","wallMs":5}' >> "$CODEGRAPH_TRACE_SHARED_PHASES"
store=$(sed -n 's/.*"store":"\([^"]*\)".*/\1/p' "$CODEGRAPH_SHARED_CONFIG")
dir="$store/$4/bases/$8"
mkdir -p "$dir"
printf 'sealed data\n' > "$dir/codegraph.db"
chmod 400 "$dir/codegraph.db"
: > "$dir/lease"
printf '{"repo":"%s","repositoryId":%s,"generation":"%s","parent":null,"commit":"%s","tree":"%s","engine":%s,"extractionInputs":[],"resolutionInputs":[],"files":[]}\n' \
  "$4" '` + strconv.FormatInt(publicationRepositoryID, 10) + `' "$8" "$sealed" "$tree" '` + publicationEngineJSON + `' > "$dir/manifest.json"
sed "s/\"commit\":\"$sealed\"/\"commit\":\"$6\"/" "$dir/manifest.json"
`
}

func newTargetFixture(t *testing.T, job string) *targetFixture {
	t.Helper()
	root := t.TempDir()
	f := &targetFixture{
		origin: filepath.Join(root, "origin"), buildLog: filepath.Join(root, "builds"), failMark: filepath.Join(root, "fail"),
		fetchLog: filepath.Join(root, "fetches"), sealMark: filepath.Join(root, "seal"), refuse: map[string]map[string]int{},
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	wrapper := fmt.Sprintf(`#!/bin/sh
case " $* " in
  *' fetch '*) printf '%%s\n' "$*" >> %q; exec env GIT_ALLOW_PROTOCOL=file %q -c %q "$@";;
  *) exec %q "$@";;
esac
`, f.fetchLog, git, "url.file://"+f.origin+".insteadOf=https://"+publicationRepo, git)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(wrapper), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	sourceFixtureGit(t, root, "init", "-q", "-b", "main", f.origin)
	sourceFixtureGit(t, f.origin, "config", "user.name", "Source Fixture")
	sourceFixtureGit(t, f.origin, "config", "user.email", "fixture@example.com")
	for _, body := range []string{"first\n", "tip\n"} {
		commit, err := f.commit(body)
		if err != nil {
			t.Fatal(err)
		}
		f.commits = append(f.commits, commit)
	}

	base := http.DefaultTransport
	http.DefaultTransport = forgeTestTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "api.github.com" {
			return base.RoundTrip(r)
		}
		f.github.Add(1)
		status, body := http.StatusNotFound, `{"message":"Not Found"}`
		if r.URL.Path == "/repositories/"+strconv.FormatInt(publicationRepositoryID, 10) {
			status, body = http.StatusOK, fmt.Sprintf(`{"id":%d,"full_name":%q}`, publicationRepositoryID, strings.TrimPrefix(publicationRepo, "github.com/"))
		}
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})
	t.Cleanup(func() { http.DefaultTransport = base })

	f.engine = publicationEngine()
	archive := writeReleaseFixtureWithRuntime(t, "", targetEngine(f.engine.Hash, f.buildLog, f.failMark, f.sealMark))
	release := engineFixtureInputs(t, archive, fmt.Sprintf("%x", sha256.Sum256(archive)))
	f.engine.Release = release.Release
	buckets := codegraphbases.BucketPair{"us-west1": publicationWest, "us-central1": publicationCentral}
	f.fake, f.store = newPublicationStore(t)
	for _, bucket := range buckets {
		f.fake.put(bucket, "v1/bucket-role.json", []byte(`{"role":"test"}`), f.fake.now())
		if err := f.store.InitializeIndex(t.Context(), bucket, publicationRepo, publicationRepositoryID, f.engine); err != nil {
			t.Fatal(err)
		}
	}
	f.req = Request{
		Repo: publicationRepo, RepositoryID: publicationRepositoryID, Engine: f.engine,
		DefaultBranch: "main", Run: targetTestRun, RunSequence: 1, Attempt: 1,
		ReleaseBaseURL: release.ReleaseBaseURL, ArchiveSHA256: release.ArchiveSHA256,
		Test: true, Buckets: buckets, TestBuckets: buckets,
		ProductionBuckets: codegraphbases.BucketPair{"us-west1": "example-prod-west", "us-central1": "example-prod-central"},
		Sources: codegraphbases.Sources{Revision: 1, Sources: []codegraphbases.Source{
			{Repo: publicationRepo, RepositoryID: publicationRepositoryID, DefaultBranch: "main"},
		}},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/computeMetadata/v1/") {
			serveBuilderFixtureMetadata(w, r, "us-west1")
			return
		}
		if status := f.refused(r); status != 0 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = fmt.Fprintf(w, `{"error":{"code":%d,"message":%q}}`, status, targetTestPlanted)
			return
		}
		f.fake.serve(w, r)
	}))
	t.Cleanup(server.Close)
	t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(server.URL, "http://"))
	t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
	t.Setenv("POD_JOB_NAME", job)
	t.Setenv("POD_NAMESPACE", "builds")
	t.Setenv("POD_SERVICE_ACCOUNT", "example-builder")
	t.Setenv("CODEGRAPH_BASES_FAULT", "")
	t.Setenv("POD_UID", targetFirstPod)
	return f
}

func (f *targetFixture) commit(body string) (string, error) {
	run := func(args ...string) (string, error) {
		cmd := exec.Command("git", append([]string{"-C", f.origin}, args...)...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + f.origin, "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "LC_ALL=C"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("git %v: %w\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out)), nil
	}
	if err := os.WriteFile(filepath.Join(f.origin, "tracked"), []byte(body), 0600); err != nil {
		return "", err
	}
	if _, err := run("add", "tracked"); err != nil {
		return "", err
	}
	if _, err := run("commit", "-qm", body); err != nil {
		return "", err
	}
	return run("rev-parse", "HEAD")
}

func (f *targetFixture) refuseTarget(t *testing.T, method, bucket string, status int) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refuse[method] == nil {
		f.refuse[method] = map[string]int{}
	}
	f.refuse[method][bucket] = status
}

func (f *targetFixture) refused(r *http.Request) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	name, err := sourcetarget.ObjectName(publicationRepo, publicationRepositoryID, f.engine.Hash, f.req.Run)
	if err != nil {
		return 0
	}
	rest, ok := strings.CutPrefix(strings.TrimPrefix(r.URL.Path, "/upload"), "/storage/v1/b/")
	if !ok {
		return 0
	}
	bucket, object, _ := strings.Cut(rest, "/")
	if r.Method == http.MethodPost {
		if !bytes.Contains([]byte(r.URL.RawQuery+r.Header.Get("Content-Type")), []byte("multipart")) || f.refuse[http.MethodPost][bucket] == 0 {
			return 0
		}
		body, err := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if err != nil || !bytes.Contains(body, []byte(strconv.Quote(name))) {
			return 0
		}
		return f.refuse[http.MethodPost][bucket]
	}
	if object != "o/"+name {
		return 0
	}
	return f.refuse[r.Method][bucket]
}

func (f *targetFixture) failBuilds(t *testing.T, fail bool) {
	t.Helper()
	if !fail {
		if err := os.Remove(f.failMark); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return
	}
	if err := os.WriteFile(f.failMark, nil, 0600); err != nil {
		t.Fatal(err)
	}
}

func (f *targetFixture) builds(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(f.buildLog)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

func (f *targetFixture) fetches(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(f.fetchLog)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

func (f *targetFixture) targetName(t *testing.T, run string) string {
	t.Helper()
	name, err := sourcetarget.ObjectName(publicationRepo, publicationRepositoryID, f.engine.Hash, run)
	if err != nil {
		t.Fatal(err)
	}
	return name
}

func (f *targetFixture) stored(t *testing.T, bucket, run string) (sourcetarget.Target, bool) {
	t.Helper()
	obj, ok := f.fake.object(bucket, f.targetName(t, run))
	if !ok {
		return sourcetarget.Target{}, false
	}
	var target sourcetarget.Target
	if err := json.Unmarshal(obj.body, &target); err != nil {
		t.Fatalf("target record in %s: %v", bucket, err)
	}
	return target, true
}

type targetReceipt struct {
	Outcome      string  `json:"outcome"`
	Reason       string  `json:"reason"`
	TargetCommit *string `json:"targetCommit"`
	Buckets      map[string]struct {
		Result string `json:"result"`
	} `json:"buckets"`
}

func (r targetReceipt) target() string {
	if r.TargetCommit == nil {
		return "<absent>"
	}
	return *r.TargetCommit
}

func (f *targetFixture) receipt(t *testing.T, job, pod string) targetReceipt {
	t.Helper()
	name, err := codegraphbases.RunResultObjectName(publicationRepo, publicationRepositoryID, f.engine.Hash, job, pod)
	if err != nil {
		t.Fatal(err)
	}
	for _, bucket := range []string{publicationWest, publicationCentral} {
		if obj, ok := f.fake.object(bucket, name); ok {
			var receipt targetReceipt
			if err := json.Unmarshal(obj.body, &receipt); err != nil {
				t.Fatal(err)
			}
			return receipt
		}
	}
	t.Fatalf("no run result for pod %s of Job %s in either bucket", pod, job)
	return targetReceipt{}
}

func (f *targetFixture) fetchReceipt(t *testing.T, job, pod string) map[string]json.RawMessage {
	t.Helper()
	for sequence := 1; ; sequence++ {
		name, err := codegraphbases.PhaseReceiptObjectName(publicationRepo, publicationRepositoryID, f.engine.Hash, job, pod, sequence)
		if err != nil {
			t.Fatal(err)
		}
		var obj publicationStoredObject
		found := false
		for _, bucket := range []string{publicationWest, publicationCentral} {
			if obj, found = f.fake.object(bucket, name); found {
				break
			}
		}
		if !found {
			t.Fatalf("pod %s wrote %d phase receipts and none completes the fetch phase", pod, sequence-1)
		}
		var receipt map[string]json.RawMessage
		if err := json.Unmarshal(obj.body, &receipt); err != nil {
			t.Fatal(err)
		}
		if string(receipt["phase"]) == `"fetch"` && string(receipt["event"]) == `"complete"` {
			return receipt
		}
	}
}

func (f *targetFixture) entries(t *testing.T, bucket string) []string {
	t.Helper()
	var commits []string
	for _, entry := range readPublicationIndex(t, f.store, bucket, f.engine).Entries {
		commits = append(commits, entry.Commit)
	}
	return commits
}

// Ruling 213 item 2 on the direct route: a build request with no commit makes the Job fetch the
// default branch at depth 1, take the commit it found (the tip, not the commit before it), record
// that commit in both buckets before it builds, and build and publish exactly that commit. The
// run result and the fetch phase receipt name the target; the receipt names the branch too.
//
// Not parallel: the Cloud Storage and metadata clients read emulator endpoints from the process
// environment, and the fixture replaces http.DefaultTransport to answer the GitHub lookup.
func TestDirectRouteBuildsTheBranchTipItRecords(t *testing.T) {
	const job = "cgb-full-target-tip"
	f := newTargetFixture(t, job)
	first, tip := f.commits[0], f.commits[1]
	if err := Execute(t.Context(), jobspec.Full, f.req, io.Discard); err != nil {
		t.Fatalf("the direct-route Job with no commit failed: %v", err)
	}
	if got, want := f.builds(t), []string{"build " + tip + " " + tip}; !slices.Equal(got, want) {
		t.Fatalf("engine builds = %q, want one build of the tip %s (not %s)", got, tip, first)
	}
	for _, bucket := range []string{publicationWest, publicationCentral} {
		record, ok := f.stored(t, bucket, f.req.Run)
		if !ok || record.Commit != tip || record.DefaultBranch != "main" || record.RepositoryID != publicationRepositoryID ||
			record.Run != f.req.Run || record.Job != job || record.PodUID != targetFirstPod || record.RecordedAt.IsZero() {
			t.Errorf("%s target record = %+v (present %t), want the tip %s recorded by pod %s", bucket, record, ok, tip, targetFirstPod)
		}
		if got := f.entries(t, bucket); !slices.Equal(got, []string{tip}) {
			t.Errorf("%s index lists commits %q, want only the tip %s", bucket, got, tip)
		}
	}
	read, found, err := sourcetarget.Read(t.Context(), f.store, f.req.Buckets, publicationRepo, publicationRepositoryID, f.engine.Hash, f.req.Run)
	if err != nil || !found || read.Commit != tip {
		t.Errorf("sourcetarget.Read = %+v, found %t, %v; want the tip %s", read, found, err, tip)
	}
	if receipt := f.receipt(t, job, targetFirstPod); receipt.Outcome != "" || receipt.target() != tip {
		t.Errorf("run result = %+v with target %s, want success naming the tip %s", receipt, receipt.target(), tip)
	}
	fetch := f.fetchReceipt(t, job, targetFirstPod)
	if string(fetch["targetCommit"]) != strconv.Quote(tip) || string(fetch["defaultBranch"]) != `"main"` {
		t.Errorf("fetch phase receipt names target %s on branch %s, want %q on \"main\"", fetch["targetCommit"], fetch["defaultBranch"], tip)
	}
}

// Ruling 213 item 2: each later attempt of a run builds the commit that the first attempt
// recorded, also after the branch moved, whether the later request carries no commit or the
// recorded one. It fetches that commit by ID and never the branch. A later request that names
// another commit is refused before any build: its run result names both commits and the index
// stays empty. The first attempt fails in its engine build, after its fetch and record, and its
// run result still names the target.
//
// Not parallel: the Cloud Storage and metadata clients read emulator endpoints from the process
// environment, and the fixture replaces http.DefaultTransport to answer the GitHub lookup.
func TestDirectRouteLaterAttemptsBuildTheFirstAttemptsCommit(t *testing.T) {
	const job = "cgb-full-target-later"
	for _, later := range []string{"no commit", "the recorded commit", "another commit"} {
		t.Run(later, func(t *testing.T) {
			f := newTargetFixture(t, job)
			recorded := f.commits[1]
			f.failBuilds(t, true)
			if err := Execute(t.Context(), jobspec.Full, f.req, io.Discard); err == nil {
				t.Fatal("the first attempt's failing engine build succeeded")
			}
			record, found, err := sourcetarget.Read(t.Context(), f.store, f.req.Buckets, publicationRepo, publicationRepositoryID, f.engine.Hash, f.req.Run)
			if err != nil || !found || record.Commit != recorded {
				t.Fatalf("after the first attempt the target record is %+v, found %t, %v; want the tip %s", record, found, err, recorded)
			}
			if receipt := f.receipt(t, job, targetFirstPod); receipt.Outcome == "" || receipt.target() != recorded {
				t.Fatalf("first attempt's run result = %+v with target %s, want a failure naming %s", receipt, receipt.target(), recorded)
			}
			moved, err := f.commit("moved\n")
			if err != nil {
				t.Fatal(err)
			}
			f.failBuilds(t, false)
			req := f.req
			req.Attempt = 2
			switch later {
			case "the recorded commit":
				req.Commit = recorded
			case "another commit":
				req.Commit = moved
			}
			t.Setenv("POD_UID", targetSecondPod)
			fetched := len(f.fetches(t))
			err = Execute(t.Context(), jobspec.Full, req, io.Discard)
			receipt := f.receipt(t, job, targetSecondPod)
			if later == "another commit" {
				if err == nil || receipt.Outcome != "source" || !strings.Contains(receipt.Reason, recorded) || !strings.Contains(receipt.Reason, moved) {
					t.Fatalf("a later request naming %s beside the recorded %s returned %v, run result %+v; want a source refusal naming both", moved, recorded, err, receipt)
				}
				if got := f.builds(t); len(got) != 1 {
					t.Fatalf("engine builds = %q, want only the first attempt's", got)
				}
				for _, bucket := range []string{publicationWest, publicationCentral} {
					if got := f.entries(t, bucket); len(got) != 0 {
						t.Errorf("%s index lists %q after the refusal", bucket, got)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("second attempt failed: %v", err)
			}
			want := []string{"build " + recorded + " " + recorded, "build " + recorded + " " + recorded}
			if got := f.builds(t); !slices.Equal(got, want) {
				t.Fatalf("engine builds = %q, want both attempts to build the recorded %s, not the moved tip %s", got, recorded, moved)
			}
			for _, bucket := range []string{publicationWest, publicationCentral} {
				if got := f.entries(t, bucket); !slices.Equal(got, []string{recorded}) {
					t.Errorf("%s index lists %q, want only %s", bucket, got, recorded)
				}
			}
			if receipt.Outcome != "" || receipt.target() != recorded {
				t.Errorf("second attempt's run result = %+v with target %s, want success naming %s", receipt, receipt.target(), recorded)
			}
			if got := f.fetches(t)[fetched:]; len(got) != 1 || !strings.HasSuffix(got[0], " origin "+recorded) {
				t.Errorf("second attempt fetched %q, want one fetch of the recorded %s by ID and none of the branch", got, recorded)
			}
		})
	}
}

// Ruling 213 item 2 under a race: attempt B fetches the branch after it moved and records its
// commit while attempt A, which fetched the earlier tip, is about to create A's record in the
// first bucket. A's create is refused in each bucket, A reads B's record and builds B's commit:
// both attempts build one commit, and each bucket holds B's record, created once. B's engine
// build fails, so A's build is not skipped and A publishes B's commit.
//
// Not parallel: the Cloud Storage and metadata clients read emulator endpoints from the process
// environment, and the fixture replaces http.DefaultTransport to answer the GitHub lookup.
func TestDirectRouteAttemptsThatRaceToRecordBuildOneCommit(t *testing.T) {
	const job = "cgb-full-target-race"
	f := newTargetFixture(t, job)
	earlier := f.commits[1]
	regions := f.req.Buckets.Regions()
	name := f.targetName(t, f.req.Run)
	var moved string
	var raceErr, raced error
	f.fake.beforeWrite(f.req.Buckets[regions[0]], name, func() {
		if moved, raceErr = f.commit("moved\n"); raceErr != nil {
			return
		}
		if raceErr = os.WriteFile(f.failMark, nil, 0600); raceErr != nil {
			return
		}
		if raceErr = os.Setenv("POD_UID", targetSecondPod); raceErr != nil {
			return
		}
		req := f.req
		req.Attempt = 2
		raced = Execute(t.Context(), jobspec.Full, req, io.Discard)
		raceErr = os.Remove(f.failMark)
	})
	err := Execute(t.Context(), jobspec.Full, f.req, io.Discard)
	if raceErr != nil || moved == "" {
		t.Fatalf("the racing attempt did not start: %v (attempt A returned %v)", raceErr, err)
	}
	if err != nil || raced == nil {
		t.Fatalf("attempt A returned %v and attempt B returned %v; want A to succeed and B's engine build to fail", err, raced)
	}
	want := []string{"build " + moved + " " + moved, "build " + moved + " " + moved}
	if got := f.builds(t); !slices.Equal(got, want) {
		t.Fatalf("engine builds = %q, want both attempts to build B's commit %s, not A's earlier tip %s", got, moved, earlier)
	}
	for _, bucket := range []string{publicationWest, publicationCentral} {
		record, ok := f.stored(t, bucket, f.req.Run)
		if !ok || record.Commit != moved || record.PodUID != targetSecondPod || f.fake.preconditions(bucket, name) != 1 {
			t.Errorf("%s holds %+v (present %t) after %d refused creates, want B's record of %s and A's one refused create",
				bucket, record, ok, f.fake.preconditions(bucket, name), moved)
		}
		if got := f.entries(t, bucket); !slices.Equal(got, []string{moved}) {
			t.Errorf("%s index lists %q, want only %s", bucket, got, moved)
		}
	}
	for _, pod := range []string{targetFirstPod, targetSecondPod} {
		if receipt := f.receipt(t, job, pod); receipt.target() != moved {
			t.Errorf("run result of pod %s names target %s, want %s", pod, receipt.target(), moved)
		}
	}
}

// Ruling 213 item 2 and the s5 contract: a target record that cannot be read refuses the attempt,
// whether the request carries no commit or a commit, before any GitHub lookup, fetch, record or
// build; and a first attempt whose record no bucket accepts builds nothing. The run result is a
// source outcome with a fixed reason: no Cloud Storage error text (ruling 145), only the reason
// the Job wrote.
//
// Not parallel: the Cloud Storage and metadata clients read emulator endpoints from the process
// environment, and the fixture replaces http.DefaultTransport to answer the GitHub lookup.
func TestDirectRouteRefusesTheAttemptWhenTheTargetRecordFails(t *testing.T) {
	const job = "cgb-full-target-unreadable"
	for _, tc := range []string{"read refused, no commit", "read refused, with commit", "record refused in both buckets"} {
		t.Run(tc, func(t *testing.T) {
			f := newTargetFixture(t, job)
			req := f.req
			switch tc {
			case "read refused, no commit":
				f.refuseTarget(t, http.MethodGet, publicationCentral, http.StatusUnauthorized)
			case "read refused, with commit":
				req.Commit = f.commits[1]
				f.refuseTarget(t, http.MethodGet, publicationWest, http.StatusForbidden)
			default:
				f.refuseTarget(t, http.MethodPost, publicationWest, http.StatusUnauthorized)
				f.refuseTarget(t, http.MethodPost, publicationCentral, http.StatusForbidden)
			}
			err := Execute(t.Context(), jobspec.Full, req, io.Discard)
			if err == nil || strings.Contains(err.Error(), targetTestPlanted) {
				t.Fatalf("Execute = %v, want a refusal without the store's error text", err)
			}
			if got := f.builds(t); len(got) != 0 {
				t.Errorf("engine builds = %q after the refusal", got)
			}
			if tc != "record refused in both buckets" {
				if got := f.fetches(t); len(got) != 0 || f.github.Load() != 0 {
					t.Errorf("the refused attempt fetched %q and sent %d GitHub lookups, want none", got, f.github.Load())
				}
			}
			for _, bucket := range []string{publicationWest, publicationCentral} {
				if record, ok := f.stored(t, bucket, f.req.Run); ok {
					t.Errorf("%s holds target record %+v after the refusal", bucket, record)
				}
			}
			receipt := f.receipt(t, job, targetFirstPod)
			if receipt.Outcome != "source" || receipt.Reason == "" || strings.Contains(receipt.Reason, targetTestPlanted) || strings.Contains(receipt.Reason, "gs://") {
				t.Errorf("run result = %+v, want a source outcome with a reason free of store text", receipt)
			}
		})
	}
}

// The Job checks the default branch as a Git branch name before it fetches it: a sealed branch
// that is no valid ref name is refused with no fetch, record or build.
//
// Not parallel: the Cloud Storage and metadata clients read emulator endpoints from the process
// environment, and the fixture replaces http.DefaultTransport to answer the GitHub lookup.
func TestDirectRouteRefusesADefaultBranchThatIsNoGitBranchName(t *testing.T) {
	const job = "cgb-full-target-branch"
	for _, branch := range []string{"main..next", "main:next", "main.lock"} {
		t.Run(branch, func(t *testing.T) {
			f := newTargetFixture(t, job)
			req := f.req
			req.DefaultBranch = branch
			req.Sources.Sources = []codegraphbases.Source{{Repo: publicationRepo, RepositoryID: publicationRepositoryID, DefaultBranch: branch}}
			if err := Execute(t.Context(), jobspec.Full, req, io.Discard); err == nil {
				t.Fatalf("the Job accepted default branch %q", branch)
			}
			if got := f.fetches(t); len(got) != 0 {
				t.Errorf("the Job fetched %q for default branch %q", got, branch)
			}
			if got := f.builds(t); len(got) != 0 {
				t.Errorf("engine builds = %q for default branch %q", got, branch)
			}
			for _, bucket := range []string{publicationWest, publicationCentral} {
				if record, ok := f.stored(t, bucket, f.req.Run); ok {
					t.Errorf("%s holds target record %+v", bucket, record)
				}
			}
			if receipt := f.receipt(t, job, targetFirstPod); receipt.Outcome != "source" {
				t.Errorf("run result = %+v, want a source outcome", receipt)
			}
		})
	}
}

// Ruling 213 item 2, last sentence, on the direct route: when the newest usable entry of both
// indexes already names the target, the Job records skipped in both buckets and runs no engine
// build, for a full and an update build, with no commit or with the recorded one. The run result
// names the target. A newest entry of another commit, or a newest entry that names the target but
// is withdrawn, is no reason to skip: the Job builds.
//
// Not parallel: the Cloud Storage and metadata clients read emulator endpoints from the process
// environment, and the fixture replaces http.DefaultTransport to answer the GitHub lookup.
func TestDirectRouteSkipsWhenTheNewestUsableEntryNamesTheTarget(t *testing.T) {
	const job = "cgb-target-skip"
	for _, tc := range []struct {
		name   string
		kind   jobspec.Kind
		commit bool
		change string
		skip   bool
	}{
		{name: "full, no commit", kind: jobspec.Full, skip: true},
		{name: "full, the target's commit", kind: jobspec.Full, commit: true, skip: true},
		{name: "update, no commit", kind: jobspec.Update, skip: true},
		{name: "update, the target's commit", kind: jobspec.Update, commit: true, skip: true},
		{name: "full, newest entry of another commit", kind: jobspec.Full, change: "moved"},
		{name: "full, newest entry withdrawn", kind: jobspec.Full, change: "withdrawn"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTargetFixture(t, job)
			if err := Execute(t.Context(), jobspec.Full, f.req, io.Discard); err != nil {
				t.Fatalf("the run that publishes the tip failed: %v", err)
			}
			target := f.commits[1]
			switch tc.change {
			case "moved":
				moved, err := f.commit("moved\n")
				if err != nil {
					t.Fatal(err)
				}
				target = moved
			case "withdrawn":
				for _, bucket := range []string{publicationWest, publicationCentral} {
					index := readPublicationIndex(t, f.store, bucket, f.engine)
					if err := f.store.WithdrawFromExistingIndex(t.Context(), bucket, publicationRepo, publicationRepositoryID, f.engine, index.Entries[0].Generation); err != nil {
						t.Fatal(err)
					}
				}
			}
			before := map[string][]string{publicationWest: f.entries(t, publicationWest), publicationCentral: f.entries(t, publicationCentral)}
			req := f.req
			req.Run, req.RunSequence, req.Attempt = targetTestRun+"-next", 2, 1
			if tc.commit {
				req.Commit = target
			}
			t.Setenv("POD_UID", targetSecondPod)
			err := Execute(t.Context(), tc.kind, req, io.Discard)
			receipt := f.receipt(t, job, targetSecondPod)
			if err != nil {
				t.Fatalf("the second run failed: %v (run result %+v)", err, receipt)
			}
			builds := f.builds(t)
			if !tc.skip {
				if len(builds) != 2 || builds[1] != "build "+target+" "+target || receipt.target() != target {
					t.Fatalf("engine builds = %q and run result target %s, want a second build of %s", builds, receipt.target(), target)
				}
				return
			}
			if len(builds) != 1 {
				t.Fatalf("engine builds = %q, want only the first run's build: the newest usable entry already names %s", builds, target)
			}
			if receipt.Outcome != "" || receipt.target() != target || len(receipt.Buckets) != 2 {
				t.Fatalf("run result = %+v with target %s, want success naming %s in both buckets", receipt, receipt.target(), target)
			}
			for region, bucket := range receipt.Buckets {
				if bucket.Result != "skipped" {
					t.Errorf("run result for %s = %q, want skipped", region, bucket.Result)
				}
			}
			for _, bucket := range []string{publicationWest, publicationCentral} {
				if got := f.entries(t, bucket); !slices.Equal(got, before[bucket]) {
					t.Errorf("%s index lists %q after the skip, want %q", bucket, got, before[bucket])
				}
				if record, ok := f.stored(t, bucket, req.Run); !tc.commit && (!ok || record.Commit != target) {
					t.Errorf("%s target record of the second run = %+v (present %t), want %s", bucket, record, ok, target)
				}
			}
		})
	}
}

// The builder publishes a generation only of its target: an engine that reports the target's
// commit on stdout but seals another commit's name with the target's tree is refused as a source
// failure before any index write, and the run result still names the target.
//
// Not parallel: the Cloud Storage and metadata clients read emulator endpoints from the process
// environment, and the fixture replaces http.DefaultTransport to answer the GitHub lookup.
func TestDirectRoutePublishesOnlyTheTargetsCommit(t *testing.T) {
	const job = "cgb-full-target-sealed"
	f := newTargetFixture(t, job)
	first, tip := f.commits[0], f.commits[1]
	if err := os.WriteFile(f.sealMark, []byte(first), 0600); err != nil {
		t.Fatal(err)
	}
	req := f.req
	req.Commit = tip
	if err := Execute(t.Context(), jobspec.Full, req, io.Discard); err == nil {
		t.Fatalf("the Job published although the engine sealed commit %s for target %s", first, tip)
	}
	for _, bucket := range []string{publicationWest, publicationCentral} {
		if got := f.entries(t, bucket); len(got) != 0 {
			t.Errorf("%s index lists %q, want no generation of another commit", bucket, got)
		}
	}
	if receipt := f.receipt(t, job, targetFirstPod); receipt.Outcome != "source" || receipt.target() != tip {
		t.Errorf("run result = %+v with target %s, want a source failure naming %s", receipt, receipt.target(), tip)
	}
}

// RunResult.targetCommit on the bundle route: the scheduler's commit, once the bundle fetch
// checked it out, on a success and on a failure after the fetch.
//
// Not parallel: the Cloud Storage and metadata clients read emulator endpoints from the process
// environment.
func TestBundleRouteRunResultNamesTheTarget(t *testing.T) {
	const job = "example-target-bundle"
	origin, first, commit, _ := sourceFixture(t)
	tree := sourceFixtureGit(t, origin, "rev-parse", commit+"^{tree}")
	for _, sealed := range []string{tree, sourceFixtureGit(t, origin, "rev-parse", first+"^{tree}")} {
		t.Run("sealed tree "+sealed, func(t *testing.T) {
			f := newExecuteBuildFixture(t, job, origin, commit, sealed, "")
			t.Setenv("POD_UID", fixturePodUID)
			err := Execute(t.Context(), jobspec.Full, f.req, io.Discard)
			if (err == nil) != (sealed == tree) {
				t.Fatalf("Execute = %v for sealed tree %s of commit tree %s", err, sealed, tree)
			}
			name, err := codegraphbases.RunResultObjectName(publicationRepo, publicationRepositoryID, f.engine.Hash, job, fixturePodUID)
			if err != nil {
				t.Fatal(err)
			}
			obj, ok := f.fake.object(publicationWest, name)
			var receipt targetReceipt
			if !ok || json.Unmarshal(obj.body, &receipt) != nil || receipt.target() != commit {
				t.Fatalf("run result %s names target %s, want %s", obj.body, receipt.target(), commit)
			}
		})
	}
}
