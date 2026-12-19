package aws_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
)

// The AWS bucket-missing alarm raises on the ERROR line of a missing required copied bucket and
// also on the WARN a listener logs when envoy_known_sessions is missing — lost under a running
// listener (optionalBucketMissingLine) or missing at start (the store's open WARN carrying
// bus.ErrBucketMissing) — without raising on a lagging NATS grant or an INFO line.
func TestWebhookListenerBucketMissingAlarmCountsKnownSessionWarnings(t *testing.T) {
	m, _, err := runListener(t, exampleListenerArgs(), true)
	require.NoError(t, err)

	children := childrenOf(t, m)
	alarm, ok := children["example-listener-bucket-missing"]
	require.True(t, ok, "bucket-missing alarm registered")
	require.Equal(t, metricAlarmType, alarm.Type)
	require.Equal(t, "BucketsMissing", alarm.Inputs["metricName"].StringValue())
	require.Equal(t, float64(1), alarm.Inputs["threshold"].NumberValue())

	filter, ok := children["example-listener-bucket-missing-filter"]
	require.True(t, ok, "bucket-missing-filter registered")
	require.Equal(t, metricFilterType, filter.Type)
	transformation := filter.Inputs["metricTransformation"].ObjectValue()
	require.Equal(t, "BucketsMissing", transformation["name"].StringValue())
	pattern := filter.Inputs["pattern"].StringValue()

	for _, row := range []struct {
		name   string
		record map[string]string
		want   bool
	}{
		{
			name:   "required copied bucket missing at ERROR",
			record: map[string]string{"level": "ERROR", "msg": "listener KV bucket is missing", "bucket": bus.SessionBucket},
			want:   true,
		},
		{
			name: "known-session bucket lost under running listener at WARN",
			record: map[string]string{
				"level":  "WARN",
				"msg":    "listener KV bucket is missing; the listener serves without it, and its store answers no record and writes none until the bucket is there",
				"bucket": bus.KnownSessionBucket,
			},
			want: true,
		},
		{
			name: "known-session bucket missing at start at WARN",
			record: map[string]string{
				"level":  "WARN",
				"msg":    "the known-session bucket is not open; this listener answers no session's 30-day record and writes none until an attempt of its own opens the bucket",
				"bucket": bus.KnownSessionBucket,
				"error":  fmt.Sprintf("bus: KV_%s STREAM.INFO: %v", bus.KnownSessionBucket, bus.ErrBucketMissing),
			},
			want: true,
		},
		{
			name: "control: known-session bucket denied by lagging NATS grant does not alarm bucket-missing",
			record: map[string]string{
				"level":  "WARN",
				"msg":    "the known-session bucket is not open; this listener answers no session's 30-day record and writes none until an attempt of its own opens the bucket",
				"bucket": bus.KnownSessionBucket,
				"error":  `bus: NATS denied the publish to "$JS.API.STREAM.INFO.KV_envoy_known_sessions": nats: permissions violation`,
			},
			want: false,
		},
		{
			name:   "control: INFO line quoting the phrase does not alarm",
			record: map[string]string{"level": "INFO", "msg": "listener KV bucket is missing"},
			want:   false,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			require.Equal(t, row.want, jsonFilterMatches(t, pattern, row.record), "pattern %s against %v", pattern, row.record)
		})
	}
}

// jsonFilterMatches evaluates a CloudWatch Logs JSON filter pattern (a disjunction of parenthesised
// conjunctions of `$.field = "literal-with-*-wildcards"`) against a log record's string fields.
func jsonFilterMatches(t *testing.T, pattern string, record map[string]string) bool {
	t.Helper()
	body := strings.TrimSpace(pattern)
	require.True(t, strings.HasPrefix(body, "{") && strings.HasSuffix(body, "}"), "JSON filter braces: %s", pattern)
	body = strings.TrimSpace(body[1 : len(body)-1])
	for branch := range strings.SplitSeq(body, "||") {
		branch = strings.TrimSpace(branch)
		if strings.HasPrefix(branch, "(") && strings.HasSuffix(branch, ")") {
			branch = strings.TrimSpace(branch[1 : len(branch)-1])
		}
		branchMatched := true
		for clause := range strings.SplitSeq(branch, "&&") {
			parts := strings.SplitN(strings.TrimSpace(clause), "=", 2)
			require.Len(t, parts, 2, "equality clause %q", clause)
			field := strings.TrimPrefix(strings.TrimSpace(parts[0]), "$.")
			want := strings.Trim(strings.TrimSpace(parts[1]), `"`)
			if !cloudWatchWildcardMatch(want, record[field]) {
				branchMatched = false
				break
			}
		}
		if branchMatched {
			return true
		}
	}
	return false
}

// cloudWatchWildcardMatch matches CloudWatch Logs' `*` string wildcard (zero or more of any byte).
func cloudWatchWildcardMatch(pattern, value string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return value == pattern
	}
	if !strings.HasPrefix(value, parts[0]) {
		return false
	}
	rest := value[len(parts[0]):]
	for _, mid := range parts[1 : len(parts)-1] {
		idx := strings.Index(rest, mid)
		if idx < 0 {
			return false
		}
		rest = rest[idx+len(mid):]
	}
	return strings.HasSuffix(rest, parts[len(parts)-1])
}
