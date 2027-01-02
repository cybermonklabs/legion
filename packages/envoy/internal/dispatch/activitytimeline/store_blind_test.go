package activitytimeline

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

func blindRecord(hideH bool) fakeRecord {
	record := acme
	record.ties = []RecordTie{
		{Issue: "ACME-1", SessionID: "R", Role: "implementer", Holds: true, Claimed: true, ClaimedAt: new(at(1))},
		{Issue: "ACME-1", SessionID: "H", Role: "reviewer", Claimed: true, ClaimedAt: new(at(2))},
	}
	record.titles = map[string]string{"R": "build", "H": "review"}
	record.events = map[string][]activity.TimelineMark{"R": {{ID: "e1", At: at(3), Kind: "comment", Label: "done"}}}
	if hideH {
		record.hidden = map[string]bool{"H": true}
	}
	return record
}

func rowShape(row IssueAgent) IssueAgent {
	if row.CostUnknown != nil {
		row.CostUnknown = &activity.Unknown{Reason: "some"}
	}
	return row
}

func detailShape(detail SessionDetail) SessionDetail {
	for _, unknown := range []**activity.Unknown{&detail.SpansUnknown, &detail.CostUnknown} {
		if *unknown != nil {
			*unknown = &activity.Unknown{Reason: "some"}
		}
	}
	return detail
}

func agentRow(t *testing.T, agents IssueSessions, session string) *IssueAgent {
	t.Helper()
	var found *IssueAgent
	for i := range agents.Items {
		if agents.Items[i].SessionID == session {
			if found != nil {
				t.Fatalf("the issue read answers %s twice: %+v", session, agents.Items)
			}
			found = &agents.Items[i]
		}
	}
	return found
}

// TestARecordedSessionsRowDependsOnDispatchsRuleAlone holds the detail reads to one rule: whether a
// session of Dispatch's record has a row, and what the row says, does not depend on what the store
// shows. R and H are both tied to ACME-1 by the record, and Dispatch's rule hides H. S is a session
// only the store knows. Three stores show nothing of R or H: no reader, a store whose views or
// visibility lookup are missing (each read refused), and a store whose lookup works and lists S
// alone. In each of the three, R's row in the issue read and R's own detail are the same, save the
// reason beside the figures, with every figure of work null or empty and no subagent sum, and H has
// no row, no count and a detail that is not found. The control store lists spans of R and of H,
// where H's span names R's as its parent: R's figures are then known and differ, H still has no row
// and counts nowhere, and with Dispatch's rule no longer hiding H, H counts under R, so the checks
// see both a figure and a count when there is one.
func TestARecordedSessionsRowDependsOnDispatchsRuleAlone(t *testing.T) {
	ctx := context.Background()
	other := span("S", "s1", SpanTool, "bash", 0, 5)
	shown := span("R", "r1", SpanTool, "task", 10, 40)
	hiddenSub := sub(span("H", "h1", SpanAgent, "scout", 12, 20), "scout", "r1")
	blind := []struct {
		name  string
		store func() *fakeSpans
	}{
		{"no reader", func() *fakeSpans { return nil }},
		{"views or lookup missing", func() *fakeSpans { return &fakeSpans{err: errStore, issueErr: errStore} }},
		{"lookup lists another session alone", func() *fakeSpans { return sourceOf(other) }},
	}
	var wantRow IssueAgent
	var wantDetail SessionDetail
	for i, store := range blind {
		read := readOf(store.store(), blindRecord(true))
		agents, err := IssueAgents(ctx, read, "ACME-1", "")
		if err != nil {
			t.Fatalf("%s: the issue read: %v", store.name, err)
		}
		r := agentRow(t, agents, "R")
		if r == nil {
			t.Fatalf("%s: the issue read answers no row of R, which Dispatch's record ties to the issue: %+v", store.name, agents.Items)
		}
		if r.CostUnknown == nil || r.Cost != nil || r.TimeByPart != nil || r.StartedAt != nil || r.LastStep != nil || r.Errors != nil ||
			r.Subagents != nil || len(r.Activity) != 0 || len(r.Compactions) != 0 || len(r.LongestToolCalls) != 0 {
			t.Errorf("%s: R's row %+v, want every figure of work null or empty beside cost_unknown and no subagent sum", store.name, *r)
		}
		if h := agentRow(t, agents, "H"); h != nil {
			t.Errorf("%s: the issue read answers a row of H, which Dispatch's rule hides: %+v", store.name, *h)
		}
		if sum := agents.SubagentsParentUnknown; sum != nil && sum.Count != 0 {
			t.Errorf("%s: the issue read counts %d subagents with no parent, want none: %+v", store.name, sum.Count, *sum)
		}
		detail, err := Session(ctx, read, "R")
		if err != nil {
			t.Fatalf("%s: the detail of R: %v", store.name, err)
		}
		if detail.SpansUnknown == nil || detail.CostUnknown == nil || detail.AgentName != nil || detail.TimeByPart != nil ||
			detail.StartedAt != nil || detail.Cost != nil || len(detail.Subagents) != 0 || len(detail.Activity) != 0 {
			t.Errorf("%s: R's detail %+v, want spans_unknown and cost_unknown set and no figure of work", store.name, detail)
		}
		if detail.Title == nil || *detail.Title != "build" || len(detail.Events) != 1 || detail.Alive == nil || !*detail.Alive {
			t.Errorf("%s: R's detail %+v, want its title, its event and alive from Dispatch's record", store.name, detail)
		}
		if _, err := Session(ctx, read, "H"); !errors.Is(err, ErrSessionNotFound) {
			t.Errorf("%s: the detail of H, which Dispatch's rule hides: %v, want ErrSessionNotFound", store.name, err)
		}
		row, d := rowShape(*r), detailShape(detail)
		if i == 0 {
			wantRow, wantDetail = row, d
			continue
		}
		if !reflect.DeepEqual(row, wantRow) {
			t.Errorf("R's row with %s = %+v, want the row with %s: %+v", store.name, row, blind[0].name, wantRow)
		}
		if !reflect.DeepEqual(d, wantDetail) {
			t.Errorf("R's detail with %s = %+v, want the detail with %s: %+v", store.name, d, blind[0].name, wantDetail)
		}
	}

	control := func(hideH bool) (IssueSessions, Read) {
		t.Helper()
		read := readOf(sourceOf(other, shown, hiddenSub), blindRecord(hideH))
		agents, err := IssueAgents(ctx, read, "ACME-1", "")
		if err != nil {
			t.Fatal(err)
		}
		return agents, read
	}
	agents, read := control(true)
	r := agentRow(t, agents, "R")
	if r == nil || r.TimeByPart == nil || r.Subagents == nil || r.Subagents.Count != 0 || r.CostUnknown == nil && r.Cost == nil {
		t.Fatalf("control: with R's span listed, R's row = %+v, want its figures known and no subagent under it", r)
	}
	if h := agentRow(t, agents, "H"); h != nil || agents.SubagentsParentUnknown == nil || agents.SubagentsParentUnknown.Count != 0 {
		t.Errorf("control: with H's span listed, H's row %+v and the unplaced sum %+v, want no row and no count of H", h, agents.SubagentsParentUnknown)
	}
	if reflect.DeepEqual(rowShape(*r), wantRow) {
		t.Errorf("control: R's row with its span listed equals the row with no store: the check cannot tell a figure from none")
	}
	if _, err := Session(ctx, read, "H"); !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("control: the detail of H with its span listed: %v, want ErrSessionNotFound", err)
	}
	var ids []string
	for _, item := range agents.Items {
		ids = append(ids, item.SessionID)
	}
	if !slices.Contains(ids, "S") {
		t.Errorf("control: the issue read answers %v, want S, whose spans name the issue, among them", ids)
	}
	seen, _ := control(false)
	if r := agentRow(t, seen, "R"); r == nil || r.Subagents == nil || r.Subagents.Count != 1 {
		t.Errorf("control: with Dispatch's rule no longer hiding H, R's row = %+v, want H counted under R", r)
	}
}
