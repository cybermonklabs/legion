package builder

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
	"k8s.io/apimachinery/pkg/api/resource"
)

// pipelineEngine stands in for the companion engine in tests that run the builder's production
// build path (jobStorage.build): engine download, checkout of a staged source bundle, the engine
// build and compression. Its work directory is the Job's scratch directory. There it records the
// verb and environment of each command in engine-invocations, and it seals the manifest that the
// test leaves in engine-manifest.json. When the test leaves engine-stderr there, the build writes
// those bytes to stderr and exits 1. When the test gives the pod's stderr the file pod-stderr
// there, the build copies it to pod-stderr-at-start as it starts; when the test leaves
// engine-exit there, the build then exits with the status that file holds.
const pipelineEngine = `#!/bin/sh
set -eu
work=$(dirname "$(dirname "$1")")
{ printf 'invocation %s\n' "$3"; env; printf 'end\n'; } >> "$work/engine-invocations"
shift
if [ "$2" = engine-id ]; then
  printf '%s\n' '{"engine":{"cli":"fixture"},"hash":"` + fixtureEngineHash + `"}'
  exit
fi
[ "$2" = build ] && [ "$#" = 8 ]
if [ -f "$work/pod-stderr" ]; then cp "$work/pod-stderr" "$work/pod-stderr-at-start"; fi
if [ -f "$work/engine-exit" ]; then exit "$(cat "$work/engine-exit")"; fi
if [ -f "$work/engine-stderr" ]; then
  cat "$work/engine-stderr" >&2
  exit 1
fi
printf '%s\n' '{"event":"start","phase":"parse","wallMs":0}' '{"phase":"parse","wallMs":5}' >> "$CODEGRAPH_TRACE_SHARED_PHASES"
store=$(sed -n 's/.*"store":"\([^"]*\)".*/\1/p' "$CODEGRAPH_SHARED_CONFIG")
dir="$store/$4/bases/$8"
mkdir -p "$dir"
printf 'sealed data\n' > "$dir/codegraph.db"
chmod 400 "$dir/codegraph.db"
: > "$dir/lease"
cp "$work/engine-manifest.json" "$dir/manifest.json"
cat "$dir/manifest.json"
`

// pipelineFixture is a full build Job whose engine is pipelineEngine and whose source is a
// one-commit bundle staged in fake Cloud Storage. tree is that commit's tree, read with git from
// the fixture repository.
type pipelineFixture struct {
	fake       *publicationStorage
	store      *codegraphbases.Store
	job        *buildJob
	scratch    string
	generation string
	tree       string
}

func newPipelineFixture(t *testing.T) *pipelineFixture {
	t.Helper()
	return newPipelineFixtureWithEngine(t, pipelineEngine)
}

// newPipelineFixtureWithEngine is newPipelineFixture with runtime as the engine's Node runtime.
func newPipelineFixtureWithEngine(t *testing.T, runtime string) *pipelineFixture {
	t.Helper()
	origin, _, commit, _ := sourceFixture(t)
	root := t.TempDir()
	staged := filepath.Join(root, "staged")
	sourceFixtureGit(t, root, "init", "-q", staged)
	sourceFixtureGit(t, staged, "fetch", "--depth=1", "file://"+origin, commit)
	sourceFixtureGit(t, staged, "update-ref", "refs/heads/staged", commit)
	bundlePath := filepath.Join(root, "staged.bundle")
	sourceFixtureGit(t, staged, "bundle", "create", bundlePath, "refs/heads/staged")
	bundle, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	fake, store := newPublicationStore(t)
	const bundleBucket, bundleObject = "example-source", "codegraph-source/pipeline.bundle"
	fake.put(bundleBucket, bundleObject, bundle, fake.now())
	archive := writeReleaseArchive(t, runtime, "")
	engine := engineFixtureInputs(t, archive, fmt.Sprintf("%x", sha256.Sum256(archive)))

	j := testBuildJob(jobspec.Full)
	j.request = Request{
		Repo: fixtureRepo, RepositoryID: fixtureRepoID, Attempt: 1, Commit: commit, DefaultBranch: "main",
		Engine:        codegraphbases.Engine{Hash: engine.EngineHash, Release: engine.Release, Settings: engine.Settings},
		ArchiveSHA256: engine.ArchiveSHA256, ReleaseBaseURL: engine.ReleaseBaseURL,
		Bundle:  &SourceBundle{Bucket: bundleBucket, Object: bundleObject, RepositoryID: fixtureRepoID},
		Sources: codegraphbases.Sources{Revision: 1, Sources: []codegraphbases.Source{}},
		Buckets: codegraphbases.BucketPair{"example-west": publicationWest, "example-central": publicationCentral},
	}
	p := &pipelineFixture{fake: fake, store: store, job: j, scratch: t.TempDir(), generation: "6f7c58a4-0c6e-4f4e-9d61-2b8f6c3a9e15",
		tree: sourceFixtureGit(t, origin, "rev-parse", commit+"^{tree}")}
	j.result.Job, j.result.RepositoryID, j.result.Generation = "example-build", fixtureRepoID, p.generation
	manifest := fmt.Sprintf(`{"repo":%q,"repositoryId":%d,"generation":%q,"parent":null,"commit":%q,"tree":%q,"engine":%s,"extractionInputs":[],"resolutionInputs":[],"files":[]}`,
		fixtureRepo, fixtureRepoID, p.generation, commit, p.tree, publicationEngineJSON)
	if err := os.WriteFile(filepath.Join(p.scratch, "engine-manifest.json"), []byte(manifest+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return p
}

// backend is the Job's storage side, as Execute makes it, with stderr in place of the pod's stderr.
func (p *pipelineFixture) backend(stderr io.Writer, report *measurementReport) jobStorage {
	return jobStorage{store: p.store, request: p.job.request, stderr: stderr, scratch: p.scratch, measurements: report, job: p.job}
}

func (p *pipelineFixture) invocations(t *testing.T) []fixtureInvocation {
	t.Helper()
	return fixtureInvocations(t, filepath.Join(p.scratch, "engine-invocations"))
}

// Ruling 191 item 7 and the s4 lead's decision on INFRA-6812: before the engine starts, the pod's
// stderr has one line with the memory bound and the measurements object has its values, so a
// build that runs out of memory (exit 134) still leaves both. The bound B is three quarters of
// the Job's memory limit, whose source the line names. The line splits the isolates that can be
// alive at once: the main thread, and two parse isolates for the one parse worker, because the
// parse pool starts a worker's replacement before the old worker exits; no store writer and no
// liveness watchdog, which the builder turns off. Each isolate gets X, floor(B / N) in whole MiB,
// and the engine runs with exactly that, NODE_OPTIONS=--max-old-space-size=<X in MiB>, and with
// CODEGRAPH_PARSE_WORKERS=1, CODEGRAPH_NO_WATCHDOG=1 and CODEGRAPH_NO_STORE_WORKER=1.
func TestBuildShowsTheMemoryBoundBeforeTheEngineStarts(t *testing.T) {
	const mainIsolates, parseWorkers, storeWriters, watchdogs = 1, 1, 0, 0
	const parseIsolates = 2 * parseWorkers // each worker and the replacement that overlaps it
	const isolates = mainIsolates + parseIsolates + storeWriters + watchdogs
	pins := map[string]string{
		"CODEGRAPH_PARSE_WORKERS": strconv.Itoa(parseWorkers), "CODEGRAPH_NO_WATCHDOG": "1", "CODEGRAPH_NO_STORE_WORKER": "1",
	}
	boundLine := regexp.MustCompile(`(?m)^codegraph memory bound: ([0-9]+) bytes for ([0-9]+) isolates ` +
		`\(main ([0-9]+), parse ([0-9]+) for ([0-9]+) worker counting the swap overlap, store writer ([0-9]+), watchdog ([0-9]+)\), ` +
		`([0-9]+) bytes each \((.+)\)$`)
	for _, exit := range []int{0, 134} {
		t.Run(fmt.Sprintf("engine exit %d", exit), func(t *testing.T) {
			p := newPipelineFixture(t)
			if exit != 0 {
				if err := os.WriteFile(filepath.Join(p.scratch, "engine-exit"), []byte(strconv.Itoa(exit)), 0600); err != nil {
					t.Fatal(err)
				}
			}
			podPath := filepath.Join(p.scratch, "pod-stderr")
			pod, err := os.Create(podPath)
			if err != nil {
				t.Fatal(err)
			}
			defer pod.Close()
			report := &measurementReport{Compression: []compressionRow{}}
			prepared, err := p.backend(pod, report).build(t.Context(), p.job, p.generation)
			var exitErr *exec.ExitError
			switch {
			case exit == 0 && err != nil:
				t.Fatalf("build: %v", err)
			case exit == 0:
				defer prepared.generation.Close()
			case !errors.As(err, &exitErr) || exitErr.ExitCode() != exit:
				t.Fatalf("build error = %v, want the engine's exit status %d", err, exit)
			}

			atStart, err := os.ReadFile(filepath.Join(p.scratch, "pod-stderr-at-start"))
			if err != nil {
				t.Fatalf("the engine did not start: %v", err)
			}
			lines := boundLine.FindAllStringSubmatch(string(atStart), -1)
			if len(lines) != 1 {
				t.Fatalf("pod stderr when the engine started has %d memory bound lines, want 1:\n%s", len(lines), atStart)
			}
			line := lines[0]
			var values [8]int64
			for i := range values {
				if values[i], err = strconv.ParseInt(line[i+1], 10, 64); err != nil {
					t.Fatalf("memory bound line %q: %v", line[0], err)
				}
			}
			budget, n, each, source := values[0], values[1], values[7], line[9]
			if split := [6]int64(values[1:7]); split != [6]int64{isolates, mainIsolates, parseIsolates, parseWorkers, storeWriters, watchdogs} {
				t.Fatalf("memory bound line %q splits %d isolates as main %d, parse %d for %d workers, store writer %d, watchdog %d; want %d as %d, %d for %d, %d, %d",
					line[0], split[0], split[1], split[2], split[3], split[4], split[5], isolates, mainIsolates, parseIsolates, parseWorkers, storeWriters, watchdogs)
			}
			limit := memoryLimitFromSource(t, source)
			wantBudget := new(big.Int).Div(new(big.Int).Mul(big.NewInt(limit), big.NewInt(3)), big.NewInt(4))
			if big.NewInt(budget).Cmp(wantBudget) != 0 || each != heapShareMiB(limit, isolates)<<20 {
				t.Fatalf("memory bound line %q for a memory limit of %d bytes; want a budget of %s bytes and %d bytes for each isolate",
					line[0], limit, wantBudget, heapShareMiB(limit, isolates)<<20)
			}
			// N × X ≤ B ≤ 0.75 × L.
			if all := new(big.Int).Mul(big.NewInt(n), big.NewInt(each)); all.Cmp(big.NewInt(budget)) > 0 ||
				new(big.Int).Mul(big.NewInt(budget), big.NewInt(4)).Cmp(new(big.Int).Mul(big.NewInt(limit), big.NewInt(3))) > 0 {
				t.Fatalf("memory bound line %q: %s bytes for all isolates, budget %d bytes, memory limit %d bytes; want N × X ≤ B ≤ 0.75 L",
					line[0], all, budget, limit)
			}
			whole, err := os.ReadFile(podPath)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(boundLine.FindAllString(string(whole), -1)); got != 1 || strings.Contains(string(whole), "codegraph heap limit:") {
				t.Fatalf("pod stderr has %d memory bound lines, want 1 and no other heap line:\n%s", got, whole)
			}

			var invocation *fixtureInvocation
			for _, recorded := range p.invocations(t) {
				if recorded.verb == "build" {
					invocation = &recorded
				}
			}
			if invocation == nil {
				t.Fatal("codegraph base build did not run")
			}
			wantOption := "--max-old-space-size=" + strconv.FormatInt(each>>20, 10)
			if got := invocation.values("NODE_OPTIONS"); !slices.Equal(got, []string{wantOption}) {
				t.Fatalf("codegraph base build ran with NODE_OPTIONS %q; want exactly [%q] from the bound line", got, wantOption)
			}
			for name, want := range pins {
				if got := invocation.values(name); !slices.Equal(got, []string{want}) {
					t.Fatalf("codegraph base build ran with %s %q, want exactly [%q]", name, got, want)
				}
			}

			if err := p.job.saveMeasurements(t.Context(), p.generation, p.store, report, io.Discard); err != nil {
				t.Fatal(err)
			}
			name, err := codegraphbases.MeasurementsObjectName(fixtureRepo, fixtureRepoID, fixtureEngineHash, p.job.result.Job, p.generation)
			if err != nil {
				t.Fatal(err)
			}
			for _, bucket := range []string{publicationWest, publicationCentral} {
				object, ok := p.fake.object(bucket, name)
				var stored struct {
					Each     json.RawMessage `json:"nodeHeapLimitBytes"`
					Budget   json.RawMessage `json:"nodeHeapBudgetBytes"`
					Isolates json.RawMessage `json:"nodeIsolates"`
					Parse    json.RawMessage `json:"parseWorkers"`
					Source   *string         `json:"nodeHeapLimitSource"`
				}
				if !ok || json.Unmarshal(object.body, &stored) != nil || string(stored.Each) != line[8] || string(stored.Budget) != line[1] ||
					string(stored.Isolates) != line[2] || string(stored.Parse) != line[5] || stored.Source == nil || *stored.Source != source {
					t.Fatalf("%s measurements %s = %s; want the values of the bound line %q", bucket, name, object.body, line[0])
				}
			}
		})
	}
}

// memoryLimitFromSource is the memory limit that a memory bound line names as its source: the
// byte count in that cgroup file, or the memory limit that jobspec renders for "job-memory".
func memoryLimitFromSource(t *testing.T, source string) int64 {
	t.Helper()
	if source == "job-memory" {
		rendered := resource.MustParse(jobspec.JobMemory)
		return rendered.Value()
	}
	body, err := os.ReadFile(source)
	if err != nil {
		t.Fatalf("memory bound source %s: %v", source, err)
	}
	limit, err := strconv.ParseInt(strings.TrimSpace(string(body)), 10, 64)
	if err != nil {
		t.Fatalf("memory bound source %s holds %q, not a byte count", source, body)
	}
	return limit
}

// Ruling 145: engine stderr can hold repository paths and source text. When the engine fails, the
// stderr it wrote reaches neither the pod's stderr, nor the error that main prints there, nor the
// run result's reason, which the builder writes to the CodeGraph buckets and the scheduler copies
// into Dispatch. The error carries the stderr's size and SHA-256 in its place.
func TestEngineFailureKeepsItsStderrOutOfPodOutputAndReceipts(t *testing.T) {
	p := newPipelineFixture(t)
	planted := []byte("planted-private-path/src/secret-file.ts: unexpected token\n")
	if err := os.WriteFile(filepath.Join(p.scratch, "engine-stderr"), planted, 0600); err != nil {
		t.Fatal(err)
	}
	p.job.receiptBuckets = [2]string{publicationWest, publicationCentral}
	var pod bytes.Buffer
	err := p.job.run(t.Context(), p.backend(&pod, nil).operations(jobspec.Full, p.generation, p.job.result.Job, p.job.result.PodUID))
	if err == nil {
		t.Fatalf("the Job succeeded although the engine build exited 1\npod stderr:\n%s", &pod)
	}
	builds := 0
	for _, invocation := range p.invocations(t) {
		if invocation.verb == "build" {
			builds++
		}
	}
	if builds != 1 {
		t.Fatalf("the engine ran build %d times, want 1: the Job failed before the engine (%v)", builds, err)
	}
	var failure *EngineFailure
	if !errors.As(err, &failure) || failure.Verb != "build" || !bytes.Equal(failure.Diagnostic, planted) {
		t.Fatalf("the Job's error does not keep the engine's stderr in an EngineFailure: %#v", err)
	}
	if saveErr := p.job.saveReceipts(t.Context(), p.generation, p.store, nil, &pod); saveErr != nil {
		t.Fatal(saveErr)
	}
	name, nameErr := codegraphbases.RunResultObjectName(fixtureRepo, fixtureRepoID, fixtureEngineHash, p.job.result.Job, p.job.result.PodUID)
	if nameErr != nil {
		t.Fatal(nameErr)
	}
	receipt, ok := p.fake.object(publicationWest, name)
	if !ok {
		t.Fatalf("no run result at %s", name)
	}

	size := strconv.Itoa(len(planted)) + " bytes"
	digest := fmt.Sprintf("%x", sha256.Sum256(planted))
	for _, output := range []struct{ name, text string }{
		{"the Job's error", err.Error()},
		{"the pod's stderr", pod.String()},
		{"the run result's reason", p.job.result.Reason},
		{"the stored run result", string(receipt.body)},
	} {
		for _, private := range []string{"planted-private-path", "secret-file.ts", "unexpected token"} {
			if strings.Contains(output.text, private) {
				t.Errorf("%s holds the engine's stderr text %q:\n%s", output.name, private, output.text)
			}
		}
	}
	for _, output := range []struct{ name, text string }{
		{"the Job's error", err.Error()},
		{"the run result's reason", p.job.result.Reason},
	} {
		if !strings.Contains(output.text, size) || !strings.Contains(output.text, "sha256 "+digest) {
			t.Errorf("%s = %q, want the engine stderr's size %q and sha256 %s", output.name, output.text, size, digest)
		}
	}
}
