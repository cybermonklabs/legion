package activityexperiment

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

const (
	formTwoSelections    = "two_selections"
	formBeforeAfter      = "before_after"
	verdictNotVerifiable = "not_verifiable"
	comparisonPeriods    = 4
	waitingShare         = "part_share:waiting"
	waitingOpenHours     = 4096
)

const rule = "A difference is real only when its size is above the threshold of a calibration record that holds at " +
	"most 5% false alarms in every held-out experiment and detects at least half of the doubled values; no record " +
	"meets both today, so every measure is not verifiable."

const (
	noMinimum     = "There is no measured minimum for grader counts."
	noRecord      = "False alarms and detection have not been measured for this measure, form and period length."
	spreadIsZero  = "The spread is 0: the measure has the same value in every period, so it gives no size for chance."
	rateOfNoWork  = "The hours of agent work are 0, so the rate has no value."
	shareOfNoTime = "The agent time open is 0, so the share has no value."
	shareOfNoWork = "The agent work is 0, so the share has no value."
)

func smallestOpenHours(form string) map[string]int {
	if form == formTwoSelections {
		return map[string]int{waitingShare: waitingOpenHours}
	}
	return map[string]int{}
}

func (s source) figures(w activity.Window) activity.SelectionFigures {
	n := s.numbers(w)
	var sessionsShort, callsShort *string
	if u := s.unknownFor(w); u != nil {
		sessionsShort, callsShort = new(u.Detail), new(u.Detail)
	} else if at := s.dataTo(); at == nil {
		sessionsShort = new("The time the session records are read through is unknown.")
		callsShort = new("The time the model calls are read through is unknown.")
	} else if at.Before(w.To) {
		sessionsShort = new("The session records are read only through " + stamp(*at) + ".")
		callsShort = new("The model calls are read only through " + stamp(*at) + ".")
	}
	usdReason := callsShort
	if usdReason == nil && n.Cost.USD == nil && n.Cost.USDUnknown != nil {
		usdReason = new(n.Cost.USDUnknown.Detail)
	}
	roles := make([]activity.RoleWork, len(n.Roles))
	for i, role := range n.Roles {
		roles[i] = activity.RoleWork{Role: role.Role, WorkMs: *role.Parts.Work}
	}
	return activity.SelectionFigures{
		From: w.From, To: w.To,
		PointsReason: new(comparedWithoutGrades), FunctionsReason: new(comparedWithoutGrades),
		Merges: n.Delivered.MergedPulls, MergesReason: new(mergesNotRead.Detail),
		WorkMs: n.Parts.Work, WorkMsReason: sessionsShort,
		USD: n.Cost.USD, USDReason: usdReason,
		OpenMs: n.OpenMs, OpenMsReason: sessionsShort,
		Parts: n.Parts, PartsUnknown: n.PartsUnknown, Tools: n.Tools, ToolsWorkUnknown: n.ToolsWorkUnknown,
		Roles: roles,
	}
}

const comparedWithoutGrades = "the comparison does not read the grader's counts"

type value struct {
	v      *float64
	reason *string
}

type measureFn struct {
	name string
	of   func(activity.SelectionFigures) value
}

func mergeRate(s activity.SelectionFigures) value {
	rate := func() *float64 {
		if s.Merges == nil || s.WorkMs == nil || *s.WorkMs == 0 {
			return nil
		}
		return new(float64(*s.Merges) / (float64(*s.WorkMs) / float64(hour.Milliseconds())))
	}
	switch {
	case s.MergesReason != nil:
		return value{rate(), s.MergesReason}
	case s.WorkMsReason != nil:
		return value{rate(), s.WorkMsReason}
	case s.WorkMs == nil || *s.WorkMs == 0:
		return value{nil, new(rateOfNoWork)}
	}
	return value{rate(), nil}
}

func partShare(name string) func(activity.SelectionFigures) value {
	return func(s activity.SelectionFigures) value {
		v := part(s.Parts, name)
		if v == nil {
			for _, u := range s.PartsUnknown {
				if u.Part == name {
					return value{nil, new(u.Detail)}
				}
			}
			return value{nil, nil}
		}
		if s.OpenMs == nil || *s.OpenMs == 0 {
			return value{nil, new(shareOfNoTime)}
		}
		return value{new(float64(*v) / float64(*s.OpenMs)), s.OpenMsReason}
	}
}

func roleShare(role string) func(activity.SelectionFigures) value {
	return func(s activity.SelectionFigures) value {
		var work int64
		for _, r := range s.Roles {
			if r.Role == role {
				work = r.WorkMs
			}
		}
		switch {
		case s.WorkMs == nil:
			return value{nil, s.WorkMsReason}
		case *s.WorkMs == 0:
			return value{nil, new(shareOfNoWork)}
		}
		return value{new(float64(work) / float64(*s.WorkMs)), s.WorkMsReason}
	}
}

func measuresOf(a, b activity.Selection) []measureFn {
	var fns []measureFn
	for _, name := range []string{"points_per_agent_hour", "points_per_dollar", "functions_per_agent_hour", "functions_per_dollar"} {
		points := strings.HasPrefix(name, "points")
		fns = append(fns, measureFn{name: name, of: func(s activity.SelectionFigures) value {
			if points {
				return value{nil, s.PointsReason}
			}
			return value{nil, s.FunctionsReason}
		}})
	}
	fns = append(fns, measureFn{name: "merged_pulls_per_agent_hour", of: mergeRate})
	for _, name := range partNames {
		fns = append(fns, measureFn{name: "part_share:" + name, of: partShare(name)})
	}
	classes := map[string]bool{}
	roles := map[string]bool{}
	for _, s := range []activity.Selection{a, b} {
		for _, t := range s.Tools {
			classes[t.Class] = true
		}
		for _, r := range s.Roles {
			roles[r.Role] = true
		}
	}
	for _, class := range sortedKeys(classes) {
		fns = append(fns, measureFn{name: "tool_share:" + class, of: func(s activity.SelectionFigures) value {
			return value{nil, new(s.ToolsWorkUnknown.Detail)}
		}})
	}
	for _, role := range sortedKeys(roles) {
		fns = append(fns, measureFn{name: "role_share:" + role, of: roleShare(role)})
	}
	return fns
}

func sortedKeys(set map[string]bool) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func spanOf(values []value) float64 {
	low, high := math.Inf(1), math.Inf(-1)
	for _, v := range values {
		low, high = math.Min(low, *v.v), math.Max(high, *v.v)
	}
	return high - low
}

func thousands(whole int64) string {
	digits := fmt.Sprint(whole)
	var out []byte
	for i := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, digits[i])
	}
	return string(out)
}

func oneDecimal(x float64) string {
	tenths := int64(math.Round(x * 10))
	return fmt.Sprintf("%s.%d", thousands(tenths/10), tenths%10)
}

func (s source) selection(w activity.Window, q time.Duration) activity.Selection {
	sel := activity.Selection{Experiment: s.id, SelectionFigures: s.figures(w)}
	for i := range comparisonPeriods {
		from := w.From.Add(time.Duration(i) * q)
		sel.Periods = append(sel.Periods, s.figures(activity.Window{From: from, To: from.Add(q)}))
	}
	return sel
}

func compare(form string, a source, wa activity.Window, b source, wb activity.Window, changeAt *time.Time) *activity.Comparison {
	length := wa.To.Sub(wa.From)
	q := length / comparisonPeriods
	A, B := a.selection(wa, q), b.selection(wb, q)
	smallest := smallestOpenHours(form)
	var measures []activity.Measure
	for _, fn := range measuresOf(A, B) {
		base, compared := fn.of(A.SelectionFigures), fn.of(B.SelectionFigures)
		type looked struct {
			period activity.SelectionFigures
			value  value
		}
		var periods []looked
		var pa, pb []value
		for _, p := range A.Periods {
			v := fn.of(p)
			pa = append(pa, v)
			periods = append(periods, looked{p, v})
		}
		for _, p := range B.Periods {
			v := fn.of(p)
			pb = append(pb, v)
			if form != formBeforeAfter {
				periods = append(periods, looked{p, v})
			}
		}
		m := activity.Measure{Measure: fn.name, Baseline: base.v, BaselineReason: base.reason, Compared: compared.v,
			ComparedReason: compared.reason, Verdict: verdictNotVerifiable}
		for _, p := range periods {
			if p.value.v == nil {
				detail := ""
				if p.value.reason != nil {
					detail = strings.TrimRight(*p.value.reason, ".")
				}
				m.SpreadReason = new(fmt.Sprintf("The spread is unknown: the period from %s to %s has no value (%s).",
					stamp(p.period.From), stamp(p.period.To), detail))
				break
			}
		}
		if m.SpreadReason == nil {
			spread := spanOf(pa)
			if form != formBeforeAfter {
				spread = math.Max(spread, spanOf(pb))
			}
			m.Spread = &spread
		}
		if base.v != nil && compared.v != nil {
			m.Difference = new(*compared.v - *base.v)
		}
		var reason *string
		if name, _, _ := strings.Cut(fn.name, "_per_"); name == "points" || name == "functions" {
			reason = new(noMinimum)
		} else if need, ok := smallest[fn.name]; ok {
			for _, side := range []struct {
				who string
				sel activity.Selection
			}{{"baseline", A}, {"compared", B}} {
				if side.sel.OpenMs == nil {
					reason = new(fmt.Sprintf("The measure needs %s hours of agent time open in each selection; the %s selection's agent time open is unknown.",
						thousands(int64(need)), side.who))
					break
				}
				if open := float64(*side.sel.OpenMs) / float64(hour.Milliseconds()); open < float64(need) {
					reason = new(fmt.Sprintf("The measure needs %s hours of agent time open in each selection; the %s selection has %s.",
						thousands(int64(need)), side.who, oneDecimal(open)))
					break
				}
			}
		}
		if reason == nil {
			checks := []value{base, compared}
			for _, p := range periods {
				checks = append(checks, p.value)
			}
			for _, c := range checks {
				if c.v == nil || c.reason != nil {
					reason = c.reason
					break
				}
			}
		}
		if reason == nil && m.Spread != nil && *m.Spread == 0 {
			reason = new(spreadIsZero)
		}
		if reason == nil {
			reason = new(calibrationReason(fn.name, form, length))
		}
		m.Reason = *reason
		measures = append(measures, m)
	}
	return &activity.Comparison{Form: form, ChangeAt: changeAt,
		Method:     activity.ComparisonMethod{Periods: comparisonPeriods, SmallestOpenHours: smallest, Rule: rule},
		Selections: []activity.Selection{A, B}, Measures: measures}
}
