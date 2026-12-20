package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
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

// The model a provider says served a call is the provider's text, and each write that keeps it
// stores it with each lone carriage return written as a line feed: the calls an ask's rewrite
// keeps, and the calls a definition keeps and its Define use's word question. The deployment each
// call names is the configured one, kept as it is. The stand-in answers through a proxy that
// names a served model holding a lone carriage return (servedAs), carried as its JSON's escape,
// so each calls record is read back decoded from the row the write stored, and the word
// question's model is read from its text column.
func TestTheServedModelIsStoredWithLineFeeds(t *testing.T) {
	t.Parallel()
	const served = "reviewer-2026-11\rserved"
	rig := newRewriteRigWith(t, []string{"steer"}, rewriteRigOptions{served: served})
	requireCalls := func(t *testing.T, what, encoded string) {
		t.Helper()
		var calls []reviewerCall
		if err := json.Unmarshal([]byte(encoded), &calls); err != nil {
			t.Fatalf("decode %s %s: %v", what, encoded, err)
		}
		if len(calls) == 0 {
			t.Fatalf("%s are %s, want the model's calls", what, encoded)
		}
		for _, call := range calls {
			if call.Deployment != "reviewer" {
				t.Errorf("%s name the deployment %q, want reviewer, as the model group configures it", what, call.Deployment)
			}
			requireLineFeeds(t, what+"' served model", call.Served, served)
		}
	}
	askID := rig.ask(rewriteQuestion)
	rig.rewrite(askID)
	rig.waitRewrite(askID, model.RewriteRewritten)
	requireCalls(t, "the rewrite's calls", storedText(t, rig.database, "the rewrite's calls",
		`select calls::text from ask_rewrites where ask_id = $1::uuid`, askID))

	defined := rig.define("alice", map[string]any{"ask_id": askID, "words": []string{"store"}})
	requireCalls(t, "the definition's calls", storedText(t, rig.database, "the definition's calls",
		`select calls::text from definitions where id = $1::uuid`, defined.ID))
	requireLineFeeds(t, "the Define use's model", storedText(t, rig.database, "the Define use's model", `
		select coalesce(model, '') from word_questions where source = 'define' and text_key = 'define:' || $1`, defined.ID), served)
}

// A Define whose call got no reply names the configured deployment in its word question.
// This reporting copy uses line feeds; the definition's calls keep the deployment as configured.
// The model group's deployment holds a lone carriage return, and its pacer fails before any
// provider request: the group's share holds one call's tokens a minute, the test spends them
// first, and the pacer's clock stands still, so the call must wait and the wait fails.
// No provider names a served model, and no request carries the deployment.
func TestADefineUseWithNoReplyNamesTheDeploymentWithLineFeeds(t *testing.T) {
	t.Parallel()
	const deployment = "reviewer\rcanary"
	start := time.Now()
	pacer := modelpace.New(modelpace.Config{
		Now:   func() time.Time { return start },
		Sleep: func(context.Context, time.Duration) error { return errors.New("the wait was cut short") },
	})
	share := pacer.Join(modelpace.Share{
		Deployment:      modelpace.Deployment{Kind: "openai-chat", Host: "stand-in", Name: deployment},
		TokensPerMinute: 2 * reviewer.DefaultOutputTokens,
	})
	if _, err := share.Reserve(t.Context(), 0, 2*reviewer.DefaultOutputTokens); err != nil {
		t.Fatalf("spend the share's minute of tokens: %v", err)
	}
	// The gateway's bound, so the Define's call ends at its own bound (DefineCallBound), which
	// outlasts the pacer's wait: the pacer sleeps rather than refusing the call.
	rig := newRewriteRigWith(t, []string{"steer"}, rewriteRigOptions{deployment: deployment, pace: share, timeout: reviewer.GatewayTimeout})
	defined := rig.define("alice", map[string]any{"ask_id": rig.ask(rewriteQuestion), "words": []string{"store"}})
	if defined.Failure == "" {
		t.Fatalf("the Define recorded the definitions %+v and no failure, want the failed call's failure", defined.Definitions)
	}
	if requests := len(rig.stand.Requests()); requests != 0 {
		t.Fatalf("the stand-in got %d requests, want none", requests)
	}
	encoded := storedText(t, rig.database, "the definition's calls", `select calls::text from definitions where id = $1::uuid`, defined.ID)
	var calls []reviewerCall
	if err := json.Unmarshal([]byte(encoded), &calls); err != nil {
		t.Fatalf("decode the definition's calls %s: %v", encoded, err)
	}
	if len(calls) != 1 || calls[0].Purpose != reviewer.PurposeDefine || calls[0].Deployment != deployment || calls[0].Served != "" {
		t.Fatalf("the definition's calls are %+v, want the one define call, naming the deployment %q and no served model", calls, deployment)
	}
	requireLineFeeds(t, "the Define use's model", storedText(t, rig.database, "the Define use's model", `
		select coalesce(model, '') from word_questions where source = 'define' and text_key = 'define:' || $1`, defined.ID), deployment)
}
