package main

import (
	"strconv"
	"testing"
	"time"
)

func TestGhCallerDeadlineIsALaterTimeInUnixMilliseconds(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	ahead := now.Add(8 * time.Second)
	at := func(when time.Time) string { return strconv.FormatInt(when.UnixMilli(), 10) }
	for _, tc := range []struct {
		name string
		env  map[string]string
		want time.Time
	}{
		{name: "unset", env: map[string]string{}},
		{name: "empty", env: map[string]string{ghDeadlineVar: ""}},
		{name: "a word", env: map[string]string{ghDeadlineVar: "abc"}},
		{name: "a negative number", env: map[string]string{ghDeadlineVar: "-1"}},
		{name: "a time a second past", env: map[string]string{ghDeadlineVar: at(now.Add(-time.Second))}},
		{name: "now itself", env: map[string]string{ghDeadlineVar: at(now)}},
		{name: "8 s ahead", env: map[string]string{ghDeadlineVar: at(ahead)}, want: ahead},
		{name: "8 s ahead after a space", env: map[string]string{ghDeadlineVar: " " + at(ahead)}},
		{name: "8 s ahead before a space", env: map[string]string{ghDeadlineVar: at(ahead) + " "}},
		{name: "8 s ahead with a plus sign", env: map[string]string{ghDeadlineVar: "+" + at(ahead)}},
		{name: "a count past int64", env: map[string]string{ghDeadlineVar: "99999999999999999999"}},
	} {
		got, ok := ghCallerDeadline(tc.env, now)
		if ok != !tc.want.IsZero() || !got.Equal(tc.want) {
			t.Errorf("ghCallerDeadline(%s) = %s, %t; want %s, %t", tc.name, got, ok, tc.want, !tc.want.IsZero())
		}
	}
}
