package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// GET /api/v2/merge-bot/groups answers the groups the merge bot recorded for a repository on one
// UTC day, oldest first: not the next day's, nor another repository's, and the repository is read
// in lower case. To a caller who does not see the project of a member's issue, the member's rank
// names nothing of that issue, and a left-out pull request of that project names no check and its
// rank nothing of the issue. A land-mode group that waits for the ruleset's cutover answers waits
// ruleset_not_cut_over, and a group that waits for nothing answers null. A day with no group
// answers an empty list, a caller with no identity is refused 401 NO_IDENTITY before its query is
// read, a day that is no date 400 INVALID_QUERY and a repo that is no owner/name 400
// INVALID_REPOSITORY. A handler that reads the query before the identity, reads no day or another
// day, changes this fixture's group order, keeps the repository's case, exposes the whole rank, or
// drops or invents a group's wait fails its step. Judgement and pass-time order agree here; the
// store test TestTemporalGroupReadsOrderByJudgementDespiteReversedClocks covers reversed clocks.
func TestTheMergeBotGroupsReadAnswersTheDaysGroupsInPassOrderToEachCallerAsItMaySee(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedPeople(t, database, "alice", "bob")
	createTestProject(t, handler, "PRIV")
	seedExec(t, database, "PRIV made private", `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	priority := 1
	private := mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "PRIV-7", Project: "PRIV", Priority: &priority, BoardRank: "a0"}
	group := func(repo string, passAt time.Time) mergebot.Group {
		return mergebot.Group{
			Repo: repo, ID: uuid.Must(uuid.NewV7()), PassAt: passAt, Judgement: storetest.Judgement(t, database.Pool, passAt),
			BaseSHA: passAt.Format(time.RFC3339Nano),
			Members: []mergebot.Member{{Number: 7, Head: "head-7", Rank: private}},
			Size:    4, Mode: mergebot.ModePrint,
			LeftOut: []mergebot.LeftOut{{Number: 10, Rank: private, Reason: mergebot.LeftOutCheckNotPassed, Check: "e2e PRIV-10"}},
		}
	}
	earlier, later := group("cybermonklabs/legion", day.Add(9*time.Hour)), group("cybermonklabs/legion", day.Add(15*time.Hour))
	later.Mode, later.Waits = mergebot.ModeLand, mergebot.WaitsRulesetNotCutOver
	bot := mergebotstore.New(database.Pool)
	for _, g := range []mergebot.Group{earlier, later, group("cybermonklabs/legion", day.Add(24*time.Hour)), group("cybermonklabs/other", day.Add(10*time.Hour))} {
		if recorded, err := bot.RecordGroup(t.Context(), g); err != nil || !recorded {
			t.Fatalf("record a group: %t, %v", recorded, err)
		}
	}
	read := func(login, query string) ([]mergeBotGroupV2, string) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/groups?"+query, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("GET groups?%s as %s = %d %s; want 200", query, login, response.Code, response.Body.String())
		}
		var answer mergeBotGroupsV2
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		return answer.Groups, response.Body.String()
	}
	const query = "repo=CyberMonkLabs/Legion&day=2026-12-07"
	ids := func(groups []mergeBotGroupV2) []string {
		out := make([]string, len(groups))
		for k, g := range groups {
			out[k] = g.ID
		}
		return out
	}
	want := []string{earlier.ID.String(), later.ID.String()}
	seen, _ := read("alice", query)
	if !reflect.DeepEqual(ids(seen), want) {
		t.Fatalf("alice's groups of 2026-12-07 = %v; want %v, the day's two of cybermonklabs/legion in pass order", ids(seen), want)
	}
	if rank := seen[0].Members[0].Rank; rank.IssueKey != "PRIV-7" || seen[0].LeftOut[0].Rank.IssueKey != "PRIV-7" || seen[0].LeftOut[0].Check != "e2e PRIV-10" || !seen[0].PassAt.Equal(earlier.PassAt) {
		t.Fatalf("alice, who sees PRIV, read %+v; want #7's issue PRIV-7, #10's issue PRIV-7 and #10's check", seen[0])
	}
	if seen[0].Waits != nil || seen[1].Waits == nil || *seen[1].Waits != "ruleset_not_cut_over" {
		t.Fatalf("the groups wait for %v and %v; want nothing and ruleset_not_cut_over", seen[0].Waits, seen[1].Waits)
	}
	hidden, _ := read("bob", query)
	if !reflect.DeepEqual(ids(hidden), want) || hidden[0].Members[0].Rank != (mergeBotRankV2{Known: true, HasIssue: true}) ||
		hidden[0].LeftOut[0] != (mergeBotLeftOutV2{Number: 10, Rank: mergeBotRankV2{Known: true, HasIssue: true}, Reason: "check_not_passed"}) {
		t.Fatalf("bob, who does not see PRIV, read %+v; want the same groups with nothing of PRIV's issue", hidden)
	}
	if none, body := read("alice", "repo=cybermonklabs/legion&day=2026-12-09"); len(none) != 0 || !strings.Contains(body, `"groups":[]`) {
		t.Fatalf("a day with no group answered %s; want an empty list", body)
	}
	for _, anonymous := range []string{query, "repo=cybermonklabs/legion&day=2026-13-07"} {
		assertRankRouteRefusal(t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/groups?"+anonymous, nil, ""), http.StatusUnauthorized, "NO_IDENTITY")
	}
	for _, bad := range []struct{ query, code string }{
		{"repo=cybermonklabs/legion&day=2026-13-07", "INVALID_QUERY"},
		{"repo=cybermonklabs/legion&day=", "INVALID_QUERY"},
		{"repo=cybermonklabs&day=2026-12-07", "INVALID_REPOSITORY"},
	} {
		assertRankRouteRefusal(t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/groups?"+bad.query, nil, "alice"), http.StatusBadRequest, bad.code)
	}
}

// GET /api/v2/merge-bot/groups answers each group's judgement, and the day's groups in judgement
// order where the pod clocks reverse them (DayGroups): the later judgement, which leaves #4 out
// beyond_size, has a pass_at four seconds before the earlier, empty one's. A route that answers no
// judgement, or the groups in pass_at order, fails.
func TestMergeBotGroupsAnswersEachGroupsJudgementInJudgementOrder(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedPeople(t, database, "alice")
	day := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	empty := mergebot.Group{Repo: "cybermonklabs/legion", ID: uuid.Must(uuid.NewV7()), PassAt: day.Add(7*time.Hour + 5*time.Second), BaseSHA: "base-2", Size: 4, Mode: mergebot.ModePrint}
	empty.Judgement = storetest.Judgement(t, database.Pool, empty.PassAt)
	full := mergebot.Group{Repo: "cybermonklabs/legion", ID: uuid.Must(uuid.NewV7()), PassAt: day.Add(7*time.Hour + time.Second), BaseSHA: "base-3", Size: 4, Mode: mergebot.ModePrint,
		LeftOut: []mergebot.LeftOut{{Number: 4, Head: "head-4", Rank: mergewindow.DeliveryRank{Known: true}, Reason: mergebot.LeftOutBeyondSize}}}
	full.Judgement = storetest.Judgement(t, database.Pool, full.PassAt)
	bot := mergebotstore.New(database.Pool)
	for _, g := range []mergebot.Group{empty, full} {
		if recorded, err := bot.RecordGroup(t.Context(), g); err != nil || !recorded {
			t.Fatalf("record a group: %t, %v", recorded, err)
		}
	}
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/groups?repo=cybermonklabs/legion&day=2026-12-09", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET groups = %d %s; want 200", response.Code, response.Body.String())
	}
	var answer struct {
		Groups []struct {
			ID        string `json:"id"`
			Judgement *int64 `json:"judgement"`
		} `json:"groups"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if len(answer.Groups) != 2 || answer.Groups[0].ID != empty.ID.String() || answer.Groups[1].ID != full.ID.String() ||
		answer.Groups[0].Judgement == nil || *answer.Groups[0].Judgement != empty.Judgement || answer.Groups[1].Judgement == nil || *answer.Groups[1].Judgement != full.Judgement {
		t.Fatalf("groups %s; want %s (judgement %d) and then %s (judgement %d)", response.Body.String(), empty.ID, empty.Judgement, full.ID, full.Judgement)
	}
}
