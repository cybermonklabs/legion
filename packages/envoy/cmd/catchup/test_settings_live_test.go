//go:build natslive

package main

import (
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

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
	for _, setting := range []string{TestTimeDivisorEnv + "=0", TestTimeDivisorEnv + "=1.5", TestClockOffsetEnv + "=10", TestSlotRateEnv + "=0", TestSlotRateEnv + "=-1", TestSlotRateEnv + "=+Inf", TestSlotRateEnv + "=2.5", TestSlotRateEnv + "=3", TestCopyTTLEnv + "=10", TestCopyTTLEnv + "=0s", TestCopyTTLEnv + "=-1m", TestCopyTTLEnv + "=72h0m1s", TestHistoryEnv + "=legacy", TestServedRefusalFileEnv + "=", TestServedRefusalFileEnv + "=" + filepath.Join(t.TempDir(), "missing")} {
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

func TestOnlyTheNatsliveBuildReadsTheTestSettings(t *testing.T) {
	plain := cmdtest.Build(t, name)
	tagged := cmdtest.Build(t, name, "natslive")
	for _, setting := range []string{TestTimeDivisorEnv, TestClockOffsetEnv, TestSlotRateEnv, TestCopyTTLEnv, TestHistoryEnv, TestServedRefusalFileEnv, testRefundLogHoldEnv} {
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

func TestTheNatsliveRefundLogHoldRefusesMalformedSettingsByName(t *testing.T) {
	cid := strings.Repeat("a", 64)
	for _, raw := range []string{
		"", "never", cid, "@127.0.0.1:1234", "not-a-context@127.0.0.1:1234",
		cid + "@localhost:1234", cid + "@0.0.0.0:1234", cid + "@127.0.0.1",
		cid + "@127.0.0.1:0", cid + "@127.0.0.1:-1", cid + "@127.0.0.1:+1234",
		cid + "@127.0.0.1:65536", cid + "@127.0.0.1:never", cid + "@127.0.0.1:1234@127.0.0.1:5678",
	} {
		t.Run(raw, func(t *testing.T) {
			config := catchup.Config{Logger: slog.New(slog.DiscardHandler)}
			err := readTestSettings([]string{testRefundLogHoldEnv + "=" + raw}, &config)
			if err == nil || !strings.Contains(err.Error(), testRefundLogHoldEnv) {
				t.Errorf("%s=%q answered %v, want a refusal naming %s", testRefundLogHoldEnv, raw, err, testRefundLogHoldEnv)
			}
		})
	}
}

func TestTheRefundLogHoldPreservesJSONAttributesAndMatchesOnlyTheDroppedContext(t *testing.T) {
	for _, wrong := range []string{"", "context", "kind", "message", "group", "overridden", "inline", "nonstring", "grouped-only"} {
		t.Run("mismatch="+wrong, func(t *testing.T) {
			hold := newRefundLogHandshake(t)
			var actual, expected cmdtest.LockedBuffer
			cid := strings.Repeat("a", 64)
			settings := []string{testRefundLogHoldEnv + "=" + cid + "@" + hold.listener.Addr().String()}
			options := &slog.HandlerOptions{Level: slog.LevelWarn}
			config := catchup.Config{Logger: slog.New(slog.NewJSONHandler(&actual, options))}
			if err := readTestSettings(settings, &config); err != nil {
				t.Fatal(err)
			}
			prefix := actual.Len()
			wrapped := config.Logger.Handler()
			plain := slog.Handler(slog.NewJSONHandler(&expected, options))
			attrs := []slog.Attr{slog.String("ctx", cid), slog.String("kind", "refund_dropped"), slog.Group("detail", slog.Int("charge", 7))}
			if wrong == "inline" {
				attrs = []slog.Attr{slog.Group("", slog.String("ctx", cid), slog.String("kind", "refund_dropped")), slog.Group("kind", slog.Group("empty"))}
			}
			if wrong == "grouped-only" {
				attrs = []slog.Attr{slog.Group("nested", slog.String("ctx", cid), slog.String("kind", "refund_dropped"))}
			}
			wrapped, plain = wrapped.WithAttrs(attrs), plain.WithAttrs(attrs)
			wrapped, plain = wrapped.WithGroup(""), plain.WithGroup("")
			if wrong == "group" {
				wrapped, plain = wrapped.WithGroup("nested"), plain.WithGroup("nested")
			}
			message := "budget refund lost"
			if wrong == "message" {
				message = "another message"
			}
			record := slog.NewRecord(time.Unix(1, 0), slog.LevelError, message, 0)
			record.AddAttrs(slog.String("sid", drainSession), slog.Int64("charge", 7), slog.String("nonce", ""))
			switch wrong {
			case "context":
				record.AddAttrs(slog.String("ctx", strings.Repeat("b", 64)))
			case "kind":
				record.AddAttrs(slog.String("kind", "refund_unknown"))
			case "nonstring":
				record.AddAttrs(slog.Int("ctx", 7))
			case "group":
				wrapped, plain = wrapped.WithAttrs([]slog.Attr{slog.String("ctx", "nested")}), plain.WithAttrs([]slog.Attr{slog.String("ctx", "nested")})
			case "overridden":
				wrapped, plain = wrapped.WithAttrs([]slog.Attr{slog.String("ctx", "not-the-held-context")}), plain.WithAttrs([]slog.Attr{slog.String("ctx", "not-the-held-context")})
			}
			if wrapped.Enabled(t.Context(), slog.LevelInfo) || !wrapped.Enabled(t.Context(), slog.LevelWarn) {
				t.Error("the wrapper changed the JSON handler's warning threshold")
			}
			if err := plain.Handle(t.Context(), record); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- wrapped.Handle(t.Context(), record) }()
			timer := time.NewTimer(exitMargin)
			defer timer.Stop()
			matches := wrong == "" || wrong == "group" || wrong == "inline"
			if matches {
				select {
				case <-hold.accepted:
					if hold.err != nil {
						t.Fatal(hold.err)
					}
				case err := <-done:
					t.Fatalf("matching handler returned before release: %v", err)
				case <-timer.C:
					t.Fatal("matching handler did not reach the handshake")
				}
				if got := actual.String()[prefix:]; got != expected.String() {
					t.Errorf("JSON before hold = %s, want %s", got, expected.String())
				}
				select {
				case err := <-done:
					t.Fatalf("matching handler returned while held: %v", err)
				default:
				}
				hold.release()
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-timer.C:
				t.Fatal("handler did not return")
			}
			if got := actual.String()[prefix:]; got != expected.String() {
				t.Errorf("JSON = %s, want %s", got, expected.String())
			}
			if !matches {
				select {
				case <-hold.accepted:
					t.Error("a nonmatching record activated the hold")
				default:
				}
			}
		})
	}
}
