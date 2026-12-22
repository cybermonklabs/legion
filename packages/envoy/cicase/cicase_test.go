package cicase

import "testing"

// A known case distinguishes completed evidence, an unfinished read, and a check not run by CI.
func TestEachCaseIsEndedOrNotEndedAndAnyOtherIsUnknown(t *testing.T) {
	for _, tc := range []struct {
		ciCase          string
		ended, notEnded bool
		known           bool
	}{
		{"success", true, false, true},
		{"failure", true, false, true},
		{"cancelled", true, false, true},
		{"job_recorded", true, false, true},
		{"not_completed", false, true, true},
		{"absent", false, true, true},
		{"no_head", false, true, true},
		{"github_unreadable", false, true, true},
		{"read_failed", false, true, true},
		{"not_started", false, true, true},
		{"test_pass", true, false, true},
		{"test_fail", true, false, true},
		{"test_unknown", true, false, true},
		{"test_not_run", true, false, true},
		{"test_stale", true, false, true},
		{"", false, false, true},
		{"a_case_no_dispatch_writes", false, false, false},
		{"Success", false, false, false},
	} {
		if got := Ended(tc.ciCase); got != tc.ended {
			t.Errorf("Ended(%q) = %t, want %t", tc.ciCase, got, tc.ended)
		}
		if got := NotEnded(tc.ciCase); got != tc.notEnded {
			t.Errorf("NotEnded(%q) = %t, want %t", tc.ciCase, got, tc.notEnded)
		}
		if got := Known(tc.ciCase); got != tc.known {
			t.Errorf("Known(%q) = %t, want %t", tc.ciCase, got, tc.known)
		}
	}
}
