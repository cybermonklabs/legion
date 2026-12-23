package main

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// recipientsCatchUpIssue is the issue of the catch-up template's events.
const recipientsCatchUpIssue = "CU-1"

// recipientsCatchUpBootTemplate holds a person's comment on CU-1 that a build before the static
// recipients wrote and published, a minute before the template was made, to the issue's subject
// and to session-boot's: no mark and no event_recipients row.
var recipientsCatchUpBootTemplate = storetest.Filled{
	Key: "Dispatch boot with an event an older build published",
	Fill: func(ctx context.Context, database *store.Store) error {
		for _, statement := range []string{
			`insert into projects (key, name, default_assignee) values ('CU', 'Catch-up', 'alice')`,
			`insert into issues (key, project_key, number, title, created_by, rank)
			 values ('` + recipientsCatchUpIssue + `', 'CU', 1, 'Catch-up', '{"kind":"user","id":"alice"}', 'U')`,
		} {
			if _, err := database.Pool.Exec(ctx, statement); err != nil {
				return fmt.Errorf("%s: %w", statement, err)
			}
		}
		_, err := insertOlderBuildsPublishedComment(ctx, database, "session-boot", "now() - interval '1 minute'")
		return err
	},
}

const (
	recipientsCatchUpBootLine = `msg="dispatch: caught up the recipients of the events an older build published"`
	recipientsCatchUpTickLine = `msg="dispatch: a tick of the recipients' catch-up pass wrote rows or waits on a hidden start"`
)

// TestDispatchBootAndTickWriteTheRowsOfWhatAnOlderBuildPublished boots Dispatch on a database whose
// one person's event an older build published to session-boot with no row, as the release that
// adds event_recipients first boots: the boot's catch-up pass writes the event's published row,
// and logs it, before the process listens. An event an older build publishes while the process
// serves, inserted published so this process's outbox does not route it, gets its row from the
// catch-up tick, which logs it.
func TestDispatchBootAndTickWriteTheRowsOfWhatAnOlderBuildPublished(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.OpenFilled(t, recipientsCatchUpBootTemplate)
	var booted int64
	if err := database.Pool.QueryRow(ctx, `select id from events where issue_key = $1`, recipientsCatchUpIssue).Scan(&booted); err != nil {
		t.Fatalf("read the template's event: %v", err)
	}
	if rows := publishedRecipients(t, ctx, database, booted); len(rows) != 0 {
		t.Fatalf("the template's event holds the rows %v before the boot; want none", rows)
	}

	process := startDispatchProcess(t, databaseURLOf(t, database))
	process.awaitLog(t, recipientsCatchUpBootLine)
	process.waitHealthy(t)
	if lines := process.logLines(recipientsCatchUpBootLine, "rows=1 "); len(lines) != 1 {
		t.Fatalf("the boot logged the catch-up pass's line with one row written %d times; want once:\n%s", len(lines), process.Output.String())
	}
	output := process.Output.String()
	passIdx, listeningIdx := strings.Index(output, recipientsCatchUpBootLine), strings.Index(output, process.listeningLine())
	if passIdx < 0 || listeningIdx < 0 || passIdx > listeningIdx {
		t.Fatalf("boot output has %s at %d and %s at %d; want the catch-up pass before listening:\n%s",
			recipientsCatchUpBootLine, passIdx, process.listeningLine(), listeningIdx, output)
	}
	if rows := publishedRecipients(t, ctx, database, booted); len(rows) != 1 || rows[0] != "session-boot" {
		t.Fatalf("after the boot the template's event holds the published rows %v; want session-boot's", rows)
	}

	ticked, err := insertOlderBuildsPublishedComment(ctx, database, "session-tick", "now()")
	if err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the catch-up tick to write the row of an event an older build published while the process serves", func() ([]string, bool) {
		rows := publishedRecipients(t, ctx, database, ticked)
		return rows, len(rows) == 1 && rows[0] == "session-tick"
	})
	process.awaitLog(t, recipientsCatchUpTickLine, "rows=1 ")
	t.Logf("the tick wrote the row of event %d, published at its insert, by %s",
		ticked, process.loggedAt(t, recipientsCatchUpTickLine, "rows=1 ").Format("15:04:05.000"))
}

// TestAStepOnProcessCatchesUpTheRecipientsBeforeItsGateOpens runs envoy-dispatch migrate, as a
// rollout with DISPATCH_MIGRATE_STEP=on does, over a database whose one person's event an older
// build published to session-boot with no row, then starts a step-on process on it. That process's
// boot pass writes the event's published row, and logs it, before its readiness gate opens: the
// build before keeps publishing until the roll ends, so every process of this build catches up
// before it serves, a step-on one as well as a step-off one.
func TestAStepOnProcessCatchesUpTheRecipientsBeforeItsGateOpens(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.OpenFilled(t, recipientsCatchUpBootTemplate)
	var booted int64
	if err := database.Pool.QueryRow(ctx, `select id from events where issue_key = $1`, recipientsCatchUpIssue).Scan(&booted); err != nil {
		t.Fatalf("read the template's event: %v", err)
	}
	env := stepEnvironment(t, database)
	releaseResult(t, env, 0, "", "migrate")

	process := stepProcess(t, database, env)
	waitReadyz(t, process)
	process.WaitForOutput(t, gateOpenedLine)
	if lines := process.logLines(recipientsCatchUpBootLine, "rows=1 "); len(lines) != 1 {
		t.Fatalf("the step-on boot logged the catch-up pass's line with one row written %d times; want once:\n%s", len(lines), process.Output.String())
	}
	output := process.Output.String()
	if passIdx, gateIdx := strings.Index(output, recipientsCatchUpBootLine), strings.Index(output, gateOpenedLine); passIdx < 0 || gateIdx < 0 || passIdx > gateIdx {
		t.Fatalf("boot output has %s at %d and %s at %d; want the catch-up pass before the gate opens:\n%s",
			recipientsCatchUpBootLine, passIdx, gateOpenedLine, gateIdx, output)
	}
	if rows := publishedRecipients(t, ctx, database, booted); len(rows) != 1 || rows[0] != "session-boot" {
		t.Fatalf("after the step-on boot the template's event holds the published rows %v; want session-boot's", rows)
	}
}

// insertOlderBuildsPublishedComment writes a person's comment.created on the catch-up issue as a
// build before the static recipients writes and publishes it: no mark and no row, published at
// the SQL time publishedAt to the issue's subject and to session's own, and answers its id.
func insertOlderBuildsPublishedComment(ctx context.Context, database *store.Store, session, publishedAt string) (int64, error) {
	var id int64
	err := database.Pool.QueryRow(ctx, `
		with appended as (
			insert into events (issue_key, seq, type, actor, payload, notify, created_at, published_at, published_destinations)
			values ($1, (select last_seq + 1 from issues where key = $1), 'comment.created', '{"kind":"user","id":"alice"}',
			        jsonb_build_object('id', $2::text), true, `+publishedAt+` - interval '1 second', `+publishedAt+`, $3)
			returning id, seq
		), owner as (
			update issues set last_seq = appended.seq from appended where issues.key = $1
		)
		select id from appended
	`, recipientsCatchUpIssue, uuid.NewString(), []string{
		contracts.DispatchIssueSubject("CU", recipientsCatchUpIssue, "comment.created"), contracts.LegacyAgentSubject(session),
	}).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("write %s's published comment: %w", session, err)
	}
	return id, nil
}

// publishedRecipients is the addressee of each published row of eventID, none of it written at the
// commit and each of a person's words, as the catch-up pass writes it; any other row of the event
// fails the test.
func publishedRecipients(t *testing.T, ctx context.Context, database *store.Store, eventID int64) []string {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
		select addressee_kind, addressee, reason, at_commit, person_words from event_recipients where event_id = $1 order by place
	`, eventID)
	if err != nil {
		t.Fatalf("read the rows of event %d: %v", eventID, err)
	}
	defer rows.Close()
	var addressees []string
	for rows.Next() {
		var kind, addressee, reason string
		var atCommit, personWords bool
		if err := rows.Scan(&kind, &addressee, &reason, &atCommit, &personWords); err != nil {
			t.Fatalf("read a row of event %d: %v", eventID, err)
		}
		if kind != "session" || reason != "published" || atCommit || !personWords {
			t.Fatalf("event %d holds the row (%s %s, %s, at_commit %t, person_words %t); want a session's published row of a person's words",
				eventID, kind, addressee, reason, atCommit, personWords)
		}
		addressees = append(addressees, addressee)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the rows of event %d: %v", eventID, err)
	}
	return addressees
}
