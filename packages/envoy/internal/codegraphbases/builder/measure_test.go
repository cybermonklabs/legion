package builder

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
)

func TestCgroupPeakReadsTheJobGroup(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	group := filepath.Join(root, "kube", "builder")
	if err := os.MkdirAll(group, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "memory.peak"), []byte("8000000\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var report measurementReport
	report.readMemory(root, []byte("0::/kube/builder\n"))
	if report.CgroupPeakBytes != nil || report.CgroupError == "" {
		t.Fatal("Job without memory.peak got its parent cgroup's peak")
	}
	path := filepath.Join(group, "memory.peak")
	if err := os.WriteFile(path, []byte("4200000\n"), 0600); err != nil {
		t.Fatal(err)
	}
	report = measurementReport{}
	report.readMemory(root, []byte("0::/kube/builder\n"))
	if report.CgroupPeakBytes == nil || *report.CgroupPeakBytes != 4200000 || report.CgroupFile != path || report.CgroupError != "" {
		t.Fatalf("Job measurement = %+v", report)
	}
}

func TestCgroupPeakReadsLegacyJobMemory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	memory := filepath.Join(root, "memory")
	group := filepath.Join(memory, "kube", "builder")
	if err := os.MkdirAll(group, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(memory, "memory.max_usage_in_bytes"), []byte("8000000\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "memory.peak"), []byte("9000000\n"), 0600); err != nil {
		t.Fatal(err)
	}
	membership := []byte("0::/\n4:cpu,cpuacct:/other\n2:memory:/kube/builder\n")
	var report measurementReport
	report.readMemory(root, membership)
	if report.CgroupPeakBytes != nil || report.CgroupError == "" {
		t.Fatalf("Job without a legacy peak got another hierarchy's memory: %+v", report)
	}
	path := filepath.Join(group, "memory.max_usage_in_bytes")
	if err := os.WriteFile(path, []byte("4200000\n"), 0600); err != nil {
		t.Fatal(err)
	}
	report = measurementReport{}
	report.readMemory(root, membership)
	if report.CgroupPeakBytes == nil || *report.CgroupPeakBytes != 4200000 || report.CgroupFile != path || report.CgroupError != "" {
		t.Fatalf("Job measurement = %+v", report)
	}
}

func TestMeasurementIsSeparateFromRunResultAndOnlyForTestMode(t *testing.T) {
	t.Parallel()
	fake, store := newPublicationStore(t)
	j := testBuildJob(jobspec.Full)
	j.request.Buckets = codegraphbases.BucketPair{"west": publicationWest, "central": publicationCentral}
	j.request.TestBuckets = j.request.Buckets
	j.request.ProductionBuckets = codegraphbases.BucketPair{"west": "west-production", "central": "central-production"}
	j.request.Repo = publicationRepo
	j.request.Engine = publicationEngine()
	j.request.MeasureCompression = true
	j.result.Job = "example-build"
	generation := "5a16a63c-aea1-4da0-92ae-1beaaeda77e1"
	key := "runs/v1/" + publicationRepo + "/" + j.request.Engine.Hash + "/example-build." + generation + ".measurements.json"
	if err := j.saveMeasurements(t.Context(), generation, store, j.measurementReport(), io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, ok := fake.object(publicationWest, key); ok {
		t.Fatal("production mode wrote a test measurement despite the explicit flag")
	}

	j.request.Test = true
	for _, bucket := range j.request.TestBuckets {
		fake.put(bucket, "v1/bucket-role.json", []byte(`{"role":"test"}`), j.now())
	}
	if _, err := resolveFault(t.Context(), store, j.kind, j.request, ""); err != nil {
		t.Fatal(err)
	}
	report := j.measurementReport()
	report.ProcessPeakRSSBytes = 123
	report.Compression = []compressionRow{{Level: 9, Bytes: 10, Seconds: 0.5, Threads: 4, RawBytes: 45}}
	if err := j.saveMeasurements(t.Context(), generation, store, report, io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, bucket := range j.request.TestBuckets {
		var got measurementReport
		object, _ := fake.object(bucket, key)
		if err := json.Unmarshal(object.body, &got); err != nil || len(got.Compression) != 1 || got.Compression[0].Bytes != 10 || got.ProcessPeakRSSBytes != 123 {
			t.Fatalf("%s measurements = %+v, %v", bucket, got, err)
		}
	}
	var count atomic.Int32
	if err := j.saveResult(t.Context(), j.request.Engine.Hash, func(_ context.Context, _, _, _ string, result codegraphbases.RunResult) error {
		if result.Job == "example-build" {
			count.Add(1)
		}
		return nil
	}); err != nil || count.Load() != 2 {
		t.Fatalf("normal result was not saved in both regions: count=%d error=%v", count.Load(), err)
	}
}

func TestBlockedRunResultDoesNotDelayMeasurementReceipt(t *testing.T) {
	t.Parallel()
	fake, store := newPublicationStore(t)
	j := testBuildJob(jobspec.Full)
	j.request.Buckets = codegraphbases.BucketPair{"west": publicationWest, "central": publicationCentral}
	j.request.Test = true
	j.request.Repo = publicationRepo
	j.request.Engine = publicationEngine()
	j.request.MeasureCompression = true
	j.result.Job = "example-measured-build"
	generation := "5a16a63c-aea1-4da0-92ae-1beaaeda77e1"
	prefix := "runs/v1/" + publicationRepo + "/" + j.request.Engine.Hash + "/example-measured-build"
	resultName := prefix + ".json"
	measurementName := prefix + "." + generation + ".measurements.json"
	wroteMeasurement := make(chan struct{})
	fake.beforeWrite(publicationWest, measurementName, func() { close(wroteMeasurement) })
	fake.beforeWrite(publicationCentral, resultName, func() {
		select {
		case <-wroteMeasurement:
		case <-time.After(2 * time.Second):
			t.Error("central run result blocked the healthy west measurement receipt")
		}
	})
	j.result.Outcome = "preempted"
	j.result.Buckets["west"] = codegraphbases.BucketResult{Result: "ok", Entry: generation}
	report := j.measurementReport()
	report.ProcessPeakRSSBytes = 123
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := j.saveReceipts(ctx, generation, store, report, io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, bucket := range j.request.Buckets {
		object, ok := fake.object(bucket, resultName)
		var stored codegraphbases.RunResult
		if !ok || json.Unmarshal(object.body, &stored) != nil || stored.Outcome != "preempted" ||
			stored.Buckets["west"].Entry != generation {
			t.Fatalf("%s lost the completed west result: %s", bucket, object.body)
		}
		if _, ok := fake.object(bucket, measurementName); !ok {
			t.Fatalf("%s has no measurement receipt", bucket)
		}
	}
}
