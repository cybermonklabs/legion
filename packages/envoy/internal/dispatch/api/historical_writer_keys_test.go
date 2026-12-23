package api

import (
	"crypto/ecdsa"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

// A session-name lookup makes the old token adopt the successor account's generation after handover.
// Treating an acting person as proof gives the account's reply a person it never held the name for.
func TestAnAuthorizedOldTokenWritesOnlyItsOwnBindingGeneration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const session = "s1"
	const person = "historical-writer@" + ciphertest.SignInDomain
	const acting = ciphertest.ExchangePerson
	const successor = ciphertest.ExchangeRolesAccount
	const registrar = ciphertest.DaemonAccount
	const podUID = "historical-successor"
	google := oidctest.New(t)
	googleKey := contractIssuerKey(t)
	google.Publish(googleKey)
	var introspections atomic.Int32
	broker := ciphertest.NewRig(t, ciphertest.WithGoogleWorkspace(google),
		ciphertest.WithExchangeAccounts(successor+"=="+acting),
		ciphertest.WithPersonToPodHandover(session, person, successor, registrar),
		ciphertest.WithObserver(func(r *http.Request) {
			if r.URL.Path == ciphertoken.IntrospectPath {
				introspections.Add(1)
			}
		}))
	clock := clocktest.New(time.Now())
	account := ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", accountTokenFile(t, broker.UIToken))
	options := testServerOptions{brokerTokens: func(database *store.Store) *ciphertoken.Verifier {
		v, err := ciphertoken.New(ciphertoken.Options{
			BrokerURL: broker.URL, Account: account, Origins: []string{testServerURL},
			Replay: dpopreplay.NewDPoPProofs(database.Pool), Now: clock.Now,
			Address: auth.ForwardedAddress,
		})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}}
	// It is a real legacy-shaped send by a person other than either broker identity. Its
	// recipient's later token must not add anybody to that root message.
	handler, database, root, _, _ := directConversationOn(t, "alice", options)
	seedPeople(t, database, person, acting)
	oldKey, newKey := ciphertest.NewSigningKey(t), ciphertest.NewSigningKey(t)
	personClaims := google.Claims("1090001", ciphertest.GooglePersonAudience)
	personClaims["email"], personClaims["email_verified"], personClaims["hd"] = person, true, ciphertest.SignInDomain
	machineClaims := google.Claims(ciphertest.GoogleMachineAccount, ciphertest.GoogleMachineAudience)
	machineClaims["email"], machineClaims["email_verified"] = ciphertest.GoogleMachineAccount, true
	machineClaims["google"] = map[string]any{"compute_engine": map[string]any{
		"project_id": "example-project", "zone": "example-zone-a", "instance_name": "writer-machine", "instance_id": "1234567890",
	}}
	oldForm := url.Values{
		"grant_type": {cipherclient.GrantTypeTokenExchange}, "client_id": {oauthwire.ExchangeClientID},
		"subject_token": {google.Mint(t, googleKey, personClaims)}, "subject_token_type": {oauthwire.SubjectTokenTypePerson},
		"actor_token": {google.Mint(t, googleKey, machineClaims)}, "actor_token_type": {oauthwire.ActorTokenTypeMachine},
		oauthwire.FormSession: {session},
	}
	old := tradeWriterBinding(t, broker.URL, oldKey, oldForm)
	proofA := broker.Introspect(t, old)
	if !proofA.Active || proofA.Session != session || proofA.Person != person || proofA.SessionBindingID == "" || proofA.SessionBoundAt == nil {
		t.Fatalf("the original personal mint did not prove its own claim: %+v", proofA)
	}

	reply := func(key *ecdsa.PrivateKey, token, body string) string {
		t.Helper()
		signer := ciphertokentest.NewCallerWith(t, key)
		path := "/api/v1/messages/" + root.ID + "/reply?follow_up=true"
		request := signer.Signed(t, http.MethodPost, testServerURL+path, token)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, brokerRequest(t, http.MethodPost, path, map[string]any{
			"actor": map[string]string{"kind": "session", "id": session}, "attempt": 1, "body": body,
		}, request.Header.Get("Authorization"), request.Header.Get("DPoP")))
		if response.Code != http.StatusCreated {
			t.Fatalf("reply %q returned %d, want 201: %s", body, response.Code, response.Body)
		}
		var id string
		if err := database.Pool.QueryRow(ctx, `select id::text from messages where body = $1`, body).Scan(&id); err != nil {
			t.Fatalf("read the committed reply %q: %v", body, err)
		}
		return id
	}
	before := reply(oldKey, old, "A before replacement")
	const serial = 1
	status, body := broker.RegisterDelegationSubject(t, ciphertest.DelegationSubject{
		Session: session, Account: successor, PodUID: podUID, Registrar: registrar, Key: newKey, Generation: serial,
	})
	var registration struct {
		Session    string `json:"session"`
		PodUID     string `json:"pod_uid"`
		Thumbprint string `json:"thumbprint"`
		Generation int64  `json:"generation"`
	}
	if err := json.Unmarshal(body, &registration); err != nil || status != http.StatusOK ||
		registration.Session != session || registration.PodUID != podUID || registration.Generation != serial ||
		registration.Thumbprint != ciphertokentest.NewCallerWith(t, newKey).JKT() {
		t.Fatalf("register the successor's exact pod, key and serial: %d %s (%v)", status, body, err)
	}
	newForm := ciphertest.PodExchangeForm(broker.MintSubjectToken(t, successor, podUID), session)
	newToken := tradeWriterBinding(t, broker.URL, newKey, newForm)
	proofB := broker.Introspect(t, newToken)
	if !proofB.Active || proofB.Session != session || proofB.Person != acting || proofB.SessionBindingID == "" ||
		proofB.SessionBindingID == proofA.SessionBindingID || proofB.SessionBoundAt != nil || len(proofB.Projects) != 0 {
		t.Fatalf("the account's token must prove a new generation, name its acting person, and prove no personal ownership: %+v", proofB)
	}
	var oldBinding, newBinding string
	var closedPerson *string
	if err := broker.Store.Pool.QueryRow(ctx, `select h.binding_id::text, b.binding_id::text, h.person
		from oauth_session_binding_history h join oauth_session_bindings b using (session) where h.session = $1`, session).
		Scan(&oldBinding, &newBinding, &closedPerson); err != nil || oldBinding != proofA.SessionBindingID || newBinding != proofB.SessionBindingID ||
		closedPerson == nil || *closedPerson != person {
		t.Fatalf("read actual committed replacement: A=%q B=%q person=%v error=%v", oldBinding, newBinding, closedPerson, err)
	}

	seen := introspections.Load()
	warm := reply(oldKey, old, "A after replacement, cached")
	if got := introspections.Load(); got != seen {
		t.Fatalf("warm A reply contacted the broker: %d -> %d", seen, got)
	}
	accountReply := reply(newKey, newToken, "B after replacement")
	clock.Advance(ciphertoken.AffirmativeCacheTTL + time.Second)
	seen = introspections.Load()
	cold := reply(oldKey, old, "A after replacement, uncached")
	if got := introspections.Load(); got != seen+1 {
		t.Fatalf("uncached A reply did not read exactly one fresh broker answer: %d -> %d", seen, got)
	}

	rows := []struct{ id, binding, writerPerson string }{
		{root.ID, "", ""}, {before, oldBinding, person}, {warm, oldBinding, person},
		{accountReply, newBinding, ""}, {cold, oldBinding, person},
	}
	for _, row := range rows {
		if row.id == root.ID {
			continue
		}
		tag, err := database.Pool.Exec(ctx, `insert into outbox_role_copy_expiries
			(event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at)
			select id, 'reviewer', 1, 1, $1, now(), now() from events
			where type = 'message.answered' and coalesce(payload->>'message_id', payload->>'id') = $1`, row.id)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("copy the reply %s event: %s, %v", row.id, tag, err)
		}
	}
	check := func(placed bool) {
		t.Helper()
		for _, row := range rows {
			want := []string{"person:alice", "session:" + session}
			if row.writerPerson != "" {
				want = append(want, "person:"+row.writerPerson)
				slices.Sort(want)
			}
			if placed {
				want = nil
			}
			checkRow := func(table, query string) {
				t.Helper()
				var gotSession, generation, login string
				var parties []string
				err := database.Pool.QueryRow(ctx, query, row.id).Scan(&gotSession, &generation, &login, &parties)
				wantSession := session
				if row.binding == "" {
					wantSession = ""
				}
				if err != nil || gotSession != wantSession || generation != row.binding || login != row.writerPerson || !slices.Equal(parties, want) {
					t.Errorf("%s of %s: session=%q generation=%q person=%q parties=%v error=%v; want %q %q %q %v",
						table, row.id, gotSession, generation, login, parties, err, wantSession, row.binding, row.writerPerson, want)
				}
			}
			// Whole-row decoding lets the same control reach these assertions on the schema
			// before it had writer evidence, instead of failing to parse the query.
			const stamp = `coalesce(to_jsonb(stored)->>'writer_session',''),
				coalesce(to_jsonb(stored)->>'writer_generation',''), coalesce(to_jsonb(stored)->>'writer_person',''), `
			const parties = `array(select jsonb_array_elements_text(nullif(to_jsonb(stored)->'parties', 'null'::jsonb)))`
			const subject = `array(select jsonb_array_elements_text(nullif(to_jsonb(stored)->'subject_parties', 'null'::jsonb)))`
			checkRow("message", `select `+stamp+parties+` from messages stored where id=$1::text::uuid`)
			if row.id != root.ID {
				checkRow("event", `select `+stamp+subject+` from events stored where type='message.answered' and coalesce(payload->>'message_id', payload->>'id')=$1`)
				checkRow("copy expiry", `select `+stamp+parties+` from outbox_role_copy_expiries stored where dedupe_key=$1`)
			}
		}
	}
	check(false)
	if err := store.FillKeys(ctx, database, slog.Default()); err != nil {
		t.Fatal(err)
	}
	check(false)
	createTestProject(t, handler, "PRIV")
	if _, err := database.Pool.Exec(ctx, `update agent_sessions set project_key='PRIV' where id='s1'`); err != nil {
		t.Fatal(err)
	}
	check(true)
}

func tradeWriterBinding(t *testing.T, base string, key *ecdsa.PrivateKey, form url.Values) string {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+cipherclient.TokenPath, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	client := &http.Client{Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var received struct {
		Token string `json:"access_token"`
		Error string `json:"error_description"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&received); err != nil || resp.StatusCode != http.StatusOK || received.Token == "" {
		t.Fatalf("actual broker exchange returned %d: %s (%v)", resp.StatusCode, received.Error, err)
	}
	return received.Token
}
