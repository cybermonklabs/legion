package activitytimeline

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

var t0 = time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)

func at(minutes float64) time.Time { return t0.Add(time.Duration(minutes * float64(time.Minute))) }

func ends(minutes float64) *time.Time { return new(at(minutes)) }

var day = activity.Window{From: t0, To: t0.Add(24 * time.Hour)}

func activityWindow(length time.Duration) activity.Window {
	return activity.Window{From: t0, To: t0.Add(length)}
}

type fakeSpans struct {
	spans      []Span
	issues     []IssueSpanSession
	err        error
	issueErr   error
	spanReads  [][]string
	issueReads [][]string
}

func (f *fakeSpans) Spans(_ context.Context, sessions []string, window activity.Window) ([]Span, error) {
	f.spanReads = append(f.spanReads, slices.Clone(sessions))
	if f.err != nil {
		return nil, f.err
	}
	var out []Span
	for _, span := range f.spans {
		if slices.Contains(sessions, span.SessionID) && window.Holds(span.StartTime) {
			out = append(out, span)
		}
	}
	return out, nil
}

func (f *fakeSpans) IssueSessions(_ context.Context, issues []string, window activity.Window) ([]IssueSpanSession, error) {
	f.issueReads = append(f.issueReads, slices.Clone(issues))
	if f.issueErr != nil {
		return nil, f.issueErr
	}
	var out []IssueSpanSession
	for _, row := range f.issues {
		if slices.Contains(issues, row.Issue) {
			out = append(out, row)
		}
	}
	return out, nil
}

type fakeRecord struct {
	issues   map[string]string
	ties     []RecordTie
	titles   map[string]string
	hidden   map[string]bool
	hiddenIn func(activity.Scope) map[string]bool
	events   map[string][]activity.TimelineMark
	err      error
}

func (f fakeRecord) Issues(_ context.Context, keys []string) ([]IssueRef, error) {
	out := []IssueRef{}
	for _, key := range keys {
		if title, ok := f.issues[key]; ok {
			out = append(out, IssueRef{Key: key, Title: title})
		}
	}
	return out, f.err
}

func (f fakeRecord) Ties(_ context.Context, issues, sessions []string, _ activity.Window, _ time.Time) ([]RecordTie, error) {
	if f.err != nil {
		return nil, f.err
	}
	out := []RecordTie{}
	for _, tie := range f.ties {
		if slices.Contains(issues, tie.Issue) && (sessions == nil || slices.Contains(sessions, tie.SessionID)) {
			out = append(out, tie)
		}
	}
	return out, nil
}

func (f fakeRecord) Withheld(_ context.Context, scope activity.Scope, sessions []string) (map[string]bool, error) {
	hidden := f.hidden
	if f.hiddenIn != nil {
		hidden = f.hiddenIn(scope)
	}
	out := map[string]bool{}
	for _, session := range sessions {
		if hidden[session] {
			out[session] = true
		}
	}
	return out, nil
}

func (f fakeRecord) Titles(_ context.Context, sessions []string) (map[string]string, error) {
	out := map[string]string{}
	for _, session := range sessions {
		if title, ok := f.titles[session]; ok {
			out[session] = title
		}
	}
	return out, nil
}

func (f fakeRecord) Events(_ context.Context, _ activity.Scope, session string, _ []string, _ activity.Window, _ time.Time) ([]activity.TimelineMark, error) {
	return slices.Clone(f.events[session]), nil
}

var errStore = errors.New("store answered 500")

func span(session, id, kind, name string, from, to float64) Span {
	return Span{SessionID: session, SpanID: id, Kind: kind, Name: name, StartTime: at(from), EndTime: ends(to), CreatedAt: at(to + 1),
		Issue: "ACME-1", Role: "implementer"}
}

func sub(s Span, agent, parent string) Span {
	s.AgentName, s.ParentSpanID = agent, parent
	return s
}
