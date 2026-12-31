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

const (
	jobCgroupRoot       = "/sys/fs/cgroup"
	jobCgroupMembership = "/proc/self/cgroup"
)

const nodeHeapSourceJobMemory = "job-memory"

const (
	engineParseWorkers  = 1
	engineParseIsolates = 2 * engineParseWorkers
	engineIsolates      = 1 + engineParseIsolates
)

const cgroupV1Unlimited = math.MaxInt64 &^ (64<<10 - 1)

type measurementReport struct {
	Compression         []compressionRow `json:"compression"`
	ProcessPeakRSSBytes int64            `json:"processPeakRSSBytes"`
	CgroupPeakBytes     *int64           `json:"cgroupPeakBytes"`
	CgroupFile          string           `json:"cgroupFile"`
	CgroupError         string           `json:"cgroupError,omitempty"`
	NodeHeapLimitBytes  int64            `json:"nodeHeapLimitBytes"`
	NodeHeapBudgetBytes int64            `json:"nodeHeapBudgetBytes"`
	NodeIsolates        int64            `json:"nodeIsolates"`
	ParseWorkers        int64            `json:"parseWorkers"`
	NodeHeapLimitSource string           `json:"nodeHeapLimitSource"`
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

type memoryBound struct {
	BudgetBytes  int64
	Isolates     int64
	ParseWorkers int64
	LimitBytes   int64
	Source       string
}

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
	budget := 3*(limit/4) + 3*(limit%4)/4
	return memoryBound{
		BudgetBytes: budget, Isolates: engineIsolates, ParseWorkers: engineParseWorkers,
		LimitBytes: budget / (engineIsolates * mebibyte) * mebibyte, Source: source,
	}
}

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
