package question

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAQuestionThatSoundsGeneralReadsDispatchWhereAHitSaysSomethingOfIt: a question that the first
// decision reads as one of general knowledge alone, and whose words no searched title holds, is still
// answered from Dispatch where the decision over the search's hits says that one of them speaks of
// what it asks, or gives no answer; only a no, or a search with no hit, leaves it to general knowledge.
func TestAQuestionThatSoundsGeneralReadsDispatchWhereAHitSaysSomethingOfIt(t *testing.T) {
	const words = "what makes a winter ferry crossing rough"
	const ferryHit = `{"items":[{"kind":"issue","owner":{"kind":"issue","key":"FERRY-7","title":"Ferry timetable for winter","status":"in_progress"},"id":"FERRY-7","snippet":"Rough crossings in winter","href":"/issues/FERRY-7"}],"total":1}`
	for _, c := range []struct {
		name                               string
		held, unanswered, hit, asks, reads bool
	}{
		{name: "a hit says something of it", held: true, hit: true, asks: true, reads: true},
		{name: "no hit says anything of it", hit: true, asks: true},
		{name: "the decision gives no answer", unanswered: true, hit: true, asks: true, reads: true},
		{name: "no hit"},
	} {
		t.Run(c.name, func(t *testing.T) {
			run := ferryRun("A crossing is rough in a winter storm.")
			run.yes = map[string]bool{aspectGeneral: true, askHeld: c.held}
			if c.unanswered {
				run.unanswered = map[string]bool{askHeld: true}
			}
			if c.hit {
				run.reads[searchFor(words)] = ferryHit
			}
			if _, err := Answer(t.Context(), run, Request{Words: words, Now: time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)}); err != nil {
				t.Fatal(err)
			}
			read := len(run.inputs) > 0 && strings.Contains(run.inputs[0], "FERRY-7")
			if read != c.reads {
				t.Errorf("the answer read Dispatch %v, want %v", read, c.reads)
			}
			asked := slices.ContainsFunc(run.decided, func(questions []string) bool { return slices.Contains(questions, askHeld) })
			if asked != c.asks {
				t.Fatalf("the decisions asked %v, want the one over the hits asked %v", run.decided, c.asks)
			}
			if asked && !slices.ContainsFunc(run.states, func(state string) bool {
				return strings.Contains(state, `"key":"FERRY-7"`) && strings.Contains(state, "Rough crossings in winter")
			}) {
				t.Errorf("no decision was given the hit's key and passage: %v", run.states)
			}
		})
	}
}

func TestTheCardsHitsAreAskedOfWithWhatTheSearchGaveOfThem(t *testing.T) {
	hits := []going.Hit{
		{Kind: "comment", ID: "c1", Title: "Display trees", Snippet: "the <mark>display-tree</mark> cache holds 64 MiB", Owner: model.SearchOwner{Kind: "issue", Key: "INFRA-5534"}},
		{Kind: "issue", ID: "INFRA-7678", Title: "The display-tree cache"},
	}
	for _, c := range []struct {
		name  string
		noul  float64
		fails bool
		held  bool
	}{
		{name: "a yes", noul: 1, held: true},
		{name: "a no", noul: 0},
		{name: "a failed decision", fails: true, held: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var given heldState
			decide := func(_ context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
				if err := json.Unmarshal(state, &given); err != nil {
					t.Fatal(err)
				}
				if c.fails {
					return nil, errors.New("the decision model timed out")
				}
				return map[string]agentloop.Decision{askHeld: {Type: questions[askHeld].Type, Noul: c.noul}}, nil
			}
			held, err := HitsHold(t.Context(), decide, "What is the display-tree cache?", hits)
			if held != c.held || (err != nil) != c.fails {
				t.Errorf("held %v with error %v, want %v and an error %v", held, err, c.held, c.fails)
			}
			want := []heldItem{{Kind: "comment", Key: "INFRA-5534", Title: "Display trees", Passage: "the display-tree cache holds 64 MiB"}, {Kind: "issue", Key: "INFRA-7678", Title: "The display-tree cache"}}
			if given.Request != "What is the display-tree cache?" || !slices.Equal(given.Items, want) {
				t.Errorf("the decision was given %+v, want the question and %+v", given, want)
			}
		})
	}
	called := false
	held, err := HitsHold(t.Context(), func(context.Context, json.RawMessage, map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
		called = true
		return nil, nil
	}, "What is a B-tree?", nil)
	if held || err != nil || called {
		t.Errorf("with no hit: held %v, error %v, decision called %v; want no, no error and no call", held, err, called)
	}
}
