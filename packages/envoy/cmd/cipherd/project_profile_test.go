package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

func TestTheBrokerBinaryMintsAccountWideAndFixedProfiles(t *testing.T) {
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
	github.AnswerWith(proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{
		Installations: map[string]int64{"acme": 7},
		Repositories:  map[string][]string{"acme": {"gadgets", "other", "widgets"}},
	}).Answer)
	_, pemText := githubtest.Key(t)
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

	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: []string{
		giveUp,
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + store.path,
		"BROKER_PROFILES_FILE=" + profilesFile(t, policytest.PolicyStore(`{"profiles": [
			{"name": "GITHUB_TASK", "source": "TASK_APP", "github": {"accounts": ["acme"], "permissions": {"contents": "write", "metadata": "read"}}},
			{"name": "GITHUB_FIXED", "source": "TASK_APP", "github": {"accounts": ["acme"], "repositories": ["acme/widgets"], "permissions": {"contents": "write", "metadata": "read"}}}
		]}`, "TASK_APP")),
		"BROKER_AIRLOCK_TEST_GITHUB_API_BASE=" + github.URL(),
		gateOwnerTableEnv(t, map[string]string{"TASK_APP": ada}),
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
	if strings.Contains(broker.Boot, "profile:GITHUB_TASK") || strings.Contains(broker.Boot, "profile:GITHUB_FIXED") {
		t.Fatalf("the broker refused a GitHub profile at boot:\n%s", broker.Boot)
	}
	carol := machineLoginFor(t, newPlainBroker(broker.Addr), base, privateOwner, "carol-devbox", accountToken(t, issuer, clusterKey, apiAccount))
	// The conversion's own gate mints a metadata-only installation token for each account a
	// converted profile names, before any call below. Every count here is taken from after the
	// conversion committed, so the gate's mints are not read as a release's.
	broker.AwaitRecord(t, policy.PolicyConversionMessage, nil)
	converted := len(github.Requests())
	named := enrolProjectSession(t, cli, base, carol, privateOwner, "carol-devbox-task", "carol-task-1", privateProject)
	type tokenBody struct {
		Repositories []string          `json:"repositories"`
		Permissions  map[string]string `json:"permissions"`
	}
	tokenBodies := func() []tokenBody {
		var bodies []tokenBody
		for _, seen := range github.Requests()[converted:] {
			if seen.Method == http.MethodPost && strings.HasSuffix(seen.Path, "/access_tokens") {
				var body tokenBody
				if err := json.Unmarshal([]byte(seen.Body), &body); err != nil {
					t.Fatalf("decode the access_tokens body %q: %v", seen.Body, err)
				}
				bodies = append(bodies, body)
			}
		}
		return bodies
	}

	code, stdout, stderr := named.run(t, cli, base, "GITHUB_TASK", "--target", "acme/other", "--", "sh", "-c", `printf %s "$GITHUB_TASK"`)
	if code != 0 || !strings.Contains(stdout, `"installations"`) {
		t.Fatalf("agent-secrets GITHUB_TASK --target acme/other exited %d with %q, want 0 and the installations document\nstderr: %s", code, stdout, stderr)
	}
	wantPermissions := map[string]string{"contents": "write", "metadata": "read"}
	if bodies := tokenBodies(); len(bodies) != 1 || !slices.Equal(bodies[0].Repositories, []string{"other"}) || !maps.Equal(bodies[0].Permissions, wantPermissions) {
		t.Fatalf("GitHub token requests = %+v; want one for other with permissions %v", bodies, wantPermissions)
	}

	repositories.SetProjectsDown(true)
	code, stdout, stderr = named.run(t, cli, base, "GITHUB_TASK", "--", "sh", "-c", `printf %s "$GITHUB_TASK"`)
	if code != 0 || !strings.Contains(stdout, `"installations"`) {
		t.Fatalf("agent-secrets GITHUB_TASK with no target while the repositories route is down exited %d with %q, want 0 and the installations document\nstderr: %s", code, stdout, stderr)
	}
	if bodies := tokenBodies(); len(bodies) != 2 || bodies[1].Repositories != nil || !maps.Equal(bodies[1].Permissions, wantPermissions) {
		t.Fatalf("GitHub token requests = %+v; want the second to cover the whole installation with permissions %v", bodies, wantPermissions)
	}

	code, stdout, stderr = named.run(t, cli, base, "GITHUB_FIXED", "--target", "acme/other", "--", "sh", "-c", "echo ran")
	if code == 0 || strings.Contains(stdout, "ran") || !strings.Contains(stderr, "TARGET_REFUSED") || !strings.Contains(stderr, "acme/other") {
		t.Fatalf("agent-secrets GITHUB_FIXED --target acme/other exited %d with stdout %q, want TARGET_REFUSED and nothing run\nstderr: %s", code, stdout, stderr)
	}
	if bodies := tokenBodies(); len(bodies) != 2 {
		t.Fatalf("the refused fixed-profile target asked GitHub for a token: %+v", bodies)
	}
	code, stdout, stderr = named.run(t, cli, base, "GITHUB_FIXED", "--target", "acme/widgets", "--", "sh", "-c", `printf %s "$GITHUB_FIXED"`)
	if code != 0 || !strings.Contains(stdout, `"installations"`) {
		t.Fatalf("agent-secrets GITHUB_FIXED --target acme/widgets exited %d with %q, want 0 and the installations document\nstderr: %s", code, stdout, stderr)
	}
	if bodies := tokenBodies(); len(bodies) != 3 || !slices.Equal(bodies[2].Repositories, []string{"widgets"}) || !maps.Equal(bodies[2].Permissions, wantPermissions) {
		t.Fatalf("GitHub token requests = %+v; want the third for widgets with permissions %v", bodies, wantPermissions)
	}
	if calls := repositories.ProjectCalls(); calls != 0 {
		t.Fatalf("the repositories Dispatch was called %d times; want no profile requests", calls)
	}
}
