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

func admissionRecheck() time.Duration {
	return processes.LiveWindow + fleetDepartureSlack
}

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

func requirePageAcrossTheDeparture(t *testing.T, builds *twoBuilds, page pageParameters, whileLive string) {
	t.Helper()
	current := builds.current()
	project := uniqueProjectKey(t, "XBT")
	current.createProject(t, project, "Two builds, one leaving")
	_, artifactID := createDocument(t, current, project, "The fleet changes under an open page", transitionRender)

	socket := openDocumentSocket(t, current, artifactID, page)
	if socket.scope != whileLive {
		t.Fatalf("with the %s live, the current build admits a socket of its own page (%s) as %q, want %q",
			builds.previousName(), page, socket.scope, whileLive)
	}

	editor := openPageEditor(t, current, artifactID, page, transitionRender)
	text := transitionSeed
	if whileLive == readOnlyScope {
		const refused = "typed while the previous build was live"
		replaceText(t, editor, transitionSeed, refused)
		time.Sleep(readOnlyEditSettle)
		requireDocumentUnchanged(t, builds, artifactID, transitionRender, "an edit sent through the read-only socket")
	} else {
		text = "typed while the previous build was live"
		replaceText(t, editor, transitionSeed, text)
		requireEditLands(t, current, artifactID, text+"\n", "while the previous build was live")
		time.Sleep(admissionRecheck())
	}
	if socket.closed() {
		t.Errorf("the current build closed the socket it admitted %s while the %s was live: %v", whileLive, builds.previousName(), socket.endErr)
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

	writing := openPageEditor(t, current, artifactID, page, text+"\n")
	const landed = "typed once the previous build had gone"
	replaceText(t, writing, text, landed)
	requireEditLands(t, current, artifactID, landed+"\n", "once the previous build had gone")
	if reloaded.closed() {
		t.Errorf("the current build closed the socket it admitted writable: %v", reloaded.endErr)
	}
	if whileLive == writableScope && socket.closed() {
		t.Errorf("the current build closed the socket it admitted writable while the %s was live, once that build had left: %v",
			builds.previousName(), socket.endErr)
	}
}

// The previous release, the build a roll replaces, is admitted by the numbers it registers. When
// they are this tree's own - every roll that leaves the document schema manifest as it was - the
// live fleet reads as this tree alone, so this tree's page is writable from its first socket, an
// edit through it lands while both builds are live, and the socket stays open through a check of
// the fleet and through the previous build's departure: a roll that changes no schema opens no
// read-only window. A previous release with other numbers opens the window the admission rule
// states (admittedScope, twobuild_documents_test.go) while it lives, and the page is writable once it has
// left (requirePageAcrossTheDeparture). The row runs whichever the previous release is and skips
// neither case, since a skip would hide a window that wrongly opens or wrongly stays shut.
func TestThisBuildsPageIsAdmittedByThePreviousReleasesNumbersWhileItLives(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	builds.startPrevious(t, nil)
	builds.startCurrent(t, nil)
	this := builds.documentSides(t)[1]

	fleet := builds.fleet(t)
	ownNumbers := fleet.minVersion == this.manifest.Version && fleet.maxCreatable == this.page.creatable
	whileLive := admittedScope(this, this, fleet)
	if ownNumbers {
		whileLive = writableScope
	}
	t.Logf("with the %s live, the fleet reads version %d and creates up to %d, and this build reads %d and creates up to %d (the fleet reads as this build alone: %t), so its page is admitted %s",
		builds.previousName(), fleet.minVersion, fleet.maxCreatable, this.manifest.Version, this.page.creatable, ownNumbers, whileLive)
	requirePageAcrossTheDeparture(t, builds, this.page, whileLive)

	if alone := builds.fleet(t); alone.minVersion != this.manifest.Version || alone.maxCreatable != this.page.creatable {
		t.Errorf("with the current build alone, the fleet reads version %d and creates up to %d, but its manifest reads %d and creates up to %d: the row compared the fleet with numbers this build does not register",
			alone.minVersion, alone.maxCreatable, this.manifest.Version, this.page.creatable)
	}
}
