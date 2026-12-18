package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A stored rendering of an answer's chosen labels that does not match its answer - bytes that
// decode to no rendering, a slot too few, a slot naming another label, a slot with no grammar - is
// no source a read may draw from, and it fails no read: every read that shows the answer answers,
// the search among them, and draws each label the answer chose as the flat text it is, in no math
// grammar, on a build that creates math too; and a warning names the ask. A store that cannot
// answer the read fails none either, and marks the answer degraded
// (TestAFailedReadOfChosenLabelSourcesDrawsTheLabelsAsTheirOwnText).
func TestAChosenLabelSourceThatDoesNotMatchItsAnswerDrawsTheLabelsFlat(t *testing.T) {
	// Not parallel: captureDebugLog swaps the default logger, and CreateStagedForTest changes the
	// process-wide creation policy.
	for _, fault := range []struct{ name, sql string }{
		{"decode", `update ask_chosen_label_sources set sources = '[42]'::jsonb`},
		{"misaligned", `update ask_chosen_label_sources set sources = '[]'::jsonb`},
		{"mislabelled", `update ask_chosen_label_sources set sources = jsonb_set(sources, '{0,label}', '"Wait"')`},
		{"unbound", `update ask_chosen_label_sources set sources = '[{"label":"Pay $x$","markdown":"Pay $x$"}]'::jsonb`},
	} {
		t.Run(fault.name, func(t *testing.T) {
			defer pmdoc.CreateStagedForTest()()
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
			issue := createInteractionIssue(t, handler, "SRCMIS", "Mismatched source", "The spec.")
			created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
				"question": "Which price?", "options": []map[string]string{{"label": "Pay $x$"}},
			}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("create ask: %d %s", created.Code, created.Body)
			}
			askID := decodeBody[model.Ask](t, created).ID
			answer := answerSearchAsk(t, handler, askID, map[string]any{"selected": []string{"Pay $x$"}})
			if _, err := database.Pool.Exec(t.Context(), fault.sql); err != nil {
				t.Fatal(err)
			}
			logged := captureDebugLog(t)
			for _, target := range []string{
				"/api/v1/asks/" + askID, "/api/v1/issues/" + issue.Key + "/asks",
				"/api/v1/me/answers", "/api/v1/search?q=price&limit=50",
				"/api/v1/issues/" + issue.Key + "/events",
				"/api/v2/asks/" + askID, "/api/v2/issues/" + issue.Key + "/events",
			} {
				request := httptest.NewRequest(http.MethodGet, target, nil)
				request.Header.Set("X-Dispatch-User", "alice")
				request.Header.Set(displayTreesHeader, "1")
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				if response.Code != http.StatusOK {
					t.Errorf("%s returned %d %s, want the read", target, response.Code, response.Body)
				}
			}
			requireFlatTree(t, "the answer's chosen label", treeAt(t, handler, "/api/v1/asks/"+askID, "ask.answer.selected_trees.0"), "Pay $x$")
			shaped, err := served.newShapedAsk(t.Context(), model.Ask{ID: askID, Answer: &answer}, true)
			if err != nil {
				t.Fatalf("a write's shaping failed on a mismatched source: %v", err)
			}
			requireFlatTree(t, "the write's chosen label", json.RawMessage(shaped.Answer.SelectedTrees[0]), "Pay $x$")
			warned := false
			for _, line := range strings.Split(logged.String(), "\n") {
				warned = warned || strings.Contains(line, "level=WARN") && strings.Contains(line, "ask="+askID)
			}
			if !warned {
				t.Fatalf("no warning names ask %s: %s", askID, logged.String())
			}
		})
	}
}
