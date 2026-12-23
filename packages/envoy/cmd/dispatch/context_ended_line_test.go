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

// contextEndedSend is what a context-ended line says of the listener send under key, which the
// handler had in flight: live, ended for one whose context was cancelled, its context's error for
// one whose context ended another way, and "" where the line names no such send. The server
// writes the sends as one group (api's sendsAttr), which it leaves out where the handler had no
// send in flight: slog's text handler writes each send as a field of its own, sends.<key>, and a
// JSON handler nests the group as an object keyed by each send's idempotency key.
func contextEndedSend(line logtest.Line, key string) string {
	if sends, nested := line.Attrs["sends"].(map[string]any); nested {
		state, _ := sends[key].(string)
		return state
	}
	state, _ := line.Field("sends." + key)
	return state
}

// cancelOnceHeld (multiprocess_test.go) finds the line that a POST's context ended by its path and
// its client's address, and reads the send it holds in that line's sends group. The lines of each
// form are api's writer's, through slog's text handler and through logging.NewCloudHandler:
// reportsContextEnd's own, for a request cancelled while its handler ran with no send in flight,
// and the call it makes, given three recorded sends.
func TestAContextEndedLineNamesEachSendItsHandlerHadInFlight(t *testing.T) {
	t.Parallel()
	const (
		messages = "/api/v1/agents/8f31569f-7764-4690-96c9-73d6ab921b6e/messages"
		comments = "/api/v1/issues/CNL-1/comments"
	)
	for _, form := range []struct{ name, noSends, withSends string }{
		{
			name:      "slog's text",
			noSends:   `time=2026-12-23T03:54:53.008Z level=INFO msg="dispatch: test hook: a request's context ended while its handler ran" method=POST path=/api/v1/issues/CNL-1/comments remote=127.0.0.1:41234`,
			withSends: `time=2026-12-23T03:54:53.008Z level=INFO msg="dispatch: test hook: a request's context ended while its handler ran" method=POST path=/api/v1/agents/8f31569f-7764-4690-96c9-73d6ab921b6e/messages remote=127.0.0.1:41236 sends.906ebcd2-ad73-4bb7-bbd5-e4f8a3747d2e:steer=live sends.76b34d8d-ac67-43eb-a627-a30cf2393fa6:steer=ended sends.d158ab46-d974-4114-a413-89eece58307a:steer="context deadline exceeded"`,
		},
		{
			name:      "the Cloud JSON",
			noSends:   `{"time":"2026-12-21T05:24:13.610320345Z","severity":"INFO","message":"dispatch: test hook: a request's context ended while its handler ran","method":"POST","path":"/api/v1/issues/CNL-1/comments","remote":"127.0.0.1:41234"}`,
			withSends: `{"time":"2026-12-21T05:24:13.811614772Z","severity":"INFO","message":"dispatch: test hook: a request's context ended while its handler ran","method":"POST","path":"/api/v1/agents/8f31569f-7764-4690-96c9-73d6ab921b6e/messages","remote":"127.0.0.1:41236","sends":{"906ebcd2-ad73-4bb7-bbd5-e4f8a3747d2e:steer":"live","76b34d8d-ac67-43eb-a627-a30cf2393fa6:steer":"ended","d158ab46-d974-4114-a413-89eece58307a:steer":"context deadline exceeded"}}`,
		},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			lines := logtest.ServerLines(form.noSends + "\n" + form.withSends + "\n")
			if len(lines) != 2 {
				t.Fatalf("read %d lines of the two captured, want 2", len(lines))
			}
			none, sent := lines[0], lines[1]
			for _, row := range []struct {
				name    string
				line    logtest.Line
				want    lineWant
				matches bool
			}{
				{"the POST's own line", sent, contextEndedFor(messages, "127.0.0.1:41236"), true},
				{"the POST's own line, with no send in flight", none, contextEndedFor(comments, "127.0.0.1:41234"), true},
				{"another client's address", sent, contextEndedFor(messages, "127.0.0.1:41234"), false},
				{"another path", sent, contextEndedFor(comments, "127.0.0.1:41236"), false},
			} {
				if got := row.want.holds(row.line); got != row.matches {
					t.Errorf("%s: %s holds %s = %v, want %v", row.name, row.want, row.line.Raw, got, row.matches)
				}
			}
			for key, want := range map[string]string{
				"906ebcd2-ad73-4bb7-bbd5-e4f8a3747d2e:steer": "live",
				"76b34d8d-ac67-43eb-a627-a30cf2393fa6:steer": "ended",
				"d158ab46-d974-4114-a413-89eece58307a:steer": "context deadline exceeded",
				"8f31569f-7764-4690-96c9-73d6ab921b6e:steer": "",
			} {
				if got := contextEndedSend(sent, key); got != want {
					t.Errorf("the send under %s reads %q, want %q: %s", key, got, want, sent.Raw)
				}
			}
			if got := contextEndedSend(none, "906ebcd2-ad73-4bb7-bbd5-e4f8a3747d2e:steer"); got != "" {
				t.Errorf("the line with no send in flight names one: %q: %s", got, none.Raw)
			}
		})
	}
}
