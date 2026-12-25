package streams_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// control runs test in a process of its own as mutant's, and requires it to fail with want in its
// output.
func control(t *testing.T, mutant, test, want string) {
	t.Helper()
	t.Run(mutant, func(t *testing.T) {
		self, err := os.Executable()
		require.NoError(t, err)
		run := exec.Command(self, "-test.run", test, "-test.v", "-test.timeout", "46s")
		run.Env = append(os.Environ(), "HELD_MUTANT="+mutant)
		out, err := run.CombinedOutput()
		var failed []string
		for line := range strings.Lines(string(out)) {
			if strings.Contains(line, "--- FAIL") || strings.Contains(line, "_test.go:") || strings.Contains(line, "rror:") || strings.Contains(line, "essages:") || strings.Contains(line, "ctual") || strings.Contains(line, "panic") {
				failed = append(failed, line)
			}
		}
		shown := strings.Join(failed[:min(len(failed), 24)], "")
		require.Error(t, err, "CONTROL %s passes: %s", mutant, out[max(0, len(out)-3000):])
		require.Contains(t, string(out), want, "CONTROL %s failed otherwise", mutant)
		require.NotContains(t, string(out), "test timed out", mutant)
		t.Logf("CONTROL %s fails %s:\n%s", mutant, test, shown)
	})
}

func TestControlsConsumers(t *testing.T) {
	control(t, "drop-consumers", "^TestHeldStreamsUpdateMakesTheDeclaredConsumers$", "a create of each missing consumer but the two")
	control(t, "make-all", "^TestHeldStreamsUpdateMakesTheDeclaredConsumers$", "a create of each missing consumer but the two")
	control(t, "stop-at-consumer", "^TestHeldStreamsUpdateKeepsAChangedConsumer$", "Should be zero, but was 1")
	control(t, "apply-clickhouse", "^TestHeldStreamsUpdateKeepsAChangedConsumer$", "CONSUMER.CREATE.ENVOY_NOTIFICATIONS.clickhouse-notifications")
	control(t, "text-outcome", "^TestAnUpdatesOutcomeNamesWhatItRefused$", "expected: \"refused\"")
}

func TestControlsLanes(t *testing.T) {
	control(t, "lanes-always", "^TestStreamsUpdateCapturesTheLanesOnlyWhenGivenThem$", "an update without the lanes read their deny")
	control(t, "lane-by-lane", "^TestStreamsUpdateCapturesTheLanesOnlyWhenGivenThem$", "Not equal:")
	control(t, "whole-list", "^TestStreamsUpdateCapturesTheLanesOnlyWhenGivenThem$", "its row adds captures of")
	control(t, "past-deny", "^TestStreamsUpdateCapturesNoLaneOnAReadThatFails$", "Should be empty, but was")
	control(t, "failed-read-is-none", "^TestStreamsUpdateCapturesNoLaneOnAReadThatFails$", "--- FAIL: TestStreamsUpdateCapturesNoLaneOnAReadThatFails")
	control(t, "unanswered-is-refusal", "^TestStreamsUpdateIsUnknownWhenTheLanesWriteDrawsNoAnswer$", "Not equal:")
}

func TestControlsLaneReaders(t *testing.T) {
	control(t, "no-consumer-read", "^TestStreamsUpdateCapturesNoLaneAnUndeclaredConsumerReads$", "the update wrote the stream past the consumer")
	control(t, "one-lane-read", "^TestStreamsUpdateCapturesNoLaneAnUndeclaredConsumerReads$", "--- FAIL: TestStreamsUpdateCapturesNoLaneAnUndeclaredConsumerReads/a_wildcard_over_the_notice_lane")
	control(t, "listener-by-metadata", "^TestStreamsUpdateCapturesNoLaneAnUndeclaredConsumerReads$", "--- FAIL: TestStreamsUpdateCapturesNoLaneAnUndeclaredConsumerReads/a_listener_by_its_metadata")
	control(t, "fresh-without-record", "^TestStreamsUpdateCapturesNoLaneAnUndeclaredConsumerReads$", "--- FAIL: TestStreamsUpdateCapturesNoLaneAnUndeclaredConsumerReads/a_fresh_listener_that_no_record_names")
	control(t, "no-owns-family", "^TestStreamsUpdateCapturesNoLaneAnUndeclaredConsumerReads$", "--- FAIL: TestStreamsUpdateCapturesNoLaneAnUndeclaredConsumerReads/a_fresh_session_that_another_session's_record_names")
}

func TestControlsRetention(t *testing.T) {
	control(t, "retention-first", "^TestStreamsUpdateSetsTheNamedRowsRetention$", "Not equal:")
	control(t, "every-retention", "^TestStreamsUpdateSetsTheNamedRowsRetention$", "Not equal:")
	control(t, "table-order", "^TestStreamsUpdateSetsTheNamedRowsRetention$", "Not equal:")
	control(t, "no-consumers-for", "^TestStreamsUpdateKeepsTheRetentionOfARowWhoseConsumerItMayNotMake$", "--- FAIL: TestStreamsUpdateKeepsTheRetention")
	control(t, "leave-notifications", "^TestStreamsUpdateReturnsTheNotificationStreamToLimits$", "Should be zero, but was 1")
	control(t, "past-refused-retention", "^TestStreamsUpdateReturnsTheNotificationStreamToLimits$", "Not equal:")
	control(t, "hide-landed", "^TestAReportNamesARetentionChangeWhoseReadBackFails$", "--- FAIL: TestAReportNames")
}
