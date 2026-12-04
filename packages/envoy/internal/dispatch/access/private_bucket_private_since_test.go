package access

import (
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/privatebucket"
)

// TestDispatchKeepsAPrivateProjectsPrivateSinceAcrossPuts: the first put of a project's key, in
// the transaction that begins its closing state (StartClosing), writes the project's
// private_since, the time it stores; each later put of the key writes that same time, whether an
// access change, an owner change, a Slack channel change, a group member change, a second start of
// the closing state of the closing project, a rolled-back write's settle, the switch's completion
// to private, an access change of the private project, a reconcile, or a put into a recreated
// bucket makes it; a switch to public deletes the key and clears the column; and a later start of
// the closing state writes a new private_since.
func TestDispatchKeepsAPrivateProjectsPrivateSinceAcrossPuts(t *testing.T) {
	hub := startBucketHub(t)
	r := hub.rig(t)
	r.closingSeed()
	r.reconcile()

	stored := func(t *testing.T, what string) time.Time {
		t.Helper()
		since := r.privateSince(r.database.Pool, "CLOSE")
		if since == nil {
			t.Fatalf("%s: CLOSE has no private_since", what)
		}
		return *since
	}
	held := func(t *testing.T, what string) time.Time {
		t.Helper()
		data := r.hub.value(t, "CLOSE")
		if data == nil {
			t.Fatalf("%s: the bucket holds no key CLOSE", what)
		}
		value, err := privatebucket.Decode("CLOSE", data)
		if err != nil {
			t.Fatalf("%s: decode CLOSE's value: %v", what, err)
		}
		return value.(privatebucket.Project).PrivateSince()
	}
	write := func(t *testing.T, what string, fn func(tx pgx.Tx, w *BucketWrite) error) {
		t.Helper()
		if err := r.write(r.bucket, fn); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}

	var since time.Time
	t.Run("the first put", func(t *testing.T) {
		write(t, "start CLOSE's closing state", r.startClosing("CLOSE"))
		since = stored(t, "after the start")
		if _, closing := r.closingState("CLOSE"); closing == nil || since.After(*closing) {
			t.Errorf("CLOSE is private since %v and closing since %v, want a private_since no later than closing_since", since, closing)
		}
		if got := held(t, "after the start"); !got.Equal(since) {
			t.Errorf("the first put wrote private_since %v, want %v, the time the table stores", got, since)
		}
	})
	if since.IsZero() {
		t.FailNow()
	}

	for _, row := range []struct {
		what string
		put  func(t *testing.T)
	}{
		{"an access change", func(t *testing.T) {
			write(t, "list crew on CLOSE", func(tx pgx.Tx, w *BucketWrite) error {
				_, _, err := AddPrincipal(r.ctx, tx, w, r.broker, "CLOSE", PrincipalGroup, "crew", r.by)
				return err
			})
		}},
		{"an owner change", func(t *testing.T) {
			write(t, "give CLOSE to carol", func(tx pgx.Tx, w *BucketWrite) error {
				_, _, err := SetOwner(r.ctx, tx, w, r.broker, "CLOSE", carol, r.by)
				return err
			})
		}},
		{"a Slack channel change", func(t *testing.T) {
			write(t, "name C0CLOSE002 on CLOSE", func(tx pgx.Tx, w *BucketWrite) error {
				_, _, err := SetSlackChannels(r.ctx, tx, w, r.broker, "CLOSE", []string{"C0CLOSE002"}, r.by, nil)
				return err
			})
		}},
		{"a group member change", func(t *testing.T) {
			write(t, "put fay in crew", func(tx pgx.Tx, w *BucketWrite) error {
				_, _, err := PutGroup(r.ctx, tx, w, r.broker, "crew", olga, []string{dave, fay}, r.by)
				return err
			})
		}},
		{"a second start of the closing project's closing state", func(t *testing.T) {
			write(t, "start CLOSE's closing state while it is closing", r.startClosing("CLOSE"))
		}},
		{"a rolled-back write's settle", func(t *testing.T) {
			if err := r.write(r.bucket, func(tx pgx.Tx, w *BucketWrite) error {
				if _, _, err := AddPrincipal(r.ctx, tx, w, r.broker, "CLOSE", PrincipalPerson, erin, r.by); err != nil {
					return err
				}
				return errRolledBack
			}); !errors.Is(err, errRolledBack) {
				t.Fatalf("the rolled-back listing of erin on CLOSE = %v, want the test's rollback", err)
			}
		}},
		{"the switch's completion to private", func(t *testing.T) {
			write(t, "complete CLOSE's switch to private", func(tx pgx.Tx, w *BucketWrite) error {
				_, _, err := SetVisibility(r.ctx, tx, w, r.broker, "CLOSE", model.ProjectPrivate, r.by)
				return err
			})
			if visibility, closing := r.closingState("CLOSE"); visibility != model.ProjectPrivate || closing != nil {
				t.Fatalf("CLOSE after the switch completed: %s, closing since %v; want private and not closing", visibility, closing)
			}
		}},
		{"an access change of the private project", func(t *testing.T) {
			write(t, "list erin on CLOSE", func(tx pgx.Tx, w *BucketWrite) error {
				_, _, err := AddPrincipal(r.ctx, tx, w, r.broker, "CLOSE", PrincipalPerson, erin, r.by)
				return err
			})
		}},
		{"a reconcile", func(t *testing.T) {
			r.reconcile()
		}},
		{"a put into a recreated bucket", func(t *testing.T) {
			r.hub.drop(t)
			write(t, "take erin off CLOSE with the bucket lost", func(tx pgx.Tx, w *BucketWrite) error {
				_, _, err := RemovePrincipal(r.ctx, tx, w, r.broker, "CLOSE", PrincipalPerson, erin, r.by)
				return err
			})
		}},
		{"a reconcile into a recreated bucket", func(t *testing.T) {
			r.hub.drop(t)
			r.reconcile()
		}},
	} {
		t.Run(row.what, func(t *testing.T) {
			// Cleared first, so only the row's own put can write the key back.
			r.hub.deleteKey(t, "CLOSE")
			row.put(t)
			if got := stored(t, "after "+row.what); !got.Equal(since) {
				t.Errorf("after %s, CLOSE's private_since is %v, want %v, the time of the key's first put", row.what, got, since)
			}
			if got := held(t, "after "+row.what); !got.Equal(since) {
				t.Errorf("%s wrote private_since %v, want %v, the time of the key's first put", row.what, got, since)
			}
		})
	}

	t.Run("a switch to public, then a new start", func(t *testing.T) {
		write(t, "switch CLOSE to public", func(tx pgx.Tx, w *BucketWrite) error {
			_, _, err := SetVisibility(r.ctx, tx, w, r.broker, "CLOSE", model.ProjectPublic, r.by)
			return err
		})
		r.requireValue("after the switch to public commits", "CLOSE", nil)
		if cleared := r.privateSince(r.database.Pool, "CLOSE"); cleared != nil {
			t.Fatalf("CLOSE is private since %v after its switch to public, want no private_since", cleared)
		}
		write(t, "start CLOSE's closing state again", r.startClosing("CLOSE"))
		again := stored(t, "after the new start")
		if !again.After(since) {
			t.Errorf("the new start stored private_since %v, want a time after the first start's %v", again, since)
		}
		if got := held(t, "after the new start"); !got.Equal(again) {
			t.Errorf("the new start's put wrote private_since %v, want %v, the time the table stores", got, again)
		}
	})
}
