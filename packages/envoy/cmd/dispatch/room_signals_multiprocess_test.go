//go:build multiprocess && testhooks

package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	rolesSignalWithin = 15 * time.Second
	rolesSignalMarker = "written-by-the-api-role"

	rolesSignalPremortem = `## Verdict

The room must close.

## Risk 0, a room stays writable

- **Early warning:** The room stays open.
- **Prevention:** Publish the retirement after its commit.

## What a world-class implementation looks like

Each idle room closes.

## The smallest first slice that proves the model

Retire one document.
`
)

type rolesSignalChange struct {
	name          string
	admits, after string
	document      func(t *testing.T, writer *dispatchProcess, issue, spec string) string
	commit        func(t *testing.T, pair *dispatchPair, issue, artifactID string)
}

func setRolesSignalStatus(t *testing.T, writer *dispatchProcess, issue, status string) {
	t.Helper()
	writer.call(t, http.MethodPatch, "/api/v1/issues/"+issue, `{"status":"`+status+`"}`, http.StatusOK)
}

func createRolesSignalDocument(t *testing.T, writer *dispatchProcess, issue string, document map[string]string) (artifactID string) {
	t.Helper()
	answer := writer.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", jsonBody(t, document), http.StatusCreated)
	var created struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(answer, &created); err != nil || created.Artifact.ID == "" {
		t.Fatalf("read the document made on %s: %v: %s", issue, err, answer)
	}
	return created.Artifact.ID
}

var rolesSignalClose = rolesSignalChange{name: "close", admits: "read-write", after: "readonly",
	commit: func(t *testing.T, pair *dispatchPair, issue, _ string) {
		setRolesSignalStatus(t, pair.a, issue, "done")
	}}

var rolesSignalChanges = []rolesSignalChange{
	{name: "HTTP write", admits: "read-write", commit: func(t *testing.T, pair *dispatchPair, _, artifactID string) {
		roomProofHTTPAppend(t, pair.a, artifactID, rolesSignalMarker)
	}},
	{name: "deletion", admits: "read-write",
		document: func(t *testing.T, writer *dispatchProcess, issue, _ string) string {
			return createRolesSignalDocument(t, writer, issue, map[string]string{"name": "An untouched document.md"})
		},
		commit: func(t *testing.T, pair *dispatchPair, _, artifactID string) {
			pair.a.call(t, http.MethodDelete, "/api/v1/artifacts/"+artifactID, "", http.StatusNoContent)
		}},
	{name: "retirement", admits: "read-write",
		document: func(t *testing.T, writer *dispatchProcess, issue, _ string) string {
			return createRolesSignalDocument(t, writer, issue, map[string]string{"name": "A pre-mortem.md", "content": rolesSignalPremortem})
		},
		commit: func(t *testing.T, pair *dispatchPair, issue, artifactID string) {
			var slug string
			if err := pair.database.Pool.QueryRow(testwait.Context(t), `select slug from artifacts where id = $1`, artifactID).Scan(&slug); err != nil {
				t.Fatalf("read the pre-mortem's slug: %v", err)
			}
			pair.a.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts/"+slug+"/premortem-convert",
				`{"prevented_by":[{"risk":0,"checks":[],"reason":"No check is needed for the fixture's risk."}]}`, http.StatusOK)
		}},
	rolesSignalClose,
	{name: "reopen", admits: "readonly", after: "read-write",
		document: func(t *testing.T, writer *dispatchProcess, issue, spec string) string {
			setRolesSignalStatus(t, writer, issue, "done")
			return spec
		},
		commit: func(t *testing.T, pair *dispatchPair, issue, _ string) {
			setRolesSignalStatus(t, pair.a, issue, "todo")
		}},
}

type rolesSignalRoom struct {
	rolesSignalChange
	issue, artifactID string
	browser           *roomProofBrowser
}

func openRolesSignalRoom(t *testing.T, pair *dispatchPair, project string, change rolesSignalChange) rolesSignalRoom {
	t.Helper()
	issue, artifactID := pair.a.createIssueIn(t, project, "An idle room and one "+change.name, "Only the "+change.name+" changes.")
	if change.document != nil {
		artifactID = change.document(t, pair.a, issue, artifactID)
	}
	return rolesSignalRoom{rolesSignalChange: change, issue: issue, artifactID: artifactID,
		browser: currentRoomProofBrowserWithScope(t, pair.b, artifactID, "alice", change.admits)}
}

func (r rolesSignalRoom) requireReached(t *testing.T, pair *dispatchPair, started time.Time, since string) {
	t.Helper()
	if r.name == "HTTP write" {
		r.browser.contains(t, rolesSignalMarker)
	} else {
		testwait.Receive(t, r.name+": the idle room to close its socket", r.browser.ended)
	}
	took := time.Since(started)
	if took > rolesSignalWithin {
		t.Fatalf("%s: the room reached the stored state %s after %s, want within %s", r.name, took, since, rolesSignalWithin)
	}
	t.Logf("%s: the room reached the stored state %s after %s", r.name, took.Round(time.Millisecond), since)
	if r.after != "" {
		currentRoomProofBrowserWithScope(t, pair.b, r.artifactID, "alice", r.after)
	}
}

func (r rolesSignalRoom) requireUnchanged(t *testing.T, while string) {
	t.Helper()
	select {
	case <-r.browser.ended:
		t.Errorf("%s: the room closed %s", r.name, while)
	default:
	}
	if strings.Contains(renderDocument(r.browser.doc), rolesSignalMarker) {
		t.Errorf("%s: the room shows the write %s", r.name, while)
	}
}

// A new issue's spec owes a settlement, which reads the stored head into its room when it comes
// due, so none comes due here: it would show the rooms a write whose signal is held or lost.
func TestSignalsReachTheRoomsRole(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := newPair(t)
	pair.startEach(t, map[string]string{
		"DISPATCH_ROLES":             "api",
		"DISPATCH_TEST_SETTLE_DELAY": time.Hour.String(),
	}, map[string]string{
		"DISPATCH_ROLES":                 "rooms",
		"DISPATCH_TEST_SETTLE_DELAY":     time.Hour.String(),
		"DISPATCH_TEST_ROOM_REREAD":      "off",
		"DISPATCH_TEST_ROOM_DROP_LEGACY": strings.Join(legacyRoomStateChannels, ","),
	})
	project := uniqueProjectKey(t, "ROLE")
	pair.a.createProject(t, project, "Signals between the roles")

	setProcessRoomFaults(t, pair.a, processRoomFaults{DropSent: []string{"relay"}, Hold: []string{"signal"}})
	held := make([]rolesSignalRoom, 0, len(rolesSignalChanges))
	unsent := 0
	for _, change := range rolesSignalChanges {
		room := openRolesSignalRoom(t, pair, project, change)
		before := readProcessRoomFaults(t, pair.a).Held
		room.commit(t, pair, room.issue, room.artifactID)
		unsent = testwait.Until(t, change.name+": the api process to hold the signal of the committed change", func() (int, bool) {
			now := readProcessRoomFaults(t, pair.a).Held
			return now, now > before
		})
		held = append(held, room)
	}
	for _, room := range held {
		room.requireUnchanged(t, "while the api process held its signal, so another path than the signal reaches it")
	}
	if now := readProcessRoomFaults(t, pair.a).Held; now < unsent {
		t.Fatalf("the api process holds %d signals, want the %d it held before the rooms were read", now, unsent)
	}
	released := time.Now()
	setProcessRoomFaults(t, pair.a, processRoomFaults{DropSent: []string{"relay"}})
	for _, room := range held {
		room.requireReached(t, pair, released, "its signal was released")
	}

	for _, change := range rolesSignalChanges {
		room := openRolesSignalRoom(t, pair, project, change)
		started := time.Now()
		room.commit(t, pair, room.issue, room.artifactID)
		room.requireReached(t, pair, started, "its change was asked for")
	}
}

func TestAServerThatComesBackRereadsIdleRooms(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, nil)
	project := uniqueProjectKey(t, "BACK")
	pair.a.createProject(t, project, "An idle room learns what it missed")
	room := openRolesSignalRoom(t, pair, project, rolesSignalClose)
	setProcessRoomFaults(t, pair.a, processRoomFaults{DropSent: []string{"signal"}})
	setProcessRoomFaults(t, pair.b, processRoomFaults{DropLegacy: legacyRoomStateChannels, RereadOff: true})
	pair.proxy(pair.b).Cut()

	started := time.Now()
	room.commit(t, pair, room.issue, room.artifactID)
	room.requireUnchanged(t, "while its process had no bus and no reread")
	setProcessRoomFaults(t, pair.b, processRoomFaults{DropLegacy: legacyRoomStateChannels})
	pair.proxy(pair.b).Restore()
	room.requireReached(t, pair, started, "its change was asked for with the bus cut")
}
