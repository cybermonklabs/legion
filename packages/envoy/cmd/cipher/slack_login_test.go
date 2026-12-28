package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	awsSDK "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/kmssign/kmssigntest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/aws/awstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type slackCLITransport func(*http.Request) (*http.Response, error)

func (fn slackCLITransport) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestSlackLoginReleasedToItsRequesterAndRefusedToAnother(t *testing.T) {
	// Not parallel: the AWS client and in-process CLI's stdin and identity are test fixtures set for the process.
	const (
		name      = "SLACK_MCP"
		requester = "maia@example.org"
		other     = "rowan@example.org"
		seed      = `{"client_id":"1000000000000.2000000000000","token_url":"https://slack.com/api/oauth.v2.user.access","resource":"https://mcp.slack.com","refresh_token":"xoxe-1-test"}`
		keyName   = "projects/acme/locations/global/keyRings/broker/cryptoKeys/login-chains"
		access    = "xoxe.xoxp-A1"
	)
	var exchanges, authChecks atomic.Int32
	slack := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/oauth.v2.user.access":
			exchanges.Add(1)
			if r.ParseForm() != nil || r.PostForm.Get("refresh_token") != "xoxe-1-test" {
				t.Error("refresh did not use the newly stored seed")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = io.WriteString(w, `{"ok":true,"access_token":"`+access+`","refresh_token":"xoxe-1-fixture-next","expires_in":43200}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/auth.test":
			authChecks.Add(1)
			if r.Header.Get("Authorization") != "Bearer "+access {
				t.Error("auth.test did not receive the issued token")
			}
			_, _ = io.WriteString(w, `{"ok":true,"team_id":"T0TEST","user_id":"U0TEST"}`)
		default:
			t.Error("unexpected Slack request")
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(slack.Close)
	endpoint, err := url.Parse(slack.URL)
	if err != nil {
		t.Fatal(err)
	}
	kms := kmssigntest.Start(t)
	kms.AddSealingKey(keyName)
	minter := &secrets.SlackLogin{
		Sealer: kms.Client().Sealer(keyName), AuthTestURL: slack.URL + "/api/auth.test", WaitArm: testwait.BoundArm(t),
		HTTP: &http.Client{Transport: slackCLITransport(func(r *http.Request) (*http.Response, error) {
			clone := r.Clone(r.Context())
			clone.URL.Scheme, clone.URL.Host = endpoint.Scheme, endpoint.Host
			return slack.Client().Transport.RoundTrip(clone)
		})},
	}
	rig, local := awsRig(t, ciphertest.WithMinters(map[string]requests.TypeMinter{policy.TypeSlackLogin: {Mint: minter.Mint, Metadata: minter.Metadata}}))
	minter.Chains = rig.Store.SecretStoreDatabase()
	rig.Operator = requester
	secret := awstest.Secret(name, requester, policy.TierHuman, strings.ReplaceAll(seed, "xoxe-1-test", "xoxe-1-old"))
	secret.Tags[policy.TagRequesters] = requester
	secret.Tags[policy.TagType] = policy.TypeSlackLogin
	secret.Tags[policy.TagDefaultGrant] = policy.DefaultGrantSession
	secret.Tags[policy.TagRollbackGuard] = policy.RollbackGuardValue
	local.Put(secret)
	stores := newTestStores(t)
	awstest.Use(t, &stores.aws, local, testAccount, adaSignIn)
	t.Setenv("AGENT_SECRETS_URL", rig.URL)
	useRigSession(t, rig)
	useStdin(t, seed)
	stdout, stderr, code := runSecretOn(t, stores, "set", name)
	if code != 0 || !strings.Contains(stdout, "broker: serving "+name) {
		t.Fatalf("valid seed set: status %d: %s", code, stderr)
	}
	readValue := func() *secretsmanager.GetSecretValueOutput {
		t.Helper()
		value, err := local.GetSecretValue(t.Context(), &secretsmanager.GetSecretValueInput{SecretId: awsSDK.String(policytest.ID(name))})
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	version := readValue().VersionId
	useStdin(t, `{"refresh_token":"x"}`)
	_, stderr, code = runSecretOn(t, stores, "set", name)
	if code != 2 || !strings.Contains(stderr, "decode Slack login secret") || !strings.Contains(stderr, "nothing is written") {
		t.Fatalf("malformed seed set: status %d: %s", code, stderr)
	}
	if after := readValue(); awsSDK.ToString(after.VersionId) != awsSDK.ToString(version) || awsSDK.ToString(after.SecretString) != seed {
		t.Fatal("malformed seed changed the stored version or value")
	}
	binary := buildRecordingBackoff(t)
	patient := []string{peerPatienceEnv + "=" + chainPeerPatience}
	requesterDir := os.Getenv("AGENT_SECRETS_KEY_DIR")
	args := []string{name, "--reason", "t", "--wait", "0s", "--", "sh", "-c", `printf %s "$SLACK_MCP"`}
	_, stderr, code = runAgentSecrets(t, binary, rig.URL, requesterDir, patient, args...)
	if code != 75 || exchanges.Load() != 0 {
		t.Fatalf("before approval: expected exit 75 and no Slack refresh; exit %d: %s", code, stderr)
	}
	stdout, _, code = runAgentSecrets(t, binary, rig.URL, requesterDir, patient, "request", name, "--reason", "t", "--json")
	var pending RequestResult
	if code != 75 || json.Unmarshal([]byte(stdout), &pending) != nil || pending.State != "pending" || pending.RecordID == nil || pending.LifetimeSeconds != nil {
		t.Fatalf("request did not report a pending session grant: status %d", code)
	}
	rig.Decide(t, *pending.RecordID, true)
	stdout, stderr, code = runAgentSecrets(t, binary, rig.URL, requesterDir, patient, args...)
	if code != 0 || stdout != access {
		t.Fatalf("approved request did not release the expected token: status %d: %s", code, stderr)
	}
	if exchanges.Load() != 1 || authChecks.Load() != 1 {
		t.Fatal("approved request did not refresh and check the token once")
	}
	enrollment, key := rig.NewSession(t, other)
	otherDir := writeKeyDir(t, key, enrollment)
	stdout, stderr, code = runAgentSecrets(t, binary, rig.URL, otherDir, patient, args...)
	if code != 77 || stdout != "" || !strings.Contains(stderr, name+": requester-not-listed") {
		t.Fatalf("unlisted requester was not refused: status %d: %s", code, stderr)
	}
	if exchanges.Load() != 1 || authChecks.Load() != 1 {
		t.Fatal("unlisted requester reached Slack")
	}
}
