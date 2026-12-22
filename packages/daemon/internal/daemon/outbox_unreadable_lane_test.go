package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// probeUnknownKind is a kind no build declares, as a row a newer build wrote reads to this one.
const probeUnknownKind record.OutboxKind = "probe_unknown_kind"

// probeLane is a stored lane no build runs, as a row a newer build wrote on a lane of its own
// reads to this one.
const probeLane record.OutboxLane = "probe-lane"

// plantOutboxRow writes one row by SQL, as a build that knows more kinds, keys and lanes than this
// one writes it, and answers its id. Lane "" leaves the column null, as a build before the stored
// lane writes every row.
func plantOutboxRow(t *testing.T, pool *store.Pool, issue string, kind record.OutboxKind, lane record.OutboxLane, payload string, nextAt time.Time) int64 {
	t.Helper()
	var stored *string
	if lane != "" {
		stored = new(string(lane))
	}
	var id int64
	if err := pool.QueryRow(context.Background(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lane)
		values ($1, $2, $3::jsonb, 0, $4, '', $5) returning id`, string(kind), issue, payload, nextAt, stored).Scan(&id); err != nil {
		t.Fatalf("plant a %s row of %s: %v", kind, issue, err)
	}
	return id
}

// payloadWith is payload as JSON with each key of more set to its value, nil deleting the key.
func payloadWith(t *testing.T, payload record.OutboxPayload, more map[string]any) string {
	t.Helper()
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	for key, value := range more {
		if value == nil {
			delete(fields, key)
			continue
		}
		fields[key] = value
	}
	encoded, err = json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// unreadableCase is one row this build cannot read: its verdict, its kind, the lane it stores
// ("" for none) and its payload, and the row of the same lane written after it.
type unreadableCase struct {
	why                 record.UnreadableWhy
	kind                record.OutboxKind
	lane                record.OutboxLane
	payload             string
	laterKind           record.OutboxKind
	laterPayload        string
	laterAlsoUnreadable bool
}

// unreadableCases is one row of each verdict on the board lane, beside one whose stored lane this
// build does not run and one with no stored lane whose kind this build does not know, built from
// issue's example payloads at at. Each later row of the board lane is a message this build reads
// and would post; each later row of the two other lanes is unreadable too, since its lane is.
func unreadableCases(t *testing.T, issue string, at time.Time) []unreadableCase {
	t.Helper()
	examples := record.OnePayloadOfEachKind(issue, at)
	message := payloadWith(t, record.MessagePost{Body: "behind a row this build cannot read"}, nil)
	critMessage := map[string]any{"probeKey": 1, "crit": []string{"probeKey"}}
	return []unreadableCase{
		{why: record.UnreadableKind, kind: probeUnknownKind, lane: record.LaneBoard, payload: `{"probeKey":1}`,
			laterKind: record.OutboxKindDispatchMessage, laterPayload: message},
		{why: record.UnreadableCrit, kind: record.OutboxKindDispatchMessage, lane: record.LaneBoard,
			payload:   payloadWith(t, record.MessagePost{Body: "held by its crit"}, critMessage),
			laterKind: record.OutboxKindDispatchMessage, laterPayload: message},
		{why: record.UnreadableShape, kind: record.OutboxKindDispatchMessage, lane: record.LaneBoard, payload: `{"probeKey":1}`,
			laterKind: record.OutboxKindDispatchMessage, laterPayload: message},
		{why: record.UnreadableValue, kind: record.OutboxKindNotice, lane: record.LaneBoard,
			payload:   payloadWith(t, examples[record.OutboxKindNotice], map[string]any{"kind": "probe-notice-kind"}),
			laterKind: record.OutboxKindDispatchMessage, laterPayload: message},
		{why: record.UnreadableAlias, kind: record.OutboxKindDispatchStatus, lane: record.LaneBoard,
			payload:   payloadWith(t, examples[record.OutboxKindDispatchStatus], map[string]any{"Status": "done"}),
			laterKind: record.OutboxKindDispatchMessage, laterPayload: message},
		{why: record.UnreadableLane, kind: record.OutboxKindDispatchMessage, lane: probeLane, payload: message,
			laterKind: record.OutboxKindDispatchMessage, laterPayload: message, laterAlsoUnreadable: true},
		{why: record.UnreadableKind, kind: probeUnknownKind, lane: "", payload: `{"probeKey":1}`,
			laterKind: probeUnknownKind, laterPayload: `{}`, laterAlsoUnreadable: true},
	}
}

// keptColumns is what a row this build cannot read keeps while it waits: every column a claim, a
// retry or a finish would write.
type keptColumns struct {
	Attempts   int
	NextAt     time.Time
	LastError  string
	LeaseToken string
	LeaseUntil *time.Time
	Payload    string
}

// keptColumnsOf reads row id's keptColumns, and whether the row is still in the outbox.
func keptColumnsOf(t *testing.T, pool *store.Pool, id int64) (keptColumns, bool) {
	t.Helper()
	var kept keptColumns
	err := pool.QueryRow(context.Background(), `select attempts, next_at, last_error, lease_token, lease_until, payload::text
		from outbox where id = $1`, id).Scan(&kept.Attempts, &kept.NextAt, &kept.LastError, &kept.LeaseToken, &kept.LeaseUntil, &kept.Payload)
	if err == pgx.ErrNoRows {
		return keptColumns{}, false
	}
	if err != nil {
		t.Fatalf("read outbox row %d: %v", id, err)
	}
	return kept, true
}

// laneLists counts, by issue, the lists of one issue's due rows a pool's connections send: record's
// list of one issue reads the issue's rows in a subquery of their own (`offset 0) outbox`), and
// the issue is its last parameter.
type laneLists struct {
	mu      sync.Mutex
	byIssue map[string]int
}

func (l *laneLists) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, "offset 0) outbox") || len(data.Args) == 0 {
		return ctx
	}
	if issue, ok := data.Args[len(data.Args)-1].(string); ok {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.byIssue == nil {
			l.byIssue = map[string]int{}
		}
		l.byIssue[issue]++
	}
	return ctx
}

func (*laneLists) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (l *laneLists) counts() map[string]int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return maps.Clone(l.byIssue)
}

// tracedPool is a pool on pool's database whose connections tell tracer each statement they send.
func tracedPool(t *testing.T, pool *store.Pool, tracer pgx.QueryTracer) *store.Pool {
	t.Helper()
	cfg := pool.Config()
	cfg.ConnConfig.Tracer = tracer
	traced, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("open the traced pool: %v", err)
	}
	t.Cleanup(traced.Close)
	return store.NewPool(traced)
}

// timersArmedOtherThan is how many timers clock has armed, fired and stopped included, for any wait
// but after.
func timersArmedOtherThan(clock *heldClock, after time.Duration) int {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	armed := 0
	for _, timer := range clock.timers {
		if timer.after != after {
			armed++
		}
	}
	return armed
}

// Each of seven issues holds, at the head of one lane, a row this build cannot read: one of each
// verdict on the board lane, one on a stored lane this build does not run, and one with no stored
// lane whose kind this build does not know. Behind it on that lane waits a later row, and beside it
// a plan record on the record lane. Another issue holds a message. The lanes run through their boot
// sweep and two more on a held clock. Each unreadable row and each later row keeps every column a
// claim, a retry or a finish would write, and no later row of the board lane posts its message.
// Every plan record and the other issue's message run and leave the outbox. Each held lane lists
// once a sweep and arms no timer: the sweep, not a lane's own timer, looks at it again. The runner
// logs each unreadable row once and counts the rows by kind.
func TestAnUnreadableRowHoldsItsLaneAndNoOther(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	clock := microClock()
	now := clock.Now()

	type planted struct {
		unreadableCase
		issue     string
		id, later int64
		kept      map[int64]keptColumns
	}
	var cases []planted
	wantCounts := map[string]int{}
	for i, c := range unreadableCases(t, "LEGION-1", now) {
		issue := fmt.Sprintf("LEGION-%d", 11+i)
		p := planted{unreadableCase: c, issue: issue}
		p.id = plantOutboxRow(t, pool, issue, c.kind, c.lane, c.payload, now)
		p.later = plantOutboxRow(t, pool, issue, c.laterKind, c.lane, c.laterPayload, now)
		enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, record.OnePayloadOfEachKind(issue, now)[record.OutboxKindPlanRecord], now))
		_, decoded := record.DecodeOutboxPayload(record.OutboxRow{ID: p.id, Kind: c.kind, Issue: issue, Payload: json.RawMessage(c.payload)})
		if wantWhy := map[bool]record.UnreadableWhy{false: c.why}[c.why == record.UnreadableLane]; (decoded == nil) != (wantWhy == "") ||
			decoded != nil && decoded.Why != wantWhy {
			t.Fatalf("row %d of %s decodes to %v, want the verdict %q of its case (none for a row whose stored lane alone this build does not run)", p.id, issue, decoded, wantWhy)
		}
		wantCounts[string(c.kind)]++
		if c.laterAlsoUnreadable {
			wantCounts[string(c.laterKind)]++
		}
		p.kept = map[int64]keptColumns{}
		for _, id := range []int64{p.id, p.later} {
			kept, ok := keptColumnsOf(t, pool, id)
			if !ok {
				t.Fatalf("planted row %d of %s is not in the outbox", id, issue)
			}
			p.kept[id] = kept
		}
		cases = append(cases, p)
	}
	const other = "LEGION-20"
	enqueueOutbox(t, pool, records, mustOutboxRow(t, other, record.MessagePost{Body: "another issue's message"}, now))

	lists := &laneLists{}
	var logs syncBuffer
	client := &postingDispatch{}
	runner := &outbox{pool: tracedPool(t, pool, lists), dispatchProject: "LEGION", records: records, dispatch: client,
		log: slog.New(slog.NewJSONHandler(&logs, nil))}
	runLanes(t, runner, clock)
	testwait.Eventually(t, "every plan record and the other issue's message ran, and every lane exited", func() bool {
		return client.postsTo(other) == 1 && outboxRowsOf(t, pool, other) == 0 &&
			outboxRowsOfKindAnywhere(t, pool, record.OutboxKindPlanRecord) == 0 && liveLanes(runner) == 0
	})
	armed := timersArmedOtherThan(clock, outboxLease)
	for sweep := 1; sweep <= 2; sweep++ {
		listed := lists.counts()
		fireSweep(t, clock)
		testwait.Eventually(t, fmt.Sprintf("every lane sweep %d woke exited", sweep), func() bool { return liveLanes(runner) == 0 })
		after := lists.counts()
		for _, c := range cases {
			if got := after[c.issue] - listed[c.issue]; got != 1 {
				t.Errorf("sweep %d: %s's held lane listed its due rows %d times, want once", sweep, c.issue, got)
			}
		}
	}
	if got := timersArmedOtherThan(clock, outboxLease); got != armed {
		t.Errorf("timers armed over the two sweeps = %d, want none: a held lane arms no timer", got-armed)
	}

	lines := loggedLines(t, logs.String(), outboxUnreadableLine)
	logged, lineOf := map[int64]int{}, map[int64]map[string]any{}
	for _, line := range lines {
		if line["level"] != "WARN" {
			t.Errorf("line %v is at %v, want WARN", line, line["level"])
		}
		for _, attribute := range []string{"row", "kind", "issue", "lane", "why", "detail"} {
			if _, ok := line[attribute]; !ok {
				t.Errorf("line %v names no %s", line, attribute)
			}
		}
		if id, ok := line["row"].(float64); ok {
			logged[int64(id)]++
			lineOf[int64(id)] = line
		}
	}
	for _, c := range cases {
		if client.postsTo(c.issue) != 0 {
			t.Errorf("%s (%s): %d messages posted, want none: the later row of its lane waits", c.issue, c.why, client.postsTo(c.issue))
		}
		for id, before := range c.kept {
			got, ok := keptColumnsOf(t, pool, id)
			if !ok || got.Attempts != before.Attempts || !got.NextAt.Equal(before.NextAt) || got.LastError != before.LastError ||
				got.LeaseToken != before.LeaseToken || (got.LeaseUntil == nil) != (before.LeaseUntil == nil) || got.Payload != before.Payload {
				t.Errorf("%s (%s): row %d = %+v (in the outbox %t), want it kept as %+v", c.issue, c.why, id, got, ok, before)
			}
		}
		if logged[c.id] != 1 {
			t.Errorf("%s (%s): row %d logged %d times, want once", c.issue, c.why, c.id, logged[c.id])
		}
		if want := map[bool]int{true: 1}[c.laterAlsoUnreadable]; logged[c.later] != want {
			t.Errorf("%s (%s): later row %d logged %d times, want %d", c.issue, c.why, c.later, logged[c.later], want)
		}
		lane := record.EffectiveLane(record.OutboxRow{Kind: c.kind, Lane: c.lane})
		if line := lineOf[c.id]; line["issue"] != c.issue || line["kind"] != string(c.kind) || line["lane"] != string(lane) || line["why"] != string(c.why) {
			t.Errorf("%s: the line of row %d = %v, want issue %s, kind %s, lane %s and why %s", c.why, c.id, line, c.issue, c.kind, lane, c.why)
		}
	}
	if got := runner.UnreadableRows(); !maps.Equal(got, wantCounts) {
		t.Errorf("UnreadableRows = %v, want %v", got, wantCounts)
	}
}

func TestARowOfTheDeletedAgentMessageKindIsLeftInPlace(t *testing.T) {
	t.Parallel()
	const issue, kind = "LEGION-1", "agent_message"
	for _, tc := range []struct {
		name         string
		stored, lane record.OutboxLane
		laterWaits   bool
	}{
		{"stored role-message lane holds only its due suffix", record.LaneRoleMessage, record.LaneRoleMessage, true},
		{"a null stored lane holds no known lane", "", record.LaneKindUnknown, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			clock := microClock()
			now := clock.Now()
			// These merge-queue reads can finish without GitHub: their issue is not in merging.
			earlier := plantOutboxRow(t, pool, issue, record.OutboxKindMergeQueueRead, record.LaneRoleMessage,
				`{"number":41,"head":"c0de"}`, now.Add(-time.Second))
			id := plantOutboxRow(t, pool, issue, kind, tc.stored,
				`{"role":"implementer","session":"ses_implementer","text":"Thanks."}`, now)
			later := plantOutboxRow(t, pool, issue, record.OutboxKindMergeQueueRead, record.LaneRoleMessage,
				`{"number":42,"head":"c0de"}`, now.Add(time.Second))
			enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, record.MessagePost{Body: "the board lane still runs"}, now))
			rowState := func(id int64) (string, bool) {
				t.Helper()
				var state string
				err := pool.QueryRow(t.Context(), `select to_jsonb(o)::text from outbox o where id = $1`, id).Scan(&state)
				if err == pgx.ErrNoRows {
					return "", false
				}
				if err != nil {
					t.Fatalf("read row %d: %v", id, err)
				}
				return state, true
			}
			before, found := rowState(id)
			laterBefore, laterFound := rowState(later)
			if !found || !laterFound {
				t.Fatal("expected both planted rows in the outbox before running")
			}

			var logs syncBuffer
			client := &postingDispatch{}
			workflow := &workflowRuntime{}
			runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: client,
				now: func() time.Time { return now.Add(time.Second) }, clock: clock, log: slog.New(slog.NewJSONHandler(&logs, nil)),
				readPullRequest: workflow.readPullRequest, applyMergeability: workflow.applyMergeability, mergeStateWait: workflow.mergeStateWait}
			runner.hold = func(row record.OutboxRow) bool {
				if row.ID == id {
					t.Errorf("retired kind row %d reached the claim path", id)
				}
				return false
			}
			for range 2 {
				if err := runner.RunOnce(t.Context()); err != nil {
					t.Fatal(err)
				}
			}

			if got := client.postsTo(issue); got != 1 {
				t.Errorf("the separate board lane posted %d messages, want 1", got)
			}
			if _, ok := rowState(earlier); ok {
				t.Errorf("the earlier role-message row %d did not finish", earlier)
			}
			if got, ok := rowState(id); !ok || got != before {
				t.Errorf("retired kind row %d = %+v (present %t), want it unchanged as %+v", id, got, ok, before)
			}
			if got, ok := rowState(later); ok != tc.laterWaits || (ok && got != laterBefore) {
				t.Errorf("later role-message row %d = %+v (present %t), want it left unchanged: %t", later, got, ok, tc.laterWaits)
			}
			lines := loggedLines(t, logs.String(), outboxUnreadableLine)
			if len(lines) != 1 || lines[0]["row"] != float64(id) || lines[0]["kind"] != kind || lines[0]["why"] != "kind" ||
				lines[0]["lane"] != string(tc.lane) {
				t.Errorf("unreadable-row log = %v, want one unknown-kind warning for %s row %d on %s", lines, kind, id, tc.lane)
			}
			if got, want := runner.UnreadableRows(), map[string]int{kind: 1}; !maps.Equal(got, want) {
				t.Errorf("UnreadableRows = %v, want %v", got, want)
			}
		})
	}
}

// RunOnce lists every lane at once, so a row this build cannot read counts while that list holds
// it, and a lane the list no longer holds counts nothing: here the row's next_at moves an hour past
// the clock, so the second list leaves it out.
func TestRunOnceStopsCountingARowItNoLongerLists(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	clock := microClock()
	now := clock.Now()
	id := plantOutboxRow(t, pool, "LEGION-1", probeUnknownKind, record.LaneBoard, `{"probeKey":1}`, now)
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: record.NewStore(), dispatch: &postingDispatch{},
		now: clock.Now, clock: clock, log: quietLogger()}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, want := runner.UnreadableRows(), map[string]int{string(probeUnknownKind): 1}; !maps.Equal(got, want) {
		t.Fatalf("UnreadableRows after the first RunOnce = %v, want %v", got, want)
	}
	if _, err := pool.Exec(context.Background(), `update outbox set next_at = $2 where id = $1`, id, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := runner.UnreadableRows(); len(got) != 0 {
		t.Errorf("UnreadableRows after the row left RunOnce's list = %v, want none", got)
	}
}
