package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

// A Define stores its free text with each lone carriage return written as a line feed: a
// person's selection, in the definition's words and in the person's word question, and what the
// model wrote, the words, the meaning and each link of its definition, in the definition's
// definitions. The model's reply carries each carriage return as its JSON's escape, so the
// strings are read back decoded from the row the Define stored, never as its bytes. Each Define is
// sent through /api/v1 and through /api/v2, which one route serves.
func TestADefineStoresItsSelectionsAndTheModelsDefinitionsWithLineFeeds(t *testing.T) {
	t.Parallel()
	const (
		// modelSelection is the selection the stand-in defines with lone carriage returns.
		modelSelection = "lone-carriage-return"
		selected       = "the node.\rThe store"
		words          = "the\rstore"
		meaning        = "The table where a held text waits\runtil it posts."
		link           = "dispatch://RWD-1\r"
	)
	reply, err := json.Marshal(map[string]any{"definitions": []map[string]any{
		{"words": words, "meaning": meaning, "links": []string{link}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	rig := newRewriteRig(t, []string{"steer"}, modeltest.Rule{
		Match: func(request modeltest.Request) bool {
			return strings.Contains(request.Text, defineMarker) && strings.Contains(request.Text, modelSelection)
		},
		Reply: modeltest.Reply{Text: string(reply)},
	})
	askID := rig.ask(rewriteQuestion)
	define := func(t *testing.T, path, selection string) string {
		t.Helper()
		response := wantStatus(t, "alice's Define", dispatchRequest(t, rig.handler, http.MethodPost, path,
			map[string]any{"ask_id": askID, "words": []string{selection}}, "alice"), http.StatusCreated)
		return decodeBody[definitionRead](t, response).ID
	}
	for _, path := range []string{"/api/v1/definitions", "/api/v2/definitions"} {
		t.Run(path+": selection", func(t *testing.T) {
			id := define(t, path, selected)
			var kept, asked []string
			if err := rig.database.Pool.QueryRow(t.Context(), `select words from definitions where id = $1::uuid`, id).Scan(&kept); err != nil {
				t.Fatalf("read the definition's words: %v", err)
			}
			if err := rig.database.Pool.QueryRow(t.Context(), `
				select words from word_questions where source = 'define' and text_key = 'define:' || $1`, id).Scan(&asked); err != nil {
				t.Fatalf("read the word question's words: %v", err)
			}
			for what, stored := range map[string][]string{"the definition's words": kept, "the word question's words": asked} {
				if len(stored) != 1 {
					t.Fatalf("%s are %q, want the one selection", what, stored)
				}
				requireLineFeeds(t, what, stored[0], selected)
			}
		})
		t.Run(path+": definitions", func(t *testing.T) {
			id := define(t, path, modelSelection)
			var encoded []byte
			if err := rig.database.Pool.QueryRow(t.Context(), `select definitions from definitions where id = $1::uuid`, id).Scan(&encoded); err != nil {
				t.Fatalf("read the definition's definitions: %v", err)
			}
			var stored []reviewer.Definition
			if err := json.Unmarshal(encoded, &stored); err != nil {
				t.Fatalf("decode the definition's definitions %s: %v", encoded, err)
			}
			if len(stored) != 1 || len(stored[0].Links) != 1 {
				t.Fatalf("the definition's definitions are %+v, want the model's one definition with its one link", stored)
			}
			requireLineFeeds(t, "the definition's words", stored[0].Words, words)
			requireLineFeeds(t, "the definition's meaning", stored[0].Meaning, meaning)
			requireLineFeeds(t, "the definition's link", stored[0].Links[0], link)
		})
	}
}
