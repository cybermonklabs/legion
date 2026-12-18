package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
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
	seedExec(t, db, "merge journal", `insert into merge_bot_merges(repo,staging,number,head,intended_at,confirmed_at,commit_sha,revoked_at,failure,stack_top,stack_request) values
		('acme/widgets',$1,6,'head-6',$3::timestamptz - interval '2 hours',$3::timestamptz - interval '59 minutes','squash-6',null,'',0,''),
		('acme/widgets',$1,7,'head-7',$3::timestamptz,$3::timestamptz + interval '1 second','squash-7',null,'',0,''),
		('acme/widgets',$1,9,'head-9',$3::timestamptz + interval '1 hour',null,'',$3::timestamptz + interval '2 hours','Pull Request is not mergeable',0,''),
		('acme/widgets',$1,11,'head-11',$3::timestamptz + interval '3 hours',$3::timestamptz + interval '3 hours 5 seconds','squash-11',null,'',12,'request-12'),
		('acme/widgets',$1,12,'head-12',$3::timestamptz + interval '3 hours',$3::timestamptz + interval '3 hours 5 seconds','squash-12',null,'',12,'request-12'),
		('acme/other',$2,8,'head-8',$3::timestamptz,$3::timestamptz,'squash-8',null,'',0,''),
		('acme/widgets',$1,10,'head-10',$3::timestamptz + interval '25 hours',null,'',null,'',0,'')`, id, other, day.Add(time.Hour))
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/journal?repo=ACME/Widgets&day=2026-12-07", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("journal = %d %s", response.Code, response.Body.String())
	}
	// The answer is compared whole, key by key, because clients read these fields by name.
	entry := func(number int, head, commit string, top int, failure, at, confirmed, revoked string) string {
		return fmt.Sprintf(`{"staging":%q,"number":%d,"head":%q,"commit":%q,"stack_top":%d,"failure":%q,"at":%q,"confirmed_at":%s,"revoked_at":%s}`,
			id.String(), number, head, commit, top, failure, at, confirmed, revoked)
	}
	want := `{"entries":[` +
		entry(6, "head-6", "squash-6", 0, "", "2026-12-06T23:00:00Z", `"2026-12-07T00:01:00Z"`, "null") + `,` +
		entry(7, "head-7", "squash-7", 0, "", "2026-12-07T01:00:00Z", `"2026-12-07T01:00:01Z"`, "null") + `,` +
		entry(9, "head-9", "", 0, "Pull Request is not mergeable", "2026-12-07T02:00:00Z", "null", `"2026-12-07T03:00:00Z"`) + `,` +
		entry(11, "head-11", "squash-11", 12, "", "2026-12-07T04:00:00Z", `"2026-12-07T04:00:05Z"`, "null") + `,` +
		entry(12, "head-12", "squash-12", 12, "", "2026-12-07T04:00:00Z", `"2026-12-07T04:00:05Z"`, "null") + `]}`
	var got, expected any
	if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(want), &expected); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, expected) {
		t.Fatalf("journal answer:\n%s\nwant:\n%s", response.Body.String(), want)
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
