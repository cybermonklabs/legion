package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestSessionTransportHistoryRoutesRespectVisibility(t *testing.T) {
	t.Parallel()
	const anotherPersonsSession = "00000000-0000-4000-8000-000000000821"
	const missingSession = "00000000-0000-4000-8000-000000000822"
	const protectedPage = "{\n  \"frames\" : [{\"text\":\"protected transcript prepared before revoke\"}]," +
		`"earlier":"older","session_id":"` + plannerSessionID + `","kind":"history","v":1}`
	const anotherPersonsPage = `{"v":1,"kind":"history","session_id":"` + anotherPersonsSession +
		`","frames":[{"text":"Alice's sole-user public transcript"}]}`
	const ownPage = `{"v":1,"kind":"history","session_id":"` + reviewerSessionID +
		`","frames":[{"text":"Bob's sole-user public transcript"}]}`
	const protectedProbe = "{\n \"v\":1,\"kind\":\"history\",\"session_id\":\"" + plannerSessionID +
		`","frames":[],"supported":true,"extension":"protected history support"}`
	const anotherPersonsProbe = `{"v":1,"kind":"history","session_id":"` + anotherPersonsSession + `","frames":[],"supported":true}`
	const ownProbe = `{"v":1,"kind":"history","session_id":"` + reviewerSessionID + `","frames":[],"supported":true}`
	memory := agentstream.NewMemory()
	var prepare func(context.Context) error
	source := &historyTestSource{Memory: memory, history: func(ctx context.Context, session, before string) (agentstream.Frame, error) {
		page, err := memory.History(ctx, session, before)
		if ready := prepare; err == nil && ready != nil {
			if err := ready(ctx); err != nil {
				return nil, err
			}
		}
		return page, err
	}}
	handler, database, deps := newTestServer(t, testServerOptions{agentStream: source})
	createPlainIssue(t, handler, "OPEN")
	createPlainIssue(t, handler, "VAULT")
	for _, session := range []struct {
		id, person, project, page, probe string
	}{
		{plannerSessionID, "alice", "VAULT", protectedPage, protectedProbe},
		{anotherPersonsSession, "alice", "OPEN", anotherPersonsPage, anotherPersonsProbe},
		{reviewerSessionID, "bob@example.com", "OPEN", ownPage, ownProbe},
	} {
		settled, err := store.RecordSessionUse(t.Context(), database.Pool, store.SessionUse{
			Session: session.id, Person: session.person, Project: session.project, Projects: []string{session.project}, Broker: true,
		})
		if err != nil || !settled {
			t.Fatalf("record %s's canonical use: settled=%t error=%v", session.id, settled, err)
		}
		var person, project string
		var targets []string
		if err := database.Pool.QueryRow(t.Context(), `select person, project_key, target_project_keys from agent_sessions where id = $1`, session.id).Scan(&person, &project, &targets); err != nil {
			t.Fatal(err)
		}
		if person != session.person || project != session.project || !slices.Equal(targets, []string{session.project}) {
			t.Fatalf("session %s: person=%q project=%q targets=%v, want %q and %q alone", session.id, person, project, targets, session.person, session.project)
		}
		memory.SetResponder(session.id, true)
		memory.SetHistory(session.id, "cursor", agentstream.Frame(session.page))
		memory.SetHistory(session.id, "probe", agentstream.Frame(session.probe))
	}
	type historyMode struct {
		name, before, header string
	}
	modes := []historyMode{
		{"cursor_absent", "cursor", ""},
		{"cursor_true", "cursor", "true"},
		{"cursor_false", "cursor", "false"},
		{"probe_absent", "probe", ""},
		{"probe_true", "probe", "true"},
		{"probe_false", "probe", "false"},
	}
	requireSourcePage := func(t *testing.T, response *httptest.ResponseRecorder, page, probe string, mode historyMode) {
		t.Helper()
		if mode.before == "probe" {
			page = probe
		}
		requireHistoryPage(t, response, page)
	}
	request := func(t *testing.T, version, session, person string, mode historyMode) *http.Request {
		t.Helper()
		r := newDispatchRequest(t, http.MethodGet, "/api/"+version+"/agents/"+session+"/stream/history?before="+mode.before, nil, person)
		if mode.header != "" {
			r.Header.Set(contracts.DispatchAgentHistoryProbeHeader, mode.header)
		}
		return r.WithContext(t.Context())
	}
	get := func(t *testing.T, version, session, person string, mode historyMode) *httptest.ResponseRecorder {
		t.Helper()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request(t, version, session, person, mode))
		return response
	}
	requireUnanswered := func(t *testing.T, response *httptest.ResponseRecorder, session string, mode historyMode) {
		t.Helper()
		if mode.before == "probe" && mode.header == "true" {
			requireHistoryPage(t, response, `{"v":1,"kind":"history","session_id":"`+session+`","frames":[],"supported":false}`+"\n")
			return
		}
		requireHistoryRefusal(t, response, apicode.AgentHistoryNoAnswer)
	}
	requireMissingAnswer := func(t *testing.T, response, missing *httptest.ResponseRecorder, session string, mode historyMode) {
		t.Helper()
		requireUnanswered(t, response, session, mode)
		if differences := answerDifferences(response, missing, strings.NewReplacer(missingSession, session)); len(differences) != 0 {
			t.Fatalf("hidden and missing history differ: %s", strings.Join(differences, "; "))
		}
	}
	for _, version := range []string{"v1", "v2"} {
		t.Run("all_public/"+version, func(t *testing.T) {
			requireHistoryPage(t, get(t, version, plannerSessionID, "bob@example.com", modes[0]), protectedPage)
		})
	}
	makeMessageProjectPrivate(t, deps)
	seedMember(t, database, deps, "bob@example.com", "restricted", "OPEN")
	seedMember(t, database, deps, "carol@example.com", "full", "")
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Run("visibility", func(t *testing.T) {
				for _, mode := range modes {
					t.Run(mode.name, func(t *testing.T) {
						requireSourcePage(t, get(t, version, plannerSessionID, "alice", mode), protectedPage, protectedProbe, mode)
						requireSourcePage(t, get(t, version, anotherPersonsSession, "alice", mode), anotherPersonsPage, anotherPersonsProbe, mode)
						requireSourcePage(t, get(t, version, reviewerSessionID, "bob@example.com", mode), ownPage, ownProbe, mode)
						missing := get(t, version, missingSession, "bob@example.com", mode)
						requireUnanswered(t, missing, missingSession, mode)
						for _, session := range []string{plannerSessionID, anotherPersonsSession} {
							requireMissingAnswer(t, get(t, version, session, "bob@example.com", mode), missing, session, mode)
						}
						unlisted := get(t, version, missingSession, "carol@example.com", mode)
						requireUnanswered(t, unlisted, missingSession, mode)
						requireMissingAnswer(t, get(t, version, plannerSessionID, "carol@example.com", mode), unlisted, plannerSessionID, mode)
					})
				}
			})
			t.Run("revoke_during_preparation", func(t *testing.T) {
				for _, mode := range modes {
					t.Run(mode.name, func(t *testing.T) {
						seedMember(t, database, deps, "carol@example.com", "full", "VAULT")
						for _, revoke := range []bool{false, true} {
							name := "grant_kept"
							if revoke {
								name = "revoked"
							}
							t.Run(name, func(t *testing.T) {
								entered, release := make(chan struct{}), make(chan struct{})
								resume := sync.OnceFunc(func() { close(release) })
								defer resume()
								prepare = func(ctx context.Context) error {
									close(entered)
									select {
									case <-release:
										return nil
									case <-ctx.Done():
										t.Errorf("history responder canceled before its page was released: %v", ctx.Err())
										return ctx.Err()
									}
								}
								r := request(t, version, plannerSessionID, "carol@example.com", mode)
								answered := make(chan *httptest.ResponseRecorder, 1)
								go func() {
									response := httptest.NewRecorder()
									handler.ServeHTTP(response, r)
									answered <- response
								}()
								select {
								case <-entered:
								case response := <-answered:
									t.Fatalf("history answered before the responder prepared its page: %d %s", response.Code, response.Body.String())
								case <-t.Context().Done():
									t.Fatal("the responder did not prepare its history page")
								}
								if revoke {
									accessWrite(t, database, "revoke Carol's VAULT grant while history is prepared", func(tx pgx.Tx) error {
										_, _, err := access.RemovePrincipal(t.Context(), tx, deps.Events, "VAULT", access.PrincipalPerson, "carol@example.com", model.BrowserActor("alice"))
										return err
									})
								}
								resume()
								response := testwait.Receive(t, "history after its responder resumed", answered)
								prepare = nil
								if !revoke {
									requireSourcePage(t, response, protectedPage, protectedProbe, mode)
									return
								}
								missing := get(t, version, missingSession, "carol@example.com", mode)
								requireUnanswered(t, missing, missingSession, mode)
								requireMissingAnswer(t, response, missing, plannerSessionID, mode)
								requireSourcePage(t, get(t, version, reviewerSessionID, "bob@example.com", mode), ownPage, ownProbe, mode)
								requireSourcePage(t, get(t, version, plannerSessionID, "alice", mode), protectedPage, protectedProbe, mode)
							})
						}
					})
				}
			})
		})
	}
}
