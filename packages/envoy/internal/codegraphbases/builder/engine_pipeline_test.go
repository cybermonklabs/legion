package builder

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
)

// pipelineEngine stands in for the companion engine in tests that run the builder's production
// build path (jobStorage.build): engine download, checkout of a staged source bundle, the engine
// build and compression. Its work directory is the Job's scratch directory. There it records the
// verb and environment of each command in engine-invocations, and it seals the manifest that the
// test leaves in engine-manifest.json. When the test leaves engine-stderr there, the build writes
// those bytes to stderr and exits 1.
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
// one-commit bundle staged in fake Cloud Storage.
type pipelineFixture struct {
	fake       *publicationStorage
	store      *codegraphbases.Store
	job        *buildJob
	scratch    string
	generation string
}

func newPipelineFixture(t *testing.T) *pipelineFixture {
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
	archive := writeReleaseArchive(t, pipelineEngine, "")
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
	p := &pipelineFixture{fake: fake, store: store, job: j, scratch: t.TempDir(), generation: "6f7c58a4-0c6e-4f4e-9d61-2b8f6c3a9e15"}
	j.result.Job, j.result.RepositoryID, j.result.Generation = "example-build", fixtureRepoID, p.generation
	manifest := fmt.Sprintf(`{"repo":%q,"repositoryId":%d,"generation":%q,"parent":null,"commit":%q,"tree":%q,"engine":%s,"extractionInputs":[],"resolutionInputs":[],"files":[]}`,
		fixtureRepo, fixtureRepoID, p.generation, commit, strings.Repeat("b", 40), publicationEngineJSON)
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

// Plan v19 step 5 and ruling 191 item 7: the production build path records the Node heap limit
// that the engine ran with beside the peak, in the measurements object and on the pod's stderr.
func TestBuildRecordsTheNodeHeapLimitTheEngineRanWith(t *testing.T) {
	p := newPipelineFixture(t)
	var pod bytes.Buffer
	report := &measurementReport{Compression: []compressionRow{}}
	prepared, err := p.backend(&pod, report).build(t.Context(), p.job, p.generation)
	if err != nil {
		t.Fatalf("build: %v\npod stderr:\n%s", err, &pod)
	}
	defer prepared.generation.Close()

	var options []string
	for _, invocation := range p.invocations(t) {
		if invocation.verb == "build" {
			options = invocation.values("NODE_OPTIONS")
		}
	}
	if len(options) != 1 || !strings.HasPrefix(options[0], "--max-old-space-size=") {
		t.Fatalf("codegraph base build ran with NODE_OPTIONS %q, want one --max-old-space-size", options)
	}
	mib, err := strconv.ParseInt(strings.TrimPrefix(options[0], "--max-old-space-size="), 10, 64)
	if err != nil || mib <= 0 {
		t.Fatalf("codegraph base build ran with NODE_OPTIONS %q, want a positive MiB count", options)
	}
	heapBytes := strconv.FormatInt(mib<<20, 10)

	line := regexp.MustCompile(`(?m)^codegraph peak RSS: [0-9]+ bytes\ncodegraph heap limit: ([0-9]+) bytes \((.+)\)$`).FindStringSubmatch(pod.String())
	if line == nil || line[1] != heapBytes {
		t.Fatalf("pod stderr has no heap limit line of %s bytes after the peak RSS line:\n%s", heapBytes, &pod)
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
			Peak   json.RawMessage `json:"processPeakRSSBytes"`
			Bytes  json.RawMessage `json:"nodeHeapLimitBytes"`
			Source *string         `json:"nodeHeapLimitSource"`
		}
		if !ok || json.Unmarshal(object.body, &stored) != nil || stored.Peak == nil ||
			string(stored.Bytes) != heapBytes || stored.Source == nil || *stored.Source != line[2] {
			t.Fatalf("%s measurements %s = %s; want the peak beside nodeHeapLimitBytes %s and nodeHeapLimitSource %q",
				bucket, name, object.body, heapBytes, line[2])
		}
	}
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
