//go:build multiprocess && testhooks

package main

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
)

const eventsGateLock int64 = 0x4F5554424F584741

type eventsGate struct {
	database *store.Store
	held     pgx.Tx
	backend  int32
}

func shutEventsGate(t *testing.T, database *store.Store, trigger string) *eventsGate {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), fmt.Sprintf(`
		create function events_gate() returns trigger language plpgsql as $$
		begin perform pg_advisory_xact_lock(%d); return new; end $$;
		%s execute function events_gate()`, eventsGateLock, trigger)); err != nil {
		t.Fatalf("shut the gate on events: %v", err)
	}
	held, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the gate's holder: %v", err)
	}
	t.Cleanup(func() { _ = held.Rollback(context.Background()) })
	gate := &eventsGate{database: database, held: held}
	if err := held.QueryRow(t.Context(), `select pg_backend_pid() from pg_advisory_xact_lock($1)`, eventsGateLock).Scan(&gate.backend); err != nil {
		t.Fatalf("hold the gate's lock: %v", err)
	}
	return gate
}

func (g *eventsGate) await(t *testing.T, what string, reached func(waiting int) bool) {
	t.Helper()
	testwait.Until(t, what, func() (int, bool) {
		var waiting int
		if err := g.database.Pool.QueryRow(t.Context(), `
			select count(*) from pg_stat_activity
			where datname = current_database() and `+lockwaittest.WaitingOn("advisory")+` and $1 = any(pg_blocking_pids(pid))
		`, g.backend).Scan(&waiting); err != nil {
			t.Fatalf("count what waits at the gate: %v", err)
		}
		return waiting, reached(waiting)
	})
}

func (g *eventsGate) open(t *testing.T) {
	t.Helper()
	if err := g.held.Rollback(t.Context()); err != nil {
		t.Fatalf("open the gate on events: %v", err)
	}
}

// TestAPublisherKilledBetweenAcknowledgementAndMarkLeavesOneCopyOfEachComment kills at the
// blocked record before doing more HTTP or stream reads, so the record's timeout cannot move the
// kill past the boundary it tests.
func TestAPublisherKilledBetweenAcknowledgementAndMarkLeavesOneCopyOfEachComment(t *testing.T) {
	t.Parallel()
	for _, mode := range []struct {
		name      string
		stateOnly bool
	}{{"legacy_compatibility", false}, {"state_only", true}} {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			faultPublisherBeforeMark(t, mode.stateOnly)
		})
	}
}

func faultPublisherBeforeMark(t *testing.T, stateOnly bool) {
	t.Helper()
	dispatchSlots.reserve(t, 2)
	pair := startOutboxPair(t)
	rig := newSessionRig(t, pair.nats)
	js, err := rig.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	publisher, _ := waitForPublisher(t, pair)
	survivor := pair.other(publisher)
	project := uniqueProjectKey(t, "KAM")
	role, holder := "kam-"+strings.ToLower(project), "ses_"+strings.ToLower(project)
	rig.registerHolder(t, role, holder)
	survivor.createProject(t, project, "Killed before the mark "+project)
	issue, _ := survivor.createIssueIn(t, project, "Killed before the mark", "")
	survivor.call(t, http.MethodPatch, "/api/v1/issues/"+issue, fmt.Sprintf(`{"route":"role:%s"}`, role), http.StatusOK)
	waitForEveryEventPublished(t, pair.database)
	head := streamHead(t, js)
	schedule := newProcessFaultSchedule(t, pair.database, issue, stateOnly)

	held, blocker := schedule.holdMarks(t)
	write := func(body string) string {
		t.Helper()
		comment := rig.postComment(survivor, issue, body)
		if comment.err != nil {
			t.Fatalf("write %q: %v", body, comment.err)
		}
		return comment.commentID
	}
	firstComment := write("Acknowledged and not marked.")
	killBeforeMark(t, pair.database, publisher, blocker)
	first := commentEventID(t, pair.database, firstComment)
	if at, marked, err := schedule.publishedAt(t.Context(), first); err != nil || marked {
		t.Fatalf("the killed publisher marked %s published at %v (%v), want it unmarked", first, at, err)
	}
	route := commentDestination{session: holder, forwarded: true}
	requireStoredComments(t, js, head, pair.database, issue, 1, route)
	schedule.check(t)
	write("Written behind it.")
	write("Written last.")
	if err := held.Rollback(t.Context()); err != nil {
		t.Fatalf("release the held mark: %v", err)
	}

	schedule.wait(t)
	requireStoredComments(t, js, head, pair.database, issue, 3, route)
}

// TestACommentCommittedByAKilledServerThatDoesNotPublishIsStoredOnce kills the writer just
// before its durable commit, then lets that commit finish. The surviving publisher must find the
// orphan before a second HTTP write can wake it.
func TestACommentCommittedByAKilledServerThatDoesNotPublishIsStoredOnce(t *testing.T) {
	t.Parallel()
	for _, mode := range []struct {
		name      string
		stateOnly bool
	}{{"legacy_compatibility", false}, {"state_only", true}} {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			faultOrphanedCommit(t, mode.stateOnly)
		})
	}
}

func faultOrphanedCommit(t *testing.T, stateOnly bool) {
	t.Helper()
	dispatchSlots.reserve(t, 2)
	pair := startOutboxPair(t)
	rig := newSessionRig(t, pair.nats)
	js, err := rig.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	publisher, _ := waitForPublisher(t, pair)
	writer := pair.other(publisher)
	project := uniqueProjectKey(t, "KAC")
	publisher.createProject(t, project, "Killed at the commit "+project)
	issue, _ := publisher.createIssueIn(t, project, "Killed at the commit", "")
	waitForEveryEventPublished(t, pair.database)
	head := streamHead(t, js)
	schedule := newProcessFaultSchedule(t, pair.database, issue, stateOnly)

	gate := shutEventsGate(t, pair.database, `
		create constraint trigger events_gate after insert on events deferrable initially deferred
		for each row when (new.type = 'comment.created')`)
	answered := make(chan commentWrite, 1)
	go func() { answered <- rig.postComment(writer, issue, "Committed by a server that dies.") }()
	gate.await(t, "the comment's commit waiting at the gate", func(waiting int) bool { return waiting != 0 })
	writer.signal(t, syscall.SIGKILL)
	writer.WaitExit(t, "SIGKILL")
	if write := testwait.Receive(t, "the write the killed server left unanswered", answered); write.err == nil {
		t.Fatalf("the killed server answered the write with comment %s before its commit", write.commentID)
	}
	gate.open(t)
	testwait.Until(t, "the killed server's comment committed", func() (int, bool) {
		var comments int
		if err := pair.database.Pool.QueryRow(t.Context(), `
			select count(*) from events where issue_key = $1 and type = 'comment.created'
		`, issue).Scan(&comments); err != nil {
			t.Fatalf("count the comments: %v", err)
		}
		return comments, comments == 1
	})
	schedule.wait(t)
	requireStoredComments(t, js, head, pair.database, issue, 1)

	if behind := rig.postComment(publisher, issue, "Written behind it."); behind.err != nil {
		t.Fatalf("write the comment behind it: %v", behind.err)
	}
	schedule.wait(t)
	requireStoredComments(t, js, head, pair.database, issue, 2)
}

type processFaultSchedule struct {
	database  *store.Store
	issue     string
	stateOnly bool
}

func newProcessFaultSchedule(t *testing.T, database *store.Store, issue string, stateOnly bool) *processFaultSchedule {
	t.Helper()
	f := &processFaultSchedule{database: database, issue: issue, stateOnly: stateOnly}
	if !stateOnly {
		requireFaultCompatibility(t, database, issue)
		return f
	}
	horizon := events.NewHorizon(database.Pool)
	testwait.Until(t, "delivery state seeded before its faults", func() (bool, bool) {
		seeded, err := events.SeedDeliveryState(t.Context(), database, horizon, 500)
		if err != nil {
			t.Fatalf("seed delivery state: %v", err)
		}
		return seeded, seeded
	})
	if _, err := database.Pool.Exec(t.Context(), `update event_delivery_rollout set legacy_writes = false where seeded`); err != nil {
		t.Fatalf("activate state-only delivery: %v", err)
	}
	var legacy bool
	if err := database.Pool.QueryRow(t.Context(), `select legacy_writes from event_delivery_rollout where one`).Scan(&legacy); err != nil || legacy {
		t.Fatalf("state-only activation: legacy=%t %v", legacy, err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		create table process_fault_events (id bigint primary key, row_version text not null, row_position text not null, row_value text not null);
		create function process_fault_snapshot() returns trigger language plpgsql as $$
		begin
			if new.issue_key = tg_argv[0] and new.type = 'comment.created' then
				insert into process_fault_events
				select e.id, e.xmin::text, e.ctid::text, to_jsonb(e)::text from events e where e.id = new.id;
			end if;
			return null;
		end $$;
		create constraint trigger process_fault_snapshot after insert on events deferrable initially deferred
		for each row execute function process_fault_snapshot('`+issue+`')`); err != nil {
		t.Fatalf("capture each committed comment before publication: %v", err)
	}
	return f
}

func (f *processFaultSchedule) holdMarks(t *testing.T) (pgx.Tx, int32) {
	t.Helper()
	if !f.stateOnly {
		return holdOutboxMarks(t, f.database, f.issue)
	}
	if _, err := f.database.Pool.Exec(t.Context(), `
		create function outbox_mark_boundary() returns trigger language plpgsql as $$
		begin
			if new.published_at is not null and old.published_at is null
			   and exists (select from events where id = new.id and issue_key = tg_argv[0]) then
				perform pg_advisory_xact_lock(`+fmt.Sprint(outboxMarkLock)+`);
			end if;
			return new;
		end $$;
		create trigger outbox_mark_boundary before update on event_delivery_state
		for each row execute function outbox_mark_boundary('`+f.issue+`')`); err != nil {
		t.Fatalf("hold the authoritative publication mark: %v", err)
	}
	held, err := f.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the mark's holder: %v", err)
	}
	t.Cleanup(func() { _ = held.Rollback(context.Background()) })
	var backend int32
	if err := held.QueryRow(t.Context(), `select pg_backend_pid() from pg_advisory_xact_lock($1)`, outboxMarkLock).Scan(&backend); err != nil {
		t.Fatalf("hold the mark's lock: %v", err)
	}
	return held, backend
}

func (f *processFaultSchedule) publishedAt(ctx context.Context, eventID string) (time.Time, bool, error) {
	if !f.stateOnly {
		return eventPublishedAt(ctx, f.database, eventID)
	}
	id, err := strconv.ParseInt(strings.TrimPrefix(eventID, "dispatch-"), 10, 64)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read the event row of event id %q: %w", eventID, err)
	}
	var published *time.Time
	if err := f.database.Pool.QueryRow(ctx, `select published_at from event_delivery_state where id = $1`, id).Scan(&published); err != nil {
		return time.Time{}, false, fmt.Errorf("read event %s's authoritative published_at: %w", eventID, err)
	}
	if published == nil {
		return time.Time{}, false, nil
	}
	return *published, true, nil
}

func (f *processFaultSchedule) check(t *testing.T) {
	t.Helper()
	if !f.stateOnly {
		requireFaultCompatibility(t, f.database, f.issue)
		return
	}
	var unchanged bool
	if err := f.database.Pool.QueryRow(t.Context(), `
		select count(*) = (select count(*) from events where issue_key = $1 and type = 'comment.created')
			and coalesce(bool_and(e.id is not null and p.row_version = e.xmin::text and p.row_position = e.ctid::text
				and p.row_value = to_jsonb(e)::text), true)
		from process_fault_events p left join events e using (id)`, f.issue).Scan(&unchanged); err != nil || !unchanged {
		t.Fatalf("delivery fault changed a committed comment's xmin, ctid or row: unchanged=%t %v", unchanged, err)
	}
	var defaults bool
	if err := f.database.Pool.QueryRow(t.Context(), `
		select coalesce(bool_and(published_at is null and attempt_count = 0 and next_attempt_at is null
			and published_destinations = '{}'::text[] and publish_error is null and refused_destinations is null
			and owed_keys is null and owed_seq is null), true)
		from events where issue_key = $1 and type = 'comment.created'`, f.issue).Scan(&defaults); err != nil || !defaults {
		t.Fatalf("state-only comment changed a legacy scheduling field: defaults=%t %v", defaults, err)
	}
}

func (f *processFaultSchedule) wait(t *testing.T) {
	t.Helper()
	if !f.stateOnly {
		waitForEveryEventPublished(t, f.database)
	} else {
		testwait.Until(t, "every authoritative fault row marked published", func() (int, bool) {
			var remaining int
			if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from event_delivery_outstanding`).Scan(&remaining); err != nil {
				t.Fatalf("read outstanding authoritative deliveries: %v", err)
			}
			return remaining, remaining == 0
		})
		var marked bool
		if err := f.database.Pool.QueryRow(t.Context(), `
			select count(*) = (select count(*) from events where issue_key = $1 and type = 'comment.created')
				and coalesce(bool_and(s.published_at is not null), false)
			from events e join event_delivery_state s using (id)
			where e.issue_key = $1 and e.type = 'comment.created'`, f.issue).Scan(&marked); err != nil || !marked {
			t.Fatalf("authoritative comment marks missing: marked=%t %v", marked, err)
		}
	}
	f.check(t)
}
