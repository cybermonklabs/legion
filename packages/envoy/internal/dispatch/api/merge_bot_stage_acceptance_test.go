package api

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMergeBotStageAcceptanceRefusalStaysAReadinessReason(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedPeople(t, database, "alice", "bob")
	createTestProject(t, handler, "PRIV")
	seedExec(t, database, "private project", `update projects set owner='alice',visibility='private' where key='PRIV'`)
	seedRelationshipHead(t, database, "acme/widgets", 7, "head-seven", "PRIV-7")
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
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
	const query = "repo=acme/widgets&day=2026-12-07"
	for _, login := range []string{"alice", "bob"} {
		groups := botDayJSON(t, handler, "groups", login, query)["groups"].([]any)
		if len(groups) != 1 {
			t.Fatalf("stage groups as %s = %+v", login, groups)
		}
		current := groups[0].(map[string]any)
		left := current["left_out"].([]any)
		wantMembers := 1
		if login == "bob" {
			wantMembers = 0
		}
		if current["mode"] != "stage" || len(current["members"].([]any)) != 0 || len(left) != wantMembers {
			t.Fatalf("stage acceptance visibility as %s: %+v", login, current)
		}
		if login == "alice" {
			refusal := left[0].(map[string]any)
			if refusal["number"] != float64(7) || refusal["reason"] != "issue_acceptance_not_passed" || refusal["check"] != "" || refusal["fact"] != "" {
				t.Fatalf("fixed acceptance refusal changed: %+v", refusal)
			}
		}
		stagings := botDayJSON(t, handler, "staging", login, query)["stagings"].([]any)
		if len(stagings) != 1 {
			t.Fatalf("historical staging disappeared as %s: %+v", login, stagings)
		}
		history := stagings[0].(map[string]any)
		if history["id"] != previous.String() || len(history["members"].([]any)) != wantMembers || len(history["left"].([]any)) != 0 {
			t.Fatalf("acceptance refusal became historical departure blame as %s: %+v", login, history)
		}
		if login == "alice" {
			member := history["members"].([]any)[0].(map[string]any)
			if member["number"] != float64(7) || member["rank"].(map[string]any)["issue_key"] != "PRIV-7" {
				t.Fatalf("historical member changed: %+v", member)
			}
		}
	}
}
