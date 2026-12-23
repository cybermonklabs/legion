package intake

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/logtest"
)

func freshSpec(t testing.TB, logs *logtest.Buffer, js jetstream.JetStream) ConsumerSpec {
	spec := consumerSpec(logs)
	spec.Logger = slog.New(slog.NewJSONHandler(logs, nil))
	spec.Names = consumernames.ModeFresh
	servers := strings.Join(js.Conn().Servers(), ",")
	spec.Connect = func(_ context.Context, name string) (*nats.Conn, error) {
		conn, err := nats.Connect(servers, nats.Name(name), nats.MaxReconnects(-1), nats.ReconnectWait(50*time.Millisecond))
		if err == nil {
			t.Cleanup(conn.Close)
		}
		return conn, err
	}
	return spec
}

func cutover(t testing.TB, pool *pgxpool.Pool, marker string) {
	t.Helper()
	cutoverOf(t, pool, rigFamily(), marker)
}

const sentinelStreamID = "notifications-as-the-operator-recorded-it"

func currentName(t testing.TB, pool *pgxpool.Pool, logical string) string {
	t.Helper()
	current := selectionOf(t, pool, logical).Current
	if current == "" {
		t.Fatalf("the selection record of %s selects no consumer", logical)
	}
	return current
}

func interruptedFirstCreate(t testing.TB, pool *pgxpool.Pool, logical string) {
	t.Helper()
	putRecord(t, pool, logical, consumernames.Record{Op: &consumernames.Op{
		Kind: consumernames.OpCreate, Owner: "a daemon killed in its first create", Candidate: consumernames.FreshName(logical),
		Native: consumernames.NativeNew, ReservedAt: time.Now().Add(-time.Minute),
	}})
}

func selectedAndLost(t testing.TB, pool *pgxpool.Pool, logical string) {
	t.Helper()
	putRecord(t, pool, logical, consumernames.Record{Current: consumernames.FreshName(logical)})
}
