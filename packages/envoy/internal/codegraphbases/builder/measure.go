package builder

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
	"k8s.io/apimachinery/pkg/api/resource"
)

// The Job process's cgroup file system and its cgroup membership.
const (
	jobCgroupRoot       = "/sys/fs/cgroup"
	jobCgroupMembership = "/proc/self/cgroup"
)

// nodeHeapSourceJobMemory is the memory bound's source when it derives from jobspec.JobMemory.
const nodeHeapSourceJobMemory = "job-memory"

// The V8 isolates of `codegraph base build|update` that can be alive at once, with the engine
// pinned to engineParseWorkers parse workers, no liveness watchdog and no store writer thread:
// the main thread, and each parse worker with the replacement that the parse pool starts before
// the old worker exits (every 250 parses, after a crash and after a hard timeout).
const (
	engineParseWorkers  = 1
	engineParseIsolates = 2 * engineParseWorkers
	engineIsolates      = 1 + engineParseIsolates
)

// cgroupV1Unlimited is the smallest value that cgroup v1's memory.limit_in_bytes holds for a
// group with no limit: the largest whole number of pages in an int64, for pages up to 64 KiB.
const cgroupV1Unlimited = math.MaxInt64 &^ (64<<10 - 1)

type measurementReport struct {
	Compression         []compressionRow `json:"compression"`
	ProcessPeakRSSBytes int64            `json:"processPeakRSSBytes"`
	CgroupPeakBytes     *int64           `json:"cgroupPeakBytes"`
	CgroupFile          string           `json:"cgroupFile"`
	CgroupError         string           `json:"cgroupError,omitempty"`
	// The engine's memory bound, from engineMemoryBound, set before the engine starts.
	NodeHeapLimitBytes  int64  `json:"nodeHeapLimitBytes"`
	NodeHeapBudgetBytes int64  `json:"nodeHeapBudgetBytes"`
	NodeIsolates        int64  `json:"nodeIsolates"`
	ParseWorkers        int64  `json:"parseWorkers"`
	NodeHeapLimitSource string `json:"nodeHeapLimitSource"`
}

type compressionRow struct {
	Level    int     `json:"level"`
	Bytes    int64   `json:"bytes"`
	Seconds  float64 `json:"seconds"`
	Threads  int     `json:"threads"`
	RawBytes int64   `json:"rawBytes"`
}

func (j *buildJob) measurementReport() *measurementReport {
	if !j.request.Test || !j.request.MeasureCompression || (j.kind != jobspec.Full && j.kind != jobspec.Update) {
		return nil
	}
	return &measurementReport{Compression: []compressionRow{}}
}
func (report *measurementReport) addCompression(values []CompressionMeasurement) {
	for _, value := range values {
		report.Compression = append(report.Compression, compressionRow{
			Level: value.Level, Bytes: value.CompressedBytes, Seconds: value.Elapsed.Seconds(), Threads: 4, RawBytes: value.RawBytes,
		})
	}
}

// cgroupMemoryFile returns the path of a memory controller file of the cgroup that membership,
// the text of /proc/<pid>/cgroup, names: v1File under a cgroup v1 memory controller when
// membership names one, else v2File in the cgroup v2 group.
func cgroupMemoryFile(cgroupMount string, membership []byte, v2File, v1File string) (string, error) {
	var group, file string
	var legacy bool
	for line := range strings.SplitSeq(string(membership), "\n") {
		hierarchy, rest, ok := strings.Cut(line, ":")
		controllers, member, hasMember := strings.Cut(rest, ":")
		if !ok || !hasMember {
			continue
		}
		if slices.Contains(strings.Split(controllers, ","), "memory") {
			group, file, legacy = member, v1File, true
			break
		}
		if hierarchy == "0" && controllers == "" {
			group, file = member, v2File
		}
	}
	if !filepath.IsAbs(group) {
		return "", errors.New("the Job's process does not name a cgroup memory membership")
	}
	if legacy {
		cgroupMount = filepath.Join(cgroupMount, "memory")
	}
	return filepath.Join(cgroupMount, filepath.Clean(group), file), nil
}

func (report *measurementReport) readMemory(cgroupMount string, membership []byte) {
	path, err := cgroupMemoryFile(cgroupMount, membership, "memory.peak", "memory.max_usage_in_bytes")
	if err != nil {
		report.CgroupError = err.Error()
		return
	}
	body, err := os.ReadFile(path)
	report.CgroupFile = path
	if err != nil {
		report.CgroupError = err.Error()
		return
	}
	peak, err := strconv.ParseInt(strings.TrimSpace(string(body)), 10, 64)
	if err != nil || peak <= 0 {
		report.CgroupError = filepath.Base(path) + " did not contain a positive byte count"
		return
	}
	report.CgroupPeakBytes = &peak
}

// memoryBound is the bound on the V8 heaps of `codegraph base build|update` (ruling 191 item 7: a
// base build ran out of Node's default heap). `--max-old-space-size` caps each isolate, so the
// budget, three quarters of the Job's memory limit, is split evenly over the isolates that can be
// alive at once.
type memoryBound struct {
	BudgetBytes  int64  // B, floor(0.75 × the Job's memory limit)
	Isolates     int64  // N, the isolates that can be alive at once
	ParseWorkers int64  // P, the engine's parse workers
	LimitBytes   int64  // X, each isolate's old-space limit: floor(B / N) in whole MiB
	Source       string // the memory limit's cgroup file, or "job-memory"
}

// engineMemoryBound returns the engine's memory bound. The memory limit is that of the cgroup that
// membership names: cgroup v2 memory.max, or cgroup v1 memory.limit_in_bytes, and the source is
// that file's path. When the file cannot be read or sets no limit, it is jobspec.JobMemory, and
// the source is "job-memory".
func engineMemoryBound(cgroupMount string, membership []byte) memoryBound {
	jobMemory := resource.MustParse(jobspec.JobMemory)
	limit, source := jobMemory.Value(), nodeHeapSourceJobMemory
	if path, err := cgroupMemoryFile(cgroupMount, membership, "memory.max", "memory.limit_in_bytes"); err == nil {
		if body, err := os.ReadFile(path); err == nil {
			value, err := strconv.ParseInt(strings.TrimSpace(string(body)), 10, 64)
			if err == nil && value > 0 && value < cgroupV1Unlimited {
				limit, source = value, path
			}
		}
	}
	const mebibyte = 1 << 20
	// floor(3 × limit / 4), split so that 3 × limit cannot overflow.
	budget := 3*(limit/4) + 3*(limit%4)/4
	return memoryBound{
		BudgetBytes: budget, Isolates: engineIsolates, ParseWorkers: engineParseWorkers,
		LimitBytes: budget / (engineIsolates * mebibyte) * mebibyte, Source: source,
	}
}

// environment is what `codegraph base build|update` runs with to stay within the bound: the
// old-space limit of every isolate, and the pins that keep the isolates to Isolates.
func (b memoryBound) environment() []string {
	return []string{
		"NODE_OPTIONS=--max-old-space-size=" + strconv.FormatInt(b.LimitBytes>>20, 10),
		"CODEGRAPH_PARSE_WORKERS=" + strconv.FormatInt(b.ParseWorkers, 10),
		"CODEGRAPH_NO_WATCHDOG=1",
		"CODEGRAPH_NO_STORE_WORKER=1",
	}
}

// String is the bound's line on the pod's stderr. It names B, then N split into the main thread,
// the parse isolates for the parse workers, the store writer and the watchdog, then X.
func (b memoryBound) String() string {
	return fmt.Sprintf("codegraph memory bound: %d bytes for %d isolates (main 1, parse %d for %d worker counting the swap overlap, "+
		"store writer 0, watchdog 0), %d bytes each (%s)",
		b.BudgetBytes, b.Isolates, 2*b.ParseWorkers, b.ParseWorkers, b.LimitBytes, b.Source)
}

func (report *measurementReport) recordMemoryBound(b memoryBound) {
	report.NodeHeapLimitBytes, report.NodeHeapBudgetBytes = b.LimitBytes, b.BudgetBytes
	report.NodeIsolates, report.ParseWorkers, report.NodeHeapLimitSource = b.Isolates, b.ParseWorkers, b.Source
}

func (report *measurementReport) measureJobMemory() {
	body, err := os.ReadFile(jobCgroupMembership)
	if err != nil {
		report.CgroupError = err.Error()
		return
	}
	report.readMemory(jobCgroupRoot, body)
}

func writeMeasurements(ctx context.Context, store *codegraphbases.Store, bucket, repo string, repositoryID int64, engine, job, generation string, report measurementReport) error {
	name, err := codegraphbases.MeasurementsObjectName(repo, repositoryID, engine, job, generation)
	if err != nil {
		return err
	}
	return store.WriteReceipt(ctx, bucket, name, report)
}

func (j *buildJob) saveMeasurements(ctx context.Context, generation string, store *codegraphbases.Store, report *measurementReport, diag io.Writer) error {
	if report == nil {
		return nil
	}
	report.measureJobMemory()
	if report.CgroupError != "" {
		fmt.Fprintln(diag, "cgroup memory peak unavailable:", report.CgroupError)
	}
	return j.writeToBuckets(func(bucket string) error {
		return writeMeasurements(ctx, store, bucket, j.request.Repo, j.request.RepositoryID, j.request.Engine.Hash, j.result.Job, generation, *report)
	}, "write measurements")
}
