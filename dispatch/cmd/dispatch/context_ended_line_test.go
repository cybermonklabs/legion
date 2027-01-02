package main

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchlog"
)

const contextEndedLine = "dispatch: test hook: a request's context ended while its handler ran"

func contextEndedFor(path, remote string) lineWant {
	return logLine(contextEndedLine, "method", http.MethodPost, "path", path, "remote", remote)
}

// cancelOnceHeld (multiprocess_test.go) finds the line that a POST's context ended by its path and
// its client's address. The lines are api's writer's (ReportsContextEnd), through slog's text
// handler and through logging.NewCloudHandler, and its reader finds the second handler's alone.
func TestAContextEndedLineIsFoundByItsPathAndItsClient(t *testing.T) {
	t.Parallel()
	const (
		messages = "/api/v1/agents/8f31569f-7764-4690-96c9-73d6ab921b6e/messages"
		comments = "/api/v1/issues/CNL-1/comments"
	)
	for _, form := range []struct {
		name, comment, message string
		read                   bool
	}{
		{
			name:    "slog's text",
			comment: `time=2026-12-23T03:54:53.008Z level=INFO msg="dispatch: test hook: a request's context ended while its handler ran" method=POST path=/api/v1/issues/CNL-1/comments remote=127.0.0.1:41234`,
			message: `time=2026-12-23T03:54:53.008Z level=INFO msg="dispatch: test hook: a request's context ended while its handler ran" method=POST path=/api/v1/agents/8f31569f-7764-4690-96c9-73d6ab921b6e/messages remote=127.0.0.1:41236`,
		},
		{
			name:    "the Cloud JSON",
			comment: `{"time":"2026-12-21T05:24:13.610320345Z","severity":"INFO","message":"dispatch: test hook: a request's context ended while its handler ran","method":"POST","path":"/api/v1/issues/CNL-1/comments","remote":"127.0.0.1:41234"}`,
			message: `{"time":"2026-12-21T05:24:13.811614772Z","severity":"INFO","message":"dispatch: test hook: a request's context ended while its handler ran","method":"POST","path":"/api/v1/agents/8f31569f-7764-4690-96c9-73d6ab921b6e/messages","remote":"127.0.0.1:41236"}`,
			read:    true,
		},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			lines := dispatchlog.ServerLines(form.comment + "\n" + form.message + "\n")
			if !form.read {
				if len(lines) != 0 {
					t.Errorf("read %d lines of %s, want none", len(lines), form.name)
				}
				return
			}
			if len(lines) != 2 {
				t.Fatalf("read %d lines of the two captured, want 2", len(lines))
			}
			comment, message := lines[0], lines[1]
			for _, row := range []struct {
				name    string
				line    dispatchlog.Line
				want    lineWant
				matches bool
			}{
				{"the message POST's own line", message, contextEndedFor(messages, "127.0.0.1:41236"), true},
				{"the comment POST's own line", comment, contextEndedFor(comments, "127.0.0.1:41234"), true},
				{"another client's address", message, contextEndedFor(messages, "127.0.0.1:41234"), false},
				{"another path", message, contextEndedFor(comments, "127.0.0.1:41236"), false},
			} {
				if got := row.want.holds(row.line); got != row.matches {
					t.Errorf("%s: %s holds %s = %v, want %v", row.name, row.want, row.line.Raw, got, row.matches)
				}
			}
		})
	}
}
