package bus

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), which the whole process shares and which is what this row reads.
func TestAClientBuiltWithoutALoggerWritesWhereTheDefaultPointsAtEachLine(t *testing.T) {
	opts := parseConnectOptions([]ConnectOption{})
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))

	opts.logger.With("client", "the row's").WithGroup("nats").Info("envoy nats connected", "url", "nats://127.0.0.1:4222")
	got := logs.String()
	for _, want := range []string{`"msg":"envoy nats connected"`, `"client":"the row's"`, `"nats":{"url":"nats://127.0.0.1:4222"}`} {
		if !strings.Contains(got, want) {
			t.Fatalf("the default set after the options were built got %q, want it to hold %s", got, want)
		}
	}
	if loggerOwning(nil) != followsDefault {
		t.Fatal("a bucket call on a connection no client owns does not write where the default points at each line")
	}
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), which the whole process shares and which is what this row reads.
func TestTheDefaultFollowingHandlerDropsARecordTheCurrentDefaultDoesNotTake(t *testing.T) {
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))

	record := slog.NewRecord(time.Now(), slog.LevelInfo, "envoy nats connected", 0)
	if err := followsDefault.Handler().Handle(context.Background(), record); err != nil {
		t.Fatalf("handle an INFO record: %v", err)
	}
	if got := logs.String(); got != "" {
		t.Fatalf("a WARN-level default was handed an INFO record: %q", got)
	}
	warn := slog.NewRecord(time.Now(), slog.LevelWarn, "envoy nats disconnected", 0)
	if err := followsDefault.Handler().Handle(context.Background(), warn); err != nil {
		t.Fatalf("handle a WARN record: %v", err)
	}
	if got := logs.String(); !strings.Contains(got, `"msg":"envoy nats disconnected"`) {
		t.Fatalf("a WARN-level default was not handed a WARN record: %q", got)
	}
}
