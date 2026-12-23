package main

import (
	"bytes"
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestOAuthProviderSecretUnderATwoPodBootIsFarInsideItsTimeout: two callers running
// oauthstore.Store.Secret at the same moment, as a cold two-pod boot does, meet each other on the
// insert ... on conflict do nothing against the one-row oauth_provider_secret table, where one
// waits on the other's row lock. Each runs under oauthSecretTimeout, the bound the boot reads the
// secret under, and both return the one stored secret: the contention resolves inside the bound
// and neither pod boots with a secret of its own.
func TestOAuthProviderSecretUnderATwoPodBootIsFarInsideItsTimeout(t *testing.T) {
	t.Parallel()
	const pods = 2
	oauthStore := oauthstore.New(storetest.Open(t).Pool)
	ctx := testwait.Context(t)

	var (
		wg      sync.WaitGroup
		release = make(chan struct{})
		secrets [pods][]byte
		errs    [pods]error
	)
	wg.Add(pods)
	for pod := range pods {
		go func() {
			defer wg.Done()
			<-release
			bounded, cancel := context.WithTimeout(ctx, oauthSecretTimeout)
			defer cancel()
			secrets[pod], errs[pod] = oauthStore.Secret(bounded)
		}()
	}
	close(release)
	wg.Wait()

	for pod := range pods {
		if errs[pod] != nil {
			t.Fatalf("pod %d's boot read of the OAuth provider secret under oauthSecretTimeout (%s), with %d pods reading it at once: %v", pod, oauthSecretTimeout, pods, errs[pod])
		}
		if len(secrets[pod]) == 0 {
			t.Fatalf("pod %d's boot read of the OAuth provider secret returned no secret", pod)
		}
	}
	if !bytes.Equal(secrets[0], secrets[1]) {
		t.Fatalf("the %d pods that read the OAuth provider secret at once got different secrets; want the one stored row's", pods)
	}
}

// TestOAuthSecretReadTimeoutKeepsTenSecondsWhenUnset pins oauthSecretReadTimeout: unset it keeps
// oauthSecretTimeout (10 s), at 50ms it returns 500ms (10 units), and at 1s it returns 10s.
func TestOAuthSecretReadTimeoutKeepsTenSecondsWhenUnset(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		testSecond time.Duration
		want       time.Duration
	}{
		{"unset keeps 10s", 0, 10 * time.Second},
		{"50ms scales to 500ms", 50 * time.Millisecond, 500 * time.Millisecond},
		{"1s keeps 10s", time.Second, 10 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := oauthSecretReadTimeout(config.Config{TestSecond: tc.testSecond})
			if got != tc.want {
				t.Fatalf("oauthSecretReadTimeout(TestSecond=%s) = %s, want %s", tc.testSecond, got, tc.want)
			}
		})
	}
}
