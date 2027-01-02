package activitytimeline

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

func readOf(spans *fakeSpans, record fakeRecord, issues ...string) Read {
	if len(issues) == 0 {
		issues = []string{"ACME-1"}
	}
	read := Read{Window: day, Scope: activity.Scope{Project: "ACME", Issues: issues}, Now: t0.Add(24 * time.Hour), Record: record}
	if spans != nil {
		read.Spans = spans
	}
	return read
}

func issueRows(spans []Span) []IssueSpanSession {
	seen := map[string]bool{}
	var rows []IssueSpanSession
	for _, s := range spans {
		if !seen[s.SessionID] && s.Issue != "" {
			seen[s.SessionID] = true
			rows = append(rows, IssueSpanSession{Issue: s.Issue, SessionID: s.SessionID, AgentName: s.AgentName})
		}
	}
	return rows
}

func sourceOf(spans ...Span) *fakeSpans {
	return &fakeSpans{spans: spans, issues: issueRows(spans)}
}

var acme = fakeRecord{issues: map[string]string{"ACME-1": "Build it", "ACME-2": "Other"}}

func subagentIDs(d SessionDetail) map[string]string {
	out := map[string]string{}
	for _, s := range d.Subagents {
		out[s.SessionID] = s.ParentSessionID
	}
	return out
}

func TestAParentIsTheSessionOfTheSpanTheSubagentsFirstSpanNames(t *testing.T) {
	root := []Span{span("R", "r1", SpanTool, "task", 0, 30), span("R", "r2", SpanModel, "claude", 30, 31)}
	scoutFirst := sub(span("C", "c1", SpanAgent, "scout", 1, 29), "scout", "r1")
	scoutLater := sub(span("C", "c2", SpanTool, "read", 2, 3), "scout", "zz")
	helper := sub(span("H", "h1", SpanAgent, "helper", 4, 5), "helper", "c2")
	d, err := Session(context.Background(), readOf(sourceOf(append(root, scoutFirst, scoutLater, helper)...), acme), "R")
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"C": "R", "H": "C"}; !reflect.DeepEqual(subagentIDs(d), want) {
		t.Errorf("subagents = %v, want %v", subagentIDs(d), want)
	}
	if d.ParentSessionID != nil {
		t.Errorf("root parent = %q, want none", *d.ParentSessionID)
	}
	child, err := Session(context.Background(), readOf(sourceOf(append(root, scoutFirst, scoutLater, helper)...), acme), "H")
	if err != nil {
		t.Fatal(err)
	}
	if child.ParentSessionID == nil || *child.ParentSessionID != "C" || child.AgentName == nil || *child.AgentName != "helper" {
		t.Errorf("helper parent %v, agent %v; want C and helper", child.ParentSessionID, child.AgentName)
	}
}

func TestASubagentIsActiveInEachBucketThatOneOfItsSpansTouches(t *testing.T) {
	root := span("R", "r1", SpanTool, "task", 0, 200)
	run := sub(span("C", "c1", SpanAgent, "scout", 90, 150), "scout", "r1")
	d, err := Session(context.Background(), readOf(sourceOf(root, run), acme), "R")
	if err != nil || len(d.Subagents) != 1 {
		t.Fatalf("subagents = %+v (%v), want C", d.Subagents, err)
	}
	if got := d.Subagents[0].ActiveBuckets; !reflect.DeepEqual(got, []int{1, 2}) {
		t.Errorf("C's active buckets = %v, want [1 2]: its run span alone touches the hours from 90 to 150 minutes", got)
	}
	issue, err := IssueAgents(context.Background(), readOf(sourceOf(root, run), acme), "ACME-1", "")
	if err != nil || len(issue.Items) != 1 || issue.Items[0].Subagents == nil {
		t.Fatalf("issue agents = %+v (%v), want R with its subagents", issue.Items, err)
	}
	var counted []int
	for _, bucket := range issue.Items[0].Subagents.Activity {
		counted = append(counted, bucket.Bucket)
	}
	if !reflect.DeepEqual(counted, d.Subagents[0].ActiveBuckets) {
		t.Errorf("the issue read counts C in buckets %v, the session read %v: want the same", counted, d.Subagents[0].ActiveBuckets)
	}
}

func TestALinkFromARootToAChildMakesNoParent(t *testing.T) {
	root := []Span{span("R", "r1", SpanTool, "task", 0, 30), span("R", "r2", SpanModel, "claude", 30, 31)}
	root[1].ParentSpanID = "c1"
	child := []Span{sub(span("C", "c1", SpanAgent, "scout", 1, 29), "scout", ""), sub(span("C", "c2", SpanTool, "read", 2, 3), "scout", "r1")}
	read := readOf(sourceOf(append(root, child...)...), acme)
	d, err := Session(context.Background(), read, "R")
	if err != nil {
		t.Fatal(err)
	}
	if d.ParentSessionID != nil || len(d.Subagents) != 0 {
		t.Errorf("root parent %v, subagents %v; want a root with no subagent", d.ParentSessionID, subagentIDs(d))
	}
	c, err := Session(context.Background(), read, "C")
	if err != nil {
		t.Fatal(err)
	}
	if c.ParentSessionID != nil {
		t.Errorf("child parent = %q, want none: its first span names no parent", *c.ParentSessionID)
	}
	agents, err := IssueAgents(context.Background(), read, "ACME-1", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(agents.Items) != 1 || agents.Items[0].Subagents == nil || agents.Items[0].Subagents.Count != 0 || agents.SubagentsParentUnknown == nil || agents.SubagentsParentUnknown.Count != 1 {
		t.Errorf("issue agents %+v, unplaced %+v; want R alone with C unplaced", agents.Items, agents.SubagentsParentUnknown)
	}
}

func TestACycleOfParentsPlacesNone(t *testing.T) {
	spans := []Span{
		span("R", "r1", SpanTool, "task", 0, 30),
		sub(span("X", "x1", SpanAgent, "scout", 1, 2), "scout", "y1"),
		sub(span("Y", "y1", SpanAgent, "scout", 3, 4), "scout", "x1"),
		sub(span("Z", "z1", SpanAgent, "scout", 5, 6), "scout", "y1"),
	}
	parent := resolveParents(spansBySession(latestSpans(spans, at(100))), map[string]bool{"X": true, "Y": true, "Z": true})
	if want := map[string]string{"Z": "Y"}; !reflect.DeepEqual(parent, want) {
		t.Errorf("parents = %v, want %v: the cycle X-Y places neither", parent, want)
	}
	agents, err := IssueAgents(context.Background(), readOf(sourceOf(spans...), acme), "ACME-1", "")
	if err != nil {
		t.Fatal(err)
	}
	if agents.SubagentsParentUnknown == nil || agents.SubagentsParentUnknown.Count != 3 {
		t.Errorf("unplaced %+v, want X, Y and Z", agents.SubagentsParentUnknown)
	}
}

func TestAnAgentOfLegionHasNoParentAndSpansWithNoSessionAreDropped(t *testing.T) {
	spans := []Span{
		span("R", "r1", SpanTool, "task", 0, 30),
		func() Span { s := span("A", "a1", SpanTool, "bash", 1, 2); s.ParentSpanID = "r1"; return s }(),
		sub(span(" ", "n1", SpanTool, "bash", 0, 600), "scout", "r1"),
	}
	d, err := Session(context.Background(), readOf(sourceOf(spans...), acme), "R")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Subagents) != 0 || d.TimeByPart == nil || d.TimeByPart.SpanMs != 30*60000 {
		t.Errorf("subagents %v, time %+v; want none and 30 minutes", subagentIDs(d), d.TimeByPart)
	}
}

func TestWithNoSpanReaderARecordedSessionAnswersItsRecordAndAnUnknownSessionIsNotFound(t *testing.T) {
	record := acme
	record.ties = []RecordTie{{Issue: "ACME-1", SessionID: "S", Role: "implementer", Holds: true, Claimed: true, ClaimedAt: new(at(1))}}
	record.titles = map[string]string{"S": "build"}
	record.events = map[string][]activity.TimelineMark{"S": {{ID: "e1", At: at(3), Kind: "comment", Label: "done"}}}
	d, err := Session(context.Background(), readOf(nil, record), "S")
	if err != nil {
		t.Fatal(err)
	}
	if d.SpansUnknown == nil || d.SpansUnknown.Reason != ReasonSpansNotConfigured || d.TimeByPart != nil || d.StartedAt != nil || d.Cost != nil ||
		d.AgentName != nil {
		t.Errorf("spans unknown %+v, time %+v, started %v, cost %+v, agent %v; want not_configured and no figure", d.SpansUnknown, d.TimeByPart,
			d.StartedAt, d.Cost, d.AgentName)
	}
	if d.Alive == nil || !*d.Alive || d.Role == nil || *d.Role != "implementer" || d.Title == nil || *d.Title != "build" ||
		d.ClaimedAt == nil || !d.ClaimedAt.Equal(at(1)) {
		t.Errorf("alive %v, role %v, title %v, claimed %v", d.Alive, d.Role, d.Title, d.ClaimedAt)
	}
	if len(d.Events) != 1 || d.Events[0].Author == nil || *d.Events[0].Author != "implementer" || d.Events[0].AuthorKind == nil || *d.Events[0].AuthorKind != "agent" {
		t.Errorf("events = %+v, want one written by the implementer", d.Events)
	}
	if want := []IssueRef{{Key: "ACME-1", Title: "Build it"}}; !reflect.DeepEqual(d.Issues, want) {
		t.Errorf("issues = %+v, want %+v", d.Issues, want)
	}
	if _, err := Session(context.Background(), readOf(nil, record), "nobody"); !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("unknown session: %v, want ErrSessionNotFound", err)
	}
	agents, err := IssueAgents(context.Background(), readOf(nil, record), "ACME-1", "")
	if err != nil {
		t.Fatal(err)
	}
	if agents.SpansUnknown == nil || len(agents.Items) != 1 || agents.Items[0].TimeByPart != nil || agents.Items[0].Subagents != nil ||
		agents.SubagentsParentUnknown != nil {
		t.Errorf("issue agents with no reader = %+v", agents)
	}
}

func TestARefusedSpanReadLeavesTheFiguresUnknown(t *testing.T) {
	record := acme
	record.ties = []RecordTie{{Issue: "ACME-1", SessionID: "S", Claimed: true}}
	d, err := Session(context.Background(), readOf(&fakeSpans{err: errStore}, record), "S")
	if err != nil {
		t.Fatal(err)
	}
	if d.SpansUnknown == nil || d.SpansUnknown.Reason != ReasonSpansRefused || d.CostUnknown == nil {
		t.Errorf("spans unknown %+v, cost unknown %+v; want store_refused on both", d.SpansUnknown, d.CostUnknown)
	}
	record.err = errStore
	if _, err := Session(context.Background(), readOf(sourceOf(), record), "S"); !errors.Is(err, errStore) {
		t.Errorf("a refused record read answered %v, want the error", err)
	}
}

func TestWorkOnAnIssueOutOfTheScopeCountsForNothing(t *testing.T) {
	hidden := span("R", "r2", SpanTool, "bash", 10, 20)
	hidden.Issue = "ACME-2"
	helper := sub(span("X", "x1", SpanAgent, "helper", 11, 19), "helper", "r2")
	helper.Issue = "ACME-2"
	source := sourceOf(span("R", "r1", SpanTool, "task", 0, 5), hidden, helper)
	d, err := Session(context.Background(), readOf(source, acme), "R")
	if err != nil {
		t.Fatal(err)
	}
	if d.TimeByPart == nil || d.TimeByPart.ToolMs != 5*60000 || len(d.Subagents) != 0 || len(d.LongestToolCalls) != 1 {
		t.Errorf("time %+v, subagents %+v, longest %+v; want the 5 minutes on ACME-1 alone and no subagent", d.TimeByPart, d.Subagents, d.LongestToolCalls)
	}
	for _, issues := range source.issueReads {
		if slices.Contains(issues, "ACME-2") {
			t.Errorf("the spans of issues %v were read, want none of ACME-2", issues)
		}
	}
}

func TestReachStaysInsideTheScope(t *testing.T) {
	other := span("O", "o1", SpanTool, "bash", 0, 5)
	other.Issue = "ACME-2"
	if _, err := Session(context.Background(), readOf(sourceOf(other), acme), "O"); !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("a session whose spans name only an issue out of the scope: %v, want ErrSessionNotFound", err)
	}
	d, err := Session(context.Background(), readOf(sourceOf(other), acme, "ACME-1", "ACME-2"), "O")
	if err != nil || len(d.Issues) != 1 || d.Issues[0].Key != "ACME-2" {
		t.Errorf("in scope: %+v, %v; want ACME-2", d.Issues, err)
	}
	read := readOf(sourceOf(span("S", "s1", SpanTool, "bash", 0, 5)), acme)
	read.Recheck = func(context.Context) (activity.Scope, error) { return activity.Scope{Project: "ACME"}, nil }
	if _, err := Session(context.Background(), read, "S"); !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("an issue lost at the recheck: %v, want ErrSessionNotFound", err)
	}
	read.Recheck = func(context.Context) (activity.Scope, error) { return activity.Scope{}, activity.ErrOutOfReach }
	if _, err := Session(context.Background(), read, "S"); !errors.Is(err, activity.ErrOutOfReach) {
		t.Errorf("a project lost at the recheck: %v, want ErrOutOfReach", err)
	}
}

func TestHoldOf(t *testing.T) {
	ended := func(how string, minute float64) *SessionEnd { return &SessionEnd{How: how, At: at(minute)} }
	for _, tc := range []struct {
		name    string
		ties    []RecordTie
		alive   *bool
		reason  string
		endedAt *SessionEnd
	}{
		{"holds one", []RecordTie{{Claimed: true, Ended: ended("released", 5)}, {Holds: true}}, new(true), "", nil},
		{"released after two claims", []RecordTie{{Claimed: true, Ended: ended("released", 5)}, {Claimed: true, Ended: ended("closed", 9)}}, new(false), "", ended("closed", 9)},
		{"claimed with no end read", []RecordTie{{Claimed: true}}, new(false), "", nil},
		{"never claimed", []RecordTie{{Role: "reviewer"}}, nil, ReasonNoHold, nil},
		{"no tie", nil, nil, ReasonNoHold, nil},
	} {
		alive, unknown, end := holdOf(tc.ties)
		if !reflect.DeepEqual(alive, tc.alive) || !reflect.DeepEqual(end, tc.endedAt) || (unknown == nil) != (tc.reason == "") || (unknown != nil && unknown.Reason != tc.reason) {
			t.Errorf("%s: alive %v, unknown %+v, ended %+v; want %v, %q, %+v", tc.name, alive, unknown, end, tc.alive, tc.reason, tc.endedAt)
		}
	}
}

func TestClaimedAtIsTheNewestClaim(t *testing.T) {
	ties := []RecordTie{{ClaimedAt: new(at(5))}, {ClaimedAt: new(at(9))}, {Role: "reviewer"}}
	if got := claimedAt(ties); got == nil || !got.Equal(at(9)) {
		t.Errorf("claimed at %v, want %v", got, at(9))
	}
	if got := claimedAt([]RecordTie{{Role: "reviewer"}}); got != nil {
		t.Errorf("claimed at %v with no claim, want none", got)
	}
}

func TestTheRecordRoleWinsOverTheSpansRole(t *testing.T) {
	record := acme
	record.ties = []RecordTie{{Issue: "ACME-1", SessionID: "S", Role: "reviewer"}}
	d, err := Session(context.Background(), readOf(sourceOf(span("S", "s1", SpanTool, "bash", 0, 5)), record), "S")
	if err != nil {
		t.Fatal(err)
	}
	if d.Role == nil || *d.Role != "reviewer" {
		t.Errorf("role = %v, want reviewer over the spans' implementer", d.Role)
	}
	d, err = Session(context.Background(), readOf(sourceOf(span("S", "s1", SpanTool, "bash", 0, 5)), acme), "S")
	if err != nil || d.Role == nil || *d.Role != "implementer" {
		t.Errorf("role with no record role = %v (%v), want implementer", d.Role, err)
	}
}
