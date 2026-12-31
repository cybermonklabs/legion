package builder

import (
	"context"
	"encoding/json"
	"io"
	"math/big"
	"os"
	"path/filepath"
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

// heapShareMiB is floor(floor(0.75 × limit) / isolates / 1 MiB): each isolate's share of three
// quarters of a memory limit, in whole MiB, computed without rounding on the way.
func heapShareMiB(limit, isolates int64) int64 {
	budget := new(big.Int).Div(new(big.Int).Mul(big.NewInt(limit), big.NewInt(3)), big.NewInt(4))
	return new(big.Int).Div(budget, big.NewInt(isolates<<20)).Int64()
}

func writeCgroupFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestMeasurementIsSeparateFromRunResultAndOnlyForTestMode(t *testing.T) {
	t.Parallel()
	fake, store := newPublicationStore(t)
	j := testBuildJob(jobspec.Full)
	j.request.Buckets = codegraphbases.BucketPair{"west": publicationWest, "central": publicationCentral}
	j.request.TestBuckets = j.request.Buckets
	j.request.ProductionBuckets = codegraphbases.BucketPair{"west": "west-production", "central": "central-production"}
	j.request.Engine = publicationEngine()
	j.request.MeasureCompression = true
	j.result.Job = "example-build"
	j.receiptBuckets = [2]string{publicationCentral, publicationWest}
	prefix := publicationRunPrefix + j.request.Engine.Hash + "/example-build"
	measurementName := prefix + "." + fixtureGeneration + ".measurements.json"
	if err := j.saveMeasurements(t.Context(), fixtureGeneration, store, j.measurementReport(), io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, bucket := range j.request.Buckets {
		if _, ok := fake.object(bucket, measurementName); ok {
			t.Fatalf("%s wrote a production measurement despite the explicit flag", bucket)
		}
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
	if err := j.saveMeasurements(t.Context(), fixtureGeneration, store, report, io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, bucket := range j.request.TestBuckets {
		var got measurementReport
		object, ok := fake.object(bucket, measurementName)
		if err := json.Unmarshal(object.body, &got); !ok || err != nil ||
			len(got.Compression) != 1 || got.Compression[0].Bytes != 10 || got.ProcessPeakRSSBytes != 123 {
			t.Fatalf("%s measurements at %s = %+v, %v", bucket, measurementName, got, err)
		}
	}
	if err := j.saveResult(t.Context(), store.WriteRunResult); err != nil {
		t.Fatal(err)
	}
	resultName := prefix + "/" + fixturePodUID + ".json"
	object, ok := fake.object(publicationCentral, resultName)
	var stored codegraphbases.RunResult
	if !ok || json.Unmarshal(object.body, &stored) != nil ||
		stored.PodUID != fixturePodUID || stored.Generation != fixtureGeneration || stored.RepositoryID != publicationRepositoryID {
		t.Fatalf("preferred bucket result at %s = %s", resultName, object.body)
	}
	if _, ok := fake.object(publicationWest, resultName); ok {
		t.Fatal("fallback bucket received a result after the preferred write succeeded")
	}
}

func TestBlockedRunResultDoesNotDelayMeasurementReceipt(t *testing.T) {
	t.Parallel()
	fake, store := newPublicationStore(t)
	j := testBuildJob(jobspec.Full)
	j.request.Buckets = codegraphbases.BucketPair{"west": publicationWest, "central": publicationCentral}
	j.request.Test = true
	j.request.Engine = publicationEngine()
	j.request.MeasureCompression = true
	j.result.Job = "example-measured-build"
	j.receiptBuckets = [2]string{publicationCentral, publicationWest}
	prefix := publicationRunPrefix + j.request.Engine.Hash + "/example-measured-build"
	resultName := prefix + "/" + fixturePodUID + ".json"
	measurementName := prefix + "." + fixtureGeneration + ".measurements.json"
	wroteMeasurement := make(chan struct{})
	fake.beforeWrite(publicationWest, measurementName, func() { close(wroteMeasurement) })
	fake.beforeWrite(publicationCentral, resultName, func() {
		select {
		case <-wroteMeasurement:
		case <-time.After(2 * time.Second):
			t.Error("central run result blocked the healthy west measurement receipt")
		}
		fake.refuseWrite(publicationCentral, resultName)
	})
	j.result.Outcome = "preempted"
	j.result.Buckets["west"] = codegraphbases.BucketResult{Result: "ok", Entry: fixtureGeneration}
	report := j.measurementReport()
	report.ProcessPeakRSSBytes = 123
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := j.saveReceipts(ctx, fixtureGeneration, store, report, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, ok := fake.object(publicationCentral, resultName); ok {
		t.Fatal("preferred bucket kept a result after refusing the write")
	}
	object, ok := fake.object(publicationWest, resultName)
	var stored codegraphbases.RunResult
	if !ok || json.Unmarshal(object.body, &stored) != nil || stored.Outcome != "preempted" ||
		stored.Buckets["west"].Entry != fixtureGeneration {
		t.Fatalf("fallback receipt at %s lost the completed west result: %s", resultName, object.body)
	}
	for _, bucket := range j.request.Buckets {
		if _, ok := fake.object(bucket, measurementName); !ok {
			t.Fatalf("%s has no measurement receipt", bucket)
		}
	}
}
