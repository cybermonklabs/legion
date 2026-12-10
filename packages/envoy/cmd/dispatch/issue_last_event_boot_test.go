package main

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// issueLastEventFillFailedLine is the line the boot logs before it exits on a failed fill of
// issue_last_event (openDatabase).
const issueLastEventFillFailedLine = `msg="dispatch: fill issue_last_event for the events stored before this release"`

// TestDispatchExitsBeforeListeningWhenTheIssueLastEventFillFails holds the boot to #6938's rule
// for the fill of issue_last_event, which plan v94 keeps: the fill runs after the migrations and
// before the server listens, and a process whose fill fails exits 1 without ever listening, so the
// lists of GET /api/v2/issues, which read issue_last_event with no test of a fill, are served only
// over a full table. The database holds an issue with an event and no row of issue_last_event, the
// state the migrations leave over events stored before their triggers, and a trigger the test plants
// on issue_last_event refuses every insert, so the fill's first batch fails. The process logs the
// fill's failure, exits 1, and never logs that it listens. Its control is the same database with the
// planted trigger dropped: the process fills the row and serves.
func TestDispatchExitsBeforeListeningWhenTheIssueLastEventFillFails(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	project := uniqueProjectKey(t, "LEFL")
	key := project + "-1"
	for _, statement := range []string{
		fmt.Sprintf(`insert into projects (key, name, default_assignee) values ('%s', 'Last event fill', 'alice')`, project),
		fmt.Sprintf(`insert into issues (key, project_key, number, title, created_by, rank) values ('%s', '%s', 1, 'Unfilled', '{"kind":"user","id":"alice"}', 'U')`, key, project),
		fmt.Sprintf(`insert into events (issue_key, seq, type, actor, payload, notify) values ('%s', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{}', false)`, key),
		fmt.Sprintf(`delete from issue_last_event where key = '%s'`, key),
		`create function issue_last_event_fill_refused() returns trigger language plpgsql as $$
		 begin raise exception 'the test refuses every insert into issue_last_event'; end $$`,
		`create trigger issue_last_event_fill_refused before insert on issue_last_event
		 for each row execute function issue_last_event_fill_refused()`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("stage the unfilled issue: %v", err)
		}
	}
	databaseURL := databaseURLOf(t, database)

	process := startDispatchProcess(t, databaseURL)
	testwait.Until(t, "the process to exit once its fill of issue_last_event failed", func() (fmt.Stringer, bool) {
		select {
		case <-process.Exited:
			return process.Output, true
		default:
			return process.Output, false
		}
	})
	output := process.Output.String()
	if code := process.Cmd.ProcessState.ExitCode(); code != 1 {
		t.Errorf("the process exited %d, want 1:\n%s", code, output)
	}
	if !process.logged(issueLastEventFillFailedLine) {
		t.Errorf("the process did not log the fill's failure (%s):\n%s", issueLastEventFillFailedLine, output)
	}
	if process.logged(`msg="dispatch: listening"`) {
		t.Errorf("the process listened before it exited on a failed fill:\n%s", output)
	}

	if _, err := database.Pool.Exec(ctx, `drop trigger issue_last_event_fill_refused on issue_last_event`); err != nil {
		t.Fatalf("drop the planted trigger: %v", err)
	}
	control := startDispatchProcess(t, databaseURL)
	control.waitHealthy(t)
	var filled bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from issue_last_event where key = $1)`, key).Scan(&filled); err != nil || !filled {
		t.Fatalf("after the control's boot %s has a row of issue_last_event = %t (%v), want its row", key, filled, err)
	}
}
