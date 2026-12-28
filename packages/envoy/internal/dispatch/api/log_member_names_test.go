package api

import (
	"context"
	"encoding/json/jsontext"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
)

// cloudLineOf is the one line of logged whose message is message, read as logging.NewCloudHandler
// writes a line (dispatchlog.CloudMembers), failing t when there is no such line, more than one, or a line
// that holds the message and is not in that form, such as one that names a member twice: the
// handler writes the line's message as message, so an attribute of that name is a second member of
// it.
func cloudLineOf(t *testing.T, logged *logtest.Buffer, message string) map[string]jsontext.Value {
	t.Helper()
	var found []map[string]jsontext.Value
	for line := range strings.Lines(logged.String()) {
		if !strings.Contains(line, `"`+message+`"`) {
			continue
		}
		entry, err := dispatchlog.CloudMembers(strings.TrimSuffix(line, "\n"))
		if err != nil {
			t.Fatalf("the line of %q is not in the form logging.NewCloudHandler writes: %v\n%s", message, err, line)
		}
		if dispatchlog.MemberText(entry["message"]) == message {
			found = append(found, entry)
		}
	}
	if len(found) != 1 {
		t.Fatalf("logged %d lines of %q, want one:\n%s", len(found), message, logged.String())
	}
	return found[0]
}

// requireStringMembers fails t for each member of want that entry does not hold as that string.
func requireStringMembers(t *testing.T, entry map[string]jsontext.Value, want map[string]string) {
	t.Helper()
	for key, value := range want {
		if raw := entry[key]; raw.Kind() != '"' || dispatchlog.MemberText(raw) != value {
			t.Errorf("%s = %s, want the string %q: %v", key, raw, value, entry)
		}
	}
}

// The wait for the answer to a rewrite's side question names the question's message under
// message_id when its read fails, so the line's message stays the event's. The id handed to it is
// one the store cannot read as a uuid, so the read fails at once while the wait's context still
// runs, which the wait logs and answers no answer.
func TestTheSideAnswerReadLineNamesTheMessageApart(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault).
	var logged logtest.Buffer
	logtest.SetDefault(t, logging.NewCloudHandler(&logged))
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{clock: clocktest.Held()})
	const id = "a message id that is no uuid"

	if answer := served.awaitSideAnswer(context.Background(), id, "s1", time.Now().Add(time.Minute)); answer != "" {
		t.Fatalf("the wait whose read failed answered %q, want no answer", answer)
	}

	entry := cloudLineOf(t, &logged, "dispatch: read the answer to a side question")
	requireStringMembers(t, entry, map[string]string{
		"severity": "WARNING", "message": "dispatch: read the answer to a side question", "message_id": id,
	})
	if raw := entry["error"]; raw.Kind() != '"' || len(raw) <= 2 {
		t.Errorf("error = %s, want a string naming the failure: %v", raw, entry)
	}
}
