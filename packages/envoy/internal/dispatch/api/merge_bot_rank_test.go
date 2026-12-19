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
// issue's project. A member's rank names its issue, project, priority and board rank to such a
// caller; a caller who does not see the project is answered that the member has a Dispatch issue
// and that its rank is known, and nothing of the issue. A left-out pull request's check, which a
// check named after the issue would carry, is answered only to such a caller too, and its rank as a
// member's is; its number, its reason's code, the lower pull request it waits for and the fact not
// read go to every caller. A member, and a left-out pull request, with no Dispatch issue, and a
// member whose issue could not be read, are answered alike to every caller. The group's judgement
// names nothing of an issue and goes to every caller. A converter that answers every caller the
// whole group fails both checks of the caller who does not see PRIV.
func TestAGroupNamesAPullRequestsIssueOnlyToACallerWhoSeesItsProject(t *testing.T) {
	t.Parallel()
	priority := 2
<<<<<<< b9a093c8abaaad0e758781b78405e753e8502bdc
	own := deliveryrank.Base{Issue: "PRIV-7", Project: "PRIV", Board: "a0", Private: true}
	private := mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "PRIV-7", Project: "PRIV", Priority: &priority, BoardRank: "a0",
		Ranked: deliveryrank.Ranked{Own: own, Effective: own}}
=======
	private := mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "PRIV-7", Project: "PRIV", Priority: &priority, BoardRank: "a0"}
	// #10 has an issue of its own, so a converter that answers a left-out row with another row's
	// rank fails.
	low := 3
	own := mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "PRIV-10", Project: "PRIV", Priority: &low, BoardRank: "a1"}
>>>>>>> d01f46d8d983e41367820e013179206ddb02574a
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
	whole := mergeBotRankV2{Known: true, HasIssue: true, IssueKey: "PRIV-7", Project: "PRIV", ResolvedPriority: &priority, BoardRank: "a0"}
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

func TestMergeBotGroupsReturnsEachLeftOutHead(t *testing.T) {
	t.Parallel()
	group := mergebot.Group{LeftOut: []mergebot.LeftOut{
		{Number: 10, Head: "head-10", Reason: mergebot.LeftOutCheckNotPassed, Check: "private-names", Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "PRIV-10", Project: "PRIV"}},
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
