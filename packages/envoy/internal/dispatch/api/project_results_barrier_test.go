package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

func resultsPrivacyRig(t *testing.T) *privacyRouteRig {
	t.Helper()
	r := newPrivacyRouteRig(t, func(c *privacyRigConfig) {
		c.key = specResultsProject
		c.daemon = true
		entry := specResultsRepository + "=" + specResultsWorkflowPath + "=refs/heads/main=refs/heads/*=" + specResultsProject + "=" + ciphertest.ExchangePerson
		c.brokerOptions = append(c.brokerOptions, ciphertest.WithResultWorkflows(entry))
	})
	seedPeople(t, r.database, ciphertest.ExchangePerson)
	listOnProject(t, r.database, r.key, "person", ciphertest.ExchangePerson)
	r.defaultRepository(specResultsRepository)
	return r
}

func exchangePrivacyResultsToken(t *testing.T, r *privacyRouteRig, base string) (string, *http.Client) {
	t.Helper()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	subject := r.broker.MintResultsWorkflowToken(t, specResultsRepository, specResultsWorkflowPath, "refs/heads/main", "7", specResultsCommit, "97")
	form := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:token-exchange"}, "client_id": {oauthwire.ExchangeClientID}, "subject_token_type": {oauthwire.SubjectTokenTypeGitHub}, "subject_token": {subject}}
	request, err := http.NewRequestWithContext(t.Context(), "POST", base+"/v1/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	var answer struct {
		AccessToken string `json:"access_token"`
	}
	if response.StatusCode != 200 || json.Unmarshal(body, &answer) != nil || answer.AccessToken == "" {
		t.Fatalf("real results exchange = %d: %s", response.StatusCode, body)
	}
	read := r.broker.Introspect(t, answer.AccessToken)
	if !read.Active || read.ProjectScope != oauthwire.ProjectScopeResults || read.CI == nil || read.CI.CheckRunID != "97" {
		t.Fatalf("real results token read back incorrectly: %+v", read)
	}
	return answer.AccessToken, client
}

func TestAResultsTokenDoesNotHoldTheSwitch(t *testing.T) {
	t.Parallel()
	r := resultsPrivacyRig(t)
	token, _ := exchangePrivacyResultsToken(t, r, r.broker.URL)
	since := r.close()
	r.confirmExcept(since)
	r.ageFloor()
	r.completeCode("")
	if !r.broker.Introspect(t, token).Active {
		t.Fatal("switch only completed because its results token ended")
	}
	// A replica keeps the configured real registry and mints its own live results
	// token for the now-private project; neither token appears in the outside count.
	second, _ := exchangePrivacyResultsToken(t, r, r.broker.Replica(t))
	if !r.broker.Introspect(t, second).Active {
		t.Fatal("replica lost its configured results workflow")
	}
	count, err := r.server.deps.AgentSecrets.OutsideTokens(t.Context(), r.key)
	if err != nil || count.Live != 0 {
		t.Fatalf("live results tokens held the switch: %+v, %v", count, err)
	}
}

func TestAResultsTokenOfAPrivateProjectWritesResultsAlone(t *testing.T) {
	t.Parallel()
	r := resultsPrivacyRig(t)
	issue := r.create("Check results", specResultsRepository, 201)
	since := r.close()
	r.confirmExcept(since)
	r.ageFloor()
	r.completeCode("")
	token, client := exchangePrivacyResultsToken(t, r, r.broker.URL)
	// Reuse the real results-route upstream fixture for its check run, workflow
	// file and spec tree. Only GitHub is a fixture; no result decision is stubbed.
	upstream := &specGitHub{checkRuns: map[int64]specCheckRunAnswer{specResultsCheckRun: {name: "go-checks", headSHA: specResultsCommit}}, files: map[string]map[string]string{specResultsCommit: specResultsFiles}, workflows: map[string]map[string]string{specResultsCommit: {specResultsWorkflowPath: specResultsWorkflow}}}
	github, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.test", PEM: fixtureAppPEM(t)}, upstream.serve(t))
	if err != nil {
		t.Fatal(err)
	}
	r.server.deps.GitHub = github
	payload, err := json.Marshal(passOf(probeCheck))
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(t.Context(), "POST", r.http.URL+"/api/v1/projects/"+r.key+"/results", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "DPoP "+token)
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != 201 {
		t.Fatalf("private project's real results token could not record a result: %d %s", response.StatusCode, body)
	}
	var stored int
	if err := r.database.Pool.QueryRow(t.Context(), `select count(*) from spec_check_results`).Scan(&stored); err != nil || stored != 1 {
		t.Fatalf("results route stored %d records: %v", stored, err)
	}
	request, err = http.NewRequestWithContext(t.Context(), "GET", r.http.URL+"/api/v1/issues/"+issue, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "DPoP "+token)
	response, err = client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, err = io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	var refusal struct {
		Code string `json:"code"`
	}
	json.Unmarshal(body, &refusal)
	if response.StatusCode != 403 || refusal.Code != "RESULTS_ONLY_TOKEN" {
		t.Fatalf("private results token read issue: %d %s", response.StatusCode, body)
	}
}
