package api

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
)

func TestADeliveryIntentRetryWaitsRetryDelayAtMostIntentRetryMax(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		retryMax time.Duration
		want     func(attempts int) time.Duration
	}{
		{name: "IntentRetryMax unset", want: retry.Delay},
		{name: "IntentRetryMax 5s", retryMax: 5 * time.Second, want: func(attempts int) time.Duration { return min(retry.Delay(attempts), 5*time.Second) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := &server{deps: Deps{IntentRetryMax: row.retryMax}}
			for attempts := 1; attempts <= retry.DeadLetterAttempts+1; attempts++ {
				if got, want := s.intentRetryDelay(attempts), row.want(attempts); got != want {
					t.Errorf("retry %d of an intent waits %s, want %s", attempts, got, want)
				}
			}
			created := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
			intent := model.DeliveryIntent{CreatedAt: created, AttemptCount: retry.DeadLetterAttempts}
			failed := sendOutcome{failure: receiptTimeoutText}
			nextRetry := s.intentRetryDelay(intent.AttemptCount + 1)
			if !s.intentShouldRetry(intent, created, failed, created.Add(model.IntentMaxRetryAge-nextRetry)) {
				t.Errorf("an intent whose next retry, %s on, falls at its give-up is not retried, want retried", nextRetry)
			}
			if s.intentShouldRetry(intent, created, failed, created.Add(model.IntentMaxRetryAge-nextRetry+time.Second)) {
				t.Errorf("an intent whose next retry, %s on, falls past its give-up (model.IntentMaxRetryAge) is retried, want it settled", nextRetry)
			}
		})
	}
}
