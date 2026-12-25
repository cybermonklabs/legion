//go:build natslive

package main

import (
	"log/slog"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The natslive build divides request_time, landing_wait and the drain limit by
// ENVOY_CATCHUP_TEST_TIME_DIVISOR, and holds them at its start to the table's rules with the stored
// read's wait bound and the drain's margin past request_time divided alike: at the table's
// defaults and a divisor of 3, New takes the divided values, which it refuses under the program's
// own bound and margin. A value that is no whole number of at least 1, no Go duration, no rate above
// 0, no copy TTL above 0 and at most fan-out's or no history it knows is refused, naming its variable.
func TestTheTestBuildDividesRequestTimeLandingWaitAndTheDrainAlike(t *testing.T) {
	environ := environList(validSettings(t))
	values, err := catchup.ReadSettings(environ)
	if err != nil {
		t.Fatalf("the valid settings: %v", err)
	}
	quiet := slog.New(slog.DiscardHandler)
	config := serviceConfig(values, quiet)
	if err := readTestSettings(append(environ, TestTimeDivisorEnv+"=3"), &config); err != nil {
		t.Fatalf("%s=3: %v", TestTimeDivisorEnv, err)
	}
	divided := config.Settings
	if divided.RequestTime != values.RequestTime/3 || divided.LandingWait != values.LandingWait/3 || divided.DrainLimit != values.DrainLimit/3 {
		t.Errorf("%s=3 made request_time %s, landing_wait %s and the drain limit %s of %s, %s and %s, want each divided by 3",
			TestTimeDivisorEnv, divided.RequestTime, divided.LandingWait, divided.DrainLimit, values.RequestTime, values.LandingWait, values.DrainLimit)
	}
	if _, err := catchup.New(config); err != nil {
		t.Errorf("New refused the divided settings: %v", err)
	}
	if _, err := catchup.New(serviceConfig(divided, nil)); err == nil || !strings.Contains(err.Error(), catchup.RequestTimeSetting) {
		t.Errorf("New under the program's own wait bound answered %v for the divided settings, want a refusal naming %s", err, catchup.RequestTimeSetting)
	}
	for _, setting := range []string{TestTimeDivisorEnv + "=0", TestTimeDivisorEnv + "=1.5", TestClockOffsetEnv + "=10", TestSlotRateEnv + "=0", TestSlotRateEnv + "=-1", TestSlotRateEnv + "=+Inf", TestSlotRateEnv + "=2.5", TestSlotRateEnv + "=3", TestCopyTTLEnv + "=10", TestCopyTTLEnv + "=0s", TestCopyTTLEnv + "=-1m", TestCopyTTLEnv + "=72h0m1s", TestHistoryEnv + "=legacy"} {
		config := serviceConfig(values, quiet)
		name, _, _ := strings.Cut(setting, "=")
		if err := readTestSettings(append(environ, setting), &config); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s was answered %v, want a refusal naming %s", setting, err, name)
		}
	}
	config = serviceConfig(values, quiet)
	if err := readTestSettings(append(environ, TestSlotRateEnv+"="+slotRate), &config); err != nil {
		t.Errorf("%s=%s, the drain rows' rate, was refused: %v", TestSlotRateEnv, slotRate, err)
	}
	for _, ttl := range []string{"2m45s", native.FanoutCopyTTL} {
		config = serviceConfig(values, quiet)
		if err := readTestSettings(append(environ, TestCopyTTLEnv+"="+ttl), &config); err != nil {
			t.Errorf("%s=%s was refused: %v", TestCopyTTLEnv, ttl, err)
		}
	}
	config = serviceConfig(values, quiet)
	if err := readTestSettings(append(environ, TestClockOffsetEnv+"=10m2s"), &config); err != nil || config.Now == nil {
		t.Fatalf("%s=10m2s: %v, clock set %v", TestClockOffsetEnv, err, config.Now != nil)
	}
	if ahead := config.Now().Sub(time.Now()); ahead < 10*time.Minute || ahead > 10*time.Minute+2*time.Second {
		t.Errorf("%s=10m2s set a clock %s ahead, want 10m2s", TestClockOffsetEnv, ahead)
	}
}

// The program ships without the tag natslive, and a build without it has no code that reads
// ENVOY_CATCHUP_TEST_TIME_DIVISOR, ENVOY_CATCHUP_TEST_CLOCK_OFFSET, ENVOY_CATCHUP_TEST_SLOT_RATE,
// ENVOY_CATCHUP_TEST_COPY_TTL or ENVOY_CATCHUP_TEST_HISTORY: started with one of them set to a value
// the natslive build stops on at its start, exiting 2 with an error line that names the variable,
// the plain build boots, and /healthz answers 200.
func TestOnlyTheNatsliveBuildReadsTheTestSettings(t *testing.T) {
	plain := cmdtest.Build(t, name)
	tagged := cmdtest.Build(t, name, "natslive")
	for _, setting := range []string{TestTimeDivisorEnv, TestClockOffsetEnv, TestSlotRateEnv, TestCopyTTLEnv, TestHistoryEnv} {
		t.Run(setting, func(t *testing.T) {
			environ := validSettings(t)
			environ[setting] = "never"
			if code, logged := runProgram(t, tagged, environList(environ)); code != 2 || !errorNames(t, logged, setting) {
				t.Errorf("the natslive build with %s=never exited %d, logging:\n%s\nwant 2 with an error line naming %s", setting, code, logged, setting)
			}
			delete(environ, catchup.HealthPortSetting)
			booted := startProgram(t, plain, environList(environ))
			if code, health := booted.health(t, "/healthz"); code != http.StatusOK {
				t.Errorf("the plain build with %s=never answered /healthz %d %+v, logging:\n%s\nwant 200", setting, code, health, booted.Output.String())
			}
			booted.signal(t, syscall.SIGTERM)
			booted.exited(t, "its SIGTERM")
		})
	}
}
