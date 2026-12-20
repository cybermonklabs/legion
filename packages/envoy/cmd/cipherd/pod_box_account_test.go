// pod_box_account_test.go drives a role's box account through the compiled broker and the compiled
// agent-secrets, as a deployment serves it to the role's person pods: a google-service-account
// secret the role's roster group owns, served by a profile whose podNamespaces lists the role's
// namespace and whose proxy block binds Google's hosts, in a profiles file that declares no kinds.
package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/podperson/podpersontest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

const (
	// boxAccountSecret is the role's box account, and boxAccountEmail the Google service account
	// BROKER_SERVICE_ACCOUNT_SECRETS binds it to.
	boxAccountSecret = "BOX_ENGINEERING"
	boxAccountEmail  = "dev-box@example-project.iam.gserviceaccount.com"
	// boxAccountProfiles is the profiles file: the box account at agent tier, for engineering's
	// roster group, to engineering's pods alone, behind a proxy block on Google's hosts.
	boxAccountProfiles = `{"profiles": [{"name": "` + boxAccountSecret + `", "tier": "agent", "requesters": ["group:` + podPersonEngineering + `"],
  "podNamespaces": ["engineering"],
  "proxy": {"hosts": ["*.googleapis.com", "*.pkg.dev", "*.gke.goog", "tunnel.cloudproxy.app"], "headers": ["Authorization"]}}]}`
)

// startBoxAccountDirectory starts a Directory whose members.list answers, with the token every
// account's mint answers at fakeGoogle (requesterMintedToken), engineering's and research's roster
// groups each listing ada, so ada's pods of both namespaces act for her. It answers its URL.
func startBoxAccountDirectory(t *testing.T) string {
	t.Helper()
	directory := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+requesterMintedToken {
			http.Error(w, `{"error":{"code":401,"errors":[{"reason":"authError"}]}}`, http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/admin/directory/v1/groups/" + podPersonEngineering + "/members", "/admin/directory/v1/groups/" + podPersonResearch + "/members":
			_ = json.NewEncoder(w).Encode(map[string]any{"members": []map[string]string{{"email": personPodPerson, "type": "USER"}}})
		default:
			http.Error(w, `{"error":{"code":404,"errors":[{"reason":"notFound"}]}}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(directory.Close)
	return directory.URL
}

// TestARolesPodReachesGoogleAsItsBoxAccountThroughTheBinary drives the REAL compiled broker on a
// real Postgres and the REAL compiled agent-secrets as each pod runs it. Ada's pod of engineering,
// which the broker admits as hers by its owner label and engineering's roster, is granted the box
// account at once, with no approval; a command run under the grant holds the account's placeholder
// in its environment and no byte of the token the broker mints for it; and the broker's grant-log
// line names ada, the pod's UID and the secret. Ada's pod of research, which research's roster
// admits as hers too, is denied it, pod-namespace-not-listed.
//
// It skips when BROKER_TEST_DATABASE_URL is unset, as every Postgres-backed broker test does.
func TestARolesPodReachesGoogleAsItsBoxAccountThroughTheBinary(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	central := oidctest.New(t)
	centralKey := central.PublishKey(t, "central-cluster-key")
	owner := "group:" + podPersonEngineering
	secrets := &requesterStore{
		path: filepath.Join(t.TempDir(), "memory-secrets.json"),
		rows: []memory.Secret{requesterRow(boxAccountSecret, owner, policy.TierAgent, `{"service_account":"`+boxAccountEmail+`"}`, map[string]string{
			policy.TagType: policy.TypeGoogleServiceAccount, policy.TagRequesters: owner, policy.TagMaxGrant: "1h",
		})},
	}
	secrets.write(t)
	cli := buildAgentSecrets(t)
	google := startFakeGoogle(t)
	cluster := podpersontest.New()
	apiURL := cluster.Serve(t, requesterMintedToken)

	broker := startBroker(t, brokerOptions{Env: append(append([]string{
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + secrets.path,
		"BROKER_PROFILES_FILE=" + profilesFile(t, boxAccountProfiles),
		"BROKER_SERVICE_ACCOUNT_SECRETS=" + boxAccountSecret + "=" + boxAccountEmail,
		"BROKER_K8S_OIDC_ISSUER=" + podPersonCluster + "=" + central.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + personPodAudience,
		"BROKER_PERSON_ROSTER_GROUPS=engineering=" + podPersonEngineering + " research=" + podPersonResearch,
		"BROKER_PERSON_POD_ISSUER=" + podPersonCluster,
		"BROKER_PERSON_POD_API=" + apiURL,
		"BROKER_PERSON_POD_ACCOUNT=" + podPersonClusterReader,
		"BROKER_PERSON_DOMAIN=example.com",
		"BROKER_DIRECTORY_ACCOUNT=" + podPersonGroupReader,
		"BROKER_DIRECTORY_URL=" + startBoxAccountDirectory(t),
	}, airlockEnv(t)...), google.env()...)})
	base := "http://" + broker.Addr
	if refused := recordsWith(broker.Boot, policy.RefusedMessage, nil); len(refused) != 0 {
		t.Fatalf("the broker refused a secret at boot, %v; it must serve %s:\n%s", refused, boxAccountSecret, broker.Boot)
	}

	// enrol runs `agent-secrets enroll --pod` as ada's pod of namespace, with its projected token,
	// bound to the pod whose UID is runtimeID, which the cluster holds labelled for ada.
	enrol := func(namespace, runtimeID string) requesterSession {
		t.Helper()
		account := "system:serviceaccount:" + namespace + ":agent-session"
		claims := central.Claims(account, personPodAudience)
		claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"name": runtimeID, "uid": runtimeID}}
		token := central.Mint(t, centralKey, claims)
		cluster.AddPod(token, account, namespace, runtimeID, runtimeID, podpersontest.Owned("ada"), personPodAudience)
		tokenFile := filepath.Join(t.TempDir(), runtimeID+"-token")
		writeWhole(t, tokenFile, token)
		session := requesterSession{name: runtimeID, runtimeID: runtimeID, person: personPodPerson, keyDir: filepath.Join(t.TempDir(), runtimeID)}
		code, stdout, stderr := session.run(t, cli, base, "enroll", "--pod", "--pod-token-file", tokenFile, "--out", session.keyDir)
		session.enrollmentID = strings.TrimSpace(stdout)
		if code != 0 || session.enrollmentID == "" {
			t.Fatalf("agent-secrets enroll --pod as ada's %s pod exited %d, want 0 and the enrollment id\nstderr: %s", namespace, code, stderr)
		}
		return session
	}

	t.Log("--- ada's engineering pod is granted the box account at once")
	engineering := enrol("engineering", "ada-engineering-pod-uid")
	code, stdout, stderr := engineering.run(t, cli, base, "request", boxAccountSecret, "--ttl", "1h", "--reason", "read the project's logs")
	if state := cliField(t, stdout, "state"); code != 0 || state != "granted" {
		t.Fatalf("agent-secrets request %s as ada's engineering pod exited %d with state %q, want 0 and granted\nstdout: %s\nstderr: %s", boxAccountSecret, code, state, stdout, stderr)
	}
	line := broker.AwaitRecord(t, store.GrantLogMessage, map[string]any{"kind": "request.created", "state": "granted"})
	session, _ := line["session"].(map[string]any)
	if line["person"] != personPodPerson || session["runtime_id"] != engineering.runtimeID || !strings.Contains(asJSON(t, line["secrets"]), `"name":"`+boxAccountSecret+`"`) {
		t.Fatalf("the grant-log line = %v; want it to name %s, the pod %s and %s", line, personPodPerson, engineering.runtimeID, boxAccountSecret)
	}

	t.Log("--- a command under the grant holds the placeholder, never the token")
	code, stdout, stderr = engineering.run(t, cli, base, boxAccountSecret, "--ttl", "1h", "--reason", "read the project's logs", "--", "env")
	if code != 0 {
		t.Fatalf("agent-secrets %s -- env as ada's engineering pod exited %d\nstderr: %s", boxAccountSecret, code, stderr)
	}
	if !strings.Contains(stdout, boxAccountSecret+"=agent-secrets-placeholder-") {
		t.Fatalf("the command's environment holds no placeholder of %s:\n%s", boxAccountSecret, stdout)
	}
	if strings.Contains(stdout+stderr, requesterMintedToken) {
		t.Fatalf("the command's environment or output holds the box account's token:\n%s\n%s", stdout, stderr)
	}

	t.Log("--- ada's research pod is denied it")
	research := enrol("research", "ada-research-pod-uid")
	code, stdout, stderr = research.run(t, cli, base, "request", boxAccountSecret, "--ttl", "1h", "--reason", "read the project's logs")
	if code != cliExitDenied || !strings.Contains(stdout+stderr, policy.ReasonPodNamespaceNotListed) {
		t.Fatalf("agent-secrets request %s as ada's research pod exited %d, want %d naming %s\nstdout: %s\nstderr: %s",
			boxAccountSecret, code, cliExitDenied, policy.ReasonPodNamespaceNotListed, stdout, stderr)
	}
}

// asJSON is value as the JSON the broker's log line carried it in, for a test that reads a field
// of an object or a list.
func asJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal %v: %v", value, err)
	}
	return string(encoded)
}
