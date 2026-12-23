package main

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

// contextEndedLine is the message of the line Dispatch writes under DISPATCH_TEST_HOOKS when a
// request's context ends while its route's handler still runs (api's reportsContextEnd).
const contextEndedLine = "dispatch: test hook: a request's context ended while its handler ran"

// contextEndedFor names the context-ended lines (contextEndedLine) of the POST to path that came
// from remote, the client's own address for its connection.
func contextEndedFor(path, remote string) lineWant {
	return logLine(contextEndedLine, "method", http.MethodPost, "path", path, "remote", remote)
}

// cancelOnceHeld (multiprocess_test.go) finds the line that a POST's context ended by its path and
// its client's address. The lines of each form are api's writer's (reportsContextEnd), through
// slog's text handler and through logging.NewCloudHandler.
func TestAContextEndedLineIsFoundByItsPathAndItsClient(t *testing.T) {
	t.Parallel()
	const (
		messages = "/api/v1/agents/8f31569f-7764-4690-96c9-73d6ab921b6e/messages"
		comments = "/api/v1/issues/CNL-1/comments"
	)
	for _, form := range []struct{ name, comment, message string }{
		{
			name:    "slog's text",
			comment: `time=2026-12-23T03:54:53.008Z level=INFO msg="dispatch: test hook: a request's context ended while its handler ran" method=POST path=/api/v1/issues/CNL-1/comments remote=127.0.0.1:41234`,
			message: `time=2026-12-23T03:54:53.008Z level=INFO msg="dispatch: test hook: a request's context ended while its handler ran" method=POST path=/api/v1/agents/8f31569f-7764-4690-96c9-73d6ab921b6e/messages remote=127.0.0.1:41236`,
		},
		{
			name:    "the Cloud JSON",
			comment: `{"time":"2026-12-21T05:24:13.610320345Z","severity":"INFO","message":"dispatch: test hook: a request's context ended while its handler ran","method":"POST","path":"/api/v1/issues/CNL-1/comments","remote":"127.0.0.1:41234"}`,
			message: `{"time":"2026-12-21T05:24:13.811614772Z","severity":"INFO","message":"dispatch: test hook: a request's context ended while its handler ran","method":"POST","path":"/api/v1/agents/8f31569f-7764-4690-96c9-73d6ab921b6e/messages","remote":"127.0.0.1:41236"}`,
		},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			lines := logtest.ServerLines(form.comment + "\n" + form.message + "\n")
			if len(lines) != 2 {
				t.Fatalf("read %d lines of the two captured, want 2", len(lines))
			}
			comment, message := lines[0], lines[1]
			for _, row := range []struct {
				name    string
				line    logtest.Line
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
