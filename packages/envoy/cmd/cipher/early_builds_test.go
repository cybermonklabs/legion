package main

import (
	"fmt"
	"os"
	"slices"

	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/testcheckout"
)

// startCipherEarlyBuilds starts the builds shared by the named build-cost and stress rows below.
// Builds needed by selected serial tests run first, in consumer order; the remaining builds then
// run together. Other isolated consumers still build on demand. Commands use the consumers'
// definitions; a test with a changed environment keeps its own key. The returned wait runs before
// cmdtest.Run removes the binaries.
func startCipherEarlyBuilds() func() {
	plainSelected := selectedCipherTest(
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
	)
	var recording cmdtest.Command
	recordingSelected := selectedCipherTest(
		"TestExecLearnsOfTheGrantWithinASecond",
		"TestExecLearnsOfAGrantAfterAFullHold",
		"TestExecBacksOffAgainstABrokerThatIgnoresWait",
		"TestExecFormWaitOutlivesFailedStatusPolls",
		"TestRegisterExecWithoutHelperWarnsAndStillExecs",
		"TestMachineLoginPrintsTheCodeAndWaits",
	)
	if recordingSelected {
		var err error
		recording, err = recordingBackoffCommand()
		if err != nil {
			fmt.Fprintf(os.Stderr, "prepare the backoff build: %v\n", err)
			recordingSelected = false
		}
	}
	var parallelBuilds []cmdtest.Command
	if cmdtest.SelectedTopLevel("TestVersionNamesTheStampedReleaseAndOtherwiseSaysDevel") {
		parallelBuilds = append(parallelBuilds, versionCommand())
	}
	if cmdtest.SelectedTopLevel("TestABuildWithoutAStoreLinksNoneOfItsSDK") {
		for _, b := range backends.All() {
			parallelBuilds = append(parallelBuilds, noStoreCommand(b.ID()))
		}
	}
	if cmdtest.SelectedTopLevel("TestTheAgentSecretsBinaryBuildsWithoutThePrompt") {
		for _, target := range promptBuildTargets {
			parallelBuilds = append(parallelBuilds, promptBuildCommand(target.goos, target.goarch))
		}
	}
	if !plainSelected && !recordingSelected && len(parallelBuilds) == 0 {
		return func() {}
	}

	// Delayed starts may run during a serial test's t.Setenv or t.Chdir. Snapshot every
	// command's directory and environment before any test, retaining each variant's overrides.
	dir, err := testcheckout.Find()
	if err != nil {
		fmt.Fprintf(os.Stderr, "prepare the early builds: %v\n", err)
		return func() {}
	}
	env := os.Environ()
	plain := cmdtest.Command{Name: "agent-secrets", Dir: dir, Env: env}
	recording.Dir, recording.Env = dir, env
	for i := range parallelBuilds {
		parallelBuilds[i].Dir = dir
		if parallelBuilds[i].Env == nil {
			parallelBuilds[i].Env = env
		}
	}

	plainAtChain := cmdtest.SelectedTopLevel("TestSignInTakesEffectAfterAMachineCache")
	plainSerial := plainAtChain || cmdtest.SelectedTopLevel("TestRegisterWaitReturnsAtOnceWithoutALauncherCredential")
	recordingSerial := recordingSelected && selectedCipherTest(
		"TestExecLearnsOfTheGrantWithinASecond",
		"TestExecLearnsOfAGrantAfterAFullHold",
	)
	// The chain test needs plain before the exec tests need recording. Without the
	// chain test, selected exec tests come before plain's register-wait consumer.
	var serial []cmdtest.Command
	if plainAtChain {
		serial = append(serial, plain)
	}
	if recordingSerial {
		serial = append(serial, recording)
	}
	if plainSerial && !plainAtChain {
		serial = append(serial, plain)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		// Only the first serial consumer's build runs without nice.
		for i, cmd := range serial {
			if i == 0 {
				cmdtest.StartBuildAtOnce(cmd)()
			} else {
				cmdtest.StartBuild(cmd)()
			}
		}

		// Parallel consumers' builds must not compete with those serial builds, but
		// have no ordering dependency on each other.
		var waits []func()
		if plainSelected && !plainSerial {
			waits = append(waits, cmdtest.StartBuild(plain))
		}
		if recordingSelected && !recordingSerial {
			waits = append(waits, cmdtest.StartBuild(recording))
		}
		for _, command := range parallelBuilds {
			waits = append(waits, cmdtest.StartBuild(command))
		}
		for _, wait := range waits {
			wait()
		}
	}()
	return func() { <-done }
}

func selectedCipherTest(names ...string) bool {
	return slices.ContainsFunc(names, cmdtest.SelectedTopLevel)
}
