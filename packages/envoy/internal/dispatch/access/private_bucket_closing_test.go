package access

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// closingSeed adds, to the bucket's seed, CLOSE, a public project olga owns that names C0CLOSE001
// and lists carol, which the rows begin closing; SHUT, a project closing since the seed, naming
// C0SHUT0001; and CLASH and CLASH2, public projects naming a channel PRIV (private) and SHUT
// (closing) name.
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
		_, _, err := StartClosing(r.ctx, tx, w, r.broker, key, r.by)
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

// TestTheClosingStateWritesTheBucketKeyBeforeItCommits: StartClosing writes the project's key, its
// Slack channels and its people, under the bucket's lock and before the statement that sets
// closing_since, in its own transaction, so INFRA-6182's 60-second floor counts from after the
// key's write; a bucket that refuses the write leaves the project out of the closing state; a
// rolled-back start leaves no key; the owner's switch to public deletes the key once it commits,
// and the completed switch to private keeps it; a Slack channel another closing or private project
// names refuses the start (dispatch://INFRA-6179, D4, W14).
func TestTheClosingStateWritesTheBucketKeyBeforeItCommits(t *testing.T) {
	hub := startBucketHub(t)
	closing := wantProject(t, "CLOSE", []string{"C0CLOSE001"}, carol, olga)

	t.Run("key_before_commit", func(t *testing.T) {
		r := hub.rig(t)
		r.closingSeed()
		if err := r.write(r.bucket, func(tx pgx.Tx, w *BucketWrite) error {
			if err := r.startClosing("CLOSE")(tx, w); err != nil {
				return err
			}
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
		if !observed.sent || string(observed.atWrite) != string(closing) {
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
			r.requireValue("while the start's transaction is open", "CLOSE", closing)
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
}
