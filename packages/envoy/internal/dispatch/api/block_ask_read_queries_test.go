package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// blockAskSourceReads names each read of the sources a block ask's texts draw from by a fragment of
// its statement: which asks are block asks (readBlockAskPlaces), which documents read math
// (readMathDocuments), the answers answer parts copy (readCurrentAnswers) and the label renderings
// answers stored (readChosenSourcesOf).
var blockAskSourceReads = map[string][]string{
	"places":  {"from asks where id = any($1::uuid[]) and block_id is not null"},
	"stamps":  {"from unnest($1::uuid[]) as d(id)"},
	"answers": {"a.state, a.answer,", "from asks a where a.id = any($1::uuid[])"},
	"labels":  {"from ask_chosen_label_sources s", "join unnest("},
}

// blockAskSourceCounts is how many of statements are each read of blockAskSourceReads.
func blockAskSourceCounts(statements []string) map[string]int {
	counts := map[string]int{}
	for _, statement := range statements {
		for name, fragments := range blockAskSourceReads {
			held := true
			for _, fragment := range fragments {
				held = held && strings.Contains(statement, fragment)
			}
			if held {
				counts[name]++
			}
		}
	}
	return counts
}

// On the ordinary build, a read of data main wrote - an ask a request opened, answered with a label
// that holds no `$` and no word math, a reply in its thread, and a comment citing it - reads none of
// the sources a block ask's texts draw from: no read of which asks are block asks, of documents'
// stamps, of answers or of label renderings, but the one read of which asks are block asks the
// events page makes for the question a reply's event carries, whose payload does not say. A read
// that holds a block ask makes each read that can change its drawing, once for each kind of text
// that draws from it: the ask's own read reads its document's stamp and its chosen labels'
// renderings, and the answer and labels of its answer part, which the reply in its thread names.
func TestAReadOfMainsDataReadsNoBlockAskSource(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	counter := &roundTrips{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	handler, _, _ := newTestServer(t, testServerOptions{store: traced, identity: headerIdentity(database)})
	counted := func(target string) map[string]int {
		t.Helper()
		counter.take()
		request := httptest.NewRequestWithContext(context.WithValue(t.Context(), countedRead{}, true), http.MethodGet, target, nil)
		request.Header.Set("X-Dispatch-User", "alice")
		request.Header.Set(displayTreesHeader, "1")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		return blockAskSourceCounts(counter.take())
	}
	require := func(target string, want map[string]int) {
		t.Helper()
		if got := counted(target); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("GET %s read the block asks' sources %v, want %v", target, got, want)
		}
	}

	plainIssue := createInteractionIssue(t, handler, "MAIN", "Main's data", "A spec").Key
	asked := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+plainIssue+"/asks", map[string]any{
		"question": "Which way?", "options": []map[string]string{{"label": "Left"}, {"label": "Right"}}, "actor": sessionActor(),
	})
	if asked.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", asked.Code, asked.Body.String())
	}
	plain := decodeBody[model.Ask](t, asked).ID
	answerSearchAsk(t, handler, plain, map[string]any{"selected": []string{"Left"}})
	sessionComment(t, handler, "/api/v1/issues/"+plainIssue+"/comments", map[string]any{"body": "Noted.", "ask_id": plain})
	citing := createReferenceAPIComment(t, handler, plainIssue, "See dispatch://"+plainIssue+"/ask/"+plain+".").ID

	none := map[string]int{}
	require("/api/v1/asks/"+plain, none)
	require("/api/v1/issues/"+plainIssue+"/asks?state=all", none)
	require("/api/v1/issues/"+plainIssue+"/comments", none)
	require("/api/v1/references?"+url.Values{"from": {"dispatch://" + plainIssue + "/comment/" + citing}}.Encode(), none)
	require("/api/v1/issues/"+plainIssue+"/events", map[string]int{"places": 1})

	blockIssue, block := seedBlockAsk(t, handler, "A block ask", "which", ":::ask{#which urgency=\"med\"}\nWhich one?\n\n- Pick \\$n\\$\n- No\n:::\n", "Which one?")
	answerSearchAsk(t, handler, block, map[string]any{"selected": []string{"Pick $n$"}, "text": "Use $x$"})
	answers := askPartIDs(t, database, block)[refs.AskAnswerPart]
	if len(answers) != 1 {
		t.Fatalf("the answered block ask holds the answer parts %v, want one", answers)
	}
	part := refs.BlockRef("dispatch://"+blockIssue.Key+"/ask/"+block, answers[0])
	sessionComment(t, handler, "/api/v1/issues/"+blockIssue.Key+"/comments", map[string]any{
		"body": "On the answer.", "ask_id": block, "reply_to_block": answers[0],
	})

	require("/api/v1/asks/"+block, map[string]int{"answers": 1, "labels": 2, "stamps": 1})
	require("/api/v1/references?"+url.Values{"to": {part}}.Encode(), map[string]int{"answers": 1, "labels": 1})
	require("/api/v1/issues/"+blockIssue.Key+"/comments", map[string]int{"answers": 1, "labels": 1})
	require("/api/v1/issues/"+blockIssue.Key+"/events", map[string]int{"labels": 1, "places": 1, "stamps": 1})
}
