//go:build natslive

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// TestTimeDivisorEnv names n, a whole number of at least 1, by which a build with the tag natslive
// divides request_time, landing_wait and the drain limit that its settings give it, and the two
// durations its start rule holds them to beside those settings: the stored read's 30-second wait
// bound (catchup.SetStoredReadWaitBound) and the 5 seconds the drain limit keeps past request_time
// (catchup.SetDrainPastRequestTime). Each rule among the five that the settings meet holds at the
// divided values too, so a test of the built program drains in an n-th of the settings' time. A
// build without the tag has no such variable.
const TestTimeDivisorEnv = "ENVOY_CATCHUP_TEST_TIME_DIVISOR"

// TestClockOffsetEnv names a Go duration that a build with the tag natslive adds to its service's
// clock (catchup.Config.Now), as a test of the service in its own process moves Config.Now, so a
// test of the built program ages what the service judges by that clock, such as fan-out's
// readiness entry, with no wait. A build without the tag has no such variable.
const TestClockOffsetEnv = "ENVOY_CATCHUP_TEST_CLOCK_OFFSET"

// TestSlotRateEnv names a rate above 0 at which a build with the tag natslive runs the monotonic
// clock of its rate slots against the process's (catchup.SetSlotClock), so a test of the built
// program covers its first slot in a rate-th of R3's waits. The 2-second bound on the answer of a
// slot's read or write runs on the process's clock and stays below the 5-second renewal period only
// at a rate below 2.5 (catchup.SlotClockRateBound), so the build refuses a rate of that or more. A
// build without the tag has no such variable.
const TestSlotRateEnv = "ENVOY_CATCHUP_TEST_SLOT_RATE"

// TestCopyTTLEnv names the TTL, a Go duration above 0 and at most native.FanoutCopyTTL, that a
// build with the tag natslive takes session copies to live (catchup.SetCopyTTL), so the program runs
// beside a fan-out whose copies expire within a test. A build without the tag has no such variable.
const TestCopyTTLEnv = "ENVOY_CATCHUP_TEST_COPY_TTL"

// TestHistoryEnv, set to historyNative, has a build with the tag natslive read every session as one
// created native, in place of the program's unboundHistory, so a test of the built program has it
// serve a session's operations. A build without the tag has no such variable.
const TestHistoryEnv = "ENVOY_CATCHUP_TEST_HISTORY"

// historyNative is the one value of TestHistoryEnv.
const historyNative = "native"

// TestServedRefusalFileEnv names a file that must exist when a build with the tag natslive starts.
// While the file exists, the build refuses its stores of the served marker and no other write
// (catchup.SetServedRefusal). A test removes the file once it has read what the program stored,
// where a set number of refusals could end before that read. A build without the tag has no such
// variable.
const TestServedRefusalFileEnv = "ENVOY_CATCHUP_TEST_SERVED_REFUSAL_FILE"

const testRefundLogHoldEnv = "ENVOY_CATCHUP_TEST_REFUND_LOG_HOLD"

func init() { testSettings = readTestSettings }

func readTestSettings(environ []string, config *catchup.Config) error {
	var applied []any
	if raw, ok := lastSetting(environ, TestTimeDivisorEnv); ok {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			return fmt.Errorf("invalid %s %q: want a whole number of at least 1", TestTimeDivisorEnv, raw)
		}
		past, err := drainPastRequestTime()
		if err != nil {
			return err
		}
		divisor := time.Duration(n)
		config.Settings.RequestTime /= divisor
		config.Settings.LandingWait /= divisor
		config.Settings.DrainLimit /= divisor
		catchup.SetStoredReadWaitBound(config, time.Duration(native.StoredReadMaxWaitMs)*time.Millisecond/divisor)
		catchup.SetDrainPastRequestTime(config, past/divisor)
		applied = append(applied, TestTimeDivisorEnv, n)
	}
	if raw, ok := lastSetting(environ, TestClockOffsetEnv); ok {
		offset, err := time.ParseDuration(raw)
		if err != nil {
			return fmt.Errorf("invalid %s %q: want a Go duration such as 10m2s", TestClockOffsetEnv, raw)
		}
		config.Now = func() time.Time { return time.Now().Add(offset) }
		applied = append(applied, TestClockOffsetEnv, offset.String())
	}
	if raw, ok := lastSetting(environ, TestSlotRateEnv); ok {
		rate, err := strconv.ParseFloat(raw, 64)
		if err != nil || !(rate > 0) || math.IsInf(rate, 0) {
			return fmt.Errorf("invalid %s %q: want a rate above 0", TestSlotRateEnv, raw)
		}
		if bound := catchup.SlotClockRateBound(); rate >= bound {
			return fmt.Errorf("invalid %s %q: want a rate below %g, so a slot's answer bound ends before its next renewal", TestSlotRateEnv, raw, bound)
		}
		catchup.SetSlotClock(config, slotClock{start: time.Now(), rate: rate})
		applied = append(applied, TestSlotRateEnv, rate)
	}
	if raw, ok := lastSetting(environ, TestCopyTTLEnv); ok {
		longest, err := time.ParseDuration(native.FanoutCopyTTL)
		if err != nil {
			return fmt.Errorf("native.FanoutCopyTTL %q: %w", native.FanoutCopyTTL, err)
		}
		ttl, err := time.ParseDuration(raw)
		if err != nil || ttl <= 0 || ttl > longest {
			return fmt.Errorf("invalid %s %q: want a Go duration above 0 and at most %s", TestCopyTTLEnv, raw, native.FanoutCopyTTL)
		}
		catchup.SetCopyTTL(config, ttl)
		applied = append(applied, TestCopyTTLEnv, ttl.String())
	}
	if raw, ok := lastSetting(environ, TestHistoryEnv); ok {
		if raw != historyNative {
			return fmt.Errorf("invalid %s %q: want %s", TestHistoryEnv, raw, historyNative)
		}
		config.ProfileHistory = nativeHistory{}
		applied = append(applied, TestHistoryEnv, raw)
	}
	if raw, ok := lastSetting(environ, TestServedRefusalFileEnv); ok {
		if _, err := os.Stat(raw); err != nil {
			return fmt.Errorf("invalid %s %q: file must exist at startup: %w", TestServedRefusalFileEnv, raw, err)
		}
		refused := fmt.Errorf("served marker write refused while %s exists", raw)
		catchup.SetServedRefusal(config, func() error {
			_, err := os.Stat(raw)
			if err == nil {
				return refused
			}
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("check %s %q: %w", TestServedRefusalFileEnv, raw, err)
		})
		applied = append(applied, TestServedRefusalFileEnv, raw)
	}
	if raw, ok := lastSetting(environ, testRefundLogHoldEnv); ok {
		cid, address, found := strings.Cut(raw, "@")
		host, port, err := net.SplitHostPort(address)
		number, portErr := strconv.ParseUint(port, 10, 16)
		if !found || !native.ValidContextID(cid) || err != nil || host != "127.0.0.1" || portErr != nil || number == 0 {
			return fmt.Errorf("invalid %s %q: want <context id>@127.0.0.1:<port> with a port from 1 to 65535", testRefundLogHoldEnv, raw)
		}
		address = net.JoinHostPort(host, strconv.FormatUint(number, 10))
		config.Logger = slog.New(refundLogHoldHandler{next: config.Logger.Handler(), hold: &refundLogHold{context: cid, address: address}})
		applied = append(applied, testRefundLogHoldEnv, raw)
	}
	if applied != nil {
		config.Logger.Warn("catch-up test build: settings from its environment", applied...)
	}
	return nil
}

// nativeHistory answers every session as one created native: no transition, and a native baseline.
type nativeHistory struct{}

func (nativeHistory) ReadProfile(context.Context, string) (catchup.ProfileReading, error) {
	return catchup.ProfileReading{Head: "verified-head-of-the-test-build", Baseline: catchup.Profile{Name: catchup.ProfileNative, Version: "1"}}, nil
}

func lastSetting(environ []string, name string) (string, bool) {
	for i := len(environ) - 1; i >= 0; i-- {
		if value, ok := strings.CutPrefix(environ[i], name+"="); ok {
			return value, true
		}
	}
	return "", false
}

func drainPastRequestTime() (time.Duration, error) {
	defaults := map[string]time.Duration{}
	for _, row := range catchup.Settings() {
		if row.Name == catchup.DrainLimitSetting || row.Name == catchup.RequestTimeSetting {
			d, err := time.ParseDuration(row.Default)
			if err != nil {
				return 0, fmt.Errorf("the default of %s, %q: %w", row.Name, row.Default, err)
			}
			defaults[row.Name] = d
		}
	}
	return defaults[catchup.DrainLimitSetting] - defaults[catchup.RequestTimeSetting], nil
}

type slotClock struct {
	start time.Time
	rate  float64
}

func (c slotClock) Now() time.Duration {
	return time.Duration(float64(time.Since(c.start)) * c.rate)
}

func (c slotClock) After(d time.Duration) <-chan struct{} {
	ch := make(chan struct{})
	time.AfterFunc(time.Duration(float64(d)/c.rate), func() { close(ch) })
	return ch
}

type refundLogHold struct {
	context string
	address string
	once    sync.Once
	err     error
}

func (hold *refundLogHold) wait() error {
	hold.once.Do(func() {
		conn, err := net.DialTimeout("tcp4", hold.address, 2*time.Second)
		if err != nil {
			hold.err = err
			return
		}
		defer conn.Close()
		var reply [1]byte
		if _, err := conn.Read(reply[:]); !errors.Is(err, io.EOF) {
			hold.err = fmt.Errorf("refund log hold release: %v", err)
		}
	})
	return hold.err
}

type refundLogHoldHandler struct {
	next    slog.Handler
	hold    *refundLogHold
	context string
	kind    string
	grouped bool
}

func (h refundLogHoldHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h refundLogHoldHandler) Handle(ctx context.Context, record slog.Record) error {
	if record.Message == "budget refund lost" && !h.grouped {
		forwarded := slog.NewRecord(record.Time, record.Level, record.Message, record.PC)
		record.Attrs(func(attr slog.Attr) bool {
			attr = resolvedRefundLogAttr(attr)
			h.match(attr)
			forwarded.AddAttrs(attr)
			return true
		})
		record = forwarded
	}
	if err := h.next.Handle(ctx, record); err != nil {
		return err
	}
	if record.Message == "budget refund lost" && h.context == h.hold.context && h.kind == "refund_dropped" {
		return h.hold.wait()
	}
	return nil
}

func (h refundLogHoldHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if !h.grouped {
		resolved := make([]slog.Attr, len(attrs))
		for i, attr := range attrs {
			resolved[i] = resolvedRefundLogAttr(attr)
			h.match(resolved[i])
		}
		attrs = resolved
	}
	h.next = h.next.WithAttrs(attrs)
	return h
}

func (h refundLogHoldHandler) WithGroup(name string) slog.Handler {
	h.next = h.next.WithGroup(name)
	h.grouped = h.grouped || name != ""
	return h
}

func resolvedRefundLogAttr(attr slog.Attr) slog.Attr {
	attr.Value = attr.Value.Resolve()
	if attr.Value.Kind() == slog.KindGroup {
		group := attr.Value.Group()
		resolved := make([]slog.Attr, len(group))
		for i, child := range group {
			resolved[i] = resolvedRefundLogAttr(child)
		}
		attr.Value = slog.GroupValue(resolved...)
	}
	return attr
}

func (h *refundLogHoldHandler) match(attr slog.Attr) {
	if attr.Equal(slog.Attr{}) {
		return
	}
	if attr.Value.Kind() == slog.KindGroup {
		if attr.Key == "" {
			for _, child := range attr.Value.Group() {
				h.match(child)
			}
			return
		}
		if emptyRefundLogGroup(attr.Value.Group()) {
			return
		}
	}
	var value string
	if attr.Value.Kind() == slog.KindString {
		value = attr.Value.String()
	}
	switch attr.Key {
	case "ctx":
		h.context = value
	case "kind":
		h.kind = value
	}
}

func emptyRefundLogGroup(attrs []slog.Attr) bool {
	for _, attr := range attrs {
		if attr.Equal(slog.Attr{}) {
			continue
		}
		if attr.Value.Kind() != slog.KindGroup || !emptyRefundLogGroup(attr.Value.Group()) {
			return false
		}
	}
	return true
}
