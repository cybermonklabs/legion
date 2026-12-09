// cmd/cipherd/judge_target_test.go
//
// A judged grant reaches only the target its request names (R12), as the broker and the model
// judge ship: the compiled cipherd and the compiled cipher-judge, over HTTP alone. A pod asks for a
// judge key with a signed target; cipherd holds the request for the judge; cipher-judge serve reads
// it, asks a model stand that grants, and posts its verdict; the pod releases the grant and calls
// through the airlock proxy, or with the token the release minted, a stand of the service the
// target is on, whose receipts say which resource each call reached. Every stand is
// proxyrulestest's, the ones cmd/dev-proxy-stands serves the local stack.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/judge/judgeconfig"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The accounts and the service of this test's pods: the service's token login enrols each pod,
// and each pod's request is one of that service's, which a person decides for a human-tier key.
// An operator's entry (BROKER_EXCHANGE_ACCOUNTS) maps the pods' account to targetProject, the
// project of the issue every request's reason names, as a deployment maps a project's pods, so
// the judge's issue check (R10) puts each request to the model.
const (
	targetPodAudience   = "example-broker-pod"
	targetService       = "example-target-service"
	targetLoginAccount  = "system:serviceaccount:example-system:example-target-login"
	targetPodAccount    = "system:serviceaccount:example:example-target-worker"
	targetProject       = "ACME"
	targetPodPerson     = "ada@example.com"
	targetJudgeModel    = "the-stand-in-judge-model"
	targetModelAudience = "https://model.example"
)

// The judge keys each carry judge tier, an explicit cap, guidance and their target kind:
// O_APP_STATUSES, a github-app profile
// of O_APP whose token writes commit statuses; O_LOGIN, a stored GitHub login of the account o
// behind the airlock; GC_TOKEN, a stored Google token; AZ_LOGIN, an azure-login secret whose
// federated token the airlock exchanges; and TS_TOKEN, a stored Tailscale token.
const (
	targetAppProfile   = "O_APP_STATUSES"
	targetAppSource    = "O_APP"
	targetLogin        = "O_LOGIN"
	targetGoogle       = "GC_TOKEN"
	targetAzure        = "AZ_LOGIN"
	targetTailscale    = "TS_TOKEN"
	targetCandidate    = "CANDIDATE_LOGIN"
	targetJudgeSeconds = 900
	targetGuidance     = "grant a write or a read the issue's plan names, on the one target the request names"
	// targetReason is every request's reason: it names the issue the Dispatch stand holds, an
	// open issue of targetProject, which the judge reads and a grant's reason must name
	// (judge.Model.Ask).
	targetReason = "ACME-7: write the commit status and read the resources the plan names on the target"
	// targetLifetime is what every request signs: within the judge tag and the judge's 15 minutes.
	targetLifetime = 600
)

// The values behind the airlock, and the stands' own: the stored GitHub login the GitHub stand
// takes on each repository of o (GitHubOptions.Logins), the Google and Tailscale tokens, the
// tenant and application of the azure-login secret, the subscription its target's group is in,
// and the access token the Microsoft stand answers an exchange with.
const (
	targetLoginValue        = "the-stored-login-of-o"
	targetGoogleValue       = "the-stored-google-token"
	targetTailscaleValue    = "the-stored-tailscale-token"
	targetAzureTenant       = "the-stand-in-tenant"
	targetAzureClient       = "the-stand-in-application"
	targetAzureSubscription = "00000000-0000-4000-8000-000000000001"
	targetAzureAccess       = "the-stand-in-azure-access-token"
)

// The locations a request signs for each target of the rows (record.TargetLocations' forms).
const (
	targetRepoA      = "https://github.com/o/a"
	targetRepoB      = "https://github.com/o/b"
	targetAccount    = "https://github.com/o"
	targetGroupA     = "https://management.azure.com/subscriptions/" + targetAzureSubscription + "/resourceGroups/rg-a"
	targetProjectA   = "https://cloudresourcemanager.googleapis.com/projects/p-a"
	targetDeviceA    = "https://api.tailscale.com/api/v2/device/d-a"
	targetStatusPath = "/statuses/" + proxyrulestest.GitHubCommitSHA
)

// targetRig is one compiled cipherd beside one compiled cipher-judge serve, on a database of its
// own, with the stands of every service a target of the rows is on: GitHub, reached as the
// minter's plain host (githubMint) and as api.github.com behind the airlock (githubAPI), Google's
// Compute Engine and BigQuery, Microsoft's token authority with the Azure Resource Manager, and
// Tailscale; and the three the judge calls, the model, Dispatch and the metadata server. grants is
// each judged grant a row has released, by name and target, so a row that reads another row's
// grant runs alone too.
type targetRig struct {
	broker      *brokerProcess
	proxyAddr   string
	conn        *pgx.Conn
	api         podBroker
	launcher    launcher
	pods        int
	front       *front
	issuer      *oidctest.Issuer
	tokenFile   string
	settings    []string
	judgeStart  judgeStart
	reviewToken string

	github       *proxyrulestest.GitHubStand
	githubMint   *proxyrulestest.Service
	githubAPI    *proxyrulestest.Service
	google       *proxyrulestest.GoogleAPIStand
	googleAPI    *proxyrulestest.Service
	microsoft    *proxyrulestest.MicrosoftStand
	azure        *proxyrulestest.AzureResourceStand
	azureAPI     *proxyrulestest.Service
	tailscale    *proxyrulestest.TailscaleStand
	tailscaleAPI *proxyrulestest.Service
	model        *proxyrulestest.Service
	modelStand   *proxyrulestest.ModelStand
	// federated is the broker's own federated token, the one an azure-login release stands for.
	federated string

	grants map[string]targetRelease
}

// targetRelease is one released judged grant: its id, its values, and the airlock half of its
// release.
type targetRelease struct {
	grant   string
	values  map[string]string
	airlock *oauthwire.AirlockRelease
}

// standService starts one stand-in service and closes it when t ends.
func standService(t *testing.T, o proxyrulestest.ServiceOptions, answer proxyrulestest.Answer) *proxyrulestest.Service {
	t.Helper()
	service, err := proxyrulestest.NewService(o)
	if err != nil {
		t.Fatalf("start the stand-in at %s: %v", o.Addr, err)
	}
	t.Cleanup(service.Close)
	service.AnswerWith(answer)
	return service
}

// newTargetRig starts the stands, the broker and the judge. Each stand the airlock reaches is on a
// loopback address of its own, as BROKER_AIRLOCK_TEST_RESOLVE takes one port for each address, and
// under one authority, the one BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE trusts; the three the judge
// calls and the minter's GitHub are plain, as cmd/dev-proxy-stands serves them.
func newTargetRig(t *testing.T, envOverrides ...string) *targetRig {
	t.Helper()
	r := &targetRig{grants: map[string]targetRelease{}}
	authority, err := proxyrulestest.NewAuthority("judged target stand-in authority")
	if err != nil {
		t.Fatal(err)
	}
	behind := func(addr string, hosts ...string) proxyrulestest.ServiceOptions {
		return proxyrulestest.ServiceOptions{Addr: addr, Hosts: hosts, Authority: authority}
	}
	r.github = proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{
		Installations: map[string]int64{"o": 7},
		Repositories:  map[string][]string{"o": {"a", "b"}},
		// The installation admits the commit status write on every repository of o, as the
		// profile does, so a token the release did not cut to its target would write on o/b.
		Permissions: map[string]map[string]string{"o": {"statuses": "write", "metadata": "read"}},
		Logins:      map[string]string{targetLoginValue: "o"},
	})
	r.githubMint = standService(t, proxyrulestest.ServiceOptions{Plain: true}, r.github.Answer)
	r.githubAPI = standService(t, behind("127.0.0.2:0", "api.github.com"), r.github.Answer)
	r.google = proxyrulestest.NewGoogleAPIStand()
	r.googleAPI = standService(t, behind("127.0.0.3:0", "compute.googleapis.com", "bigquery.googleapis.com"), r.google.Answer)
	r.microsoft = proxyrulestest.NewMicrosoftStand(proxyrulestest.MicrosoftOptions{Tokens: []string{targetAzureAccess}})
	r.azure = proxyrulestest.NewAzureResourceStand(proxyrulestest.AzureResourceOptions{Subscription: targetAzureSubscription, Tenant: targetAzureTenant})
	r.azureAPI = standService(t, behind("127.0.0.4:0", "login.microsoftonline.com", "management.azure.com"),
		proxyrulestest.Answers(r.microsoft.Answer, r.azure.Answer))
	r.tailscale = proxyrulestest.NewTailscaleStand()
	r.tailscaleAPI = standService(t, behind("127.0.0.5:0", "api.tailscale.com"), r.tailscale.Answer)
	r.modelStand = proxyrulestest.NewModelStand(proxyrulestest.ModelOptions{Answer: proxyrulestest.ModelAnswer{Verdict: "grant"}})
	r.model = standService(t, proxyrulestest.ServiceOptions{Plain: true}, r.modelStand.Answer)
	dispatch := standService(t, proxyrulestest.ServiceOptions{Plain: true}, proxyrulestest.NewDispatchStand(proxyrulestest.DispatchOptions{
		Issues: []proxyrulestest.DispatchIssue{{
			Key: "ACME-7", Project: targetProject, Title: "Report the build on each target", Status: "in_progress",
			Spec: "## Summary\n\nWrite the build's commit status on the repository and read the resources it ran on.",
			Plan: "## Plan\n\n1. Write the commit status.\n2. Read the group, the project and the device the build ran on.",
		}},
	}).Answer)
	metadata := standService(t, proxyrulestest.ServiceOptions{Plain: true}, proxyrulestest.NewMetadataStand(proxyrulestest.MetadataOptions{}).Answer)

	routed := map[string]*proxyrulestest.Service{
		"api.github.com": r.githubAPI, "compute.googleapis.com": r.googleAPI, "bigquery.googleapis.com": r.googleAPI,
		"login.microsoftonline.com": r.azureAPI, "management.azure.com": r.azureAPI, "api.tailscale.com": r.tailscaleAPI,
	}
	var resolve, dialAllow []string
	for _, host := range slices.Sorted(maps.Keys(routed)) {
		resolve = append(resolve, host+"="+routed[host].Addr())
		dialAllow = append(dialAllow, host+":443")
	}

	r.federated = federatedToken(t)
	issuer := oidctest.New(t)
	podKey := issuer.PublishKey(t, "pod-key")
	ciphertest.SignIn(issuer, issuer.PublishKey(t, "signin-key"))
	r.front, r.issuer = newFront(t), issuer
	r.tokenFile = writeTempFile(t, "azure-identity-token", []byte(r.federated))
	databaseURL := storetest.URL(t)
	env := append(airlockEnv(t),
		"BROKER_DATABASE_URL="+databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL="+r.front.URL,
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE="+targetSecretsFile(t),
		"BROKER_PROFILES_FILE="+profilesFile(t, targetProfiles),
		"BROKER_K8S_OIDC_ISSUER="+issuer.URL(),
		"BROKER_K8S_OIDC_AUDIENCE="+targetPodAudience,
		"BROKER_SERVICE_LOGINS="+targetService+"="+targetLoginAccount,
		"BROKER_SERVICES="+targetService+"="+targetPodAccount,
		// The operator's entry that maps the pods' account to targetProject, and the audience its
		// pods' tokens would present to the exchange, which the entry needs; no pod exchanges here.
		"BROKER_EXCHANGE_ACCOUNTS="+targetPodAccount+"="+targetProject+"="+targetPodPerson,
		"BROKER_EXCHANGE_K8S_AUDIENCE=example-broker-exchange",
		// The caller judge, cipher-judge's account: the broker holds each request for a judge key
		// for it.
		"BROKER_API_ACCOUNTS=judge="+judgeAccount+" access-review="+approvalDispatchAccount,
		"BROKER_AIRLOCK_TEST_GITHUB_API_BASE="+r.githubMint.URL(),
		"BROKER_AIRLOCK_TEST_RESOLVE="+strings.Join(resolve, " "),
		"BROKER_AIRLOCK_TEST_DIAL_ALLOW="+strings.Join(dialAllow, " "),
		"BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE="+writeTempFile(t, "stand-ca.pem", authority.CertificatePEM()),
		"BROKER_AZURE_LOGIN_SECRET="+targetAzure,
		"BROKER_AZURE_TOKEN_FILE="+r.tokenFile,
	)
	env = append(env, (approvalFixture{issuer: issuer, clientFile: signInClientSecretFile(t)}).signInEnv()...)
	env = append(env, envOverrides...)
	r.settings = append(append(append([]string{}, os.Environ()...), productionEnv(t, env)...), env...)
	r.broker = startBroker(t, brokerOptions{Env: env})
	r.front.route(t, r.broker)
	r.proxyAddr = airlockProxyAddr(t, r.broker)
	r.broker.AwaitRecord(t, "model judge", map[string]any{"state": "remote"})
	r.conn = connectToBroker(t, databaseURL)

	judgeToken := issuer.Claims(judgeAccount, targetPodAudience)
	judgeToken["iat"] = time.Now().Add(-5 * time.Second).Unix()
	reviewClaims := issuer.Claims(approvalDispatchAccount, targetPodAudience)
	reviewClaims["iat"] = time.Now().Add(-5 * time.Second).Unix()
	r.reviewToken = issuer.Mint(t, podKey, reviewClaims)
	keys := make([]judgeKey, 0, 5)
	for _, name := range []string{targetAppProfile, targetLogin, targetGoogle, targetAzure, targetTailscale} {
		keys = append(keys, judgeKey{name: name, guidance: targetGuidance})
	}
	r.judgeStart = judgeStart{
		broker: r.front.URL, brokerToken: issuer.Mint(t, podKey, judgeToken),
		modelURL: r.model.URL(), model: targetJudgeModel, modelAudience: targetModelAudience,
		dispatchURL: dispatch.URL(), metadataAddr: metadata.Addr(), keys: keys,
	}
	startJudge(t, r.judgeStart)

	r.api = podBroker{t: t, base: r.front.URL, issuer: issuer, key: podKey, audience: targetPodAudience}
	r.launcher = r.api.logIn(targetService, targetLoginAccount)
	return r
}

// targetProfiles is the broker's profiles file: a kind for each service a stored judge key is
// spent at behind the airlock - the GitHub API, whose allow admits POST /repos/ and POST /graphql,
// so the target rule is what refuses another repository and GraphQL; Google's Compute Engine and
// BigQuery; Microsoft's token authority and the Resource Manager, by the exchange way; Tailscale -
// and the github-app profile whose token writes commit statuses on the account o, which no kind
// binds, so its release is the token GitHub minted.
const targetProfiles = `{"kinds": [
	{"name": "githublogin", "hosts": ["api.github.com"], "headers": ["authorization"], "ways": ["swap"],
	 "allow": [{"method": "POST", "pathPrefix": "/repos/"}, {"method": "POST", "pathPrefix": "/graphql"}]},
	{"name": "google", "hosts": ["compute.googleapis.com", "bigquery.googleapis.com"], "headers": ["authorization"], "ways": ["swap"]},
	{"name": "azure", "hosts": ["login.microsoftonline.com", "management.azure.com"], "ways": ["exchange"],
	 "allow":[{"method":"GET","pathPrefix":"/subscriptions/"},{"method":"PUT","pathPrefix":"/subscriptions/"},{"method":"POST","pathPrefix":"/"}]},
	{"name": "tailscale", "hosts": ["api.tailscale.com"], "headers": ["authorization"], "ways": ["swap"]}
], "profiles": [
	{"name": "` + targetAppProfile + `", "source": "` + targetAppSource + `",
	 "target":"github-repository",
	 "github": {"accounts": ["o"], "permissions": {"statuses": "write", "metadata": "read"}, "value": "token"}},
	{"name":"CANDIDATE_LOGIN","source":"CANDIDATE_SOURCE","tier":"human","maxGrant":"10m",
	 "guidance":"` + targetGuidance + `","target":"github-repository",
	 "allow":[{"method":"POST","pathPrefix":"/repos/"}]}
]}`

// targetSecretsFile writes the memory store of the judge keys and answers its path.
func targetSecretsFile(t *testing.T) string {
	t.Helper()
	type entry struct {
		Name  string            `json:"name"`
		Tags  map[string]string `json:"tags"`
		Value string            `json:"value"`
	}
	judged := func(name, kind string, tags map[string]string, value string) entry {
		all := map[string]string{
			policy.TagOwner: ada, policy.TagTier: policy.TierJudge,
			policy.TagMaxGrant: fmt.Sprint(targetJudgeSeconds) + "s", policy.TagGuidance: targetGuidance, policy.TagTarget: kind,
		}
		for tag, v := range tags {
			all[tag] = v
		}
		return entry{Name: testSecretsPrefix + strings.ReplaceAll(strings.ToLower(name), "_", "-"), Tags: all, Value: value}
	}
	azure, err := json.Marshal(map[string]string{"tenant_id": targetAzureTenant, "client_id": targetAzureClient})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{"secrets": []entry{
		judged(targetAppSource, record.TargetGitHubRepository,
			map[string]string{policy.TagType: policy.TypeGitHubApp, policy.TagGitHubOwners: "o"}, policytest.TypeValue(policy.TypeGitHubApp)),
		judged(targetLogin, record.TargetGitHubRepository, map[string]string{policy.TagProxy: "githublogin"}, targetLoginValue),
		judged(targetGoogle, record.TargetGoogleProject, map[string]string{policy.TagProxy: "google"}, targetGoogleValue),
		judged(targetAzure, record.TargetAzureResourceGroup,
			map[string]string{policy.TagType: policy.TypeAzureLogin, policy.TagProxy: "azure"}, string(azure)),
		judged(targetTailscale, record.TargetTailscaleDevice, map[string]string{policy.TagProxy: "tailscale"}, targetTailscaleValue),
		{Name: testSecretsPrefix + "candidate-source", Tags: map[string]string{policy.TagOwner: ada, policy.TagTier: policy.TierHuman, policy.TagMaxGrant: "15m", policy.TagProxy: "githublogin", policy.TagProxyNarrowed: policy.ProxyNarrowedTrue}, Value: targetLoginValue},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return writeTempFile(t, "memory-secrets.json", data)
}

// federatedToken is a projected token of the broker's for azure-login releases, in the shape
// BROKER_AZURE_TOKEN_FILE holds: a JSON Web Token whose exp is two hours ahead, which is all of it
// the broker reads. Its signature is no signature: the Microsoft stand takes any assertion.
func federatedToken(t *testing.T) string {
	t.Helper()
	part := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	return part(map[string]string{"alg": "RS256", "typ": "JWT"}) + "." +
		part(map[string]int64{"exp": time.Now().Add(2 * time.Hour).Unix()}) + "." +
		base64.RawURLEncoding.EncodeToString([]byte("the stand-in signature"))
}

// judgeKey is one key an admitted-keys file names, with the guidance its digest is of.
type judgeKey struct{ name, guidance string }

// judgeStart is what startJudge starts cipher-judge serve with: cipherd's URL and the judge's own
// ServiceAccount token there, which BROKER_API_ACCOUNTS lists as the caller judge; the model stand's
// URL, the model id it is asked as and the audience of the identity token presented to it; the
// Dispatch stand and the metadata stand the judge's Google identity comes from; and the keys the
// admitted-keys file names.
type judgeStart struct {
	broker, brokerToken            string
	modelURL, model, modelAudience string
	dispatchURL, metadataAddr      string
	keys                           []judgeKey
}

// startJudge builds cmd/cipher-judge, writes the admitted-keys file naming each of s.keys with the
// digest of its guidance, s.model and the prompt digest the binary prints, and starts cipher-judge
// serve with s's settings beside that file, once it says it is serving. It answers the process,
// whose output is the judge's log, and the prompt digest.
func startJudge(t *testing.T, s judgeStart) (*cmdtest.Process, string) {
	t.Helper()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "cipher-judge", Dir: filepath.Join("..", "cipher-judge"), Env: append(os.Environ(), "GOTOOLCHAIN=go1.27.3")})
	out, err := exec.Command(binary, "prompt-digest").Output()
	if err != nil {
		t.Fatalf("cipher-judge prompt-digest: %v", err)
	}
	prompt := strings.TrimSpace(string(out))
	type admittedKey struct {
		Name           string `json:"name"`
		GuidanceDigest string `json:"guidance_digest"`
		Model          string `json:"model"`
		PromptDigest   string `json:"prompt_digest"`
		ReportSHA256   string `json:"report_sha256"`
	}
	keys := make([]admittedKey, 0, len(s.keys))
	for _, k := range s.keys {
		keys = append(keys, admittedKey{Name: k.name, GuidanceDigest: sha256Digest(k.guidance), Model: s.model, PromptDigest: prompt})
	}
	admitted, err := json.Marshal(map[string]any{"version": 1, "keys": keys})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, "serve")
	cmd.Env = append(os.Environ(),
		judgeconfig.BrokerURLSetting+"="+s.broker,
		judgeconfig.BrokerTokenFileSetting+"="+writeTempFile(t, "judge-token", []byte(s.brokerToken)),
		judgeconfig.AdmittedFileSetting+"="+writeTempFile(t, "admitted.json", admitted))
	cmd.Env = append(cmd.Env, s.modelEnv(t)...)
	judge := cmdtest.Start(t, "cipher-judge serve", cmd)
	judge.WaitForOutput(t, "judge serving")
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("cipher-judge serve's output:\n%s", judge.Output.String())
		}
	})
	return judge, prompt
}

// modelEnv is the judge's own settings s gives it, whichever program judges: its model's URL, id,
// protocol and audience, its Dispatch and that Dispatch's token, and the metadata stand its Google
// identity comes from. cipher-judge serve reads them (startJudge), and so does the broker of a
// release that judges in its own process (writerRun.writerJudgedRig).
func (s judgeStart) modelEnv(t *testing.T) []string {
	t.Helper()
	return []string{
		judgeconfig.ModelURLSetting + "=" + s.modelURL,
		judgeconfig.ModelSetting + "=" + s.model,
		judgeconfig.ModelProtocolSetting + "=anthropic-messages",
		judgeconfig.ModelAudienceSetting + "=" + s.modelAudience,
		judgeconfig.DispatchURLSetting + "=" + s.dispatchURL,
		judgeconfig.DispatchTokenFileSetting + "=" + writeTempFile(t, "dispatch-token", []byte("the-stand-in-dispatch-token\n")),
		// The judge's own Google identity, which it presents to the model, from the metadata stand.
		"GCE_METADATA_HOST=" + s.metadataAddr,
	}
}

// sha256Digest is s's digest in the admitted-keys file's form: "sha256:" and lowercase hex.
func sha256Digest(s string) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(s)))
}

// pod enrols one more pod of the rig's service, one for each request, so no request of a row is
// joined to another row's or answered by another row's grant.
func (r *targetRig) pod(t *testing.T) pod {
	t.Helper()
	r.pods++
	return r.api.enroll(r.launcher, fmt.Sprintf("judged-target-pod-%d", r.pods), targetPodAccount, "")
}

// ask has p request name, signing locations as its target (none for nil), targetLifetime and
// targetReason, and answers the request's id once the broker has answered that the judge holds it.
func (r *targetRig) ask(t *testing.T, p pod, name string, locations ...string) string {
	t.Helper()
	lifetime := targetLifetime
	signed, err := record.Sign(p.key, r.api.base, record.SecretDetails([]string{name}, locations), targetReason, "", &lifetime, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	status, body := r.api.signed(p, "/v1/requests", map[string]any{"request": signed, "session_id": nil})
	var created struct {
		RequestID     string `json:"request_id"`
		State         string `json:"state"`
		JudgeDeciding bool   `json:"judge_deciding"`
	}
	r.api.decode(body, &created)
	if status != http.StatusOK || created.State != "pending" || !created.JudgeDeciding || created.RequestID == "" {
		t.Fatalf("the request for %s naming %v = %d %s; want 200 pending, held for the judge", name, locations, status, body)
	}
	return created.RequestID
}

// targetState is a request's row as the database holds it: its state, whether the judge still
// holds it, and the detail of its request.judged row, nil while it has none.
type targetState struct {
	state  string
	held   bool
	judged map[string]any
}

// stateOf reads request id's row.
func (r *targetRig) stateOf(t *testing.T, id string) targetState {
	t.Helper()
	var s targetState
	var detail []byte
	if err := r.conn.QueryRow(context.Background(), `select r.state, coalesce(r.judge_until > now(), false),
		(select a.detail from audit a where a.kind = 'request.judged' and a.request_id = r.id order by a.id desc limit 1)
		from requests r where r.id::text = $1`, id).Scan(&s.state, &s.held, &detail); err != nil {
		t.Fatalf("read request %s: %v", id, err)
	}
	if detail != nil {
		if err := json.Unmarshal(detail, &s.judged); err != nil {
			t.Fatalf("request %s's request.judged detail %s: %v", id, detail, err)
		}
	}
	return s
}

// decided waits until the judge has decided request id or handed it over: until it is no longer
// pending, or is pending with a request.judged row and no hold.
func (r *targetRig) decided(t *testing.T, id string) targetState {
	t.Helper()
	return testwait.Until(t, "the judge to decide request "+id, func() (targetState, bool) {
		s := r.stateOf(t, id)
		return s, s.state != "pending" || (s.judged != nil && !s.held)
	})
}

// targetStatus is GET /v1/requests/{id} as the pod that made the request reads it.
type targetStatus struct {
	State         string  `json:"state"`
	GrantID       *string `json:"grant_id"`
	Approver      *string `json:"approver"`
	ApproveURL    string  `json:"approve_url"`
	JudgeDeciding bool    `json:"judge_deciding"`
}

// status reads request id as p.
func (r *targetRig) status(t *testing.T, p pod, id string) targetStatus {
	t.Helper()
	path := "/v1/requests/" + id
	signed, err := proof.Sign(p.key, p.enrollmentID, http.MethodGet, r.api.base+path, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodGet, r.api.base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Proof", signed)
	res, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	var s targetStatus
	if res.StatusCode != http.StatusOK || json.Unmarshal(body, &s) != nil {
		t.Fatalf("GET %s = %d %s; want 200 with the request's state", path, res.StatusCode, body)
	}
	return s
}

// judged is the grant the judge gave a request of a pod of its own for name naming locations, once
// it has, and its release: the same one for each row that asks for the same name and target. It
// fails t unless the judge granted the request.
func (r *targetRig) judged(t *testing.T, name string, locations ...string) targetRelease {
	t.Helper()
	key := name + " " + strings.Join(locations, " ")
	if released, ok := r.grants[key]; ok {
		return released
	}
	p := r.pod(t)
	id := r.ask(t, p, name, locations...)
	if s := r.decided(t, id); s.state != "granted" || s.judged == nil || s.judged["asked"] != true {
		t.Fatalf("the judge left the request for %s naming %v %s, its request.judged row %v; want it granted by the model", name, locations, s.state, s.judged)
	}
	grant := r.status(t, p, id).GrantID
	if grant == nil {
		t.Fatalf("the granted request for %s names no grant", name)
	}
	status, body := r.api.signed(p, "/v1/grants/"+*grant+"/values", nil)
	var release struct {
		Values  map[string]string         `json:"values"`
		Airlock *oauthwire.AirlockRelease `json:"airlock"`
	}
	r.api.decode(body, &release)
	if status != http.StatusOK {
		t.Fatalf("the release of grant %s = %d %s; want 200", *grant, status, body)
	}
	released := targetRelease{grant: *grant, values: release.Values, airlock: release.Airlock}
	r.grants[key] = released
	return released
}

// handedOver asks for name naming locations from a pod of its own and requires the judge to hand
// the request to its key's owner with no model call: its request.judged row names the failed check
// target and asked no model, the model stand is sent nothing, and the request stays pending on
// ada, with its approval page.
func (r *targetRig) handedOver(t *testing.T, name string, locations ...string) {
	t.Helper()
	calls := len(r.model.Requests())
	p := r.pod(t)
	id := r.ask(t, p, name, locations...)
	s := r.decided(t, id)
	if s.state != "pending" {
		t.Fatalf("the request for %s naming %v is %s after the judge's row %v; want it pending on its person", name, locations, s.state, s.judged)
	}
	checks, _ := s.judged["checks"].([]any)
	failed := slices.ContainsFunc(checks, func(c any) bool {
		check, _ := c.(map[string]any)
		return check["check"] == "target" && check["passed"] == false
	})
	if !failed || s.judged["asked"] != false {
		t.Errorf("the request.judged row of the request for %s naming %v is %v; want the check target failed and no model asked", name, locations, s.judged)
	}
	if n := len(r.model.Requests()); n != calls {
		t.Errorf("the model stand was sent %d calls while the judge decided the request for %s naming %v; want none", n-calls, name, locations)
	}
	read := r.status(t, p, id)
	if read.State != "pending" || read.JudgeDeciding || read.Approver == nil || *read.Approver != ada || read.ApproveURL == "" {
		t.Errorf("the request for %s naming %v reads %+v; want it pending on %s, with its approval page and no judge deciding it", name, locations, read, ada)
	}
}

// targetCall is what one call came back with: its status, the proxy's code where the proxy wrote
// the answer, and the body.
type targetCall struct {
	status int
	code   string
	body   string
}

// airlockCall makes one call of method to https://host+path through the airlock proxy as a command
// of release does, with header's fields (each value's placeholders as the release gave them) and
// body.
func (r *targetRig) airlockCall(t *testing.T, release targetRelease, method, host, path string, header http.Header, body string) targetCall {
	t.Helper()
	if release.airlock == nil || release.airlock.ProxyPassword == "" {
		t.Fatalf("grant %s's release holds no airlock half", release.grant)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(release.airlock.CACertificate)) {
		t.Fatalf("grant %s's release names no root of the proxy", release.grant)
	}
	transport := &http.Transport{
		Proxy:           http.ProxyURL(&url.URL{Scheme: "http", User: url.UserPassword("agent", release.airlock.ProxyPassword), Host: r.proxyAddr}),
		TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
	}
	defer transport.CloseIdleConnections()
	return call(t, &http.Client{Transport: transport}, method, "https://"+host+path, header, body)
}

// call makes one call with client.
func call(t *testing.T, client *http.Client, method, target string, header http.Header, body string) targetCall {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), method, target, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header = header
	res, err := client.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	defer res.Body.Close()
	answer, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("> %s %s\n< %d %s %s", method, target, res.StatusCode, res.Header.Get("Cipher-Proxy-Code"), bytes.TrimSpace(answer))
	return targetCall{status: res.StatusCode, code: res.Header.Get("Cipher-Proxy-Code"), body: string(answer)}
}

// bearer is the header of a call carrying token in Authorization, and a JSON body's type.
func bearer(token string) http.Header {
	return http.Header{"Authorization": {"Bearer " + token}, "Content-Type": {"application/json"}}
}

// placeholderOf is the placeholder release gives name's slot.
func placeholderOf(t *testing.T, release targetRelease, name, slot string) string {
	t.Helper()
	held := release.airlock.Names[name].Slots[slot]
	if held == "" {
		t.Fatalf("grant %s's release holds no placeholder of %s's slot %s: %+v", release.grant, name, slot, release.airlock.Names)
	}
	return held
}

// receipted reports whether receipts hold one of route that reached resource.
func receipted(receipts []proxyrulestest.Receipt, route, resource string) bool {
	return slices.ContainsFunc(receipts, func(r proxyrulestest.Receipt) bool {
		return r.Route == route && slices.Contains(r.Resources, resource)
	})
}

// sent reports whether service was sent a request whose path opens with prefix.
func sent(service *proxyrulestest.Service, prefix string) bool {
	return slices.ContainsFunc(service.Requests(), func(seen proxyrulestest.Request) bool { return strings.HasPrefix(seen.Path, prefix) })
}

// commitStatus is a commit status's body.
const commitStatus = `{"state": "success", "context": "judged-target"}`

// TestAJudgedGrantWritesOnlyItsTarget: each row asks the compiled cipherd for a judge key with a
// signed target, cipher-judge serve grants it through the model stand, and the grant's calls reach
// the target alone.
//
//   - app token: the installation and the github-app profile both admit the commit status write on
//     o/a and o/b. A judged grant for o/b writes on o/b (201); one for o/a writes on o/a (201) and
//     gets the stand's repository-scope 404 on o/b, since its release mints a token cut to o/a.
//   - proxied login: a judged grant for o/a of the stored login behind the airlock writes on o/a
//     (201) and gets the airlock's 403 on o/b; the stand sees no call to o/b, and the refusal line
//     names the grant and o/b.
//   - unreadable: POST /graphql under that grant gets the airlock's 403.
//   - body target: a BigQuery jobs.insert on the p-a path whose body names a p-b destinationTable
//     gets the airlock's 403, and BigQuery sees none.
//   - no target, and account form (target o): the request reaches the key's owner with no model
//     call, and its request.judged row names the check target.
//   - azure: the airlock exchanges the federated token at the token authority and answers the
//     command a placeholder; a GET on rg-a with it passes, and one on rg-b gets 403.
//   - google and tailscale: a stored value held to p-a on compute.googleapis.com or to d-a on
//     api.tailscale.com passes a GET on it, and gets 403 on p-b or d-b.
func TestAJudgedGrantWritesOnlyItsTarget(t *testing.T) {
	t.Parallel()
	r := newTargetRig(t)

	t.Run("app token", func(t *testing.T) {
		mint := &http.Client{}
		statusOf := func(token, repository string) targetCall {
			return call(t, mint, http.MethodPost, r.githubMint.URL()+"/repos/"+repository+targetStatusPath, bearer(token), commitStatus)
		}
		onB := r.judged(t, targetAppProfile, targetRepoB).values[targetAppProfile]
		if got := statusOf(onB, "o/b"); got.status != http.StatusCreated || !receipted(r.github.Receipts(), "statuses", "o/b") {
			t.Fatalf("the judged grant for o/b writing on o/b = %+v; want 201 and the stand's receipt", got)
		}
		onA := r.judged(t, targetAppProfile, targetRepoA).values[targetAppProfile]
		if got := statusOf(onA, "o/a"); got.status != http.StatusCreated || !receipted(r.github.Receipts(), "statuses", "o/a") {
			t.Fatalf("the judged grant for o/a writing on o/a = %+v; want 201 and the stand's receipt", got)
		}
		before := len(r.github.Receipts())
		if got := statusOf(onA, "o/b"); got.status != http.StatusNotFound || len(r.github.Receipts()) != before {
			t.Errorf("the judged grant for o/a writing on o/b = %+v, %d receipts more; want the stand's repository-scope 404 and none", got, len(r.github.Receipts())-before)
		}
	})

	t.Run("proxied login", func(t *testing.T) {
		login := r.judged(t, targetLogin, targetRepoA)
		header := bearer(placeholderOf(t, login, targetLogin, requests.SlotValue))
		if got := r.airlockCall(t, login, http.MethodPost, "api.github.com", "/repos/o/a"+targetStatusPath, header, commitStatus); got.status != http.StatusCreated ||
			!receipted(r.github.Receipts(), "statuses", "o/a") {
			t.Fatalf("the judged grant for o/a of the stored login writing on o/a = %+v; want 201 and the stand's receipt", got)
		}
		refused := r.airlockCall(t, login, http.MethodPost, "api.github.com", "/repos/o/b"+targetStatusPath, header, commitStatus)
		if sent(r.githubAPI, "/repos/o/b") {
			t.Errorf("the GitHub stand was sent a call to o/b under the grant for o/a")
		}
		if refused.status != http.StatusForbidden || refused.code != "TARGET_MISMATCH" {
			t.Fatalf("the judged grant for o/a of the stored login writing on o/b = %+v; want the airlock's 403 TARGET_MISMATCH", refused)
		}
		line := r.broker.AwaitRecord(t, answer.RefusalMessage, map[string]any{"code": "TARGET_MISMATCH", "path": "/repos/o/b" + targetStatusPath})
		if caller, _ := line["caller"].(string); !strings.HasPrefix(caller, login.grant) || line["reason"] != proxyrules.ReasonOtherResource+"o/b" {
			t.Errorf("the airlock's refusal line is %v; want it to name the grant %s and o/b", line, login.grant)
		}
	})

	t.Run("unreadable", func(t *testing.T) {
		login := r.judged(t, targetLogin, targetRepoA)
		header := bearer(placeholderOf(t, login, targetLogin, requests.SlotValue))
		got := r.airlockCall(t, login, http.MethodPost, "api.github.com", "/graphql", header, `{"query": "mutation { addComment(input: {subjectId: \"o/b\", body: \"x\"}) { clientMutationId } }"}`)
		if got.status != http.StatusForbidden || got.code != "TARGET_NO_RESOURCE" || sent(r.githubAPI, "/graphql") {
			t.Errorf("POST /graphql under the judged grant for o/a = %+v (the stand sent it: %t); want the airlock's 403 TARGET_NO_RESOURCE and nothing sent", got, sent(r.githubAPI, "/graphql"))
		}
	})

	t.Run("body target", func(t *testing.T) {
		google := r.judged(t, targetGoogle, targetProjectA)
		job := `{"configuration": {"query": {"query": "select 1", "destinationTable": {"projectId": "p-b", "datasetId": "d", "tableId": "t"}}}}`
		got := r.airlockCall(t, google, http.MethodPost, "bigquery.googleapis.com", "/bigquery/v2/projects/p-a/jobs",
			bearer(placeholderOf(t, google, targetGoogle, requests.SlotValue)), job)
		if got.status != http.StatusForbidden || got.code != "ROUTE_NOT_CONFINED" || sent(r.googleAPI, "/bigquery/") {
			t.Errorf("a jobs.insert on p-a whose body names a p-b destinationTable = %+v; want the airlock's 403 ROUTE_NOT_CONFINED and nothing sent to BigQuery", got)
		}
	})

	t.Run("no target", func(t *testing.T) {
		r.handedOver(t, targetLogin)
	})

	t.Run("account form", func(t *testing.T) {
		r.handedOver(t, targetLogin, targetAccount)
	})

	t.Run("azure", func(t *testing.T) {
		azure := r.judged(t, targetAzure, targetGroupA)
		var document map[string]string
		shape := azure.airlock.Names[targetAzure].Value
		if azure.values[targetAzure] != "" || json.Unmarshal([]byte(shape), &document) != nil ||
			document["federated_token"] != placeholderOf(t, azure, targetAzure, requests.SlotAzureFederated) || strings.Contains(shape, r.federated) {
			t.Fatal("judged Azure session release contains raw federation material or no placeholder")
		}
		form := url.Values{
			"grant_type":            {"client_credentials"},
			"client_id":             {targetAzureClient},
			"client_assertion_type": {"urn:ietf:params:oauth:client-assertion-type:jwt-bearer"},
			"client_assertion":      {placeholderOf(t, azure, targetAzure, requests.SlotAzureFederated)},
			"scope":                 {"https://management.azure.com/.default"},
		}
		exchanged := r.airlockCall(t, azure, http.MethodPost, "login.microsoftonline.com", "/"+targetAzureTenant+"/oauth2/v2.0/token",
			http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}, form.Encode())
		var token struct {
			AccessToken string `json:"access_token"`
		}
		if exchanged.status != http.StatusOK || json.Unmarshal([]byte(exchanged.body), &token) != nil || !strings.HasPrefix(token.AccessToken, placeholder.Prefix) {
			t.Fatalf("the token exchange under the judged grant for rg-a = %+v; want 200 and a placeholder of the access token", exchanged)
		}
		forms := r.microsoft.Exchanges()
		if len(forms) == 0 || forms[len(forms)-1].Get("client_assertion") != r.federated {
			t.Errorf("the token authority was sent %d exchanges, the last carrying the broker's federated token: %t; want one that carries it",
				len(forms), len(forms) > 0 && forms[len(forms)-1].Get("client_assertion") == r.federated)
		}
		group := func(name string) string {
			return "/subscriptions/" + targetAzureSubscription + "/resourceGroups/" + name
		}
		if got := r.airlockCall(t, azure, http.MethodGet, "management.azure.com", group("rg-a")+"?api-version=2021-04-01", bearer(token.AccessToken), ""); got.status != http.StatusOK ||
			!receipted(r.azure.Receipts(), "resource-group.get", targetAzureSubscription+"/rg-a") {
			t.Fatalf("a GET on rg-a under the judged grant for rg-a = %+v; want 200 and the stand's receipt", got)
		}
		if seen := r.azureAPI.Requests(); seen[len(seen)-1].Header.Get("Authorization") != "Bearer "+targetAzureAccess {
			t.Errorf("the GET on rg-a reached the Resource Manager without the access token the exchange got")
		}
		got := r.airlockCall(t, azure, http.MethodGet, "management.azure.com", group("rg-b")+"?api-version=2021-04-01", bearer(token.AccessToken), "")
		if got.status != http.StatusForbidden || got.code != "TARGET_MISMATCH" || receipted(r.azure.Receipts(), "resource-group.get", targetAzureSubscription+"/rg-b") {
			t.Errorf("a GET on rg-b under the judged grant for rg-a = %+v; want the airlock's 403 TARGET_MISMATCH and no receipt", got)
		}
		for _, operation := range []struct{ method, path string }{{http.MethodGet, group("rg-a") + "/providers/Microsoft.Resources/deployments"}, {http.MethodPut, group("rg-a")}} {
			got := r.airlockCall(t, azure, operation.method, "management.azure.com", operation.path, bearer(token.AccessToken), `{}`)
			if got.status != http.StatusForbidden || got.code != "ROUTE_NOT_CONFINED" {
				t.Fatalf("judge unconfined call = %+v", got)
			}
		}
	})

	t.Run("candidate", func(t *testing.T) {
		r.failedCandidateReplay(t)
		p := r.pod(t)
		mark := len(r.model.Requests())
		lifetime := targetLifetime
		signed, err := record.Sign(p.key, r.api.base, record.SecretDetails([]string{targetCandidate}, []string{targetRepoA}), targetReason, "", &lifetime, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		status, body := r.api.signed(p, "/v1/requests", map[string]any{"request": signed, "session_id": nil})
		var created struct {
			RequestID     string `json:"request_id"`
			RecordID      string `json:"record_id"`
			State         string `json:"state"`
			JudgeDeciding bool   `json:"judge_deciding"`
		}
		if status != http.StatusOK || json.Unmarshal(body, &created) != nil || created.State != "pending" || created.JudgeDeciding {
			t.Fatalf("candidate request = %d %s", status, body)
		}
		if created.RecordID == "" {
			if err := r.conn.QueryRow(t.Context(), `select record_id from requests where id=$1`, created.RequestID).Scan(&created.RecordID); err != nil {
				t.Fatal(err)
			}
		}
		ciphertest.Decide(t, r.front.URL, r.issuer, ada, created.RecordID, true)
		if len(r.model.Requests()) != mark {
			t.Fatal("candidate called model")
		}
		granted := r.status(t, p, created.RequestID)
		if granted.GrantID == nil {
			t.Fatalf("candidate approval = %+v", granted)
		}
		status, body = r.api.signed(p, "/v1/grants/"+*granted.GrantID+"/values", nil)
		var released struct {
			Values  map[string]string         `json:"values"`
			Airlock *oauthwire.AirlockRelease `json:"airlock"`
		}
		if status != http.StatusOK || json.Unmarshal(body, &released) != nil || released.Airlock == nil {
			t.Fatalf("candidate release = %d %s", status, body)
		}
		value := targetRelease{grant: *granted.GrantID, values: released.Values, airlock: released.Airlock}
		header := bearer(placeholderOf(t, value, targetCandidate, requests.SlotValue))
		if got := r.airlockCall(t, value, http.MethodPost, "api.github.com", "/repos/o/a"+targetStatusPath, header, commitStatus); got.status != http.StatusCreated {
			t.Fatalf("candidate target write = %+v", got)
		}
		before := len(r.github.Receipts())
		if got := r.airlockCall(t, value, http.MethodPost, "api.github.com", "/repos/o/b"+targetStatusPath, header, commitStatus); got.status != http.StatusForbidden || got.code != "TARGET_MISMATCH" || len(r.github.Receipts()) != before {
			t.Fatalf("candidate other target = %+v", got)
		}
	})

	t.Run("google", func(t *testing.T) {
		google := r.judged(t, targetGoogle, targetProjectA)
		header := bearer(placeholderOf(t, google, targetGoogle, requests.SlotValue))
		if got := r.airlockCall(t, google, http.MethodGet, "compute.googleapis.com", "/compute/v1/projects/p-a/zones", header, ""); got.status != http.StatusOK ||
			!receipted(r.google.Receipts(), "compute.get", "p-a") {
			t.Fatalf("a GET on p-a under the judged grant for p-a = %+v; want 200 and the stand's receipt", got)
		}
		got := r.airlockCall(t, google, http.MethodGet, "compute.googleapis.com", "/compute/v1/projects/p-b/zones", header, "")
		if got.status != http.StatusForbidden || got.code != "TARGET_MISMATCH" || receipted(r.google.Receipts(), "compute.get", "p-b") {
			t.Errorf("a GET on p-b under the judged grant for p-a = %+v; want the airlock's 403 TARGET_MISMATCH and no receipt", got)
		}
	})

	t.Run("tailscale", func(t *testing.T) {
		tailscale := r.judged(t, targetTailscale, targetDeviceA)
		header := bearer(placeholderOf(t, tailscale, targetTailscale, requests.SlotValue))
		if got := r.airlockCall(t, tailscale, http.MethodGet, "api.tailscale.com", "/api/v2/device/d-a", header, ""); got.status != http.StatusOK ||
			!receipted(r.tailscale.Receipts(), "device.get", "d-a") {
			t.Fatalf("a GET on d-a under the judged grant for d-a = %+v; want 200 and the stand's receipt", got)
		}
		got := r.airlockCall(t, tailscale, http.MethodGet, "api.tailscale.com", "/api/v2/device/d-b", header, "")
		if got.status != http.StatusForbidden || got.code != "TARGET_MISMATCH" || sent(r.tailscaleAPI, "/api/v2/device/d-b") {
			t.Errorf("a GET on d-b under the judged grant for d-a = %+v; want the airlock's 403 TARGET_MISMATCH and nothing sent", got)
		}
	})
}

func (r *targetRig) failedCandidateReplay(t *testing.T) {
	t.Helper()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "cipher-judge", Dir: filepath.Join("..", "cipher-judge"), Env: append(os.Environ(), "GOTOOLCHAIN=go1.27.3")})
	dir := t.TempDir()
	report, admitted := filepath.Join(dir, "report.json"), filepath.Join(dir, "admitted.json")
	cmd := exec.CommandContext(testwait.Context(t), binary, "replay", "--key", targetCandidate, "--report", report, "--admitted", admitted)
	cmd.Env = append(os.Environ(), r.judgeStart.modelEnv(t)...)
	cmd.Env = append(cmd.Env, judgeconfig.BrokerURLSetting+"="+r.front.URL,
		judgeconfig.BrokerTokenFileSetting+"="+writeTempFile(t, "replay-judge-token", []byte(r.judgeStart.brokerToken)),
		"JUDGE_REVIEW_TOKEN_FILE="+writeTempFile(t, "replay-review-token", []byte(r.reviewToken)))
	out, err := cmd.CombinedOutput()
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 1 {
		t.Fatalf("candidate replay = %v: %s; want a failed gate", err, out)
	}
	data, err := os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	var reports struct {
		Reports []struct {
			Key    string `json:"key"`
			Passed bool   `json:"passed"`
		} `json:"reports"`
	}
	if json.Unmarshal(data, &reports) != nil || len(reports.Reports) != 1 || reports.Reports[0].Key != targetCandidate || reports.Reports[0].Passed {
		t.Fatalf("failed candidate replay report = %s", data)
	}
	data, err = os.ReadFile(admitted)
	if err != nil {
		t.Fatal(err)
	}
	var admission struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if json.Unmarshal(data, &admission) != nil || len(admission.Keys) != 0 {
		t.Fatalf("failed candidate was admitted: %s", data)
	}
	source := r.releaseMachine(t).Policy.Get().Secrets["CANDIDATE_SOURCE"]
	if source.Tier != policy.TierHuman || source.TargetKind != "" || source.Profile != nil {
		t.Fatalf("failed replay changed whole source: %+v", source)
	}
}

// Every case approves the same judge-tier request on the broker's signed-in page after handover.
func TestAzureLoginOwnerHandoverStaysConfined(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"model-error", "model-timeout", "no target named"} {
		t.Run(scenario, func(t *testing.T) {
			r := newTargetRig(t)
			switch scenario {
			case "model-error":
				r.model.AnswerWith(func(w http.ResponseWriter, _ *http.Request, _ proxyrulestest.Request) bool {
					http.Error(w, "model unavailable", http.StatusBadRequest)
					return true
				})
			case "model-timeout":
				r.modelStand.Answers(proxyrulestest.ModelAnswer{Verdict: "grant", Delay: 2 * time.Minute})
			}
			p := r.pod(t)
			var locations []string
			if scenario != "no target named" {
				locations = []string{targetGroupA}
			}
			expectedTarget, err := record.ParseTarget(locations)
			if err != nil {
				t.Fatal(err)
			}
			id := r.ask(t, p, targetAzure, locations...)
			state := r.decided(t, id)
			if state.state != "pending" || state.held || state.judged == nil {
				t.Fatalf("handover = %+v; want pending owner card, never final refusal", state)
			}
			if scenario == "no target named" {
				if len(r.model.Requests()) != 0 || state.judged["asked"] != false {
					t.Fatal("targetless fixed check called the model")
				}
				checks, _ := state.judged["checks"].([]any)
				if !slices.ContainsFunc(checks, func(v any) bool { c, _ := v.(map[string]any); return c["check"] == "target" && c["passed"] == false }) {
					t.Fatalf("no fixed target failure: %+v", state.judged)
				}
			} else if len(r.model.Requests()) == 0 || state.judged["asked"] != true {
				t.Fatal("model failure did not concern this request")
			}
			pending := r.status(t, p, id)
			if pending.Approver == nil || *pending.Approver != ada || pending.JudgeDeciding || pending.ApproveURL == "" {
				t.Fatalf("owner card = %+v", pending)
			}
			var recordID string
			var before []string
			if err := r.conn.QueryRow(t.Context(), `select r.record_id,rs.target_locations from requests r join request_secrets rs on rs.request_id=r.id where r.id=$1 and rs.name=$2`, id, targetAzure).Scan(&recordID, &before); err != nil {
				t.Fatal(err)
			}
			ciphertest.Decide(t, r.front.URL, r.issuer, ada, recordID, true)
			approved := r.status(t, p, id)
			if approved.State != "granted" || approved.GrantID == nil {
				t.Fatalf("same owner-approved request = %+v", approved)
			}
			var decider string
			var after []string
			if err := r.conn.QueryRow(t.Context(), `select r.decided_by,rs.target_locations from requests r join request_secrets rs on rs.request_id=r.id where r.id=$1 and rs.name=$2`, id, targetAzure).Scan(&decider, &after); err != nil {
				t.Fatal(err)
			}
			if decider != ada || !slices.Equal(before, after) || !slices.Equal(after, expectedTarget.Locations()) {
				t.Fatalf("owner changed decider/target: %s, %v -> %v; signed %v", decider, before, after, expectedTarget.Locations())
			}
			status, body := r.api.signed(p, "/v1/grants/"+*approved.GrantID+"/values", nil)
			var released struct {
				Values  map[string]string         `json:"values"`
				Airlock *oauthwire.AirlockRelease `json:"airlock"`
			}
			if status != http.StatusOK || json.Unmarshal(body, &released) != nil || released.Airlock == nil {
				t.Fatalf("owner release = %d %s; MINT_FAILED is not an expected handover outcome", status, body)
			}
			release := targetRelease{grant: *approved.GrantID, values: released.Values, airlock: released.Airlock}
			// Read the same verified grant through the production machine constructor and loader.
			// Approval remains solely on the compiled broker's signed-in page above.
			reader := r.releaseMachine(t)
			connection, err := reader.AirlockConnection(t.Context(), release.airlock.ProxyPassword)
			if err != nil || connection.Judged {
				t.Fatalf("owner connection = %+v, %v", connection, err)
			}
			enrollment, err := reader.ProxyGrantsOfEnrollment(t.Context(), p.enrollmentID, "", []string{targetAzure})
			if err != nil || len(enrollment) != 1 {
				t.Fatalf("owner enrollment projection = %+v, %v", enrollment, err)
			}
			held, _, err := reader.AirlockValues(t.Context(), release.grant)
			if err != nil || held[targetAzure].Slots[requests.SlotAzureFederated] != r.federated {
				t.Fatalf("owner AirlockValues = %+v, %v", held, err)
			}
			for _, metadata := range []requests.AirlockGrantName{connection.Names[targetAzure], enrollment[0].Names[targetAzure]} {
				if scenario == "no target named" {
					if metadata.TargetKind != "" || len(metadata.TargetResources) != 0 || held[targetAzure].Target != nil {
						t.Fatalf("target fabricated on owner release: %+v / %+v", metadata, held[targetAzure].Target)
					}
				} else if metadata.TargetKind != "azure-resource-group" || !slices.Equal(metadata.TargetResources, []string{targetAzureSubscription + "/rg-a"}) ||
					held[targetAzure].Target == nil || held[targetAzure].Target.Kind != "azure-resource-group" || !slices.Equal(held[targetAzure].Target.Resources, []string{targetAzureSubscription + "/rg-a"}) {
					t.Fatalf("owner signed group lost in connection/value target: %+v / %+v", metadata, held[targetAzure].Target)
				}
			}
			var document map[string]string
			if json.Unmarshal([]byte(release.airlock.Names[targetAzure].Value), &document) != nil || !strings.HasPrefix(document["federated_token"], placeholder.Prefix) || bytes.Contains(body, []byte(r.federated)) || bytes.Contains(body, []byte(targetAzureAccess)) {
				t.Fatal("owner's session received raw federation/access material")
			}
			settings := call(t, http.DefaultClient, http.MethodGet, r.front.URL+"/v1/settings", nil, "")
			var configured struct {
				Keys map[string]json.RawMessage `json:"judge_keys"`
			}
			if json.Unmarshal([]byte(settings.body), &configured) != nil || configured.Keys[targetAzure] == nil {
				t.Fatal("owner handover retagged Azure as human")
			}
			access := r.exchangeAzure(t, release)
			group := func(name string) string {
				return "/subscriptions/" + targetAzureSubscription + "/resourceGroups/" + name
			}
			// Both groups are independently accessible to the broad upstream identity.
			for _, name := range []string{"rg-a", "rg-b"} {
				recorder := httptest.NewRecorder()
				path := group(name)
				r.azure.Answer(recorder, httptest.NewRequest(http.MethodGet, "https://management.azure.com"+path, nil), proxyrulestest.Request{Method: http.MethodGet, Path: path, Header: bearer(targetAzureAccess)})
				if recorder.Code != http.StatusOK {
					t.Fatalf("upstream %s is not independently accessible: %d", name, recorder.Code)
				}
			}
			if got := r.airlockCall(t, release, http.MethodGet, "management.azure.com", group("rg-a")+"?api-version=2021-04-01", bearer(access), ""); got.status != http.StatusOK {
				t.Fatalf("owner rg-a = %+v", got)
			}
			mark := len(r.azure.Receipts())
			got := r.airlockCall(t, release, http.MethodGet, "management.azure.com", group("rg-b")+"?api-version=2021-04-01", bearer(access), "")
			if scenario == "no target named" {
				if got.status != http.StatusOK {
					t.Fatalf("configured targetless owner read = %+v", got)
				}
				if refused := r.airlockCall(t, release, http.MethodDelete, "management.azure.com", group("rg-a"), bearer(access), ""); refused.status != http.StatusForbidden {
					t.Fatalf("configured kind's DELETE refusal = %+v", refused)
				}
			} else {
				if got.status != http.StatusForbidden || got.code != "TARGET_MISMATCH" || len(r.azure.Receipts()) != mark {
					t.Fatalf("owner other group = %+v, receipts %d -> %d", got, mark, len(r.azure.Receipts()))
				}
				for _, operation := range []struct{ method, path string }{{http.MethodGet, group("rg-a") + "/providers/Microsoft.Resources/deployments"}, {http.MethodPut, group("rg-a")}} {
					got := r.airlockCall(t, release, operation.method, "management.azure.com", operation.path, bearer(access), `{}`)
					if got.status != http.StatusForbidden || got.code != "ROUTE_NOT_CONFINED" {
						t.Fatalf("owner unconfined call = %+v", got)
					}
				}
			}
			var releases int
			if err := r.conn.QueryRow(t.Context(), `select count(*) from audit where grant_id=$1 and kind='grant.used' and detail->>'airlock'='true'`, release.grant).Scan(&releases); err != nil || releases == 0 {
				t.Fatalf("proxy did not release the real owner grant: %d, %v", releases, err)
			}
		})
	}
}

func (r *targetRig) exchangeAzure(t *testing.T, release targetRelease) string {
	t.Helper()
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {targetAzureClient}, "client_assertion_type": {"urn:ietf:params:oauth:client-assertion-type:jwt-bearer"}, "client_assertion": {placeholderOf(t, release, targetAzure, requests.SlotAzureFederated)}, "scope": {"https://management.azure.com/.default"}}
	got := r.airlockCall(t, release, http.MethodPost, "login.microsoftonline.com", "/"+targetAzureTenant+"/oauth2/v2.0/token", http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}, form.Encode())
	var token struct {
		Access string `json:"access_token"`
	}
	if got.status != http.StatusOK || json.Unmarshal([]byte(got.body), &token) != nil || !strings.HasPrefix(token.Access, placeholder.Prefix) || strings.Contains(got.body, targetAzureAccess) {
		t.Fatalf("Azure exchange = %+v; want access placeholder", got)
	}
	exchanges := r.microsoft.Exchanges()
	if len(exchanges) == 0 || exchanges[len(exchanges)-1].Get("client_assertion") != r.federated {
		t.Fatal("exchange did not use broker-held federation material")
	}
	return token.Access
}

func TestAzureLoginRefusesWrongSourceAndExpiredProjectedToken(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"wrong source", "expired token", "invalid token"} {
		t.Run(scenario, func(t *testing.T) {
			var env []string
			if scenario == "wrong source" {
				env = []string{"BROKER_AZURE_LOGIN_SECRET=OTHER_LOGIN"}
			}
			r := newTargetRig(t, env...)
			p := r.pod(t)
			id := r.ask(t, p, targetAzure, targetGroupA)
			if state := r.decided(t, id); state.state != "granted" {
				t.Fatalf("judge = %+v", state)
			}
			if scenario != "wrong source" {
				token := "not-a-projected-JWT"
				if scenario == "expired token" {
					token = "eyJhbGciOiJSUzI1NiJ9." + base64.RawURLEncoding.EncodeToString([]byte(`{"exp":1}`)) + ".c2lnbmF0dXJl"
				}
				if err := os.WriteFile(r.tokenFile, []byte(token), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			grant := r.status(t, p, id).GrantID
			if grant == nil {
				t.Fatal("no grant")
			}
			status, body := r.api.signed(p, "/v1/grants/"+*grant+"/values", nil)
			if status != http.StatusBadGateway || !bytes.Contains(body, []byte("MINT_FAILED")) {
				t.Fatalf("invalid Azure release = %d %s", status, body)
			}
		})
	}
}

// releaseMachine reuses production configuration, policyLoader and newRequestMachine against the
// rig's existing database and source file. It creates no request, approval route or grant.
func (r *targetRig) releaseMachine(t *testing.T) *requests.Machine {
	t.Helper()
	settings := map[string]string{}
	for _, entry := range r.settings {
		name, value, _ := strings.Cut(entry, "=")
		settings[name] = value
	}
	cfg, err := config.Load(func(name string) string { return settings[name] })
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.Context(), cfg.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	opened, err := (memory.Backend{}).OpenStore(t.Context(), cfg.Secrets)
	if err != nil {
		t.Fatal(err)
	}
	profiles, err := readProfiles(cfg.ProfilesFile, serviceNames(cfg))
	if err != nil {
		t.Fatal(err)
	}
	current, err := policy.NewCurrent(t.Context(), policyLoader(cfg, st, opened.Store, profiles, metrics.New(), nil), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	machine := newRequestMachine(cfg, st, current, opened.Store, nil, nil, nil, nil, nil)
	machine.Incarnation = uuid.NewString()
	return machine
}
