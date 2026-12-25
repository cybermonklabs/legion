package writerhold

import "testing"

func TestMutantReadsThePodsLabel(t *testing.T) {
	mutant = "ReadsThePodsLabel"
	defer func() { mutant = "" }()
	TestHeldDeleteReplacesAConsumerUnlikeItsRow(t)
}

func TestMutantAbsentLabelIsAnyKey(t *testing.T) {
	mutant = "AbsentLabelIsAnyKey"
	defer func() { mutant = "" }()
	TestHeldDeleteReplacesAConsumerUnlikeItsRow(t)
}

func TestMutantKeyAlone(t *testing.T) {
	mutant = "KeyAlone"
	defer func() { mutant = "" }()
	TestHeldDeleteDeletesOnlyWhereTheJobRunsAgain(t)
}

func TestMutantReplaceAlone(t *testing.T) {
	mutant = "ReplaceAlone"
	defer func() { mutant = "" }()
	TestHeldDeleteDeletesOnlyWhereTheJobRunsAgain(t)
}

func TestMutantMissingIsAnError(t *testing.T) {
	mutant = "MissingIsAnError"
	defer func() { mutant = "" }()
	TestHeldDeleteDeletesOnlyWhereTheJobRunsAgain(t)
}

func TestMutantMissingIsKept(t *testing.T) {
	mutant = "MissingIsKept"
	defer func() { mutant = "" }()
	TestHeldDeleteARerunFinishesAKilledRun(t)
}

func TestMutantDeletesAMatchingConsumer(t *testing.T) {
	mutant = "DeletesAMatchingConsumer"
	defer func() { mutant = "" }()
	TestHeldDeleteDeletesOnlyWhereTheJobRunsAgain(t)
}

func TestMutantNoRetentionRead(t *testing.T) {
	mutant = "NoRetentionRead"
	defer func() { mutant = "" }()
	TestHeldDeleteDeletesAtLimitsRetentionAlone(t)
}

func TestMutantReportsAfterTheDelete(t *testing.T) {
	mutant = "ReportsAfterTheDelete"
	defer func() { mutant = "" }()
	TestHeldDeleteReplacesAConsumerUnlikeItsRow(t)
}

func TestMutantAppliesFirst(t *testing.T) {
	mutant = "AppliesFirst"
	defer func() { mutant = "" }()
	TestHeldDeleteReplacesAConsumerUnlikeItsRow(t)
}

func TestMutantAppliesWithoutTheRunInput(t *testing.T) {
	mutant = "AppliesWithoutTheRunInput"
	defer func() { mutant = "" }()
	TestHeldDeleteReplacesAConsumerUnlikeItsRow(t)
}

func TestMutantSkipsTheReadBackWhereKept(t *testing.T) {
	mutant = "SkipsTheReadBackWhereKept"
	defer func() { mutant = "" }()
	TestHeldDeleteDeletesOnlyWhereTheJobRunsAgain(t)
}

func TestMutantOwesTheRunInputAlways(t *testing.T) {
	mutant = "OwesTheRunInputAlways"
	defer func() { mutant = "" }()
	TestHeldDeleteLeavesTheApplyToItsCaller(t)
}

func TestMutantForgetsTheDoneEntry(t *testing.T) {
	mutant = "ForgetsTheDoneEntry"
	defer func() { mutant = "" }()
	TestHeldDeleteARerunFinishesAKilledRun(t)
}

func TestMutantNamesNoHold(t *testing.T) {
	mutant = "NamesNoHold"
	defer func() { mutant = "" }()
	TestHeldDeleteARerunSetsAHoldThatItsKilledRunPrepared(t)
}

func TestMutantJudgesTheExitCode(t *testing.T) {
	mutant = "JudgesTheExitCode"
	defer func() { mutant = "" }()
	TestTheReadBackIsJudgedOnTheConsumersLines(t)
}

func TestMutantJudgesTheExitCodeInTheRoute(t *testing.T) {
	mutant = "JudgesTheExitCode"
	defer func() { mutant = "" }()
	TestHeldDeleteReplacesAConsumerUnlikeItsRow(t)
}

func TestMutantKeepsTheCronJobsArgs(t *testing.T) {
	mutant = "KeepsTheCronJobsArgs"
	defer func() { mutant = "" }()
	TestTheReadBackRunsThePlainCheckOfTheCronJob(t)
}

func TestMutantIgnoresTheDeny(t *testing.T) {
	mutant = "IgnoresTheDeny"
	defer func() { mutant = "" }()
	TestHeldDeleteRefusesBeforeItsHold(t)
}

func TestMutantTakesTheWildcard(t *testing.T) {
	mutant = "TakesTheWildcard"
	defer func() { mutant = "" }()
	TestHeldDeleteRefusesBeforeItsHold(t)
}

func TestMutantInheritsTheRunInput(t *testing.T) {
	mutant = "InheritsTheRunInput"
	defer func() { mutant = "" }()
	TestHeldDeleteReplacesAConsumerUnlikeItsRow(t)
}

func TestMutantRunsWithoutAnInventory(t *testing.T) {
	mutant = "RunsWithoutAnInventory"
	defer func() { mutant = "" }()
	TestHeldDeleteRefusesBeforeItsHold(t)
}

func TestMutantTakesNoForm(t *testing.T) {
	mutant = "TakesNoForm"
	defer func() { mutant = "" }()
	TestHeldDeleteRefusesBeforeItsHold(t)
}

func TestMutantANewFlag(t *testing.T) {
	mutant = "ANewFlag"
	defer func() { mutant = "" }()
	TestHeldDeletesInputsAreItsFlags(t)
}

func TestMutantDoesNothing_Replaces(t *testing.T) {
	mutant = "DoesNothing"
	defer func() { mutant = "" }()
	TestHeldDeleteReplacesAConsumerUnlikeItsRow(t)
}

func TestMutantDoesNothing_OnlyWhere(t *testing.T) {
	mutant = "DoesNothing"
	defer func() { mutant = "" }()
	TestHeldDeleteDeletesOnlyWhereTheJobRunsAgain(t)
}

func TestMutantDoesNothing_Caller(t *testing.T) {
	mutant = "DoesNothing"
	defer func() { mutant = "" }()
	TestHeldDeleteLeavesTheApplyToItsCaller(t)
}

func TestMutantDoesNothing_Limits(t *testing.T) {
	mutant = "DoesNothing"
	defer func() { mutant = "" }()
	TestHeldDeleteDeletesAtLimitsRetentionAlone(t)
}

func TestMutantDoesNothing_Killed(t *testing.T) {
	mutant = "DoesNothing"
	defer func() { mutant = "" }()
	TestHeldDeleteARerunFinishesAKilledRun(t)
}

func TestMutantDoesNothing_Prepared(t *testing.T) {
	mutant = "DoesNothing"
	defer func() { mutant = "" }()
	TestHeldDeleteARerunSetsAHoldThatItsKilledRunPrepared(t)
}

func TestMutantDoesNothing_Refuses(t *testing.T) {
	mutant = "DoesNothing"
	defer func() { mutant = "" }()
	TestHeldDeleteRefusesBeforeItsHold(t)
}

func TestMutantDoesNothing_Inputs(t *testing.T) {
	mutant = "DoesNothing"
	defer func() { mutant = "" }()
	TestHeldDeletesInputsAreItsFlags(t)
}

func TestMutantSilentPodDeniesAll(t *testing.T) {
	mutant = "SilentPodDeniesAll"
	defer func() { mutant = "" }()
	TestNativeVFamiliesTheHeldCommandsReaderOfDeniedFamilies(t)
}

func TestMutantPassesOverAnUnreadPod(t *testing.T) {
	mutant = "PassesOverAnUnreadPod"
	defer func() { mutant = "" }()
	TestTheDeniedFamiliesReaderHoldsWhatItCannotRead(t)
}

func TestMutantNoSecondRead(t *testing.T) {
	mutant = "NoSecondRead"
	defer func() { mutant = "" }()
	TestNativeVFamiliesTheHeldCommandsReaderOfDeniedFamilies(t)
}

func TestMutantUnionOfTheLists(t *testing.T) {
	mutant = "UnionOfTheLists"
	defer func() { mutant = "" }()
	TestNativeVFamiliesTheHeldCommandsReaderOfDeniedFamilies(t)
}

func TestMutantReadsEveryAuthService(t *testing.T) {
	mutant = "ReadsEveryAuthService"
	defer func() { mutant = "" }()
	TestNativeVFamiliesTheHeldCommandsReaderOfDeniedFamilies(t)
}
