package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipherclient/accountsessiontest"
)

func TestAgentSecretsTradesAnEC2RoleIdentity(t *testing.T) {
	t.Parallel()
	const (
		role          = "arn:aws:iam::123456789012:role/workloads/agent"
		profile       = "GITHUB_FIXTURE"
		audience      = accountsessiontest.AWSAudience
		region        = "us-west-2"
		metadataToken = "fixture-imds-v2-token"
		accessKey     = "AKIDEXAMPLEINSTANCE"
		secret        = "sensitive-fixture-value"
	)
	rig := accountsessiontest.NewAWSRoleRig(t, role)
	identity := rig.AWSRoleToken(role)
	imds := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && r.URL.Path == "/latest/api/token" {
			w.Header().Set("X-Aws-Ec2-Metadata-Token-Ttl-Seconds", "60")
			_, _ = fmt.Fprint(w, metadataToken)
			return
		}
		if r.Method != http.MethodGet || r.Header.Get("X-Aws-Ec2-Metadata-Token") != metadataToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/latest/dynamic/instance-identity/document":
			_, _ = fmt.Fprintf(w, `{"region":%q}`, region)
		case "/latest/meta-data/iam/security-credentials/":
			_, _ = fmt.Fprintln(w, "agent")
		case "/latest/meta-data/iam/security-credentials/agent":
			_, _ = fmt.Fprintf(w, `{"Code":"Success","AccessKeyId":%q,"SecretAccessKey":%q,"Token":"fixture-session-token","Expiration":%q}`,
				accessKey, secret, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(imds.Close)
	var refuse atomic.Bool
	var issued atomic.Int32
	sts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if r.Method != http.MethodPost || r.ParseForm() != nil || r.PostForm.Get("Action") != "GetWebIdentityToken" ||
			r.PostForm.Get("SigningAlgorithm") != "RS256" || r.PostForm.Get("Audience.member.1") != audience ||
			r.PostForm.Has("Audience.member.2") || !strings.Contains(auth, "Credential="+accessKey+"/") ||
			!strings.Contains(auth, "/"+region+"/sts/aws4_request") || r.Header.Get("X-Amz-Security-Token") != "fixture-session-token" {
			t.Error("STS did not receive a signed regional RS256 identity request for one audience")
			http.Error(w, "incorrect STS request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/xml")
		if refuse.Load() {
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprintf(w, `<ErrorResponse><Error><Type>Sender</Type><Code>AccessDenied</Code><Message>configured value %s</Message></Error><RequestId>fixture</RequestId></ErrorResponse>`, secret)
			return
		}
		issued.Add(1)
		_, _ = fmt.Fprintf(w, `<GetWebIdentityTokenResponse><GetWebIdentityTokenResult><WebIdentityToken>%s</WebIdentityToken><Expiration>%s</Expiration></GetWebIdentityTokenResult><ResponseMetadata><RequestId>fixture</RequestId></ResponseMetadata></GetWebIdentityTokenResponse>`,
			identity, time.Now().Add(5*time.Minute).UTC().Format(time.RFC3339))
	}))
	t.Cleanup(sts.Close)
	isolated := t.TempDir()
	env := []string{
		"AGENT_SECRETS_MACHINE_IDENTITY=aws", "AGENT_SECRETS_SESSION=example-ec2-session",
		"AWS_REGION=", "AWS_DEFAULT_REGION=", "AWS_PROFILE=", "AWS_DEFAULT_PROFILE=",
		"AWS_ACCESS_KEY_ID=", "AWS_SECRET_ACCESS_KEY=", "AWS_SESSION_TOKEN=", "AWS_ROLE_ARN=", "AWS_WEB_IDENTITY_TOKEN_FILE=",
		"AWS_SHARED_CREDENTIALS_FILE=" + filepath.Join(isolated, "credentials"), "AWS_CONFIG_FILE=" + filepath.Join(isolated, "config"),
		"AWS_EC2_METADATA_DISABLED=false", "AWS_EC2_METADATA_SERVICE_ENDPOINT=" + imds.URL, "AWS_ENDPOINT_URL_STS=" + sts.URL,
	}
	binary := buildAgentSecrets(t)
	run := func(aud string) (string, string, int) {
		t.Helper()
		return runAgentSecrets(t, binary, rig.BrokerURL, t.TempDir(), append(env, "AGENT_SECRETS_MACHINE_AUDIENCE="+aud),
			"request", profile, "--reason", "exercise the EC2 role")
	}
	if _, stderr, status := run(""); status == 0 || !strings.Contains(stderr, "AGENT_SECRETS_MACHINE_AUDIENCE") || issued.Load() != 0 {
		t.Fatalf("an AWS identity with no audience returned exit %d, stderr %q and %d issued tokens", status, stderr, issued.Load())
	}
	if _, stderr, status := runAgentSecrets(t, binary, "http://broker.invalid", t.TempDir(),
		append(env, "AGENT_SECRETS_MACHINE_AUDIENCE="+audience), "request", profile); status == 0 ||
		!strings.Contains(stderr, "must use HTTPS") || issued.Load() != 0 {
		t.Fatalf("a network HTTP broker returned exit %d, stderr %q and %d issued tokens", status, stderr, issued.Load())
	}
	stdout, stderr, status := run(audience)
	if strings.Contains(stdout+stderr, identity) || strings.Contains(stdout+stderr, secret) {
		t.Fatal("the AWS identity token or a private value reached the CLI output")
	}
	if status != 0 || !strings.Contains(stdout, "state: granted") {
		t.Fatalf("request via the EC2 role returned exit %d, stdout %q, stderr %q", status, stdout, stderr)
	}
	requests := rig.Requests()
	if issued.Load() != 1 || rig.Trades() != 1 || len(requests) != 1 || requests[0].Service != "dispatch-writer" || len(requests[0].Profiles) != 1 || requests[0].Profiles[0] != profile {
		t.Fatalf("wanted one regional STS token, one broker trade and a grant request from the authenticated service, got %d tokens, %d trades and %+v", issued.Load(), rig.Trades(), requests)
	}
	refuse.Store(true)
	stdout, stderr, status = run(audience)
	if strings.Contains(stdout+stderr, identity) || strings.Contains(stdout+stderr, secret) {
		t.Fatal("an STS error exposed a token or a private value")
	}
	if status == 0 || !strings.Contains(stderr, "GetWebIdentityToken") || rig.Trades() != 1 {
		t.Fatalf("a rejected STS request returned exit %d and stderr %q, with %d broker trades", status, stderr, rig.Trades())
	}
}
