package builder

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
)

// localPathMarker names the work directory that each test below gives the builder, so that a local
// path under it is recognizable wherever it lands.
const localPathMarker = "planted-local-workdir-5e1f0c"

// capturePhaseReceipts makes j keep each phase receipt that it emits.
func capturePhaseReceipts(j *buildJob) *[]phaseReceipt {
	var receipts []phaseReceipt
	j.receipts = &phaseRecorder{now: time.Now, write: func(_ context.Context, receipt phaseReceipt) error {
		receipts = append(receipts, receipt)
		return nil
	}}
	return &receipts
}

// refuteLocalPath checks one failed phase's run reason and phase receipts under ruling 145: the
// reason names the errno that the test provoked and holds no local path under the planted work
// directory, and no phase receipt holds that path. The receipts must include the failed phase's
// completion, so an empty capture cannot pass.
func refuteLocalPath(t *testing.T, reason string, class syscall.Errno, receipts []phaseReceipt, phase string) {
	t.Helper()
	if strings.Contains(reason, localPathMarker) {
		t.Errorf("run reason holds the local work directory %q:\n%s", localPathMarker, reason)
	}
	if !strings.Contains(reason, class.Error()) {
		t.Errorf("run reason %q does not name the failure class %q", reason, class.Error())
	}
	completed := false
	for _, receipt := range receipts {
		body, err := json.Marshal(receipt)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(body, []byte(localPathMarker)) {
			t.Errorf("phase receipt holds the local work directory %q: %s", localPathMarker, body)
		}
		completed = completed || (receipt.Phase == phase && receipt.Event == "complete")
	}
	if !completed {
		t.Errorf("no completion receipt for phase %q among %d receipts", phase, len(receipts))
	}
}

// Ruling 145: a run reason holds no local path. Each case gives the Job a work directory whose name
// is the marker and makes one build phase fail on a local file operation under it: the engine's
// work directory is a file (ENOTDIR), the staged source bundle already exists (EEXIST, a bare
// *fs.PathError), or the source checkout already exists (EEXIST, wrapped by the caller).
func TestRunReasonWithholdsLocalPathsOfFailedBuildPhases(t *testing.T) {
	for _, tc := range []struct {
		name  string
		plant func(t *testing.T, scratch string)
		class syscall.Errno
		phase string
	}{
		{"engine work directory is a file", func(t *testing.T, scratch string) {
			if err := os.WriteFile(scratch, nil, 0600); err != nil {
				t.Fatal(err)
			}
		}, syscall.ENOTDIR, "engine"},
		{"staged source bundle exists", func(t *testing.T, scratch string) {
			if err := os.Mkdir(scratch, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(scratch, "source.bundle"), nil, 0600); err != nil {
				t.Fatal(err)
			}
		}, syscall.EEXIST, "fetch"},
		{"source checkout exists", func(t *testing.T, scratch string) {
			if err := os.MkdirAll(filepath.Join(scratch, "source"), 0700); err != nil {
				t.Fatal(err)
			}
		}, syscall.EEXIST, "fetch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPipelineFixture(t)
			p.scratch = filepath.Join(t.TempDir(), localPathMarker)
			tc.plant(t, p.scratch)
			receipts := capturePhaseReceipts(p.job)
			err := p.job.run(t.Context(), p.backend(io.Discard, nil).operations(jobspec.Full, p.generation, p.job.result.Job, p.job.result.PodUID))
			if err == nil {
				t.Fatal("the Job succeeded with a planted local failure")
			}
			refuteLocalPath(t, p.job.result.Reason, tc.class, *receipts, tc.phase)
		})
	}
}

// The same holds for a failed publication: the update's compressed parse trace under the planted
// work directory is gone when the publication uploads it (ENOENT).
func TestRunReasonWithholdsTheLocalPathOfAFailedPublication(t *testing.T) {
	t.Parallel()
	fake, store := newPublicationStore(t)
	engine := publicationEngine()
	base := publishFixture(t, store, publicationWest, publicationEntry(1, 1, fake.now()), "parent base")
	entry := publicationEntry(2, 2, fake.now())
	entry.Kind, entry.Run, entry.Parent = string(jobspec.Update), "cgb-update-2", &base.Generation
	j := testBuildJob(jobspec.Update)
	j.request.Engine = engine
	j.request.Buckets = codegraphbases.BucketPair{"example-west": publicationWest}
	receipts := capturePhaseReceipts(j)
	b := jobStorage{store: store, request: j.request, stderr: io.Discard, job: j}
	prepared := preparedBuild{
		entry: entry, generation: preparePublicationFixture(t, entry, "delta base"),
		trace: filepath.Join(t.TempDir(), localPathMarker, "parse-trace.zst"),
	}
	err := j.publishRegions(t.Context(), []string{"example-west"}, nil, b.operations(jobspec.Update, entry.Generation, "example-update", fixturePodUID), prepared)
	if err == nil {
		t.Fatal("the publication succeeded without its parse trace")
	}
	refuteLocalPath(t, j.result.Reason, syscall.ENOENT, *receipts, string(jobspec.Update)+"-example-west")
}

// Execute writes the reason that the stored run result carries. Its scratch directory is under
// TMPDIR, here the planted work directory, and the engine seals no lease file, so the build phase
// fails on a local lstat (ENOENT). Neither the stored run result nor any other object in either
// bucket, the phase receipts included, may hold the planted directory.
//
// Not parallel: the Cloud Storage and metadata clients read emulator endpoints from the process environment.
func TestExecuteRunResultWithholdsLocalPaths(t *testing.T) {
	const job = "example-local-path-build"
	origin, _, commit, _ := sourceFixture(t)
	tree := sourceFixtureGit(t, origin, "rev-parse", commit+"^{tree}")
	const lease = `: > "$dir/lease"` + "\n"
	f := newExecuteBuildFixture(t, job, origin, commit, tree, "", func(runtime string) string {
		if !strings.Contains(runtime, lease) {
			t.Fatalf("the fixture engine does not write the lease with %q", lease)
		}
		return strings.Replace(runtime, lease, "", 1)
	})
	t.Setenv("POD_UID", fixturePodUID)
	tmp := filepath.Join(t.TempDir(), localPathMarker)
	if err := os.Mkdir(tmp, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", tmp)
	if err := Execute(t.Context(), jobspec.Full, f.req, io.Discard); err == nil {
		t.Fatal("the Job published a generation without its lease file")
	}
	result, err := f.store.ReadRunResult(t.Context(), publicationWest, publicationRepo, publicationRepositoryID, f.engine.Hash, job, fixturePodUID)
	if err != nil {
		t.Fatalf("read the failed build's run result: %v", err)
	}
	if strings.Contains(result.Reason, localPathMarker) {
		t.Errorf("stored run reason holds the local work directory %q:\n%s", localPathMarker, result.Reason)
	}
	if !strings.Contains(result.Reason, syscall.ENOENT.Error()) {
		t.Errorf("stored run reason %q does not name the failure class %q", result.Reason, syscall.ENOENT.Error())
	}
	receipts := 0
	for _, bucket := range f.req.Buckets {
		for name, object := range f.fake.bucketObjects(bucket) {
			if strings.Contains(name, ".phase-") {
				receipts++
			}
			if bytes.Contains(object.body, []byte(localPathMarker)) {
				t.Errorf("%s/%s holds the local work directory %q", bucket, name, localPathMarker)
			}
		}
	}
	if receipts == 0 {
		t.Error("neither bucket holds a phase receipt of the failed build")
	}
}
