package activitytimeline

import (
	"cmp"
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

// IssueAgents answers GET /api/v2/issues/{key}/activity/sessions for one issue of the scope, or
// ErrIssueNotFound for an issue that is not in it. Its agents are the sessions Dispatch's record
// ties to the issue and the sessions whose spans name the issue with no agent name; role, when not
// empty, keeps the agents whose role it is. Each subagent of the issue is counted in the sum of the
// agent its chain of parents reaches, or in SubagentsParentUnknown when the chain stops at a
// subagent or at an agent that is not one of the issue's. A session the viewer may not know by name
// (activity.WithheldSessions) is read as if it did not exist: it is no agent and no subagent, and
// none of its spans is read, so a subagent whose parent it is has no parent. The reader rechecks
// the scope before it answers. A failed read of the spans leaves every figure of work unknown beside SpansUnknown; a
// failed read of the record is an error. An agent of which the store gives no span in the window has every figure of
// work null or empty beside CostUnknown and no subagent sum, as when the spans could not be read: whether an agent of
// Dispatch's record has a row depends on Dispatch's rule alone, and its row says the same whether the store could not
// be read or gave none of its spans, save the reason.
func IssueAgents(ctx context.Context, read Read, key, role string) (IssueSessions, error) {
	if !slices.Contains(read.Scope.Issues, key) {
		return IssueSessions{}, ErrIssueNotFound
	}
	ties, err := read.Record.Ties(ctx, []string{key}, nil, read.Window, read.Now)
	if err != nil {
		return IssueSessions{}, err
	}
	bucketMs, buckets := BucketOf(read.Window)
	out := IssueSessions{ObservedAt: read.Now, Window: read.Window, BucketMs: bucketMs, Buckets: buckets, Items: []IssueAgent{}}
	tiesOf := map[string][]RecordTie{}
	agents := []string{}
	for _, tie := range ties {
		if _, held := tiesOf[tie.SessionID]; !held {
			agents = append(agents, tie.SessionID)
		}
		tiesOf[tie.SessionID] = append(tiesOf[tie.SessionID], tie)
	}
	tied := agents
	var spans sessionSpans
	var unknown *activity.Unknown
	readSpans := func() error {
		var hidden map[string]bool
		var err error
		if spans, hidden, unknown, err = readIssueSpans(ctx, read, []string{key}, tied); err != nil {
			return err
		}
		agents = slices.DeleteFunc(slices.Clone(tied), func(session string) bool { return hidden[session] })
		if unknown == nil {
			for session, f := range spans.figures {
				if f.agentName == "" && f.spans > 0 && !slices.Contains(agents, session) {
					agents = append(agents, session)
				}
			}
		}
		return nil
	}
	if err := readSpans(); err != nil {
		return IssueSessions{}, err
	}
	if read.Recheck != nil {
		rechecked, err := read.Recheck(ctx)
		if err != nil {
			return IssueSessions{}, err
		}
		if !slices.Contains(rechecked.Issues, key) {
			return IssueSessions{}, ErrIssueNotFound
		}
		shrank := lost(read.Scope.Issues, rechecked.Issues)
		read.Scope = rechecked
		switch {
		case shrank && unknown == nil:
			if err := readSpans(); err != nil {
				return IssueSessions{}, err
			}
		case shrank:
			hidden, err := read.Record.Withheld(ctx, read.Scope, agents)
			if err != nil {
				return IssueSessions{}, err
			}
			agents = slices.DeleteFunc(agents, func(session string) bool { return hidden[session] })
		}
	}
	out.SpansUnknown = unknown
	refs, err := read.Record.Issues(ctx, []string{key})
	if err != nil {
		return IssueSessions{}, err
	}
	if len(refs) == 0 {
		return IssueSessions{}, ErrIssueNotFound
	}
	out.Issue = refs[0]
	titles, err := read.Record.Titles(ctx, agents)
	if err != nil {
		return IssueSessions{}, err
	}
	isAgent := map[string]bool{}
	for _, session := range agents {
		isAgent[session] = true
	}
	below := map[string][]string{}
	var unplaced []string
	if unknown == nil {
		for session, f := range spans.figures {
			if f.agentName == "" {
				continue
			}
			if top := topOf(spans.parent, session); top != session && isAgent[top] {
				below[top] = append(below[top], session)
			} else {
				unplaced = append(unplaced, session)
			}
		}
	}
	for _, session := range agents {
		f := spans.figures[session]
		item := IssueAgent{SessionID: session, Role: roleOf(tiesOf[session], f.role), Title: titleOf(titles, session),
			Activity: []SpanBucket{}, Compactions: []SessionCompaction{}, LongestToolCalls: []SessionToolCall{}}
		if role != "" && (item.Role == nil || *item.Role != role) {
			continue
		}
		item.Alive, item.AliveUnknown, item.Ended = holdOf(tiesOf[session])
		item.ClaimedAt = claimedAt(tiesOf[session])
		if unknown != nil || f.spans == 0 {
			item.CostUnknown = cmp.Or(unknown, spansNone())
			out.Items = append(out.Items, item)
			continue
		}
		item.StartedAt, item.LastEventAt, item.LastStep, item.Errors, item.TimeByPart = f.startedAt, f.lastEventAt, f.lastStep, &f.errors, &f.time
		item.Activity, item.Compactions, item.LongestToolCalls = f.activity, f.compactions, f.longest
		item.Cost, item.CostUnknown = f.cost, f.costUnknown
		sum := subagentSum(below[session], spans.figures)
		item.Subagents = &sum
		out.Items = append(out.Items, item)
	}
	slices.SortFunc(out.Items, func(a, b IssueAgent) int { return spans.order(a.SessionID, b.SessionID) })
	if unknown == nil {
		sum := subagentSum(unplaced, spans.figures)
		out.SubagentsParentUnknown = &sum
	}
	return out, nil
}
