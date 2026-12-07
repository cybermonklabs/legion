package main

import (
	"bufio"
	"bytes"
	"fmt"
	"math/big"
	"sort"
	"strconv"
	"strings"
)

type apiTrace struct {
	job, binding, catalog object
	requests              map[int64]object
	instants              map[string]*int64
}
type apiInputs struct {
	templates, recorded map[string]*apiTrace
	sidecar             object
}

func readAPI(o options, h header, raw rawData) apiInputs {
	b := fileMatches(o.request, h.m.s("request_input_digest"), "--request-input")
	s := asObject(parseJSON(b, "request-input"), "request-input")
	s.fields("mode recorded_observations schema_version templates traces_workload_head workload", "")
	require(integer(s["schema_version"], "request-input.schema_version") == 1 && s["mode"] == h.mode && s["workload"] == h.m["workload_revision"] && equal(s["traces_workload_head"], h.m["traces_workload_head"]), "request-input mode/workload/trace head differs from header")
	a := apiInputs{sidecar: s}
	a.templates = readTraceRole(o.traces, o.bindings, o.reference, asObject(s["templates"], "templates"), h, raw, "templates")
	if s["recorded_observations"] != nil {
		a.recorded = readTraceRole(o.recorded, o.recordedBindings, o.recordedReference, asObject(s["recorded_observations"], "recorded_observations"), h, raw, "recorded_observations")
	} else {
		require(o.recorded == "" && o.recordedBindings == "" && o.recordedReference == "", "recorded files not named by sidecar")
	}
	return a
}
func readTraceRole(manifest, bindings, reference string, s object, h header, raw rawData, role string) map[string]*apiTrace {
	s.fields("bindings_digest manifest_digest producer_revision reference_digest source_digest traces", "")
	mb := fileMatches(manifest, digestText(s["manifest_digest"], "manifest_digest"), role+" manifest")
	bb := fileMatches(bindings, digestText(s["bindings_digest"], "bindings_digest"), role+" bindings")
	rb := fileMatches(reference, digestText(s["reference_digest"], "reference_digest"), role+" reference")
	m := asObject(parseJSON(mb, role+" manifest"), "manifest")
	m.fields("jobs producer_revision schema_version source_digest", "")
	require(integer(m["schema_version"], "schema_version") == 1 && m["source_digest"] == s["source_digest"] && m["producer_revision"] == s["producer_revision"], "%s manifest source/schema differs from sidecar", role)
	out := map[string]*apiTrace{}
	for _, x := range list(m["jobs"], "trace jobs") {
		j := asObject(x, "trace job")
		j.fields("event_name job_duration_ns job_key matrix repository requests source_job_instance_id source_run_attempt source_run_id trace_id workflow_path", "selection_rule")
		id := j.s("trace_id")
		require(out[id] == nil, "trace_id repeated: %s", id)
		require(repository.MatchString(j.s("repository")), "trace repository invalid")
		j.s("workflow_path")
		j.s("event_name")
		j.s("job_key")
		asObject(j["matrix"], "matrix")
		positiveID(j["source_run_id"], "source_run_id")
		require(integer(j["source_run_attempt"], "source_run_attempt") > 0, "trace attempt not positive")
		j.s("source_job_instance_id")
		if j["job_duration_ns"] != nil {
			natural(j["job_duration_ns"], "job_duration_ns")
		}
		t := &apiTrace{job: j, requests: map[int64]object{}, instants: map[string]*int64{}}
		for _, x := range list(j["requests"], "trace requests") {
			r := asObject(x, "trace request")
			r.fields("api_host budget_owner_id budget_owner_kind charge_basis charge_class charge_upper_bound charged_units content_creation graphql_cost method offset_ns rate_limit rate_reset rate_resource request_count request_seq response_offset_ns route", "")
			n := integer(r["request_seq"], "request_seq")
			require(n > 0 && t.requests[n] == nil, "trace request_seq repeated/nonpositive")
			require(integer(r["request_count"], "request_count") == 1, "request_count must equal 1")
			r.s("api_host")
			r.s("route")
			method := r.s("method")
			require(strings.ToUpper(method) == method, "request method not uppercase")
			budgetOf(r)
			chargeCheck(r)
			if r["offset_ns"] != nil {
				integer(r["offset_ns"], "offset_ns")
			}
			if r["response_offset_ns"] != nil {
				integer(r["response_offset_ns"], "response_offset_ns")
			}
			t.requests[n] = r
		}
		out[id] = t
	}
	b := asObject(parseJSON(bb, role+" bindings"), "bindings")
	b.fields("jobs producer_revision reader_identity reader_reads schema_version trace_manifest_digest", "")
	require(integer(b["schema_version"], "schema_version") == 1 && b["trace_manifest_digest"] == s["manifest_digest"], "trace bindings manifest/schema mismatch")
	identity := asObject(b["reader_identity"], "reader_identity")
	identity.fields("app dedicated_shared_reader installation_id", "")
	identity.s("app")
	boolean(identity["dedicated_shared_reader"], "dedicated_shared_reader")
	positiveID(identity["installation_id"], "reader installation_id")
	asObject(b["reader_reads"], "reader_reads")
	for _, x := range list(b["jobs"], "bindings jobs") {
		binding := asObject(x, "binding")
		binding.fields("clock_anchor coverage inventory_job_id inventory_job_started_at join job_name job_started_at_source request_steps run_attempt_started_at run_attempt_started_at_source timing trace_id", "")
		t := out[binding.s("trace_id")]
		require(t != nil && t.binding == nil, "trace binding absent/repeated")
		t.binding = binding
		join := binding.s("join")
		require(in(join, "unambiguous", "ambiguous", "none"), "binding join invalid")
		timing := asObject(binding["timing"], "timing")
		timing.fields("bases join reasons status", "")
		bases := setOf(timing["bases"], "timing bases")
		stringsOf(timing["reasons"], "timing reasons")
		require(timing["join"] == join && in(timing.s("status"), "complete", "incomplete"), "binding timing join/status differs")
		binding.s("coverage")
		if binding["job_name"] != nil {
			binding.s("job_name")
		}
		for _, k := range []string{"job_started_at_source", "run_attempt_started_at_source"} {
			require(binding[k] == nil || in(str(binding[k], k), "job_context", "inventory"), "binding %s is neither job_context nor inventory", k)
		}
		if binding["run_attempt_started_at"] != nil {
			stamp(binding["run_attempt_started_at"], "run_attempt_started_at")
		}
		require((binding["run_attempt_started_at"] == nil) == (binding["run_attempt_started_at_source"] == nil), "binding run_attempt_started_at and its source are not given together")
		if binding["clock_anchor"] != nil {
			a := asObject(binding["clock_anchor"], "clock_anchor")
			a.fields("mono_ns offset_origin_mono_ns sample_gap_ns utc_ns utc_resolution_ns utc_source", "")
			ns(a["mono_ns"], "clock_anchor.mono_ns")
			ns(a["offset_origin_mono_ns"], "clock_anchor.offset_origin_mono_ns")
			ns(a["utc_ns"], "clock_anchor.utc_ns")
			require(ns(a["sample_gap_ns"], "clock_anchor.sample_gap_ns") >= 0 && ns(a["utc_resolution_ns"], "clock_anchor.utc_resolution_ns") > 0, "clock_anchor gap negative or resolution not positive")
			a.s("utc_source")
		} else {
			require(!bases["anchor"], "binding timing names an anchor basis with no clock_anchor")
		}
		if join == "unambiguous" {
			id := positiveID(binding["inventory_job_id"], "inventory_job_id")
			j := raw.job(t.job.s("repository"), id)
			require(j.run == t.job.s("source_run_id") && j.attempt == integer(t.job["source_run_attempt"], "source_run_attempt"), "trace binding points to another job/run/attempt")
			start := stamp(binding["inventory_job_started_at"], "inventory_job_started_at")
			require(j.start != nil && *j.start == start, "trace binding inventory_job_started_at differs from collected source job")
			if binding["job_name"] != nil {
				require(binding["job_name"] == j.name, "binding job_name differs from inventory")
			}
		} else {
			require(binding["inventory_job_id"] == nil && binding["inventory_job_started_at"] == nil, "ambiguous/none binding must not choose inventory origin")
		}
		if t.job["selection_rule"] == "source_job" {
			require(join == "unambiguous" && binding["coverage"] == "complete" && timing["status"] == "complete", "source_job binding is not complete/unambiguous")
		}
		seen := map[int64]bool{}
		last := int64(0)
		for _, x := range list(binding["request_steps"], "request_steps") {
			r := asObject(x, "request step")
			r.fields("request_seq step_key", "")
			n := integer(r["request_seq"], "request_seq")
			require(n > last && t.requests[n] != nil && !seen[n], "request_steps missing, duplicate, unknown or out of order")
			nullableText(r["step_key"], "step_key")
			seen[n] = true
			last = n
		}
		require(len(seen) == len(t.requests), "request_steps omits a trace request")
	}
	for _, x := range list(s["traces"], "sidecar traces") {
		c := asObject(x, "sidecar trace")
		c.fields("content event_name execution_revision inventory_job_id inventory_job_started_at job_key matrix reason repository selection_rule source_job_instance_id source_run_attempt source_run_id status trace_id workflow_path workflow_revision", "")
		t := out[c.s("trace_id")]
		require(t != nil && t.catalog == nil && t.binding != nil, "sidecar trace missing/duplicate or binding absent")
		t.catalog = c
		for _, k := range strings.Fields("event_name job_key matrix repository source_job_instance_id source_run_attempt source_run_id trace_id workflow_path") {
			require(equal(c[k], t.job[k]), "%s sidecar trace %s mismatched %s", role, c.s("trace_id"), k)
		}
		rule := nullableText(t.job["selection_rule"], "selection_rule")
		if rule != "source_job" {
			rule = "unbounded"
		}
		require(c["selection_rule"] == rule, "sidecar selection_rule differs from original manifest")
		for _, k := range []string{"inventory_job_id", "inventory_job_started_at"} {
			require(equal(c[k], t.binding[k]), "sidecar %s differs from supplied bindings", k)
		}
		if c["inventory_job_id"] != nil {
			j := raw.job(c.s("repository"), c.s("inventory_job_id"))
			require(j.run == c.s("source_run_id") && j.attempt == integer(c["source_run_attempt"], "source_run_attempt"), "sidecar binding swapped between same-named jobs from different runs")
		}
		if c["status"] == "bound" {
			require(c["workflow_revision"] != nil && c["execution_revision"] != nil && c["inventory_job_id"] != nil, "bound trace lacks proven revision/job binding")
			require(commit.MatchString(c.s("workflow_revision")) && commit.MatchString(c.s("execution_revision")), "bound trace revision not exact")
		}
		if run := raw.runs[rawKey(c.s("repository"), c.s("source_run_id"))]; run != nil {
			require(c["execution_revision"] == run["head_sha"], "trace execution revision differs from raw source run")
			require(c["workflow_path"] == run["path"] && c["event_name"] == run["event"], "trace workflow/event differs from raw source run")
		}
		if h.mode == "candidate" && role == "templates" && c["status"] == "bound" {
			content := asObject(c["content"], "candidate workload-content proof")
			content.fields("execution files final reason status", "")
			require(content["final"] == h.m["workload_revision"] && content["execution"] == c["execution_revision"] && content["status"] == "proven", "candidate content proof does not prove logical final workload")
			files := list(content["files"], "content files")
			require(len(files) > 0, "candidate content proof has no workload inputs")
			workflow := false
			for _, x := range files {
				p := asObject(x, "content blob")
				p.fields("execution final path", "")
				require(p["execution"] != nil && p["execution"] == p["final"] && commit.MatchString(p.s("execution")), "candidate required content differs or is unproven")
				workflow = workflow || p["path"] == c["workflow_path"]
			}
			require(workflow, "candidate content proof omits workflow blob")
		}
	}
	for id, t := range out {
		require(t.catalog != nil && t.binding != nil, "trace %s missing from sidecar or bindings", id)
	}
	readReference(rb, s, out, raw, role)
	return out
}
func chargeCheck(r object) {
	cl := r.s("charge_class")
	require(in(cl, "free", "charged_rest", "charged_graphql", "unknown"), "unknown charge_class")
	for _, k := range []string{"charged_units", "charge_upper_bound", "graphql_cost", "rate_limit", "rate_reset"} {
		if r[k] != nil {
			natural(r[k], k)
		}
	}
	if r["content_creation"] != nil {
		boolean(r["content_creation"], "content_creation")
	}
	if cl == "charged_graphql" && r["graphql_cost"] == nil {
		require(r["charge_upper_bound"] != nil && r["charge_basis"] != nil, "GraphQL unknown cost requires justified upper bound")
	}
}
func readReference(data []byte, set object, traces map[string]*apiTrace, raw rawData, role string) {
	s := bufio.NewScanner(bytes.NewReader(data))
	s.Buffer(make([]byte, 65536), 16*1024*1024)
	require(s.Scan(), "reference missing header")
	h := asObject(parseJSON(s.Bytes(), "reference header"), "reference header")
	h.fields("producer_revision schema_version scope source_digest", "")
	require(integer(h["schema_version"], "schema_version") == 1 && h["source_digest"] == set["source_digest"], "reference header source/schema differs")
	scope := asObject(h["scope"], "scope")
	scope.fields("interval inventory_capture repository", "")
	scope.s("inventory_capture")
	iv := asObject(scope["interval"], "reference interval")
	iv.fields("end start", "")
	require(stamp(iv["start"], "start") < stamp(iv["end"], "end"), "reference scope interval invalid")
	anchors := map[string]string{}
	for s.Scan() {
		l := asObject(parseJSON(s.Bytes(), role+" raw reference"), "reference line")
		l.fields("basis event inventory_job_id inventory_job_started_at inventory_job_started_at_precision_ns job_instance_id join mono_ns observation_id offset_origin_mono_ns raw_offset_ns reason repository request_seq run_attempt run_id stored_at trace_id utc_ns", "")
		t := traces[l.s("trace_id")]
		require(t != nil, "reference names unknown trace")
		event := l.s("event")
		require(in(event, "request", "response"), "reference event invalid")
		n := ns(l["request_seq"], "request_seq")
		require(n > 0 && t.requests[n] != nil, "reference names unknown request_seq")
		key := fmt.Sprintf("%d/%s", n, event)
		_, exists := t.instants[key]
		require(!exists, "reference repeats request/event")
		require(l["repository"] == scope["repository"] && l["repository"] == t.job["repository"] && l["run_id"] == t.job["source_run_id"] && ns(l["run_attempt"], "run_attempt") == integer(t.job["source_run_attempt"], "source_run_attempt") && l["job_instance_id"] == t.job["source_job_instance_id"], "reference source binding mismatch")
		tag := "start"
		if event == "response" {
			tag = "response"
		}
		require(l["observation_id"] == fmt.Sprintf("%s/%d/%s", l.s("job_instance_id"), n, tag), "reference observation_id mismatch")
		join := l.s("join")
		require(join == t.binding["join"], "reference join differs from bindings")
		if join == "unambiguous" {
			require(equal(l["inventory_job_id"], t.binding["inventory_job_id"]) && equal(l["inventory_job_started_at"], t.binding["inventory_job_started_at"]), "reference inventory source differs from sidecar binding")
			require(ns(l["inventory_job_started_at_precision_ns"], "inventory precision") > 0, "reference missing inventory precision")
		} else {
			require(in(join, "ambiguous", "none") && l["inventory_job_id"] == nil && l["inventory_job_started_at"] == nil && l["inventory_job_started_at_precision_ns"] == nil, "null I allowed only for ambiguous/none job")
		}
		basis := l.s("basis")
		var instant *int64
		switch basis {
		case "anchored":
			sum := new(big.Int).SetInt64(ns(l["utc_ns"], "utc_ns"))
			sum.Add(sum, big.NewInt(ns(l["offset_origin_mono_ns"], "offset_origin_mono_ns")))
			sum.Sub(sum, big.NewInt(ns(l["mono_ns"], "mono_ns")))
			sum.Add(sum, big.NewInt(ns(l["raw_offset_ns"], "raw_offset_ns")))
			require(sum.IsInt64(), "reference anchored epoch overflows INT64")
			at := sum.Int64()
			stored := stamp(l["stored_at"], "stored_at")
			floor := at - at%1000
			if at%1000 < 0 {
				floor -= 1000
			}
			require(floor == stored, "reference floor_us(raw anchor + offset) differs from stored timestamp")
			a := fmt.Sprint(l["utc_ns"], "/", l["mono_ns"], "/", l["offset_origin_mono_ns"])
			old := anchors[l.s("trace_id")]
			require(old == "" || old == a, "reference has inconsistent anchors for one job")
			anchors[l.s("trace_id")] = a
			anchor, held := t.binding["clock_anchor"].(object)
			require(held && anchor["utc_ns"] == l["utc_ns"] && anchor["mono_ns"] == l["mono_ns"] && anchor["offset_origin_mono_ns"] == l["offset_origin_mono_ns"], "reference anchor differs from its binding's clock_anchor")
			instant = &at
		case "timestamp":
			require(l["raw_offset_ns"] == nil && l["utc_ns"] == nil && l["mono_ns"] == nil && l["offset_origin_mono_ns"] == nil, "timestamp reference discarded a present monotonic offset")
			at := stamp(l["stored_at"], "stored_at")
			instant = &at
		case "unmapped":
			ns(l["raw_offset_ns"], "raw_offset_ns")
			l.s("reason")
		default:
			reject("reference basis unknown")
		}
		if instant != nil && join == "unambiguous" {
			origin := stamp(l["inventory_job_started_at"], "inventory_job_started_at")
			j := raw.job(l.s("repository"), l.s("inventory_job_id"))
			require(j.start != nil && origin == *j.start, "reference I differs from raw source job start")
			field := "offset_ns"
			if event == "response" {
				field = "response_offset_ns"
			}
			exported := t.requests[n][field]
			require(exported != nil && add(origin, integer(exported, field), "I + exported offset") == *instant, "reference raw instant differs from I + exported %s (signed nanoseconds retained)", field)
		}
		t.instants[key] = instant
	}
	require(s.Err() == nil, "raw reference read error")
	for id, t := range traces {
		for n, r := range t.requests {
			k := fmt.Sprintf("%d/request", n)
			_, ok := t.instants[k]
			require(ok, "reference omits request %d of %s", n, id)
			if r["response_offset_ns"] != nil {
				_, ok = t.instants[fmt.Sprintf("%d/response", n)]
				require(ok, "reference omits response %d of %s", n, id)
			}
		}
	}
}
func (v *validator) requestStart(p object, repo string, at int64) {
	j := v.job(p.s("job_instance_id"))
	require(j.started && !j.ended, "request_started after effective stop or before job start")
	n := integer(p["request_seq"], "request_seq")
	require(n > 0, "request_seq nonpositive")
	key := j.id + "/" + strconv.FormatInt(n, 10)
	require(v.requests[key] == nil, "state-driven request counted twice: job/request_seq already present")
	t := v.api.templates[p.s("trace_id")]
	require(t != nil, "request references missing trace binding")
	r := t.requests[n]
	require(r != nil, "request not present in original trace")
	c := t.catalog
	require(c["status"] == "bound", "request uses unbounded/incomplete trace")
	require(c["repository"] == repo && c["inventory_job_id"] == j.source && c["source_run_id"] == j.run && integer(c["source_run_attempt"], "attempt") == j.sourceAttempt && c["job_key"] == j.key, "request per-job trace binding mismatched source job/run/revision")
	if j.attempt != "" {
		w := v.workflows[v.attempt(j.attempt).run]
		require(w.path == c["workflow_path"] && w.event == c["event_name"], "request trace workflow/event differs from instance")
		if v.h.mode != "candidate" && w.status == "exact" {
			require(w.revision == c["workflow_revision"], "request trace workflow revision differs from selected instance revision")
		}
	}
	for _, k := range []string{"method", "budget_owner_kind", "budget_owner_id", "rate_resource"} {
		require(equal(p[k], r[k]), "request source %s mismatch", k)
	}
	require(p["normalized_route"] == r["route"], "request normalized route differs from source")
	offset := ns(p["offset_ns"], "offset_ns")
	require(r["offset_ns"] != nil && offset == integer(r["offset_ns"], "source offset_ns"), "request signed offset differs from trace")
	if v.h.mode == "recorded_schedule" {
		instant := t.instants[fmt.Sprintf("%d/request", n)]
		require(instant != nil && *instant-v.h.from == at, "recorded request instant differs from independently raw-derived reference")
	} else if len(j.waits) == 0 && j.waiting == nil {
		require(at == j.start+offset, "intrinsic request clock differs from job start + signed source offset")
	}
	v.requests[key] = &requestState{job: j.id, trace: p.s("trace_id"), seq: n, at: at, offset: offset, start: p}
}
func (v *validator) response(p object, at int64) {
	key := p.s("job_instance_id") + "/" + strconv.FormatInt(integer(p["request_seq"], "request_seq"), 10)
	q := v.requests[key]
	require(q != nil && q.response == nil, "response missing request or counted twice")
	require(at >= q.at, "response before request")
	r := v.api.templates[q.trace].requests[q.seq]
	for _, k := range []string{"request_count", "charge_class", "charged_units", "charge_upper_bound", "graphql_cost", "content_creation"} {
		require(equal(p[k], r[k]), "response accounting %s differs from original trace", k)
	}
	require(p["response_offset_ns"] != nil && r["response_offset_ns"] != nil && ns(p["response_offset_ns"], "response_offset_ns") == integer(r["response_offset_ns"], "source response offset"), "response offset differs from original trace or invented response")
	gap := integer(r["response_offset_ns"], "response_offset_ns") - q.offset
	require(at-q.at == gap, "response does not retain source request-to-response gap")
	q.response, q.responseAt = p, at
}

func traceIDs(m map[string]*apiTrace) []string {
	out := make([]string, 0, len(m))
	for id := range m {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}
