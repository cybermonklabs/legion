package main

import (
	"strings"
	"testing"
)

func TestStagingNativeCacheFromFile(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		unknown       bool
		change        func(*stagingRecord)
	}{
		{"native-cache-pass", "", false, nil},
		{"native-writes-absent", "native writes", false, func(r *stagingRecord) { delete(r.JobInvocations["17"][0].Options, "remote_upload_local_results") }},
		{"native-writes-disabled", "native writes", false, func(r *stagingRecord) { r.JobInvocations["17"][0].Options["remote_upload_local_results"] = "false" }},
		{"native-logs-unreadable", "log", true, func(r *stagingRecord) { delete(r.JobLogs, "17") }},
		{"native-invocations-unreadable", "invocation", true, func(r *stagingRecord) { delete(r.JobInvocations, "17") }},
		{"native-cache-unset", "remote cache", false, func(r *stagingRecord) { delete(r.JobInvocations["17"][0].Options, "remote_cache") }},
		{"native-read-disabled", "cache read", false, func(r *stagingRecord) { r.JobInvocations["17"][0].Options["remote_accept_cached"] = "false" }},
		{"one-invocation-without-writes", "native writes", false, func(r *stagingRecord) {
			r.JobInvocations["17"] = append(r.JobInvocations["17"], cacheInvocation{ID: "second", Command: "test", Options: map[string]string{"remote_cache": "grpc://127.0.0.1:19092", "remote_upload_local_results": "false"}})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := readFixture[stagingRecord](t, "staging", "synthetic-pass")
			if tc.change != nil {
				tc.change(&r)
			}
			out := checkStaging(&r, options{})
			if tc.message == "" {
				if len(out.failures) != 0 || len(out.unknown) != 0 {
					t.Fatalf("expected pass: %+v", out)
				}
				return
			}
			messages := out.failures
			if tc.unknown {
				messages = out.unknown
			}
			if !strings.Contains(strings.Join(messages, "\n"), tc.message) {
				t.Fatalf("expected %q (unknown=%t): %+v", tc.message, tc.unknown, out)
			}
		})
	}
}
