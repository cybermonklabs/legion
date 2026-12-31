//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// outboxMarkLock is the advisory lock the test's trigger holds an outbox's marks behind.
const outboxMarkLock int64 = 0x4F5554424F584D4B

func commentEvent(t *testing.T, builds *twoBuilds, writer *dispatchProcess, issue, body string) int64 {
	t.Helper()
	answer := writer.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", fmt.Sprintf(`{"body":%q}`, body), http.StatusCreated)
	var comment struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(answer, &comment); err != nil || comment.ID == "" {
		t.Fatalf("read the comment the %s answered: %s (%v)", builds.buildName(writer), answer, err)
	}
	var id int64
	if err := builds.database.Pool.QueryRow(t.Context(), `
		select id from events where type = 'comment.created' and payload ->> 'id' = $1
	`, comment.ID).Scan(&id); err != nil {
		t.Fatalf("read the event of comment %s: %v", comment.ID, err)
	}
	return id
}

func storedTopicSends(t *testing.T, js natsgo.JetStreamContext, event int64) map[string]int {
	t.Helper()
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	stored := map[string]int{}
	for sequence := info.State.FirstSeq; sequence <= info.State.LastSeq && info.State.Msgs > 0; sequence++ {
		message, err := js.GetMsg(bus.Stream, sequence)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		var item contracts.Envelope
		if json.Unmarshal(message.Data, &item) == nil && item.SourceEventID == fmt.Sprint(event) && strings.HasPrefix(message.Subject, bus.DispatchTopicPrefix) {
			stored[message.Subject]++
		}
	}
	return stored
}

func requireStoredOnce(t *testing.T, js natsgo.JetStreamContext, event int64) {
	t.Helper()
	stored := storedTopicSends(t, js, event)
	if len(stored) != 2 {
		t.Fatalf("the stream holds event %d on %v, want it on both of its issue's subjects", event, stored)
	}
	for subject, copies := range stored {
		if copies != 1 {
			t.Errorf("the stream holds event %d %d times on %s, want once", event, copies, subject)
		}
	}
}

func holdOutboxMarks(t *testing.T, builds *twoBuilds, issue string) (held pgx.Tx, backend int32) {
	t.Helper()
	if _, err := builds.database.Pool.Exec(t.Context(), `
		create function outbox_mark_boundary() returns trigger language plpgsql as $$
		begin perform pg_advisory_xact_lock(`+fmt.Sprint(outboxMarkLock)+`); return new; end $$;
		create trigger outbox_mark_boundary before update of published_at on events
		for each row when (old.issue_key = '`+issue+`' and old.published_at is null and new.published_at is not null)
		execute function outbox_mark_boundary()`); err != nil {
		t.Fatal(err)
	}
	held, err := builds.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Rollback(context.Background()) })
	if err := held.QueryRow(t.Context(), `select pg_backend_pid() from pg_advisory_xact_lock($1)`, outboxMarkLock).Scan(&backend); err != nil {
		t.Fatal(err)
	}
	return held, backend
}

// killBeforeMark kills publisher once its record waits on the held mark, and ends that record's
// backend, which goes on waiting after its client is gone and would commit the mark once the lock
// is let go.
func killBeforeMark(t *testing.T, builds *twoBuilds, publisher *dispatchProcess, blocker int32) {
	t.Helper()
	waiting := func() int {
		var count int
		if err := builds.database.Pool.QueryRow(t.Context(), `
			select count(*) from pg_stat_activity
			where datname = current_database() and `+lockwaittest.Waiting+` and $1 = any(pg_blocking_pids(pid))
		`, blocker).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	testwait.Until(t, "the "+builds.buildName(publisher)+"'s record waiting on the held mark", func() (int, bool) {
		count := waiting()
		return count, count != 0
	})
	if err := publisher.Cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the killed publisher's exit", publisher.Exited)
	if _, err := builds.database.Pool.Exec(t.Context(), `
		select pg_terminate_backend(pid, 5000) from pg_stat_activity
		where datname = current_database() and $1 = any(pg_blocking_pids(pid))
	`, blocker); err != nil {
		t.Fatalf("end the killed publisher's waiting record: %v", err)
	}
	testwait.Until(t, "no record left waiting on the held mark", func() (int, bool) {
		count := waiting()
		return count, count == 0
	})
}

func sendKilledBeforeMark(t *testing.T, builds *twoBuilds, js natsgo.JetStreamContext, writer, publisher *dispatchProcess, issue, body string) int64 {
	t.Helper()
	held, blocker := holdOutboxMarks(t, builds, issue)
	event := commentEvent(t, builds, writer, issue, body)
	testwait.Until(t, fmt.Sprintf("the stream storing event %d on both issue subjects", event), func() (map[string]int, bool) {
		stored := storedTopicSends(t, js, event)
		return stored, len(stored) == 2
	})
	killBeforeMark(t, builds, publisher, blocker)
	var marked bool
	if err := builds.database.Pool.QueryRow(t.Context(), `select published_at is not null from events where id = $1`, event).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	if marked {
		t.Fatalf("setup: the killed %s marked event %d", builds.buildName(publisher), event)
	}
	if err := held.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := builds.database.Pool.Exec(t.Context(), `drop function outbox_mark_boundary() cascade`); err != nil {
		t.Fatal(err)
	}
	return event
}

func TestAnEventOneBuildSentAndDidNotMarkIsStoredOnceAfterTheOtherTakesTheHold(t *testing.T) {
	t.Parallel()
	if dump := os.Getenv("DISPATCH_TEST_TWOBUILD_DUMP"); dump != "" {
		writeTwoBuildSnapshot(t, dump)
		return
	}
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	conn := testnats.Connect(t, builds.nats)
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	previous := builds.startPrevious(t, nil)
	previous.awaitLoggedLine(t, outboxHoldTookLine)
	current := builds.startCurrent(t, nil)
	project := uniqueProjectKey(t, "ROLL")
	previous.createProject(t, project, "The outbox across a roll")
	issue, _ := previous.createIssueIn(t, project, "Across the roll", "")
	waitForEveryEventPublished(t, builds.database)

	sentByPrevious := sendKilledBeforeMark(t, builds, js, current, previous, issue, "Sent by the previous build.")
	current.awaitLoggedLine(t, outboxHoldTookLine)
	waitForEveryEventPublished(t, builds.database)
	requireStoredOnce(t, js, sentByPrevious)

	previous = builds.startPrevious(t, nil)
	sentByCurrent := sendKilledBeforeMark(t, builds, js, previous, current, issue, "Sent by this tree's build.")
	previous.awaitLoggedLine(t, outboxHoldTookLine)
	waitForEveryEventPublished(t, builds.database)
	requireStoredOnce(t, js, sentByCurrent)
	stop(t, previous)
}

func writeTwoBuildSnapshot(t *testing.T, dump string) {
	t.Helper()
	build := openPreviousBuild(t)
	database := laneDatabaseAfter(t, build, twoBuildCurrentBeside(t, build))
	requireEarlierBuildFirst(t, database, build.commit)
	ctx := testwait.Context(t)
	config := database.Pool.Config()
	dsn := config.ConnString()
	if os.Getenv(twoBuildSnapshotEnv) == "1" {
		changed, err := database.Pool.Exec(ctx, `update projects set name = name || ' (changed in restore)' where key = (select min(key) from projects)`)
		if err != nil || changed.RowsAffected() != 1 {
			t.Fatalf("change one restored project: %v", err)
		}
	}
	command := exec.CommandContext(ctx, "pg_dump", "--restrict-key=twobuild", "--file="+dump, dsn)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("dump the two-build template database: %v\n%s", err, output)
	}
	if os.Getenv(twoBuildSnapshotEnv) == "1" {
		return
	}
	testwait.Returns(t, "close the original template clone", database.Pool.Close)
	if err := storetest.WaitForNoClientSessions(t, dsn); err != nil {
		t.Fatalf("wait for the original template clone to close: %v", err)
	}
	admin, err := pgx.Connect(ctx, os.Getenv(storetest.DatabaseURLEnv))
	if err != nil {
		t.Fatalf("open the template builder's admin connection: %v", err)
	}
	defer admin.Close(ctx)
	name := pgx.Identifier{twoBuildSnapshotName}.Sanitize()
	source := pgx.Identifier{config.ConnConfig.Database}.Sanitize()
	if _, err := admin.Exec(ctx, "create database "+name+" template "+source+" strategy file_copy allow_connections false"); err != nil {
		t.Fatalf("copy the original two-build database into the snapshot: %v", err)
	}
}
