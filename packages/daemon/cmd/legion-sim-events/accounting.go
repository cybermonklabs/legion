package main

import (
	"bytes"
	"encoding/json"
	"math/big"
	"sort"
	"strings"
	"time"
)

const modelEnvelope = "each open copy makes calls at no more than per_unit per hour of its open time at every moment it is open, whatever its age, identity or lifetime"

type budgetKey struct {
	Kind     string `json:"budget_owner_kind"`
	ID       string `json:"budget_owner_id"`
	Resource string `json:"rate_resource"`
}

func (k budgetKey) String() string { return k.Kind + "/" + k.ID + "/" + k.Resource }
func budgetOf(m object) budgetKey {
	k := budgetKey{m.s("budget_owner_kind"), m.s("budget_owner_id"), nullableText(m["rate_resource"], "rate_resource")}
	require(in(k.Kind, "actions_repository", "app_installation", "anonymous_egress", "unknown"), "budget_owner_kind unknown")
	return k
}

type traffic struct {
	lo, hi, units, content int64
	source                 string
}
type openModel struct {
	caller        string
	w             int64
	rate, content *big.Rat
}
type ledger struct {
	k                                      budgetKey
	raw, free, rest, gql, unknown, bounded int64
	traffic                                []traffic
	models                                 []openModel
	callers                                []object
	limit                                  object
	missing, contentMissing                []string
	modeled                                []string
}
type metric struct {
	IntervalStart *string `json:"interval_start"`
	IntervalEnd   *string `json:"interval_end"`
	Units         string  `json:"units_or_bound"`
}
type budgetResult struct {
	Budget         budgetKey `json:"budget"`
	Raw            int64     `json:"raw_requests"`
	Free           int64     `json:"free_requests"`
	REST           int64     `json:"charged_rest_units"`
	GraphQL        int64     `json:"graphql_points"`
	Unknown        int64     `json:"unknown_requests"`
	Bounded        int64     `json:"bounded_units"`
	Rolling        metric    `json:"rolling_peak"`
	Resets         []metric  `json:"reset_window_peaks"`
	Minute         metric    `json:"content_minute_peak"`
	Hour           metric    `json:"content_hour_peak"`
	Modeled        []string  `json:"modeled_callers"`
	Without        *metric   `json:"rolling_peak_without_modeled"`
	ResetWithout   []metric  `json:"reset_window_peaks_without_modeled"`
	Missing        []string  `json:"missing_contributions"`
	PrimaryVerdict string    `json:"primary_verdict"`
	ContentVerdict string    `json:"content_verdict"`
	Verdict        string    `json:"verdict"`
}

func (v *validator) ledger(k budgetKey) *ledger {
	if v.ledgers[k] == nil {
		v.ledgers[k] = &ledger{k: k, modeled: []string{}}
	}
	return v.ledgers[k]
}
func readAccountingInputs(o options, h header, v *validator) map[budgetKey]*ledger {
	b := fileMatches(o.background, h.m.s("background_manifest_digest"), "--background")
	m := asObject(parseJSON(b, "background manifest"), "background manifest")
	m.fields("callers producer_revision schema_version source_digest", "")
	require(integer(m["schema_version"], "schema_version") == 1, "background schema_version stale")
	m.s("producer_revision")
	m.s("source_digest")
	ledgers := map[budgetKey]*ledger{}
	v.ledgers = ledgers
	seen := map[string]bool{}
	for _, x := range list(m["callers"], "callers") {
		c := asObject(x, "background caller")
		c.fields("caller_id budget_owner_kind budget_owner_id rate_resource load_relation evidence_ref observed_events bound arrival_mapping", "observation_coverage content_creating_units")
		id := c.s("caller_id")
		require(!seen[id], "background caller_id repeated")
		seen[id] = true
		k := budgetOf(c)
		l := v.ledger(k)
		l.callers = append(l.callers, c)
		relation := c.s("load_relation")
		require(in(relation, "fixed", "arrival_driven", "bounded", "unknown"), "background load_relation unknown")
		evidence(c["evidence_ref"])
		if relation == "bounded" {
			b := asObject(c["bound"], "bound")
			b.fields("value interval justification", "")
			n := natural(b["value"], "bound.value")
			b.s("justification")
			iv := asObject(b["interval"], "bound interval")
			iv.fields("start end", "")
			require(stamp(iv["start"], "start") <= stamp(iv["end"], "end"), "bound interval reversed")
			if c["content_creating_units"] != nil {
				require(natural(c["content_creating_units"], "content_creating_units") <= n, "content subset exceeds primary bound")
			}
		} else {
			require(c["bound"] == nil && c["content_creating_units"] == nil, "non-bounded caller carries bound/content_creating_units")
		}
		if relation != "arrival_driven" {
			require(c["arrival_mapping"] == nil, "non-arrival caller has arrival_mapping")
		}
		for _, x := range list(c["observed_events"], "observed_events") {
			e := asObject(x, "observed event")
			e.fields("at request_count charge_class charged_units charge_upper_bound content_creation", "")
			stamp(e["at"], "at")
			natural(e["request_count"], "request_count")
			require(in(e.s("charge_class"), "free", "charged_rest", "charged_graphql", "unknown"), "observed charge_class unknown")
			for _, k := range []string{"charged_units", "charge_upper_bound"} {
				if e[k] != nil {
					natural(e[k], k)
				}
			}
			if e["content_creation"] != nil {
				boolean(e["content_creation"], "content_creation")
			}
		}
	}
	lb := fileMatches(o.limits, h.m.s("resource_limit_manifest_digest"), "--limits")
	limits := asObject(parseJSON(lb, "limit manifest"), "limit manifest")
	limits.fields("budgets producer_revision schema_version source_digest", "")
	require(integer(limits["schema_version"], "schema_version") == 1, "limit schema_version stale")
	limits.s("producer_revision")
	limits.s("source_digest")
	for _, x := range list(limits["budgets"], "limit budgets") {
		b := asObject(x, "limit budget")
		b.fields("budget_owner_kind budget_owner_id rate_resource primary_hourly_limit reset_observations content_minute_limit content_hour_limit evidence_ref", "")
		k := budgetOf(b)
		l := v.ledger(k)
		require(l.limit == nil, "limit budget repeated")
		l.limit = b
		evidence(b["evidence_ref"])
		for _, k := range []string{"primary_hourly_limit", "content_minute_limit", "content_hour_limit"} {
			if b[k] != nil {
				natural(b[k], k)
			}
		}
		for _, x := range list(b["reset_observations"], "reset observations") {
			r := asObject(x, "reset")
			r.fields("observed_at reset_at limit", "")
			stamp(r["observed_at"], "observed_at")
			stamp(r["reset_at"], "reset_at")
			natural(r["limit"], "reset limit")
		}
	}
	return ledgers
}
func evidence(v any) {
	e := asObject(v, "evidence_ref")
	e.fields("digest files", "")
	a := list(e["files"], "evidence files")
	require(len(a) > 0, "evidence_ref files empty")
	for _, x := range a {
		f := asObject(x, "evidence file")
		f.fields("artifact version digest", "")
		f.s("artifact")
		f.s("version")
		require(strings.HasPrefix(f.s("digest"), "sha256:") && hex256.MatchString(strings.TrimPrefix(f.s("digest"), "sha256:")), "evidence file digest malformed")
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	require(enc.Encode(a) == nil, "evidence encoding error")
	require(e.s("digest") == "sha256:"+digest(bytes.TrimSuffix(b.Bytes(), []byte{'\n'})), "evidence_ref digest differs from canonical files")
}
func (l *ledger) observe(source string, at int64, count int64, class string, units, bound any, content any) {
	l.raw = add(l.raw, count, "raw requests")
	p := traffic{lo: at, hi: at, source: source}
	switch {
	case class == "free":
		l.free = add(l.free, count, "free requests")
	case class == "unknown":
		l.unknown = add(l.unknown, count, "unknown requests")
		l.missing = append(l.missing, source+": unknown charge")
		if bound != nil {
			n := natural(bound, "bound")
			l.bounded = add(l.bounded, n, "bounded units")
			p.units = n
		}
	case units != nil:
		n := natural(units, "charged units")
		p.units = n
		if class == "charged_graphql" {
			l.gql = add(l.gql, n, "graphql points")
		} else {
			l.rest = add(l.rest, n, "REST units")
		}
	case bound != nil:
		n := natural(bound, "bound")
		l.bounded = add(l.bounded, n, "bounded units")
		p.units = n
	default:
		l.unknown = add(l.unknown, count, "unknown requests")
		l.missing = append(l.missing, source+": charge neither proven nor bounded")
	}
	if content == nil {
		l.contentMissing = append(l.contentMissing, source+": content classification unknown")
	} else if boolean(content, "content_creation") {
		p.content = count
	}
	l.traffic = append(l.traffic, p)
}
func (v *validator) account(o options) []budgetResult {
	for _, q := range v.requests {
		r := v.api.templates[q.trace].requests[q.seq]
		units := r["charged_units"]
		if r["charge_class"] == "charged_graphql" {
			units = r["graphql_cost"]
		}
		l := v.ledger(budgetOf(r))
		l.observe("trace "+q.trace, v.h.from+q.at, 1, r.s("charge_class"), units, r["charge_upper_bound"], r["content_creation"])
		if q.response == nil {
			l.missing = append(l.missing, "trace "+q.trace+": response not emitted/complete")
		}
	}
	target := v.h.mode == "candidate" && v.h.m.s("arrival_multiplicity") == "manifest"
	if target {
		v.checkReaderWindows()
	}
	for _, l := range v.ledgers {
		for _, c := range l.callers {
			v.placeCaller(l, c, target)
		}
	}
	v.checkBackgroundStream(target)
	keys := make([]budgetKey, 0, len(v.ledgers))
	for k := range v.ledgers {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() })
	out := []budgetResult{}
	for _, k := range keys {
		l := v.ledgers[k]
		if len(l.traffic) == 0 && len(l.callers) == 0 && len(l.models) == 0 {
			continue
		}
		out = append(out, v.settle(l))
	}
	if o.report != "" {
		v.compareStreamReport(o.report, out)
	} else {
		v.missing = append(v.missing, "stream_report: --report not supplied; product peaks and modeled envelope not compared")
	}
	if o.accounting != "" {
		reject("--accounting: producer capacity run has no agreed per-stream accounting file interface; cannot decode or claim integration with an invented wrapper")
	}
	return out
}
func (v *validator) placeCaller(l *ledger, c object, target bool) {
	id := c.s("caller_id")
	reader := strings.HasPrefix(id, "reader-app/reading/") || strings.HasPrefix(id, "reader-app/results/")
	if reader && !target {
		return
	}
	if id == v.cancellation["canceller_caller"] && v.h.mode != "recorded_schedule" {
		l.missing = append(l.missing, id+": cancellation policy call intervals require serialized per-cancel accounting evidence")
		return
	}
	relation := c.s("load_relation")
	if relation == "unknown" {
		l.missing = append(l.missing, id+": unknown load_relation")
	}
	if !target || relation == "fixed" {
		for _, x := range list(c["observed_events"], "observed_events") {
			e := asObject(x, "observed event")
			l.observe(id, stamp(e["at"], "at"), natural(e["request_count"], "request_count"), e.s("charge_class"), e["charged_units"], e["charge_upper_bound"], e["content_creation"])
		}
		if !target && !coverageComplete(c, v.h.from, v.h.end) {
			l.missing = append(l.missing, id+": observation_coverage incomplete over simulation span")
		}
		return
	}
	if relation == "bounded" {
		b := asObject(c["bound"], "bound")
		iv := asObject(b["interval"], "interval")
		p := traffic{lo: stamp(iv["start"], "start"), hi: stamp(iv["end"], "end"), units: natural(b["value"], "bound.value"), source: id}
		if c["content_creating_units"] == nil {
			l.contentMissing = append(l.contentMissing, id+": content_creating_units unknown (null is not zero)")
		} else {
			p.content = natural(c["content_creating_units"], "content_creating_units")
		}
		l.bounded = add(l.bounded, p.units, "bounded units")
		l.traffic = append(l.traffic, p)
		if reader {
			require(l.k.Kind == "app_installation" && p.lo >= v.h.cohortFrom && p.hi <= v.h.cohortEnd, "reader window outside cohort or wrong budget")
			suffix := id[strings.LastIndex(id, "/")+1:]
			require(stamp(suffix, "reader caller suffix") == p.lo, "reader window id suffix differs from interval start")
		}
		return
	}
	if relation == "arrival_driven" {
		m, ok := c["arrival_mapping"].(object)
		if !ok {
			l.missing = append(l.missing, id+": arrival_mapping missing")
			return
		}
		m.fields("unit window_seconds per_unit content_creating_per_unit observed_units observed_resource_units basis evidence_ref", "")
		unit := nullableText(m["unit"], "unit")
		if unit == "cancellation_policy" {
			for _, k := range []string{"window_seconds", "per_unit", "content_creating_per_unit", "observed_units", "observed_resource_units"} {
				if m[k] != nil {
					l.missing = append(l.missing, id+": malformed cancellation_policy mapping")
					return
				}
			}
			l.missing = append(l.missing, id+": cancellation_policy caller not named by supplied policy")
			return
		}
		if unit != "open_copy_per_hour" {
			l.missing = append(l.missing, id+": unknown arrival_mapping unit")
			return
		}
		w, ok := m["window_seconds"].(json.Number)
		if !ok {
			l.missing = append(l.missing, id+": malformed window_seconds")
			return
		}
		seconds, err := w.Int64()
		if err != nil || seconds <= 0 || seconds > 1<<30 {
			l.missing = append(l.missing, id+": invalid window_seconds")
			return
		}
		rate, ok := sixPlaces(m["per_unit"])
		if !ok {
			l.missing = append(l.missing, id+": malformed per_unit")
			return
		}
		var content *big.Rat
		if m["content_creating_per_unit"] == nil {
			l.contentMissing = append(l.contentMissing, id+": content_creating_per_unit unknown")
		} else {
			content, ok = sixPlaces(m["content_creating_per_unit"])
			if !ok || content.Cmp(rate) > 0 {
				l.missing = append(l.missing, id+": malformed content rate")
				return
			}
			if content.Sign() > 0 {
				l.contentMissing = append(l.contentMissing, id+": nonzero content rate gives no content-minute bound")
			}
		}
		m.s("basis")
		evidence(m["evidence_ref"])
		natural(m["observed_units"], "observed_units")
		natural(m["observed_resource_units"], "observed_resource_units")
		scale := new(big.Rat).SetInt64(v.manifest.maxCopies)
		rate.Mul(rate, scale)
		if content != nil {
			content.Mul(content, scale)
		}
		l.models = append(l.models, openModel{id, seconds * int64(time.Second), rate, content})
		l.modeled = append(l.modeled, id)
	}
}
func sixPlaces(v any) (*big.Rat, bool) {
	s, ok := v.(string)
	if !ok {
		return nil, false
	}
	whole, frac, has := strings.Cut(s, ".")
	if !has || len(frac) != 6 || whole == "" || len(whole) > 1 && whole[0] == '0' {
		return nil, false
	}
	for _, c := range whole + frac {
		if c < '0' || c > '9' {
			return nil, false
		}
	}
	r, ok := new(big.Rat).SetString(s)
	return r, ok
}
func coverageComplete(c object, from, end int64) (complete bool) {
	// Invalid coverage is unknown, not a refusal of the background manifest.
	defer func() {
		if p := recover(); p != nil {
			if _, ok := p.(refusal); ok {
				complete = false
			} else {
				panic(p)
			}
		}
	}()
	a, ok := c["observation_coverage"].([]any)
	if !ok {
		return false
	}
	cursor := from
	last := int64(-1 << 63)
	for _, x := range a {
		p := asObject(x, "coverage")
		p.fields("start end status basis evidence_ref gaps", "")
		lo, hi := stamp(p["start"], "start"), stamp(p["end"], "end")
		if lo >= hi || lo < last {
			return false
		}
		last = hi
		status := p.s("status")
		if !in(status, "complete", "partial", "unknown") {
			return false
		}
		gaps := list(p["gaps"], "gaps")
		if status != "partial" && len(gaps) > 0 {
			return false
		}
		if status == "complete" {
			if p["evidence_ref"] == nil || p["basis"] == "observed_events" {
				return false
			}
			evidence(p["evidence_ref"])
		}
		if hi <= from || lo >= end {
			continue
		}
		if lo > cursor || status != "complete" {
			return false
		}
		cursor = max(cursor, hi)
	}
	return cursor >= end
}
func (v *validator) checkBackgroundStream(target bool) {
	expected := map[string][]object{}
	for _, l := range v.ledgers {
		for _, c := range l.callers {
			id := c.s("caller_id")
			if strings.HasPrefix(id, "reader-app/") && !target {
				continue
			}
			if id == v.cancellation["canceller_caller"] && v.h.mode != "recorded_schedule" {
				continue
			}
			if !target || c["load_relation"] == "fixed" {
				for _, x := range list(c["observed_events"], "observed_events") {
					e := asObject(x, "observed event")
					at := stamp(e["at"], "at")
					if at >= v.h.from && at < v.h.end {
						expected[id] = append(expected[id], e)
					}
				}
			} else if c["load_relation"] == "bounded" {
				expected[id] = append(expected[id], c)
			}
		}
	}
	for _, p := range v.backgroundEvents {
		id := p.s("caller_id")
		rows := expected[id]
		require(len(rows) > 0, "background stream invents or duplicates caller activity %s", id)
		e := rows[0]
		expected[id] = rows[1:]
		require(p["source_manifest_digest"] == v.h.m["background_manifest_digest"], "background source_manifest_digest mismatch")
		if target && e["load_relation"] == "bounded" {
			b := asObject(e["bound"], "bound")
			iv := asObject(b["interval"], "interval")
			require(p["point_at_ns"] == nil && ns(p["interval_start_ns"], "interval_start_ns") == stamp(iv["start"], "start")-v.h.from && ns(p["interval_end_ns"], "interval_end_ns") == stamp(iv["end"], "end")-v.h.from, "bounded background interval mismatch")
			require(equal(p["charge_bound"], b["value"]) && equal(p["content_creating_units"], e["content_creating_units"]), "bounded content/primary N,M differ from original background manifest")
		} else {
			require(ns(p["point_at_ns"], "point_at_ns") == stamp(e["at"], "at")-v.h.from && integer(p["raw_count"], "raw_count") == integer(e["request_count"], "request_count") && equal(p["content_creation"], e["content_creation"]), "background observed point/count/content mismatch")
			if e["charge_class"] == "charged_rest" && e["charged_units"] != nil {
				require(integer(p["charged_count"], "charged_count") == integer(e["request_count"], "request_count"), "background charged request count mismatch")
				require(integer(e["charged_units"], "charged_units") == integer(e["request_count"], "request_count"), "v19 background known unequal REST units cannot be represented; incomplete producer interface")
			}
		}
	}
	for id, rows := range expected {
		require(len(rows) == 0, "background stream omits source activity %s", id)
	}
}
func (v *validator) settle(l *ledger) budgetResult {
	r := budgetResult{Budget: l.k, Raw: l.raw, Free: l.free, REST: l.rest, GraphQL: l.gql, Unknown: l.unknown, Bounded: l.bounded, Modeled: l.modeled, Missing: []string{}, Resets: []metric{}}
	rolling := v.peakMetric(l, int64(time.Hour), false, true)
	r.Rolling = rolling.document(v.h.from)
	minute := v.peakMetric(l, int64(time.Minute), true, false)
	r.Minute = minute.document(v.h.from)
	hour := v.peakMetric(l, int64(time.Hour), true, true)
	r.Hour = hour.document(v.h.from)
	if len(l.models) > 0 {
		p := v.peakMetric(l, int64(time.Hour), false, false)
		d := p.document(v.h.from)
		r.Without = &d
		r.ResetWithout = []metric{}
	}
	primary, cm, ch := int64(-1), int64(-1), int64(-1)
	if l.limit != nil {
		if l.limit["primary_hourly_limit"] != nil {
			primary = integer(l.limit["primary_hourly_limit"], "primary limit")
		}
		if l.limit["content_minute_limit"] != nil {
			cm = integer(l.limit["content_minute_limit"], "content minute limit")
		}
		if l.limit["content_hour_limit"] != nil {
			ch = integer(l.limit["content_hour_limit"], "content hour limit")
		}
		seen := map[int64]bool{}
		for _, x := range list(l.limit["reset_observations"], "resets") {
			p := asObject(x, "reset")
			end := stamp(p["reset_at"], "reset_at")
			n := integer(p["limit"], "limit")
			if primary < 0 || n < primary {
				primary = n
			}
			if seen[end] {
				continue
			}
			seen[end] = true
			full := v.windowMetric(l, end-int64(time.Hour), end, false, true)
			r.Resets = append(r.Resets, full.document(v.h.from))
			if r.Without != nil {
				r.ResetWithout = append(r.ResetWithout, v.windowMetric(l, end-int64(time.Hour), end, false, false).document(v.h.from))
			}
		}
	}
	if len(r.Resets) == 0 {
		r.Resets = append(r.Resets, r.Rolling)
		if r.Without != nil {
			r.ResetWithout = append(r.ResetWithout, *r.Without)
		}
	}
	if primary < 0 {
		l.missing = append(l.missing, "authoritative primary hourly limit unknown")
	}
	if cm < 0 && (minute.units.Sign() > 0 || len(l.contentMissing) > 0) {
		l.contentMissing = append(l.contentMissing, "content-minute limit unknown")
	}
	if ch < 0 && (hour.units.Sign() > 0 || len(l.contentMissing) > 0) {
		l.contentMissing = append(l.contentMissing, "content-hour limit unknown")
	}
	pf := primary >= 0 && rolling.units.Cmp(big.NewRat(primary*4, 5)) > 0
	for _, p := range r.Resets {
		pf = pf || primary >= 0 && rational(p.Units, "reset units").Cmp(big.NewRat(primary*4, 5)) > 0
	}
	cf := cm >= 0 && minute.units.Cmp(big.NewRat(cm, 1)) > 0 || ch >= 0 && hour.units.Cmp(big.NewRat(ch, 1)) > 0
	r.PrimaryVerdict = verdict(len(l.missing) > 0, pf)
	r.ContentVerdict = verdict(len(l.missing)+len(l.contentMissing) > 0, cf)
	r.Verdict = verdict(len(l.missing)+len(l.contentMissing) > 0, pf || cf)
	r.Missing = append(r.Missing, l.missing...)
	r.Missing = append(r.Missing, l.contentMissing...)
	sort.Strings(r.Modeled)
	return r
}
func verdict(missing, fail bool) string {
	if fail {
		return "fail"
	}
	if missing {
		return "incomplete"
	}
	return "pass"
}
func (v *validator) compareStreamReport(path string, results []budgetResult) {
	r, _ := readObject(path, "stream report")
	r.fields("api_projection baseline budgets groups job_report mode modeled_callers revisions run_identity scenario schema_version seed verdict", "")
	require(integer(r["schema_version"], "report.schema_version") == 1 && r["run_identity"] == v.h.id && r["mode"] == v.h.mode && r["api_projection"] == v.h.m["api_projection"], "stream report identity/mode/api_projection mismatch")
	if !v.h.full {
		require(len(list(r["budgets"], "budgets")) == 0 && len(list(r["modeled_callers"], "modeled_callers")) == 0, "not_requested report makes API budget/count/zero claim")
		for _, x := range list(r["groups"], "groups") {
			g := asObject(x, "report group")
			require(g["name"] != "api" && g["group"] != "api", "not_requested report asserts API-budget pass")
		}
		return
	}
	by := map[budgetKey]budgetResult{}
	for _, b := range results {
		by[b.Budget] = b
	}
	seen := map[budgetKey]bool{}
	for _, x := range list(r["budgets"], "report budgets") {
		b := asObject(x, "budget peaks")
		b.fields("budget modeled_callers reset_window_peaks reset_window_peaks_without_modeled rolling_peak rolling_peak_without_modeled", "")
		k := budgetOf(asObject(b["budget"], "budget"))
		actual, ok := by[k]
		require(ok && !seen[k], "report budget missing from independent accounting or repeated")
		seen[k] = true
		l := v.ledgers[k]
		require(equal(setOf(b["modeled_callers"], "modeled_callers"), stringSet(actual.Modeled)), "modeled_callers differs from original background model callers")
		v.checkPeak(b["rolling_peak"], actual.Rolling, l, true, "rolling_peak")
		if len(actual.Modeled) > 0 {
			require(b["rolling_peak_without_modeled"] != nil && b["reset_window_peaks_without_modeled"] != nil, "modeled budget lacks non-null without-modeled peaks")
			v.checkPeak(b["rolling_peak_without_modeled"], *actual.Without, l, false, "rolling_peak_without_modeled")
			v.checkPeaks(b["reset_window_peaks_without_modeled"], actual.ResetWithout, l, false, "reset_window_peaks_without_modeled")
		} else {
			require(b["rolling_peak_without_modeled"] == nil && b["reset_window_peaks_without_modeled"] == nil, "empty modeled_callers requires null without-modeled members")
		}
		v.checkPeaks(b["reset_window_peaks"], actual.Resets, l, true, "reset_window_peaks")
	}
	require(len(seen) == len(by), "stream report omits an independently reconstructed API budget")
	modeled := map[string]bool{}
	for _, x := range list(r["modeled_callers"], "mode report modeled callers") {
		m := asObject(x, "modeled caller report")
		m.fields("budget caller_id measured statement unit", "")
		id := m.s("caller_id")
		k := budgetOf(asObject(m["budget"], "budget"))
		b, ok := by[k]
		require(ok && stringSet(b.Modeled)[id] && !modeled[id], "mode-report caller not in independent modeled_callers")
		require(m.s("statement") == modelEnvelope && !boolean(m["measured"], "measured") && m["unit"] == "open_copy_per_hour", "modeled caller envelope statement/measured=false required")
		modeled[id] = true
	}
	for _, b := range results {
		for _, id := range b.Modeled {
			require(modeled[id], "modeled caller %s lacks stream-report envelope statement", id)
		}
	}
}
func stringSet(a []string) map[string]bool {
	m := map[string]bool{}
	for _, s := range a {
		m[s] = true
	}
	return m
}

// checkPeak holds a report's peak to the independent exact peak: its units round that peak
// upward, and its claimed interval is a 60-minute window that itself holds the exact peak, so a
// report that moves its interval cannot keep the right number.
func (v *validator) checkPeak(value any, want metric, l *ledger, models bool, name string) {
	p := asObject(value, name)
	p.fields("interval_start interval_end units_or_bound", "")
	exact := rational(want.Units, name)
	require(rational(p["units_or_bound"], name).Cmp(new(big.Rat).SetInt(ceilRat(exact))) == 0, "%s differs from independent exact peak %s (report rounds upward)", name, want.Units)
	if p["interval_start"] == nil || p["interval_end"] == nil {
		require(exact.Sign() == 0 && p["interval_start"] == nil && p["interval_end"] == nil, "%s positive peak lacks interval", name)
		return
	}
	lo, hi := stamp(p["interval_start"], "interval_start"), stamp(p["interval_end"], "interval_end")
	require(hi-lo == int64(time.Hour), "%s interval [%s, %s) is not a 60-minute window", name, iso(lo), iso(hi))
	held := v.windowMetric(l, lo, hi, false, models).units
	require(held.Cmp(exact) == 0, "%s interval [%s, %s) holds %s, not the independent peak %s", name, iso(lo), iso(hi), held.RatString(), want.Units)
}
func (v *validator) checkPeaks(value any, want []metric, l *ledger, models bool, name string) {
	a := list(value, name)
	require(len(a) == len(want), "%s count differs", name)
	for i, x := range a {
		v.checkPeak(x, want[i], l, models, name)
	}
}
