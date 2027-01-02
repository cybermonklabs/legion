package main

import (
	"fmt"
	"math"
	"strings"
	"testing"
)

func TestTheIntegerParserReadsDigitsAlone(t *testing.T) {
	t.Parallel()
	const connections = "DISPATCH_MAX_DOC_CONNECTIONS"
	const connectionsWords = "(expected a positive integer)"
	read := []struct {
		name, value string
		want        int64
	}{
		{connections, "5", 5},
		{connections, " 5 ", 5},
		{connections, "\t5\n", 5},
		{connections, "05", 5},
		{"DISPATCH_PPROF_PORT", "0", 0},
		{"DISPATCH_PPROF_PORT", "00", 0},
		{"DISPATCH_PORT", "65535", 65535},
		{"DISPATCH_LISTEN_FD", "3", 3},
		{"DISPATCH_LISTEN_FD", " \t003\n", 3},
		{"DISPATCH_LISTEN_FD", "2147483647", math.MaxInt32},
		{"ENVOY_NATS_REPLICAS", "5", 5},
		{"DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND", "9223372036854775807", math.MaxInt64},
		{"DISPATCH_SEARCH_PAGES_WARM_BYTES", "9223372036854775807", math.MaxInt64},
	}
	for _, row := range read {
		got, set, err := integerSetting(envGetter(map[string]string{row.name: row.value}), row.name)
		if err != nil || !set || got != row.want {
			t.Errorf("integerSetting(%s=%q) = %d, %t, %v; want %d read", row.name, row.value, got, set, err, row.want)
		}
	}
	for _, value := range []string{"", " ", "\t\n"} {
		if got, set, err := integerSetting(envGetter(map[string]string{connections: value}), connections); err != nil || set || got != 0 {
			t.Errorf("integerSetting(%s=%q) = %d, %t, %v; want unset, the row's default", connections, value, got, set, err)
		}
	}
	for _, name := range []string{connections, "DISPATCH_LISTEN_FD"} {
		if got, set, err := integerSetting(envGetter(nil), name); err != nil || set || got != 0 {
			t.Errorf("integerSetting with %s not set = %d, %t, %v; want unset", name, got, set, err)
		}
	}
	refused := []struct {
		name, value, refusal string
	}{
		{connections, "+5", `DISPATCH_MAX_DOC_CONNECTIONS="+5" ` + connectionsWords},
		{connections, "-5", `DISPATCH_MAX_DOC_CONNECTIONS="-5" ` + connectionsWords},
		{connections, "5.0", `DISPATCH_MAX_DOC_CONNECTIONS="5.0" ` + connectionsWords},
		{connections, "5e2", `DISPATCH_MAX_DOC_CONNECTIONS="5e2" ` + connectionsWords},
		{connections, "0x5", `DISPATCH_MAX_DOC_CONNECTIONS="0x5" ` + connectionsWords},
		{connections, "5_000", `DISPATCH_MAX_DOC_CONNECTIONS="5_000" ` + connectionsWords},
		{connections, "5 5", `DISPATCH_MAX_DOC_CONNECTIONS="5 5" ` + connectionsWords},
		{connections, "٥", `DISPATCH_MAX_DOC_CONNECTIONS="٥" ` + connectionsWords},
		{connections, " +5 ", `DISPATCH_MAX_DOC_CONNECTIONS="+5" ` + connectionsWords},
		{connections, "0", `DISPATCH_MAX_DOC_CONNECTIONS="0" ` + connectionsWords},
		{"DISPATCH_APP_ID", "9223372036854775808", `DISPATCH_APP_ID="9223372036854775808" (expected the GitHub App's numeric ID)`},
		{"DISPATCH_PORT", "0", `DISPATCH_PORT="0" (expected a port number 1-65535)`},
		{"DISPATCH_PORT", "65536", `DISPATCH_PORT="65536" (expected a port number 1-65535)`},
		{"DISPATCH_PPROF_PORT", "65536", `DISPATCH_PPROF_PORT="65536" (expected a port number 1-65535, or 0 for a port the kernel chooses)`},
		{"ENVOY_NATS_REPLICAS", "6", `ENVOY_NATS_REPLICAS="6" (expected a whole number of copies from 1 to 5)`},
		{"ENVOY_NATS_REPLICAS", "0", `ENVOY_NATS_REPLICAS="0" (expected a whole number of copies from 1 to 5)`},
		{"DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND", "0", `DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND="0" (expected a positive whole number of bytes, such as 2097152)`},
		{"DISPATCH_SEARCH_PAGES_WARM_BYTES", "0", `DISPATCH_SEARCH_PAGES_WARM_BYTES="0" (expected a positive whole number of bytes, such as 107374182400)`},
		{"DISPATCH_LISTEN_FD", "", "DISPATCH_LISTEN_FD is set but empty"},
		{"DISPATCH_LISTEN_FD", " ", "DISPATCH_LISTEN_FD is set but empty"},
		{"DISPATCH_LISTEN_FD", "\t\n", "DISPATCH_LISTEN_FD is set but empty"},
		{"DISPATCH_LISTEN_FD", "2", `DISPATCH_LISTEN_FD="2" (expected the number of an inherited descriptor, 3 or more)`},
		{"DISPATCH_LISTEN_FD", "2147483648", `DISPATCH_LISTEN_FD="2147483648" (expected the number of an inherited descriptor, 3 or more)`},
	}
	for _, row := range refused {
		got, set, err := integerSetting(envGetter(map[string]string{row.name: row.value}), row.name)
		if err == nil || err.Error() != row.refusal || set || got != 0 {
			t.Errorf("integerSetting(%s=%q) = %d, %t, %v; want refused as %s", row.name, row.value, got, set, err, row.refusal)
		}
	}
	if boot := resolveWith(t, nil); boot.NATSReplicas != 1 {
		t.Errorf("unset: NATSReplicas = %d; want 1", boot.NATSReplicas)
	}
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
