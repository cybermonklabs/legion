package engine

import "time"

type Series struct {
	Workers, BusyWorkers, PeakBusyWorkers        int
	KeysOnTwoWorkers                             uint64
	TreeCommitsInFlight, PeakTreeCommitsInFlight int
	QueuedTasks, PeakQueuedTasks                 int
	Tasks                                        uint64
	QueueWait                                    time.Duration
}

func (e *Engine) Series() Series {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.series
}

func (e *Engine) TakePeaks() Series {
	e.mu.Lock()
	defer e.mu.Unlock()
	taken := e.series
	e.series.PeakBusyWorkers = e.series.BusyWorkers
	e.series.PeakTreeCommitsInFlight = e.series.TreeCommitsInFlight
	e.series.PeakQueuedTasks = e.series.QueuedTasks
	return taken
}
