package writerhold

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// control runs test in a process of its own as mutant's, and requires it to fail with want in its
// output.
func control(t *testing.T, mutant, test, want string) {
	t.Helper()
	t.Run(mutant, func(t *testing.T) {
		self, err := os.Executable()
		require.NoError(t, err)
		run := exec.Command(self, "-test.run", test, "-test.v", "-test.timeout", "46s")
		run.Env = append(os.Environ(), "HELD_MUTANT="+mutant)
		out, err := run.CombinedOutput()
		var failed []string
		for line := range strings.Lines(string(out)) {
			if strings.Contains(line, "--- FAIL") || strings.Contains(line, "_test.go:") || strings.Contains(line, "rror:") || strings.Contains(line, "essages:") || strings.Contains(line, "ctual") || strings.Contains(line, "panic") {
				failed = append(failed, line)
			}
		}
		shown := strings.Join(failed[:min(len(failed), 24)], "")
		require.Error(t, err, "CONTROL %s passes: %s", mutant, out[max(0, len(out)-3000):])
		require.Contains(t, string(out), want, "CONTROL %s failed otherwise", mutant)
		require.NotContains(t, string(out), "test timed out", mutant)
		t.Logf("CONTROL %s fails %s:\n%s", mutant, test, shown)
	})
}

func TestControlsWithoutAHub(t *testing.T) {
	control(t, "list-late", "^TestEachStreamsWordListsTheInputsItsFlagsTake$", "Should be zero, but was 2")
	control(t, "unlisted-flag", "^TestEachStreamsWordListsTheInputsItsFlagsTake$", "retention-row optional")
	control(t, "take-unlisted", "^TestEachStreamsWordTakesFromItsFileWhatItLists$", "Not equal:")
	control(t, "env-beside-file", "^TestAStreamsRunTakesItsReportAndItsReasonFromTheJob$", "ran with the environment's")
	control(t, "reason-for-a-person", "^TestAStreamsRunTakesItsReportAndItsReasonFromTheJob$", "a run with no file was given a reason")
	control(t, "either-form", "^TestAnOperationThatOwesAnApplySaysWhoMakesIt$", "neither_form")
	control(t, "commit-beside-checkout", "^TestAnOperationThatOwesAnApplySaysWhoMakesIt$", "a_checkout_and_a_commit")
	control(t, "lanes-optional", "^TestAnOperationThatOwesAnApplySaysWhoMakesIt$", "the run opened the broker's hold routes")
	control(t, "any-retention-row", "^TestTheRetentionRowIsOneOfTheTables$", "TestTheRetentionRowIsOneOfTheTables")
	control(t, "open-late", "^TestAnApplysProgramIsCheckedBeforeTheHold$", "TestAnApplysProgramIsCheckedBeforeTheHold")
	control(t, "owed-no-commit", "^TestTheOwedApplyIsOneLine$", "Not equal:")
}

func TestControlStack01(t *testing.T) {
	control(t, "apply-in-hold", "^TestHoldAnOperationEndsItsHoldBeforeItsApply$/^the_lanes$", "pulumi preview ran inside the hold")
}

func TestControlStack02(t *testing.T) {
	control(t, "record-late", "^TestHoldAnOperationEndsItsHoldBeforeItsApply$/^the_lanes$", "pulumi preview ran before the update's end was recorded")
}

func TestControlStack03(t *testing.T) {
	control(t, "no-apply-after-refused", "^TestHoldAnOperationEndsItsHoldBeforeItsApply$/^the_lanes_of_a_refused_update$", "no pulumi preview ran")
}

func TestControlStack04(t *testing.T) {
	control(t, "no-apply-after-refused", "^TestHoldAnOperationEndsItsHoldBeforeItsApply$/^the_lanes_of_a_refused_update_for_the_caller$", "Should be zero, but was 1")
}

func TestControlStack05(t *testing.T) {
	control(t, "owed-after-failure", "^TestHoldAnOperationEndsItsHoldBeforeItsApply$/^an_update_that_fails$", "Should not be zero")
}

func TestControlStack06(t *testing.T) {
	control(t, "apply-refused-age", "^TestHoldAnOperationEndsItsHoldBeforeItsApply$/^a_shorter_session_age_for_the_caller$", "Not equal:")
}

func TestControlStack07(t *testing.T) {
	control(t, "apply-refused-age", "^TestHoldAnOperationEndsItsHoldBeforeItsApply$/^a_shorter_session_age_for_the_command$", "Should be empty, but was")
}

func TestControlStack08(t *testing.T) {
	control(t, "given-age", "^TestHoldAnOperationEndsItsHoldBeforeItsApply$/^a_shorter_session_age_for_the_caller$", "Not equal:")
}

func TestControlStack09(t *testing.T) {
	control(t, "digest-without-age", "^TestHoldAnOperationEndsItsHoldBeforeItsApply$/^a_longer_session_age$", "Should not be")
}

func TestControlStack10(t *testing.T) {
	control(t, "silent-apply", "^TestHoldAnOperationEndsItsHoldBeforeItsApply$/^an_apply_that_fails$", "Not equal:")
}

func TestControlStack11(t *testing.T) {
	control(t, "lanes-ungiven", "^TestHoldAnUpdateWritesItsRunToTheRecord$", "lanes")
}

func TestControlStack12(t *testing.T) {
	control(t, "keys-after-failure", "^TestHoldAnUpdateWritesItsRunToTheRecord$", "lanes")
}

func TestControlStack13(t *testing.T) {
	control(t, "no-start", "^TestHoldAnUpdateWritesItsRunToTheRecord$", "Should not be zero")
}

func TestControlStack14(t *testing.T) {
	control(t, "end-over-another", "^TestHoldAnUpdateWritesItsRunToTheRecord$", "Not equal:")
}

func TestControlStack15(t *testing.T) {
	control(t, "drop-row", "^TestHoldAnUpdateSetsTheRetentionOfTheRowItIsGiven$", "Should be zero, but was 1")
}
