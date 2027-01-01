package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
)

type commentDestination struct { //nolint:unused,nolintlint // used by the multiprocess and twobuild rows
	session   string
	forwarded bool
}

func requireStoredComments(t *testing.T, js natsgo.JetStreamContext, head uint64, database *store.Store, issue string, count int, destinations ...commentDestination) { //nolint:unused,nolintlint // used by the multiprocess and twobuild rows
	t.Helper()
	want, stored := readStoredComments(t, js, head, database, issue, count, destinations...)
	requireCommentsOnTheirSubjects(t, want, stored, issue, destinations...)
}

func readStoredComments(t *testing.T, js natsgo.JetStreamContext, head uint64, database *store.Store, issue string, count int, destinations ...commentDestination) (want []string, stored map[string][]string) { //nolint:unused,nolintlint // used by the multiprocess and twobuild rows
	t.Helper()
	want = make([]string, 0, count)
	rows, err := database.Pool.Query(t.Context(), `
		select id, seq from events where issue_key = $1 and type = 'comment.created' order by seq
	`, issue)
	if err != nil {
		t.Fatalf("read the comments of %s: %v", issue, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var seq int
		if err := rows.Scan(&id, &seq); err != nil {
			t.Fatalf("read a comment of %s: %v", issue, err)
		}
		want = append(want, fmt.Sprintf("dispatch-%d seq %d", id, seq))
	}
	if err := rows.Err(); err != nil || len(want) != count {
		t.Fatalf("%s has the comments %v, want %d of them (%v)", issue, want, count, err)
	}

	stored = map[string][]string{}
	for _, message := range readStreamMessagesFrom(t, js, head) {
		if message.item.Source != "dispatch" {
			continue
		}
		var event model.Event
		if err := json.Unmarshal([]byte(message.item.Payload), &event); err != nil {
			t.Fatalf("decode the event stored at %d on %s: %v", message.seq, message.subject, err)
		}
		if event.Type != "comment.created" {
			continue
		}
		key := message.item.EventID
		for _, destination := range destinations {
			if destination.forwarded && message.subject == contracts.LegacyAgentSubject(destination.session) {
				key = contracts.RoleForwardDedupePrefix + key
			}
		}
		if message.item.DedupeKey != key {
			t.Errorf("the comment at %d on %s has dedupe key %q, want %q", message.seq, message.subject, message.item.DedupeKey, key)
		}
		stored[message.subject] = append(stored[message.subject], fmt.Sprintf("%s seq %d", message.item.EventID, event.Seq))
	}
	return want, stored
}

func requireCommentsOnTheirSubjects(t *testing.T, want []string, stored map[string][]string, issue string, destinations ...commentDestination) { //nolint:unused,nolintlint // used by the multiprocess and twobuild rows
	t.Helper()
	project, _, _ := strings.Cut(issue, "-")
	subjects := []string{contracts.DispatchIssueSubject(project, issue, "comment.created")}
	for _, destination := range destinations {
		subjects = append(subjects, contracts.LegacyAgentSubject(destination.session))
	}
	for _, subject := range subjects {
		if !slices.Equal(stored[subject], want) {
			t.Errorf("%s holds %v, want each comment once in order %v", subject, stored[subject], want)
		}
		delete(stored, subject)
	}
	if len(stored) != 0 {
		t.Errorf("the stream holds comments on other subjects too: %v", slices.Sorted(maps.Keys(stored)))
	}
}

const outboxMarkLock int64 = 0x4F5554424F584D4B //nolint:unused,nolintlint // used by the multiprocess and twobuild rows

func holdOutboxMarks(t *testing.T, database *store.Store, issue string) (held pgx.Tx, backend int32) { //nolint:unused,nolintlint // used by the multiprocess and twobuild rows
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		create function outbox_mark_boundary() returns trigger language plpgsql as $$
		begin perform pg_advisory_xact_lock(`+fmt.Sprint(outboxMarkLock)+`); return new; end $$;
		create trigger outbox_mark_boundary before update of published_at on events
		for each row when (old.issue_key = '`+issue+`' and old.published_at is null and new.published_at is not null)
		execute function outbox_mark_boundary()`); err != nil {
		t.Fatal(err)
	}
	held, err := database.Pool.Begin(t.Context())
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
// is let go. A meaning graph that a server builds waits for blocker's transaction too, as
// concurrent index builds wait for every older one, and is no record.
func killBeforeMark(t *testing.T, database *store.Store, publisher *dispatchProcess, blocker int32) { //nolint:unused,nolintlint // used by the multiprocess and twobuild rows
	t.Helper()
	record := lockwaittest.WaitingOn("advisory") + ` and $1 = any(pg_blocking_pids(pid))`
	waiting := func() int {
		var count int
		if err := database.Pool.QueryRow(t.Context(), `
			select count(*) from pg_stat_activity
			where datname = current_database() and `+record, blocker).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	testwait.Until(t, "the publisher's record waiting on the held mark", func() (int, bool) {
		count := waiting()
		return count, count != 0
	})
	if err := publisher.Cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the killed publisher's exit", publisher.Exited)
	if _, err := database.Pool.Exec(t.Context(), `
		select pg_terminate_backend(pid, 5000) from pg_stat_activity
		where datname = current_database() and `+record, blocker); err != nil {
		t.Fatalf("end the killed publisher's waiting record: %v", err)
	}
	testwait.Until(t, "no record left waiting on the held mark", func() (int, bool) {
		count := waiting()
		return count, count == 0
	})
}

func requireFaultCompatibility(t *testing.T, database *store.Store, issue string) { //nolint:unused,nolintlint // used by the multiprocess and twobuild rows
	t.Helper()
	var same bool
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce(bool_and(s.id is not null and
			(e.published_at, e.attempt_count, e.next_attempt_at, e.published_destinations,
			 e.publish_error, e.refused_destinations, e.owed_keys, e.owed_seq) is not distinct from
			(s.published_at, s.attempt_count, s.next_attempt_at, s.published_destinations,
			 s.publish_error, s.refused_destinations, s.owed_keys, s.owed_seq)), false)
		from events e left join event_delivery_state s using (id) where e.issue_key = $1`, issue).Scan(&same); err != nil || !same {
		t.Fatalf("the eight compatibility scheduling fields disagree for %s: equal=%t %v", issue, same, err)
	}
}
