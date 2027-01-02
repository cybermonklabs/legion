//go:build editorengine && multiprocess && testhooks && twobuild

package main

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheReleaseBeforeAndTheSwitchServeOneDocument(t *testing.T) {
	t.Parallel()
	builds := newTwoBuildsOf(t, openPreviousBuild(t))
	dispatchSlots.reserve(t, 2)
	builds.startPrevious(t, map[string]string{editorCodeSetting: "off"})
	builds.startCurrent(t, map[string]string{editorCodeSetting: "on"})
	requests := testwait.Context(t)
	builds.previous().requests, builds.current().requests = requests, requests
	project := uniqueProjectKey(t, "SWI")
	builds.previous().createProject(t, project, "Two builds")
	_, artifactID := builds.previous().createIssueIn(t, project, "One document", "Typed in both.")
	ledger := newMarkerLedger()
	var browsers []*statusPeer
	processes := []*dispatchProcess{builds.previous(), builds.current()}
	for _, process := range processes {
		browser := openStatusPeer(t, process, dispatchTestLogin, artifactID)
		ledger.countBrowser(browser)
		browsers = append(browsers, browser)
	}
	for range acknowledgedEach {
		for index, browser := range browsers {
			browser.send(t, ledger.marker(browserWriter))
			marker := ledger.marker(agentWriter)
			requireAgentWrite(t, processes[1-index], artifactID, marker)
			ledger.acknowledgeAgent(marker)
		}
	}
	for index, browser := range browsers {
		browser.awaitTally(t, fmt.Sprintf("the answer to every edit of browser %d", index+1),
			func(tally browserTally) bool { return tally.pending == 0 })
	}
	counts := ledger.count(t, storedText(t, builds.dispatchPair, artifactID))
	if t.Log(counts.line(t)); counts.missing != 0 || counts.twice != 0 || counts.unacknowledged != 0 {
		t.Errorf("of the edits typed in both processes %d are missing, %d stored twice and %d not acknowledged, want none of each:\n%s",
			counts.missing, counts.twice, counts.unacknowledged, builds.buffers())
	}
}
