package bus

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAKeyValueHandleRefusesAKeyNATSWouldRefuse(t *testing.T) {
	t.Parallel()
	client, err := Connect([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	js, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	created, err := EnsureKeyValue(t.Context(), client.Conn, js, &nats.KeyValueConfig{Bucket: "kv_key_check", Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("create bucket: %v", err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue("kv_key_check") })
	found, err := EnsureKeyValue(t.Context(), client.Conn, js, &nats.KeyValueConfig{Bucket: "kv_key_check", Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("find bucket: %v", err)
	}
	opened, err := OpenKeyValue(context.Background(), client.Conn, js, "kv_key_check")
	if err != nil {
		t.Fatalf("open bucket: %v", err)
	}
	for i, open := range []struct {
		name string
		kv   KeyValue
	}{{"created", created}, {"found", found}, {"opened", opened}} {
		t.Run(open.name, func(t *testing.T) { requireKeysChecked(t, client, open.kv, string(rune('a'+i))) })
	}
}

func requireKeysChecked(t *testing.T, client *Client, kv KeyValue, letter string) {
	t.Helper()
	leaderRead := testwait.Context(t)

	calls := map[string]func(key string) error{
		"Get": func(key string) error { _, err := kv.Get(key); return err },
		"GetFromLeader": func(key string) error {
			_, err := kv.GetFromLeader(leaderRead, key)
			return err
		},
		"GetRevisionFromLeader": func(key string) error {
			_, err := kv.GetRevisionFromLeader(leaderRead, key, 1)
			return err
		},
		"Put":       func(key string) error { _, err := kv.Put(key, []byte("v")); return err },
		"PutString": func(key string) error { _, err := kv.PutString(key, "v"); return err },
		"Create":    func(key string) error { _, err := kv.Create(key, []byte("v")); return err },
		"Update":    func(key string) error { _, err := kv.Update(key, []byte("v"), 1); return err },
		"Delete":    func(key string) error { return kv.Delete(key) },
		"Purge":     func(key string) error { return kv.Purge(key) },
		"ReadHistory": func(key string) error {
			_, err := kv.ReadHistory(context.Background(), key)
			return err
		},
		"WatchKeys": func(key string) error {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			watcher, err := kv.WatchKeys(ctx, key)
			if err == nil {
				_ = watcher.Stop()
			}
			return err
		},
	}
	everyCall := maps.Clone(calls)
	everyCall["GetRevision"] = func(key string) error { _, err := kv.GetRevision(key, 1); return err }
	for _, tc := range []struct {
		name  string
		key   string
		want  error
		says  string
		also  error
		calls map[string]func(key string) error
	}{
		{"a key past the server's protocol line", strings.Repeat("k", 5000), ErrTooLarge, "a key of 5000 bytes", nil, calls},
		{"a key holding an empty token", "sess..x", ErrInvalidSubject, `"sess..x"`, nil, calls},
		{"a key outside nats.go's key alphabet", "ses:bad", ErrInvalidKey, `"ses:bad"`, nats.ErrInvalidKey, everyCall},
	} {
		for name, call := range tc.calls {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				err := call(tc.key)
				if !errors.Is(err, tc.want) || !errors.Is(err, ErrRefused) {
					t.Fatalf("%s error = %v, want %v, an ErrRefused", name, err, tc.want)
				}
				also := tc.also
				if also != nil && (name == "WatchKeys" || name == "ReadHistory") {
					also = jetstream.ErrInvalidKey
				}
				if also != nil && !errors.Is(err, also) {
					t.Fatalf("%s error = %v, want it to match %v too", name, err, also)
				}
				if !strings.Contains(err.Error(), tc.says) {
					t.Fatalf("%s error = %q, want it to say %q", name, err, tc.says)
				}
				if !client.Conn.IsConnected() {
					t.Fatalf("the refusal left the connection %v, want it connected", client.Conn.Status())
				}
			})
		}
	}
	longest := strings.Repeat(letter, maxSubjectBytes-watchOverhead("kv_key_check"))
	for _, key := range []string{"fits-" + letter, longest} {
		revision, err := kv.Put(key, []byte("v"))
		if err != nil {
			t.Fatalf("put %d-byte key: %v", len(key), err)
		}
		if _, err := kv.Get(key); err != nil {
			t.Fatalf("get %d-byte key: %v", len(key), err)
		}
		if entry, err := kv.GetRevision(key, revision); err != nil || entry.Revision() != revision {
			t.Fatalf("get %d-byte key at revision %d = %v; want that revision", len(key), revision, err)
		}
		history, err := kv.ReadHistory(context.Background(), key)
		if err != nil || len(history) != 1 {
			t.Fatalf("history of %d-byte key = %d entries, %v; want one", len(key), len(history), err)
		}
		watchKey(t, kv, key)
	}
	if !client.Conn.IsConnected() {
		t.Fatalf("the longest accepted key left the connection %v, want it connected", client.Conn.Status())
	}
}

func TestRefusesReadAnswersTheSameRefusalAGetOfTheKeyAnswers(t *testing.T) {
	t.Parallel()
	client, err := Connect([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	js, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	const bucket = "kv_refuses_read"
	raw, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("create bucket: %v", err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })
	readable, unreadable := testnats.LegacyKeys(bucket, "r")
	for _, key := range []string{readable, unreadable} {
		if _, err := raw.Put(key, []byte("legacy")); err != nil {
			t.Fatalf("store the %d-byte key as an earlier listener did: %v", len(key), err)
		}
	}
	kv, err := OpenKeyValue(context.Background(), client.Conn, js, bucket)
	if err != nil {
		t.Fatalf("open bucket: %v", err)
	}
	for _, key := range []string{"fits-r", "ses/sub", "ses_sub", "ses=sub", "ses.sub", "0123456789"} {
		if _, err := kv.Put(key, []byte("v")); err != nil {
			t.Fatalf("put the %q key, which nats.go's alphabet accepts: %v", key, err)
		}
	}

	for _, tc := range []struct {
		name string
		key  string
	}{
		{"a key past the server's protocol line", strings.Repeat("k", 5000)},
		{"a key holding an empty token", "sess..x"},
		{"a key outside nats.go's key alphabet", "ses:bad"},
		{"a stored key a direct get still reads", readable},
		{"a stored key past a direct get's bound", unreadable},
		{"a key holding a hyphen", "fits-r"},
		{"a key holding a slash", "ses/sub"},
		{"a key holding an underscore", "ses_sub"},
		{"a key holding an equals sign", "ses=sub"},
		{"a key holding a dot", "ses.sub"},
		{"a key of digits", "0123456789"},
		{"a key holding a plus", "ses+bad"},
		{"a key holding a wildcard", "ses*bad"},
		{"a key holding a token wildcard", "ses>bad"},
		{"a key holding a percent sign", "ses%bad"},
		{"a key holding a letter outside ASCII", "sés"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answered := kv.RefusesRead(tc.key)
			_, err := kv.Get(tc.key)
			refused := errors.Is(err, ErrRefused)
			if err != nil && !refused && !errors.Is(err, nats.ErrKeyNotFound) {
				t.Fatalf("get of the %d-byte key = %v; want its value, a refusal or ErrKeyNotFound", len(tc.key), err)
			}
			if refused != (answered != nil) {
				t.Fatalf("RefusesRead = %v, get = %v; want RefusesRead to refuse exactly when the get does", answered, err)
			}
			if !refused {
				return
			}
			for _, class := range []error{ErrRefused, ErrTooLarge, ErrInvalidSubject, ErrInvalidKey, nats.ErrInvalidKey} {
				if errors.Is(answered, class) != errors.Is(err, class) {
					t.Fatalf("RefusesRead = %v and get = %v disagree on %v", answered, err, class)
				}
			}
			if answered.Error() != err.Error() {
				t.Fatalf("RefusesRead says %q, the get says %q; want the same refusal", answered, err)
			}
		})
	}
	if !client.Conn.IsConnected() {
		t.Fatalf("the refusals left the connection %v, want it connected", client.Conn.Status())
	}
}

func TestRefusesWriteAnswersTheSameRefusalAPutOfTheKeyAnswers(t *testing.T) {
	t.Parallel()
	client, err := Connect([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	js, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	const bucket = "kv_refuses_write"
	kv, err := EnsureKeyValue(t.Context(), client.Conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("create bucket: %v", err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })
	bound := maxSubjectBytes - watchOverhead(bucket)
	if readBound := maxSubjectBytes - getOverhead(bucket); readBound <= bound {
		t.Fatalf("a read takes keys of up to %d bytes and a write %d; want the read's bound past the write's, which the row a byte past the write's bound stands on", readBound, bound)
	}

	for _, tc := range []struct {
		name    string
		key     string
		refused bool
	}{
		{"an ordinary key", "fits-w", false},
		{"a key one byte inside the write's bound", strings.Repeat("w", bound-1), false},
		{"a key at the write's bound", strings.Repeat("v", bound), false},
		{"a key one byte past the write's bound", strings.Repeat("u", bound+1), true},
		{"a key past the server's protocol line", strings.Repeat("k", 5000), true},
		{"a key holding an empty token", "sess..x", true},
		{"a key holding a space", "ses bad", true},
		{"a key outside nats.go's key alphabet", "ses:bad", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answered := kv.RefusesWrite(tc.key)
			_, err := kv.Put(tc.key, []byte("v"))
			refused := errors.Is(err, ErrRefused)
			if err != nil && !refused {
				t.Fatalf("put of the %d-byte key = %v; want it written or refused", len(tc.key), err)
			}
			if refused != tc.refused {
				t.Fatalf("put of the %d-byte key = %v; want refused %v", len(tc.key), err, tc.refused)
			}
			if refused != (answered != nil) {
				t.Fatalf("RefusesWrite = %v, put = %v; want RefusesWrite to refuse exactly when the put does", answered, err)
			}
			if !refused {
				return
			}
			for _, class := range []error{ErrRefused, ErrTooLarge, ErrInvalidSubject, ErrInvalidKey, nats.ErrInvalidKey} {
				if errors.Is(answered, class) != errors.Is(err, class) {
					t.Fatalf("RefusesWrite = %v and put = %v disagree on %v", answered, err, class)
				}
			}
			if answered.Error() != err.Error() {
				t.Fatalf("RefusesWrite says %q, the put says %q; want the same refusal", answered, err)
			}
		})
	}
	if !client.Conn.IsConnected() {
		t.Fatalf("the refusals left the connection %v, want it connected", client.Conn.Status())
	}
}

func TestAnEdgesKeyBoundsAreThoseOfTheRequestsItSends(t *testing.T) {
	t.Parallel()
	const bucket = "kv_edge_bounds"
	_, url := testnats.Start(t)
	open := func(t *testing.T, options ...ConnectOption) (*Client, KeyValue) {
		t.Helper()
		client, err := Connect([]string{url}, options...)
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(client.Close)
		kv, err := OpenKeyValue(testwait.Context(t), client.Conn, client.JS(), bucket)
		if err != nil {
			t.Fatalf("open the bucket: %v", err)
		}
		return client, kv
	}
	owner := testnats.Connect(t, url)
	js, err := owner.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	_, hub := open(t)
	written := strings.Repeat("w", maxSubjectBytes-watchOverhead(bucket))
	if _, err := hub.Put(written, []byte("hub")); err != nil {
		t.Fatalf("put the longest key a client on the default inbox writes: %v", err)
	}
	stored := strings.Repeat("s", maxSubjectBytes-getOverhead(bucket))
	revision, err := hub.Legacy().Put(stored, []byte("hub"))
	if err != nil {
		t.Fatalf("setup: store a key past the write bound: %v", err)
	}

	for _, tc := range []struct {
		machineID  int
		watchBound int
	}{
		{6, maxSubjectBytes - watchOverhead(bucket)},
		{30, 4009 - watchOverhead(bucket)},
	} {
		t.Run(fmt.Sprintf("a machine id of %d bytes", tc.machineID), func(t *testing.T) {
			inbox := WithInboxPrefix("_INBOX_envoy_edge_" + strings.Repeat("e", tc.machineID))
			client, edge := open(t, inbox, WithStreamMessageReads())
			direct, directReads := open(t, inbox)
			for _, key := range []string{written, stored} {
				if err := edge.RefusesRead(key); err != nil {
					t.Errorf("the edge's RefusesRead of a key of %d bytes = %v, want none", len(key), err)
				}
				for name, read := range map[string]func() (nats.KeyValueEntry, error){
					"the edge's Get":                    func() (nats.KeyValueEntry, error) { return edge.Get(key) },
					"the edge's GetWithin":              func() (nats.KeyValueEntry, error) { return edge.GetWithin(testwait.Context(t), key) },
					"GetFromLeader beside direct reads": func() (nats.KeyValueEntry, error) { return directReads.GetFromLeader(testwait.Context(t), key) },
				} {
					if entry, err := read(); err != nil || string(entry.Value()) != "hub" {
						t.Errorf("%s of a key of %d bytes = %v, %v, want its value", name, len(key), entry, err)
					}
				}
			}
			if entry, err := directReads.GetRevisionFromLeader(testwait.Context(t), stored, revision); err != nil || string(entry.Value()) != "hub" {
				t.Errorf("GetRevisionFromLeader of a key of %d bytes = %v, %v, want its value", len(stored), entry, err)
			}
			if err := edge.RefusesRead(stored + "s"); !errors.Is(err, ErrTooLarge) {
				t.Errorf("the edge's RefusesRead of a key of %d bytes = %v, want it refused too large", len(stored)+1, err)
			}

			longest := strings.Repeat("e", len(written))
			created, err := edge.CreateWithin(testwait.Context(t), longest, []byte("edge"))
			if err != nil {
				t.Fatalf("the edge's create of a key of %d bytes = %v, want it written", len(longest), err)
			}
			updated, err := edge.UpdateWithin(testwait.Context(t), longest, []byte("again"), created)
			if err != nil {
				t.Fatalf("the edge's update of a key of %d bytes = %v, want it written", len(longest), err)
			}
			if err := edge.DeleteWithin(testwait.Context(t), longest, jetstream.LastRevision(updated)); err != nil {
				t.Errorf("the edge's delete of a key of %d bytes = %v, want it deleted", len(longest), err)
			}
			if err := edge.RefusesWrite(longest + "e"); !errors.Is(err, ErrTooLarge) {
				t.Errorf("the edge's RefusesWrite of a key of %d bytes = %v, want it refused too large", len(longest)+1, err)
			}

			watched := strings.Repeat("c", tc.watchBound)
			if _, err := edge.Put(watched, []byte("edge")); err != nil {
				t.Fatalf("the edge's put of a key of %d bytes = %v, want it written", len(watched), err)
			}
			watchKey(t, edge, watched)
			if _, err := edge.WatchKeys(testwait.Context(t), watched+"c"); !errors.Is(err, ErrTooLarge) {
				t.Errorf("the edge's watch of a key of %d bytes = %v, want it refused too large", len(watched)+1, err)
			}
			for _, conn := range []*nats.Conn{client.Conn, direct.Conn} {
				if reconnects := conn.Stats().Reconnects; !conn.IsConnected() || reconnects != 0 {
					t.Fatalf("a connection is %v after %d reconnects, want it up with none", conn.Status(), reconnects)
				}
			}
		})
	}
}

func TestACreateOverADeletedKeyRefusesWhatItsReadCannotCarry(t *testing.T) {
	t.Parallel()
	const bucket = "kv_create_read_bound"
	_, url := testnats.Start(t)
	inbox := "_INBOX_envoy_edge_" + strings.Repeat("e", 30)
	readBound, writeBound := protocolLineLimit(len(inbox)+int(muxReply), 0, 0)-getOverhead(bucket), maxSubjectBytes-watchOverhead(bucket)
	if readBound >= writeBound {
		t.Fatalf("control: under an inbox prefix of %d bytes a read takes keys of up to %d bytes and a write %d; want the read's bound below the write's", len(inbox), readBound, writeBound)
	}
	open := func(t *testing.T, options ...ConnectOption) (*Client, KeyValue) {
		t.Helper()
		client, err := Connect([]string{url}, options...)
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(client.Close)
		kv, err := OpenKeyValue(testwait.Context(t), client.Conn, client.JS(), bucket)
		if err != nil {
			t.Fatalf("open the bucket: %v", err)
		}
		return client, kv
	}
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	_, hub := open(t)

	for _, tc := range []struct {
		name, letter string
		create       func(t *testing.T, kv KeyValue, key string) error
	}{
		{"Create", "c", func(_ *testing.T, kv KeyValue, key string) error {
			_, err := kv.Create(key, []byte("v"))
			return err
		}},
		{"CreateWithin", "w", func(t *testing.T, kv KeyValue, key string) error {
			_, err := kv.CreateWithin(testwait.Context(t), key, []byte("v"))
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, kv := open(t, WithInboxPrefix(inbox))
			longest := strings.Repeat(tc.letter, readBound)
			for _, when := range []string{"a new key", "a deleted key"} {
				if err := tc.create(t, kv, longest); err != nil {
					t.Fatalf("the create of %s of %d bytes, the longest that a read takes = %v, want it written", when, len(longest), err)
				}
				if err := kv.Delete(longest); err != nil {
					t.Fatalf("delete the key of %d bytes: %v", len(longest), err)
				}
			}

			past := longest + tc.letter
			if _, err := hub.Put(past, []byte("v")); err != nil {
				t.Fatalf("setup: put a key of %d bytes on the default inbox: %v", len(past), err)
			}
			if err := hub.Delete(past); err != nil {
				t.Fatalf("setup: delete the key of %d bytes on the default inbox: %v", len(past), err)
			}
			if err := tc.create(t, kv, past); !errors.Is(err, ErrTooLarge) {
				t.Errorf("the create of a deleted key of %d bytes, one past the read's bound = %v, want it refused too large", len(past), err)
			}
			if reconnects := client.Conn.Stats().Reconnects; !client.Conn.IsConnected() || reconnects != 0 {
				t.Errorf("after that create the connection is %v after %d reconnects, want it up with none", client.Conn.Status(), reconnects)
			}
		})
	}
}

func TestADeleteCountsItsSendExactlyWhenItsKeyIsNotRefused(t *testing.T) {
	t.Parallel()
	client, err := Connect([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	js, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	const bucket = "kv_delete_send_counts"
	kv, err := EnsureKeyValue(t.Context(), client.Conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("create bucket: %v", err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })
	bound := maxSubjectBytes - putOverhead(bucket)
	writeBound := maxSubjectBytes - watchOverhead(bucket)
	if writeBound+1 >= bound {
		t.Fatalf("a write takes keys of up to %d bytes and a delete %d; want a key past the write's bound and inside the delete's", writeBound, bound)
	}

	for _, tc := range []struct {
		name    string
		key     string
		refused bool
	}{
		{"an ordinary key", "fits-d", false},
		{"a key one byte inside the delete's bound", strings.Repeat("d", bound-1), false},
		{"a key at the delete's bound", strings.Repeat("e", bound), false},
		{"a key one byte past the delete's bound", strings.Repeat("f", bound+1), true},
		{"a key past the write's bound and inside the delete's", strings.Repeat("w", writeBound+1), false},
		{"a key past the server's protocol line", strings.Repeat("k", 5000), true},
		{"a key holding an empty token", "sess..x", true},
		{"a key holding a space", "ses bad", true},
		{"a key outside nats.go's key alphabet", "ses:bad", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sent := &sentCount{}
			err := kv.CountingSends(sent).Delete(tc.key)
			refused := errors.Is(err, ErrRefused)
			if err != nil && !refused {
				t.Fatalf("delete of the %d-byte key = %v; want it deleted or refused", len(tc.key), err)
			}
			if refused != tc.refused {
				t.Fatalf("delete of the %d-byte key = %v; want refused %v", len(tc.key), err, tc.refused)
			}
			want := int64(1)
			if refused {
				want = 0
			}
			if got := sent.count.Load(); got != want {
				t.Fatalf("delete of the %d-byte key (%v) counted %d sends, want %d", len(tc.key), err, got, want)
			}
		})
	}
	if !client.Conn.IsConnected() {
		t.Fatalf("the refusals left the connection %v, want it connected", client.Conn.Status())
	}
}

func TestAKeyAnEarlierListenerStoredStaysListableAndDeletable(t *testing.T) {
	t.Parallel()
	client, err := Connect([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	js, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	raw, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: "kv_legacy", Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("create bucket: %v", err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue("kv_legacy") })
	readable, unreadable := testnats.LegacyKeys("kv_legacy", "l")
	for _, key := range []string{readable, unreadable} {
		if _, err := raw.Put(key, []byte("legacy")); err != nil {
			t.Fatalf("store the %d-byte key as an earlier listener did: %v", len(key), err)
		}
	}
	kv, err := OpenKeyValue(context.Background(), client.Conn, js, "kv_legacy")
	if err != nil {
		t.Fatalf("open bucket: %v", err)
	}

	for _, key := range []string{readable, unreadable} {
		if _, err := kv.Put(key, []byte("again")); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("put of the stored %d-byte key = %v, want ErrTooLarge", len(key), err)
		}
	}
	entry, err := kv.Get(readable)
	if err != nil || string(entry.Value()) != "legacy" {
		t.Fatalf("get of the stored %d-byte key = %v, want its value", len(readable), err)
	}
	if _, err := kv.Get(unreadable); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("get of the stored %d-byte key = %v, want ErrTooLarge", len(unreadable), err)
	}
	if keys := listedKeys(t, kv); len(keys) != 2 {
		t.Fatalf("keys = %d; want both stored keys", len(keys))
	}
	for _, key := range []string{unreadable, readable} {
		if err := kv.Delete(key); err != nil {
			t.Fatalf("delete of the stored %d-byte key: %v", len(key), err)
		}
	}
	if keys := listedKeys(t, kv); len(keys) != 0 {
		t.Fatalf("keys after both deletes = %d; want none", len(keys))
	}
	if !client.Conn.IsConnected() {
		t.Fatalf("the stored keys left the connection %v, want it connected", client.Conn.Status())
	}
}

func listedKeys(t *testing.T, kv KeyValue) []string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	watcher, err := kv.WatchKeys(ctx, jetstream.AllKeys, jetstream.MetaOnly(), jetstream.IgnoreDeletes())
	if err != nil {
		t.Fatalf("watch every key: %v", err)
	}
	defer func() { _ = watcher.Stop() }()
	var keys []string
	waited := testwait.Context(t)
	for {
		select {
		case entry, open := <-watcher.Updates():
			if !open {
				t.Fatalf("the watch of every key ended after %d keys, before its scan's nil", len(keys))
			}
			if entry == nil {
				return keys
			}
			keys = append(keys, entry.Key())
		case <-waited.Done():
			t.Fatalf("the watch of every key delivered %d keys and no nil, want the nil that ends its scan", len(keys))
		}
	}
}

func watchKey(t *testing.T, kv KeyValue, key string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	watcher, err := kv.WatchKeys(ctx, key)
	if err != nil {
		t.Fatalf("watch %d-byte key: %v", len(key), err)
	}
	defer func() { _ = watcher.Stop() }()
	for _, want := range []bool{true, false} {
		entry := testwait.Receive(t, fmt.Sprintf("a delivery from the watch of %d-byte key", len(key)), watcher.Updates())
		if (entry != nil) != want || (entry != nil && entry.Key() != key) {
			t.Fatalf("watch of %d-byte key delivered %v, want the key and then the scan's end", len(key), entry)
		}
	}
}
