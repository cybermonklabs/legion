package notify

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

func TestAReviewSendRefusedForAMovedHolderIsToldApart(t *testing.T) {
	t.Parallel()
	const key, session = "legion-review:INFRA:1:1730000000000000", "ses_expected_review_recipient"
	moved := `{"error":"the role's holder changed before the review was stored","reason":"` + listenerwire.ReviewSendHolderMoved + `"}`
	for _, test := range []struct {
		name   string
		review bool
		status int
		body   string
		want   error
	}{
		{"the holder moved before the stream stored the review", true, http.StatusConflict, moved, ErrHolderMoved},
		{"another conflict of the review route", true, http.StatusConflict, `{"error":"the session is stopped"}`, ErrRefused},
		{"another reason in a conflict of the review route", true, http.StatusConflict, `{"error":"the key is taken","reason":"key_taken"}`, ErrRefused},
		{"the moved reason with another status of the review route", true, http.StatusForbidden, moved, ErrRefused},
		{"the moved reason on the ordinary send route", false, http.StatusConflict, moved, ErrNoHolder},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, test.body)
			}))
			t.Cleanup(listener.Close)
			publisher := New(listener.URL, "")
			message := Message{Target: session, ReviewRole: "legion-infra-infra-1-implementer",
				Text: "Review", IdempotencyKey: key, LiveOnly: true, ConnectedOnly: true}
			send := publisher.Send
			if test.review {
				send = publisher.SendReview
			}
			err := send(t.Context(), message)
			for _, kind := range []error{ErrHolderMoved, ErrRefused, ErrReviewSendUncertain, ErrNoHolder} {
				if want := kind == test.want; errors.Is(err, kind) != want {
					t.Errorf("errors.Is(%v, %v) = %t, want %t", err, kind, !want, want)
				}
			}
		})
	}
}
