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
	// One row per unit: a pull request merged by its own call, confirmed after midnight; one found
	// done; one refused, with its failure posted; a two-layer stack; a success posted after
	// midnight and not yet confirmed; the drained row; a row written and not yet posted. Rows of
	// another repository and of the next day stay out.
	seedExec(t, db, "merge journal", `insert into merge_bot_merges(repo,staging,action,main_before,intended_at,posted_at,confirmed_at,refused_kind,refused_reason,refused_at,failure_posted_at,stack_request,layers) values
		('acme/widgets',$1,'success_posted','main-5',$3::timestamptz - interval '2 hours',$3::timestamptz - interval '119 minutes',$3::timestamptz - interval '59 minutes','','',null,null,'','[{"number":6,"head":"head-6","commit":"squash-6"}]'),
		('acme/widgets',$1,'success_posted','squash-6',$3::timestamptz - interval '3 hours',$3::timestamptz - interval '30 minutes',null,'','',null,null,'','[{"number":14,"head":"head-14","commit":""}]'),
		('acme/widgets',$1,'found_done','squash-6',$3::timestamptz,$3::timestamptz + interval '1 second',$3::timestamptz + interval '2 seconds','','',null,null,'','[{"number":7,"head":"head-7","commit":"squash-7","landed_at":"2026-12-07T01:00:01Z"}]'),
		('acme/widgets',$1,'failure_posted','squash-7',$3::timestamptz + interval '1 hour',$3::timestamptz + interval '1 hour 1 second',null,'github_refused','Pull Request is not mergeable',
			$3::timestamptz + interval '1 hour 2 seconds',$3::timestamptz + interval '1 hour 3 seconds','','[{"number":9,"head":"head-9","commit":""}]'),
		('acme/widgets',$1,'success_posted','squash-7',$3::timestamptz + interval '3 hours',$3::timestamptz + interval '3 hours 1 second',$3::timestamptz + interval '3 hours 5 seconds','','',null,null,'request-12',
			'[{"number":11,"head":"head-11","commit":"squash-11","landed_at":"2026-12-07T04:00:02Z"},{"number":12,"head":"head-12","commit":"squash-12","landed_at":"2026-12-07T04:00:03Z"}]'),
		('acme/widgets',null,'drained','',$3::timestamptz + interval '4 hours',null,null,'','',null,null,'','[]'),
		('acme/widgets',$1,'merge','squash-12',$3::timestamptz + interval '5 hours',null,null,'','',null,null,'','[{"number":13,"head":"head-13","commit":""}]'),
		('acme/other',$2,'success_posted','base',$3::timestamptz,$3::timestamptz,$3::timestamptz,'','',null,null,'','[{"number":8,"head":"head-8","commit":"squash-8"}]'),
		('acme/widgets',$1,'merge','squash-12',$3::timestamptz + interval '25 hours',null,null,'','',null,null,'','[{"number":10,"head":"head-10","commit":""}]')`, id, other, day.Add(time.Hour))
	// Each row's id, by its bottom layer's number, or "drained".
	ids := map[string]int64{}
	rows, err := db.Pool.Query(t.Context(), `select id,coalesce(layers->0->>'number','drained') from merge_bot_merges where repo='acme/widgets'`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var row int64
		var name string
		if err := rows.Scan(&row, &name); err != nil {
			t.Fatal(err)
		}
		ids[name] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/journal?repo=ACME/Widgets&day=2026-12-07", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("journal = %d %s", response.Code, response.Body.String())
	}
	// The answer is compared whole, key by key, because clients read these fields by name.
	layer := func(number int, commit, landed string) string {
		return fmt.Sprintf(`{"number":%d,"head":"head-%d","commit":%q,"landed_at":%s,"watch_ended_at":null}`, number, number, commit, landed)
	}
	type refusal struct{ kind, reason, at, failed string }
	none := refusal{at: "null", failed: "null"}
	entry := func(row, staging, action, main, layers string, refused refusal, intended, posted, confirmed string) string {
		return fmt.Sprintf(`{"id":%d,"staging":%q,"action":%q,"main_before":%q,"layers":[%s],"refused_kind":%q,"refused_reason":%q,"intended_at":%q,"posted_at":%s,"confirmed_at":%s,"refused_at":%s,"failure_posted_at":%s,"request_lost_at":null}`,
			ids[row], staging, action, main, layers, refused.kind, refused.reason, intended, posted, confirmed, refused.at, refused.failed)
	}
	want := `{"entries":[` +
		entry("14", id.String(), "success_posted", "squash-6", layer(14, "", "null"), none, "2026-12-06T22:00:00Z", `"2026-12-07T00:30:00Z"`, "null") + `,` +
		entry("6", id.String(), "success_posted", "main-5", layer(6, "squash-6", "null"), none, "2026-12-06T23:00:00Z", `"2026-12-06T23:01:00Z"`, `"2026-12-07T00:01:00Z"`) + `,` +
		entry("7", id.String(), "found_done", "squash-6", layer(7, "squash-7", `"2026-12-07T01:00:01Z"`), none, "2026-12-07T01:00:00Z", `"2026-12-07T01:00:01Z"`, `"2026-12-07T01:00:02Z"`) + `,` +
		entry("9", id.String(), "failure_posted", "squash-7", layer(9, "", "null"), refusal{"github_refused", "Pull Request is not mergeable", `"2026-12-07T02:00:02Z"`, `"2026-12-07T02:00:03Z"`},
			"2026-12-07T02:00:00Z", `"2026-12-07T02:00:01Z"`, "null") + `,` +
		entry("11", id.String(), "success_posted", "squash-7", layer(11, "squash-11", `"2026-12-07T04:00:02Z"`)+","+layer(12, "squash-12", `"2026-12-07T04:00:03Z"`), none,
			"2026-12-07T04:00:00Z", `"2026-12-07T04:00:01Z"`, `"2026-12-07T04:00:05Z"`) + `,` +
		entry("drained", "", "drained", "", "", none, "2026-12-07T05:00:00Z", "null", "null") + `,` +
		entry("13", id.String(), "merge", "squash-12", layer(13, "", "null"), none, "2026-12-07T06:00:00Z", "null", "null") + `]}`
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
