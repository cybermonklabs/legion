package record

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/issues"
)

func TestStartOrder(t *testing.T) {
	t.Parallel()
	ranks := func(unread []string, ranked ...string) issues.ProjectWork {
		work := issues.ProjectWork{Unread: &issues.RankUnread{Code: "RANK_BOUND"}, Ranks: &issues.OpenRanks{}}
		for i, key := range ranked {
			work.Ranks.Order = append(work.Ranks.Order, issues.PlacedIssue{Issue: key, Rank: i + 1})
		}
		for _, key := range unread {
			work.Ranks.Unread = append(work.Ranks.Unread, issues.UnreadIssue{Issue: key})
		}
		return work
	}
	inForce := []string{"A-1", "A-2", "A-3", "A-4", "A-5"}
	for _, tc := range []struct {
		name    string
		work    issues.ProjectWork
		inForce []string
		want    []string
	}{
		{"a committed order", issues.ProjectWork{Keys: []string{"A-2", "A-1"}}, inForce, []string{"A-2", "A-1"}},
		{"neither an order nor ranks", issues.ProjectWork{Unread: &issues.RankUnread{Code: "RANK_BOUND"}}, inForce, nil},
		{"every rank", ranks(nil, "A-3", "A-1", "A-2"), inForce, []string{"A-3", "A-1", "A-2"}},
		{"ranks of no issue", ranks(nil), inForce, []string{}},
		{"an unread issue stands behind the issue before it", ranks([]string{"A-3"}, "A-4", "A-2", "A-1"), inForce, []string{"A-4", "A-2", "A-3", "A-1"}},
		{"an unread issue whose neighbour left", ranks([]string{"A-3"}, "A-4", "A-1"), inForce, []string{"A-4", "A-1", "A-3"}},
		{"an unread issue with no issue before it is first", ranks([]string{"A-1"}, "A-3", "A-2"), inForce, []string{"A-1", "A-3", "A-2"}},
		{"every issue before an unread one left", ranks([]string{"A-3"}, "A-5", "A-4"), inForce, []string{"A-3", "A-5", "A-4"}},
		{"unread issues in a row keep their order", ranks([]string{"A-4", "A-2", "A-3"}, "A-5", "A-1"), inForce, []string{"A-5", "A-1", "A-2", "A-3", "A-4"}},
		{"unread issues at two places", ranks([]string{"A-5", "A-1", "A-3"}, "A-4", "A-2"), inForce, []string{"A-1", "A-4", "A-5", "A-2", "A-3"}},
		{"an unread issue that the order in force does not place", ranks([]string{"A-9"}, "A-2", "A-1"), inForce, []string{"A-2", "A-1"}},
		{"no order in force", ranks([]string{"A-1"}, "A-2"), nil, []string{"A-2"}},
	} {
		if got := StartOrder(tc.work, tc.inForce); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: StartOrder = %#v, want %#v", tc.name, got, tc.want)
		}
	}
}

func TestAnIssueWithNoPlaceInTheOrderIsLastInTheLine(t *testing.T) {
	t.Parallel()
	var line []LineEntry
	for _, key := range []string{"A-1", "A-2", "A-3"} {
		line = append(line, LineEntry{Issue: Issue{Key: key}, Part: PartStarting})
	}
	decision := RankDecision{Ranks: &KeyOrder{Keys: []string{"A-3", "A-2"}}}
	if got := keysOf(WaitingIssues(decision.OrderLine(line, nil, nil))); !slices.Equal(got, []string{"A-3", "A-2", "A-1"}) {
		t.Errorf("line = %v, want the two that the order places and then the third", got)
	}
}

func TestADecisionOfAnEarlierDaemonKeepsItsOrder(t *testing.T) {
	t.Parallel()
	for stored, want := range map[string][]string{
		`{"project":"A","rank_order":"board_rank_alone","committed":{"revision":4,"keys":["A-2","A-1"]},"bands":null,"first":"","waiting":null,"holders":null,"read_set":{"issues":null,"projects":null},"hidden_inputs":false,"read_at":"0001-01-01T00:00:00Z","requested_at":"0001-01-01T00:00:00Z"}`:                                                             {"A-2", "A-1"},
		`{"project":"A","rank_order":"priority_first","bands":[{"band":"P1","returned":["A-3"],"starting":["A-2"]},{"band":"none","returned":[],"starting":["A-1"]}],"first":"A-3","waiting":["A-1"],"holders":[],"read_set":{"issues":{"A-1":1},"projects":{"A":1}},"hidden_inputs":false,"read_at":"2026-12-01T14:00:00Z","requested_at":"2026-12-01T14:00:00Z"}`: {"A-3", "A-2", "A-1"},
	} {
		var decision RankDecision
		if err := json.Unmarshal([]byte(stored), &decision); err != nil {
			t.Fatal(err)
		}
		if got := decision.Keys(); !slices.Equal(got, want) {
			t.Errorf("the order of %s = %v, want %v", stored, got, want)
		}
	}
}

func TestCommittedOrderKeepsReturnedAgeAndPutsUnplacedStartsLast(t *testing.T) {
	t.Parallel()
	line := []LineEntry{
		{Issue: Issue{Key: "A-3"}, Part: PartReturned},
		{Issue: Issue{Key: "A-2"}, Part: PartReturned},
		{Issue: Issue{Key: "A-1", Priority: P0}, Part: PartStarting},
		{Issue: Issue{Key: "A-4"}, Part: PartStarting},
		{Issue: Issue{Key: "A-5"}, Part: PartStarting},
	}
	order := KeyOrder{Revision: 3, Keys: []string{"A-5", "A-2", "A-4", "A-3", "A-6"}}
	decision := RankDecision{Setting: BoardRankAlone, Committed: &order}
	got := decision.OrderLine(line, []string{"A-4", "A-5"}, []Slot{{Issue: "A-6"}})
	var keys []string
	var places []int
	for _, entry := range got {
		keys, places = append(keys, entry.Issue.Key), append(places, entry.PartPlace)
	}
	if !slices.Equal(keys, []string{"A-3", "A-2", "A-5", "A-4", "A-1"}) || !slices.Equal(places, []int{1, 2, 1, 2, 3}) || decision.First != "A-5" ||
		!slices.Equal(decision.Holders, []RankHolder{{Issue: "A-6", BelowFirst: true}}) {
		t.Fatalf("committed order gave line %v at places %v, first %q and holders %+v", keys, places, decision.First, decision.Holders)
	}
}

func TestReadyTaskWorkCompetesWithNewStartsInCommittedOrder(t *testing.T) {
	t.Parallel()
	line := []LineEntry{
		{Issue: Issue{Key: "A-1"}, Part: PartReturned, ReadyTaskWork: true},
		{Issue: Issue{Key: "A-2"}, Part: PartStarting},
		{Issue: Issue{Key: "A-3"}, Part: PartStarting},
	}
	decision := RankDecision{Committed: &KeyOrder{Revision: 3, Keys: []string{"A-3", "A-1", "A-2"}}}
	got := decision.OrderLine(line, []string{"A-1", "A-2", "A-3"}, nil)
	if len(got) != 3 || got[0].Issue.Key != "A-3" || got[1].Issue.Key != "A-1" || !got[1].ReadyTaskWork || got[2].Issue.Key != "A-2" {
		t.Fatalf("the higher ranked new start must precede the active task, then the lower ranked start. Got %+v", got)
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
