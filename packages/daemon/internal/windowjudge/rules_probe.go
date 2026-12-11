package windowjudge

import (
	"context"
	"errors"
	"fmt"
	"time"

	bridge "github.com/sjawhar/envoy/mergewindowreplay"
)

// ProbeRank decides which features of the one rank (R1, R19) the evaluator the bridge runs has, by
// judging small synthetic snapshots through bridge.Prepare (queue cap 0) and Judge (probeRank), the
// way the model's runtime probe asks the base (model_replay_test.go, rankProbe), but through the
// bridge's verdicts and never through CompareRank. The replay calls it once, before its first
// moment, and passes its answer as each RuleInput's Base.
func ProbeRank(ctx context.Context) (RankBase, error) {
	return probeRank(func(in bridge.SnapshotInput, answers bridge.Answers) (bridge.Evaluation, error) {
		if err := ctx.Err(); err != nil {
			return bridge.Evaluation{}, err
		}
		prepared, err := bridge.Prepare(in, 0, probeNow)
		if err != nil {
			return bridge.Evaluation{}, err
		}
		return prepared.ProveCarry(bridge.CarryLookups{}).Judge(answers), nil
	})
}

// probeNow is the moment the probe's snapshots are read and judged at.
var probeNow = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

// probeIssue is the issue of one pull request of a probe: its key, project, board rank and
// resolved priority.
type probeIssue struct {
	key, project, board string
	priority            *int
}

// probeRank decides each feature from the verdicts evaluate gives two ready pull requests, #1 and #2,
// at two heads, whose changes conflict both ways (a directional answer for each one's change against
// the other's head): the one of higher rank holds the other, and two of equal rank hold nothing, so
// each answer is above, below or equal. Each feature is asked both ways round, so neither the
// numbers nor the order of the pull requests decides it, and first a control pair that every rank
// orders alike must come out ordered, or the probe fails rather than read a rank from verdicts that
// show none. What it can and cannot decide:
//
//   - CrossProject: two projects' issues at one priority and two board ranks are ordered by board
//     rank, in both orders of their projects' names.
//   - BoardFirst: two issues of one project whose priority order is opposite to their board order
//     are ordered by board rank.
//   - TieBreak: recorded creation time decides before key, and equal creation times use key.
//   - BlockedBy: a raw dependent with no open pull request raises its unfinished prerequisite.
func probeRank(evaluate func(bridge.SnapshotInput, bridge.Answers) (bridge.Evaluation, error)) (RankBase, error) {
	// ordered is whether evaluate ranks a above b, with a on #1 and b on #2 and the other way round.
	ordered := func(what string, a, b probeIssue) (bool, error) {
		forward, err := probeOrder(evaluate, a, b)
		if err != nil {
			return false, fmt.Errorf("probe %s, %s on #1: %w", what, a.key, err)
		}
		backward, err := probeOrder(evaluate, b, a)
		if err != nil {
			return false, fmt.Errorf("probe %s, %s on #1: %w", what, b.key, err)
		}
		return forward == orderAbove && backward == orderBelow, nil
	}
	p1, p3 := new(1), new(3)
	control, err := ordered("control", probeIssue{"PROBE-1", "PROBE", "a", p1}, probeIssue{"PROBE-2", "PROBE", "b", p3})
	if err != nil {
		return RankBase{}, err
	}
	if !control {
		return RankBase{}, errors.New("probe control: two issues of one project at priorities 1 and 3 and board ranks a and b are not ordered by the verdicts, so no rank can be read from them")
	}
	alphaFirst, err := ordered("cross-project", probeIssue{"ALPHA-1", "ALPHA", "a", p1}, probeIssue{"BETA-1", "BETA", "b", p1})
	if err != nil {
		return RankBase{}, err
	}
	betaFirst, err := ordered("cross-project", probeIssue{"BETA-2", "BETA", "a", p1}, probeIssue{"ALPHA-2", "ALPHA", "b", p1})
	if err != nil {
		return RankBase{}, err
	}
	byBoard, err := ordered("board-first", probeIssue{"PROBE-3", "PROBE", "a", p3}, probeIssue{"PROBE-4", "PROBE", "b", p1})
	if err != nil {
		return RankBase{}, err
	}
	byKey, err := ordered("board-place tie", probeIssue{"PROBE-5", "PROBE", "m", p1}, probeIssue{"PROBE-6", "PROBE", "m", p1})
	if err != nil {
		return RankBase{}, err
	}
	creationOrder := func(in bridge.SnapshotInput, answers bridge.Answers) (bridge.Evaluation, error) {
		for key, facts := range in.Issues {
			if key == "PROBE-6" {
				facts.CreatedAt = probeNow.Add(-48 * time.Hour)
				in.Issues[key] = facts
			}
		}
		return evaluate(in, answers)
	}
	older := probeIssue{"PROBE-6", "PROBE", "m", p1}
	newer := probeIssue{"PROBE-5", "PROBE", "m", p1}
	createdForward, err := probeOrder(creationOrder, older, newer)
	if err != nil {
		return RankBase{}, fmt.Errorf("probe creation order: %w", err)
	}
	createdBackward, err := probeOrder(creationOrder, newer, older)
	if err != nil {
		return RankBase{}, fmt.Errorf("probe reverse creation order: %w", err)
	}
	withDependent := func(in bridge.SnapshotInput, answers bridge.Answers) (bridge.Evaluation, error) {
		in.Issues["PROBE-9"] = bridge.IssueFacts{
			Project: "PROBE", Rank: "a", CreatedAt: probeNow.Add(-time.Hour),
			Status: "in_progress", BlockedBy: []string{"PROBE-7"}, Private: new(false),
		}
		return evaluate(in, answers)
	}
	prerequisite := probeIssue{"PROBE-7", "PROBE", "z", p3}
	middle := probeIssue{"PROBE-8", "PROBE", "m", p1}
	raisedForward, err := probeOrder(withDependent, prerequisite, middle)
	if err != nil {
		return RankBase{}, fmt.Errorf("probe blocked-by raise: %w", err)
	}
	raisedBackward, err := probeOrder(withDependent, middle, prerequisite)
	if err != nil {
		return RankBase{}, fmt.Errorf("probe reverse blocked-by raise: %w", err)
	}
	return RankBase{
		CrossProject: alphaFirst && betaFirst, BoardFirst: byBoard,
		TieBreak:  byKey && createdForward == orderAbove && createdBackward == orderBelow,
		BlockedBy: raisedForward == orderAbove && raisedBackward == orderBelow,
	}, nil
}

// probeOrder is how evaluate orders the issue a of #1 against the issue b of #2: above where it
// holds #2 for #1, below where it holds #1 for #2, and equal where both are free. Any other
// evaluation is an error: the probe's pull requests are not judged as it builds them.
func probeOrder(evaluate func(bridge.SnapshotInput, bridge.Answers) (bridge.Evaluation, error), a, b probeIssue) (order, error) {
	in, answers := probeSnapshot(a, b)
	e, err := evaluate(in, answers)
	if err != nil {
		return orderOpen, err
	}
	var one, two *bridge.PullRequestVerdict
	for _, h := range e.Heads {
		for k := range h.PullRequests {
			switch v := &h.PullRequests[k]; v.Number {
			case 1:
				one = v
			case 2:
				two = v
			}
		}
	}
	if one == nil || two == nil {
		return orderOpen, errors.New("the evaluation gives no verdict of #1 or of #2")
	}
	oneHeld, twoHeld := heldBy(*one, 2), heldBy(*two, 1)
	switch {
	case twoHeld && !oneHeld:
		return orderAbove, nil
	case oneHeld && !twoHeld:
		return orderBelow, nil
	case one.Kind == bridge.Free && two.Kind == bridge.Free:
		return orderEqual, nil
	}
	return orderOpen, fmt.Errorf("#1 is %s and #2 is %s: neither does one hold the other nor are both free", bridge.Name(one.Kind), bridge.Name(two.Kind))
}

// heldBy is whether verdict v holds its pull request for pull request q.
func heldBy(v bridge.PullRequestVerdict, q int) bool {
	return v.Kind == bridge.Held && namesHolder(v, q)
}

// probeSnapshot is probe/rank, read completely at probeNow, with #1 of a and #2 of b, each at its own
// head on its own branch, based on main in no stack, its state read there, and ready in check mode:
// the approval check passed at its head by its App, the only required check. Its answers say that
// each one's change, landed on the base with nothing below it, conflicts with the other's head.
func probeSnapshot(a, b probeIssue) (bridge.SnapshotInput, bridge.Answers) {
	at := probeNow
	in := bridge.SnapshotInput{
		Repo: "probe/rank", ReadAt: &at, QueueReadAt: &at, DefaultBranch: "main", BaseSHA: "probe-base",
		RequiredChecks: []string{"probe-approval"}, ApprovalCheck: bridge.ApprovalCheck{Name: "probe-approval", AppID: 1},
		Issues: map[string]bridge.IssueFacts{},
	}
	heads := [2]string{"probe-head-1", "probe-head-2"}
	answers := bridge.Answers{}
	for k, issue := range [2]probeIssue{a, b} {
		n, head := k+1, heads[k]
		in.Issues[issue.key] = bridge.IssueFacts{
			Project: issue.project, Rank: issue.board, Priority: issue.priority,
			CreatedAt: probeNow.Add(-24 * time.Hour), Status: "in_progress", BlockedBy: []string{}, Private: new(false),
		}
		in.PullRequests = append(in.PullRequests, bridge.SnapshotPullRequest{
			PullRequest: bridge.PullRequest{
				Number: n, Head: head, FactsHead: head, HeadRef: fmt.Sprintf("probe-%d", n), BaseRef: "main", StackKnown: true,
				ApprovalCheck: &bridge.ApprovalCheckRun{Head: head, AppID: 1, ID: int64(n), Conclusion: "success", CompletedAt: probeNow.Add(-time.Hour)},
				ChecksHead:    head,
			},
			IssueKey: issue.key, CheckedAt: &at,
		})
		q := bridge.Question{Head: head, Protected: heads[1-k]}
		answers[bridge.ConflictKeyOf(in.BaseSHA, q)] = bridge.Answer{Question: q, Verdict: bridge.VerdictConflict, Files: []string{"probe.txt"}}
	}
	return in, answers
}
