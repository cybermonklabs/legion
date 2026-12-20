package cicase

import "testing"

// A case is of a job that ended, of one that has not ended, or of no check a CI job runs (""),
// and never two of these; a case the event's schema refuses is none of them, and Known refuses it.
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

// The four cases of a check CI proves through a Bazel target: CI's reports of the target at the
// head passed or failed, so its job ended there, or CI has reported no result of the target, or
// the pull request's run did not select it, so it has not. Each is a case the event's schema
// accepts, so the daemon's intake takes it rather than refusing the event.
func TestTargetCasesAreKnown(t *testing.T) {
	for _, tc := range []struct {
		ciCase string
		ended  bool
	}{
		{"target_pass", true},
		{"target_fail", true},
		{"target_no_result", false},
		{"target_not_selected", false},
	} {
		if !Known(tc.ciCase) {
			t.Errorf("Known(%q) = false, want true", tc.ciCase)
		}
		if got := Ended(tc.ciCase); got != tc.ended {
			t.Errorf("Ended(%q) = %t, want %t", tc.ciCase, got, tc.ended)
		}
		if got := NotEnded(tc.ciCase); got != !tc.ended {
			t.Errorf("NotEnded(%q) = %t, want %t", tc.ciCase, got, !tc.ended)
		}
	}
}
