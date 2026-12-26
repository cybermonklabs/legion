package bus_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

func TestSenderBudgetSettingsParseCanonicalLimits(t *testing.T) {
	for _, row := range []struct {
		rate, burst         string
		perMinute, messages int
	}{
		{"", "", 0, 0},
		{" 0 ", "", 0, 0},
		{" 7 ", "", 7, 7},
		{"60000", " 2 ", 60000, 2},
		{"1", "2001", 1, 2001},
	} {
		lookup := func(key string) string {
			if key == bus.SenderMessagesPerMinuteEnvVar {
				return row.rate
			}
			return row.burst
		}
		rate, burst, err := bus.ParseSenderLimit(lookup)
		if err != nil || rate != row.perMinute || burst != row.messages {
			t.Errorf("ParseSenderLimit(%q,%q) = %d,%d,%v; want %d,%d", row.rate, row.burst, rate, burst, err, row.perMinute, row.messages)
		}
	}
	for _, row := range []struct {
		rate, burst, setting string
	}{
		{"", "1", bus.SenderMessageBurstEnvVar},
		{"0", "1", bus.SenderMessageBurstEnvVar},
		{"60001", "", bus.SenderMessagesPerMinuteEnvVar},
		{"-1", "", bus.SenderMessagesPerMinuteEnvVar},
		{"1.5", "", bus.SenderMessagesPerMinuteEnvVar},
		{"1", "0", bus.SenderMessageBurstEnvVar},
		{"1", "-1", bus.SenderMessageBurstEnvVar},
		{"1", "1.5", bus.SenderMessageBurstEnvVar},
	} {
		lookup := func(key string) string {
			if key == bus.SenderMessagesPerMinuteEnvVar {
				return row.rate
			}
			return row.burst
		}
		_, _, err := bus.ParseSenderLimit(lookup)
		if err == nil || !strings.Contains(err.Error(), row.setting) {
			t.Errorf("ParseSenderLimit(%q,%q) = %v; want refusal naming %s", row.rate, row.burst, err, row.setting)
		}
	}
}

func TestSenderBudgetRefillTimeRoundsUpAndRefusesOverflow(t *testing.T) {
	for _, row := range []struct {
		rate, burst int
		refill      time.Duration
		valid       bool
	}{
		{0, 0, 0, true},
		{7, 2, 18 * time.Second, true},
		{120, 1, time.Second, true},
		{4, 66666666, 999999990 * time.Second, true},
		{4, 66666667, 0, false},
	} {
		refill, valid := bus.SenderRefillTime(row.rate, row.burst)
		if refill != row.refill || valid != row.valid {
			t.Errorf("SenderRefillTime(%d,%d) = %v,%v; want %v,%v", row.rate, row.burst, refill, valid, row.refill, row.valid)
		}
	}
}
