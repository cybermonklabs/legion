package main

import (
	"strings"
	"testing"
	"time"
)

type intakeTestEnv map[string]string

func (env intakeTestEnv) lookup(name string) (string, bool) {
	value, set := env[name]
	return value, set
}

func TestIntakeReaderSettingsAllowTheDirectWebhookPathWithoutAQueue(t *testing.T) {
	t.Parallel()
	cfg, err := readIntakeSettings(intakeTestEnv{}.lookup)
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
			env := intakeTestEnv{
				"ENVOY_INTAKE_READ_CI":    "pubsub://test-project/ci",
				"ENVOY_INTAKE_READ_OTHER": "pubsub://test-project/other",
				"ENVOY_INTAKE_FAILED":     "pubsub://test-project/failed",
			}
			env[tc.badSetting] = tc.badValue
			if _, err := readIntakeSettings(env.lookup); err == nil || !strings.Contains(err.Error(), tc.badSetting) {
				t.Fatalf("malformed %s: got %v", tc.badSetting, err)
			}
		})
	}
}

func TestIntakeReaderSettingsKeepTheWorkSubscriptionRegion(t *testing.T) {
	t.Parallel()
	env := intakeTestEnv{
		"ENVOY_INTAKE_READ_CI":       "pubsub://test-project/ci",
		"ENVOY_INTAKE_READ_OTHER":    "pubsub://test-project/other",
		"ENVOY_INTAKE_FAILED":        "pubsub://test-project/failed",
		"ENVOY_INTAKE_PUBSUB_REGION": "us-west1",
	}
	cfg, err := readIntakeSettings(env.lookup)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.pubSubRegion != "us-west1" || cfg.ci != "pubsub://test-project/ci" || cfg.other != "pubsub://test-project/other" {
		t.Fatalf("work subscriptions or their region changed during parsing: %+v", cfg)
	}
}

func TestIntakeReaderSettingsKeepTheSameDefaultsAcrossProviders(t *testing.T) {
	t.Parallel()
	settingsFor := func(prefix string) intakeSettings {
		t.Helper()
		env := intakeTestEnv{
			intakeReadCI:    prefix + "/ci",
			intakeReadOther: prefix + "/other",
			intakeFailed:    prefix + "/failed",
		}
		cfg, err := readIntakeSettings(env.lookup)
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	pubsub := settingsFor("pubsub://test-project")
	sqs := settingsFor("https://sqs.us-west-2.amazonaws.com/123456789012")
	if pubsub.ciInHand != sqs.ciInHand || pubsub.otherInHand != sqs.otherInHand {
		t.Fatalf("default in-hand limits: Pub/Sub CI=%d other=%d, SQS CI=%d other=%d",
			pubsub.ciInHand, pubsub.otherInHand, sqs.ciInHand, sqs.otherInHand)
	}
}

func TestIntakeReaderSettingsFailureLimit(t *testing.T) {
	t.Parallel()
	const setting = "ENVOY_INTAKE_FAILURE_LIMIT"
	for _, tc := range []struct {
		name  string
		value string
		want  time.Duration
	}{
		{name: "unset", want: 12 * time.Hour},
		{name: "custom", value: "90m", want: 90 * time.Minute},
		{name: "zero", value: "0s"},
		{name: "negative", value: "-1s"},
		{name: "malformed", value: "90 minutes"},
		{name: "empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := intakeTestEnv{
				intakeReadCI:    "pubsub://test-project/ci",
				intakeReadOther: "pubsub://test-project/other",
				intakeFailed:    "pubsub://test-project/failed",
			}
			if tc.name != "unset" {
				env[setting] = tc.value
			}
			cfg, err := readIntakeSettings(env.lookup)
			if tc.want == 0 {
				if err == nil || !strings.Contains(err.Error(), setting) {
					t.Fatalf("expected a startup error naming %s for %q, got %v", setting, tc.value, err)
				}
				return
			}
			if err != nil || cfg.failureLimit != tc.want {
				t.Fatalf("failure limit = %s, error = %v, want %s", cfg.failureLimit, err, tc.want)
			}
		})
	}
}
