//go:build testhooks

package apitest

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text/logform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

const ClosedByClientLine = `level=DEBUG msg="dispatch: request closed by its client"`

func CaptureDebugLog(t *testing.T) *LogBuffer {
	t.Helper()
	logged := &LogBuffer{}
	options := logform.Options(nil)
	options.Level = slog.LevelDebug
	logtest.SetDefault(t, slog.NewTextHandler(logged, options))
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
