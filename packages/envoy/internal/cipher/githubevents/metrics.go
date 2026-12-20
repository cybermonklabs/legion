package githubevents

// The reader's metrics, which the broker's metrics port serves.
const (
	lagMetric = "broker_github_event_lag_seconds"
	lagHelp   = "Seconds from the time a GitHub CI event's body names (a run's updated_at, a job's completed_at or else its started_at, a status's updated_at) to the event reaching the broker's reader, by kind; a marker names none and adds no observation"

	eventsMetric = "broker_github_events_total"
	eventsHelp   = "GitHub CI events the broker's reader received, by kind (workflow_run, workflow_job, status) and form (lane, copy, marker, undecodable)"

	epochMetric = "broker_github_reader_epoch"
	epochHelp   = "The broker's GitHub event reader's connection epoch, which each disconnect and slow consumer move by one, and its first connect and each reconnect by one once settled, a second after the server answered a flush behind its subscriptions; an answer stamped in an earlier epoch is not fresh"

	droppedMetric = "broker_github_reader_dropped_total"
	droppedHelp   = "Messages nats.go dropped for the broker's GitHub event reader's subscriptions, past their pending limits"

	pendingMetric = "broker_github_reader_pending_bytes"
	pendingHelp   = "Bytes nats.go holds for the broker's GitHub event reader's callbacks, across its subscriptions"
)

// lagBuckets are the bounds of broker_github_event_lag_seconds, in seconds: a quarter second to ten
// minutes, the most BROKER_GITHUB_FRESH_LIMIT may be.
var lagBuckets = []float64{0.25, 0.5, 1, 2, 5, 10, 20, 30, 60, 120, 300, 600}
