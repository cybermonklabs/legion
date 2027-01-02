//go:build twobuild

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// twoBuildDaemonOrigin is the Dispatch origin (DISPATCH_SERVER_URL) a daemon's proofs name: the
// verifier takes a proof only for that origin, so a fixed one serves whatever port each build holds.
const twoBuildDaemonOrigin = "http://127.0.0.1:6901"

// twoBuildDaemonBroker starts a broker of daemons' tokens and gives the settings that point a build at it.
func twoBuildDaemonBroker(t *testing.T) (*ciphertokentest.StubBroker, map[string]string) {
	t.Helper()
	broker := ciphertokentest.NewStubBroker(t)
	return broker, map[string]string{
		"DISPATCH_AGENT_SECRETS_URL":                broker.Server.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "daemon-account", "fixture-account"),
		"DISPATCH_SERVER_URL":                       twoBuildDaemonOrigin,
	}
}

// sendAsDaemon sends one write as project's daemon, which proves its session with a broker token
// bound to a new key, so no proof is spent twice.
func sendAsDaemon(t *testing.T, p *dispatchProcess, broker *ciphertokentest.StubBroker, project, method, path, body string) httpAnswer {
	t.Helper()
	caller := ciphertokentest.NewCaller(t)
	token := "two-build-daemon-" + caller.JKT()
	broker.Says(token, ciphertoken.Introspection{
		Active: true, ClientID: cipheroauth.ExchangeClientID, ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8)),
		Person: dispatchTestLogin, Session: cipheroauth.LegionDaemonSessionPrefix + project, Scope: cipheroauth.ScopeLegionStatus,
		ProjectScope: cipheroauth.ProjectScopeNamed, Projects: []string{project}, Thumbprint: caller.JKT(),
	})
	return p.send(t, method, path, body, caller.Signed(t, method, twoBuildDaemonOrigin+path, token).Header)
}

func roleHolderBody(t *testing.T, session string, body map[string]any) string {
	t.Helper()
	named := map[string]any{"actor": map[string]string{"kind": "session", "id": session}}
	for key, value := range body {
		named[key] = value
	}
	return jsonBody(t, named)
}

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

type roleHolderPair struct {
	Role    string `json:"role"`
	Session string `json:"session"`
}

type storedRoleHolderState struct {
	rows, event      string
	revision, events int64
}

func readRoleHolderState(t *testing.T, database *store.Store, issue string) storedRoleHolderState {
	t.Helper()
	var state storedRoleHolderState
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce((select jsonb_agg(to_jsonb(h) order by h.role, h.session)::text from issue_role_session_holders h where h.issue_key = $1), '[]'),
		       coalesce((select e.payload::text from events e where e.issue_key = $1 and e.type = 'issue.role_holders_changed' order by e.id desc limit 1), '{}'),
		       coalesce((select r.revision from issue_role_holder_revisions r where r.issue_key = $1), 0),
		       (select count(*) from events e where e.issue_key = $1 and e.type = 'issue.role_holders_changed')
	`, issue).Scan(&state.rows, &state.event, &state.revision, &state.events); err != nil {
		t.Fatalf("read the stored role holders of %s: %v", issue, err)
	}
	return state
}

func holdOutOfDateOlderRoleHolders(t *testing.T, database *store.Store, issue string, holders []roleHolderPair) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the older rows of %s: %v", issue, err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if _, err := tx.Exec(t.Context(), `select pg_catalog.set_config('legion.role_holders_by_session', 'on', true), pg_catalog.set_config('legion.role_holder_revision', 'on', true)`); err != nil {
		t.Fatalf("keep the older rows of %s from the triggers: %v", issue, err)
	}
	if _, err := tx.Exec(t.Context(), `delete from issue_role_holders where issue_key = $1`, issue); err != nil {
		t.Fatalf("clear the older rows of %s: %v", issue, err)
	}
	for _, holder := range holders {
		if _, err := tx.Exec(t.Context(), `insert into issue_role_holders (issue_key, role, session) values ($1, $2, $3)`, issue, holder.Role, holder.Session); err != nil {
			t.Fatalf("store the older row of %s %s on %s: %v", holder.Role, holder.Session, issue, err)
		}
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit the older rows of %s: %v", issue, err)
	}
}

// Each build replaces an issue's role holders after the other build did, on each route that publishes
// them. The publications run once with rows in the older table issue_role_holders that match no
// published set, and once with the rows the two builds leave there: the set the previous build
// published last, which it then publishes again after the current build replaced it. A changed set
// raises the revision by one, appends one event that names the set before it, and both builds read it;
// a repeated set changes no row, no revision and no event. The per-role set is read at /api/v1 too.
func TestRoleHoldersAcrossBuilds(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	broker, env := twoBuildDaemonBroker(t)
	previous := builds.startPrevious(t, env)
	current := builds.startCurrent(t, env)
	project := uniqueProjectKey(t, "RHM")
	current.createProject(t, project, "A project the previous build publishes to")
	outOfDate := []roleHolderPair{{"architect", "ses-2"}, {"tester", "ses-1"}, {"reviewer", "ses-out-of-date"}}
	first := []roleHolderPair{{"architect", "ses-1"}, {"tester", "ses-2"}}
	second := []roleHolderPair{{"architect", "ses-1"}, {"tester", "ses-3"}}
	swapped := []roleHolderPair{{"architect", "ses-3"}, {"tester", "ses-1"}}
	none := []roleHolderPair{}
	for _, route := range []struct {
		put   string
		reads []string
	}{
		{"/api/v2/issues/%s/role-holder-set", []string{"/api/v1/issues/%s/role-holders", "/api/v2/issues/%s/role-holder-set"}},
		{"/api/v2/issues/%s/role-holder-session-set", []string{"/api/v2/issues/%s/role-holder-session-set"}},
	} {
		for _, planted := range []bool{true, false} {
			name := route.put + " with the older rows the builds leave"
			if planted {
				name = route.put + " with older rows of no published set"
			}
			t.Run(name, func(t *testing.T) {
				issue := createLegionIssue(t, current, project, "R of "+name)
				stored, before := none, readRoleHolderState(t, builds.database, issue)
				for step, publication := range []struct {
					build *dispatchProcess
					set   []roleHolderPair
				}{
					{previous, first},
					{current, second},
					{previous, second},
					{previous, swapped},
					{current, swapped},
					{current, second},
					{previous, swapped},
					{previous, none},
					{current, none},
					{current, first},
					{previous, first},
				} {
					what := fmt.Sprintf("publication %d, of %v by the %s", step+1, publication.set, builds.buildName(publication.build))
					if planted {
						holdOutOfDateOlderRoleHolders(t, builds.database, issue, outOfDate)
					}
					answer := sendAsDaemon(t, publication.build, broker, project, http.MethodPut, fmt.Sprintf(route.put, issue),
						roleHolderBody(t, cipheroauth.LegionDaemonSessionPrefix+project, map[string]any{"holders": publication.set}))
					if answer.status != http.StatusOK {
						t.Fatalf("%s: %s", what, answer)
					}
					answers := map[string][]byte{"its answer": answer.body}
					for _, read := range route.reads {
						path := fmt.Sprintf(read, issue)
						for _, build := range []*dispatchProcess{previous, current} {
							answers["a read of "+path+" from the "+builds.buildName(build)] = build.call(t, http.MethodGet, path, "", http.StatusOK)
						}
					}
					for reader, body := range answers {
						var read struct {
							Holders []roleHolderPair `json:"holders"`
						}
						if err := json.Unmarshal(body, &read); err != nil || !slices.Equal(read.Holders, publication.set) {
							t.Errorf("%s: %s names %s (%v), want %v", what, reader, body, err, publication.set)
						}
					}
					after := readRoleHolderState(t, builds.database, issue)
					if slices.Equal(publication.set, stored) {
						if after != before {
							t.Errorf("%s, the stored set, changed %+v to %+v", what, before, after)
						}
					} else {
						if after.revision != before.revision+1 || after.events != before.events+1 {
							t.Errorf("%s moved the revision from %d to %d and the events from %d to %d, want one more of each",
								what, before.revision, after.revision, before.events, after.events)
						}
						var event struct {
							Holders         []roleHolderPair `json:"holders"`
							PreviousHolders []roleHolderPair `json:"previous_holders"`
						}
						if err := json.Unmarshal([]byte(after.event), &event); err != nil ||
							!slices.Equal(event.Holders, publication.set) || !slices.Equal(event.PreviousHolders, stored) {
							t.Errorf("%s appended %s (%v), want %v after %v", what, after.event, err, publication.set, stored)
						}
					}
					stored, before = publication.set, after
				}
			})
		}
	}
}
