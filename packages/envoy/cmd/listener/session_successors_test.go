package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func writeHandoverRecords(t *testing.T, client *bus.Client, subjects ...string) {
	t.Helper()
	for _, subject := range subjects {
		if err := client.WriteTakeoverRecord(t.Context(), subject, bus.TakeoverRecord{ClaimedAt: 1}); err != nil {
			t.Fatalf("write the record %s: %v", subject, err)
		}
	}
}

const testDispatchPrincipal = "system:serviceaccount:example-ns:example-dispatch"

func readSuccessors(t *testing.T, handler http.Handler, session string) (listenerwire.SessionSuccessors, *httptest.ResponseRecorder) {
	t.Helper()
	return readSuccessorsAs(t, handler, session, testDispatchPrincipal)
}

func readSuccessorsAs(t *testing.T, handler http.Handler, session, identity string) (listenerwire.SessionSuccessors, *httptest.ResponseRecorder) {
	t.Helper()
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, successorsRequest(context.Background(), session, identity))
	var answer listenerwire.SessionSuccessors
	if recorder.Code == http.StatusOK {
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode the successors of %s %s: %v", session, recorder.Body.String(), err)
		}
	}
	return answer, recorder
}

func successorsRequest(ctx context.Context, session, identity string) *http.Request {
	if identity != "" {
		ctx = withVerifiedPrincipal(ctx, identity)
	}
	return httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/sessions/"+session+"/successors", nil)
}

func registerAs(t *testing.T, known *session.KnownSessions, principal string, sessionIDs ...string) {
	t.Helper()
	for _, sessionID := range sessionIDs {
		admission, err := known.AdmitRegistration(testwait.Context(t), sessionID, principal, nil, nil)
		if err != nil {
			t.Fatalf("admit %s's registration as %q: %v", sessionID, principal, err)
		}
		if err := known.RecordRegistrationWithin(testwait.Context(t), admission, session.KnownSession{SessionID: sessionID, Principal: principal}, nil); err != nil {
			t.Fatalf("record %s's registration as %q: %v", sessionID, principal, err)
		}
	}
}

func TestTheSuccessorsRouteNamesTheSessionsThatReplacedASession(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	known := openKnownSessionsOn(t, client.Conn, time.Now)
	const replaced, unrecorded = "ses_successors_route_replaced", "ses_successors_route_unrecorded"
	registerAs(t, known, "", replaced, "ses_successors_route_a", "ses_successors_route_b")
	writeHandoverRecords(t, client,
		bus.HandoverSubject("ACME.reviewer", replaced, "ses_successors_route_b"),
		bus.HandoverSubject("plain-role", replaced, "ses_successors_route_a"),
		bus.TakeoverSubject("plain-role", replaced, "attempt1"),
		bus.HandoverSubject("plain-role", unrecorded, "ses_successors_route_a"),
	)
	mux := http.NewServeMux()
	registerV1Routes(mux, &listenerDeps{client: client, known: known, clock: heldToTheGiveUp(t)}, "test-machine", logging.New("test"))

	answer, recorder := readSuccessors(t, mux, replaced)
	requireStatus(t, recorder, http.StatusOK, "the successors of "+replaced)
	if want := []string{"ses_successors_route_a", "ses_successors_route_b"}; answer.SessionID != replaced || !slices.Equal(answer.Successors, want) {
		t.Errorf("the successors of %s = %+v, want %v", replaced, answer, want)
	}

	for _, nobody := range []string{"ses_successors_route_unreplaced", unrecorded} {
		answer, recorder = readSuccessors(t, mux, nobody)
		requireStatus(t, recorder, http.StatusOK, "the successors of "+nobody)
		if !strings.Contains(recorder.Body.String(), `"successors":[]`) || answer.SessionID != nobody {
			t.Errorf("the successors of %s = %s, want the empty list", nobody, recorder.Body.String())
		}
	}
}

func TestTheSuccessorsRouteFollowsAChainOfOnePrincipal(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	known := openKnownSessionsOn(t, client.Conn, time.Now)
	const (
		first, heir, spare, grandheir = "ses_chain_first", "ses_chain_heir", "ses_chain_spare", "ses_chain_grandheir"
		stranger, beyond              = "ses_chain_stranger", "ses_chain_beyond"
	)
	registerAs(t, known, "example-fleet", first, heir, spare, grandheir, beyond)
	registerAs(t, known, "ada@example.com", stranger)
	writeHandoverRecords(t, client,
		bus.HandoverSubject("plain-role", first, heir),
		bus.HandoverSubject("plain-role", first, spare),
		bus.HandoverSubject("plain-role", heir, grandheir),
		bus.HandoverSubject("plain-role", grandheir, first),
		bus.HandoverSubject("plain-role", grandheir, stranger),
		bus.HandoverSubject("plain-role", stranger, beyond),
	)
	mux := http.NewServeMux()
	registerV1Routes(mux, &listenerDeps{client: client, known: known, dispatchPrincipal: testDispatchPrincipal, clock: heldToTheGiveUp(t)}, "test-machine", logging.New("test"))

	for session, want := range map[string][]string{
		first: {grandheir, heir, spare},
		heir:  {first, grandheir, spare},
	} {
		answer, recorder := readSuccessors(t, mux, session)
		requireStatus(t, recorder, http.StatusOK, "the successors of "+session)
		if !slices.Equal(answer.Successors, want) || answer.Principal != "example-fleet" {
			t.Errorf("the successors of %s = %v for %q, want %v for example-fleet", session, answer.Successors, answer.Principal, want)
		}
	}
	if answer, recorder := readSuccessors(t, mux, beyond); recorder.Code != http.StatusOK || len(answer.Successors) != 0 || answer.Principal != "" {
		t.Errorf("the successors of %s = %d %s, want none and no principal", beyond, recorder.Code, recorder.Body.String())
	}
}

func TestTheSuccessorsRouteFollowsAChainOfAnyLength(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	known := openKnownSessionsOn(t, client.Conn, time.Now)
	chain := make([]string, 11)
	for i := range chain {
		chain[i] = fmt.Sprintf("ses_long_chain_%02d", i)
	}
	registerAs(t, known, "example-fleet", chain...)
	subjects := make([]string, 0, len(chain)-1)
	for i := 1; i < len(chain); i++ {
		subjects = append(subjects, bus.HandoverSubject("plain-role", chain[i-1], chain[i]))
	}
	writeHandoverRecords(t, client, subjects...)
	mux := http.NewServeMux()
	registerV1Routes(mux, &listenerDeps{client: client, known: known, clock: heldToTheGiveUp(t)}, "test-machine", logging.New("test"))

	for _, c := range []struct {
		name, session string
		want          []string
	}{
		{"case: the first session of the chain", chain[0], chain[1:]},
		{"control: the session one before the end", chain[len(chain)-2], chain[len(chain)-1:]},
	} {
		t.Run(c.name, func(t *testing.T) {
			answer, recorder := readSuccessors(t, mux, c.session)
			requireStatus(t, recorder, http.StatusOK, "the successors of "+c.session)
			if !slices.Equal(answer.Successors, c.want) {
				t.Errorf("the successors of %s = %v, want %v", c.session, answer.Successors, c.want)
			}
		})
	}
}

func TestTheSuccessorsRouteWalksNoLinkWhoseLiveEntryNamesAnotherPrincipal(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	known := openKnownSessionsOn(t, client.Conn, time.Now)
	sessions, err := session.OpenSessionRegistry(t.Context(), client.Conn, session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	const principal, unread = "example-fleet", "ses_live_link_unread"
	mux := http.NewServeMux()
	registerV1Routes(mux, &listenerDeps{client: client, known: known, sessions: sessions, clock: heldToTheGiveUp(t)}, "test-machine", logging.New("test"))
	if err := sessions.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the session registry's watch: %v", err)
	}
	swapWatcherHandle(t, sessions, func(current bus.KeyValue) bus.KeyValue {
		return leaderReadsFail(current, func(key string) bool { return key == unread })
	})
	for _, row := range []struct {
		name, link, admission string
		entry, listed         bool
	}{
		{name: "control: a link whose live entry names the recorded principal", link: "ses_live_link_named", admission: session.NewAdmissionToken(principal, ""), entry: true, listed: true},
		{name: "control: a stopped link with no live entry", link: "ses_live_link_stopped", listed: true},
		{name: "case: a link whose live entry names another principal", link: "ses_live_link_another", admission: session.NewAdmissionToken("ada@example.com", ""), entry: true},
		{name: "control: a link whose live entry holds a token an earlier build wrote, which binds no principal", link: "ses_live_link_legacy", admission: id.New(), entry: true, listed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			replaced, beyond := row.link+"_replaced", row.link+"_beyond"
			registerAs(t, known, principal, replaced, row.link, beyond)
			if row.entry {
				if _, _, err := sessions.PutWithin(testwait.Context(t), row.link, session.SessionEntry{MachineID: "example-host", AdmissionToken: row.admission}, nil); err != nil {
					t.Fatalf("write %s's entry: %v", row.link, err)
				}
			}
			writeHandoverRecords(t, client, bus.HandoverSubject("plain-role", replaced, row.link), bus.HandoverSubject("plain-role", row.link, beyond))
			answer, recorder := readSuccessors(t, mux, replaced)
			requireStatus(t, recorder, http.StatusOK, "the successors of "+replaced)
			want := []string{}
			if row.listed {
				want = []string{row.link, beyond}
			}
			if !slices.Equal(answer.Successors, want) {
				t.Errorf("the successors of %s = %v, want %v", replaced, answer.Successors, want)
			}
		})
	}
	t.Run("case: the live entry of a link cannot be read", func(t *testing.T) {
		t.Parallel()
		const replaced = unread + "_replaced"
		registerAs(t, known, principal, replaced, unread)
		writeHandoverRecords(t, client, bus.HandoverSubject("plain-role", replaced, unread))
		if answer, recorder := readSuccessors(t, mux, replaced); recorder.Code != http.StatusServiceUnavailable {
			t.Errorf("the successors of %s = %d %v, want 503: a link whose entry could not be read names no successor", replaced, recorder.Code, answer.Successors)
		}
	})
}

func TestTheSuccessorsRouteNamesThePrincipalToDispatchAlone(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	known := openKnownSessionsOn(t, client.Conn, time.Now)
	const replaced, heir = "ses_successors_principal_replaced", "ses_successors_principal_heir"
	registerAs(t, known, "person:ada@example.com", replaced, heir)
	writeHandoverRecords(t, client, bus.HandoverSubject("plain-role", replaced, heir))
	named := http.NewServeMux()
	registerV1Routes(named, &listenerDeps{client: client, known: known, dispatchPrincipal: testDispatchPrincipal, clock: heldToTheGiveUp(t)}, "test-machine", logging.New("test"))
	unnamed := http.NewServeMux()
	registerV1Routes(unnamed, &listenerDeps{client: client, known: known, clock: heldToTheGiveUp(t)}, "test-machine", logging.New("test"))

	for _, row := range []struct {
		name      string
		mux       http.Handler
		identity  string
		principal string
	}{
		{"case: a request with no credential", named, "", ""},
		{"case: an identity token that proved another principal", named, "system:serviceaccount:example-ns:example-worker", ""},
		{"case: Dispatch's identity on a listener that names no Dispatch principal", unnamed, testDispatchPrincipal, ""},
		{"control: Dispatch's own identity", named, testDispatchPrincipal, "person:ada@example.com"},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer, recorder := readSuccessorsAs(t, row.mux, replaced, row.identity)
			requireStatus(t, recorder, http.StatusOK, "the successors of "+replaced)
			if !slices.Equal(answer.Successors, []string{heir}) || answer.Principal != row.principal {
				t.Errorf("the successors of %s = %v for %q; want [%s] for %q", replaced, answer.Successors, answer.Principal, heir, row.principal)
			}
		})
	}
}

func TestTheSuccessorsRouteNamesNoneWhileTheKnownSessionBucketIsNotOpen(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	known := openKnownSessionsOn(t, client.Conn, time.Now)
	const replaced, heir = "ses_successors_shut_replaced", "ses_successors_shut_heir"
	registerAs(t, known, "example-fleet", replaced, heir)
	writeHandoverRecords(t, client, bus.HandoverSubject("plain-role", replaced, heir))
	shut := http.NewServeMux()
	registerV1Routes(shut, &listenerDeps{client: client, known: &session.KnownSessions{}, dispatchPrincipal: testDispatchPrincipal, clock: heldToTheGiveUp(t)}, "test-machine", logging.New("test"))
	open := http.NewServeMux()
	registerV1Routes(open, &listenerDeps{client: client, known: known, dispatchPrincipal: testDispatchPrincipal, clock: heldToTheGiveUp(t)}, "test-machine", logging.New("test"))

	t.Run("case: the store whose bucket is not open names no successor", func(t *testing.T) {
		answer, recorder := readSuccessors(t, shut, replaced)
		requireStatus(t, recorder, http.StatusOK, "the successors of "+replaced+" while the bucket is not open")
		if !strings.Contains(recorder.Body.String(), `"successors":[]`) || answer.Principal != "" {
			t.Errorf("the successors of %s = %s; want the empty list and no principal", replaced, recorder.Body.String())
		}
		if !answer.ReadPending {
			t.Errorf("a read through the unopened store must be marked pending: %s", recorder.Body.String())
		}
	})
	t.Run("control: the store whose bucket is open names the successor", func(t *testing.T) {
		answer, recorder := readSuccessors(t, open, replaced)
		requireStatus(t, recorder, http.StatusOK, "the successors of "+replaced)
		if !slices.Equal(answer.Successors, []string{heir}) {
			t.Errorf("the successors of %s = %v; want [%s]", replaced, answer.Successors, heir)
		}
	})
}

func TestTheSuccessorsRouteAnswersAnUnansweredReadWith503(t *testing.T) {
	t.Parallel()
	relay := startListenerRelay(t, testnats.URL(t))
	client, err := bus.ConnectOwningStream([]string{relay.relayed}, bus.WithReplicas(1), answeredRequests(t), startGuardAtGiveUp(t),
		bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	const replaced = "ses_successors_silent_replaced"
	known := openKnownSessionsOn(t, client.Conn, time.Now)
	registerAs(t, known, "", replaced, "ses_successors_silent_b")
	writeHandoverRecords(t, client, bus.HandoverSubject("plain-role", replaced, "ses_successors_silent_b"))
	mux := http.NewServeMux()
	registerV1Routes(mux, &listenerDeps{client: client, known: known, clock: heldToTheGiveUp(t)}, "test-machine", logging.New("test"))

	answer, recorder := readSuccessors(t, mux, replaced)
	requireStatus(t, recorder, http.StatusOK, "control: the successors of "+replaced+" while the bus answers")
	if !slices.Equal(answer.Successors, []string{"ses_successors_silent_b"}) {
		t.Fatalf("control: the successors of %s = %v, want [ses_successors_silent_b]", replaced, answer.Successors)
	}

	relay.arm("$JS.API.STREAM.INFO.", 1)
	ctx, end := endableRequest(t)
	answered := serveInBackground(mux, successorsRequest(ctx, replaced, testDispatchPrincipal))
	testwait.Receive(t, "the relay to swallow the STREAM.INFO request of the read", relay.swallowed)
	end()
	recorder = testwait.Receive(t, "the read of "+replaced+"'s successors to answer once its request ended", answered)
	requireStatus(t, recorder, http.StatusServiceUnavailable, "the successors of "+replaced+" while the bus is silent")
	if got := recorder.Header().Get("Retry-After"); got != "1" {
		t.Errorf("Retry-After = %q, want 1", got)
	}
	if body := recorder.Body.String(); !strings.Contains(body, busUnansweredPrefix) || strings.Contains(body, `"successors"`) {
		t.Errorf("the 503's body is %s, want the bus-unavailable answer and no list", body)
	}
	var refusal listenerwire.APIError
	if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil || refusal.Code != listenerwire.CodeBusUnanswered {
		t.Errorf("the 503's body %s decodes with code %q (%v), want the code %s", recorder.Body.String(), refusal.Code, err, listenerwire.CodeBusUnanswered)
	}
}

// A known-session record the bus holds but this build cannot decode is a malformed record, not a
// bus that did not answer: the successors route answers 503 malformed_record, keeping the
// bus-unavailable words and Retry-After that deployed clients read.
func TestTheSuccessorsRouteNamesAKnownSessionRecordItCannotDecode(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	known := openKnownSessionsOn(t, client.Conn, time.Now)
	const id = "ses_successors_malformed"
	registerAs(t, known, "", id)
	mux := http.NewServeMux()
	registerV1Routes(mux, &listenerDeps{client: client, known: known}, "test-machine", logging.New("test"))
	_, control := readSuccessors(t, mux, id)
	requireStatus(t, control, http.StatusOK, "control: the successors of "+id+" while its record decodes")

	bucket, err := client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.KnownSessionBucket, err)
	}
	if _, err := bucket.Put(id, []byte("malformed")); err != nil {
		t.Fatalf("store a record of %s that does not decode: %v", id, err)
	}
	_, recorder := readSuccessors(t, mux, id)
	var refusal listenerwire.APIError
	if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil || recorder.Code != http.StatusServiceUnavailable ||
		recorder.Header().Get("Retry-After") != "1" || refusal.Code != listenerwire.CodeMalformedRecord ||
		!strings.HasPrefix(refusal.Error, busUnansweredPrefix+": ") || !strings.Contains(refusal.Error, "decode the known-session record of "+id) {
		t.Fatalf("the successors of %s whose record does not decode answered %d (Retry-After %q) %s, want 503, Retry-After 1, code %s and the bus-unavailable words naming the decode",
			id, recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String(), listenerwire.CodeMalformedRecord)
	}
}

func TestAnEdgeNamesOnlyTheSuccessorsOfTheTokensProjects(t *testing.T) {
	t.Parallel()
	rig := newEdgeRigServingWith(t, edgeTestProjects(t), []bus.ConnectOption{startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t))})
	rig.deps.clock = heldToTheGiveUp(t)
	budgetsUntilTheDeadline(t, rig.deps)
	const reader, priv, infra, replaced = "ses_edge_successors_reader", "ses_edge_successors_priv", "ses_edge_successors_infra", "ses_edge_successors_replaced"
	token := rig.personToken(reader, "PRIV")
	requireStatus(t, rig.subscribe(t, token, reader), http.StatusOK, "the reader's registration")
	requireStatus(t, rig.subscribe(t, rig.namedToken(priv, "PRIV"), priv), http.StatusOK, "the PRIV successor's registration")
	rig.placeElsewhere(t, infra, "INFRA")
	writer, err := bus.Connect([]string{rig.url}, answeredRequests(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	if err != nil {
		t.Fatalf("connect the writer of the records to the rig's server: %v", err)
	}
	t.Cleanup(writer.Close)
	writeHandoverRecords(t, writer,
		bus.HandoverSubject("legion-priv-priv-2-tester", replaced, priv),
		bus.HandoverSubject("legion-infra-infra-2-tester", replaced, infra),
	)
	rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
	registerScoped(t, rig.deps.known, "example-fleet", []string{"PRIV"}, replaced)
	registerAs(t, rig.deps.known, "example-fleet", priv, infra)
	for _, sessionID := range []string{priv, infra} {
		entry, err := rig.deps.sessions.RefreshFromLeader(testwait.Context(t), sessionID)
		if err != nil {
			t.Fatalf("read %s's entry from the leader: %v", sessionID, err)
		}
		entry.AdmissionToken = session.NewAdmissionToken("example-fleet", "")
		if _, _, err := rig.deps.sessions.PutWithin(testwait.Context(t), sessionID, entry, nil); err != nil {
			t.Fatalf("write %s's entry as one that example-fleet registered: %v", sessionID, err)
		}
	}

	if control, recorder := readSuccessors(t, rig.mux, replaced); recorder.Code != http.StatusOK || !slices.Equal(control.Successors, []string{infra, priv}) {
		t.Fatalf("control: the successors of %s with no edge hold: status %d %s, want [%s %s]", replaced, recorder.Code, recorder.Body.String(), infra, priv)
	}
	recorder := rig.call(t, http.MethodGet, token, "/v1/sessions/"+replaced+"/successors", "")
	requireStatus(t, recorder, http.StatusOK, "the successors of "+replaced+" at the edge")
	var answer listenerwire.SessionSuccessors
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode %s: %v", recorder.Body.String(), err)
	}
	if !slices.Equal(answer.Successors, []string{priv}) {
		t.Errorf("the successors of %s at the edge = %v, want only the PRIV session [%s]", replaced, answer.Successors, priv)
	}
}
