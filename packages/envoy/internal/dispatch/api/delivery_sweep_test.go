package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type restampAtFirstRead struct {
	table   string
	restamp func(ctx context.Context) (int64, error)
	armed   atomic.Bool
	done    chan struct{}
	rows    int64
	err     error
}

func newRestampAtFirstRead(table string) *restampAtFirstRead {
	return &restampAtFirstRead{table: table, done: make(chan struct{})}
}

func (r *restampAtFirstRead) arm(restamp func(ctx context.Context) (int64, error)) {
	r.restamp = restamp
	r.armed.Store(true)
}

func (r *restampAtFirstRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, r.table) && r.armed.CompareAndSwap(true, false) {
		r.rows, r.err = r.restamp(context.Background())
		close(r.done)
	}
	return ctx
}

func (r *restampAtFirstRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *restampAtFirstRead) disarm() bool { return !r.armed.CompareAndSwap(true, false) }

func (r *restampAtFirstRead) requireRestamped(t *testing.T, what string, want int64) {
	t.Helper()
	if !r.disarm() {
		t.Fatalf("%s ran no statement naming %s, so the rows it read kept the ages they had before it", what, r.table)
	}
	testwait.Receive(t, "the restamp of "+r.table+" at the first read of "+what+" to return", r.done)
	if r.err != nil {
		t.Fatalf("date the rows of %s from the database's now() at the first read of %s: %v", r.table, what, r.err)
	}
	if r.rows != want {
		t.Fatalf("the first read of %s by %s dated %d rows from the database's now(), want %d", r.table, what, r.rows, want)
	}
}

type holdingListener struct {
	*broadcastListener
	url     string
	started chan string
	release func()
	mu      sync.Mutex
	held    map[string]int
}

func newHoldingListener(t *testing.T) *holdingListener {
	t.Helper()
	release, releaseOnce := heldUntilReleased(t)
	listener := &holdingListener{started: make(chan string, 16), release: releaseOnce, held: map[string]int{}}
	server, sends := newBroadcastListener(t, agentSessions, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
			return false
		}
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read a send: %v", err)
		}
		r.Body = io.NopCloser(bytes.NewReader(data))
		var request struct {
			IdempotencyKey string `json:"idempotency_key"`
		}
		if err := json.Unmarshal(data, &request); err != nil {
			t.Errorf("decode a send: %v", err)
		}
		listener.mu.Lock()
		first := listener.held[request.IdempotencyKey] == 0
		listener.held[request.IdempotencyKey]++
		listener.mu.Unlock()
		if !first {
			return false
		}
		listener.started <- request.IdempotencyKey
		select {
		case <-release:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		return true
	})
	listener.broadcastListener, listener.url = sends, server.URL
	return listener
}

func (l *holdingListener) answered(key string) int {
	count := 0
	for _, sent := range keysOf(l.broadcastListener) {
		if sent == key {
			count++
		}
	}
	return count
}

type sweepRoute struct {
	path     func(issue, document string) string
	body     map[string]any
	atCommit bool
	comment  bool
}

var sweepRoutes = map[string]sweepRoute{
	"a send to one session": {
		path: func(string, string) string { return "/api/v1/agents/s1/messages" },
		body: map[string]any{"body": "Status?", "delivery": "steer"},
	},
	"the live view's model switch": {
		path: func(string, string) string { return "/api/v1/agents/s1/messages" },
		body: map[string]any{"body": "/model claude-opus", "delivery": "steer"},
	},
	"an issue message to a session": {
		path: func(issue, _ string) string { return "/api/v1/issues/" + issue + "/messages" },
		body: map[string]any{"body": "Status?", "target": "session:s1", "delivery": "steer"},
	},
	"a broadcast's recipient": {
		path:     func(string, string) string { return "/api/v1/broadcasts" },
		body:     map[string]any{"body": "Status?", "delivery": "steer", "session_ids": []string{"s1"}},
		atCommit: true,
	},
	"a comment's mention": {
		path: func(issue, _ string) string { return "/api/v1/issues/" + issue + "/comments" },
		body: map[string]any{
			"body": "@s1 look", "delivery": "steer", "mentions": []map[string]string{{"target": "session:s1"}},
		},
		atCommit: true,
		comment:  true,
	},
	"a document comment's mention": {
		path: func(_, document string) string { return "/api/v1/artifacts/" + document + "/comments" },
		body: map[string]any{
			"body": "@s1 look", "delivery": "steer", "mentions": []map[string]string{{"target": "session:s1"}},
		},
		atCommit: true,
		comment:  true,
	},
}

// INFRA-258. A delivery finishes on the server whether anyone asks again or not. For every route
// whose write delivers to a session: the write's attempt is sent, and its process dies inside the
// send - the client gave up meanwhile - leaving the attempt pending under its claim. A repeat under
// the write's key inside that claim answers the write the key made and sends nothing: the claim's
// holder may still be sending. Then, with no repeat at all, the delivery sweep sends the attempt
// once its claim lapses, under its own number and so its own idempotency key, which the listener
// drops if the first frame did land; a second pass sends nothing more, and the dead sender's late
// outcome changes nothing.
func TestTheDeliverySweepFinishesEveryDeliveringRouteOnce(t *testing.T) {
	t.Parallel()
	for name, route := range sweepRoutes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			listener := newHoldingListener(t)
			clock := clocktest.New(time.Now())
			start := clock.Now()
			table, column := "message_deliveries", "message_id"
			if route.comment {
				table, column = "comment_deliveries", "comment_id"
			}
			fresh := newRestampAtFirstRead(table)
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
				envoyURL: listener.url, clock: clock, tracer: fresh,
			})
			served.broadcastResolveBudget = pastTheRun
			issue := createTestIssue(t, handler, "SWEEP", "Swept deliveries")
			document := createProjectDocument(t, handler, "SWEEP", "Runbook", "# Runbook\n\nStep one.\n").ID
			path := route.path(issue, document)
			server := httptest.NewServer(handler)
			testcleanup.Add(t, func() {
				listener.release()
				testwait.Returns(t, "the test server's requests to end once the held send was released", server.Close)
			})
			testcleanup.Add(t, func() {
				clock.SetWhen(func(_ time.Time, armed []time.Time) (time.Time, bool) {
					past := start.Add(listenerTakeoverWindow)
					if n := len(armed); n > 0 && armed[n-1].After(past) {
						past = armed[n-1]
					}
					return past, true
				})
			})

			ctx, abort := context.WithCancel(context.Background())
			defer abort()
			answered := make(chan int, 1)
			go func() {
				data, err := json.Marshal(route.body)
				if err != nil {
					t.Error(err)
				}
				request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+path, bytes.NewReader(data))
				if err != nil {
					t.Error(err)
				}
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set("X-Dispatch-User", "alice")
				request.Header.Set(contracts.IdempotencyKeyHeader, "swept")
				response, err := http.DefaultClient.Do(request)
				if err != nil {
					answered <- 0
					return
				}
				_ = response.Body.Close()
				answered <- response.StatusCode
			}()
			key := testwait.Receive(t, "the write's attempt sent to the listener", listener.started)
			owner, _, _ := strings.Cut(key, ":")
			if route.atCommit {
				if status := testwait.Receive(t, "the write's answer at its commit", answered); status != http.StatusCreated {
					t.Fatalf("the broadcast answered %d, want 201 at its commit", status)
				}
			} else {
				abort()
				if status := testwait.Receive(t, "the aborted write's client to give up", answered); status != 0 {
					t.Fatalf("the aborted write answered %d, want the client's own giving up", status)
				}
				if _, err := database.Pool.Exec(context.Background(),
					`update request_keys set leased_at = now() - interval '2 minutes' where idempotency_key = 'swept'`); err != nil {
					t.Fatal(err)
				}
			}

			fresh.arm(func(ctx context.Context) (int64, error) {
				tag, err := database.Pool.Exec(ctx, `update `+table+` set claimed_at = now()
					where `+column+` = $1 and claimed_at is not null`, owner)
				return tag.RowsAffected(), err
			})
			repeat := keyedRequest(t, handler, http.MethodPost, path, route.body, "alice", "swept")
			if fresh.disarm() {
				fresh.requireRestamped(t, "the repeat inside the claim", 1)
			}
			if repeat.Code != http.StatusCreated || !replayed(repeat) {
				t.Fatalf("a repeat inside the claim: status=%d body=%s, want the made write replayed", repeat.Code, repeat.Body.String())
			}
			if sent := listener.answered(key); sent != 0 {
				t.Fatalf("a repeat inside the claim sent %d frames, want none", sent)
			}

			if _, err := database.Pool.Exec(context.Background(), `update `+table+`
				set claimed_at = now() - interval '2 minutes', created_at = now() - interval '2 minutes'
				where `+column+` = $1`, owner); err != nil {
				t.Fatalf("lapse the attempt's claim: %v", err)
			}
			for pass := range 2 {
				if err := served.resumeOwedDeliveries(context.Background()); err != nil {
					t.Fatalf("sweep pass %d: %v", pass+1, err)
				}
				if sent := listener.answered(key); sent != 1 {
					t.Fatalf("after sweep pass %d the listener answered %d sends under %s, want the one resume", pass+1, sent, key)
				}
			}

			listener.release()
			backoff := start.Add(takeoverFirstBackoff)
			clock.AwaitArmedAt(t, "the dead sender's take-over backoff after its held send's late 503", backoff)
			clock.Set(backoff)
			testwait.Returns(t, "the dead sender's detached work to end once its take-over backoff passed", served.detached.Wait)
			testwait.Returns(t, "the dead sender's mention lanes to end once its take-over backoff passed", served.mentions.wait)
			if sent := listener.answered(key); sent != 1 {
				t.Fatalf("after the dead sender's late outcome the listener answered %d sends under %s, want the one resume", sent, key)
			}
			var attempts int
			var state string
			if err := database.Pool.QueryRow(context.Background(),
				`select count(*), min(state) from `+table+` where `+column+` = $1`, owner).Scan(&attempts, &state); err != nil {
				t.Fatal(err)
			}
			receiptType, receiptField := "message.delivery", "message_id"
			if route.comment {
				receiptType, receiptField = "comment.delivery", "comment_id"
			}
			var receipts int
			if err := database.Pool.QueryRow(context.Background(),
				`select count(*) from events where type = $1 and payload ->> $2 = $3`, receiptType, receiptField, owner,
			).Scan(&receipts); err != nil {
				t.Fatal(err)
			}
			if attempts != 1 || state != "sent" || receipts != 1 {
				t.Fatalf("%s holds %d attempts, the first %q, with %d receipts; want one attempt, sent, with one receipt",
					owner, attempts, state, receipts)
			}
		})
	}
}

// A comment's mentions are sent after the comment's response, on the server's lifetime rather
// than on the request (comment_mention_sender.go): a client that is answered and drops its
// connection while a mention is still being sent leaves that send to finish, and its attempt
// settles as what the listener answered rather than as cut off or pending.
func TestACommentsMentionFinishesWhenItsClientGivesUp(t *testing.T) {
	t.Parallel()
	for name, path := range map[string]func(issue, document string) string{
		"an issue comment":   sweepRoutes["a comment's mention"].path,
		"a document comment": sweepRoutes["a document comment's mention"].path,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sending, proceed := make(chan struct{}), make(chan struct{})
			letProceed := sync.OnceFunc(func() { close(proceed) })
			var once sync.Once
			listener, sends := newBroadcastListener(t, agentSessions, func(_ http.ResponseWriter, r *http.Request) bool {
				if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" {
					once.Do(func() {
						close(sending)
						<-proceed
					})
				}
				return false
			})
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
				envoyURL: listener.URL, clock: clocktest.Held(),
			})
			issue := createTestIssue(t, handler, "GONE", "Clients that give up")
			document := createProjectDocument(t, handler, "GONE", "Runbook", "# Runbook\n\nStep one.\n").ID
			server := httptest.NewServer(handler)
			testcleanup.Add(t, func() {
				letProceed()
				testwait.Returns(t, "the test server's requests to end once the held send was let go", server.Close)
			})
			data, err := json.Marshal(sweepRoutes["a comment's mention"].body)
			if err != nil {
				t.Fatal(err)
			}
			ctx, abort := context.WithCancel(context.Background())
			request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+path(issue, document), bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("X-Dispatch-User", "alice")
			gaveUp := make(chan error, 1)
			go func() {
				response, err := http.DefaultClient.Do(request)
				if err == nil {
					_ = response.Body.Close()
				}
				gaveUp <- err
			}()
			if err := testwait.Receive(t, "the comment's answer to its client", gaveUp); err != nil {
				t.Fatalf("the comment was not answered before its mention's send: %v", err)
			}
			testwait.Receive(t, "the mention sender's send to reach the listener", sending)
			abort()
			letProceed()
			state := testwait.Until(t, "the mention's attempt to settle sent (its state)", func() (string, bool) {
				var state string
				if err := database.Pool.QueryRow(context.Background(),
					`select coalesce(min(state), '') from comment_deliveries`).Scan(&state); err != nil {
					t.Fatal(err)
				}
				return state, state == "sent"
			})
			testwait.Returns(t, "the test server's requests to end once the mention's attempt settled", server.Close)
			testwait.Returns(t, "the server's detached work to end once the mention's attempt settled", served.detached.Wait)
			if state != "sent" || len(keysOf(sends)) != 1 {
				t.Fatalf("the mention's attempt is %q after %d sends, want it sent once though the client gave up", state, len(keysOf(sends)))
			}
		})
	}
}

// The sweep resumes only what a dead process owed: an attempt its live sender still holds, one a
// later retry overtook, one opened inside the last minute that its writer has not claimed yet, and
// one past the window a repeat is recognised in are each left alone. The live claim (10 seconds
// old), the overtaking retry's claim (1 second old) and the unclaimed attempt's opening (now) are
// dated from the database's now() at the pass's first read of the attempts (restampAtFirstRead),
// so the pass reads them at those ages however long a loaded machine took to bring the row there:
// seeded at those ages, they would have aged since, and past model.DeliveryClaimLapse the pass
// would read them as owed.
func TestTheDeliverySweepLeavesWhatIsNotOwed(t *testing.T) {
	t.Parallel()
	listener, sends := newBroadcastListener(t, agentSessions)
	at := newRestampAtFirstRead("message_deliveries")
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, clock: clocktest.Held(), tracer: at})
	author, err := json.Marshal(model.Actor{Kind: "user", ID: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	message := func(attempts ...string) string {
		t.Helper()
		var id string
		if err := database.Pool.QueryRow(context.Background(), `
			insert into messages (author, body, target) values ($1, 'Status?', 'session:s1') returning id::text
		`, author).Scan(&id); err != nil {
			t.Fatal(err)
		}
		for number, shape := range attempts {
			if _, err := database.Pool.Exec(context.Background(), `
				insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
				values ($1, $2, 'steer', 's1', 'pending', now() - $3::interval, now() - $4::interval, $5)
			`, id, number+1, strings.Split(shape, "/")[0], strings.Split(shape, "/")[1], author); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	live := message("10 seconds/2 minutes")
	overtaken := message("5 minutes/6 minutes", "1 second/1 minute")
	unclaimed := message()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
		values ($1, 1, 'steer', 's1', 'pending', $2)
	`, unclaimed, author); err != nil {
		t.Fatal(err)
	}
	old := message("5 days/5 days")
	owed := message("5 minutes/5 minutes")
	at.arm(func(ctx context.Context) (int64, error) {
		tag, err := database.Pool.Exec(ctx, `
			update message_deliveries d set claimed_at = case
					when d.message_id = $1 then now() - interval '10 seconds'
					when d.message_id = $2 then now() - interval '1 second'
					else d.claimed_at end,
				created_at = case
					when d.message_id = $1 then now() - interval '2 minutes'
					when d.message_id = $2 then now() - interval '1 minute'
					else now() end
			where (d.message_id = $1 and d.attempt = 1) or (d.message_id = $2 and d.attempt = 2) or (d.message_id = $3 and d.attempt = 1)
		`, live, overtaken, unclaimed)
		return tag.RowsAffected(), err
	})
	if err := served.resumeOwedDeliveries(context.Background()); err != nil {
		t.Fatal(err)
	}
	at.requireRestamped(t, "the sweep's pass", 3)
	if keys := keysOf(sends); !equalStrings(keys, []string{owed + ":steer"}) {
		t.Fatalf("the sweep sent %v, want only the owed %s (live %s, overtaken %s, unclaimed %s, old %s)",
			keys, owed, live, overtaken, unclaimed, old)
	}
}

// The maintenance loop's pass is what runs the sweep: started as cmd/dispatch starts it, with the
// server's resume, it sends what a dead process owed without anybody asking.
func TestTheMaintenanceLoopResumesOwedDeliveries(t *testing.T) {
	t.Parallel()
	listener, sends := newBroadcastListener(t, agentSessions)
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, clock: clocktest.Held()})
	author, err := json.Marshal(model.Actor{Kind: "user", ID: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		with message as (
			insert into messages (author, body, target) values ($1, 'Status?', 'session:s1') returning id
		)
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		select id, 1, 'steer', 's1', 'pending', now() - interval '5 minutes', now() - interval '5 minutes', $1 from message
		returning message_id::text
	`, author).Scan(&id); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	ticks := clocktest.New(start)
	leases := sweepLeases(t, database)
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runMaintenanceSweepOn(ctx, ticks, database.Pool, MaintenanceSweepInterval, leases, served.resumeOwedDeliveries)
	}()
	first := start.Add(MaintenanceSweepInterval)
	ticks.AwaitArmedAt(t, "the maintenance loop's first tick", first)
	ticks.Set(first)
	testwait.Until(t, "the maintenance loop's send of the owed attempt (the keys the listener was sent)", func() ([]string, bool) {
		keys := keysOf(sends)
		return keys, len(keys) > 0
	})
	stop()
	testwait.Receive(t, "the maintenance loop's return once its context ended", done)
	testwait.Returns(t, "the server's detached work, the sweep's sends among it, to end once the maintenance loop stopped", served.detached.Wait)
	if keys := keysOf(sends); !equalStrings(keys, []string{id + ":steer"}) {
		t.Fatalf("the loop sent %v, want the owed attempt of %s", keys, id)
	}
}

type sweepRig struct {
	t        *testing.T
	database *store.Store
}

func (rig sweepRig) exec(sql string, args ...any) {
	rig.t.Helper()
	if _, err := rig.database.Pool.Exec(context.Background(), sql, args...); err != nil {
		rig.t.Fatalf("seed the sweep: %v\n%s", err, sql)
	}
}

func (rig sweepRig) count(sql string, args ...any) int {
	rig.t.Helper()
	var count int
	if err := rig.database.Pool.QueryRow(context.Background(), sql, args...).Scan(&count); err != nil {
		rig.t.Fatalf("count: %v\n%s", err, sql)
	}
	return count
}

func (rig sweepRig) strandMessages(issue string, count int, ago string) []string {
	rig.t.Helper()
	rows, err := rig.database.Pool.Query(context.Background(), `
		with made as (
			insert into messages (issue_key, author, body, target)
			select $1, '{"kind":"user","id":"alice"}', 'Status ' || n, 'session:s1' from generate_series(1, $2) n
			returning id
		)
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		select id, 1, 'steer', 's1', 'pending', now() - $3::interval, now() - $3::interval, '{"kind":"user","id":"alice"}'
		from made
		returning message_id::text
	`, issue, count, ago)
	if err != nil {
		rig.t.Fatalf("strand messages: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		rig.t.Fatalf("strand messages: %v", err)
	}
	return ids
}

func (rig sweepRig) strandKeyedSends(issue string, count int, ago string) []string {
	rig.t.Helper()
	rows, err := rig.database.Pool.Query(context.Background(), `
		with made as (
			insert into messages (issue_key, author, body, target)
			select $1, '{"kind":"user","id":"alice"}', 'Keyed ' || n, 'session:s1' from generate_series(1, $2) n
			returning id
		)
		insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, recovery, created_at)
		select 'alice', 'stranded-' || id, 'digest', 'POST', '/api/v1/issues/' || $1 || '/messages',
		       now() - $3::interval, jsonb_build_object('message_id', id, 'delivery', 'steer'), now() - $3::interval
		from made
		returning recovery ->> 'message_id'
	`, issue, count, ago)
	if err != nil {
		rig.t.Fatalf("strand keyed sends: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		rig.t.Fatalf("strand keyed sends: %v", err)
	}
	return ids
}

func (rig sweepRig) strandMentions(issue string, count int, ago string, mentioned bool) []string {
	rig.t.Helper()
	rows, err := rig.database.Pool.Query(context.Background(), `
		insert into comments (issue_key, author, body)
		select $1, '{"kind":"user","id":"alice"}', '@s1 look ' || n from generate_series(1, $2) n
		returning id::text
	`, issue, count)
	if err != nil {
		rig.t.Fatalf("strand mentions: %v", err)
	}
	return rig.strandMentionAttempts(rows, ago, mentioned)
}

func (rig sweepRig) strandDocumentMentions(document string, count int, ago string) []string {
	rig.t.Helper()
	rows, err := rig.database.Pool.Query(context.Background(), `
		insert into comments (artifact_id, author, body)
		select $1::uuid, '{"kind":"user","id":"alice"}', '@s1 look ' || n from generate_series(1, $2) n
		returning id::text
	`, document, count)
	if err != nil {
		rig.t.Fatalf("strand document mentions: %v", err)
	}
	return rig.strandMentionAttempts(rows, ago, true)
}

func (rig sweepRig) strandMentionAttempts(rows pgx.Rows, ago string, mentioned bool) []string {
	rig.t.Helper()
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		rig.t.Fatalf("strand mentions: %v", err)
	}
	if mentioned {
		rig.exec(`
			insert into comment_mentions (comment_id, target, delivery)
			select id::uuid, 'session:s1', 'steer' from unnest($1::text[]) id
		`, ids)
	}
	rig.exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at)
		select id::uuid, 'session:s1', 1, 'steer', 's1', 'pending', now() - $2::interval, now() - $2::interval
		from unnest($1::text[]) id
	`, ids, ago)
	return ids
}

// INFRA-258, INFRA-448. The sweep never sticks on an attempt nothing can send. A closed issue is
// no longer one of those: every sender takes a delivery there (lockIssue,
// lockedCommentAllowingClosed), so the attempts a dead process left on a closed issue - a
// message's, a keyed send with no attempt at all, a comment mention's - are sent like any other,
// each under its own attempt number. What nothing can send is a mention attempt whose comment no
// longer holds its mention, settled failed with that cause and the receipt its row owes instead
// of being picked again on every pass, and one whose document is no longer a project's, which the
// pass reads with its own cause (undeliverableDocumentGone) and keeps out of what it sends.
// However many of either there are, they never crowd what can be sent out of a pass's batch: a
// batch's worth and one more of each cause, all older than the closed issue's three sendable
// attempts. A second pass changes nothing.
func TestTheDeliverySweepSettlesWhatItCannotSend(t *testing.T) {
	t.Parallel()
	listener, sends := newBroadcastListener(t, agentSessions)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, clock: clocktest.Held()})
	served.sweepBatch = 3
	rig := sweepRig{t: t, database: database}
	closed := createTestIssue(t, handler, "STUCK", "Closed under its deliveries")
	open := createTestIssue(t, handler, "OPEN", "Still open")
	document := createProjectDocument(t, handler, "OPEN", "Project runbook", "# Runbook\n\nStep one.\n").ID
	unsendable := served.sweepBatchSize() + 1

	goneMentions := rig.strandMentions(open, unsendable, "10 minutes", false)
	documentMentions := rig.strandDocumentMentions(document, unsendable, "9 minutes")
	closedMessage := rig.strandMessages(closed, 1, "5 minutes")[0]
	closedKeyed := rig.strandKeyedSends(closed, 1, "5 minutes")[0]
	posted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+closed+"/comments",
		sweepRoutes["a comment's mention"].body, "alice")
	if posted.Code != http.StatusCreated {
		t.Fatalf("post the closed issue's comment: status=%d body=%s", posted.Code, posted.Body.String())
	}
	closedMention := decodeBody[struct {
		ID string `json:"id"`
	}](t, posted).ID
	settledCommentDeliveries(t, database, closedMention)
	rig.exec(`
		update comment_deliveries set state = 'pending', envelope_id = null,
		       claimed_at = now() - interval '5 minutes', created_at = now() - interval '5 minutes'
		where comment_id = $1
	`, closedMention)
	if closing := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+closed,
		map[string]string{"status": "done"}, "alice"); closing.Code != http.StatusOK {
		t.Fatalf("close the issue: status=%d body=%s", closing.Code, closing.Body.String())
	}
	rig.exec(`update artifacts set issue_key = $2 where id = $1::uuid`, document, open)
	if len(goneMentions) != unsendable || len(documentMentions) != unsendable {
		t.Fatalf("seeded %d mention-gone and %d document-gone attempts, want %d of each",
			len(goneMentions), len(documentMentions), unsendable)
	}

	mentionKey := closedMention + ":session:s1:steer"
	want := []string{mentionKey, mentionKey, closedKeyed + ":steer", closedMessage + ":steer"}
	slices.Sort(want)
	settled := func() map[string]int {
		return map[string]int{
			"the closed issue's message attempts sent": rig.count(`
				select count(*) from message_deliveries
				where message_id = any($1::uuid[]) and attempt = 1 and state = 'sent'`,
				[]string{closedMessage, closedKeyed}),
			"the closed issue's mention attempts sent": rig.count(`
				select count(*) from comment_deliveries where comment_id = $1 and attempt = 1 and state = 'sent'`,
				closedMention),
			"mention-gone attempts failed": rig.count(`
				select count(*) from comment_deliveries
				where comment_id = any($1::uuid[]) and state = 'failed' and error = $2`,
				goneMentions, undeliverableMentionGone),
			"mention-gone receipts": rig.count(`
				select count(*) from events where type = 'comment.delivery'
				  and payload ->> 'comment_id' = any($1::text[]) and payload ->> 'error' = $2`,
				goneMentions, undeliverableMentionGone),
			"document-gone attempts settled": rig.count(`
				select count(*) from comment_deliveries where comment_id = any($1::uuid[]) and state <> 'pending'`,
				documentMentions),
			"attempts left pending": rig.count(`
				select count(*) from comment_deliveries where state = 'pending'`) + rig.count(`
				select count(*) from message_deliveries where state = 'pending'`),
		}
	}
	wantSettled := map[string]int{
		"the closed issue's message attempts sent": 2,
		"the closed issue's mention attempts sent": 1,
		"mention-gone attempts failed":             unsendable,
		"mention-gone receipts":                    unsendable,
		"document-gone attempts settled":           0,
		"attempts left pending":                    unsendable,
	}
	for pass := range 2 {
		if err := served.resumeOwedDeliveries(context.Background()); err != nil {
			t.Fatalf("sweep pass %d: %v", pass+1, err)
		}
		if keys := keysOf(sends); !slices.Equal(keys, want) {
			t.Fatalf("after sweep pass %d the listener was sent %v, want the comment's first send and the closed issue's three attempts %v",
				pass+1, keys, want)
		}
		if got := settled(); !maps.Equal(got, wantSettled) {
			t.Fatalf("after sweep pass %d: %v, want %v", pass+1, got, wantSettled)
		}
	}
	undeliverable, full, err := served.undeliverableDeliveries(context.Background())
	if err != nil {
		t.Fatalf("read what the pass cannot send: %v", err)
	}
	causes := map[string]int{}
	for _, attempt := range undeliverable {
		causes[attempt.cause]++
	}
	if !full || !maps.Equal(causes, map[string]int{undeliverableDocumentGone: served.sweepBatchSize()}) {
		t.Fatalf("the pass reads %v with a full batch=%v, want %d attempts, each %q",
			causes, full, served.sweepBatchSize(), undeliverableDocumentGone)
	}
}

// INFRA-258. The sweep sends exactly the attempt it found owed. A delivery a card retry
// overtook while its first sender still held it has two pending attempts once both senders die,
// and the sweep owes only the retry's, the latest: it sends that one, in its own mode and to its
// own session, and never the older attempt in its place. A mention's older attempt is then the
// retry's to answer, and its sender settles it superseded once its own send has landed
// (supersedeOvertakenAttempts); a message's is left as it stands.
func TestTheDeliverySweepSendsTheAttemptItFoundOwed(t *testing.T) {
	t.Parallel()
	t.Run("a comment's mention", func(t *testing.T) {
		t.Parallel()
		listener, sends := newBroadcastListener(t, agentSessions)
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, clock: clocktest.Held()})
		rig := sweepRig{t: t, database: database}
		issue := createTestIssue(t, handler, "BOUND", "Overtaken mentions")
		posted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			sweepRoutes["a comment's mention"].body, "alice")
		if posted.Code != http.StatusCreated {
			t.Fatalf("post the comment: status=%d body=%s", posted.Code, posted.Body.String())
		}
		comment := decodeBody[struct {
			ID string `json:"id"`
		}](t, posted).ID
		settledCommentDeliveries(t, database, comment)
		rig.exec(`
			update comment_deliveries set state = 'pending', envelope_id = null,
			       claimed_at = now() - interval '10 minutes', created_at = now() - interval '10 minutes'
			where comment_id = $1 and attempt = 1
		`, comment)
		rig.exec(`
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at)
			values ($1, 'session:s1', 2, 'btw', 's1', 'pending', now() - interval '5 minutes', now() - interval '5 minutes')
		`, comment)
		before := keysOf(sends)
		if err := served.resumeOwedDeliveries(context.Background()); err != nil {
			t.Fatal(err)
		}
		want := slices.Concat(before, []string{comment + ":session:s1:steer"})
		slices.Sort(want)
		if keys := keysOf(sends); !equalStrings(keys, want) {
			t.Fatalf("the sweep sent %v after the comment's own send, want %v: the retry's attempt alone", keys, want)
		}
		if states := rig.count(`
			select count(*) from comment_deliveries
			where comment_id = $1 and ((attempt, state) = (2, 'sent')
			  or (attempt, state, error) = (1, 'failed', $2))
		`, comment, mentionSupersededError); states != 2 {
			t.Fatalf("after the sweep the attempts are not the retry's sent and the one it overtook " +
				"settled superseded by it")
		}
	})
	t.Run("a message", func(t *testing.T) {
		t.Parallel()
		listener, sends := newBroadcastListener(t, agentSessions)
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, clock: clocktest.Held()})
		rig := sweepRig{t: t, database: database}
		issue := createTestIssue(t, handler, "BOUND", "An overtaken message")
		var message string
		if err := database.Pool.QueryRow(context.Background(), `
			insert into messages (issue_key, author, body, target)
			values ($1, '{"kind":"user","id":"alice"}', 'Status?', 'role:planner')
			returning id::text
		`, issue).Scan(&message); err != nil {
			t.Fatal(err)
		}
		rig.exec(`
			insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
			values ($1, 1, 'steer', 's1', 'pending', now() - interval '10 minutes', now() - interval '10 minutes', '{"kind":"user","id":"alice"}'),
			       ($1, 2, 'steer', 's2', 'pending', now() - interval '5 minutes', now() - interval '5 minutes', '{"kind":"user","id":"alice"}')
		`, message)
		if err := served.resumeOwedDeliveries(context.Background()); err != nil {
			t.Fatal(err)
		}
		if targets := sends.targets(); !slices.Equal(targets, []string{"s2"}) {
			t.Fatalf("the sweep sent to %v, want the retry's attempt to s2 alone", targets)
		}
		if states := rig.count(`
			select count(*) from message_deliveries
			where message_id = $1 and (attempt, state) in ((1, 'pending'), (2, 'sent'))
		`, message); states != 2 {
			t.Fatalf("after the sweep the attempts are not the first pending and the retry's sent")
		}
	})
}

// The sweep's read of the keyed sends it owes a first attempt runs once a minute, over a table that
// holds every keyed write of the last day, so it reads the partial index request_keys_owed_sends
// (0137), which holds only the keyed sends still in flight, rather than every key. The sweep's own
// SQL is explained with sequential scans off, since a table this small is cheapest to scan
// whatever its indexes: the assertion is that the index serves the query, as the custom plan a
// statement's first runs get and as the generic plan Postgres may cache for it afterwards.
func TestTheSweepsKeyedSendReadUsesItsPartialIndex(t *testing.T) {
	t.Parallel()
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin explain transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "set local enable_seqscan = off"); err != nil {
		t.Fatalf("disable sequential scans: %v", err)
	}
	explain := func(query string, args ...any) json.RawMessage {
		t.Helper()
		var planJSON []byte
		if err := tx.QueryRow(ctx, "explain (format json) "+query, args...).Scan(&planJSON); err != nil {
			t.Fatalf("explain %s: %v", query, err)
		}
		var plans []struct {
			Plan json.RawMessage `json:"Plan"`
		}
		if err := json.Unmarshal(planJSON, &plans); err != nil || len(plans) != 1 {
			t.Fatalf("explain output %s: %v, want one plan", planJSON, err)
		}
		return plans[0].Plan
	}
	lease, ttl := served.keyLease().Seconds(), contracts.IdempotencyKeyTTL.Seconds()
	if custom := explain(owedKeyedSendsQuery, lease, ttl, deliverySweepBatch); !planReadsIndex(t, custom, "request_keys_owed_sends") {
		t.Errorf("the custom plan reads no request_keys_owed_sends:\n%s", custom)
	}
	if _, err := tx.Exec(ctx, "prepare owed_keyed_sends (float8, float8, int) as "+owedKeyedSendsQuery); err != nil {
		t.Fatalf("prepare the read: %v", err)
	}
	if _, err := tx.Exec(ctx, "set local plan_cache_mode = force_generic_plan"); err != nil {
		t.Fatalf("force generic plans: %v", err)
	}
	if generic := explain("execute owed_keyed_sends(60, 86400, 100)"); !planReadsIndex(t, generic, "request_keys_owed_sends") {
		t.Errorf("the generic plan reads no request_keys_owed_sends:\n%s", generic)
	}
}

// The sweep settles a mention attempt nothing can send under the comment's owner lock, taken
// before the attempt's update (settleUndeliverableMention), so a writer of the comment that holds
// that lock - an edit that puts the mention back - is waited for, and the settle waits for it
// holding no transaction id. The test holds the lock and requires exactly that, then lets the
// settle through and requires the attempt settled failed.
func TestTheSweepSettlesAnUndeliverableMentionBehindItsOwnersLockHoldingNoTransactionID(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	rig := sweepRig{t: t, database: database}
	issue := createTestIssue(t, handler, "STUCK", "A mention that is gone")
	gone := rig.strandMentions(issue, 1, "10 minutes", false)
	ctx := context.Background()
	owed, _, err := served.undeliverableDeliveries(ctx)
	if err != nil || len(owed) != 1 {
		t.Fatalf("the pass reads %v (%v), want the one attempt whose mention is gone", owed, err)
	}

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := store.LockOwner(ctx, holder, store.IssueOwner(issue)); err != nil {
		t.Fatalf("hold the comment's owner lock: %v", err)
	}
	type settle struct {
		settled bool
		err     error
	}
	settled := make(chan settle, 1)
	go func() {
		ok, err := served.settleUndeliverableMention(ctx, owed[0])
		settled <- settle{settled: ok, err: err}
	}()
	if early, answered, holdingXid := storetest.AwaitOwnerLockWaiter(t, database, "the sweep's settle", settled); answered {
		t.Fatalf("the settle answered (%v, %v) while this test held the comment's owner lock", early.settled, early.err)
	} else if holdingXid != 0 {
		t.Fatalf("the settle waits for the comment's owner lock with a transaction id already open: it failed the " +
			"attempt before it took that lock, under a writer holding the comment's owner")
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the owner lock: %v", err)
	}
	if got := testwait.Receive(t, "the settle's answer once the owner lock was released", settled); got.err != nil || !got.settled {
		t.Fatalf("the settle once the lock was released = %v (%v), want the attempt settled", got.settled, got.err)
	}
	if failed := rig.count(`select count(*) from comment_deliveries where comment_id = any($1::uuid[]) and state = 'failed'`, gone); failed != 1 {
		t.Fatalf("%d attempts of the stranded mention are failed, want its one", failed)
	}
}
