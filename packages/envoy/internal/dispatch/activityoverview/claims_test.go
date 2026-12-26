package activityoverview

import (
	"context"
	"strings"
	"testing"
	"time"
)

var (
	cut   = time.Date(2026, 12, 23, 21, 0, 0, 0, time.UTC)
	start = cut.Add(-24 * time.Hour)
)

var noStart time.Time

func current() Source { return Source{Observed: cut} }

// A read of tables no pass has filled, for the tests that need one.
type noTables struct{}

func (noTables) LastPass(context.Context) (Source, error) { return Source{Missing: true}, nil }

func TestAFigureOfACurrentSourceIsCompleteWithItsTimeAndNoWords(t *testing.T) {
	claim := figure("Dispatch issues", cut, []Source{current()}, "", []string{gap(current(), "The issue data", time.Time{}, cut)})
	if claim.State != Complete {
		t.Fatalf("state = %q, want complete", claim.State)
	}
	if claim.Detail != nil {
		t.Errorf("detail = %q, want none: a complete figure states no gap", *claim.Detail)
	}
	if claim.Through == nil || !claim.Through.Equal(cut) {
		t.Errorf("through = %v, want the cut %v", claim.Through, cut)
	}
}

func TestAFigureOfAMissingSourceShowsNoNumberAndSaysWhy(t *testing.T) {
	source := Source{Missing: true, Reason: noPass}
	words := gap(source, "The issue data", time.Time{}, cut)
	claim := figure("Dispatch issues", cut, []Source{source}, missing(source, words), []string{words})
	if claim.State != Unknown {
		t.Fatalf("state = %q, want unknown: a source that says nothing shows no number", claim.State)
	}
	if claim.Through != nil {
		t.Errorf("through = %v, want none: an unknown figure claims no read-through time", claim.Through)
	}
	if claim.Detail == nil || !strings.Contains(*claim.Detail, noPass) {
		t.Errorf("detail = %v, want the reason %q", claim.Detail, noPass)
	}
}

func TestASourceThatIsNotCurrentNeverGivesACompleteFigure(t *testing.T) {
	older := cut.Add(-30 * time.Minute)
	loading := start.Add(2 * time.Hour)
	for _, source := range []Source{
		{Behind: true, Reason: "its last pass did not finish", Observed: older},
		{Observed: cut, CompleteFrom: &loading},
		{Behind: true, Reason: "its last pass did not finish", Observed: older, CompleteFrom: &loading},
	} {
		words := gap(source, "The issue data", start, cut)
		claim := figure("Dispatch issues", cut, []Source{source}, "", []string{words})
		if claim.State != Partial {
			t.Errorf("source %+v: state = %q, want partial", source, claim.State)
		}
		if claim.Detail == nil || *claim.Detail == "" {
			t.Errorf("source %+v: a partial figure states its gap, got none", source)
		}
	}
}

func TestAFigureReadsThroughTheEarliestOfItsSourcesAndTheCut(t *testing.T) {
	older := cut.Add(-30 * time.Minute)
	claim := figure("Dispatch issues", cut, []Source{current(), {Behind: true, Reason: "behind", Observed: older}}, "", nil)
	if claim.Through == nil || !claim.Through.Equal(older) {
		t.Fatalf("through = %v, want the older source's time %v", claim.Through, older)
	}
}

func TestALoadingSourceNamesTheDayItIsCompleteFromOrThatNoDayIs(t *testing.T) {
	inside := start.Add(2 * time.Hour)
	if words := gap(Source{Observed: cut, CompleteFrom: &inside}, "The issue data", start, cut); !strings.Contains(words, "22 Dec") {
		t.Errorf("gap = %q, want the day it is complete from", words)
	}
	after := cut.Add(3 * time.Hour)
	words := gap(Source{Observed: cut, CompleteFrom: &after}, "The issue data", start, cut)
	if !strings.Contains(words, "no day up to") {
		t.Errorf("gap = %q, want it to say that no day up to the cut is complete yet", words)
	}
	if strings.Contains(words, "24 Dec") {
		t.Errorf("gap = %q, must not name a day after the cut", words)
	}
}

func TestASourceCompleteFromBeforeTheRowsStartStatesNoLoadingGap(t *testing.T) {
	// The rule the Activity app's probe F pins: a window inside the complete range is complete.
	covered := start.Add(-time.Minute)
	if words := gap(Source{Observed: cut, CompleteFrom: &covered}, "The issue data", start, cut); words != "" {
		t.Errorf("gap = %q, want none: the rows the figure reads are all complete", words)
	}
}

func TestEachGapIsStatedOnceInTheFiguresDetail(t *testing.T) {
	older := cut.Add(-30 * time.Minute)
	source := Source{Behind: true, Reason: "its last pass did not finish", Observed: older}
	words := gap(source, "The issue data", start, cut)
	claim := figure("Dispatch issues", cut, []Source{source}, "", []string{words, "", words})
	if claim.Detail == nil {
		t.Fatal("a partial figure states its gap, got none")
	}
	// The same words twice is a figure stating one gap twice, which the rules refuse.
	if first, rest, _ := strings.Cut(*claim.Detail, words); strings.Contains(rest, words) || first != "" {
		t.Errorf("detail = %q, want the gap once", *claim.Detail)
	}
}
