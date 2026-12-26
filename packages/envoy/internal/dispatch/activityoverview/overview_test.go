package activityoverview

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// stubPulls answers the pull request figures a test gives it, or the error it holds.
type stubPulls struct {
	merged     int
	rows       []IssueRow
	open       NotMerged
	production Production
	err        error
}

func (s stubPulls) Merged(context.Context, Selection) (int, []IssueRow, error) {
	return s.merged, s.rows, s.err
}
func (s stubPulls) Open(context.Context, Selection) (NotMerged, error) { return s.open, s.err }
func (s stubPulls) Production(context.Context, Selection) (Production, error) {
	return s.production, s.err
}

type stubHours map[string]int64

func (s stubHours) TreeHours(context.Context, Selection, []string) (map[string]int64, error) {
	return s, nil
}

// readWith answers an Overview whose issue figures come from pass, with no store behind them.
func readWith(t *testing.T, reader *Reader, pass Source) Overview {
	t.Helper()
	answer := Overview{Checkpoint: start, AsOf: cut, Rows: []IssueRow{}, DoneByIssue: []DoneIssue{}}
	issueData := gap(pass, "The issue data", noStart, cut)
	answer.Claims.Counts = figure("Dispatch issues", cut, []Source{pass}, missing(pass, issueData), []string{issueData})
	answer.Claims.Finished, answer.Claims.ShouldMove = answer.Claims.Counts, answer.Claims.Counts
	if !pass.Missing {
		answer.OpenWork = &OpenWork{Open: 3, Blocked: 1}
		answer.Done = &Done{Finished: 2}
		answer.ShouldMove = &ShouldMove{Count: 2, Unclaimed: 3}
	}
	reader.readPulls(context.Background(), Selection{Checkpoint: start, To: cut}, pass, &answer)
	reader.readHours(context.Background(), Selection{Checkpoint: start, To: cut}, &answer)
	return answer
}

func TestWithNoPullSourceEveryPullFigureIsUnknownAndShowsNoNumber(t *testing.T) {
	answer := readWith(t, &Reader{}, current())
	for name, claim := range map[string]Coverage{
		"merged": answer.Claims.Merged, "openPulls": answer.Claims.OpenPulls,
		"production": answer.Claims.Production, "agentHours": answer.Claims.AgentHours,
	} {
		if claim.State != Unknown {
			t.Errorf("%s: state = %q, want unknown where nothing reads it", name, claim.State)
		}
		if claim.Detail == nil || *claim.Detail == "" {
			t.Errorf("%s: an unknown figure says why, got no words", name)
		}
	}
	// No card shows a zero it cannot stand behind.
	if answer.Done != nil {
		t.Errorf("done = %+v, want none: its merge count has no source", answer.Done)
	}
	for name, value := range map[string]any{"production": answer.Production, "notMerged": answer.NotMerged} {
		if value != nil && !isNil(value) {
			t.Errorf("%s = %+v, want none: a figure with no source shows no number", name, value)
		}
	}
	// The figures that do have a source keep their numbers.
	if answer.OpenWork == nil || answer.OpenWork.Open != 3 {
		t.Errorf("openWork = %+v, want the issue rows' own numbers", answer.OpenWork)
	}
}

func isNil(value any) bool {
	switch typed := value.(type) {
	case *Production:
		return typed == nil
	case *NotMerged:
		return typed == nil
	default:
		return false
	}
}

func TestAPullReadThatFailsLeavesItsFigureUnknownWithWhatFailed(t *testing.T) {
	answer := readWith(t, &Reader{Pulls: stubPulls{err: errors.New("the store did not answer")}}, current())
	if answer.Claims.Merged.State != Unknown || answer.Claims.Merged.Detail == nil {
		t.Fatalf("merged = %+v, want unknown with its reason", answer.Claims.Merged)
	}
	if !strings.Contains(*answer.Claims.Merged.Detail, "did not answer") {
		t.Errorf("detail = %q, want what failed", *answer.Claims.Merged.Detail)
	}
	if answer.NotMerged != nil || answer.Production != nil {
		t.Error("a failed read leaves no card showing a number")
	}
}

func TestNothingPlacedWithSomethingNotKnownIsUnknownNotAZero(t *testing.T) {
	pulls := stubPulls{production: Production{NotKnown: 4,
		Reasons: []ProductionReason{{Reason: "the mirror does not hold the merge commit", Merges: 4}}}}
	answer := readWith(t, &Reader{Pulls: pulls}, current())
	if answer.Production != nil {
		t.Fatalf("production = %+v, want none: 0/0/0 with four merges not known is no zero to show", answer.Production)
	}
	if answer.Claims.Production.State != Unknown {
		t.Errorf("production claim = %q, want unknown", answer.Claims.Production.State)
	}
}

func TestAPlacedProductionFigureKeepsItsCountsAndReasons(t *testing.T) {
	pulls := stubPulls{production: Production{InProduction: 2, Partly: 1, Waiting: 1, NotKnown: 1,
		Reasons: []ProductionReason{{Reason: "a changed path lies outside every program folder", Merges: 1}}}}
	answer := readWith(t, &Reader{Pulls: pulls}, current())
	if answer.Production == nil {
		t.Fatal("production = none, want the counts of a figure that placed merges")
	}
	if answer.Production.NotKnown != 1 || len(answer.Production.Reasons) != 1 {
		t.Errorf("production = %+v, want its not-known count and reason kept beside the placed ones", answer.Production)
	}
	if answer.Claims.Production.State != Complete {
		t.Errorf("production claim = %q, want complete", answer.Claims.Production.State)
	}
}

func TestARowWhoseTimeIsNotMeasuredKeepsNoneRatherThanAZero(t *testing.T) {
	rows := []IssueRow{{Key: "DEMO-1"}, {Key: "DEMO-2"}}
	answer := readWith(t, &Reader{Pulls: stubPulls{rows: rows}, Hours: stubHours{"DEMO-1": 3_600_000}}, current())
	if len(answer.Rows) != 2 {
		t.Fatalf("rows = %d, want the two the merges name", len(answer.Rows))
	}
	if answer.Rows[0].AgentMs == nil || *answer.Rows[0].AgentMs != 3_600_000 {
		t.Errorf("DEMO-1 agentMs = %v, want its measured time", answer.Rows[0].AgentMs)
	}
	if answer.Rows[1].AgentMs != nil {
		t.Errorf("DEMO-2 agentMs = %v, want none: an unmeasured tree shows no time", *answer.Rows[1].AgentMs)
	}
}

func TestAPassThatSaysNothingShowsNoIssueFigureAtAll(t *testing.T) {
	answer := readWith(t, &Reader{}, Source{Missing: true, Reason: noPass})
	if answer.OpenWork != nil || answer.ShouldMove != nil || answer.Done != nil {
		t.Error("with no pass, no card of the issue rows shows a number")
	}
	for name, claim := range map[string]Coverage{
		"counts": answer.Claims.Counts, "finished": answer.Claims.Finished, "shouldMove": answer.Claims.ShouldMove,
	} {
		if claim.State != Unknown || claim.Through != nil {
			t.Errorf("%s = %+v, want unknown with no read-through time", name, claim)
		}
	}
}
