package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestMergeBotJournalAnswersOnlyTheRequestedRepositoryAndDay(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	seedPeople(t, db, "alice")
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	id := stagingDayRow(t, db, "acme/widgets", day, []mergebot.Member{{Number: 7, Head: "head-7"}})
	other := stagingDayRow(t, db, "acme/other", day, []mergebot.Member{{Number: 8, Head: "head-8"}})
	seedExec(t, db, "queue journal", `insert into merge_bot_queue_actions(repo,staging,number,head,action,reason,intended_at,confirmed_at) values
		('acme/widgets',$1,7,'head-7','enqueue','',$3::timestamptz,$3::timestamptz + interval '1 second'),
		('acme/widgets',$1,7,'head-7','dequeue','',$3::timestamptz + interval '1 hour',null),
		('acme/other',$2,8,'head-8','enqueue','',$3::timestamptz,$3::timestamptz),
		('acme/widgets',$1,7,'head-7','removed','FAILED_CHECKS',$3::timestamptz + interval '25 hours',$3::timestamptz + interval '25 hours')`, id, other, day.Add(time.Hour))
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/journal?repo=ACME/Widgets&day=2026-12-07", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("journal = %d %s", response.Code, response.Body.String())
	}
	var body struct {
		Entries []struct {
			Number       int `json:"number"`
			Head, Action string
			ConfirmedAt  *time.Time `json:"confirmed_at"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Entries) != 2 || body.Entries[0].Number != 7 || body.Entries[0].Head != "head-7" || body.Entries[0].Action != "enqueue" || body.Entries[0].ConfirmedAt == nil || body.Entries[1].Action != "dequeue" || body.Entries[1].ConfirmedAt != nil {
		t.Fatalf("wrong journal: %s", response.Body.String())
	}
	for _, q := range []string{"repo=ACME/Widgets&day=2026-12-07", "repo=ACME/Widgets&day=bad"} {
		assertRankRouteRefusal(t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/journal?"+q, nil, ""), http.StatusUnauthorized, "NO_IDENTITY")
	}
	for _, tc := range []struct{ query, code string }{
		{"repo=acme&day=2026-12-07", "INVALID_REPOSITORY"},
		{"repo=acme/widgets&day=bad", "INVALID_QUERY"},
	} {
		assertRankRouteRefusal(t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/journal?"+tc.query, nil, "alice"), http.StatusBadRequest, tc.code)
	}
}

func TestMergeBotJournalIsFeatureOffWithoutRecords(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{noMergeBot: true})
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/journal?repo=acme/widgets&day=2026-12-07", nil, "alice")
	assertRankRouteRefusal(t, response, http.StatusNotFound, "FEATURE_OFF")
}
