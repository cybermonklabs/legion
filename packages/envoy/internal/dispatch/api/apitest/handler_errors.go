//go:build testhooks

package apitest

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const ClosedByClientLine = `level=DEBUG msg="dispatch: request closed by its client"`

func CaptureDebugLog(t *testing.T) *LogBuffer {
	t.Helper()
	logged := &LogBuffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
	testcleanup.Add(t, accesslog.SetOutput(logged))
	return logged
}

func HandlerErrorLines(logged *LogBuffer) (closed, failures []string) {
	for _, line := range strings.Split(logged.String(), "\n") {
		switch {
		case strings.Contains(line, ClosedByClientLine):
			closed = append(closed, line)
		case strings.Contains(line, "level=ERROR") &&
			(strings.Contains(line, `msg="dispatch: API handler failed"`) || strings.Contains(line, "context canceled")):
			failures = append(failures, line)
		}
	}
	return closed, failures
}

func ErrorLines(logged *LogBuffer) []string {
	return ErrorLinesIn(logged.String())
}

func ErrorLinesIn(logged string) []string {
	var lines []string
	for line := range strings.Lines(logged) {
		if strings.Contains(line, "level=ERROR") {
			lines = append(lines, strings.TrimSuffix(line, "\n"))
		}
	}
	return lines
}

func RouteLines(t *testing.T, logged *LogBuffer, method, route string) []string {
	t.Helper()
	var lines []string
	for _, line := range AccessLines(t, logged) {
		if accesslogtest.Field(line, "method") == method && accesslogtest.Field(line, "route") == route {
			lines = append(lines, line)
		}
	}
	return lines
}

func OneLineReads(lines []string, status int) bool {
	return len(lines) == 1 && accesslogtest.Field(lines[0], "status") == fmt.Sprint(status)
}

func OneRouteLine(t *testing.T, logged *LogBuffer, method, route string) string {
	t.Helper()
	named := RouteLines(t, logged, method, route)
	if len(named) != 1 {
		t.Fatalf("%d access-log lines name %s %s, want 1:\n%s",
			len(named), method, route, strings.Join(AccessLines(t, logged), "\n"))
	}
	return named[0]
}
