//go:build censusautomation

package integration_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/http"
	"os/exec"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/boot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/natscallout"
	"github.com/stretchr/testify/require"
	iamcredentials "google.golang.org/api/iamcredentials/v1"

	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/censusfixturetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsholdwire"
)

func TestOperatorCensusVerifiesTheRowTheRouteAnswersIt(t *testing.T) {
	t.Parallel()
	operatorCensus := integrationBinary(t, cmdtest.Command{Name: "operatorcensus", Dir: "./operatorcensus"})
	readerCLI := integrationCLI(t)
	r := newRig(t)
	gate := gateServer(t)
	_, stranger, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	for _, tc := range []struct {
		name        string
		reader      bool
		account     string
		forged      bool
		wantStatus  int
		wantRefusal string
		wantReason  string
		wantMessage string
		wantReads   int
		wantJobs    int
	}{
		{name: "the operator's signed row reads", account: operatorName, wantStatus: http.StatusOK, wantReads: 2, wantJobs: 1},
		{name: "the operator's row with a forged signature gives no reading", account: operatorName, forged: true, wantStatus: http.StatusConflict, wantRefusal: "bad_signature", wantReason: "hold_unreadable", wantMessage: "broker hold read was refused with HTTP 409", wantReads: 1},
		{name: "the reader's forged row gives the route's refusal", reader: true, forged: true, wantStatus: http.StatusConflict, wantRefusal: "bad_signature", wantReason: "hold_unreadable", wantMessage: "broker hold read was refused with HTTP 409", wantReads: 1},
		{name: "a TokenRequest token for another ServiceAccount is not the operator's", account: "someone-else", wantStatus: http.StatusForbidden, wantRefusal: "not_operator", wantReason: "hold_unreadable", wantMessage: "broker hold read was refused with HTTP 403", wantReads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := r.holdKey
			if tc.forged {
				key = stranger
			}
			row := r.storeRow(t, "released", 2*time.Hour, key)
			fixture := r.fixture(t, nil)
			handler, brokerURL := r.broker(t, true, nil)
			before := databaseNow(t, r.pool)
			var stdout []byte
			if tc.reader {
				stdout = readCensus(t, readerCLI, fixture, brokerURL, fixture.ReaderServiceAccount, fixture.BrokerAudience)
			} else {
				stdout = readOperatorCensus(t, operatorCensus, fixture, brokerURL, tc.account, base64.RawURLEncoding.EncodeToString(r.holdPublic))
			}
			after := databaseNow(t, r.pool)
			answers := handler.responses()

			requireRouteAnswer(t, answers, tc.wantReads, tc.wantStatus, tc.wantRefusal)
			reason := requireCensusReason(t, stdout, tc.wantReason, tc.wantMessage)
			if tc.reader {
				requireCLIOutputConsumers(t, gate, tc.name, stdout, reason)
			}

			require.Len(t, answers, tc.wantReads)
			for _, answer := range answers {
				require.Equal(t, tc.wantStatus, answer.status, "%s", answer.body)
				if answer.status == http.StatusOK {
					requireStoredWire(t, answer.body, row, before, after)
				}
			}
			require.Equal(t, censusfixturetest.Effects{Jobs: tc.wantJobs, Mints: tc.wantReads, Deletes: tc.wantJobs}, fixture.Effects())
			var wantRequests []censusfixturetest.TokenRequest
			if !tc.reader {
				for range tc.wantReads {
					wantRequests = append(wantRequests, censusfixturetest.TokenRequest{Namespace: operatorNamespace, Name: tc.account, Audiences: []string{natsAudience}, ExpirationSeconds: 3600})
				}
			}
			require.Equal(t, wantRequests, fixture.TokenRequests())
			for _, token := range fixture.MintedTokens() {
				require.NotContains(t, string(stdout), token)
			}
		})
	}
}

func readOperatorCensus(t *testing.T, binary string, fixture *censusfixturetest.Fixture, brokerURL, account, verifyKeys string, extra ...string) []byte {
	t.Helper()
	command := exec.CommandContext(testwait.Context(t), binary, append([]string{
		"--kubeconfig", fixture.KubeconfigFile, "--hub-namespace", "hub", "--census-namespace", "census", "--statefulset", "hub",
		"--broker-url", brokerURL, "--credentials-file", fixture.CredentialsFile, "--reader-service-account", fixture.ReaderServiceAccount,
		"--broker-audience", natsAudience, "--run-id", runID, "--attempt", attempt, "--commit", commit,
		"--operator-namespace", operatorNamespace, "--operator-service-account", account, "--hold-verify-keys", verifyKeys}, extra...)...)
	command.Env = childEnvironment(fixture.Env())
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	require.NoError(t, command.Run(), "stdout %s\nstderr %s", stdout.String(), stderr.String())
	for _, token := range fixture.MintedTokens() {
		require.NotContains(t, stderr.String(), token)
	}
	return stdout.Bytes()
}

func TestEveryAdmittedRoleUsesVerifiedSnapshotsThroughProductionMiddleware(t *testing.T) {
	t.Parallel()
	binary := integrationCLI(t)
	operatorBinary := integrationBinary(t, cmdtest.Command{Name: "operatorcensus", Dir: "./operatorcensus"})
	for _, role := range []string{"Google listed reader", "Google operator", "Kubernetes operator", "overlapping Google operator and reader"} {
		t.Run(role, func(t *testing.T) {
			r := newRig(t)
			kubernetesOperator := role == "Kubernetes operator"
			audience := readerAudience
			if role == "Google operator" || role == "overlapping Google operator and reader" {
				services, err := config.ParseNATSServices("operator/-/*=google:"+reader, boot.Settings{})
				require.NoError(t, err)
				r.operator = services[0]
				r.natsTokens = natscallout.PlatformTokens{Verifiers: []identity.CallerVerifier{r.googleNATS}}
				audience = natsAudience
				if role == "overlapping Google operator and reader" {
					r.apiCallers = []identity.CallerVerifier{r.googleNATS}
				}
				if role == "Google operator" {
					r.readers = nil
				}
			}
			for _, valid := range []bool{true, false} {
				t.Run(fmt.Sprintf("valid=%v", valid), func(t *testing.T) {
					key := r.holdKey
					if !valid {
						_, other, err := ed25519.GenerateKey(rand.Reader)
						require.NoError(t, err)
						key = other
					}
					row := r.storeRow(t, "released", 2*time.Hour, key)
					fixture := r.fixture(t, nil)
					fixture.BrokerAudience = audience
					handler, brokerURL := r.broker(t, true, nil)
					before := databaseNow(t, r.pool)
					var stdout []byte
					if kubernetesOperator {
						stdout = readOperatorCensus(t, operatorBinary, fixture, brokerURL, operatorName, base64.RawURLEncoding.EncodeToString(r.holdPublic))
					} else {
						stdout = readCensus(t, binary, fixture, brokerURL, reader, audience)
					}
					after := databaseNow(t, r.pool)
					if valid {
						requireCensusReason(t, stdout, "", "")
						require.Len(t, handler.responses(), 2)
						for _, got := range handler.responses() {
							require.Equal(t, []string{"1"}, got.requestVersion)
							require.Equal(t, []string{"1"}, got.ack)
							requireStoredWire(t, got.body, row, before, after)
						}
					} else {
						requireCensusReason(t, stdout, "hold_unreadable", "HTTP 409")
						requireRouteAnswer(t, handler.responses(), 1, http.StatusConflict, "bad_signature")
						require.Zero(t, fixture.Effects().Jobs)
						if role != "Google listed reader" {
							var token string
							if kubernetesOperator {
								minted := fixture.MintedTokens()
								token = minted[len(minted)-1]
							} else {
								token = mintReaderToken(t, fixture, iamcredentials.GenerateIdTokenRequest{Audience: audience, IncludeEmail: true})
							}
							status, body := requestHoldRoute(t, brokerURL, token, nil)
							require.Equal(t, http.StatusOK, status, "legacy operator GET remains unverified")
							read, _, err := natsholdwire.DecodeRead(body)
							require.NoError(t, err)
							require.Equal(t, row.signature, read.Sig)
						}
					}
				})
			}
		})
	}
}

func TestAHubIsReadInAHoldOnlyWhereTheListingMarksItsBuild(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	row := r.storeRow(t, "held", 2*time.Hour, r.holdKey)
	for _, listing := range []struct {
		name            string
		flags           []string
		reason, message string
	}{
		{name: "the compiled listing", reason: "server_build", message: "server hub-2 build 2.15.4 at commit abc1234 does not carry fix-closed-client-teardown"},
		{name: "a listing that marks the build", flags: []string{"-tags", "hubruletest"}},
	} {
		t.Run(listing.name, func(t *testing.T) {
			binary := integrationBinary(t, cmdtest.Command{Name: "operatorcensus", Dir: "./operatorcensus", Flags: listing.flags})
			fixture := r.fixture(t, nil)
			handler, brokerURL := r.broker(t, true, nil)
			before := databaseNow(t, r.pool)
			stdout := readOperatorCensus(t, binary, fixture, brokerURL, operatorName, base64.RawURLEncoding.EncodeToString(r.holdPublic), "--hold-id", "previous-hold")
			after := databaseNow(t, r.pool)
			requireCensusReason(t, stdout, listing.reason, listing.message)
			requireRouteAnswer(t, handler.responses(), 2, http.StatusOK, "")
			for _, answer := range handler.responses() {
				requireStoredWire(t, answer.body, row, before, after)
			}
			require.Equal(t, censusfixturetest.Effects{Jobs: 1, Mints: 2, Deletes: 1}, fixture.Effects())
		})
	}
}

func TestOperatorLocalKeysStillRefuseABrokerTrustedRow(t *testing.T) {
	t.Parallel()
	binary := integrationBinary(t, cmdtest.Command{Name: "operatorcensus", Dir: "./operatorcensus"})
	for _, localMatches := range []bool{true, false} {
		t.Run(fmt.Sprintf("local-key-matches=%v", localMatches), func(t *testing.T) {
			r := newRig(t)
			r.storeRow(t, "released", 2*time.Hour, r.holdKey)
			local := r.holdPublic
			if !localMatches {
				var err error
				local, _, err = ed25519.GenerateKey(rand.Reader)
				require.NoError(t, err)
			}
			fixture := r.fixture(t, nil)
			handler, brokerURL := r.broker(t, true, nil)
			stdout := readOperatorCensus(t, binary, fixture, brokerURL, operatorName, base64.RawURLEncoding.EncodeToString(local))
			reads := 1
			if localMatches {
				reads = 2
				requireCensusReason(t, stdout, "", "")
			} else {
				requireCensusReason(t, stdout, "hold_unreadable", "operator's hold verify keys")
			}
			requireRouteAnswer(t, handler.responses(), reads, http.StatusOK, "")
			require.Len(t, handler.responses(), reads)
		})
	}
}
