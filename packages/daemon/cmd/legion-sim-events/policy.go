package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// validateCancellationEvidence checks references against the retained raw records, not against
// step overlap or a policy label alone. A retained slice is never hashed as though it were the
// original full log; the policy's full-log digest must match the collector's retained digest.
func (v *validator) validateCancellationEvidence() {
	c := v.cancellation
	attempts := map[string][]object{}
	for _, x := range list(c["attempts"], "cancellation attempts") {
		a := asObject(x, "cancel attempt")
		a.fields("accepted act actor_job_id actor_run_id call decision log_digest outcome refusals repository target_run_id", "")
		repo := a.s("repository")
		job := rawNumber(a["actor_job_id"], "actor_job_id")
		run := rawNumber(a["actor_run_id"], "actor_run_id")
		target := rawNumber(a["target_run_id"], "target_run_id")
		r := v.raw.cancels[rawKey(repo, job)]
		require(r != nil, "cancellation evidence not collected: actor job %s retained cancellation log missing", job)
		r.fields("job_id run_id run_attempt act read_at digest lines", "unavailable")
		require(rawNumber(r["job_id"], "job_id") == job && rawNumber(r["run_id"], "run_id") == run && r["digest"] == a["log_digest"], "cancel attempt actor/full-log digest differs from retained raw evidence")
		require(asObject(r["act"], "raw act")["name"] == a["act"], "cancel attempt names another actor policy")
		for _, field := range []string{"decision", "call", "accepted"} {
			if a[field] == nil {
				continue
			}
			ref := asObject(a[field], "cancel line ref")
			ref.fields("http_status inferred line_number", "")
			found := false
			for _, line := range list(r["lines"], "raw cancel lines") {
				l := asObject(line, "raw cancellation line")
				if integer(l["line_number"], "line_number") == integer(ref["line_number"], "line_number") && l["kind"] == field && rawNumber(l["run_id"], "run_id") == target {
					inferred := false
					if l["inferred"] != nil {
						inferred = boolean(l["inferred"], "inferred")
					}
					require(inferred == boolean(ref["inferred"], "inferred"), "cancel call inference differs from raw line")
					found = true
					break
				}
			}
			require(found, "cancellation %s line reference does not name retained actor/target evidence", field)
		}
		if a["outcome"] == "accepted" {
			require(a["accepted"] != nil && len(list(a["refusals"], "refusals")) == 0, "claimed successful stop supported by refusal/no accepted line")
		}
		attempts[repo+"/"+run+"/"+target] = append(attempts[repo+"/"+run+"/"+target], a)
	}
	for _, x := range list(c["targets"], "cancellation targets") {
		t := asObject(x, "cancel target")
		t.fields("join joins no_observation observations reason repository run_attempt run_id workflow", "")
		repo := t.s("repository")
		target := rawNumber(t["run_id"], "run_id")
		joins := list(t["joins"], "joins")
		if t["join"] == "joined" {
			require(len(joins) == 1, "ambiguous cancellation actors cannot prove one successful stop")
		}
		for _, x := range joins {
			j := asObject(x, "target join")
			j.fields("act actor_job_id actor_run_id evidence request_at", "")
			actor := rawNumber(j["actor_run_id"], "actor_run_id")
			j.s("evidence")
			if j["request_at"] != nil {
				stamp(j["request_at"], "request_at")
			}
			if j["act"] == "github_concurrency" {
				require(v.raw.diagnostics[rawKey(repo, target)] != nil, "concurrency cancellation diagnostic not collected for target %s", target)
				continue
			}
			direct := false
			for _, a := range attempts[repo+"/"+actor+"/"+target] {
				if a["act"] != j["act"] || len(list(a["refusals"], "refusals")) > 0 {
					continue
				}
				direct = direct || a["accepted"] != nil || (in(a.s("act"), "started_act", "dequeued_act") && a["decision"] != nil)
			}
			require(direct, "cancellation target %s claims stop without direct non-refused actor evidence; step overlap is insufficient", target)
		}
	}
	for _, x := range list(c["acts"], "cancellation acts") {
		a := asObject(x, "act policy")
		a.fields("act actor api_calls effective_stop_source observations release request_time_source timing trigger", "")
		require(a.s("release") == "effective_end", "cancellation policy frees runner slot at request rather than effective_end")
		for _, x := range list(a["observations"], "stop observations") {
			o := asObject(x, "stop observation")
			o.fields("actor_job_id actor_run_id delay_seconds repository request_at stopped_at target_job_id target_run_attempt target_run_id", "")
			repo := o.s("repository")
			id := rawNumber(o["target_job_id"], "target_job_id")
			j := v.raw.job(repo, id)
			request, stop := stamp(o["request_at"], "request_at"), stamp(o["stopped_at"], "stopped_at")
			require(j.runner != "" && len(j.steps) > 0 && j.end != nil && *j.end == stop && j.run == rawNumber(o["target_run_id"], "target_run_id") && j.attempt == integer(o["target_run_attempt"], "target_run_attempt"), "cancellation observation target job/start/stop differs from raw job %s", id)
			require(stop >= request && integer(o["delay_seconds"], "delay_seconds") == (stop-request)/int64(time.Second), "cancellation effective-stop delay differs from exact request/stop instants")
			actor := rawNumber(o["actor_run_id"], "actor_run_id")
			target := rawNumber(o["target_run_id"], "target_run_id")
			if a["act"] != "github_concurrency" {
				require(len(attempts[repo+"/"+actor+"/"+target]) > 0, "stop observation lacks direct raw actor/target attempt")
			}
		}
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
