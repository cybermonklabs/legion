package main

import (
	"bytes"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/jws/jwstest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dpopproof"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	exchangeGrantType      = "urn:ietf:params:oauth:grant-type:token-exchange"
	podAccount             = "system:serviceaccount:example-ns:example-worker"
	listedAccount          = "system:serviceaccount:other-ns:example-worker"
	otherAccount           = "system:serviceaccount:example-ns:example-other"
	apiAccount             = "system:serviceaccount:example-ns:example-dispatch"
	registrarAccount       = "system:serviceaccount:example-ns:example-daemon"
	registrarService       = "legion-daemon"
	person                 = "ada@example.com"
	project                = "ACME"
	readerAccount          = "system:serviceaccount:example-ns:example-reader"
	readerService          = "example-reader"
	readerSession          = "example-reader-session"
	readerPodUID           = "pod-uid-reader"
	exchangeRepository     = "example-org/example-repo"
	releaseWorkflow        = ".github/workflows/release.yaml"
	resultsWorkflow        = ".github/workflows/ci-results.yaml"
	resultsWorkflowRef     = "refs/heads/main"
	resultsCaller          = ".github/workflows/ci.yaml"
	resultsSession         = "ci-results:" + exchangeRepository + "/" + resultsWorkflow
	resultsBranch          = "refs/heads/topic"
	commitSHA              = "0123456789abcdef0123456789abcdef01234567"
	workflowSHA            = "89abcdef0123456789abcdef0123456789abcdef"
	enrolmentAudience      = "https://broker.example"
	exchangeAudience       = "https://broker.example/exchange"
	workflowAudience       = "https://broker.example/ci"
	heldSession            = "example-session"
	renewalSession         = "example-renewal"
	firstPodUID            = "pod-uid-1"
	secondPodUID           = "pod-uid-2"
	thirdPodUID            = "pod-uid-3"
	longAccessSeconds      = 900
	renewalAccessSeconds   = 3600
	pinnedFleetAccount     = "example-fleet@example-project.iam.gserviceaccount.com"
	poolFleetAccount       = "example-pool@example-project.iam.gserviceaccount.com"
	strangerFleet          = "example-stranger@example-project.iam.gserviceaccount.com"
	pinnedFleetService     = "example-fleet"
	poolFleetService       = "example-pool"
	fleetCloudProject      = "example-project"
	fleetInstanceID        = "1234567890"
	otherFleetInstanceID   = "1234567891"
	pinnedFleetUniqueID    = "100000000000000000001"
	poolFleetUniqueID      = "100000000000000000002"
	requesterBoxUniqueID   = "100000000000000000003"
	fleetInstanceName      = "example-vm-7"
	fleetProject           = "FLEET"
	fleetPerson            = "grace@example.com"
	machineAudience        = "https://broker.example/machines"
	personSecret           = "PERSON_SECRET"
	sharedSecret           = "SHARED_SECRET"
	pinnedFleetSecret      = "PINNED_FLEET_SECRET"
	poolFleetSecret        = "POOL_FLEET_SECRET"
	otherPersonSecret      = "OTHER_PERSON_SECRET"
	personSecretValue      = "person-secret-v1"
	otherPersonSecretValue = "other-person-secret-v1"
	sharedSecretValue      = "shared-secret-v1"
	pinnedFleetSecretValue = "pinned-fleet-secret-v1"
	poolFleetSecretValue   = "pool-fleet-secret-v1"
)

func fakeSecret(path, owner, value string) string {
	return `{"name": "` + path + `", "tags": {"owner": "` +
		owner + `", "tier": "agent"}, "value": "` + value + `"}`
}

func requireStampedLifetime(t *testing.T, db *pgx.Conn, token string, answer map[string]any, lifetime time.Duration, answered time.Time) {
	t.Helper()
	_, signature, ok := strings.Cut(token, ".")
	if !ok || signature == "" {
		t.Fatal("cannot read the access token's request ID or stamped lifetime: the token has no signature")
	}
	var requestID string
	var expiresAt, requestedAt time.Time
	if err := db.QueryRow(testwait.Context(t), `select request_id, expires_at, (request->>'requestedAt')::timestamptz
		from oauth_access_tokens where signature = $1`, signature).Scan(&requestID, &expiresAt, &requestedAt); err != nil {
		t.Fatalf("cannot read the access token's request ID or stamped lifetime: %v", err)
	}
	stamped := expiresAt.Sub(requestedAt)
	if expiresAt.Before(requestedAt.Add(lifetime)) {
		t.Fatalf("access token for request %s has stamped lifetime %s, want expiry at least %s after requestedAt", requestID, stamped, lifetime)
	}
	if expiresAt.After(answered.Add(lifetime)) {
		t.Fatalf("access token for request %s has stamped lifetime %s, want expiry at most %s after the exchange answered", requestID, stamped, lifetime)
	}
	expiresIn, ok := answer["expires_in"].(float64)
	if !ok {
		t.Fatalf("exchange for request %s (stamped lifetime %s) did not answer expires_in as a JSON number", requestID, stamped)
	}
	if expiresIn > lifetime.Seconds() {
		t.Fatalf("exchange for request %s (stamped lifetime %s) answered expires_in = %g seconds, want at most %g", requestID, stamped, expiresIn, lifetime.Seconds())
	}
}

func endAccessTokens(t *testing.T, conn *pgx.Conn, condition string, arg any, at time.Time) int64 {
	t.Helper()
	tag, err := conn.Exec(testwait.Context(t), `update oauth_access_tokens set expires_at = $2,
		request = jsonb_set(request, '{session,expires_at,access_token}', to_jsonb($2::timestamptz))
		where `+condition, arg, at)
	if err != nil {
		t.Fatalf("end the stored access tokens: %v", err)
	}
	return tag.RowsAffected()
}

func TestTheBinaryExchangesAPodsTokenIntrospectsItAndRenewsIt(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	cluster, github := oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")

	key := proofKey(t)
	jkt, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	apiToken := accountToken(t, cluster, clusterKey, apiAccount)
	strangerToken := accountToken(t, cluster, clusterKey, otherAccount)

	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append(exchangeEnv(t, databaseURL, cluster, github, longAccessSeconds), giveUp)})
	addr := broker.Addr
	live := newLiveBroker(addr, key)

	t.Run("the real binary boots on a fresh schema with its token exchange on", func(t *testing.T) {
		broker.AwaitRecord(t, "token exchange", nil)
		boot := broker.Log()
		t.Logf("the broker's own boot lines:\n%s", boot)
		requireHealthy(t, addr)
		for _, want := range []struct {
			message string
			fields  map[string]any
		}{
			{"broker listening", map[string]any{"addr": addr}},
			{"token exchange", map[string]any{"state": "on", "kubernetes": true, "github": true, "accounts": 2, "read_accounts": 1, "workflows": 1, "result_workflows": 0}},
		} {
			if len(recordsWith(boot, want.message, want.fields)) == 0 {
				t.Fatalf("the boot log has no %q line carrying %v; the real binary must log the address it bound — the one that just answered /healthz — and report its token exchange on, with both issuers, the two listed accounts, the one read entry, the one workflow entry and no result entry, which needs the airlock (resultsExchangeEnv):\n%s", want.message, want.fields, boot)
			}
		}
	})

	registrarToken := accountToken(t, cluster, clusterKey, registrarAccount)
	standingPodToken := mintPodToken(t, cluster, clusterKey, podAccount, exchangeAudience, firstPodUID)
	live.registered(t, mintPodToken(t, cluster, clusterKey, podAccount, enrolmentAudience, firstPodUID), heldSession, registrarToken)
	var accessToken string

	t.Run("a pod's token, a proof of the caller's own key and no client credential mint an access token", func(t *testing.T) {
		status, body := live.exchange(t, exchangeForm(standingPodToken, heldSession))
		if status != http.StatusOK {
			t.Fatalf("the exchange of %s's pod token = %d %v, want 200: a listed account's pod, presenting its projected token with a DPoP proof of its own key and no client credential, is answered a Dispatch access token", podAccount, status, body)
		}
		accessToken, _ = body["access_token"].(string)
		if accessToken == "" || body["token_type"] != "DPoP" || body["issued_token_type"] != oauthwire.SubjectTokenTypeAccessToken {
			t.Fatalf("the exchange answered token_type %v, issued_token_type %v and %d bytes of access token, want a DPoP-bound access token of type %s",
				body["token_type"], body["issued_token_type"], len(accessToken), oauthwire.SubjectTokenTypeAccessToken)
		}
	})

	t.Run("a listed service account introspects it and reads the session, the person, the project, the expiry and the key", func(t *testing.T) {
		if accessToken == "" {
			t.Fatal("the exchange minted no access token, so there is nothing to read back")
		}
		status, body := live.introspect(t, accessToken, apiToken)
		if status != http.StatusOK || body["active"] != true {
			t.Fatalf("introspection by the listed API account %s = %d %v, want 200 with the token live", apiAccount, status, body)
		}
		for _, field := range []struct {
			name      string
			got, want any
			proves    string
		}{
			{"session", body["session"], heldSession, "the session the token's writes are recorded as"},
			{"person", body["person"], person, "the person the entry gives that account"},
			{"projects", fmt.Sprint(body["projects"]), "[" + project + "]", "the one project the entry gives that account"},
			{"project_scope", body["project_scope"], oauthwire.ProjectScopeNamed, "that the projects are the one its entry names"},
			{"client_id", body["client_id"], oauthwire.ExchangeClientID, "the client the exchange issued it to"},
			{"jkt", body["jkt"], jkt, "the thumbprint of this test's own key, which is what makes a stolen token useless"},
		} {
			if field.got != field.want {
				t.Errorf("introspection answered %s %v, want %v: the answer must name %s", field.name, field.got, field.want, field.proves)
			}
		}
		expiry, _ := body["exp"].(float64)
		if int64(expiry) <= time.Now().Unix() {
			t.Errorf("introspection answered exp %d, which is not in the future: the answer must carry an expiry, so a caller that remembers it keeps it no longer than the token lives", int64(expiry))
		}
	})

	t.Run("a lapsed token is renewed by the same standing pod token", func(t *testing.T) {
		renewalDB := storetest.URL(t)
		renewalBroker := startBroker(t, brokerOptions{Binary: binary, Env: append(exchangeEnv(t, renewalDB, cluster, github, renewalAccessSeconds), giveUp)})
		renewalBroker.Await(t, "token exchange")
		renewal := newLiveBroker(renewalBroker.Addr, key)
		podToken := mintPodToken(t, cluster, clusterKey, podAccount, exchangeAudience, "pod-uid-renewal")
		renewal.registered(t, mintPodToken(t, cluster, clusterKey, podAccount, enrolmentAudience, "pod-uid-renewal"), renewalSession, registrarToken)

		status, body := renewal.exchange(t, exchangeForm(podToken, renewalSession))
		answered := time.Now()
		first, _ := body["access_token"].(string)
		if status != http.StatusOK || first == "" {
			t.Fatalf("the renewing role's first exchange = %d %v, want 200 with an access token", status, body)
		}

		db := connectToBroker(t, renewalDB)
		var tokens int
		if err := db.QueryRow(testwait.Context(t), `select count(*) from oauth_access_tokens`).Scan(&tokens); err != nil {
			t.Fatalf("count the stored access tokens: %v", err)
		}
		if tokens != 1 {
			t.Fatalf("the broker stored %d access tokens after one exchange, want one", tokens)
		}
		lifetime := renewalAccessSeconds * time.Second
		requireStampedLifetime(t, db, first, body, lifetime, answered)

		_, signature, _ := strings.Cut(first, ".")
		if rows := endAccessTokens(t, db, "signature = $1", signature, time.Now()); rows != 1 {
			t.Fatalf("ending the first access token updated %d rows, want one", rows)
		}
		status, body = renewal.introspect(t, first, apiToken)
		if status != http.StatusOK || body["active"] != false {
			t.Fatalf("introspection of the expired first token = %d %v, want 200 and inactive", status, body)
		}

		status, body = renewal.exchange(t, exchangeForm(podToken, renewalSession))
		answered = time.Now()
		second, _ := body["access_token"].(string)
		if status != http.StatusOK || second == "" {
			t.Fatalf("the second exchange of the same standing pod token = %d %v, want 200: a pod's projected token is a standing credential its kubelet refreshes, so a role renewing under its own session name presents it again and is not refused as a replay", status, body)
		}
		if second == first {
			t.Fatal("the renewal answered the very token that lapsed, want a token of its own")
		}
		requireStampedLifetime(t, db, second, body, lifetime, answered)
		status, body = renewal.introspect(t, second, apiToken)
		if status != http.StatusOK || body["active"] != true || body["session"] != renewalSession {
			t.Fatalf("introspection of the renewed token = %d %v, want 200, live, under the session %s", status, body, renewalSession)
		}
	})

	live.registered(t, mintPodToken(t, cluster, clusterKey, listedAccount, enrolmentAudience, "pod-uid-other"), heldSession, registrarToken)

	for _, refusal := range []struct {
		name   string
		form   url.Values
		status int
		code   string
		says   string
		proves string
	}{
		{
			name:   "an unlisted service account mints nothing",
			form:   exchangeForm(mintPodToken(t, cluster, clusterKey, otherAccount, exchangeAudience, "pod-uid-unlisted"), "example-unlisted"),
			status: http.StatusBadRequest, code: "invalid_request",
			says:   "no entry lists the service account " + otherAccount,
			proves: "a sound, correctly-audienced pod token of an account no exchange entry lists is refused, naming the account",
		},
		{
			name:   "a token minted for another audience mints nothing",
			form:   exchangeForm(mintPodToken(t, cluster, clusterKey, podAccount, enrolmentAudience, firstPodUID), "example-wrong-audience"),
			status: http.StatusBadRequest, code: "invalid_request",
			says:   "not minted for " + exchangeAudience,
			proves: "the listed account's own token, minted for the enrolment audience instead of the exchange's, is refused naming the audience this broker accepts",
		},
		{
			name:   "a token with no pod uid mints nothing",
			form:   exchangeForm(mintPodToken(t, cluster, clusterKey, podAccount, exchangeAudience, ""), "example-unbound"),
			status: http.StatusBadRequest, code: "invalid_request",
			says:   "bound to no pod",
			proves: "the listed account's token carrying no kubernetes.io pod uid — the kind `kubectl create token` mints — proves only that the account exists, not that Kubernetes minted it for a pod of this cluster",
		},
		{
			name:   "a pod of another listed account asking for the session name the first holds mints nothing",
			form:   exchangeForm(mintPodToken(t, cluster, clusterKey, listedAccount, exchangeAudience, "pod-uid-other"), heldSession),
			status: http.StatusBadRequest, code: "invalid_grant",
			says:   "The session name '" + heldSession + "' belongs to another identity",
			proves: "the session name belongs to the account whose pods claimed it, so a pod of another account, listed for another project and another person, cannot mint a token naming it",
		},
		{
			name:   "the same exchange carrying a client secret mints nothing",
			form:   with(exchangeForm(standingPodToken, "example-with-secret"), "client_secret", "an-example-secret"),
			status: http.StatusUnauthorized, code: "invalid_client",
			proves: "the credential-less path is not a way in for a caller that presents a credential, right or wrong",
		},
		{
			name:   "the same credential-less request from the machine-login client id mints nothing",
			form:   with(exchangeForm(standingPodToken, "example-other-client"), "client_id", oauthwire.ClientID),
			status: http.StatusBadRequest, code: "invalid_grant",
			proves: "the credential-less path is " + oauthwire.ExchangeClientID + " on the token-exchange grant alone",
		},
	} {
		t.Run(refusal.name, func(t *testing.T) {
			status, body := live.exchange(t, refusal.form)
			description, _ := body["error_description"].(string)
			if status != refusal.status || body["error"] != refusal.code || body["access_token"] != nil {
				t.Fatalf("that exchange = %d %v %q, want %d %s and no access token: %s",
					status, body["error"], description, refusal.status, refusal.code, refusal.proves)
			}
			if refusal.says != "" && !strings.Contains(description, refusal.says) {
				t.Fatalf("the refusal reads %q, which does not carry %q: %s", description, refusal.says, refusal.proves)
			}
		})
	}

	for _, refusal := range []struct {
		name   string
		bearer string
		status int
		code   string
		proves string
	}{
		{
			name: "an introspection with no caller token is refused", bearer: "",
			status: http.StatusUnauthorized, code: "ACCOUNT_TOKEN_INVALID",
			proves: "the route takes the calling service's own Kubernetes ServiceAccount token, and a request with no Authorization header at all presents none",
		},
		{
			name: "an introspection by an unlisted service account is refused", bearer: strangerToken,
			status: http.StatusForbidden, code: "ACCOUNT_NOT_LISTED",
			proves: "a sound token of this cluster, for the right audience, but of an account BROKER_API_ACCOUNTS does not name, reads nothing back",
		},
	} {
		t.Run(refusal.name, func(t *testing.T) {
			status, body := live.introspect(t, "a-token-nobody-issued", refusal.bearer)
			if status != refusal.status || body["code"] != refusal.code {
				t.Fatalf("that introspection = %d %v, want %d %s: %s", status, body, refusal.status, refusal.code, refusal.proves)
			}
		})
	}
}

func TestAPodWritesOnlyUnderASessionRegisteredForIt(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	cluster, github := oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	key := proofKey(t)

	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append(exchangeEnv(t, databaseURL, cluster, github, longAccessSeconds), giveUp)})
	broker.Await(t, "token exchange")
	live := newLiveBroker(broker.Addr, key)
	registrarToken := accountToken(t, cluster, clusterKey, registrarAccount)
	enrolment := func(uid string) string {
		return mintPodToken(t, cluster, clusterKey, podAccount, enrolmentAudience, uid)
	}
	subject := func(uid string) string {
		return mintPodToken(t, cluster, clusterKey, podAccount, exchangeAudience, uid)
	}

	for _, uid := range []string{firstPodUID, secondPodUID} {
		t.Run("the pod its deployment registered writes under the name ("+uid+")", func(t *testing.T) {
			live.registered(t, enrolment(uid), heldSession, registrarToken)
			status, body := live.exchange(t, exchangeForm(subject(uid), heldSession))
			if status != http.StatusOK || body["access_token"] == nil {
				t.Fatalf("the exchange of the registered pod %s naming %s = %d %v, want 200 with an access token", uid, heldSession, status, body)
			}
		})
	}

	t.Run("an unregistered third pod of the same account is refused that name", func(t *testing.T) {
		status, body := live.exchange(t, exchangeForm(subject(thirdPodUID), heldSession))
		description, _ := body["error_description"].(string)
		if status != http.StatusBadRequest || body["error"] != "invalid_grant" || body["access_token"] != nil {
			t.Fatalf("the exchange of the unregistered pod %s of %s naming %s = %d %v %q, want 400 invalid_grant and no access token: the name belongs to the account, so nothing but the registration keeps one of its pods out of another's session",
				thirdPodUID, podAccount, heldSession, status, body, description)
		}
		if !strings.Contains(description, "'"+heldSession+"'") || !strings.Contains(description, "registration") {
			t.Fatalf("the refusal reads %q, which must name the session %s and say that a pod writes under a name its deployment registered for it", description, heldSession)
		}
	})

	t.Run("registering that third pod answers it", func(t *testing.T) {
		live.registered(t, enrolment(thirdPodUID), heldSession, registrarToken)
		status, body := live.exchange(t, exchangeForm(subject(thirdPodUID), heldSession))
		if status != http.StatusOK || body["access_token"] == nil {
			t.Fatalf("the exchange of %s once registered for %s = %d %v, want 200 with an access token", thirdPodUID, heldSession, status, body)
		}
	})
}

const (
	pairedPodAccount = "system:serviceaccount:example-next:example-worker"
	pairedSession    = "example-paired-session"
)

const exchangeTookName = "broker: the token exchange took a session name from the account paired with its own"

func pairedExchangeEnv(t *testing.T, databaseURL string, cluster, github *oidctest.Issuer) []string {
	t.Helper()
	return append(exchangeEnv(t, databaseURL, cluster, github, longAccessSeconds), "BROKER_EXCHANGE_ACCOUNTS="+
		podAccount+"="+project+"="+person+" "+pairedPodAccount+"="+project+"="+person+" "+listedAccount+"=OTHER=mallory@example.com",
		"BROKER_POD_REGISTRARS="+registrarAccount+"="+podAccount+" "+registrarAccount+"="+pairedPodAccount+" "+registrarAccount+"="+listedAccount)
}

type pairedRegistrar struct {
	broker   *brokerProcess
	db       *pgx.Conn
	pods     podBroker
	launcher launcher
}

func startPairedRegistrar(t *testing.T, databaseURL string, cluster, github *oidctest.Issuer, clusterKey *oidctest.Key, env ...string) pairedRegistrar {
	t.Helper()
	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append(append(pairedExchangeEnv(t, databaseURL, cluster, github),
		"BROKER_SERVICES="+registrarService+"="+podAccount+" "+registrarService+"="+pairedPodAccount,
		"BROKER_SESSION_ACCOUNT_PAIRS="+podAccount+"="+pairedPodAccount, giveUp), env...)})
	broker.AwaitRecord(t, "session account pairs", map[string]any{"state": "on"})
	pods := podBroker{t: t, base: "http://" + broker.Addr, issuer: cluster, key: clusterKey, audience: enrolmentAudience}
	return pairedRegistrar{broker: broker, db: connectToBroker(t, databaseURL), pods: pods, launcher: pods.logIn(registrarService, registrarAccount)}
}

func TestAPairedAccountsPodExchangesUnderTheNameItsPairHolds(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	cluster, github := oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	db := connectToBroker(t, databaseURL)
	binary, giveUp := brokerGivingUp(t)
	key := proofKey(t)
	oldPrincipal, movedPrincipal := kubernetes.Principal(podAccount), kubernetes.Principal(pairedPodAccount)
	podUIDs := map[string]string{podAccount: "pod-uid-old", pairedPodAccount: "pod-uid-moved", listedAccount: "pod-uid-unpaired"}
	trade := func(broker *liveBroker, account string) (int, map[string]any) {
		t.Helper()
		return broker.exchange(t, exchangeForm(mintPodToken(t, cluster, clusterKey, account, exchangeAudience, podUIDs[account]), pairedSession))
	}
	refusedTheName := func(status int, body map[string]any) bool {
		description, _ := body["error_description"].(string)
		return status == http.StatusBadRequest && body["error"] == "invalid_grant" && body["access_token"] == nil &&
			strings.Contains(description, "The session name '"+pairedSession+"' belongs to another identity")
	}

	t.Log("--- a broker started without the pair: the old account's pod claims the name")
	unpaired := startBroker(t, brokerOptions{Binary: binary, Env: append(pairedExchangeEnv(t, databaseURL, cluster, github), giveUp)})
	unpaired.AwaitRecord(t, "session account pairs", map[string]any{"state": "off"})
	before := newLiveBroker(unpaired.Addr, key)
	registrarToken := accountToken(t, cluster, clusterKey, registrarAccount)
	for account, uid := range podUIDs {
		before.registered(t, mintPodToken(t, cluster, clusterKey, account, enrolmentAudience, uid), pairedSession, registrarToken)
	}
	if status, body := trade(before, podAccount); status != http.StatusOK || body["access_token"] == nil {
		t.Fatalf("the old account's pod trading under %s = %d %v, want 200 with an access token", pairedSession, status, body)
	}

	t.Log("--- unpaired, the moved account's pod is refused the name")
	if status, body := trade(before, pairedPodAccount); !refusedTheName(status, body) {
		t.Fatalf("the moved account's pod trading under %s with no pair = %d %v, want 400 invalid_grant naming the name another identity's", pairedSession, status, body)
	}
	if holder, _ := sessionHolder(t, db, pairedSession); holder != oldPrincipal {
		t.Fatalf("after the refusal the name %s is held by %q, want the old account %q still", pairedSession, holder, oldPrincipal)
	}

	t.Log("--- a broker started with the pair on the same database: the moved account's pod takes the name")
	paired := startBroker(t, brokerOptions{Binary: binary, Env: append(pairedExchangeEnv(t, databaseURL, cluster, github),
		"BROKER_SESSION_ACCOUNT_PAIRS="+podAccount+"="+pairedPodAccount, giveUp)})
	paired.AwaitRecord(t, "session account pairs", map[string]any{"state": "on"})
	after := newLiveBroker(paired.Addr, key)
	status, body := trade(after, pairedPodAccount)
	token, _ := body["access_token"].(string)
	if status != http.StatusOK || token == "" {
		t.Fatalf("the moved account's pod trading under %s with the pair = %d %v, want 200 with an access token: a paired account takes the name its pair holds", pairedSession, status, body)
	}
	if status, answer := after.introspect(t, token, accountToken(t, cluster, clusterKey, apiAccount)); status != http.StatusOK || answer["active"] != true || answer["session"] != pairedSession {
		t.Fatalf("introspection of the moved account's token = %d %v, want 200, live, under the session %s", status, answer, pairedSession)
	}
	if holder, _ := sessionHolder(t, db, pairedSession); holder != movedPrincipal {
		t.Fatalf("after the take the name %s is held by %q, want the moved account %q", pairedSession, holder, movedPrincipal)
	}
	paired.AwaitRecord(t, exchangeTookName, map[string]any{"severity": "WARNING", "session": pairedSession, "from": oldPrincipal, "to": movedPrincipal})
	if takes := recordsWith(paired.Log(), exchangeTookName, nil); len(takes) != 1 {
		t.Fatalf("the paired broker logged %d %q lines, want the one take: %v", len(takes), exchangeTookName, takes)
	}
	awaitLogCaughtUp(t, unpaired)
	if takes := recordsWith(unpaired.Log(), exchangeTookName, nil); len(takes) != 0 {
		t.Fatalf("the unpaired broker logged %v, want no take: its refusal took nothing", takes)
	}

	t.Log("--- an account no pair names is refused the name, by either broker")
	for _, broker := range []*liveBroker{before, after} {
		if status, body := trade(broker, listedAccount); !refusedTheName(status, body) {
			t.Fatalf("the unpaired account's pod trading under %s at %s = %d %v, want 400 invalid_grant naming the name another identity's: a pair takes for its two accounts alone",
				pairedSession, broker.base, status, body)
		}
	}
	if holder, _ := sessionHolder(t, db, pairedSession); holder != movedPrincipal {
		t.Fatalf("after the unpaired account's refusals the name %s is held by %q, want the moved account %q still", pairedSession, holder, movedPrincipal)
	}
}

func TestAPairedAccountsPodThatExchangedFirstEnrolsAndReadsItsPairsGrant(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	cluster, github := oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	ciphertest.SignIn(cluster, cluster.PublishKey(t, "signin-key"))
	paired := startPairedRegistrar(t, databaseURL, cluster, github, clusterKey, "BROKER_SIGNIN_ISSUER="+cluster.URL())
	rig := carryRig{t: t, ctx: testwait.Context(t), addr: paired.broker.Addr, base: paired.pods.base, db: paired.db, signIn: cluster}
	const oldPod, movedPod = "pod-uid-old", "pod-uid-moved"

	t.Log("--- the old account's pod enrols the name under the service's one login and is granted a person's secret")
	_, grant := rig.pairedGrant(paired.pods, paired.launcher, oldPod)

	t.Log("--- the moved account's pod trades under the name, which takes it")
	live := newLiveBroker(paired.broker.Addr, proofKey(t))
	live.registered(t, mintPodToken(t, cluster, clusterKey, pairedPodAccount, enrolmentAudience, movedPod), pairedSession,
		accountToken(t, cluster, clusterKey, registrarAccount))
	status, body := live.exchange(t, exchangeForm(mintPodToken(t, cluster, clusterKey, pairedPodAccount, exchangeAudience, movedPod), pairedSession))
	if status != http.StatusOK || body["access_token"] == nil {
		t.Fatalf("the moved account's pod trading under %s = %d %v, want 200 with an access token: a paired account takes the name its pair holds", pairedSession, status, body)
	}
	movedPrincipal := kubernetes.Principal(pairedPodAccount)
	if holder, _ := sessionHolder(t, rig.db, pairedSession); holder != movedPrincipal {
		t.Fatalf("after the trade the name %s is held by %q, want the moved account %q", pairedSession, holder, movedPrincipal)
	}

	t.Log("--- the moved account's pod enrols the name and reads the grant the old account's pod was approved")
	moved := paired.pods.enroll(paired.launcher, movedPod, pairedPodAccount, pairedSession)
	rig.requireValue(moved, grant, personSecret, personSecretValue,
		"an enrolment under a name its account's trade took from the paired account takes what that account's enrollment of the name holds")
	if held := rig.held(pairedSession); held.Requests != 1 || held.Grants != 1 || held.Grant != grant || held.GrantEnrollment != moved.enrollmentID {
		t.Fatalf("after the move the broker holds %+v for session %s, want one request and the one grant %s, on the moved pod's enrollment %s: the moved pod takes the grant rather than %s being asked again",
			held, pairedSession, grant, moved.enrollmentID, fleetPerson)
	}
}

func TestAPairIsRefusedANameAnExchangeEntryFixesThatItsPairHolds(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	cluster, github := oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	paired := startPairedRegistrar(t, databaseURL, cluster, github, clusterKey)

	t.Log("--- before any exchange, the old account's pod enrols under the name the read entry fixes")
	paired.pods.enroll(paired.launcher, "pod-uid-old", podAccount, readerSession)
	held := kubernetes.Principal(podAccount)
	if holder, fixed := sessionHolder(t, paired.db, readerSession); holder != held || fixed {
		t.Fatalf("after the old account's enrolment the name %s is held by %q (the configuration's hold: %t), want %q, an ordinary claim", readerSession, holder, fixed, held)
	}

	t.Log("--- the paired account's pod is refused it")
	if _, status, answer := paired.pods.enrolPod(paired.launcher, "pod-uid-moved", pairedPodAccount, readerSession); status != http.StatusForbidden || decodeError(t, answer).Code != "SESSION_HELD" {
		t.Fatalf("the paired account's pod enrolling %s, a name the read entry fixes = %d %s, want 403 SESSION_HELD: no pair takes a name the configuration fixes", readerSession, status, bytes.TrimSpace(answer))
	}
	if holder, fixed := sessionHolder(t, paired.db, readerSession); holder != held || fixed {
		t.Fatalf("after the paired account's refusal the name %s is held by %q (the configuration's hold: %t), want %q still, an ordinary claim", readerSession, holder, fixed, held)
	}
	awaitLogCaughtUp(t, paired.broker)
	if takes := recordsWith(paired.broker.Log(), enrollmentTookName, nil); len(takes) != 0 {
		t.Fatalf("the broker logged %v, want no take: its refusal took nothing", takes)
	}
}

func TestTheBinaryExchangesAReadEntrysPodTokenForOneThatOnlyReads(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	cluster, github := oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	key := proofKey(t)
	jkt, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	apiToken := accountToken(t, cluster, clusterKey, apiAccount)
	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append(exchangeEnv(t, databaseURL, cluster, github, longAccessSeconds), giveUp)})
	broker.Await(t, "token exchange")
	live := newLiveBroker(broker.Addr, key)
	form := exchangeForm(mintPodToken(t, cluster, clusterKey, readerAccount, exchangeAudience, readerPodUID), "")
	var token string

	t.Run("a read entry's pod token mints a token with no session and no scope named", func(t *testing.T) {
		status, body := live.exchange(t, form)
		token, _ = body["access_token"].(string)
		if status != http.StatusOK || token == "" || body["token_type"] != "DPoP" {
			t.Fatalf("the exchange of %s's pod token = %d %v, want 200 with a DPoP-bound access token: the read entry fixes the session, so the pod names none and is registered for nothing", readerAccount, status, body)
		}
	})

	t.Run("a listed service account introspects it as the read entry's token and nothing more", func(t *testing.T) {
		if token == "" {
			t.Fatal("the exchange minted no access token, so there is nothing to read back")
		}
		answer := live.introspected(t, token, apiToken)
		want := oauthwire.Introspection{Active: true, Scope: "read", ClientID: oauthwire.ExchangeClientID, Thumbprint: jkt, Session: readerSession, Service: readerService, ProjectScope: "none", ExpiresAt: answer.ExpiresAt, ValidFor: answer.ValidFor, Authority: answer.Authority}
		if !reflect.DeepEqual(answer, want) {
			t.Errorf("introspection answered %+v, want %+v: a read entry's token holds the scope read and the project scope none, names its service and the session it fixes, and names no person and no project", answer, want)
		}
	})
}

func TestTheBinaryNarrowsATradeOnRequest(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	cluster, github := oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	key := proofKey(t)
	jkt, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	apiToken := accountToken(t, cluster, clusterKey, apiAccount)
	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append(exchangeEnv(t, databaseURL, cluster, github, longAccessSeconds), giveUp)})
	broker.Await(t, "token exchange")
	live := newLiveBroker(broker.Addr, key)
	registrarToken := accountToken(t, cluster, clusterKey, registrarAccount)
	live.registered(t, mintPodToken(t, cluster, clusterKey, podAccount, enrolmentAudience, firstPodUID), heldSession, registrarToken)
	const cut = "2026-11-18T09:30:00.123456Z"
	for _, c := range []struct {
		name               string
		form               url.Values
		kind, session, cut string
	}{
		{"a pod entry's trade",
			with(exchangeForm(mintPodToken(t, cluster, clusterKey, podAccount, exchangeAudience, firstPodUID), heldSession), "scope", oauthwire.ScopeRead),
			"pod-entry", heldSession, ""},
		{"a read entry's trade",
			with(exchangeForm(mintPodToken(t, cluster, clusterKey, readerAccount, exchangeAudience, readerPodUID), ""), "scope", oauthwire.ScopeRead),
			"read-entry", readerSession, ""},
		{"a read entry's trade with a cut",
			with(with(exchangeForm(mintPodToken(t, cluster, clusterKey, readerAccount, exchangeAudience, readerPodUID), ""), "scope", oauthwire.ScopeRead), oauthwire.FormAsOf, cut),
			"read-entry", readerSession, cut},
	} {
		t.Run(c.name, func(t *testing.T) {
			status, body := live.exchange(t, c.form)
			token, _ := body["access_token"].(string)
			if status != http.StatusOK || token == "" || body["token_type"] != "DPoP" || body["scope"] != oauthwire.ScopeRead {
				t.Fatalf("the read trade = %d %v, want 200 with a DPoP-bound access token holding the scope read", status, body)
			}
			answer := live.introspected(t, token, apiToken)
			want, ok := ciphertokentest.NarrowedAnswers(t, jkt, c.session, answer.ExpiresAt)[c.kind]
			if !ok {
				t.Fatalf("the narrowed answers hold no answer for %s", c.kind)
			}
			want.AsOf = c.cut
			want.ValidFor, want.Authority = answer.ValidFor, answer.Authority
			if !reflect.DeepEqual(answer, want) {
				t.Errorf("introspection answered %+v, want %+v", answer, want)
			}
		})
	}
}

func TestTheBinaryExchangesAJobPodTokenForOneThatNamesItsAccount(t *testing.T) {
	t.Parallel()
	const (
		jobAccount = "system:serviceaccount:example-ns:example-sweeper"
		jobSession = "example-sweeper"
		jobPodUID  = "pod-uid-sweeper"
		jobIssuer  = "cluster"
	)
	databaseURL := storetest.URL(t)
	cluster, github := oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	key := proofKey(t)
	jkt, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	apiToken := accountToken(t, cluster, clusterKey, apiAccount)
	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append(exchangeEnv(t, databaseURL, cluster, github, longAccessSeconds),
		"BROKER_K8S_OIDC_ISSUER="+jobIssuer+"="+cluster.URL(),
		"BROKER_EXCHANGE_JOB_ACCOUNTS="+jobAccount+"=public,PRIVA="+jobSession+"="+jobIssuer, giveUp)})
	broker.Await(t, "token exchange")
	live := newLiveBroker(broker.Addr, key)
	var token string

	t.Run("a job entry's pod token mints a token with no session and no project named", func(t *testing.T) {
		status, body := live.exchange(t, exchangeForm(mintPodToken(t, cluster, clusterKey, jobAccount, exchangeAudience, jobPodUID), ""))
		token, _ = body["access_token"].(string)
		if status != http.StatusOK || token == "" || body["token_type"] != "DPoP" {
			t.Fatalf("the exchange of %s's pod token = %d %v, want 200 with a DPoP-bound access token: the job entry fixes the session, so the pod names none and is registered for nothing", jobAccount, status, body)
		}
	})

	t.Run("a listed service account introspects it as the job's token, naming its account and no person", func(t *testing.T) {
		if token == "" {
			t.Fatal("the exchange minted no access token, so there is nothing to read back")
		}
		answer := live.introspected(t, token, apiToken)
		want := oauthwire.Introspection{Active: true, ClientID: oauthwire.ExchangeClientID, Thumbprint: jkt, Session: jobSession, Service: jobAccount, ProjectScope: oauthwire.ProjectScopePublic, Projects: []string{"PRIVA"}, ExpiresAt: answer.ExpiresAt, ValidFor: answer.ValidFor, Authority: answer.Authority}
		if !reflect.DeepEqual(answer, want) {
			t.Errorf("introspection answered %+v, want %+v: a job's token names its account as its service, the project scope public and the private projects its entry lists, and no person and no scope", answer, want)
		}
	})
}

func TestTheBinaryExchangesAPersonlessAccountEntrysPodToken(t *testing.T) {
	t.Parallel()
	const (
		personlessAccount = "system:serviceaccount:example-ns:example-public"
		personlessSession = "example-public-session"
		personlessPodUID  = "pod-uid-public"
	)
	databaseURL := storetest.URL(t)
	cluster, github := oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	key := proofKey(t)
	jkt, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	apiToken := accountToken(t, cluster, clusterKey, apiAccount)
	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append(exchangeEnv(t, databaseURL, cluster, github, longAccessSeconds),
		"BROKER_EXCHANGE_ACCOUNTS="+podAccount+"="+project+"="+person+" "+listedAccount+"=OTHER=mallory@example.com "+
			personlessAccount+"==="+personlessSession, giveUp)})
	broker.AwaitRecord(t, "token exchange", map[string]any{"state": "on", "accounts": 3})
	live := newLiveBroker(broker.Addr, key)
	form := exchangeForm(mintPodToken(t, cluster, clusterKey, personlessAccount, exchangeAudience, personlessPodUID), "")
	var token string

	t.Run("the pod of an entry naming no person mints a token", func(t *testing.T) {
		status, body := live.exchange(t, form)
		token, _ = body["access_token"].(string)
		if status != http.StatusOK || token == "" || body["token_type"] != "DPoP" {
			t.Fatalf("the exchange of %s's pod token = %d %v, want 200 with a DPoP-bound access token: the entry names no person and fixes the session, so the pod names none and is registered for nothing", personlessAccount, status, body)
		}
	})

	t.Run("a listed service account introspects it as the account's own token", func(t *testing.T) {
		if token == "" {
			t.Fatal("the exchange minted no access token, so there is nothing to read back")
		}
		answer := live.introspected(t, token, apiToken)
		want := oauthwire.Introspection{Active: true, ClientID: oauthwire.ExchangeClientID, Thumbprint: jkt, Session: personlessSession, Service: personlessAccount, ProjectScope: oauthwire.ProjectScopeNamed, ExpiresAt: answer.ExpiresAt, ValidFor: answer.ValidFor, Authority: answer.Authority}
		if !reflect.DeepEqual(answer, want) {
			t.Errorf("introspection answered %+v, want %+v: an entry naming no person mints a named token that names the account as its service and the session it fixes, and names no person, no project and no scope", answer, want)
		}
		caller, err := ciphertoken.SessionCaller(answer)
		wantCaller := ciphertoken.Caller{Session: personlessSession, Service: personlessAccount, ProjectScope: oauthwire.ProjectScopeNamed, Authority: caller.Authority}
		if err != nil || !reflect.DeepEqual(caller, wantCaller) {
			t.Errorf("the shared verifier rule read the broker's answer as %+v, %v; want %+v: every resource server must admit the token the broker mints for an entry naming no person", caller, err, wantCaller)
		}
	})

	t.Run("the same pod asking for read mints its narrowed token", func(t *testing.T) {
		status, body := live.exchange(t, with(form, "scope", oauthwire.ScopeRead))
		read, _ := body["access_token"].(string)
		if status != http.StatusOK || read == "" || body["token_type"] != "DPoP" || body["scope"] != oauthwire.ScopeRead {
			t.Fatalf("the read trade of %s's pod token = %d %v, want 200 with a DPoP-bound access token holding the scope read", personlessAccount, status, body)
		}
		answer := live.introspected(t, read, apiToken)
		want, ok := ciphertokentest.NarrowedAnswers(t, jkt, personlessSession, answer.ExpiresAt)["pod-entry-no-person"]
		if !ok {
			t.Fatal("the narrowed answers hold no answer for pod-entry-no-person")
		}
		want.ValidFor, want.Authority = answer.ValidFor, answer.Authority
		if !reflect.DeepEqual(answer, want) {
			t.Errorf("introspection answered %+v, want the golden answer %+v: the read trade keeps the account as its service and the session, narrows the project scope to read-named and holds read alone", answer, want)
		}
		if caller, err := ciphertoken.SessionCaller(answer); err == nil {
			t.Errorf("the shared verifier rule read the narrowed answer as %+v: a verifier that serves no read-only token must refuse it", caller)
		}
	})

	t.Run("the same pod naming a project mints nothing", func(t *testing.T) {
		status, body := live.exchange(t, with(form, oauthwire.FormProjects, project))
		if status != http.StatusBadRequest || body["error"] != "invalid_request" || body["access_token"] != nil {
			t.Fatalf("an exchange naming %s under an entry naming no project = %d %v, want 400 invalid_request and no access token", project, status, body)
		}
	})

	t.Run("an entry naming a project and no person refuses the start", func(t *testing.T) {
		out := runRefusedBroker(t, buildBroker(t), append(exchangeEnv(t, databaseURL, cluster, github, longAccessSeconds),
			"BROKER_EXCHANGE_ACCOUNTS="+podAccount+"="+project+"="+person+" "+listedAccount+"=OTHER=mallory@example.com "+
				personlessAccount+"="+project+"=")...)
		if !strings.Contains(out, "names no person only when it names no project either") {
			t.Fatalf("the broker refused to start, but its output does not name the rule:\n%s", out)
		}
	})
}

func mintRunToken(t *testing.T, github *oidctest.Issuer, key *oidctest.Key, workflowPath, gitRef, run string) string {
	t.Helper()
	runRef := exchangeRepository + "/" + workflowPath + "@" + gitRef
	return mintCalledRunToken(t, github, key, runRef, runRef, gitRef, run)
}

func mintResultRunToken(t *testing.T, github *oidctest.Issuer, key *oidctest.Key, gitRef, run string) string {
	t.Helper()
	return mintCalledRunToken(t, github, key, exchangeRepository+"/"+resultsCaller+"@"+gitRef,
		exchangeRepository+"/"+resultsWorkflow+"@"+resultsWorkflowRef, gitRef, run)
}

func mintCalledRunToken(t *testing.T, github *oidctest.Issuer, key *oidctest.Key, workflowRef, jobRef, gitRef, run string) string {
	t.Helper()
	now := time.Now()
	return github.Mint(t, key, map[string]any{
		"iss":                github.URL(),
		"sub":                "repo:" + exchangeRepository + ":ref:" + gitRef,
		"aud":                workflowAudience,
		"iat":                now.Add(-time.Minute).Unix(),
		"exp":                now.Add(5 * time.Minute).Unix(),
		"jti":                "run-" + run + "-" + strconv.FormatInt(now.UnixNano(), 10),
		"repository":         exchangeRepository,
		"workflow_ref":       workflowRef,
		"job_workflow_ref":   jobRef,
		"job_workflow_sha":   workflowSHA,
		"ref":                gitRef,
		"sha":                commitSHA,
		"event_name":         "push",
		"run_id":             run,
		"run_attempt":        "1",
		"runner_environment": "github-hosted",
		"check_run_id":       "9" + run,
	})
}

func runForm(subjectToken, session string) url.Values {
	return with(exchangeForm(subjectToken, session), "subject_token_type", oauthwire.SubjectTokenTypeGitHub)
}

func TestAnExactWorkflowTokenCarriesNoCI(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	cluster, github := oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	githubKey := github.PublishKey(t, "github-key")
	key := proofKey(t)
	jkt, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	apiToken := accountToken(t, cluster, clusterKey, apiAccount)
	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append(exchangeEnv(t, databaseURL, cluster, github, longAccessSeconds), giveUp)})
	broker.Await(t, "token exchange")
	live := newLiveBroker(broker.Addr, key)
	status, body := live.exchange(t, runForm(mintRunToken(t, github, githubKey, releaseWorkflow, "refs/heads/main", "7"), "ci-release"))
	token, _ := body["access_token"].(string)
	if status != http.StatusOK || token == "" {
		t.Fatalf("the exchange of a run of %s = %d %v, want 200 with an access token", releaseWorkflow, status, body)
	}
	answer := live.introspected(t, token, apiToken)
	want := oauthwire.Introspection{Active: true, ClientID: oauthwire.ExchangeClientID, Thumbprint: jkt, Session: "ci-release", Person: person, ProjectScope: "named", Projects: []string{project}, ExpiresAt: answer.ExpiresAt, ValidFor: answer.ValidFor, Authority: answer.Authority}
	if !reflect.DeepEqual(answer, want) {
		t.Errorf("introspection answered %+v (run %+v), want %+v: an exact workflow entry's token writes its named project, holds no scope and carries no run", answer, answer.CI, want)
	}
}

func TestTheBinaryExchangesAMachinesGoogleIdentityToken(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	cluster, github, google := oidctest.New(t), oidctest.New(t), oidctest.New(t)
	github.PublishKey(t, "github-key")
	clusterKey := cluster.PublishKey(t, "cluster-key")
	googleKey := google.PublishKey(t, "google-key")

	key, poolKey := proofKey(t), proofKey(t)
	jkt, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	apiToken := accountToken(t, cluster, clusterKey, apiAccount)

	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append(googleExchangeEnv(t, databaseURL, cluster, github, google, longAccessSeconds), giveUp)})
	live := newLiveBroker(broker.Addr, key)
	poolLive := newLiveBroker(broker.Addr, poolKey)

	t.Run("the real binary boots with the machine entries its Google settings make", func(t *testing.T) {
		broker.AwaitRecord(t, "token exchange", nil)
		boot := broker.Log()
		t.Logf("the broker's own boot lines:\n%s", boot)
		requireHealthy(t, broker.Addr)
		for _, want := range []struct {
			message string
			fields  map[string]any
		}{
			{"token exchange", map[string]any{"state": "on", "kubernetes": true, "github": true, "accounts": 2, "read_accounts": 1, "workflows": 1, "result_workflows": 0, "machines": 2}},
			{"google machine identity", map[string]any{"issuer": google.URL(), "audience": machineAudience,
				"services": pinnedFleetService + "," + poolFleetService, "fleets": 2}},
		} {
			if len(recordsWith(boot, want.message, want.fields)) == 0 {
				t.Fatalf("the boot log has no %q line carrying %v; the binary must report the Google issuer it trusts and the machine entries its settings make:\n%s", want.message, want.fields, boot)
			}
		}
	})

	var fleetToken, fleetCredential, poolCredential string
	t.Run("a pinned machine's identity token and a proof of its own key mint an access token", func(t *testing.T) {
		subject := mintMachineToken(t, google, googleKey, pinnedFleetAccount, machineAudience, true, fleetCloudProject, fleetInstanceName)
		form := machineForm(subject, "example-machine-1")
		compact, err := dpopproof.SignAt(key, http.MethodPost, live.base+"/v1/oauth/token", "", "", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		for name, serialized := range jwstest.JSONSerializations(t, compact) {
			t.Run(name, func(t *testing.T) {
				status, body := live.post(t, live.plain, "/v1/oauth/token", form, "", http.Header{"DPoP": {serialized}})
				if status != http.StatusBadRequest || body["error"] != "invalid_dpop_proof" || body["access_token"] != nil {
					t.Fatalf("JSON DPoP proof = %d, error %v; want 400 invalid_dpop_proof and no access token", status, body["error"])
				}
			})
		}
		status, body := live.post(t, live.plain, "/v1/oauth/token", form, "", http.Header{"DPoP": {compact}})
		if status != http.StatusOK {
			t.Fatalf("the exchange of %s's identity token = %d %v, want 200: a listed fleet's machine, presenting its Google identity token with a DPoP proof of its own key and no client credential, is answered a Dispatch access token", pinnedFleetAccount, status, body)
		}
		fleetToken, _ = body["access_token"].(string)
		if fleetToken == "" || body["token_type"] != "DPoP" || body["issued_token_type"] != oauthwire.SubjectTokenTypeAccessToken {
			t.Fatalf("the exchange answered token_type %v, issued_token_type %v and %d bytes of access token, want a DPoP-bound access token of type %s",
				body["token_type"], body["issued_token_type"], len(fleetToken), oauthwire.SubjectTokenTypeAccessToken)
		}
		fleetCredential, _ = body[oauthwire.ExtraCredentialID].(string)
		expires, _ := body[oauthwire.ExtraCredentialExpiresAt].(string)
		if fleetCredential == "" || expires == "" {
			t.Fatalf("the token answer carries %s %v and %s %v, want the launcher credential the exchange minted and its expiry: without it the machine reaches no secrets route",
				oauthwire.ExtraCredentialID, body[oauthwire.ExtraCredentialID], oauthwire.ExtraCredentialExpiresAt, body[oauthwire.ExtraCredentialExpiresAt])
		}
		if _, err := time.Parse(time.RFC3339, expires); err != nil {
			t.Errorf("%s = %q, which is no RFC 3339 time: %v", oauthwire.ExtraCredentialExpiresAt, expires, err)
		}
	})

	t.Run("the listed caller reads it back as the person and project its fleet writes for", func(t *testing.T) {
		if fleetToken == "" {
			t.Fatal("the exchange minted no access token, so there is nothing to read back")
		}
		status, body := live.introspect(t, fleetToken, apiToken)
		if status != http.StatusOK || body["active"] != true {
			t.Fatalf("introspection of the machine's token = %d %v, want 200 with the token live", status, body)
		}
		for _, field := range []struct {
			name      string
			got, want any
			proves    string
		}{
			{"session", body["session"], "example-machine-1", "the session the machine asked to write under"},
			{"person", body["person"], fleetPerson, "the person BROKER_VM_EXCHANGE_ACCOUNTS gives that fleet"},
			{"projects", fmt.Sprint(body["projects"]), "[" + fleetProject + "]", "the one project that entry gives it"},
			{"project_scope", body["project_scope"], oauthwire.ProjectScopeNamed, "that the projects are the one its entry names"},
			{"service", body["service"], nil, "no service, since this token names a person"},
			{"client_id", body["client_id"], oauthwire.ExchangeClientID, "the client the exchange issued it to"},
			{"jkt", body["jkt"], jkt, "the thumbprint of this test's own key"},
		} {
			if field.got != field.want {
				t.Errorf("introspection answered %s %v, want %v: the answer must name %s", field.name, field.got, field.want, field.proves)
			}
		}
	})

	t.Run("a fleet listed with no person is answered a token naming its service", func(t *testing.T) {
		subject := mintMachineToken(t, google, googleKey, poolFleetAccount, machineAudience, true, "", "")
		status, body := poolLive.exchange(t, machineForm(subject, "example-pool-1"))
		token, _ := body["access_token"].(string)
		if status != http.StatusOK || token == "" {
			t.Fatalf("the exchange of %s's identity token = %d %v, want 200: an entry that pins neither a project nor an instance ID takes a token carrying no Compute Engine claims", poolFleetAccount, status, body)
		}
		poolCredential, _ = body[oauthwire.ExtraCredentialID].(string)
		if poolCredential == "" {
			t.Fatalf("the service-only token answer carries no %s; every machine the exchange answers holds a credential", oauthwire.ExtraCredentialID)
		}
		status, body = live.introspect(t, token, apiToken)
		if status != http.StatusOK || body["active"] != true {
			t.Fatalf("introspection of the service-only token = %d %v, want 200 with the token live", status, body)
		}
		for _, field := range []struct {
			name      string
			got, want any
			proves    string
		}{
			{"session", body["session"], "example-pool-1", "the session the machine asked to write under"},
			{"service", body["service"], poolFleetService, "the service BROKER_VM_SERVICES gives that fleet"},
			{"person", body["person"], nil, "no person, since this fleet's entry names none"},
			{"projects", body["projects"], nil, "no project, since a token naming no person names none"},
			{"project_scope", body["project_scope"], oauthwire.ProjectScopePerson, "that no entry maps the token to a project"},
		} {
			if field.got != field.want {
				t.Errorf("introspection answered %s %v, want %v: the answer must name %s", field.name, field.got, field.want, field.proves)
			}
		}
	})

	t.Run("the credential the exchange minted enrols a session with its fleet's authority", func(t *testing.T) {
		if fleetCredential == "" {
			t.Fatal("the exchange named no credential, so there is nothing to enrol under")
		}
		machine := podBroker{t: t, base: "http://" + broker.Addr}
		session := machine.enrolMachine(key, fleetCredential, "example-machine-1")
		for _, want := range []struct {
			secret, value, proves string
		}{
			{secret: pinnedFleetSecret, value: pinnedFleetSecretValue, proves: "its own fleet's service owns it"},
			{secret: sharedSecret, value: sharedSecretValue, proves: "a shared agent-tier secret goes to every session at once"},
		} {
			granted := machine.ask(session, want.secret)
			if granted.State != "granted" || granted.GrantID == nil {
				t.Fatalf("the machine's request for %s = %+v, want it granted at once: %s", want.secret, granted, want.proves)
			}
			if got := machine.values(session, *granted.GrantID)[want.secret]; got != want.value {
				t.Fatalf("the machine read %s = %q, want %q", want.secret, got, want.value)
			}
		}
		if denied := machine.ask(session, poolFleetSecret); denied.State != "denied" {
			t.Fatalf("the machine's request for %s = %+v, want it denied: that secret is the other fleet's service's", poolFleetSecret, denied)
		}
	})

	t.Run("a machine reads no person's secret, though its fleet entry names one", func(t *testing.T) {
		machine := podBroker{t: t, base: "http://" + broker.Addr}
		session := machine.enrolMachine(key, fleetCredential, "example-machine-person-check")
		asked := machine.ask(session, personSecret)
		if asked.State != "pending" || asked.GrantID != nil {
			t.Fatalf("the machine's request for %s = %+v, want it pending with no grant: %s owns it and nobody has signed in on this machine", personSecret, asked, fleetPerson)
		}
	})

	t.Run("a fleet that names no person enrols too, with its own service's authority", func(t *testing.T) {
		if poolCredential == "" {
			t.Fatal("the service-only exchange named no credential, so there is nothing to enrol under")
		}
		machine := podBroker{t: t, base: "http://" + broker.Addr}
		session := machine.enrolMachine(poolKey, poolCredential, "example-pool-1")
		granted := machine.ask(session, poolFleetSecret)
		if granted.State != "granted" || granted.GrantID == nil {
			t.Fatalf("the service-only machine's request for %s = %+v, want it granted at once: no enrolment is refused for want of a person", poolFleetSecret, granted)
		}
		if got := machine.values(session, *granted.GrantID)[poolFleetSecret]; got != poolFleetSecretValue {
			t.Fatalf("the service-only machine read %s = %q, want %q", poolFleetSecret, got, poolFleetSecretValue)
		}
		if denied := machine.ask(session, pinnedFleetSecret); denied.State != "denied" {
			t.Fatalf("the service-only machine's request for %s = %+v, want it denied: that secret is the other fleet's service's", pinnedFleetSecret, denied)
		}
	})

	graceBoxKey, graceSecondBoxKey := proofKey(t), proofKey(t)
	graceBox := newLiveBroker(broker.Addr, graceBoxKey)
	graceSecondBox := newLiveBroker(broker.Addr, graceSecondBoxKey)
	signIn := func(live *liveBroker, account, session string) string {
		t.Helper()
		instance := fleetInstanceName
		if account != pinnedFleetAccount {
			instance = ""
		}
		status, body := live.exchange(t, signInForm(
			mintPersonToken(t, google, googleKey, fleetPerson, deviceAudience, true, signInDomain),
			mintMachineToken(t, google, googleKey, account, machineAudience, true, fleetCloudProject, instance), session))
		credential, _ := body[oauthwire.ExtraCredentialID].(string)
		if status != http.StatusOK || credential == "" {
			t.Fatalf("%s's sign-in trade on %s = %d %v, want 200 with the launcher credential the sign-in holds", fleetPerson, account, status, body)
		}
		return credential
	}

	var graceCredential, graceSecondCredential string
	var graceSessionPod, graceSecondPod pod
	t.Run("a person signed in on a machine reads the secret that person owns", func(t *testing.T) {
		graceCredential = signIn(graceBox, pinnedFleetAccount, "grace-box-1")
		machine := podBroker{t: t, base: "http://" + broker.Addr}
		graceSessionPod = machine.enrolMachine(graceBoxKey, graceCredential, "grace-box-1")
		granted := machine.ask(graceSessionPod, personSecret)
		if granted.State != "granted" || granted.GrantID == nil {
			t.Fatalf("the signed-in person's request for %s = %+v, want it granted at once: %s owns it and she signed in on this box", personSecret, granted, fleetPerson)
		}
		if got := machine.values(graceSessionPod, *granted.GrantID)[personSecret]; got != personSecretValue {
			t.Fatalf("the signed-in person read %s = %q, want %q", personSecret, got, personSecretValue)
		}
	})

	t.Run("that session is still refused another person's secret", func(t *testing.T) {
		machine := podBroker{t: t, base: "http://" + broker.Addr}
		asked := machine.ask(graceSessionPod, otherPersonSecret)
		if asked.State != "pending" || asked.GrantID != nil {
			t.Fatalf("%s's session asking for %s = %+v, want it pending with no grant: that secret is %s's, and a sign-in is one person's authority", fleetPerson, otherPersonSecret, asked, person)
		}
	})

	t.Run("the same person signs in on a second machine, under a box key of its own", func(t *testing.T) {
		graceSecondCredential = signIn(graceSecondBox, poolFleetAccount, "grace-box-2")
		if graceSecondCredential == graceCredential {
			t.Fatalf("both boxes hold the credential %s, want one each: a sign-in is keyed on the person, the machine and the box key", graceCredential)
		}
		machine := podBroker{t: t, base: "http://" + broker.Addr}
		graceSecondPod = machine.enrolMachine(graceSecondBoxKey, graceSecondCredential, "grace-box-2")
		granted := machine.ask(graceSecondPod, personSecret)
		if granted.State != "granted" || granted.GrantID == nil {
			t.Fatalf("the second box's request for %s = %+v, want it granted: the person is signed in there too", personSecret, granted)
		}
	})

	t.Run("revoking one sign-in ends its credential and its session, and leaves the other", func(t *testing.T) {
		plain := newPlainBroker(broker.Addr)
		status, body := plain.callAs(t, http.MethodGet, "/v1/person-signins?person="+url.QueryEscape(fleetPerson), apiToken, "", "")
		if status != http.StatusOK {
			t.Fatalf("GET /v1/person-signins = %d %v, want 200", status, body)
		}
		rows, _ := body["signins"].([]any)
		var target string
		for _, raw := range rows {
			row, _ := raw.(map[string]any)
			if row["machine"] == pinnedFleetAccount {
				target, _ = row["signin_id"].(string)
			}
		}
		if target == "" {
			t.Fatalf("the list %v carries no sign-in on %s", body, pinnedFleetAccount)
		}
		if status, body := plain.callAs(t, http.MethodPost, "/v1/person-signins/"+target+"/revoke", apiToken,
			"application/json", `{"person":"`+fleetPerson+`"}`); status != http.StatusOK || body["state"] != "revoked" {
			t.Fatalf("the revoke = %d %v, want 200 revoked", status, body)
		}
		machine := podBroker{t: t, base: "http://" + broker.Addr}
		if _, status, answer := machine.enrolSession(graceBoxKey, graceCredential, "grace-box-1-again"); status != http.StatusUnauthorized {
			t.Fatalf("the revoked sign-in's credential enrolled = %d %s, want 401: no launcher proof signed with that box key authenticates again", status, answer)
		}
		if status, answer := machine.askRaw(graceSessionPod, personSecret); status == http.StatusOK {
			t.Fatalf("the revoked sign-in's session read %s = %d %s, want it refused: the revoke ended every session that credential enrolled", personSecret, status, answer)
		}
		granted := machine.ask(graceSecondPod, personSecret)
		if granted.State != "granted" || granted.GrantID == nil {
			t.Fatalf("the person's second box asking for %s = %+v, want it granted: revoking one sign-in ends one", personSecret, granted)
		}
	})

	for _, refusal := range []struct {
		name   string
		form   url.Values
		status int
		code   string
		says   string
		proves string
	}{
		{
			name:   "an unlisted service account mints nothing",
			form:   machineForm(mintMachineToken(t, google, googleKey, strangerFleet, machineAudience, true, fleetCloudProject, fleetInstanceName), "example-unlisted"),
			status: http.StatusBadRequest, code: "invalid_request",
			says:   "no entry lists the Google account " + strangerFleet,
			proves: "a sound, correctly-audienced identity token of an account no VM service lists is refused, naming the account",
		},
		{
			name:   "an email the provider has not verified mints nothing",
			form:   machineForm(mintMachineToken(t, google, googleKey, pinnedFleetAccount, machineAudience, false, fleetCloudProject, fleetInstanceName), "example-unverified"),
			status: http.StatusBadRequest, code: "invalid_request",
			says:   "email_verified is not true",
			proves: "the broker checks email_verified itself, since a token for an address nobody verified proves no account",
		},
		{
			name:   "a machine with no Compute Engine claims against a pinned entry mints nothing",
			form:   machineForm(mintMachineToken(t, google, googleKey, pinnedFleetAccount, machineAudience, true, "", ""), "example-unpinned"),
			status: http.StatusBadRequest, code: "invalid_request",
			says:   "carrying no Compute Engine identity",
			proves: "an entry that pins a project and an instance ID refuses a token that says nothing about where it was minted",
		},
		{
			name:   "a machine of another Compute Engine project mints nothing",
			form:   machineForm(mintMachineToken(t, google, googleKey, pinnedFleetAccount, machineAudience, true, "other-project", fleetInstanceName), "example-other-project"),
			status: http.StatusBadRequest, code: "invalid_request",
			says:   "minted in the project other-project",
			proves: "the entry's project pin is compared with the token's own google.compute_engine claims",
		},
		{
			name:   "another instance with the same name mints nothing",
			form:   machineForm(mintMachineToken(t, google, googleKey, pinnedFleetAccount, machineAudience, true, fleetCloudProject, fleetInstanceName, otherFleetInstanceID), "example-other-id"),
			status: http.StatusBadRequest, code: "invalid_request",
			says:   "minted on instance ID " + otherFleetInstanceID,
			proves: "the broker compares the instance ID, not the instance name",
		},
		{
			name:   "a token minted for another audience mints nothing",
			form:   machineForm(mintMachineToken(t, google, googleKey, pinnedFleetAccount, enrolmentAudience, true, fleetCloudProject, fleetInstanceName), "example-wrong-audience"),
			status: http.StatusBadRequest, code: "invalid_request",
			says:   "not minted for " + machineAudience,
			proves: "the fleet's own token, minted for another audience of this broker, is refused naming the audience the machine grant accepts",
		},
		{
			name:   "a machine naming no session mints nothing",
			form:   machineForm(mintMachineToken(t, google, googleKey, pinnedFleetAccount, machineAudience, true, fleetCloudProject, fleetInstanceName), ""),
			status: http.StatusBadRequest, code: "invalid_request",
			says:   "is listed with no session of its own",
			proves: "a fleet whose entry fixes no session writes under a name its machine names, so a request naming none is refused",
		},
		{
			name:   "a machine's token presented as a pod's mints nothing",
			form:   exchangeForm(mintMachineToken(t, google, googleKey, pinnedFleetAccount, machineAudience, true, fleetCloudProject, fleetInstanceName), "example-as-a-pod"),
			status: http.StatusBadRequest, code: "invalid_request",
			proves: "each subject token type is checked against its own issuer, so a machine's token is not a pod's",
		},
	} {
		t.Run(refusal.name, func(t *testing.T) {
			status, body := live.exchange(t, refusal.form)
			description, _ := body["error_description"].(string)
			if status != refusal.status || body["error"] != refusal.code || body["access_token"] != nil {
				t.Fatalf("that exchange = %d %v %q, want %d %s and no access token: %s",
					status, body["error"], description, refusal.status, refusal.code, refusal.proves)
			}
			if refusal.says != "" && !strings.Contains(description, refusal.says) {
				t.Fatalf("the refusal reads %q, which does not carry %q: %s", description, refusal.says, refusal.proves)
			}
		})
	}
}

const (
	privateProject = "PRIV"
	publicProject  = "PUB"
	listedNowhere  = "alice@example.com"
	restricted     = "bob@example.com"
	privateOwner   = "carol@example.com"
	fullMember     = "erin@example.com"
)

func projectAccessStandIn(t *testing.T) *projectaccesstest.Server {
	t.Helper()
	return projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		privateProject: {Visibility: "private", Owner: privateOwner, Listed: []string{restricted}},
		publicProject:  {Visibility: "public", Owner: privateOwner},
	}, map[string]string{restricted: projectaccess.MemberRestricted, privateOwner: projectaccess.MemberFull, fullMember: projectaccess.MemberFull, listedNowhere: projectaccess.MemberFull})
}

func projectAccessEnv(t *testing.T, databaseURL string, cluster, github *oidctest.Issuer, server *projectaccesstest.Server) []string {
	t.Helper()
	tokenFile := filepath.Join(t.TempDir(), "dispatch-access-token")
	if err := os.WriteFile(tokenFile, []byte(server.Token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return append(exchangeEnv(t, databaseURL, cluster, github, longAccessSeconds),
		"BROKER_PROJECT_ACCESS_URL="+server.URL, "BROKER_PROJECT_ACCESS_TOKEN_FILE="+tokenFile)
}

func devBoxSession(t *testing.T, addr, apiToken, who, host string) (*liveBroker, string) {
	t.Helper()
	key := proofKey(t)
	live := newLiveBroker(addr, key)
	access, _ := live.machineLoginAs(t, key, apiToken, who, host)
	return live, access
}

func machineTrade(accessToken, session, projects string) url.Values {
	form := exchangeForm(accessToken, session)
	form.Set("subject_token_type", oauthwire.SubjectTokenTypeAccessToken)
	if projects != "" {
		form.Set(oauthwire.FormProjects, projects)
	}
	return form
}

func projectsOf(t *testing.T, answer map[string]any) []string {
	t.Helper()
	raw, present := answer["projects"]
	if !present {
		return nil
	}
	list, ok := raw.([]any)
	if !ok {
		t.Fatalf("the answer's projects are %#v, want a list", raw)
	}
	projects := make([]string, 0, len(list))
	for _, item := range list {
		key, ok := item.(string)
		if !ok {
			t.Fatalf("the answer's projects hold %#v, want strings", item)
		}
		projects = append(projects, key)
	}
	return projects
}

func TestATradeNamesOnlyProjectsItsPersonSees(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	cluster, github := oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	apiToken := accountToken(t, cluster, clusterKey, apiAccount)
	dispatch := projectAccessStandIn(t)
	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{
		Binary: binary,
		Env:    append(projectAccessEnv(t, databaseURL, cluster, github, dispatch), "BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL=50ms", giveUp),
	})
	broker.AwaitRecord(t, "project access check", map[string]any{"state": "on"})
	trade := func(t *testing.T, who, host, session, projects string) (*liveBroker, int, map[string]any) {
		t.Helper()
		live, access := devBoxSession(t, broker.Addr, apiToken, who, host)
		status, body := live.exchange(t, machineTrade(access, session, projects))
		return live, status, body
	}
	introspected := func(t *testing.T, live *liveBroker, body map[string]any, who string) map[string]any {
		t.Helper()
		token, _ := body["access_token"].(string)
		if token == "" {
			t.Fatalf("%s's trade was answered %v, want an access token", who, body)
		}
		status, answer := live.introspect(t, token, apiToken)
		if status != http.StatusOK || answer["active"] != true || answer["project_scope"] != oauthwire.ProjectScopePerson || answer["person"] != who {
			t.Fatalf("introspection of %s's token = %d %v, want a live token acting as %s", who, status, answer, who)
		}
		return answer
	}

	for _, c := range []struct{ project, who, host, session string }{
		{"a private one that its person sees", privateOwner, "example-host-carol-1", "carol-box-1"},
		{"one that its person does not see", listedNowhere, "example-host-alice-1", "alice-box-1"},
	} {
		t.Run("a machine login's trade naming a public project and "+c.project+" is answered a token for the public one alone", func(t *testing.T) {
			live, _, body := trade(t, c.who, c.host, c.session, privateProject+" "+publicProject)
			if got := projectsOf(t, introspected(t, live, body, c.who)); !slices.Equal(got, []string{publicProject}) {
				t.Fatalf("%s's token names the projects %v, want %s alone", c.who, got, publicProject)
			}
			asked, _ := body[oauthwire.ExtraIssuedProjects].([]any)
			if named := projectsOf(t, body); !slices.Equal(named, []string{publicProject}) || !slices.Equal(asked, []any{privateProject, publicProject}) {
				t.Fatalf("%s's trade was answered %v, want issued_projects [%s %s] beside projects [%s]", c.who, body, privateProject, publicProject, publicProject)
			}
		})
	}
	t.Run("a restricted member's trade naming none is refused", func(t *testing.T) {
		_, status, body := trade(t, restricted, "example-host-bob-1", "bob-box-1", "")
		description, _ := body["error_description"].(string)
		if status != http.StatusBadRequest || body["error"] != "invalid_request" || body["access_token"] != nil || !strings.Contains(description, restricted+" is a restricted member") {
			t.Fatalf("%s's trade naming no project = %d %v %q, want 400 invalid_request saying %s is a restricted member", restricted, status, body["error"], description, restricted)
		}
	})
	t.Run("a full member's trade naming none is answered with no project, as today", func(t *testing.T) {
		live, _, body := trade(t, privateOwner, "example-host-carol-2", "carol-box-2", "")
		if got := projectsOf(t, introspected(t, live, body, privateOwner)); got != nil {
			t.Fatalf("%s's token naming no project names %v, want none", privateOwner, got)
		}
	})
	t.Run("the same trade while Dispatch cannot be reached is refused, for the client to trade again", func(t *testing.T) {
		dispatch.SetDown(true)
		t.Cleanup(func() { dispatch.SetDown(false) })
		live, access := devBoxSession(t, broker.Addr, apiToken, fullMember, "example-host-erin-1")
		before := dispatch.Calls()
		type tradeAnswer struct {
			status int
			body   map[string]any
		}
		outage := testwait.Until(t, "the trade to ask the stand-in while Dispatch is down", func() (tradeAnswer, bool) {
			status, body := live.exchange(t, machineTrade(access, "erin-box-1", ""))
			return tradeAnswer{status, body}, dispatch.Calls() > before
		})
		description, _ := outage.body["error_description"].(string)
		if outage.status != http.StatusServiceUnavailable || outage.body["error"] != "temporarily_unavailable" || outage.body["access_token"] != nil ||
			!strings.Contains(description, "Dispatch could not be asked what kind of member") {
			t.Fatalf("%s's trade naming no project while Dispatch was down = %d %v %q, want 503 temporarily_unavailable saying Dispatch could not be asked what kind of member the approver is",
				fullMember, outage.status, outage.body["error"], description)
		}
		dispatch.SetDown(false)
		recovered := testwait.Until(t, "the trade to stop being refused 503 once Dispatch answers", func() (tradeAnswer, bool) {
			status, body := live.exchange(t, machineTrade(access, "erin-box-1", ""))
			return tradeAnswer{status, body}, status != http.StatusServiceUnavailable && status != http.StatusTooManyRequests
		})
		if got := projectsOf(t, introspected(t, live, recovered.body, fullMember)); got != nil {
			t.Fatalf("%s's token minted once Dispatch answers again names %v, want none", fullMember, got)
		}
	})
}

func TestTheProjectsClaimSurvivesTheStore(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	cluster, github, google := oidctest.New(t), oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	googleKey := google.PublishKey(t, "google-key")
	apiToken := accountToken(t, cluster, clusterKey, apiAccount)
	binary, giveUp := brokerGivingUp(t)
	env := append(projectAccessEnv(t, databaseURL, cluster, github, projectAccessStandIn(t)),
		"BROKER_GOOGLE_OIDC_ISSUER="+google.URL(),
		"BROKER_GOOGLE_OIDC_AUDIENCE="+machineAudience,
		"BROKER_VM_SERVICES="+pinnedFleetService+"="+pinnedFleetAccount,
		"BROKER_VM_UNIQUE_IDS="+pinnedFleetAccount+"="+pinnedFleetUniqueID,
		"BROKER_VM_PROJECTS="+pinnedFleetAccount+"="+fleetCloudProject,
		"BROKER_VM_INSTANCES="+pinnedFleetAccount+"="+fleetInstanceID,
		"BROKER_SIGNIN_DEVICE_AUDIENCE="+deviceAudience)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append(env, giveUp)})
	broker.Await(t, "project access check")
	const session = "carol-store-1"
	form := signInForm(mintPersonToken(t, google, googleKey, privateOwner, deviceAudience, true, signInDomain),
		mintMachineToken(t, google, googleKey, pinnedFleetAccount, machineAudience, true, fleetCloudProject, fleetInstanceName), session)
	form.Set(oauthwire.FormProjects, publicProject+" "+privateProject)
	live := newLiveBroker(broker.Addr, proofKey(t))
	status, body := live.exchange(t, form)
	token, _ := body["access_token"].(string)
	if status != http.StatusOK || token == "" {
		t.Fatalf("the trade for the session %s = %d %v, want an access token", session, status, body)
	}
	status, answer := live.introspect(t, token, apiToken)
	if got := projectsOf(t, answer); status != http.StatusOK || answer["active"] != true || !slices.Equal(got, []string{privateProject, publicProject}) {
		t.Fatalf("the token of the session %s introspects through the broker's store with projects %v (%d %v), want [%s %s]: the claim must come back from its row as the list the trade asked for",
			session, got, status, answer, privateProject, publicProject)
	}
}

func exchangeEnv(t *testing.T, databaseURL string, cluster, github *oidctest.Issuer, accessSeconds int, extraSecrets ...string) []string {
	t.Helper()
	memorySecretsFile := filepath.Join(t.TempDir(), "memory-secrets.json")
	rows := append([]string{
		fakeSecret("example/agent-secrets/person-secret", fleetPerson, personSecretValue),
		fakeSecret("example/agent-secrets/other-person-secret", person, otherPersonSecretValue),
		fakeSecret("example/agent-secrets/shared-secret", "shared", sharedSecretValue),
	}, extraSecrets...)
	if err := os.WriteFile(memorySecretsFile, []byte(`{"secrets": [`+strings.Join(rows, ",\n")+`]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{
		"BROKER_MACHINE_LOGIN_URL=" + testMachineLoginURL,
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + memorySecretsFile,
		"BROKER_K8S_OIDC_ISSUER=" + cluster.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + enrolmentAudience,
		"BROKER_EXCHANGE_K8S_AUDIENCE=" + exchangeAudience,
		"BROKER_EXCHANGE_ACCOUNTS=" + podAccount + "=" + project + "=" + person + " " + listedAccount + "=OTHER=mallory@example.com",
		"BROKER_EXCHANGE_READ_ACCOUNTS=" + readerAccount + "=" + readerService + "=" + readerSession,
		"BROKER_EXCHANGE_GITHUB_ISSUER=" + github.URL(),
		"BROKER_EXCHANGE_GITHUB_AUDIENCE=" + workflowAudience,
		"BROKER_EXCHANGE_WORKFLOWS=" + exchangeRepository + "=" + releaseWorkflow + "=refs/heads/main=" + project + "=" + person,
		"BROKER_API_ACCOUNTS=dispatch=" + apiAccount + " listener=" + listenerAccount,
		"BROKER_SERVICE_LOGINS=" + registrarService + "=" + registrarAccount,
		"BROKER_POD_REGISTRARS=" + registrarAccount + "=" + podAccount + " " + registrarAccount + "=" + listedAccount,
		"BROKER_ACCESS_TOKEN_SECONDS=" + strconv.Itoa(accessSeconds),
	}
}

func TestAPodsEntryNamingAPrivateProjectIsHeldToItsPerson(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		listed []string
		minted bool
	}{
		{name: "the entry's person sees PRIV", listed: []string{person}, minted: true},
		{name: "the entry's person does not see PRIV", listed: nil, minted: false},
	} {
		t.Run(c.name, func(t *testing.T) {
			databaseURL := storetest.URL(t)
			cluster, github := oidctest.New(t), oidctest.New(t)
			clusterKey := cluster.PublishKey(t, "cluster-key")
			github.PublishKey(t, "github-key")
			dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
				privateProject: {Visibility: "private", Owner: privateOwner, Listed: c.listed},
			}, map[string]string{person: projectaccess.MemberFull})
			env := append(projectAccessEnv(t, databaseURL, cluster, github, dispatch),
				"BROKER_EXCHANGE_ACCOUNTS="+podAccount+"="+privateProject+"="+person)
			binary, giveUp := brokerGivingUp(t)
			broker := startBroker(t, brokerOptions{Binary: binary, Env: append(env, giveUp)})
			broker.AwaitRecord(t, "project access check", map[string]any{"state": "on"})
			live := newLiveBroker(broker.Addr, proofKey(t))
			apiToken := accountToken(t, cluster, clusterKey, apiAccount)
			live.registered(t, mintPodToken(t, cluster, clusterKey, podAccount, enrolmentAudience, firstPodUID), heldSession,
				accountToken(t, cluster, clusterKey, registrarAccount))

			status, body := live.exchange(t, exchangeForm(mintPodToken(t, cluster, clusterKey, podAccount, exchangeAudience, firstPodUID), heldSession))
			if !c.minted {
				description, _ := body["error_description"].(string)
				t.Logf("the refusal: %d %v %s", status, body["error"], description)
				if status != http.StatusBadRequest || body["error"] != "invalid_request" || body["access_token"] != nil ||
					!strings.Contains(description, "its entry names the project "+privateProject+", which its person "+person+" cannot see") {
					t.Fatalf("the pod's trade = %d %v %q, want 400 invalid_request naming %s and %s", status, body["error"], description, privateProject, person)
				}
				return
			}
			token, _ := body["access_token"].(string)
			if status != http.StatusOK || token == "" {
				t.Fatalf("the pod's trade = %d %v, want an access token", status, body)
			}
			status, answer := live.introspect(t, token, apiToken)
			t.Logf("introspection of the pod's token: %d %v", status, answer)
			if got := projectsOf(t, answer); status != http.StatusOK || answer["active"] != true || answer["project_scope"] != oauthwire.ProjectScopeNamed ||
				answer["person"] != person || !slices.Equal(got, []string{privateProject}) {
				t.Fatalf("introspection = %d %v, want a live named token acting for %s naming exactly [%s]", status, answer, person, privateProject)
			}
		})
	}
}

func TestTheBinaryGrantsIssueCreateToTheNamedPodAcrossDynamicSessions(t *testing.T) {
	t.Parallel()
	const (
		controllerPod   = "example-project-controller"
		issuePod        = "example-project-issue-7"
		firstSession    = "ses_ctrl_live_1"
		replacementSess = "ses_ctrl_live_2"
		workerSession   = "ses_worker_live_1"
	)
	databaseURL := storetest.URL(t)
	cluster, github := oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")

	key := proofKey(t)
	jkt, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	apiToken := accountToken(t, cluster, clusterKey, apiAccount)
	registrarToken := accountToken(t, cluster, clusterKey, registrarAccount)

	env := append(exchangeEnv(t, databaseURL, cluster, github, longAccessSeconds),
		"BROKER_EXCHANGE_ACCOUNTS="+podAccount+"="+project+"="+person,
		"BROKER_EXCHANGE_ISSUE_CREATE_PODS="+podAccount+"="+controllerPod,
		"BROKER_POD_REGISTRARS="+registrarAccount+"="+podAccount,
	)
	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append(env, giveUp)})
	broker.AwaitRecord(t, "token exchange", map[string]any{"state": "on", "accounts": 1})
	live := newLiveBroker(broker.Addr, key)

	register := func(t *testing.T, name, uid, session, thumbprint string) {
		t.Helper()
		token := mintNamedPodToken(t, cluster, clusterKey, podAccount, enrolmentAudience, uid, name)
		status, answer := live.registerPodSession(t, token, session, thumbprint, registrarToken)
		gotThumbprint, _ := answer["thumbprint"].(string)
		if status != http.StatusOK || answer["session"] != session || gotThumbprint != thumbprint {
			t.Fatalf("registering %s answered %d %v, want 200 naming the session and thumbprint %q", session, status, answer, thumbprint)
		}
	}
	trade := func(t *testing.T, name, uid, session string) url.Values {
		t.Helper()
		return exchangeForm(mintNamedPodToken(t, cluster, clusterKey, podAccount, exchangeAudience, uid, name), session)
	}

	for _, step := range []struct {
		name, uid, session string
	}{
		{"initial controller session", "pod-uid-ctrl-1", firstSession},
		{"resumed controller session on second pod", "pod-uid-ctrl-2", firstSession},
		{"fresh-session replacement on third pod", "pod-uid-ctrl-3", replacementSess},
	} {
		t.Run(step.name, func(t *testing.T) {
			register(t, controllerPod, step.uid, step.session, jkt)
			answer := live.introspected(t, live.exchanged(t, trade(t, controllerPod, step.uid, step.session)), apiToken)
			want := oauthwire.Introspection{Active: true, ClientID: oauthwire.ExchangeClientID, Thumbprint: jkt, Session: step.session, Person: person,
				ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{project}, Scope: oauthwire.ScopeIssueCreate, ExpiresAt: answer.ExpiresAt, ValidFor: answer.ValidFor, Authority: answer.Authority}
			if !reflect.DeepEqual(answer, want) {
				t.Errorf("%s: introspection answered %+v, want %+v", step.name, answer, want)
			}
		})
	}

	t.Run("read narrowing drops issue-create", func(t *testing.T) {
		register(t, controllerPod, "pod-uid-ctrl-3", replacementSess, jkt)
		answer := live.introspected(t, live.exchanged(t, with(trade(t, controllerPod, "pod-uid-ctrl-3", replacementSess), "scope", oauthwire.ScopeRead)), apiToken)
		want := oauthwire.Introspection{Active: true, ClientID: oauthwire.ExchangeClientID, Thumbprint: jkt, Session: replacementSess, Person: person,
			ProjectScope: oauthwire.ProjectScopeReadNamed, Projects: []string{project}, Scope: oauthwire.ScopeRead, ExpiresAt: answer.ExpiresAt, ValidFor: answer.ValidFor, Authority: answer.Authority}
		if !reflect.DeepEqual(answer, want) {
			t.Errorf("read-narrowed introspection answered %+v, want %+v", answer, want)
		}
	})

	t.Run("another pod of the account receives no issue-create scope", func(t *testing.T) {
		register(t, issuePod, "pod-uid-worker-1", workerSession, jkt)
		answer := live.introspected(t, live.exchanged(t, trade(t, issuePod, "pod-uid-worker-1", workerSession)), apiToken)
		want := oauthwire.Introspection{Active: true, ClientID: oauthwire.ExchangeClientID, Thumbprint: jkt, Session: workerSession, Person: person,
			ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{project}, ExpiresAt: answer.ExpiresAt, ValidFor: answer.ValidFor, Authority: answer.Authority}
		if !reflect.DeepEqual(answer, want) {
			t.Errorf("issue pod introspection answered %+v, want %+v: no scope", answer, want)
		}
	})

	t.Run("named pod with an unbound registration receives no issue-create scope", func(t *testing.T) {
		const uid, session = "pod-uid-ctrl-unbound", "ses_ctrl_live_unbound"
		register(t, controllerPod, uid, session, "")
		answer := live.introspected(t, live.exchanged(t, trade(t, controllerPod, uid, session)), apiToken)
		want := oauthwire.Introspection{Active: true, ClientID: oauthwire.ExchangeClientID, Thumbprint: jkt, Session: session, Person: person,
			ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{project}, ExpiresAt: answer.ExpiresAt, ValidFor: answer.ValidFor, Authority: answer.Authority}
		if !reflect.DeepEqual(answer, want) {
			t.Errorf("unbound controller introspection answered %+v, want %+v: no scope", answer, want)
		}
	})
}

func googleExchangeEnv(t *testing.T, databaseURL string, cluster, github, google *oidctest.Issuer, accessSeconds int) []string {
	t.Helper()
	return append(exchangeEnv(t, databaseURL, cluster, github, accessSeconds,
		fakeSecret("example/agent-secrets/pinned-fleet-secret", pinnedFleetService, pinnedFleetSecretValue),
		fakeSecret("example/agent-secrets/pool-fleet-secret", poolFleetService, poolFleetSecretValue)),
		"BROKER_GOOGLE_OIDC_ISSUER="+google.URL(),
		"BROKER_GOOGLE_OIDC_AUDIENCE="+machineAudience,
		"BROKER_VM_SERVICES="+pinnedFleetService+"="+pinnedFleetAccount+" "+poolFleetService+"="+poolFleetAccount,
		"BROKER_VM_UNIQUE_IDS="+pinnedFleetAccount+"="+pinnedFleetUniqueID+" "+poolFleetAccount+"="+poolFleetUniqueID,
		"BROKER_VM_PROJECTS="+pinnedFleetAccount+"="+fleetCloudProject,
		"BROKER_VM_INSTANCES="+pinnedFleetAccount+"="+fleetInstanceID,
		"BROKER_VM_EXCHANGE_ACCOUNTS="+pinnedFleetAccount+"="+fleetProject+"="+fleetPerson,
		"BROKER_SIGNIN_DEVICE_AUDIENCE="+deviceAudience,
	)
}

func mintMachineToken(t *testing.T, google *oidctest.Issuer, key *oidctest.Key, account, audience string, verified any, cloudProject, instance string, instanceIDs ...string) string {
	t.Helper()
	return google.Mint(t, key, machineClaims(google, account, audience, verified, cloudProject, instance, instanceIDs...))
}

func machineClaims(google *oidctest.Issuer, account, audience string, verified any, cloudProject, instance string, instanceIDs ...string) map[string]any {
	claims := google.Claims(account, audience)
	switch account {
	case pinnedFleetAccount:
		claims["sub"] = pinnedFleetUniqueID
	case poolFleetAccount:
		claims["sub"] = poolFleetUniqueID
	case requesterBoxAccount:
		claims["sub"] = requesterBoxUniqueID
	}
	claims["email"] = account
	claims["email_verified"] = verified
	if instance != "" {
		id := fleetInstanceID
		if len(instanceIDs) != 0 {
			id = instanceIDs[0]
		}
		claims["google"] = map[string]any{"compute_engine": map[string]any{
			"project_id":    cloudProject,
			"zone":          "example-zone-a",
			"instance_name": instance,
			"instance_id":   id,
		}}
	}
	return claims
}

func machineForm(subjectToken, session string) url.Values {
	form := exchangeForm(subjectToken, session)
	form.Set("subject_token_type", oauthwire.SubjectTokenTypeGoogle)
	return form
}

func mintPodToken(t *testing.T, cluster *oidctest.Issuer, key *oidctest.Key, account, audience, uid string) string {
	t.Helper()
	claims := cluster.Claims(account, audience)
	if uid != "" {
		claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": uid}}
	}
	return cluster.Mint(t, key, claims)
}

func mintNamedPodToken(t *testing.T, cluster *oidctest.Issuer, key *oidctest.Key, account, audience, uid, name string) string {
	t.Helper()
	claims := cluster.Claims(account, audience)
	claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": uid, "name": name}}
	return cluster.Mint(t, key, claims)
}

func accountToken(t *testing.T, cluster *oidctest.Issuer, key *oidctest.Key, account string) string {
	t.Helper()
	claims := cluster.Claims(account, enrolmentAudience)
	claims["iat"] = time.Now().Add(-5 * time.Second).Unix()
	return cluster.Mint(t, key, claims)
}

func exchangeForm(subjectToken, session string) url.Values {
	return url.Values{
		"grant_type":         {exchangeGrantType},
		"client_id":          {oauthwire.ExchangeClientID},
		"subject_token":      {subjectToken},
		"subject_token_type": {oauthwire.SubjectTokenTypeKubernetes},
		"session":            {session},
	}
}

func with(form url.Values, name, value string) url.Values {
	changed := url.Values{}
	maps.Copy(changed, form)
	changed.Set(name, value)
	return changed
}

type liveBroker struct {
	base  string
	dpop  *http.Client
	plain *http.Client
}

func newPlainBroker(addr string) *liveBroker {
	return &liveBroker{base: "http://" + addr, plain: brokerHTTP}
}

func newLiveBroker(addr string, key *ecdsa.PrivateKey) *liveBroker {
	live := newPlainBroker(addr)
	live.dpop = &http.Client{Transport: cipherclient.NewDPoPTransport(key, brokerTransport)}
	return live
}

func (l *liveBroker) exchange(t *testing.T, form url.Values) (int, map[string]any) {
	t.Helper()
	return l.post(t, l.dpop, "/v1/oauth/token", form, "")
}

func (l *liveBroker) introspect(t *testing.T, token, bearer string) (int, map[string]any) {
	t.Helper()
	return l.post(t, l.plain, "/v1/oauth/introspect", url.Values{"token": {token}}, bearer)
}

func (l *liveBroker) introspected(t *testing.T, token, bearer string) oauthwire.Introspection {
	t.Helper()
	status, answer, body := l.scalarAnswer(t, token, bearer)
	if status != http.StatusOK {
		t.Fatalf("introspection by the listed API account = %d %v, want 200", status, body)
	}
	if answer.ExpiresAt <= time.Now().Unix() {
		t.Errorf("introspection answered exp %d, which is not in the future", answer.ExpiresAt)
	}
	return answer
}

func (l *liveBroker) registerPodSession(t *testing.T, podToken, session, thumbprint, bearer string) (int, map[string]any) {
	t.Helper()
	body := map[string]any{"pod_token": podToken, "session": session}
	if thumbprint != "" {
		body["thumbprint"] = thumbprint
	}
	return l.postJSON(t, "/v1/oauth/exchange/pod-sessions", body, bearer)
}

func (l *liveBroker) registered(t *testing.T, podToken, session, bearer string) {
	t.Helper()
	if status, body := l.registerPodSession(t, podToken, session, "", bearer); status != http.StatusOK || body["session"] != session {
		t.Fatalf("registering a pod for %s = %d %v, want 200 naming that session", session, status, body)
	}
}

type brokerCall struct {
	method      string
	path        string
	contentType string
	body        string
	bearer      string
	header      http.Header
	shown       string
}

func (l *liveBroker) send(t *testing.T, client *http.Client, call brokerCall) (int, []byte) {
	t.Helper()
	status, _, answer := l.sendWithHeader(t, client, call)
	return status, answer
}

func (l *liveBroker) sendWithHeader(t *testing.T, client *http.Client, call brokerCall) (int, http.Header, []byte) {
	t.Helper()
	ctx, cancel := callContext(t)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, call.method, l.base+call.path, strings.NewReader(call.body))
	if err != nil {
		t.Fatal(err)
	}
	for name, values := range call.header {
		request.Header[http.CanonicalHeaderKey(name)] = slices.Clone(values)
	}
	if call.contentType != "" {
		request.Header.Set("Content-Type", call.contentType)
	}
	if call.bearer != "" {
		request.Header.Set("Authorization", "Bearer "+call.bearer)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", call.method, call.path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		t.Fatal(err)
	}
	status := strconv.Itoa(response.StatusCode)
	if after := response.Header.Get("Retry-After"); after != "" {
		status += " (Retry-After: " + after + ")"
	}
	t.Logf("> %s %s %s\n< %s %s", call.method, call.path, call.shown, status, shownBody(answer))
	return response.StatusCode, response.Header, answer
}

func (l *liveBroker) post(t *testing.T, client *http.Client, path string, form url.Values, bearer string, header ...http.Header) (int, map[string]any) {
	t.Helper()
	call := formCall(path, form, bearer)
	if len(header) != 0 {
		call.header = header[0]
	}
	status, answer := l.send(t, client, call)
	var body map[string]any
	if err := json.Unmarshal(answer, &body); err != nil {
		t.Fatalf("POST %s answered %d %s, which is not JSON: %v", path, status, shownBody(answer), err)
	}
	return status, body
}

func formCall(path string, form url.Values, bearer string) brokerCall {
	return brokerCall{
		method: http.MethodPost, path: path, contentType: formContentType,
		body: form.Encode(), bearer: bearer, shown: shownForm(form),
	}
}

func (l *liveBroker) postJSON(t *testing.T, path string, fields map[string]any, bearer string, header ...http.Header) (int, map[string]any) {
	t.Helper()
	call := jsonCall(t, path, fields, bearer)
	if len(header) != 0 {
		call.header = header[0]
	}
	status, answer := l.send(t, l.plain, call)
	var body map[string]any
	if err := json.Unmarshal(answer, &body); err != nil {
		t.Fatalf("POST %s answered %d %s, which is not JSON: %v", path, status, shownBody(answer), err)
	}
	return status, body
}

func jsonCall(t *testing.T, path string, fields map[string]any, bearer string) brokerCall {
	t.Helper()
	encoded, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return brokerCall{
		method: http.MethodPost, path: path, contentType: "application/json",
		body: string(encoded), bearer: bearer, shown: shownBody(encoded),
	}
}

const formContentType = "application/x-www-form-urlencoded"

var credentialFields = map[string]bool{
	"subject_token": true, "actor_token": true, "token": true, "tokens": true, "pod_token": true,
	"access_token": true, "refresh_token": true, "id_token": true,
	"device_code": true, "user_code": true, "code": true, "code_verifier": true,
	"client_secret": true, "client_assertion": true, "assertion": true, "proxy_password": true,
}

func shownForm(form url.Values) string {
	shown := url.Values{}
	for name, values := range form {
		if credentialFields[name] {
			shown.Set(name, "<"+name+">")
			continue
		}
		shown[name] = values
	}
	return shown.Encode()
}

func shownBody(body []byte) string {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) == nil && decoder.Decode(new(any)) == io.EOF {
		switch value.(type) {
		case map[string]any, []any:
			var shown strings.Builder
			encoder := json.NewEncoder(&shown)
			encoder.SetEscapeHTML(false)
			if encoder.Encode(shownValue(value, true)) == nil {
				return strings.TrimSuffix(shown.String(), "\n")
			}
		}
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return fmt.Sprintf("(an empty body of %d bytes)", len(body))
	}
	return fmt.Sprintf("(a body of %d bytes that is not one JSON object or array)", len(body))
}

func shownValue(value any, top bool) any {
	switch value := value.(type) {
	case map[string]any:
		_, refusal := value["error"]
		shown := make(map[string]any, len(value))
		for name, field := range value {
			if credentialFields[name] && !(top && refusal && name == "code") {
				shown[name] = "<" + name + ">"
				continue
			}
			shown[name] = shownValue(field, false)
		}
		return shown
	case []any:
		shown := make([]any, len(value))
		for i, item := range value {
			shown[i] = shownValue(item, false)
		}
		return shown
	}
	return value
}

func TestTheTranscriptShowsNoCredential(t *testing.T) {
	t.Parallel()
	planted := func(name string) string { return "planted-" + name + "-value" }
	form, fields := url.Values{}, map[string]any{}
	for name := range credentialFields {
		form.Set(name, planted(name))
		fields[name] = planted(name)
	}
	flat, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	nested, err := json.Marshal(map[string]any{
		"token_type":      "DPoP",
		"approve_request": map[string]any{"state": oauthwire.ApproveRequestPending, "code": planted("code")},
		"grants":          []any{map[string]any{"refresh_token": planted("refresh_token")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, shown string }{
		{"a form holding every credential field", shownForm(form)},
		{"a JSON body holding every credential field", shownBody(flat)},
		{"an answer holding credentials below its top level", shownBody(nested)},
		{"a body that is not JSON", shownBody([]byte("device_code=" + planted("device_code")))},
		{"a body cut short", shownBody(flat[:len(flat)-1])},
		{"a body holding two JSON objects", shownBody(append(slices.Clip(flat), flat...))},
		{"a body holding a bare JSON string", shownBody([]byte(strconv.Quote(planted("token"))))},
	} {
		var shown []string
		for name := range credentialFields {
			if strings.Contains(c.shown, planted(name)) {
				shown = append(shown, name)
			}
		}
		slices.Sort(shown)
		if len(shown) != 0 {
			t.Errorf("the transcript of %s shows the planted value of %v", c.name, shown)
		}
	}
	if shown := shownBody([]byte(`{"error":"invalid_grant","code":"EXAMPLE_REFUSAL"}`)); !strings.Contains(shown, "EXAMPLE_REFUSAL") {
		t.Errorf("the transcript of a refusal = %s, want its code shown", shown)
	}
}
