package engine_test

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Nine tasks on nine keys, gated, on three workers: the engine exports a peak of three busy
// workers and no key on two workers. After TakePeaks, with nothing running, the next peak is 0.
func TestTheEngineExportsKeysOnTwoWorkersAndPeakBusyWorkers(t *testing.T) {
	t.Parallel()
	const workers, tasks = 3, 9
	e := newEngine(t, engine.Config{Workers: workers})
	gate := make(chan struct{})
	var wg sync.WaitGroup
	for i := range tasks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := e.Submit(context.Background(), task(fmt.Sprint(i), func(context.Context) error { <-gate; return nil }, engine.Tree(fmt.Sprintf("T%d", i)))); err != nil {
				t.Errorf("Submit of task %d: %v", i, err)
			}
		}()
	}
	testwait.Eventually(t, "every task takes its place", func() bool { return e.Series().QueuedTasks == tasks })
	if s := e.Series(); s.BusyWorkers != workers || s.Workers != workers {
		t.Fatalf("with %d tasks waiting, the series reads %d of %d workers busy, want %d of %d", tasks, s.BusyWorkers, s.Workers, workers, workers)
	}
	close(gate)
	wg.Wait()
	s := e.Series()
	if s.PeakBusyWorkers != workers || s.KeysOnTwoWorkers != 0 || s.BusyWorkers != 0 || s.Tasks != tasks || s.PeakQueuedTasks != tasks {
		t.Fatalf("series after the tasks = %+v, want PeakBusyWorkers %d, KeysOnTwoWorkers 0, BusyWorkers 0, Tasks %d, PeakQueuedTasks %d",
			s, workers, tasks, tasks)
	}
	if taken := e.TakePeaks(); taken.PeakBusyWorkers != workers {
		t.Fatalf("TakePeaks read a peak of %d busy workers, want %d", taken.PeakBusyWorkers, workers)
	}
	if s := e.Series(); s.PeakBusyWorkers != 0 || s.PeakQueuedTasks != 0 {
		t.Fatalf("after TakePeaks with nothing running, the peaks read %d busy workers and %d queued tasks, want 0 and 0",
			s.PeakBusyWorkers, s.PeakQueuedTasks)
	}
}
