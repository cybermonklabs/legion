package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

var scriptActs = []string{"started_act", "removal_act", "dequeued_act"}

// cancelLog validates one retained actor-job log record as the collector keeps it: its identity,
// act, original whole-log digest, and kept lines, the first a decision, numbers rising, a refusal
// naming a run or a status, every other kind naming its run and no status, and an inferred call
// only right after the decision that implies it, with its number, run and text.
func cancelLog(p object, job string) {
	p.fields("job_id run_id run_attempt act read_at digest lines", "unavailable")
	require(rawNumber(p["job_id"], "cancel log job_id") == job, "cancel log %s names another job", job)
	rawNumber(p["run_id"], "cancel log run_id")
	require(integer(p["run_attempt"], "cancel log run_attempt") > 0, "cancel log attempt not positive")
	act := asObject(p["act"], "cancel log act")
	act.fields("name workflow job", "")
	require(in(act.s("name"), scriptActs...), "cancel log act %s is no act a cancellation policy knows", act.s("name"))
	act.s("workflow")
	act.s("job")
	stamp(p["read_at"], "cancel log read_at")
	lines := list(p["lines"], "cancel log lines")
	if p["unavailable"] != nil {
		str(p["unavailable"], "unavailable")
		require(p["digest"] == "" && len(lines) == 0, "an unavailable cancel log of job %s invents evidence", job)
		return
	}
	digestText(p["digest"], "cancel log digest")
	var previous object
	for i, x := range lines {
		l := asObject(x, "raw cancellation line")
		l.fields("line_number kind text", "run_id http_status inferred")
		n := integer(l["line_number"], "line_number")
		kind := l.s("kind")
		require(in(kind, "decision", "call", "accepted", "refused"), "cancel log line kind %s unknown", kind)
		require(n > 0 && (i > 0 || kind == "decision") && (previous == nil || n >= integer(previous["line_number"], "line_number")), "cancel log of job %s keeps line %d out of its place", job, n)
		l.s("text")
		if l["run_id"] != nil {
			rawNumber(l["run_id"], "cancel line run_id")
		}
		if kind == "refused" {
			require(l["run_id"] != nil || l["http_status"] != nil, "cancel log refusal names no run and no status")
			if l["http_status"] != nil {
				require(integer(l["http_status"], "http_status") >= 400, "cancel log refusal status is no HTTP failure")
			}
		} else {
			require(l["run_id"] != nil && l["http_status"] == nil, "cancel log %s line names no run, or a status", kind)
		}
		if l["inferred"] != nil && boolean(l["inferred"], "inferred") {
			require(kind == "call" && previous != nil && previous["kind"] == "decision" && equal(previous["line_number"], l["line_number"]) && previous["run_id"] == l["run_id"] && previous["text"] == l["text"],
				"cancel log of job %s holds an inferred call no decision implies", job)
		}
		previous = l
	}
}

// cancelDiagnostics validates one retained cancelled-job annotation record.
func cancelDiagnostics(p object, run string) {
	p.fields("run_id run_attempt job_id check_run_id read_at digest annotations", "unavailable")
	require(rawNumber(p["run_id"], "diagnostic run_id") == run, "cancel diagnostic %s names another run", run)
	require(integer(p["run_attempt"], "diagnostic run_attempt") > 0, "cancel diagnostic attempt not positive")
	rawNumber(p["job_id"], "diagnostic job_id")
	stamp(p["read_at"], "diagnostic read_at")
	notes := list(p["annotations"], "annotations")
	if p["unavailable"] != nil {
		str(p["unavailable"], "unavailable")
		require(p["digest"] == "" && len(notes) == 0, "an unavailable cancel diagnostic of run %s invents evidence", run)
		return
	}
	rawNumber(p["check_run_id"], "diagnostic check_run_id")
	digestText(p["digest"], "cancel diagnostic digest")
	for _, x := range notes {
		a := asObject(x, "cancel annotation")
		a.fields("kind message", "group actor")
		a.s("message")
		switch a.s("kind") {
		case "concurrency":
			require(a["actor"] == nil, "concurrency annotation names an actor")
			a.s("group")
		case "forced":
			require(a["group"] == nil, "forced-cancel annotation names a group")
			a.s("actor")
		default:
			reject("cancel annotation kind %s unknown", a.s("kind"))
		}
	}
}

// lineTime is the instant a kept log line's own timestamp gives.
func lineTime(text string) (int64, bool) {
	first, _, _ := strings.Cut(strings.TrimPrefix(text, "\uFEFF"), " ")
	t, err := time.Parse(time.RFC3339Nano, first)
	if err != nil {
		return 0, false
	}
	return t.UnixNano(), true
}

// actStep is the one step of the actor job, the runner's own steps passed over, that started at or
// before the line's time and completed in or after the line's second.
func actStep(j rawJob, at int64) (rawStep, bool) {
	var held []rawStep
	for _, s := range j.steps {
		if s.name == "Set up job" || s.name == "Complete job" || strings.HasPrefix(s.name, "Post ") || s.start == nil || s.end == nil {
			continue
		}
		if *s.start <= at && at < *s.end+int64(time.Second) {
			held = append(held, s)
		}
	}
	if len(held) != 1 {
		return rawStep{}, false
	}
	return held[0], true
}

// validateCancellationEvidence checks the policy's actor, target and time references against the
// retained raw records, not against step overlap or a policy label alone. A retained slice is
// never hashed as though it were the original full log; the policy's full-log digest must match
// the collector's retained digest. Accepted calls, refusals and stops stay distinct facts: a 409
// is a call and no stop, and a run two acts' direct evidence names is joined to neither.
func (v *validator) validateCancellationEvidence() {
	c := v.cancellation
	traced := c["trace_manifest_digest"] != nil
	attempts := map[string][]object{}
	for _, x := range list(c["attempts"], "cancellation attempts") {
		a := asObject(x, "cancel attempt")
		a.fields("accepted act actor_job_id actor_run_id call decision log_digest outcome refusals repository target_run_id", "")
		repo := a.s("repository")
		require(repository.MatchString(repo), "cancel attempt repository invalid")
		job := rawNumber(a["actor_job_id"], "actor_job_id")
		run := rawNumber(a["actor_run_id"], "actor_run_id")
		target := rawNumber(a["target_run_id"], "target_run_id")
		require(in(a.s("act"), scriptActs...), "cancel attempt act %s makes no logged call", a.s("act"))
		r := v.raw.cancels[rawKey(repo, job)]
		require(r != nil, "cancellation evidence not collected: actor job %s retained cancellation log missing", job)
		require(rawNumber(r["run_id"], "run_id") == run && r["digest"] == a["log_digest"], "cancel attempt actor/full-log digest differs from retained raw evidence")
		require(asObject(r["act"], "raw act")["name"] == a["act"], "cancel attempt names another actor policy")
		named := func(value any, kind string) {
			want := asObject(value, "cancel line ref")
			want.fields("http_status inferred line_number", "")
			found := false
			for _, line := range list(r["lines"], "raw cancel lines") {
				l := asObject(line, "raw cancellation line")
				if !equal(l["line_number"], want["line_number"]) || l["kind"] != kind || l["run_id"] != nil && rawNumber(l["run_id"], "run_id") != target {
					continue
				}
				if l["run_id"] == nil && kind != "refused" {
					continue
				}
				inferred := l["inferred"] != nil && boolean(l["inferred"], "inferred")
				require(inferred == boolean(want["inferred"], "inferred"), "cancel call inference differs from raw line")
				require(equal(want["http_status"], l["http_status"]), "cancel %s line %s HTTP status differs from the retained line", kind, fmt.Sprint(want["line_number"]))
				found = true
				break
			}
			require(found, "cancellation %s line reference does not name retained actor/target evidence", kind)
		}
		for _, field := range []string{"decision", "call", "accepted"} {
			if a[field] != nil {
				named(a[field], field)
			}
		}
		refusals := list(a["refusals"], "refusals")
		for _, x := range refusals {
			named(x, "refused")
		}
		want := "no_call"
		switch {
		case a["accepted"] != nil && len(refusals) > 0:
			want = "contradictory"
		case a["accepted"] != nil:
			want = "accepted"
		case len(refusals) > 0:
			want = "refused"
		case a["call"] != nil:
			want = "unanswered"
		}
		require(a.s("outcome") == want, "cancel attempt outcome %s differs from its retained lines (%s): a refusal is a call and no successful stop", a.s("outcome"), want)
		attempts[repo+"/"+run+"/"+target] = append(attempts[repo+"/"+run+"/"+target], a)
	}
	joined := map[string]object{}
	targets := map[string]object{}
	for _, x := range list(c["targets"], "cancellation targets") {
		t := asObject(x, "cancel target")
		t.fields("join joins no_observation observations reason repository run_attempt run_id workflow", "")
		repo := t.s("repository")
		require(repository.MatchString(repo), "cancel target repository invalid")
		target := rawNumber(t["run_id"], "run_id")
		require(targets[repo+"/"+target] == nil, "cancellation target %s repeated", target)
		targets[repo+"/"+target] = t
		natural(t["run_attempt"], "run_attempt")
		str(t["workflow"], "workflow")
		for _, x := range list(t["no_observation"], "no_observation") {
			g := asObject(x, "job gap")
			g.fields("job_id reason", "")
			rawNumber(g["job_id"], "no_observation job_id")
			g.s("reason")
		}
		joins := list(t["joins"], "joins")
		join := t.s("join")
		if join == "joined" {
			require(len(joins) == 1, "ambiguous cancellation actors cannot prove one successful stop")
		}
		want := map[int]string{0: "unjoined", 1: "joined"}[min(len(joins), 2)]
		if want == "" {
			want = "ambiguous"
		}
		require(join == want, "cancellation target %s is %s, but its %d direct joins make it %s", target, join, len(joins), want)
		require(natural(t["observations"], "observations") == 0 || join == "joined", "cancellation target %s is %s yet claims stop observations", target, join)
		if join == "joined" {
			str(t["reason"], "reason")
		} else {
			t.s("reason")
		}
		for _, x := range joins {
			j := asObject(x, "target join")
			j.fields("act actor_job_id actor_run_id evidence request_at", "")
			actor := rawNumber(j["actor_run_id"], "actor_run_id")
			j.s("evidence")
			if j["request_at"] != nil {
				stamp(j["request_at"], "request_at")
			}
			switch act := j.s("act"); {
			case act == "github_concurrency":
				require(j["actor_job_id"] == nil && j["request_at"] != nil, "concurrency join names an actor job or no newer run's creation")
				require(v.raw.diagnostics[rawKey(repo, target)] != nil, "concurrency cancellation diagnostic not collected for target %s", target)
			case in(act, scriptActs...):
				v.scriptJoin(j, attempts[repo+"/"+actor+"/"+target], repo, traced)
			default:
				reject("cancellation target %s join names act %s, which has no direct evidence", target, act)
			}
		}
		if join == "joined" {
			joined[repo+"/"+target] = asObject(joins[0], "join")
		}
	}
	given := map[string]int64{}
	for _, x := range list(c["acts"], "cancellation acts") {
		a := asObject(x, "act policy")
		a.fields("act actor api_calls effective_stop_source observations release request_time_source timing trigger", "")
		act := a.s("act")
		require(in(act, append([]string{"github_concurrency", "dispatch_webhook_canceller"}, scriptActs...)...), "cancellation act %s unknown", act)
		require(a.s("release") == "effective_end", "cancellation policy frees runner slot at request rather than effective_end")
		for _, k := range []string{"actor", "effective_stop_source", "request_time_source", "trigger"} {
			a.s(k)
		}
		calls := asObject(a["api_calls"], "api_calls")
		calls.fields("bound source status", "")
		calls.s("source")
		require(in(calls.s("status"), "traced", "bounded", "none"), "act %s api_calls status unknown", act)
		require((calls["bound"] != nil) == (calls["status"] == "bounded"), "act %s call bound present without bounded calls, or absent with them", act)
		if calls["bound"] != nil {
			b := asObject(calls["bound"], "call bound")
			b.fields("content_count per_event source", "")
			b.s("source")
			if b["content_count"] != nil {
				natural(b["content_count"], "content_count")
			}
			for _, x := range list(b["per_event"], "per_event") {
				e := asObject(x, "event bound")
				e.fields("app_jwt_calls calls core_calls event", "")
				e.s("event")
				require(natural(e["app_jwt_calls"], "app_jwt_calls")+natural(e["core_calls"], "core_calls") == natural(e["calls"], "calls"), "act %s per-event calls differ from their core and App-JWT parts", act)
			}
		}
		observations := list(a["observations"], "stop observations")
		require(a.s("timing") == map[bool]string{true: "measured", false: "unknown"}[len(observations) > 0], "act %s timing %s differs from its %d observations", act, a.s("timing"), len(observations))
		for _, x := range observations {
			o := asObject(x, "stop observation")
			o.fields("actor_job_id actor_run_id delay_seconds repository request_at stopped_at target_job_id target_run_attempt target_run_id", "")
			repo := o.s("repository")
			id := rawNumber(o["target_job_id"], "target_job_id")
			j := v.raw.job(repo, id)
			request, stop := stamp(o["request_at"], "request_at"), stamp(o["stopped_at"], "stopped_at")
			require(j.runner != "" && len(j.steps) > 0 && j.conclusion == "cancelled" && j.end != nil && *j.end == stop && j.run == rawNumber(o["target_run_id"], "target_run_id") && j.attempt == integer(o["target_run_attempt"], "target_run_attempt"),
				"cancellation observation target job/start/stop/conclusion differs from raw job %s", id)
			require(stop >= request && integer(o["delay_seconds"], "delay_seconds") == (stop-request)/int64(time.Second), "cancellation effective-stop delay differs from exact request/stop instants")
			actor := rawNumber(o["actor_run_id"], "actor_run_id")
			target := rawNumber(o["target_run_id"], "target_run_id")
			join := joined[repo+"/"+target]
			require(join != nil && join["act"] == act && rawNumber(join["actor_run_id"], "actor_run_id") == actor && equal(join["actor_job_id"], o["actor_job_id"]),
				"stop observation of run %s has no unique direct %s join by run %s; step overlap is insufficient", target, act, actor)
			require(join["request_at"] != nil && stamp(join["request_at"], "request_at") == request, "stop observation request_at differs from its join's request time")
			given[repo+"/"+target]++
		}
	}
	for key, t := range targets {
		require(natural(t["observations"], "observations") == given[key], "cancellation target %s observation count differs from its acts' observations", key)
	}
}

// scriptJoin checks one join of a logged act against its direct attempt: the removal act's
// accepted call, or a started or dequeued act's decision whose call no line refuses, made in a
// step that succeeded; its request time is the start of the step that wrote the attempt's first
// line where the retained actor job places one. A started act's call time read from a trace is not
// rechecked here.
func (v *validator) scriptJoin(j object, attempts []object, repo string, traced bool) {
	act := j.s("act")
	silent := act == "started_act" || act == "dequeued_act"
	var direct object
	for _, a := range attempts {
		if a["act"] != act || !equal(a["actor_job_id"], j["actor_job_id"]) {
			continue
		}
		if act == "removal_act" && a["outcome"] == "accepted" || silent && a["decision"] != nil && a["outcome"] == "unanswered" {
			direct = a
		}
	}
	require(direct != nil, "cancellation target claims stop without direct non-refused actor evidence; step overlap is insufficient")
	first := direct["decision"]
	if first == nil {
		first = direct["accepted"]
	}
	number := asObject(first, "line ref")["line_number"]
	log := v.raw.cancels[rawKey(repo, rawNumber(direct["actor_job_id"], "actor_job_id"))]
	at, timed := int64(0), false
	for _, x := range list(log["lines"], "raw cancel lines") {
		if l := asObject(x, "line"); equal(l["line_number"], number) {
			at, timed = lineTime(l.s("text"))
			break
		}
	}
	actor, held := v.raw.jobs[rawKey(repo, rawNumber(direct["actor_job_id"], "actor_job_id"))]
	step, found := rawStep{}, false
	if held && timed {
		step, found = actStep(actor, at)
	}
	require(!silent || !found || step.conclusion == "success", "%s join rests on a decision in a step that did not succeed", act)
	switch {
	case act == "started_act" && traced:
	case found:
		require(j["request_at"] != nil && stamp(j["request_at"], "request_at") == *step.start, "%s join request time differs from the start of the actor step that wrote its line", act)
	default:
		require(j["request_at"] == nil, "%s join claims a request time no retained actor job step gives", act)
	}
}

func (v *validator) checkRequestCoverage() {
	for _, j := range v.jobs {
		if j.repo != v.h.repo || !j.started {
			continue
		}
		var candidates []*apiTrace
		for _, t := range v.api.templates {
			if t.catalog["inventory_job_id"] == j.source && t.catalog["repository"] == j.repo && t.catalog["job_key"] == j.key {
				candidates = append(candidates, t)
			}
		}
		if len(candidates) != 1 {
			v.missing = append(v.missing, "instance "+j.id+": unique complete original trace binding missing")
			continue
		}
		t := candidates[0]
		if t.catalog["status"] != "bound" {
			v.missing = append(v.missing, "trace "+t.job.s("trace_id")+": "+str(t.catalog["reason"], "reason"))
			continue
		}
		for seq, r := range t.requests {
			key := j.id + "/" + strconv.FormatInt(seq, 10)
			if v.requests[key] != nil {
				continue
			}
			if r["offset_ns"] == nil {
				v.missing = append(v.missing, fmt.Sprintf("instance %s request %d: signed source timing unknown", j.id, seq))
				continue
			}
			at := j.start + integer(r["offset_ns"], "offset_ns")
			if at < j.start {
				v.missing = append(v.missing, fmt.Sprintf("instance %s request %d: signed offset %s falls before its causal transition under v19", j.id, seq, fmt.Sprint(r["offset_ns"])))
				continue
			}
			if j.ended && at > j.end || at >= v.h.end-v.h.from {
				continue
			}
			if len(j.waits) > 0 {
				v.missing = append(v.missing, "instance "+j.id+": state-driven request source/policy segment unavailable for missing request "+strconv.FormatInt(seq, 10))
				continue
			}
			reject("original trace request omitted: instance %s trace %s request_seq %d", j.id, t.job.s("trace_id"), seq)
		}
	}
}

func waitStepName(reason string) string {
	parts := strings.Split(reason, "#")
	return parts[len(parts)-1]
}
