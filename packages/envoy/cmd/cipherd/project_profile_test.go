// project_profile_test.go drives a GitHub profile in the project form (policy.RepositoriesProject)
// through the two real binaries: the broker this package builds, its repositories reader pointed
// by BROKER_PROJECT_REPOSITORIES_URL at one Dispatch stand-in and its project access at another,
// and the agent-secrets client, asking with --target as a session naming PRIV.
package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

// TestTheBrokerBinaryHoldsAProjectProfileToItsProjectsRepositories: a session naming PRIV asks
// for GITHUB_TASK, a profile in the project form of a shared agent-tier App, with --target. The
// repositories Dispatch at BROKER_PROJECT_REPOSITORIES_URL answers PRIV's issues resolve to
// acme/gadgets and acme/widgets; the project-access Dispatch at BROKER_PROJECT_ACCESS_URL answers
// none, so a broker that read the list there would refuse the first row. A target of the two is
// released, and the token the broker asks GitHub for names exactly those two; a target of
// acme/other is refused TARGET_REFUSED with nothing run and nothing asked of GitHub; and while
// the repositories Dispatch cannot answer, the same ask is refused PROJECT_ACCESS_UNAVAILABLE.
func TestTheBrokerBinaryHoldsAProjectProfileToItsProjectsRepositories(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	issuer := oidctest.New(t)
	clusterKey := issuer.PublishKey(t, "cluster-key")
	ciphertest.SignIn(issuer, issuer.PublishKey(t, "signin-key"))
	access := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		privateProject: {Visibility: "private", Owner: privateOwner},
	}, map[string]string{privateOwner: projectaccess.MemberFull})
	repositories := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		privateProject: {Visibility: "private", Owner: privateOwner, Resolved: []string{"acme/gadgets", "acme/widgets"}},
	}, nil)
	dir := t.TempDir()
	accessToken, repositoriesToken := filepath.Join(dir, "access-token"), filepath.Join(dir, "repositories-token")
	for path, body := range map[string]string{accessToken: access.Token + "\n", repositoriesToken: repositories.Token + "\n"} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	github, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(github.Close)
	github.AnswerWith(proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{Installations: map[string]int64{"acme": 7}}).Answer)
	_, pemText := githubapptest.Key(t)
	appValue, err := json.Marshal(map[string]string{"app_id": "123456", "private_key": pemText})
	if err != nil {
		t.Fatal(err)
	}
	store := &requesterStore{path: filepath.Join(dir, "memory-secrets.json"), rows: []memory.Secret{
		requesterRow("TASK_APP", policy.OwnerShared, policy.TierAgent, string(appValue), map[string]string{
			policy.TagType: policy.TypeGitHubApp, policy.TagGitHubOwners: "acme",
		}),
	}}
	store.write(t)
	cli := buildAgentSecrets(t)

	broker := startBroker(t, brokerOptions{Env: []string{
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + store.path,
		"BROKER_PROFILES_FILE=" + profilesFile(t, `{"profiles": [{"name": "GITHUB_TASK", "source": "TASK_APP", "github": {"accounts": ["acme"], "repositories": "project", "permissions": {"contents": "write", "metadata": "read"}}}]}`),
		"BROKER_AIRLOCK_TEST_GITHUB_API_BASE=" + github.URL(),
		"BROKER_MACHINE_LOGIN_URL=" + testMachineLoginURL,
		"BROKER_K8S_OIDC_ISSUER=" + issuer.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + enrolmentAudience,
		"BROKER_SIGNIN_ISSUER=" + issuer.URL(),
		"BROKER_SIGNIN_CLIENT_ID=" + ciphertest.SignInClientID,
		"BROKER_SIGNIN_CLIENT_SECRET_FILE=" + signInClientSecretFile(t),
		"BROKER_SIGNIN_DOMAIN=" + ciphertest.SignInDomain,
		"BROKER_API_ACCOUNTS=" + dispatchCaller + "=" + apiAccount,
		"BROKER_PROJECT_ACCESS_URL=" + access.URL,
		"BROKER_PROJECT_ACCESS_TOKEN_FILE=" + accessToken,
		"BROKER_PROJECT_REPOSITORIES_URL=" + repositories.URL,
		"BROKER_PROJECT_REPOSITORIES_TOKEN_FILE=" + repositoriesToken,
	}})
	base := "http://" + broker.Addr
	requireHealthy(t, broker.Addr)
	if strings.Contains(broker.Boot, "profile:GITHUB_TASK") {
		t.Fatalf("the broker refused GITHUB_TASK at boot:\n%s", broker.Boot)
	}
	carol := machineLoginFor(t, newPlainBroker(broker.Addr), base, privateOwner, "carol-devbox", accountToken(t, issuer, clusterKey, apiAccount))
	named := enrolProjectSession(t, cli, base, carol, privateOwner, "carol-devbox-task", "carol-task-1", privateProject)
	tokenBodies := func() [][]string {
		var bodies [][]string
		for _, seen := range github.Requests() {
			if seen.Method == http.MethodPost && strings.HasSuffix(seen.Path, "/access_tokens") {
				var body struct {
					Repositories []string `json:"repositories"`
				}
				if err := json.Unmarshal([]byte(seen.Body), &body); err != nil {
					t.Fatalf("decode the access_tokens body %q: %v", seen.Body, err)
				}
				bodies = append(bodies, body.Repositories)
			}
		}
		return bodies
	}

	code, stdout, stderr := named.run(t, cli, base, "GITHUB_TASK", "--target", "acme/widgets", "--target", "acme/gadgets", "--", "sh", "-c", `printf %s "$GITHUB_TASK"`)
	if code != 0 || !strings.Contains(stdout, `"installations"`) {
		t.Fatalf("agent-secrets GITHUB_TASK --target acme/widgets --target acme/gadgets exited %d with %q, want 0 and the installations document\nstderr: %s", code, stdout, stderr)
	}
	if bodies := tokenBodies(); len(bodies) != 1 || !slices.Equal(bodies[0], []string{"gadgets", "widgets"}) {
		t.Fatalf("the broker asked GitHub for tokens of %v; want one, of gadgets and widgets", bodies)
	}

	code, stdout, stderr = named.run(t, cli, base, "GITHUB_TASK", "--target", "acme/other", "--", "sh", "-c", "echo ran")
	if code == 0 || strings.Contains(stdout, "ran") || !strings.Contains(stderr, "TARGET_REFUSED") || !strings.Contains(stderr, "acme/other") {
		t.Fatalf("agent-secrets GITHUB_TASK --target acme/other exited %d with stdout %q, want a failure naming TARGET_REFUSED and acme/other, and nothing run\nstderr: %s", code, stdout, stderr)
	}
	if bodies := tokenBodies(); len(bodies) != 1 {
		t.Fatalf("the refused target asked GitHub for tokens: %v; want the one of the first row alone", bodies)
	}

	repositories.SetProjectsDown(true)
	code, stdout, stderr = named.run(t, cli, base, "GITHUB_TASK", "--target", "acme/widgets", "--", "sh", "-c", "echo ran")
	if code == 0 || strings.Contains(stdout, "ran") || !strings.Contains(stderr, "PROJECT_ACCESS_UNAVAILABLE") {
		t.Fatalf("agent-secrets GITHUB_TASK --target acme/widgets while the repositories Dispatch is down exited %d with stdout %q, want a failure naming PROJECT_ACCESS_UNAVAILABLE and nothing run\nstderr: %s", code, stdout, stderr)
	}
}
