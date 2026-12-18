package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// A discarded follower's member is told its group ahead's run and the discard reason, and that it
// is not at fault; a group ahead that started no run is named as such, never as a run of the member.
func TestMergeBotTellerNamesTheGroupAheadAndItsRunForADiscardedFollower(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, mode, run string
		left            mergebot.StagingLeft
	}{
		{name: "group ahead with a run", mode: mergebot.ModeLand, run: "Run of the group ahead: https://github.com/acme/widgets/actions/runs/41\n",
			left: mergebot.StagingLeft{Run: 41, Test: "the group ahead, staging s-a, ended leaves after run 41"}},
		{name: "group ahead with no run", mode: mergebot.ModeStage, run: "Run of the group ahead: none (it started no run)\n",
			left: mergebot.StagingLeft{Test: "the group ahead, staging s-a, ended conflict"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			left := tc.left
			left.Repo, left.Staging, left.Number, left.Head, left.Reason = "acme/widgets", uuid.Must(uuid.NewV7()), 3, strings.Repeat("c", 40), mergebot.LeftDiscarded
			body, err := mergeBotTellBody(left, tc.mode)
			if err != nil {
				t.Fatal(err)
			}
			for _, text := range []string{
				"#3 at cccccccccccc left merge bot staging " + left.Staging.String() + " on acme/widgets.\n",
				"Reason: its group ahead can no longer merge as this staging tested it. This pull request is not at fault and goes into the next group.\n",
				tc.run,
				"Discard: " + left.Test + ".\n",
			} {
				if !strings.Contains(body, text) {
					t.Errorf("body does not contain %q:\n%s", text, body)
				}
			}
			if strings.Contains(body, "Failed test") || strings.Contains(body, "Run: ") {
				t.Errorf("a discarded member's body names a failed test or a run of its own:\n%s", body)
			}
		})
	}
}

// The staging route answers each departure reason the store writes, as the committed document
// declares: a member not ready when the bot read it again and a discarded follower's member too.
func TestMergeBotStagingRouteAnswersEveryStoredDepartureReason(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	members := []mergebot.Member{{Number: 9, Head: "head-nine"}, {Number: 10, Head: "head-ten"}}
	id := stagingDayRow(t, db, "acme/widgets", day, members)
	seedExec(t, db, "departures", `insert into merge_bot_staging_left values
		('acme/widgets',$1,9,'head-nine','','not_ready',0,'review requested'),
		('acme/widgets',$1,10,'head-ten','','discarded',41,'the group ahead, staging s-a, ended leaves after run 41')`, id)
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/staging?repo=acme/widgets&day=2026-12-07", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("staging day = %d %s", response.Code, response.Body.String())
	}
	newTourContract(t).hold(t, apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: "/api/v2/merge-bot/staging"}, Version: apiV2}, response)
	var report mergeBotStagingsV2
	if err := json.Unmarshal(response.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Stagings) != 1 || !slices.Equal(report.Stagings[0].Left, []mergeBotStagingLeftV2{
		{Number: 9, Head: "head-nine", Reason: mergebot.LeftNotReady, Test: "review requested"},
		{Number: 10, Head: "head-ten", Reason: mergebot.LeftDiscarded, Run: 41, Test: "the group ahead, staging s-a, ended leaves after run 41"},
	}) {
		t.Fatalf("departures = %+v", report.Stagings)
	}
}
