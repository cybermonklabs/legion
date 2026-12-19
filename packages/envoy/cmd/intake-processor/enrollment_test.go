package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A broker that cannot read the key set of the token's issuer answers 503 and asks for the wait
// before the next call in Retry-After. The processor's enrollment loop calls it again no sooner
// than that, and no sooner than its own backoff; an answer that asks for no wait, or for less,
// leaves its backoff, and one that asks for more than a minute is read as a minute.
func TestTheEnrollmentWaitsOutABrokersRetryAfter(t *testing.T) {
	t.Parallel()
	const backoff = 5 * time.Second
	for _, row := range []struct {
		name       string
		retryAfter string
		want       time.Duration
	}{
		{"a broker that asks for 30 seconds", "30", 30 * time.Second},
		{"a broker that asks for no wait", "", backoff},
		{"a broker that asks for less than the backoff", "1", backoff},
		{"a broker that asks for more than a minute", "3600", time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if row.retryAfter != "" {
					w.Header().Set("Retry-After", row.retryAfter)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"code":"ISSUER_UNAVAILABLE","message":"the key set of the token's issuer could not be read"}`))
			}))
			t.Cleanup(broker.Close)
			key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			require.NoError(t, err)
			session := cipherclient.NewSessionClient(cipheraddr.New(broker.URL), broker.Client())
			claims := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"system:serviceaccount:intake:envoy-intake-processor","kubernetes.io":{"pod":{"uid":"intake-retry-after-pod"}}}`))
			_, _, err = session.EnrollPod(testwait.Context(t), key, "e30."+claims+".signature", name, nil)
			require.Error(t, err)
			require.Equal(t, row.want, enrollmentRetryWait(err, backoff))
		})
	}
}
