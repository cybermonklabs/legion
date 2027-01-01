package builder

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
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
	"google.golang.org/api/googleapi"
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
	github        atomic.Int32
	phaseRefusals atomic.Int32
	mu            sync.Mutex
	refuse        map[string]map[string]int
	refuseReads   map[string]*objectRefusal
	refusedPhase  string
}

type objectRefusal struct {
	status, left int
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
		refuseReads: map[string]*objectRefusal{},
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
		if !bytes.Contains([]byte(r.URL.RawQuery+r.Header.Get("Content-Type")), []byte("multipart")) ||
			f.refuse[http.MethodPost][bucket] == 0 && f.refusedPhase == "" {
			return 0
		}
		body, err := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if err != nil {
			return 0
		}
		if f.refusedPhase != "" && bytes.Contains(body, []byte(`"phase":`+strconv.Quote(f.refusedPhase))) {
			f.phaseRefusals.Add(1)
			return http.StatusForbidden
		}
		if !bytes.Contains(body, []byte(strconv.Quote(name))) {
			return 0
		}
		return f.refuse[http.MethodPost][bucket]
	}
	if refusal := f.refuseReads[bucket+"/"+strings.TrimPrefix(object, "o/")]; r.Method == http.MethodGet && refusal != nil && refusal.left != 0 {
		refusal.left--
		return refusal.status
	}
	if object != "o/"+name {
		return 0
	}
	return f.refuse[r.Method][bucket]
}

func (f *targetFixture) refuseRead(bucket, object string, status, times int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refuseReads[bucket+"/"+object] = &objectRefusal{status: status, left: times}
}

func (f *targetFixture) refuseReceiptsOf(phase string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refusedPhase = phase
}

func (f *targetFixture) targetBody(t *testing.T, target sourcetarget.Target) []byte {
	t.Helper()
	body, err := json.Marshal(target)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func (f *targetFixture) production(req Request, verified ...string) Request {
	req.Test, req.ProductionBuckets = false, f.req.Buckets
	req.TestBuckets = codegraphbases.BucketPair{"us-west1": "example-test-west", "us-central1": "example-test-central"}
	for _, bucket := range f.req.Buckets {
		f.fake.remove(bucket, "v1/bucket-role.json")
	}
	for _, bucket := range verified {
		f.fake.put(bucket, "v1/bucket-role.json", []byte(`{"role":"production"}`), f.fake.now())
	}
	return req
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
// names the target, and the run's target record names it in both buckets also when the request
// carried the commit. A newest entry of another commit, or a newest entry that names the target
// but is withdrawn, is no reason to skip: the Job builds. So is an index the skip check cannot
// read (review finding 5): the Job builds, and its run result says which index it could not read,
// with no store text.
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
		{name: "full, one index unreadable once", kind: jobspec.Full, change: "unreadable"},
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
			if tc.change == "unreadable" {
				f.refuseRead(publicationCentral, publicationIndex(f.engine), http.StatusForbidden, 1)
			}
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
			for _, bucket := range []string{publicationWest, publicationCentral} {
				if record, ok := f.stored(t, bucket, req.Run); !ok || record.Commit != target {
					t.Errorf("%s target record of the second run = %+v (present %t), want %s", bucket, record, ok, target)
				}
			}
			builds := f.builds(t)
			if !tc.skip {
				if len(builds) != 2 || builds[1] != "build "+target+" "+target || receipt.target() != target {
					t.Fatalf("engine builds = %q and run result target %s, want a second build of %s", builds, receipt.target(), target)
				}
				unread := "gs://" + publicationCentral + "/" + publicationIndex(f.engine)
				if tc.change == "unreadable" && (!strings.Contains(receipt.Reason, unread) || strings.Contains(receipt.Reason, targetTestPlanted)) {
					t.Errorf("run result reason = %q, want it to name the unread index %s with no store text", receipt.Reason, unread)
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

// Lead decision on review finding 2: on the direct route the Job records its target before it
// builds on every attempt. A request that carries a commit for a run with no record records that
// commit in both buckets before its build; when that build fails, a later attempt with no commit
// builds that commit, fetched by ID, not the branch tip. When another attempt recorded another
// commit first, the create is refused, the Job reads that record and refuses the attempt before
// any build: its run result names the recorded target and its reason names both commits.
//
// Not parallel: the Cloud Storage and metadata clients read emulator endpoints from the process
// environment, and the fixture replaces http.DefaultTransport to answer the GitHub lookup.
func TestDirectRouteRecordsASuppliedCommitBeforeItBuilds(t *testing.T) {
	const job = "cgb-full-target-supplied"
	for _, tc := range []string{"no record", "another attempt records first"} {
		t.Run(tc, func(t *testing.T) {
			f := newTargetFixture(t, job)
			supplied, tip := f.commits[0], f.commits[1]
			req := f.req
			req.Commit = supplied
			if tc == "another attempt records first" {
				name := f.targetName(t, req.Run)
				body := f.targetBody(t, sourcetarget.Target{
					Commit: tip, DefaultBranch: "main", RepositoryID: publicationRepositoryID, Run: req.Run,
					Job: job, PodUID: targetSecondPod, RecordedAt: f.fake.now(),
				})
				primary := req.Buckets[req.Buckets.Regions()[0]]
				f.fake.beforeWrite(primary, name, func() {
					for _, bucket := range req.Buckets {
						f.fake.put(bucket, name, body, f.fake.now())
					}
				})
			} else {
				f.failBuilds(t, true)
			}
			err := Execute(t.Context(), jobspec.Full, req, io.Discard)
			receipt := f.receipt(t, job, targetFirstPod)
			if tc == "another attempt records first" {
				if err == nil || receipt.Outcome != "source" || receipt.target() != tip ||
					!strings.Contains(receipt.Reason, supplied) || !strings.Contains(receipt.Reason, tip) {
					t.Fatalf("a request naming %s after another attempt recorded %s returned %v, run result %+v with target %s; want a source refusal naming both, with target %s",
						supplied, tip, err, receipt, receipt.target(), tip)
				}
				if got := f.builds(t); len(got) != 0 {
					t.Fatalf("engine builds = %q after the refusal, want none", got)
				}
				for _, bucket := range []string{publicationWest, publicationCentral} {
					if record, ok := f.stored(t, bucket, req.Run); !ok || record.Commit != tip {
						t.Errorf("%s holds %+v (present %t), want the other attempt's record of %s", bucket, record, ok, tip)
					}
					if got := f.entries(t, bucket); len(got) != 0 {
						t.Errorf("%s index lists %q after the refusal", bucket, got)
					}
				}
				return
			}
			if err == nil {
				t.Fatalf("the request naming %s succeeded although its engine build fails", supplied)
			}
			for _, bucket := range []string{publicationWest, publicationCentral} {
				if record, ok := f.stored(t, bucket, req.Run); !ok || record.Commit != supplied || record.PodUID != targetFirstPod {
					t.Fatalf("%s target record = %+v (present %t), want the request's commit %s recorded by pod %s", bucket, record, ok, supplied, targetFirstPod)
				}
			}
			f.failBuilds(t, false)
			later := f.req
			later.Attempt = 2
			t.Setenv("POD_UID", targetSecondPod)
			fetched := len(f.fetches(t))
			if err := Execute(t.Context(), jobspec.Full, later, io.Discard); err != nil {
				t.Fatalf("the later attempt with no commit failed: %v", err)
			}
			want := []string{"build " + supplied + " " + supplied, "build " + supplied + " " + supplied}
			if got := f.builds(t); !slices.Equal(got, want) {
				t.Fatalf("engine builds = %q, want both attempts to build the recorded %s, not the tip %s", got, supplied, tip)
			}
			if got := f.fetches(t)[fetched:]; len(got) != 1 || !strings.HasSuffix(got[0], " origin "+supplied) {
				t.Errorf("the later attempt fetched %q, want one fetch of %s by ID", got, supplied)
			}
		})
	}
}

// Ruling 213 re-review: two attempts of a run both read no target record, and the other attempt
// records its commit in both buckets before this attempt's first create. The create in the first
// region's bucket is refused with HTTP 412 and its read-back finds the other attempt's commit,
// which holds. Whether the other bucket then answers its read-back or refuses it, this attempt,
// which the request gave another commit, refuses before any build: its fetch and terminal
// receipts name the recorded commit, not the request's, its reason names both commits and no
// store text (rulings 145 and 212), and a refused read-back stays in the returned error chain.
//
// Not parallel: the Cloud Storage and metadata clients read emulator endpoints from the process
// environment, and the fixture replaces http.DefaultTransport to answer the GitHub lookup.
func TestDirectRouteLostRecordNamesTheWinnerWhenTheReplicaReadBackFails(t *testing.T) {
	const job = "cgb-full-target-lost-replica"
	for _, row := range []struct {
		name       string
		refuseRead int
	}{
		{name: "replica read-back answers"},
		{name: "replica read-back refused after the competing create", refuseRead: http.StatusForbidden},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newTargetFixture(t, job)
			supplied, winner := f.commits[0], f.commits[1]
			req := f.req
			req.Commit = supplied
			regions := req.Buckets.Regions()
			primary, replica := req.Buckets[regions[0]], req.Buckets[regions[1]]
			name := f.targetName(t, req.Run)
			body := f.targetBody(t, sourcetarget.Target{
				Commit: winner, DefaultBranch: "main", RepositoryID: publicationRepositoryID,
				Run: req.Run, Job: job, PodUID: targetSecondPod, RecordedAt: f.fake.now(),
			})
			f.fake.beforeWrite(primary, name, func() {
				f.fake.put(primary, name, body, f.fake.now())
				f.fake.put(replica, name, body, f.fake.now())
				if row.refuseRead != 0 {
					f.refuseRead(replica, name, row.refuseRead, 1)
				}
			})
			err := Execute(t.Context(), jobspec.Full, req, io.Discard)
			for _, bucket := range []string{primary, replica} {
				if record, ok := f.stored(t, bucket, req.Run); !ok || record.Commit != winner || record.PodUID != targetSecondPod {
					t.Fatalf("control: %s holds %+v (present %t), want the competing record of %s", bucket, record, ok, winner)
				}
			}
			if row.refuseRead != 0 {
				f.mu.Lock()
				refusal := f.refuseReads[replica+"/"+name]
				consumed := refusal != nil && refusal.left == 0
				f.mu.Unlock()
				if !consumed {
					t.Fatalf("control: %s did not refuse the read-back after the competing create", replica)
				}
			}
			if got := f.fetches(t); len(got) != 1 || !strings.HasSuffix(got[0], " origin "+supplied) {
				t.Fatalf("the attempt fetched %q, want one fetch of the request's commit %s", got, supplied)
			}
			receipt := f.receipt(t, job, targetFirstPod)
			if err == nil || receipt.Outcome != "source" || len(f.builds(t)) != 0 {
				t.Fatalf("the attempt returned %v with outcome %q and engine builds %q, want a source refusal before any build", err, receipt.Outcome, f.builds(t))
			}
			fetch := f.fetchReceipt(t, job, targetFirstPod)
			if receipt.target() != winner || string(fetch["targetCommit"]) != strconv.Quote(winner) {
				t.Errorf("terminal receipt target %s and fetch receipt target %s, want the recorded %s, not the request's %s",
					receipt.target(), fetch["targetCommit"], winner, supplied)
			}
			if !strings.Contains(receipt.Reason, supplied) || !strings.Contains(receipt.Reason, winner) {
				t.Errorf("reason %q, want it to name the request's %s and the recorded %s", receipt.Reason, supplied, winner)
			}
			for _, text := range []string{receipt.Reason, err.Error()} {
				if strings.Contains(text, targetTestPlanted) || strings.Contains(text, "gs://") {
					t.Errorf("reason or error %q carries store text", text)
				}
			}
			var refused *googleapi.Error
			if row.refuseRead != 0 && (!errors.As(err, &refused) || refused.Code != row.refuseRead) {
				t.Errorf("the attempt returned %v, want the HTTP %d read-back refusal in its error chain", err, row.refuseRead)
			}
		})
	}
}

// Review finding 1 in the builder: the record in the first region's bucket decides a run. When
// the second region's bucket refused the first attempt's record, the next attempt, which records
// before it builds, writes the first attempt's record to the bucket that lacked it and builds
// the recorded commit, not the moved tip.
//
// Not parallel: the Cloud Storage and metadata clients read emulator endpoints from the process
// environment, and the fixture replaces http.DefaultTransport to answer the GitHub lookup.
func TestDirectRouteLaterAttemptRepairsTheRecordABucketLacks(t *testing.T) {
	const job = "cgb-full-target-repair"
	f := newTargetFixture(t, job)
	regions := f.req.Buckets.Regions()
	primary, replica := f.req.Buckets[regions[0]], f.req.Buckets[regions[1]]
	tip := f.commits[1]
	f.refuseTarget(t, http.MethodPost, replica, http.StatusForbidden)
	f.failBuilds(t, true)
	if err := Execute(t.Context(), jobspec.Full, f.req, io.Discard); err == nil {
		t.Fatal("control: the first attempt's failing engine build succeeded")
	}
	if record, ok := f.stored(t, primary, f.req.Run); !ok || record.Commit != tip {
		t.Fatalf("control: %s holds %+v (present %t) after the first attempt, want the tip %s", regions[0], record, ok, tip)
	}
	if record, ok := f.stored(t, replica, f.req.Run); ok {
		t.Fatalf("control: %s holds %+v although it refused the create", regions[1], record)
	}
	f.refuseTarget(t, http.MethodPost, replica, 0)
	f.failBuilds(t, false)
	if _, err := f.commit("moved\n"); err != nil {
		t.Fatal(err)
	}
	req := f.req
	req.Attempt = 2
	t.Setenv("POD_UID", targetSecondPod)
	if err := Execute(t.Context(), jobspec.Full, req, io.Discard); err != nil {
		t.Fatalf("the later attempt failed: %v", err)
	}
	for _, bucket := range []string{primary, replica} {
		if record, ok := f.stored(t, bucket, req.Run); !ok || record.Commit != tip || record.PodUID != targetFirstPod {
			t.Errorf("%s holds %+v (present %t), want the first attempt's record of %s", bucket, record, ok, tip)
		}
	}
	if got := f.builds(t); len(got) != 2 || got[1] != "build "+tip+" "+tip {
		t.Errorf("engine builds = %q, want the later attempt to build the recorded %s", got, tip)
	}
}

// Review finding 1 in the builder: the Job reads and records a run's target in the configured
// bucket pair, whose first region decides the run, and writes nothing to a bucket whose role it
// could not verify. On the production route with both roles verified the Job records the tip in
// both buckets and builds it; with either role unverified, because its marker read is refused,
// it refuses the attempt as a source failure before any GitHub lookup, fetch, record or build,
// and the store's answer to the marker read reaches neither the returned error nor the reason.
//
// Not parallel: the Cloud Storage and metadata clients read emulator endpoints from the process
// environment, and the fixture replaces http.DefaultTransport to answer the GitHub lookup.
func TestDirectRouteRecordsOnlyWhenBothBucketRolesAreVerified(t *testing.T) {
	const job = "cgb-full-target-roles"
	for _, tc := range []struct {
		name     string
		verified []string
	}{
		{name: "both verified", verified: []string{publicationWest, publicationCentral}},
		{name: "central unverified", verified: []string{publicationWest}},
		{name: "west unverified", verified: []string{publicationCentral}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTargetFixture(t, job)
			tip := f.commits[1]
			req := f.production(f.req, tc.verified...)
			for _, bucket := range f.req.Buckets {
				if !slices.Contains(tc.verified, bucket) {
					f.refuseRead(bucket, "v1/bucket-role.json", http.StatusForbidden, -1)
				}
			}
			err := Execute(t.Context(), jobspec.Full, req, io.Discard)
			receipt := f.receipt(t, job, targetFirstPod)
			if len(tc.verified) == 2 {
				if err != nil || !slices.Equal(f.builds(t), []string{"build " + tip + " " + tip}) {
					t.Fatalf("control: the verified Job returned %v with builds %q, want one build of the tip %s", err, f.builds(t), tip)
				}
				for _, bucket := range []string{publicationWest, publicationCentral} {
					if record, ok := f.stored(t, bucket, req.Run); !ok || record.Commit != tip {
						t.Errorf("control: %s holds %+v (present %t), want the tip %s", bucket, record, ok, tip)
					}
				}
				return
			}
			if err == nil || receipt.Outcome != "source" {
				t.Fatalf("the Job with roles verified only in %v returned %v, run result %+v; want a source refusal", tc.verified, err, receipt)
			}
			if strings.Contains(err.Error(), targetTestPlanted) || strings.Contains(receipt.Reason, targetTestPlanted) {
				t.Errorf("the store's answer to the role marker read reached the Job's error %q or the reason %q", err, receipt.Reason)
			}
			if got := f.builds(t); len(got) != 0 || len(f.fetches(t)) != 0 || f.github.Load() != 0 {
				t.Errorf("the refused Job built %q, fetched %q and sent %d GitHub lookups, want none", got, f.fetches(t), f.github.Load())
			}
			for _, bucket := range []string{publicationWest, publicationCentral} {
				if record, ok := f.stored(t, bucket, req.Run); ok {
					t.Errorf("%s holds target record %+v after the refusal", bucket, record)
				}
			}
		})
	}
}

// Review finding 4: an attempt that fails after its fetch or its record read names the target it
// knew in its run result, and in its fetch phase receipt with the run's branch. A later attempt
// whose request names another commit than the record knows the recorded commit; a first attempt
// whose record no bucket accepts knows the tip its fetch found.
//
// Not parallel: the Cloud Storage and metadata clients read emulator endpoints from the process
// environment, and the fixture replaces http.DefaultTransport to answer the GitHub lookup.
func TestDirectRouteFailureNamesTheTargetItKnew(t *testing.T) {
	const job = "cgb-full-target-known"
	for _, failure := range []string{"the request names another commit", "no bucket accepts the record"} {
		t.Run(failure, func(t *testing.T) {
			f := newTargetFixture(t, job)
			req := f.req
			tip := f.commits[1]
			pod := targetFirstPod
			if failure == "the request names another commit" {
				if err := Execute(t.Context(), jobspec.Full, req, io.Discard); err != nil {
					t.Fatal(err)
				}
				pod = targetSecondPod
				t.Setenv("POD_UID", pod)
				req.Attempt, req.Commit = 2, f.commits[0]
			} else {
				f.refuseTarget(t, http.MethodPost, publicationCentral, http.StatusForbidden)
				f.refuseTarget(t, http.MethodPost, publicationWest, http.StatusForbidden)
			}
			if err := Execute(t.Context(), jobspec.Full, req, io.Discard); err == nil {
				t.Fatalf("control: the attempt where %s succeeded", failure)
			}
			if got := f.fetches(t); len(got) != 1 || !strings.HasSuffix(got[0], " origin refs/heads/main") {
				t.Fatalf("control: the attempts fetched %q, want one fetch of the branch", got)
			}
			receipt := f.receipt(t, job, pod)
			fetch := f.fetchReceipt(t, job, pod)
			if receipt.Outcome != "source" || receipt.target() != tip || string(fetch["targetCommit"]) != strconv.Quote(tip) || string(fetch["defaultBranch"]) != `"main"` {
				t.Fatalf("the Job knew target %s; its run result (outcome %q) names %s and its fetch receipt names %s on branch %s",
					tip, receipt.Outcome, receipt.target(), fetch["targetCommit"], fetch["defaultBranch"])
			}
		})
	}
}

// Review finding 5: the skip check reads the indexes of both configured buckets, also when the
// Job publishes to one of them. It skips only when the newest usable entry names the target in
// each bucket the Job publishes to and no index withdrew that generation. A withdrawal in the
// other bucket, or an index there that it cannot read, is no skip, and the index it could not
// read is named in the Job's index reasons with no store text.
//
// Not parallel: the Cloud Storage and metadata clients read emulator endpoints from the process
// environment, and the fixture replaces http.DefaultTransport to answer the GitHub lookup.
func TestDirectRouteSkipCheckReadsBothConfiguredBuckets(t *testing.T) {
	const job = "cgb-target-skip-pair"
	for _, tc := range []struct {
		name      string
		publishTo []string
		change    string
		skip      bool
	}{
		{name: "both buckets, nothing withdrawn", publishTo: []string{"us-west1", "us-central1"}, skip: true},
		{name: "both buckets, withdrawn in central", publishTo: []string{"us-west1", "us-central1"}, change: "withdrawn"},
		{name: "west only, nothing withdrawn", publishTo: []string{"us-west1"}, skip: true},
		{name: "west only, withdrawn in central", publishTo: []string{"us-west1"}, change: "withdrawn"},
		{name: "west only, central's index unreadable", publishTo: []string{"us-west1"}, change: "unreadable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTargetFixture(t, job)
			if err := Execute(t.Context(), jobspec.Full, f.req, io.Discard); err != nil {
				t.Fatalf("the run that publishes the tip failed: %v", err)
			}
			target := f.commits[1]
			switch tc.change {
			case "withdrawn":
				generation := readPublicationIndex(t, f.store, publicationCentral, f.engine).Entries[0].Generation
				if err := f.store.WithdrawFromExistingIndex(t.Context(), publicationCentral, publicationRepo, publicationRepositoryID, f.engine, generation); err != nil {
					t.Fatal(err)
				}
			case "unreadable":
				f.refuseRead(publicationCentral, publicationIndex(f.engine), http.StatusForbidden, -1)
			}
			req := f.req
			req.Test, req.ProductionBuckets = false, f.req.Buckets
			req.TestBuckets = codegraphbases.BucketPair{"us-west1": "example-test-west", "us-central1": "example-test-central"}
			req.Buckets = codegraphbases.BucketPair{}
			for _, region := range tc.publishTo {
				req.Buckets[region] = f.req.Buckets[region]
			}
			client, err := codegraphbases.NewClient(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = client.Close() })
			task := &buildJob{kind: jobspec.Full, request: req}
			backend := jobStorage{store: &codegraphbases.Store{Client: client, Now: f.fake.now}, request: req, job: task}
			if got := backend.newestNamesTarget(t.Context(), target); got != tc.skip {
				t.Fatalf("the skip check publishing to %v = %t, want %t", tc.publishTo, got, tc.skip)
			}
			if tc.change != "unreadable" {
				return
			}
			unread := "gs://" + publicationCentral + "/" + publicationIndex(f.engine)
			if !slices.ContainsFunc(task.indexReasons, func(reason string) bool { return strings.Contains(reason, unread) }) ||
				slices.ContainsFunc(task.indexReasons, func(reason string) bool { return strings.Contains(reason, targetTestPlanted) }) {
				t.Fatalf("index reasons = %q, want one naming %s with no store text", task.indexReasons, unread)
			}
		})
	}
}

// Review finding 6: a branch read from a stored target record is store content. When a record
// names another branch than the run's, whether the Job finds it in its record read or in the
// read-back after its create was refused, the Job refuses the attempt as a source failure before
// any build, and the branch reaches neither the returned error, the run result's reason nor the
// Job's output; the returned error keeps it behind Unwrap.
//
// Not parallel: the Cloud Storage and metadata clients read emulator endpoints from the process
// environment, and the fixture replaces http.DefaultTransport to answer the GitHub lookup.
func TestDirectRouteWithholdsTheBranchAStoredRecordNames(t *testing.T) {
	const job = "cgb-full-target-stored-branch"
	const marker = "PRIVATE FIXTURE TEXT in a stored branch"
	for _, found := range []string{"the record read", "the read-back after a refused create"} {
		t.Run(found, func(t *testing.T) {
			f := newTargetFixture(t, job)
			name := f.targetName(t, f.req.Run)
			body := f.targetBody(t, sourcetarget.Target{
				Commit: f.commits[1], DefaultBranch: marker, RepositoryID: publicationRepositoryID, Run: f.req.Run,
				Job: job, PodUID: targetSecondPod, RecordedAt: f.fake.now(),
			})
			primary := f.req.Buckets[f.req.Buckets.Regions()[0]]
			if found == "the record read" {
				f.fake.put(primary, name, body, f.fake.now())
			} else {
				f.fake.beforeWrite(primary, name, func() { f.fake.put(primary, name, body, f.fake.now()) })
			}
			var output bytes.Buffer
			err := Execute(t.Context(), jobspec.Full, f.req, &output)
			receipt := f.receipt(t, job, targetFirstPod)
			if err == nil || receipt.Outcome != "source" || len(f.builds(t)) != 0 {
				t.Fatalf("control: a record on another branch gave %v, run result outcome %q, builds %q; want a source refusal before any build", err != nil, receipt.Outcome, f.builds(t))
			}
			if found == "the record read" && len(f.fetches(t)) != 0 {
				t.Fatalf("control: the Job fetched %d times after its record read found another branch", len(f.fetches(t)))
			}
			if strings.Contains(err.Error(), marker) || strings.Contains(receipt.Reason, marker) || strings.Contains(output.String(), marker) {
				t.Fatalf("the stored branch reached the Job's error %q, reason %q or output %q", err, receipt.Reason, output.String())
			}
			var withheld *typedReason
			if !errors.As(err, &withheld) || withheld.Unwrap() == nil || !strings.Contains(withheld.Unwrap().Error(), marker) {
				t.Fatalf("the Job's error %q keeps no wrapped error that names the stored branch", err)
			}
		})
	}
}

// Review finding 7: when no receipt bucket accepts a phase receipt, the Job fails as a source
// failure, and the storage service's error text reaches neither the returned error nor the run
// result's reason; the returned error keeps it behind Unwrap. The refused receipt is the index
// phase's, which the direct route runs after its fetch: the run result still names the target and
// no engine build runs.
//
// Not parallel: the Cloud Storage and metadata clients read emulator endpoints from the process
// environment, and the fixture replaces http.DefaultTransport to answer the GitHub lookup.
func TestPhaseReceiptWriteFailureWithholdsTheStoreText(t *testing.T) {
	const job = "cgb-full-target-receipts"
	f := newTargetFixture(t, job)
	f.refuseReceiptsOf("index")
	err := Execute(t.Context(), jobspec.Full, f.req, io.Discard)
	receipt := f.receipt(t, job, targetFirstPod)
	if err == nil || f.phaseRefusals.Load() != 2 || receipt.Outcome != "source" || receipt.target() != f.commits[1] || len(f.builds(t)) != 0 {
		t.Fatalf("control: want both index receipt writes refused after the fetch and before any build; error %t, %d refusals, outcome %q, target %s, builds %q",
			err != nil, f.phaseRefusals.Load(), receipt.Outcome, receipt.target(), f.builds(t))
	}
	if strings.Contains(err.Error(), targetTestPlanted) || strings.Contains(receipt.Reason, targetTestPlanted) {
		t.Fatalf("the store's error text reached the Job's error %q or the reason %q", err, receipt.Reason)
	}
	var withheld *typedReason
	if !errors.As(err, &withheld) || withheld.Unwrap() == nil || !strings.Contains(withheld.Unwrap().Error(), targetTestPlanted) {
		t.Fatalf("the Job's error %q keeps no wrapped error with the store's answer", err)
	}
}
