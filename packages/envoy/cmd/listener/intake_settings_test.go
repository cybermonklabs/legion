package main

import (
	"strings"
	"testing"
)

func TestIntakeReaderSettingsAllowTheDirectWebhookPathWithoutAQueue(t *testing.T) {
	t.Parallel()
	cfg, err := readIntakeSettings(func(string) string { return "" })
	if err != nil || cfg.enabled() {
		t.Fatalf("with no queue addresses, enabled = %t, error = %v", cfg.enabled(), err)
	}
}

func TestIntakeReaderSettingsRequireTheFailedQueueAndBoundBothLanes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		badSetting string
		badValue   string
	}{
		{"failed queue unset", "ENVOY_INTAKE_FAILED", ""},
		{"CI address is not a queue", "ENVOY_INTAKE_READ_CI", "nats://queue.internal.example"},
		{"no bound for other events", "ENVOY_INTAKE_IN_HAND_OTHER", "-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{
				"ENVOY_INTAKE_READ_CI":    "pubsub://test-project/ci",
				"ENVOY_INTAKE_READ_OTHER": "pubsub://test-project/other",
				"ENVOY_INTAKE_FAILED":     "pubsub://test-project/failed",
			}
			env[tc.badSetting] = tc.badValue
			if _, err := readIntakeSettings(func(name string) string { return env[name] }); err == nil || !strings.Contains(err.Error(), tc.badSetting) {
				t.Fatalf("malformed %s: got %v", tc.badSetting, err)
			}
		})
	}
}

func TestIntakeReaderSettingsKeepTheWorkSubscriptionRegion(t *testing.T) {
	t.Parallel()
	env := map[string]string{
		"ENVOY_INTAKE_READ_CI":       "pubsub://test-project/ci",
		"ENVOY_INTAKE_READ_OTHER":    "pubsub://test-project/other",
		"ENVOY_INTAKE_FAILED":        "pubsub://test-project/failed",
		"ENVOY_INTAKE_PUBSUB_REGION": "us-west1",
	}
	cfg, err := readIntakeSettings(func(name string) string { return env[name] })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.pubSubRegion != "us-west1" || cfg.ci != "pubsub://test-project/ci" || cfg.other != "pubsub://test-project/other" {
		t.Fatalf("work subscriptions or their region changed during parsing: %+v", cfg)
	}
}

func TestIntakeReaderSettingsKeepTheSmallListenerDefaultForPubSub(t *testing.T) {
	t.Parallel()
	env := map[string]string{
		"ENVOY_INTAKE_READ_CI":    "pubsub://test-project/ci",
		"ENVOY_INTAKE_READ_OTHER": "pubsub://test-project/other",
		"ENVOY_INTAKE_FAILED":     "pubsub://test-project/failed",
	}
	cfg, err := readIntakeSettings(func(name string) string { return env[name] })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ciInHand != 8 || cfg.otherInHand != 4 {
		t.Fatalf("default in-hand limits are CI=%d other=%d, want 8 and 4", cfg.ciInHand, cfg.otherInHand)
	}
}
