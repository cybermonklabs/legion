package main

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog/agentedits"
	"github.com/sjawhar/envoy/internal/logging"
)

func TestTheAgentEditTallyCountsEachPathAndCause(t *testing.T) {
	t.Parallel()
	var lines, out bytes.Buffer
	logger := slog.New(logging.NewCloudHandler(&lines))
	for _, edit := range []struct{ path, causes string }{{"warm", ""}, {"warm", "verbatim text"}, {"cold", "load"}, {"cold", "load,verbatim text"}} {
		logger.Info(agentedits.AgentEditMessage, "path", edit.path, "whole_causes", edit.causes)
	}
	logger.Info("dispatch: another line", "path", "warm", "whole_causes", "load")
	if code := agentEditShare(t.Context(), []string{"--tally"}, "", &lines, &out); code != 0 {
		t.Errorf("the tally exited %d, want 0:\n%s", code, out.String())
	}
	requireShareLines(t, out.String(), "agent edits=4", "path warm=2 cold=2", `cause "load" edits=2`, `cause "verbatim text" edits=2`, `share cause "verbatim text"=0.50`)
}

func TestTheShareFilterHoldsTheWindowsWritesInBothLogForms(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	if code := agentEditShare(t.Context(), []string{"--print-filter", "--from", "2026-11-30T04:00:00Z", "--hours", "24"}, "", strings.NewReader(""), &out); code != 0 {
		t.Fatalf("the filter exited %d, want 0:\n%s", code, out.String())
	}
	for _, term := range []string{
		`textPayload:"msg=\"dispatch: request\" method=POST"`, `jsonPayload.message="dispatch: request" AND jsonPayload.method=("POST" OR "PUT" OR "PATCH" OR "DELETE")`,
		`timestamp>="2026-11-30T03:45:00Z"`, `timestamp<"2026-12-01T04:15:00Z"`,
	} {
		if !strings.Contains(out.String(), term) {
			t.Errorf("the filter holds no %s:\n%s", term, out.String())
		}
	}
	if strings.Contains(out.String(), "GET") || strings.Count(out.String(), "\n") != 1 {
		t.Errorf("the filter is not one line that selects writes alone:\n%s", out.String())
	}
}
