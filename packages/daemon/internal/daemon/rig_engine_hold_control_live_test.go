//go:build e2e

package daemon

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func init() { registerEngineContractCase("hold-control", testEngineHoldControl) }

const (
	engineHoldSetting = "DISPATCH_TEST_HOLD_PUBLISH_TYPES=issue.updated"
	engineLoseSetting = "DISPATCH_TEST_LOSE_ANSWER_KINDS=architect_authority"
)

func testEngineHoldControl(t *testing.T) {
	r := startEngineContract(t)
	d := r.startDispatch("DISPATCH_TEST_HOOKS=1", engineHoldSetting, engineLoseSetting)
	tap := r.startTap(false)
	issue := createScratchDispatchIssue(t, d.base)
	subjects := func(kind string) []string {
		return []string{"notifications.dispatch.issue." + issue + "." + kind, "notifications.dispatch.issue.LEGION." + issue + "." + kind}
	}
	created := subjects("issue.created")
	creation := tap.await(created[0], "")
	tap.await(created[1], creation.EventID)

	ctx, cancel := replyContext(t)
	defer cancel()
	db, err := pgx.Connect(ctx, d.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)

	update := func(title string) string {
		t.Helper()
		status, answer := dispatchAnswerAs(t, d.base, http.MethodPatch, "/api/v1/issues/"+issue, map[string]string{"title": title}, asPerson)
		if status != http.StatusOK {
			t.Fatalf("update %s: HTTP %d: %s", issue, status, answer)
		}
		var id int64
		if err := db.QueryRow(ctx, `select id from events where issue_key = $1 and type = 'issue.updated' and payload->>'title' = $2`, issue, title).Scan(&id); err != nil {
			t.Fatalf("read committed update %s: %v", title, err)
		}
		return fmt.Sprintf("dispatch-%d", id)
	}

	heldID := update("held across restart")
	status, answer := dispatchAnswerAs(t, d.base, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]string{"body": "A comment committed after the held issue update."}, asPerson)
	if status != http.StatusCreated {
		t.Fatalf("comment on %s: HTTP %d: %s", issue, status, answer)
	}
	var later, count int64
	if err := db.QueryRow(ctx, `select coalesce(min(id), 0), count(*) from events where issue_key = $1 and type = 'comment.created'`, issue).Scan(&later, &count); err != nil || count != 1 {
		t.Fatalf("read the committed comment: id=%d count=%d err=%v", later, count, err)
	}
	laterID := fmt.Sprintf("dispatch-%d", later)
	if testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool {
		tap.requireRunning()
		return slices.ContainsFunc(tap.readRows(), func(row engineTapRow) bool {
			return row.EventID == heldID || row.EventID == laterID
		})
	}) {
		t.Fatalf("hold-control: %s or later event %s appeared before restart: %+v", heldID, laterID, tap.readRows())
	}
	var pending bool
	if err := db.QueryRow(ctx, `
		select count(*) = 2 and bool_and(published_at is null and attempt_count = 0
		    and next_attempt_at is null and publish_error is null and cardinality(published_destinations) is not distinct from 0)
		from events where 'dispatch-' || id in ($1, $2)`, heldID, laterID).Scan(&pending); err != nil || !pending {
		t.Fatalf("%s and %s were not untouched in the outbox: pending=%t, err=%v", heldID, laterID, pending, err)
	}

	updateSubjects, commentSubjects := subjects("issue.updated"), subjects("comment.created")
	r.restartDispatch()
	for i, subject := range updateSubjects {
		tap.await(subject, heldID)
		tap.await(commentSubjects[i], laterID)
	}
	r.restartDispatch(engineHoldSetting, engineLoseSetting)
	ungatedID := update("published without the test gate")
	for _, subject := range updateSubjects {
		tap.await(subject, ungatedID)
	}
	rows := tap.readRows()
	assertSubjects := func(id string, expected []string) {
		t.Helper()
		var actual []string
		for _, row := range rows {
			if row.EventID == id {
				actual = append(actual, row.Subject)
			}
		}
		slices.Sort(actual)
		if want := slices.Sorted(slices.Values(expected)); !slices.Equal(actual, want) {
			t.Fatalf("%s reached %v, want exactly once on each of %v", id, actual, want)
		}
	}
	assertSubjects(heldID, updateSubjects)
	assertSubjects(laterID, commentSubjects)
	assertSubjects(ungatedID, updateSubjects)
	index := func(id, subject string) int {
		return slices.IndexFunc(rows, func(row engineTapRow) bool {
			return row.EventID == id && row.Subject == subject
		})
	}
	for i, subject := range updateSubjects {
		if index(heldID, subject) >= index(laterID, commentSubjects[i]) {
			t.Fatalf("later event %s overtook %s on the %s subject family", laterID, heldID, subject)
		}
	}
	t.Logf("hold-control: %s and %s stayed pending for 10s, arrived once in order on both subject families after restart; %s arrived with the gate unset", heldID, laterID, ungatedID)
}
