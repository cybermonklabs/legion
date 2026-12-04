package main

import (
	"fmt"
	"math"
	"strings"
	"testing"
)

// integerSetting reads decimal ASCII digits alone, trimmed, within the bounds of the setting's row,
// and an empty value as unset, the row's default; every other value is refused in one form,
// NAME="<value>" (expected <the row's words>). A name whose row has no integer kind is a bug of
// the reader, and panics, as a name the table does not list does.
func TestTheIntegerParserReadsDigitsAlone(t *testing.T) {
	t.Parallel()
	const rooms = "DISPATCH_MAX_LIVE_ROOMS" // 1 and up
	const roomsWords = "(expected a positive integer)"
	read := []struct {
		name, value string
		want        int64
	}{
		{rooms, "5", 5},
		{rooms, " 5 ", 5},
		{rooms, "\t5\n", 5},
		{rooms, "05", 5},
		{"DISPATCH_PPROF_PORT", "0", 0},
		{"DISPATCH_PPROF_PORT", "00", 0},
		{"DISPATCH_PORT", "65535", 65535},
		{"ENVOY_NATS_REPLICAS", "5", 5},
		{"ENVOY_STREAM_MAX_BYTES", "9223372036854775807", math.MaxInt64},
	}
	for _, row := range read {
		got, set, err := integerSetting(envGetter(map[string]string{row.name: row.value}), row.name)
		if err != nil || !set || got != row.want {
			t.Errorf("integerSetting(%s=%q) = %d, %t, %v; want %d read", row.name, row.value, got, set, err, row.want)
		}
	}
	for _, value := range []string{"", " ", "\t\n"} {
		if got, set, err := integerSetting(envGetter(map[string]string{rooms: value}), rooms); err != nil || set || got != 0 {
			t.Errorf("integerSetting(%s=%q) = %d, %t, %v; want unset, the row's default", rooms, value, got, set, err)
		}
	}
	if got, set, err := integerSetting(envGetter(nil), rooms); err != nil || set || got != 0 {
		t.Errorf("integerSetting with %s not set = %d, %t, %v; want unset", rooms, got, set, err)
	}
	refused := []struct {
		name, value, refusal string
	}{
		{rooms, "+5", `DISPATCH_MAX_LIVE_ROOMS="+5" ` + roomsWords},
		{rooms, "-5", `DISPATCH_MAX_LIVE_ROOMS="-5" ` + roomsWords},
		{rooms, "5.0", `DISPATCH_MAX_LIVE_ROOMS="5.0" ` + roomsWords},
		{rooms, "5e2", `DISPATCH_MAX_LIVE_ROOMS="5e2" ` + roomsWords},
		{rooms, "0x5", `DISPATCH_MAX_LIVE_ROOMS="0x5" ` + roomsWords},
		{rooms, "5_000", `DISPATCH_MAX_LIVE_ROOMS="5_000" ` + roomsWords},
		{rooms, "5 5", `DISPATCH_MAX_LIVE_ROOMS="5 5" ` + roomsWords},
		// ARABIC-INDIC DIGIT FIVE, a digit of another script.
		{rooms, "٥", `DISPATCH_MAX_LIVE_ROOMS="٥" ` + roomsWords},
		// Trimmed before it is quoted.
		{rooms, " +5 ", `DISPATCH_MAX_LIVE_ROOMS="+5" ` + roomsWords},
		// Below the row's bound of 1.
		{rooms, "0", `DISPATCH_MAX_LIVE_ROOMS="0" ` + roomsWords},
		// One past what an int64 holds.
		{"DISPATCH_APP_ID", "9223372036854775808", `DISPATCH_APP_ID="9223372036854775808" (expected the GitHub App's numeric ID)`},
		{"DISPATCH_PORT", "0", `DISPATCH_PORT="0" (expected a port number 1-65535)`},
		{"DISPATCH_PORT", "65536", `DISPATCH_PORT="65536" (expected a port number 1-65535)`},
		{"DISPATCH_PPROF_PORT", "65536", `DISPATCH_PPROF_PORT="65536" (expected a port number 1-65535, or 0 for a port the kernel chooses)`},
		{"ENVOY_NATS_REPLICAS", "6", `ENVOY_NATS_REPLICAS="6" (expected a whole number of copies from 1 to 5)`},
		{"ENVOY_NATS_REPLICAS", "0", `ENVOY_NATS_REPLICAS="0" (expected a whole number of copies from 1 to 5)`},
		{"ENVOY_STREAM_MAX_BYTES", "0", `ENVOY_STREAM_MAX_BYTES="0" (expected a positive whole number of bytes, or unset for no limit)`},
		{"DISPATCH_LISTEN_FD", "2", `DISPATCH_LISTEN_FD="2" (expected the number of an inherited descriptor, 3 or more)`},
		{"DISPATCH_LISTEN_FD", "2147483648", `DISPATCH_LISTEN_FD="2147483648" (expected the number of an inherited descriptor, 3 or more)`},
	}
	for _, row := range refused {
		got, set, err := integerSetting(envGetter(map[string]string{row.name: row.value}), row.name)
		if err == nil || err.Error() != row.refusal || set || got != 0 {
			t.Errorf("integerSetting(%s=%q) = %d, %t, %v; want refused as %s", row.name, row.value, got, set, err, row.refusal)
		}
	}
	// ENVOY_STREAM_MAX_BYTES unset is no limit, and 0 refuses the start rather than meaning none;
	// ENVOY_NATS_REPLICAS unset is one copy.
	if boot := resolveWith(t, nil); boot.StreamMaxBytes != 0 || boot.NATSReplicas != 1 {
		t.Errorf("unset: StreamMaxBytes = %d, NATSReplicas = %d; want 0, no limit, and 1", boot.StreamMaxBytes, boot.NATSReplicas)
	}
	refusedWith(t, map[string]string{"ENVOY_STREAM_MAX_BYTES": "0"}, `ENVOY_STREAM_MAX_BYTES="0" (expected a positive whole number of bytes, or unset for no limit)`)
	// A reader of a row with no integer kind, or of a name the table does not list, is a bug.
	for _, name := range []string{"DATABASE_URL", "DISPATCH_NOT_A_SETTING"} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recovered := recover(); recovered == nil || !strings.Contains(fmt.Sprint(recovered), name) {
					t.Errorf("integerSetting(%s) recovered %v; want a panic naming %s", name, recovered, name)
				}
			}()
			value, set, err := integerSetting(envGetter(map[string]string{name: "5"}), name)
			t.Errorf("integerSetting(%s) = %d, %t, %v; want a panic", name, value, set, err)
		})
	}
}
