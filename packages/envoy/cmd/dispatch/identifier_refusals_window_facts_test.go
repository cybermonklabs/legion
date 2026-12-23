package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// r4FactReader is a database an R4 window's settle reads background work from: a test's pool, or
// a store's.
type r4FactReader interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// r4RankCutoverMigration is the migration of the release that makes the delivery rank cutover
// (api's deliveryRankCutoverMigration); a database without it is served by a build that makes none.
const r4RankCutoverMigration = 20261207062052

// r4RankCutoverMade mirrors the check api's cutDeliveryRankOver reads first (deliveryRankCutoverMade).
const r4RankCutoverMade = `
	select coalesce((
			select pg_get_expr(d.adbin, d.adrelid) = '''one_board_order''::text'
			from pg_attrdef d
			join pg_attribute a on a.attrelid = d.adrelid and a.attnum = d.adnum
			where d.adrelid = 'project_rank_orders'::regclass and a.attname = 'rank_order'), false)
		and not exists (select from project_rank_orders where rank_order is distinct from 'one_board_order')
		and not exists (select from projects p where not exists (select from project_rank_orders r where r.project_key = p.key))`

// r4RankCutoverPending is what the database q reads still owes of the delivery rank cutover the
// startup announcer makes on each pass while its check fails (r4RankCutoverMade): the check's
// parts that fail, and each event the outbox has yet to publish (unpublishedEventPredicate), any
// of which can be the cutover's project.updated. It is empty once neither is left.
func r4RankCutoverPending(ctx context.Context, q r4FactReader) (string, error) {
	return r4RankCutoverRead(ctx, q, unpublishedEventPredicate)
}

// r4RankCutoverEventPending is r4RankCutoverPending with only the cutover's own events among the
// unpublished ones (model.DeliveryRankCutoverActor): a window that opens after the cutover settled
// reads this, since events a case appends outside its windows may still be on their way.
func r4RankCutoverEventPending(ctx context.Context, q r4FactReader) (string, error) {
	return r4RankCutoverRead(ctx, q, unpublishedEventPredicate+` and actor ->> 'kind' = '`+model.DeliveryRankCutoverActor.Kind+`' and actor ->> 'id' = '`+model.DeliveryRankCutoverActor.ID+`'`)
}

// r4RankCutoverCheckPending is what the database q reads still owes of the delivery rank cutover's
// check alone (r4RankCutoverMade), with none of its events: the reading for a database whose
// serving process runs no outbox, which never publishes them (identifierAwaitRankCutover).
func r4RankCutoverCheckPending(ctx context.Context, q r4FactReader) (string, error) {
	return r4RankCutoverRead(ctx, q, "false")
}

func r4RankCutoverRead(ctx context.Context, q r4FactReader, unpublished string) (string, error) {
	var made bool
	if err := q.QueryRow(ctx, r4RankCutoverMade).Scan(&made); err != nil {
		return "", fmt.Errorf("read whether the delivery rank cutover is made: %w", err)
	}
	var pending []string
	if !made {
		var fallback string
		var other, rowless int
		if err := q.QueryRow(ctx, `
			select coalesce((
					select pg_get_expr(d.adbin, d.adrelid)
					from pg_attrdef d
					join pg_attribute a on a.attrelid = d.adrelid and a.attnum = d.adnum
					where d.adrelid = 'project_rank_orders'::regclass and a.attname = 'rank_order'), 'none'),
				(select count(*) from project_rank_orders where rank_order is distinct from 'one_board_order'),
				(select count(*) from projects p where not exists (select from project_rank_orders r where r.project_key = p.key))`,
		).Scan(&fallback, &other, &rowless); err != nil {
			return "", fmt.Errorf("read the parts of the delivery rank cutover's check: %w", err)
		}
		pending = append(pending, fmt.Sprintf("the delivery rank cutover is not made (project_rank_orders.rank_order default %s, %d rows holding another value, %d projects with no row)", fallback, other, rowless))
	}
	rows, err := q.Query(ctx, `select id, type from events where `+unpublished+` order by id`)
	if err != nil {
		return "", fmt.Errorf("read the events the outbox has not published: %w", err)
	}
	var events []string
	for rows.Next() {
		var id int64
		var kind string
		if err := rows.Scan(&id, &kind); err != nil {
			rows.Close()
			return "", fmt.Errorf("read an event the outbox has not published: %w", err)
		}
		events = append(events, fmt.Sprintf("%d %s", id, kind))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("read the events the outbox has not published: %w", err)
	}
	if len(events) > 0 {
		pending = append(pending, "events the outbox has not published: "+strings.Join(events, ", "))
	}
	return strings.Join(pending, "; "), nil
}

// r4ListenerCopiesChunk is how many stream sequences one bounded read examines; reading continues
// through the head observed for the reading, so a pending copy can be any distance past the floor.
const r4ListenerCopiesChunk = 256

// r4AgentCopy is a message on a session's agent subject whose wake the stream does not hold: its
// stream sequence and store time, its subject, the wake's message id (empty where the copy carries
// no dedupe key), and how a reading names that wake, which never holds a CR.
type r4AgentCopy struct {
	seq                 uint64
	at                  time.Time
	subject, key, shown string
}

// r4ListenerCopiesPending is what the listener's durable named durable has yet to decide: the
// messages it holds undelivered or unacknowledged. The listener acknowledges a copy on a session's
// agent subject only once it has decided it, and where it decides that the session owes a wake,
// once the stream has stored that wake (reportNoRecordWake, cmd/listener/unplaceable_delivery.go),
// under legion.wake.agent.<session>.<the copy's dedupe key> (agentWakeID); a build whose listener
// holds a copy left to a live session's own consumer holds it in the stream for consumerCopyHold
// (9 s) before that decision (decideConsumerCopy, cmd/listener/consumer_hold.go), and one that has
// no such hold acknowledges the copy at once. So a durable with nothing undelivered or
// unacknowledged owes no wake. The reading is empty once the durable holds nothing, and otherwise
// names each agent copy above its ack floor whose wake the stream does not hold yet, which it also
// answers.
func r4ListenerCopiesPending(ctx context.Context, js natsgo.JetStreamContext, durable string) (string, []r4AgentCopy, error) {
	info, err := js.ConsumerInfo(bus.Stream, durable, natsgo.Context(ctx))
	if errors.Is(err, natsgo.ErrConsumerNotFound) {
		return fmt.Sprintf("the listener's durable %s is not bound yet", durable), nil, nil
	}
	if err != nil {
		return "", nil, fmt.Errorf("read the listener's durable %s: %w", durable, err)
	}
	if info.NumPending == 0 && info.NumAckPending == 0 {
		return "", nil, nil
	}
	stream, err := js.StreamInfo(bus.Stream, natsgo.Context(ctx))
	if err != nil {
		return "", nil, fmt.Errorf("read the notification stream: %w", err)
	}
	var copies []r4AgentCopy
	stored := map[string]bool{}
	floor, head := info.AckFloor.Stream, stream.State.LastSeq
	for start := floor + 1; start <= head; start += r4ListenerCopiesChunk {
		end := min(head, start+r4ListenerCopiesChunk-1)
		for seq := start; seq <= end; seq++ {
			msg, err := js.GetMsg(bus.Stream, seq, natsgo.Context(ctx))
			if errors.Is(err, natsgo.ErrMsgNotFound) {
				continue
			}
			if err != nil {
				return "", nil, fmt.Errorf("read stream message %d: %w", seq, err)
			}
			if msg.Subject == bus.LegionWakeTopic {
				stored[msg.Header.Get(natsgo.MsgIdHdr)] = true
				continue
			}
			rest, agent := strings.CutPrefix(msg.Subject, contracts.AgentTopicPrefix)
			if !agent {
				continue
			}
			session := rest[strings.LastIndex(rest, ".")+1:]
			held := r4AgentCopy{seq: seq, at: msg.Time, subject: msg.Subject, shown: "a wake of session " + session + " under a dedupe key the copy does not carry"}
			var item contracts.Envelope
			if json.Unmarshal(msg.Data, &item) == nil && item.DedupeKey != "" {
				held.key = "legion.wake.agent." + session + "." + item.DedupeKey
				held.shown = held.key
				if strings.ContainsRune(item.DedupeKey, '\r') {
					held.shown = fmt.Sprintf("a wake of session %s under a %d-byte dedupe key that holds a CR", session, len(item.DedupeKey))
				}
			}
			copies = append(copies, held)
		}
	}
	copies = slices.DeleteFunc(copies, func(c r4AgentCopy) bool { return c.key != "" && stored[c.key] })
	reading := fmt.Sprintf("the listener's durable %s holds %d messages undelivered and %d unacknowledged (ack floor at stream sequence %d of %d)",
		durable, info.NumPending, info.NumAckPending, floor, head)
	if len(copies) > 0 {
		owed := make([]string, len(copies))
		for i, c := range copies {
			owed[i] = fmt.Sprintf("sequence %d on %s owes %s", c.seq, c.subject, c.shown)
		}
		reading += "; agent copies above the floor whose wake the stream does not hold: " + strings.Join(owed, ", ")
	}
	return reading, copies, nil
}

// r4StoredWakes is when the stream stored each wake of keys it holds at or past sequence from, by
// its message id, read as the stream holds them up to its head.
func r4StoredWakes(ctx context.Context, js natsgo.JetStreamContext, from uint64, keys map[string]bool) (map[string]time.Time, error) {
	stream, err := js.StreamInfo(bus.Stream, natsgo.Context(ctx))
	if err != nil {
		return nil, fmt.Errorf("read the notification stream: %w", err)
	}
	stored := map[string]time.Time{}
	for seq := from; seq <= stream.State.LastSeq && len(stored) < len(keys); seq++ {
		msg, err := js.GetMsg(bus.Stream, seq, natsgo.Context(ctx))
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read stream message %d: %w", seq, err)
		}
		if id := msg.Header.Get(natsgo.MsgIdHdr); msg.Subject == bus.LegionWakeTopic && keys[id] {
			stored[id] = msg.Time
		}
	}
	return stored, nil
}

// r4TextTreeFillLease is the display tree fill's duty lease at W, B and H (texttreefill's
// fillLease). duty.Exclusive keeps it for a whole pass, and refuses a tick while another session
// holds it.
const r4TextTreeFillLease = "text-tree-fill"

// r4LeaseNamespace is the first key of every duty lease's advisory lock (duty's leaseNamespace),
// which a pass holds while it runs (takeLease: pg_try_advisory_lock(namespace, hashtext(name))).
const r4LeaseNamespace = 0x4C4F4F50

// r4TryHoldTextTreeFill takes the same session lease a fill pass takes.
func r4TryHoldTextTreeFill(ctx context.Context, conn *pgx.Conn) (bool, error) {
	var took bool
	err := conn.QueryRow(ctx, `select pg_try_advisory_lock($1, hashtext($2))`, int32(r4LeaseNamespace), r4TextTreeFillLease).Scan(&took)
	return took, err
}

// r4TextTreeFillPending is empty when backend pid holds the fill's lease. While it holds it, every
// startup tick and every pass is refused by duty.Exclusive, so no fill writes in the measured read;
// a read that does not hold it names who does and where the fill stands.
func r4TextTreeFillPending(ctx context.Context, q r4FactReader, commit string, pid uint32) (string, error) {
	var held bool
	var holders []int32
	if err := q.QueryRow(ctx, `select coalesce(bool_or(pid = $3), false), coalesce(array_agg(pid order by pid), '{}')
		from pg_locks where locktype = 'advisory' and granted and objsubid = 2
			and database = (select oid from pg_database where datname = current_database())
			and classid::bigint = $1 and objid = (hashtext($2)::bigint & 4294967295)::oid`,
		int32(r4LeaseNamespace), r4TextTreeFillLease, int32(pid)).Scan(&held, &holders); err != nil {
		return "", fmt.Errorf("read the display tree fill lease's holder: %w", err)
	}
	if held {
		return "", nil
	}
	state, err := r4TextTreeFillState(ctx, q, commit)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("the measured read does not hold the display tree fill lease (holders: %v); %s", holders, state), nil
}

// r4TextTreeFillState names the display tree version the build stamped commit reads, as
// text_tree_builds records it, which W, a build with no text_tree_builds, records none of, and
// every fill's row of text_tree_rebuild.
func r4TextTreeFillState(ctx context.Context, q r4FactReader, commit string) (string, error) {
	fills, err := r4TextTreeFills(ctx, q)
	if err != nil {
		return "", err
	}
	var records bool
	if err := q.QueryRow(ctx, `select to_regclass('public.text_tree_builds') is not null`).Scan(&records); err != nil {
		return "", fmt.Errorf("find text_tree_builds: %w", err)
	}
	if !records {
		return "no text_tree_builds; text_tree_rebuild: " + fills, nil
	}
	var version *int64
	if err := q.QueryRow(ctx, `select version from text_tree_builds where build_commit = $1`, commit).Scan(&version); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("read the display tree version of the build %s: %w", commit, err)
	}
	if version == nil {
		return fmt.Sprintf("text_tree_builds records no display tree version of the build %s; text_tree_rebuild: %s", commit, fills), nil
	}
	return fmt.Sprintf("the build reads display tree version %d; text_tree_rebuild: %s", *version, fills), nil
}

// r4TextTreeFills is every row of text_tree_rebuild as "<version> done" or "<version> through
// <bound>", in version order, or "no row".
func r4TextTreeFills(ctx context.Context, q r4FactReader) (string, error) {
	rows, err := q.Query(ctx, `select version, through, done from text_tree_rebuild order by version`)
	if err != nil {
		return "", fmt.Errorf("read the display tree fills: %w", err)
	}
	defer rows.Close()
	var fills []string
	for rows.Next() {
		var version int64
		var through time.Time
		var done bool
		if err := rows.Scan(&version, &through, &done); err != nil {
			return "", fmt.Errorf("read a display tree fill: %w", err)
		}
		if done {
			fills = append(fills, fmt.Sprintf("%d done", version))
		} else {
			fills = append(fills, fmt.Sprintf("%d through %s", version, through.UTC().Format(time.RFC3339Nano)))
		}
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("read the display tree fills: %w", err)
	}
	if len(fills) == 0 {
		return "no row", nil
	}
	return strings.Join(fills, ", "), nil
}

// r4EventLogResetOwed is what the database q reads still owed by the two readers of its event log
// that key what they stored on an event's created_at, once a case has written another created_at
// on an event they stored: to them that is a reset of the log. The keyword fill's cursor row keeps
// the created_at of the event at its cursor (search_text_versions_fill.event_at), and its next
// batch reads the log as reset where that event carries another (events.EventLogWasReset, read in
// textversions/fill.go checkHoldAndLog, :671-689 at W 6cece6d2 and :724-742 at B d00d0711 and H):
// it empties its tables and writes its cursor row again at no event, with a new token (empty,
// :694-703 at W and :747-756 at B and H), and forgets the server's horizon (:246 at W, :259 at B
// and H), whose next observation a second or more after its last write writes event_horizon again
// (its persist step and persistHorizonSQL, events/horizon.go:839 and :183-188 at W, :1155 and :360-365
// at B and H); until then the row's safe_at is no created_at of the log. Each of those writes lands in
// whichever window is open when the fill next wakes. The reading is empty once the fill's cursor
// stands at the newest event with the created_at the log holds there, and event_horizon's safe_at is
// the created_at of the event at its safe, as the table guard reads that row
// (identifierEventHorizonViolations); a table without its row owes nothing.
func r4EventLogResetOwed(ctx context.Context, q r4FactReader) (string, error) {
	var cursor, safe *int64
	var newest int64
	var cursorAt, cursorEventAt, safeAt, safeEventAt *time.Time
	if err := q.QueryRow(ctx, `select (select f.event_id from search_text_versions_fill f where f.id = 1),
		       (select f.event_at from search_text_versions_fill f where f.id = 1),
		       (select e.created_at from search_text_versions_fill f join events e on e.id = f.event_id where f.id = 1),
		       coalesce((select max(id) from events), 0),
		       (select h.safe from event_horizon h where h.id = 1),
		       (select h.safe_at from event_horizon h where h.id = 1),
		       (select e.created_at from event_horizon h join events e on e.id = h.safe where h.id = 1)`).
		Scan(&cursor, &cursorAt, &cursorEventAt, &newest, &safe, &safeAt, &safeEventAt); err != nil {
		return "", fmt.Errorf("read the keyword fill's cursor and the persisted event horizon against the event log: %w", err)
	}
	stamp := func(at *time.Time) string {
		if at == nil {
			return "no time"
		}
		return at.UTC().Format(time.RFC3339Nano)
	}
	var owed []string
	if cursor != nil {
		var at time.Time
		if cursorAt != nil {
			at = *cursorAt
		}
		switch {
		case events.EventLogWasReset(*cursor, at, newest, cursorEventAt):
			owed = append(owed, fmt.Sprintf("the keyword fill's cursor stands at event %d of %s, which the log holds at %s: the fill has yet to read the log as reset",
				*cursor, stamp(cursorAt), stamp(cursorEventAt)))
		case *cursor < newest:
			owed = append(owed, fmt.Sprintf("the keyword fill's cursor stands at event %d, before the newest event %d", *cursor, newest))
		}
	}
	if safe != nil && (safeEventAt == nil || !safeEventAt.Equal(*safeAt)) {
		owed = append(owed, fmt.Sprintf("event_horizon holds safe %d at %s, which the log holds at %s: the server's horizon has yet to write it again",
			*safe, stamp(safeAt), stamp(safeEventAt)))
	}
	return strings.Join(owed, "; "), nil
}

// r4EventLogReaders is a database whose event log's readers a case wakes: a test's pool, or a
// store's.
type r4EventLogReaders interface {
	r4FactReader
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// r4EventLogResetPoll is how often r4AwaitEventLogReset reads and wakes: the horizon writes its row
// at the first observation a second past its last write (horizonPersistEvery), so a wake each
// quarter second brings that observation within a quarter second of the earliest it can write.
const r4EventLogResetPoll = 250 * time.Millisecond

// r4AwaitEventLogReset waits until r4EventLogResetOwed reads nothing owed on db, and fails naming
// what is still owed once bound has passed. Each poll that finds work owed sends the notification
// an event's insert sends (api.EventsChannel; the events_notify trigger, migration 0107, fires on
// insert alone), which wakes the keyword fill's next pass and with it an observation of the
// horizon: a write of an existing event's created_at wakes no reader, so without it the fill would
// read the reset at the next event's insert, inside the window that insert belongs to.
func r4AwaitEventLogReset(ctx context.Context, db r4EventLogReaders, bound, poll time.Duration) error {
	start := time.Now()
	for {
		owed, err := r4EventLogResetOwed(ctx, db)
		if err != nil {
			return err
		}
		if owed == "" {
			return nil
		}
		if time.Since(start) >= bound {
			return fmt.Errorf("the event log's readers did not read the reset within %s: %s", bound, owed)
		}
		if _, err := db.Exec(ctx, `select pg_notify($1, '')`, api.EventsChannel); err != nil {
			return fmt.Errorf("wake the event log's readers: %w", err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the event log's readers: %w", ctx.Err())
		case <-time.After(poll):
		}
	}
}

// r4ListenerDurableFor is the durable the listener command names from its environment: fixed
// names use bus.ListenerDurable of ENVOY_MACHINE_ID.
func r4ListenerDurableFor(env []string) (string, error) {
	var machine, names string
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		switch key {
		case "ENVOY_MACHINE_ID":
			machine = value
		case "ENVOY_CONSUMER_NAMES":
			names = value
		}
	}
	if machine == "" || names != "fixed" {
		return "", fmt.Errorf("the listener's environment names no fixed durable (ENVOY_MACHINE_ID=%q ENVOY_CONSUMER_NAMES=%q)", machine, names)
	}
	return bus.ListenerDurable(machine), nil
}

// TestR4RankCutoverPendingNamesWhatTheCutoverOwes holds the delivery rank cutover's settle
// (r4PreparedAwaitRankCutover) to naming what it waits for: a project seeded with no
// project_rank_orders row before the cutover's default, and an unpublished project.updated of the
// cutover's actor, are named, the event by id and type, and the reading is empty once the
// cutover's check holds and the event is published.
func TestR4RankCutoverPendingNamesWhatTheCutoverOwes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	var event int64
	if err := database.Pool.QueryRow(ctx, `
		with project as (insert into projects (key, name, default_assignee) values ('R4CUT', 'R4CUT', 'alice') returning key)
		insert into events (project_key, seq, type, actor, payload, notify)
		select key, 1, 'project.updated', '{"kind":"system","id":"delivery-rank-cutover"}', '{}', true from project
		returning id`).Scan(&event); err != nil {
		t.Fatalf("seed a project with no rank row and the cutover's unpublished event: %v", err)
	}
	for name, read := range map[string]func(context.Context, r4FactReader) (string, error){
		"any event":           r4RankCutoverPending,
		"the cutover's event": r4RankCutoverEventPending,
	} {
		pending, err := read(ctx, database.Pool)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, want := range []string{"the delivery rank cutover is not made", "1 projects with no row", fmt.Sprintf("%d project.updated", event)} {
			if !strings.Contains(pending, want) {
				t.Errorf("%s: the reading %q does not name %q", name, pending, want)
			}
		}
	}
	if _, err := database.Pool.Exec(ctx, `
		alter table project_rank_orders alter column rank_order set default 'one_board_order';
		insert into project_rank_orders (project_key) values ('R4CUT');
		update events set published_at = now() where id = `+fmt.Sprint(event)); err != nil {
		t.Fatalf("make the cutover and publish its event: %v", err)
	}
	if pending, err := r4RankCutoverPending(ctx, database.Pool); err != nil || pending != "" {
		t.Errorf("the settled cutover reads %q (%v), want nothing pending", pending, err)
	}
}

func TestR4ListenerCopiesPendingNamesTheOwedWake(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	nc, err := natsgo.Connect(url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)
	js, err := nc.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	const session = "0195d1a0-3242-7000-8000-00000000c0de"
	durable, err := r4ListenerDurableFor([]string{"ENVOY_MACHINE_ID=fixture-listener", "ENVOY_CONSUMER_NAMES=fixed"})
	if err != nil {
		t.Fatal(err)
	}
	subject := contracts.LegacyAgentSubject(session)
	if _, err := js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Durable: durable, FilterSubject: subject, AckPolicy: natsgo.AckExplicitPolicy}); err != nil {
		t.Fatalf("create the durable: %v", err)
	}
	keys := []string{
		"legion.wake.agent." + session + ".dispatch-3",
		"legion.wake.agent." + session + ".dispatch-4",
	}
	for i, dedupe := range []string{"dispatch-3", "dispatch-4"} {
		if i > 0 {
			for range 300 {
				if _, err := js.Publish("notifications.dispatch.unrelated", []byte(`{}`)); err != nil {
					t.Fatalf("store an unrelated message: %v", err)
				}
			}
		}
		copied, err := json.Marshal(contracts.Envelope{EventID: dedupe, Source: "dispatch", Topic: subject, DedupeKey: dedupe})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := js.Publish(subject, copied, natsgo.MsgId(dedupe)); err != nil {
			t.Fatalf("store the copy: %v", err)
		}
	}
	pending, copies, err := r4ListenerCopiesPending(t.Context(), js, durable)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"holds 2 messages undelivered", "owes " + keys[0], "owes " + keys[1]} {
		if !strings.Contains(pending, want) {
			t.Errorf("the reading %q does not name %q", pending, want)
		}
	}
	if len(copies) != 2 || copies[0].key != keys[0] || copies[1].key != keys[1] || copies[1].seq-copies[0].seq <= 256 {
		t.Fatalf("the reading answers copies %+v, want both owed keys across more than 256 stream sequences", copies)
	}
	wantKeys := map[string]bool{}
	for _, key := range keys {
		wantKeys[key] = true
		if _, err := js.Publish(bus.LegionWakeTopic, []byte(`{"kind":"agent_message"}`), natsgo.MsgId(key)); err != nil {
			t.Fatalf("store the wake: %v", err)
		}
	}
	pending, copies, err = r4ListenerCopiesPending(t.Context(), js, durable)
	if err != nil || strings.Contains(pending, "owes") || len(copies) != 0 || !strings.Contains(pending, "holds 2 messages undelivered") {
		t.Errorf("with the wakes stored the reading is %q with copies %+v (%v), want the undelivered copies owing no wake", pending, copies, err)
	}
	stored, err := r4StoredWakes(t.Context(), js, 1, wantKeys)
	if err != nil || stored[keys[0]].IsZero() || stored[keys[1]].IsZero() {
		t.Errorf("the stored wakes read %v (%v), want both store times", stored, err)
	}
	sub, err := js.PullSubscribe(subject, durable, natsgo.Bind(bus.Stream, durable))
	if err != nil {
		t.Fatalf("bind the durable: %v", err)
	}
	msgs, err := sub.Fetch(2, natsgo.MaxWait(10*time.Second))
	if err != nil || len(msgs) != 2 {
		t.Fatalf("take the copies: %d messages, %v", len(msgs), err)
	}
	for _, msg := range msgs {
		if err := msg.AckSync(); err != nil {
			t.Fatalf("acknowledge the copy: %v", err)
		}
	}
	if pending, copies, err := r4ListenerCopiesPending(t.Context(), js, durable); err != nil || pending != "" || len(copies) != 0 {
		t.Errorf("the durable that acknowledged its copies reads %q with copies %+v (%v), want nothing pending", pending, copies, err)
	}
}

func TestR4TextTreeFillPendingNamesTheFill(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	const commit = "r4-text-tree-fill-control"
	for _, seed := range []struct {
		sql  string
		args []any
	}{
		{`insert into text_tree_builds (build_commit, version) values ($1, 10)`, []any{commit}},
		{`insert into text_tree_rebuild (version, through, done) values (9, now(), true)`, nil},
		{`insert into duty_passes (lease, boundary, period_ns) values ('text-tree-fill/3600000000000', '2026-12-19T23:00:00Z', 3600000000000)`, nil},
	} {
		if _, err := database.Pool.Exec(ctx, seed.sql, seed.args...); err != nil {
			t.Fatalf("seed an older fill and an old-hour pass: %v", err)
		}
	}
	producer, err := pgx.Connect(ctx, database.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer producer.Close(ctx)
	reader, err := pgx.Connect(ctx, database.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close(ctx)
	if took, err := r4TryHoldTextTreeFill(ctx, producer); err != nil || !took {
		t.Fatalf("hold the producer's fill lease: took=%t %v", took, err)
	}
	if took, err := r4TryHoldTextTreeFill(ctx, reader); err != nil || took {
		t.Fatalf("the read must wait for the active fill: took=%t %v", took, err)
	}
	pending, err := r4TextTreeFillPending(ctx, database.Pool, commit, reader.PgConn().PID())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"the measured read does not hold the display tree fill lease", "the build reads display tree version 10; text_tree_rebuild: 9 done"} {
		if !strings.Contains(pending, want) {
			t.Errorf("the reading %q does not name %q", pending, want)
		}
	}
	// Close sends the backend its Terminate and returns; the advisory lock goes only when that
	// backend exits, which pg_stat_activity shows.
	closeBackend := func(name string, conn *pgx.Conn) {
		t.Helper()
		pid := conn.PgConn().PID()
		if err := conn.Close(ctx); err != nil {
			t.Fatal(err)
		}
		testwait.Until(t, "the closed "+name+"'s backend to exit", func() (string, bool) {
			var alive bool
			if err := database.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity where pid = $1)`, pid).Scan(&alive); err != nil {
				t.Fatal(err)
			}
			return fmt.Sprintf("backend %d alive=%t", pid, alive), !alive
		})
	}
	closeBackend("producer", producer)
	if took, err := r4TryHoldTextTreeFill(ctx, reader); err != nil || !took {
		t.Fatalf("take the lease after the producer drains: took=%t %v", took, err)
	}
	if pending, err := r4TextTreeFillPending(ctx, database.Pool, commit, reader.PgConn().PID()); err != nil || pending != "" {
		t.Errorf("the retained fill lease reads %q (%v), want nothing pending", pending, err)
	}
	contender, err := pgx.Connect(ctx, database.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer contender.Close(ctx)
	if took, err := r4TryHoldTextTreeFill(ctx, contender); err != nil || took {
		t.Fatalf("a later startup tick must not enter the measured read: took=%t %v", took, err)
	}
	pid := reader.PgConn().PID()
	closeBackend("reader", reader)
	if pending, err := r4TextTreeFillPending(ctx, database.Pool, commit, pid); err != nil || !strings.Contains(pending, "the measured read does not hold") {
		t.Errorf("the opening check with a lost fill lease reads %q (%v), want a named refusal", pending, err)
	}
}

// TestR4EventLogResetOwedNamesEachReaderOfTheReset holds the wait after a case's write of an
// event's created_at (r4AwaitEventLogReset) to its two readers, on a database no Dispatch process
// serves, so that no wake moves either: a keyword fill cursor and a persisted horizon that still
// hold the event's former created_at are each named, and the wait fails at its bound naming both;
// a cursor written again before the newest event is named; and nothing is owed once the cursor
// stands at the newest event and both carry the created_at the log holds.
func TestR4EventLogResetOwedNamesEachReaderOfTheReset(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	var first, last int64
	if err := database.Pool.QueryRow(ctx, `
		with project as (insert into projects (key, name, default_assignee) values ('R4RESET', 'R4RESET', 'alice') returning key),
		written as (
			insert into events (project_key, seq, type, actor, payload, notify)
			select key, n, 'project.updated', '{"kind":"system","id":"r4-reset"}', '{}', false from project, generate_series(1, 2) n
			returning id)
		select min(id), max(id) from written`).Scan(&first, &last); err != nil {
		t.Fatalf("seed two events: %v", err)
	}
	for _, seed := range []string{
		`insert into search_text_versions_fill (id, event_id, event_at, rules) select 1, id, created_at, 2 from events where id = $1`,
		`insert into event_horizon (id, safe, safe_at) select 1, id, created_at from events where id = $1`,
	} {
		if _, err := database.Pool.Exec(ctx, seed, last); err != nil {
			t.Fatalf("seed the fill's cursor and the persisted horizon at the newest event: %v", err)
		}
	}
	if owed, err := r4EventLogResetOwed(ctx, database.Pool); err != nil || owed != "" {
		t.Fatalf("readers that stored the log as it stands read %q (%v), want nothing owed", owed, err)
	}
	if _, err := database.Pool.Exec(ctx, `update events set created_at = 'epoch' where id = $1`, last); err != nil {
		t.Fatalf("write the epoch on the newest event: %v", err)
	}
	fill := fmt.Sprintf("the keyword fill's cursor stands at event %d of", last)
	horizon := fmt.Sprintf("event_horizon holds safe %d at", last)
	owed, err := r4EventLogResetOwed(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{fill, "which the log holds at 1970-01-01T00:00:00Z: the fill has yet to read the log as reset", horizon, "the server's horizon has yet to write it again"} {
		if !strings.Contains(owed, want) {
			t.Errorf("the reading %q does not name %q", owed, want)
		}
	}
	err = r4AwaitEventLogReset(ctx, database.Pool, 300*time.Millisecond, 50*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "did not read the reset within 300ms") || !strings.Contains(err.Error(), fill) || !strings.Contains(err.Error(), horizon) {
		t.Errorf("a reset no reader takes up must fail the wait at its bound naming both readers, got %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update search_text_versions_fill set event_id = $1, event_at = (select created_at from events where id = $1)`, first); err != nil {
		t.Fatalf("write the fill's cursor again before the newest event: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update event_horizon set safe_at = 'epoch'`); err != nil {
		t.Fatalf("write the persisted horizon again at the newest event's epoch: %v", err)
	}
	if owed, err := r4EventLogResetOwed(ctx, database.Pool); err != nil || owed != fmt.Sprintf("the keyword fill's cursor stands at event %d, before the newest event %d", first, last) {
		t.Errorf("a cursor written again before the newest event reads %q (%v), want it named alone", owed, err)
	}
	if _, err := database.Pool.Exec(ctx, `update search_text_versions_fill set event_id = $1, event_at = 'epoch'`, last); err != nil {
		t.Fatalf("move the fill's cursor to the newest event: %v", err)
	}
	if err := r4AwaitEventLogReset(ctx, database.Pool, time.Minute, 50*time.Millisecond); err != nil {
		t.Errorf("readers that read the reset must end the wait at once, got %v", err)
	}
}
