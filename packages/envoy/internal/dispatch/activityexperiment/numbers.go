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
	reasonUnpriced       = "unpriced_call"
	reasonNotRead        = "not_read"
	reasonReadShort      = "read_short"
	reasonHidden         = "experiment_hidden"
	reasonNoGradeRun     = "no_grade_run"
	reasonGradeRuns      = "grade_run_ambiguous"
	reasonGradesFailed   = "grades_unavailable"
	reasonNoParent       = "no_session_parent"
	reasonNotCovered     = "not_covered"
	coverageListed       = "listed_sessions"
)

var (
	waitNotRecorded = activity.Unknown{Reason: reasonNotRecorded, Detail: "no record the reader may read gives this wait"}
	toolWorkUnknown = activity.Unknown{Reason: reasonNotRecorded, Detail: "the session hours give no tool work by class"}
	noGraderData    = activity.Unknown{Reason: reasonNoGraderData, Detail: "the deployment sets no grade source"}
	mergesNotRead   = activity.Unknown{Reason: reasonNotRead, Detail: "The merge facts are never read."}
	hiddenGrades    = activity.Unknown{Reason: reasonHidden,
		Detail: "the experiment's runs do not all stand in public projects the viewer sees"}
	noGradeRun   = activity.Unknown{Reason: reasonNoGradeRun, Detail: "the grade source holds no run of the experiment"}
	gradeRuns    = activity.Unknown{Reason: reasonGradeRuns, Detail: "the grade source holds more than one run of the experiment"}
	gradesFailed = activity.Unknown{Reason: reasonGradesFailed,
		Detail: "the grade source did not answer in time, or gave an answer the reader refuses"}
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

type source struct {
	id            string
	issues        int
	hours         activity.ExperimentHours
	unknown       *activity.Unknown
	cut           time.Time
	record        *activity.ExperimentRecord
	gradesUnknown *activity.Unknown
}

func (s source) unknownFor(w activity.Window) *activity.Unknown {
	switch {
	case s.unknown != nil:
		return s.unknown
	case s.hours.DataFrom == nil:
		return activity.NewUnknown(reasonNoReadMark, "The store gives no time from which its span rows are complete.")
	case w.From.Before(*s.hours.DataFrom):
		return activity.NewUnknown(reasonBeforeSpanData, "The store holds complete span rows only from "+stamp(*s.hours.DataFrom)+".")
	}
	for _, sess := range sessionsOf(s.hours.Rows) {
		if sess.in(w) != nil {
			return nil
		}
	}
	return activity.NewUnknown(reasonNotCovered, "The store lists no session of the experiment in the window.")
}

func (s source) readThrough(w activity.Window, n *activity.ExperimentNumbers) {
	switch at := s.dataTo(); {
	case at == nil:
		n.DataToUnknown = activity.NewUnknown(reasonNoReadMark,
			"The store gives no time through which its span rows hold every span that arrived.")
		n.ReadShort = activity.NewUnknown(reasonReadShort, "The session records and the model calls come with no time of reading.")
	case at.Before(w.To):
		n.DataTo = at
		n.ReadShort = activity.NewUnknown(reasonReadShort,
			"The session records and the model calls are read only through "+stamp(*at)+".")
	default:
		n.DataTo = at
	}
}

func placed(inside []*inWindow) bool {
	for _, in := range inside {
		if in.session.place == "" {
			return false
		}
	}
	return true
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
	role  string
	place string
	hours []activity.ExperimentHour
}

const (
	placeRoot     = "root"
	placeSubagent = "subagent"
)

func placeOf(row activity.ExperimentHour) string {
	switch {
	case row.ParentSession != "", row.RootSession != "" && row.RootSession != row.SessionID:
		return placeSubagent
	case row.RootSession == row.SessionID:
		return placeRoot
	default:
		return ""
	}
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
			s = &session{role: role, place: placeOf(row)}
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
		}
		switch {
		case out.unknown != nil:
			continue
		case call.Unpriced:
			out.unknown = activity.NewUnknown(reasonUnpriced, "a model call in the window has no price")
			continue
		case !(call.USD >= 0) || math.IsInf(call.USD, 1):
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

func hoursOf(w activity.Window) []activity.Window {
	var out []activity.Window
	for h := w.From.UTC().Truncate(hour); h.Before(w.To); h = h.Add(hour) {
		out = append(out, activity.Window{From: maxTime(h, w.From), To: minTime(h.Add(hour), w.To)})
	}
	return out
}

func (s source) numbers(w activity.Window) activity.ExperimentNumbers {
	if u := s.unknownFor(w); u != nil {
		n := s.unknownNumbers(w, u)
		if u.Reason == reasonNotCovered {
			n.DataToUnknown = nil
			s.readThrough(w, &n)
		}
		return n
	}
	var inside []*inWindow
	for _, sess := range sessionsOf(s.hours.Rows) {
		if in := sess.in(w); in != nil {
			inside = append(inside, in)
		}
	}
	counted := placed(inside)
	n := activity.ExperimentNumbers{
		Coverage:         coverageListed,
		Sessions:         &activity.SessionCounts{SubagentsUnknown: noParent()},
		Delivered:        s.delivered(w),
		PartsUnknown:     partsUnknown(nil),
		ToolsWorkUnknown: new(toolWorkUnknown),
		Roles:            []activity.RoleNumbers{},
		Tools:            []activity.ToolNumbers{},
		Hours:            []activity.HourNumbers{},
	}
	if counted {
		n.Sessions = &activity.SessionCounts{Named: new(0), Subagents: new(0)}
	}
	s.readThrough(w, &n)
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
			role = &roleTally{row: activity.RoleNumbers{Role: in.session.role, SubagentsUnknown: noParent()}, states: map[string]time.Duration{}}
			if counted {
				role.row.Named, role.row.Subagents, role.row.SubagentsUnknown = new(0), new(0), nil
			}
			roles[in.session.role] = role
		}
		role.row.Sessions++
		switch {
		case !counted:
		case in.session.place == placeSubagent:
			*n.Sessions.Subagents++
			*role.row.Subagents++
		default:
			*n.Sessions.Named++
			*role.row.Named++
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
		if len(hourStates) == 0 && len(hourCalls) == 0 {
			continue
		}
		ms := stateMs(hourStates)
		hc := costOf(hourCalls)
		n.Hours = append(n.Hours, activity.HourNumbers{Hour: h.From.Truncate(hour), OpenMs: new(openMs(ms)), States: ms,
			USD: hc.usd, USDUnknown: hc.unknown, ModelCalls: new(hc.calls), Unpriced: new(hc.unpriced),
			MergesUnknown: new(mergesNotRead), Sessions: new(sessions)})
	}
	n.Grades, n.GradesUnknown = s.gradeNumbers(w)
	return n
}

func noParent() *activity.Unknown {
	return activity.NewUnknown(reasonNoParent,
		"The store does not know the parent of every session in the window, so the sessions are not split into root sessions and subagents.")
}

func (s source) unknownNumbers(w activity.Window, u *activity.Unknown) activity.ExperimentNumbers {
	n := activity.ExperimentNumbers{
		Coverage:         coverageListed,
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
	n.Grades, n.GradesUnknown = s.gradeNumbers(w)
	return n
}
