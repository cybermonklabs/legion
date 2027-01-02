package activityexperiment

import (
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

const (
	reasonNoReading   = "no_reading"
	reasonNoStart     = "no_start"
	reasonNoCount     = "no_count"
	reasonUnmeasured  = "functions_unmeasured"
	gradeLookback     = 7 * 24 * time.Hour
	recordNote        = "The count comes from the experiment's own record, which does not show whether an endpoint push's grade failed, CI is still grading it, or its grading saved no result."
	startInsideWindow = " The 7 days before the window hold no reading, so the count starts at the window's oldest reading and does not cover the window's start."
)

func functionCount(r activity.ExperimentGrade) (*int, *activity.Unknown) {
	switch {
	case !r.Judged || r.Proved == nil || r.Linked == nil || r.Unmeasured == nil:
		return nil, activity.NewUnknown(reasonNoCount, "the reading holds no complete function verdicts")
	case *r.Proved+*r.Linked == 0 && *r.Unmeasured > 0:
		return nil, activity.NewUnknown(reasonUnmeasured,
			fmt.Sprintf("the grader judged no function proved and could not judge %d", *r.Unmeasured))
	}
	return new(*r.Proved + *r.Linked), nil
}

func pointCount(r activity.ExperimentGrade) (*int, *activity.Unknown) {
	if r.Points == nil || r.PointsTotal == nil {
		return nil, activity.NewUnknown(reasonNoCount, "the reading holds no point count")
	}
	return r.Points, nil
}

type endpoints struct {
	start, end *activity.ExperimentGrade
	inside     bool
	unknown    *activity.Unknown
}

func (s source) endpointsOf(w activity.Window, counts func(activity.ExperimentGrade) bool, what string) endpoints {
	var before, within []*activity.ExperimentGrade
	for i := range s.record.Readings {
		r := &s.record.Readings[i]
		switch {
		case !counts(*r) || r.At.After(s.cut):
		case w.Holds(r.At):
			within = append(within, r)
		case !r.At.Before(w.From.Add(-gradeLookback)) && r.At.Before(w.From):
			before = append(before, r)
		}
	}
	switch {
	case len(within) == 0:
		return endpoints{unknown: activity.NewUnknown(reasonNoReading, "the record holds no "+what+" in the window")}
	case len(before) > 0:
		return endpoints{start: before[len(before)-1], end: within[len(within)-1]}
	case len(within) >= 2:
		return endpoints{start: within[0], end: within[len(within)-1], inside: true}
	}
	return endpoints{end: within[0], unknown: activity.NewUnknown(reasonNoStart,
		"the 7 days before the window hold no "+what+", and the window holds only one")}
}

func change(e endpoints, count func(activity.ExperimentGrade) (*int, *activity.Unknown)) (delta, end *int, u *activity.Unknown) {
	if e.end != nil {
		end, u = count(*e.end)
	}
	if e.unknown != nil {
		return nil, end, e.unknown
	}
	if u != nil {
		return nil, nil, u
	}
	start, su := count(*e.start)
	if su != nil {
		return nil, end, su
	}
	return new(*end - *start), end, nil
}

func (s source) note(e endpoints) *string {
	note := recordNote
	if e.inside {
		note += startInsideWindow
	}
	for _, r := range []*activity.ExperimentGrade{e.start, e.end} {
		if r != nil && r.NotGraded {
			why := r.NotGradedWhy
			if why == "" {
				why = "the record gives no reason"
			}
			note += " CI did not grade the push of " + stamp(r.At) + ", and it counts as recorded: " + why + "."
		}
	}
	return &note
}

func (s source) delivered(w activity.Window) activity.Delivered {
	d := activity.Delivered{MergedPullsUnknown: new(mergesNotRead)}
	if s.record == nil {
		u := s.gradesUnknown
		if u == nil {
			u = new(noGraderData)
		}
		d.PointsUnknown, d.FunctionsUnknown = u, u
		return d
	}
	d.RecordReadAt = new(s.record.ReadAt.UTC())
	points := s.endpointsOf(w, func(r activity.ExperimentGrade) bool { return r.Scored }, "graded push")
	d.Points, d.PointsEnd, d.PointsUnknown = change(points, pointCount)
	if points.end != nil {
		d.PointsTotal, d.PointsTo = points.end.PointsTotal, new(points.end.At)
		d.PointsNote = s.note(points)
	}
	if points.start != nil {
		d.PointsFrom = new(points.start.At)
	}
	functions := s.endpointsOf(w, func(r activity.ExperimentGrade) bool { return r.Judged }, "reading with the grader's function verdicts")
	d.Functions, d.FunctionsEnd, d.FunctionsUnknown = change(functions, functionCount)
	if functions.end != nil {
		d.FunctionsLinked, d.FunctionsUnmeasured, d.FunctionsTotal = functions.end.Linked, functions.end.Unmeasured, functions.end.FunctionsTotal
		d.FunctionsTo = new(functions.end.At)
		d.FunctionsNote = s.note(functions)
	}
	if functions.start != nil {
		d.FunctionsFrom = new(functions.start.At)
	}
	return d
}

func (s source) gradeNumbers(w activity.Window) ([]activity.GradeNumbers, *activity.Unknown) {
	out := []activity.GradeNumbers{}
	if s.record == nil {
		if s.gradesUnknown != nil {
			return out, s.gradesUnknown
		}
		return out, new(noGraderData)
	}
	for _, r := range s.record.Readings {
		if !w.Holds(r.At) || r.At.After(s.cut) {
			continue
		}
		functions, _ := functionCount(r)
		out = append(out, activity.GradeNumbers{At: r.At, Points: r.Points, PointsTotal: r.PointsTotal, Functions: functions,
			FunctionsLinked: r.Linked, FunctionsUnmeasured: r.Unmeasured, FunctionsTotal: r.FunctionsTotal})
	}
	return out, nil
}
