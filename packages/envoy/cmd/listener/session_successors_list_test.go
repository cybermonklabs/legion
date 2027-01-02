package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/sessionpath"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var (
	adasToken = oauthwire.Introspection{Person: "ada@example.com", ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{"INFRA"}}
	bobsToken = oauthwire.Introspection{Person: "bob@example.com", ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{"INFRA"}}
	jobsToken = oauthwire.Introspection{Service: "system:serviceaccount:example-ns:example-job", ProjectScope: oauthwire.ProjectScopePublic, Projects: []string{"PRIVA", "PRIVB"}}
)

func listRights(t *testing.T, token oauthwire.Introspection) (rights json.RawMessage, verified string) {
	t.Helper()
	rights, err := oauthwire.Authority(oauthwire.Claims{Person: token.Person, Service: token.Service, ProjectScope: token.ProjectScope, Projects: token.Projects}, nil)
	if err != nil {
		t.Fatalf("the rights of the token %+v: %v", token, err)
	}
	token.Active, token.ClientID, token.Session, token.Thumbprint = true, oauthwire.ExchangeClientID, "ses_list_rights", "thumbprint"
	caller, err := ciphertoken.SessionCaller(token)
	if err != nil {
		t.Fatalf("verify the token %+v: %v", token, err)
	}
	return rights, caller.Principal()
}

func ownList(rights json.RawMessage) listentry.List {
	return listentry.List{ContextID: strings.Repeat("c", 64), Scope: rights, ListID: "list", Topics: []string{}, TakenOff: map[string][]string{}}
}

func handedTo(rights json.RawMessage, successor string) listentry.List {
	list := ownList(rights)
	list.Topics, list.Handover = nil, &listentry.HandoverTo{To: successor, Since: 1, OfList: 1}
	return list
}

func movedBack(rights json.RawMessage) listentry.List {
	list, change := ownList(rights), uint64(2)
	list.Ended, list.LeftBy = "move", &change
	return list
}

type listLane struct{ client *bus.Client }

func newListLane(t *testing.T, url string, js natsgo.JetStreamContext) listLane {
	t.Helper()
	addStreamSubject(t, js, native.SessionListPrefix+"*")
	client, err := bus.Connect([]string{url}, answeredRequests(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	if err != nil {
		t.Fatalf("connect the listener to a log with the lane of the lists: %v", err)
	}
	t.Cleanup(client.Close)
	return listLane{client: client}
}

func (l listLane) stores(t *testing.T, sessionID string, list listentry.List) uint64 {
	t.Helper()
	header, body, err := listentry.Encode(listentry.Entry{Write: strings.Repeat("a", 32), Count: 1, List: list})
	if err != nil {
		t.Fatalf("encode the list entry of %s: %v", sessionID, err)
	}
	return l.publishes(t, sessionID, header, body)
}

func (l listLane) publishes(t *testing.T, sessionID string, header natsgo.Header, body []byte) uint64 {
	t.Helper()
	stored, err := l.client.JS().PublishMsg(&natsgo.Msg{Subject: native.SessionListPrefix + sessionID, Header: header, Data: body})
	if err != nil {
		t.Fatalf("store the list entry of %s: %v", sessionID, err)
	}
	return stored.Sequence
}

type successorsRig struct {
	listLane
	known *session.KnownSessions
	mux   *http.ServeMux
}

func newSuccessorsRig(t *testing.T) successorsRig {
	t.Helper()
	owner := setupPublishTestClient(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	return newSuccessorsRigOn(t, owner, nil)
}

func newSuccessorsRigOn(t *testing.T, owner *bus.Client, consumers *sessionDelivery) successorsRig {
	t.Helper()
	rig := successorsRig{listLane: newListLane(t, testnats.URL(t), owner.JS()), known: openKnownSessionsOn(t, owner.Conn, time.Now), mux: http.NewServeMux()}
	registerV1Routes(rig.mux, &listenerDeps{client: rig.client, known: rig.known, consumers: consumers, dispatchPrincipal: testDispatchPrincipal, clock: heldToTheGiveUp(t)}, "test-machine", logging.New("test"))
	return rig
}

func (r successorsRig) requireSuccessors(t *testing.T, sessionID, principal string, want ...string) {
	t.Helper()
	answer, recorder := readSuccessors(t, r.mux, sessionID)
	requireStatus(t, recorder, http.StatusOK, "the successors of "+sessionID)
	if !slices.Equal(answer.Successors, want) || answer.Principal != principal {
		t.Errorf("the successors of %s = %v for %q, want %v for %q", sessionID, answer.Successors, answer.Principal, want, principal)
	}
}

// The listener names the principal as Dispatch verifies it from a token with the rights that the lists hold.
func TestTheSuccessorsRouteFollowsTheHandoversOfTheNewPath(t *testing.T) {
	t.Parallel()
	rig := newSuccessorsRig(t)
	for name, token := range map[string]oauthwire.Introspection{"person": adasToken, "service": jobsToken} {
		t.Run(name, func(t *testing.T) {
			rights, verified := listRights(t, token)
			first, heir, grandheir := "ses_list_first_"+name, "ses_list_heir_"+name, "ses_list_grandheir_"+name
			rig.stores(t, first, handedTo(rights, heir))
			rig.stores(t, heir, handedTo(rights, grandheir))
			rig.stores(t, grandheir, ownList(rights))

			rig.requireSuccessors(t, first, verified, grandheir, heir)
		})
	}
}

// The read service writes a handover again before the log drops it, so the older of two can have the higher number.
func TestTheSuccessorsRouteFollowsAHandoverThatWasWrittenAgain(t *testing.T) {
	t.Parallel()
	rig := newSuccessorsRig(t)
	rights, verified := listRights(t, adasToken)
	const replaced, heir, last = "ses_again_0_replaced", "ses_again_1_heir", "ses_again_2_last"
	renewed := handedTo(rights, heir)
	first := rig.stores(t, replaced, renewed)
	rig.stores(t, heir, handedTo(rights, last))
	renewed.FirstSeq = &first
	rig.stores(t, replaced, renewed)
	rig.stores(t, last, ownList(rights))

	rig.requireSuccessors(t, replaced, verified, heir, last)
}

func TestTheSuccessorsRouteFollowsAChainAcrossBothPaths(t *testing.T) {
	t.Parallel()
	rig := newSuccessorsRig(t)
	rights, verified := listRights(t, adasToken)
	const replaced, back, fresh, heir, last = "ses_paths_0_replaced", "ses_paths_1_back", "ses_paths_2_fresh", "ses_paths_3_heir", "ses_paths_4_last"
	rig.stores(t, replaced, handedTo(rights, back))
	rig.stores(t, back, movedBack(rights))
	rig.stores(t, fresh, handedTo(rights, heir))
	rig.stores(t, heir, ownList(rights))
	registerAs(t, rig.known, verified, back, last)
	writeHandoverRecords(t, rig.client, bus.HandoverSubject("plain-role", back, fresh), bus.HandoverSubject("plain-role", heir, last))

	rig.requireSuccessors(t, back, verified, fresh, heir, last)
	rig.requireSuccessors(t, replaced, "")
}

// A move can be newer than the last list. Where its record can no longer be read, it does not help that the listener
// remembers the move: nobody knows whether the list still counts.
func TestTheSuccessorsRouteGoesByTheRecordOfAMoveBeforeTheList(t *testing.T) {
	t.Parallel()
	delivery := newSessionConsumerRig(t)
	records := followMoves(t, delivery)
	rig := newSuccessorsRigOn(t, delivery.harness.client, delivery.deps.consumers)
	rights, verified := listRights(t, adasToken)
	others, _ := listRights(t, bobsToken)
	const (
		back, fresh, broken = "ses_move_back", "ses_move_fresh", "ses_move_broken"
		moved, heir         = "ses_move_moved", "ses_move_heir"
		unlisted, follow    = "ses_move_unlisted", "ses_move_follows"
	)
	registerAs(t, rig.known, verified, back, fresh, unlisted, follow)
	writeHandoverRecords(t, rig.client, bus.HandoverSubject("plain-role", back, fresh), bus.HandoverSubject("plain-role", unlisted, follow))
	records.put(t, back, moveEnded(native.SideLegacy, true))
	rig.stores(t, back, handedTo(others, broken))
	rig.publishes(t, broken, nil, []byte("no list"))
	records.damage(t, unlisted)
	records.put(t, moved, moveEnded(native.SideNative, false))
	rig.stores(t, moved, handedTo(rights, heir))
	rig.stores(t, heir, ownList(rights))

	rig.requireSuccessors(t, back, verified, fresh)
	records.delivery.askSide(testwait.Context(t), back, &sessionpath.Told{Path: "ended"})
	rig.requireSuccessors(t, back, verified, fresh)
	rig.requireSuccessors(t, unlisted, verified, follow)
	rig.requireSuccessors(t, moved, verified, heir)
	records.damage(t, moved)
	if _, recorder := readSuccessors(t, rig.mux, moved); recorder.Code != http.StatusServiceUnavailable {
		t.Errorf("the successors of a session with a list and a record of its moves that cannot be read are answered %d %s, want 503", recorder.Code, recorder.Body.String())
	}
}

// The stranger last registered with the listener as the principal of the chain, so only its list tells who it is now.
func TestTheSuccessorsRouteNamesNoSuccessorWhoseListIsOfAnotherPerson(t *testing.T) {
	t.Parallel()
	rig := newSuccessorsRig(t)
	rights, verified := listRights(t, adasToken)
	others, _ := listRights(t, bobsToken)
	const replaced, heir, stranger, beyond = "ses_person_replaced", "ses_person_heir", "ses_person_stranger", "ses_person_beyond"
	registerAs(t, rig.known, verified, stranger)
	rig.stores(t, replaced, handedTo(rights, heir))
	rig.stores(t, heir, handedTo(rights, stranger))
	rig.stores(t, stranger, handedTo(others, beyond))
	rig.stores(t, beyond, ownList(rights))

	rig.requireSuccessors(t, replaced, verified, heir)
}

func TestAListThatCannotBeReadInAChainIsUnavailableToBothCallers(t *testing.T) {
	t.Parallel()
	rig := newEndpointsRig(t)
	lane := newListLane(t, rig.url, rig.harness.client.JS())
	rig.deps.client = lane.client
	rights, _ := listRights(t, adasToken)
	const replaced, unreadable = "ses_unread_list_replaced", "ses_unread_list"
	lane.stores(t, replaced, handedTo(rights, unreadable))
	lane.publishes(t, unreadable, nil, []byte("no list"))
	rig.serve(t)

	requireRefusal(t, "a chain with a list that cannot be read", rig.ask(t, native.DispatchEndpointSessionsSuccessors, map[string]any{"session_id": replaced}),
		listenerwire.DispatchOutcomeUnavailable, listenerwire.DispatchUnavailableFailed)
	_, recorder := readSuccessors(t, rig.mux, replaced)
	requireStatus(t, recorder, http.StatusServiceUnavailable, "the successors of "+replaced)
	var refusal listenerwire.APIError
	if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil || refusal.Code != listenerwire.CodeMalformedRecord {
		t.Errorf("the 503's body %s decodes with code %q (%v), want the code %s", recorder.Body.String(), refusal.Code, err, listenerwire.CodeMalformedRecord)
	}
}

// Both sessions last registered with INFRA, and the newer rights in their lists name a project that the caller may not see.
func TestACallerWhoMayNotSeeEachProjectGetsNoSuccessorFromAList(t *testing.T) {
	t.Parallel()
	moved := adasToken
	moved.Projects = []string{"PRIV"}
	rights, verified := listRights(t, moved)
	const replaced, heir = "ses_seen_replaced", "ses_seen_heir"
	chain := func(t *testing.T, rig *edgeRig) {
		t.Helper()
		lane := newListLane(t, rig.url, rig.harness.client.JS())
		rig.deps.client = lane.client
		registerScoped(t, rig.deps.known, verified, []string{"INFRA"}, replaced, heir)
		rig.placeElsewhere(t, heir, "INFRA")
		lane.stores(t, replaced, handedTo(rights, heir))
		lane.stores(t, heir, ownList(rights))
	}
	const path = "/v1/sessions/" + replaced + "/successors"
	requireNamed := func(t *testing.T, who string, recorder *httptest.ResponseRecorder, want ...string) {
		t.Helper()
		requireStatus(t, recorder, http.StatusOK, "the successors for "+who)
		var answer listenerwire.SessionSuccessors
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || !slices.Equal(answer.Successors, want) {
			t.Errorf("the successors for %s are answered %s (%v), want %v", who, recorder.Body.String(), err, want)
		}
	}

	t.Run("a token that does not name each private project", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRig(t)
		chain(t, rig.edgeRig)
		rig.makePrivate(t, "PRIV")
		requireNamed(t, "Dispatch", rig.callDispatch(t, http.MethodGet, path, ""), heir)
		requireNamed(t, "the token", rig.call(t, http.MethodGet, rig.namedToken(privIntruder, "INFRA"), path, ""))
	})
	t.Run("an edge", func(t *testing.T) {
		t.Parallel()
		rig := newEdgeRigServing(t, []string{"INFRA"})
		rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
		chain(t, rig)
		open := httptest.NewRecorder()
		rig.mux.ServeHTTP(open, httptest.NewRequest(http.MethodGet, path, nil))
		requireNamed(t, "a caller of no edge", open, heir)
		requireNamed(t, "the edge", rig.call(t, http.MethodGet, rig.personToken(privIntruder, "INFRA"), path, ""))
	})
}
