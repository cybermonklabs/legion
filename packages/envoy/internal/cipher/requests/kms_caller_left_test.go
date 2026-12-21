package requests_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/kmssign/kmssigntest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAGitHubAppKMSReleaseWhoseCallerLeftDuringItsSignatureWritesNoFailureLine: a release of a
// github-app-kms profile whose caller goes away while Cloud KMS holds the App's signature is the
// caller's leaving, not a mint failure: Values answers ErrMintFailed and no MintFailedMessage line
// is written. Cloud KMS's client names the gRPC code of the call it cancelled in text alone, so the
// minter wraps the caller's leaving itself.
//
// The named revert: answer the signature's error as it is, and the release writes "broker: mint
// failed ... class=upstream" at ERROR for its caller's leaving.
func TestAGitHubAppKMSReleaseWhoseCallerLeftDuringItsSignatureWritesNoFailureLine(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	kms := kmssigntest.Start(t)
	kms.AddVersion(policytest.FixtureKMSKeyVersion, key)
	service, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(service.Close)
	service.AnswerWith(proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{Installations: map[string]int64{"acme": 41, standInOwner: 42}}).Answer)
	held := memory.New(policytest.TypeSecret("KMS_APP", checkOperator, policy.TierAgent, policy.TypeGitHubAppKMS, policytest.TypeValue(policy.TypeGitHubAppKMS)))
	app := secrets.GitHubApp{Base: service.URL(), KMS: &secrets.KMS{Signers: kms.Client()}, KMSKeyVersions: map[string]string{"KMS_APP": policytest.FixtureKMSKeyVersion}}
	capture := &logtest.Recorder{}
	m := &requests.Machine{
		Store:      st,
		Policy:     policytest.BoundProfiled(t, held, st, policytest.ProfilesFile(`{"name": "GITHUB_KMS", "source": "KMS_APP", "github": {"accounts": ["acme", "ada"], "permissions": {"metadata": "read"}}}`)),
		Secrets:    held,
		PendingTTL: 12 * time.Hour,
		Audience:   checkAudience,
		Skew:       time.Minute,
		Replay:     replayer(st),
		Minters:    map[string]requests.Minter{policy.TypeGitHubAppKMS: app.MintKMS},
		Log:        slog.New(capture),
	}
	m.Chain = requests.NewChainVerifier(st, checkAudience, time.Minute, m.Policy)
	enrollmentID, signing := ciphertest.InsertSession(t, st.Pool, checkOperator)
	signed, err := record.Sign(signing, checkAudience, []record.AuthorizationDetail{{
		Type: record.KindAgentSecret, Identifier: "GITHUB_KMS", Actions: []string{"inject"}, Locations: []string{scopeTarget},
	}}, "read a repository", "", nil, time.Now())
	if err != nil {
		t.Fatalf("sign the request object: %v", err)
	}
	request, err := m.Create(t.Context(), enrollmentID, signed, "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create = %+v, %v; want a grant at once", request, err)
	}
	arrived, release := kms.Hold(policytest.FixtureKMSKeyVersion)
	t.Cleanup(release)
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	ended := make(chan error, 1)
	go func() {
		_, err := m.Values(ctx, *request.GrantID, enrollmentID, requests.ReleaseCall{})
		ended <- err
	}()
	testwait.Receive(t, "Cloud KMS to have the App's signature", arrived)
	leave()
	if err := testwait.Receive(t, "the release to answer", ended); !errors.Is(err, requests.ErrMintFailed) || !errors.Is(err, context.Canceled) {
		t.Fatalf("Values whose caller left during the signature = %v; want ErrMintFailed wrapping the caller's leaving", err)
	}
	for _, r := range capture.Records() {
		if r.Message == requests.MintFailedMessage {
			t.Fatalf("the release whose caller left wrote %q at %s; want no failure line", r.Message, r.Level)
		}
	}
}
