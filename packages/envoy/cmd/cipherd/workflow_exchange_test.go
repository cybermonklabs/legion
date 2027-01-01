package main

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
)

const (
	workflowRepository = "example-org/example-repo"
	workflowPath       = ".github/workflows/release.yaml"
	workflowRef        = "refs/heads/main"
	workflowSession    = "example-release"
)

func TestTheBinaryExchangesAWorkflowRunsGitHubToken(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	cluster, github := oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	githubKey := github.PublishKey(t, "github-key")
	key := proofKey(t)
	apiToken := accountToken(t, cluster, clusterKey, apiAccount)
	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append(exchangeEnv(t, databaseURL, cluster, github, longAccessSeconds),
		"BROKER_EXCHANGE_WORKFLOWS="+workflowRepository+"="+workflowPath+"="+workflowRef+"="+project+"="+person, giveUp)})
	broker.AwaitRecord(t, "token exchange", map[string]any{"state": "on", "github": true, "workflows": 1})
	live := newLiveBroker(broker.Addr, key)
	runToken := mintWorkflowRunToken(t, github, githubKey, workflowRef)

	status, body := live.exchange(t, workflowForm(runToken))
	accessToken, _ := body["access_token"].(string)
	if status != http.StatusOK || accessToken == "" {
		t.Fatalf("the exchange of a listed workflow run's token = %d %v, want 200 with an access token", status, body)
	}
	status, body = live.introspect(t, accessToken, apiToken)
	if status != http.StatusOK || body["active"] != true {
		t.Fatalf("introspection of the run's access token = %d %v, want 200 with the token live", status, body)
	}
	for _, field := range []struct {
		name      string
		got, want any
	}{
		{"session", body["session"], workflowSession},
		{"person", body["person"], person},
		{"projects", fmt.Sprint(body["projects"]), "[" + project + "]"},
		{"project_scope", body["project_scope"], oauthwire.ProjectScopeNamed},
	} {
		if field.got != field.want {
			t.Errorf("introspection answered %s %v, want %v", field.name, field.got, field.want)
		}
	}

	status, body = live.exchange(t, workflowForm(runToken))
	if status == http.StatusOK || body["access_token"] != nil {
		t.Fatalf("the same run token presented again = %d %v, want it refused: a run's token is taken once", status, body)
	}
}

func TestTheBinaryRefusesAWorkflowRunOfAnotherRef(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	cluster, github := oidctest.New(t), oidctest.New(t)
	cluster.PublishKey(t, "cluster-key")
	githubKey := github.PublishKey(t, "github-key")
	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append(exchangeEnv(t, databaseURL, cluster, github, longAccessSeconds),
		"BROKER_EXCHANGE_WORKFLOWS="+workflowRepository+"="+workflowPath+"=refs/heads/release="+project+"="+person, giveUp)})
	broker.AwaitRecord(t, "token exchange", map[string]any{"state": "on", "github": true, "workflows": 1})
	status, body := newLiveBroker(broker.Addr, proofKey(t)).exchange(t, workflowForm(mintWorkflowRunToken(t, github, githubKey, workflowRef)))
	if status != http.StatusBadRequest || body["error"] != "invalid_request" || body["access_token"] != nil {
		t.Fatalf("the exchange of a run on a ref no entry lists = %d %v, want 400 invalid_request and no token", status, body)
	}
}

func mintWorkflowRunToken(t *testing.T, github *oidctest.Issuer, key *oidctest.Key, gitRef string) string {
	t.Helper()
	return github.Mint(t, key, workflowRunClaims(github, gitRef))
}

func workflowRunClaims(github *oidctest.Issuer, gitRef string) map[string]any {
	run := workflowRepository + "/" + workflowPath + "@" + gitRef
	claims := github.Claims("repo:"+workflowRepository+":ref:"+gitRef, workflowAudience)
	claims["jti"] = "run-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	claims["iat"] = time.Now().Add(-5 * time.Second).Unix()
	claims["exp"] = time.Now().Add(10 * time.Minute).Unix()
	claims["repository"], claims["workflow_ref"], claims["job_workflow_ref"], claims["ref"] = workflowRepository, run, run, gitRef
	return claims
}

func workflowForm(runToken string) url.Values {
	form := exchangeForm(runToken, workflowSession)
	form.Set("subject_token_type", oauthwire.SubjectTokenTypeGitHub)
	return form
}
