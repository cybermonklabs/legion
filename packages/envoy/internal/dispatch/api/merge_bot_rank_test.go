package api

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A group answers what a pull request's rank names of its issue only to a caller who sees the
// issue's project. That caller sees the member's or left-out pull request's issue, project,
// priority, board rank, and ordering inputs where recorded, and a left-out pull request's check.
// Other callers see only whether that rank is known and whether the pull request has an issue.
// The judgement, left-out reason, lower pull request it waits for, and unread fact go to every
// caller, as do ranks with no Dispatch issue or an issue that could not be read.
func TestAGroupNamesAPullRequestsIssueOnlyToACallerWhoSeesItsProject(t *testing.T) {
	t.Parallel()
	priority := 2
	privateBase := deliveryrank.Base{Issue: "PRIV-7", Project: "PRIV", Board: "a0", Private: true}
	private := mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "PRIV-7", Project: "PRIV", Priority: &priority, BoardRank: "a0",
		Ranked: deliveryrank.Ranked{Own: privateBase, Effective: privateBase}}
	// #10 has an issue of its own, so a converter that answers a left-out row with another row's
	// rank fails.
	low := 3
	own := mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "PRIV-10", Project: "PRIV", Priority: &low, BoardRank: "a1"}
	group := mergebot.Group{
		Repo: "cybermonklabs/legion", ID: uuid.Must(uuid.NewV7()), PassAt: time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC), Judgement: 3, BaseSHA: "base-1",
		Members: []mergebot.Member{
			{Number: 7, Head: "head-7", Rank: private},
			{Number: 8, Head: "head-8", Rank: mergewindow.DeliveryRank{Known: true}},
			{Number: 9, Head: "head-9", Rank: mergewindow.DeliveryRank{Unread: "the Dispatch issue of #9"}},
		},
		LeftOut: []mergebot.LeftOut{
			{Number: 10, Rank: own, Reason: mergebot.LeftOutCheckNotPassed, Check: "e2e PRIV-10"},
			{Number: 11, Rank: mergewindow.DeliveryRank{Known: true}, Reason: mergebot.LeftOutCheckNotPassed, Check: "lint"},
			{Number: 12, Rank: private, Reason: mergebot.LeftOutWaitsForLayer, Behind: 7},
			{Number: 13, Rank: private, Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactReviews},
		},
		Size: 10, Mode: mergebot.ModePrint,
	}
	ownAnswer := mergeBotRankBaseV2{Issue: "PRIV-7", Project: "PRIV", Board: "a0"}
	whole := mergeBotRankV2{Known: true, HasIssue: true, IssueKey: "PRIV-7", Project: "PRIV", ResolvedPriority: &priority, BoardRank: "a0",
		Ranked: &mergeBotRankedV2{Own: ownAnswer, Effective: ownAnswer}}
	others := []mergeBotMemberV2{
		{Number: 8, Head: "head-8", Rank: mergeBotRankV2{Known: true}},
		{Number: 9, Head: "head-9", Rank: mergeBotRankV2{Unread: "the Dispatch issue of #9"}},
	}
	seen := []mergeBotLeftOutV2{
		{Number: 10, Rank: mergeBotRankV2{Known: true, HasIssue: true, IssueKey: "PRIV-10", Project: "PRIV", ResolvedPriority: &low, BoardRank: "a1"}, Reason: "check_not_passed", Check: "e2e PRIV-10"}, {Number: 11, Rank: mergeBotRankV2{Known: true}, Reason: "check_not_passed", Check: "lint"},
		{Number: 12, Rank: whole, Reason: "waits_for_layer", Behind: 7}, {Number: 13, Rank: whole, Reason: "fact_not_read", Fact: "reviews"},
	}
	for _, test := range []struct {
		name    string
		viewer  model.Viewer
		rank    mergeBotRankV2
		leftOut []mergeBotLeftOutV2
	}{
		{"a caller who sees PRIV", model.Viewer{Person: "alice@example.com", Open: true, Sees: []string{"PRIV", "PUB"}, AnyPrivate: true}, whole, seen},
		{"the server's own viewer", *model.ServerViewer, whole, seen},
		{"a caller who does not see PRIV", model.Viewer{Person: "bob@example.com", Open: true, Sees: []string{"PUB"}, AnyPrivate: true}, mergeBotRankV2{Known: true, HasIssue: true},
			[]mergeBotLeftOutV2{
				{Number: 10, Rank: mergeBotRankV2{Known: true, HasIssue: true}, Reason: "check_not_passed"}, {Number: 11, Rank: mergeBotRankV2{Known: true}, Reason: "check_not_passed", Check: "lint"},
				{Number: 12, Rank: mergeBotRankV2{Known: true, HasIssue: true}, Reason: "waits_for_layer", Behind: 7}, {Number: 13, Rank: mergeBotRankV2{Known: true, HasIssue: true}, Reason: "fact_not_read", Fact: "reviews"},
			}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got := mergeBotGroupV2Of(group, test.viewer)
			if got.Judgement != 3 {
				t.Errorf("the group's judgement = %d; want 3", got.Judgement)
			}
			if len(got.Members) != 3 || !reflect.DeepEqual(got.Members[0].Rank, test.rank) {
				t.Errorf("#7's rank = %+v; want %+v", got.Members, test.rank)
			}
			if len(got.Members) == 3 && !reflect.DeepEqual(got.Members[1:], others) {
				t.Errorf("the members with no issue read = %+v; want %+v", got.Members[1:], others)
			}
			if !reflect.DeepEqual(got.LeftOut, test.leftOut) {
				t.Errorf("the pull requests left out = %+v; want %+v", got.LeftOut, test.leftOut)
			}
		})
	}
}

// The groups and staging reads answer each rank's ordering inputs, the own and effective rank that
// mergewindow.CompareRank orders by, so a reader that rebuilds two ranks from the answer orders them
// as Dispatch did: #3's own board rank is below #2's, but #3 inherits PUB-1's effective rank and so
// stands above #2. Without those inputs the two rebuilt ranks compare Equal. The inputs follow the
// rest of the rank: a caller who does not see the rank's own project is answered none, even where
// it sees the lender's (#5, PRIV-5's rank lent by PUB-1), and so is one who does not see the project
// of the issue that lends the effective rank (#4's, lent by PRIV-1).
func TestMergeBotRankAnswersTheInputsCompareRankOrdersBy(t *testing.T) {
	t.Parallel()
	created := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	lender := deliveryrank.Base{Issue: "PUB-1", Project: "PUB", Board: "a0", CreatedAt: created}
	privateLender := deliveryrank.Base{Issue: "PRIV-1", Project: "PRIV", Board: "a0", CreatedAt: created, Private: true}
	rank := func(own, effective deliveryrank.Base) mergewindow.DeliveryRank {
		return mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: own.Issue, Project: own.Project, BoardRank: own.Board,
			Ranked: deliveryrank.Ranked{Own: own, Effective: effective}}
	}
	second := deliveryrank.Base{Issue: "PUB-2", Project: "PUB", Board: "a5", CreatedAt: created}
	third := deliveryrank.Base{Issue: "PUB-3", Project: "PUB", Board: "a9", CreatedAt: created.Add(time.Hour)}
	fourth := deliveryrank.Base{Issue: "PUB-4", Project: "PUB", Board: "a7", CreatedAt: created}
	group := mergebot.Group{
		Repo: "cybermonklabs/legion", ID: uuid.Must(uuid.NewV7()), PassAt: time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC), BaseSHA: "base-1",
		Members: []mergebot.Member{
			{Number: 2, Head: "head-2", Rank: rank(second, second)},
			{Number: 3, Head: "head-3", Rank: rank(third, lender)},
			{Number: 4, Head: "head-4", Rank: rank(fourth, privateLender)},
			{Number: 5, Head: "head-5", Rank: rank(deliveryrank.Base{Issue: "PRIV-5", Project: "PRIV", Board: "a8", CreatedAt: created, Private: true}, lender)},
		},
		Size: 10, Mode: mergebot.ModePrint,
	}
	type base struct {
		Issue     string    `json:"issue"`
		Project   string    `json:"project"`
		Board     string    `json:"board"`
		CreatedAt time.Time `json:"created_at"`
	}
	var answer struct {
		Members []struct {
			Rank struct {
				Known     bool   `json:"known"`
				HasIssue  bool   `json:"has_issue"`
				IssueKey  string `json:"issue_key"`
				Project   string `json:"project"`
				BoardRank string `json:"board_rank"`
				Ranked    *struct {
					Own       base `json:"own"`
					Effective base `json:"effective"`
				} `json:"ranked"`
			} `json:"rank"`
		} `json:"members"`
	}
	read := func(viewer model.Viewer) []mergewindow.DeliveryRank {
		t.Helper()
		data, err := json.Marshal(mergeBotGroupV2Of(group, viewer))
		if err != nil {
			t.Fatal(err)
		}
		answer.Members = nil
		if err := json.Unmarshal(data, &answer); err != nil {
			t.Fatal(err)
		}
		ranks := make([]mergewindow.DeliveryRank, len(answer.Members))
		for i, m := range answer.Members {
			ranks[i] = mergewindow.DeliveryRank{Known: m.Rank.Known, HasIssue: m.Rank.HasIssue, IssueKey: m.Rank.IssueKey, Project: m.Rank.Project, BoardRank: m.Rank.BoardRank}
			if r := m.Rank.Ranked; r != nil {
				ranks[i].Ranked = deliveryrank.Ranked{
					Own:       deliveryrank.Base{Issue: r.Own.Issue, Project: r.Own.Project, Board: r.Own.Board, CreatedAt: r.Own.CreatedAt},
					Effective: deliveryrank.Base{Issue: r.Effective.Issue, Project: r.Effective.Project, Board: r.Effective.Board, CreatedAt: r.Effective.CreatedAt},
				}
			}
		}
		return ranks
	}
	sees := model.Viewer{Person: "alice@example.com", Open: true, Sees: []string{"PUB"}, AnyPrivate: true}
	ranks := read(sees)
	if len(ranks) != 4 {
		t.Fatalf("read %d members; want 4", len(ranks))
	}
	if order := mergewindow.CompareRank(ranks[1], ranks[0]); order != mergewindow.Above {
		t.Errorf("#3 rebuilt from the answer stands %v against #2; want Above (%v), as CompareRank orders Dispatch's own ranks: %v",
			order, mergewindow.Above, mergewindow.CompareRank(group.Members[1].Rank, group.Members[0].Rank))
	}
	if answer.Members[0].Rank.Ranked == nil || answer.Members[2].Rank.Ranked != nil {
		t.Errorf("a caller who sees PUB and not PRIV read ranked %+v for #2 and %+v for #4; want #2's, and none for #4, whose effective rank PRIV-1 lends",
			answer.Members[0].Rank.Ranked, answer.Members[2].Rank.Ranked)
	}
	if five := answer.Members[3].Rank; !five.Known || !five.HasIssue || five.IssueKey != "" || five.Ranked != nil {
		t.Errorf("a caller who sees PUB and not PRIV read #5's rank %+v; want known and has_issue alone, no issue key and no ranked, though PUB-1 lends its effective rank", five)
	}
	if all := read(*model.ServerViewer); answer.Members[2].Rank.Ranked == nil || mergewindow.CompareRank(all[2], all[0]) != mergewindow.Above {
		t.Errorf("the server's own viewer read #4's ranked as %+v; want PRIV-1's effective rank, above #2", answer.Members[2].Rank.Ranked)
	}
	read(model.Viewer{Person: "bob@example.com", Open: true, Sees: []string{"OTHER"}, AnyPrivate: true})
	for i, m := range answer.Members {
		if m.Rank.Ranked != nil {
			t.Errorf("a caller who sees neither PUB nor PRIV read member %d's ranked %+v; want none", i, m.Rank.Ranked)
		}
	}
}

func TestMergeBotGroupsReturnsEachLeftOutHead(t *testing.T) {
	t.Parallel()
	group := mergebot.Group{LeftOut: []mergebot.LeftOut{
		{Number: 10, Head: "head-10", Reason: mergebot.LeftOutCheckNotPassed, Check: "check-metadata", Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "PRIV-10", Project: "PRIV"}},
		{Number: 11, Head: "head-11", Reason: mergebot.LeftOutFactNotRead},
	}}
	viewer := model.Viewer{Person: "bob@example.com", Open: true, Sees: []string{"PUB"}, AnyPrivate: true}
	data, err := json.Marshal(mergeBotGroupV2Of(group, viewer))
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		LeftOut []struct {
			Head  string `json:"head"`
			Check string `json:"check"`
		} `json:"left_out"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.LeftOut) != 2 || decoded.LeftOut[0].Head != "head-10" || decoded.LeftOut[1].Head != "head-11" || decoded.LeftOut[0].Check != "" {
		t.Fatalf("left_out = %+v, want both heads and redacted private check", decoded.LeftOut)
	}
}
