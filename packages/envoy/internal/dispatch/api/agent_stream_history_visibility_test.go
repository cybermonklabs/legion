package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
	storetest.CompleteSessionHistory(t, database)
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

const (
	replayedTurns = 3
	pagedTurns    = 2
)

// longConversation is the host of one session, which keeps every turn. Its replay holds the newest turns and a page
// holds the turns before its cursor, which is the number of the first turn that the reader has.
type longConversation struct {
	*agentstream.Memory
	turns atomic.Int64
}

func (host *longConversation) part(kind string, end, size int) agentstream.Frame {
	first := max(end-size, 0)
	var frames []string
	for turn := first; turn < end; turn++ {
		frames = append(frames, fmt.Sprintf(`{"kind":"message","seq":%d}`, turn))
	}
	earlier := ""
	if first > 0 {
		earlier = fmt.Sprintf(`,"earlier":"%d"`, first)
	}
	return agentstream.Frame(fmt.Sprintf(`{"v":1,"kind":%q,"session_id":%q,"frames":[%s]%s}`,
		kind, plannerSessionID, strings.Join(frames, ","), earlier))
}

func (host *longConversation) Replay(_ context.Context, session string) (agentstream.Frame, error) {
	if session != plannerSessionID {
		return nil, agentstream.ErrNoResponder
	}
	return host.part("replay", int(host.turns.Load()), replayedTurns), nil
}

func (host *longConversation) History(_ context.Context, session, before string) (agentstream.Frame, error) {
	end, err := strconv.Atoi(before)
	if session != plannerSessionID || err != nil {
		return nil, agentstream.ErrNoResponder
	}
	return host.part("history", end, pagedTurns), nil
}

func TestAConversationAfterALongGapReadsWholeOrAsAMissingSessions(t *testing.T) {
	t.Parallel()
	const reader, missing = "carol@example.com", "00000000-0000-4000-8000-000000000823"
	const gap = replayedTurns + 2*pagedTurns
	database := storetest.Open(t)
	seedPeople(t, database, "alice", reader)
	notices := newNoticeHub(database)
	host := &longConversation{Memory: agentstream.NewMemory()}
	host.turns.Store(replayedTurns + pagedTurns)
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, notices: notices.hub, agentStream: host, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	seedRelayedSession(t, rig.handler, database, plannerSessionID, "VAULT")
	notices.run(t)
	change := func(t *testing.T, what string, write func()) {
		t.Helper()
		epoch := rig.served.socketAccess.Epoch()
		write()
		testwait.Receive(t, "the notice of "+what, epoch)
	}
	grant := func() { seedMember(t, database, rig.served.deps, reader, "full", "VAULT") }
	change(t, "the private project", func() { hideSocketProject(t, rig) })
	change(t, "the grant", grant)
	page := func(t *testing.T, version, session, login, before string) *httptest.ResponseRecorder {
		t.Helper()
		return dispatchRequest(t, rig.handler, http.MethodGet, "/api/"+version+"/agents/"+session+"/stream/history?before="+before, nil, login)
	}
	// requireWhole opens the conversation anew, follows the cursors back from its replay, and answers them.
	requireWhole := func(t *testing.T, version, login string) []string {
		t.Helper()
		client := rig.dialBuild(t, "dev", asUser(login))
		defer client.conn.Close()
		client.subscribeAgent(t, "agent", plannerSessionID)
		if got := client.agentFrame(t, "agent", "responder"); got != `{"v":1,"responding":true}` {
			t.Fatalf("%s's responder = %s, want one that answers", login, got)
		}
		frame := []byte(client.agentFrame(t, "agent", "replay"))
		var turns []int
		var cursors []string
		for {
			var part struct {
				Frames []struct {
					Seq int `json:"seq"`
				} `json:"frames"`
				Earlier string `json:"earlier"`
			}
			if err := json.Unmarshal(frame, &part); err != nil {
				t.Fatalf("decode %s: %v", frame, err)
			}
			var held []int
			for _, turn := range part.Frames {
				held = append(held, turn.Seq)
			}
			turns = append(held, turns...)
			if part.Earlier == "" {
				break
			}
			cursors = append(cursors, part.Earlier)
			answer := page(t, version, plannerSessionID, login, part.Earlier)
			if answer.Code != http.StatusOK {
				t.Fatalf("%s's page before %s: %d %s, want 200", login, part.Earlier, answer.Code, answer.Body)
			}
			frame = answer.Body.Bytes()
		}
		want := make([]int, host.turns.Load())
		for turn := range want {
			want[turn] = turn
		}
		if !slices.Equal(turns, want) {
			t.Errorf("%s reads the turns %v, want each of %v once and in order", login, turns, want)
		}
		return cursors
	}
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			cursors := requireWhole(t, version, reader)
			host.turns.Add(gap)
			cursors = append(cursors, requireWhole(t, version, reader)...)

			change(t, "the revoked grant", func() {
				accessWrite(t, database, "revoke the reader's grant", func(tx pgx.Tx) error {
					_, _, err := access.RemovePrincipal(t.Context(), tx, rig.served.deps.Events, "VAULT", access.PrincipalPerson, reader, model.BrowserActor("alice"))
					return err
				})
			})
			host.turns.Add(gap)
			for _, session := range []string{plannerSessionID, missing} {
				sessionUseTransportReplay(t, rig, reader, session, "", false)
			}
			for _, before := range cursors {
				hidden, absent := page(t, version, plannerSessionID, reader, before), page(t, version, missing, reader, before)
				requireHistoryRefusal(t, absent, apicode.AgentHistoryNoAnswer)
				if differences := answerDifferences(hidden, absent, strings.NewReplacer(missing, plannerSessionID)); len(differences) != 0 {
					t.Errorf("the page before %s of a hidden and of a missing conversation differ: %s", before, strings.Join(differences, "; "))
				}
			}
			requireWhole(t, version, "alice")

			change(t, "the grant given back", grant)
			requireWhole(t, version, reader)
		})
	}
}
