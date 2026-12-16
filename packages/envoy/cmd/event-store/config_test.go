package main

import (
	"testing"
	"time"
)

// EVENTSTORE_HISTORY_BEFORE: empty declares nothing; a valid value reaches the configuration with
// its creation time to the nanosecond and its sequence; every other value is an error, so a store
// with a mistyped declaration does not start. Equal instants written in other time zones are one
// creation time; times a nanosecond apart are two.
func TestTheHistoryDeclarationIsParsedOrRefused(t *testing.T) {
	created := time.Date(2026, 12, 16, 8, 30, 1, 123456789, time.UTC)
	for _, row := range []struct {
		value   string
		want    *time.Time
		seq     uint64
		invalid bool
	}{
		{value: ""},
		{value: "2026-12-16T08:30:01.123456789Z/6", want: &created, seq: 6},
		{value: "2026-12-16T09:30:01.123456789+01:00/6", want: &created, seq: 6},
		{value: "2026-12-16T08:30:01.123456789Z/18446744073709551615", want: &created, seq: 18446744073709551615},
		{value: "2026-12-16T08:30:01.123456789Z", invalid: true},
		{value: "2026-12-16T08:30:01.123456789Z/", invalid: true},
		{value: "/6", invalid: true},
		{value: "2026-12-16 08:30:01Z/6", invalid: true},
		{value: "2026-12-16T08:30:01.123456789Z/0", invalid: true},
		{value: "2026-12-16T08:30:01.123456789Z/-1", invalid: true},
		{value: "2026-12-16T08:30:01.123456789Z/18446744073709551616", invalid: true},
		{value: "2026-12-16T08:30:01.123456789Z/6x", invalid: true},
		{value: "2026-12-16T08:30:01.123456789Zjunk/6", invalid: true},
	} {
		got, err := parseHistoryBefore(row.value)
		switch {
		case row.invalid:
			if err == nil {
				t.Errorf("%q: parsed as %+v, want an error", row.value, got)
			}
		case err != nil:
			t.Errorf("%q: %v", row.value, err)
		case row.want == nil && got != nil:
			t.Errorf("%q: declared %+v, want none", row.value, got)
		case row.want != nil && (got == nil || !got.Created.Equal(*row.want) || got.Seq != row.seq):
			t.Errorf("%q: declared %+v, want %s/%d", row.value, got, row.want.Format(time.RFC3339Nano), row.seq)
		}
	}
	got, err := parseHistoryBefore("2026-12-16T08:30:01.123456788Z/6")
	if err != nil || got.Created.Equal(created) {
		t.Fatalf("a creation time a nanosecond earlier parsed as %+v (%v), want a different instant", got, err)
	}
}

// The store's configuration names the environment variable its declaration came from, so a
// refused declaration's log tells an operator which setting to change.
func TestTheStoreNamesItsHistorySetting(t *testing.T) {
	t.Setenv(historyBeforeEnv, "2026-12-16T08:30:01.123456789Z/6")
	c, err := config()
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	if c.HistoryBefore == nil || c.HistoryBeforeSource != historyBeforeEnv {
		t.Fatalf("the declaration %v came from %q, want %q", c.HistoryBefore, c.HistoryBeforeSource, historyBeforeEnv)
	}
}
