//go:build twobuild

package main

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
)

const (
	fleetDepartureSlack = 5 * time.Second
	fleetPollInterval   = 200 * time.Millisecond
)

func fleetDepartureBound() time.Duration {
	return processes.LiveWindow + processes.HeartbeatInterval + fleetDepartureSlack
}

const readOnlyEditSettle = 4 * time.Second

const (
	transitionSeed   = "before"
	transitionRender = transitionSeed + "\n"
)

func openPageEditor(t *testing.T, server *dispatchProcess, artifactID string, page pageParameters, want string) *docstest.Peer {
	t.Helper()
	address := "ws://127.0.0.1:" + strconv.Itoa(server.port) + "/ws/doc/" + artifactID + "?" + page.query.Encode()
	editor := docstest.Dial(t, address, http.Header{"X-Dispatch-User": {dispatchTestLogin}}, artifactID, crdt.New())
	if _, err := editor.AwaitAuthentication(t, page.token); err != nil {
		t.Fatalf("authenticate the page editor (%s): %v:\n%s", page, err, server.Output.String())
	}
	deadline := time.After(10 * time.Second)
	for markdown(editor) != want {
		if err := editor.AskForDocument(); err != nil {
			t.Fatalf("ask the room for the document: %v", err)
		}
		select {
		case <-editor.Answers:
		case <-editor.Ended:
			t.Fatalf("the editor's connection closed before the room sent the document:\n%s", server.Output.String())
		case <-deadline:
			t.Fatalf("the room never sent the editor the document:\n%s", server.Output.String())
		}
	}
	return editor
}

func waitForThePreviousBuildToLeaveTheFleet(t *testing.T, builds *twoBuilds) time.Duration {
	t.Helper()
	started := time.Now()
	for deadline := started.Add(fleetDepartureBound()); ; time.Sleep(fleetPollInterval) {
		fleet := builds.fleet(t)
		if fleet.live == 1 {
			return time.Since(started)
		}
		if time.Now().After(deadline) {
			t.Fatalf("the %s still counts as live %s after it stopped: the registry still holds %d live rows, past a live window (%s), a heartbeat (%s) and %s of slack",
				builds.previousName(), time.Since(started), fleet.live, processes.LiveWindow, processes.HeartbeatInterval, fleetDepartureSlack)
		}
	}
}

func requireDocumentUnchanged(t *testing.T, builds *twoBuilds, artifactID, want, when string) {
	t.Helper()
	for _, side := range []*dispatchProcess{builds.current(), builds.previous()} {
		if got := side.documentText(t, artifactID); got != want {
			t.Fatalf("%s: the %s renders the document as\n%q\nwant it untouched:\n%q", when, builds.buildName(side), got, want)
		}
	}
}

func requireEditLands(t *testing.T, server *dispatchProcess, artifactID, want, when string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		got := server.documentText(t, artifactID)
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the edit made through the writable socket %s never landed: the current build renders\n%q\nwant\n%q", when, got, want)
		}
		time.Sleep(fleetPollInterval)
	}
}

func requirePageAcrossTheDeparture(t *testing.T, builds *twoBuilds, page pageParameters) {
	t.Helper()
	current := builds.current()
	project := uniqueProjectKey(t, "XBT")
	current.createProject(t, project, "Two builds, one leaving")
	_, artifactID := createDocument(t, current, project, "The fleet changes under an open page", transitionRender)

	for _, side := range []*dispatchProcess{builds.previous(), current} {
		if socket := openDocumentSocket(t, side, artifactID, page); socket.scope != readOnlyScope {
			t.Fatalf("with the %s live, the %s admits a socket of this build's page (%s) as %q, want %q",
				builds.previousName(), builds.buildName(side), page, socket.scope, readOnlyScope)
		}
	}
	socket := openDocumentSocket(t, current, artifactID, page)
	editor := openPageEditor(t, current, artifactID, page, transitionRender)
	replaceText(t, editor, transitionSeed, "typed while the previous build was live")
	time.Sleep(readOnlyEditSettle)
	requireDocumentUnchanged(t, builds, artifactID, transitionRender, "an edit sent through the read-only socket")
	if socket.closed() {
		t.Errorf("the current build closed the socket it admitted read-only while the %s was live: %v", builds.previousName(), socket.endErr)
	}
	editor.Close()

	stop(t, builds.previous())
	waited := waitForThePreviousBuildToLeaveTheFleet(t, builds)
	t.Logf("the %s left the fleet %s after its stop, inside the bound of %s (a live window, a heartbeat and %s of slack)",
		builds.previousName(), waited.Round(time.Millisecond), fleetDepartureBound(), fleetDepartureSlack)

	reloaded := openDocumentSocket(t, current, artifactID, page)
	if reloaded.scope != writableScope {
		t.Fatalf("once the %s had left the fleet, the current build admits a socket of the same page (%s) as %q, want %q",
			builds.previousName(), page, reloaded.scope, writableScope)
	}

	writing := openPageEditor(t, current, artifactID, page, transitionRender)
	const landed = "typed once the previous build had gone"
	replaceText(t, writing, transitionSeed, landed)
	requireEditLands(t, current, artifactID, landed+"\n", "once the previous build had gone")
	if reloaded.closed() {
		t.Errorf("the current build closed the socket it admitted writable: %v", reloaded.endErr)
	}
}

func TestThisBuildsPageIsAdmittedReadOnlyWhileThePreviousReleaseLives(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	skipBesideThisRelease(t, builds.build, "a read-only window while the previous release lives")
	dispatchSlots.reserve(t, 2)
	builds.startPrevious(t, nil)
	builds.startCurrent(t, nil)
	page := thisBuildsPage()
	fleet := builds.fleet(t)
	t.Logf("with the %s live, the fleet reads version %d and creates up to %d, and this build's page presents %d and %d",
		builds.previousName(), fleet.minVersion, fleet.maxCreatable, page.version, page.creatable)
	requirePageAcrossTheDeparture(t, builds, page)

	if alone := builds.fleet(t); alone.minVersion != page.version || alone.maxCreatable != page.creatable {
		t.Errorf("with the current build alone, the fleet reads version %d and creates up to %d, but this build's page presents %d and %d: the row presented numbers this build does not register",
			alone.minVersion, alone.maxCreatable, page.version, page.creatable)
	}
}
