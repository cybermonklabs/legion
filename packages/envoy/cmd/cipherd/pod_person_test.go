package main

import (
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/podperson/podpersontest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

const (
	podPersonCluster       = "central"
	podPersonElsewhere     = "elsewhere"
	podPersonAccount       = "system:serviceaccount:engineering:agent-session"
	podPersonHumanSecret   = "ADA_HUMAN_TOKEN"
	podPersonEngineering   = "engineering@example.com"
	podPersonResearch      = "research@example.com"
	podPersonGroupSync     = "system:serviceaccount:cipher:workspace-groups"
	podPersonClusterReader = "pod-reader@example-project.iam.gserviceaccount.com"
	podPersonAPIAccount    = "system:serviceaccount:dispatch:api"
)

// tellGroups sends told, every group's members, to the broker as a sync does (PUT /v1/groups),
// with bearer, and answers the status and the body.
func tellGroups(t *testing.T, live *liveBroker, bearer string, told map[string][]string) (int, []byte) {
	t.Helper()
	call := jsonCall(t, "/v1/groups", map[string]any{"as_of": time.Now().UTC().Format(time.RFC3339Nano), "groups": told}, bearer)
	call.method = http.MethodPut
	return live.send(t, live.plain, call)
}

func TestAPersonsPodActsForItsOwnerWithNoEntry(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	central := oidctest.New(t)
	centralKey := central.PublishKey(t, "central-cluster-key")
	elsewhere := oidctest.New(t)
	elsewhereKey := elsewhere.PublishKey(t, "elsewhere-cluster-key")
	store := &requesterStore{
		path: filepath.Join(t.TempDir(), "memory-secrets.json"),
		rows: []memory.Secret{
			requesterRow(personPodSecret, personPodPerson, policy.TierAgent, personPodSecretValue, nil),
			requesterRow(podPersonHumanSecret, personPodPerson, policy.TierHuman, "ada-human-token-value", nil),
		},
	}
	store.write(t)
	cli := buildAgentSecrets(t)
	google := startFakeGoogle(t)
	cluster := podpersontest.New()
	apiURL := cluster.Serve(t, requesterMintedToken)

	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append([]string{
		giveUp,
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + store.path,
		"BROKER_K8S_OIDC_ISSUER=" + podPersonElsewhere + "=" + elsewhere.URL() + "," + podPersonCluster + "=" + central.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + personPodAudience,
		"BROKER_PERSON_ROSTER_GROUPS=engineering=" + podPersonEngineering + " research=" + podPersonResearch,
		"BROKER_PERSON_POD_ISSUER=" + podPersonCluster,
		"BROKER_PERSON_POD_API=" + apiURL,
		"BROKER_PERSON_POD_ACCOUNT=" + podPersonClusterReader,
		"BROKER_PERSON_DOMAIN=example.com",
		"BROKER_EXCHANGE_K8S_AUDIENCE=" + exchangeAudience,
		"BROKER_EXCHANGE_K8S_ISSUER=" + podPersonCluster,
		"BROKER_API_ACCOUNTS=dispatch=" + podPersonAPIAccount + "=" + podPersonCluster + " group-sync=" + podPersonGroupSync + "=" + podPersonCluster,
	}, google.env()...)})
	base := "http://" + broker.Addr
	if refused := recordsWith(broker.Boot, policy.RefusedMessage, nil); len(refused) != 0 {
		t.Fatalf("the broker refused a secret at boot, %v; it must serve ada's two secrets:\n%s", refused, broker.Boot)
	}

	t.Log("--- the sync tells the broker the roster groups' members; no other caller may")
	told := map[string][]string{podPersonEngineering: {personPodPerson}, podPersonResearch: {}}
	plain := newPlainBroker(broker.Addr)
	dispatchBearer := central.Mint(t, centralKey, central.Claims(podPersonAPIAccount, personPodAudience))
	for _, refused := range []struct {
		who, bearer string
		status      int
	}{
		{"no caller", "", http.StatusUnauthorized},
		{"dispatch, a listed caller without the power", dispatchBearer, http.StatusForbidden},
	} {
		if status, answer := tellGroups(t, plain, refused.bearer, told); status != refused.status {
			t.Fatalf("PUT /v1/groups as %s = %d %s, want %d", refused.who, status, answer, refused.status)
		}
	}
	syncBearer := central.Mint(t, centralKey, central.Claims(podPersonGroupSync, personPodAudience))
	if status, answer := tellGroups(t, plain, syncBearer, told); status != http.StatusOK {
		t.Fatalf("PUT /v1/groups as group-sync = %d %s, want 200", status, answer)
	}

	enrol := func(session requesterSession, issuer *oidctest.Issuer, key *oidctest.Key, account, podName string, labels map[string]string) (requesterSession, int, string) {
		t.Helper()
		claims := issuer.Claims(account, personPodAudience)
		claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"name": podName, "uid": session.runtimeID}}
		token := issuer.Mint(t, key, claims)
		if labels != nil {
			namespace := strings.Split(account, ":")[2]
			cluster.AddPod(token, account, namespace, podName, session.runtimeID, labels, personPodAudience)
		}
		tokenFile := filepath.Join(t.TempDir(), session.runtimeID+"-token")
		writeWhole(t, tokenFile, token)
		session.keyDir = filepath.Join(t.TempDir(), session.runtimeID)
		code, stdout, stderr := session.run(t, cli, base, "enroll", "--pod", "--pod-token-file", tokenFile, "--out", session.keyDir)
		session.enrollmentID = strings.TrimSpace(stdout)
		return session, code, stderr
	}

	t.Log("--- ada's pod: engineering's account, labelled ada, with a token of the cluster, enrols with no --service")
	adaPod, code, stderr := enrol(requesterSession{name: "ada-pod", runtimeID: "ada-pod-uid", person: personPodPerson}, central, centralKey, podPersonAccount, "ada-agent-0", podpersontest.Owned("ada"))
	if code != 0 || adaPod.enrollmentID == "" {
		t.Fatalf("agent-secrets enroll --pod as ada's pod exited %d, want 0 and the enrollment id on stdout\nstderr: %s", code, stderr)
	}
	code, stdout, stderr := adaPod.run(t, cli, base, "self")
	if operator := cliField(t, stdout, "operator"); code != 0 || operator != personPodPerson {
		t.Fatalf("agent-secrets self as ada's pod exited %d with operator %q, want 0 and %s: the pod's owner label names ada\nstderr: %s", code, operator, personPodPerson, stderr)
	}
	if reviews, reads := cluster.Calls(); reviews < 2 || reads < 2 {
		t.Fatalf("the cluster answered %d TokenReviews and %d pod reads, want at least two of each: the login and the enrolment each ask it", reviews, reads)
	}
	wantMint := "/v1/projects/-/serviceAccounts/" + podPersonClusterReader + ":generateAccessToken"
	if !slices.Contains(google.mints(), wantMint) {
		t.Fatalf("the broker minted at %v, want %s among them", google.mints(), wantMint)
	}
	wantScopes := []string{"https://www.googleapis.com/auth/cloud-platform", "https://www.googleapis.com/auth/userinfo.email"}
	for _, mint := range google.mintRequests() {
		if mint.path == wantMint && !slices.Equal(mint.scopes, wantScopes) {
			t.Fatalf("the cluster account's mint asked for scopes %v, want exactly %v", mint.scopes, wantScopes)
		}
	}

	t.Log("--- ada's pod is granted ada's agent-tier secret at once")
	code, stdout, stderr = adaPod.run(t, cli, base, "request", personPodSecret, "--reason", "test")
	if state := cliField(t, stdout, "state"); code != 0 || state != "granted" {
		t.Fatalf("agent-secrets request %s as ada's pod exited %d with state %q, want 0 and granted: the pod acts as ada, and ada's own agent-tier secret needs no approval\nstdout: %s\nstderr: %s",
			personPodSecret, code, state, stdout, stderr)
	}

	t.Log("--- ada's pod waits for ada's approval of ada's human-tier secret")
	code, stdout, stderr = adaPod.run(t, cli, base, "request", podPersonHumanSecret, "--reason", "test")
	if state := cliField(t, stdout, "state"); code != cliExitPending || state != "pending" {
		t.Fatalf("agent-secrets request %s as ada's pod exited %d with state %q, want %d and pending: a human-tier secret waits for its person\nstdout: %s\nstderr: %s",
			podPersonHumanSecret, code, state, cliExitPending, stdout, stderr)
	}
	if want := "waiting for " + personPodPerson + " to approve it"; !strings.Contains(stdout, want) {
		t.Fatalf("ada's pending request does not wait on %s; want %q in:\n%s", personPodPerson, want, stdout)
	}

	t.Log("--- ada's pod trades its projected token for a Dispatch token that acts as ada")
	live := newLiveBroker(broker.Addr, proofKey(t))
	tradeClaims := central.Claims(podPersonAccount, exchangeAudience)
	tradeClaims["kubernetes.io"] = map[string]any{"pod": map[string]any{"name": "ada-agent-0", "uid": adaPod.runtimeID}}
	tradeToken := central.Mint(t, centralKey, tradeClaims)
	cluster.AddPod(tradeToken, podPersonAccount, "engineering", "ada-agent-0", adaPod.runtimeID, podpersontest.Owned("ada"), exchangeAudience)
	status, traded := live.post(t, live.dpop, "/v1/oauth/token", exchangeForm(tradeToken, "ada-pod-session"), "")
	access, _ := traded["access_token"].(string)
	if status != http.StatusOK || access == "" {
		t.Fatalf("ada's pod traded its projected token = %d %v, want 200 and an access token", status, traded)
	}
	apiClaims := central.Claims(podPersonAPIAccount, personPodAudience)
	answer := live.introspected(t, access, central.Mint(t, centralKey, apiClaims))
	if answer.Person != personPodPerson || answer.ProjectScope != oauthwire.ProjectScopePerson || !answer.PersonPod || answer.Session != "ada-pod-session" {
		t.Fatalf("ada's pod's Dispatch token introspects as %+v, want person %s, the person scope, the person-pod mark and the session it traded under",
			answer, personPodPerson)
	}

	for _, refused := range []struct {
		name, account, runtimeID, code string
		issuer                         *oidctest.Issuer
		key                            *oidctest.Key
		labels                         map[string]string
	}{
		{"engineering's account with a token of the other cluster", podPersonAccount, "other-cluster-uid", "ACCOUNT_NOT_LISTED", elsewhere, elsewhereKey, podpersontest.Owned("ada")},
		{"an account of a namespace no roster names", "system:serviceaccount:legion:agent-session", "other-namespace-uid", "ACCOUNT_NOT_LISTED", central, centralKey, podpersontest.Owned("ada")},
		{"another account of engineering", "system:serviceaccount:engineering:fans", "other-account-uid", "ACCOUNT_NOT_LISTED", central, centralKey, podpersontest.Owned("ada")},
		{"a pod labelled bob, whom no roster lists", podPersonAccount, "bob-pod-uid", "PERSON_NOT_ENTITLED", central, centralKey, podpersontest.Owned("bob")},
		{"an unlabelled pod", podPersonAccount, "unlabelled-pod-uid", "POD_UNOWNED", central, centralKey, map[string]string{"app": "agent"}},
		{"a pod the cluster no longer holds", podPersonAccount, "gone-pod-uid", "TOKEN_INVALID", central, centralKey, nil},
	} {
		t.Log("--- the negative control: " + refused.name)
		pod, code, stderr := enrol(requesterSession{name: refused.runtimeID, runtimeID: refused.runtimeID, service: "no service"}, refused.issuer, refused.key, refused.account, refused.runtimeID, refused.labels)
		if code == 0 || pod.enrollmentID != "" || !strings.Contains(stderr, refused.code) {
			t.Fatalf("agent-secrets enroll --pod as %s exited %d with enrollment %q, want a refusal %s\nstderr: %s",
				refused.name, code, pod.enrollmentID, refused.code, stderr)
		}
	}
}
