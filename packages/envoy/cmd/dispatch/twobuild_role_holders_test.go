//go:build twobuild

package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func createLegionIssue(t *testing.T, p *dispatchProcess, project, title string) string {
	t.Helper()
	body := map[string]any{
		"project": project, "title": title, "spec": "The spec of " + title + ".\n",
		"force": true, "labels": []string{"legion"},
	}
	var created struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(p.call(t, http.MethodPost, "/api/v1/issues", jsonBody(t, body), http.StatusCreated), &created); err != nil || created.Key == "" {
		t.Fatalf("create %q: %v", title, err)
	}
	return created.Key
}

const readerComment = "Written under a read-only token."

type readerWorld struct {
	builds *twoBuilds
	issue  string
}

func (w *readerWorld) mint(t *testing.T, build *dispatchProcess, name string) twobuildToken {
	t.Helper()
	var minted struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	answer := build.call(t, http.MethodPost, "/api/v1/me/agent-tokens",
		jsonBody(t, map[string]any{"name": name, "scopes": []string{model.ScopeRead, model.ScopePerson}}), http.StatusCreated)
	if err := json.Unmarshal(answer, &minted); err != nil || minted.ID == "" || minted.Token == "" {
		t.Fatalf("decode the token that the %s minted: %v: %s", w.builds.buildName(build), err, answer)
	}
	return twobuildToken{name: name, id: minted.ID, token: minted.Token}
}

func (w *readerWorld) places(t *testing.T, token twobuildToken) [2]int {
	t.Helper()
	return [2]int{
		migrateRead[int](t, w.builds.database, `select count(*) from agent_tokens where id = $1`, token.id),
		migrateRead[int](t, w.builds.database, `select count(*) from agent_read_tokens where id = $1`, token.id),
	}
}

func (w *readerWorld) row(t *testing.T, token twobuildToken) string {
	t.Helper()
	return migrateRead[string](t, w.builds.database, `select (to_jsonb(t) - 'last_used_at')::text from agent_tokens t where id = $1`, token.id)
}

func (w *readerWorld) ask(t *testing.T, build *dispatchProcess, token twobuildToken) httpAnswer {
	t.Helper()
	return build.send(t, http.MethodGet, "/api/v1/whoami", "", http.Header{"Authorization": {"Bearer " + token.token}})
}

func (w *readerWorld) requireReadsOnly(t *testing.T, build *dispatchProcess, token twobuildToken) {
	t.Helper()
	name, bearer := w.builds.buildName(build), http.Header{"Authorization": {"Bearer " + token.token}}
	migrateSQL(t, w.builds.database, `update agent_tokens set last_used_at = null where id = $1`, token.id)
	var who struct {
		Scopes []string `json:"scopes"`
	}
	if answer := w.ask(t, build, token); answer.status != http.StatusOK || json.Unmarshal(answer.body, &who) != nil || !slices.Contains(who.Scopes, model.ScopeRead) {
		t.Errorf("the %s answers the whoami of the token %q %s, want 200 naming read", name, token.name, answer)
	}
	if !migrateRead[bool](t, w.builds.database, `select coalesce((select last_used_at is not null from agent_tokens where id = $1), false)`, token.id) {
		t.Errorf("the %s records no use of the token %q in agent_tokens", name, token.name)
	}
	if answer := build.send(t, http.MethodGet, "/api/v1/issues/"+w.issue, "", bearer); answer.status != http.StatusOK {
		t.Errorf("the %s answers a read with the token %q %d, want 200", name, token.name, answer.status)
	}
	answer := build.send(t, http.MethodPost, "/api/v1/issues/"+w.issue+"/comments", jsonBody(t, map[string]any{
		"body": readerComment, "actor": map[string]string{"kind": "session", "id": "twobuild-reader"},
	}), bearer)
	if answer.status != http.StatusForbidden || answer.code() != contracts.DispatchReadOnlyToken {
		t.Errorf("the %s answers a comment with the token %q %d %s, want 403 %s", name, token.name, answer.status, answer.code(), contracts.DispatchReadOnlyToken)
	}
	answer = build.send(t, http.MethodPatch, "/api/v1/me/agent-tokens/"+token.id, jsonBody(t, map[string]any{"scopes": []string{model.ScopePerson}}), asUser(dispatchTestLogin))
	if answer.status != http.StatusBadRequest || answer.code() != "TOKEN_SCOPES_INPUT" {
		t.Errorf("the %s answers a change of the scopes of the token %q %s, want 400 TOKEN_SCOPES_INPUT", name, token.name, answer)
	}
}

func (w *readerWorld) requireListedOnce(t *testing.T, build *dispatchProcess, tokens ...twobuildToken) {
	t.Helper()
	var listed []struct {
		ID     string   `json:"id"`
		Scopes []string `json:"scopes"`
	}
	getJSON(t, build, "/api/v1/me/agent-tokens", &listed)
	for _, token := range tokens {
		times := 0
		for _, item := range listed {
			if item.ID == token.id && slices.Contains(item.Scopes, model.ScopeRead) {
				times++
			}
		}
		if times != 1 {
			t.Errorf("the %s lists the token %q %d times as one that reads, want once", w.builds.buildName(build), token.name, times)
		}
	}
}

func (w *readerWorld) revoke(t *testing.T, build *dispatchProcess, token twobuildToken) {
	t.Helper()
	if answer := build.send(t, http.MethodDelete, "/api/v1/me/agent-tokens/"+token.id, "", asUser(dispatchTestLogin)); answer.status != http.StatusNoContent {
		t.Errorf("the %s answers the end of the token %q %s, want 204", w.builds.buildName(build), token.name, answer)
	}
}

func (w *readerWorld) requireRevoked(t *testing.T, build *dispatchProcess, token twobuildToken) {
	t.Helper()
	testwait.Until(t, "the "+w.builds.buildName(build)+" to refuse the revoked token "+token.name, func() (string, bool) {
		answer := w.ask(t, build, token)
		return answer.String(), answer.status == http.StatusUnauthorized && answer.code() == "TOKEN_REVOKED"
	})
}

// The earlier build makes read-only tokens before the migration and beside this build, and this build
// makes some too. Each stands in agent_tokens alone, reads and never writes through either build, is
// listed once by both, and is ended by either. The earlier build alone then finds every write. With
// the trigger off, this build misses a token of the earlier one.
func TestRoleHoldersAcrossBuilds(t *testing.T) {
	t.Parallel()
	builds := newTwoBuildsOnThePreviousSchema(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	project := uniqueProjectKey(t, "RDT")
	previous.createProject(t, project, "Read-only tokens")
	w := &readerWorld{builds: builds}
	w.issue, _ = previous.createIssueIn(t, project, "An issue a read-only token reads", "A spec to read.")

	var tokens []twobuildToken
	for _, name := range []string{"before 1", "before 2", "before 3"} {
		token := w.mint(t, previous, name)
		if at := w.places(t, token); at != [2]int{0, 1} {
			t.Fatalf("before the migration the token %q stands %v times in agent_tokens and agent_read_tokens, want [0 1]", name, at)
		}
		tokens = append(tokens, token)
	}
	builds.migrateLane(t, builds.executable)
	current := builds.startCurrent(t, nil)
	both := []*dispatchProcess{previous, current}
	for _, name := range []string{"older 1", "older 2", "older 3"} {
		tokens = append(tokens, w.mint(t, previous, name))
	}
	for _, name := range []string{"newer 1", "newer 2", "newer 3"} {
		tokens = append(tokens, w.mint(t, current, name))
	}
	for _, token := range tokens {
		if at := w.places(t, token); at != [2]int{1, 0} {
			t.Errorf("the token %q stands %v times in agent_tokens and agent_read_tokens, want [1 0]", token.name, at)
		}
		for _, build := range both {
			w.requireReadsOnly(t, build, token)
		}
	}
	for _, build := range both {
		w.requireListedOnce(t, build, tokens...)
	}
	if t.Failed() {
		t.Fatal("a build misses a write of the other, or writes with a token that only reads")
	}
	t.Logf("%d tokens, of the %s before and after the migration and of the %s: each stands in agent_tokens alone; both builds record its use, read with it, refuse its write, keep its scopes and list it once", len(tokens), builds.previousName(), builds.currentName())

	var live, ended []twobuildToken
	for at, token := range tokens {
		if at%3 == 2 {
			live = append(live, token)
			continue
		}
		first, second := both[at%3], both[1-at%3]
		w.revoke(t, first, token)
		row := w.row(t, token)
		w.revoke(t, second, token)
		if again := w.row(t, token); again != row {
			t.Errorf("the second end of the token %q, by the %s, changes its row from\n%s\nto\n%s", token.name, builds.buildName(second), row, again)
		}
		for _, build := range both {
			w.requireRevoked(t, build, token)
		}
		ended = append(ended, token)
	}
	t.Logf("%d tokens, half ended by each build first: both builds refuse each 401 TOKEN_REVOKED, and a second end by the other build changes nothing", len(ended))

	migrateSQL(t, builds.database, `alter table agent_read_tokens disable trigger agent_read_tokens_move`)
	missed := w.mint(t, previous, "without the trigger")
	at, answer := w.places(t, missed), w.ask(t, current, missed)
	if at != [2]int{0, 1} || answer.status != http.StatusUnauthorized {
		t.Errorf("without the trigger the token stands %v and the %s answers it %s, want [0 1] and 401", at, builds.currentName(), answer)
	}
	t.Logf("negative control, without the trigger: the token that the %s makes stands %v times in the two tables, and the %s answers it %s", builds.previousName(), at, builds.currentName(), answer)
	migrateSQL(t, builds.database, `alter table agent_read_tokens enable trigger agent_read_tokens_move`)
	migrateSQL(t, builds.database, `delete from agent_read_tokens where id = $1`, missed.id)

	stop(t, previous, current)
	alone := builds.startPrevious(t, nil)
	late := w.mint(t, alone, "older alone")
	if at := w.places(t, late); at != [2]int{1, 0} {
		t.Errorf("the token that the %s makes alone stands %v times in the two tables, want [1 0]", builds.previousName(), at)
	}
	live = append(live, late)
	for _, token := range live {
		w.requireReadsOnly(t, alone, token)
	}
	for _, token := range ended {
		w.requireRevoked(t, alone, token)
	}
	w.requireListedOnce(t, alone, append(slices.Clone(live), ended...)...)
	t.Logf("the %s alone reads with %d tokens, refuses their writes, refuses the %d ended ones and lists each once", builds.previousName(), len(live), len(ended))

	if comments := migrateRead[int](t, builds.database, `select count(*) from comments where body = $1`, readerComment); comments != 0 {
		t.Errorf("%d comments were written with tokens that only read, want none", comments)
	}
}
