//go:build natslive

package gcp_test

import "time"

// The forcing hook of INFRA-8088's arm-clusteredhub-live-natshubcluster: never part of the change.

// forcedPublisherWait receives the moment the test begins its wait for the publisher's end.
var forcedPublisherWait = make(chan time.Time, 1)

// forcedPublisherWaitBegins records that moment; the test calls it just before its wait.
func forcedPublisherWaitBegins() {
	forcedLine("arm-clusteredhub-live-natshubcluster", "the test begins its wait for the publisher's end")
	forcedPublisherWait <- time.Now()
}

// forcedPublisherEnds holds the publisher's end until 2m2s after the test began its wait for it.
func forcedPublisherEnds() {
	begun := <-forcedPublisherWait
	forcedLine("arm-clusteredhub-live-natshubcluster", "the publisher's end is held until 2m2s after the test began its wait for it")
	time.Sleep(time.Until(begun.Add(2*time.Minute + 2*time.Second)))
	forcedLine("arm-clusteredhub-live-natshubcluster", "the publisher's end released")
}
