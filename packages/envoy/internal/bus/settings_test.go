package bus_test

import (
	"fmt"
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

func TestParseListenerRoleReadsHostDispatchAndUnset(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw      string
		host     bool
		dispatch bool
	}{
		{"", false, false},
		{bus.ListenerRoleHost, true, false},
		{bus.ListenerRoleDispatch, false, true},
	} {
		t.Run(fmt.Sprintf("%q", tc.raw), func(t *testing.T) {
			got, err := bus.ParseListenerRole(tc.raw)
			if err != nil || string(got) != tc.raw || got.IsHost() != tc.host || got.IsDispatch() != tc.dispatch {
				t.Fatalf("ParseListenerRole(%q) = %q (host=%t dispatch=%t), %v; want %q (host=%t dispatch=%t)",
					tc.raw, got, got.IsHost(), got.IsDispatch(), err, tc.raw, tc.host, tc.dispatch)
			}
		})
	}
	for _, value := range []string{"Host", "Dispatch", "DISPATCH", " host", " dispatch", "dispatch\n", "hub", " "} {
		t.Run(fmt.Sprintf("invalid_%q", value), func(t *testing.T) {
			_, err := bus.ParseListenerRole(value)
			if err == nil || !strings.Contains(err.Error(), bus.ListenerRoleEnvVar) || !strings.Contains(err.Error(), fmt.Sprintf("%q", value)) ||
				!strings.Contains(err.Error(), bus.ListenerRoleHost) || !strings.Contains(err.Error(), bus.ListenerRoleDispatch) {
				t.Fatalf("ParseListenerRole(%q) error = %v; want refusal naming %s, %q, %s and %s",
					value, err, bus.ListenerRoleEnvVar, value, bus.ListenerRoleHost, bus.ListenerRoleDispatch)
			}
		})
	}
}

func TestParseRoleControlCutoverReadsTrueFalseAndUnset(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw  string
		want bool
	}{
		{"", false},
		{"false", false},
		{"true", true},
	} {
		t.Run(fmt.Sprintf("%q", tc.raw), func(t *testing.T) {
			got, err := bus.ParseRoleControlCutover(tc.raw)
			if err != nil || got != tc.want {
				t.Fatalf("ParseRoleControlCutover(%q) = %t, %v; want %t", tc.raw, got, err, tc.want)
			}
		})
	}
	for _, value := range []string{"TRUE", "FALSE", "1", "0", "on", "off", " true", "false\n", "yes"} {
		t.Run(fmt.Sprintf("invalid_%q", value), func(t *testing.T) {
			_, err := bus.ParseRoleControlCutover(value)
			if err == nil || !strings.Contains(err.Error(), bus.RoleControlCutoverEnvVar) || !strings.Contains(err.Error(), fmt.Sprintf("%q", value)) {
				t.Fatalf("ParseRoleControlCutover(%q) error = %v; want refusal naming %s and %q",
					value, err, bus.RoleControlCutoverEnvVar, value)
			}
		})
	}
}
