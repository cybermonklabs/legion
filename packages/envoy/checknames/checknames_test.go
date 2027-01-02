package checknames

import "testing"

// DispatchWrittenList names, in one sentence's order, exactly the checks DispatchWritten holds.
func TestDispatchWrittenListNamesEveryCheckDispatchWrittenHolds(t *testing.T) {
	t.Parallel()
	const want = "Dispatch verification, Legion verification, legion-verdict, Legion merge order, merge-window or merge-bot"
	if got := DispatchWrittenList(); got != want {
		t.Fatalf("DispatchWrittenList() = %q, want %q", got, want)
	}
	for _, name := range []string{DispatchVerificationCheck, LegionVerificationCheck, LegionVerdictCheck, MergeOrderCheck, MergeWindowCheck, MergeBotCheck} {
		if !DispatchWritten(name) {
			t.Errorf("DispatchWritten(%q) = false, want true", name)
		}
	}
	for _, name := range []string{"", "ci", "ci-ok", "merge-bot-check", "Dispatch Verification", "tester"} {
		if DispatchWritten(name) {
			t.Errorf("DispatchWritten(%q) = true, want false", name)
		}
	}
}
