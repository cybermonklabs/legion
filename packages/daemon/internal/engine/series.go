package engine

import "time"

// Series is the engine's counts at one moment.
type Series struct {
	// Workers is the engine's worker bound; BusyWorkers how many run a task now, and
	// PeakBusyWorkers the most at once since the last TakePeaks.
	Workers, BusyWorkers, PeakBusyWorkers int
	// KeysOnTwoWorkers counts each start of a task on a key another running task held. The
	// scheduler never makes one, so it stays 0.
	KeysOnTwoWorkers uint64
	// TreeCommitsInFlight is how many distinct tree roots have a task between the end of its
	// handlers and the end of its commit; PeakTreeCommitsInFlight the most since the last
	// TakePeaks.
	TreeCommitsInFlight, PeakTreeCommitsInFlight int
	// QueuedTasks is how many tasks wait or run; PeakQueuedTasks the most since the last
	// TakePeaks.
	QueuedTasks, PeakQueuedTasks int
	// Tasks counts the tasks the engine started.
	Tasks uint64
	// QueueWait is the time the started tasks waited between taking a place and starting.
	QueueWait time.Duration
}

// Series is the engine's counts now.
func (e *Engine) Series() Series {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.series
}

// TakePeaks is the engine's counts now, after which each peak starts again from its current value:
// a collector that calls it once per collection reads each interval's peak.
func (e *Engine) TakePeaks() Series {
	e.mu.Lock()
	defer e.mu.Unlock()
	taken := e.series
	e.series.PeakBusyWorkers = e.series.BusyWorkers
	e.series.PeakTreeCommitsInFlight = e.series.TreeCommitsInFlight
	e.series.PeakQueuedTasks = e.series.QueuedTasks
	return taken
}
