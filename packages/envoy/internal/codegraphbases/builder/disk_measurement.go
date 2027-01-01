package builder

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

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

type diskPhase struct {
	name   string
	engine bool
}

type diskAllocationSampler struct {
	mu      sync.Mutex
	scratch string
	walk    func(string) (int64, bool)
	active  map[diskPhase]*int64
}

func newDiskAllocationSampler(scratch string) *diskAllocationSampler {
	absolute, err := filepath.Abs(scratch)
	resolved := ""
	if err == nil {
		resolved, _ = filepath.EvalSymlinks(absolute)
	}
	return &diskAllocationSampler{scratch: resolved, walk: openDiskAllocation, active: make(map[diskPhase]*int64)}
}

func (s *diskAllocationSampler) run(ctx context.Context) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.sample()
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func (s *diskAllocationSampler) begin(phase diskPhase) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active[phase] = nil
}

func (s *diskAllocationSampler) complete(phase diskPhase) *int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, active := s.active[phase]; !active {
		return nil
	}
	s.sampleLocked()
	bound := s.active[phase]
	delete(s.active, phase)
	return bound
}

func (s *diskAllocationSampler) sample() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sampleLocked()
}

func (s *diskAllocationSampler) sampleLocked() {
	if len(s.active) == 0 {
		return
	}
	value, ok := s.walk(s.scratch)
	if !ok {
		return
	}
	for phase, current := range s.active {
		if current == nil || value > *current {
			s.active[phase] = &value
		}
	}
}
