//go:build unix

package natscallout

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/natsgrant"
)

// Each row goes through Decide, admit and the signed answer, not serviceGrant alone.
// The source inventory refuses a new service kind with no explicit row.
func TestTheAuthServiceGivesEachListenerTheRoleBucketPurge(t *testing.T) {
	t.Parallel()
	const purge = "$JS.API.STREAM.PURGE.KV_envoy_roles"
	rows := map[config.NATSServiceKind]bool{
		config.NATSDispatch:          false,
		config.NATSListener:          true,
		config.NATSWebhookListener:   true,
		config.NATSEdgeListener:      false,
		config.NATSDaemon:            false,
		config.NATSMeasure:           false,
		config.NATSJSRead:            false,
		config.NATSProofFrontier:     false,
		config.NATSStepDown:          false,
		config.NATSOSSVFind:          false,
		config.NATSOSSVFindConsumers: false,
		config.NATSTopology:          false,
		config.NATSConsumerAge:       false,
		config.NATSProbe:             false,
		config.NATSOperator:          false,
	}
	kinds := declaredValues[config.NATSServiceKind](t, kindConversion)
	require.Len(t, rows, len(kinds))
	issuer, err := nkeys.CreateAccount()
	require.NoError(t, err)
	user, err := nkeys.CreateUser()
	require.NoError(t, err)
	userKey, err := user.PublicKey()
	require.NoError(t, err)
	now := time.Now()
	for _, kind := range kinds {
		want, listed := rows[kind]
		require.True(t, listed, "no purge-grant row for %s", kind)
		t.Run(string(kind), func(t *testing.T) {
			account := "system:serviceaccount:example-ns:example-" + string(kind)
			machine, scope := "-", "*"
			switch kind {
			case config.NATSDispatch, config.NATSListener, config.NATSWebhookListener, config.NATSEdgeListener:
				machine = "example-hub"
			}
			if kind == config.NATSEdgeListener || kind == config.NATSProofFrontier {
				scope = "ACME"
			}
			entries, err := config.ParseNATSServices(string(kind)+"/"+machine+"/"+scope+"="+account, boot.Settings{})
			require.NoError(t, err)
			require.Len(t, entries, 1)
			entry := entries[0]
			phases := []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased}
			if kind == config.NATSOperator {
				phases = declaredValues[natsgrant.OperatorPhase](t, noConversion)
			}
			for index, phase := range phases {
				t.Run(string(phase), func(t *testing.T) {
					deps := Deps{Now: func() time.Time { return now }, ServiceToken: serviceTokens(map[string]platformToken{
						"token": {account: account, issued: now, expiry: now.Add(time.Hour)},
					})}
					if kind == config.NATSOperator {
						signer := newHoldSigner(t)
						stub := &holdStub{}
						stub.set(rowOf(signer.reading(t, uint64(index+1), phase, "hold-1")))
						deps.Hold = NewHoldView(stub.read, signer.HoldKeys, nil, nil)
					}
					req := serviceRequest("token")
					req.User, req.UserNkey = entry.User(), userKey
					decision, err := Decide(t.Context(), deps, []config.NATSService{entry}, req)
					require.NoError(t, err, "%s/%s", kind, phase)
					encoded, err := encodeAnswer(issuer, req, decision, nil)
					require.NoError(t, err)
					answer, err := jwt.DecodeAuthorizationResponseClaims(encoded)
					require.NoError(t, err)
					require.Empty(t, answer.Error)
					claims, err := jwt.DecodeUserClaims(answer.Jwt)
					require.NoError(t, err)
					allows := slices.ContainsFunc(claims.Pub.Allow, func(pattern string) bool { return natsserver.SubjectMatchesFilter(purge, pattern) })
					denies := slices.ContainsFunc(claims.Pub.Deny, func(pattern string) bool { return natsserver.SubjectMatchesFilter(purge, pattern) })
					require.Equal(t, want, allows && !denies, fmt.Sprintf("%s/%s's encoded answer", kind, phase))
				})
			}
		})
	}
}
