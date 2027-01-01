package builder

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
)

func TestDiskPeakIsUnknownAfterTransientGrandchildAllocation(t *testing.T) {
	fake, store := newPublicationStore(t)
	j := testBuildJob(jobspec.Update)
	j.request.Engine = publicationEngine()
	j.request.Test, j.request.MeasureCompression = true, true
	j.result.Job = "example-update"
	j.receiptBuckets[0] = publicationWest
	scratch := t.TempDir()
	path := filepath.Join(scratch, "temporary-allocation")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	sampler := newDiskAllocationSampler(scratch)
	sampler.walk = diskProcessTable{root: os.Getpid()}.openAllocation
	j.receipts = j.phaseRecorder(store, sampler)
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
	if err := file.Close(); err != nil {
		t.Fatal(err)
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
	if runtime.GOOS == "linux" && (got.DiskAllocatedLowerBound == nil || *got.DiskAllocatedLowerBound != 0) {
		t.Fatalf("closed allocation must leave a zero descriptor bound: %s", obj.body)
	}
	for _, key := range []string{"diskFirstFreeBytes", "diskMinFreeBytes", "diskSamples", "diskSampleErrors"} {
		if _, present := got.Counts[key]; present {
			t.Errorf("uncertified %s remained in the phase receipt: %s", key, obj.body)
		}
	}
}

func TestPhaseReportsOpenAllocationLowerBound(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("descriptor allocation requires Linux procfs")
	}
	for _, tc := range []struct {
		name                  string
		count                 string
		bytes                 int64
		closeBeforeCompletion bool
		unavailable           bool
	}{
		{name: "held_unlinked_grandchild", count: "8", bytes: 8 << 20},
		{name: "no_allocation", count: "0"},
		{name: "sample_survives_close", count: "8", bytes: 8 << 20, closeBeforeCompletion: true},
		{name: "unavailable_walk", count: "0", unavailable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, store := newPublicationStore(t)
			j := testBuildJob(jobspec.Update)
			j.request.Engine = publicationEngine()
			j.request.Test, j.request.MeasureCompression = true, true
			j.result.Job = "example-update"
			j.receiptBuckets[0] = publicationWest
			scratch := t.TempDir()
			outside := filepath.Join(t.TempDir(), "outside")
			observedScratch := scratch
			if tc.unavailable {
				observedScratch = filepath.Join(scratch, "missing")
			}
			var table diskProcessTable
			sampler := newDiskAllocationSampler(observedScratch)
			sampler.walk = func(scratch string) (int64, bool) { return table.openAllocation(scratch) }
			j.receipts = j.phaseRecorder(store, sampler)
			if err := j.recordEnginePhase(t.Context(), enginePhase{Event: "start", Name: "parse"}); err != nil {
				t.Fatal(err)
			}

			cmd := exec.CommandContext(t.Context(), "sh", "-eu", "-c", `
sh -eu -c '
  exec 3>"$1" 4>"$3"
  if [ "$2" != 0 ]; then dd if=/dev/zero bs=1048576 count="$2" >&3 2>/dev/null; fi
  dd if=/dev/zero bs=1048576 count=1 >&4 2>/dev/null
  rm "$1"
  exec 5>&3
  # The test samples when it reads the witness, so the shell prints it
  # only after the command substitution has reaped stat.
  witness=$(stat -Lc "%b %h" /proc/self/fd/3)
  echo "$witness $$"
  read -r release
  [ "$release" = release ]
' grandchild "$1" "$2" "$3"
:`, "child", filepath.Join(scratch, "allocation"), tc.count, outside)
			input, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			witness, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			cmd.Stderr = os.Stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = input.Close()
				if cmd.ProcessState == nil {
					_ = cmd.Wait()
				}
			})
			var blocks, links, grandchild int64
			if _, err := fmt.Fscan(witness, &blocks, &links, &grandchild); err != nil || blocks*512 != tc.bytes || links != 0 {
				t.Fatalf("grandchild witness: %d allocated bytes, %d links, error %v, want %d bytes and no links", blocks*512, links, err, tc.bytes)
			}
			if children := diskTestChildren(t, int(grandchild)); len(children) != 0 {
				t.Fatalf("grandchild %d still has children %v when the test samples; a child that is exiting hides its descriptors and makes the walk incomplete", grandchild, children)
			}
			table = diskProcessTable{root: os.Getpid(), pids: []int{cmd.Process.Pid, int(grandchild)}}
			complete := func() {
				t.Helper()
				if err := j.recordEnginePhase(t.Context(), enginePhase{Event: "complete", Name: "parse"}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.closeBeforeCompletion {
				j.receipts.allocations.sample()
			} else {
				complete()
			}
			if _, err := fmt.Fprintln(input, "release"); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); err != nil {
				t.Fatal(err)
			}
			if tc.closeBeforeCompletion {
				complete()
			}
			name := publicationRunPrefix + j.request.Engine.Hash + "/example-update/" + fixturePodUID + ".phase-2.json"
			stored, ok := fake.object(publicationWest, name)
			if !ok {
				t.Fatal("missing completed parse receipt")
			}
			var receipt struct {
				DiskPeak                string `json:"diskPeak"`
				DiskAllocatedLowerBound *int64 `json:"diskAllocatedLowerBound"`
			}
			if err := json.Unmarshal(stored.body, &receipt); err != nil {
				t.Fatal(err)
			}
			if tc.unavailable {
				if receipt.DiskPeak != "UNKNOWN" || receipt.DiskAllocatedLowerBound != nil {
					t.Errorf("unavailable walk must omit the numeric bound: %s", stored.body)
				}
				return
			}
			if receipt.DiskPeak != "UNKNOWN" || receipt.DiskAllocatedLowerBound == nil || *receipt.DiskAllocatedLowerBound != tc.bytes {
				t.Errorf("want diskAllocatedLowerBound %d and diskPeak UNKNOWN, got %s", tc.bytes, stored.body)
			}
		})
	}
}

func diskTestChildren(t *testing.T, parent int) []int {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	var children []int
	var sawParent bool
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		body, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "stat"))
		if err != nil {
			continue
		}
		text := string(body)
		fields := strings.Fields(text[strings.LastIndexByte(text, ')')+1:])
		sawParent = sawParent || pid == parent
		if len(fields) > 1 && fields[1] == strconv.Itoa(parent) {
			children = append(children, pid)
		}
	}
	if !sawParent {
		t.Fatalf("the scan of /proc for the children of %d did not see %d itself", parent, parent)
	}
	return children
}
