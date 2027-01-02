package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

const (
	olderSearchWorkRefusedVersion = 20270101230811
	deliveryColumnsGoneVersion    = 20270101230812
)

const standingDeliveryColumns = `select attname::text from pg_attribute where attrelid = 'public.events'::regclass and not attisdropped
	and attname in ('published_at', 'attempt_count', 'next_attempt_at', 'published_destinations', 'publish_error', 'refused_destinations', 'owed_keys', 'owed_seq')`

const standingDeliveryTriggers = `select tgname::text from pg_trigger where tgrelid = 'public.events'::regclass and tgname like 'event\_delivery\_%'`

func TestTheEventLogHoldsNoDeliveryColumn(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, row := range []struct {
		what, query string
		want        []string
	}{
		{"delivery columns of events", standingDeliveryColumns, nil},
		{"delivery triggers of events", standingDeliveryTriggers,
			[]string{"event_delivery_inserted", "event_delivery_removed", "event_delivery_source_changed", "event_delivery_truncated"}},
		{"indexes of the outbox and of a person's words on events", `select indexname::text from pg_indexes
			where schemaname = 'public' and tablename = 'events' and (indexname like 'events\_outbox\_%' or indexname like 'events\_person\_words%')`,
			[]string{"events_person_words_with_declines"}},
		{"functions that read what is gone", `select proname::text from pg_proc where pronamespace = 'public'::regnamespace
			and (proname in ('event_delivery_from_legacy', 'dispatch_person_words_event_keys') or prosrc ~ 'event_delivery_rollout|legacy_writes')`, nil},
		{"rollout tables", `select relname::text from pg_class where relnamespace = 'public'::regnamespace and relname = 'event_delivery_rollout'`, nil},
	} {
		got := catalogList(t, t.Context(), database, row.query)
		slices.Sort(got)
		if !slices.Equal(got, row.want) {
			t.Errorf("the %s are %q, want %q", row.what, got, row.want)
		}
	}
}

func TestAControllerFeedEventHasItsStateAndItsPlaceInTheQueue(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `select public.append_controller_feed('SEEDA', 1, 'issue.created', '{"kind":"user","id":"carol"}', '[]', 'Created KEYCASE-1')`)
	got := readText(t, database, `select concat_ws(' | ', coalesce(s.published_at::text, '-'), s.attempt_count, coalesce(s.next_attempt_at::text, '-'),
			s.published_destinations, coalesce(s.publish_error, '-'), coalesce(s.refused_destinations::text, '-'), coalesce(s.owed_keys::text, '-'),
			coalesce(s.owed_seq::text, '-'), q.owner, q.feed, q.created_at = e.created_at, coalesce(q.next_attempt_at::text, '-'),
			(select count(*) from event_delivery_publications p where p.id = e.id))
		from events e join event_delivery_state s using (id) join event_delivery_queue q using (id) where e.type = 'controller.feed'`)
	if want := "- | 0 | - | {} | - | - | - | - | SEEDA | t | t | - | 0"; got != want {
		t.Errorf("the feed event has the state, the place in the queue and the count of publications %q, want %q", got, want)
	}
}

func TestAChangedEventKeepsItsDeliveryAndRefreshesItsSchedule(t *testing.T) {
	t.Parallel()
	const (
		issue    = "KEYCASE-1"
		document = "00000000-0000-4000-8000-000000000001"
		another  = "00000000-0000-4000-8000-000000000002"
		retried  = `attempt_count = 2, next_attempt_at = '2026-12-01T11:00:00Z'`
		queued   = " f 2026-12-01 10:00:00 2026-12-01 11:00:00"
		sent     = `published_at = '2026-12-01T10:30:00Z'`
		listed   = "published 2026-12-01 10:30:00 2026-12-01 10:00:00"
	)
	for _, row := range []struct{ name, ownerColumn, owner, state, change, before, after string }{
		{"another issue", "issue_key", issue, retried, `issue_key = 'KEYCASE-2'`, issue + queued, "KEYCASE-2" + queued},
		{"another document", "artifact_id", document, retried, `artifact_id = '` + another + `'`, document + queued, another + queued},
		{"another project", "project_key", "SEEDA", retried, `project_key = 'SEEDB'`, "SEEDA" + queued, "SEEDB" + queued},
		{"another time", "issue_key", issue, retried, `created_at = '2026-12-01T09:00:00Z'`, issue + queued, issue + " f 2026-12-01 09:00:00 2026-12-01 11:00:00"},
		{"a pending payload", "issue_key", issue, retried, `payload = '{"pending":true}'`, issue + queued, ""},
		{"a type without a person's words, once it is published", "issue_key", issue, sent, `type = 'comment.edited'`, listed, ""},
		{"an author who is no person, once it is published", "issue_key", issue, sent, `actor = '{"kind":"session","id":"session-1"}'`, listed, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			seedContentProjects(t, database)
			changeRow(t, database, `insert into artifacts (id, project_key, slug, name, kind, created_by)
				values ($1, 'SEEDA', 'notes', 'notes.md', 'doc', '{"kind":"user","id":"carol"}'), ($2, 'SEEDA', 'plan', 'plan.md', 'doc', '{"kind":"user","id":"carol"}')`, document, another)
			id := insertResolvedAskEvent(t, database, row.ownerColumn, row.owner)
			changeRow(t, database, `update event_delivery_state set `+row.state+` where id = $1`, id)
			state := func() string {
				t.Helper()
				return readText(t, database, fmt.Sprintf(`select concat_ws(' ', s.xmin, s.ctid, s) from event_delivery_state s where id = %d`, id))
			}
			schedule := func() string {
				t.Helper()
				return readText(t, database, fmt.Sprintf(`select concat_ws(', ',
					(select concat_ws(' ', owner, feed, created_at at time zone 'UTC', next_attempt_at at time zone 'UTC')
						from event_delivery_queue where id = %[1]d),
					(select concat_ws(' ', 'published', published_at at time zone 'UTC', created_at at time zone 'UTC')
						from event_delivery_publications where id = %[1]d))`, id))
			}
			stood := state()
			if got := schedule(); got != row.before {
				t.Fatalf("before the change the schedule is %q, want %q", got, row.before)
			}
			changeRow(t, database, `update events set `+row.change+` where id = $1`, id)
			if got := schedule(); got != row.after {
				t.Errorf("after the change the schedule is %q, want %q", got, row.after)
			}
			if got := state(); got != stood {
				t.Errorf("the change wrote the event's state again, from %q to %q", stood, got)
			}
		})
	}
}

func TestAnEditBesideAnOpenSettlementPutsNoSentEventBackInTheQueue(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	id := insertResolvedAskEvent(t, database, "issue_key", "KEYCASE-1")
	settlement, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = settlement.Rollback(context.Background()) })
	if _, err := settlement.Exec(t.Context(), `update event_delivery_state set published_at = now() where id = $1`, id); err != nil {
		t.Fatalf("settle the event: %v", err)
	}
	editor := lockWaitConnection(t, database.Pool)
	pid := editor.Conn().PgConn().PID()
	edited := make(chan error, 1)
	go func() {
		_, err := editor.Exec(context.Background(), `update events set payload = '{"edited":true}' where id = $1`, id)
		edited <- err
	}()
	testwait.Until(t, "the edit to wait for the settlement", func() (bool, bool) {
		select {
		case err := <-edited:
			t.Fatalf("the edit answered %v before it waited for the settlement", err)
		default:
		}
		queued := lockWaitQueued(t, settlement, pid)
		return queued, queued
	})
	if err := settlement.Commit(t.Context()); err != nil {
		t.Fatalf("commit the settlement: %v", err)
	}
	if err := testwait.Receive(t, "the edit to end once the settlement has", edited); err != nil {
		t.Fatalf("edit the event: %v", err)
	}
	if got := readText(t, database, `select concat_ws(' ', (select count(*) from event_delivery_queue), (select count(*) from event_delivery_publications))`); got != "0 1" {
		t.Errorf("after the edit the counts of queued and of published events are %q, want %q", got, "0 1")
	}
}

func insertResolvedAskEvent(t *testing.T, database *Store, ownerColumn, owner string) (id int64) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `insert into events (`+ownerColumn+`, seq, type, actor, payload, notify, created_at)
		values ($1, 1, 'ask.resolved', '{"kind":"user","id":"carol"}', '{}', false, '2026-12-01T10:00:00Z') returning id`, owner).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestTheColumnDropRefusesADatabaseWhoseOlderSearchWorkWaits(t *testing.T) {
	t.Parallel()
	const window = `select embeddings_enqueue_window('document_block', 'older#b1', 'A window only embeddings holds', array['b1'])`
	const embedded = `update embeddings set embedding = array_fill(1, array[1536])::vector, embedded_hash = content_hash, model = 'm', embedded_at = now()`
	for _, row := range []struct {
		name    string
		before  []string
		refused string
		settle  string
	}{
		{name: "a waiting window", before: []string{window}, refused: "document_block older#b1", settle: embedded},
		{name: "a window whose queued text is older", refused: "document_block older#b1", settle: `delete from embedding_queue`,
			before: []string{window, embedded, `insert into embedding_queue (kind, id, text_snapshot, content_hash, covers, project_key)
				select kind, id, 'An older text', 'older', covers, project_key from embeddings`}},
		{name: "a dead issue", refused: "issue KEYCASE-1", settle: `update embeddings set dead = false`,
			before: []string{`select embeddings_enqueue('issue', 'KEYCASE-1', 'An issue only embeddings holds')`,
				`update embeddings set dead = true, dead_model = 'm'`}},
		{name: "search upkeep is switched", before: []string{window, activateUpkeep}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			before := migrationBefore(t, olderSearchWorkRefusedVersion)
			database := openMigratedTestStore(t, before)
			for _, statement := range row.before {
				switchExec(t, database.Pool, statement)
			}
			if row.refused != "" {
				err := database.MigrateThrough(t.Context(), deliveryColumnsGoneVersion)
				if !ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) || !strings.Contains(err.Error(), row.refused) {
					t.Fatalf("migrate answered %v, want SQLSTATE 55000 and %q", err, row.refused)
				}
				if columns := catalogList(t, t.Context(), database, standingDeliveryColumns); len(columns) != 8 {
					t.Errorf("after the refusal events has the delivery columns %q, want all eight", columns)
				}
				if version := schemaVersion(t, database); version != before {
					t.Errorf("the refused migration left schema version %d, want %d", version, before)
				}
				switchExec(t, database.Pool, row.settle)
			}
			if err := database.MigrateThrough(t.Context(), deliveryColumnsGoneVersion); err != nil {
				t.Fatalf("migrate once no older work waits: %v", err)
			}
		})
	}
}

func TestTheColumnDropRefusesAHeldReaderWithoutPartialChange(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, migrationBefore(t, olderSearchWorkRefusedVersion))
	if err := database.MigrateThrough(t.Context(), olderSearchWorkRefusedVersion); err != nil {
		t.Fatal(err)
	}
	state := func() string {
		t.Helper()
		return readText(t, database, fmt.Sprintf(`select concat_ws(' ', (select count(*) from (%s) c),
			(select string_agg(tgname, ',' order by tgname) from (%s) t), to_regprocedure('public.event_delivery_inserted()') is not null,
			to_regclass('public.event_delivery_rollout') is not null,
			(select string_agg(version::text, ',' order by version) from schema_migrations where version >= %d))`,
			standingDeliveryColumns, standingDeliveryTriggers, deliveryColumnsGoneVersion))
	}
	const triggers = "event_delivery_inserted,event_delivery_removed,event_delivery_source_changed,event_delivery_truncated"
	requireEachRemovalWaitsForItsReader(t, database, state,
		"8 event_delivery_emptied,event_delivery_insert,event_delivery_legacy,event_delivery_removed,event_delivery_truncated f t",
		heldRemoval[string]{"events", "20270101230812_events_delivery_columns_gone", "0 " + triggers + " t t 20270101230812"},
		heldRemoval[string]{"event_delivery_rollout", "20270101230813_drop_event_delivery_rollout", "0 " + triggers + " t f 20270101230812,20270101230813"})
}
