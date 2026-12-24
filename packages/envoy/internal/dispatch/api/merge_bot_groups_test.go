package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheMergeBotGroupsReadAnswersTheDaysGroupsInPassOrderToEachCallerAsItMaySee(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedPeople(t, database, "alice", "bob")
	createTestProject(t, handler, "PRIV")
	seedExec(t, database, "PRIV made private", `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	priority := 1
	own := deliveryrank.Base{Issue: "PRIV-7", Project: "PRIV", Board: "a0", CreatedAt: day, Private: true}
	private := mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "PRIV-7", Project: "PRIV", Priority: &priority, BoardRank: "a0",
		Ranked: deliveryrank.Ranked{Own: own, Effective: own}}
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
	later.LeftOut[0].Reason = mergebot.LeftOutStackNotProven
	later.LeftOut[0].OwnReadiness = "check_not_passed"
	later.LeftOut = append(later.LeftOut, mergebot.LeftOut{Number: 11, Reason: mergebot.LeftOutStackNotProven, OwnReadiness: "ready"})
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
	if rank := seen[0].Members[0].Rank; rank.IssueKey != "PRIV-7" || seen[0].LeftOut[0].Rank.IssueKey != "PRIV-7" || seen[0].LeftOut[0].Check != "e2e PRIV-10" || !seen[0].PassAt.Equal(earlier.PassAt) || seen[0].Judgement != earlier.Judgement {
		t.Fatalf("alice, who sees PRIV, read %+v; want #7's issue PRIV-7, #10's issue PRIV-7, #10's check and judgement %d", seen[0], earlier.Judgement)
	}
	if seen[0].Waits != nil || seen[1].Waits == nil || *seen[1].Waits != "ruleset_not_cut_over" {
		t.Fatalf("the groups wait for %v and %v; want nothing and ruleset_not_cut_over", seen[0].Waits, seen[1].Waits)
	}
	if got := seen[1].LeftOut; len(got) != 2 || got[0].Reason != "stack_not_proven" || got[0].OwnReadiness != "check_not_passed" ||
		got[0].Check != "e2e PRIV-10" || got[1].Reason != "stack_not_proven" || got[1].OwnReadiness != "ready" {
		t.Fatalf("alice's stack rows = %+v; want #10's failed check and #11's ready marker", got)
	}
	hidden, _ := read("bob", query)
	if !reflect.DeepEqual(ids(hidden), want) || hidden[0].Members[0].Rank != (mergeBotRankV2{Known: true, HasIssue: true}) ||
		hidden[0].LeftOut[0] != (mergeBotLeftOutV2{Number: 10, Rank: mergeBotRankV2{Known: true, HasIssue: true}, Reason: "check_not_passed"}) {
		t.Fatalf("bob, who does not see PRIV, read %+v; want the same groups with nothing of PRIV's issue", hidden)
	}
	if got := hidden[1].LeftOut[0]; got.OwnReadiness != "check_not_passed" || got.Check != "" {
		t.Fatalf("bob's stack row = %+v; want the readiness reason without the private check", got)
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

func TestPublicQueueViewKeepsExactRefusalsOnTheirIssue(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedPeople(t, database, "alice", "bob")
	createTestProject(t, handler, "PRIV")
	seedExec(t, database, "a private project", `update projects set owner='alice',visibility='private' where key='PRIV'`)
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	const secretCheck = "unique-private-check"
	const request = "00000000-0000-4000-8000-000000000071"
	g := mergebot.Group{Repo: "example/project", ID: uuid.Must(uuid.NewV7()), PassAt: at,
		Judgement: storetest.Judgement(t, database.Pool, at), Mode: mergebot.ModePrint,
		LeftOut: []mergebot.LeftOut{{Number: 71, Head: strings.Repeat("a", 40),
			Rank:   mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "PRIV-71", Project: "PRIV"},
			Reason: mergebot.LeftOutIssueResultsNotPassed, Failing: []string{secretCheck},
			Refusals: []mergebot.CheckRefusal{{CheckID: secretCheck, Reason: "the check failed", RequestID: request}},
		}}}
	if ok, err := mergebotstore.New(database.Pool).RecordGroup(t.Context(), g); err != nil || !ok {
		t.Fatalf("record private refusal: %t %v", ok, err)
	}
	for _, login := range []string{"alice", "bob"} {
		answer := dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/groups?repo=example/project&day=2026-12-07", nil, login)
		if answer.Code != http.StatusOK || strings.Contains(answer.Body.String(), secretCheck) || strings.Contains(answer.Body.String(), request) {
			t.Fatalf("%s read private check/request detail: HTTP %d: %s", login, answer.Code, answer.Body)
		}
		var got mergeBotGroupsV2
		if err := json.Unmarshal(answer.Body.Bytes(), &got); err != nil || len(got.Groups) != 1 ||
			len(got.Groups[0].LeftOut) != 1 || got.Groups[0].LeftOut[0].Reason != "issue_results_not_passed" {
			t.Fatalf("ordinary queue telemetry lost: %s (%v)", answer.Body, err)
		}
	}
}
