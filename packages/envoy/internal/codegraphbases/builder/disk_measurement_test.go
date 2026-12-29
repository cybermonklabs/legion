package builder

import (
	"errors"
	"maps"
	"path/filepath"
	"testing"
)

func TestDiskSamplePreservesEachPhaseMinimum(t *testing.T) {
	t.Parallel()
	free := int64(200)
	sampler := diskSampler{
		measure: func() (int64, error) { return free, nil },
		active:  make(map[string]diskSample),
	}
	sampler.observe(phaseReceipt{Phase: "build", Event: "start"})
	free = 120
	sampler.sample()
	free = 160
	sampler.observe(phaseReceipt{Phase: "parse", Event: "start"})
	free = 135
	sampler.sample()
	free = 170
	parse := sampler.observe(phaseReceipt{Phase: "parse", Event: "complete"})
	build := sampler.observe(phaseReceipt{Phase: "build", Event: "complete"})
	if !maps.Equal(parse, map[string]int64{"diskFirstFreeBytes": 160, "diskMinFreeBytes": 135, "diskSamples": 3, "diskSampleErrors": 0}) {
		t.Errorf("parse disk observation = %v", parse)
	}
	if !maps.Equal(build, map[string]int64{"diskFirstFreeBytes": 200, "diskMinFreeBytes": 120, "diskSamples": 4, "diskSampleErrors": 0}) {
		t.Errorf("build disk observation = %v", build)
	}
}

func TestDiskSamplesExposeUnavailableDevice(t *testing.T) {
	t.Parallel()
	scratch := t.TempDir()
	if free, err := diskFreeBytes(scratch); err != nil || free <= 0 {
		t.Fatalf("disk availability for the actual scratch device is UNKNOWN (bytes=%d, error=%v)", free, err)
	}
	if _, err := diskFreeBytes(filepath.Join(scratch, "absent")); err == nil {
		t.Fatal("statfs passed for a path outside the observed scratch directory")
	}
	sampler := diskSampler{
		measure: func() (int64, error) { return 0, errors.New("unreadable device") },
		active:  make(map[string]diskSample),
	}
	sampler.observe(phaseReceipt{Phase: "build", Event: "start"})
	sampler.sample()
	got := sampler.observe(phaseReceipt{Phase: "build", Event: "complete"})
	if !maps.Equal(got, map[string]int64{"diskSamples": 0, "diskSampleErrors": 3}) {
		t.Fatalf("unreadable device gave disk observation %v", got)
	}
}
