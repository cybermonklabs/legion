//go:build censusautomation

package integration_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"os/exec"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/censusfixturetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestOperatorCensusVerifiesTheRowTheRouteAnswersIt(t *testing.T) {
	t.Parallel()
	operatorCensus := integrationBinary(t, cmdtest.Command{Name: "operatorcensus", Dir: "./operatorcensus", Flags: []string{"-tags", "hubruletest"}})
	readerCLI := integrationCLI(t, "-tags", "hubruletest")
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
		{name: "the operator's row with a forged signature gives no reading", account: operatorName, forged: true, wantStatus: http.StatusOK, wantReason: "hold_unreadable", wantMessage: "broker hold row does not verify against the operator's hold verify keys", wantReads: 1},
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

func readOperatorCensus(t *testing.T, binary string, fixture *censusfixturetest.Fixture, brokerURL, account, verifyKeys string) []byte {
	t.Helper()
	command := exec.CommandContext(testwait.Context(t), binary,
		"--kubeconfig", fixture.KubeconfigFile, "--hub-namespace", "hub", "--census-namespace", "census", "--statefulset", "hub",
		"--broker-url", brokerURL, "--credentials-file", fixture.CredentialsFile, "--reader-service-account", fixture.ReaderServiceAccount,
		"--broker-audience", natsAudience, "--run-id", runID, "--attempt", attempt, "--commit", commit,
		"--operator-namespace", operatorNamespace, "--operator-service-account", account, "--hold-verify-keys", verifyKeys)
	command.Env = childEnvironment(fixture.Env())
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	require.NoError(t, command.Run(), "stdout %s\nstderr %s", stdout.String(), stderr.String())
	for _, token := range fixture.MintedTokens() {
		require.NotContains(t, stderr.String(), token)
	}
	return stdout.Bytes()
}
