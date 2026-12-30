//go:build testhooks

package apitest

import (
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const DocumentSocketPerson = "alice@d.example"

type DocumentSocketRigConfig struct {
	Verifier          []func(*ciphertoken.Options)
	ServiceAccounts   bool
	BrokerTokenServer bool
	Ahead             time.Duration
}

func BrokerTokenOptions(options ...func(*ciphertoken.Options)) func(*DocumentSocketRigConfig) {
	return func(config *DocumentSocketRigConfig) { config.Verifier = append(config.Verifier, options...) }
}

type CountedLogins struct {
	identity.Identity
	Looked, resolved, refused atomic.Int64
	ended                     atomic.Bool
	afterEnd                  atomic.Int64
}

func (c *CountedLogins) Login(r *http.Request) (string, error) {
	c.Looked.Add(1)
	if c.ended.Load() {
		c.afterEnd.Add(1)
	}
	email, err := c.Identity.Login(r)
	if err != nil {
		c.refused.Add(1)
	} else {
		c.resolved.Add(1)
	}
	return email, err
}

func (c *CountedLogins) End() { c.ended.Store(true) }

func (c *CountedLogins) returned() int64 { return c.resolved.Load() + c.refused.Load() }

func ResolvedThrough(t *testing.T, fake *clocktest.Fake, first time.Time, n int, every time.Duration, logins *CountedLogins) time.Time {
	t.Helper()
	looked, refused := logins.Looked.Load(), logins.refused.Load()
	next := DriveHeartbeats(t, fake, first, n, every, 1)
	WaitUntil(t, fmt.Sprintf("the lookups of the socket's caller by the %d checks the row moved through to return", n), func() bool {
		return logins.returned() >= looked+int64(n)
	})
	if refusals := logins.refused.Load() - refused; refusals != 0 {
		t.Fatalf("%d of the lookups by the %d checks the row moved through refused the socket's caller, want none: the caller has not ended", refusals, n)
	}
	return next
}

func ClosesAtTheNextLookup(t *testing.T, fake *clocktest.Fake, next time.Time, logins *CountedLogins, what string, open func() (bool, string), awaitClosed func()) {
	t.Helper()
	logins.End()
	if isOpen, how := open(); !isOpen {
		t.Fatalf("%s ended (%s) with the server's clock at the last check before its caller's end, short of the check after, want it open until that check", what, how)
	}
	looked, refused := logins.Looked.Load(), logins.refused.Load()
	fake.Set(next)
	WaitUntil(t, "the lookup of the caller of "+what+" by the first check after the caller's end to return", func() bool {
		return logins.returned() >= looked+1
	})
	if logins.refused.Load() == refused {
		t.Fatalf("%s: the first check after its caller's end found the caller still resolving, want it refused", what)
	}
	awaitClosed()
	if after := logins.afterEnd.Load(); after != 1 {
		t.Fatalf("%s closed after %d lookups of its caller that started once the caller had ended, want one, the check's after the end: "+
			"more says the socket outlived a lookup made after the end, none that the close was not that check's", what, after)
	}
}

type VerifierClock struct {
	Fake  *clocktest.Fake
	Reads atomic.Int64

	mu   sync.Mutex
	from time.Time
	held chan struct{}
	t    *testing.T
}

func (c *VerifierClock) Now() time.Time {
	now := c.Fake.Now()
	c.Reads.Add(1)
	c.mu.Lock()
	held, owner := c.held, c.t
	if c.from.IsZero() || now.Before(c.from) {
		held = nil
	}
	c.mu.Unlock()
	if held != nil {
		if _, released := testwait.Within(held, DocumentSocketTestWait); !released {
			owner.Error("the credential check fixture did not release its verifier clock")
		}
	}
	return now
}

func (c *VerifierClock) Hold(t *testing.T, from time.Time) (release func()) {
	t.Helper()
	held := make(chan struct{})
	release = sync.OnceFunc(func() { close(held) })
	testcleanup.Add(t, release)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.from, c.held, c.t = from, held, t
	return release
}

func PresentedHeaders(presented *http.Request) http.Header {
	headers := http.Header{}
	headers.Set("Authorization", presented.Header.Get("Authorization"))
	headers.Set("DPoP", presented.Header.Get("DPoP"))
	return headers
}
