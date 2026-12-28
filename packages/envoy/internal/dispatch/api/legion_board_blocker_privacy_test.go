package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type blockedAcrossProjects struct {
	rig                *hubRig
	held, blocker, ask string
}

func newBlockedAcrossProjects(t *testing.T) blockedAcrossProjects {
	t.Helper()
	handler, database, deps := newTestServer(t, testServerOptions{})
	world := blockedAcrossProjects{rig: hubOn(t, handler, database, deps, newStillHubClock(), nil)}
	seedLegionProjects(t, handler, "SEEN", "HIDE")
	nameLegionDaemon(t, handler, "SEEN", "http://legion-seen.internal:13370")
	world.held = seedLegionIssue(t, database, "SEEN", 1, "Held by work of another project", "a", nil, "")
	world.blocker = seedLegionIssue(t, database, "HIDE", 1, "The work that holds it", "a", nil, "")
	world.ask = createSessionAsk(t, handler, world.blocker, "Which way?")
	at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	seedLegionObservation(t, database, "SEEN", world.held, legion.FieldPhase, `"awaiting_person"`, at)
	seedLegionObservation(t, database, "SEEN", world.held, legion.FieldWaitingOn, fmt.Sprintf(`{"kind":"ask","ask":%q}`, world.ask), at)
	seedMember(t, database, deps, "limited@example.com", "restricted", "SEEN")
	seedMember(t, database, deps, "full@example.com", "full", "")
	return world
}

func (world blockedAcrossProjects) liveBoard(t *testing.T, login string) []byte {
	t.Helper()
	caller := model.BrowserActor(login)
	viewer, err := world.rig.hub.server.viewerOf(t.Context(), caller)
	if err != nil {
		t.Fatalf("read the projects %s sees: %v", login, err)
	}
	caller.Viewer = &viewer
	frame := subscribeFrame(legionIssueSub, legionView("SEEN"))
	frame.Caller, frame.readerEpoch, frame.Visible = caller, world.rig.hub.server.socketAccess.Epoch(), viewer.Sees
	conn := newFakeLiveConn()
	world.rig.hub.Subscribe(conn, frame)
	passLegionDue(t, world.rig)
	return conn.snapshot(t, legionIssueSub).Body
}

// TestALegionCardThatAHiddenIssueBlocksSaysThatItIsBlocked reads one board while every project is public, and again once the
// blocker's project is private. A card keeps its column and the word for its wait for every reader, on the route and in the live
// view, whether or not the daemon's line names the blocker. A reader outside the blocker's project finds it nowhere in the answer.
func TestALegionCardThatAHiddenIssueBlocksSaysThatItIsBlocked(t *testing.T) {
	t.Parallel()
	for name, lineEnd := range map[string]string{"the line names the blocker": `,"HIDE-1"`, "the line does not name it": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			world := newBlockedAcrossProjects(t)
			database := world.rig.database
			at := time.Date(2026, 12, 20, 9, 1, 0, 0, time.UTC)
			phases := []string{legion.PhaseAdmitted, legion.PhaseAdmitted, legion.PhaseAdmitted, legion.PhaseImplementing, legion.PhaseAwaitingChildren}
			for index, phase := range phases {
				number := index + 2
				key := seedLegionIssue(t, database, "SEEN", number, fmt.Sprintf("Card %d", number), fmt.Sprintf("b%d", number), nil, "")
				seedLegionObservation(t, database, "SEEN", key, legion.FieldPhase, fmt.Sprintf("%q", phase), at)
			}
			child := seedLegionIssue(t, database, "HIDE", 2, "The open child", "c", nil, "SEEN-6")
			seedLegionObservation(t, database, "SEEN", child, legion.FieldPhase, fmt.Sprintf("%q", legion.PhaseAdmitted), at)
			seedLegionObservation(t, database, "SEEN", child, legion.FieldTree, `"SEEN-6"`, at)
			seedLegionObservation(t, database, "SEEN", legion.AdmissionKey, legion.FieldAdmission, `{"cap":1,"active":[],"waiting":["SEEN-4","SEEN-5"`+lineEnd+`],
				"blocked":[{"issue":"SEEN-2","blockedBy":["HIDE-1"]},{"issue":"SEEN-3","blockedBy":["HIDE-1","SEEN-4"]},
				{"issue":"SEEN-6","blockedBy":["HIDE-2"]}]}`, at)

			named := map[string]string{
				"SEEN-1": `awaiting_person: person [], 0 children`,
				"SEEN-2": `queue: blocked ["HIDE-1"], 0 children`,
				"SEEN-3": `queue: blocked ["HIDE-1","SEEN-4"], 0 children`,
				"SEEN-4": `queue: ready [], 0 children`,
				"SEEN-5": `implementing: slot [], 0 children`,
				"SEEN-6": `awaiting_children: blocked ["HIDE-2"], 1 children`,
			}
			unnamed := maps.Clone(named)
			unnamed["SEEN-2"] = `queue: blocked [], 0 children`
			unnamed["SEEN-3"] = `queue: blocked ["SEEN-4"], 0 children`
			unnamed["SEEN-6"] = `awaiting_children: blocked [], 0 children`

			requireBoard := func(what string, body []byte, want map[string]string, hides bool) {
				t.Helper()
				var board legionBoardResponse
				if err := json.Unmarshal(body, &board); err != nil {
					t.Fatalf("%s: %v: %s", what, err, body)
				}
				got := map[string]string{}
				for _, column := range board.Columns {
					for _, card := range column.Cards {
						if card.Waiting == nil {
							got[card.Key] = column.ID + ": waits for nothing"
							continue
						}
						lists := [][]string{card.BlockedBy, card.Needs, card.Waiting.BlockedBy, card.Waiting.Needs}
						blockers, _ := json.Marshal(lists[0])
						for _, list := range lists[1:] {
							if other, _ := json.Marshal(list); string(other) != string(blockers) {
								t.Errorf("%s: %s names its blockers as %s and as %s", what, card.Key, blockers, other)
							}
						}
						got[card.Key] = fmt.Sprintf("%s: %s %s, %d children", column.ID, card.Waiting.Reason, blockers, card.Children)
					}
				}
				if !maps.Equal(got, want) {
					t.Errorf("%s shows the cards\n%v\nwant\n%v", what, got, want)
				}
				if board.Header.QueueLength != 3 {
					t.Errorf("%s: a queue of %d, want 3", what, board.Header.QueueLength)
				}
				for _, secret := range []string{"HIDE", "The work that holds it", "The open child", world.ask} {
					if hides && strings.Contains(string(body), secret) {
						t.Errorf("%s holds %q of a hidden issue: %s", what, secret, body)
					}
				}
			}
			requireBoards := func(when string, hidden bool) {
				t.Helper()
				for _, login := range []string{"alice", "full@example.com", "limited@example.com"} {
					hides := login == "limited@example.com" || hidden && login != "alice"
					want := named
					if hides {
						want = unnamed
					}
					for _, version := range []string{"v1", "v2"} {
						path := "/api/" + version + "/projects/SEEN/legion/board"
						response := dispatchRequest(t, world.rig.handler, http.MethodGet, path, nil, login)
						requireTaken(t, login+" reads "+path, response, http.StatusOK)
						requireBoard(when+", GET "+path+" as "+login, response.Body.Bytes(), want, hides)
					}
					live := world.liveBoard(t, login)
					requireBoard(when+", the live view of "+login, live, want, hides)
				}
			}
			requireBoards("with every project public", false)
			takeProjectFromTheReader(t, database, world.rig.deps.Events, "HIDE")
			requireBoards("with the blocker's project private", true)
		})
	}
}

// TestALegionBoardCountsNoHiddenIssue puts a hidden P0 issue in a slot, above a visible one that takes its priority from it. The
// board of a reader outside its project counts one slot, one P0 issue and no tree, keeps the visible card's priority without
// saying whose it is, and gives the card its own tree. The owner's board counts and names both.
func TestALegionBoardCountsNoHiddenIssue(t *testing.T) {
	t.Parallel()
	world := newBlockedAcrossProjects(t)
	database := world.rig.database
	at := time.Date(2026, 12, 20, 9, 1, 0, 0, time.UTC)
	legionExec(t, database, `update issues set priority = 0 where key = $1`, world.blocker)
	legionExec(t, database, `update issues set parent_key = $1 where key = $2`, world.blocker, world.held)
	seedLegionObservation(t, database, "SEEN", world.held, legion.FieldTree, fmt.Sprintf("%q", world.blocker), at)
	seedLegionObservation(t, database, "SEEN", legion.AdmissionKey, legion.FieldAdmission,
		fmt.Sprintf(`{"cap":3,"p0Holders":2,"active":[%[1]q,%[2]q],"trees":[%[1]q]}`, world.blocker, world.held), at)
	takeProjectFromTheReader(t, database, world.rig.deps.Events, "HIDE")

	inside := fmt.Sprintf(`2 of 3 slots, 2 P0, 1 trees; priority 0 from %q in tree %[1]s`, world.blocker)
	outside := fmt.Sprintf(`1 of 3 slots, 1 P0, 0 trees; priority 0 from "" in tree %s`, world.held)
	for login, want := range map[string]string{"alice": inside, "full@example.com": outside, "limited@example.com": outside} {
		bodies := map[string][]byte{"the live view": world.liveBoard(t, login)}
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/projects/SEEN/legion/board"
			response := dispatchRequest(t, world.rig.handler, http.MethodGet, path, nil, login)
			requireTaken(t, login+" reads "+path, response, http.StatusOK)
			bodies["GET "+path] = response.Body.Bytes()
		}
		for what, body := range bodies {
			var board legionBoardResponse
			if err := json.Unmarshal(body, &board); err != nil {
				t.Fatalf("%s of %s: %v: %s", what, login, err, body)
			}
			card := legionCard(t, board, world.held)
			if board.Header.SlotCap == nil || board.Header.P0Holders == nil || card.ResolvedPriority == nil {
				t.Fatalf("%s of %s lacks a number: %s", what, login, body)
			}
			from := ""
			if card.PriorityFrom != nil {
				from = *card.PriorityFrom
			}
			got := fmt.Sprintf("%d of %d slots, %d P0, %d trees; priority %d from %q in tree %s", board.Header.SlotsInUse, *board.Header.SlotCap,
				*board.Header.P0Holders, board.Header.Trees, *card.ResolvedPriority, from, card.Tree)
			if got != want {
				t.Errorf("%s of %s gives %s, want %s", what, login, got, want)
			}
			if login != "alice" && strings.Contains(string(body), "HIDE") {
				t.Errorf("%s of %s names the hidden project: %s", what, login, body)
			}
		}
	}
}
