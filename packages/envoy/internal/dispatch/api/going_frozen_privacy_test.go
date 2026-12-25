package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func TestGoingMountedRequestsUseFrozenWordsOnlyWithTestHooks(t *testing.T) {
	for _, testHooks := range []bool{false, true} {
		t.Run(map[bool]string{false: "deployment", true: "evaluation"}[testHooks], func(t *testing.T) {
			answerer := &fakeAnswerer{searches: "pelican", frames: []going.Event{going.End(1, 1)}}
			handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{
				answerer: answerer, testHooks: testHooks, clock: clocktest.Held(),
			})
			issue, title := seedGoingProject(t, handler, "LIVE")
			served.deps.GoingFrozenSearch = &GoingFrozenSearch{questions: map[goingFrozenKey]*goingFrozenQuestion{
				{project: "LIVE", words: "pelican"}: {reads: []displaymodel.SearchResponse{{
					Results: []displaymodel.SearchResult{{Kind: "issue", ID: "FROZEN-1", Snippet: "frozen pelican words"}},
				}}},
			}}
			rig := goingRoutesRig{handler: handler, database: database, server: directServer(deps)}
			response := rig.ask(t, "alice", createGoingRequestInput{Words: "pelican", Project: "LIVE"})
			requireTaken(t, "ask through the mounted route", response, http.StatusCreated)
			id := decodeBody[askedRun](t, response).ID
			rig.awaitTerminal(t, id)
			_, hits, _ := answerer.read()
			if testHooks {
				if len(hits) != 1 || hits[0].ID != "FROZEN-1" || hits[0].Snippet != "frozen pelican words" {
					t.Fatalf("evaluation seed = %+v; want the frozen hit", hits)
				}
				return
			}
			found := false
			for _, hit := range hits {
				if hit.ID == "FROZEN-1" {
					t.Fatalf("deployment mounted API consumed frozen words: %+v", hits)
				}
				found = found || hit.ID == issue && hit.Title == title
			}
			if !found {
				t.Fatalf("deployment did not read its real stored issue %s: %+v", issue, hits)
			}
		})
	}
}
