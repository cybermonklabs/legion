package main

import (
	"context"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/programbound"
)

const (
	testDeadlineEnv = "LEGION_CMD_TEST_DEADLINE"
	testSpanEnv     = "LEGION_CMD_TEST_SPAN"
	testReserveEnv  = "LEGION_CMD_TEST_RESERVE"
)

var productBoundsEnv = testDeadlineEnv + "=" + (time.Time{}).Format(time.RFC3339Nano)

func boundByTheDeadline(deadline time.Time, span, reserve time.Duration) error {
	programbound.SetDeadline(deadline, span, reserve)
	if err := os.Setenv(testDeadlineEnv, deadline.Format(time.RFC3339Nano)); err != nil {
		return err
	}
	if err := os.Setenv(testSpanEnv, span.String()); err != nil {
		return err
	}
	return os.Setenv(testReserveEnv, reserve.String())
}

func boundByTheEnvironment() error {
	deadline, span, reserve, named, err := namedTestBound()
	if err != nil || !named {
		return err
	}
	return boundByTheDeadline(deadline, span, reserve)
}

func namedTestBound() (time.Time, time.Duration, time.Duration, bool, error) {
	named, ok := os.LookupEnv(testDeadlineEnv)
	if !ok {
		return time.Time{}, 0, 0, false, nil
	}
	deadline, err := time.Parse(time.RFC3339Nano, named)
	if err != nil {
		return time.Time{}, 0, 0, false, fmt.Errorf("%s=%q is no RFC 3339 time: %w", testDeadlineEnv, named, err)
	}
	if deadline.IsZero() {
		return time.Time{}, 0, 0, false, nil
	}
	spanText, ok := os.LookupEnv(testSpanEnv)
	if !ok {
		return time.Time{}, 0, 0, false, fmt.Errorf("%s=%q names a deadline and %s names no span beside it", testDeadlineEnv, named, testSpanEnv)
	}
	span, err := time.ParseDuration(spanText)
	if err != nil || span <= 0 {
		return time.Time{}, 0, 0, false, fmt.Errorf("%s=%q beside %s=%q is no positive duration", testSpanEnv, spanText, testDeadlineEnv, named)
	}
	reserveText, ok := os.LookupEnv(testReserveEnv)
	if !ok {
		return time.Time{}, 0, 0, false, fmt.Errorf("%s=%q names a deadline and %s names no reserve beside it", testDeadlineEnv, named, testReserveEnv)
	}
	reserve, err := time.ParseDuration(reserveText)
	if err != nil || reserve < 0 {
		return time.Time{}, 0, 0, false, fmt.Errorf("%s=%q beside %s=%q is no nonnegative duration", testReserveEnv, reserveText, testDeadlineEnv, named)
	}
	return deadline, span, reserve, true, nil
}

func standInContext() (context.Context, context.CancelFunc, error) {
	deadline, span, reserve, named, err := namedTestBound()
	if err != nil {
		return nil, nil, err
	}
	if !named {
		ctx, cancel := context.WithCancel(context.Background())
		return ctx, cancel, nil
	}
	end := deadline.Add(-reserve)
	if within := time.Now().Add(span); within.Before(end) {
		end = within
	}
	ctx, cancel := context.WithDeadline(context.Background(), end)
	return ctx, cancel, nil
}

func legionCopyEnviron() []string {
	environ := []string{"GORACE=" + copyGORACE}
	for _, name := range []string{testDeadlineEnv, testSpanEnv, testReserveEnv} {
		if value, ok := os.LookupEnv(name); ok {
			environ = append(environ, name+"="+value)
		}
	}
	return environ
}

func TestANamedDeadlineTakesTheSpanAndReserveNamedBesideIt(t *testing.T) {
	t.Setenv(testDeadlineEnv, time.Now().Add(time.Hour).Format(time.RFC3339Nano))
	t.Setenv(testSpanEnv, "2m")
	const reserve = 17 * time.Second
	t.Setenv(testReserveEnv, reserve.String())
	if copied := legionCopyEnviron(); !slices.Contains(copied, testReserveEnv+"="+reserve.String()) {
		t.Errorf("legionCopyEnviron = %q, want the named reserve %s", copied, reserve)
	}
	began := time.Now()
	spanFirst, cancel, err := standInContext()
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	if end, ok := spanFirst.Deadline(); !ok || end.Before(began.Add(2*time.Minute)) || end.After(time.Now().Add(2*time.Minute)) {
		t.Errorf("standInContext under a deadline 1h away and a span of 2m ends at %s (%t), want 2m from its start at %s", end, ok, began)
	}

	near := time.Now().Add(10 * time.Minute)
	t.Setenv(testDeadlineEnv, near.Format(time.RFC3339Nano))
	t.Setenv(testSpanEnv, "1h")
	deadlineFirst, cancel, err := standInContext()
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	if end, ok := deadlineFirst.Deadline(); !ok || !end.Equal(near.Add(-reserve)) {
		t.Errorf("standInContext under a deadline 10m away and a span of 1h ends at %s (%t), want %s, the deadline less %s", end, ok, near.Add(-reserve), reserve)
	}

	for _, span := range []string{"", "0s", "-1s", "soon"} {
		if span == "" {
			if err := os.Unsetenv(testSpanEnv); err != nil {
				t.Fatal(err)
			}
		} else {
			t.Setenv(testSpanEnv, span)
		}
		if deadline, got, spare, named, err := namedTestBound(); err == nil {
			t.Errorf("namedTestBound with a deadline and the span %q = %s, %s, %s, %t, want an error", span, deadline, got, spare, named)
		}
	}

	t.Setenv(testSpanEnv, "1h")
	for _, row := range []struct {
		text  string
		unset bool
	}{
		{unset: true},
		{text: ""},
		{text: "-1s"},
		{text: "soon"},
	} {
		t.Setenv(testReserveEnv, row.text)
		if row.unset {
			if err := os.Unsetenv(testReserveEnv); err != nil {
				t.Fatal(err)
			}
		}
		if deadline, got, spare, named, err := namedTestBound(); err == nil {
			t.Errorf("namedTestBound with a deadline and the reserve %q (unset %t) = %s, %s, %s, %t, want an error",
				row.text, row.unset, deadline, got, spare, named)
		}
	}

	t.Setenv(testReserveEnv, "0s")
	noReserve, cancel, err := standInContext()
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	if end, ok := noReserve.Deadline(); !ok || !end.Equal(near) {
		t.Errorf("standInContext with no reserve ends at %s (%t), want the named deadline %s", end, ok, near)
	}
}
