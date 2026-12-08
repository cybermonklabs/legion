package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

// startCipherEarlyBuilds starts the builds shared by the named build-cost and stress rows below.
// Other isolated consumers still build on demand. Commands use the consumers' definitions; a test
// with a changed environment keeps its own key. The returned wait runs before cmdtest.Run removes
// the binaries.
func startCipherEarlyBuilds() func() {
	var waits []func()
	waitPlain := func() {}
	if selectedCipherTest(
		"TestSignInTakesEffectAfterAMachineCache",
		"TestVersionNamesTheStampedReleaseAndOtherwiseSaysDevel",
		"TestEveryFormAnswersHelp",
		"TestRemovedGitHubFlagsExit2NamingTheirReplacement",
		"TestRegisterWaitReturnsAtOnceWithoutALauncherCredential",
		"TestEnrollThroughTheHelperPastTheBoundSaysTheOutcomeIsUnknown",
		"TestAPlainRenewRefusesASignInAndStillRenewsABox",
		"TestAPersonApprovedGrantOutlivesTheSignInsLease",
		"TestAPendingRequestWaitsAcrossTheSignInsLease",
		"TestASignInsRenewerStopsWhenNothingNeedsTheEnrollment",
		"TestASignInsRenewerStopsWhenItsRequestOrRecordOrEnrollmentEnds",
		"TestARenewerFollowsTheEnrollmentTheRecordNames",
		"TestACommandThatCannotKeepTheSignInRenewedSaysSoAndGoesOn",
		"TestCommandsAtOnceKeepOneRenewer",
	) {
		waitPlain = cmdtest.StartBuild(cmdtest.Command{Name: "agent-secrets"})
		waits = append(waits, waitPlain)
	}
	if cmdtest.SelectedTopLevel("TestVersionNamesTheStampedReleaseAndOtherwiseSaysDevel") {
		waits = append(waits, cmdtest.StartBuild(versionCommand()))
	}
	if selectedCipherTest(
		"TestExecLearnsOfTheGrantWithinASecond",
		"TestExecLearnsOfAGrantAfterAFullHold",
		"TestExecBacksOffAgainstABrokerThatIgnoresWait",
		"TestExecFormWaitOutlivesFailedStatusPolls",
		"TestRegisterExecWithoutHelperWarnsAndStillExecs",
		"TestMachineLoginPrintsTheCodeAndWaits",
	) {
		command, err := recordingBackoffCommand()
		if err == nil {
			command.Dir, err = filepath.Abs(command.Dir)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "prepare the backoff build: %v\n", err)
		} else {
			// The plain build may end during a serial test's t.Setenv or t.Chdir. Snapshot
			// both inputs before any test, so the later build and its consumers share a key.
			command.Env = os.Environ()
			done := make(chan struct{})
			go func() {
				defer close(done)
				waitPlain()
				cmdtest.StartBuild(command)()
			}()
			waits = append(waits, func() { <-done })
		}
	}
	if cmdtest.SelectedTopLevel("TestABuildWithoutAStoreLinksNoneOfItsSDK") {
		for _, b := range backends.All() {
			waits = append(waits, cmdtest.StartBuild(noStoreCommand(b.ID())))
		}
	}
	if cmdtest.SelectedTopLevel("TestTheAgentSecretsBinaryBuildsWithoutThePrompt") {
		for _, target := range promptBuildTargets {
			waits = append(waits, cmdtest.StartBuild(promptBuildCommand(target.goos, target.goarch)))
		}
	}
	return func() {
		for _, wait := range waits {
			wait()
		}
	}
}

func selectedCipherTest(names ...string) bool {
	for _, name := range names {
		if cmdtest.SelectedTopLevel(name) {
			return true
		}
	}
	return false
}
