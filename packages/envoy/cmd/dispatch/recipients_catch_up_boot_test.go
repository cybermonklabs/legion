package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const recipientsCatchUpIssue = "CU-1"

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

var (
	recipientsCatchUpBootLine = logLine("dispatch: caught up the recipients of the events an older build published")
	recipientsCatchUpTickLine = logLine("dispatch: a tick of the recipients' catch-up pass wrote rows or waits on a hidden start")
)

// The tick's event is inserted published so this process's outbox does not route it.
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
	process.awaitLoggedLine(t, recipientsCatchUpBootLine)
	process.waitHealthy(t)
	process.awaitLinesQueuedSoFar(t)
	if lines := process.linesMatching(recipientsCatchUpBootLine.with("rows", "1")); len(lines) != 1 {
		t.Fatalf("the boot logged the catch-up pass's line with one row written %d times; want once:\n%s", len(lines), process.Output.String())
	}
	caughtUp, listening := process.logIndex(recipientsCatchUpBootLine), process.logIndex(process.listeningWant())
	if caughtUp < 0 || listening < 0 || caughtUp > listening {
		t.Fatalf("the boot's line %s is line %d of its log and its listening line is line %d; want the catch-up pass before listening:\n%s",
			recipientsCatchUpBootLine, caughtUp, listening, process.Output.String())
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
	process.awaitLoggedLine(t, recipientsCatchUpTickLine.with("rows", "1"))
	t.Logf("the tick wrote the row of event %d, published at its insert, by %s",
		ticked, process.loggedLineAt(t, recipientsCatchUpTickLine.with("rows", "1")).Format("15:04:05.000"))
}

func TestAnAPIProcessAloneListsWhatAnOlderBuildPublished(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.OpenFilled(t, recipientsCatchUpBootTemplate)
	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: map[string]string{"DISPATCH_ROLES": "api"}})
	process.waitHealthy(t)
	if comments := listedComments(t, process, "session-boot"); comments != 1 {
		t.Fatalf("once the api process serves, session-boot's answers list %d comments; want the one an older build published before it started", comments)
	}

	if _, err := insertOlderBuildsPublishedComment(ctx, database, "session-tick", "now()"); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "session-tick's answers to list the comment an older build published while the api process serves", func() (int, bool) {
		comments := listedComments(t, process, "session-tick")
		return comments, comments == 1
	})
}

func listedComments(t *testing.T, process *dispatchProcess, session string) int {
	t.Helper()
	var page struct {
		Items []struct{ Kind string }
	}
	body := process.call(t, http.MethodGet, "/api/v2/agents/"+session+"/answers", "", http.StatusOK)
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("read %s's answers: %v: %s", session, err, body)
	}
	comments := 0
	for _, item := range page.Items {
		if item.Kind == "comment" {
			comments++
		}
	}
	return comments
}

// Older builds keep publishing until the rollout ends, so step-on processes must
// catch up before serving.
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
	process.awaitLoggedLine(t, gateOpenedLine)
	if lines := process.linesMatching(recipientsCatchUpBootLine.with("rows", "1")); len(lines) != 1 {
		t.Fatalf("the step-on boot logged the catch-up pass's line with one row written %d times; want once:\n%s", len(lines), process.Output.String())
	}
	if passIdx, gateIdx := process.logIndex(recipientsCatchUpBootLine), process.logIndex(gateOpenedLine); passIdx < 0 || gateIdx < 0 || passIdx > gateIdx {
		t.Fatalf("the boot logged %s at line %d and %s at line %d; want the catch-up pass before the gate opens:\n%s",
			recipientsCatchUpBootLine, passIdx, gateOpenedLine, gateIdx, process.Output.String())
	}
	if rows := publishedRecipients(t, ctx, database, booted); len(rows) != 1 || rows[0] != "session-boot" {
		t.Fatalf("after the step-on boot the template's event holds the published rows %v; want session-boot's", rows)
	}
}

func insertOlderBuildsPublishedComment(ctx context.Context, database *store.Store, session, publishedAt string) (int64, error) {
	var id int64
	err := database.Pool.QueryRow(ctx, `
		with made as (
			insert into comments (id, issue_key, author, body)
			values ($2, $1, '{"kind":"user","id":"alice"}', 'Published by an older build')
		), appended as (
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			values ($1, (select last_seq + 1 from issues where key = $1), 'comment.created', '{"kind":"user","id":"alice"}',
			        jsonb_build_object('id', $2::text), true, `+publishedAt+` - interval '1 second')
			returning id, seq
		), delivered as (
			insert into event_delivery_state (id, published_at, published_destinations) select id, `+publishedAt+`, $3::text[] from appended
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
