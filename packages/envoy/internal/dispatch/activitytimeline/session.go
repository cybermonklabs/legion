package activitytimeline

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

// ErrSessionNotFound means that no issue of the viewer's scope reaches the session: Dispatch's
// record ties it to none, and none of its spans in the window names one. The session may not
// exist, may belong to another project, may be tied only to issues the viewer does not read, or
// may be one the viewer may not know by name (activity.WithheldSessions). The route answers 404
// with the same words for each of them.
var ErrSessionNotFound = errors.New("activitytimeline: no issue of the scope reaches the session")

// ErrIssueNotFound means that the issue a read names is not an issue of the viewer's scope. The
// route answers 404 with the same words for an issue that does not exist and one the viewer may not
// read.
var ErrIssueNotFound = errors.New("activitytimeline: the issue is no issue of the scope")

// Read is what a route hands a reader: the checked window, the viewer's scope at the start of the
// request and a Recheck of it, the cut every figure is read through (the request's cut, or else its
// clock), the store's spans (nil where the deployment sets no reader of them) and Dispatch's record.
type Read struct {
	Window  activity.Window
	Scope   activity.Scope
	Recheck func(context.Context) (activity.Scope, error)
	Now     time.Time
	Spans   SpanSource
	Record  Record
}

// Session answers GET /api/v2/sessions/{id}/activity for one session. An issue of the scope reaches
// the session when Dispatch's record ties the session to it or one of the session's spans in the
// window names it; a session no such issue reaches is ErrSessionNotFound. To place the session and
// the sessions below it, the reader reads the spans of every session whose spans name one of those
// issues. It rechecks the scope before it answers: an issue the viewer no longer reads leaves the
// answer, and a session that no issue reaches then is ErrSessionNotFound; a project the viewer lost
// is activity.ErrOutOfReach. A session the viewer may not know by name is read as if it did not
// exist: it is ErrSessionNotFound itself, and no span of it is read to place the others, so it is
// no parent and no subagent, and a session only it links to this one is no subagent either. A
// failed read of the spans leaves every figure of work unknown beside SpansUnknown, and so does a
// read that gives no span of the session in the window, with the reason ReasonNoSpans: a session
// that only Dispatch's record reaches answers the same detail whether the store could not be read
// or gave none of its spans, save the reason. A failed read of the record is an error.
func Session(ctx context.Context, read Read, session string) (SessionDetail, error) {
	hidden, err := read.Record.Withheld(ctx, read.Scope, []string{session})
	if err != nil {
		return SessionDetail{}, err
	}
	if hidden[session] {
		return SessionDetail{}, ErrSessionNotFound
	}
	scope := issueSet(read.Scope.Issues)
	ties, err := read.Record.Ties(ctx, read.Scope.Issues, []string{session}, read.Window, read.Now)
	if err != nil {
		return SessionDetail{}, err
	}
	reached := map[string]bool{}
	for _, tie := range ties {
		reached[tie.Issue] = scope[tie.Issue]
	}
	bucketMs, buckets := BucketOf(read.Window)
	d := SessionDetail{SessionID: session, ObservedAt: read.Now, Window: read.Window, BucketMs: bucketMs, Buckets: buckets,
		Issues: []IssueRef{}, Activity: []SpanBucket{}, Compactions: []SessionCompaction{}, LongestToolCalls: []SessionToolCall{},
		Subagents: []SessionSubagent{}, Events: []activity.TimelineMark{}}
	var spans sessionSpans
	switch own, unknown := readOwnSpans(ctx, read, session); {
	case unknown != nil:
		d.SpansUnknown = unknown
	default:
		for _, span := range own {
			if scope[span.Issue] {
				reached[span.Issue] = true
			}
		}
		var hidden map[string]bool
		if spans, hidden, d.SpansUnknown, err = readIssueSpans(ctx, read, trueKeys(reached), []string{session}); err != nil {
			return SessionDetail{}, err
		}
		if hidden[session] {
			return SessionDetail{}, ErrSessionNotFound
		}
	}
	if len(trueKeys(reached)) == 0 {
		return SessionDetail{}, ErrSessionNotFound
	}
	shrank := false
	if read.Recheck != nil {
		rechecked, err := read.Recheck(ctx)
		if err != nil {
			return SessionDetail{}, err
		}
		shrank = lost(read.Scope.Issues, rechecked.Issues)
		scope = issueSet(rechecked.Issues)
		read.Scope = rechecked
	}
	issues := []string{}
	for _, key := range trueKeys(reached) {
		if scope[key] {
			issues = append(issues, key)
		}
	}
	if len(issues) == 0 {
		return SessionDetail{}, ErrSessionNotFound
	}
	if shrank {
		var hidden map[string]bool
		if d.SpansUnknown == nil {
			spans, hidden, d.SpansUnknown, err = readIssueSpans(ctx, read, issues, []string{session})
		} else {
			hidden, err = read.Record.Withheld(ctx, read.Scope, []string{session})
		}
		if err != nil {
			return SessionDetail{}, err
		}
		if hidden[session] {
			return SessionDetail{}, ErrSessionNotFound
		}
	}
	if d.Issues, err = read.Record.Issues(ctx, issues); err != nil {
		return SessionDetail{}, err
	}
	titles, err := read.Record.Titles(ctx, []string{session})
	if err != nil {
		return SessionDetail{}, err
	}
	d.Title = titleOf(titles, session)
	if d.Events, err = read.Record.Events(ctx, read.Scope, session, issues, read.Window, read.Now); err != nil {
		return SessionDetail{}, err
	}
	kept := slices.DeleteFunc(slices.Clone(ties), func(tie RecordTie) bool { return !scope[tie.Issue] })
	d.Alive, d.AliveUnknown, d.Ended = holdOf(kept)
	d.ClaimedAt = claimedAt(kept)
	f := spans.figures[session]
	if d.SpansUnknown == nil && f.spans == 0 {
		d.SpansUnknown = spansNone()
	}
	if d.SpansUnknown != nil {
		d.Role = roleOf(kept, "")
		d.CostUnknown = d.SpansUnknown
		return authored(d), nil
	}
	d.AgentName, d.Role = &f.agentName, roleOf(kept, f.role)
	if parent, ok := spans.parent[session]; ok {
		d.ParentSessionID = &parent
	}
	d.StartedAt, d.LastEventAt, d.LastStep, d.Errors = f.startedAt, f.lastEventAt, f.lastStep, &f.errors
	d.TimeByPart = &f.time
	d.Activity, d.Compactions, d.LongestToolCalls, d.Cost, d.CostUnknown = f.activity, f.compactions, f.longest, f.cost, f.costUnknown
	for _, child := range spans.below(session) {
		d.Subagents = append(d.Subagents, subagentOf(child, spans))
	}
	return authored(d), nil
}

func readOwnSpans(ctx context.Context, read Read, session string) ([]Span, *activity.Unknown) {
	if read.Spans == nil {
		return nil, spansNotConfigured()
	}
	own, err := read.Spans.Spans(ctx, []string{session}, read.Window)
	if err != nil {
		if ctx.Err() != nil {
			return nil, activity.NewUnknown(ReasonSpansRefused, "The request ended before the store answered, so no figure of work is known.")
		}
		return nil, spansRefused()
	}
	if len(own) > MaxSpans {
		return nil, spansTooMany()
	}
	return own, nil
}

func readIssueSpans(ctx context.Context, read Read, issues, also []string) (sessionSpans, map[string]bool, *activity.Unknown, error) {
	sessions := slices.Clone(also)
	var unknown *activity.Unknown
	switch {
	case read.Spans == nil:
		unknown = spansNotConfigured()
	case len(issues) > 0:
		rows, err := read.Spans.IssueSessions(ctx, issues, read.Window)
		if err != nil {
			unknown = spansRefused()
			break
		}
		for _, row := range rows {
			sessions = append(sessions, row.SessionID)
		}
	}
	if unknown != nil {
		sessions = also
	}
	hidden, err := read.Record.Withheld(ctx, read.Scope, sessions)
	if err != nil {
		return sessionSpans{}, nil, nil, err
	}
	if unknown != nil {
		return sessionSpans{}, hidden, unknown, nil
	}
	sessions = slices.DeleteFunc(sessions, func(session string) bool { return hidden[session] })
	spans, err := readSessionSpans(ctx, read.Spans, sessions, read.Window, read.Now, issueSet(read.Scope.Issues))
	switch {
	case errors.Is(err, errTooManySpans):
		return sessionSpans{}, hidden, spansTooMany(), nil
	case err != nil:
		return sessionSpans{}, hidden, spansRefused(), nil
	}
	return spans, hidden, nil, nil
}

func lost(before, after []string) bool {
	kept := issueSet(after)
	for _, key := range before {
		if !kept[key] {
			return true
		}
	}
	return false
}

func spansNotConfigured() *activity.Unknown {
	return activity.NewUnknown(ReasonSpansNotConfigured, "This deployment reads no spans, so no figure of work is known.")
}

func spansTooMany() *activity.Unknown {
	return activity.NewUnknown(ReasonSpansTooMany, fmt.Sprintf("The spans of the window reach more than %d sessions or %d "+
		"spans, more than one answer reads, so no figure of work is known. A shorter window reads fewer.", MaxSpanSessions, MaxSpans))
}

func spansRefused() *activity.Unknown {
	return activity.NewUnknown(ReasonSpansRefused, "The store did not answer the read of the spans, so no figure of work is known.")
}

func spansNone() *activity.Unknown {
	return activity.NewUnknown(ReasonNoSpans, "The store gives no span of this session in the window, so no figure of work is known: "+
		"the session may have none there, or the store may not show it.")
}

func subagentOf(session string, spans sessionSpans) SessionSubagent {
	f := spans.figures[session]
	out := SessionSubagent{SessionID: session, ParentSessionID: spans.parent[session], AgentName: f.agentName,
		ActiveBuckets: slices.Sorted(maps.Keys(f.active)), Activity: f.activity, Compactions: f.compactions}
	if out.ActiveBuckets == nil {
		out.ActiveBuckets = []int{}
	}
	if f.spans > 0 {
		out.StartedAt, out.LastEventAt, out.LastStep, out.Errors, out.TimeByPart = f.startedAt, f.lastEventAt, f.lastStep, &f.errors, &f.time
	}
	return out
}

func authored(d SessionDetail) SessionDetail {
	if d.Role == nil {
		return d
	}
	for i := range d.Events {
		d.Events[i].Author, d.Events[i].AuthorKind = d.Role, new("agent")
	}
	return d
}

func holdOf(ties []RecordTie) (*bool, *activity.Unknown, *SessionEnd) {
	var ended *SessionEnd
	claimed := false
	for _, tie := range ties {
		if tie.Holds {
			return new(true), nil, nil
		}
		claimed = claimed || tie.Claimed
		if tie.Ended != nil && (ended == nil || tie.Ended.At.After(ended.At)) {
			ended = tie.Ended
		}
	}
	if !claimed {
		return nil, activity.NewUnknown(ReasonNoHold, "Dispatch's record shows this session holding no issue of the scope, so whether it still works is not known."), nil
	}
	return new(false), nil, ended
}

func claimedAt(ties []RecordTie) *time.Time {
	var newest *time.Time
	for _, tie := range ties {
		if tie.ClaimedAt != nil && (newest == nil || tie.ClaimedAt.After(*newest)) {
			newest = tie.ClaimedAt
		}
	}
	return newest
}

func roleOf(ties []RecordTie, fromSpans string) *string {
	for _, tie := range ties {
		if tie.Role != "" {
			return &tie.Role
		}
	}
	if fromSpans != "" {
		return &fromSpans
	}
	return nil
}

func titleOf(titles map[string]string, session string) *string {
	if title, ok := titles[session]; ok && title != "" {
		return &title
	}
	return nil
}

func issueSet(keys []string) map[string]bool {
	out := make(map[string]bool, len(keys))
	for _, key := range keys {
		out[key] = true
	}
	return out
}

func trueKeys(set map[string]bool) []string {
	out := []string{}
	for key, held := range set {
		if held {
			out = append(out, key)
		}
	}
	slices.Sort(out)
	return out
}
