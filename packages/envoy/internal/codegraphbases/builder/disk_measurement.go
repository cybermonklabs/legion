package builder

import (
	"errors"
	"fmt"
	"math"
	"sync"
	"syscall"
	"time"
)

type diskSample struct {
	initial, minimum int64
	reads, failures  int64
}

type diskSampler struct {
	mu      sync.Mutex
	measure func() (int64, error)
	active  map[string]diskSample
	stop    chan struct{}
	stopped chan struct{}
}

func startDiskSampler(scratch string) *diskSampler {
	s := &diskSampler{
		measure: func() (int64, error) { return diskFreeBytes(scratch) },
		active:  make(map[string]diskSample), stop: make(chan struct{}), stopped: make(chan struct{}),
	}
	go func() {
		defer close(s.stopped)
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-s.stop:
				return
			case <-ticker.C:
				s.sample()
			}
		}
	}()
	return s
}

func (s *diskSampler) close() {
	close(s.stop)
	<-s.stopped
}

func (s *diskSampler) sample() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.active) == 0 {
		return
	}
	free, err := s.measure()
	for name, observe := range s.active {
		s.active[name] = observe.add(free, err)
	}
}

func (s *diskSampler) observe(receipt phaseReceipt) map[string]int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	free, err := s.measure()
	if receipt.Event == "start" {
		s.active[receipt.Phase] = (diskSample{}).add(free, err)
		return nil
	}
	if receipt.Event != "complete" {
		return nil
	}
	observe := s.active[receipt.Phase].add(free, err)
	delete(s.active, receipt.Phase)
	counts := map[string]int64{
		"diskSamples": observe.reads, "diskSampleErrors": observe.failures,
	}
	if observe.reads > 0 {
		counts["diskFirstFreeBytes"] = observe.initial
		counts["diskMinFreeBytes"] = observe.minimum
	}
	return counts
}

func (r diskSample) add(free int64, err error) diskSample {
	if err != nil {
		r.failures++
		return r
	}
	if r.reads == 0 {
		r.initial = free
		r.minimum = free
	}
	r.reads++
	r.minimum = min(r.minimum, free)
	return r
}

func diskFreeBytes(scratch string) (int64, error) {
	var device syscall.Statfs_t
	if err := syscall.Statfs(scratch, &device); err != nil {
		return 0, err
	}
	blockSize := uint64(device.Bsize)
	if blockSize == 0 || device.Bavail > math.MaxInt64/blockSize {
		return 0, errors.New("invalid builder filesystem free space")
	}
	return int64(device.Bavail * blockSize), nil
}

func checkRequiredDiskSpace(scratch string, required int64) error {
	free, err := diskFreeBytes(scratch)
	if err != nil {
		return fmt.Errorf("UNKNOWN: read builder scratch availability: %w", err)
	}
	if free < required {
		return fmt.Errorf("disk-low: builder scratch has %d free bytes, needs %d", free, required)
	}
	return nil
}
