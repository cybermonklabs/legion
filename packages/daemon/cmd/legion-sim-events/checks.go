package main

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

func (v *validator) groupCreate(p object, id string, at int64) {
	key := p.s("group_id")
	require(v.groups[key] == nil, "group_created: duplicate group_id")
	g := &groupState{id: key, head: p.s("group_head"), version: p.s("required_check_manifest_version"), digest: digestText(p["required_check_manifest_digest"], "required_check_manifest_digest"), event: id, members: setOf(p["member_ids"], "member_ids"), checks: map[string]*checkState{}, created: at, deadline: ns(p["check_deadline_ns"], "check_deadline_ns")}
	require(g.digest == v.h.m.s("required_check_manifest_digest"), "group required-check manifest differs from header")
	timeout := integer(p["check_response_timeout_minutes"], "check_response_timeout_minutes")
	require(timeout > 0 && timeout < 1<<32 && g.deadline == add(at, timeout*int64(time.Minute), "deadline"), "group check_deadline_ns differs from frozen creation-time timeout")
	require(len(g.members) > 0, "group_created: empty membership")
	for cp := range g.members {
		c := v.copy(cp)
		require(c.stay != "" && c.outcome == "", "group member is not in queue")
	}
	for _, x := range list(p["required_checks"], "required_checks") {
		c := asObject(x, "required check mapping")
		c.fields("context app_id workflow_attempt_ids job_instance_ids ambiguous", "")
		ctx := c.s("context")
		require(g.checks[ctx] == nil, "required context mapped twice: %s", ctx)
		jobs := setOf(c["job_instance_ids"], "job_instance_ids")
		amb := boolean(c["ambiguous"], "ambiguous")
		require(len(jobs) <= 1 || amb, "required context %s mapped to two instances", ctx)
		state := "missing"
		if len(jobs) > 0 {
			state = "pending"
		}
		g.checks[ctx] = &checkState{context: ctx, app: c["app_id"], jobs: jobs, attempts: setOf(c["workflow_attempt_ids"], "workflow_attempt_ids"), ambiguous: amb, state: state}
		if amb {
			v.missing = append(v.missing, "required context "+ctx+": ambiguous mapping coverage incomplete")
		}
	}
	v.groups[key] = g
	for _, c := range g.checks {
		for a := range c.attempts {
			v.exactMapping(a)
		}
	}
}

// exactMapping refuses a group's required-check mapping onto a run whose revision is a proof:
// v19 says a group's mapping never carries content_proven or selection_determined. A mapping
// that cannot prove one exact revision is ambiguous instead.
func (v *validator) exactMapping(attempt string) {
	a := v.attempts[attempt]
	if a == nil {
		return
	}
	w := v.workflows[a.run]
	for _, g := range v.groups {
		for _, c := range g.checks {
			if c.attempts[attempt] && !c.ambiguous {
				require(w.status == "exact", "group %s required-check mapping %s carries non-exact revision_status %s", g.id, c.context, w.status)
			}
		}
	}
}
func (v *validator) mappingForJob(j *jobState) {
	for _, g := range v.groups {
		for _, c := range g.checks {
			if c.jobs[j.id] && !c.ambiguous {
				require(c.context == j.key || strings.HasPrefix(c.context, j.key+" ("), "required context %s mapped to differently named job %s", c.context, j.key)
			}
		}
	}
}
func (v *validator) checkReport(p object, id string, at int64) {
	require(ns(p["reported_at_ns"], "reported_at_ns") == at, "check_reported: wrong report instant")
	if p["group_id"] == nil {
		return
	}
	g := v.group(p.s("group_id"))
	require(p["group_head"] == g.head, "check_reported: wrong group head")
	c := g.checks[p.s("context")]
	if c == nil {
		return
	}
	require(nullableEqual(c.app, p["app_id"]), "check_reported: required App differs")
	if p["workflow_attempt_id"] != nil {
		require(c.attempts[p.s("workflow_attempt_id")], "check_reported: another attempt")
	}
	if g.resolved {
		require(!(g.timedOut && at == g.deadline && p["conclusion"] != nil), "known conclusion at deadline processed after timeout")
		return
	}
	if p["conclusion"] == nil {
		c.state = "pending"
		return
	}
	require(in(p.s("observed_state"), "completed", "concluded"), "check conclusion before completed state")
	c.state, c.conclusion, c.event, c.at = "concluded", p.s("conclusion"), id, at
}
func failedConclusion(c string) bool {
	return in(c, "failure", "failed", "cancelled", "canceled", "timed_out", "action_required", "startup_failure")
}
func (v *validator) resolve(p object, id string, at int64) {
	g := v.group(p.s("group_id"))
	require(!g.resolved, "group_checks_completed: group resolved twice")
	require(!g.retired, "stale deadline resolved replaced/removed group")
	require(p["required_check_manifest_version"] == g.version && p["required_check_manifest_digest"] == g.digest && ns(p["check_deadline_ns"], "check_deadline_ns") == g.deadline, "group resolution changed manifest or uses stale replaced deadline")
	require(ns(p["resolved_at_ns"], "resolved_at_ns") == at, "resolution time mismatch")
	timed := boolean(p["timed_out"], "timed_out")
	outcome := p.s("group_outcome")
	require(in(outcome, "passed", "failed"), "group_outcome unknown")
	seen := map[string]bool{}
	allPass, failed := true, false
	firstFailure := int64(1<<63 - 1)
	for _, x := range list(p["required_checks"], "required check states") {
		s := asObject(x, "check state")
		s.fields("context app_id workflow_attempt_ids job_instance_ids observed_state conclusion completion_event_id", "")
		ctx := s.s("context")
		c := g.checks[ctx]
		require(c != nil && !seen[ctx], "required context unknown/repeated in resolution")
		seen[ctx] = true
		require(equal(s["app_id"], c.app) && equal(setOf(s["job_instance_ids"], "job_instance_ids"), c.jobs) && equal(setOf(s["workflow_attempt_ids"], "workflow_attempt_ids"), c.attempts), "required-check mapping changed at resolution")
		state := s.s("observed_state")
		require(in(state, "concluded", "pending", "missing"), "required check observed_state unknown")
		if state != "concluded" {
			require(s["conclusion"] == nil && s["completion_event_id"] == nil, "pending check given future conclusion/completion at early resolution")
			allPass = false
			require(c.state != "concluded", "known required-check conclusion omitted at resolution")
			if state == "missing" {
				require(len(c.jobs) == 0, "mapped attempted check called missing")
			}
			continue
		}
		conc := s.s("conclusion")
		event := s.s("completion_event_id")
		n := v.prior(event, v.seq)
		require(v.kindAt[n-1] == "check_reported" && c.event == event && c.conclusion == conc && c.at <= at, "check completion is future, missing, or not its own report")
		require(len(c.jobs) > 0 || c.ambiguous, "selected dependency/context with no attempt counted as concluded/skipped")
		if failedConclusion(conc) {
			failed = true
			firstFailure = min(firstFailure, c.at)
			allPass = false
		} else {
			require(in(conc, "success", "skipped", "neutral"), "unknown required-check conclusion")
		}
	}
	require(len(seen) == len(g.checks), "resolution omits required context")
	if timed {
		require(at == g.deadline && outcome == "failed" && !allPass && !failed, "timeout must resolve missing/pending checks exactly at own deadline")
		e := asObject(p["timeout_evidence"], "timeout_evidence")
		e.fields("check_deadline_ns unconcluded_contexts", "")
		require(ns(e["check_deadline_ns"], "check_deadline_ns") == g.deadline, "timeout evidence wrong deadline")
	} else {
		require(p["timeout_evidence"] == nil, "non-timeout carries timeout evidence")
		if failed {
			require(outcome == "failed" && at == firstFailure, "group resolved later than first failed/cancelled required check")
		} else {
			require(allPass && outcome == "passed", "group failed early without failing report, or passed pending checks")
		}
	}
	v.prior(p.s("resolving_event_id"), v.seq)
	g.resolved, g.resolvedAt, g.timedOut, g.outcome = true, at, timed, outcome
	_ = id
}

func revision(value any, status, event, workflow string, recorded bool, at string) {
	if status == "exact" {
		s, ok := value.(string)
		require(ok && commit.MatchString(s), "%s: exact revision must be one commit string, never a proof", at)
		return
	}
	require(in(status, "content_proven", "selection_determined"), "%s: unknown revision_status %s", at, status)
	require(recorded && in(event, "pull_request", "pull_request_review", "pull_request_target"), "%s: non-exact status forbidden on generated/non-PR event", at)
	p := asObject(value, at+" proof")
	require(p["commit"] == nil, "%s: non-exact proof asserts an invented commit for the run", at)
	require(p["bound"] != nil, "%s: revision proof has no bound evidence", at)
	p.fields("status bound candidates input_sets same_selection", "reason detail controlled")
	require(p.s("status") == status && boolean(p["same_selection"], "same_selection"), "%s: nested proof status differs or different selections", at)
	b := asObject(p["bound"], "revision bound")
	b.fields("kind branch head opens opens_by opened_by closes tips", "")
	lo, hi := stamp(b["opens"], "bound.opens"), stamp(b["closes"], "bound.closes")
	require(lo <= hi, "revision bound closes before opening")
	require(commit.MatchString(b.s("head")), "bound head missing")
	b.s("branch")
	require(in(b.s("opens_by"), "head_push", "event", "fork_point"), "bound opening source missing")
	if event == "pull_request_target" {
		require(b.s("kind") == "default_branch", "pull_request_target bound is not default branch")
	} else {
		require(b.s("kind") == "merge_ref", "PR bound is not head merged with base")
	}
	tips := map[string]bool{}
	previous := int64(-1 << 63)
	for _, x := range list(b["tips"], "bound tips") {
		t := asObject(x, "tip")
		t.fields("commit at activity activity_type", "")
		sha := str(t["commit"], "tip commit")
		require(sha == "" || commit.MatchString(sha), "bound tip is not commit")
		tm := stamp(t["at"], "tip.at")
		require(tm >= previous && tm <= hi, "bound tips out of time order or past bound")
		previous = tm
		if sha != "" {
			tips[sha] = true
		}
		natural(t["activity"], "activity")
		str(t["activity_type"], "activity_type")
	}
	require(len(tips) > 0, "revision proof has no base tips/bound evidence")
	sets := list(p["input_sets"], "input_sets")
	require(status == "content_proven" && len(sets) == 1 || status == "selection_determined" && len(sets) >= 2, "%s: wrong number of distinct input sets", at)
	digests, inputs, holders := map[string]bool{}, map[string]bool{}, map[string]string{}
	selection := ""
	jobs := ""
	starts := false
	for i, x := range sets {
		s := asObject(x, "input_set")
		s.fields("digest inputs tips selection starts jobs", "tree generator")
		d := s.s("digest")
		require(!digests[d], "revision proof repeats input-set digest")
		digests[d] = true
		blobs := list(s["inputs"], "input blobs")
		require(len(blobs) > 0, "content_proven input blobs missing")
		paths := []string{}
		// The set's digest covers the workflow file first, then each local reusable workflow it
		// calls in path order, then the merged tree where a filter reads the generator. An input
		// left out of the declared set no longer gives the digest its candidates name.
		var covered strings.Builder
		previous := ""
		for n, raw := range blobs {
			f := asObject(raw, "input blob")
			f.fields("path blob", "")
			path := f.s("path")
			require(commit.MatchString(f.s("blob")), "input blob identity missing")
			if n == 0 {
				require(path == workflow, "input set %s does not begin with its workflow file %s", d, workflow)
			} else {
				require(path != workflow && path > previous, "input set %s reusable-workflow inputs are repeated or out of path order", d)
				previous = path
			}
			fmt.Fprintf(&covered, "%s %s\n", path, f.s("blob"))
			paths = append(paths, path+"="+f.s("blob"))
		}
		if tree := nullableText(s["tree"], "tree"); tree != "" {
			require(commit.MatchString(tree), "input set tree is not a tree identity")
			fmt.Fprintf(&covered, "tree %s\n", tree)
		}
		sort.Strings(paths)
		fingerprint := strings.Join(paths, "\n") + nullableText(s["tree"], "tree") + nullableText(s["generator"], "generator")
		require(!inputs[fingerprint], "identical input sets disguised as distinct by base tips")
		inputs[fingerprint] = true
		require(digest([]byte(covered.String())) == d, "input set %s digest does not cover its declared inputs: a reusable-workflow or other input is missing or changed", d)
		held := setOf(s["tips"], "input-set tips")
		require(len(held) > 0, "input set %s has no bound evidence: no base tip holds it", d)
		for tip := range held {
			require(tips[tip] && holders[tip] == "", "input-set tip unknown or held twice")
			holders[tip] = d
		}
		sel := s.s("selection")
		jn := strings.Join(stringsOf(s["jobs"], "selection jobs"), "\n")
		st := boolean(s["starts"], "starts")
		if i == 0 {
			selection, jobs, starts = sel, jn, st
		} else {
			require(selection == sel && jobs == jn && starts == st, "candidate input sets give different evaluated selections")
		}
	}
	candidates := list(p["candidates"], "candidates")
	require(len(candidates) > 0, "proof candidates missing")
	seen := map[string]bool{}
	for _, x := range candidates {
		c := asObject(x, "candidate")
		c.fields("tip tree input_set", "unreadable")
		tip := c.s("tip")
		require(!seen[tip] && tips[tip] && holders[tip] == c.s("input_set") && commit.MatchString(c.s("tree")), "candidate has missing/different input-set or base tip")
		require(c["unreadable"] == nil || c["unreadable"] == "", "candidate cannot be evaluated")
		seen[tip] = true
	}
	require(len(seen) == len(tips), "revision bound candidate omitted")
}
