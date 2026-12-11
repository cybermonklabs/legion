package metrics

import (
	"slices"
	"time"
)

// vectorFor refuses labels outside the catalogue's vocabulary. Callers cannot
// turn an issue, a path or another unbounded value into a series.
func (r *Registry) vectorFor(name string, labels ...string) *vector {
	if r == nil || r.registry == nil {
		return nil
	}
	v := r.families["legion_"+name]
	if v == nil || len(labels) != len(v.family.Labels) {
		return nil
	}
	for i, value := range labels {
		label := v.family.Labels[i]
		if !r.validLabel(label, value) {
			return nil
		}
		if !slices.Contains(r.sets.values(label, r.build), value) {
			r.refuseLabel(label.Name, value)
			return nil
		}
	}
	return v
}

func (r *Registry) add(name string, n float64, labels ...string) {
	if v := r.vectorFor(name, labels...); v != nil {
		v.counter.WithLabelValues(labels...).Add(n)
	}
}
func (r *Registry) set(name string, n float64, labels ...string) {
	if v := r.vectorFor(name, labels...); v != nil {
		v.gauge.WithLabelValues(labels...).Set(n)
	}
}
func (r *Registry) observe(name string, d time.Duration, labels ...string) {
	if v := r.vectorFor(name, labels...); v != nil {
		v.histogram.WithLabelValues(labels...).Observe(d.Seconds())
	}
}

func (r *Registry) FactApplied(d time.Duration) {
	r.observe("fact_apply_seconds", d)
	r.add("facts_applied_total", 1)
}
func (r *Registry) IntakeWait(consumer string, d time.Duration) {
	r.observe("intake_wait_seconds", d, consumer)
}
func (r *Registry) IntakeMessage(consumer, outcome, scope string) {
	r.add("intake_messages_total", 1, consumer, outcome, scope)
}
func (r *Registry) SetIntakeLag(consumer string, pending int, oldest time.Duration) {
	r.set("intake_pending", float64(pending), consumer)
	r.set("intake_oldest_pending_seconds", oldest.Seconds(), consumer)
}
func (r *Registry) StreamBytes(class, direction string, n int) {
	r.add("worker_stream_bytes_total", float64(n), class, direction)
}
func (r *Registry) StreamDropped(class string)  { r.add("worker_stream_dropped_frames_total", 1, class) }
func (r *Registry) StreamReconnect(kind string) { r.add("worker_stream_reconnects_total", 1, kind) }
func (r *Registry) StreamConnections(kind string, count int) {
	r.set("worker_stream_connections", float64(count), kind)
}
func (r *Registry) StreamQueue(count int) { r.set("worker_stream_queue_frames", float64(count)) }
func (r *Registry) SessionConnections(side string, count int) {
	r.set("session_connections", float64(count), side)
}
func (r *Registry) OutboxEffect(kind, outcome string) {
	r.add("outbox_effects_total", 1, kind, outcome)
}
func (r *Registry) EffectGoroutines(n int) { r.set("effect_goroutines", float64(n)) }
func (r *Registry) OutboxRows(kind, state string, n int) {
	r.set("outbox_rows", float64(n), kind, state)
}
func (r *Registry) OutboxOldest(kind string, d time.Duration) {
	r.set("outbox_oldest_eligible_seconds", d.Seconds(), kind)
}
func (r *Registry) StateLag(d time.Duration) { r.set("state_lag_seconds", d.Seconds()) }
func (r *Registry) Turn(role, outcome string, duration time.Duration) {
	r.add("turns_total", 1, role, outcome)
	r.observe("turn_seconds", duration, role)
}
func (r *Registry) Wake(outcome string) { r.add("wakes_total", 1, outcome) }
func (r *Registry) ClaimRetired()       { r.add("claims_retired_total", 1) }
func (r *Registry) StepNextStart(phase string, d time.Duration) {
	r.observe("step_next_start_seconds", d, phase)
}
func (r *Registry) StepFirstTurn(phase string, d time.Duration) {
	r.observe("step_first_turn_seconds", d, phase)
}
func (r *Registry) Launch(kind string, d time.Duration)    { r.observe("launch_seconds", d, kind) }
func (r *Registry) RoleStart(kind string, d time.Duration) { r.observe("role_start_seconds", d, kind) }
func (r *Registry) PodFirstRegistration(d time.Duration) {
	r.observe("pod_first_registration_seconds", d)
}
func (r *Registry) PodStartStage(stage string, d time.Duration) {
	r.observe("pod_start_stage_seconds", d, stage)
}
func (r *Registry) BootStage(stage string, d time.Duration) {
	r.observe("boot_stage_seconds", d, stage)
}
func (r *Registry) PodStarted(outcome string)           { r.add("pod_starts_total", 1, outcome) }
func (r *Registry) AdmissionCap(n int)                  { r.set("admission_cap", float64(n)) }
func (r *Registry) AdmissionSlots(holder string, n int) { r.set("admission_slots", float64(n), holder) }
func (r *Registry) AdmissionWaiting(reason string, n int) {
	r.set("admission_waiting", float64(n), reason)
}
func (r *Registry) AdmissionPass(d time.Duration) { r.observe("admission_pass_seconds", d) }
func (r *Registry) IssueStranded(why, phase string, n int) {
	r.set("issues_stranded", float64(n), why, phase)
}
func (r *Registry) MergeForward()             { r.add("merge_forwards_total", 1) }
func (r *Registry) IssueMerged()              { r.add("issues_merged_total", 1) }
func (r *Registry) HeadMove(phase string)     { r.add("head_moves_total", 1, phase) }
func (r *Registry) ReviewReask()              { r.add("review_reasks_total", 1) }
func (r *Registry) PhaseChange(to string)     { r.add("phase_changes_total", 1, to) }
func (r *Registry) StatePage(d time.Duration) { r.observe("state_page_seconds", d) }
func (r *Registry) HTTPRequest(route, code string, d time.Duration, bytes int) {
	r.observe("http_request_seconds", d, route, code)
	if v := r.vectorFor("http_response_bytes", route); v != nil {
		v.histogram.WithLabelValues(route).Observe(float64(bytes))
	}
}
func (r *Registry) KubeLimiterWait(purpose string, d time.Duration) {
	r.observe("kube_rate_limiter_wait_seconds", d, "client", purpose)
}
