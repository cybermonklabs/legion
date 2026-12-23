//go:build unix

package natscallout

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheServiceRefusesAVerifierThatUsesTheDecisionBudget(t *testing.T) {
	t.Parallel()
	const token = "daemon-token"
	for _, slow := range []bool{false, true} {
		name := "returns while the budget is available"
		if slow {
			name = "waits until the budget is spent"
		}
		t.Run(name, func(t *testing.T) {
			now := time.Now()
			fake := clocktest.New(now)
			keys := testnats.NewCalloutKeys(t)
			url := testnats.StartWithCallout(t, keys)
			registry := metrics.New()
			entered := make(chan struct{})
			startService(t, url, keys, Deps{
				Clock:   fake,
				Metrics: NewMetrics(registry),
				ServiceToken: func(ctx context.Context, _ string) (identity.Caller, error) {
					if slow {
						close(entered)
						select {
						case <-ctx.Done():
							return identity.Caller{}, ctx.Err()
						case <-t.Context().Done():
							return identity.Caller{}, t.Context().Err()
						}
					}
					return identity.Caller{Account: inCluster(daemonAccount), IssuedAt: now, Expiry: now.Add(time.Hour)}, nil
				},
			}, Decide)
			if !slow {
				_, err := connectWithServiceToken(t, url, token)
				require.NoError(t, err)
				return
			}
			result := make(chan error, 1)
			go func() {
				_, err := connectWithServiceToken(t, url, token)
				result <- err
			}()
			testwait.Receive(t, "slow verifier to enter", entered)
			fake.Advance(decideBudget)
			require.ErrorIs(t, testwait.Receive(t, "the authorization refusal", result), nats.ErrAuthorization)
			testwait.Eventually(t, "a decision to be counted", func() bool { return decisionCounts(t, registry) != "" })
			require.Equal(t, 1, refusedFor(t, registry, labelBudget))
		})
	}
}

// unsignedServiceToken is a platform identity token naming account and lapsing after life, which
// the stubs above read without verifying.
func unsignedServiceToken(account string, life time.Duration) string {
	return unsignedServiceTokenUntil(account, time.Now().Add(life))
}

// unsignedServiceTokenUntil is a platform identity token naming account, issued now and lapsing at
// exp, which its exp claim names in whole seconds (exp.Unix()).
func unsignedServiceTokenUntil(account string, exp time.Time) string {
	encode := func(value any) string {
		raw, _ := json.Marshal(value)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	return strings.Join([]string{
		encode(map[string]string{"alg": "none"}),
		encode(map[string]any{"sub": account, "iat": time.Now().Unix(), "exp": exp.Unix()}),
		"unsigned",
	}, ".")
}
