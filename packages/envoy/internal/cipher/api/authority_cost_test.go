package api_test

import (
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func TestAuthorityCost(t *testing.T) {
	b := newHoldBroker(t)
	m := b.login(t, servedBob, "revocation-bound-host")
	token := b.exchangeFor(t, m, "ses-revocation-bound")
	answer := introspectAt(t, http.DefaultClient, b.URL, b.uiToken, token)
	claims := oauthwire.Claims{
		Person: answer.Person, Service: answer.Service, ProjectScope: answer.ProjectScope, Projects: answer.Projects,
		Owner: answer.Owner, BindingGeneration: answer.BindingGeneration, PersonPod: answer.PersonPod, CredentialID: answer.SignIn,
	}
	scopes := strings.Fields(answer.Scope)
	got, err := oauthwire.Authority(claims, scopes)
	if err != nil || len(answer.Authority) == 0 || string(got) != string(answer.Authority) {
		t.Fatalf("Authority of the token's claims = %s (%v), the broker answered %s", got, err, answer.Authority)
	}
	t.Logf("authority %d bytes, scopes %v, scope %s, projects %d, cpus %d", len(got), scopes, answer.ProjectScope, len(answer.Projects), runtime.NumCPU())
	measure := func(name string) {
		const n = 1_000_000
		took := make([]time.Duration, n)
		for i := range took {
			started := time.Now()
			_, _ = oauthwire.Authority(claims, scopes)
			took[i] = time.Since(started)
		}
		slices.Sort(took)
		p99 := took[n*99/100]
		t.Logf("RESULT %s: calls %d p50 %v p99 %v p99.99 %v max %v", name, n, took[n/2], p99, took[n*9999/10000], took[n-1])
		if p99 > 10*time.Millisecond {
			t.Errorf("%s: p99 %v, want at most 10ms", name, p99)
		}
	}
	measure("alone")
	var stop atomic.Bool
	defer stop.Store(true)
	for range 3 * runtime.NumCPU() {
		go func() {
			for !stop.Load() {
				_, _ = oauthwire.Authority(claims, scopes)
			}
		}()
	}
	measure("beside three busy goroutines for each CPU")
}
