// Freeze the hook's monotonic clock when the test needs the reader's result, not the deadline.
// The reader process, polling timers, and wall clock for checking freshness stay real.

performance.now = () => 0
