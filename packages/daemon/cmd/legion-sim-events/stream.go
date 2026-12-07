package main

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

type copyState struct {
	source, head, class, stay, outcome string
	at, end                            int64
	arrived, censored, merged          bool
	removals                           int64
}
type stayState struct {
	copy  string
	ended bool
}
type checkState struct {
	context                  string
	app                      any
	jobs, attempts           map[string]bool
	ambiguous                bool
	state, conclusion, event string
	at                       int64
}
type groupState struct {
	id, head, version, digest, event string
	members                          map[string]bool
	checks                           map[string]*checkState
	created, deadline, resolvedAt    int64
	resolved, retired, timedOut      bool
	outcome                          string
}
type workflowState struct {
	repo, path, event, status string
	revision                  any
	template                  object
}
type attemptState struct {
	run, reason string
	cancelAt    *int64
	ended       bool
}
type waitSpan struct {
	name     string
	from, to int64
}
type jobState struct {
	id, repo, attempt, key, source, run, pool, slot, outcome string
	sourceAttempt                                            int64
	ready, start, end                                        int64
	started, ended                                           bool
	cancelAt                                                 *int64
	needs                                                    []string
	waits                                                    []waitSpan
	waiting                                                  *waitSpan
	flakeIDs                                                 map[string]bool
}
type conflictState struct {
	subject, pair string
	answer        bool
}
type requestState struct {
	job, trace      string
	seq, at, offset int64
	start           object
	response        object
	responseAt      int64
}
type validator struct {
	h                         header
	seq, last                 int64
	seenBoundary, seenOpening bool
	manifest                  arrivals
	raw                       rawData
	api                       apiInputs
	cancellation              object
	copies                    map[string]*copyState
	stays                     map[string]*stayState
	groups                    map[string]*groupState
	workflows                 map[string]*workflowState
	attempts                  map[string]*attemptState
	jobs                      map[string]*jobState
	slots                     map[string]string
	occupancy, peak           map[string]int
	questions                 map[string]conflictState
	conflictAt                map[int64]string
	pairs                     map[string]string
	requests                  map[string]*requestState
	kindAt                    []string
	eventAt                   []int64
	boundary                  object
	missing                   []string
	ledgers                   map[budgetKey]*ledger
	backgroundEvents          []object
}

func newValidator(h header) *validator {
	return &validator{h: h, copies: map[string]*copyState{}, stays: map[string]*stayState{}, groups: map[string]*groupState{}, workflows: map[string]*workflowState{}, attempts: map[string]*attemptState{}, jobs: map[string]*jobState{}, slots: map[string]string{}, occupancy: map[string]int{}, peak: map[string]int{}, questions: map[string]conflictState{}, conflictAt: map[int64]string{}, pairs: map[string]string{}, requests: map[string]*requestState{}}
}

// Each field is required. '?' permits an explicit null, never an absent member. The source
// identity triple is an envelope extension attached to run/job payloads by the v19 writer.
var payloadSchema = map[string]string{
	"opening_snapshot":        "copies:a queue_stays:a groups:a running_attempts:a occupied_runner_slots:a",
	"ready_arrival":           "arrival_copy_id:s source_pr_id:s source_head:s source_class:s ready_at:t manifest_entry_id:s",
	"pr_event":                "arrival_copy_id:?s source_pr_id:s action:?s source_head:?s event_source_rule:s",
	"queue_entered":           "arrival_copy_id:?s queue_stay_id:s source_head:s priority:s queue_settings_version:s",
	"queue_stay_ended":        "queue_stay_id:s arrival_copy_id:?s source_class:s reason:s removal_index:?i run_cause:?s run_cause_class:?s source_recorded_cause:?s source_cause_class:?s source_removal_id:?s matched:?b source_terminal_state:?s source_terminal_at:?t source_censored:?b reentry_origin:?s reentry_delay_ns:?n fit_scope:?s class_wait_sample_count:?i fallback_reason:?s reentry_allowed:b replacement_queue_stay_id:?s",
	"copy_outcome":            "arrival_copy_id:s outcome:s outcome_at_ns:n reason:?s",
	"group_created":           "group_id:s member_ids:a group_head:s base:s required_check_manifest_version:s required_check_manifest_digest:s required_checks:a settings_version:s check_response_timeout_minutes:i check_deadline_ns:n",
	"group_replaced":          "group_id:s replacement_group_id:s member_ids:a reason:s",
	"group_removed":           "group_id:s reason:s actor:?s",
	"group_merged":            "group_id:s merged_copy_ids:a merge_id:s target_branch:s",
	"settings_changed":        "repository:s base_branch:s old:?o new:?o applied_at_ns:n timing_quality:s known_effective_interval:?o source_read_at:?t unchanged_since:?t source:s",
	"jump":                    "arrival_copy_id:s queue_stay_id:s source:s actor:?s recorded_time:?t applied_at_ns:n previous_position:i new_position:i inference_evidence:o",
	"workflow_created":        "workflow_run_id:s triggering_event_id:?s workflow_path:s workflow_revision:r revision_status:s event_name:s source_run_template:?o",
	"attempt_started":         "workflow_attempt_id:s workflow_run_id:s attempt_number:i source_attempt:?o",
	"run_cancel_requested":    "workflow_attempt_id:s reason:s responsible_group_id:?s cancellation_rule:s",
	"run_completed":           "workflow_attempt_id:s effective_end_ns:n outcome:s",
	"job_ready":               "job_instance_id:s workflow_attempt_id:?s job_key:?s matrix:a dependency_ids:a required_runner_class:?s",
	"job_started":             "job_instance_id:s runner_slot_id:s pool_id:s repository:s ready_at_ns:n started_at_ns:n",
	"job_cancel_requested":    "job_instance_id:s cause:s request_at_ns:n",
	"job_ended":               "job_instance_id:s effective_end_ns:n outcome:s slot_released:b outcome_fit:?s cancel_class:?s flake_ids:a",
	"request_started":         "job_instance_id:s request_seq:i trace_id:s offset_ns:n method:s normalized_route:s budget_owner_kind:s budget_owner_id:s rate_resource:?s",
	"response_received":       "job_instance_id:s request_seq:i response_offset_ns:?n request_count:i charge_class:s charged_units:?i charge_upper_bound:?i graphql_cost:?i content_creation:?b limit_evidence_ref:?s",
	"background_api_activity": "caller_id:s source_manifest_digest:s point_at_ns:?n interval_start_ns:?n interval_end_ns:?n budget_owner_kind:s budget_owner_id:s rate_resource:?s raw_count:i free_count:i charged_count:i graphql_points:?i charge_bound:?i content_creation:?b content_creating_units:?i evidence:?s",
	"boundary_snapshot":       "boundary_at_ns:n open_copies:a open_queue_stays:a open_groups:a open_attempts:a open_jobs:a open_requests:a remaining_contributions:a",
	"conflict_evaluated":      "question_id:s group_id:?s subject_arrival_copy_id:s opposing_id:?s subject_simulated_head:s opposing_simulated_head:?s subject_source_head:s opposing_source_head:?s initial_base_commit:?s evaluation_point:s conflict:b decision_source:e reason:?s reused:b original_question_id:?s",
	"group_checks_completed":  "group_id:s required_check_manifest_version:s required_check_manifest_digest:s check_deadline_ns:n required_checks:a timeout_evidence:?o resolved_at_ns:n resolving_event_id:s timed_out:b group_outcome:s",
	"check_reported":          "group_id:?s group_head:?s context:s app_id:?i workflow_attempt_id:?s source_job:?o observed_state:s conclusion:?s reported_at_ns:n source_policy:s",
	"job_wait_changed":        "job_instance_id:s wait_reason:s controlling_state:s transition_at_ns:n",
}

func payload(kind string, p object) {
	schema, ok := payloadSchema[kind]
	require(ok, "kind: unsupported event %s", kind)
	keys := []string{}
	for _, entry := range strings.Fields(schema) {
		k, _, _ := strings.Cut(entry, ":")
		keys = append(keys, k)
	}
	p.fields(strings.Join(keys, " "), "source_run_id source_run_attempt source_job_id reentry_decision_source reentry_fit_digest reentry_reason intrinsic_duration_ns duration_decision_source duration_fit_digest duration_reason outcome_decision_source outcome_fit_digest outcome_reason conflict_fit_digest")
	for _, entry := range strings.Fields(schema) {
		k, t, _ := strings.Cut(entry, ":")
		v := p[k]
		if strings.HasPrefix(t, "?") {
			if v == nil {
				continue
			}
			t = t[1:]
		}
		switch t {
		case "s":
			text(v, kind+"."+k)
		case "e":
			str(v, kind+"."+k)
		case "i":
			natural(v, kind+"."+k)
		case "n":
			ns(v, kind+"."+k)
		case "t":
			stamp(v, kind+"."+k)
		case "b":
			boolean(v, kind+"."+k)
		case "a":
			list(v, kind+"."+k)
		case "o":
			asObject(v, kind+"."+k)
		case "r":
			require(v != nil, "%s.%s: revision missing", kind, k)
		}
	}
	if x, ok := p["source_run_id"]; ok {
		positiveID(x, "source_run_id")
		require(integer(p["source_run_attempt"], "source_run_attempt") > 0, "source_run_attempt: not positive")
	}
	if x, ok := p["source_job_id"]; ok {
		positiveID(x, "source_job_id")
	}
}
func (v *validator) event(m object) {
	m.fields("record_type schema_version run_identity event_id sequence kind sim_at_ns recorded_at source_event_id cause_event_id provenance repository base_branch payload", "")
	require(!v.seenBoundary, "boundary_snapshot: event after terminal boundary")
	require(m.s("record_type") == "event" && integer(m["schema_version"], "schema_version") == 1, "event schema_version or record_type mismatch")
	require(m.s("run_identity") == v.h.id, "event run_identity differs from header")
	seq := integer(m["sequence"], "sequence")
	require(seq == v.seq+1, "sequence: expected %d, got %d", v.seq+1, seq)
	id := fmt.Sprintf("%s/%d", v.h.id, seq)
	require(m.s("event_id") == id, "event_id does not match emitted sequence")
	at := ns(m["sim_at_ns"], "sim_at_ns")
	require(at >= v.last && at >= 0 && at <= v.h.end-v.h.from, "sim_at_ns: backwards or outside span")
	kind, prov := m.s("kind"), m.s("provenance")
	require(in(prov, "recorded", "simulated", "boundary"), "provenance: unknown %s", prov)
	source := nullableText(m["source_event_id"], "source_event_id")
	cause := nullableText(m["cause_event_id"], "cause_event_id")
	if cause == "" {
		require(prov == "boundary" || source != "", "cause_event_id: null without recorded/input root or boundary")
	} else {
		v.prior(cause, seq)
	}
	if m["recorded_at"] != nil {
		stamp(m["recorded_at"], "recorded_at")
	}
	if prov == "recorded" {
		require(source != "" && m["recorded_at"] != nil, "recorded event lacks source identity or recorded_at")
	}
	repo := nullableText(m["repository"], "repository")
	nullableText(m["base_branch"], "base_branch")
	p := asObject(m["payload"], kind+" payload")
	payload(kind, p)
	for _, g := range v.groups {
		require(g.retired || g.resolved || g.deadline >= at, "group %s unresolved past check_deadline_ns %d", g.id, g.deadline)
	}
	v.seq, v.last = seq, at
	v.kindAt = append(v.kindAt, kind)
	v.eventAt = append(v.eventAt, at)
	switch kind {
	case "opening_snapshot":
		require(seq == 1 && at == 0 && !v.seenOpening, "opening_snapshot: must be first at simulation_from")
		v.seenOpening = true
		v.opening(p)
	case "ready_arrival":
		cp := p.s("arrival_copy_id")
		a, ok := v.manifest.expected[cp]
		require(ok, "ready_arrival: unknown manifest copy %s", cp)
		require(v.copies[cp] == nil, "ready_arrival: copy identity collision %s", cp)
		require(p.s("source_pr_id") == a.source && p.s("source_head") == a.head && p.s("manifest_entry_id") == cp && stamp(p["ready_at"], "ready_at") == a.at && at == a.at-v.h.from, "ready_arrival: source/head/time/manifest_entry_id differs for %s", cp)
		class := p.s("source_class")
		require(in(class, "this_project", "rest"), "source_class: unknown")
		v.copies[cp] = &copyState{source: a.source, head: a.head, class: class, at: at, arrived: true}
	case "queue_entered":
		c := v.copy(p.s("arrival_copy_id"))
		require(c.outcome == "" && c.stay == "", "queue identity collision: copy already in queue or terminal")
		stay := p.s("queue_stay_id")
		require(v.stays[stay] == nil, "queue_stay_id repeated")
		require(c.head == p.s("source_head"), "queue source_head differs from copy")
		c.stay = stay
		v.stays[stay] = &stayState{copy: p.s("arrival_copy_id")}
	case "queue_stay_ended":
		v.stayEnd(p, cause)
	case "copy_outcome":
		c := v.copy(p.s("arrival_copy_id"))
		require(c.outcome == "", "copy_outcome: copy resolved twice")
		outcome := p.s("outcome")
		require(in(outcome, "merged", "permanently_abandoned", "open_at_boundary"), "copy_outcome: unknown outcome")
		require(ns(p["outcome_at_ns"], "outcome_at_ns") == at, "copy_outcome time mismatch")
		if outcome == "merged" {
			require(c.merged || v.h.mode == "recorded_schedule" && c.stay == "", "copy_outcome merged without a merge")
		}
		if outcome == "permanently_abandoned" {
			require(!c.censored, "censored source copy permanently abandoned")
		}
		if outcome == "open_at_boundary" {
			require(at == v.h.end-v.h.from, "open_at_boundary outcome before boundary")
			require(!c.merged, "open_at_boundary copy counted as merged")
		}
		c.outcome, c.end = outcome, at
	case "group_created":
		v.groupCreate(p, id, at)
	case "group_replaced", "group_removed":
		g := v.group(p.s("group_id"))
		require(!g.retired, "group retired twice")
		g.retired = true
		if kind == "group_replaced" {
			require(p.s("replacement_group_id") != g.id, "group replacement self-link")
		}
	case "group_merged":
		g := v.group(p.s("group_id"))
		require(!g.retired && g.resolved && g.outcome == "passed", "group_merged: group not passed or is replaced")
		for cp := range setOf(p["merged_copy_ids"], "merged_copy_ids") {
			require(g.members[cp], "group merge names non-member")
			v.copy(cp).merged = true
		}
		g.retired = true
	case "group_checks_completed":
		v.resolve(p, id, at)
	case "check_reported":
		v.checkReport(p, id, at)
	case "conflict_evaluated":
		v.conflict(p)
	case "settings_changed":
		require(ns(p["applied_at_ns"], "applied_at_ns") == at, "settings applied_at_ns differs from event")
		require(in(p.s("timing_quality"), "exact", "interval", "window_assumed", "unknown"), "settings timing_quality unknown")
		queueParams(p["old"])
		queueParams(p["new"])
		if p["known_effective_interval"] != nil {
			i := asObject(p["known_effective_interval"], "known_effective_interval")
			i.fields("from to", "")
			if i["from"] != nil {
				stamp(i["from"], "from")
			}
			if i["to"] != nil {
				stamp(i["to"], "to")
			}
		}
	case "jump":
		require(ns(p["applied_at_ns"], "applied_at_ns") == at, "jump applied time mismatch")
		v.copy(p.s("arrival_copy_id"))
		if p.s("source") == "recorded" {
			require(p["actor"] != nil && p["recorded_time"] != nil, "recorded jump needs actor and recorded_time")
		} else {
			require(p.s("source") == "inferred", "jump source unknown")
			require(boolean(asObject(v.h.m["jump_inference_status"], "jump status")["enabled"], "enabled"), "inferred jump despite disabled jump inference")
			require(len(asObject(p["inference_evidence"], "inference_evidence")) > 0, "inferred jump lacks inference evidence")
		}
	case "workflow_created":
		run := p.s("workflow_run_id")
		require(v.workflows[run] == nil, "workflow_run_id repeated")
		path := p.s("workflow_path")
		if trigger := nullableText(p["triggering_event_id"], "triggering_event_id"); trigger != "" {
			// A group's event starts the runs its required-check mapping names.
			if v.kindAt[v.prior(trigger, seq)-1] == "group_created" {
				require(p.s("revision_status") == "exact", "group required-check mapping carries non-exact revision_status %s", p.s("revision_status"))
			}
		}
		revision(p["workflow_revision"], p.s("revision_status"), p.s("event_name"), path, prov == "recorded", "workflow_revision")
		var template object
		if p["source_run_template"] != nil {
			template = asObject(p["source_run_template"], "source_run_template")
			template.fields("run_id run_attempt revision revision_status", "")
			positiveID(template["run_id"], "source run id")
			require(integer(template["run_attempt"], "run_attempt") > 0, "template attempt not positive")
			require(template["run_id"] == p["source_run_id"] && equal(template["run_attempt"], p["source_run_attempt"]), "source_run_template names another run/attempt than the record's source identity")
			revision(template["revision"], template.s("revision_status"), p.s("event_name"), path, true, "source_run_template.revision")
		} else {
			require(p["source_run_id"] == nil, "workflow_created names a source run without its source_run_template")
		}
		if v.h.mode != "recorded_schedule" && repo == v.h.repo {
			require(prov == "simulated" && p.s("revision_status") == "exact", "simulated workload must remain exact simulated commit")
			if v.h.mode == "candidate" {
				require(p["workflow_revision"] == v.h.m["workload_revision"], "simulated revision differs from selected candidate workload")
			}
		}
		v.workflows[run] = &workflowState{repo, path, p.s("event_name"), p.s("revision_status"), p["workflow_revision"], template}
	case "attempt_started":
		id := p.s("workflow_attempt_id")
		require(v.attempts[id] == nil && v.workflows[p.s("workflow_run_id")] != nil, "attempt_started: duplicate or unknown workflow")
		require(integer(p["attempt_number"], "attempt_number") > 0, "attempt_number not positive")
		if p["source_attempt"] != nil {
			s := asObject(p["source_attempt"], "source_attempt")
			s.fields("run_id run_attempt", "")
			positiveID(s["run_id"], "source_attempt.run_id")
			require(integer(s["run_attempt"], "source_attempt.run_attempt") > 0, "source attempt not positive")
			require(s["run_id"] == p["source_run_id"] && equal(s["run_attempt"], p["source_run_attempt"]), "source_attempt names another run/attempt than the record's source identity")
		} else {
			require(p["source_run_id"] == nil, "attempt_started names a source run without its source_attempt")
		}
		v.attempts[id] = &attemptState{run: p.s("workflow_run_id")}
		v.exactMapping(id)
	case "run_cancel_requested":
		a := v.attempt(p.s("workflow_attempt_id"))
		require(a.cancelAt == nil && !a.ended, "run_cancel_requested: duplicate or ended attempt")
		a.cancelAt = new(at)
		a.reason = p.s("reason")
	case "run_completed":
		a := v.attempt(p.s("workflow_attempt_id"))
		require(!a.ended && ns(p["effective_end_ns"], "effective_end_ns") == at, "run_completed: duplicate or wrong effective end")
		a.ended = true
	case "job_ready":
		id := p.s("job_instance_id")
		require(v.jobs[id] == nil, "job_ready: duplicate job_instance_id")
		a := nullableText(p["workflow_attempt_id"], "workflow_attempt_id")
		if a != "" {
			v.attempt(a)
		}
		j := &jobState{id: id, repo: repo, attempt: a, key: nullableText(p["job_key"], "job_key"), ready: at, needs: stringsOf(p["dependency_ids"], "dependency_ids"), flakeIDs: map[string]bool{}}
		if p["source_job_id"] != nil {
			j.source = p.s("source_job_id")
			j.run = p.s("source_run_id")
			j.sourceAttempt = integer(p["source_run_attempt"], "source_run_attempt")
			raw := v.raw.job(repo, j.source)
			require(raw.run == j.run && raw.attempt == j.sourceAttempt, "source_job_id belongs to another run/attempt")
		}
		v.jobs[id] = j
		v.mappingForJob(j)
	case "job_started":
		j := v.job(p.s("job_instance_id"))
		require(!j.started && !j.ended, "job_started repeated")
		require(ns(p["ready_at_ns"], "ready_at_ns") == j.ready && ns(p["started_at_ns"], "started_at_ns") == at && at >= j.ready, "job_started readiness/start mismatch")
		pool := p.s("pool_id")
		hp := v.h.pools[pool]
		require(hp != nil, "job_started: undeclared pool %s", pool)
		require(setOf(hp["repositories"], "pool repositories")[repo] && p.s("repository") == repo, "job_started: wrong-repository pool")
		slot := p.s("runner_slot_id")
		require(v.slots[slot] == "", "runner slot freed before effective end: %s still holds %s", slot, v.slots[slot])
		v.slots[slot] = j.id
		j.started, j.start, j.pool, j.slot = true, at, pool, slot
		v.occupancy[pool]++
		v.peak[pool] = max(v.peak[pool], v.occupancy[pool])
		require(v.occupancy[pool] <= int(integer(hp["capacity"], "capacity")), "occupancy exceeds pool %s capacity", pool)
	case "job_cancel_requested":
		j := v.job(p.s("job_instance_id"))
		require(!j.ended && j.cancelAt == nil && ns(p["request_at_ns"], "request_at_ns") == at, "job_cancel_requested: duplicate or wrong request time")
		j.cancelAt = new(at)
	case "job_ended":
		v.jobEnd(p, at)
	case "job_wait_changed":
		j := v.job(p.s("job_instance_id"))
		require(j.started && !j.ended && ns(p["transition_at_ns"], "transition_at_ns") == at, "job_wait_changed outside running job")
		state := p.s("controlling_state")
		reason := p.s("wait_reason")
		pending := in(state, "behind_front", "verdict_pending", "caller_ended_without_verdict")
		require(pending || in(state, "at_front", "group_left", "age_limit", "verdict_completed", "job_timeout", "cancel_requested"), "unknown job wait controlling_state %s", state)
		if j.waiting == nil {
			j.waiting = &waitSpan{reason, at, 0}
		}
		require(j.waiting.name == reason, "job wait mismatched reason")
		if !pending {
			j.waiting.to = at
			j.waits = append(j.waits, *j.waiting)
			j.waiting = nil
		}
	case "request_started":
		require(v.h.full, "not_requested stream emits modeled API request")
		v.requestStart(p, repo, at)
	case "response_received":
		require(v.h.full, "not_requested stream emits modeled API response")
		v.response(p, at)
	case "background_api_activity":
		require(v.h.full, "not_requested stream emits background API activity")
		v.backgroundEvents = append(v.backgroundEvents, p)
	case "boundary_snapshot":
		require(at == v.h.end-v.h.from && ns(p["boundary_at_ns"], "boundary_at_ns") == at, "boundary_snapshot time differs from simulation_end")
		v.boundary = p
		v.seenBoundary = true
	case "pr_event":
		if p["arrival_copy_id"] != nil {
			v.copy(p.s("arrival_copy_id"))
		}
	}
}
func (v *validator) prior(id string, seq int64) int64 {
	prefix := v.h.id + "/"
	require(strings.HasPrefix(id, prefix), "cause/reference event belongs to another run")
	n, err := strconv.ParseInt(strings.TrimPrefix(id, prefix), 10, 64)
	require(err == nil && n > 0 && n < seq, "cause_event_id/reference %s is not an earlier event", id)
	return n
}
func (v *validator) copy(id string) *copyState {
	c := v.copies[id]
	require(c != nil, "unknown arrival_copy_id %s", id)
	return c
}
func (v *validator) job(id string) *jobState {
	j := v.jobs[id]
	require(j != nil, "unknown job_instance_id %s", id)
	return j
}
func (v *validator) attempt(id string) *attemptState {
	a := v.attempts[id]
	require(a != nil, "unknown workflow_attempt_id %s", id)
	return a
}
func (v *validator) group(id string) *groupState {
	g := v.groups[id]
	require(g != nil, "unknown group_id %s", id)
	return g
}
func (v *validator) opening(p object) {
	for _, x := range list(p["copies"], "opening copies") {
		c := asObject(x, "opening copy")
		c.fields("arrival_copy_id source_pr_id source_head source_class ready_at", "")
		id := c.s("arrival_copy_id")
		require(v.copies[id] == nil, "opening copy identity collision")
		require(stamp(c["ready_at"], "ready_at") < v.h.from, "opening copy not carry-in")
		v.copies[id] = &copyState{source: c.s("source_pr_id"), head: c.s("source_head"), class: c.s("source_class")}
	}
	for _, k := range []string{"groups", "running_attempts", "occupied_runner_slots"} {
		if len(list(p[k], k)) > 0 {
			v.missing = append(v.missing, "opening_snapshot "+k+": v19 initial-state producer interface unavailable")
		}
	}
}
func (v *validator) stayEnd(p object, cause string) {
	id := p.s("queue_stay_id")
	s := v.stays[id]
	require(s != nil && !s.ended, "queue_stay_ended: missing or twice-ended stay")
	cp := p.s("arrival_copy_id")
	require(s.copy == cp, "queue_stay_ended: copy/stay collision")
	c := v.copy(cp)
	require(c.class == p.s("source_class"), "reentry source_class fit differs from copy's class")
	s.ended = true
	c.stay = ""
	if p.s("reason") == "merged" {
		return
	}
	c.removals++
	require(integer(p["removal_index"], "removal_index") == c.removals, "removal ordinal mismatch")
	require(p["run_cause"] == p["run_cause_class"], "run cause class mismatch")
	c.censored = boolean(p["source_censored"], "source_censored")
	allowed := boolean(p["reentry_allowed"], "reentry_allowed")
	origin := p.s("reentry_origin")
	if c.censored {
		require(allowed && origin == "drawn", "censored source abandoned instead of drawn reentry")
	}
	if origin == "abandoned" {
		require(!allowed && boolean(p["matched"], "matched") && in(p.s("source_terminal_state"), "closed", "merged") && p["source_terminal_at"] != nil, "abandonment lacks matched terminal source evidence")
	}
	if origin == "drawn" {
		scope := p.s("fit_scope")
		samples := natural(p["class_wait_sample_count"], "class_wait_sample_count")
		require(in(scope, "source_class_removal", "source_class_pooled"), "drawn reentry fit_scope unknown")
		require((samples >= 30 && scope == "source_class_removal") || (samples < 30 && scope == "source_class_pooled"), "reentry fit uses wrong source-class floor/pool")
	}
	if allowed {
		require(ns(p["reentry_delay_ns"], "reentry_delay_ns") >= 0, "negative reentry wait")
	}
	if p["run_cause"] == "conflict" {
		// The removal's cause is one exact conflict_evaluated record. Its question names the
		// subject it removes; an earlier conflict of another copy proves nothing here.
		n := v.prior(cause, v.seq)
		q, ok := v.conflictAt[n]
		require(ok, "conflict removal not caused by conflict_evaluated")
		asked := v.questions[q]
		require(asked.answer, "conflict removal caused by question %s, which found no conflict", q)
		require(asked.subject == cp, "conflict removed opposing entry %s instead of question %s's subject %s", cp, q, asked.subject)
	}
}
func (v *validator) conflict(p object) {
	q := p.s("question_id")
	subject := p.s("subject_arrival_copy_id")
	c := v.copy(subject)
	require(c.head == p.s("subject_source_head"), "conflict subject source head differs")
	pair := []string{p.s("subject_simulated_head"), nullableText(p["opposing_simulated_head"], "opposing_simulated_head")}
	sort.Strings(pair)
	key := strings.Join(pair, "|") + nullableText(p["initial_base_commit"], "initial_base_commit")
	answer := boolean(p["conflict"], "conflict")
	if boolean(p["reused"], "reused") {
		old, ok := v.questions[p.s("original_question_id")]
		require(ok && old.pair == key && old.answer == answer, "reused conflict answer differs from original question")
		require(str(p["decision_source"], "decision_source") == "" && p["reason"] == nil, "reused answer draws again")
	} else {
		require(p["original_question_id"] == nil && v.pairs[key] == "", "conflict pair draws again rather than reuse")
		p.s("decision_source")
		v.pairs[key] = q
	}
	require(v.questions[q].pair == "", "conflict question_id repeated")
	v.questions[q] = conflictState{subject, key, answer}
	v.conflictAt[v.seq] = q
}
func (v *validator) jobEnd(p object, at int64) {
	j := v.job(p.s("job_instance_id"))
	require(!j.ended && ns(p["effective_end_ns"], "effective_end_ns") == at, "job_ended: duplicate or effective end mismatch")
	if j.cancelAt != nil {
		require(at >= *j.cancelAt, "slot freed before cancellation effective end")
	}
	released := boolean(p["slot_released"], "slot_released")
	require(released == j.started, "slot_released inconsistent with actual job start")
	if j.started {
		require(v.slots[j.slot] == j.id, "slot released by another job")
		delete(v.slots, j.slot)
		v.occupancy[j.pool]--
	}
	j.ended, j.end, j.outcome = true, at, p.s("outcome")
	if j.waiting != nil {
		j.waiting.to = at
		j.waits = append(j.waits, *j.waiting)
		j.waiting = nil
	}
	if p["cancel_class"] == "independent" && j.attempt != "" {
		a := v.attempt(j.attempt)
		require(!in(a.reason, "group_replaced", "group_removed"), "replacement/removal-caused cancel counted independent")
	}
	if j.outcome == "skipped" {
		for _, dep := range j.needs {
			require(v.jobs[dep] != nil, "selected dependency with no attempt counted as skipped")
		}
	}
	require(len(list(p["flake_ids"], "flake_ids")) == 0 || v.h.m.s("flake_scenario") != "off", "flake_ids present while flakes off")
}
func (v *validator) finish() {
	require(v.seenOpening && v.seenBoundary, "stream missing opening_snapshot or boundary_snapshot")
	openCopies := setOf(v.boundary["open_copies"], "open_copies")
	for id := range v.manifest.expected {
		c := v.copies[id]
		require(c != nil && c.arrived, "manifest copy %s lacks ready_arrival", id)
	}
	for id, c := range v.copies {
		require(c.outcome != "", "copy %s lacks terminal copy_outcome", id)
		require(openCopies[id] == (c.outcome == "open_at_boundary"), "boundary open copy %s disagrees with terminal outcome", id)
	}
	for id := range openCopies {
		v.copy(id)
	}
	openJobs := map[string]object{}
	for _, x := range list(v.boundary["open_jobs"], "open_jobs") {
		b := asObject(x, "boundary job")
		id := b.s("job_instance_id")
		require(openJobs[id] == nil, "boundary job repeated")
		openJobs[id] = b
		v.job(id)
	}
	for id, j := range v.jobs {
		if !j.ended {
			b := openJobs[id]
			require(b != nil, "boundary omits open job %s or its effective cancel end", id)
			if j.started {
				require(b["runner_slot_id"] == j.slot && b["pool_id"] == j.pool, "boundary releases open job slot")
			}
		} else {
			require(openJobs[id] == nil, "boundary retains ended job %s", id)
		}
		v.checkIntrinsic(j)
	}
	for _, g := range v.groups {
		require(g.retired || g.resolved || g.deadline >= v.last, "group %s unresolved past deadline", g.id)
	}
	v.checkCoverage()
	if v.h.full {
		v.checkRequestCoverage()
	}
}
func (v *validator) checkIntrinsic(j *jobState) {
	if j.source == "" || !j.started {
		return
	}
	raw := v.raw.job(j.repo, j.source)
	if raw.runner == "" || len(raw.steps) == 0 {
		return
	}
	require(raw.start != nil && raw.end != nil, "source job %s has unknown intrinsic timing", raw.id)
	known := map[string]bool{}
	for _, other := range v.jobs {
		if other.key == j.key && other.repo == j.repo {
			for _, w := range other.waits {
				known[w.name] = true
			}
		}
	}
	wait := int64(0)
	for _, s := range raw.steps {
		for name := range known {
			if strings.Contains(strings.ToLower(name), strings.ToLower(s.name)) || strings.Contains(strings.ToLower(s.name), strings.ToLower(name)) {
				require(s.start != nil && s.end != nil, "source wait step %s has unknown timing", s.name)
				wait += *s.end - *s.start
				break
			}
		}
	}
	modeled := int64(0)
	for _, w := range j.waits {
		modeled += w.to - w.from
	}
	if j.waiting != nil {
		modeled += v.last - j.waiting.from
	}
	end := j.end
	if !j.ended {
		end = v.last
	}
	want := *raw.end - *raw.start - wait
	got := end - j.start - modeled
	if !j.ended || j.cancelAt != nil || j.outcome == "cancelled" {
		require(got <= want, "duplicated historical wait: instance %s source job %s intrinsic %d exceeds %d", j.id, j.source, got, want)
	} else {
		require(got == want, "intrinsic/duplicated historical wait: instance %s source job %s intrinsic %d, source less wait %d", j.id, j.source, got, want)
	}
}
func (v *validator) checkCoverage() {
	for _, r := range v.raw.reaches {
		for _, j := range v.raw.jobs {
			if j.repo != r.repo || j.runner == "" || len(j.steps) == 0 || j.start == nil || j.end == nil || *j.start >= min(v.h.end, r.end) || *j.end <= max(v.h.from, r.from) {
				continue
			}
			found := false
			for _, s := range v.jobs {
				if s.repo == r.repo && s.source == j.id && s.started {
					found = true
					require(s.start == max(*j.start, v.h.from)-v.h.from, "occupancy source job %s start mismatch", j.id)
					if *j.end < v.h.end {
						require(s.ended && s.end == *j.end-v.h.from, "occupancy source job %s effective end mismatch", j.id)
					}
				}
			}
			require(found, "occupancy interval missing: %s source job %s", r.repo, j.id)
		}
		for _, gap := range [][2]int64{{v.h.from, min(r.from, v.h.end)}, {max(r.end, v.h.from), v.h.end}} {
			if gap[0] >= gap[1] {
				continue
			}
			found := false
			for _, x := range list(v.boundary["remaining_contributions"], "remaining_contributions") {
				p := asObject(x, "remaining contribution")
				if p["competitor"] == r.repo && p["kind"] == "occupancy" && in(p.s("status"), "unknown", "bounded") {
					found = stamp(p["from"], "from") <= gap[0] && stamp(p["to"], "to") >= gap[1]
					if found {
						break
					}
				}
			}
			require(found, "occupancy coverage gap for %s [%s,%s) omitted from boundary_snapshot", r.repo, iso(gap[0]), iso(gap[1]))
		}
	}
}
