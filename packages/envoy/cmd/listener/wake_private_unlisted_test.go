package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
)

const unlistedPrivateProject = "ACME"

func raisedOwed(t *testing.T, h *legionHandoff, raised wakeRaised) int {
	t.Helper()
	if raised.kind == wakeKindRole {
		return owedWakesOf(t, h, wakeReport{Role: raised.name})
	}
	return owedWakesOf(t, h, wakeReport{Session: raised.name})
}

func heldPrivateLines(logs, project string) int {
	return logRecords(logs, heldPrivateLine, func(record map[string]any) bool { return record["project"] == project })
}

func wakeProducerAt(t *testing.T, site string) wakeProducer {
	t.Helper()
	for _, producer := range wakeProducers() {
		if producer.site == site {
			return producer
		}
	}
	t.Fatalf("no wake producer at %q", site)
	return wakeProducer{}
}

type heldWake struct {
	site   string
	raised wakeRaised
}

func raiseEveryWake(t *testing.T, rig *wakeCopiesRig, project string) []heldWake {
	t.Helper()
	var raised []heldWake
	for _, producer := range wakeProducers() {
		raised = append(raised, heldWake{producer.site, producer.raise(t, rig, project)})
	}
	return raised
}

// requireHeldOwed fails unless no copy of each wake is stored on any lane and each stays owed.
func requireHeldOwed(t *testing.T, when string, rig *wakeCopiesRig, held []heldWake) {
	t.Helper()
	for _, wake := range held {
		if copies := storedWakeCopies(t, rig.harness.client, wake.raised.kind, wake.raised.name); len(copies) != 0 {
			t.Errorf("%s, %s: %s is private and %s leaves it out, but the stream holds %v; want no copy on any lane",
				wake.site, when, unlistedPrivateProject, config.PrivateWakeProjectsEnvVar, copies)
		}
		if owed := raisedOwed(t, rig.deps.handoff, wake.raised); owed != 1 {
			t.Errorf("%s, %s: the bucket keeps %d owed wakes for %s, want the wake kept owed", wake.site, when, owed, wake.raised.name)
		}
	}
}

// A project the private-projects bucket names private and ENVOY_PRIVATE_WAKE_PROJECTS leaves out
// gets no wake on the shared subject or its public lane from any producer, nor a wake whose
// session's project is not known yet: each stays owed across retries, also once that session's
// entry names the project. The listener counts the project in its alert series and logs it once.
func TestAPrivateProjectTheListLeavesOutHasEveryWakeKeptOwedOnNoLane(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	h := rig.deps.handoff
	private := newPrivateProjects(nil, rig.deps.delivery.logger)
	unlisted := holdWakesBy(t, h, private)
	if got := unlisted(); got != 0 {
		t.Errorf("%s = %d before any read of the private projects, want 0", unlistedSeries, got)
	}
	private.recordRead([]string{unlistedPrivateProject}, "")
	if got := unlisted(); got != 1 {
		t.Errorf("%s = %d after a read naming %s private, which %s leaves out; want 1", unlistedSeries, got, unlistedPrivateProject, config.PrivateWakeProjectsEnvVar)
	}

	held := raiseEveryWake(t, rig, wakeRowProject)
	follower, topic := "ses_unlisted_unresolved_"+id.New(), owedTopic("unlisted-unresolved")
	putStoppedFollower(t, rig.harness, follower, topic)
	rig.deliverFollowed(t, rig.cfg(), topic)
	held = append(held, heldWake{"a followed wake whose session has no registry entry yet", followedRaised(follower, topic)})
	requireHeldOwed(t, "as raised", rig, held)

	rig.agentOf(t, follower, wakeRowProject)
	retryOwedWakes(t, h)
	requireHeldOwed(t, "after a retry, once the unresolved session's entry names "+unlistedPrivateProject, rig, held)

	if lines := heldPrivateLines(rig.harness.logs.String(), unlistedPrivateProject); lines != 1 {
		t.Errorf("the listener logged %q for %s %d times over %d held wakes, want once", heldPrivateLine, unlistedPrivateProject, lines, len(held))
	}
	if got := unlisted(); got != 1 {
		t.Errorf("%s = %d while %s's wakes are held, want 1", unlistedSeries, got, unlistedPrivateProject)
	}
}

// The listener that starts with the project on ENVOY_PRIVATE_WAKE_PROJECTS stores each wake an
// earlier start held for it on the project's private lane, once, and on no other lane.
func TestAWakeHeldForAnUnlistedPrivateProjectReachesItsPrivateLaneOnceTheListNamesIt(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	logger := rig.deps.delivery.logger
	private := newPrivateProjects(nil, logger)
	holdWakesBy(t, rig.deps.handoff, private)
	private.recordRead([]string{unlistedPrivateProject}, "")
	held := raiseEveryWake(t, rig, wakeRowProject)
	requireHeldOwed(t, "before the restart", rig, held)

	restarted := restartedHandoff(t, rig)
	routePrivateWakes(t, restarted, unlistedPrivateProject)
	read := newPrivateProjects(nil, logger)
	unlisted := holdWakesBy(t, restarted, read)
	read.recordRead([]string{unlistedPrivateProject}, "")
	if got := unlisted(); got != 0 {
		t.Errorf("%s = %d where %s names %s, want 0", unlistedSeries, got, config.PrivateWakeProjectsEnvVar, unlistedPrivateProject)
	}
	for sweep := 1; sweep <= 2; sweep++ {
		handoffClock(t, restarted).Advance(owedRetryMax)
		sweepOwedWakes(t, restarted)
		for _, wake := range held {
			what := fmt.Sprintf("%s, sweep %d of the start that lists %s", wake.site, sweep, unlistedPrivateProject)
			requirePrivateWakeAlone(t, what, storedWakeCopies(t, rig.harness.client, wake.raised.kind, wake.raised.name), wake.raised, owedPrivateLane)
			if owed := raisedOwed(t, restarted, wake.raised); owed != 0 {
				t.Errorf("%s: the bucket keeps %d owed wakes for %s, want none once its copy is stored", what, owed, wake.raised.name)
			}
		}
	}
}

// A project Dispatch makes private while the listener runs is held from the listener's next read
// of the bucket, with no restart, and stays held while a later read fails.
func TestAProjectMadePrivateWhileTheListenerRunsHasItsWakesHeldWithoutARestart(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	client := rig.harness.client
	bucket := createSyncedBucket(t, client.JS())
	private := newPrivateProjects(client.Connection, rig.deps.delivery.logger)
	unlisted := holdWakesBy(t, rig.deps.handoff, private)
	private.refresh(testwait.Context(t))
	if got := unlisted(); got != 0 {
		t.Errorf("%s = %d while the bucket names no project, want 0", unlistedSeries, got)
	}
	followed := wakeProducerAt(t, "followed_wake.go reportFollowedWakes: a message on a topic a stopped session follows")
	public := followed.raise(t, rig, wakeRowProject)
	requireOneWakeOnEachSubject(t, "a wake while "+unlistedPrivateProject+" is public", storedWakeCopies(t, client, public.kind, public.name), public, wakeRowProjectSubject)

	if _, err := bucket.Put(unlistedPrivateProject, []byte("private")); err != nil {
		t.Fatalf("mark %s private in %s: %v", unlistedPrivateProject, bus.PrivateProjectsBucket, err)
	}
	private.refresh(testwait.Context(t))
	if got := unlisted(); got != 1 {
		t.Errorf("%s = %d after the read that finds %s private, want 1", unlistedSeries, got, unlistedPrivateProject)
	}
	requireHeldOwed(t, "after the read that finds the project private", rig, raiseEveryWake(t, rig, wakeRowProject))

	if err := bucket.Delete(bus.PrivateProjectsSyncedKey); err != nil {
		t.Fatalf("delete %s's completion marker: %v", bus.PrivateProjectsBucket, err)
	}
	private.refresh(testwait.Context(t))
	if _, readable := private.current(); readable {
		t.Fatal("the listener still reads the private projects after their completion marker went, want the read to fail")
	}
	requireHeldOwed(t, "while the bucket cannot be read", rig, raiseEveryWake(t, rig, wakeRowProject))
	if lines := heldPrivateLines(rig.harness.logs.String(), unlistedPrivateProject); lines != 1 {
		t.Errorf("the listener logged %q for %s %d times, want once", heldPrivateLine, unlistedPrivateProject, lines)
	}
}

// A public project's wakes keep the shared subject and the project's lane while the bucket names
// another project private that ENVOY_PRIVATE_WAKE_PROJECTS leaves out, and only that project is
// counted and logged.
func TestAPublicProjectsWakesKeepTheirLanesWhileAnotherProjectIsHeld(t *testing.T) {
	t.Parallel()
	const other = "VAULT"
	rig := newWakeCopiesRig(t)
	private := newPrivateProjects(nil, rig.deps.delivery.logger)
	unlisted := holdWakesBy(t, rig.deps.handoff, private)
	private.recordRead([]string{other}, "")
	for _, wake := range raiseEveryWake(t, rig, wakeRowProject) {
		requireOneWakeOnEachSubject(t, wake.site+", while "+other+" is held", storedWakeCopies(t, rig.harness.client, wake.raised.kind, wake.raised.name),
			wake.raised, wakeRowProjectSubject)
		if owed := raisedOwed(t, rig.deps.handoff, wake.raised); owed != 0 {
			t.Errorf("%s: the bucket keeps %d owed wakes for %s, want none", wake.site, owed, wake.raised.name)
		}
	}
	logs := rig.harness.logs.String()
	if held, public := heldPrivateLines(logs, other), heldPrivateLines(logs, strings.ToUpper(wakeRowProject)); held != 1 || public != 0 {
		t.Errorf("the listener logged %q %d times for %s and %d times for the public %s, want once and never", heldPrivateLine, held, other, public, strings.ToUpper(wakeRowProject))
	}
	if got := unlisted(); got != 1 {
		t.Errorf("%s = %d, want 1: %s alone", unlistedSeries, got, other)
	}
}
