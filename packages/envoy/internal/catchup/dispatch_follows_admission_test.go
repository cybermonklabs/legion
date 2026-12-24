package catchup

import (
	"testing"
	"time"
)

func TestFollowsAdmissionRefillsAtItsConfiguredRate(t *testing.T) {
	s := &Service{settings: Values{FollowsRate: 2}}
	var now time.Duration
	s.follows = followsAdmission{clock: func() time.Duration { return now }, tokens: 2, active: map[string]bool{}}
	read := func() string {
		key, reason := s.admitFollows([]string{"notifications.test.topic"})
		delete(s.follows.active, key)
		return reason
	}
	for range 2 {
		if got := read(); got != "" {
			t.Fatalf("initial burst refused %s", got)
		}
	}
	if got := read(); got != "rate" {
		t.Fatalf("third request = %q, want rate", got)
	}
	now = 499 * time.Millisecond
	if got := read(); got != "rate" {
		t.Fatalf("request before refill = %q, want rate", got)
	}
	now = 500 * time.Millisecond
	if got := read(); got != "" {
		t.Fatalf("request at refill = %q, want admitted", got)
	}
	now = 10 * time.Second
	for range 2 {
		if got := read(); got != "" {
			t.Fatalf("refilled burst refused %s", got)
		}
	}
	if got := read(); got != "rate" {
		t.Fatalf("refill exceeded burst: %q", got)
	}
}

func TestFollowsAdmissionSharesAliasesAndReleasesEachPage(t *testing.T) {
	s := &Service{settings: Values{FollowsRate: 3}}
	s.follows = followsAdmission{clock: func() time.Duration { return 0 }, tokens: 3, active: map[string]bool{}}
	key, reason := s.admitFollows([]string{"notifications.dispatch.issue.INFRA-12"})
	if reason != "" {
		t.Fatalf("first page refused %s", reason)
	}
	if _, reason := s.admitFollows([]string{"notifications.dispatch.issue.INFRA.INFRA-12"}); reason != "in_flight" {
		t.Fatalf("same topic through its project form refused %q, want in_flight", reason)
	}
	delete(s.follows.active, key)
	if _, reason := s.admitFollows([]string{"notifications.dispatch.issue.INFRA.INFRA-12"}); reason != "" {
		t.Fatalf("next page refused %s after first finished", reason)
	}
}
