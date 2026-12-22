package metrics

import "github.com/sjawhar/legion/daemon/internal/platform/pg"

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
	lock := fixed("lock", "fact_turn", "tree", "barrier", "core_project", "outbox_lifecycle", "catch_up", "hook_prompts", "give_up_notice", "pause_issue", "migrate", "merge_read", "project", "leader", "claim_index_build")
	kind := owned("kind", "outbox", 64)
	classValues := make([]string, 0, len(pg.ClassTable))
	for _, c := range pg.ClassTable {
		classValues = append(classValues, string(c.Name))
	}
	class := fixed("class", classValues...)
	phase := owned("phase", "phase", 14)
	role := owned("role", "role", 8)
	route := owned("route", "route", 80)
	frame := owned("class", "frame", 44)
	app := owned("app", "app", 3)
	purpose := fixed("purpose", string(KubeLaunch), string(KubeRelease), string(KubeReconcile), string(KubeCredential), string(KubeHello), string(KubeProbe))
	verb := fixed("verb", string(KubeGet), string(KubeList), string(KubeWatch), string(KubeCreate), string(KubeUpdate), string(KubePatch), string(KubeDelete))
	resource := fixed("resource", string(KubePods), string(KubeSecrets), string(KubeSandboxes), string(KubeServices), string(KubePVCs), string(KubeEvents), string(KubeConfigMaps), string(KubeNamespaces), string(KubeOther))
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
		family("db_connections_in_use", Gauge, Eager, nil, class),
		family("db_connection_wait_seconds", Histogram, Eager, pg.WaitBuckets, class),
		family("lock_wait_seconds_total", Counter, Eager, nil, lock),
		family("lock_hold_seconds_total", Counter, Eager, nil, lock),
		family("lock_takes_total", Counter, Eager, nil, lock),
		family("lock_refusals_total", Counter, Eager, nil, lock),
		family("outbox_oldest_eligible_seconds", Gauge, Event, nil, kind),
		family("outbox_rows", Gauge, Event, nil, kind, fixed("state", string(OutboxDue), string(OutboxLeased), string(OutboxBackoff), string(OutboxHeld), string(OutboxAwaitingPod))),
		family("outbox_unreadable_rows", Gauge, Eager, nil, owned("kind", "unreadable_kind", kind.Bound+1)),
		family("outbox_effects_total", Counter, Eager, nil, kind, fixed("outcome", string(OutboxDone), string(OutboxRetry), string(OutboxGaveUp))),
		family("effect_goroutines", Gauge, Eager, nil),
		family("live_claims", Gauge, Eager, nil, role, owned("state", "claim_state", 11)),
		family("turns_active", Gauge, Eager, nil),
		family("turns_total", Counter, Eager, nil, role, fixed("outcome", string(TurnEnded), string(TurnRefused), string(TurnPastBound))),
		family("turn_seconds", Histogram, Eager, SlowBuckets, role),
		family("wakes_total", Counter, Eager, nil, fixed("outcome", string(WakeRan), string(WakePaced), string(WakeHeld))),
		family("claims_retired_total", Counter, Eager, nil),
		family("supervisor_machines", Gauge, Eager, nil),
		family("live_claim_plugin_contract_min", Gauge, Event, nil),
		family("live_claim_plugin_contract_max", Gauge, Event, nil),
		family("step_next_start_seconds", Histogram, Eager, SlowBuckets, phase),
		family("step_first_turn_seconds", Histogram, Eager, SlowBuckets, phase),
		family("launch_seconds", Histogram, Eager, SlowBuckets, fixed("kind", string(StartCreate), string(StartStart))),
		family("pod_first_registration_seconds", Histogram, Eager, SlowBuckets),
		family("pod_start_stage_seconds", Histogram, Eager, SlowBuckets, fixed("stage", string(PodScheduled), string(PodInitialized), string(PodContainersReady), string(PodLauncherHello))),
		family("role_start_seconds", Histogram, Eager, SlowBuckets, fixed("kind", string(StartCreate), string(StartStart))),
		family("pod_starts_total", Counter, Eager, nil, fixed("outcome", string(PodStarted), string(PodFailed), string(PodTimedOut))),
		family("pods", Gauge, Eager, nil, fixed("phase", "pending", "running", "succeeded", "failed", "unknown")),
		family("boot_stage_seconds", Histogram, Eager, SlowBuckets, fixed("stage", string(BootPrompts), string(BootStore), string(BootConfig), string(BootAppAuth), string(BootIntake), string(BootLauncher), string(BootAdmission), string(BootOutbox), string(BootAPI))),
		family("merge_forwards_total", Counter, Eager, nil),
		family("state_lag_seconds", Gauge, Event, nil),
		family("admission_slots", Gauge, Event, nil, fixed("holder", string(HolderWorking), string(HolderStopped), string(HolderPerson), string(HolderIssue), string(HolderIdle))),
		family("admission_cap", Gauge, Event, nil),
		family("admission_waiting", Gauge, Event, nil, fixed("reason", string(WaitCap), string(WaitWaits), string(WaitHeldKey), string(WaitTreeCleanup), string(WaitNotResumable), string(WaitSignal), string(WaitTick), string(WaitP0Bound), string(WaitRank))),
		family("admission_pass_seconds", Histogram, Eager, LatencyBuckets),
		family("issues_stranded", Gauge, Event, nil, fixed("why", string(StrandedPhaseWorker), string(StrandedAdmission), string(StrandedReleasedWake), string(StrandedHeld)), phase),
		family("issues_merged_total", Counter, Eager, nil),
		family("head_moves_total", Counter, Eager, nil, phase),
		family("review_reasks_total", Counter, Eager, nil),
		family("phase_changes_total", Counter, Eager, nil, owned("to", "phase", 14)),
		family("state_page_seconds", Histogram, Eager, HTTPBuckets),
		family("http_request_seconds", Histogram, Eager, HTTPBuckets, route),
		family("http_requests_total", Counter, Event, nil, route, fixed("code", string(HTTPSuccess), string(HTTPRedirect), string(HTTPClientError), string(HTTPServerError))),
		family("http_response_bytes", Histogram, Eager, ByteBuckets, route),
		family("kube_requests_total", Counter, Event, nil, purpose, verb, fixed("trigger", string(KubeTriggerLaunch), string(KubeTriggerPodChange), string(KubeTriggerClock)), resource, fixed("code", "200", "201", "204", "409", "500", "error", "other")),
		family("kube_request_duration_seconds", Histogram, Event, LatencyBuckets, purpose, verb, resource),
		family("kube_rate_limiter_wait_seconds", Histogram, Eager, LatencyBuckets, fixed("limiter", "client"), purpose),
		family("github_requests_total", Counter, Event, nil, owned("installation", "installation", 6), app, owned("caller", "caller", 11), fixed("bucket", string(GitHubCore), string(GitHubGraphQL), string(GitHubOther)), fixed("code", "200", "201", "304", "403", "429", "error", "other")),
		family("github_rate_used", Gauge, Event, nil, app, owned("installation", "installation", 6), fixed("bucket", string(GitHubCore), string(GitHubGraphQL), string(GitHubOther))),
		family("github_rate_limit", Gauge, Event, nil, app, owned("installation", "installation", 6), fixed("bucket", string(GitHubCore), string(GitHubGraphQL), string(GitHubOther))),
		family("github_content_writes_total", Counter, Eager, nil, app),
		family("worker_stream_bytes_total", Counter, Eager, nil, frame, fixed("direction", string(StreamIn), string(StreamOut))),
		family("worker_stream_connections", Gauge, Eager, nil, fixed("kind", string(StreamShim), string(StreamLauncher))),
		family("worker_stream_reconnects_total", Counter, Eager, nil, fixed("kind", string(StreamShim), string(StreamLauncher))),
		family("worker_stream_queue_frames", Gauge, Eager, nil),
		family("worker_stream_dropped_frames_total", Counter, Eager, nil, frame),
		family("session_connections", Gauge, Eager, nil, fixed("side", string(SessionAgent), string(SessionLauncher))),
		family("build_info", Gauge, Eager, nil, owned("version", "version", 1), owned("commit", "commit", 1)),
	}
}
