//go:build twobuild && testhooks

package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type ztTry struct{ name, method, path, body string }

// TestZZTesterAReadOnlyTokenWritesNowhere sends the writes that the dropped tables stood behind with a read-only token,
// through each build, before the tables go, after, and once the earlier build is alone again. Each one is sent again as
// the person at the end, so that each refusal is of the token and not of the request.
func TestZZTesterAReadOnlyTokenWritesNowhere(t *testing.T) {
	forEachEarlierBuild(t, func(t *testing.T, earlier previousBuild) {
		b := unmigratedPair(t, earlier)
		old := b.startPrevious(t, nil)
		w := ztWrite(t, b, old, "Kept")
		ztSeed(t, b, w.project, w.spec)
		mint := func(p *dispatchProcess, name string) http.Header {
			var minted struct {
				Token string `json:"token"`
			}
			answer := p.call(t, http.MethodPost, "/api/v1/me/agent-tokens", jsonBody(t, map[string]any{"name": name, "scopes": []string{model.ScopeRead, model.ScopePerson}}), http.StatusCreated)
			if err := json.Unmarshal(answer, &minted); err != nil || minted.Token == "" {
				t.Fatalf("mint: %v: %s", err, answer)
			}
			bearer := http.Header{"Authorization": {"Bearer " + minted.Token}}
			var who struct {
				Scopes []string `json:"scopes"`
			}
			if own := p.send(t, http.MethodGet, "/api/v1/whoami", "", bearer); own.status != http.StatusOK || json.Unmarshal(own.body, &who) != nil || !slices.Contains(who.Scopes, model.ScopeRead) {
				t.Fatalf("whoami of the minted token: %s", own)
			}
			return bearer
		}
		tries := func(p *dispatchProcess) []ztTry {
			token, err := ztToken(p, w.spec)
			if err != nil {
				t.Fatal(err)
			}
			return []ztTry{
				{"edit with a precondition", http.MethodPost, "/api/v1/artifacts/" + w.spec + "/edits", jsonBody(t, map[string]any{
					"ops": []map[string]string{{"op": "replace", "find": "After Kept.", "with": "Broken in."}}, "precondition": map[string]string{"document": token},
				})},
				{"default repository", http.MethodPatch, "/api/v2/projects/" + w.project, `{"default_repository":"acme/broken-in"}`},
				{"rename a document", http.MethodPatch, "/api/v1/artifacts/" + w.notes, `{"name":"broken-in.md"}`},
				{"comment", http.MethodPost, "/api/v1/issues/" + w.issue + "/comments", `{"body":"Broken in."}`},
				{"create an issue", http.MethodPost, "/api/v1/issues", jsonBody(t, map[string]string{"project": w.project, "title": "Broken in"})},
			}
		}
		const stored = `select (select count(*) from comments where body like 'Broken in.%') + (select count(*) from issues where title = 'Broken in')
			+ (select count(*) from artifacts where name = 'broken-in.md') + (select count(*) from events where payload::text like '%acme/broken-in%')`
		refused := func(when string, p *dispatchProcess, bearer http.Header) {
			t.Helper()
			name := "the " + b.buildName(p) + " " + when
			if read := p.send(t, http.MethodGet, "/api/v1/issues/"+w.issue, "", bearer); read.status != http.StatusOK {
				t.Errorf("%s: a read: %s, want 200", name, read)
			}
			for _, try := range tries(p) {
				if answer := p.send(t, try.method, try.path, try.body, bearer); answer.status != http.StatusForbidden || answer.code() != contracts.DispatchReadOnlyToken {
					t.Errorf("%s: %s: %s, want 403 %s", name, try.name, answer, contracts.DispatchReadOnlyToken)
				}
			}
			if rows := ztOne[int](t, b, stored); rows != 0 {
				t.Errorf("%s: %d rows stored under a read-only token", name, rows)
			}
			ztRead(t, b, p, w)
		}

		ofOld := mint(old, "zt-old")
		refused("before the tables go", old, ofOld)
		b.migrateLane(t, b.executable)
		if stand := ztStanding(t, b); stand != 0 {
			t.Fatalf("%d of the tables stand", stand)
		}
		refused("after the tables went", old, ofOld)
		current := b.startCurrent(t, nil)
		ofNew := mint(current, "zt-new")
		for _, p := range []*dispatchProcess{old, current} {
			refused("beside the other, token of the earlier", p, ofOld)
			refused("beside the other, token of the current", p, ofNew)
		}
		stop(t, old, current)
		finishLaneMigrate(t, startLaneMigrate(t, b.build.executable(), b.databaseURL(t), b.build.path("web"), nil), 0)
		again := b.startPrevious(t, nil)
		refused("alone again, its own token", again, ofOld)
		refused("alone again, token of the current", again, ofNew)
		for _, try := range tries(again) {
			if answer := again.send(t, try.method, try.path, try.body, asUser(dispatchTestLogin)); answer.status >= 300 {
				t.Errorf("control: %s as the person: %s, want it to hold", try.name, answer)
			}
		}
		if rows := ztOne[int](t, b, stored); rows < 4 {
			t.Errorf("control: the person's writes left %d rows, want at least 4", rows)
		}
		stop(t, again)
	})
}
