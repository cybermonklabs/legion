package notify

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestAReviewReceiptThatNamesNoKeyOrNoEventIsNoReceipt answers a review send with 200 and a receipt
// for the right recipient that leaves out the idempotency key or the stored event. Neither proves
// that the listener stored this send, so each is as uncertain as no receipt at all.
func TestAReviewReceiptThatNamesNoKeyOrNoEventIsNoReceipt(t *testing.T) {
	t.Parallel()
	const key, session = "legion-review:INFRA:1:1730000000000000", "ses_expected_review_recipient"
	for _, test := range []struct{ name, receipt string }{
		{"no key", `{"recipient":"` + session + `","event_id":"evt_1"}`},
		{"empty key", `{"recipient":"` + session + `","event_id":"evt_1","idempotency_key":""}`},
		{"no event", `{"recipient":"` + session + `","idempotency_key":"` + key + `"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, test.receipt)
			}))
			t.Cleanup(listener.Close)
			err := New(listener.URL, "").SendReview(t.Context(), Message{Target: session, ReviewRole: "legion-infra-infra-1-implementer",
				Text: "Review", IdempotencyKey: key, LiveOnly: true, ConnectedOnly: true})
			if !errors.Is(err, ErrReviewSendUncertain) {
				t.Fatalf("SendReview answered %v to the 200 receipt %s, want %v", err, test.receipt, ErrReviewSendUncertain)
			}
		})
	}
}
