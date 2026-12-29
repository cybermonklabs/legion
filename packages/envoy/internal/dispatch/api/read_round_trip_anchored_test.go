package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheReadsOfAnAnchoredRootSendOneCountOnEachPool(t *testing.T) {
	testAnchoredRoundTrips(t, false)
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheReadsOfAnAnchoredRootSendOneCountOnEachPoolAtACut(t *testing.T) {
	testAnchoredRoundTrips(t, true)
}

func testAnchoredRoundTrips(t *testing.T, atCut bool) {
	t.Helper()
	when, forms := "present", []routedRoundTripRead{{singleAskRoute, ""}, {v2AskRoute, "include=thread"}, {v1CommentRoute, ""}, {v2CommentRoute, ""}}
	if atCut {
		when, forms = "cut", []routedRoundTripRead{{singleAskRoute, ""}, {v1CommentRoute, ""}}
	}
	database := storetest.Open(t)
	seed, _, _, served := newRegisteredTestServer(t, testServerOptions{store: database, settle: time.Hour})
	issue := createInteractionIssue(t, seed, "RANCHOR", "Anchored roots", "Before it.\n\nThe passage of the anchor.\n").Key
	path, anchor := "/api/v1/issues/"+issue, map[string]any{"artifact": "spec", "quote": "The passage"}
	reply := func(i int) []string { return []string{fmt.Sprintf("Anchored reply %04d.", i)} }
	corpus := threadCorpus{ask: createRoundTripAsk(t, seed, path+"/asks", map[string]any{"question": "Which passage?", "actor": sessionActor(), "anchor": anchor})}
	root := createThreadComment(t, seed, issue, map[string]any{"body": "This passage.", "anchor": anchor}, "bob")
	if root.Anchor == nil || anchorNamesNoBlock(root.Anchor) {
		t.Fatalf("the anchored comment names no block: %+v", root.Anchor)
	}
	corpus.comment = root.ID
	replies := []model.Comment{
		sessionComment(t, seed, path+"/comments", map[string]any{"body": reply(0)[0], "ask_id": corpus.ask}),
		createThreadComment(t, seed, issue, map[string]any{"body": reply(0)[0], "reply_to": corpus.comment}, "bob"),
	}
	awaitBackgroundWrites(t, served)

	table, counts, held := roundTripTable(t, atCut), map[string]readCounts{}, 1
	for _, n := range []int{1, 1000} {
		for _, written := range replies {
			copyRoundTripUnit(t, database, roundTripUnit{ids: []string{written.ID}, tokens: reply(0)}, held, n, reply)
		}
		held = n
		var cut asof.Cut
		if atCut {
			cut = databaseCut(t, database)
		}
		names, descriptions := roundTripStatementNames(t, cut)
		for _, form := range forms {
			row := roundTripRowOf(t, form.pattern, form.query)
			target := row.target(corpus)
			if atCut {
				target = withAsOf(t, target, cut)
			}
			t.Run(fmt.Sprintf("n=%d/%s", n, row.label()), func(t *testing.T) {
				answer := dispatchRequest(t, seed, http.MethodGet, target, nil, "alice").Body.String()
				if strings.Contains(answer, `"anchor_block":`) == atCut {
					t.Errorf("the answer holds its anchor's block: %t, want %t: %.400s", atCut, !atCut, answer)
				}
				requireSeedCount(t, "replies of the anchored root", strings.Count(answer, "Anchored reply "), n)
				rig := newReadWireRig(t, database, 2, testServerOptions{})
				rig.anchoredRoot, rig.readsDocuments = true, !atCut
				first, second := rig.acquire(t), rig.acquire(t)
				first.Release()
				second.Release()
				stages, status, code := row.expected(when)
				runRoundTripRead(t, rig, table, row, row.label()+" (anchored to a passage)", sightGateStages, stages, status, code, target, n, when, names, descriptions, counts)
			})
		}
	}
}
