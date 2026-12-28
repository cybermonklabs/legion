package bus

import (
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTheFreshModeKeepsOnlyTheRecordsCurrentListed(t *testing.T) {
	t.Parallel()
	_, consumers, store := freshSessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_fresh_keep_listed"
	filters := []string{contracts.LegacyAgentSubject(session)}
	start, err := consumers.Ensure(ctx, session, filters, 0)
	if err != nil {
		t.Fatal(err)
	}
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	current, err := js.Consumer(ctx, Stream, start.Name)
	if err != nil {
		t.Fatal(err)
	}
	if !start.CreatedAt.Equal(current.CachedInfo().Created) {
		t.Fatalf("the fresh create reported creation time %s, want the server's %s", start.CreatedAt, current.CachedInfo().Created)
	}
	config := current.CachedInfo().Config
	config.Name = consumernames.FreshName(consumernames.SessionPrefix)
	config.Durable = config.Name
	retired, err := js.CreateConsumer(ctx, Stream, config)
	if err != nil {
		t.Fatalf("create the retired name %s: %v", config.Name, err)
	}
	record, revision, err := store.Read(ctx, session)
	if err != nil {
		t.Fatal(err)
	}
	record.Retired = append(record.Retired, config.Name)
	if _, err := store.Write(ctx, session, record, revision); err != nil {
		t.Fatal(err)
	}
	if _, kept, err := consumers.KeepListed(ctx, session, filters, retired.CachedInfo()); err != nil || kept {
		t.Fatalf("KeepListed of the retired %s, made after the current %s = kept %t, %v; want not kept", config.Name, start.Name, kept, err)
	}
	if got, kept, err := consumers.KeepListed(ctx, session, filters, current.CachedInfo()); err != nil || !kept || got.Name != start.Name || !got.CreatedAt.Equal(current.CachedInfo().Created) {
		t.Fatalf("control: KeepListed of the current %s = %+v, kept %t, %v; want it kept", start.Name, got, kept, err)
	}
}
