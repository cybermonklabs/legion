//go:build testhooks

package apitest

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text/logform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/textversions/filltest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type LogBuffer = logtest.Buffer

func CaptureLog(t *testing.T) *LogBuffer {
	t.Helper()
	logged := &LogBuffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logged, logform.Options(nil)))
	testcleanup.Add(t, accesslog.SetOutput(logged))
	return logged
}

func ServerLog() (*LogBuffer, *slog.Logger) {
	logged := &LogBuffer{}
	return logged, slog.New(slog.NewTextHandler(logged, logform.Options(nil)))
}

func AccessLines(t *testing.T, logged *LogBuffer) []string {
	t.Helper()
	return accesslogtest.Lines(logged.String())
}

func Carries(t *testing.T, line string, want ...string) {
	t.Helper()
	for _, w := range want {
		key, value, _ := strings.Cut(w, "=")
		if got := accesslogtest.Field(line, key); got != value {
			t.Errorf("access-log line %q has %s = %q, want %q", line, key, got, value)
		}
	}
}

func OneAccessLogLine(t *testing.T, logged *LogBuffer, before int) string {
	t.Helper()
	lines := AccessLines(t, logged)[before:]
	if len(lines) != 1 {
		t.Fatalf("one request wrote %d access-log lines:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	return lines[0]
}

func RequestLineSince(t *testing.T, logged *LogBuffer, before int, method, route string) string {
	t.Helper()
	lines := AccessLines(t, logged)[before:]
	if len(lines) != 1 {
		t.Fatalf("the row's request wrote %d access-log lines, want 1:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	gotMethod, gotRoute := accesslogtest.Field(lines[0], "method"), accesslogtest.Field(lines[0], "route")
	if gotMethod != method || gotRoute != route {
		t.Fatalf("the row's access-log line is not one of %s %s: %s", method, route, lines[0])
	}
	return lines[0]
}

func MembersNamed(line, name string) []string {
	var named []string
	for _, member := range accesslogtest.Members(line) {
		if member[0] == name {
			named = append(named, member[1])
		}
	}
	return named
}

func AwaitTextVersionsPast(t *testing.T, database *store.Store, cut asof.Cut) {
	t.Helper()
	testwait.Until(t, "the database's clock to read a second past the cut "+cut.String()+" (the clock last read)", func() (asof.Cut, bool) {
		now := DatabaseCut(t, database)
		return now, now.Time().After(cut.Time().Add(time.Second))
	})
	ctx := testwait.Context(t)
	testwait.Until(t, "the keyword table's reach to come to the cut "+cut.String()+" (the reach last read)", func() (string, bool) {
		if err := filltest.ToHorizon(ctx, database, events.NewHorizon(database.Pool), versions.HeadForm); err != nil {
			t.Fatalf("fill the keyword table: %v", err)
		}
		reach, reached, err := database.TextVersionsReach(ctx)
		if err != nil {
			t.Fatalf("read the keyword table's reach: %v", err)
		}
		return fmt.Sprintf("%s (reached: %t)", reach.Format(time.RFC3339Nano), reached), reached && !reach.Before(cut.Time())
	})
}
