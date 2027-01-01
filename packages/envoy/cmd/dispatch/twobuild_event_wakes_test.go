//go:build twobuild

package main

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestAWriteOfEachBuildReachesALiveReaderOfTheOther: while a release rolls, the previous release's
// server and this build's serve one database, where no write notifies and each server reads the event
// log for itself (events.LogWaker). An issue that either of them creates reaches a live reader of each
// within a second of the write's answer.
func TestAWriteOfEachBuildReachesALiveReaderOfTheOther(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	t.Logf("the previous build is %s", builds.build.commit)
	project := uniqueProjectKey(t, "WK")
	previous.createProject(t, project, "Wakes across builds")
	meter := testwait.StartStallMeter(t)
	sides := []struct {
		name    string
		process *dispatchProcess
		live    *liveFrames
	}{{name: builds.previousName(), process: previous}, {name: builds.currentName(), process: current}}
	for i := range sides {
		sides[i].live = sides[i].process.openLiveFrames(t)
		sides[i].live.subscribe(t, "events", map[string]any{"kind": "events"})
		sides[i].live.await(t, "the start of the feed of the "+sides[i].name, func(frame liveFrame) bool { return frame.sub == "events" })
	}
	for _, writer := range sides {
		key, _ := writer.process.createIssueIn(t, project, "Written by the "+writer.name, "one paragraph")
		written := time.Now()
		for _, reader := range sides {
			what := "the issue that the " + writer.name + " created, on the feed of the " + reader.name
			reader.live.await(t, what, func(frame liveFrame) bool {
				return frame.event.Type == "issue.created" && frame.event.IssueKey == key
			})
			testwait.OnTimeWithin(t, meter, what, written, time.Second, 0)
		}
	}
}
