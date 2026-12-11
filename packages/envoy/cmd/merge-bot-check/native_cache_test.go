package main

import "testing"

func TestStagingNativeCacheFromFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []fixtureCase{
		{"native-cache-pass", 0, ""},
		{"native-writes-absent", 1, "native writes"},
		{"native-writes-disabled", 1, "native writes"},
		{"native-logs-unreadable", 3, "log"},
		{"native-invocations-unreadable", 3, "invocation"},
		{"native-cache-unset", 1, "remote cache"},
		{"native-read-disabled", 1, "cache read"},
		{"one-invocation-without-writes", 1, "native writes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkFixture(t, "staging", tc)
		})
	}
}
