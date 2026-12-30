package builder

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
)

func TestPhaseReportsOpenAllocationLowerBound(t *testing.T) {
	fake, store := newPublicationStore(t)
	j := testBuildJob(jobspec.Update)
	j.request.Engine = publicationEngine()
	j.request.Test, j.request.MeasureCompression = true, true
	j.result.Job = "example-update"
	j.receiptBuckets[0] = publicationWest
	path := filepath.Join(t.TempDir(), "temporary-allocation")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	j.receipts = j.phaseRecorder(store, j.measurementReport() != nil)
	if err := j.recordEnginePhase(t.Context(), enginePhase{Event: "start", Name: "parse"}); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "sh", "-eu", "-c", `
sh -eu -c '
  dd if=/dev/zero bs=1048576 count=1 >&3 2>/dev/null
  rm "$1"
  exec 3>&-
' allocator "$1"
:`, "child", path)
	cmd.ExtraFiles = []*os.File{file}
	witness, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("allocate, unlink and close in the grandchild: %v (%s)", err, witness)
	}
	if err := file.Sync(); err != nil {
		t.Fatal(err)
	}
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Nlink != 0 || stat.Blocks < 2048 {
		t.Fatalf("grandchild did not prove an unlinked allocation of at least 1 MiB: %+v", info.Sys())
	}
	if err := j.recordEnginePhase(t.Context(), enginePhase{
		Event: "complete", Name: "parse", WallSeconds: 0.025,
		Counts: map[string]int64{"cpuMicros": 900, "parsedFiles": 3},
	}); err != nil {
		t.Fatal(err)
	}
	name := publicationRunPrefix + j.request.Engine.Hash + "/example-update/" + fixturePodUID + ".phase-2.json"
	obj, ok := fake.object(publicationWest, name)
	if !ok {
		t.Fatalf("no completed phase receipt at %s", name)
	}
	var got phaseReceipt
	if err := json.Unmarshal(obj.body, &got); err != nil {
		t.Fatal(err)
	}
	if got.Phase != "parse" || got.Event != "complete" || got.WallSeconds != 0.025 || got.Counts["parsedFiles"] != 3 || got.Counts["cpuMicros"] != 900 || got.Counts["completedPhases"] != 1 {
		t.Fatalf("unrelated measurements were lost: %s", obj.body)
	}
	if got.DiskPeak != "UNKNOWN" {
		t.Fatalf("disk peak = %q, want UNKNOWN after grandchild held %d unlinked allocated bytes: %s",
			got.DiskPeak, stat.Blocks*512, obj.body)
	}
	var allocation struct {
		Bytes *int64 `json:"diskAllocatedLowerBound"`
	}
	if err := json.Unmarshal(obj.body, &allocation); err != nil {
		t.Fatal(err)
	}
	if allocation.Bytes == nil || *allocation.Bytes < 1<<20 {
		t.Fatalf("completed phase omits the held scratch allocation: %s", obj.body)
	}
	for _, key := range []string{"diskFirstFreeBytes", "diskMinFreeBytes", "diskSamples", "diskSampleErrors"} {
		if _, present := got.Counts[key]; present {
			t.Errorf("uncertified %s remained in the phase receipt: %s", key, obj.body)
		}
	}
}
