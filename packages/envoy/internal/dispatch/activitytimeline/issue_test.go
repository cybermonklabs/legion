package activitytimeline

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

func nestedIssue() (*fakeSpans, fakeRecord) {
	record := acme
	record.ties = []RecordTie{
		{Issue: "ACME-1", SessionID: "R", Role: "implementer", Holds: true},
		{Issue: "ACME-1", SessionID: "V", Role: "reviewer", Claimed: true, ClaimedAt: new(at(2)), Ended: &SessionEnd{How: "released", At: at(50)}},
	}
	spans := sourceOf(
		span("R", "r1", SpanTool, "task", 0, 30),
		sub(span("A", "a1", SpanAgent, "scout", 1, 11), "scout", "r1"),
		sub(span("A", "a2", SpanTool, "bash", 2, 6), "scout", "a1"),
		sub(span("B", "b1", SpanAgent, "helper", 3, 5), "helper", "a2"),
		sub(span("B", "b2", SpanModel, "claude", 3, 4), "helper", "b1"),
	)
	return spans, record
}

func TestIssueAgentsSumNestedSubagentsUnderTheirAgent(t *testing.T) {
	spans, record := nestedIssue()
	got, err := IssueAgents(context.Background(), readOf(spans, record), "ACME-1", "")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, item := range got.Items {
		ids = append(ids, item.SessionID)
	}
	if want := []string{"R", "V"}; !reflect.DeepEqual(ids, want) {
		t.Fatalf("agents = %v, want %v", ids, want)
	}
	min := func(m float64) int64 { return int64(m * 60000) }
	want := SubagentSum{Count: 2, ByName: map[string]int{"scout": 1, "helper": 1},
		Activity:   []SubagentBucket{{Bucket: 0, At: at(0), Active: 2}},
		TimeByPart: SpanTime{ActiveMs: min(5), WorkMs: min(1), ModelMs: min(1), ToolMs: min(4), UnknownMs: min(4), SpanMs: min(12), ByTool: map[string]ToolTime{"bash": {Ms: min(4), Calls: 1}}},
		LastStepAt: new(at(6))}
	if got.Items[0].Subagents == nil || !reflect.DeepEqual(*got.Items[0].Subagents, want) {
		t.Errorf("R's subagents = %+v, want %+v", got.Items[0].Subagents, want)
	}
	if got.SubagentsParentUnknown == nil || got.SubagentsParentUnknown.Count != 0 {
		t.Errorf("unplaced = %+v, want an empty sum", got.SubagentsParentUnknown)
	}
	v := got.Items[1]
	if v.StartedAt != nil || v.Alive == nil || *v.Alive || v.Ended == nil || v.Ended.How != "released" || v.Subagents != nil ||
		v.CostUnknown == nil || v.CostUnknown.Reason != ReasonNoSpans || v.ClaimedAt == nil || !v.ClaimedAt.Equal(at(2)) || got.Items[0].ClaimedAt != nil {
		t.Errorf("reviewer = %+v, want a released agent with no spans, its figures unknown beside no_spans", v)
	}
	if calls := got.Items[0].LongestToolCalls; len(calls) != 1 || calls[0].CallID != "r1" || calls[0].Tool != "task" ||
		len(v.LongestToolCalls) != 0 || v.LongestToolCalls == nil {
		t.Errorf("longest calls R %+v, V %+v; want R's task call and an empty list for V", calls, v.LongestToolCalls)
	}
	if got.Items[0].Cost == nil || got.Items[0].Cost.Calls != 0 {
		t.Errorf("R's cost = %+v, want a known zero-call cost", got.Items[0].Cost)
	}
	if got.Issue != (IssueRef{Key: "ACME-1", Title: "Build it"}) || got.BucketMs != 60*60000 || got.Buckets != 24 {
		t.Errorf("issue %+v, bucket %d x %d", got.Issue, got.BucketMs, got.Buckets)
	}
}

func TestASessionTheViewerMayNotKnowIsReadAsIfItDidNotExist(t *testing.T) {
	without := func(hidden string) (*fakeSpans, fakeRecord) {
		spans, record := nestedIssue()
		record.ties = slices.DeleteFunc(record.ties, func(tie RecordTie) bool { return tie.SessionID == hidden })
		return sourceOf(slices.DeleteFunc(spans.spans, func(s Span) bool { return s.SessionID == hidden })...), record
	}
	hiding := func(hidden string) (*fakeSpans, fakeRecord) {
		spans, record := nestedIssue()
		record.hidden = map[string]bool{hidden: true}
		return spans, record
	}
	keepOne := func(context.Context) (activity.Scope, error) {
		return activity.Scope{Project: "ACME", Issues: []string{"ACME-1"}}, nil
	}
	reads := map[string]func(*fakeSpans, fakeRecord) Read{
		"spans read": func(spans *fakeSpans, record fakeRecord) Read { return readOf(spans, record) },
		"no store":   func(_ *fakeSpans, record fakeRecord) Read { return readOf(nil, record) },
		"store refuses": func(spans *fakeSpans, record fakeRecord) Read {
			spans.issueErr = errStore
			return readOf(spans, record)
		},
		"scope shrinks": func(spans *fakeSpans, record fakeRecord) Read {
			read := readOf(spans, record, "ACME-1", "ACME-2")
			read.Recheck = keepOne
			return read
		},
		"hidden once the scope shrinks": func(spans *fakeSpans, record fakeRecord) Read {
			hidden := record.hidden
			record.hidden, record.hiddenIn = nil, func(scope activity.Scope) map[string]bool {
				if len(scope.Issues) == 1 {
					return hidden
				}
				return nil
			}
			read := readOf(spans, record, "ACME-1", "ACME-2")
			read.Recheck = keepOne
			return read
		},
		"hidden once the scope shrinks, no store": func(_ *fakeSpans, record fakeRecord) Read {
			hidden := record.hidden
			record.hidden, record.hiddenIn = nil, func(scope activity.Scope) map[string]bool {
				if len(scope.Issues) == 1 {
					return hidden
				}
				return nil
			}
			read := readOf(nil, record, "ACME-1", "ACME-2")
			read.Recheck = keepOne
			return read
		},
	}
	ctx := context.Background()
	for name, readWith := range reads {
		for _, hidden := range []string{"R", "V", "A", "B"} {
			got, err := IssueAgents(ctx, readWith(hiding(hidden)), "ACME-1", "")
			if err != nil {
				t.Fatal(err)
			}
			want, err := IssueAgents(ctx, readWith(without(hidden)), "ACME-1", "")
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s: the issue read with %s hidden = %+v, want the read of a record and store without %s: %+v", name, hidden, got, hidden, want)
			}
			for _, session := range []string{"R", "A", "B"} {
				got, gotErr := Session(ctx, readWith(hiding(hidden)), session)
				want, wantErr := Session(ctx, readWith(without(hidden)), session)
				if session == hidden {
					if !errors.Is(gotErr, ErrSessionNotFound) {
						t.Errorf("%s: the read of hidden %s: %v, want ErrSessionNotFound", name, session, gotErr)
					}
					continue
				}
				if !reflect.DeepEqual(got, want) || !errors.Is(gotErr, wantErr) {
					t.Errorf("%s: the read of %s with %s hidden = %+v (%v), want the read without %s: %+v (%v)", name, session, hidden, got, gotErr, hidden, want, wantErr)
				}
			}
		}
	}
	got, err := IssueAgents(ctx, readOf(hiding("R")), "ACME-1", "")
	if err != nil || len(got.Items) != 1 || got.Items[0].SessionID != "V" || got.SubagentsParentUnknown == nil || got.SubagentsParentUnknown.Count != 2 {
		t.Errorf("the issue read with R hidden = %+v (%v), want V alone and R's two subagents with no parent", got, err)
	}
}

func TestAHiddenSessionCountsNowhereInTheCapOnSessions(t *testing.T) {
	var spans []Span
	for i := range MaxSpanSessions {
		spans = append(spans, span(fmt.Sprintf("S%04d", i), fmt.Sprintf("s%04d", i), SpanTool, "bash", 0, 1))
	}
	hiding := acme
	hiding.hidden = map[string]bool{"H": true}
	ctx := context.Background()
	got, err := IssueAgents(ctx, readOf(sourceOf(append(slices.Clone(spans), span("H", "h", SpanTool, "bash", 0, 1))...), hiding), "ACME-1", "")
	if err != nil {
		t.Fatal(err)
	}
	want, err := IssueAgents(ctx, readOf(sourceOf(spans...), acme), "ACME-1", "")
	if err != nil {
		t.Fatal(err)
	}
	if got.SpansUnknown != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("with %d sessions the viewer may know and one it may not, the read says %+v, want the read without the hidden one (%d agents)", MaxSpanSessions, got.SpansUnknown, len(want.Items))
	}
}

func TestIssueAgentsKeepTheRoleAsked(t *testing.T) {
	spans, record := nestedIssue()
	got, err := IssueAgents(context.Background(), readOf(spans, record), "ACME-1", "reviewer")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Items) != 1 || got.Items[0].SessionID != "V" {
		t.Errorf("reviewers = %+v, want V alone", got.Items)
	}
	got, err = IssueAgents(context.Background(), readOf(spans, record), "ACME-1", "architect")
	if err != nil || len(got.Items) != 0 {
		t.Errorf("architects = %+v (%v), want none", got.Items, err)
	}
}

func TestIssueAgentsRefuseAnIssueOutOfTheScope(t *testing.T) {
	spans, record := nestedIssue()
	if _, err := IssueAgents(context.Background(), readOf(spans, record), "ACME-2", ""); !errors.Is(err, ErrIssueNotFound) {
		t.Errorf("an issue out of the scope: %v, want ErrIssueNotFound", err)
	}
	read := readOf(spans, record)
	read.Recheck = func(context.Context) (activity.Scope, error) { return activity.Scope{Project: "ACME"}, nil }
	if _, err := IssueAgents(context.Background(), read, "ACME-1", ""); !errors.Is(err, ErrIssueNotFound) {
		t.Errorf("an issue lost at the recheck: %v, want ErrIssueNotFound", err)
	}
}

func TestAReadOfMoreSessionsOrSpansThanOneAnswerHoldsLeavesTheFiguresUnknown(t *testing.T) {
	record := acme
	record.ties = []RecordTie{{Issue: "ACME-1", SessionID: "S", Role: "implementer"}}
	many := &fakeSpans{}
	for i := range MaxSpanSessions + 1 {
		many.issues = append(many.issues, IssueSpanSession{Issue: "ACME-1", SessionID: fmt.Sprintf("s%05d", i)})
	}
	agents, err := IssueAgents(context.Background(), readOf(many, record), "ACME-1", "")
	if err != nil {
		t.Fatal(err)
	}
	if agents.SpansUnknown == nil || agents.SpansUnknown.Reason != ReasonSpansTooMany || len(many.spanReads) != 0 {
		t.Errorf("spans unknown %+v after %d reads, want too_many_spans before any read", agents.SpansUnknown, len(many.spanReads))
	}
	long := &fakeSpans{}
	for i := range MaxSpans + 1 {
		long.spans = append(long.spans, span("S", fmt.Sprintf("t%06d", i), SpanTool, "bash", 1, 2))
	}
	long.issues = issueRows(long.spans)
	d, err := Session(context.Background(), readOf(long, record), "S")
	if err != nil {
		t.Fatal(err)
	}
	if d.SpansUnknown == nil || d.SpansUnknown.Reason != ReasonSpansTooMany || d.TimeByPart != nil {
		t.Errorf("spans unknown %+v, time %+v; want too_many_spans and no figure", d.SpansUnknown, d.TimeByPart)
	}
}
