//go:build twobuild

// The message id half of the two-build suite: the id each topic send of an outbox event goes under
// while a process of the previous build and one of this tree serve one database and one NATS
// (twobuild_harness_test.go holds the harness both builds start with).

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// messageIDAnnounceLock is the announcer's transaction lock (startup.announceLock, unexported): a
// pass that cannot take it agrees on nothing, so it records no cutoff.
const messageIDAnnounceLock int64 = 0x44414E4E4F554E43

// messageIDMarkLock is the lock the test's trigger holds an outbox's mark of an issue's events
// behind.
const messageIDMarkLock int64 = 0x4D49444D41524B31

// holdMessageIDAgreement holds the announcer's lock in a transaction of the test's own, so no
// agreement pass of either build runs until it ends.
func holdMessageIDAgreement(t *testing.T, builds *twoBuilds) pgx.Tx {
	t.Helper()
	tx, err := builds.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(t.Context(), `select pg_advisory_xact_lock($1)`, messageIDAnnounceLock); err != nil {
		t.Fatal(err)
	}
	return tx
}

// commentMessageIDEvent has writer comment on issue and answers the id of the comment.created
// event the comment appended.
func commentMessageIDEvent(t *testing.T, builds *twoBuilds, writer *dispatchProcess, issue, body string) int64 {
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

type messageIDRow struct {
	value string
	form  int16
}

func readMessageIDRow(t *testing.T, builds *twoBuilds, event int64) messageIDRow {
	t.Helper()
	var row messageIDRow
	if err := builds.database.Pool.QueryRow(t.Context(), `
		select coalesce(m.message_id_value::text, ''),
			case when m.event_id is null then 1 else coalesce(m.message_id_form, 0) end
		from events e left join event_message_ids m on m.event_id = e.id where e.id = $1
	`, event).Scan(&row.value, &row.form); err != nil {
		t.Fatal(err)
	}
	return row
}

// topicSendsOf is every topic send of event the stream holds, by subject.
func topicSendsOf(t *testing.T, js natsgo.JetStreamContext, event int64) map[string][]*natsgo.RawStreamMsg {
	t.Helper()
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	sends := map[string][]*natsgo.RawStreamMsg{}
	for sequence := info.State.FirstSeq; sequence <= info.State.LastSeq && info.State.Msgs > 0; sequence++ {
		message, err := js.GetMsg(bus.Stream, sequence)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(message.Data, &item); err != nil {
			continue
		}
		if item.SourceEventID == fmt.Sprint(event) && strings.HasPrefix(message.Subject, bus.DispatchTopicPrefix) {
			sends[message.Subject] = append(sends[message.Subject], message)
		}
	}
	return sends
}

// requireRollMessageIDs fails t unless the stream holds event on each of its issue's two subjects
// copies times, the first under the id want names ("today": the bus's own; "new": the private
// form; "": either), the row records form, and nothing the stream holds carries the row's stored
// value or names the event other than as itself.
func requireRollMessageIDs(t *testing.T, builds *twoBuilds, js natsgo.JetStreamContext, event int64, want string, form int16, copies int) {
	t.Helper()
	row := readMessageIDRow(t, builds, event)
	if row.form != form {
		t.Fatalf("event %d records message id form %d, want %d", event, row.form, form)
	}
	sends := topicSendsOf(t, js, event)
	if len(sends) != 2 {
		t.Fatalf("the stream holds event %d on %d of its issue's subjects, want both: %v", event, len(sends), sends)
	}
	for subject, stored := range sends {
		if len(stored) != copies {
			t.Fatalf("the stream holds event %d %d times on %s, want %d", event, len(stored), subject, copies)
		}
		for _, message := range stored {
			var item contracts.Envelope
			if err := json.Unmarshal(message.Data, &item); err != nil {
				t.Fatal(err)
			}
			if want := fmt.Sprintf("dispatch-%d", event); item.EventID != want || item.DedupeKey != want {
				t.Fatalf("event %d on %s is named %q with dedupe key %q, want %s for both", event, subject, item.EventID, item.DedupeKey, want)
			}
			header, err := json.Marshal(message.Header)
			if err != nil {
				t.Fatal(err)
			}
			if row.value != "" && (strings.Contains(string(message.Data), row.value) || strings.Contains(string(header), row.value)) {
				t.Fatalf("event %d's envelope or header on %s holds its stored value", event, subject)
			}
		}
		id := stored[0].Header.Get(natsgo.MsgIdHdr)
		var item contracts.Envelope
		if err := json.Unmarshal(stored[0].Data, &item); err != nil {
			t.Fatal(err)
		}
		switch want {
		case "today":
			if id != bus.StoredMsgID(item) {
				t.Fatalf("event %d on %s goes under %q, want the bus's own %q", event, subject, id, bus.StoredMsgID(item))
			}
		case "new":
			if !strings.HasPrefix(id, "dispatch-m1-") || len(id) != len("dispatch-m1-")+64 {
				t.Fatalf("event %d on %s goes under %q, want the private form", event, subject, id)
			}
		}
	}
}

// waitMessageIDStored waits until the stream holds event on both of its issue's subjects.
func waitMessageIDStored(t *testing.T, js natsgo.JetStreamContext, event int64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the stream storing event %d on both issue subjects", event), func() (int, bool) {
		sends := topicSendsOf(t, js, event)
		return len(sends), len(sends) == 2
	})
}

// holdMessageIDMark holds every mark published of issue's events behind a lock the test holds, so
// a publisher whose sends the stream stored waits before its record.
func holdMessageIDMark(t *testing.T, builds *twoBuilds, issue string) (pgx.Tx, int32) {
	t.Helper()
	if _, err := builds.database.Pool.Exec(t.Context(), `
		create function message_id_mark_boundary() returns trigger language plpgsql as $$
		begin perform pg_advisory_xact_lock(`+fmt.Sprint(messageIDMarkLock)+`); return new; end $$;
		create trigger message_id_mark_boundary before update of published_at on events
		for each row when (old.issue_key = '`+issue+`' and old.published_at is null and new.published_at is not null)
		execute function message_id_mark_boundary()`); err != nil {
		t.Fatal(err)
	}
	tx, err := builds.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	var pid int32
	if err := tx.QueryRow(t.Context(), `select pg_backend_pid() from pg_advisory_xact_lock($1)`, messageIDMarkLock).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return tx, pid
}

// killMessageIDPublisherBeforeMark kills publisher once its record waits on the held mark, and
// ends that record's backend, which goes on waiting after its client is gone and would commit the
// mark once the lock is let go.
func killMessageIDPublisherBeforeMark(t *testing.T, builds *twoBuilds, publisher *dispatchProcess, blockerPID int32) {
	t.Helper()
	waiting := func() int {
		var count int
		if err := builds.database.Pool.QueryRow(t.Context(), `
			select count(*) from pg_stat_activity
			where datname = current_database() and `+lockwaittest.Waiting+` and $1 = any(pg_blocking_pids(pid))
		`, blockerPID).Scan(&count); err != nil {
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
	`, blockerPID); err != nil {
		t.Fatalf("end the killed publisher's waiting record: %v", err)
	}
	testwait.Until(t, "no record left waiting on the held mark", func() (int, bool) {
		count := waiting()
		return count, count == 0
	})
}

func clearMessageIDMarkBoundary(t *testing.T, builds *twoBuilds, held pgx.Tx) {
	t.Helper()
	if err := held.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := builds.database.Pool.Exec(t.Context(), `drop function message_id_mark_boundary() cascade`); err != nil {
		t.Fatal(err)
	}
}

// sendKilledBeforeMark has writer comment on issue while the mark of issue's events is held, waits
// until the stream stores the comment's topic sends, kills publisher before its mark, and lets
// the mark go: the comment is stored and unpublished, as a publisher that died between the
// stream's answer and its record leaves it.
func sendKilledBeforeMark(t *testing.T, builds *twoBuilds, js natsgo.JetStreamContext, writer, publisher *dispatchProcess, issue, body string) int64 {
	t.Helper()
	mark, blocker := holdMessageIDMark(t, builds, issue)
	event := commentMessageIDEvent(t, builds, writer, issue, body)
	waitMessageIDStored(t, js, event)
	killMessageIDPublisherBeforeMark(t, builds, publisher, blocker)
	clearMessageIDMarkBoundary(t, builds, mark)
	return event
}

func messageIDCutoff(t *testing.T, builds *twoBuilds) *int64 {
	t.Helper()
	var cutoff *int64
	if err := builds.database.Pool.QueryRow(t.Context(), `select event_cutoff from outbox_message_id_state where id`).Scan(&cutoff); err != nil {
		t.Fatal(err)
	}
	return cutoff
}

// A roll from the previous build to this tree's, and a rollback, with processes of the two builds
// on one database and one NATS, and the announcer's lock held by the test, so no agreement pass
// runs but where the test lets one. While a process of the previous build is registered, every
// topic send goes under today's form, the bus's own id: an event this tree appended and one the
// previous build appended, which holds no stored value, are each sent by the previous build, whose
// process is killed before its mark, and each is stored once after this tree's outbox takes the
// hold over: that take names no build and clears the cutoff while the killed process remains
// registered. Companion-bearing rows record today's form; companion-less rows already use it.
// Once the previous build's registry rows have been pruned, an event still goes under
// today's form, since no agreement ran. One agreement pass records the cutoff, and the next event
// goes under the new form. A process of the previous build back beside this tree makes this tree's
// next event go under today's form. Last the rollback: this tree's process is killed after the
// stream stored an event under the new form and before its mark, and the previous build takes the
// hold and sends it again under today's form, since it cannot compute the new one, so the stream
// holds that event twice, the one case no build can prevent.
//
// This tree's build is stamped, as the cutover's row stamps it, since an unstamped fleet never
// agrees. The row skips where the previous build carries this change: its process then registers
// the message id feature row, and no process of an earlier build is registered.
func TestATwoBuildRollSendsEachTopicSendUnderOneID(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	stamped := cmdtest.BuildStamped(t, "envoy-dispatch-rank-cutover", rankCutoverStamp, serverTag)
	dispatchSlots.reserve(t, 2)
	startCurrent := func() *dispatchProcess {
		options := builds.options(nil)
		options.Binary = stamped
		builds.b = startDispatchProcessWith(t, builds.databaseURL(t), options)
		builds.b.waitHealthy(t)
		return builds.b
	}
	conn := testnats.Connect(t, builds.nats)
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	previous := builds.startPrevious(t, nil)
	var earlier bool
	if err := builds.database.Pool.QueryRow(t.Context(), `select `+processes.EarlierMessageIDBuildRegisteredSQL).Scan(&earlier); err != nil {
		t.Fatal(err)
	} else if !earlier {
		t.Skipf("the %s registers the message id feature: it records forms as this tree does", builds.previousName())
	}
	current := startCurrent()
	project := uniqueProjectKey(t, "MIDS")
	previous.createProject(t, project, "Message ids across a roll")
	issue, _ := previous.createIssueIn(t, project, "Across the roll", "")
	waitForEveryEventPublished(t, builds.database)
	both := commentMessageIDEvent(t, builds, current, issue, "Both builds serve.")
	waitForEveryEventPublished(t, builds.database)
	requireRollMessageIDs(t, builds, js, both, "today", 0, 1)
	agreement := holdMessageIDAgreement(t, builds)

	headAuthored := sendKilledBeforeMark(t, builds, js, current, previous, issue, "Written by this tree, sent by the previous build.")
	if row := readMessageIDRow(t, builds, headAuthored); row.value == "" {
		t.Fatalf("this tree's event %d holds no stored value", headAuthored)
	}
	waitForEveryEventPublished(t, builds.database)
	if cutoff := messageIDCutoff(t, builds); cutoff != nil {
		t.Fatalf("the take after the killed %s, still registered, left the cutoff at %d, want it cleared", builds.previousName(), *cutoff)
	}
	requireRollMessageIDs(t, builds, js, headAuthored, "today", 1, 1)

	previous = builds.startPrevious(t, nil)
	stop(t, current)
	waitForEveryEventPublished(t, builds.database)
	testwait.Until(t, "the "+builds.previousName()+" taking the publisher hold, which then names no build", func() (bool, bool) {
		var taken bool
		if err := builds.database.Pool.QueryRow(t.Context(), `
			select exists (select from duty_holds where name = 'dispatch-outbox' and expires_at > now() and build_holder is distinct from holder)
		`).Scan(&taken); err != nil {
			t.Fatal(err)
		}
		return taken, taken
	})
	baseAuthored := sendKilledBeforeMark(t, builds, js, previous, previous, issue, "Written and sent by the previous build.")
	if row := readMessageIDRow(t, builds, baseAuthored); row.value != "" {
		t.Fatalf("the %s's event %d holds a stored value", builds.previousName(), baseAuthored)
	}
	current = startCurrent()
	waitForEveryEventPublished(t, builds.database)
	requireRollMessageIDs(t, builds, js, baseAuthored, "today", 1, 1)

	if _, err := builds.database.Pool.Exec(t.Context(), `
		with pruned as (
			delete from server_processes where commit = $1
			returning instance
		), ranks as (
			delete from server_process_rank_lock_order r using pruned where r.instance = pruned.instance
		), keywords as (
			delete from server_process_keyword_spec_vectors k using pruned where k.instance = pruned.instance
		), forms as (
			delete from server_process_version_forms f using pruned where f.instance = pruned.instance
		), message_ids as (
			delete from server_process_message_id_forms f using pruned where f.instance = pruned.instance
		), excerpts as (
			delete from server_process_excerpts_owed_by_document e using pruned where e.instance = pruned.instance
		)
		delete from server_process_mergeable_barriers b using pruned where b.instance = pruned.instance
	`, builds.build.commit); err != nil {
		t.Fatal(err)
	}
	left := commentMessageIDEvent(t, builds, current, issue, "The previous build has left; no agreement since.")
	waitForEveryEventPublished(t, builds.database)
	requireRollMessageIDs(t, builds, js, left, "today", 1, 1)
	if cutoff := messageIDCutoff(t, builds); cutoff != nil {
		t.Fatalf("a cutoff %d stands while the announcer's lock was the test's", *cutoff)
	}

	if err := agreement.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := builds.database.Pool.Exec(t.Context(), `select pg_notify($1, '')`, processes.MembershipChannel); err != nil {
		t.Fatal(err)
	}
	awaitAnnounced(t, builds, rankCutoverStamp)
	agreement = holdMessageIDAgreement(t, builds)
	agreed := commentMessageIDEvent(t, builds, current, issue, "After the agreement.")
	waitForEveryEventPublished(t, builds.database)
	requireRollMessageIDs(t, builds, js, agreed, "new", 2, 1)

	previous = builds.startPrevious(t, nil)
	beside := commentMessageIDEvent(t, builds, current, issue, "The previous build is back beside this tree.")
	waitForEveryEventPublished(t, builds.database)
	requireRollMessageIDs(t, builds, js, beside, "today", 1, 1)
	stop(t, previous)

	mark, blocker := holdMessageIDMark(t, builds, issue)
	unmarked := commentMessageIDEvent(t, builds, current, issue, "Sent under the new form and not marked at the rollback.")
	waitMessageIDStored(t, js, unmarked)
	requireRollMessageIDs(t, builds, js, unmarked, "new", 2, 1)
	previous = builds.startPrevious(t, nil)
	killMessageIDPublisherBeforeMark(t, builds, current, blocker)
	clearMessageIDMarkBoundary(t, builds, mark)
	waitForEveryEventPublished(t, builds.database)
	requireRollMessageIDs(t, builds, js, unmarked, "", 2, 2)
	rolledBack := commentMessageIDEvent(t, builds, previous, issue, "The previous build serves alone again.")
	waitForEveryEventPublished(t, builds.database)
	requireRollMessageIDs(t, builds, js, rolledBack, "today", 1, 1)
	if err := agreement.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	stop(t, previous)
}
