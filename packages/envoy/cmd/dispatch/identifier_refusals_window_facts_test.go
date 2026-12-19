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
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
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

// r4ListenerCopiesScan bounds how many stream messages above a listener durable's ack floor one
// reading names: the listener's durable holds at most consumerMaxAckPending (256) unacknowledged.
const r4ListenerCopiesScan = 256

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
	for seq := floor + 1; seq <= head && seq <= floor+r4ListenerCopiesScan; seq++ {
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

// r4TextTreeFillLease and r4TextTreeFillPeriod are the display tree fill's lease and the period
// one of its passes serves at W, B and H (texttreefill's fillLease and fillPeriod), whose served
// periods duty.Exclusive records in duty_passes under the lease's name and under
// <lease>/<period_ns> (passKey), once each pass, fill and retention, has run.
const (
	r4TextTreeFillLease  = "text-tree-fill"
	r4TextTreeFillPeriod = time.Hour
)

// r4TextTreeFillPassKey is the fill's own row of duty_passes (duty's passKey).
var r4TextTreeFillPassKey = fmt.Sprintf("%s/%d", r4TextTreeFillLease, r4TextTreeFillPeriod.Nanoseconds())

// r4PeriodBoundary is the start of the period of length period that at falls in, counted from the
// Unix epoch, as duty.Exclusive records a served period (duty's periodBoundary).
func r4PeriodBoundary(at time.Time, period time.Duration) time.Time {
	ns := at.UnixNano()
	return time.Unix(0, ns-ns%period.Nanoseconds())
}

// r4LeaseNamespace is the first key of every duty lease's advisory lock (duty's leaseNamespace),
// which a pass holds while it runs (takeLease: pg_try_advisory_lock(namespace, hashtext(name))).
const r4LeaseNamespace = 0x4C4F4F50

// r4TextTreeFillPending is what the display tree fill still owes, on the database q reads, of the
// pass that the process of the build stamped commit, started at or after started, runs or skips at
// its start (texttreefill.Run ticks at start). duty.Exclusive records a pass's period in
// duty_passes once the whole pass, fill and retention, has run, and a tick whose period a pass of
// any process has served skips. The tick is due at or after started, so its period is no earlier
// than started's: the pass at start is over once a period from started's on is served and no pass
// holds the fill's lease, and the next pass is a whole period away. A tick that finds its period
// served fills nothing, so a build's version with no finished fill owes nothing then. Until it is
// over the reading names what is missing and where the fill stands (r4TextTreeFillState).
func r4TextTreeFillPending(ctx context.Context, q r4FactReader, commit string, started time.Time) (string, error) {
	var pending []string
	served := r4PeriodBoundary(started, r4TextTreeFillPeriod)
	var last *time.Time
	if err := q.QueryRow(ctx, `select max(boundary) from duty_passes where lease in ($1, $2) and period_ns = $3`,
		r4TextTreeFillLease, r4TextTreeFillPassKey, r4TextTreeFillPeriod.Nanoseconds()).Scan(&last); err != nil {
		return "", fmt.Errorf("read the display tree fill's served periods: %w", err)
	}
	if last == nil || last.Before(served) {
		was := "none"
		if last != nil {
			was = last.UTC().Format(time.RFC3339)
		}
		pending = append(pending, fmt.Sprintf("the display tree fill's pass at start has served no period from %s on (last served: %s)", served.UTC().Format(time.RFC3339), was))
	}
	var held bool
	if err := q.QueryRow(ctx, `select exists (
		select from pg_locks where locktype = 'advisory' and granted and objsubid = 2
			and database = (select oid from pg_database where datname = current_database())
			and classid::bigint = $1 and objid = (hashtext($2)::bigint & 4294967295)::oid)`,
		r4LeaseNamespace, r4TextTreeFillLease).Scan(&held); err != nil {
		return "", fmt.Errorf("read whether a pass holds the display tree fill's lease: %w", err)
	}
	if held {
		pending = append(pending, "a display tree fill pass holds its lease")
	}
	if len(pending) == 0 {
		return "", nil
	}
	state, err := r4TextTreeFillState(ctx, q, commit)
	if err != nil {
		return "", err
	}
	return strings.Join(append(pending, state), "; "), nil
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

// TestR4ListenerCopiesPendingNamesTheOwedWake holds the agent-wake settle of an R4 window
// (r4OwedWakesPending) to naming the wake a copy owes: a copy on a session's agent subject that
// the listener's durable has not acknowledged, and whose wake no listener stores, is named by the
// wake's key; once the stream holds that wake the copy is no longer named and the wake's store
// time reads back (r4StoredWakes); and the reading is empty once the durable has acknowledged it.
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
	const session, durable = "0195d1a0-3242-7000-8000-00000000c0de", "listener-r4-owed-wake"
	subject := contracts.LegacyAgentSubject(session)
	if _, err := js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Durable: durable, FilterSubject: subject, AckPolicy: natsgo.AckExplicitPolicy}); err != nil {
		t.Fatalf("create the durable: %v", err)
	}
	copied, err := json.Marshal(contracts.Envelope{EventID: "dispatch-3", Source: "dispatch", Topic: subject, DedupeKey: "dispatch-3"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish(subject, copied, natsgo.MsgId("dispatch-3")); err != nil {
		t.Fatalf("store the copy: %v", err)
	}
	pending, copies, err := r4ListenerCopiesPending(t.Context(), js, durable)
	if err != nil {
		t.Fatal(err)
	}
	key := "legion.wake.agent." + session + ".dispatch-3"
	for _, want := range []string{"holds 1 messages undelivered", "owes " + key} {
		if !strings.Contains(pending, want) {
			t.Errorf("the reading %q does not name %q", pending, want)
		}
	}
	if len(copies) != 1 || copies[0].key != key {
		t.Fatalf("the reading answers copies %+v, want the one copy owing %s", copies, key)
	}
	if _, err := js.Publish(bus.LegionWakeTopic, []byte(`{"kind":"agent_message"}`), natsgo.MsgId(key)); err != nil {
		t.Fatalf("store the wake: %v", err)
	}
	pending, copies, err = r4ListenerCopiesPending(t.Context(), js, durable)
	if err != nil || strings.Contains(pending, "owes") || len(copies) != 0 || !strings.Contains(pending, "holds 1 messages undelivered") {
		t.Errorf("with the wake stored the reading is %q with copies %+v (%v), want the undelivered copy owing no wake", pending, copies, err)
	}
	stored, err := r4StoredWakes(t.Context(), js, 1, map[string]bool{key: true})
	if err != nil || stored[key].IsZero() {
		t.Errorf("the stored wakes read %v (%v), want %s's store time", stored, err, key)
	}
	sub, err := js.PullSubscribe(subject, durable, natsgo.Bind(bus.Stream, durable))
	if err != nil {
		t.Fatalf("bind the durable: %v", err)
	}
	msgs, err := sub.Fetch(1, natsgo.MaxWait(10*time.Second))
	if err != nil || len(msgs) != 1 {
		t.Fatalf("take the copy: %d messages, %v", len(msgs), err)
	}
	if err := msgs[0].AckSync(); err != nil {
		t.Fatalf("acknowledge the copy: %v", err)
	}
	if pending, copies, err := r4ListenerCopiesPending(t.Context(), js, durable); err != nil || pending != "" || len(copies) != 0 {
		t.Errorf("the durable that acknowledged its copy reads %q with copies %+v (%v), want nothing pending", pending, copies, err)
	}
}

// TestR4TextTreeFillPendingNamesTheFill holds the display tree fill's settle
// (r4AwaitTextTreeFill) to naming what it waits for: with the build's recorded version 10 holding
// no fill and an older version's fill finished, the last served period an hour before the one the
// process started in, and a pass holding the fill's lease, the reading names each, with the
// version and the fills; once the period the process started in is served and the lease is free,
// it is empty, version 10 unfilled, since a tick that finds its period served fills nothing.
func TestR4TextTreeFillPendingNamesTheFill(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	const commit = "r4-text-tree-fill-control"
	started := time.Now()
	served := r4PeriodBoundary(started, r4TextTreeFillPeriod)
	for _, seed := range []struct {
		sql  string
		args []any
	}{
		{`insert into text_tree_builds (build_commit, version) values ($1, 10)`, []any{commit}},
		{`insert into text_tree_rebuild (version, through, done) values (9, now(), true)`, nil},
		{`insert into duty_passes (lease, boundary, period_ns) values ($1, $2, $3)`,
			[]any{r4TextTreeFillPassKey, served.Add(-r4TextTreeFillPeriod), r4TextTreeFillPeriod.Nanoseconds()}},
	} {
		if _, err := database.Pool.Exec(ctx, seed.sql, seed.args...); err != nil {
			t.Fatalf("seed a fill whose pass at start has not run: %v", err)
		}
	}
	lease, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	var took bool
	if err := lease.QueryRow(ctx, `select pg_try_advisory_lock($1, hashtext($2))`, r4LeaseNamespace, r4TextTreeFillLease).Scan(&took); err != nil || !took {
		t.Fatalf("hold the fill's lease: took=%t %v", took, err)
	}
	pending, err := r4TextTreeFillPending(ctx, database.Pool, commit, started)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"has served no period from " + served.UTC().Format(time.RFC3339) + " on (last served: " + served.Add(-r4TextTreeFillPeriod).UTC().Format(time.RFC3339) + ")",
		"a display tree fill pass holds its lease",
		"the build reads display tree version 10; text_tree_rebuild: 9 done",
	} {
		if !strings.Contains(pending, want) {
			t.Errorf("the reading %q does not name %q", pending, want)
		}
	}
	if _, err := lease.Exec(ctx, `select pg_advisory_unlock($1, hashtext($2))`, r4LeaseNamespace, r4TextTreeFillLease); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `update duty_passes set boundary = $2 where lease = $1`, r4TextTreeFillPassKey, served); err != nil {
		t.Fatalf("record the pass of the period the process started in: %v", err)
	}
	if pending, err := r4TextTreeFillPending(ctx, database.Pool, commit, started); err != nil || pending != "" {
		t.Errorf("the served period with its lease free reads %q (%v), want nothing pending", pending, err)
	}
}
