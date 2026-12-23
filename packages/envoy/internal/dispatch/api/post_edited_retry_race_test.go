package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARetryQueuedBehindAnEditSendsTheEditedText(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		ready func(t *testing.T, base routeFixture) lockedItemWrite
	}{
		{name: "the mention retry route", ready: readyRetryOfAnEditedMention},
		{name: "the message retry route", ready: readyRetryOfAnEditedMessage},
	} {
		t.Run(row.name, func(t *testing.T) { holdWriterBehindOwnerLock(t, row.name, row.ready(t, routeFixture{})) })
	}
}

const editedText = "The corrected text the Retry must send."

func sentTheEditedText(t *testing.T, frames func() []listenedFrame) {
	t.Helper()
	taken := testwait.Until(t, "the Retry's frame at the listener (the frames taken)", func() ([]listenedFrame, bool) {
		taken := frames()
		return taken, len(taken) >= 2
	})
	if len(taken) != 2 {
		t.Fatalf("the listener took %d sends, want the post's first and the Retry's", len(taken))
	}
	if retried := taken[1]; retried.message != editedText || retried.eventBody != editedText {
		t.Fatalf("the Retry sent %q beside a frame carrying %q, want the edited text %q in both",
			retried.message, retried.eventBody, editedText)
	}
}

func readyRetryOfAnEditedMention(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	listener, frames := recordingSessionListener(t, "steer")
	base.options.relay = true
	return mentionRetryWrite(t, base, listener.URL, "The mention whose text an edit replaces.",
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated || decodeBody[commentDeliveryRead](t, answer).Attempt != 2 {
				t.Fatalf("retry the edited mention: status=%d body=%s, want 201 and attempt 2", answer.Code, answer.Body.String())
			}
			sentTheEditedText(t, frames)
		},
		func(t *testing.T, holder pgx.Tx, _ itemRowFixture, commentID string) {
			t.Helper()
			if _, err := holder.Exec(t.Context(), `update comments set body = $2, edited_at = now() where id = $1`,
				commentID, editedText); err != nil {
				t.Fatalf("edit the comment while the Retry waits: %v", err)
			}
		})
}

func readyRetryOfAnEditedMessage(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	listener, frames := recordingSessionListener(t, "btw")
	return messageRetryWrite(t, base, listener.URL, "The message whose text an edit replaces.",
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated || decodeBody[model.MessageDelivery](t, answer).Attempt != 2 {
				t.Fatalf("retry the edited message: status=%d body=%s, want 201 and attempt 2", answer.Code, answer.Body.String())
			}
			sentTheEditedText(t, frames)
		},
		func(t *testing.T, holder pgx.Tx, _ itemRowFixture, messageID string) {
			t.Helper()
			if _, err := holder.Exec(t.Context(), `update messages set body = $2, edited_at = now() where id = $1`,
				messageID, editedText); err != nil {
				t.Fatalf("edit the message while the Retry waits: %v", err)
			}
		})
}
