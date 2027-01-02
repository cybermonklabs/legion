package bus

import (
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestReadTogetherReadsTheNewestRecordOfEachKey(t *testing.T) {
	t.Parallel()
	_, kv := leaderReadBucket(t, "read_together")
	put := func(key, value string) uint64 {
		revision, err := kv.Legacy().Put(key, []byte(value))
		if err != nil {
			t.Fatal(err)
		}
		return revision
	}
	put("twice", "old")
	newest := put("twice", "new")
	put("gone", "old")
	if err := kv.Legacy().Delete("gone"); err != nil {
		t.Fatal(err)
	}
	read, err := kv.ReadTogether(t.Context(), []string{"twice", "gone", "never"}, newest)
	if err != nil {
		t.Fatal(err)
	}
	if got := read["twice"]; got.Kind != LeaderPut || got.Revision != newest || string(got.Value) != "new" {
		t.Errorf("the key that was written twice reads %+v, want revision %d", got, newest)
	}
	if got := read["gone"]; got.Kind != LeaderMarker || got.Revision != newest+2 {
		t.Errorf("the deleted key reads %+v, want its marker", got)
	}
	if got, is := read["never"]; is || got.Kind != LeaderAbsent {
		t.Errorf("the key without a record reads %+v, want none", got)
	}
	if _, err := kv.ReadTogether(t.Context(), []string{"twice"}, newest+100); !errors.Is(err, ErrCopyBehind) {
		t.Errorf("a read up to a revision that no copy holds answers %v, want ErrCopyBehind", err)
	}
}

func TestReadTogetherHearsARefusalAtOnce(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	uri := testnats.StartNkeyGranted(t, public, "$JS.API.INFO", "$JS.API.STREAM.>", "$JS.API.DIRECT.GET.*.>", "$KV.>", "_INBOX.>").URL
	client, err := Connect([]string{uri}, answered(t, WithEnvironment(testnats.SeedOnly(seed)))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	js, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	kv, err := EnsureKeyValue(t.Context(), client.Conn, js, &nats.KeyValueConfig{Bucket: "read_together_refused", Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	testwait.Returns(t, "the refused read", func() { _, err = kv.ReadTogether(t.Context(), []string{"key"}, 0) })
	if took := time.Since(began); !errors.Is(err, ErrPublishDenied) || took >= togetherWait {
		t.Errorf("the refused read answers %v after %s, want ErrPublishDenied before its own limit", err, took)
	}
}
