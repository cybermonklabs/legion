package access

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// closingSeed adds, to the bucket's seed, CLOSE, a public project olga owns that names C0CLOSE001
// and lists carol, which the rows begin closing; SHUT, a project closing since the seed, naming
// C0SHUT0001, private since seededPrivateSince; and CLASH and CLASH2, public projects naming a
// channel PRIV (private) and SHUT (closing) name.
func (r *bucketRig) closingSeed() {
	r.t.Helper()
	r.exec(`insert into projects (key, name, default_assignee) values
			('CLOSE', 'Closing', 'olga@example.com'), ('SHUT', 'Shut', 'olga@example.com'),
			('CLASH', 'Clash', 'olga@example.com'), ('CLASH2', 'Clash again', 'olga@example.com');
		update projects set slack_channels = '{C0CLOSE001}' where key = 'CLOSE';
		update projects set slack_channels = '{C0SHUT0001}', closing_since = now() where key = 'SHUT';
		update projects set slack_channels = '{C0PRIV0001}' where key = 'CLASH';
		update projects set slack_channels = '{C0SHUT0001}' where key = 'CLASH2';
		insert into project_access (project_key, principal_kind, principal, added_by) values
			('CLOSE', 'person', 'carol@example.com', '{"kind":"user","id":"olga@example.com"}');`)
	pinPrivateSince(r.t, r.database.Pool)
}

// closingValue is CLOSE's value once its closing state has begun, private since the private_since
// q reads.
func (r *bucketRig) closingValue(q Querier) []byte {
	r.t.Helper()
	since := r.privateSince(q, "CLOSE")
	if since == nil {
		r.t.Fatal("CLOSE has no private_since once its closing state has begun")
	}
	return wantProjectSince(r.t, "CLOSE", *since, []string{"C0CLOSE001"}, carol, olga)
}

// closingState is project key's visibility and closing_since, read on the rig's database.
func (r *bucketRig) closingState(key string) (string, *time.Time) {
	r.t.Helper()
	var visibility string
	var since *time.Time
	if err := r.database.Pool.QueryRow(r.ctx, `select visibility, closing_since from projects where key = $1`, key).Scan(&visibility, &since); err != nil {
		r.t.Fatalf("read %s's closing state: %v", key, err)
	}
	return visibility, since
}

// startClosing is StartClosing of project key, as the switch's first transaction runs it.
func (r *bucketRig) startClosing(key string) func(tx pgx.Tx, w *BucketWrite) error {
	return func(tx pgx.Tx, w *BucketWrite) error {
		_, _, err := StartClosing(r.ctx, tx, w, r.broker, key, r.by, nil)
		return err
	}
}

// observedTx is a transaction that, as it sends the statement that sets closing_since, reads what
// the bucket holds at the project's key through the observer, and records it: so a row reads the
// bucket at the very moment the closing state is written.
type observedTx struct {
	pgx.Tx
	r       *bucketRig
	key     string
	atWrite []byte
	sent    bool
}

func (tx *observedTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(sql, "closing_since = statement_timestamp()") {
		tx.atWrite, tx.sent = tx.r.hub.value(tx.r.t, tx.key), true
	}
	return tx.Tx.Exec(ctx, sql, args...)
}

// countedBusClient wraps a BusClient and counts every call that asks for its JetStream context or
// NATS connection, the handles any bucket request on the hub goes through.
type countedBusClient struct {
	BusClient
	requests atomic.Int64
}

func (c *countedBusClient) JS() natsgo.JetStreamContext {
	c.requests.Add(1)
	return c.BusClient.JS()
}

func (c *countedBusClient) Connection() *natsgo.Conn {
	c.requests.Add(1)
	return c.BusClient.Connection()
}

// TestASeedClientAsksTheHubForNoBucket: a Dispatch whose NATS client connects by an nkey seed
// (BusClient.ConnectsBySeed) asks the hub for no bucket, since a hub that stores a client's seed
// holds no private project: the start of a closing state, an access change of a private project, a
// switch to public and a member-kind change fail as a refused bucket fails, change no table and
// make no request; a reconcile while a project is closing or private reads the bucket as refused
// and makes no request; and with nothing closing, private or limited the start's reconcile
// succeeds, and neither it nor the periodic reconcile writes anything or makes a request.
func TestASeedClientAsksTheHubForNoBucket(t *testing.T) {
	hub := startBucketHub(t)
	r := hub.rig(t)
	r.closingSeed()
	counted := &countedBusClient{BusClient: hub.bySeed}
	bucket, pool := r.countedBucket(func(context.Context) (BusClient, error) { return counted, nil })
	outBefore := hub.bySeed.Connection().Stats().OutMsgs
	requireNoHubRequest := func(what string) {
		t.Helper()
		if got := counted.requests.Load(); got != 0 {
			t.Fatalf("%s: bucket asked the seed client for JS/Connection %d times, want 0", what, got)
		}
		if sent := hub.bySeed.Connection().Stats().OutMsgs - outBefore; sent != 0 {
			t.Fatalf("%s: seed client sent %d NATS messages to the hub, want 0", what, sent)
		}
		if r.hub.exists(t) {
			t.Fatalf("%s: the hub holds the bucket, want none", what)
		}
	}

	// Start of a closing state fails with the refused-bucket error and writes nothing.
	err := r.write(bucket, r.startClosing("CLOSE"))
	if !errors.Is(err, ErrBucketUnavailable) || !errors.Is(err, bus.ErrPublishDenied) {
		t.Fatalf("the start under a seed client = %v, want an error matching ErrBucketUnavailable and bus.ErrPublishDenied", err)
	}
	if visibility, since := r.closingState("CLOSE"); visibility != model.ProjectPublic || since != nil {
		t.Fatalf("CLOSE after the seed client's start: %s, closing since %v; want public and not closing", visibility, since)
	}
	r.requireValue("after the seed client's start", "CLOSE", nil)
	requireNoHubRequest("after StartClosing")

	// An access change of a private project, a switch to public (delete only), and a
	// member-kind change fail the same way and make no request.
	tables := r.tables()
	for name, write := range map[string]func(pgx.Tx, *BucketWrite) error{
		"private_project_access": func(tx pgx.Tx, w *BucketWrite) error {
			_, _, err := AddPrincipal(r.ctx, tx, w, r.broker, "PRIV", PrincipalPerson, erin, r.by)
			return err
		},
		"switch_to_public": func(tx pgx.Tx, w *BucketWrite) error {
			_, _, err := SetVisibility(r.ctx, tx, w, r.broker, "PRIV", model.ProjectPublic, r.by)
			return err
		},
		"member_kind": func(tx pgx.Tx, w *BucketWrite) error {
			_, _, err := SetMemberKind(r.ctx, tx, w, carol, model.MemberRestricted)
			return err
		},
	} {
		if err := r.write(bucket, write); !errors.Is(err, ErrBucketUnavailable) || !errors.Is(err, bus.ErrPublishDenied) {
			t.Fatalf("%s under a seed client = %v, want an error matching ErrBucketUnavailable and bus.ErrPublishDenied", name, err)
		}
	}
	if got := r.tables(); got != tables {
		t.Fatalf("writes under a seed client changed the tables:\nbefore %s\nafter  %s", tables, got)
	}
	requireNoHubRequest("after refused writes")

	// Reconcile while closing/private rows exist reads the bucket as refused, making no request.
	if err := ReconcilePrivateBucket(r.ctx, bucket); !errors.Is(err, ErrBucketUnavailable) || !errors.Is(err, bus.ErrPublishDenied) {
		t.Fatalf("reconcile with private rows under a seed client = %v, want an error matching ErrBucketUnavailable and bus.ErrPublishDenied", err)
	}
	requireNoHubRequest("after reconcile with private rows")

	// With nothing closing, private or limited (the all-public state of a seed hub), the start's
	// reconcile succeeds, and neither it nor the periodic reconcile writes anything or makes a
	// request.
	r.nothingPrivate()
	if err := ReconcilePrivateBucket(r.ctx, bucket); err != nil {
		t.Fatalf("reconcile with all-public tables under a seed client = %v, want nil", err)
	}
	runReconcile(t, bucket)
	pool.awaitRunsAfter(t, pool.begins.Load(), 3)
	requireNoHubRequest("after periodic reconciles")
}

// TestTheClosingStateWritesTheBucketKeyBeforeItCommits: StartClosing writes the project's key, its
// Slack channels and its people, under the bucket's lock and before the statement that sets
// closing_since, in its own transaction, so the API's developerBoxSettle counts from after the
// key's write; a bucket that refuses the write leaves the project out of the closing state; a
// rolled-back start leaves no key; the owner's switch to public deletes the key once it commits,
// and the completed switch to private keeps it; a Slack channel another closing or private project
// names refuses the start.
func TestTheClosingStateWritesTheBucketKeyBeforeItCommits(t *testing.T) {
	hub := startBucketHub(t)

	t.Run("key_before_commit", func(t *testing.T) {
		r := hub.rig(t)
		r.closingSeed()
		var closing []byte
		if err := r.write(r.bucket, func(tx pgx.Tx, w *BucketWrite) error {
			if err := r.startClosing("CLOSE")(tx, w); err != nil {
				return err
			}
			closing = r.closingValue(tx)
			r.requireValue("while the start's transaction is open", "CLOSE", closing)
			return nil
		}); err != nil {
			t.Fatalf("start CLOSE's closing state: %v", err)
		}
		if _, since := r.closingState("CLOSE"); since == nil {
			t.Fatal("CLOSE is not closing after the start committed")
		}
		r.requireValue("after the start's commit", "CLOSE", closing)
	})

	t.Run("key_before_closing_since", func(t *testing.T) {
		r := hub.rig(t)
		r.closingSeed()
		var observed *observedTx
		if err := r.write(r.bucket, func(tx pgx.Tx, w *BucketWrite) error {
			observed = &observedTx{Tx: tx, r: r, key: "CLOSE"}
			return r.startClosing("CLOSE")(observed, w)
		}); err != nil {
			t.Fatalf("start CLOSE's closing state: %v", err)
		}
		if closing := r.closingValue(r.database.Pool); !observed.sent || string(observed.atWrite) != string(closing) {
			t.Fatalf("as the statement that sets closing_since was sent (%t), the bucket held %s at CLOSE, want %s", observed.sent, observed.atWrite, closing)
		}
		kv, ok := r.hub.kv(t)
		if !ok {
			t.Fatal("no bucket after the start")
		}
		entry, err := kv.Get("CLOSE")
		if err != nil {
			t.Fatalf("read CLOSE's key: %v", err)
		}
		_, since := r.closingState("CLOSE")
		if since == nil {
			t.Fatal("CLOSE is not closing after the start committed")
		}
		if written := entry.Created().Truncate(time.Microsecond); written.After(*since) {
			t.Fatalf("CLOSE's key was written at %s, after closing_since %s", written.Format(time.RFC3339Nano), since.Format(time.RFC3339Nano))
		}
	})

	t.Run("refused_bucket_fails", func(t *testing.T) {
		r := hub.rig(t)
		r.closingSeed()
		if err := r.write(r.refused, r.startClosing("CLOSE")); !errors.Is(err, ErrBucketUnavailable) {
			t.Fatalf("the start with the bucket refused = %v, want an error matching ErrBucketUnavailable", err)
		}
		if visibility, since := r.closingState("CLOSE"); visibility != model.ProjectPublic || since != nil {
			t.Fatalf("CLOSE after the refused start: %s, closing since %v; want public and not closing", visibility, since)
		}
		r.requireValue("after the refused start", "CLOSE", nil)
	})

	t.Run("rollback_leaves_no_key", func(t *testing.T) {
		r := hub.rig(t)
		r.closingSeed()
		if err := r.write(r.bucket, func(tx pgx.Tx, w *BucketWrite) error {
			if err := r.startClosing("CLOSE")(tx, w); err != nil {
				return err
			}
			r.requireValue("while the start's transaction is open", "CLOSE", r.closingValue(tx))
			return errRolledBack
		}); !errors.Is(err, errRolledBack) {
			t.Fatalf("the rolled-back start = %v, want the test's rollback", err)
		}
		if _, since := r.closingState("CLOSE"); since != nil {
			t.Fatalf("CLOSE is closing since %s after the start rolled back", since)
		}
		r.requireValue("after the rolled-back start's settle", "CLOSE", nil)
	})

	t.Run("ends_public_deletes_key", func(t *testing.T) {
		r := hub.rig(t)
		r.closingSeed()
		if err := r.write(r.bucket, r.startClosing("CLOSE")); err != nil {
			t.Fatalf("start CLOSE's closing state: %v", err)
		}
		closing := r.closingValue(r.database.Pool)
		if err := r.write(r.bucket, func(tx pgx.Tx, w *BucketWrite) error {
			if _, _, err := SetVisibility(r.ctx, tx, w, r.broker, "CLOSE", model.ProjectPublic, r.by); err != nil {
				return err
			}
			r.requireValue("while the switch to public is open", "CLOSE", closing)
			return nil
		}); err != nil {
			t.Fatalf("the owner's switch to public: %v", err)
		}
		if visibility, since := r.closingState("CLOSE"); visibility != model.ProjectPublic || since != nil {
			t.Fatalf("CLOSE after the switch to public: %s, closing since %v; want public and not closing", visibility, since)
		}
		r.requireValue("after the switch to public commits", "CLOSE", nil)
	})

	t.Run("switch_keeps_key", func(t *testing.T) {
		r := hub.rig(t)
		r.closingSeed()
		if err := r.write(r.bucket, r.startClosing("CLOSE")); err != nil {
			t.Fatalf("start CLOSE's closing state: %v", err)
		}
		closing := r.closingValue(r.database.Pool)
		if err := r.write(r.bucket, func(tx pgx.Tx, w *BucketWrite) error {
			_, _, err := SetVisibility(r.ctx, tx, w, r.broker, "CLOSE", model.ProjectPrivate, r.by)
			return err
		}); err != nil {
			t.Fatalf("complete the switch to private: %v", err)
		}
		if visibility, since := r.closingState("CLOSE"); visibility != model.ProjectPrivate || since != nil {
			t.Fatalf("CLOSE after the switch completed: %s, closing since %v; want private and not closing", visibility, since)
		}
		r.requireValue("after the switch completed", "CLOSE", closing)
	})

	t.Run("shared_channel_refused", func(t *testing.T) {
		r := hub.rig(t)
		r.closingSeed()
		for _, refused := range []struct{ key, why string }{
			{"CLASH", "C0PRIV0001, which PRIV, a private project, names"},
			{"CLASH2", "C0SHUT0001, which SHUT, a closing project, names"},
		} {
			if err := r.write(r.bucket, r.startClosing(refused.key)); !errors.Is(err, ErrSlackChannelShared) {
				t.Fatalf("the start of %s, naming %s = %v, want an error matching ErrSlackChannelShared", refused.key, refused.why, err)
			}
			if _, since := r.closingState(refused.key); since != nil {
				t.Fatalf("%s is closing after its refused start", refused.key)
			}
			r.requireValue("after the refused start", refused.key, nil)
		}
		if err := r.write(r.bucket, func(tx pgx.Tx, w *BucketWrite) error {
			_, _, err := SetSlackChannels(r.ctx, tx, w, r.broker, "PRIV", []string{"C0SHUT0001"}, r.by, nil)
			return err
		}); !errors.Is(err, ErrSlackChannelShared) {
			t.Fatalf("PRIV naming C0SHUT0001, which SHUT, a closing project, names = %v, want an error matching ErrSlackChannelShared", err)
		}
		// Control: a channel no other closing or private project names.
		if err := r.write(r.bucket, r.startClosing("CLOSE")); err != nil {
			t.Fatalf("the start of CLOSE, whose channel no other closing or private project names: %v", err)
		}
	})

	// The start as a request runs it: as dispatch_app, under a viewer that sees every project but
	// PRIV, the private project that names CLASH's channel, so row security hides PRIV from the
	// request's own reads. The start reads every project's channels all the same and refuses
	// CLASH's, naming no project, and names PRIV to a viewer who sees it.
	t.Run("shared_channel_refused_as_request_role", func(t *testing.T) {
		r := hub.rig(t)
		r.closingSeed()
		requests := storetest.Request(t, r.database)
		hidden := model.Viewer{Person: erin, Open: true, Sees: []string{"CLASH", "CLASH2", "CLOSE", "PUB", "SHUT"}, AnyPrivate: true}
		seeing := hidden
		seeing.Sees = []string{"CLASH", "CLASH2", "CLOSE", "PRIV", "PUB", "SHUT"}
		var seen []string
		if err := requests.Pool.QueryRow(store.WithViewer(r.ctx, hidden), `select array(select key from projects order by key)`).Scan(&seen); err != nil {
			t.Fatalf("read the projects under the viewer who does not see PRIV: %v", err)
		}
		if slices.Contains(seen, "PRIV") {
			t.Fatalf("the viewer who does not see PRIV reads projects %v, PRIV among them", seen)
		}
		for _, row := range []struct {
			name   string
			viewer model.Viewer
			want   string
		}{
			{"a viewer who does not see PRIV", hidden, "C0PRIV0001 is listed by a closing or private project you cannot see"},
			{"a viewer who sees PRIV", seeing, "C0PRIV0001 is listed by PRIV, a closing or private project; " + ErrSlackChannelShared.Error()},
		} {
			viewing := store.WithViewer(r.ctx, row.viewer)
			err := WriteWithBucket(viewing, requests.Pool.Begin, r.bucket, func(tx pgx.Tx, w *BucketWrite) error {
				_, _, err := StartClosing(viewing, tx, w, r.broker, "CLASH", r.by, nil)
				return err
			})
			if !errors.Is(err, ErrSlackChannelShared) || err.Error() != row.want {
				t.Fatalf("the start of CLASH as dispatch_app, under %s = %v, want ErrSlackChannelShared reading %q", row.name, err, row.want)
			}
			if _, since := r.closingState("CLASH"); since != nil {
				t.Fatalf("CLASH is closing after its refused start under %s", row.name)
			}
			r.requireValue("after the refused start under "+row.name, "CLASH", nil)
		}
	})
}
