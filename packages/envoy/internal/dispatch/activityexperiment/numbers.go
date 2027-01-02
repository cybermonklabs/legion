package activityexperiment

import (
	"math"
	"sort"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

const hour = time.Hour

const (
	reasonNotRecorded    = "not_recorded"
	reasonNoGraderData   = "no_grader_data"
	reasonBeforeSpanData = "before_span_data"
	reasonNoReadMark     = "no_read_mark"
	reasonPrivateProject = "private_project"
	reasonCostInvalid    = "cost_invalid"
	reasonSessionsHidden = "sessions_hidden"
	reasonHidden         = "experiment_hidden"
	reasonNoGradeRun     = "no_grade_run"
	reasonGradeRuns      = "grade_run_ambiguous"
	reasonGradesFailed   = "grades_unavailable"
	reasonNoGradeYet     = "no_grade_yet"
	reasonNotChecked     = "functions_not_checked"
)

var (
	waitNotRecorded = activity.Unknown{Reason: reasonNotRecorded, Detail: "no record the reader may read gives this wait"}
	toolWorkUnknown = activity.Unknown{Reason: reasonNotRecorded, Detail: "the session hours give no tool work by class"}
	noGraderData    = activity.Unknown{Reason: reasonNoGraderData, Detail: "the deployment sets no grade source"}
	hiddenGrades    = activity.Unknown{Reason: reasonHidden,
		Detail: "the experiment's runs do not all stand in public projects the viewer sees"}
	noGradeRun   = activity.Unknown{Reason: reasonNoGradeRun, Detail: "the grade source holds no run of the experiment"}
	gradeRuns    = activity.Unknown{Reason: reasonGradeRuns, Detail: "the grade source holds more than one run of the experiment"}
	gradesFailed = activity.Unknown{Reason: reasonGradesFailed,
		Detail: "the grade source did not answer in time, or gave an answer the reader refuses"}
	noGradeYet = activity.Unknown{Reason: reasonNoGradeYet, Detail: "the grader scored no push of the experiment before the window's end"}
	notChecked = activity.Unknown{Reason: reasonNotChecked, Detail: "the grader has not checked the functions of this push"}
)

type group struct {
	part   string
	states []string
}

var groups = []group{
	{part: "work", states: []string{"model", "tool_work"}},
	{part: "waiting", states: []string{"message_wait", "parked", "poll_loop"}},
	{part: "stalled", states: []string{"stalled"}},
	{part: "interrupted", states: []string{"interrupted"}},
	{part: "outside_classifier", states: []string{"no_spans"}},
}

var notRecorded = []string{"ci_wait", "merge_queue_wait", "person_wait"}

var partNames = []string{"work", "waiting", "stalled", "interrupted", "outside_classifier", "unknown", "ci_wait",
	"merge_queue_wait", "person_wait"}

func part(parts activity.Parts, name string) *int64 {
	switch name {
	case "work":
		return parts.Work
	case "waiting":
		return parts.Waiting
	case "stalled":
		return parts.Stalled
	case "interrupted":
		return parts.Interrupted
	case "outside_classifier":
		return parts.OutsideClassifier
	case "unknown":
		return parts.Unknown
	}
	return nil
}

func stamp(at time.Time) string { return at.UTC().Format(time.RFC3339Nano) }

type pull struct {
	state    string
	mergedAt *time.Time
}

type source struct {
	id            string
	issues        int
	hours         activity.ExperimentHours
	unknown       *activity.Unknown
	pulls         []pull
	cut           time.Time
	grades        []activity.ExperimentGrade
	gradesUnknown *activity.Unknown
}

func (s source) gradeUnknown() *activity.Unknown {
	if s.unknown != nil {
		return s.unknown
	}
	if s.gradesUnknown != nil {
		return s.gradesUnknown
	}
	return new(noGraderData)
}

func (s source) newestGrade(w activity.Window) *activity.ExperimentGrade {
	var newest *activity.ExperimentGrade
	for i, g := range s.grades {
		if g.At.Before(w.To) && !g.At.After(s.cut) && (newest == nil || g.At.After(newest.At)) {
			newest = &s.grades[i]
		}
	}
	return newest
}

func (s source) gradeNumbers(w activity.Window) ([]activity.GradeNumbers, *activity.Unknown) {
	out := []activity.GradeNumbers{}
	if s.grades == nil {
		return out, s.gradeUnknown()
	}
	for _, g := range s.grades {
		if w.Holds(g.At) && !g.At.After(s.cut) {
			out = append(out, activity.GradeNumbers{At: g.At, Points: g.Points, PointsTotal: g.PointsTotal,
				Functions: g.Functions, FunctionsTotal: g.FunctionsTotal})
		}
	}
	return out, nil
}

func (s source) unknownFor(w activity.Window) *activity.Unknown {
	switch {
	case s.unknown != nil:
		return s.unknown
	case s.hours.HidesSessions:
		return activity.NewUnknown(reasonSessionsHidden,
			"Some sessions of the experiment belong to no public project, so no agent figure is a total.")
	case s.hours.DataFrom == nil:
		return activity.NewUnknown(reasonNoReadMark, "The store gives no time from which its span rows are complete.")
	case w.From.Before(*s.hours.DataFrom):
		return activity.NewUnknown(reasonBeforeSpanData, "The store holds complete span rows only from "+stamp(*s.hours.DataFrom)+".")
	}
	return nil
}

func (s source) dataTo() *time.Time {
	if s.hours.DataTo == nil {
		return nil
	}
	at := s.hours.DataTo.UTC()
	if s.cut.Before(at) {
		at = s.cut
	}
	return &at
}

type session struct {
	role     string
	subagent bool
	hours    []activity.ExperimentHour
}

func sessionsOf(rows []activity.ExperimentHour) []*session {
	type key struct{ host, id string }
	var out []*session
	seen := map[key]*session{}
	for _, row := range rows {
		k := key{row.Host, row.SessionID}
		s := seen[k]
		if s == nil {
			role := row.WorkerRole
			if role == "" {
				role = row.AgentName
			}
			s = &session{role: role, subagent: row.AgentName != ""}
			seen[k] = s
			out = append(out, s)
		}
		s.hours = append(s.hours, row)
	}
	return out
}

func clip(start, end time.Time, w activity.Window) time.Duration {
	if start.Before(w.From) {
		start = w.From
	}
	if end.After(w.To) {
		end = w.To
	}
	if end.After(start) {
		return end.Sub(start)
	}
	return 0
}

type toolTally struct {
	time   time.Duration
	starts int
}

type inWindow struct {
	session *session
	states  map[string]time.Duration
	calls   []activity.ExperimentCall
	tools   map[string]*toolTally
	first   *time.Time
	last    *time.Time
}

func (s *session) in(w activity.Window) *inWindow {
	out := &inWindow{session: s, states: map[string]time.Duration{}, tools: map[string]*toolTally{}}
	for _, h := range s.hours {
		for _, run := range h.Runs {
			d := clip(run.Start, run.End, w)
			if d == 0 {
				continue
			}
			out.states[run.State] += d
			first, last := maxTime(run.Start, w.From), minTime(run.End, w.To)
			if out.first == nil || first.Before(*out.first) {
				out.first = &first
			}
			if out.last == nil || last.After(*out.last) {
				out.last = &last
			}
		}
		for _, call := range h.Calls {
			if w.Holds(call.At) {
				out.calls = append(out.calls, call)
			}
		}
		for _, action := range h.Actions {
			d := clip(action.Start, action.End, w)
			starts := 0
			if action.Begins && w.Holds(action.Start) {
				starts = 1
			}
			if d == 0 && starts == 0 {
				continue
			}
			t := out.tools[action.Class]
			if t == nil {
				t = &toolTally{}
				out.tools[action.Class] = t
			}
			t.time += d
			t.starts += starts
		}
	}
	if len(out.states) == 0 && len(out.calls) == 0 {
		return nil
	}
	return out
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func stateMs(states map[string]time.Duration) map[string]int64 {
	out := make(map[string]int64, len(states))
	for state, d := range states {
		out[state] = d.Milliseconds()
	}
	return out
}

func openMs(states map[string]int64) int64 {
	var total int64
	for _, ms := range states {
		total += ms
	}
	return total
}

func partsOf(states map[string]int64) activity.Parts {
	sums := map[string]int64{}
	known := map[string]bool{}
	for _, g := range groups {
		var total int64
		for _, state := range g.states {
			total += states[state]
			known[state] = true
		}
		sums[g.part] = total
	}
	var unknown int64
	for state, ms := range states {
		if !known[state] {
			unknown += ms
		}
	}
	return activity.Parts{Work: new(sums["work"]), Waiting: new(sums["waiting"]), Stalled: new(sums["stalled"]),
		Interrupted: new(sums["interrupted"]), OutsideClassifier: new(sums["outside_classifier"]), Unknown: new(unknown)}
}

func partsUnknown(u *activity.Unknown) []activity.PartUnknown {
	var out []activity.PartUnknown
	for _, name := range partNames {
		recorded := true
		for _, missing := range notRecorded {
			recorded = recorded && missing != name
		}
		switch {
		case !recorded:
			out = append(out, activity.PartUnknown{Part: name, Reason: waitNotRecorded.Reason, Detail: waitNotRecorded.Detail})
		case u != nil:
			out = append(out, activity.PartUnknown{Part: name, Reason: u.Reason, Detail: u.Detail})
		}
	}
	return out
}

type cost struct {
	usd      *float64
	unknown  *activity.Unknown
	calls    int
	unpriced int
}

func costOf(calls []activity.ExperimentCall) cost {
	out := cost{calls: len(calls)}
	var pico int64
	for _, call := range calls {
		if call.Unpriced {
			out.unpriced++
			continue
		}
		if out.unknown != nil {
			continue
		}
		if !(call.USD >= 0) || math.IsInf(call.USD, 1) {
			out.unknown = activity.NewUnknown(reasonCostInvalid, "a priced model call gives a cost that is negative or not a number")
			continue
		}
		p := math.Round(call.USD * 1e12)
		if p >= math.Ldexp(1, 63) || int64(p) > math.MaxInt64-pico {
			out.unknown = activity.NewUnknown(reasonCostInvalid, "the priced model calls sum past what the reader adds exactly")
			continue
		}
		pico += int64(p)
	}
	if out.unknown == nil {
		usd := float64((pico+500_000)/1_000_000) / 1e6
		out.usd = &usd
	}
	return out
}

func (s source) delivered(w activity.Window) activity.Delivered {
	merged := 0
	var last *time.Time
	open := 0
	for _, p := range s.pulls {
		switch {
		case p.state == "open":
			open++
		case p.state == "merged" && p.mergedAt != nil && w.Holds(*p.mergedAt):
			merged++
			if at := p.mergedAt.UTC(); last == nil || at.After(*last) {
				last = &at
			}
		}
	}
	d := activity.Delivered{MergedPulls: &merged, LastMergedAt: last, OpenPulls: open}
	if s.grades == nil {
		d.PointsUnknown, d.FunctionsUnknown = s.gradeUnknown(), s.gradeUnknown()
		return d
	}
	g := s.newestGrade(w)
	if g == nil {
		d.PointsUnknown, d.FunctionsUnknown = new(noGradeYet), new(noGradeYet)
		return d
	}
	d.GradedAt, d.Points, d.PointsTotal, d.Functions, d.FunctionsTotal = new(g.At), g.Points, g.PointsTotal, g.Functions, g.FunctionsTotal
	if g.Points == nil || g.PointsTotal == nil {
		d.PointsUnknown = activity.NewUnknown(reasonNotRecorded, "the grade source gives no point count for this push")
	}
	if g.Functions == nil {
		d.FunctionsUnknown = new(notChecked)
	}
	return d
}

func (s source) merges(w activity.Window) int {
	merged := 0
	for _, p := range s.pulls {
		if p.state == "merged" && p.mergedAt != nil && w.Holds(*p.mergedAt) {
			merged++
		}
	}
	return merged
}

func hoursOf(w activity.Window) []activity.Window {
	var out []activity.Window
	for h := w.From.UTC().Truncate(hour); h.Before(w.To); h = h.Add(hour) {
		out = append(out, activity.Window{From: maxTime(h, w.From), To: minTime(h.Add(hour), w.To)})
	}
	return out
}

func (s source) numbers(w activity.Window) activity.ExperimentNumbers {
	if u := s.unknownFor(w); u != nil {
		return s.unknownNumbers(w, u)
	}
	var inside []*inWindow
	for _, sess := range sessionsOf(s.hours.Rows) {
		if in := sess.in(w); in != nil {
			inside = append(inside, in)
		}
	}
	n := activity.ExperimentNumbers{
		Sessions:         &activity.SessionCounts{},
		Delivered:        s.delivered(w),
		PartsUnknown:     partsUnknown(nil),
		ToolsWorkUnknown: new(toolWorkUnknown),
		Roles:            []activity.RoleNumbers{},
		Tools:            []activity.ToolNumbers{},
		Hours:            []activity.HourNumbers{},
	}
	if at := s.dataTo(); at != nil {
		n.DataTo = at
	} else {
		n.DataToUnknown = activity.NewUnknown(reasonNoReadMark,
			"The store gives no time through which its span rows hold every span that arrived.")
	}
	states := map[string]time.Duration{}
	var calls []activity.ExperimentCall
	tools := map[string]*toolTally{}
	type roleTally struct {
		row    activity.RoleNumbers
		states map[string]time.Duration
		calls  []activity.ExperimentCall
	}
	roles := map[string]*roleTally{}
	for _, in := range inside {
		n.Sessions.Total++
		role := roles[in.session.role]
		if role == nil {
			role = &roleTally{row: activity.RoleNumbers{Role: in.session.role}, states: map[string]time.Duration{}}
			roles[in.session.role] = role
		}
		role.row.Sessions++
		if in.session.subagent {
			n.Sessions.Subagents++
			role.row.Subagents++
		} else {
			n.Sessions.Named++
			role.row.Named++
		}
		for state, d := range in.states {
			states[state] += d
			role.states[state] += d
		}
		calls = append(calls, in.calls...)
		role.calls = append(role.calls, in.calls...)
		for class, t := range in.tools {
			total := tools[class]
			if total == nil {
				total = &toolTally{}
				tools[class] = total
			}
			total.time += t.time
			total.starts += t.starts
		}
		if in.first != nil && (n.FirstSeen == nil || in.first.Before(*n.FirstSeen)) {
			n.FirstSeen = new(in.first.UTC())
		}
		if in.last != nil && (n.LastSeen == nil || in.last.After(*n.LastSeen)) {
			n.LastSeen = new(in.last.UTC())
		}
	}
	n.States = stateMs(states)
	n.OpenMs = new(openMs(n.States))
	n.Parts = partsOf(n.States)
	c := costOf(calls)
	n.Cost = activity.Cost{USD: c.usd, USDUnknown: c.unknown, ModelCalls: new(c.calls), Unpriced: new(c.unpriced)}
	for _, role := range roles {
		role.row.States = stateMs(role.states)
		role.row.OpenMs = openMs(role.row.States)
		role.row.Parts = partsOf(role.row.States)
		rc := costOf(role.calls)
		role.row.USD, role.row.USDUnknown, role.row.ModelCalls, role.row.Unpriced = rc.usd, rc.unknown, rc.calls, rc.unpriced
		n.Roles = append(n.Roles, role.row)
	}
	sort.Slice(n.Roles, func(i, j int) bool {
		if a, b := *n.Roles[i].Parts.Work, *n.Roles[j].Parts.Work; a != b {
			return a > b
		}
		return n.Roles[i].Role < n.Roles[j].Role
	})
	for class, t := range tools {
		n.Tools = append(n.Tools, activity.ToolNumbers{Class: class, Ms: t.time.Milliseconds(), Starts: t.starts})
	}
	sort.Slice(n.Tools, func(i, j int) bool {
		if n.Tools[i].Ms != n.Tools[j].Ms {
			return n.Tools[i].Ms > n.Tools[j].Ms
		}
		return n.Tools[i].Class < n.Tools[j].Class
	})
	for _, h := range hoursOf(w) {
		hourStates := map[string]time.Duration{}
		var hourCalls []activity.ExperimentCall
		sessions := 0
		for _, in := range inside {
			held := false
			for _, row := range in.session.hours {
				for _, run := range row.Runs {
					if d := clip(run.Start, run.End, h); d > 0 {
						hourStates[run.State] += d
						held = true
					}
				}
				for _, call := range row.Calls {
					if h.Holds(call.At) {
						hourCalls = append(hourCalls, call)
					}
				}
			}
			if held {
				sessions++
			}
		}
		merges := s.merges(h)
		if len(hourStates) == 0 && len(hourCalls) == 0 && merges == 0 {
			continue
		}
		ms := stateMs(hourStates)
		hc := costOf(hourCalls)
		n.Hours = append(n.Hours, activity.HourNumbers{Hour: h.From.Truncate(hour), OpenMs: new(openMs(ms)), States: ms,
			USD: hc.usd, USDUnknown: hc.unknown, ModelCalls: new(hc.calls), Unpriced: new(hc.unpriced), Merges: merges,
			Sessions: new(sessions)})
	}
	n.Grades, n.GradesUnknown = s.gradeNumbers(w)
	return n
}

func (s source) unknownNumbers(w activity.Window, u *activity.Unknown) activity.ExperimentNumbers {
	n := activity.ExperimentNumbers{
		SessionsUnknown:  u,
		DataToUnknown:    u,
		Delivered:        s.delivered(w),
		Cost:             activity.Cost{USDUnknown: u, CallsUnknown: u},
		OpenMsUnknown:    u,
		PartsUnknown:     partsUnknown(u),
		Roles:            []activity.RoleNumbers{},
		Tools:            []activity.ToolNumbers{},
		ToolsUnknown:     u,
		ToolsWorkUnknown: new(toolWorkUnknown),
		Hours:            []activity.HourNumbers{},
	}
	for _, h := range hoursOf(w) {
		if merges := s.merges(h); merges > 0 {
			n.Hours = append(n.Hours, activity.HourNumbers{Hour: h.From.Truncate(hour), USDUnknown: u, Merges: merges})
		}
	}
	n.Grades, n.GradesUnknown = s.gradeNumbers(w)
	return n
}
