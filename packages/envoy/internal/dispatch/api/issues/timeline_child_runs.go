package issues

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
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

// readTimelineChildRuns reads the visible runs of each child, at most timelineChildRunLimit of
// them in plan order, and each child's total.
func readTimelineChildRuns(ctx context.Context, q store.Queryer, answer *issueTimeline) (map[string]FirstStepRecords, error) {
	keys := make([]string, len(answer.ChildIssues))
	for i, child := range answer.ChildIssues {
		keys[i] = child.Key
	}
	return FirstStepRecordsOf(ctx, q, keys, answer.childPlans, timelineChildRunLimit, core.SeenProjects(ctx, nil))
}

// timelineChildrenPastTheLimit lists the children whose runs the first read did not hold whole.
func timelineChildrenPastTheLimit(read map[string]FirstStepRecords) []string {
	var past []string
	for key, held := range read {
		if held.Runs > timelineChildRunLimit {
			past = append(past, key)
		}
	}
	slices.Sort(past)
	return past
}

// readTimelineNewestChildRuns reads, for each child of past, its newest timelineChildRunLimit
// historical runs, whose attempts the database numbers over all of them, and its visible native
// runs, and keeps the newest timelineChildRunLimit of them.
func readTimelineNewestChildRuns(ctx context.Context, q store.Queryer, past []string, plans map[string]workflowstore.IssuePlans, first map[string]FirstStepRecords) (map[string]FirstStepRecords, error) {
	seen := core.SeenProjects(ctx, nil)
	nativeReader := workflowstore.NewListedNativeStepRead(plans, seen)
	counts, err := nativeReader.Counts(ctx, q, past)
	if err != nil {
		return nil, err
	}
	budgets := make(map[string]map[string]int, len(counts))
	for key, held := range counts {
		if held.Total != 0 {
			budgets[key] = held.ByTask
		}
	}
	native, err := nativeReader.Steps(ctx, q, budgets)
	if err != nil {
		return nil, err
	}
	history := make(map[string]workflowstore.IssueFirstRuns, len(past))
	for _, key := range past {
		runs, err := workflowstore.IssueNewestStepReads(ctx, q, key, timelineChildRunLimit, seen)
		if err != nil {
			return nil, err
		}
		history[key] = workflowstore.IssueFirstRuns{Steps: runs, Runs: first[key].Runs}
	}
	imported, err := nativeReader.Imported(ctx, q, history)
	if err != nil {
		return nil, err
	}
	newest := make(map[string]FirstStepRecords, len(past))
	for _, key := range past {
		runs, _ := workflowstore.OverNodes(history[key].Steps, imported[key])
		runs = append(runs, native[key]...)
		records := make([]model.StepRecord, 0, len(runs))
		for _, run := range runs {
			records = append(records, run.Record())
		}
		newest[key] = FirstStepRecords{Records: newestStepRecords(records, timelineChildRunLimit), Runs: first[key].Runs}
	}
	return newest, nil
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

func (answer *issueTimeline) setChildRuns(read map[string]FirstStepRecords) {
	var folded []timelineRun
	foldedOmitted := 0
	for i := range answer.ChildIssues {
		child := &answer.ChildIssues[i]
		held := read[child.Key]
		omitted := max(0, held.Runs-len(held.Records))
		child.OmittedRuns = &omitted
		runs := timelineRunsOf(held.Records)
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
	unended := 0
	for i, run := range runs {
		if run.StartedAt == nil {
			continue
		}
		if run.Result != nil && run.EndedAt == nil {
			unended++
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
	return spans, omitted + unended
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
