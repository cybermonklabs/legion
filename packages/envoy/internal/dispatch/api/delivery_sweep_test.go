package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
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
// whose write delivers to a session: the write's attempt is sent by the relay, and the process
// dies inside that send - the client gave up meanwhile - leaving the attempt pending under its
// claim. A repeat under the write's key inside that claim answers the write the key made and
// sends nothing: the claim's holder may still be sending. Then, with no repeat at all, the
// delivery of this build is finished by the relay and by nothing else: the sweep of this build
// sends nothing however long the claim has lapsed (settleOwedDeliveries,
// dispatch://INFRA-7343), and the relay's own next try, once the held send has run out of the
// window the listener client gives it, sends the attempt again under the one dedupe id of that
// delivery (D2), which the listener drops if the first frame did land. One attempt, sent, with
// one receipt.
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
				envoyURL: listener.url, clock: clock, tracer: fresh, relay: true,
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
				if err := served.settleOwedDeliveries(context.Background()); err != nil {
					t.Fatalf("sweep pass %d: %v", pass+1, err)
				}
				if sent := listener.answered(key); sent != 0 {
					t.Fatalf("after sweep pass %d the listener answered %d sends under %s, want none: this build's "+
						"sweep sends nothing", pass+1, sent, key)
				}
			}

			window := start.Add(dispatchenvoy.CallWindow)
			clock.AwaitArmedAt(t, "the window of the send the stand-in holds", window)
			clock.Set(window)
			settledRow := testwait.Until(t, "the relay's next try of the intent to settle the attempt (attempts, state, receipts)",
				func() (string, bool) {
					var attempts, receipts int
					var state string
					if err := database.Pool.QueryRow(context.Background(),
						`select count(*), coalesce(min(state), '') from `+table+` where `+column+` = $1`, owner).Scan(&attempts, &state); err != nil {
						t.Fatal(err)
					}
					receiptType, receiptField := "message.delivery", "message_id"
					if route.comment {
						receiptType, receiptField = "comment.delivery", "comment_id"
					}
					if err := database.Pool.QueryRow(context.Background(),
						`select count(*) from events where type = $1 and payload ->> $2 = $3`, receiptType, receiptField, owner,
					).Scan(&receipts); err != nil {
						t.Fatal(err)
					}
					return fmt.Sprintf("%s holds %d attempts, the first %q, with %d receipts", owner, attempts, state, receipts),
						attempts == 1 && state == "sent" && receipts == 1
				})
			if sent := listener.answered(key); sent != 1 {
				t.Fatalf("the listener answered %d sends under %s, want the relay's one next try (%s)", sent, key, settledRow)
			}
		})
	}
}

// A comment's mentions are sent after the comment's response, on the server's lifetime rather
// than on the request (the outbox's relay, relay_intent.go): a client that is answered and drops its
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
				envoyURL: listener.URL, clock: clocktest.Held(), relay: true,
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
			testwait.Receive(t, "the relay's send of the mention to reach the listener", sending)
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

// Only what a dead process owed is sent again: an attempt its live sender still holds, one a
// later retry overtook, one opened inside the last minute that its writer has not claimed yet, and
// one past the window a repeat is recognised in are each left alone. The live claim (10 seconds
// old), the overtaking retry's claim (1 second old) and the unclaimed attempt's opening (now) are
// dated from the database's now() at the pass's first read of the attempts (restampAtFirstRead),
// so the pass reads them at those ages however long a loaded machine took to bring the row there:
// seeded at those ages, they would have aged since, and past model.DeliveryClaimLapse the pass
// would read them as owed.
//
// The sweep itself sends nothing in this build: it settles what nothing can send, and the one
// attempt that is owed is adopted by the outbox's intent pass and sent by the relay beside the
// server, which is what the wait below is for (dispatch://INFRA-7343). That outbox starts once the
// attempts stand: it adopts when it takes its hold, and then once a minute, when the live claim
// would have lapsed too.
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
		ctx := context.Background()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		var id string
		if err := tx.QueryRow(ctx, `
			insert into messages (author, body, target) values ($1, 'Status?', 'session:s1') returning id::text
		`, author).Scan(&id); err != nil {
			t.Fatal(err)
		}
		for number, shape := range attempts {
			var err error
			if shape == "-" {
				_, err = tx.Exec(ctx, `
					insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
					values ($1, $2, 'steer', 's1', 'pending', $3)
				`, id, number+1, author)
			} else {
				_, err = tx.Exec(ctx, `
					insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
					values ($1, $2, 'steer', 's1', 'pending', now() - $3::interval, now() - $4::interval, $5)
				`, id, number+1, strings.Split(shape, "/")[0], strings.Split(shape, "/")[1], author)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return id
	}
	live := message("10 seconds/2 minutes")
	overtaken := message("5 minutes/6 minutes", "1 second/1 minute")
	unclaimed := message("-")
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
	if err := served.settleOwedDeliveries(context.Background()); err != nil {
		t.Fatal(err)
	}
	relayBesideOnce(t, database)
	want := []string{owed + ":steer"}
	keys := testwait.Until(t, "the relay to send the one attempt a dead process owed", func() ([]string, bool) {
		sent := keysOf(sends)
		return sent, len(sent) > 0
	})
	at.requireRestamped(t, "the relay's intent pass", 3)
	if !equalStrings(keys, want) {
		t.Fatalf("the sends were %v, want only the owed %s (live %s, overtaken %s, unclaimed %s, old %s)",
			keys, owed, live, overtaken, unclaimed, old)
	}
}

// The delivery resume loop runs the sweep: started as cmd/dispatch starts it, with the server's
// settle pass, it sends the side question a dead process left owed without anybody asking. It
// sends no delivery attempt: the outbox's relay sends those (dispatch://INFRA-7343).
func TestTheDeliveryResumeLoopSendsAnOwedSideQuestion(t *testing.T) {
	t.Parallel()
	listener, sends := newBroadcastListener(t, agentSessions)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, clock: clocktest.Held()})
	createTestIssue(t, handler, "LOOP", "An owed side question")
	document := createProjectDocument(t, handler, "LOOP", "Glossary", "# Glossary\n\nA word.\n").ID
	id := sweepRig{t: t, database: database}.strandSideQuestions(document, 1, "30 seconds")[0]
	start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	ticks := clocktest.New(start)
	leases := sweepLeases(t, database)
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runDeliveryResumeOn(ctx, ticks, MaintenanceSweepInterval, leases, served.settleOwedDeliveries)
	}()
	first := start.Add(MaintenanceSweepInterval)
	ticks.AwaitArmedAt(t, "the delivery resume loop's first tick", first)
	ticks.Set(first)
	testwait.Until(t, "the delivery resume loop's send of the owed side question (the keys the listener was sent)", func() ([]string, bool) {
		keys := keysOf(sends)
		return keys, len(keys) > 0
	})
	stop()
	testwait.Receive(t, "the delivery resume loop's return once its context ended", done)
	testwait.Returns(t, "the server's detached work, the sweep's sends among it, to end once the delivery resume loop stopped", served.detached.Wait)
	if keys := keysOf(sends); !equalStrings(keys, []string{"definition:" + id}) {
		t.Fatalf("the loop sent %v, want the owed side question of %s", keys, id)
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

func (rig sweepRig) strandSideQuestions(document string, count int, ago string) []string {
	rig.t.Helper()
	rows, err := rig.database.Pool.Query(context.Background(), `
		insert into definitions (id, person, artifact_id, words, writer, agent_question, question_owed, created_at)
		select gen_random_uuid(), 'alice', $1::uuid, array['word ' || n], 's1', 'What is word ' || n || '?', true,
		       now() - $3::interval
		from generate_series(1, $2) n
		returning id::text
	`, document, count, ago)
	if err != nil {
		rig.t.Fatalf("strand side questions: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		rig.t.Fatalf("strand side questions: %v", err)
	}
	return ids
}

func (rig sweepRig) strandStoppedDefine(document string) string {
	rig.t.Helper()
	var id string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		insert into definitions (id, person, artifact_id, words, attempts, started_at, heartbeat_at, created_at)
		values (gen_random_uuid(), 'alice', $1::uuid, array['word'], 1, now() - $2::interval, now() - $2::interval, now() - $2::interval)
		returning id::text
	`, document, intervalOf(runHeartbeatLapse+5*time.Second)).Scan(&id); err != nil {
		rig.t.Fatalf("strand a stopped Define: %v", err)
	}
	return id
}

func (rig sweepRig) defineRun(id string) string {
	rig.t.Helper()
	var attempts int
	var heartbeat time.Time
	if err := rig.database.Pool.QueryRow(context.Background(),
		`select attempts, heartbeat_at from definitions where id = $1::uuid`, id).Scan(&attempts, &heartbeat); err != nil {
		rig.t.Fatalf("read Define %s's run: %v", id, err)
	}
	return fmt.Sprintf("attempt %d with its heartbeat at %s", attempts, heartbeat.Format(time.RFC3339Nano))
}

// INFRA-258, INFRA-448. The sweep never sticks on an attempt nothing can send. A closed issue is
// no longer one of those: every sender takes a delivery there (lockIssue,
// lockedCommentAllowingClosed), so the attempts a dead process left on a closed issue - a
// message's and a comment mention's - are sent like any other, each under its own attempt number.
// What nothing can send is a mention attempt whose comment no longer holds its mention, settled
// failed with that cause and the receipt its row owes instead of being picked again on every
// pass, and one whose document is no longer a project's, which the pass reads with its own cause
// (undeliverableDocumentGone) and keeps out of what it settles. However many of either there are,
// they never crowd what can be sent: a batch's worth and one more of each cause. A second pass
// changes nothing.
//
// The sweep itself sends nothing in this build: what a dead process owed is adopted by the
// outbox's intent pass and sent by the relay beside the server (dispatch://INFRA-7343), so every
// attempt a dead process left is seeded as that older build left it - with no delivery intent of
// its own - and the sends are waited for rather than read off the pass.
func TestTheDeliverySweepSettlesWhatItCannotSend(t *testing.T) {
	t.Parallel()
	listener, sends := newBroadcastListener(t, agentSessions)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		envoyURL: listener.URL, clock: clocktest.Held(),
	})
	served.sweepBatch = 3
	rig := sweepRig{t: t, database: database}
	closed := createTestIssue(t, handler, "STUCK", "Closed under its deliveries")
	open := createTestIssue(t, handler, "OPEN", "Still open")
	document := createProjectDocument(t, handler, "OPEN", "Project runbook", "# Runbook\n\nStep one.\n").ID
	unsendable := served.sweepBatchSize() + 1

	goneMentions := rig.strandMentions(open, unsendable, "10 minutes", false)
	documentMentions := rig.strandDocumentMentions(document, unsendable, "9 minutes")
	rig.exec(`update artifacts set issue_key = $2 where id = $1::uuid`, document, open)
	closedMessage := createIssueMessage(t, handler, closed, map[string]any{
		"body": "Status?", "target": "session:s1", "delivery": "steer",
	}, "alice").ID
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
	if state := awaitAttemptSettled(t, database, closedMessage, "", 1); state != "sent" {
		t.Fatalf("the closed issue's message settled %s, want it sent before the test strands it", state)
	}
	rig.exec(`
		update comment_deliveries set state = 'pending', envelope_id = null,
		       claimed_at = now() - interval '5 minutes', created_at = now() - interval '5 minutes'
		where comment_id = $1
	`, closedMention)
	rig.exec(`
		update message_deliveries set state = 'pending', envelope_id = null,
		       claimed_at = now() - interval '5 minutes', created_at = now() - interval '5 minutes'
		where message_id = $1
	`, closedMessage)
	strandIntentsOf(t, database, closedMention, closedMessage)
	if closing := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+closed,
		map[string]string{"status": "done"}, "alice"); closing.Code != http.StatusOK {
		t.Fatalf("close the issue: status=%d body=%s", closing.Code, closing.Body.String())
	}
	if len(goneMentions) != unsendable || len(documentMentions) != unsendable {
		t.Fatalf("seeded %d mention-gone and %d document-gone attempts, want %d of each",
			len(goneMentions), len(documentMentions), unsendable)
	}

	mentionKey, messageKey := closedMention+":session:s1:steer", closedMessage+":steer"
	want := []string{mentionKey, mentionKey, messageKey, messageKey}
	slices.Sort(want)
	settledCounts := func() map[string]int {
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
		"the closed issue's message attempts sent": 1,
		"the closed issue's mention attempts sent": 1,
		"mention-gone attempts failed":             unsendable,
		"mention-gone receipts":                    unsendable,
		"document-gone attempts settled":           0,
		"attempts left pending":                    unsendable,
	}
	for pass := range 2 {
		if err := served.settleOwedDeliveries(context.Background()); err != nil {
			t.Fatalf("sweep pass %d: %v", pass+1, err)
		}
		reading := testwait.Until(t, "the relay to send the attempts the dead process owed on the closed issue",
			func() (string, bool) {
				sent := keysOf(sends)
				slices.Sort(sent)
				return fmt.Sprintf("sent %v; the closed issue's delivery intents %v", sent,
					intentShapes(t, database, closedMessage, closedMention)), slices.Equal(sent, want)
			})
		keys := keysOf(sends)
		slices.Sort(keys)
		if !slices.Equal(keys, want) {
			t.Fatalf("after sweep pass %d the listener was sent %v, want the comment's first send and the closed issue's two attempts %v (%s)",
				pass+1, keys, want, reading)
		}
		// A recorded send does not mean the relay's settlement has committed.
		awaitIntentsSettled(t, database, closedMessage, closedMention)
		if got := settledCounts(); !maps.Equal(got, wantSettled) {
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
		t.Fatalf("the pass reads %v with a full batch=%v, want %d attempts, each %q; the document's attempts are %v",
			causes, full, served.sweepBatchSize(), undeliverableDocumentGone,
			rig.count(`select count(*) from comment_deliveries where comment_id = any($1::uuid[]) and state = 'pending'`,
				documentMentions))
	}
}

func letSettlementsQueueAtOnce(process *store.Store) {
	limits := process.Pool.TurnLimits()
	limits.GiveWay = 0
	process.Pool.SetTurnLimitsForTest(limits)
}

// Two processes can settle one attempt from the same read. Both settles and, between them, the
// lapse of the first one's claim queue on the comment's owner lock, and PostgreSQL grants a queued
// lock in order. So the second settle runs after the first committed and after its claim lapsed,
// having read whatever it reads before the lock while the attempt was still pending: only the
// pending condition of its update refuses it. Without the lapse the claim alone would.
func TestTheSweepSettlesAnUndeliverableMentionOnce(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	rig := sweepRig{t: t, database: database}
	issue := createTestIssue(t, handler, "ONCE", "A mention that is gone")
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
	other := &server{deps: served.deps}
	other.deps.Store = storetest.Reopened(t, database, func(*pgxpool.Config) {})
	settleIn := func(process *server) func() (bool, error) {
		letSettlementsQueueAtOnce(process.deps.Store)
		return func() (bool, error) { return process.settleUndeliverableMention(ctx, owed[0]) }
	}
	lapse := func() (bool, error) {
		return true, pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if err := store.LockOwner(ctx, tx, store.IssueOwner(issue)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `update comment_deliveries set claimed_at = now() - interval '10 minutes' where comment_id = any($1::uuid[])`, gone)
			return err
		})
	}
	type answer struct {
		done bool
		err  error
	}
	steps := []struct {
		name string
		run  func() (bool, error)
		want bool
	}{{"the first settle", settleIn(served), true}, {"the lapse of its claim", lapse, true}, {"the second settle", settleIn(other), false}}
	answers := make([]chan answer, len(steps))
	for i, step := range steps {
		answers[i] = make(chan answer, 1)
		go func() {
			done, err := step.run()
			answers[i] <- answer{done, err}
		}()
		storetest.WaitForLockWaiters(t, holder, i+1)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the owner lock: %v", err)
	}
	for i, step := range steps {
		if got := testwait.Receive(t, step.name+" to answer", answers[i]); got.err != nil || got.done != step.want {
			t.Errorf("%s = %v (%v), want %v", step.name, got.done, got.err, step.want)
		}
	}
	if receipts := rig.count(`select count(*) from events where type = 'comment.delivery' and payload->>'comment_id' = any($1::text[])`, gone); receipts != 1 {
		t.Errorf("the attempt has %d receipts after two settles, want 1", receipts)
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
	letSettlementsQueueAtOnce(database)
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

// A mention attempt a later attempt overtook, and that no sender ever settled, is settled
// superseded by the delivery sweep: the attempt that overtook it delivered the comment, so the
// rule that decides what stands (model.MentionAttemptStandsSQL) leaves nothing to send, and
// without the sweep's settle pass the attempt would stay pending for good. The sweep settles it
// failed with possiblySentSupersededText, gives its claim back and sends nothing. That pass
// (settleSupersededMentions) is one of the two this issue keeps running in production
// (server.go, SettleDeliveries).
//
// The overtaken attempt is left as the build before the delivery intents left it
// (asAnOlderBuildsAttempt): pending, claim-free and with no intent of its own, which is what the
// sweep takes. The Retry's own attempt is sent by this build's relay (relaySeededIntents), as
// every attempt of this build is (dispatch://INFRA-7343).
func TestTheSweepSettlesAnOvertakenAttemptNoSenderSettled(t *testing.T) {
	t.Parallel()
	listener, state := newMentionListener(t)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		envoyURL: listener.URL,
	})
	issue := createInteractionIssue(t, handler, "TEST", "An overtaken attempt", "before")
	comment := postMentionOfS1(t, handler, issue.Key, "the overtaken one")
	retry := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment+"/deliveries",
		map[string]any{"delivery": "steer"}, "alice")
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry the mention: status=%d body=%s", retry.Code, retry.Body.String())
	}
	asAnOlderBuildsAttempt(t, database, comment, 1, 0)
	relaySeededIntents(t, served, database, comment)
	sent := waitForCommentDeliveries(t, database, comment, "the Retry's attempt sent",
		func(attempts []model.CommentDelivery) bool {
			return len(attempts) == 2 && attempts[1].State == "sent"
		})
	if sent[0].State != "pending" {
		t.Fatalf("the attempt the Retry overtook = %#v, want it still pending: the Retry settled nothing of it", sent[0])
	}

	if err := served.settleOwedDeliveries(context.Background()); err != nil {
		t.Fatalf("resume the owed deliveries: %v", err)
	}
	settled := waitForCommentDeliveries(t, database, comment, "both attempts settled",
		func(attempts []model.CommentDelivery) bool {
			return len(attempts) == 2 && attempts[0].State != "pending" && attempts[1].State != "pending"
		})
	if settled[0].State != "failed" || settled[0].Error == nil || *settled[0].Error != possiblySentSupersededText {
		t.Fatalf("the attempt the Retry overtook = %#v, want the sweep to have settled it superseded: "+
			"the attempt that overtook it delivered the comment", settled[0])
	}
	if !unclaimedSettled(t, database, comment, "session:s1", 1) {
		t.Fatal("the attempt the sweep superseded kept a claim")
	}
	if sends := state.bodiesTo("s1"); len(sends) != 1 {
		t.Fatalf("the listener took %v of the comment, want the Retry's send alone: a superseded attempt "+
			"is settled, never sent", sends)
	}
}

func startResumeSweep(t *testing.T, ticks *clocktest.Fake, interval time.Duration, leases duty.Leases, settle func(context.Context) error) <-chan error {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	finished := make(chan struct{})
	testcleanup.Add(t, func() {
		stop()
		testwait.Receive(t, "the single resume pass to release its lease", finished)
	})
	answer := make(chan error, 1)
	first := ticks.Now().Add(interval)
	go func() {
		defer close(finished)
		var err error
		runDeliveryResumeOn(ctx, ticks, interval, leases, func(ctx context.Context) error {
			defer stop()
			err = settle(ctx)
			return err
		})
		answer <- err
	}()
	ticks.AwaitArmedAt(t, "the resume loop's first tick", first)
	ticks.Set(first)
	return answer
}

func strandedSideQuestionsOn(t *testing.T, handler http.Handler, rig sweepRig, project string, count int, ago string) []string {
	t.Helper()
	createTestIssue(t, handler, project, "Owed side questions")
	document := createProjectDocument(t, handler, project, "Glossary", "# Glossary\n\nA word.\n").ID
	return rig.strandSideQuestions(document, count, ago)
}

func TestTheDeliveryResumeRunsUnderALeaseOfItsOwn(t *testing.T) {
	t.Parallel()
	listener, _, started, release := stallingSweepListener(t)
	defer release()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		envoyURL: listener.URL, clock: clocktest.Held(),
	})
	rig := sweepRig{t: t, database: database}
	strandedSideQuestionsOn(t, handler, rig, "RESUME", deliverySweepWorkers+1, "30 seconds")
	ticks := clocktest.New(time.Now())
	deliveryDone := startResumeSweep(t, ticks, MaintenanceSweepInterval, sweepLeases(t, database), served.settleOwedDeliveries)
	for range deliverySweepWorkers {
		testwait.Receive(t, "each resume worker's send to stall", started)
	}

	ctx := context.Background()
	held, err := duty.LeaseHeld(ctx, database.Pool, DeliveryResumeLease)
	if err != nil || !held {
		t.Fatalf("delivery-resume is held during the send = %t, %v; want true", held, err)
	}
	second := storetest.SecondProcess(t, database)
	maintenanceLeases := sweepLeases(t, second)
	ticks.Advance(time.Second)
	next := ticks.Now().Add(MaintenanceSweepInterval)
	runSweep(t, func(ctx context.Context) {
		runMaintenanceSweepOn(ctx, ticks, second.Pool, MaintenanceSweepInterval, maintenanceLeases)
	})
	for range 2 {
		rig.exec(seedExpiredSweepKeys, 1)
		ticks.AwaitArmedAt(t, "the other runner's maintenance tick", next)
		ticks.Set(next)
		testwait.Until(t, "maintenance to delete the key while the resume's send is held", func() (int, bool) {
			left := rig.count(`select count(*) from request_keys where idempotency_key = 'sweep-1'`)
			return left, left == 0
		})
		next = next.Add(MaintenanceSweepInterval)
	}
	release()
	if err := testwait.Receive(t, "the delivery resume to finish", deliveryDone); err != nil {
		t.Fatal(err)
	}
	if left := rig.count(`select count(*) from definitions where question_owed`); left != 1 {
		t.Errorf("owed side questions after the stalled pass crosses its cutoff: %d, want the unstarted one", left)
	}
}

type resumeSweepTraceKey struct{}

func TestAResumePassStartsNoRoundReadOrSendAfterItsCutoff(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, after       string
		mentions, settled int
	}{
		{name: "before a read", after: "from definitions"},
		{name: "inside a settle round", after: "commit", mentions: 100, settled: 40},
		{name: "between settle rounds", after: "commit", mentions: 101, settled: 100},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ticks := clocktest.New(time.Now())
			var crossed bool
			var seen int
			var late []string
			trace := &sweepQueryTrace{
				match: func(ctx context.Context, sql string) bool {
					return ctx.Value(resumeSweepTraceKey{}) == true && sql != "rollback"
				},
				start: func(sql string) {
					if crossed {
						late = append(late, sql)
					}
				},
				end: func(sql string, data pgx.TraceQueryEndData) {
					matched := sql == test.after || (test.settled == 0 && strings.Contains(sql, test.after))
					if !crossed && data.Err == nil && matched {
						seen++
						if seen == max(1, test.settled) {
							crossed = true
							ticks.Advance(MaintenanceSweepInterval)
						}
					}
				},
			}
			listener, sends := newBroadcastListener(t, agentSessions)
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
				envoyURL: listener.URL, clock: clocktest.Held(), tracer: trace,
			})
			rig := sweepRig{t: t, database: database}
			issue := createTestIssue(t, handler, "CUT", "Resume cutoff")
			if test.mentions > 0 {
				rig.strandMentions(issue, test.mentions, "10 minutes", false)
			} else {
				document := createProjectDocument(t, handler, "CUT", "Glossary", "# Glossary\n\nA word.\n").ID
				rig.strandSideQuestions(document, 1, "30 seconds")
			}
			done := startResumeSweep(t, ticks, MaintenanceSweepInterval, sweepLeases(t, database), func(ctx context.Context) error {
				return served.settleOwedDeliveries(context.WithValue(ctx, resumeSweepTraceKey{}, true))
			})
			if err := testwait.Receive(t, "the pass to leave the remaining attempts owed", done); err != nil {
				t.Fatal(err)
			}
			if !crossed || len(late) != 0 {
				t.Errorf("cutoff crossed=%t; %d statements started after it", crossed, len(late))
				if len(late) != 0 {
					t.Logf("first late statement: %s", late[0])
				}
			}
			if pending := rig.count(`select count(*) from comment_deliveries where state = 'pending'`); pending != test.mentions-test.settled {
				t.Errorf("pending mention attempts: %d, want %d", pending, test.mentions-test.settled)
			}
			if keys := keysOf(sends); len(keys) != 0 {
				t.Errorf("listener received %v, want no sends", keys)
			}
		})
	}
	t.Run("in the feed loop", func(t *testing.T) {
		t.Parallel()
		listener, sends, started, release := stallingSweepListener(t)
		defer release()
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
			envoyURL: listener.URL, clock: clocktest.Held(),
		})
		rig := sweepRig{t: t, database: database}
		strandedSideQuestionsOn(t, handler, rig, "FEED", deliverySweepBatch, "30 seconds")
		ticks := clocktest.New(time.Now())
		done := startResumeSweep(t, ticks, MaintenanceSweepInterval, sweepLeases(t, database), served.settleOwedDeliveries)
		for range deliverySweepWorkers {
			testwait.Receive(t, "each worker to be busy with an owed send", started)
		}
		ticks.Advance(MaintenanceSweepInterval)
		release()
		if err := testwait.Receive(t, "the pass to finish its started sends", done); err != nil {
			t.Fatal(err)
		}
		if keys := keysOf(sends); len(keys) != deliverySweepWorkers {
			t.Errorf("listener received %d sends, want %d", len(keys), deliverySweepWorkers)
		}
	})
	t.Run("in the resume of stopped Defines", func(t *testing.T) {
		t.Parallel()
		for _, test := range []struct{ name, after string }{
			{name: "before their read", after: "select id::text from definitions"},
			{name: "between their read and a resume", after: "select id::text, person from definitions"},
		} {
			t.Run(test.name, func(t *testing.T) {
				t.Parallel()
				ticks := clocktest.New(time.Now())
				var crossed bool
				var late []string
				trace := &sweepQueryTrace{
					match: func(ctx context.Context, sql string) bool {
						return ctx.Value(resumeSweepTraceKey{}) == true && sql != "rollback"
					},
					start: func(sql string) {
						if crossed {
							late = append(late, sql)
						}
					},
					end: func(sql string, data pgx.TraceQueryEndData) {
						if !crossed && data.Err == nil && strings.Contains(sql, test.after) {
							crossed = true
							ticks.Advance(MaintenanceSweepInterval)
						}
					},
				}
				listener, _ := newBroadcastListener(t, agentSessions)
				handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
					envoyURL: listener.URL, clock: clocktest.Held(), tracer: trace,
					rewriteDefine: NewRewriteDefine(RewriteDefineConfig{Model: standInModel(modeltest.New(t).URL), Rules: reviewer.DefaultRules}),
				})
				rig := sweepRig{t: t, database: database}
				createTestIssue(t, handler, "STOP", "Stopped Defines at the cutoff")
				document := createProjectDocument(t, handler, "STOP", "Glossary", "# Glossary\n\nA word.\n").ID
				stopped := rig.strandStoppedDefine(document)
				run := rig.defineRun(stopped)
				pass := context.WithValue(context.Background(), sweepCutoffKey{},
					sweepCutoff{clock: ticks, at: ticks.Now().Add(MaintenanceSweepInterval)})
				if err := served.settleOwedDeliveries(context.WithValue(pass, resumeSweepTraceKey{}, true)); err != nil {
					t.Fatal(err)
				}
				if !crossed || len(late) != 0 {
					t.Errorf("cutoff crossed=%t; %d statements started after it", crossed, len(late))
					if len(late) != 0 {
						t.Logf("first late statement: %s", late[0])
					}
				}
				if resumed := rig.defineRun(stopped); resumed != run {
					t.Errorf("the stopped Define went from %s to %s; want it left for a later pass, the cutoff having come %s",
						run, resumed, test.name)
				}
			})
		}
	})
}

type settlementLockTrace struct {
	t      *testing.T
	wall   clock.Clock
	result chan error
}

type attemptUpdateKey struct{}

func (tr *settlementLockTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if sweepCutoffFrom(ctx).clock != tr.wall || !strings.Contains(data.SQL, "update comment_deliveries") {
		return ctx
	}
	if _, err := conn.Exec(ctx, `set local statement_timeout = 0`); err != nil {
		tr.t.Errorf("isolate the attempt's lock timeout: %v", err)
	}
	return context.WithValue(ctx, attemptUpdateKey{}, true)
}

func (tr *settlementLockTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(attemptUpdateKey{}) != true {
		return
	}
	select {
	case tr.result <- data.Err:
	default:
		tr.t.Error("the cutoff pass updated the attempt more than once")
	}
}

func TestASettlementWaitingOnItsAttemptsRowAcrossTheCutoffRollsBack(t *testing.T) {
	t.Parallel()
	for _, superseded := range []bool{false, true} {
		name := "undeliverable"
		if superseded {
			name = "superseded"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wall := clock.Real()
			lockResult := make(chan error, 1)
			trace := &settlementLockTrace{t: t, wall: wall, result: lockResult}
			listener, _ := newBroadcastListener(t, agentSessions)
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
				envoyURL: listener.URL, clock: clocktest.Held(), tracer: trace,
			})
			rig := sweepRig{t: t, database: database}
			issue := createTestIssue(t, handler, "LOCK", "Attempt held at the cutoff")
			id := rig.strandMentions(issue, 1, "10 minutes", superseded)[0]
			if superseded {
				rig.exec(`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
					values ($1, 'session:s1', 2, 'steer', 's1', 'sent')`, id)
			}
			ctx := context.Background()
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(ctx) }()
			if _, err := holder.Exec(ctx, `select from comment_deliveries where comment_id = $1 and attempt = 1 for update`, id); err != nil {
				t.Fatal(err)
			}
			ticks := clocktest.New(time.Now())
			leases := sweepLeases(t, database)
			var cutoff sweepCutoff
			done := startResumeSweep(t, ticks, MaintenanceSweepInterval, leases, func(ctx context.Context) error {
				ctx, stop := context.WithTimeout(ctx, 5*time.Second)
				defer stop()
				cutoff = sweepCutoff{clock: wall, at: wall.Now().Add(time.Second)}
				return served.settleOwedDeliveries(context.WithValue(ctx, sweepCutoffKey{}, cutoff))
			})
			storetest.WaitForLockWaiters(t, holder, 1)
			if err := testwait.Receive(t, "the interrupted settlement to roll back", done); err != nil {
				t.Fatal(err)
			}
			var pgErr *pgconn.PgError
			select {
			case err = <-lockResult:
			default:
				t.Fatal("pgx did not trace Postgres' answer to the blocked update")
			}
			if !errors.As(err, &pgErr) || pgErr.Code != "55P03" || !strings.Contains(pgErr.Message, "due to lock timeout") {
				t.Fatalf("the update returned %v, want Postgres lock_timeout (55P03)", err)
			}
			if err := wall.Sleep(ctx, cutoff.at.Sub(wall.Now())); err != nil {
				t.Fatal(err)
			}
			if pending := rig.count(`select count(*) from comment_deliveries where comment_id = $1 and attempt = 1 and state = 'pending'`, id); pending != 1 {
				t.Fatalf("pending attempts after the cutoff: %d, want 1", pending)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			done = startResumeSweep(t, ticks, MaintenanceSweepInterval, leases, served.settleOwedDeliveries)
			if err := testwait.Receive(t, "the next pass to settle the attempt", done); err != nil {
				t.Fatal(err)
			}
			if failed := rig.count(`select count(*) from comment_deliveries where comment_id = $1 and attempt = 1 and state = 'failed'`, id); failed != 1 {
				t.Errorf("failed attempts after the next pass: %d, want 1", failed)
			}
		})
	}
}

func TestTheCutoffOfASweepEndsASettlementsWaitForItsTurn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		hold func(ctx context.Context, database *store.Store, owner store.Owner) (pgx.Tx, error)
		wait func(t *testing.T, database *store.Store, done <-chan error) (error, bool)
	}{
		{"in memory, behind a write of its own process",
			func(ctx context.Context, database *store.Store, owner store.Owner) (pgx.Tx, error) {
				return database.Pool.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error { return store.LockOwner(ctx, tx, owner) })
			},
			func(t *testing.T, database *store.Store, done <-chan error) (error, bool) {
				return storetest.AwaitWriterInMemory(t, database, "the sweep's settlement", done)
			}},
		{"in Postgres, behind a write of another process",
			func(ctx context.Context, database *store.Store, owner store.Owner) (pgx.Tx, error) {
				tx, err := database.Pool.Begin(ctx)
				if err == nil {
					err = store.LockOwner(ctx, tx, owner)
				}
				return tx, err
			},
			func(t *testing.T, database *store.Store, done <-chan error) (error, bool) {
				err, early, _ := storetest.AwaitOwnerLockWaiter(t, database, "the sweep's settlement", done)
				return err, early
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener, _ := newBroadcastListener(t, agentSessions)
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, clock: clocktest.Held()})
			rig := sweepRig{t: t, database: database}
			issue := createTestIssue(t, handler, "TURN", "Owner held at the cutoff")
			awaitNoSettlementOwed(t, database)
			id := rig.strandMentions(issue, 1, "10 minutes", false)[0]
			letSettlementsQueueAtOnce(database)
			ctx := context.Background()
			holder, err := row.hold(ctx, database, store.IssueOwner(issue))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(ctx) }()
			attempts := func(state string) int {
				return rig.count(`select count(*) from comment_deliveries where comment_id = $1 and attempt = 1 and state = '`+state+`'`, id)
			}
			ticks := clocktest.New(time.Now())
			leases := sweepLeases(t, database)
			done := startResumeSweep(t, ticks, MaintenanceSweepInterval, leases, served.settleOwedDeliveries)
			if err, early := row.wait(t, database, done); early {
				t.Fatalf("the pass returned while the issue was busy: %v", err)
			}
			ticks.Advance(MaintenanceSweepInterval)
			if err := testwait.Receive(t, "the pass to end at its cutoff while the issue is busy", done); err != nil {
				t.Fatalf("the pass ended at its cutoff with %v, want no error", err)
			}
			if waiting := database.Pool.WritersInMemoryForTest(); waiting != 0 {
				t.Errorf("%d writers wait in memory after the cutoff, want none", waiting)
			}
			testwait.Until(t, "no backend to wait for the issue after the cutoff", func() (int, bool) {
				waiting, _ := storetest.OwnerLockWaiters(t, database)
				return waiting, waiting == 0
			})
			if pending := attempts("pending"); pending != 1 {
				t.Fatalf("pending attempts after the cutoff: %d, want 1", pending)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			done = startResumeSweep(t, ticks, MaintenanceSweepInterval, leases, served.settleOwedDeliveries)
			if err := testwait.Receive(t, "the next pass to settle the attempt", done); err != nil {
				t.Fatal(err)
			}
			if failed := attempts("failed"); failed != 1 {
				t.Errorf("failed attempts after the next pass: %d, want 1", failed)
			}
		})
	}
}

func TestASettlementOfTheSweepWaitsForItsTurnWithoutAConnection(t *testing.T) {
	t.Parallel()
	for _, superseded := range []bool{false, true} {
		name := "undeliverable"
		if superseded {
			name = "superseded"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			listener, _ := newBroadcastListener(t, agentSessions)
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, clock: clocktest.Held()})
			rig := sweepRig{t: t, database: database}
			issue := createTestIssue(t, handler, "TURN", "A busy issue with an attempt to settle")
			awaitNoSettlementOwed(t, database)
			id := rig.strandMentions(issue, 1, "10 minutes", superseded)[0]
			if superseded {
				rig.exec(`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
					values ($1, 'session:s1', 2, 'steer', 's1', 'sent')`, id)
			}
			published, unsubscribe := served.deps.Events.Subscribe()
			defer unsubscribe()
			storetest.RequireWaitWithoutConnection(t, database, store.IssueOwner(issue), "the sweep", func(ctx context.Context) error {
				pass, stop := withSweepCutoff(poolguard.WithTransactionTracking(ctx), clock.Real(), time.Hour)
				defer stop()
				return served.settleOwedDeliveries(pass)
			})
			if failed := rig.count(`select count(*) from comment_deliveries where comment_id = $1 and attempt = 1 and state = 'failed'`, id); failed != 1 {
				t.Errorf("failed attempts after the pass: %d, want 1", failed)
			}
			if receipts := rig.count(`select count(*) from events where type = 'comment.delivery' and payload->>'comment_id' = $1`, id); receipts != 1 {
				t.Errorf("the attempt has %d receipts, want 1", receipts)
			}
			if sent := len(published); sent != 1 {
				t.Errorf("the broker's subscriber holds %d events, want the receipt alone", sent)
			}
		})
	}
}

func stallingSweepListener(t *testing.T) (*httptest.Server, *broadcastListener, <-chan struct{}, func()) {
	t.Helper()
	release, letGo := heldUntilReleased(t)
	started := make(chan struct{}, deliverySweepWorkers)
	listener, sends := newBroadcastListener(t, agentSessions, func(_ http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" {
			select {
			case started <- struct{}{}:
			default:
			}
			<-release
		}
		return false
	})
	return listener, sends, started, letGo
}

func TestAResumePassSendsTheOwedSideQuestionsBeforeItSettles(t *testing.T) {
	t.Parallel()
	listener, sends, started, release := stallingSweepListener(t)
	defer release()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		envoyURL: listener.URL, clock: clocktest.Held(),
	})
	rig := sweepRig{t: t, database: database}
	issue := createTestIssue(t, handler, "FIRST", "Side questions before the settle rounds")
	unsendable := rig.strandMentions(issue, 3, "10 minutes", false)
	document := createProjectDocument(t, handler, "FIRST", "Glossary", "# Glossary\n\nA word.\n").ID
	ids := rig.strandSideQuestions(document, deliverySweepWorkers+1, "30 seconds")
	lapsed := rig.strandSideQuestions(document, 1, fmt.Sprintf("%d seconds", int((sideQuestionWait+time.Second).Seconds())))[0]
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := store.LockOwner(ctx, holder, store.IssueOwner(issue)); err != nil {
		t.Fatal(err)
	}
	ticks := clocktest.New(time.Now())
	done := startResumeSweep(t, ticks, MaintenanceSweepInterval, sweepLeases(t, database), served.settleOwedDeliveries)
	for range deliverySweepWorkers {
		testwait.Receive(t, "each side question's send to start while the settle round waits on the owner lock", started)
	}
	testwait.Until(t, "the lapsed side question to be cleared while the mention round waits on the owner lock", func() (int, bool) {
		cleared := rig.count(`select count(*) from definitions
			where id = $1::uuid and not question_owed and writer is null and agent_question is null`, lapsed)
		return cleared, cleared == 1
	})
	if settled := rig.count(`select count(*) from comment_deliveries where state <> 'pending'`); settled != 0 {
		t.Fatalf("settled attempts while the owner lock is held: %d, want 0", settled)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the settle rounds to settle every unsendable attempt while the sends are held", func() (int, bool) {
		left := rig.count(`select count(*) from comment_deliveries where state = 'pending'`)
		return left, left == 0
	})
	select {
	case err := <-done:
		t.Fatalf("the pass returned %v before its sends answered", err)
	default:
	}
	release()
	if err := testwait.Receive(t, "the pass to return once its sends settle", done); err != nil {
		t.Fatal(err)
	}
	want := make([]string, len(ids))
	for i, id := range ids {
		want[i] = "definition:" + id
	}
	slices.Sort(want)
	if keys := keysOf(sends); !slices.Equal(keys, want) {
		t.Errorf("listener receipt keys: %v, want each side question once: %v", keys, want)
	}
	if failed := rig.count(`select count(*) from comment_deliveries where state = 'failed' and comment_id = any($1::uuid[])`, unsendable); failed != len(unsendable) {
		t.Errorf("failed unsendable attempts: %d, want %d", failed, len(unsendable))
	}
}

// A failed read of the stopped Defines a pass would resume costs the pass nothing else: the pass
// logs it and still clears the side question whose wait ended, sends the owed one and settles the
// mention attempt nothing can send. The read fails on a column of definitions that only it reads
// (heartbeat_at), renamed in this test's own database.
//
// Negative control: the resume of stopped Defines run first and its error returned.
func TestAFailedReadOfTheStoppedDefinesLeavesTheRestOfTheResumePass(t *testing.T) {
	t.Parallel()
	readFailure := make(chan error, 1)
	trace := &sweepQueryTrace{
		match: func(_ context.Context, sql string) bool {
			return strings.Contains(sql, "select id::text, person from definitions")
		},
		end: func(_ string, data pgx.TraceQueryEndData) {
			select {
			case readFailure <- data.Err:
			default:
			}
		},
	}
	listener, sends := newBroadcastListener(t, agentSessions)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		envoyURL: listener.URL, clock: clocktest.Held(), tracer: trace,
		rewriteDefine: NewRewriteDefine(RewriteDefineConfig{Model: standInModel(modeltest.New(t).URL), Rules: reviewer.DefaultRules}),
	})
	rig := sweepRig{t: t, database: database}
	issue := createTestIssue(t, handler, "UNREAD", "A failed read of the stopped Defines")
	unsendable := rig.strandMentions(issue, 1, "10 minutes", false)[0]
	document := createProjectDocument(t, handler, "UNREAD", "Glossary", "# Glossary\n\nA word.\n").ID
	owed := rig.strandSideQuestions(document, 1, "30 seconds")[0]
	lapsed := rig.strandSideQuestions(document, 1, fmt.Sprintf("%d seconds", int((sideQuestionWait+time.Second).Seconds())))[0]
	rig.exec(`alter table definitions rename column heartbeat_at to heartbeat_at_renamed`)

	if err := served.settleOwedDeliveries(context.Background()); err != nil {
		t.Fatalf("the pass returned %v; want the failed read of the stopped Defines logged, not the pass's failure", err)
	}
	select {
	case err := <-readFailure:
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42703" {
			t.Fatalf("the read of the stopped Defines answered %v; want 42703 for its renamed column", err)
		}
	default:
		t.Fatal("the pass never read the stopped Defines, so the failure this test makes never came")
	}
	if cleared := rig.count(`select count(*) from definitions
		where id = $1::uuid and not question_owed and writer is null and agent_question is null`, lapsed); cleared != 1 {
		t.Errorf("the side question whose wait ended is cleared: %d, want 1", cleared)
	}
	if keys := keysOf(sends); !slices.Equal(keys, []string{"definition:" + owed}) {
		t.Errorf("listener receipt keys: %v, want the owed side question's alone: definition:%s", keys, owed)
	}
	if failed := rig.count(`select count(*) from comment_deliveries where state = 'failed' and comment_id = $1::uuid`, unsendable); failed != 1 {
		t.Errorf("failed unsendable attempts: %d, want 1", failed)
	}
}

func TestASendHandedOutBeforeTheCutoffFinishesAndThePassWaitsForIt(t *testing.T) {
	t.Parallel()
	listener, sends, started, release := stallingSweepListener(t)
	defer release()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		envoyURL: listener.URL, clock: clocktest.Held(),
	})
	rig := sweepRig{t: t, database: database}
	strandedSideQuestionsOn(t, handler, rig, "SEND", deliverySweepWorkers+1, "30 seconds")
	ticks := clocktest.New(time.Now())
	done := startResumeSweep(t, ticks, MaintenanceSweepInterval, sweepLeases(t, database), served.settleOwedDeliveries)
	for range deliverySweepWorkers {
		testwait.Receive(t, "the listener to receive each worker's send before the cutoff", started)
	}
	ticks.Advance(MaintenanceSweepInterval)
	if held, err := duty.LeaseHeld(context.Background(), database.Pool, DeliveryResumeLease); err != nil || !held {
		t.Fatalf("resume lease while the send is still stalled after the cutoff = %t, %v; want true", held, err)
	}
	select {
	case err := <-done:
		t.Fatalf("the pass returned %v before the send answered", err)
	default:
	}
	release()
	if err := testwait.Receive(t, "the pass to return once the send settles", done); err != nil {
		t.Fatal(err)
	}
	if keys := keysOf(sends); len(keys) != deliverySweepWorkers {
		t.Errorf("listener receipt keys: %v, want one for each of the %d sends started before cutoff", keys, deliverySweepWorkers)
	}
	if sent := rig.count(`select count(*) from definitions where not question_owed`); sent != deliverySweepWorkers {
		t.Errorf("the pass returned with %d side questions settled sent, want %d", sent, deliverySweepWorkers)
	}
}

func TestOwedSideQuestionsAStoppedResumePassLeavesAreSentOnceByTheNext(t *testing.T) {
	t.Parallel()
	listener, sends, started, release := stallingSweepListener(t)
	defer release()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		envoyURL: listener.URL, clock: clocktest.Held(),
	})
	rig := sweepRig{t: t, database: database}
	ids := strandedSideQuestionsOn(t, handler, rig, "OWED", 12, "30 seconds")
	ticks := clocktest.New(time.Now())
	leases := sweepLeases(t, database)
	done := startResumeSweep(t, ticks, MaintenanceSweepInterval, leases, served.settleOwedDeliveries)
	for range deliverySweepWorkers {
		testwait.Receive(t, "the first pass to hand out one send per worker", started)
	}
	ticks.Advance(MaintenanceSweepInterval)
	release()
	if err := testwait.Receive(t, "the first pass to finish", done); err != nil {
		t.Fatal(err)
	}
	if left := rig.count(`select count(*) from definitions where question_owed`); left != len(ids)-deliverySweepWorkers {
		t.Errorf("owed side questions after the first pass: %d, want %d", left, len(ids)-deliverySweepWorkers)
	}
	done = startResumeSweep(t, ticks, MaintenanceSweepInterval, leases, served.settleOwedDeliveries)
	if err := testwait.Receive(t, "the next pass to send what is left", done); err != nil {
		t.Fatal(err)
	}
	want := make([]string, len(ids))
	for i, id := range ids {
		want[i] = "definition:" + id
	}
	slices.Sort(want)
	if keys := keysOf(sends); !slices.Equal(keys, want) {
		t.Errorf("listener receipt keys: %v, want each key once: %v", keys, want)
	}
	if owed := rig.count(`select count(*) from definitions where question_owed`); owed != 0 {
		t.Errorf("side questions still owed across both passes: %d, want 0", owed)
	}
}
