package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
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
	requireStatus(t, read(view), http.StatusNotFound, "do not use the stopped owner for a live session")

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
	requireStatus(t, read(registrationKeySession), http.StatusNotFound, "live registration is not stopped")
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
		{"wrong prior principal", sandbox, "service:other", true, http.StatusForbidden},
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
			logger := listenerRigLogger(t, "destination")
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
				// Advance the leader revision between admission and the registration's write.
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

func TestRegistrationProofRequiresKeyContinuity(t *testing.T) {
	rig := newRegistrationKeyRig(t)
	other := ciphertokentest.NewCaller(t)
	register := func(caller *ciphertokentest.Caller, token, proof string) string {
		t.Helper()
		claims := sessionAnswer(registrationKeySession, "ada@example.com", caller.JKT())
		if token == "unattested-person-pod" {
			claims.PersonPod = true
		} else {
			claims.Machine = token + "@project.iam.gserviceaccount.com"
		}
		rig.broker.Says(token, claims)
		data, err := json.Marshal(map[string]any{
			"session_id": registrationKeySession, "topics": []string{registrationKeyTopic},
			"title":              token,
			"delivery":           map[string]any{"consumer": true, "epoch": "continuity"},
			"registration_proof": proof,
		})
		if err != nil {
			t.Fatal(err)
		}
		answer := httptest.NewRecorder()
		rig.handler.ServeHTTP(answer, brokerTokenRequest(t, caller, http.MethodPost, "/v1/interests/subscribe", token, string(data)))
		requireStatus(t, answer, http.StatusOK, "register with a replacement key")
		if proof != "" && (strings.Contains(answer.Body.String(), proof) || strings.Contains(rig.logs.String(), proof)) {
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
	first := register(rig.caller, "first-box", "")
	fresh := register(rig.caller, "first-box-updated", "")
	if first == "" || fresh == "" || first == fresh {
		t.Fatal("same key did not rotate its proof")
	}
	moved := register(other, "second-box", fresh)
	if moved == "" || moved == fresh {
		t.Fatal("a different box with the current proof did not get a fresh proof")
	}
	for _, row := range []struct {
		name, token, proof string
	}{
		{"second box without proof", "first-box", ""},
		{"second box with old proof", "first-box", fresh},
		{"unrecognized proof canary", "first-box", "Z_registration_proof_request_canary_123456"},
		{"unattested person pod without proof", "unattested-person-pod", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := register(rig.caller, row.token, row.proof); got != "" {
				t.Error("a different key without the current proof received a registration proof")
			}
			hash := sha256.Sum256([]byte(moved))
			record, found, err := rig.deps.known.Read(context.Background(), registrationKeySession)
			if err != nil || !found || record.ProofHash != hex.EncodeToString(hash[:]) || record.KeyThumbprint != other.JKT() {
				t.Fatal("an unproven registration changed the leader's key or proof hash")
			}
		})
	}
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
