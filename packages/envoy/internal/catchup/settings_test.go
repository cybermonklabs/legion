package catchup_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/contracts"
	fanoutready "github.com/sjawhar/envoy/internal/fanout/readiness"
)

// Each production value of a duration that a test runs at a value of its own is the spec's, and
// the production values keep each relation that the spec states among them.
func TestTheCatchupDefaultsKeepTheSpecsRelations(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		got, want time.Duration
	}{
		{"request_time", catchup.DefaultRequestTime, 40 * time.Second},
		{"landing_wait", catchup.DefaultLandingWait, 10 * time.Second},
		{"drain_limit", catchup.DefaultDrainLimit, 45 * time.Second},
		{"drain_past_request_time", catchup.DrainPastRequestTime, 5 * time.Second},
		{"stored_read_wait_bound", catchup.StoredReadWaitBound, 30 * time.Second},
		{"stored_read_reads_bound", catchup.StoredReadReadsBound, 30 * time.Second},
		{"hold_ttl", catchup.ContextHoldTTL, 30 * time.Second},
		{"hold_renewal", catchup.ContextHoldRenewEvery, 10 * time.Second},
		{"held_attempt_ta", catchup.ContextHoldAttemptLimit, 120 * time.Second},
		{"record_attempt_ta", catchup.CollectionAttemptWait, 120 * time.Second},
		{"record_attempt_wait", catchup.RecordAttemptWait, 3 * time.Second},
		{"set_aside_second_read", catchup.ContextHoldReadAgain, 150 * time.Second},
		{"held_context_bound", catchup.ContextHoldContextLimit, 270 * time.Second},
		{"s", contracts.ClockSkewBound, 5 * time.Minute},
		{"l", contracts.CatchupSendingLife, 10 * time.Minute},
		{"m", catchup.ConfirmationMargin, 480 * time.Second},
		{"confirm_read_every", catchup.ConfirmReadEvery, 10 * time.Second},
		{"confirm_retry", catchup.ConfirmRetry, time.Second},
		{"answer_minute", catchup.AnswerMinute, time.Minute},
		{"readiness_freshness", fanoutready.Freshness, 10*time.Minute + contracts.ClockSkewBound},
		{"collection_every", catchup.CollectionEvery, time.Hour},
		{"collection_refresh_age", catchup.CollectionRefreshAge, 48 * time.Hour},
		{"collection_delete_age", catchup.CollectionDeleteAge, 72 * time.Hour},
		{"text_restore_age", catchup.TextRestoreAge, 24 * time.Hour},
		{"peer_sample_every", catchup.PeerSampleEvery, 30 * time.Second},
		{"slot_ping_wait", catchup.SlotPingWait, time.Second},
	} {
		t.Run("default/"+row.name, func(t *testing.T) {
			if row.got != row.want {
				t.Errorf("%s is %s, want the spec's %s", row.name, row.got, row.want)
			}
		})
	}
	for _, row := range []struct {
		name        string
		left, right time.Duration
		below       bool
	}{
		{"drain_at_least_request_time_plus_5s", catchup.DefaultRequestTime + catchup.DrainPastRequestTime, catchup.DefaultDrainLimit, false},
		{"landing_wait_below_request_time", catchup.DefaultLandingWait, catchup.DefaultRequestTime, true},
		{"request_time_at_most_60s", catchup.DefaultRequestTime, 60 * time.Second, false},
		{"read_wait_plus_landing_wait_at_most_request_time", catchup.StoredReadWaitBound + catchup.DefaultLandingWait, catchup.DefaultRequestTime, false},
		{"held_attempt_ta_at_least_request_time_plus_60s", catchup.DefaultRequestTime + 60*time.Second, catchup.ContextHoldAttemptLimit, false},
		{"record_attempt_ta_at_least_request_time_plus_60s", catchup.DefaultRequestTime + 60*time.Second, catchup.CollectionAttemptWait, false},
		{"hold_renewal_below_ttl", catchup.ContextHoldRenewEvery, catchup.ContextHoldTTL, true},
		{"second_read_after_the_longest_hold", catchup.ContextHoldAttemptLimit + catchup.ContextHoldTTL, catchup.ContextHoldReadAgain, false},
		{"bound_covers_second_read_and_its_attempt", catchup.ContextHoldReadAgain + catchup.ContextHoldAttemptLimit, catchup.ContextHoldContextLimit, false},
		{"s_below_an_hour", contracts.ClockSkewBound, time.Hour, true},
		{"skip_window_plus_s_below_text_restore_age", catchup.FallbackSkipWindow + contracts.ClockSkewBound, catchup.TextRestoreAge, true},
		{"text_restore_age_below_r", catchup.TextRestoreAge, catchup.CollectionRefreshAge, true},
		{"queue_bounds_sum_below_r", catchup.DefaultMaxQueueAge + 2*contracts.ClockSkewBound + catchup.DefaultReadBound + catchup.AnswerMinute, catchup.DefaultResponseThreshold, true},
	} {
		t.Run("relation/"+row.name, func(t *testing.T) {
			op, holds := "at most", row.left <= row.right
			if row.below {
				op, holds = "below", row.left < row.right
			}
			if !holds {
				t.Errorf("%s does not hold: %s is not %s %s", row.name, row.left, op, row.right)
			}
		})
	}
}
