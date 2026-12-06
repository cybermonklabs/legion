package api

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestConcurrentRankWritesOnABoardGiveAStrictOrderEqualToASerialHistory(t *testing.T) {
	t.Parallel()
	const project = "BOARD"
	testConcurrentRankHistory(t, rankHistoryRoutes{
		path:        "/api/v1/issues",
		listPath:    "/api/v1/issues?project=" + project,
		project:     project,
		gapFrom:     " from issues where key <> $1 and ",
		decodeList:  decodeBody[[]rankHistoryCard],
		createEvent: rankHistoryEvent{kind: "issue.created"},
		moveEvent:   rankHistoryEvent{kind: "issue.updated"},
	})
}

// A write names cards by title so the same schedule can run against a fresh
// collection, where the create routes can assign different issue keys or ids.
type rankHistoryWrite struct{ title, before, after string }

func (w rankHistoryWrite) creates() bool { return w.before == "" && w.after == "" }

type rankHistoryRow struct {
	name     string
	seed     []string
	writes   []rankHistoryWrite
	waveSize int // Zero means all writes run in one wave with the gap-read barrier.
}

func rankHistoryRows() []rankHistoryRow {
	gap := rankHistoryRow{name: "moves_into_one_gap", seed: []string{"A", "B"}}
	end := rankHistoryRow{name: "appends_and_moves_to_the_end"}
	for i := range 12 {
		title := fmt.Sprintf("Card %02d", i+1)
		// A and B are adjacent. A move after A and one before B do not share
		// an issue owner lock, so the board's allocator must order them.
		move := rankHistoryWrite{title: title, after: "A"}
		if i >= 6 {
			move = rankHistoryWrite{title: title, before: "B"}
		}
		gap.seed = append(gap.seed, title)
		gap.writes = append(gap.writes, move)
		end.seed = append(end.seed, title)
		end.writes = append(end.writes,
			rankHistoryWrite{title: fmt.Sprintf("Append %02d", i+1)},
			rankHistoryWrite{title: title, after: "Last"})
	}
	end.seed = append(end.seed, "Last")
	opposing := rankHistoryRow{
		name: "opposing_moves",
		seed: []string{"X", "Y"},
		writes: []rankHistoryWrite{
			{title: "X", before: "Y"},
			{title: "Y", before: "X"},
		},
	}
	appends := rankHistoryRow{name: "seventy_appends_in_waves_of_ten", waveSize: 10}
	for i := range 70 {
		appends.writes = append(appends.writes, rankHistoryWrite{title: fmt.Sprintf("Append %02d", i+1)})
	}
	return []rankHistoryRow{gap, end, opposing, appends}
}

type rankHistoryCard struct {
	Key, ID, Title, Rank string
}

func (c rankHistoryCard) id() string { return cmp.Or(c.Key, c.ID) }

type rankHistoryEvent struct{ kind, change string }

type rankHistoryRoutes struct {
	path, listPath, project, gapFrom string
	decodeList                       func(testing.TB, *httptest.ResponseRecorder) []rankHistoryCard
	createEvent, moveEvent           rankHistoryEvent
}

type rankHistoryFixture struct {
	routes  rankHistoryRoutes
	handler http.Handler
	ids     map[string]string
}

func newRankHistoryFixture(t *testing.T, ctx context.Context, routes rankHistoryRoutes, h http.Handler, seed []string) *rankHistoryFixture {
	t.Helper()
	f := &rankHistoryFixture{routes: routes, handler: h, ids: make(map[string]string)}
	if routes.project != "" {
		serveRankHistoryCall(t, ctx, h, rankRaceCall{
			name: "create project", method: http.MethodPost, target: "/api/v1/projects", status: http.StatusCreated,
			body: map[string]any{"key": routes.project, "name": routes.project},
		})
	}
	for _, title := range seed {
		f.commit(t, ctx, rankHistoryWrite{title: title})
	}
	return f
}

func (f *rankHistoryFixture) call(w rankHistoryWrite) rankRaceCall {
	if w.creates() {
		body := map[string]any{"title": w.title}
		if f.routes.project != "" {
			body["project"], body["force"] = f.routes.project, true
		}
		return rankRaceCall{name: w.title, method: http.MethodPost, target: f.routes.path, body: body, status: http.StatusCreated}
	}
	place := make(map[string]string, 1)
	if w.before != "" {
		place["before"] = f.ids[w.before]
	}
	if w.after != "" {
		place["after"] = f.ids[w.after]
	}
	return rankRaceCall{name: w.title, method: http.MethodPatch, target: f.routes.path + "/" + f.ids[w.title],
		body: map[string]any{"rank": place}, status: http.StatusOK}
}

func (f *rankHistoryFixture) record(t *testing.T, w rankHistoryWrite, answer *httptest.ResponseRecorder) string {
	t.Helper()
	card := decodeBody[rankHistoryCard](t, answer)
	id := card.id()
	if card.Title != w.title || id == "" || (!w.creates() && id != f.ids[w.title]) {
		t.Fatalf("rank write for %q returned unexpected card %+v", w.title, card)
	}
	f.ids[w.title] = id
	return id
}

func (f *rankHistoryFixture) commit(t *testing.T, ctx context.Context, w rankHistoryWrite) {
	t.Helper()
	f.record(t, w, serveRankHistoryCall(t, ctx, f.handler, f.call(w)))
}

func serveRankHistoryCall(t *testing.T, ctx context.Context, h http.Handler, call rankRaceCall) *httptest.ResponseRecorder {
	t.Helper()
	answer := httptest.NewRecorder()
	h.ServeHTTP(answer, newDispatchRequest(t, call.method, call.target, call.body, "alice").WithContext(ctx))
	requireRankHistoryAnswer(t, call, answer)
	return answer
}

func requireRankHistoryAnswer(t *testing.T, call rankRaceCall, answer *httptest.ResponseRecorder) {
	t.Helper()
	if answer.Code != call.status {
		t.Fatalf("%s %s for %q: status=%d want %d: %s", call.method, call.target, call.name, answer.Code, call.status, answer.Body)
	}
}

func (f *rankHistoryFixture) orderedTitles(t *testing.T, ctx context.Context) []string {
	t.Helper()
	answer := serveRankHistoryCall(t, ctx, f.handler, rankRaceCall{
		name: "list the collection", method: http.MethodGet, target: f.routes.listPath, status: http.StatusOK,
	})
	cards := f.routes.decodeList(t, answer)
	if len(cards) != len(f.ids) {
		t.Fatalf("listed %d cards, want %d", len(cards), len(f.ids))
	}
	keys := make(map[string]string, len(cards))
	for _, c := range cards {
		if c.Rank == "" {
			t.Fatalf("listed card %q (%s) has an empty rank key", c.Title, c.id())
		}
		if first, ok := keys[c.Rank]; ok {
			t.Fatalf("duplicate rank key %q: %q and %q (%s)", c.Rank, first, c.Title, c.id())
		}
		keys[c.Rank] = c.Title
	}
	order := make([]string, len(cards))
	for i, c := range cards {
		if f.ids[c.Title] != c.id() || c.id() == "" {
			t.Fatalf("listing returned unexpected card %+v", c)
		}
		order[i] = c.Title
	}
	checkStrictRanks(cards, func(card rankHistoryCard) string { return card.Rank }, func(previous, next rankHistoryCard) {
		t.Fatalf("listing is not in byte order: %q (%q) before %q (%q)", previous.Title, previous.Rank, next.Title, next.Rank)
	})
	return order
}

func testConcurrentRankHistory(t *testing.T, routes rankHistoryRoutes) {
	t.Helper()
	for _, row := range rankHistoryRows() {
		t.Run(row.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			probe := storetest.Open(t)
			options := testServerOptions{store: probe, settle: time.Hour}
			var barrier *rankReadBarrier
			if row.waveSize == 0 {
				barrier, options.tracer = newRankReadBarrier(row.writes, routes.gapFrom)
			}
			h, database, _ := newTestServer(t, options)
			if barrier != nil {
				if maxConns := int(database.Pool.Config().MaxConns); len(row.writes) > 24 || len(row.writes) >= maxConns {
					t.Fatalf("gap-read barrier needs at most 24 writers and fewer than MaxConns: %d writers, MaxConns=%d", len(row.writes), maxConns)
				}
			}
			concurrent := newRankHistoryFixture(t, ctx, routes, h, row.seed)
			var seedEventID int64
			if err := probe.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&seedEventID); err != nil {
				t.Fatalf("read last setup event id: %v", err)
			}

			written := make(map[string]rankHistoryWrite, len(row.writes))
			for wave := range slices.Chunk(row.writes, cmp.Or(row.waveSize, len(row.writes))) {
				commitConcurrentRankWave(t, ctx, concurrent, probe.Pool, barrier, wave, written)
			}
			got := concurrent.orderedTitles(t, ctx)
			history := rankEventHistory(t, ctx, probe.Pool, seedEventID, routes, written)

			serialHandler, _, _ := newTestServer(t, testServerOptions{settle: time.Hour})
			serial := newRankHistoryFixture(t, ctx, routes, serialHandler, row.seed)
			for _, write := range history {
				serial.commit(t, ctx, write)
			}
			if want := serial.orderedTitles(t, ctx); !slices.Equal(got, want) {
				t.Fatalf("concurrent order %v differs from event-id serial order %v (writes: %+v)", got, want, history)
			}
		})
	}
}

func commitConcurrentRankWave(t *testing.T, ctx context.Context, f *rankHistoryFixture, probe *store.Pool, barrier *rankReadBarrier, writes []rankHistoryWrite, written map[string]rankHistoryWrite) {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if barrier != nil {
		defer barrier.release()
	}
	calls := make([]rankRaceCall, len(writes))
	answers := make([]<-chan *httptest.ResponseRecorder, len(writes))
	for i, write := range writes {
		calls[i] = f.call(write)
		answers[i] = calls[i].start(t, ctx, f.handler)
	}
	if barrier != nil {
		barrier.wait(t, ctx, probe, calls, answers)
		barrier.release()
	}
	for i, call := range calls {
		answer := testwait.Receive(t, "rank write for "+call.name+" to answer", answers[i])
		requireRankHistoryAnswer(t, call, answer)
		id := f.record(t, writes[i], answer)
		if _, ok := written[id]; ok {
			t.Fatalf("two rank writes returned id %q", id)
		}
		written[id] = writes[i]
	}
}

// Each rank write draws its event id after acquiring the collection lock. The
// event ids, not goroutine starts or HTTP response order, give the serial history.
func rankEventHistory(t *testing.T, ctx context.Context, pool *store.Pool, after int64, routes rankHistoryRoutes, written map[string]rankHistoryWrite) []rankHistoryWrite {
	t.Helper()
	rows, err := pool.Query(ctx, `
		select id, coalesce(issue_key, payload->>'id', ''), type, coalesce(payload->>'change', '')
		from events where id > $1 and type in ('issue.created', 'issue.updated', 'priority.updated')
		order by id
	`, after)
	if err != nil {
		t.Fatalf("read rank write events: %v", err)
	}
	defer rows.Close()
	seen := make(map[string]int64, len(written))
	history := make([]rankHistoryWrite, 0, len(written))
	for rows.Next() {
		var id int64
		var card string
		var event rankHistoryEvent
		if err := rows.Scan(&id, &card, &event.kind, &event.change); err != nil {
			t.Fatalf("scan rank write event: %v", err)
		}
		write, ok := written[card]
		if !ok {
			t.Fatalf("unexpected event %d (%+v) for %q after setup", id, event, card)
		}
		want := routes.moveEvent
		if write.creates() {
			want = routes.createEvent
		}
		if event != want {
			t.Fatalf("event %d for %q = %+v, want %+v", id, write.title, event, want)
		}
		if first, ok := seen[card]; ok {
			t.Fatalf("rank write for %q has two events: %d and %d", write.title, first, id)
		}
		seen[card] = id
		history = append(history, write)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate rank write events: %v", err)
	}
	for card, write := range written {
		if _, ok := seen[card]; !ok {
			t.Fatalf("no rank write event for %q (%s)", write.title, card)
		}
	}
	return history
}

// The pauses match the final gap query, not the earlier named-neighbour lookup.
// Each marked writer gets its own pause; seed writes and serial replay are unmarked.
type rankReadBarrier struct {
	trace  storetest.StatementTrace
	pauses []*storetest.StatementPause
}

func newRankReadBarrier(writes []rankHistoryWrite, gapFrom string) (*rankReadBarrier, pgx.QueryTracer) {
	b := &rankReadBarrier{}
	tracers := []pgx.QueryTracer{&b.trace}
	for _, write := range writes {
		pause := storetest.NewStatementPause(func(s storetest.TracedStatement) bool {
			return s.Request == write.title && strings.Contains(s.SQL, gapFrom) &&
				strings.HasSuffix(s.SQL, " limit 1") && storetest.ClassifyStatement(s).Class == storetest.PlainRead
		})
		b.pauses = append(b.pauses, pause)
		tracers = append(tracers, pause)
	}
	return b, storetest.CombineTracers(tracers...)
}

func (b *rankReadBarrier) release() {
	for _, pause := range b.pauses {
		pause.Release()
	}
}

func (b *rankReadBarrier) wait(t *testing.T, ctx context.Context, probe *store.Pool, calls []rankRaceCall, answers []<-chan *httptest.ResponseRecorder) {
	t.Helper()
	atGap := make([]bool, len(calls))
	paused := make(map[uint32]bool, len(calls))
	testwait.Eventually(t, "every rank writer to read its gap or wait behind a paused writer", func() bool {
		var pids []uint32
		for i, call := range calls {
			select {
			case answer := <-answers[i]:
				t.Fatalf("rank write for %q answered before the gap barrier opened: %d %s", call.name, answer.Code, answer.Body)
			default:
			}
			if !atGap[i] {
				select {
				case statement := <-b.pauses[i].Arrived():
					atGap[i] = true
					paused[statement.PID] = true
				default:
					if txs := b.trace.Transactions(call.name); len(txs) != 0 {
						pids = append(pids, txs[len(txs)-1][0].PID)
					}
				}
			}
		}
		if len(paused) == len(calls) {
			return true
		}
		if len(paused) == 0 || len(paused)+len(pids) != len(calls) {
			return false
		}
		blockers, err := storetest.BackendLockBlockers(ctx, probe, pids)
		if err != nil {
			t.Fatal(err)
		}
		// An issue owner lock can be held by a writer itself waiting on the
		// rank lock. Count only chains that end at a paused connection, not
		// a transient lock wait that can end before the barrier opens.
		stopped := maps.Clone(paused)
		for previous := 0; previous != len(stopped); {
			previous = len(stopped)
			for pid, holders := range blockers {
				if slices.ContainsFunc(holders, func(holder uint32) bool { return stopped[holder] }) {
					stopped[pid] = true
				}
			}
		}
		return len(stopped) == len(calls)
	})
}
