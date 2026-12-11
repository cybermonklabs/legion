package metrics

// Kind is the Prometheus type of a family.
type Kind string

const (
	Counter   Kind = "counter"
	Gauge     Kind = "gauge"
	Histogram Kind = "histogram"
)

// Class states whether a family has a meaningful zero before its first event.
type Class string

const (
	Eager Class = "eager"
	Event Class = "event"
)

// Label describes a bounded label vocabulary. FromSet names a vocabulary
// supplied by the package that owns it.
type Label struct {
	Name    string
	Values  []string
	FromSet string
	Bound   int
}

type Family struct {
	Name    string
	Kind    Kind
	Help    string
	Labels  []Label
	Buckets []float64
	Class   Class
}

var LatencyBuckets = []float64{0.01, 0.05, 0.25, 1, 2, 5, 30}
var SlowBuckets = []float64{5, 15, 30, 60, 120, 300, 900, 3600}
var HTTPBuckets = []float64{0.1, 1, 5, 30}
var ByteBuckets = []float64{65536, 4194304}

func fixed(name string, values ...string) Label {
	return Label{Name: name, Values: values, Bound: len(values)}
}
func owned(name, source string, bound int) Label {
	return Label{Name: name, FromSet: source, Bound: bound}
}

// Catalogue describes the daemon-owned families. The runtime and process
// collectors add their own families directly to the same registry.
func Catalogue() []Family {
	consumer := fixed("consumer", string(ConsumerDispatch), string(ConsumerGitHub), string(ConsumerWake))
	lock := fixed("lock", "fact_turn", "apply_fact", "outbox_lifecycle", "catch_up", "hook_prompts", "give_up_notice", "pause_issue", "migrate", "merge_read", "project", "leader")
	kind := owned("kind", "outbox", 44)
	phase := owned("phase", "phase", 14)
	role := owned("role", "role", 8)
	route := owned("route", "route", 65)
	frame := owned("class", "frame", 44)
	app := owned("app", "app", 3)
	purpose := fixed("purpose", "launch", "release", "reconcile", "credential", "hello", "probe")
	verb := fixed("verb", "get", "list", "watch", "create", "update", "patch", "delete")
	resource := fixed("resource", "pods", "secrets", "sandboxes", "services", "persistentvolumeclaims", "events", "configmaps", "namespaces", "other")
	family := func(name string, k Kind, c Class, buckets []float64, labels ...Label) Family {
		return Family{Name: "legion_" + name, Kind: k, Class: c, Help: "Daemon " + name + ".", Buckets: buckets, Labels: labels}
	}
	return []Family{
		family("fact_apply_seconds", Histogram, Eager, LatencyBuckets),
		family("facts_applied_total", Counter, Eager, nil),
		family("intake_wait_seconds", Histogram, Eager, LatencyBuckets, consumer),
		family("intake_pending", Gauge, Event, nil, consumer),
		family("intake_oldest_pending_seconds", Gauge, Event, nil, consumer),
		family("intake_messages_total", Counter, Eager, nil, consumer, fixed("outcome", string(IntakeDelivered), string(IntakeFiltered), string(IntakeApplied), string(IntakeRedelivered), string(IntakeGaveUp)), fixed("scope", string(ScopeOwn), string(ScopeWatched), string(ScopeOther))),
		family("db_statement_seconds_total", Counter, Eager, nil),
		family("db_pool_connections", Gauge, Eager, nil, fixed("state", "acquired", "idle", "constructing")),
		family("db_pool_acquire_seconds", Histogram, Eager, LatencyBuckets),
		family("lock_wait_seconds_total", Counter, Eager, nil, lock),
		family("lock_hold_seconds_total", Counter, Eager, nil, lock),
		family("lock_takes_total", Counter, Eager, nil, lock),
		family("lock_refusals_total", Counter, Eager, nil, lock),
		family("outbox_oldest_eligible_seconds", Gauge, Event, nil, kind),
		family("outbox_rows", Gauge, Event, nil, kind, fixed("state", "due", "leased", "backoff", "held", "awaiting_pod")),
		family("outbox_effects_total", Counter, Eager, nil, kind, fixed("outcome", "done", "retry", "gave_up")),
		family("effect_goroutines", Gauge, Eager, nil),
		family("live_claims", Gauge, Eager, nil, role, owned("state", "claim_state", 11)),
		family("turns_active", Gauge, Eager, nil),
		family("turns_total", Counter, Eager, nil, role, fixed("outcome", "ended", "refused", "past_bound")),
		family("turn_seconds", Histogram, Eager, SlowBuckets, role),
		family("wakes_total", Counter, Eager, nil, fixed("outcome", "ran", "paced", "held")),
		family("claims_retired_total", Counter, Eager, nil),
		family("supervisor_machines", Gauge, Eager, nil),
		family("live_claim_plugin_contract_min", Gauge, Event, nil),
		family("live_claim_plugin_contract_max", Gauge, Event, nil),
		family("step_next_start_seconds", Histogram, Eager, SlowBuckets, phase),
		family("step_first_turn_seconds", Histogram, Eager, SlowBuckets, phase),
		family("launch_seconds", Histogram, Eager, SlowBuckets, fixed("kind", string(StartCreate), string(StartStart))),
		family("pod_first_registration_seconds", Histogram, Eager, SlowBuckets),
		family("pod_start_stage_seconds", Histogram, Eager, SlowBuckets, fixed("stage", "scheduled", "initialized", "containers_ready", "launcher_hello")),
		family("role_start_seconds", Histogram, Eager, SlowBuckets, fixed("kind", string(StartCreate), string(StartStart))),
		family("pod_starts_total", Counter, Eager, nil, fixed("outcome", "started", "failed", "timed_out")),
		family("pods", Gauge, Eager, nil, fixed("phase", "pending", "running", "succeeded", "failed", "unknown")),
		family("boot_stage_seconds", Histogram, Eager, SlowBuckets, fixed("stage", "prompts", "store", "config", "appauth", "intake", "launcher", "admission", "outbox", "api")),
		family("merge_forwards_total", Counter, Eager, nil),
		family("state_lag_seconds", Gauge, Event, nil),
		family("admission_slots", Gauge, Event, nil, fixed("holder", "working", "stopped", "person", "issue", "idle")),
		family("admission_cap", Gauge, Event, nil),
		family("admission_waiting", Gauge, Event, nil, fixed("reason", "cap", "waits", "held_key", "tree_cleanup", "not_resumable", "signal", "tick", "p0_bound", "rank")),
		family("admission_pass_seconds", Histogram, Eager, LatencyBuckets),
		family("issues_stranded", Gauge, Event, nil, fixed("why", "phase_worker", "admission", "released_wake", "held"), phase),
		family("issues_merged_total", Counter, Eager, nil),
		family("head_moves_total", Counter, Eager, nil, phase),
		family("review_reasks_total", Counter, Eager, nil),
		family("phase_changes_total", Counter, Eager, nil, owned("to", "phase", 14)),
		family("state_page_seconds", Histogram, Eager, HTTPBuckets),
		family("http_request_seconds", Histogram, Event, HTTPBuckets, route, fixed("code", string(HTTPSuccess), string(HTTPRedirect), string(HTTPClientError), string(HTTPServerError))),
		family("http_response_bytes", Histogram, Eager, ByteBuckets, route),
		family("kube_requests_total", Counter, Event, nil, purpose, verb, fixed("trigger", "launch", "pod_change", "clock"), resource, fixed("code", "200", "201", "204", "409", "500", "error", "other")),
		family("kube_request_duration_seconds", Histogram, Event, LatencyBuckets, purpose, verb, resource),
		family("kube_rate_limiter_wait_seconds", Histogram, Eager, LatencyBuckets, fixed("limiter", "client"), purpose),
		family("github_requests_total", Counter, Event, nil, owned("installation", "installation", 6), app, owned("caller", "caller", 11), fixed("bucket", "core", "graphql", "other"), fixed("code", "200", "201", "304", "403", "429", "error", "other")),
		family("github_rate_used", Gauge, Event, nil, app, owned("installation", "installation", 6), fixed("bucket", "core", "graphql", "other")),
		family("github_rate_limit", Gauge, Event, nil, app, owned("installation", "installation", 6), fixed("bucket", "core", "graphql", "other")),
		family("github_content_writes_total", Counter, Eager, nil, app),
		family("worker_stream_bytes_total", Counter, Eager, nil, frame, fixed("direction", string(StreamIn), string(StreamOut))),
		family("worker_stream_connections", Gauge, Eager, nil, fixed("kind", string(StreamShim), string(StreamLauncher))),
		family("worker_stream_reconnects_total", Counter, Eager, nil, fixed("kind", string(StreamShim), string(StreamLauncher))),
		family("worker_stream_queue_frames", Gauge, Eager, nil),
		family("worker_stream_dropped_frames_total", Counter, Eager, nil, frame),
		family("session_connections", Gauge, Eager, nil, fixed("side", "agent", "launcher")),
		family("build_info", Gauge, Eager, nil, owned("version", "version", 1), owned("commit", "commit", 1)),
	}
}
