package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/podperson/podpersontest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
)

func TestTheBrokerMovesOnlyAnAttestedLegacySession(t *testing.T) {
	t.Parallel()
	const (
		legacyAccount = "system:serviceaccount:example-legacy:example-session"
		legacyHolder  = "account:" + legacyAccount
		otherHolder   = "account:system:serviceaccount:example-legacy:other-session"
		ownerHolder   = "person:ada@example.com"
		registrar     = "system:serviceaccount:example-control:example-registrar"
		fixedAccount  = "system:serviceaccount:example-fixed:example-session"
		fixedSession  = "01910000-0000-7000-8000-000000000001"
		sandboxAPI    = "agents.x-k8s.io/v1beta1"
	)
	databaseURL := storetest.URL(t)
	central, legacy := oidctest.New(t), oidctest.New(t)
	centralKey, legacyKey := central.PublishKey(t, "central-key"), legacy.PublishKey(t, "legacy-key")
	oldKey := proofKey(t)
	thumbprint, err := proof.Thumbprint(&oldKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	prior := `{"principal":"service:system:serviceaccount:example-legacy:example-session","key_thumbprint":"` + thumbprint + `"}`

	rows := []struct {
		name, holder, annotation string
		expired, infinite        bool
		otherSandbox, replaced   bool
		wrongPod, wrongIssuer    bool
		forge, refuse, keyed     bool
	}{
		{name: "another Sandbox records another session", holder: legacyHolder, annotation: prior, otherSandbox: true, forge: true, refuse: true},
		{name: "recreated Sandbox", holder: legacyHolder, annotation: prior, replaced: true, refuse: true},
		{name: "recreated pod", holder: legacyHolder, annotation: prior, wrongPod: true, refuse: true},
		{name: "same pod account on another cluster", holder: legacyHolder, annotation: prior, wrongIssuer: true, refuse: true},
		{name: "other live holder", holder: otherHolder, annotation: prior, refuse: true},
		{name: "infinite legacy binding", holder: legacyHolder, infinite: true, refuse: true},
		{name: "unbound", forge: true},
		{name: "expired other binding", holder: otherHolder, expired: true},
		{name: "legacy binding without key evidence", holder: legacyHolder},
		{name: "legacy binding ignores a forged request claim", holder: legacyHolder, forge: true},
		{name: "broker holder spelling is not Envoy principal", holder: legacyHolder, annotation: `{"principal":"` + legacyHolder + `","key_thumbprint":"` + thumbprint + `"}`},
		{name: "unconfigured service principal", holder: legacyHolder, annotation: `{"principal":"service:system:serviceaccount:example-legacy:other-session","key_thumbprint":"` + thumbprint + `"}`},
		{name: "missing prior thumbprint", holder: legacyHolder, annotation: `{"principal":"service:` + legacyAccount + `"}`},
		{name: "malformed annotation", holder: legacyHolder, annotation: prior + ` true`},
		{name: "duplicate prior principal", holder: legacyHolder, annotation: strings.TrimSuffix(prior, "}") + `,"principal":"service:` + legacyAccount + `"}`},
		{name: "extra field in prior registration", holder: legacyHolder, annotation: strings.TrimSuffix(prior, "}") + `,"sandbox_uid":"forged"}`},
		{name: "exact prior evidence", holder: legacyHolder, annotation: prior, keyed: true},
		{name: "configured fixed name with a finite legacy binding", holder: legacyHolder, refuse: true},
	}

	pods, boxes := make(map[string]any), make(map[string]any)
	review := podpersontest.New()
	forms := make([]string, len(rows))
	names := make([]string, len(rows))
	for i, row := range rows {
		name := fmt.Sprintf("01910000-0000-7000-8000-%012d", i+2)
		if i == len(rows)-1 {
			name = fixedSession
		}
		names[i] = name
		pod, podUID, box, boxUID := fmt.Sprintf("move-pod-%d", i), fmt.Sprintf("move-pod-uid-%d", i), fmt.Sprintf("move-box-%d", i), fmt.Sprintf("move-box-uid-%d", i)
		issuer, key := central, centralKey
		if row.wrongIssuer {
			issuer, key = legacy, legacyKey
		}
		token := mintNamedPodToken(t, issuer, key, podPersonAccount, exchangeAudience, podUID, pod)
		forms[i] = token
		review.AddPod(token, podPersonAccount, "engineering", pod, podUID, podpersontest.Owned("ada"), exchangeAudience)
		readPodUID, readBoxUID, recorded := podUID, boxUID, name
		if row.wrongPod {
			readPodUID += "-new"
		}
		if row.replaced {
			readBoxUID += "-new"
		}
		if row.otherSandbox {
			recorded = "01910000-0000-7000-8000-000000000099"
		}
		pods[pod] = map[string]any{"kind": "Pod", "metadata": map[string]any{
			"uid": readPodUID, "labels": podpersontest.Owned("ada"), "creationTimestamp": "2025-02-01T00:00:00Z",
			"ownerReferences": []map[string]any{{"apiVersion": sandboxAPI, "kind": "Sandbox", "name": box, "uid": boxUID, "controller": true}},
		}}
		boxes[box] = map[string]any{"apiVersion": sandboxAPI, "kind": "Sandbox", "metadata": map[string]any{
			"namespace": "engineering", "name": box, "uid": readBoxUID,
			"annotations": map[string]string{"agent-session/recorded-omp-session": recorded, "agent-session/move-prior-registration": row.annotation},
		}}
	}
	cluster := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+requesterMintedToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var answer any
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/apis/authentication.k8s.io/v1/tokenreviews":
			var request struct {
				Spec struct {
					Token     string   `json:"token"`
					Audiences []string `json:"audiences"`
				} `json:"spec"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			checked, err := review.ReviewToken(r.Context(), request.Spec.Token, request.Spec.Audiences)
			if err != nil {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			answer = map[string]any{"apiVersion": "authentication.k8s.io/v1", "kind": "TokenReview", "status": map[string]any{
				"authenticated": checked.Authenticated, "audiences": []string{exchangeAudience},
				"user": map[string]any{"username": checked.Username, "extra": map[string][]string{
					"authentication.kubernetes.io/pod-name": {checked.PodName}, "authentication.kubernetes.io/pod-uid": {checked.PodUID},
				}},
			}}
		case r.Method == http.MethodGet:
			if name, ok := strings.CutPrefix(r.URL.Path, "/api/v1/namespaces/engineering/pods/"); ok {
				answer = pods[name]
			} else if name, ok := strings.CutPrefix(r.URL.Path, "/apis/"+sandboxAPI+"/namespaces/engineering/sandboxes/"); ok {
				answer = boxes[name]
			}
		}
		if answer == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(answer)
	}))
	t.Cleanup(cluster.Close)
	google := startFakeGoogle(t)
	broker := startBroker(t, brokerOptions{Env: append([]string{
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + emptyMemoryFile(t),
		"BROKER_K8S_OIDC_ISSUER=central=" + central.URL() + ",legacy=" + legacy.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + enrolmentAudience,
		"BROKER_PERSON_ROSTER_GROUPS=engineering=" + podPersonEngineering,
		"BROKER_PERSON_POD_ISSUER=central",
		"BROKER_PERSON_POD_API=" + cluster.URL,
		"BROKER_PERSON_POD_ACCOUNT=" + podPersonClusterReader,
		"BROKER_PERSON_POD_ATTESTED_AFTER=engineering=2025-01-01T00:00:00Z",
		"BROKER_PERSON_DOMAIN=example.com",
		"BROKER_DIRECTORY_ACCOUNT=" + podPersonGroupReader,
		"BROKER_DIRECTORY_URL=" + startPodPersonDirectory(t),
		"BROKER_EXCHANGE_K8S_AUDIENCE=" + exchangeAudience,
		"BROKER_EXCHANGE_K8S_ISSUER=central,legacy",
		"BROKER_EXCHANGE_ACCOUNTS=" + legacyAccount + "====legacy " + fixedAccount + "===" + fixedSession,
		"BROKER_SERVICES=move-fixture=" + legacyAccount,
		"BROKER_SERVICE_LOGINS=move-fixture=" + registrar,
		"BROKER_POD_REGISTRARS=" + registrar + "=" + legacyAccount,
		"BROKER_API_ACCOUNTS=dispatch=" + podPersonAPIAccount + "=central",
		"BROKER_SESSION_MOVE_LEGACY_ACCOUNT=" + legacyAccount,
	}, google.env()...)})
	db := connectToBroker(t, databaseURL)
	seed := func(t *testing.T, name, holder, expiry string) {
		t.Helper()
		if _, err := db.Exec(t.Context(), `insert into oauth_session_bindings (session, principal, expires_at) values ($1, $2, coalesce(nullif($3, '')::timestamptz, now() + interval '1 day'))`, name, holder, expiry); err != nil {
			t.Fatal(err)
		}
	}
	seed(t, fixedSession, legacyHolder, "")
	reader := accountToken(t, central, centralKey, podPersonAPIAccount)
	registrarToken := accountToken(t, central, centralKey, registrar)
	old := newLiveBroker(broker.Addr, oldKey)
	destination := newLiveBroker(broker.Addr, proofKey(t))
	const oldUID = "old-move-pod"
	oldTrade := func(t *testing.T, name string) (int, map[string]any) {
		t.Helper()
		return old.exchange(t, exchangeForm(mintPodToken(t, legacy, legacyKey, legacyAccount, exchangeAudience, oldUID), name))
	}
	const warm = "01910000-0000-7000-8000-000000000098"
	old.registered(t, mintPodToken(t, legacy, legacyKey, legacyAccount, enrolmentAudience, oldUID), warm, registrarToken)
	status, body := oldTrade(t, warm)
	requireHandoverToken(t, status, body)

	for i, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			name := names[i]
			var oldFormReady bool
			switch {
			case name == fixedSession, row.holder == "":
			case row.infinite:
				seed(t, name, row.holder, "infinity")
			case row.expired:
				seed(t, name, row.holder, "2000-01-01T00:00:00Z")
			case row.holder == legacyHolder:
				old.registered(t, mintPodToken(t, legacy, legacyKey, legacyAccount, enrolmentAudience, oldUID), name, registrarToken)
				status, body := oldTrade(t, name)
				priorToken := requireHandoverToken(t, status, body)
				answer := old.introspected(t, priorToken, reader)
				caller, err := ciphertoken.SessionCaller(answer)
				if err != nil || caller.Principal() != "service:"+legacyAccount || answer.Thumbprint != thumbprint {
					t.Fatalf("source caller = %q, %v; want the legacy service principal and old key", caller.Principal(), err)
				}
				oldFormReady = true
			default:
				seed(t, name, row.holder, "")
			}
			if row.holder == "" {
				var principal string
				err := db.QueryRow(t.Context(), `select principal from oauth_session_bindings where session = $1`, name).Scan(&principal)
				if !errors.Is(err, pgx.ErrNoRows) {
					t.Fatalf("initially unbound name has holder %q or read error %v", principal, err)
				}
			} else {
				requireHandoverHolder(t, db, name, row.holder, row.infinite)
			}

			form := exchangeForm(forms[i], name)
			if row.forge {
				form.Set("prior_registration", prior)
			}
			status, body := destination.exchange(t, form)
			if row.refuse {
				if row.wrongIssuer || row.wrongPod {
					if status != http.StatusBadRequest || body["access_token"] != nil {
						t.Fatalf("unverified pod exchange = %d with error %v; want 400 and no token", status, body["error"])
					}
				} else {
					requireHandoverRefusal(t, status, body)
				}
				requireHandoverHolder(t, db, name, row.holder, row.infinite)
				return
			}
			token := requireHandoverToken(t, status, body)
			requireHandoverHolder(t, db, name, ownerHolder, false)
			status, answer := destination.introspect(t, token, reader)
			if status != http.StatusOK || answer["active"] != true || answer["person_pod"] != true || answer["person"] != personPodPerson || answer["session"] != name || answer["sandbox_uid"] != fmt.Sprintf("move-box-uid-%d", i) {
				t.Fatalf("introspection = %d, session %v, Sandbox %v; want the attested person's pod for %s", status, answer["session"], answer["sandbox_uid"], name)
			}
			if got, exists := answer["prior_registration"]; row.keyed {
				want := map[string]any{"principal": "service:" + legacyAccount, "key_thumbprint": thumbprint}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("prior_registration = %v; want exactly the legacy principal and prior key", got)
				}
			} else if exists {
				t.Errorf("prior_registration = %v; want no field", got)
			}
			if row.keyed {
				read := url.Values{}
				for key, values := range form {
					read[key] = values
				}
				read.Set("scope", oauthwire.ScopeRead)
				status, body := destination.exchange(t, read)
				requireHandoverToken(t, status, body)
				stored := func(table string, withPrior bool) int {
					t.Helper()
					var n int
					if err := db.QueryRow(t.Context(), `select count(*) from `+table+`
						where request #>> '{session,extra,session}' = $1 and (not $2 or request #> '{session,extra}' ? 'prior_registration')`,
						name, withPrior).Scan(&n); err != nil {
						t.Fatal(err)
					}
					return n
				}
				if stored("oauth_access_tokens", true) == 0 {
					t.Fatal("the write token's stored claims hold no prior_registration, so the read token's check below could not see one")
				}
				if stored("oauth_narrowed_access_tokens", false) == 0 {
					t.Fatal("found no stored read token for the moved session")
				}
				if n := stored("oauth_narrowed_access_tokens", true); n != 0 {
					t.Errorf("%d stored read tokens hold prior_registration; want none", n)
				}
			}
			if oldFormReady {
				status, body := oldTrade(t, name)
				requireHandoverRefusal(t, status, body)
				requireHandoverHolder(t, db, name, ownerHolder, false)
			}
			status, body = destination.exchange(t, form)
			requireHandoverToken(t, status, body)
		})
	}
}
