package main

import (
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestMergeBotWeeklyRedSetting(t *testing.T) {
	const repository = "example/service"
	for _, row := range []struct {
		name, input                    string
		wantError, configured, enforce bool
	}{
		{name: "default"},
		{name: "shadow with configured reader", input: `{"example/service":{"receipts":"gs://example/weekly","credentials_file":"/run/weekly/identity.json","max_age":"192h"}}`, configured: true},
		{name: "enforcement explicit", input: `{"example/service":{"receipts":"gs://example/weekly","fixes":"gs://example/fixes","credentials_file":"/run/weekly/identity.json","max_age":"192h","enforce":true}}`, configured: true, enforce: true},
		{name: "identity missing", input: `{"example/service":{"receipts":"gs://example/weekly","max_age":"192h"}}`, wantError: true},
		{name: "not a window repository", input: `{"example/other":{"receipts":"gs://example/weekly","credentials_file":"/run/weekly/identity.json","max_age":"192h"}}`, wantError: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			settings, err := parseWeeklyRedSettings(row.input, []string{repository})
			if (err != nil) != row.wantError {
				t.Fatalf("setting error = %v", err)
			}
			got, found := settings[repository]
			if found != row.configured || got.enforce != row.enforce {
				t.Fatalf("gate configured=%v and enforcing=%v", found, got.enforce)
			}
		})
	}
}

func TestWeeklyAdmitPinsTheHeadForQuickAndAdminSquashes(t *testing.T) {
	const head = "e1e5edaf1ddc176ee24d7625035607c0e3e59d4a"
	request := mergebot.WeeklyExternal{Repo: "example/service", Number: 105, Head: head}
	want := []string{"pr", "merge", "105", "--repo", "example/service", "--squash", "--match-head-commit", head}
	if got := weeklySquashArgs(request, false); !slices.Equal(got, want) {
		t.Fatalf("ordinary route's command = %v, want %v", got, want)
	}
	want = append(want, "--admin")
	if got := weeklySquashArgs(request, true); !slices.Equal(got, want) {
		t.Fatalf("admin route's command = %v, want %v", got, want)
	}
}

func TestWeeklyReservedSquashDistinguishesRefusalFromLostReply(t *testing.T) {
	for _, tc := range []struct {
		name, response           string
		wantRefusal, wantSuccess bool
	}{
		{"head mismatch", "HTTP/2.0 409 Conflict\r\n\r\n", true, false},
		{"policy refusal", "HTTP/2.0 405 Method Not Allowed\r\n\r\n", true, false},
		{"permission refusal", "HTTP/2.0 403 Forbidden\r\n\r\n", true, false},
		{"explicit refusal", "HTTP/2.0 200 OK\r\n\r\n{\"merged\":false}", true, false},
		{"uncertain server failure", "HTTP/2.0 502 Bad Gateway\r\n\r\n", false, false},
		{"truncated success", "HTTP/2.0 200 OK\r\n\r\n{\"merged\":", false, false},
		{"lost reply", "", false, false},
		{"merged", "HTTP/2.0 200 OK\r\n\r\n{\"merged\":true,\"sha\":\"e1e5edaf1ddc176ee24d7625035607c0e3e59d4a\"}", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := weeklySquashResponse(tc.response, errors.New("child exited"))
			var refused *mergebot.MergeRefusal
			if errors.As(err, &refused) != tc.wantRefusal || (err == nil) != tc.wantSuccess {
				t.Fatalf("classify response = %v", err)
			}
		})
	}
}

func TestWeeklyReservedSquashPreservesTheOrdinaryRoutePolicy(t *testing.T) {
	request := mergebot.WeeklyExternal{Head: "head", Base: "base", Branch: "main"}
	no, yes := false, true
	current := trainMergeState{"OPEN", "head", "base", "main", "BLOCKED", &no, &no}
	if current.allows(request, false) == nil || current.allows(request, true) != nil {
		t.Fatal("ordinary and admin TRAIN squash did not retain distinct merge policy")
	}
	current.MergeStateStatus, current.IsMergeQueueEnabled = "CLEAN", &yes
	if current.allows(request, false) == nil {
		t.Fatal("ordinary TRAIN reservation allowed an asynchronous GitHub queue entry")
	}
}
