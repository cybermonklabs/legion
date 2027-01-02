//go:build twobuild

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheBuildBeforeTellsWhomARepeatedWriteReachedOnlyWhereItsRecordStands(t *testing.T) {
	t.Parallel()
	const reader = "twobuild-marks-reader"
	builds := newTwoBuildsOnThePreviousSchema(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	pool := builds.database.Pool
	project := uniqueProjectKey(t, "TWM")
	previous.createProject(t, project, "Repeated writes across a release")

	issueOn := func(p *dispatchProcess, title string) string {
		t.Helper()
		key, _ := p.createIssueIn(t, project, title, "Its start tells the agent that the issue goes to.")
		if _, err := pool.Exec(t.Context(), `update issues set route = $2 where key = $1`, key, "session:"+reader); err != nil {
			t.Fatalf("give %s its route: %v", key, err)
		}
		return key
	}
	start := func(p *dispatchProcess, issue string) model.WriteRecipients {
		t.Helper()
		header := asKeyed(dispatchTestLogin, "start-"+issue)
		header.Set("Prefer", `return=representation; include="dispatch-recipients"`)
		answer := p.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/status-change", jsonBody(t, map[string]any{"status": "in_progress"}), header)
		var written struct {
			Recipients *model.WriteRecipients `json:"write_recipients"`
		}
		if err := json.Unmarshal(answer.body, &written); answer.status != http.StatusOK || err != nil || written.Recipients == nil {
			t.Fatalf("the start of %s on the %s: %s (%v)", issue, builds.buildName(p), answer, err)
		}
		return *written.Recipients
	}
	tells := func(answer model.WriteRecipients) bool {
		return answer.Known && slices.ContainsFunc(answer.Items, func(item model.WriteRecipient) bool { return item.ID == reader })
	}
	date := func(events []int64, age time.Duration) {
		t.Helper()
		for _, statement := range []string{
			`update events set created_at = $2 where id = any($1)`,
			`update event_delivery_state set published_at = $2 where id = any($1)`,
		} {
			if _, err := pool.Exec(t.Context(), statement, events, time.Now().Add(-age)); err != nil {
				t.Fatalf("date the events %v %s back: %v", events, age, err)
			}
		}
	}

	older, younger := issueOn(previous, "Started two hours before the release"), issueOn(previous, "Started just before the release")
	first := map[string]model.WriteRecipients{older: start(previous, older), younger: start(previous, younger)}
	events := slices.Concat(first[older].EventIDs, first[younger].EventIDs)
	testwait.Until(t, "the build before to publish both starts", func() (string, bool) {
		var unpublished int
		err := pool.QueryRow(t.Context(), `select count(*) from event_delivery where id = any($1) and published_at is null`, events).Scan(&unpublished)
		return fmt.Sprintf("%d of %v unpublished (%v)", unpublished, events, err), err == nil && unpublished == 0
	})
	date(first[older].EventIDs, 2*time.Hour)
	builds.migrateLane(t, builds.executable)

	current := builds.startCurrent(t, nil)
	newer := issueOn(current, "Started on the release")
	first[newer] = start(current, newer)
	for issue, answer := range first {
		if !tells(answer) {
			t.Fatalf("the start of %s answers %+v, want it to name %s", issue, answer, reader)
		}
	}

	date(first[older].EventIDs, store.RecipientsKept+time.Hour)
	if _, err := store.DeleteUnlistedRecipients(t.Context(), pool, time.Now().Add(-store.RecipientsKept), func() bool { return false }); err != nil {
		t.Fatalf("delete the recipients of the old start: %v", err)
	}
	for _, repeat := range []struct {
		what, issue string
		known       bool
	}{
		{"a start that got old during the roll, whose recipients this build deleted", older, false},
		{"a start of the last hour before the release", younger, true},
		{"a start on this build", newer, false},
	} {
		again := start(previous, repeat.issue)
		if !slices.Equal(again.EventIDs, first[repeat.issue].EventIDs) {
			t.Errorf("%s, repeated on the build before, answers the events %v, want %v", repeat.what, again.EventIDs, first[repeat.issue].EventIDs)
		}
		if again.Known != repeat.known || repeat.known && !tells(again) {
			t.Errorf("%s, repeated on the build before, answers %+v, want it to say whom it told: %t", repeat.what, again, repeat.known)
		}
	}
}
