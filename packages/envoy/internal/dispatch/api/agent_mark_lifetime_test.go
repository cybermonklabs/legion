package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type agentMarkSender struct {
	rig   *privateProjectRig
	login string
}

func newAgentMarkSender(t *testing.T, login string, intercepts ...func(http.ResponseWriter, *http.Request) bool) agentMarkSender {
	t.Helper()
	rig := newSeenSessionsRig(t, nil, intercepts...)
	seedExec(t, rig.database, "the visible agent beside the marked one", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $2, true, $3)`, seenUnmarked, brokerTestProject, brokerTestPerson)
	return agentMarkSender{rig: rig, login: login}
}

func (sender agentMarkSender) send(t *testing.T, way agentMarkWay, session, attempt string) *httptest.ResponseRecorder {
	t.Helper()
	key := strings.ReplaceAll(attempt+"-"+way.name+"-"+session, " ", "-")
	return keyedRequest(t, sender.rig.handler, way.method, way.path(session), way.body(session), sender.login, key)
}

func (sender agentMarkSender) requireRefused(t *testing.T, way agentMarkWay, session, attempt string) *httptest.ResponseRecorder {
	t.Helper()
	before := storedAgentMarks(t, sender.rig)
	response := sender.send(t, way, session, attempt)
	requireTaken(t, "refuse the mark on "+session+", "+attempt, response, http.StatusBadRequest)
	if code, _ := refusalOf(t, response); code != "INVALID_STATE" {
		t.Errorf("the mark on %s, %s, is refused as %s, want INVALID_STATE", session, attempt, code)
	}
	if after := storedAgentMarks(t, sender.rig); after != before {
		t.Errorf("the refused mark on %s, %s, changed what is stored from %s to %s", session, attempt, before, after)
	}
	return response
}

// TestAMarkWaitsForASilentListener holds that the word of a listener that said nothing neither takes nor refuses a mark
// on an agent with no stored row, and that the same request under its key is decided once the listener answers.
func TestAMarkWaitsForASilentListener(t *testing.T) {
	t.Parallel()
	for name, silence := range map[string]struct {
		code   string
		answer func(http.ResponseWriter)
	}{
		"unreachable": {"ENVOY_UNAVAILABLE", func(w http.ResponseWriter) { http.Error(w, "listener restarting", http.StatusServiceUnavailable) }},
		"refilling":   {"ENVOY_REFILLING", func(w http.ResponseWriter) { answerListRefilling(w, "7") }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var answers atomic.Bool
			sender := newAgentMarkSender(t, followerReaders[0].login, func(w http.ResponseWriter, r *http.Request) bool {
				if answers.Load() || r.URL.Path != "/v1/sessions" {
					return false
				}
				silence.answer(w)
				return true
			})
			sender.rig.served.deps.ListenerRosterUncached = true
			sender.rig.makePrivate(t)
			for _, way := range agentMarkWays() {
				before := storedAgentMarks(t, sender.rig)
				unknown := sender.send(t, way, seenNever, "waiting")
				requireTaken(t, way.name+": wait for the listener", unknown, http.StatusServiceUnavailable)
				if code, _ := refusalOf(t, unknown); code != silence.code {
					t.Errorf("%s: a silent listener answers %s, want %s", way.name, code, silence.code)
				}
				for _, session := range []string{seenHidden, seenLiveOnly} {
					waiting := sender.send(t, way, session, "waiting")
					if differences := answerDifferences(waiting, unknown, strings.NewReplacer(seenNever, session)); len(differences) > 0 {
						t.Errorf("%s: while the listener is silent %s is told from an unknown agent: %s", way.name, session, strings.Join(differences, "; "))
					}
				}
				if after := storedAgentMarks(t, sender.rig); after != before {
					t.Errorf("%s: a mark that waits changed what is stored from %s to %s", way.name, before, after)
				}
				requireTaken(t, way.name+": mark a stored agent without the listener", sender.send(t, way, seenPlaced, "stored"), http.StatusOK)
			}
			answers.Store(true)
			for _, way := range agentMarkWays() {
				requireTaken(t, way.name+": repeat the mark on an agent that only the listener lists",
					sender.send(t, way, seenLiveOnly, "waiting"), http.StatusOK)
				sender.requireRefused(t, way, seenNever, "waiting")
				sender.requireRefused(t, way, seenHidden, "waiting")
			}
		})
	}
}

// TestAnAgentWithoutARowIsMarkedUntilTheFillEnds holds that an agent that ended before Dispatch stored agents is taken
// from a caller who sees every project until the fill has made its row, and that the end of the fill leaves the mark.
func TestAnAgentWithoutARowIsMarkedUntilTheFillEnds(t *testing.T) {
	t.Parallel()
	full := newAgentMarkSender(t, followerReaders[0].login)
	limited := agentMarkSender{rig: full.rig, login: followerReaders[1].login}
	reopenSessionFill(t, full.rig.database)
	ended := func(index int) string { return fmt.Sprintf("agent-that-ended-long-ago-%d", index) }
	for index, way := range agentMarkWays() {
		requireTaken(t, way.name+": mark an agent whose row the fill still owes", full.send(t, way, ended(index), "owed"), http.StatusOK)
		limited.requireRefused(t, way, ended(index), "limited")
	}
	endSessionFill(t, full.rig.database)
	for index, way := range agentMarkWays() {
		full.requireRefused(t, way, seenNever, "after the fill")
		kept := decodeBody[markV2](t, dispatchRequest(t, full.rig.handler, http.MethodGet, "/api/v2/me/marks/agent/"+ended(index), nil, full.login))
		if kept.PinnedAt == nil {
			t.Errorf("%s: the end of the fill took the mark on %s away", way.name, ended(index))
		}
	}
	reopenSessionFill(t, full.rig.database)
	full.rig.makePrivate(t)
	for _, way := range agentMarkWays() {
		full.requireRefused(t, way, seenNever, "beside a private project")
	}
}

// TestAnEarlierMarkOnAHiddenAgentStays holds that a person keeps and reads the marks that they made before the agent
// was hidden from them, that the key of such a mark no longer answers with its success, and that a write of more than
// an unpin changes none of them until they see the agent again.
func TestAnEarlierMarkOnAHiddenAgentStays(t *testing.T) {
	t.Parallel()
	sender := newAgentMarkSender(t, followerReaders[0].login)
	rig := sender.rig
	for _, way := range agentMarkWays() {
		requireTaken(t, way.name+": mark the agent while it is visible", sender.send(t, way, seenHidden, "early"), http.StatusOK)
	}
	paths := []string{"/api/v1/me/agents/state", "/api/v2/me/marks?kind=agent", "/api/v2/me/marks/agent/" + seenHidden}
	read := func(path string) string {
		t.Helper()
		response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, sender.login)
		requireTaken(t, "read "+path, response, http.StatusOK)
		return response.Body.String()
	}
	made := map[string]string{}
	for _, path := range paths {
		if made[path] = read(path); !strings.Contains(made[path], seenHidden) || !strings.Contains(made[path], `"pinned_at"`) {
			t.Fatalf("%s does not show the mark on %s: %s", path, seenHidden, made[path])
		}
	}
	requireKept := func(when string) {
		t.Helper()
		for _, path := range paths {
			if now := read(path); now != made[path] {
				t.Errorf("%s, %s answers %s, want the mark as it was made, %s", when, path, now, made[path])
			}
		}
	}

	rig.makePrivate(t)
	requireKept("once the agent is hidden")
	for _, way := range agentMarkWays() {
		for _, attempt := range []string{"early", "late"} {
			unknown, hidden := sender.requireRefused(t, way, seenNever, attempt), sender.requireRefused(t, way, seenHidden, attempt)
			if differences := answerDifferences(hidden, unknown, strings.NewReplacer(seenNever, seenHidden)); len(differences) > 0 {
				t.Errorf("%s: under the %s key the hidden agent is told from an unknown one: %s", way.name, attempt, strings.Join(differences, "; "))
			}
		}
	}
	for _, way := range agentMarkWaysOf(map[string]any{"pinned": false, "read_through": "2026-01-01T10:00:00Z"}) {
		sender.requireRefused(t, way, seenHidden, "unpin and more")
	}
	requireKept("after the refused marks")

	rig.makePublic(t)
	requireKept("once the agent is visible again")
	for _, way := range agentMarkWays() {
		again := sender.send(t, way, seenHidden, "early")
		requireTaken(t, way.name+": repeat the mark once the agent is visible again", again, http.StatusOK)
		if keyed := way.method == http.MethodPatch; replayed(again) != keyed {
			t.Errorf("%s: the early key replays its answer %t, want %t", way.name, replayed(again), keyed)
		}
	}
}

// seedPin stores a pin as an earlier write left it, also on an agent that has ended without a stored row.
func (sender agentMarkSender) seedPin(t *testing.T, session string) {
	t.Helper()
	seedExec(t, sender.rig.database, "the caller's pin", `insert into user_agent_pin (login, session_id, pinned_at)
		values ($1, $2, '2026-01-01T09:00:00Z')`, model.CanonicalLogin(sender.login), session)
}

func (sender agentMarkSender) markEvents(t *testing.T, session string) []map[string]any {
	t.Helper()
	rows, err := sender.rig.database.Pool.Query(t.Context(), `select payload from events
		where type = 'user_agent_state.updated' and payload->>'session_id' = $1 order by id`, session)
	if err != nil {
		t.Fatal(err)
	}
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[map[string]any])
	if err != nil {
		t.Fatal(err)
	}
	return payloads
}

// TestAPersonTakesTheirOwnPinOffAnyAgent holds that a full and a limited member read their own pin on any agent, that an
// unpin and nothing else is taken where the pin is the caller's, whatever Dispatch or the listener knows of the agent,
// that its key answers the repeat although the pin is gone, and that a person who has no pin there is told nothing by
// somebody else's.
func TestAPersonTakesTheirOwnPinOffAnyAgent(t *testing.T) {
	t.Parallel()
	var silent atomic.Bool
	full := newAgentMarkSender(t, followerReaders[0].login, func(w http.ResponseWriter, r *http.Request) bool {
		if !silent.Load() || r.URL.Path != "/v1/sessions" {
			return false
		}
		http.Error(w, "listener restarting", http.StatusServiceUnavailable)
		return true
	})
	rig := full.rig
	rig.served.deps.ListenerRosterUncached = true
	limited := agentMarkSender{rig: rig, login: followerReaders[1].login}
	const ended = "agent-that-ended-without-a-row"
	checkPinOf := func(sender, second agentMarkSender, state, session string) {
		t.Helper()
		for _, way := range agentMarkWaysOf(map[string]any{"pinned": false}) {
			where := state + ", " + way.name + ", " + session
			sender.seedPin(t, session)
			own := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/me/marks/agent/"+session, nil, sender.login)
			requireTaken(t, where+": read the caller's own pin", own, http.StatusOK)
			if mark := decodeBody[markV2](t, own); mark.Pinned == nil || !*mark.Pinned {
				t.Errorf("%s: the caller reads %s, want their own pin", where, own.Body)
			}
			pinned := second.requireRefused(t, way, session, state)
			unknown := second.requireRefused(t, way, seenNever, state)
			if differences := answerDifferences(pinned, unknown, strings.NewReplacer(seenNever, session)); len(differences) > 0 {
				t.Errorf("%s: a second person tells the pinned agent from an unknown one: %s", where, strings.Join(differences, "; "))
			}

			before := sender.markEvents(t, session)
			silent.Store(true)
			first := sender.send(t, way, session, state)
			silent.Store(false)
			requireTaken(t, where+": take the pin off while the listener is silent", first, http.StatusOK)
			if pins := countRows(t, rig.database, `select count(*) from user_agent_pin where session_id = $1`, session); pins != 0 {
				t.Errorf("%s: %d pins stay, want none", where, pins)
			}
			after := sender.markEvents(t, session)
			want := append(before, map[string]any{"login": sender.login, "session_id": session})
			if !reflect.DeepEqual(after, want) {
				t.Errorf("%s: the unpin leaves the events %v, want %v", where, after, want)
			}

			if way.method != http.MethodPatch {
				sender.requireRefused(t, way, session, state)
				continue
			}
			stored := storedAgentMarks(t, rig)
			again := sender.send(t, way, session, state)
			requireTaken(t, where+": repeat the unpin under its key", again, http.StatusOK)
			if !replayed(again) || again.Body.String() != first.Body.String() {
				t.Errorf("%s: the repeat answers %s, replayed %t, want the first answer %s", where, again.Body, replayed(again), first.Body)
			}
			if now := storedAgentMarks(t, rig); now != stored {
				t.Errorf("%s: the repeat changed what is stored from %s to %s", where, stored, now)
			}
			sender.requireRefused(t, way, session, state+"-another-key")
		}
	}
	check := func(state, session string) {
		t.Helper()
		checkPinOf(full, limited, state+" full member", session)
		checkPinOf(limited, full, state+" limited member", session)
	}
	check("every project public", ended)
	rig.makePrivate(t)
	check("one project private", ended)
	check("one project private", seenHidden)
	check("one project private", seenHiddenLive)
}

// TestAPinOnAHiddenAgentCountsNoHiddenReply holds that neither the lists nor an unpin tell a person how many replies
// they may not read. The same reply counts once the project is public, so it is there to be counted.
func TestAPinOnAHiddenAgentCountsNoHiddenReply(t *testing.T) {
	t.Parallel()
	sender := newAgentMarkSender(t, followerReaders[0].login)
	seedDirectReply(t, sender.rig.database, sender.login, seenHidden, privateTestProject)
	require := func(state string, want int) {
		t.Helper()
		read := func(path string) *httptest.ResponseRecorder {
			response := dispatchRequest(t, sender.rig.handler, http.MethodGet, path, nil, sender.login)
			requireTaken(t, state+": read "+path, response, http.StatusOK)
			return response
		}
		for _, way := range agentMarkWaysOf(map[string]any{"pinned": false})[:2] {
			sender.seedPin(t, seenHidden)
			kept := decodeBody[userAgentStates](t, read("/api/v1/me/agents/state"))[seenHidden]
			if kept.PinnedAt == nil || kept.UnreadReplies != want {
				t.Errorf("%s: the v1 list shows the pinned agent as %+v, want its pin and %d unread replies", state, kept, want)
			}
			marks := decodeBody[struct {
				Items []markV2 `json:"items"`
			}](t, read("/api/v2/me/marks?kind=agent")).Items
			index := slices.IndexFunc(marks, func(mark markV2) bool { return mark.ID == seenHidden })
			if index < 0 || marks[index].PinnedAt == nil || marks[index].UnreadReplies == nil || *marks[index].UnreadReplies != want {
				t.Errorf("%s: the v2 list shows the marks %+v, want the pin on %s and %d unread replies", state, marks, seenHidden, want)
			}
			response := sender.send(t, way, seenHidden, state)
			requireTaken(t, state+": unpin, "+way.name, response, http.StatusOK)
			unpinned := decodeBody[userAgentState](t, response)
			if unpinned.PinnedAt != nil || unpinned.UnreadReplies != want {
				t.Errorf("%s: %s answers the unpin with %s, want no pin and %d unread replies", state, way.name, response.Body, want)
			}
		}
	}
	sender.rig.makePrivate(t)
	require("hidden", 0)
	sender.rig.makePublic(t)
	require("public", 1)
}

// TestAnAgentThatNamesItselfIsMarked holds that a request marks the agent that it acts for although Dispatch has never
// seen it, and that naming itself opens no other agent.
func TestAnAgentThatNamesItselfIsMarked(t *testing.T) {
	t.Parallel()
	sender := newAgentMarkSender(t, followerReaders[0].login)
	sender.rig.makePrivate(t)
	token := personalTokenOwnedBy(t, sender.rig.database, sender.login, model.ScopePerson)
	for index, way := range agentMarkWays()[:2] {
		itself := fmt.Sprintf("agent-that-names-itself-%d", index)
		mark := func(session, query string) *httptest.ResponseRecorder {
			return agentRequest(t, sender.rig.handler, way.method, way.path(session)+query, way.body(session), token)
		}
		requireTaken(t, way.name+": mark an unknown agent that the request does not name", mark(itself, ""), http.StatusBadRequest)
		requireTaken(t, way.name+": mark the agent that the request acts for", mark(itself, "?session="+itself), http.StatusOK)
		requireTaken(t, way.name+": mark an unknown agent for another", mark(seenNever, "?session="+itself), http.StatusBadRequest)
	}
}
