package policy_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
)

// TestTesterRenewedDemandInsideTheDay: a serving broker's check of a github-app-kms value fails at
// its boot and first two reloads (the third failure at 10 minutes), and GitHub then recovers.
//   - request: a request that names the value (RefreshOne, the reread rereadMissing makes) at
//     once; the value should be served.
//   - policy_version: a retag of another secret moves the policy version, and the reload at 15
//     minutes loads it; the value should be checked and served.
func TestTesterRenewedDemandInsideTheDay(t *testing.T) {
	t.Run("request", func(t *testing.T) {
		t.Parallel()
		p := newServingPark(t, parkStore(), policytest.AppProfile("APP_KEY"))
		p.reloadUntil(parkStart.Add(10 * time.Minute))
		before := p.github.total()
		p.github.fail(false)
		lk, err := p.cur.RefreshOne(t.Context(), "APP_KEY")
		_, served := p.cur.Get().Secrets["APP_KEY"]
		t.Logf("TESTER-F1 path=request clock=%s github_before=%d github_after=%d passes=%d lookup_served=%t set_served=%t err=%v",
			p.clock.Now().Sub(parkStart), before, p.github.total(), p.github.passes(), lk.Served, served, err)
		if err != nil || !lk.Served {
			t.Errorf("a request that names APP_KEY after GitHub recovered, inside the day after the park: served %t, %v, after %d GET /app; want it checked once more and served", lk.Served, err, p.github.total())
		}
	})
	t.Run("policy_version", func(t *testing.T) {
		t.Parallel()
		p := newServingPark(t, parkStore(), policytest.AppProfile("APP_KEY"))
		p.reloadUntil(parkStart.Add(10 * time.Minute))
		before, version := p.github.total(), p.cur.Get().Version
		p.github.fail(false)
		p.retag("OTHER", policy.TierHuman)
		p.reload()
		_, served := p.cur.Get().Secrets["APP_KEY"]
		passes := p.github.passes()
		t.Logf("TESTER-F1 path=policy_version clock=%s version_moved=%t github_before=%d github_after=%d passes=%d set_served=%t",
			p.clock.Now().Sub(parkStart), p.cur.Get().Version != version, before, p.github.total(), passes, served)
		if passes != 1 || !served {
			t.Errorf("the reload of a new policy version after GitHub recovered, inside the day after the park: APP_KEY served %t after %d GET /app, %d passing; want it checked once more, passing, and served", served, p.github.total(), passes)
		}
	})
}
