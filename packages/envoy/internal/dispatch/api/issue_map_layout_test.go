package api

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// mapSeedTime is the moment from which the test nodes' updated_at count.
var mapSeedTime = time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)

// mapAt is mapSeedTime plus minutes.
func mapAt(minutes int) time.Time { return mapSeedTime.Add(time.Duration(minutes) * time.Minute) }

// mapLaneShapes writes each lane as its head's key ("-" for none), a colon, then each card as
// key@column, with the card's group in braces.
func mapLaneShapes(lanes []issueMapLane) []string {
	shapes := make([]string, 0, len(lanes))
	for _, lane := range lanes {
		head := "-"
		if lane.Head != nil {
			head = lane.Head.Key
		}
		parts := []string{head + ":"}
		for _, card := range lane.Cards {
			part := card.Key + "@" + strconv.Itoa(card.Column)
			if len(card.Group) > 0 {
				part += "{" + strings.Join(card.Group, ",") + "}"
			}
			parts = append(parts, part)
		}
		shapes = append(shapes, strings.Join(parts, " "))
	}
	return shapes
}

// mapCard is the drawn card of key, a head or a lane's card, and fails the test when the map
// draws none.
func mapCard(t *testing.T, answer issueMapResponse, key string) issueMapCard {
	t.Helper()
	for _, lane := range answer.Lanes {
		if lane.Head != nil && lane.Head.Key == key {
			return issueMapCard{issueMapHead: *lane.Head}
		}
		for _, card := range lane.Cards {
			if card.Key == key {
				return card
			}
		}
	}
	t.Fatalf("the map draws no card %s: %v", key, mapLaneShapes(answer.Lanes))
	return issueMapCard{}
}

func requireMapLanes(t *testing.T, answer issueMapResponse, want ...string) {
	t.Helper()
	if got := mapLaneShapes(answer.Lanes); !slices.Equal(got, want) {
		t.Fatalf("lanes = %q, want %q", got, want)
	}
}

func requireMapArrows(t *testing.T, answer issueMapResponse, want ...issueMapArrow) {
	t.Helper()
	if want == nil {
		want = []issueMapArrow{}
	}
	if answer.Arrows == nil || !slices.Equal(answer.Arrows, want) {
		t.Fatalf("arrows = %+v, want %+v", answer.Arrows, want)
	}
}

func requireMapJSON(t *testing.T, what string, value any, want string) {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %s: %v", what, err)
	}
	if string(encoded) != want {
		t.Fatalf("%s encodes as\n%s\nwant\n%s", what, encoded, want)
	}
}

// mapSeed is the seed below R. R's children are A in todo, B in in_progress and C
// in backlog; B's are B1 in done and B2 in in_progress; B2 has B2a, and C has C1 in todo. B2
// waits on B1, C1 on B2a, and A on X, an issue of another tree. The nodes come grandchildren
// first, so a layout that leans on their order reads them wrongly. B2a changed last, so it
// decides the active_at of B2 and of B. B2 is claimed and carries a priority of its own.
func mapSeed() ([]issueMapNode, []issueMapLink, map[string]issueMapOutsideIssue, *model.IssueClaim) {
	claim := &model.IssueClaim{Actor: model.Actor{ActorRecord: dispatchwire.ActorRecord{Kind: "agent", ID: "worker"}}, At: mapAt(5)}
	nodes := []issueMapNode{
		{Key: "B2a", Parent: "B2", Title: "B2a", Status: "todo", Rank: "f", UpdatedAt: mapAt(9)},
		{Key: "C1", Parent: "C", Title: "C1", Status: "todo", Rank: "g", UpdatedAt: mapAt(6)},
		{Key: "B1", Parent: "B", Title: "B1", Status: "done", Rank: "d", UpdatedAt: mapAt(4)},
		{Key: "B2", Parent: "B", Title: "B2", Status: "in_progress", Priority: new(1),
			ResolvedPriority: new(1), Rank: "e", Claim: claim, UpdatedAt: mapAt(5)},
		{Key: "A", Parent: "R", Title: "A", Status: "todo", Rank: "a", UpdatedAt: mapAt(1)},
		{Key: "B", Parent: "R", Title: "B", Status: "in_progress", Rank: "b", UpdatedAt: mapAt(2)},
		{Key: "C", Parent: "R", Title: "C", Status: "backlog", Rank: "c", UpdatedAt: mapAt(3)},
	}
	links := []issueMapLink{
		{Waiter: "B2", Target: "B1"},
		{Waiter: "C1", Target: "B2a"},
		{Waiter: "A", Target: "X"},
	}
	outside := map[string]issueMapOutsideIssue{"X": {Key: "X", Title: "Another tree", Status: "in_progress"}}
	return nodes, links, outside, claim
}

// The seed draws a first lane of A, lane B with B1 then B2, and lane C with C1. C1's link to
// B2a, which is no card, lifts to B2. B reads 1 of 4 done, and every name of the answer is the
// one the route documents.
func TestLayoutIssueMapSeed(t *testing.T) {
	t.Parallel()
	nodes, links, outside, claim := mapSeed()
	answer := layoutIssueMap("R", nodes, links, outside)

	requireMapLanes(t, answer, "-: A@0", "B: B1@0 B2@1", "C: C1@0")
	requireMapArrows(t, answer, issueMapArrow{From: "B1", To: "B2", Links: 1}, issueMapArrow{From: "B2", To: "C1", Links: 1})
	if want := []issueMapOutside{{Key: "X", Title: "Another tree", Status: "in_progress", WaitedOnBy: []string{"A"}}}; !reflect.DeepEqual(answer.Outside, want) {
		t.Fatalf("outside = %+v, want %+v", answer.Outside, want)
	}
	if answer.TooMany != nil {
		t.Fatalf("too_many = %+v, want none for 6 cards", *answer.TooMany)
	}

	counts := map[string]string{"A": "0/1 at 1", "B": "1/4 at 9", "B1": "1/1 at 4", "B2": "0/2 at 9", "C": "0/2 at 6", "C1": "0/1 at 6"}
	for key, want := range counts {
		card := mapCard(t, answer, key)
		if got := fmt.Sprintf("%d/%d at %d", card.SubtreeDone, card.SubtreeTotal, int(card.ActiveAt.Sub(mapSeedTime)/time.Minute)); got != want {
			t.Errorf("card %s reads %s done, want %s", key, got, want)
		}
	}
	if got := mapCard(t, answer, "B2").Claim; got != claim {
		t.Errorf("B2's claim = %+v, want the node's %+v", got, claim)
	}

	requireMapJSON(t, "the first lane's head", answer.Lanes[0].Head, `null`)
	requireMapJSON(t, "B's head card", answer.Lanes[1].Head,
		`{"key":"B","title":"B","status":"in_progress","priority":null,"resolved_priority":null,"priority_from":null,"subtree_done":1,"subtree_total":4,"active_at":"2026-12-04T00:09:00Z"}`)
	requireMapJSON(t, "B1's card", answer.Lanes[1].Cards[0],
		`{"key":"B1","title":"B1","status":"done","priority":null,"resolved_priority":null,"priority_from":null,"subtree_done":1,"subtree_total":1,"active_at":"2026-12-04T00:04:00Z","column":0}`)
	requireMapJSON(t, "the arrow from B1", answer.Arrows[0], `{"from":"B1","to":"B2","links":1}`)
	requireMapJSON(t, "the outside issue X", answer.Outside[0], `{"key":"X","title":"Another tree","status":"in_progress","waited_on_by":["A"]}`)
}

// mapLoopSeed is the loop seed below R2: R2's one child L, L's children P, Q and
// S, each with two children. p1 waits on q1, q2 on s1, s2 on p2 and q2 on p1, so the lifted
// arrows run from Q to P, from P to Q, from S to Q and from P to S.
func mapLoopSeed() ([]issueMapNode, []issueMapLink) {
	nodes := []issueMapNode{{Key: "L", Parent: "R2", Title: "L", Status: "in_progress", Rank: "l", UpdatedAt: mapAt(1)}}
	for _, card := range []string{"P", "Q", "S"} {
		nodes = append(nodes, issueMapNode{Key: card, Parent: "L", Title: card, Status: "todo", Rank: strings.ToLower(card), UpdatedAt: mapAt(2)})
		for _, n := range []string{"1", "2"} {
			key := strings.ToLower(card) + n
			nodes = append(nodes, issueMapNode{Key: key, Parent: card, Title: key, Status: "todo", Rank: key, UpdatedAt: mapAt(3)})
		}
	}
	links := []issueMapLink{
		{Waiter: "p1", Target: "q1"},
		{Waiter: "q2", Target: "s1"},
		{Waiter: "s2", Target: "p2"},
		{Waiter: "q2", Target: "p1"},
	}
	return nodes, links
}

// A loop of lifted arrows keeps each arrow as its links run, and its cards stand in one column
// as one group, each naming the other two. A card that waits on the group stands one column
// after it.
func TestLayoutIssueMapLoop(t *testing.T) {
	t.Parallel()
	t.Run("the loop seed", func(t *testing.T) {
		t.Parallel()
		nodes, links := mapLoopSeed()
		answer := layoutIssueMap("R2", nodes, links, nil)
		requireMapLanes(t, answer, "L: P@0{Q,S} Q@0{P,S} S@0{P,Q}")
		requireMapArrows(t, answer,
			issueMapArrow{From: "P", To: "Q", Links: 1},
			issueMapArrow{From: "P", To: "S", Links: 1},
			issueMapArrow{From: "Q", To: "P", Links: 1},
			issueMapArrow{From: "S", To: "Q", Links: 1})
		requireMapJSON(t, "P's card", answer.Lanes[0].Cards[0],
			`{"key":"P","title":"P","status":"todo","priority":null,"resolved_priority":null,"priority_from":null,"subtree_done":0,"subtree_total":3,"active_at":"2026-12-04T00:03:00Z","column":0,"group":["Q","S"]}`)
	})
	t.Run("the loop seed with T waiting on q1", func(t *testing.T) {
		t.Parallel()
		nodes, links := mapLoopSeed()
		nodes = append(nodes, issueMapNode{Key: "T", Parent: "L", Title: "T", Status: "todo", Rank: "t", UpdatedAt: mapAt(2)})
		links = append(links, issueMapLink{Waiter: "T", Target: "q1"})
		answer := layoutIssueMap("R2", nodes, links, nil)
		requireMapLanes(t, answer, "L: P@0{Q,S} Q@0{P,S} S@0{P,Q} T@1")
		requireMapArrows(t, answer,
			issueMapArrow{From: "P", To: "Q", Links: 1},
			issueMapArrow{From: "P", To: "S", Links: 1},
			issueMapArrow{From: "Q", To: "P", Links: 1},
			issueMapArrow{From: "Q", To: "T", Links: 1},
			issueMapArrow{From: "S", To: "Q", Links: 1})
	})
}

// Two links whose ends lift to the same two cards, in the same direction, give one arrow that
// counts both.
func TestLayoutIssueMapLinksAdd(t *testing.T) {
	t.Parallel()
	nodes := []issueMapNode{
		{Key: "B", Parent: "R", Title: "B", Status: "todo", Rank: "b"},
		{Key: "B1", Parent: "B", Title: "B1", Status: "todo", Rank: "c"},
		{Key: "B2", Parent: "B", Title: "B2", Status: "todo", Rank: "d"},
		{Key: "B1a", Parent: "B1", Title: "B1a", Status: "todo", Rank: "e"},
		{Key: "B2a", Parent: "B2", Title: "B2a", Status: "todo", Rank: "f"},
	}
	links := []issueMapLink{{Waiter: "B2", Target: "B1"}, {Waiter: "B2a", Target: "B1a"}}
	answer := layoutIssueMap("R", nodes, links, nil)
	requireMapArrows(t, answer, issueMapArrow{From: "B1", To: "B2", Links: 2})
	requireMapLanes(t, answer, "B: B1@0 B2@1")
}

// A link whose two ends are under one card gives no arrow, and no column step.
func TestLayoutIssueMapLinkUnderOneCard(t *testing.T) {
	t.Parallel()
	nodes := []issueMapNode{
		{Key: "B", Parent: "R", Title: "B", Status: "todo", Rank: "b"},
		{Key: "B1", Parent: "B", Title: "B1", Status: "todo", Rank: "c"},
		{Key: "b1a", Parent: "B1", Title: "b1a", Status: "todo", Rank: "d"},
		{Key: "b1b", Parent: "B1", Title: "b1b", Status: "todo", Rank: "e"},
		{Key: "b1b1", Parent: "b1b", Title: "b1b1", Status: "todo", Rank: "f"},
	}
	links := []issueMapLink{{Waiter: "b1b1", Target: "b1a"}}
	answer := layoutIssueMap("R", nodes, links, nil)
	requireMapArrows(t, answer)
	requireMapLanes(t, answer, "B: B1@0")
}

// An issue whose children have no children draws one lane with no head, its cards in columns by
// the links between them. A leaf counts itself alone.
func TestLayoutIssueMapLeafChildren(t *testing.T) {
	t.Parallel()
	nodes := []issueMapNode{
		{Key: "E", Parent: "R", Title: "E", Status: "todo", Rank: "a", UpdatedAt: mapAt(3)},
		{Key: "D", Parent: "R", Title: "D", Status: "todo", Rank: "b", UpdatedAt: mapAt(2)},
		{Key: "A", Parent: "R", Title: "A", Status: "done", Rank: "c", UpdatedAt: mapAt(1)},
	}
	links := []issueMapLink{{Waiter: "D", Target: "A"}, {Waiter: "E", Target: "D"}}
	answer := layoutIssueMap("R", nodes, links, nil)
	requireMapLanes(t, answer, "-: A@0 D@1 E@2")
	requireMapArrows(t, answer, issueMapArrow{From: "A", To: "D", Links: 1}, issueMapArrow{From: "D", To: "E", Links: 1})
	if card := mapCard(t, answer, "A"); card.SubtreeDone != 1 || card.SubtreeTotal != 1 || !card.ActiveAt.Equal(mapAt(1)) {
		t.Errorf("A reads %d of %d done at %v, want 1 of 1 at %v", card.SubtreeDone, card.SubtreeTotal, card.ActiveAt, mapAt(1))
	}
}

// A card that waits on a sibling of the root, or on an issue of another tree, names it as an
// outside issue, once however many links below it lead there, and draws no arrow for it. A link
// to H, which is neither in the subtree nor in outside, gives nothing.
func TestLayoutIssueMapOutsideSibling(t *testing.T) {
	t.Parallel()
	nodes := []issueMapNode{
		{Key: "A", Parent: "R", Title: "A", Status: "todo", Rank: "a"},
		{Key: "B", Parent: "R", Title: "B", Status: "todo", Rank: "b"},
		{Key: "B1", Parent: "B", Title: "B1", Status: "todo", Rank: "c"},
		{Key: "b1x", Parent: "B1", Title: "b1x", Status: "todo", Rank: "d"},
	}
	links := []issueMapLink{
		{Waiter: "b1x", Target: "Z"},
		{Waiter: "A", Target: "Z"},
		{Waiter: "B1", Target: "Y"},
		{Waiter: "b1x", Target: "Y"},
		{Waiter: "A", Target: "H"},
	}
	outside := map[string]issueMapOutsideIssue{
		"Z": {Key: "Z", Title: "Sibling of the root", Status: "todo"},
		"Y": {Key: "Y", Title: "Another tree", Status: "done"},
	}
	answer := layoutIssueMap("R", nodes, links, outside)
	want := []issueMapOutside{
		{Key: "Y", Title: "Another tree", Status: "done", WaitedOnBy: []string{"B1"}},
		{Key: "Z", Title: "Sibling of the root", Status: "todo", WaitedOnBy: []string{"A", "B1"}},
	}
	if !reflect.DeepEqual(answer.Outside, want) {
		t.Fatalf("outside = %+v, want %+v", answer.Outside, want)
	}
	requireMapArrows(t, answer)
	requireMapLanes(t, answer, "-: A@0", "B: B1@0")
}

// Lanes follow their heads' board ranks, from any project, then their keys, so ACME-9 stands
// before ACME-10. In one column the cards stand by resolved priority, P0 first and none last,
// then by rank, then by key, and a later column stands after them whatever its priority. With
// every child a head, no lane has no head.
func TestLayoutIssueMapOrder(t *testing.T) {
	t.Parallel()
	nodes := []issueMapNode{
		{Key: "ACME-10", Parent: "R", Title: "Ten", Status: "todo", Rank: "b"},
		{Key: "OTHER-1", Parent: "R", Title: "Other", Status: "todo", Rank: "b"},
		{Key: "ACME-9", Parent: "R", Title: "Nine", Status: "todo", Rank: "a"},
		{Key: "T1", Parent: "ACME-10", Title: "T1", Status: "todo", Rank: "a"},
		{Key: "O1", Parent: "OTHER-1", Title: "O1", Status: "todo", Rank: "a"},
		{Key: "W1", Parent: "ACME-9", Title: "W1", Status: "todo", ResolvedPriority: new(2), Rank: "m"},
		{Key: "W2", Parent: "ACME-9", Title: "W2", Status: "todo", Rank: "a"},
		{Key: "W3", Parent: "ACME-9", Title: "W3", Status: "todo", ResolvedPriority: new(0), Rank: "z"},
		{Key: "W5", Parent: "ACME-9", Title: "W5", Status: "todo", Priority: new(2), ResolvedPriority: new(2), Rank: "c"},
		{Key: "W4", Parent: "ACME-9", Title: "W4", Status: "todo", ResolvedPriority: new(2), Rank: "c"},
		{Key: "W6", Parent: "ACME-9", Title: "W6", Status: "todo", Priority: new(0), ResolvedPriority: new(0), Rank: "a"},
	}
	links := []issueMapLink{{Waiter: "W6", Target: "W2"}}
	answer := layoutIssueMap("R", nodes, links, nil)
	requireMapLanes(t, answer,
		"ACME-9: W3@0 W4@0 W5@0 W1@0 W2@0 W6@1",
		"ACME-10: T1@0",
		"OTHER-1: O1@0")
}

// mapWideTree is R with one child H and grandchildren under H, so that drawn cards count H and
// each grandchild. G1 holds a child of its own, which is no card, and G2 waits on G1 and on X.
func mapWideTree(grandchildren int) ([]issueMapNode, []issueMapLink, map[string]issueMapOutsideIssue) {
	nodes := []issueMapNode{{Key: "H", Parent: "R", Title: "H", Status: "todo", Rank: "a"}}
	for n := 1; n <= grandchildren; n++ {
		key := fmt.Sprintf("G%d", n)
		nodes = append(nodes, issueMapNode{Key: key, Parent: "H", Title: key, Status: "todo", Rank: key})
	}
	nodes = append(nodes, issueMapNode{Key: "G1a", Parent: "G1", Title: "G1a", Status: "todo", Rank: "z"})
	links := []issueMapLink{{Waiter: "G2", Target: "G1"}, {Waiter: "G2", Target: "X"}}
	outside := map[string]issueMapOutsideIssue{"X": {Key: "X", Title: "X", Status: "todo"}}
	return nodes, links, outside
}

// Over 200 drawn cards the answer holds too_many with their count and three empty lists; at 200
// it holds the lanes and no too_many. An issue below the two levels counts toward neither.
func TestLayoutIssueMapTooMany(t *testing.T) {
	t.Parallel()
	nodes, links, outside := mapWideTree(200)
	answer := layoutIssueMap("R", nodes, links, outside)
	requireMapJSON(t, "the answer for 201 cards", answer, `{"lanes":[],"arrows":[],"outside":[],"too_many":{"cards":201}}`)

	nodes, links, outside = mapWideTree(199)
	answer = layoutIssueMap("R", nodes, links, outside)
	if answer.TooMany != nil {
		t.Fatalf("too_many = %+v for 200 cards, want none", *answer.TooMany)
	}
	if len(answer.Lanes) != 1 || answer.Lanes[0].Head == nil || answer.Lanes[0].Head.Key != "H" || len(answer.Lanes[0].Cards) != 199 {
		t.Fatalf("200 cards draw lanes %q, want H's lane of 199 cards", mapLaneShapes(answer.Lanes))
	}
	encoded, err := json.Marshal(answer)
	if err != nil {
		t.Fatalf("encode the answer for 200 cards: %v", err)
	}
	if strings.Contains(string(encoded), `"too_many"`) {
		t.Fatalf("the answer for 200 cards names too_many: %s", encoded)
	}
}

// A lane card's zero-value column is the first column, never an absent layout instruction.
func TestLayoutIssueMapLaneCardAlwaysEncodesColumn(t *testing.T) {
	t.Parallel()
	encoded, err := json.Marshal(issueMapCard{})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	if string(fields["column"]) != "0" {
		t.Fatalf("lane card omits its first column: %s", encoded)
	}
}

// A dependent waits for its latest prerequisite, not the first link the layout reads.
func TestLayoutIssueMapFanInUsesLatestColumn(t *testing.T) {
	t.Parallel()
	for _, reverse := range []bool{false, true} {
		t.Run(fmt.Sprintf("reversed_links=%t", reverse), func(t *testing.T) {
			nodes := []issueMapNode{
				{Key: "A", Parent: "R", Rank: "a"},
				{Key: "B", Parent: "R", Rank: "b"},
				{Key: "C", Parent: "R", Rank: "c"},
				{Key: "D", Parent: "R", Rank: "d"},
			}
			links := []issueMapLink{
				{Waiter: "B", Target: "A"},
				{Waiter: "C", Target: "B"},
				{Waiter: "D", Target: "A"},
				{Waiter: "D", Target: "C"},
			}
			if reverse {
				slices.Reverse(links)
			}
			answer := layoutIssueMap("R", nodes, links, nil)
			requireMapLanes(t, answer, "-: A@0 B@1 C@2 D@3")
			requireMapArrows(t, answer,
				issueMapArrow{From: "A", To: "B", Links: 1},
				issueMapArrow{From: "A", To: "D", Links: 1},
				issueMapArrow{From: "B", To: "C", Links: 1},
				issueMapArrow{From: "C", To: "D", Links: 1})
		})
	}
}

// An incoming prerequisite moves every member of a loop, including members with no direct link.
func TestLayoutIssueMapLoopFollowsItsPrerequisite(t *testing.T) {
	t.Parallel()
	nodes, links := mapLoopSeed()
	nodes = append(nodes, issueMapNode{Key: "A", Parent: "L", Rank: "a"})
	links = append(links, issueMapLink{Waiter: "p1", Target: "A"})
	answer := layoutIssueMap("R2", nodes, links, nil)
	requireMapLanes(t, answer, "L: A@0 P@1{Q,S} Q@1{P,S} S@1{P,Q}")
	requireMapArrows(t, answer,
		issueMapArrow{From: "A", To: "P", Links: 1},
		issueMapArrow{From: "P", To: "Q", Links: 1},
		issueMapArrow{From: "P", To: "S", Links: 1},
		issueMapArrow{From: "Q", To: "P", Links: 1},
		issueMapArrow{From: "S", To: "Q", Links: 1})
}
