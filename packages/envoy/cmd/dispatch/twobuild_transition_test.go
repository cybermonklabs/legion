//go:build twobuild

// The transition half of the two-build suite: what this tree's page admission does while a
// process of an earlier build is live beside this tree's, and what it does once that process has
// left the registry. Its rows run the previous release, which a roll replaces
// (twobuild_harness_test.go holds the harness the builds start with, and
// twobuild_documents_test.go the page parameters and the socket a page opens).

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

// fleetDepartureSlack is what the wait below allows a loaded runner on top of the registry's own
// window, and fleetPollInterval how often it reads the registry. The wait is never slept through:
// a process stopped as a deploy stops it deletes its row at the end of its HTTP drain, so the
// row is usually gone by the first read.
const (
	fleetDepartureSlack = 5 * time.Second
	fleetPollInterval   = 200 * time.Millisecond
)

// fleetDepartureBound is how long a stopped process's row may still count as live: a live window
// after its last heartbeat (processes.LiveWindow), which may itself have been one heartbeat
// before it stopped (processes.HeartbeatInterval), and the slack above. A process that
// deregisters leaves at once and is well inside it; one killed without deregistering spends it.
func fleetDepartureBound() time.Duration {
	return processes.LiveWindow + processes.HeartbeatInterval + fleetDepartureSlack
}

// readOnlyEditSettle is how long an edit sent through a read-only socket is given to appear
// anywhere before the row reads the document again: past the document service's own settle delay
// (two seconds), so an edit the server took would be in the text by then.
const readOnlyEditSettle = 4 * time.Second

// transitionSeed is the document the row seeds, one paragraph a replacement is made over
// (replaceText), and transitionRender what a build renders it as.
const (
	transitionSeed   = "before"
	transitionRender = transitionSeed + "\n"
)

// openPageEditor connects an editor to artifactID's room on server with page's parameters - the
// query a dashboard of that build opens its document socket with, schema_creatable included - and
// returns once the editor's copy renders want. It is dispatchProcess.openEditor
// (shutdown_test.go) for a page whose numbers are not the answering process's own.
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

// waitForThePreviousBuildToLeaveTheFleet reads the registry until the current build's process is
// the only live row, and returns how long that took. It counts rows rather than reading their
// numbers, since a previous build that registers this build's own numbers leaves the fleet's
// numbers as they were. It polls rather than sleeps, and gives up at fleetDepartureBound.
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

// requireDocumentUnchanged fails unless both builds still render the document as want, and names
// what landed where they do not.
func requireDocumentUnchanged(t *testing.T, builds *twoBuilds, artifactID, want, when string) {
	t.Helper()
	for _, side := range []*dispatchProcess{builds.current(), builds.previous()} {
		if got := side.documentText(t, artifactID); got != want {
			t.Fatalf("%s: the %s renders the document as\n%q\nwant it untouched:\n%q", when, builds.buildName(side), got, want)
		}
	}
}

// requireEditLands waits until server renders the document as want, and fails at 30 seconds,
// naming what it renders instead and when the edit was made.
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

// requirePageAcrossTheDeparture drives the transition a rolling release makes, with a process of
// each build started. While both are live, a document socket of page is admitted read-only by the
// process of either build, and an edit through the one on this tree's process lands nowhere. Once
// the previous build's process has stopped and its row has left the registry, the socket a reload
// opens - the same page, the same numbers - is admitted writable by this tree's process, and an
// edit through it lands.
//
// The wait for the row to leave is bounded by the registry's own numbers (fleetDepartureBound)
// and polled: a process stopped as a deploy stops it deletes its row at the end of its HTTP
// drain, so it leaves at once, and only a process killed without deregistering spends the window.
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

// The roll is main's: while the previous release lives, a page that presents this build's numbers
// (thisBuildsPage) creates what the previous release does not read, so the admission rule of the
// live fleet (admittedScope) admits it read-only on a process of either build, and once the
// previous release has stopped, this build's process admits it writable
// (requirePageAcrossTheDeparture). The row skips beside a previous release that reads this build's
// block schema version, beside which no read-only window opens.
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
