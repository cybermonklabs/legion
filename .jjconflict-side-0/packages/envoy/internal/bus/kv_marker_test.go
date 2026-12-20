package bus

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testwait"
)

// DeleteWithHeader writes a conditional KV delete marker that carries caller-supplied headers
// (used for Envoy-Holder-Epoch). ReadFromLeader returns that marker with its headers, while
// nats.go's Get, a watcher and a key scan read the marker as no value. At a wrong revision the
// conditional delete is refused with a compare-and-swap error that IsCASConflict reads and writes
// nothing, and keys NATS would refuse are rejected with the same checks as Delete before anything
// is sent.
func TestADeleteMarkerCarriesItsHeaderAndKeepsItsCondition(t *testing.T) {
	t.Parallel()

	t.Run("at the right revision, stores a marker whose header ReadFromLeader returns and Get, a watcher and a key scan read as no value", func(t *testing.T) {
		const (
			bucket    = "kv_delete_marker_header"
			key       = "role-marked"
			liveKey   = "role-live"
			epochHead = "Envoy-Holder-Epoch"
			epochVal  = "1764758400000123"
		)
		_, kv := leaderReadBucket(t, bucket)
		ctx := testwait.Context(t)

		rev, err := kv.Put(key, []byte("held"))
		if err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
		if _, err := kv.Put(liveKey, []byte("still-held")); err != nil {
			t.Fatalf("put %s: %v", liveKey, err)
		}

		header := nats.Header{epochHead: []string{epochVal}}
		if err := kv.DeleteWithHeader(ctx, key, rev, header); err != nil {
			t.Fatalf("DeleteWithHeader(%s, %d): %v", key, rev, err)
		}

		entry, err := kv.ReadFromLeader(ctx, key)
		if err != nil {
			t.Fatalf("ReadFromLeader(%s): %v", key, err)
		}
		if entry.Kind != LeaderMarker {
			t.Fatalf("ReadFromLeader(%s).Kind = %v, want LeaderMarker", key, entry.Kind)
		}
		if entry.Revision <= rev {
			t.Fatalf("ReadFromLeader(%s).Revision = %d, want past %d", key, entry.Revision, rev)
		}
		if len(entry.Value) != 0 {
			t.Fatalf("ReadFromLeader(%s).Value = %q, want empty marker payload", key, entry.Value)
		}
		if got := entry.Header.Get(epochHead); got != epochVal {
			t.Fatalf("ReadFromLeader(%s).Header.Get(%q) = %q, want %q", key, epochHead, got, epochVal)
		}

		if _, err := kv.Get(key); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Fatalf("Get(%s) = %v, want %v", key, err, nats.ErrKeyNotFound)
		}
		if _, err := kv.GetFromLeader(ctx, key); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Fatalf("GetFromLeader(%s) = %v, want %v", key, err, nats.ErrKeyNotFound)
		}

		// A watcher ignoring deletes delivers only the end-of-scan nil for the deleted key.
		ignoreCtx, cancelIgnore := context.WithCancel(context.Background())
		defer cancelIgnore()
		ignoreWatcher, err := kv.WatchKeys(ignoreCtx, key, jetstream.IgnoreDeletes())
		if err != nil {
			t.Fatalf("WatchKeys(%s, IgnoreDeletes): %v", key, err)
		}
		defer func() {
			_ = ignoreWatcher.Stop()
			DrainWatcher(ignoreWatcher)
		}()
		if got := testwait.Receive(t, "end-of-scan nil from IgnoreDeletes watcher", ignoreWatcher.Updates()); got != nil {
			t.Fatalf("WatchKeys(%s, IgnoreDeletes) delivered %v, want nil (no value)", key, got)
		}

		// A watcher seeing deletes observes the marker as a KeyValueDelete with no value, then nil.
		watchCtx, cancelWatch := context.WithCancel(context.Background())
		defer cancelWatch()
		watcher, err := kv.WatchKeys(watchCtx, key)
		if err != nil {
			t.Fatalf("WatchKeys(%s): %v", key, err)
		}
		defer func() {
			_ = watcher.Stop()
			DrainWatcher(watcher)
		}()
		marker := testwait.Receive(t, "delete marker from watcher", watcher.Updates())
		if marker == nil || marker.Operation() != jetstream.KeyValueDelete || len(marker.Value()) != 0 {
			t.Fatalf("WatchKeys(%s) delivered %v, want a KeyValueDelete with no value", key, marker)
		}
		if end := testwait.Receive(t, "end-of-scan nil from watcher", watcher.Updates()); end != nil {
			t.Fatalf("WatchKeys(%s) delivered %v after delete marker, want end-of-scan nil", key, end)
		}

		// A key scan skips the deleted key and returns only the live key.
		if got := listedKeys(t, kv); !slices.Equal(got, []string{liveKey}) {
			t.Fatalf("listedKeys = %v, want [%s]: a key scan reads the marker as no value", got, liveKey)
		}

		// Control: a conditional delete with no extra header still stores a clean marker.
		noHeaderRev, err := kv.Put("role-no-header", []byte("held"))
		if err != nil {
			t.Fatalf("put role-no-header: %v", err)
		}
		if err := kv.DeleteWithHeader(ctx, "role-no-header", noHeaderRev, nil); err != nil {
			t.Fatalf("DeleteWithHeader(role-no-header, %d, nil): %v", noHeaderRev, err)
		}
		noHeaderEntry, err := kv.ReadFromLeader(ctx, "role-no-header")
		if err != nil {
			t.Fatalf("ReadFromLeader(role-no-header): %v", err)
		}
		if noHeaderEntry.Kind != LeaderMarker || noHeaderEntry.Header.Get(epochHead) != "" {
			t.Fatalf("ReadFromLeader(role-no-header) = %+v, want LeaderMarker without %s", noHeaderEntry, epochHead)
		}
	})

	t.Run("at a wrong revision, is refused with a compare-and-swap error that IsCASConflict reads and writes nothing", func(t *testing.T) {
		const (
			bucket    = "kv_delete_marker_cas"
			key       = "role-cas"
			epochHead = "Envoy-Holder-Epoch"
		)
		_, kv := leaderReadBucket(t, bucket)
		ctx := testwait.Context(t)

		rev1, err := kv.Put(key, []byte("first"))
		if err != nil {
			t.Fatalf("first put %s: %v", key, err)
		}
		rev2, err := kv.Put(key, []byte("second"))
		if err != nil {
			t.Fatalf("second put %s: %v", key, err)
		}

		err = kv.DeleteWithHeader(ctx, key, rev1, nats.Header{epochHead: []string{"1764758400000456"}})
		if !IsCASConflict(err) {
			t.Fatalf("DeleteWithHeader(%s, stale rev %d) = %v, want an error IsCASConflict reads", key, rev1, err)
		}

		entry, err := kv.ReadFromLeader(ctx, key)
		if err != nil {
			t.Fatalf("ReadFromLeader(%s): %v", key, err)
		}
		if entry.Kind != LeaderPut || entry.Revision != rev2 || string(entry.Value) != "second" {
			t.Fatalf("after refused DeleteWithHeader, ReadFromLeader(%s) = {Kind:%v Revision:%d Value:%q}, want LeaderPut at rev %d with \"second\"",
				key, entry.Kind, entry.Revision, entry.Value, rev2)
		}

		// Absent key at a non-zero revision is also a CAS conflict and leaves the key absent.
		err = kv.DeleteWithHeader(ctx, "role-never-existed", 42, nats.Header{epochHead: []string{"1764758400000789"}})
		if !IsCASConflict(err) {
			t.Fatalf("DeleteWithHeader(absent key, rev 42) = %v, want an error IsCASConflict reads", err)
		}
		absent, err := kv.ReadFromLeader(ctx, "role-never-existed")
		if err != nil {
			t.Fatalf("ReadFromLeader(role-never-existed): %v", err)
		}
		if absent.Kind != LeaderAbsent || absent.Revision != 0 {
			t.Fatalf("ReadFromLeader(role-never-existed) = %+v, want LeaderAbsent at revision 0", absent)
		}
	})

	t.Run("keeps Delete's key checks", func(t *testing.T) {
		const bucket = "kv_delete_marker_keys"
		_, kv := leaderReadBucket(t, bucket)
		header := nats.Header{"Envoy-Holder-Epoch": []string{"1764758400000999"}}

		for _, tc := range []struct {
			name string
			key  string
			want error
			says string
			also error
		}{
			{"a key past the server's protocol line", strings.Repeat("k", 5000), ErrTooLarge, "a key of 5000 bytes", nil},
			{"a key holding an empty token", "sess..x", ErrInvalidSubject, `"sess..x"`, nil},
			{"a key outside nats.go's key alphabet", "ses:bad", ErrInvalidKey, `"ses:bad"`, nats.ErrInvalidKey},
		} {
			t.Run(tc.name, func(t *testing.T) {
				err := kv.DeleteWithHeader(testwait.Context(t), tc.key, 1, header)
				if !errors.Is(err, tc.want) || !errors.Is(err, ErrRefused) {
					t.Fatalf("DeleteWithHeader error = %v, want %v, an ErrRefused", err, tc.want)
				}
				if tc.also != nil && !errors.Is(err, tc.also) {
					t.Fatalf("DeleteWithHeader error = %v, want it to match %v too", err, tc.also)
				}
				if !strings.Contains(err.Error(), tc.says) {
					t.Fatalf("DeleteWithHeader error = %q, want it to say %q", err, tc.says)
				}
				deleteErr := kv.Delete(tc.key)
				if deleteErr == nil || err.Error() != deleteErr.Error() {
					t.Fatalf("DeleteWithHeader error = %q, want Delete's refusal %q", err, deleteErr)
				}
				if !kv.Conn().IsConnected() {
					t.Fatalf("the refusal left the connection %v, want it connected", kv.Conn().Status())
				}
			})
		}
	})
}
