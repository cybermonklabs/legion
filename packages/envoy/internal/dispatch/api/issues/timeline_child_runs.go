package issues

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	timelineChildRunLimit   = 200
	timelineFoldedSpanLimit = 2000
)

type timelineAgentSpan struct {
	Role string     `json:"role" enum:"plan,implement,test,review,accept,merge"`
	From time.Time  `json:"from"`
	To   *time.Time `json:"to" required:"true" description:"null while a run of the span is open"`
}

func timelineChildStarted(child timelineChildIssue) bool {
	if child.ClosedAt != nil {
		return false
	}
	switch child.Status {
	case "done", "triage", "icebox", "backlog", "todo":
		return false
	}
	return true
}

func readTimelineChildRuns(ctx context.Context, q store.Queryer, answer *issueTimeline) (map[string]firstStepRecords, error) {
	keys := make([]string, len(answer.ChildIssues))
	for i, child := range answer.ChildIssues {
		keys[i] = child.Key
	}
	return firstStepRecordsOf(ctx, q, keys, answer.childPlans, timelineChildRunLimit, core.SeenProjects(ctx, nil))
}

func (answer *issueTimeline) setChildRuns(read map[string]firstStepRecords) {
	var folded []timelineRun
	for i := range answer.ChildIssues {
		child := &answer.ChildIssues[i]
		runs := timelineRunsOf(read[child.Key].records)
		if !timelineChildStarted(*child) {
			folded = append(folded, runs...)
			continue
		}
		slices.SortStableFunc(runs, timelineStarts)
		child.Runs = append([]timelineRun{}, runs...)
	}
	answer.FoldedAgentSpans, answer.OmittedAgentSpans = timelineFoldedSpans(folded, timelineFoldedSpanLimit)
}

func timelineFoldedSpans(runs []timelineRun, limit int) ([]timelineAgentSpan, int) {
	type spanGroup struct {
		agent, role string
		alone       int
	}
	groups := map[spanGroup][]timelineAgentSpan{}
	for i, run := range runs {
		if run.StartedAt == nil {
			continue
		}
		key := spanGroup{agent: cmp.Or(run.SessionID, run.Agent), role: run.Role}
		if key.agent == "" {
			key.alone = i + 1
		}
		groups[key] = append(groups[key], timelineAgentSpan{Role: run.Role, From: *run.StartedAt, To: run.EndedAt})
	}
	spans := []timelineAgentSpan{}
	for _, group := range groups {
		slices.SortFunc(group, func(a, b timelineAgentSpan) int { return a.From.Compare(b.From) })
		joined := group[0]
		for _, next := range group[1:] {
			if joined.To != nil && next.From.After(*joined.To) {
				spans = append(spans, joined)
				joined = next
				continue
			}
			if joined.To != nil && (next.To == nil || next.To.After(*joined.To)) {
				joined.To = next.To
			}
		}
		spans = append(spans, joined)
	}
	slices.SortFunc(spans, compareTimelineAgentSpans)
	omitted := max(len(spans)-limit, 0)
	spans = spans[omitted:]
	return spans, omitted
}

func compareTimelineAgentSpans(a, b timelineAgentSpan) int {
	if order := a.From.Compare(b.From); order != 0 {
		return order
	}
	switch {
	case a.To == nil && b.To != nil:
		return 1
	case a.To != nil && b.To == nil:
		return -1
	case a.To != nil && b.To != nil:
		if order := a.To.Compare(*b.To); order != 0 {
			return order
		}
	}
	return cmp.Compare(a.Role, b.Role)
}
