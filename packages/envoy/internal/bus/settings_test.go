package bus_test

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

func TestParseNATSReplicasReadsACountFrom1ToMaxReplicas(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw  string
		want int
	}{
		{"", 1},
		{" ", 1},
		{"1", 1},
		{" 3 ", 3},
		{"5", 5},
	} {
		t.Run(fmt.Sprintf("%q", tc.raw), func(t *testing.T) {
			got, err := bus.ParseNATSReplicas(tc.raw)
			if err != nil || got != tc.want {
				t.Fatalf("ParseNATSReplicas(%q) = %d, %v; want %d", tc.raw, got, err, tc.want)
			}
		})
	}
	if bus.MaxReplicas != 5 {
		t.Fatalf("MaxReplicas = %d, want 5, the most copies NATS keeps", bus.MaxReplicas)
	}
}

func TestParseStreamMaxBytesReadsAPositiveByteCount(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw  string
		want int64
	}{
		{"", 0},
		{" ", 0},
		{"1", 1},
		{"10737418240", 10 << 30},
		{" 4096 ", 4096},
	} {
		t.Run(fmt.Sprintf("%q", tc.raw), func(t *testing.T) {
			got, err := bus.ParseStreamMaxBytes(tc.raw)
			if err != nil || got != tc.want {
				t.Fatalf("ParseStreamMaxBytes(%q) = %d, %v; want %d", tc.raw, got, err, tc.want)
			}
		})
	}
}

func TestTheSettingsParsersRefuseACountOutside1To5AndAByteLimitThatIsNotPositive(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, value string }{
		{bus.ReplicasEnvVar, "0"},
		{bus.ReplicasEnvVar, "-1"},
		{bus.ReplicasEnvVar, "6"},
		{bus.ReplicasEnvVar, "x"},
		{bus.ReplicasEnvVar, "2.5"},
		{bus.StreamMaxBytesEnvVar, "0"},
		{bus.StreamMaxBytesEnvVar, "-5"},
		{bus.StreamMaxBytesEnvVar, "x"},
		{bus.StreamMaxBytesEnvVar, "10GB"},
	} {
		t.Run(tc.name+"="+tc.value, func(t *testing.T) {
			var err error
			if tc.name == bus.ReplicasEnvVar {
				_, err = bus.ParseNATSReplicas(tc.value)
			} else {
				_, err = bus.ParseStreamMaxBytes(tc.value)
			}
			if want := fmt.Sprintf("invalid %s %q", tc.name, tc.value); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("error = %v, want a refusal naming %s and %q", err, tc.name, tc.value)
			}
		})
	}
}

func TestParseSessionMaxAgeReadsAPositiveDuration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw  string
		want time.Duration
	}{
		{"", 0},
		{" ", 0},
		{"90m", 90 * time.Minute},
		{" 2h ", 2 * time.Hour},
		{"5400s", 90 * time.Minute},
	} {
		t.Run(fmt.Sprintf("%q", tc.raw), func(t *testing.T) {
			got, err := bus.ParseSessionMaxAge(tc.raw)
			if err != nil || got != tc.want {
				t.Fatalf("ParseSessionMaxAge(%q) = %s, %v; want %s", tc.raw, got, err, tc.want)
			}
		})
	}
}

func TestParseSessionMaxAgeRefusesAnAgeThatIsNotAPositiveDuration(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"0", "0s", "-1m", "90", "x", "1 hour"} {
		t.Run(value, func(t *testing.T) {
			_, err := bus.ParseSessionMaxAge(value)
			if want := fmt.Sprintf("invalid %s %q", bus.SessionMaxAgeEnvVar, value); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("error = %v, want a refusal naming %s and %q", err, bus.SessionMaxAgeEnvVar, value)
			}
		})
	}
}

// A sender budget's refill time is its burst over its rate, rounded up to whole seconds and at least
// 1, and 0 with no rate. No burst whose refill time is above 1,000,000,000 seconds has one, those
// among them whose refill time passes an int64 of seconds.
func TestSenderRefillTimeIsAtMostABillionSeconds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		perMinute, burst int
		want             time.Duration
		ok               bool
	}{
		{0, 0, 0, true},
		{120, 1, time.Second, true},
		{7, 2, 18 * time.Second, true},
		{2001, 2001, time.Minute, true},
		{4, 66_666_666, 999_999_990 * time.Second, true},
		{4, 66_666_667, 0, false},
		{3, 50_000_000, 1_000_000_000 * time.Second, true},
		{3, 50_000_001, 0, false},
		{bus.MaxSenderMessagesPerMinute, 1_000_000_000_000, 1_000_000_000 * time.Second, true},
		{bus.MaxSenderMessagesPerMinute, 1_000_000_000_001, 0, false},
		{1, math.MaxInt64/60 + 1, 0, false},
		{1, math.MaxInt64, 0, false},
	} {
		if got, ok := bus.SenderRefillTime(tc.perMinute, tc.burst); got != tc.want || ok != tc.ok {
			t.Errorf("SenderRefillTime(%d, %d) = %s, %t; want %s, %t", tc.perMinute, tc.burst, got, ok, tc.want, tc.ok)
		}
	}
}
