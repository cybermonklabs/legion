//go:build testhooks

package delivery_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/mergebot"
	"github.com/cybermonklabs/legion/dispatch/internal/mergebot/mergebotstore"
	"github.com/cybermonklabs/legion/dispatch/internal/mergewindow"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func TestMergeBotStageAcceptanceRefusalStaysAReadinessReason(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.New(day)})
	apitest.SeedPeople(t, database, "alice", "bob")
	apitest.CreateTestProject(t, handler, "PRIV")
	apitest.SeedExec(t, database, "private project", `update projects set owner='alice',visibility='private' where key='PRIV'`)
	rank := mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "PRIV-7", Project: "PRIV", BoardRank: "a0"}
	previous := stagingDayRow(t, database, "acme/widgets", day, []mergebot.Member{{Number: 7, Head: "head-seven", Rank: rank}})
	passAt := day.Add(2 * time.Hour)
	group := mergebot.Group{
		Repo: "acme/widgets", ID: uuid.Must(uuid.NewV7()), PassAt: passAt,
		Judgement: storetest.Judgement(t, database.Pool, passAt), BaseSHA: "base", Size: 4, Mode: mergebot.ModeStage,
		LeftOut: []mergebot.LeftOut{{Number: 7, Rank: rank, Reason: mergebot.LeftOutIssueAcceptanceNotPassed}},
	}
	if recorded, err := mergebotstore.New(database.Pool).RecordGroup(t.Context(), group); err != nil || !recorded {
		t.Fatalf("record stage refusal: %t %v", recorded, err)
	}
	query := "repo=acme/widgets&day=" + day.Format(time.DateOnly)
	for _, login := range []string{"alice", "bob"} {
		groups := botDayJSON(t, handler, "groups", login, query)["groups"].([]any)
		if len(groups) != 1 {
			t.Fatalf("stage groups as %s = %+v", login, groups)
		}
		current := groups[0].(map[string]any)
		left := current["left_out"].([]any)
		if current["mode"] != "stage" || len(current["members"].([]any)) != 0 || len(left) != 1 {
			t.Fatalf("stage acceptance decision lost as %s: %+v", login, current)
		}
		refusal := left[0].(map[string]any)
		if refusal["number"] != float64(7) || refusal["reason"] != "issue_acceptance_not_passed" || refusal["check"] != "" || refusal["fact"] != "" {
			t.Fatalf("fixed acceptance refusal lost or exposed private evidence as %s: %+v", login, refusal)
		}
		stagings := botDayJSON(t, handler, "staging", login, query)["stagings"].([]any)
		if len(stagings) != 1 {
			t.Fatalf("historical staging disappeared as %s: %+v", login, stagings)
		}
		history := stagings[0].(map[string]any)
		if history["id"] != previous.String() || len(history["members"].([]any)) != 1 || len(history["left"].([]any)) != 0 {
			t.Fatalf("acceptance refusal became historical departure blame as %s: %+v", login, history)
		}
		member := history["members"].([]any)[0].(map[string]any)
		seenRank := member["rank"].(map[string]any)
		if member["number"] != float64(7) || (login == "alice" && seenRank["issue_key"] != "PRIV-7") || (login == "bob" && (seenRank["issue_key"] != "" || seenRank["project"] != "" || seenRank["board_rank"] != "")) {
			t.Fatalf("historical member privacy changed as %s: %+v", login, member)
		}
	}
}
