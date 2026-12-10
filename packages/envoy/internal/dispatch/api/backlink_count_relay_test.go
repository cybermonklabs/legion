package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// backlinkQuiet is how long a socket must send nothing for a row to read that the relay sent it no
// frame. A frame the relay owes goes out within milliseconds of the read or the notification that
// owed it, so the window cannot fail a correct relay; it can only miss a frame sent later.
const backlinkQuiet = 300 * time.Millisecond

// backlinkQuietWhy is the why of each quiet span (testwait.Span) here.
const backlinkQuietWhy = "a frame the relay did not send leaves no state on the server to read, the row names no later frame to wait for, " +
	"and the socket's server does real network I/O, which synctest cannot wait on"

// backlinkRelayRig is a live socket server over a database of its own, with this build's count
// definition registered and held by the process (Deps.BacklinkCounts), so a first frame carries
// the reader's stored count as the issue read answers it, and a worker of it the test passes
// itself, as no test server runs the mark loop. Its relay redials within milliseconds, reads again
// within milliseconds of a failed read, and dials through a switch the test turns off (down) and
// on, recording each connection it dials (dials), so a test breaks its listener by ending that
// connection's backend. Every read of the relay's scans runs through onScan where a row sets one,
// as the relay's aroundScan, and is counted once it has returned (scanned).
type backlinkRelayRig struct {
	*liveSocketRig
	relay      *backlinkCountRelay
	identity   *refs.BacklinkIdentity
	definition string
	worker     *refs.BacklinkWorker
	dials      *listenerDials
	down       atomic.Bool
	scanned    atomic.Int64
	onScan     atomic.Pointer[func(attempt int) (func(), error)]
	// retries is every wait the relay asked for before a read again, by the attempt it waited for.
	retries struct {
		sync.Mutex
		attempts []int
	}
}

func newBacklinkRelayRig(t *testing.T, options testServerOptions) *backlinkRelayRig {
	t.Helper()
	if options.store == nil {
		options.store = storetest.Open(t)
	}
	identity := refs.NewBacklinkIdentity(options.store.Pool, "backlink-relay", slog.New(slog.DiscardHandler))
	if err := identity.Refresh(context.Background()); err != nil {
		t.Fatalf("register the count definition: %v", err)
	}
	definition, ok := identity.Current()
	if !ok {
		t.Fatal("the process registered no count definition over a database its own build migrated")
	}
	if options.backlinkCounts == nil {
		options.backlinkCounts = identity
	}
	rig := &backlinkRelayRig{
		liveSocketRig: newLiveSocketRig(t, options, nil),
		identity:      identity,
		definition:    definition.ID,
		dials:         &listenerDials{},
		worker: &refs.BacklinkWorker{
			Pool: options.store.Pool, Definition: definition.ID, Process: "backlink-relay", Logger: slog.New(slog.DiscardHandler),
		},
	}
	rig.relay = rig.served.backlinkRelay
	// Under the relay's mu, which its first subscription takes before it reads any of them.
	rig.relay.mu.Lock()
	rig.relay.backoff = func(int) time.Duration { return 5 * time.Millisecond }
	rig.relay.retry = func(attempt int) time.Duration {
		rig.retries.Lock()
		defer rig.retries.Unlock()
		rig.retries.attempts = append(rig.retries.attempts, attempt)
		return 5 * time.Millisecond
	}
	rig.relay.dial = rig.dials.wrap(func(ctx context.Context) (*pgx.Conn, error) {
		if rig.down.Load() {
			return nil, errors.New("the relay's listener is down")
		}
		return rig.database.Pool.Dedicated(ctx, backlinkRelayApplicationPrefix+rig.relay.process())
	})
	rig.relay.aroundScan = func(attempt int) (func(), error) {
		var after func()
		var err error
		if hook := rig.onScan.Load(); hook != nil {
			after, err = (*hook)(attempt)
		}
		return func() {
			if after != nil {
				after()
			}
			rig.scanned.Add(1)
		}, err
	}
	rig.relay.mu.Unlock()
	return rig
}

// issue creates an issue of project titled title, with fields, as alice, and answers its key.
func (r *backlinkRelayRig) issue(t *testing.T, project, title string, fields map[string]any) string {
	t.Helper()
	body := map[string]any{"project": project, "title": title, "force": true}
	for name, value := range fields {
		body[name] = value
	}
	return createdIssue(t, "file "+title, dispatchRequest(t, r.handler, http.MethodPost, "/api/v1/issues", body, "alice")).Key
}

// cite posts a comment on host, as alice, that names target, which moves target's count.
func (r *backlinkRelayRig) cite(t *testing.T, host, target string) {
	t.Helper()
	createThreadComment(t, r.handler, host, map[string]any{"body": "Waits on dispatch://" + target + "."}, "alice")
}

// settle passes the worker until it settles: no raw mark it has not taken and no issue mark.
func (r *backlinkRelayRig) settle(t *testing.T) {
	t.Helper()
	settleWorker(t, r, r.worker)
}

func settleWorker(t *testing.T, r *backlinkRelayRig, worker *refs.BacklinkWorker) {
	t.Helper()
	refstest.SettleBacklinks(t, r.database.Pool, func(ctx context.Context) error {
		_, err := worker.Pass(ctx)
		return err
	}, worker.Definition)
}

// recount writes a mention of issue into refs from a comment the store holds no row of, which
// every reader sees (refs.VisibleKind) and no access rule keeps from being written, so the
// issue's first part moves, and settles the worker, which counts the issue again and stores its
// next generation, notifying at the commit. A mark alone would move no part, and a count that
// moves none stores nothing and notifies nobody (refs.BacklinkWorker's count pass); so does the
// count of an issue the store does not hold, which counts to no part.
func (r *backlinkRelayRig) recount(t *testing.T, issue string) {
	t.Helper()
	if _, err := r.database.Pool.Exec(context.Background(), `
		insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', gen_random_uuid()::text, 'issue', $1, 'mentions')
	`, issue); err != nil {
		t.Fatalf("cite %s: %v", issue, err)
	}
	r.settle(t)
}

// generation is the generation definition stores of issue, 0 for none.
func (r *backlinkRelayRig) generation(t *testing.T, issue, definition string) int64 {
	t.Helper()
	var generation int64
	if err := r.database.Pool.QueryRow(context.Background(), `
		select coalesce(max(generation), 0) from issue_backlink_counts where issue_key = $1 and definition_id = $2
	`, issue, definition).Scan(&generation); err != nil {
		t.Fatalf("read the generation of %s under %s: %v", issue, definition, err)
	}
	return generation
}

// running reports whether the relay runs a generation, which is whether it holds a subscription.
func (r *backlinkRelayRig) running() bool {
	r.relay.mu.Lock()
	defer r.relay.mu.Unlock()
	return r.relay.generation != nil
}

// connected is the backend pid of every connection the relay dialed that is still connected.
func (r *backlinkRelayRig) connected(t *testing.T) []int32 {
	t.Helper()
	rows, err := r.database.Pool.Query(context.Background(), `select pid from pg_stat_activity where pid = any($1) order by pid`, r.dials.pids())
	if err != nil {
		t.Fatalf("read the relay's listener backends: %v", err)
	}
	pids, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		t.Fatalf("read the relay's listener backends: %v", err)
	}
	return pids
}

// listening waits for the relay's listener to hold its LISTEN.
func (r *backlinkRelayRig) listening(t *testing.T) {
	t.Helper()
	waitListening(t, r.database, "the backlink count relay's listener", r.dials)
}

// scans waits for the relay's scans to have read n times in all, which the scan after each LISTEN
// does once its read returns.
func (r *backlinkRelayRig) scans(t *testing.T, n int64) {
	t.Helper()
	testwait.UntilPolling(t, 5*time.Millisecond, "the backlink count relay's scans to read (the reads so far)", func() (int64, bool) {
		read := r.scanned.Load()
		return read, read >= n
	})
}

// subscriptions waits for the relay to hold n subscriptions, as each socket's read loop starts and
// stops them beside the test.
func (r *backlinkRelayRig) subscriptions(t *testing.T, n int) {
	t.Helper()
	testwait.UntilPolling(t, 5*time.Millisecond, "the backlink count relay's subscriptions (how many it holds)", func() (int, bool) {
		r.relay.mu.Lock()
		defer r.relay.mu.Unlock()
		held := 0
		if g := r.relay.generation; g != nil {
			for _, following := range g.subs {
				held += len(following)
			}
		}
		return held, held == n
	})
}

// relaysListening waits for n relays, of any process on the database, to hold their LISTEN, by the
// name each relay gives its connection (backlinkRelayApplicationPrefix).
func (r *backlinkRelayRig) relaysListening(t *testing.T, n int) {
	t.Helper()
	testwait.UntilPolling(t, 20*time.Millisecond, "the processes' backlink count relays to listen (how many do)", func() (int, bool) {
		var listening int
		if err := r.database.Pool.QueryRow(context.Background(), `
			select count(*) from pg_stat_activity
			where datname = current_database() and application_name like $1 and (query like 'listen %' or query = '-- ping')
		`, backlinkRelayApplicationPrefix+"%").Scan(&listening); err != nil {
			t.Fatalf("count the relays' listeners: %v", err)
		}
		return listening, listening == n
	})
}

// breakListener ends the relay's listening connection and keeps it from dialing another until
// mendListener, returning once the backend has gone: a count that commits from then on notifies
// nobody the relay hears.
func (r *backlinkRelayRig) breakListener(t *testing.T) {
	t.Helper()
	r.listening(t)
	r.down.Store(true)
	terminateListener(t, r.database, r.dials)
}

// mendListener lets the relay's listener dial again; its next LISTEN is followed by a scan.
func (r *backlinkRelayRig) mendListener() { r.down.Store(false) }

// makePrivate makes project private and owner's, in one transaction: a person who is neither its
// owner nor on its list sees it no more.
func (r *backlinkRelayRig) makePrivate(t *testing.T, project, owner string) {
	t.Helper()
	ctx := context.Background()
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the visibility write: %v", err)
	}
	defer tx.Rollback(ctx)
	by := model.Actor{Kind: "user", ID: owner}
	if _, _, err := access.SetOwner(ctx, tx, r.served.deps.Events, project, owner, by); err != nil {
		t.Fatalf("give %s to %s: %v", project, owner, err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, r.served.deps.Events, project, model.ProjectPrivate, by); err != nil {
		t.Fatalf("make %s private: %v", project, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the visibility write: %v", err)
	}
}

// reserve reserves issue's node for its author, alice, straight in the store (reserveForItsAuthor),
// so a count of an issue it references holds a part of alice's own.
func (r *backlinkRelayRig) reserve(t *testing.T, issue string) {
	t.Helper()
	reserveForItsAuthor(t, r.database, "issue", issue)
}

// storedCount is reader's referenced_by_count of issue as GET /api/v1/issues/{key} answers it
// on handler in the stored form, as JSON: a number, or null for none.
func storedCount(t *testing.T, handler http.Handler, issue, reader string) string {
	t.Helper()
	path := withCountForm("/api/v1/issues/"+issue, "stored")
	response := dispatchRequest(t, handler, http.MethodGet, path, nil, reader)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: status=%d body=%s", path, reader, response.Code, response.Body.String())
	}
	return string(decodeBody[struct {
		ReferencedByCount json.RawMessage `json:"referenced_by_count"`
	}](t, response).ReferencedByCount)
}

// backlinkSubscribe is a page's subscribe frame for issue's backlink_count view.
func backlinkSubscribe(t *testing.T, sub, issue string) LiveSubscribe {
	t.Helper()
	raw, err := json.Marshal(issue)
	if err != nil {
		t.Fatalf("encode %q: %v", issue, err)
	}
	return LiveSubscribe{Type: "subscribe", Sub: sub, View: LiveView{DeliveryLiveView: DeliveryLiveView{Kind: liveBacklinkCountView, Issue: raw}}}
}

// backlinkCount is the next frame but a heartbeat, which must be sub's backlink_count notice of
// issue, which carries no count member.
func (c *socketClient) backlinkCount(t *testing.T, sub, issue string) {
	t.Helper()
	frame := c.next(t, "a backlink_count notice of "+sub)
	notice, ok := frame.(LiveBacklinkCount)
	if !ok || notice != liveBacklinkCount(sub, issue, nil) {
		t.Fatalf("frame = %+v, want %+v", frame, liveBacklinkCount(sub, issue, nil))
	}
}

// subscribeBacklink subscribes c to issue's backlink_count view as sub and takes its first frame,
// which carries a count member.
func (c *socketClient) subscribeBacklink(t *testing.T, sub, issue string) {
	t.Helper()
	c.send(t, backlinkSubscribe(t, sub, issue))
	frame := c.next(t, "the first backlink_count frame of "+sub)
	first, ok := frame.(LiveBacklinkCount)
	if !ok || first != liveBacklinkCount(sub, issue, &first.Count.stored) {
		t.Fatalf("frame = %+v, want the first frame of %s for %s, which carries a count member", frame, sub, issue)
	}
}

// backlinkMembers is the next frame but a heartbeat, which must be a backlink_count frame, by its
// members as the socket wrote them.
func (c *socketClient) backlinkMembers(t *testing.T, what string) map[string]json.RawMessage {
	t.Helper()
	for {
		data := c.take(t, what)
		var members map[string]json.RawMessage
		if err := json.Unmarshal(data, &members); err != nil {
			t.Fatalf("%s: a frame that is not a JSON object: %.200s: %v", what, data, err)
		}
		switch string(members["type"]) {
		case `"heartbeat"`:
			continue
		case `"backlink_count"`:
			return members
		}
		t.Fatalf("%s: a frame that is no backlink_count frame: %.200s", what, data)
	}
}

// requireBacklinkFrame holds members, a backlink_count frame, to sub's frame of issue carrying
// count, the count member as JSON, or no count member where count is "": a first frame carries
// one, a number or null, and a notice none.
func requireBacklinkFrame(t *testing.T, members map[string]json.RawMessage, sub, issue, count string) {
	t.Helper()
	want := map[string]string{"type": `"backlink_count"`, "sub": strconv.Quote(sub), "issue": strconv.Quote(issue)}
	if count != "" {
		want["count"] = count
	}
	got := map[string]string{}
	for name, value := range members {
		got[name] = string(value)
	}
	if !maps.Equal(got, want) {
		t.Fatalf("the frame's members are %v, want %v", got, want)
	}
}

// TestBacklinkCountView holds the notice of spec R6 on the live socket: a subscription to an
// issue's backlink_count view is sent one frame at once and one each time a count of the issue is
// stored, on every socket of every process that subscribes, and only to a reader who may read the
// issue, checked at the subscribe and again at each frame. The relay holds its listening connection
// only while a subscription holds it.
func TestBacklinkCountView(t *testing.T) {
	t.Parallel()

	// One frame at once, whether or not a count is stored, and one for each stored count after.
	t.Run("subscribe-sends-one-frame", func(t *testing.T) {
		t.Parallel()
		rig := newBacklinkRelayRig(t, testServerOptions{})
		createReferenceAPIProject(t, rig.handler, "ACME")
		counted := rig.issue(t, "ACME", "Counted target", nil)
		uncounted := rig.issue(t, "ACME", "Never counted", nil)
		host := rig.issue(t, "ACME", "Discussion host", nil)
		rig.cite(t, host, counted)
		rig.settle(t)
		if _, err := rig.database.Pool.Exec(context.Background(), `delete from issue_backlink_counts where issue_key = $1`, uncounted); err != nil {
			t.Fatalf("take %s's counts out: %v", uncounted, err)
		}
		client := rig.dial(t, asUser("alice"))
		client.subscribeBacklink(t, "counted", counted)
		client.subscribeBacklink(t, "uncounted", uncounted)
		client.quiet(t, backlinkQuiet, backlinkQuietWhy, "two subscriptions that each had their one frame")
		rig.listening(t)
		rig.cite(t, host, counted)
		rig.settle(t)
		client.backlinkCount(t, "counted", counted)
		client.quiet(t, backlinkQuiet, backlinkQuietWhy, "the frame of the one count stored")
	})

	// An issue the caller may not read is refused as one that does not exist, and starts nothing.
	for _, row := range []struct {
		name string
		key  func(t *testing.T, rig *backlinkRelayRig) string
	}{
		{"denied-issue", func(t *testing.T, rig *backlinkRelayRig) string {
			createReferenceAPIProject(t, rig.handler, "PRIV")
			key := rig.issue(t, "PRIV", "Private target", nil)
			rig.makePrivate(t, "PRIV", "bob")
			return key
		}},
		{"unknown-issue", func(*testing.T, *backlinkRelayRig) string { return "NONE-1" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newBacklinkRelayRig(t, testServerOptions{})
			key := row.key(t, rig)
			client := rig.dial(t, asUser("alice"))
			client.send(t, backlinkSubscribe(t, "b", key))
			refusal := client.refusal(t, "b", apicode.NotFound.V1Name())
			if want := liveRefusal("b", apicode.NotFound.V1Name(), "not found"); refusal != want {
				t.Fatalf("the refusal of %s = %+v, want %+v, the one an issue nobody holds gets", key, refusal, want)
			}
			if rig.running() || len(rig.dials.dialed()) > 0 {
				t.Fatal("the relay holds a subscription it refused, or dialed for it")
			}
			rig.recount(t, key)
			client.quiet(t, backlinkQuiet, backlinkQuietWhy, "a refused subscription's issue counted")
			if row.name == "denied-issue" {
				// The project's owner may read it, and is answered.
				owner := rig.dial(t, asUser("bob"))
				owner.subscribeBacklink(t, "b", key)
			}
		})
	}

	// A count stored once reaches a socket on each of two processes over one database.
	t.Run("two-sockets-two-processes", func(t *testing.T) {
		t.Parallel()
		rig := newBacklinkRelayRig(t, testServerOptions{})
		createReferenceAPIProject(t, rig.handler, "ACME")
		target := rig.issue(t, "ACME", "Counted target", nil)
		host := rig.issue(t, "ACME", "Discussion host", nil)
		rig.settle(t)
		other := httptest.NewServer(secondProcessHandler(t, rig.database))
		testcleanup.Add(t, other.Close)
		here := rig.dial(t, asUser("alice"))
		there := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(other.URL, "http")+"/ws/live", asUser("bob")).servedBy(rig.database).read()
		here.subscribeBacklink(t, "here", target)
		there.subscribeBacklink(t, "there", target)
		rig.relaysListening(t, 2)
		rig.cite(t, host, target)
		rig.settle(t)
		here.backlinkCount(t, "here", target)
		there.backlinkCount(t, "there", target)
		here.quiet(t, backlinkQuiet, backlinkQuietWhy, "the one count, on the first process")
		there.quiet(t, backlinkQuiet, backlinkQuietWhy, "the one count, on the second process")
	})

	// A reader who loses the right between the subscribe and a count is sent nothing for it.
	t.Run("revoked-during-gap", func(t *testing.T) {
		t.Parallel()
		rig := newBacklinkRelayRig(t, testServerOptions{})
		createReferenceAPIProject(t, rig.handler, "ACME")
		target := rig.issue(t, "ACME", "Counted target", nil)
		rig.settle(t)
		revoked, kept := rig.dial(t, asUser("alice")), rig.dial(t, asUser("bob"))
		revoked.subscribeBacklink(t, "b", target)
		kept.subscribeBacklink(t, "b", target)
		rig.listening(t)
		rig.makePrivate(t, "ACME", "bob")
		rig.recount(t, target)
		kept.backlinkCount(t, "b", target)
		revoked.quiet(t, backlinkQuiet, backlinkQuietWhy, "a count of an issue the reader may no longer read")
	})

	// A socket whose credential expires closes, and its subscription leaves the relay with it.
	t.Run("expired-credential", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		judged := clocktest.New(time.Now())
		iap := newIAPSocketKeys(t, database, judged)
		const heartbeat = time.Second
		fake := clocktest.New(time.Now())
		opened := fake.Now()
		rig := newBacklinkRelayRig(t, testServerOptions{
			store: database, streamHeartbeat: heartbeat, identity: iap.identity, clock: fake, liveSocketClock: clocktest.Held(),
		})
		// The rig's own server reads no header identity, so the issue is filed on a second process.
		creator := secondProcessHandler(t, database)
		createReferenceAPIProject(t, creator, "ACME")
		target := createdIssue(t, "file the target", dispatchRequest(t, creator, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": "ACME", "title": "Counted target"}, "alice")).Key
		rig.settle(t)

		expiring := iap.expiring(t, 2*time.Second)
		short := rig.dial(t, expiring)
		short.subscribeBacklink(t, "b", target)
		rig.listening(t)
		// A socket on a nine-minute assertion, subscribed to nothing, stays open through the
		// heartbeat that closes the short one and arms the heartbeat after it, which is what
		// driveHeartbeats waits for: the row's one subscribed socket arms no more once it closes.
		open := rig.dial(t, iap.assertion(t, judged.Now().Add(9*time.Minute)))
		judged.Set(iap.pastExpiry(t, expiring))
		driveHeartbeats(t, fake, opened.Add(heartbeat), 1, heartbeat, 2)
		if closed := short.closeError(t); closed.Code != contracts.LiveSocketMaxAgeClose {
			t.Fatalf("the socket whose assertion expired closed with %d %q, want %d", closed.Code, closed.Text, contracts.LiveSocketMaxAgeClose)
		}
		select {
		case <-open.ended:
			t.Fatalf("control: the socket on a nine-minute assertion ended: %v", open.err)
		default:
		}
		testwait.UntilPolling(t, 5*time.Millisecond, "the relay to let the closed socket's subscription and its listener go (backends still connected)", func() ([]int32, bool) {
			connected := rig.connected(t)
			return connected, !rig.running() && len(connected) == 0
		})
		// A socket on a fresh assertion is judged again, and served.
		reopened := rig.dial(t, iap.assertion(t, judged.Now().Add(9*time.Minute)))
		reopened.subscribeBacklink(t, "b", target)
	})

	// An unsubscribed view is sent nothing more, and the socket's other view still is.
	t.Run("unsubscribe", func(t *testing.T) {
		t.Parallel()
		rig := newBacklinkRelayRig(t, testServerOptions{})
		createReferenceAPIProject(t, rig.handler, "ACME")
		target := rig.issue(t, "ACME", "Counted target", nil)
		rig.settle(t)
		client := rig.dial(t, asUser("alice"))
		client.subscribeBacklink(t, "left", target)
		client.subscribeBacklink(t, "kept", target)
		client.send(t, LiveUnsubscribe{Type: "unsubscribe", Sub: "left"})
		rig.subscriptions(t, 1)
		rig.listening(t)
		rig.recount(t, target)
		client.backlinkCount(t, "kept", target)
		client.quiet(t, backlinkQuiet, backlinkQuietWhy, "a count after one of the socket's two views was unsubscribed")
	})

	// The relay keeps its listener while any subscription holds it and lets it go with the last;
	// the next subscribe listens again.
	t.Run("last-subscriber-releases-listener", func(t *testing.T) {
		t.Parallel()
		rig := newBacklinkRelayRig(t, testServerOptions{})
		createReferenceAPIProject(t, rig.handler, "ACME")
		target := rig.issue(t, "ACME", "Counted target", nil)
		other := rig.issue(t, "ACME", "Another target", nil)
		rig.settle(t)
		first, second := rig.dial(t, asUser("alice")), rig.dial(t, asUser("bob"))
		first.subscribeBacklink(t, "b", target)
		second.subscribeBacklink(t, "b", other)
		rig.listening(t)
		first.send(t, LiveUnsubscribe{Type: "unsubscribe", Sub: "b"})
		rig.subscriptions(t, 1)
		rig.recount(t, other)
		second.backlinkCount(t, "b", other)
		if !rig.running() || len(rig.connected(t)) != 1 {
			t.Fatalf("with one subscription left the relay runs %t on %v, want its one listener", rig.running(), rig.connected(t))
		}
		second.send(t, LiveUnsubscribe{Type: "unsubscribe", Sub: "b"})
		testwait.UntilPolling(t, 5*time.Millisecond, "the relay to let its listener go with its last subscription (backends still connected)", func() ([]int32, bool) {
			connected := rig.connected(t)
			return connected, !rig.running() && len(connected) == 0
		})
		dialed := len(rig.dials.dialed())
		rig.recount(t, target)
		first.quiet(t, backlinkQuiet, backlinkQuietWhy, "a count with no subscription held")
		second.quiet(t, backlinkQuiet, backlinkQuietWhy, "a count with no subscription held")
		first.subscribeBacklink(t, "again", target)
		rig.listening(t)
		if got := len(rig.dials.dialed()); got != dialed+1 {
			t.Fatalf("the subscribe after the last left dialed %d listeners, want one", got-dialed)
		}
		rig.recount(t, target)
		first.backlinkCount(t, "again", target)
	})
}

// TestTheFirstFrameCarriesTheReadersCount holds spec v16's R6 on the live socket: a backlink_count
// subscription's first frame carries the subscribing reader's stored count of the issue as GET
// /api/v1/issues/{key} answers it for that reader in the stored form - the issue's empty part and
// the reader's own part, never another author's - or null where none is stored or the process
// holds no definition; every frame after it, a notice, carries no count member.
func TestTheFirstFrameCarriesTheReadersCount(t *testing.T) {
	t.Parallel()

	// Alice's count holds her own part, a child issue reserved for her, and bob's does not.
	t.Run("each-readers-own-part", func(t *testing.T) {
		t.Parallel()
		rig := newBacklinkRelayRig(t, testServerOptions{})
		createReferenceAPIProject(t, rig.handler, "ACME")
		target := rig.issue(t, "ACME", "Counted target", nil)
		host := rig.issue(t, "ACME", "Discussion host", nil)
		rig.cite(t, host, target)
		rig.reserve(t, rig.issue(t, "ACME", "Private child", map[string]any{"parent": target}))
		rig.settle(t)
		parts := refstest.StoredBacklinkParts(t, rig.database.Pool, target, rig.definition)
		own := 0
		for part, count := range parts {
			if part != "" {
				own = count
			}
		}
		if len(parts) != 2 || parts[""] == 0 || own == 0 {
			t.Fatalf("the definition stores %s's parts %v, want the cite's empty part and alice's own part", target, parts)
		}
		wants := map[string]string{"alice": strconv.Itoa(parts[""] + own), "bob": strconv.Itoa(parts[""])}
		clients := map[string]*socketClient{}
		for _, reader := range []string{"alice", "bob"} {
			if got := storedCount(t, rig.handler, target, reader); got != wants[reader] {
				t.Fatalf("control: %s's stored read of %s answers %s, want %s", reader, target, got, wants[reader])
			}
			clients[reader] = rig.dial(t, asUser(reader))
			clients[reader].send(t, backlinkSubscribe(t, "b", target))
			requireBacklinkFrame(t, clients[reader].backlinkMembers(t, reader+"'s first frame"), "b", target, wants[reader])
		}
		rig.listening(t)
		rig.cite(t, host, target)
		rig.settle(t)
		for _, reader := range []string{"alice", "bob"} {
			requireBacklinkFrame(t, clients[reader].backlinkMembers(t, reader+"'s notice"), "b", target, "")
		}
	})

	// An issue its definition stores no count of: the first frame's count is null.
	t.Run("none-stored", func(t *testing.T) {
		t.Parallel()
		rig := newBacklinkRelayRig(t, testServerOptions{})
		createReferenceAPIProject(t, rig.handler, "ACME")
		target := rig.issue(t, "ACME", "Never counted", nil)
		rig.settle(t)
		if _, err := rig.database.Pool.Exec(context.Background(), `delete from issue_backlink_counts where issue_key = $1`, target); err != nil {
			t.Fatalf("take %s's counts out: %v", target, err)
		}
		if got := storedCount(t, rig.handler, target, "alice"); got != "null" {
			t.Fatalf("control: the stored read of %s answers %s, want null", target, got)
		}
		client := rig.dial(t, asUser("alice"))
		client.send(t, backlinkSubscribe(t, "b", target))
		requireBacklinkFrame(t, client.backlinkMembers(t, "the first frame"), "b", target, "null")
		rig.listening(t)
		rig.recount(t, target)
		requireBacklinkFrame(t, client.backlinkMembers(t, "the notice of the first count stored"), "b", target, "")
	})

	// A process that holds no definition answers no stored count, its first frame's included,
	// though another process's definition stores one.
	t.Run("no-definition", func(t *testing.T) {
		t.Parallel()
		rig := newBacklinkRelayRig(t, testServerOptions{})
		createReferenceAPIProject(t, rig.handler, "ACME")
		target := rig.issue(t, "ACME", "Counted target", nil)
		rig.settle(t)
		if got := storedCount(t, rig.handler, target, "alice"); got == "null" {
			t.Fatalf("control: the stored read of %s on the process that holds the definition answers null, want its count", target)
		}
		bare := secondProcessHandler(t, rig.database)
		if got := storedCount(t, bare, target, "alice"); got != "null" {
			t.Fatalf("the stored read of %s on a process that holds no definition answers %s, want null", target, got)
		}
		served := httptest.NewServer(bare)
		testcleanup.Add(t, served.Close)
		client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(served.URL, "http")+"/ws/live", asUser("alice")).servedBy(rig.database).read()
		client.send(t, backlinkSubscribe(t, "b", target))
		requireBacklinkFrame(t, client.backlinkMembers(t, "the first frame"), "b", target, "null")
	})
}

// TestASubscriptionIsRegisteredBeforeItsFirstFrameReads holds spec v16's R6 "the server registers
// the subscription first and then sends its first frame": a count stored while a subscription
// stands at the test hooks' hold (POST /api/v1/_test/backlink-subscribe-hold), joined to the relay
// and before its reads, is the count its first frame carries, and the subscription is sent no
// notice of it after. The hold stops one subscription, the next of its issue, and one that ends
// while it stands there stands there no more and leaves the relay.
func TestASubscriptionIsRegisteredBeforeItsFirstFrameReads(t *testing.T) {
	t.Parallel()
	rig := newBacklinkRelayRig(t, testServerOptions{testHooks: true})
	createReferenceAPIProject(t, rig.handler, "ACME")
	target := rig.issue(t, "ACME", "Counted target", nil)
	host := rig.issue(t, "ACME", "Discussion host", nil)
	rig.settle(t)
	const hook = "/api/v1/_test/backlink-subscribe-hold"
	call := func(method string, body any) *httptest.ResponseRecorder {
		t.Helper()
		path := hook
		if body == nil {
			path += "?issue=" + target
		}
		return dispatchRequest(t, rig.handler, method, path, body, "alice")
	}
	arm := func() {
		t.Helper()
		if armed := call(http.MethodPost, map[string]string{"issue": target}); armed.Code != http.StatusNoContent {
			t.Fatalf("POST %s: status=%d body=%s", hook, armed.Code, armed.Body.String())
		}
	}
	standing := func(want bool) {
		t.Helper()
		testwait.UntilPolling(t, 5*time.Millisecond, "GET "+hook+" to answer held "+strconv.FormatBool(want)+" (what it answered)", func() (bool, bool) {
			response := call(http.MethodGet, nil)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s: status=%d body=%s", hook, response.Code, response.Body.String())
			}
			held := decodeBody[backlinkSubscribeHoldState](t, response).Held
			return held, held == want
		})
	}
	release := func() {
		t.Helper()
		if released := call(http.MethodDelete, nil); released.Code != http.StatusNoContent {
			t.Fatalf("DELETE %s: status=%d body=%s", hook, released.Code, released.Body.String())
		}
	}

	arm()
	if again := call(http.MethodPost, map[string]string{"issue": target}); again.Code != http.StatusConflict || !strings.Contains(again.Body.String(), apicode.PauseArmed.V1Name()) {
		t.Fatalf("a second POST %s while the hold is armed: status=%d body=%s, want 409 %s", hook, again.Code, again.Body.String(), apicode.PauseArmed.V1Name())
	}
	before := storedCount(t, rig.handler, target, "alice")
	client := rig.dial(t, asUser("alice"))
	client.send(t, backlinkSubscribe(t, "b", target))
	standing(true)
	// It stands registered: the relay holds it, and listens for its issue's counts.
	rig.subscriptions(t, 1)
	rig.listening(t)
	rig.cite(t, host, target)
	rig.settle(t)
	after := storedCount(t, rig.handler, target, "alice")
	if after == before {
		t.Fatalf("the cite left %s's stored count at %s, want it moved", target, before)
	}
	client.quiet(t, backlinkQuiet, backlinkQuietWhy, "a subscription held between its registration and its reads")
	release()
	requireBacklinkFrame(t, client.backlinkMembers(t, "the first frame, once released"), "b", target, after)
	client.quiet(t, backlinkQuiet, backlinkQuietWhy, "the count the first frame carried")
	standing(false)

	// The hold stops the next subscription of its issue alone, and one that ends while it stands
	// there leaves it and the relay.
	arm()
	other := rig.dial(t, asUser("bob"))
	other.send(t, backlinkSubscribe(t, "held", target))
	standing(true)
	client.send(t, backlinkSubscribe(t, "passing", target))
	requireBacklinkFrame(t, client.backlinkMembers(t, "the first frame of a subscription after the held one"), "passing", target, after)
	rig.subscriptions(t, 3)
	other.send(t, LiveUnsubscribe{Type: "unsubscribe", Sub: "held"})
	standing(false)
	rig.subscriptions(t, 2)
	release()
	other.quiet(t, backlinkQuiet, backlinkQuietWhy, "a subscription that ended while it stood held")
}

// TestBacklinkCountRecovery holds the recovery of spec R6: a count whose notification the relay's
// listener could not hear, stored while it had no connection or at the edge of its LISTEN, reaches
// each subscription after the next LISTEN, with no reconnect of the socket and nothing moved of the
// event feed, once and only to a reader who may read the issue. Each row breaks the listener by
// ending its backend while it cannot dial (breakListener), stores what the row names, and lets it
// dial again.
func TestBacklinkCountRecovery(t *testing.T) {
	t.Parallel()

	// newTarget is a rig with project ACME and one issue of it whose count is stored, which alice's
	// socket subscribes to as "b", its first frame taken, once the relay listens and the scan after
	// its first LISTEN has read.
	newTarget := func(t *testing.T, options testServerOptions) (*backlinkRelayRig, string, *socketClient) {
		t.Helper()
		rig := newBacklinkRelayRig(t, options)
		createReferenceAPIProject(t, rig.handler, "ACME")
		target := rig.issue(t, "ACME", "Counted target", nil)
		rig.settle(t)
		client := rig.dial(t, asUser("alice"))
		client.subscribeBacklink(t, "b", target)
		rig.listening(t)
		rig.scans(t, 1)
		return rig, target, client
	}

	// A count stored before the generation's first LISTEN, after the subscription read its
	// position.
	t.Run("commit-before-listen", func(t *testing.T) {
		t.Parallel()
		rig := newBacklinkRelayRig(t, testServerOptions{})
		createReferenceAPIProject(t, rig.handler, "ACME")
		target := rig.issue(t, "ACME", "Counted target", nil)
		rig.settle(t)
		rig.down.Store(true)
		client := rig.dial(t, asUser("alice"))
		client.subscribeBacklink(t, "b", target)
		rig.recount(t, target)
		client.quiet(t, backlinkQuiet, backlinkQuietWhy, "a count stored before the relay's first LISTEN, while it cannot listen")
		rig.mendListener()
		client.backlinkCount(t, "b", target)
		client.quiet(t, backlinkQuiet, backlinkQuietWhy, "the one count the LISTEN's scan found")
	})

	// A count that commits after the LISTEN and before the scan's read: the listener hears it, the
	// read finds it, and the subscription is sent one frame.
	t.Run("commit-between-listen-and-scan", func(t *testing.T) {
		t.Parallel()
		rig, target, client := newTarget(t, testServerOptions{})
		hold, armed := rig.relay.holdScans()
		if !armed {
			t.Fatal("the relay's scans were held already")
		}
		rig.breakListener(t)
		rig.mendListener()
		testwait.Receive(t, "the scan after the relay's LISTEN to stand at the hold", hold.standing)
		rig.recount(t, target)
		client.quiet(t, backlinkQuiet, backlinkQuietWhy, "a count while the relay's scan stands held")
		rig.relay.releaseScans()
		client.backlinkCount(t, "b", target)
		client.quiet(t, backlinkQuiet, backlinkQuietWhy, "a count both the listener and the scan saw")
	})

	// A count that commits after the scan's read: the read missed it, and the listener hears it.
	t.Run("commit-after-scan-snapshot", func(t *testing.T) {
		t.Parallel()
		read, proceed := make(chan struct{}), make(chan struct{})
		rig, target, client := newTarget(t, testServerOptions{})
		release := sync.OnceFunc(func() { close(proceed) })
		testcleanup.Add(t, release)
		var once sync.Once
		hook := func(int) (func(), error) {
			var after func()
			once.Do(func() {
				after = func() {
					close(read)
					<-proceed
				}
			})
			return after, nil
		}
		rig.onScan.Store(&hook)
		rig.breakListener(t)
		rig.mendListener()
		testwait.Receive(t, "the read of the scan after the relay's LISTEN", read)
		rig.recount(t, target)
		release()
		client.backlinkCount(t, "b", target)
		client.quiet(t, backlinkQuiet, backlinkQuietWhy, "a count the scan's read missed")
	})

	// A scan whose read fails reads again after a wait, and sends nothing before a read succeeds.
	t.Run("scan-fails-then-retries", func(t *testing.T) {
		t.Parallel()
		retrying, proceed := make(chan struct{}), make(chan struct{})
		rig, target, client := newTarget(t, testServerOptions{})
		release := sync.OnceFunc(func() { close(proceed) })
		testcleanup.Add(t, release)
		var reads atomic.Int64
		hook := func(int) (func(), error) {
			switch reads.Add(1) {
			case 1:
				return nil, errors.New("the scan's read failed")
			case 2:
				close(retrying)
				<-proceed
			}
			return nil, nil
		}
		rig.onScan.Store(&hook)
		rig.breakListener(t)
		rig.recount(t, target)
		rig.mendListener()
		testwait.Receive(t, "the scan's second read, after its first failed", retrying)
		client.quiet(t, backlinkQuiet, backlinkQuietWhy, "a scan whose only read so far failed")
		release()
		client.backlinkCount(t, "b", target)
		client.quiet(t, backlinkQuiet, backlinkQuietWhy, "the one count the scan's second read found")
		rig.retries.Lock()
		attempts := rig.retries.attempts
		rig.retries.Unlock()
		if len(attempts) != 1 || attempts[0] != 1 {
			t.Fatalf("the relay waited before the reads %v, want one wait, after the first read failed", attempts)
		}
	})

	// A count that changed only an author's part moves the generation, and is sent.
	t.Run("author-only-part-changed", func(t *testing.T) {
		t.Parallel()
		rig := newBacklinkRelayRig(t, testServerOptions{})
		createReferenceAPIProject(t, rig.handler, "ACME")
		target := rig.issue(t, "ACME", "Counted target", nil)
		rig.reserve(t, rig.issue(t, "ACME", "First private child", map[string]any{"parent": target}))
		rig.settle(t)
		before := refstest.StoredBacklinkParts(t, rig.database.Pool, target, rig.definition)
		client := rig.dial(t, asUser("alice"))
		client.subscribeBacklink(t, "b", target)
		rig.listening(t)
		rig.scans(t, 1)
		rig.breakListener(t)
		rig.reserve(t, rig.issue(t, "ACME", "Second private child", map[string]any{"parent": target}))
		rig.settle(t)
		after := refstest.StoredBacklinkParts(t, rig.database.Pool, target, rig.definition)
		if len(before) != 2 || len(after) != 2 || after[""] != before[""] {
			t.Fatalf("the parts went from %v to %v, want the first part the same and one author's part beside it", before, after)
		}
		for part, count := range after {
			if part != "" && count != before[part]+1 {
				t.Fatalf("the author's part went from %d to %d, want one more", before[part], count)
			}
		}
		rig.mendListener()
		client.backlinkCount(t, "b", target)
		client.quiet(t, backlinkQuiet, backlinkQuietWhy, "the one count of an author's part")
	})

	// The fill's first count of an issue makes a pair the subscription's position holds none of.
	t.Run("fill-first-publishes", func(t *testing.T) {
		t.Parallel()
		rig := newBacklinkRelayRig(t, testServerOptions{})
		createReferenceAPIProject(t, rig.handler, "ACME")
		target := rig.issue(t, "ACME", "Unfilled target", nil)
		client := rig.dial(t, asUser("alice"))
		client.subscribeBacklink(t, "b", target)
		rig.listening(t)
		rig.scans(t, 1)
		rig.breakListener(t)
		fill, stop := context.WithCancel(context.Background())
		filled := make(chan struct{})
		go func() { defer close(filled); refs.RunBacklinkFill(fill, rig.identity) }()
		testwait.UntilPolling(t, 20*time.Millisecond, "the fill to end (whether it has)", func() (bool, bool) {
			var ended bool
			if err := rig.database.Pool.QueryRow(context.Background(), `select fill_ended_at is not null from backlink_count_definitions where id = $1`, rig.definition).Scan(&ended); err != nil {
				t.Fatalf("read the fill's end: %v", err)
			}
			return ended, ended
		})
		stop()
		<-filled
		if got := rig.generation(t, target, rig.definition); got != 1 {
			t.Fatalf("the fill stored generation %d of %s, want its first", got, target)
		}
		rig.mendListener()
		client.backlinkCount(t, "b", target)
		client.quiet(t, backlinkQuiet, backlinkQuietWhy, "the fill's one count of the issue")
	})

	// Another build's definition counts an issue this process's definition holds no count of.
	t.Run("other-definition-counted-during-gap", func(t *testing.T) {
		t.Parallel()
		rig := newBacklinkRelayRig(t, testServerOptions{})
		createReferenceAPIProject(t, rig.handler, "ACME")
		target := rig.issue(t, "ACME", "Counted elsewhere", nil)
		client := rig.dial(t, asUser("alice"))
		client.subscribeBacklink(t, "b", target)
		rig.listening(t)
		rig.scans(t, 1)
		const other = "another-build-definition"
		if _, err := rig.database.Pool.Exec(context.Background(), `
			insert into backlink_count_definitions (id, build_hash, catalog_fingerprint, catalog_rows, inputs, registered_at, seen_at)
			select $2, build_hash, catalog_fingerprint, catalog_rows, inputs, registered_at, seen_at
			from backlink_count_definitions where id = $1`, rig.definition, other); err != nil {
			t.Fatalf("register another definition: %v", err)
		}
		rig.breakListener(t)
		settleWorker(t, rig, &refs.BacklinkWorker{Pool: rig.database.Pool, Definition: other, Process: "another-build", Logger: slog.New(slog.DiscardHandler)})
		if mine, theirs := rig.generation(t, target, rig.definition), rig.generation(t, target, other); mine != 0 || theirs == 0 {
			t.Fatalf("the issue's generations are %d under this process's definition and %d under the other, want none and one", mine, theirs)
		}
		rig.mendListener()
		client.backlinkCount(t, "b", target)
		client.quiet(t, backlinkQuiet, backlinkQuietWhy, "the other definition's count")
	})

	// A subscription made during the break reads its own position and moves no earlier one's.
	t.Run("new-subscription-during-gap-same-relay", func(t *testing.T) {
		t.Parallel()
		rig := newBacklinkRelayRig(t, testServerOptions{})
		createReferenceAPIProject(t, rig.handler, "ACME")
		target := rig.issue(t, "ACME", "Counted target", nil)
		rig.settle(t)
		for rig.generation(t, target, rig.definition) < 4 {
			rig.recount(t, target)
		}
		earlier := rig.dial(t, asUser("alice"))
		earlier.subscribeBacklink(t, "a", target)
		rig.listening(t)
		rig.scans(t, 1)
		rig.breakListener(t)
		rig.recount(t, target)
		if got := rig.generation(t, target, rig.definition); got != 5 {
			t.Fatalf("the count during the break stored generation %d, want 5", got)
		}
		later := rig.dial(t, asUser("bob"))
		later.subscribeBacklink(t, "b", target)
		earlier.quiet(t, backlinkQuiet, backlinkQuietWhy, "a count during the break, before the LISTEN")
		rig.mendListener()
		earlier.backlinkCount(t, "a", target)
		earlier.quiet(t, backlinkQuiet, backlinkQuietWhy, "the one count the earlier subscription missed")
		later.quiet(t, backlinkQuiet, backlinkQuietWhy, "a count the later subscription read at its subscribe")
	})

	// A reader who lost the right during the break is sent nothing; one who kept it is.
	t.Run("revoked-reader-gets-none", func(t *testing.T) {
		t.Parallel()
		rig, target, revoked := newTarget(t, testServerOptions{})
		kept := rig.dial(t, asUser("bob"))
		kept.subscribeBacklink(t, "b", target)
		rig.breakListener(t)
		rig.recount(t, target)
		rig.makePrivate(t, "ACME", "bob")
		rig.mendListener()
		kept.backlinkCount(t, "b", target)
		revoked.quiet(t, backlinkQuiet, backlinkQuietWhy, "a count of an issue the reader may no longer read")
	})
}

// TestTheNoticeIsNoEvent holds spec R6's "the issue's history gains no entry for it": a stored
// count's frame reaches the socket that also follows the event feed, which is sent no event for
// it, and the count appends nothing to the event log and moves nothing of the issue's own sequence.
func TestTheNoticeIsNoEvent(t *testing.T) {
	t.Parallel()
	rig := newBacklinkRelayRig(t, testServerOptions{})
	createReferenceAPIProject(t, rig.handler, "ACME")
	target := rig.issue(t, "ACME", "Counted target", nil)
	host := rig.issue(t, "ACME", "Discussion host", nil)
	rig.settle(t)
	rig.cite(t, host, target)
	awaitBackgroundWrites(t, rig.served)
	head := eventHead(t, rig.database)
	lastSeq := func() int64 {
		t.Helper()
		var seq int64
		if err := rig.database.Pool.QueryRow(context.Background(), `select last_seq from issues where key = $1`, target).Scan(&seq); err != nil {
			t.Fatalf("read %s's last_seq: %v", target, err)
		}
		return seq
	}
	seq := lastSeq()
	client := rig.dial(t, asUser("alice"))
	if since := subscribeEvents(t, client, "events", &head); since != head {
		t.Fatalf("the event feed started after %d, want the head %d", since, head)
	}
	client.subscribeBacklink(t, "b", target)
	rig.listening(t)
	rig.settle(t)
	client.backlinkCount(t, "b", target)
	client.quiet(t, backlinkQuiet, backlinkQuietWhy, "the event feed beside a stored count's frame")
	if got := eventHead(t, rig.database); got != head {
		t.Fatalf("the event log's head moved from %d to %d with the count", head, got)
	}
	if got := lastSeq(); got != seq {
		t.Fatalf("%s's last_seq moved from %d to %d with the count", target, seq, got)
	}
}

// TestAnUnsubscribeFreesTheSlotOfARefusedBacklinkCountView holds that the socket's cap of
// subscriptions is spent by a backlink_count view the relay refused, which the socket holds until
// its page unsubscribes it: each of one more than contracts.LiveSocketMaxSubscriptions refused
// subscribes of a missing issue is unsubscribed once refused, and a subscribe of a real issue on
// the same socket then gets its first frame instead of TOO_MANY_SUBSCRIPTIONS.
func TestAnUnsubscribeFreesTheSlotOfARefusedBacklinkCountView(t *testing.T) {
	t.Parallel()
	rig := newBacklinkRelayRig(t, testServerOptions{})
	createReferenceAPIProject(t, rig.handler, "ACME")
	target := rig.issue(t, "ACME", "Counted target", nil)
	rig.settle(t)
	client := rig.dial(t, asUser("alice"))
	for n := range contracts.LiveSocketMaxSubscriptions + 1 {
		sub := "missing-" + strconv.Itoa(n)
		client.send(t, backlinkSubscribe(t, sub, "NONE-1"))
		client.refusal(t, sub, apicode.NotFound.V1Name())
		client.send(t, LiveUnsubscribe{Type: "unsubscribe", Sub: sub})
	}
	client.subscribeBacklink(t, "valid", target)
}
