package issues

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

// readTimelineChildRuns reads the visible runs of each child and keeps its newest
// timelineChildRunLimit. The bounded read, in plan order, answers each child's total; a child past
// the limit is read whole a second time, so that its newest runs keep the attempts that its earlier
// runs give them.
func readTimelineChildRuns(ctx context.Context, q store.Queryer, answer *issueTimeline) (map[string]firstStepRecords, error) {
	keys := make([]string, len(answer.ChildIssues))
	for i, child := range answer.ChildIssues {
		keys[i] = child.Key
	}
	seen := core.SeenProjects(ctx, nil)
	read, err := firstStepRecordsOf(ctx, q, keys, answer.childPlans, timelineChildRunLimit, seen)
	if err != nil {
		return nil, err
	}
	var past []string
	most := 0
	for _, key := range keys {
		if runs := read[key].runs; runs > timelineChildRunLimit {
			past, most = append(past, key), max(most, runs)
		}
	}
	if len(past) == 0 {
		return read, nil
	}
	whole, err := firstStepRecordsOf(ctx, q, past, answer.childPlans, most, seen)
	if err != nil {
		return nil, err
	}
	for _, key := range past {
		held := whole[key]
		read[key] = firstStepRecords{records: newestStepRecords(held.records, timelineChildRunLimit), runs: held.runs}
	}
	return read, nil
}

// newestStepRecords keeps the limit records that started last, in the order records holds them. A
// record with no start counts as the oldest.
func newestStepRecords(records []model.StepRecord, limit int) []model.StepRecord {
	if len(records) <= limit {
		return records
	}
	start := func(i int) time.Time {
		if at := records[i].StartedAt; at != nil {
			return *at
		}
		return time.Time{}
	}
	order := make([]int, len(records))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return start(b).Compare(start(a)) })
	kept := order[:limit]
	slices.Sort(kept)
	newest := make([]model.StepRecord, len(kept))
	for i, index := range kept {
		newest[i] = records[index]
	}
	return newest
}

func (answer *issueTimeline) setChildRuns(read map[string]firstStepRecords) {
	var folded []timelineRun
	foldedOmitted := 0
	for i := range answer.ChildIssues {
		child := &answer.ChildIssues[i]
		held := read[child.Key]
		omitted := max(0, held.runs-len(held.records))
		child.OmittedRuns = &omitted
		runs := timelineRunsOf(held.records)
		if !timelineChildStarted(*child) {
			folded = append(folded, runs...)
			foldedOmitted += omitted
			continue
		}
		slices.SortStableFunc(runs, timelineStarts)
		child.Runs = append([]timelineRun{}, runs...)
	}
	var older int
	answer.FoldedAgentSpans, older = timelineFoldedSpans(folded, timelineFoldedSpanLimit)
	answer.OmittedAgentSpans = older + foldedOmitted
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
