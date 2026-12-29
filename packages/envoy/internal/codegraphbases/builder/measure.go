package builder

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
)

type measurementReport struct {
	Compression         []compressionRow `json:"compression"`
	ProcessPeakRSSBytes int64            `json:"processPeakRSSBytes"`
	CgroupPeakBytes     *int64           `json:"cgroupPeakBytes"`
	CgroupFile          string           `json:"cgroupFile"`
	CgroupError         string           `json:"cgroupError,omitempty"`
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

func (report *measurementReport) readMemory(cgroupMount string, membership []byte) {
	var group, file string
	var legacy bool
	for line := range strings.SplitSeq(string(membership), "\n") {
		hierarchy, rest, ok := strings.Cut(line, ":")
		controllers, member, hasMember := strings.Cut(rest, ":")
		if !ok || !hasMember {
			continue
		}
		if slices.Contains(strings.Split(controllers, ","), "memory") {
			group, file, legacy = member, "memory.max_usage_in_bytes", true
			break
		}
		if hierarchy == "0" && controllers == "" {
			group, file = member, "memory.peak"
		}
	}
	if !filepath.IsAbs(group) {
		report.CgroupError = "the Job's process does not name a cgroup memory membership"
		return
	}
	if legacy {
		cgroupMount = filepath.Join(cgroupMount, "memory")
	}
	path := filepath.Join(cgroupMount, filepath.Clean(group), file)
	body, err := os.ReadFile(path)
	report.CgroupFile = path
	if err != nil {
		report.CgroupError = err.Error()
		return
	}
	peak, err := strconv.ParseInt(strings.TrimSpace(string(body)), 10, 64)
	if err != nil || peak <= 0 {
		report.CgroupError = file + " did not contain a positive byte count"
		return
	}
	report.CgroupPeakBytes = &peak
}

func (report *measurementReport) measureJobMemory() {
	body, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		report.CgroupError = err.Error()
		return
	}
	report.readMemory("/sys/fs/cgroup", body)
}

func writeMeasurements(ctx context.Context, client *storage.Client, bucket, repo, engine, job, generation string, report measurementReport) error {
	base, err := codegraphbases.RunResultObjectName(repo, engine, job)
	if err != nil {
		return err
	}
	name := strings.TrimSuffix(base, ".json") + "." + generation + ".measurements.json"
	body, err := json.Marshal(report)
	if err != nil {
		return err
	}
	writer := client.Bucket(bucket).Object(name).If(storage.Conditions{DoesNotExist: true}).NewWriter(ctx)
	writer.ContentType = "application/json"
	if _, err := writer.Write(body); err != nil {
		_ = writer.CloseWithError(err)
		return err
	}
	return writer.Close()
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
		return writeMeasurements(ctx, store.Client, bucket, j.request.Repo, j.request.Engine.Hash, j.result.Job, generation, *report)
	}, "write measurements")
}
