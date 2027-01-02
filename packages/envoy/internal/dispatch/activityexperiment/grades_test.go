package activityexperiment

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

func reading(at time.Time) activity.ExperimentGrade { return activity.ExperimentGrade{At: at} }

func scored(at time.Time, points int) activity.ExperimentGrade {
	r := reading(at)
	r.Scored, r.Score, r.Points, r.PointsTotal = true, float64(points)/8, new(points), new(8)
	return r
}

func judged(at time.Time, proved, linked, unmeasured int) activity.ExperimentGrade {
	r := reading(at)
	r.Judged, r.Proved, r.Linked, r.Unmeasured, r.FunctionsTotal = true, new(proved), new(linked), new(unmeasured), new(10794)
	return r
}

func graded(readings ...activity.ExperimentGrade) source {
	return source{cut: clock(6, 0), record: &activity.ExperimentRecord{ReadAt: clock(5, 55), Readings: readings}}
}

func TestTheGradersCountsAreTheChangeOverTheWindow(t *testing.T) {
	week := clock(0, 0).Add(-3 * 24 * time.Hour)
	marker := reading(clock(1, 30))
	marker.NotGraded, marker.NotGradedWhy = true, "the collector's evidence is not ok"
	zero := scored(clock(1, 40), 0)
	zero.Score, zero.NotGraded, zero.NotGradedWhy = 0, true, "the submission's fault scored 0"
	for _, row := range []struct {
		name         string
		s            source
		points, end  *int
		reason, note string
		fns          *int
		fnsReason    string
		fnsTo        *time.Time
	}{
		{name: "a marker with no score as the newest push leaves the earlier grade standing",
			s: graded(scored(week, 3), scored(clock(1, 0), 5), marker), points: new(2), end: new(5), note: recordNote,
			fnsReason: reasonNoReading},
		{name: "a marker with a score of 0 is a real 0 with its reason",
			s: graded(scored(week, 3), scored(clock(1, 0), 5), zero), points: new(-3), end: new(0),
			note: "the submission's fault scored 0", fnsReason: reasonNoReading},
		{name: "a judged reading older than the grade gives each count its own time",
			s:      graded(judged(week, 1000, 100, 0), scored(week, 3), judged(clock(0, 30), 1500, 35, 12), scored(clock(1, 45), 4)),
			points: new(1), end: new(4), note: recordNote, fns: new(435), fnsTo: new(clock(0, 30))},
		{name: "unmeasured functions with a count of 0 give no count",
			s:      graded(judged(week, 1000, 100, 0), scored(week, 3), judged(clock(0, 30), 0, 0, 1127), scored(clock(1, 45), 4)),
			points: new(1), end: new(4), note: recordNote, fnsReason: reasonUnmeasured, fnsTo: new(clock(0, 30))},
		{name: "no reading in the 7 days and two in the window start inside the window",
			s: graded(scored(clock(0, 10), 2), scored(clock(1, 50), 6)), points: new(4), end: new(6), note: "does not cover the window's start",
			fnsReason: reasonNoReading},
		{name: "one reading in the window and none before has no start",
			s: graded(scored(clock(0, 10), 2)), end: new(2), reason: reasonNoStart, note: recordNote, fnsReason: reasonNoReading},
		{name: "a reading older than 7 days is no start",
			s: graded(scored(clock(0, 0).Add(-8*24*time.Hour), 1), scored(clock(0, 10), 2)), end: new(2), reason: reasonNoStart,
			note: recordNote, fnsReason: reasonNoReading},
		{name: "a reading after the window is no end",
			s: graded(scored(week, 3), scored(clock(3, 0), 7)), reason: reasonNoReading, fnsReason: reasonNoReading},
	} {
		t.Run(row.name, func(t *testing.T) {
			d := row.s.delivered(span)
			same := func(a, b *int) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }
			if !same(d.Points, row.points) || !same(d.PointsEnd, row.end) {
				t.Errorf("points %v ending at %v, want %v ending at %v", show(d.Points), show(d.PointsEnd), show(row.points), show(row.end))
			}
			if (row.reason == "") != (d.PointsUnknown == nil) || (d.PointsUnknown != nil && d.PointsUnknown.Reason != row.reason) {
				t.Errorf("points beside %+v, want %q", d.PointsUnknown, row.reason)
			}
			if row.note != "" && (d.PointsNote == nil || !strings.Contains(*d.PointsNote, row.note)) {
				t.Errorf("the points' note is %v, want it to hold %q", show(d.PointsNote), row.note)
			}
			if !same(d.Functions, row.fns) || (row.fnsReason == "") != (d.FunctionsUnknown == nil) ||
				(d.FunctionsUnknown != nil && d.FunctionsUnknown.Reason != row.fnsReason) {
				t.Errorf("functions %v beside %+v, want %v beside %q", show(d.Functions), d.FunctionsUnknown, show(row.fns), row.fnsReason)
			}
			if row.fnsTo != nil && (d.FunctionsTo == nil || !d.FunctionsTo.Equal(*row.fnsTo) || d.PointsTo == nil || d.PointsTo.Equal(*row.fnsTo)) {
				t.Errorf("functions at %v and points at %v, want functions at %v and points at another time", d.FunctionsTo, d.PointsTo, *row.fnsTo)
			}
		})
	}
}

func show[T any](p *T) any {
	if p == nil {
		return "null"
	}
	return *p
}
