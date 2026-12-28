package record

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"
)

func TestCoversReturnedReadsEachBandsReturnedKeysInTheLinesOrder(t *testing.T) {
	t.Parallel()
	line := []LineEntry{
		{Issue: Issue{Key: "A-3"}, Part: PartReturned},
		{Issue: Issue{Key: "A-5"}, Part: PartStarting},
		{Issue: Issue{Key: "A-1"}, Part: PartReturned},
	}
	band := func(label string, returned ...string) RankBand { return RankBand{Band: label, Returned: returned} }
	for _, tc := range []struct {
		name  string
		bands []RankBand
		want  bool
	}{
		{"two bands in the line's order", []RankBand{band("P1", "A-3"), band("P2", "A-1")}, true},
		{"one band in the line's order", []RankBand{band("none", "A-3", "A-1")}, true},
		{"empty bands between", []RankBand{band("P0"), band("P1", "A-3"), band("P2"), band("P3", "A-1"), band("none")}, true},
		{"one band, the two swapped", []RankBand{band("none", "A-1", "A-3")}, false},
		{"two bands, the two swapped", []RankBand{band("P1", "A-1"), band("P2", "A-3")}, false},
		{"one missing", []RankBand{band("P1", "A-3")}, false},
		{"one more", []RankBand{band("P1", "A-3"), band("P2", "A-1", "A-2")}, false},
		{"none", nil, false},
	} {
		if got := (RankDecision{Bands: tc.bands}).CoversReturned(line); got != tc.want {
			t.Errorf("%s: CoversReturned with bands %+v = %t, want %t", tc.name, tc.bands, got, tc.want)
		}
	}
	if !(RankDecision{Bands: []RankBand{band("P1")}}).CoversReturned(line[1:2]) {
		t.Error("a decision with no returned keys does not cover a line with none")
	}
}

func TestCommittedOrderUsesTheOrderForReturnsAndPutsUnplacedEntriesLast(t *testing.T) {
	t.Parallel()
	line := []LineEntry{
		{Issue: Issue{Key: "A-3"}, Part: PartReturned},
		{Issue: Issue{Key: "A-7"}, Part: PartReturned},
		{Issue: Issue{Key: "A-2"}, Part: PartReturned},
		{Issue: Issue{Key: "A-9", Priority: P0}, Part: PartStarting},
		{Issue: Issue{Key: "A-4"}, Part: PartStarting},
		{Issue: Issue{Key: "A-10"}, Part: PartStarting},
		{Issue: Issue{Key: "A-5"}, Part: PartStarting},
	}
	order := CommittedOrder{Revision: 3, Keys: []string{"A-5", "A-2", "A-4", "A-3", "A-6"}}
	decision := RankDecision{Setting: BoardRankAlone, Committed: &order}
	got := decision.OrderLine(line, []string{"A-4", "A-5"}, []Slot{{Issue: "A-6"}})
	var keys []string
	for _, entry := range got {
		keys = append(keys, entry.Issue.Key)
	}
	// The unplaced entries A-7, A-9 and A-10 keep the line's own order, which the daemon sets by creation time.
	if !slices.Equal(keys, []string{"A-2", "A-3", "A-7", "A-5", "A-4", "A-9", "A-10"}) || decision.First != "A-5" ||
		!slices.Equal(decision.Holders, []RankHolder{{Issue: "A-6", BelowFirst: true}}) {
		t.Fatalf("committed order gave line %v, first %q and holders %+v", keys, decision.First, decision.Holders)
	}
}

func TestReadyTaskWorkCompetesWithNewStartsInCommittedOrder(t *testing.T) {
	t.Parallel()
	line := []LineEntry{
		{Issue: Issue{Key: "A-1"}, Part: PartReturned, ReadyTaskWork: true},
		{Issue: Issue{Key: "A-2"}, Part: PartStarting},
		{Issue: Issue{Key: "A-3"}, Part: PartStarting},
	}
	decision := RankDecision{Committed: &CommittedOrder{Revision: 3, Keys: []string{"A-3", "A-1", "A-2"}}}
	got := decision.OrderLine(line, []string{"A-1", "A-2", "A-3"}, nil)
	if len(got) != 3 || got[0].Issue.Key != "A-3" || got[1].Issue.Key != "A-1" || !got[1].ReadyTaskWork || got[2].Issue.Key != "A-2" {
		t.Fatalf("the higher ranked new start must precede the active task, then the lower ranked start. Got %+v", got)
	}
}

func TestRankLineUsesTheDecisionOrderForReturns(t *testing.T) {
	t.Parallel()
	line := []LineEntry{
		{Issue: Issue{Key: "A-3"}, Part: PartReturned},
		{Issue: Issue{Key: "A-2"}, Part: PartReturned},
		{Issue: Issue{Key: "A-1"}, Part: PartReturned},
		{Issue: Issue{Key: "A-4", Priority: P0}, Part: PartStarting},
		{Issue: Issue{Key: "A-5"}, Part: PartStarting},
	}
	for _, tc := range []struct {
		setting RankSetting
		bands   []RankBand
		keys    []string
		labels  []string
		ps      []Priority
		places  []int
	}{
		{PriorityFirst, []RankBand{
			{Band: "P2", Returned: []string{"A-1", "A-3"}, Starting: []string{"A-5", "A-4"}},
			{Band: "none", Returned: []string{"A-2"}},
		}, []string{"A-1", "A-3", "A-5", "A-4", "A-2"}, []string{"P2", "P2", "P2", "P2", "none"},
			[]Priority{P2, P2, P2, P2, NoPriority}, []int{1, 2, 1, 2, 1}},
		{BoardRankAlone, []RankBand{{Band: "all", Returned: []string{"A-1", "A-2", "A-3"}, Starting: []string{"A-5", "A-4"}}},
			[]string{"A-1", "A-2", "A-3", "A-5", "A-4"}, []string{"all", "all", "all", "all", "all"},
			[]Priority{NoPriority, NoPriority, NoPriority, NoPriority, NoPriority}, []int{1, 2, 3, 1, 2}},
	} {
		t.Run(string(tc.setting), func(t *testing.T) {
			got, ranked, ok := RankLine(line, RankDecision{Setting: tc.setting, Bands: tc.bands})
			if !ok || ranked != len(line) || !reflect.DeepEqual(keysOf(WaitingIssues(got)), tc.keys) {
				t.Fatalf("RankLine = %v, %d ranked, %t, want %v all ranked", keysOf(WaitingIssues(got)), ranked, ok, tc.keys)
			}
			for i, entry := range got {
				if entry.Band != tc.labels[i] || entry.Priority != tc.ps[i] || entry.PartPlace != tc.places[i] {
					t.Errorf("entry %v: want band %s, priority %v, place %d", entry, tc.labels[i], tc.ps[i], tc.places[i])
				}
			}
			for _, entry := range line {
				if entry.Band != "" || entry.PartPlace != 0 {
					t.Fatalf("RankLine changed its input: %v", entry)
				}
			}
		})
	}
}

func TestRankLineLeavesWhatTheDecisionDoesNotRankLast(t *testing.T) {
	t.Parallel()
	line := []LineEntry{
		{Issue: Issue{Key: "A-1"}, Part: PartReturned},
		{Issue: Issue{Key: "A-2"}, Part: PartStarting},
		{Issue: Issue{Key: "A-3"}, Part: PartStarting},
	}
	for _, tc := range []struct {
		name    string
		setting RankSetting
		bands   []RankBand
		keys    []string
		ranked  int
		labels  []string
		places  []int
	}{
		{"line keys the decision does not rank", PriorityFirst, []RankBand{{Band: "P1", Starting: []string{"A-3"}}},
			[]string{"A-3", "A-1", "A-2"}, 1, []string{"P1", "", ""}, []int{1, 0, 0}},
		{"decision keys the line no longer holds", PriorityFirst,
			[]RankBand{{Band: "P0", Returned: []string{"A-9", "A-1"}, Starting: []string{"A-8", "A-3", "A-2"}}},
			[]string{"A-1", "A-3", "A-2"}, 3, []string{"P0", "P0", "P0"}, []int{1, 1, 2}},
		{"keys ranked in the other part", PriorityFirst, []RankBand{{Band: "P0", Returned: []string{"A-2"}, Starting: []string{"A-1", "A-3"}}},
			[]string{"A-3", "A-1", "A-2"}, 1, []string{"P0", "", ""}, []int{1, 0, 0}},
		{"no band of a board-rank-alone decision", BoardRankAlone, nil,
			[]string{"A-1", "A-2", "A-3"}, 0, []string{"", "", ""}, []int{0, 0, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ranked, ok := RankLine(line, RankDecision{Setting: tc.setting, Bands: tc.bands})
			if !ok || ranked != tc.ranked || !reflect.DeepEqual(keysOf(WaitingIssues(got)), tc.keys) {
				t.Fatalf("RankLine = %v, %d ranked, %t, want %v with %d ranked", keysOf(WaitingIssues(got)), ranked, ok, tc.keys, tc.ranked)
			}
			for i, entry := range got {
				if entry.Band != tc.labels[i] || entry.PartPlace != tc.places[i] {
					t.Errorf("entry %v: want band %q, place %d", entry, tc.labels[i], tc.places[i])
				}
			}
		})
	}
}

func TestRankLineRefusesALineOrDecisionItCannotRead(t *testing.T) {
	t.Parallel()
	line := []LineEntry{{Issue: Issue{Key: "A-1"}, Part: PartReturned}, {Issue: Issue{Key: "A-2"}, Part: PartStarting}}
	band := func(label string, returned, starting []string) RankBand { return RankBand{label, returned, starting} }
	r, s := []string{"A-1"}, []string{"A-2"}
	for _, tc := range []struct {
		name    string
		line    []LineEntry
		setting RankSetting
		bands   []RankBand
	}{
		{"line holds a key twice", append(slices.Clone(line), line[0]), PriorityFirst, []RankBand{band("P0", r, s)}},
		{"key repeated", line, PriorityFirst, []RankBand{band("P0", r, nil), band("P1", r, s)}},
		{"key repeated across parts", line, PriorityFirst, []RankBand{band("P0", r, []string{"A-1", "A-2"})}},
		{"key the line does not hold repeated", line, PriorityFirst, []RankBand{band("P0", r, []string{"A-2", "A-3", "A-3"})}},
		{"priority bands out of order", line, PriorityFirst, []RankBand{band("P1", r, nil), band("P0", nil, s)}},
		{"repeated priority band", line, PriorityFirst, []RankBand{band("P0", r, nil), band("P0", nil, s)}},
		{"unknown priority band", line, PriorityFirst, []RankBand{band("all", r, s)}},
		{"unknown setting", line, "unknown", []RankBand{band("P0", r, s)}},
		{"wrong board band", line, BoardRankAlone, []RankBand{band("P0", r, s)}},
		{"two board bands", line, BoardRankAlone, []RankBand{band("all", r, nil), band("all", nil, s)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, ranked, ok := RankLine(tc.line, RankDecision{Setting: tc.setting, Bands: tc.bands}); ok || got != nil || ranked != 0 {
				t.Fatalf("RankLine = %v, %d ranked, %t, want refusal and no line", got, ranked, ok)
			}
		})
	}
}

func TestRankLineAcceptsEmptyLine(t *testing.T) {
	t.Parallel()
	for _, decision := range []RankDecision{
		{Setting: PriorityFirst},
		{Setting: BoardRankAlone},
		{Setting: BoardRankAlone, Bands: []RankBand{{Band: "all"}}},
		{Setting: PriorityFirst, Bands: []RankBand{{Band: "P2", Starting: []string{"A-1"}}}},
	} {
		if got, ranked, ok := RankLine(nil, decision); !ok || ranked != 0 || len(got) != 0 {
			t.Fatalf("RankLine on empty line with %+v = %v, %d ranked, %t, want an empty line", decision, got, ranked, ok)
		}
	}
}

func TestAdmissionBlockAlwaysEncodesRank(t *testing.T) {
	t.Parallel()
	for _, block := range []AdmissionBlock{{}, {Rank: AdmissionRank{ReadAt: new(time.Time)}}} {
		encoded, err := json.Marshal(block)
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &got); err != nil {
			t.Fatal(err)
		}
		if want := `{"order":[],"readAt":null,"unread":null}`; string(got["rank"]) != want {
			t.Errorf("rank = %s, want %s", got["rank"], want)
		}
	}
}
