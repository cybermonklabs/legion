package ciphertoken

import (
	"context"
	"net/http"
	"time"

	"golang.org/x/oauth2"
)

func SetElapsed(v *Verifier, elapsed func() time.Duration) { v.elapsed = elapsed }

func SetCacheCapacity(v *Verifier, capacity int) { v.cache = newAnswerCache(capacity) }

func RetainedAnswers(v *Verifier) int {
	v.cache.mu.Lock()
	defer v.cache.mu.Unlock()
	return v.cache.retained
}

func LockCache(v *Verifier) (unlock func()) {
	v.cache.mu.Lock()
	return v.cache.mu.Unlock
}

func SetIntrospectionTransportForTest(v *Verifier, transport http.RoundTripper) {
	v.http.Transport = transport
}

func SetMetadataReadForTest(account *GoogleAccount, read func(context.Context, string) (string, error)) {
	account.metadataToken = read
}

func RenewForTest(account *GoogleAccount) (string, error) { return account.renew() }

func SetMintBearerForTest(account *GoogleAccount, bearer string) {
	account.accessOnce.Do(func() {
		account.access = oauth2.StaticTokenSource(&oauth2.Token{AccessToken: bearer})
	})
}
