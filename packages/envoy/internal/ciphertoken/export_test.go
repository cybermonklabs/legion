package ciphertoken

import (
	"context"
	"net/http"
	"time"

	"golang.org/x/oauth2"
)

// SetElapsed has v measure each answer's deadline on elapsed in place of the time since New read
// Options.Now (Verifier.elapsed), for a test that moves the clock the deadlines run on apart from
// the one the address buckets read: a step of the wall clock with the monotonic one standing
// still, as Go's time.Now readings subtract by their monotonic part, which one Options.Now cannot
// model (clocktest.Fake.StepWall says why). Call it before v serves anything.
func SetElapsed(v *Verifier, elapsed func() time.Duration) { v.elapsed = elapsed }

// SetCacheCapacity gives v an empty cache retaining at most capacity answers in place of
// CacheCapacity, and as many tokens' keys in each of its halves, for a test that fills a cache it can
// count past, or one whose verifier keeps no answer at all (capacity 0). Call it before v serves anything.
func SetCacheCapacity(v *Verifier, capacity int) {
	v.cache, v.keys.capacity = newAnswerCache(capacity), capacity
}

// RetainedAnswers is how many answers v's cache retains now, ended ones it has not dropped yet
// included.
func RetainedAnswers(v *Verifier) int {
	v.cache.mu.Lock()
	defer v.cache.mu.Unlock()
	return v.cache.retained
}

// LockCache holds v's cache's lock until the unlock it returns is called, for a test whose request
// has to wait on that lock in its cache lookup, as a lookup does among many at once.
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
