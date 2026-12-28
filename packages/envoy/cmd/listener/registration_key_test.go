package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	registrationKeySession = "019a0000-1234-7000-8000-000000000001"
	registrationKeyTopic   = "notifications.team.registration-key"
)

func newRegistrationKeyRig(t *testing.T) *brokerRig {
	t.Helper()
	rig := newBrokerRig(t)
	rig.deps.known = openKnownSessionsOn(t, rig.deps.client.Conn, time.Now)
	return rig
}

func registerWithKey(t *testing.T, rig *brokerRig, caller *ciphertokentest.Caller, token string) *httptest.ResponseRecorder {
	t.Helper()
	rig.broker.Says(token, sessionAnswer(registrationKeySession, "ada@example.com", caller.JKT()))
	return submitKeyRegistration(t, rig, caller, token)
}

func registerVerifiedPodWithKey(t *testing.T, rig *brokerRig, caller *ciphertokentest.Caller) *httptest.ResponseRecorder {
	t.Helper()
	const token = "sandbox-attested-takeover-token"
	claims := sessionAnswer(registrationKeySession, "ada@example.com", caller.JKT())
	claims.PersonPod, claims.SandboxUID = true, "019a0000-1234-7000-8000-000000000003"
	rig.broker.Says(token, claims)
	return submitKeyRegistration(t, rig, caller, token)
}

func submitKeyRegistration(t *testing.T, rig *brokerRig, caller *ciphertokentest.Caller, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := brokerTokenRequest(t, caller, http.MethodPost, "/v1/interests/subscribe", token,
		`{"session_id":"`+registrationKeySession+`","topics":["`+registrationKeyTopic+`"],"delivery":{"consumer":true,"epoch":"registration-key"}}`)
	answer := httptest.NewRecorder()
	rig.handler.ServeHTTP(answer, req)
	requireStatus(t, answer, http.StatusOK, "register the broker session")
	return answer
}

func registrationKeyFields(t *testing.T, data []byte) map[string]json.RawMessage {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatalf("decode session JSON: %v", err)
	}
	return fields
}

// requireStillRegistered holds a stopped-move view's answer for a session that still has a registry
// entry to the refusal Dispatch reads as "the listener still holds the source's entry": 409 with
// the code still_registered, never the 404 of a session with no stopped record.
func requireStillRegistered(t *testing.T, answer *httptest.ResponseRecorder, asked string) {
	t.Helper()
	requireStatus(t, answer, http.StatusConflict, asked)
	if code := string(registrationKeyFields(t, answer.Body.Bytes())["code"]); code != `"still_registered"` {
		t.Errorf("%s: code = %s, want \"still_registered\"; body %s", asked, code, answer.Body)
	}
}

func storedRegistrationKey(t *testing.T, rig *brokerRig) string {
	t.Helper()
	record, found := rig.deps.known.Get(registrationKeySession)
	if !found {
		t.Fatal("registration wrote no known-session record")
	}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("encode known-session record: %v", err)
	}
	var key string
	if raw, present := registrationKeyFields(t, data)["key_thumbprint"]; present {
		if err := json.Unmarshal(raw, &key); err != nil {
			t.Fatalf("decode key_thumbprint: %v", err)
		}
	}
	return key
}

func TestBrokerRegistrationRecordsKeyAcrossInterestChange(t *testing.T) {
	rig := newRegistrationKeyRig(t)
	const token = "registration-key-token"
	registerWithKey(t, rig, rig.caller, token)
	before, _ := rig.deps.known.Get(registrationKeySession)
	if !slices.Contains(before.Topics, registrationKeyTopic) {
		t.Fatalf("registration did not store topic %q: %v", registrationKeyTopic, before.Topics)
	}
	want := rig.caller.JKT()
	if got := storedRegistrationKey(t, rig); got != want {
		t.Errorf("after registration: key_thumbprint = %q, want %q", got, want)
	}

	answer := rig.send(t, token, "/v1/interests/unsubscribe",
		`{"session_id":"`+registrationKeySession+`","topics":["`+registrationKeyTopic+`"]}`)
	requireStatus(t, answer, http.StatusOK, "change interests without registering")
	after, _ := rig.deps.known.Get(registrationKeySession)
	if slices.Contains(after.Topics, registrationKeyTopic) {
		t.Fatalf("interest change did not update the known-session record: %v", after.Topics)
	}
	if got := storedRegistrationKey(t, rig); got != want {
		t.Errorf("after interest change: key_thumbprint = %q, want %q", got, want)
	}
}

func TestBrokerRegistrationReplacesKeyOnTakeover(t *testing.T) {
	rig := newRegistrationKeyRig(t)
	replacement := ciphertokentest.NewCaller(t)
	if replacement.JKT() == rig.caller.JKT() {
		t.Fatal("takeover fixture must use a different proof key")
	}
	registerWithKey(t, rig, rig.caller, "source-box-token")
	taken := registerVerifiedPodWithKey(t, rig, replacement)
	if fields := registrationKeyFields(t, taken.Body.Bytes()); fields["registration_proof"] == nil {
		t.Fatal("the Sandbox-attested pod did not receive a fresh registration proof")
	}
	if got, want := storedRegistrationKey(t, rig), replacement.JKT(); got != want {
		t.Errorf("after takeover: key_thumbprint = %q, want the replacement key %q", got, want)
	}
}

func TestBrokerHeartbeatKeepsItsProofWithoutKnownSessionWrites(t *testing.T) {
	c := newQuietCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "stable_proof", "notifications.team.stable-proof")
	s.caller = &ciphertoken.Caller{
		Session: s.id, Person: "ada@example.com", ProjectScope: ciphertoken.ProjectScopePerson,
		KeyThumbprint: "stable-heartbeat-key",
	}
	first := c.register(t, s, "first registration", wantFullPath)
	var proof string
	if err := json.Unmarshal(registrationKeyFields(t, []byte(first.raw))["registration_proof"], &proof); err != nil || proof == "" {
		t.Fatalf("first registration did not issue a proof: %v", err)
	}
	awaitPulled(t, c.a.consumers, []string{s.id})
	s.body = s.body.with("registration_proof", proof)
	for range 3 {
		answer, _ := requireHeartbeatRequests(t, c, s, "unchanged heartbeat with its current proof", unchangedHeartbeatRequests(s.id, nil, nil))
		fields := registrationKeyFields(t, []byte(answer.raw))
		if fields["registration_proof"] != nil || fields["registration_proof_revision"] != nil || fields["registration_proof_bucket"] != nil {
			t.Error("the unchanged heartbeat returned proof fields")
		}
	}
}

func TestARegistrationProofReservesAMoveAcrossHeartbeatsAndKeyChange(t *testing.T) {
	for _, changeKey := range []bool{false, true} {
		name := "between heartbeats"
		if changeKey {
			name = "after a key change with continuity"
		}
		t.Run(name, func(t *testing.T) {
			rig := newRegistrationKeyRig(t)
			if !changeKey {
				startListenerDelivery(t, rig.deps)
			}
			const origin = "https://dispatch.example"
			const path = "/api/v2/session-moves"
			const sandbox = "019a0000-1234-7000-8000-000000000003"
			first, next := rig.caller, rig.caller
			if changeKey {
				next = ciphertokentest.NewCaller(t)
			}
			const firstToken, nextToken = "stable-first-box", "stable-next-box"
			for token, caller := range map[string]*ciphertokentest.Caller{firstToken: first, nextToken: next} {
				claims := sessionAnswer(registrationKeySession, "ada@example.com", caller.JKT())
				claims.Machine = "box@project.iam.gserviceaccount.com"
				rig.broker.Says(token, claims)
			}
			register := func(caller *ciphertokentest.Caller, token, proof string) map[string]json.RawMessage {
				t.Helper()
				body := mustJSON(t, map[string]any{
					"session_id": registrationKeySession, "topics": []string{registrationKeyTopic},
					"delivery":           map[string]any{"consumer": true, "epoch": "stable-proof"},
					"registration_proof": proof,
				})
				answer := httptest.NewRecorder()
				rig.handler.ServeHTTP(answer, brokerTokenRequest(t, caller, http.MethodPost, "/v1/interests/subscribe", token, string(body)))
				requireStatus(t, answer, http.StatusOK, "register the source")
				return registrationKeyFields(t, answer.Body.Bytes())
			}
			readProof := func(fields map[string]json.RawMessage) string {
				t.Helper()
				var proof string
				if err := json.Unmarshal(fields["registration_proof"], &proof); err != nil || proof == "" {
					t.Fatalf("registration did not issue a proof: %v", err)
				}
				return proof
			}
			proof := readProof(register(first, firstToken, ""))
			heartbeat := register(next, nextToken, proof)
			reservingToken := nextToken
			if changeKey {
				replacement := readProof(heartbeat)
				if replacement == proof {
					t.Fatal("the replacement key did not receive a fresh proof")
				}
				const machineToken = "stable-machine-login"
				machine := ciphertokentest.NewCaller(t)
				claims := sessionAnswer(registrationKeySession, "", machine.JKT())
				claims.Service = "test-box-fleet"
				rig.broker.Says(machineToken, claims)
				machineProof := readProof(register(machine, machineToken, replacement))
				stopped := httptest.NewRecorder()
				rig.handler.ServeHTTP(stopped, brokerTokenRequest(t, machine, http.MethodDelete,
					"/v1/sessions/"+registrationKeySession, machineToken, ""))
				requireStatus(t, stopped, http.StatusOK, "the source process stops during the machine login")
				awaitConsumerDeletes(t, rig.deps.consumers, "the replacement process starts")
				next, reservingToken = ciphertokentest.NewCaller(t), "stable-restarted-box"
				person := sessionAnswer(registrationKeySession, "ada@example.com", next.JKT())
				person.Machine = "box@project.iam.gserviceaccount.com"
				rig.broker.Says(reservingToken, person)
				proof = readProof(register(next, reservingToken, machineProof))
			}
			handler, account := dispatchsListener(t, rig.deps, rig.routes)
			listener := httptest.NewServer(handler)
			t.Cleanup(listener.Close)
			verifier := listenerBrokerTokensOver(t, rig.broker.Server.URL, &spentProofsInMemory{}, func(o *ciphertoken.Options) {
				o.Origins = []string{origin}
			}).verifier.Load()
			dispatch := roleRouteDispatchMux(t, migratedDispatchDatabase(t), listener.URL, rig.deps.client, func(in *dispatchapi.DepsInput) {
				presentAccountToken(in, account)
				in.BrokerTokens = verifier
				in.SessionMoveConsumers = []dispatchapi.ServiceSubject{{Subject: "system:serviceaccount:agent-sessions:watch"}}
			})
			body := mustJSON(t, map[string]string{"sandbox_uid": sandbox, "registration_proof": proof})
			signed := next.Signed(t, http.MethodPost, origin+path, reservingToken)
			req := httptest.NewRequest(http.MethodPost, origin+path, strings.NewReader(string(body)))
			req.Header = signed.Header.Clone()
			req.Header.Set("Content-Type", "application/json")
			answer := httptest.NewRecorder()
			dispatch.ServeHTTP(answer, req)
			requireStatus(t, answer, http.StatusCreated, "the source's proof reserves its move")
			if !changeKey {
				following := register(next, nextToken, proof)
				if heartbeat["registration_proof"] != nil || following["registration_proof"] != nil {
					t.Error("neither heartbeat surrounding the reservation should rotate the proof")
				}
			}
		})
	}
}

func TestOrdinaryDispatchRegistryLookupReadsNoMoveEvidence(t *testing.T) {
	rig := newRegistrationKeyRig(t)
	registerWithKey(t, rig, rig.caller, "registry-read-count-token")
	dispatch, tokenFile := dispatchsListener(t, rig.deps, rig.routes)
	token, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	conn := rig.deps.client.Connection()
	wire := watchCauseWire(t, conn.ConnectedUrl(), "$JS.API.STREAM.MSG.GET.>")
	wire.follows = []causeWireConn{{"listener registry connection", conn.PublishMsg}}
	read := func(query string) map[string]int {
		t.Helper()
		from := wire.sync(t)
		req := httptest.NewRequest(http.MethodGet, "/v1/registry/"+registrationKeySession+query, nil)
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
		answer := httptest.NewRecorder()
		dispatch.ServeHTTP(answer, req)
		wire.sync(t)
		requireStatus(t, answer, http.StatusOK, query)
		if strings.HasPrefix(query, "?include=") {
			fields := registrationKeyFields(t, answer.Body.Bytes())
			for _, field := range []string{"key_thumbprint", "proof_hash", "registration_principal"} {
				if _, present := fields[field]; present {
					t.Errorf("an ordinary registry lookup returned %s", field)
				}
			}
		}
		requests, _ := heartbeatRequests(t, wire, from, "")
		return requests
	}
	entryRead := "leader read " + testnats.KVSubject(bus.SessionBucket, registrationKeySession)
	evidenceRead := "leader read " + testnats.KVSubject(bus.KnownSessionBucket, registrationKeySession)
	for _, query := range []string{"?include=unresponsive", "?include=unresponsive,stopped"} {
		if got := read(query); got[entryRead] != 0 || got[evidenceRead] != 0 {
			t.Fatalf("ordinary Dispatch registry lookup %s made %d session and %d known-session leader reads; want neither", query, got[entryRead], got[evidenceRead])
		}
	}
	if got := read("?view=live-move-registration"); got[entryRead] != 1 || got[evidenceRead] != 1 {
		t.Fatalf("move lookup made %d session and %d known-session leader reads; want one each", got[entryRead], got[evidenceRead])
	}
}

func TestDispatchRegistryReadsReplacementRegistrationKeyFromLeader(t *testing.T) {
	rig := newRegistrationKeyRig(t)
	registerWithKey(t, rig, rig.caller, "source-box-token")

	reader := openKnownSessionsOn(t, rig.deps.client.Conn, time.Now)
	reader.StopWatch()
	requireCachedSource := func() {
		t.Helper()
		record, found := reader.Get(registrationKeySession)
		if !found || record.KeyThumbprint != rig.caller.JKT() {
			t.Fatalf("reader's cached registration key = %q (found %t), want the original key %q",
				record.KeyThumbprint, found, rig.caller.JKT())
		}
	}
	requireCachedSource()
	deps := *rig.deps
	deps.known = reader
	routes := http.NewServeMux()
	registerV1Routes(routes, &deps, "test-machine", listenerRigLogger(t, "registry"))
	dispatch, tokenFile := dispatchsListener(t, &deps, routes)
	accountToken, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatalf("read Dispatch's account token: %v", err)
	}
	requireRegistryKey := func(want string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/v1/registry/"+registrationKeySession+"?view=live-move-registration", nil)
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(accountToken)))
		answer := httptest.NewRecorder()
		dispatch.ServeHTTP(answer, req)
		requireStatus(t, answer, http.StatusOK, "Dispatch reads the live registry")
		raw := registrationKeyFields(t, answer.Body.Bytes())["key_thumbprint"]
		var got string
		if err := json.Unmarshal(raw, &got); err != nil || got != want {
			t.Fatalf("Dispatch's registry key_thumbprint = %s, want %q (decode error: %v)", raw, want, err)
		}
	}
	requireRegistryKey(rig.caller.JKT())

	replacement := ciphertokentest.NewCaller(t)
	if replacement.JKT() == rig.caller.JKT() {
		t.Fatal("takeover fixture must use a different proof key")
	}
	registerVerifiedPodWithKey(t, rig, replacement)
	requireCachedSource()
	requireRegistryKey(replacement.JKT())
}

func TestLiveMoveRegistrationRetriesWhenTheKnownRecordCannotBeRead(t *testing.T) {
	rig := newRegistrationKeyRig(t)
	registerWithKey(t, rig, rig.caller, "registry-unconfirmed-token")
	deps := *rig.deps
	deps.known = nil
	useDispatchPrincipal(&deps, rigDispatchPrincipal)
	req := httptest.NewRequest(http.MethodGet, "/v1/registry/"+registrationKeySession+"?view=live-move-registration", nil)
	req = req.WithContext(withVerifiedPrincipal(req.Context(), rigDispatchPrincipal))
	answer := httptest.NewRecorder()
	sessionEntryHandler(&deps).ServeHTTP(answer, req)
	requireStatus(t, answer, http.StatusServiceUnavailable, "an unavailable store is not missing proof")
	if got := answer.Header().Get("Retry-After"); got != "1" {
		t.Errorf("Retry-After = %q, want 1", got)
	}
}

func TestLiveRegistryKeyIsVisibleOnlyToDispatch(t *testing.T) {
	rig := newRegistrationKeyRig(t)
	const token = "registry-session-token"
	registerWithKey(t, rig, rig.caller, token)
	dispatch, tokenFile := dispatchsListener(t, rig.deps, rig.routes)
	accountToken, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatalf("read Dispatch's account token: %v", err)
	}
	path := "/v1/registry/" + registrationKeySession + "?view=live-move-registration"
	for _, row := range []struct {
		name    string
		handler http.Handler
		request *http.Request
		want    string
	}{
		{"Dispatch principal", dispatch, httptest.NewRequest(http.MethodGet, path, nil), rig.caller.JKT()},
		{"another verified principal", rig.handler, brokerTokenRequest(t, rig.caller, http.MethodGet, path, token, ""), ""},
		{"no credential", rig.handler, httptest.NewRequest(http.MethodGet, listenerBrokerOrigin+path, nil), ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.want != "" {
				row.request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(accountToken)))
			}
			answer := httptest.NewRecorder()
			row.handler.ServeHTTP(answer, row.request)
			if row.want == "" {
				requireStatus(t, answer, http.StatusForbidden, "refuse a caller other than Dispatch")
				if _, present := registrationKeyFields(t, answer.Body.Bytes())["key_thumbprint"]; present {
					t.Error("refusal includes a restricted key thumbprint")
				}
				return
			}
			requireStatus(t, answer, http.StatusOK, "get the live move registration")
			raw, present := registrationKeyFields(t, answer.Body.Bytes())["key_thumbprint"]
			var key string
			if !present {
				t.Fatalf("response omits key_thumbprint, want %q", row.want)
			}
			if err := json.Unmarshal(raw, &key); err != nil || key != row.want {
				t.Errorf("key_thumbprint = %s, want %q (decode error: %v)", raw, row.want, err)
			}
		})
	}
}

func TestStoppedMoveOwnerIsVisibleOnlyToDispatch(t *testing.T) {
	rig := newRegistrationKeyRig(t)
	reader := openKnownSessionsOn(t, rig.deps.client.Conn, time.Now)
	reader.StopWatch()
	registerVerifiedPodWithKey(t, rig, rig.caller)
	useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
	deps := *rig.deps
	deps.known = reader
	routes := http.NewServeMux()
	registerV1Routes(routes, &deps, "test-machine", listenerRigLogger(t, "registry"))
	dispatch, tokenFile := dispatchsListener(t, &deps, routes)
	accountToken, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	read := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(accountToken)))
		answer := httptest.NewRecorder()
		dispatch.ServeHTTP(answer, req)
		return answer
	}
	path := "/v1/registry/" + registrationKeySession
	view := path + "?view=stopped-move-owner"
	requireStillRegistered(t, read(view), "do not use the stopped owner for a live session")

	stop := httptest.NewRecorder()
	rig.handler.ServeHTTP(stop, brokerTokenRequest(t, rig.caller, http.MethodDelete,
		"/v1/sessions/"+registrationKeySession, "sandbox-attested-takeover-token", ""))
	requireStatus(t, stop, http.StatusOK, "deregister the source pod")
	if _, found := reader.Get(registrationKeySession); found {
		t.Fatal("the stopped reader's cache must not hold the source registration")
	}

	answer := read(view)
	requireStatus(t, answer, http.StatusOK, "Dispatch reads the authenticated stopped owner")
	fields := registrationKeyFields(t, answer.Body.Bytes())
	if string(fields["person"]) != `"ada@example.com"` || string(fields["session_id"]) != `"`+registrationKeySession+`"` {
		t.Fatal("the owner view did not name the authenticated person and exact session id")
	}
	for _, key := range []string{"key_thumbprint", "proof_hash", "registration_principal"} {
		if _, present := fields[key]; present {
			t.Errorf("the stopped owner view returned %s", key)
		}
	}

	other := httptest.NewRecorder()
	rig.handler.ServeHTTP(other, brokerTokenRequest(t, rig.caller, http.MethodGet, view, "sandbox-attested-takeover-token", ""))
	requireStatus(t, other, http.StatusForbidden, "even the source credential cannot read the stopped owner")
	requireStatus(t, read("/v1/registry/unknown?view=stopped-move-owner"), http.StatusNotFound, "no recorded owner")
	normal := read(path + "?include=unresponsive,stopped")
	requireStatus(t, normal, http.StatusNotFound, "ordinary stopped read has no cached session")
	for _, key := range []string{"person", "key_thumbprint", "proof_hash", "registration_principal"} {
		if _, present := registrationKeyFields(t, normal.Body.Bytes())[key]; present {
			t.Errorf("the ordinary stopped view returned %s", key)
		}
	}

	for _, tc := range []struct {
		name, principal, field string
	}{
		{"service", "service:stopped-service-identity", "non_person"},
		{"unsupported", "oidc:stopped-unsupported-identity", "unsupported"},
		{"no principal", "", ""},
		{"service without name", "service:", ""},
		{"principal without separator", "untyped-source", ""},
		{"principal without kind", ":untyped-source", ""},
		{"whitespace-only kind", " :source", ""},
		{"embedded kind whitespace", "o\u00a0idc:source", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := registrationKeySession + "_" + strings.ReplaceAll(tc.name, " ", "_")
			ctx := t.Context()
			admission, err := rig.deps.known.AdmitRegistration(ctx, id, tc.principal, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			err = rig.deps.known.RecordRegistrationWithin(ctx, admission, session.KnownSession{
				SessionID: id, Principal: tc.principal, KeyThumbprint: "private-key-thumbprint", ProofHash: "private-proof-hash",
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			path := "/v1/registry/" + id + "?view=stopped-move-owner"
			answer := read(path)
			if tc.field == "" {
				requireStatus(t, answer, http.StatusNotFound, "a missing or malformed principal does not prove a stopped owner")
				return
			}
			requireStatus(t, answer, http.StatusOK, "Dispatch reads the stopped principal classification")
			fields := registrationKeyFields(t, answer.Body.Bytes())
			if len(fields) != 2 || string(fields["session_id"]) != `"`+id+`"` || string(fields[tc.field]) != "true" {
				t.Fatalf("classification must contain only the session id and %s flag; got %s", tc.field, answer.Body)
			}
			other := httptest.NewRecorder()
			rig.handler.ServeHTTP(other, brokerTokenRequest(t, rig.caller, http.MethodGet, path, "sandbox-attested-takeover-token", ""))
			requireStatus(t, other, http.StatusForbidden, "only Dispatch may read the stopped principal classification")
		})
	}
}

func TestStoppedMoveRegistrationReadsLeaderOnlyForDispatch(t *testing.T) {
	t.Parallel()
	rig := newRegistrationKeyRig(t)
	reader := openKnownSessionsOn(t, rig.deps.client.Conn, time.Now)
	reader.StopWatch()
	deps := *rig.deps
	deps.known = reader
	routes := http.NewServeMux()
	registerV1Routes(routes, &deps, "test-machine", listenerRigLogger(t, "registry"))
	dispatch, tokenFile := dispatchsListener(t, &deps, routes)
	token, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	read := func(id string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/v1/registry/"+id+"?view=stopped-move-registration", nil)
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
		answer := httptest.NewRecorder()
		dispatch.ServeHTTP(answer, req)
		return answer
	}
	checkStopped := func(id, principal, key string) {
		t.Helper()
		answer := read(id)
		requireStatus(t, answer, http.StatusOK, "Dispatch reads the stopped registration")
		fields := registrationKeyFields(t, answer.Body.Bytes())
		if len(fields) != 3 || string(fields["session_id"]) != `"`+id+`"` ||
			string(fields["principal"]) != `"`+principal+`"` || string(fields["key_thumbprint"]) != `"`+key+`"` {
			t.Errorf("stopped registration = %s, want exactly session, principal and thumbprint", answer.Body)
		}
	}
	const legacy = "system:serviceaccount:example-legacy:runner"
	const legacyToken = "stopped-keyed-service"
	rig.broker.Says(legacyToken, serviceAnswer(registrationKeySession, legacy, rig.caller.JKT()))
	submitKeyRegistration(t, rig, rig.caller, legacyToken)
	requireStillRegistered(t, read(registrationKeySession), "live registration is not stopped")
	stop := httptest.NewRecorder()
	rig.handler.ServeHTTP(stop, brokerTokenRequest(t, rig.caller, http.MethodDelete,
		"/v1/sessions/"+registrationKeySession, legacyToken, ""))
	requireStatus(t, stop, http.StatusOK, "stop the legacy session")
	if _, found := reader.Get(registrationKeySession); found {
		t.Fatal("the reader cache must not have received the registration")
	}
	checkStopped(registrationKeySession, "service:"+legacy, rig.caller.JKT())
	other := httptest.NewRecorder()
	rig.handler.ServeHTTP(other, brokerTokenRequest(t, rig.caller, http.MethodGet,
		"/v1/registry/"+registrationKeySession+"?view=stopped-move-registration", legacyToken, ""))
	requireStatus(t, other, http.StatusForbidden, "the source cannot read the Dispatch-only view")

	const keyless = "019a0000-1234-7000-8000-000000000002"
	const registration = `{"session_id":"` + keyless + `","capabilities":["steer"],"topics":["` + registrationKeyTopic + `"],"delivery":{"consumer":true,"epoch":"legacy"}}`
	shared := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, listenerBrokerOrigin+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+listenerTestToken)
		req.Header.Set("Content-Type", "application/json")
		answer := httptest.NewRecorder()
		rig.daemon.ServeHTTP(answer, req)
		return answer
	}
	requireStatus(t, shared(http.MethodPost, "/v1/interests/subscribe", registration), http.StatusOK, "start the shared-token session")
	requireStatus(t, shared(http.MethodDelete, "/v1/sessions/"+keyless, ""), http.StatusOK, "stop the shared-token session")
	wait := testwait.Context(t)
	if !rig.deps.consumers.deletes.wait(wait) {
		t.Fatal("the source consumer did not finish stopping")
	}
	checkStopped(keyless, "", "")
	queued := readSendAnswer(t, shared(http.MethodPost, "/v1/messages/send",
		`{"target_session":"`+keyless+`","source_session":"sender","message":"queued before move"}`))
	if queued.status != http.StatusOK || queued.State != sessionStateStopped || queued.EventID == "" {
		t.Fatalf("message did not queue for the exact stopped session: %+v", queued)
	}
	const destinationToken = "keyless-move-destination"
	target := sessionAnswer(keyless, "ada@example.com", rig.caller.JKT())
	target.PersonPod, target.SandboxUID = true, "019a0000-1234-7000-8000-000000000003"
	rig.broker.Says(destinationToken, target)
	resumed := httptest.NewRecorder()
	rig.handler.ServeHTTP(resumed, brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/interests/subscribe", destinationToken,
		`{"session_id":"`+keyless+`","delivery":{"consumer":true,"epoch":"destination"}}`))
	requireStatus(t, resumed, http.StatusOK, "the keyless source resumes without prior-key evidence")
	held, found, err := reader.Read(t.Context(), keyless)
	if err != nil || !found || held.Principal != "person:ada@example.com" || held.KeyThumbprint != rig.caller.JKT() ||
		!slices.Contains(held.Topics, registrationKeyTopic) {
		t.Fatalf("the moved session did not register under the new credential and keep its topic: found %t, err %v", found, err)
	}
	pull, err := rig.deps.consumers.consumers.Pull(wait, keyless, fixedConsumerName(t, keyless))
	if err != nil {
		t.Fatal(err)
	}
	defer pull.Stop()
	message, err := pull.Next(wait)
	if err != nil {
		t.Fatal(err)
	}
	var envelope contracts.Envelope
	if err := json.Unmarshal(message.Data, &envelope); err != nil || envelope.EventID != queued.EventID ||
		message.Subject != contracts.LegacyAgentSubject(keyless) {
		t.Fatalf("the new session consumer did not receive the original message on its own subject (decode error: %v)", err)
	}
	if err := message.Ack(); err != nil {
		t.Fatal(err)
	}
	requireStatus(t, read("ses_no_registration"), http.StatusNotFound, "missing record is not keyless")
	deps.known = nil
	requireStatus(t, read(keyless), http.StatusServiceUnavailable, "unavailable leader is not keyless")
}

func TestLegacyMoveRegistrationReplacesOnlyExactStoppedKey(t *testing.T) {
	t.Parallel()
	const legacy = "system:serviceaccount:example-legacy:runner"
	const sourceToken = "legacy-source"
	const targetToken = "engineering-target"
	const sandbox = "019a0000-1234-7000-8000-000000000003"
	for _, tc := range []struct {
		name, sandbox, priorPrincipal string
		keyMatches                    bool
		status                        int
	}{
		{"wrong prior key", sandbox, "service:" + legacy, false, http.StatusForbidden},
		{"wrong prior principal", sandbox, "service:system:serviceaccount:example-legacy:other-runner", true, http.StatusForbidden},
		{"unattested Sandbox", "", "service:" + legacy, true, http.StatusForbidden},
		{"exact keyed move", sandbox, "service:" + legacy, true, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newRegistrationKeyRig(t)
			rig.broker.Says(sourceToken, serviceAnswer(registrationKeySession, legacy, rig.caller.JKT()))
			submitKeyRegistration(t, rig, rig.caller, sourceToken)
			stop := httptest.NewRecorder()
			rig.handler.ServeHTTP(stop, brokerTokenRequest(t, rig.caller, http.MethodDelete,
				"/v1/sessions/"+registrationKeySession, sourceToken, ""))
			requireStatus(t, stop, http.StatusOK, "stop the keyed source")
			reader := openKnownSessionsOn(t, rig.deps.client.Conn, time.Now)
			reader.StopWatch()
			if cached, found := reader.Get(registrationKeySession); !found || cached.Principal != "service:"+legacy {
				t.Fatal("the listener cache must start with the old registration")
			}
			targetDeps := *rig.deps
			targetDeps.known = reader
			targetDeps.consumers = setupSessionConsumers(t, rig.deps.client)
			logger, logs := listenerRigLog(t, "destination")
			targetRoutes := http.NewServeMux()
			registerV1Routes(targetRoutes, &targetDeps, "destination-machine", logger)
			targetHandler := apiAuth(listenerAPIAuth{brokers: listenerBrokerTokens(t, rig.broker), logger: logger}, targetRoutes)
			replacement := ciphertokentest.NewCaller(t)
			claims := sessionAnswer(registrationKeySession, "ada@example.com", replacement.JKT())
			claims.PersonPod, claims.SandboxUID = true, tc.sandbox
			priorKey := "unrelated-prior-thumbprint"
			if tc.keyMatches {
				priorKey = rig.caller.JKT()
			}
			prior, err := json.Marshal(map[string]any{"prior_registration": map[string]string{
				"principal": tc.priorPrincipal, "key_thumbprint": priorKey,
			}})
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(prior, &claims); err != nil {
				t.Fatal(err)
			}
			rig.broker.Says(targetToken, claims)
			register := func(caller *ciphertokentest.Caller, token string) *httptest.ResponseRecorder {
				t.Helper()
				answer := httptest.NewRecorder()
				handler := targetHandler
				if token == sourceToken {
					handler = rig.handler
				}
				handler.ServeHTTP(answer, brokerTokenRequest(t, caller, http.MethodPost, "/v1/interests/subscribe", token,
					`{"session_id":"`+registrationKeySession+`","delivery":{"consumer":true,"epoch":"moved"}}`))
				return answer
			}
			requireHeld := func(principal, key string) {
				t.Helper()
				got, found, err := reader.Read(t.Context(), registrationKeySession)
				if err != nil || !found || !got.PrincipalRecorded || got.Principal != principal || got.KeyThumbprint != key ||
					!slices.Contains(got.Topics, registrationKeyTopic) {
					t.Fatalf("leader after registration: principal %q, key matches=%t, topics %v, found=%t, error %v; want %q with its exact key and original topic",
						got.Principal, got.KeyThumbprint == key, got.Topics, found, err, principal)
				}
			}
			if tc.status == http.StatusOK {
				targetDeps.afterRegistrationUnlock = func(id string) {
					if err := reader.RecordWithin(t.Context(), session.KnownSession{
						SessionID: id, Title: "intervening write", Topics: []string{registrationKeyTopic},
					}, nil); err != nil {
						t.Fatal(err)
					}
				}
				requireStatus(t, register(replacement, targetToken), http.StatusServiceUnavailable, "the interrupted move must retry its write")
				targetDeps.afterRegistrationUnlock = nil
				claims.SandboxUID = "019a0000-1234-7000-8000-000000000004"
				rig.broker.Says("other-sandbox", claims)
				requireStatus(t, register(rig.caller, sourceToken), http.StatusForbidden, "the old key cannot retake a pending move")
				requireStatus(t, register(replacement, "other-sandbox"), http.StatusForbidden, "another Sandbox cannot complete a pending move")
			}
			answer := register(replacement, targetToken)
			requireStatus(t, answer, tc.status, tc.name)
			if tc.status != http.StatusOK {
				requireHeld("service:"+legacy, rig.caller.JKT())
				return
			}
			if registrationKeyFields(t, answer.Body.Bytes())["registration_proof"] == nil {
				t.Fatal("the moved session did not receive a new proof")
			}
			requireHeld("person:ada@example.com", replacement.JKT())
			requireStatus(t, register(replacement, targetToken), http.StatusOK, "retry on the new principal")
			requireStatus(t, register(rig.caller, sourceToken), http.StatusForbidden, "old account cannot take the session back")
			sharedRequest := httptest.NewRequest(http.MethodPost, listenerBrokerOrigin+"/v1/interests/subscribe",
				strings.NewReader(`{"session_id":"`+registrationKeySession+`","delivery":{"consumer":true,"epoch":"unbound"}}`))
			sharedRequest.Header.Set("Authorization", "Bearer "+listenerTestToken)
			sharedRequest.Header.Set("Content-Type", "application/json")
			shared := httptest.NewRecorder()
			rig.daemon.ServeHTTP(shared, sharedRequest)
			requireStatus(t, shared, http.StatusForbidden, "shared access cannot take the keyed session")
			requireHeld("person:ada@example.com", replacement.JKT())
			var audits []map[string]any
			for _, line := range logtest.JSONLines(t, logs.String()) {
				if line["msg"] == "listener re-keyed a session's registration" {
					audits = append(audits, line)
				}
			}
			if len(audits) != 1 || audits[0]["basis"] != session.RekeyByMove || audits[0]["held_principal"] != "service:"+legacy ||
				audits[0]["principal"] != "person:ada@example.com" || audits[0]["held_key_thumbprint"] != rig.caller.JKT() || audits[0]["key_thumbprint"] != replacement.JKT() {
				t.Fatalf("the move wrote audit lines %v; want one with basis %q naming both principals and both keys", audits, session.RekeyByMove)
			}
		})
	}
}

func TestBrokerRegistrationRotatesProofAndStoresOnlyItsHash(t *testing.T) {
	rig := newRegistrationKeyRig(t)
	const token = "registration-proof-token"
	rig.broker.Says(token, sessionAnswer(registrationKeySession, "ada@example.com", rig.caller.JKT()))
	register := func(title string) (proof, hash string) {
		t.Helper()
		body := mustJSON(t, map[string]any{
			"session_id": registrationKeySession, "topics": []string{registrationKeyTopic}, "title": title,
			"delivery": map[string]any{"consumer": true, "epoch": "registration-key"},
		})
		answer := httptest.NewRecorder()
		rig.handler.ServeHTTP(answer, brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/interests/subscribe", token, string(body)))
		requireStatus(t, answer, http.StatusOK, "write a full registration")
		if err := json.Unmarshal(registrationKeyFields(t, answer.Body.Bytes())["registration_proof"], &proof); err != nil {
			t.Fatal("registration did not return its proof")
		}
		if decoded, err := base64.RawURLEncoding.DecodeString(proof); err != nil || len(decoded) != 32 {
			t.Fatal("registration proof must be 32 bytes encoded as unpadded base64url")
		}
		sum := sha256.Sum256([]byte(proof))
		hash = hex.EncodeToString(sum[:])
		return
	}
	checkStored := func(proof, hash string) {
		t.Helper()
		record, found := rig.deps.known.Get(registrationKeySession)
		if !found {
			t.Fatal("registration wrote no known-session record")
		}
		data, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), proof) || string(registrationKeyFields(t, data)["proof_hash"]) != `"`+hash+`"` {
			t.Fatal("known-session record did not store only the SHA-256 hash of the proof")
		}
	}
	first, firstHash := register("first title")
	checkStored(first, firstHash)
	second, secondHash := register("changed title")
	if first == second {
		t.Fatal("a full registration did not rotate the proof")
	}
	checkStored(second, secondHash)
	answer := rig.send(t, token, "/v1/interests/unsubscribe",
		`{"session_id":"`+registrationKeySession+`","topics":["`+registrationKeyTopic+`"]}`)
	requireStatus(t, answer, http.StatusOK, "change interests without registering")
	if _, present := registrationKeyFields(t, answer.Body.Bytes())["registration_proof"]; present {
		t.Fatal("an interest change returned a registration proof")
	}
	checkStored(second, secondHash)
}

type continuityRegistration struct {
	handler http.Handler
	caller  *ciphertokentest.Caller
	token   string
	claims  ciphertoken.Introspection
	proof   string
}

func registerForContinuity(t *testing.T, rig *brokerRig, reg continuityRegistration, status int) string {
	t.Helper()
	if reg.token != "" {
		rig.broker.Says(reg.token, reg.claims)
	}
	data, err := json.Marshal(map[string]any{
		"session_id": registrationKeySession, "topics": []string{registrationKeyTopic},
		"title":              reg.token,
		"delivery":           map[string]any{"consumer": true, "epoch": "continuity"},
		"registration_proof": reg.proof,
	})
	if err != nil {
		t.Fatal(err)
	}
	answer := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/v1/interests/subscribe", strings.NewReader(string(data)))
	request.Header.Set("Content-Type", "application/json")
	if reg.token != "" {
		request = brokerTokenRequest(t, reg.caller, http.MethodPost, "/v1/interests/subscribe", reg.token, string(data))
	}
	reg.handler.ServeHTTP(answer, request)
	requireStatus(t, answer, status, "register "+reg.token)
	if status == http.StatusForbidden && !strings.Contains(answer.Body.String(), "changing the registration principal requires") {
		t.Fatalf("register %s: refused for another reason: %s", reg.token, strings.TrimSpace(answer.Body.String()))
	}
	if reg.proof != "" && (strings.Contains(answer.Body.String(), reg.proof) || strings.Contains(rig.logs.String(), reg.proof)) {
		t.Fatal("listener answered or logged the submitted proof")
	}
	var returned string
	if raw := registrationKeyFields(t, answer.Body.Bytes())["registration_proof"]; raw != nil {
		if err := json.Unmarshal(raw, &returned); err != nil {
			t.Fatal("could not read the registration proof")
		}
	}
	return returned
}

func boxClaims(person, token string, caller *ciphertokentest.Caller) ciphertoken.Introspection {
	claims := sessionAnswer(registrationKeySession, person, caller.JKT())
	claims.Machine = token + "@project.iam.gserviceaccount.com"
	return claims
}

func requireLeaderKey(t *testing.T, rig *brokerRig, key, proof, why string) {
	t.Helper()
	hash := sha256.Sum256([]byte(proof))
	record, found, err := rig.deps.known.Read(context.Background(), registrationKeySession)
	if err != nil || !found || record.KeyThumbprint != key || record.ProofHash != hex.EncodeToString(hash[:]) {
		t.Fatal(why)
	}
}

func TestRegistrationProofRequiresKeyContinuityAcrossPersons(t *testing.T) {
	rig := newRegistrationKeyRig(t)
	other, eve, adaElsewhere := ciphertokentest.NewCaller(t), ciphertokentest.NewCaller(t), ciphertokentest.NewCaller(t)
	box := func(caller *ciphertokentest.Caller, person, token, proof string) continuityRegistration {
		return continuityRegistration{rig.handler, caller, token, boxClaims(person, token, caller), proof}
	}
	type refusal struct {
		name string
		reg  continuityRegistration
	}
	refuse := func(rows []refusal, key, proof string) {
		t.Helper()
		for _, row := range rows {
			t.Run(row.name, func(t *testing.T) {
				if got := registerForContinuity(t, rig, row.reg, http.StatusForbidden); got != "" {
					t.Error("a refused registration received a registration proof")
				}
				requireLeaderKey(t, rig, key, proof, "a refused registration changed the leader's key or proof hash")
			})
		}
	}
	stale := registerForContinuity(t, rig, box(rig.caller, "ada@example.com", "first-box", ""), http.StatusOK)
	fresh := registerForContinuity(t, rig, box(rig.caller, "ada@example.com", "first-box-updated", ""), http.StatusOK)
	if stale == "" || fresh == "" || stale == fresh {
		t.Fatal("same key did not rotate its proof")
	}
	unattested := box(eve, "eve@example.com", "unattested-person-pod", "")
	unattested.claims.Machine, unattested.claims.PersonPod = "", true
	consented := box(eve, "eve@example.com", "eve-sign-in", "")
	consented.claims.Machine = ""
	consented.claims.ProjectScope, consented.claims.Scope, consented.claims.SignIn = ciphertoken.ProjectScopeConsented, "person", "6f1f9d5e-3c2a-4b7e-9d1a-0b5e2a9c7d13"
	service := continuityRegistration{rig.handler, eve, "eve-machine-login", sessionAnswer(registrationKeySession, "", eve.JKT()), ""}
	service.claims.Service = "ada@example.com"
	adaProject := continuityRegistration{rig.handler, adaElsewhere, "ada-project-entry", sessionAnswer(registrationKeySession, "ada@example.com", adaElsewhere.JKT()), ""}
	adaProject.claims.ProjectScope, adaProject.claims.Projects = ciphertoken.ProjectScopeNamed, []string{"INFRA"}
	adaSignIn := continuityRegistration{rig.handler, adaElsewhere, "ada-sign-in", sessionAnswer(registrationKeySession, "ada@example.com", adaElsewhere.JKT()), ""}
	adaSignIn.claims.ProjectScope, adaSignIn.claims.Scope, adaSignIn.claims.SignIn = ciphertoken.ProjectScopeConsented, "person", "6f1f9d5e-3c2a-4b7e-9d1a-0b5e2a9c7d15"
	refuse([]refusal{
		{"another person without proof", box(eve, "eve@example.com", "eve-box", "")},
		{"another person replaying the replaced proof", box(eve, "eve@example.com", "eve-box", stale)},
		{"another person with an unrecognized proof canary", box(eve, "eve@example.com", "eve-box", "Z_registration_proof_request_canary_123456")},
		{"another person's sign-in", consented},
		{"another person's unattested pod", unattested},
		{"a machine login named for the person", service},
		{"a registration with no broker token", continuityRegistration{handler: rig.open}},
		{"the person's project entry's token", adaProject},
		{"the person's Dispatch sign-in", adaSignIn},
	}, rig.caller.JKT(), fresh)
	machine := continuityRegistration{rig.handler, other, "machine-login", sessionAnswer(registrationKeySession, "", other.JKT()), fresh}
	machine.claims.Service = "test-box-fleet"
	moved := registerForContinuity(t, rig, machine, http.StatusOK)
	if moved == "" || moved == fresh {
		t.Fatal("a machine login with the current proof did not get a fresh proof")
	}
	refuse([]refusal{
		{"the person replaying the proof the machine login replaced", box(rig.caller, "ada@example.com", "first-box", fresh)},
		{"the person without proof", box(rig.caller, "ada@example.com", "first-box", "")},
		{"another machine login without proof", service},
	}, other.JKT(), moved)
}

func TestASessionOfTheSamePersonTakesANewKeyWithoutProof(t *testing.T) {
	const person, boxSignIn = "person:ada@example.com", "6f1f9d5e-3c2a-4b7e-9d1a-0b5e2a9c7d12"
	for _, row := range []struct {
		name string
		lost func(ciphertoken.Introspection) ciphertoken.Introspection
		held string
	}{
		{"the same principal on another machine", func(claims ciphertoken.Introspection) ciphertoken.Introspection {
			return claims
		}, person},
		{"a box that registered under a Dispatch sign-in", func(claims ciphertoken.Introspection) ciphertoken.Introspection {
			claims.Machine = ""
			claims.ProjectScope, claims.Scope, claims.SignIn = ciphertoken.ProjectScopeConsented, "person", boxSignIn
			return claims
		}, "consented:ada@example.com:" + boxSignIn},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newRegistrationKeyRig(t)
			lost := registerForContinuity(t, rig, continuityRegistration{rig.handler, rig.caller, "lost-box",
				row.lost(boxClaims("ada@example.com", "lost-box", rig.caller)), ""}, http.StatusOK)
			restored := ciphertokentest.NewCaller(t)
			proof := registerForContinuity(t, rig, continuityRegistration{rig.handler, restored, "restored-host",
				boxClaims("ada@example.com", "restored-host", restored), ""}, http.StatusOK)
			if proof == "" || proof == lost {
				t.Fatal("a registration of the session's own person with a new key and no proof got no fresh registration proof")
			}
			requireLeaderKey(t, rig, restored.JKT(), proof, "the leader's record does not hold the new key and the hash of the new proof")
			requireRekeyAudit(t, rig, row.held, person, rig.caller.JKT(), restored.JKT())
			if strings.Contains(rig.logs.String(), proof) || strings.Contains(rig.logs.String(), lost) {
				t.Error("the listener logged a registration proof")
			}
		})
	}
}

func TestAKeyAMachinesEntryRecordedIsKeptFromThePersonItNames(t *testing.T) {
	machineEntry := func(rig *brokerRig, caller *ciphertokentest.Caller, person string) continuityRegistration {
		claims := sessionAnswer(registrationKeySession, person, caller.JKT())
		claims.Machine = "holder-box@example-project.iam.gserviceaccount.com"
		if person != "" {
			claims.ProjectScope, claims.Projects = ciphertoken.ProjectScopeNamed, []string{"INFRA"}
		} else {
			claims.Service = "test-box-fleet"
		}
		return continuityRegistration{rig.handler, caller, "holder-box", claims, ""}
	}
	for _, row := range []struct {
		name     string
		holder   string
		held     string
		claimant string
	}{
		{"a project entry of the claimant's own person", "ada@example.com", "named:INFRA:ada@example.com", "ada@example.com"},
		{"a project entry of another person", "ada@example.com", "named:INFRA:ada@example.com", "eve@example.com"},
		{"a machine login naming no person", "", "service:test-box-fleet", "ada@example.com"},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newRegistrationKeyRig(t)
			held := registerForContinuity(t, rig, machineEntry(rig, rig.caller, row.holder), http.StatusOK)
			record, found, err := rig.deps.known.Read(t.Context(), registrationKeySession)
			if err != nil || !found || record.Principal != row.held || record.KeyThumbprint != rig.caller.JKT() {
				t.Fatalf("the holder's registration recorded principal %q and key %q; want %q holding %q", record.Principal, record.KeyThumbprint, row.held, rig.caller.JKT())
			}
			person := ciphertokentest.NewCaller(t)
			claiming := continuityRegistration{rig.handler, person, "acting-person",
				boxClaims(row.claimant, "holder-box", person), ""}
			refusal := httptest.NewRecorder()
			rig.broker.Says(claiming.token, claiming.claims)
			body := `{"session_id":"` + registrationKeySession + `","topics":["` + registrationKeyTopic + `"],"delivery":{"consumer":true,"epoch":"continuity"}}`
			rig.handler.ServeHTTP(refusal, brokerTokenRequest(t, person, http.MethodPost, "/v1/interests/subscribe", claiming.token, body))
			requireStatus(t, refusal, http.StatusForbidden, "the person's token over a machine's key")
			if !strings.Contains(refusal.Body.String(), "nats kv del envoy_known_sessions") {
				t.Errorf("the refusal does not name the operator's recovery command: %s", strings.TrimSpace(refusal.Body.String()))
			}
			requireLeaderKey(t, rig, rig.caller.JKT(), held, "the person's token replaced a key a machine's entry recorded")
			if audits := rekeyAudits(t, rig); len(audits) != 0 {
				t.Errorf("the refused registration wrote %d re-key audit lines: %v", len(audits), audits)
			}
			withProof := claiming
			withProof.proof = held
			fresh := registerForContinuity(t, rig, withProof, http.StatusOK)
			if fresh == "" || fresh == held {
				t.Fatal("the same token presenting the holder's current proof got no fresh registration proof")
			}
			requireLeaderKey(t, rig, person.JKT(), fresh, "the proof did not move the key")
			kv, err := rig.deps.client.JS().KeyValue(bus.KnownSessionBucket)
			if err != nil {
				t.Fatalf("open the known-session bucket: %v", err)
			}
			if err := kv.Delete(registrationKeySession); err != nil {
				t.Fatalf("the operator's recovery command could not clear the record: %v", err)
			}
			before := len(rekeyAudits(t, rig))
			recovered := ciphertokentest.NewCaller(t)
			restored := continuityRegistration{rig.handler, recovered, "restored-host",
				boxClaims(row.claimant, "restored-host", recovered), ""}
			proof := registerForContinuity(t, rig, restored, http.StatusOK)
			if proof == "" {
				t.Fatal("after the operator cleared the record the restored registration got no proof")
			}
			requireLeaderKey(t, rig, recovered.JKT(), proof, "the recovered registration did not record its own key")
			if audits := rekeyAudits(t, rig); len(audits) != before {
				t.Errorf("the recovery wrote %d re-key audit lines beyond the %d already there; it replaces no key, so it writes none and no runbook may ask an operator to look for one", len(audits)-before, before)
			}
			landed, found, err := rig.deps.known.Read(t.Context(), registrationKeySession)
			if err != nil || !found || landed.Principal != "person:"+row.claimant || landed.KeyThumbprint != recovered.JKT() {
				t.Fatalf("after the recovery the record holds principal %q and key %q; want %q holding %q, which is what the runbook tells the operator to check", landed.Principal, landed.KeyThumbprint, "person:"+row.claimant, recovered.JKT())
			}
		})
	}
}

func rekeyAudits(t *testing.T, rig *brokerRig) []map[string]any {
	t.Helper()
	var audits []map[string]any
	for _, line := range logtest.JSONLines(t, rig.logs.String()) {
		if line["msg"] == "listener re-keyed a session's registration" {
			audits = append(audits, line)
		}
	}
	return audits
}

func requireRekeyAudit(t *testing.T, rig *brokerRig, held, principal, heldKey, key string) {
	t.Helper()
	audits := rekeyAudits(t, rig)
	switch {
	case len(audits) != 1:
		t.Fatalf("the re-key wrote %d audit lines; want one", len(audits))
	case audits[0]["session_id"] != registrationKeySession || audits[0]["basis"] != session.RekeyBySamePerson ||
		audits[0]["held_key_thumbprint"] != heldKey || audits[0]["key_thumbprint"] != key ||
		audits[0]["held_principal"] != held || audits[0]["principal"] != principal:
		t.Errorf("audit line %v does not name the session, basis, both keys and both principals", audits[0])
	}
}

func editKnownRecord(t *testing.T, rig *brokerRig, edit func(record map[string]json.RawMessage)) {
	t.Helper()
	js, err := rig.deps.client.Conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	kv, err := js.KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := kv.Get(registrationKeySession)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]json.RawMessage
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		t.Fatalf("the record is not stored whole: %v", err)
	}
	edit(record)
	value, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Update(registrationKeySession, value, entry.Revision()); err != nil {
		t.Fatal(err)
	}
}

func stripKnownRecordFields(t *testing.T, rig *brokerRig, fields ...string) {
	t.Helper()
	editKnownRecord(t, rig, func(record map[string]json.RawMessage) {
		for _, field := range fields {
			delete(record, field)
		}
	})
}

func TestAKeyedRecordWithNoRecordedPrincipalIsKeptFromAnotherPerson(t *testing.T) {
	t.Run("cleared for the same person, whose registration then failed", func(t *testing.T) {
		rig := newRegistrationKeyRig(t)
		restored, eve := ciphertokentest.NewCaller(t), ciphertokentest.NewCaller(t)
		signIn := boxClaims("ada@example.com", "lost-box", rig.caller)
		signIn.Machine = ""
		signIn.ProjectScope, signIn.Scope, signIn.SignIn = ciphertoken.ProjectScopeConsented, "person", "6f1f9d5e-3c2a-4b7e-9d1a-0b5e2a9c7d14"
		lost := registerForContinuity(t, rig, continuityRegistration{rig.handler, rig.caller, "lost-box", signIn, ""}, http.StatusOK)
		var failing atomic.Bool
		failing.Store(true)
		rig.deps.known.SetRegistrationWriteFault(func(context.Context, string, []byte) error {
			if failing.Load() {
				return errors.New("the registration's record write is refused")
			}
			return nil
		})
		t.Cleanup(func() { rig.deps.known.SetRegistrationWriteFault(nil) })
		restore := continuityRegistration{rig.handler, restored, "restored-host", boxClaims("ada@example.com", "restored-host", restored), ""}
		registerForContinuity(t, rig, restore, http.StatusServiceUnavailable)
		record, found, err := rig.deps.known.Read(context.Background(), registrationKeySession)
		if err != nil || !found || record.PrincipalRecorded || record.KeyThumbprint != rig.caller.JKT() {
			t.Fatalf("fixture: the failed registration did not leave the record cleared and keyed: %+v, %t, %v", record, found, err)
		}
		failing.Store(false)
		registerForContinuity(t, rig, continuityRegistration{rig.handler, eve, "eve-box", boxClaims("eve@example.com", "eve-box", eve), ""}, http.StatusForbidden)
		requireLeaderKey(t, rig, rig.caller.JKT(), lost, "another person changed the key of a record with no recorded principal")
		proof := registerForContinuity(t, rig, restore, http.StatusOK)
		if proof == "" {
			t.Fatal("the same person's retry after the failed registration got no registration proof")
		}
		requireLeaderKey(t, rig, restored.JKT(), proof, "the same person's retry did not record its key and proof")
	})
	t.Run("written by a listener that keeps no principal", func(t *testing.T) {
		rig := newRegistrationKeyRig(t)
		restored, eve := ciphertokentest.NewCaller(t), ciphertokentest.NewCaller(t)
		lost := registerForContinuity(t, rig, continuityRegistration{rig.handler, rig.caller, "lost-box",
			boxClaims("ada@example.com", "lost-box", rig.caller), ""}, http.StatusOK)
		stripKnownRecordFields(t, rig, "principal", "principal_recorded", "scope", "key_principal", "key_principal_thumbprint")
		restore := continuityRegistration{rig.handler, restored, "restored-host", boxClaims("ada@example.com", "restored-host", restored), ""}
		for _, refused := range []continuityRegistration{
			{rig.handler, eve, "eve-box", boxClaims("eve@example.com", "eve-box", eve), ""},
			restore,
		} {
			registerForContinuity(t, rig, refused, http.StatusForbidden)
			requireLeaderKey(t, rig, rig.caller.JKT(), lost, "a registration without the key or proof changed a record whose key holder is unknown")
		}
		restore.proof = lost
		if proof := registerForContinuity(t, rig, restore, http.StatusOK); proof == "" {
			t.Fatal("the current proof did not move the key of a record whose key holder is unknown")
		}
	})
}

func TestARekeyWhoseAnswerWasLostStillWritesItsAuditLine(t *testing.T) {
	for _, row := range []struct {
		name          string
		everyAnswer   bool
		competing     bool
		status        int
		retriesLanded func(int32) bool
		audits        int
	}{
		{"its retry finds its own write standing", false, false, http.StatusOK, func(n int32) bool { return n == 2 }, 1},
		{"every retry's answer is lost too", true, false, http.StatusServiceUnavailable, func(n int32) bool { return n >= 2 }, 1},
		{"a competing write of the same key landed instead", false, true, http.StatusOK, func(n int32) bool { return n == 2 }, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newRegistrationKeyRig(t)
			registerForContinuity(t, rig, continuityRegistration{rig.handler, rig.caller, "lost-box",
				boxClaims("ada@example.com", "lost-box", rig.caller), ""}, http.StatusOK)
			restored := ciphertokentest.NewCaller(t)
			const principal = "person:ada@example.com"
			var down atomic.Bool
			var attempts atomic.Int32
			down.Store(true)
			rig.deps.known.SetRegistrationWriteFault(func(ctx context.Context, id string, value []byte) error {
				if id != registrationKeySession || !down.Load() {
					return nil
				}
				if attempts.Add(1) > 1 {
					if row.everyAnswer {
						return errors.New("the connection is still down: this attempt never reached the server")
					}
					return nil
				}
				if row.competing {
					var fields map[string]json.RawMessage
					if err := json.Unmarshal(value, &fields); err != nil {
						return err
					}
					fields["proof_hash"] = json.RawMessage(`"` + strings.Repeat("0", 64) + `"`)
					competing, err := json.Marshal(fields)
					if err != nil {
						return err
					}
					value = competing
				}
				editKnownRecord(t, rig, func(record map[string]json.RawMessage) {
					clear(record)
					if err := json.Unmarshal(value, &record); err != nil {
						t.Errorf("land the lost write: %v", err)
					}
				})
				return errors.New("the write landed and its answer was lost with the connection")
			})
			t.Cleanup(func() { rig.deps.known.SetRegistrationWriteFault(nil) })
			restore := continuityRegistration{rig.handler, restored, "restored-host", boxClaims("ada@example.com", "restored-host", restored), ""}
			registerForContinuity(t, rig, restore, row.status)
			if got := attempts.Load(); !row.retriesLanded(got) {
				t.Fatalf("the registration made %d record writes", got)
			}
			record, found, err := rig.deps.known.Read(context.Background(), registrationKeySession)
			if err != nil || !found || record.KeyThumbprint != restored.JKT() {
				t.Fatalf("the leader does not hold the new key: %+v, %t, %v", record, found, err)
			}
			down.Store(false)
			if proof := registerForContinuity(t, rig, restore, http.StatusOK); proof == "" {
				t.Fatal("the host's next registration got no registration proof")
			}
			if row.audits == 0 {
				if got := len(rekeyAudits(t, rig)); got != 0 {
					t.Fatalf("the registration wrote %d audit lines for a write it did not land", got)
				}
				return
			}
			requireRekeyAudit(t, rig, principal, principal, rig.caller.JKT(), restored.JKT())
		})
	}
}

func TestAKeyHolderAnEarlierBuildLeftBehindNamesNoHolderOfANewKey(t *testing.T) {
	rig := newRegistrationKeyRig(t)
	eve, adaHost := ciphertokentest.NewCaller(t), ciphertokentest.NewCaller(t)
	adaProof := registerForContinuity(t, rig, continuityRegistration{rig.handler, rig.caller, "ada-box",
		boxClaims("ada@example.com", "ada-box", rig.caller), ""}, http.StatusOK)
	var kept map[string]json.RawMessage
	editKnownRecord(t, rig, func(record map[string]json.RawMessage) {
		kept = map[string]json.RawMessage{"key_principal": record["key_principal"], "key_principal_thumbprint": record["key_principal_thumbprint"]}
	})
	eveProof := registerForContinuity(t, rig, continuityRegistration{rig.handler, eve, "eve-box",
		boxClaims("eve@example.com", "eve-box", eve), adaProof}, http.StatusOK)
	if adaProof == "" || eveProof == "" {
		t.Fatal("fixture: the proof did not move the session to eve")
	}
	editKnownRecord(t, rig, func(record map[string]json.RawMessage) {
		for field, value := range kept {
			if value == nil {
				delete(record, field)
			} else {
				record[field] = value
			}
		}
	})
	registerForContinuity(t, rig, continuityRegistration{rig.handler, adaHost, "ada-host",
		boxClaims("ada@example.com", "ada-host", adaHost), ""}, http.StatusForbidden)
	requireLeaderKey(t, rig, eve.JKT(), eveProof, "the former key holder's person took the key an earlier build moved to eve")
}

func TestARecordedPrincipalThatDoesNotHoldTheKeyNeedsTheKeyHoldersPerson(t *testing.T) {
	eveRecorded := func(t *testing.T, rig *brokerRig) string {
		t.Helper()
		adaProof := registerForContinuity(t, rig, continuityRegistration{rig.handler, rig.caller, "ada-box",
			boxClaims("ada@example.com", "ada-box", rig.caller), ""}, http.StatusOK)
		editKnownRecord(t, rig, func(record map[string]json.RawMessage) {
			record["principal"], record["principal_recorded"] = json.RawMessage(`"person:eve@example.com"`), json.RawMessage(`true`)
		})
		return adaProof
	}
	attestedPod := func(person string, pod *ciphertokentest.Caller) ciphertoken.Introspection {
		claims := sessionAnswer(registrationKeySession, person, pod.JKT())
		claims.PersonPod, claims.SandboxUID = true, "019a0000-1234-7000-8000-000000000004"
		return claims
	}
	for _, row := range []struct {
		name   string
		person string
		pod    bool
	}{
		{"an attested pod of the recorded principal", "eve@example.com", true},
		{"a box of the recorded principal", "eve@example.com", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newRegistrationKeyRig(t)
			adaProof := eveRecorded(t, rig)
			caller := ciphertokentest.NewCaller(t)
			claims := boxClaims(row.person, "eve-machine", caller)
			if row.pod {
				claims = attestedPod(row.person, caller)
			}
			if proof := registerForContinuity(t, rig, continuityRegistration{rig.handler, caller, "eve-machine", claims, ""}, http.StatusForbidden); proof != "" {
				t.Error("the recorded principal got a proof for a key another person holds")
			}
			requireLeaderKey(t, rig, rig.caller.JKT(), adaProof, "the recorded principal took a key another person holds")
		})
	}
	t.Run("control: an attested pod of the key holder's person", func(t *testing.T) {
		rig := newRegistrationKeyRig(t)
		eveRecorded(t, rig)
		pod := ciphertokentest.NewCaller(t)
		proof := registerForContinuity(t, rig, continuityRegistration{rig.handler, pod, "ada-attested-pod", attestedPod("ada@example.com", pod), ""}, http.StatusOK)
		if proof == "" {
			t.Fatal("an attested pod of the key holder's person got no proof")
		}
		requireLeaderKey(t, rig, pod.JKT(), proof, "an attested pod of the key holder's person did not take the key")
	})
}

func TestRegistryProofHashUsesLeaderAndIsVisibleOnlyToDispatch(t *testing.T) {
	rig := newRegistrationKeyRig(t)
	const token = "registry-proof-token"
	register := func(token, person string) [sha256.Size]byte {
		t.Helper()
		rig.broker.Says(token, sessionAnswer(registrationKeySession, person, rig.caller.JKT()))
		answer := submitKeyRegistration(t, rig, rig.caller, token)
		var proof string
		if err := json.Unmarshal(registrationKeyFields(t, answer.Body.Bytes())["registration_proof"], &proof); err != nil {
			t.Fatal("registration did not return its proof")
		}
		return sha256.Sum256([]byte(proof))
	}
	first := register(token, "ada@example.com")
	reader := openKnownSessionsOn(t, rig.deps.client.Conn, time.Now)
	reader.StopWatch()
	second := register("new-owner-token", "bea@example.com")
	cached, found := reader.Get(registrationKeySession)
	if !found || first == second || cached.Principal != "person:ada@example.com" {
		t.Fatal("two-view test requires a cached original and a different leader hash")
	}
	data, err := json.Marshal(cached)
	if err != nil || string(registrationKeyFields(t, data)["proof_hash"]) != `"`+hex.EncodeToString(first[:])+`"` {
		t.Fatal("the reader's stopped cache does not hold the first hash")
	}
	deps := *rig.deps
	deps.known = reader
	routes := http.NewServeMux()
	registerV1Routes(routes, &deps, "test-machine", listenerRigLogger(t, "registry"))
	dispatch, tokenFile := dispatchsListener(t, &deps, routes)
	accountToken, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	path := "/v1/registry/" + registrationKeySession + "?view=live-move-registration"
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(accountToken)))
	for _, row := range []struct {
		name    string
		handler http.Handler
		request *http.Request
		want    string
	}{
		{"Dispatch", dispatch, request, `"` + hex.EncodeToString(second[:]) + `"`},
		{"another principal", rig.handler, brokerTokenRequest(t, rig.caller, http.MethodGet, path, token, ""), ""},
		{"no credential", rig.handler, httptest.NewRequest(http.MethodGet, listenerBrokerOrigin+path, nil), ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := httptest.NewRecorder()
			row.handler.ServeHTTP(answer, row.request)
			wantStatus := http.StatusOK
			if row.want == "" {
				wantStatus = http.StatusForbidden
			}
			requireStatus(t, answer, wantStatus, "read the live move registration")
			fields := registrationKeyFields(t, answer.Body.Bytes())
			if string(fields["proof_hash"]) != row.want || fields["registration_proof"] != nil {
				t.Fatal("registry did not restrict the current hash to Dispatch or exposed the proof")
			}
			wantPrincipal := ""
			if row.name == "Dispatch" {
				wantPrincipal = `"person:bea@example.com"`
			}
			if got := string(fields["registration_principal"]); got != wantPrincipal {
				t.Errorf("%s registration principal = %s, want %s", row.name, got, wantPrincipal)
			}
		})
	}
}
