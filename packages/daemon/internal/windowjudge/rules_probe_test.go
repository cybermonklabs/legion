package windowjudge

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"testing"

	bridge "github.com/sjawhar/envoy/mergewindowreplay"
)

// stubRank is an evaluator of the probe's two pull requests that ranks their issues by order (-1
// where the first's is above, 1 where it is below, 0 where they are equal): the one above holds
// the other, and two of equal rank are both free.
func stubRank(order func(a, b bridge.IssueFacts, keyA, keyB string) int) func(bridge.SnapshotInput, bridge.Answers) (bridge.Evaluation, error) {
	return func(in bridge.SnapshotInput, _ bridge.Answers) (bridge.Evaluation, error) {
		if len(in.PullRequests) != 2 {
			return bridge.Evaluation{}, errors.New("the probe judges two pull requests")
		}
		a, b := in.PullRequests[0], in.PullRequests[1]
		va, vb := verdict(a.Number, bridge.Free), verdict(b.Number, bridge.Free)
		switch order(in.Issues[a.IssueKey], in.Issues[b.IssueKey], a.IssueKey, b.IssueKey) {
		case -1:
			vb = verdict(b.Number, bridge.Held, a.Number)
		case 1:
			va = verdict(a.Number, bridge.Held, b.Number)
		}
		return bridge.Evaluation{Heads: []bridge.HeadVerdict{
			{Head: a.Head, PullRequests: []bridge.PullRequestVerdict{va}},
			{Head: b.Head, PullRequests: []bridge.PullRequestVerdict{vb}},
		}}, nil
	}
}

// priorityOrder is a resolved priority's place, P0 first and none last.
func priorityOrder(p *int) int {
	if p == nil {
		return 1 << 30
	}
	return *p
}

// priorityFirst is the old rank: priority first, two projects' issues of one priority equal, and two
// issues at one board place equal.
func priorityFirst(a, b bridge.IssueFacts, _, _ string) int {
	if c := cmp.Compare(priorityOrder(a.Priority), priorityOrder(b.Priority)); c != 0 {
		return c
	}
	if a.Project != b.Project {
		return 0
	}
	return cmp.Compare(a.Rank, b.Rank)
}

// boardFirst is one board order across projects, two issues at one board place ordered by key.
func boardFirst(a, b bridge.IssueFacts, keyA, keyB string) int {
	return cmp.Or(cmp.Compare(a.Rank, b.Rank), cmp.Compare(keyA, keyB))
}

// priorityThenBoard is a mixed rank: priority first, then one board order across projects, and two
// issues at one board place equal.
func priorityThenBoard(a, b bridge.IssueFacts, _, _ string) int {
	return cmp.Or(cmp.Compare(priorityOrder(a.Priority), priorityOrder(b.Priority)), cmp.Compare(a.Rank, b.Rank))
}

func TestProbeRankReadsEachFeatureFromTheVerdicts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		order func(a, b bridge.IssueFacts, keyA, keyB string) int
		want  RankBase
	}{
		{"priority first", priorityFirst, RankBase{}},
		{"one board order", boardFirst, RankBase{CrossProject: true, BoardFirst: true, TieBreak: true}},
		{"priority first, then one board order across projects", priorityThenBoard, RankBase{CrossProject: true}},
	} {
		got, err := probeRank(stubRank(row.order))
		if err != nil {
			t.Errorf("%s: %v", row.name, err)
			continue
		}
		if got != row.want {
			t.Errorf("%s: probe found %+v, want %+v", row.name, got, row.want)
		}
		if got.BlockedBy || got.OneRank() {
			t.Errorf("%s: probe found a blocked_by raise, which no snapshot can ask", row.name)
		}
	}
}

func TestProbeRankRefusesVerdictsThatShowNoRank(t *testing.T) {
	t.Parallel()
	failing := errors.New("the evaluator failed")
	for name, evaluate := range map[string]func(bridge.SnapshotInput, bridge.Answers) (bridge.Evaluation, error){
		"an error": func(bridge.SnapshotInput, bridge.Answers) (bridge.Evaluation, error) {
			return bridge.Evaluation{}, failing
		},
		"no verdicts": func(bridge.SnapshotInput, bridge.Answers) (bridge.Evaluation, error) {
			return bridge.Evaluation{}, nil
		},
		"both held": func(bridge.SnapshotInput, bridge.Answers) (bridge.Evaluation, error) {
			return verdictsOf(verdict(1, bridge.Held, 2), verdict(2, bridge.Held, 1)), nil
		},
		"not judged": func(bridge.SnapshotInput, bridge.Answers) (bridge.Evaluation, error) {
			return verdictsOf(verdict(1, bridge.NotJudged), verdict(2, bridge.Free)), nil
		},
		"every rank equal": stubRank(func(bridge.IssueFacts, bridge.IssueFacts, string, string) int { return 0 }),
	} {
		if base, err := probeRank(evaluate); err == nil {
			t.Errorf("%s: probe found %+v, want a refusal", name, base)
		}
	}
	if _, err := probeRank(func(bridge.SnapshotInput, bridge.Answers) (bridge.Evaluation, error) {
		return bridge.Evaluation{}, failing
	}); !errors.Is(err, failing) {
		t.Errorf("probe error %v does not wrap the evaluator's", err)
	}
}

func TestProbeRankRunsOnTheBridgeAndIsSelfConsistent(t *testing.T) {
	t.Parallel()
	base, err := ProbeRank(context.Background())
	if err != nil {
		t.Fatalf("ProbeRank on the bridge: %v", err)
	}
	t.Logf("the bridge's evaluator has %+v", base)
	// At this head the bridge runs the old rank: priority first, two projects' issues of one priority
	// tied, two issues at one board place tied, and no blocked_by raise. When the bridge's evaluator gets
	// INFRA-6648's one rank, this expectation must change to its features; OneRank stays false while the
	// bridge's IssueFacts carry no blocked_by, so a rank difference a missing raise explains stays known.
	if base != (RankBase{}) {
		t.Errorf("probe found %+v at this head, want the old rank, RankBase{}: update this test with the evaluator's rank", base)
	}
	if base.BlockedBy || base.OneRank() {
		t.Errorf("probe found %+v: the bridge's IssueFacts carries no blocked_by, so no blocked_by raise can be found", base)
	}
	lacks := base.Lacks()
	if !slices.Contains(lacks, CauseBlockedBy) {
		t.Errorf("lacks %v, without the blocked_by raise", lacks)
	}
	for _, c := range causeOrder {
		if slices.Contains(lacks, c) == base.has(c) {
			t.Errorf("lacks %v disagrees with %+v on %s", lacks, base, c)
		}
	}
	if !slices.IsSortedFunc(lacks, func(a, b Cause) int { return cmp.Compare(slices.Index(causeOrder, a), slices.Index(causeOrder, b)) }) {
		t.Errorf("lacks %v out of the causes' order", lacks)
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ProbeRank(cancelled); !errors.Is(err, context.Canceled) {
		t.Errorf("ProbeRank with a cancelled context: %v, want it cancelled", err)
	}
}
