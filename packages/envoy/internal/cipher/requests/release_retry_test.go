// packages/envoy/internal/cipher/requests/release_retry_test.go
// A retried release is a new release: a session whose answer was lost releases its live grant
// again, and the broker reads or mints each value again and writes a grant.used row for that
// release too, answering nothing it kept from the first. A retry whose grant is no longer live at
// its last live check (auditGrantUsed) answers nothing, writes no row, and gives back what it
// minted.
package requests

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// countedReads is a secretstore.Reader that counts its reads of source, the stored value of one
// granted name.
type countedReads struct {
	secretstore.Reader
	source string
	reads  *atomic.Int64
}

func (c countedReads) Read(ctx context.Context, source string, options secretstore.ReadOptions) (string, error) {
	if source == c.source {
		c.reads.Add(1)
	}
	return c.Reader.Read(ctx, source, options)
}

// TestARetriedReleaseIsANewRelease: a session that lost the answer to a release releases the same
// live grant again, and the retry is a release of its own. Each row releases its grant through
// the session's release (Values) and through the proxy's ordinary one (AirlockValues, the name
// behind the airlock), drops the first answer and releases again. read_kind is AUTO_TOKEN, a
// stored value: the retry reads it from the store again. minted_kind is LOGIN_KEY, a google-login
// whose minter answers a token of its own at each mint: the retry reads the stored login again,
// mints again, and answers the second token, never the first. Each release writes its own
// grant.used row, so the grant holds two.
func TestARetriedReleaseIsANewRelease(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"read_kind", "minted_kind"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			minted := kind == "minted_kind"
			name := "AUTO_TOKEN"
			if minted {
				name = "LOGIN_KEY"
			}
			for _, caller := range []string{"Values", "AirlockValues"} {
				t.Run(caller, func(t *testing.T) {
					t.Parallel()
					proxy := caller == "AirlockValues"
					rules := bound()
					if proxy {
						rules = bound(rule(name, "example"))
					}
					m, enr, key, _ := newPlaceholderFixture(t, rules)
					if minted {
						retag(t, m, policytest.TypeSecret("LOGIN_KEY", fixtureOperator, policy.TierAgent,
							policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)))
					}
					_, grantID := grantOf(t, m, enr, key, "read the value", name)
					var reads, mints atomic.Int64
					m.Secrets = countedReads{Reader: m.Secrets, source: memory.Source(policytest.ID(name)), reads: &reads}
					m.Minters = map[string]TypeMinter{policy.TypeGoogleLogin: {Mint: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
						return secrets.Minted{Value: fmt.Sprintf("minted-access-token-%d", mints.Add(1))}, nil
					}}}
					// release answers the value this release handed over for name: the session's
					// value, or the real value behind the proxy's one slot of it.
					release := func() (string, error) {
						if proxy {
							values, _, err := m.AirlockValues(t.Context(), grantID)
							return values[name].Slots[SlotValue], err
						}
						released, err := m.Values(t.Context(), grantID, enr, ReleaseCall{})
						return released.Values[name], err
					}
					for n := int64(1); n <= 2; n++ {
						// The first answer is dropped, as a session whose connection broke drops it.
						value, err := release()
						if err != nil {
							t.Fatalf("release %d: %v", n, err)
						}
						want, wantMints := "auto-v1", int64(0)
						if minted {
							want, wantMints = fmt.Sprintf("minted-access-token-%d", n), n
						}
						// Each count is reported, so a release that kept a value shows every fact
						// it skipped.
						if value != want {
							t.Errorf("release %d answered %q; want %q, what this release read or minted", n, value, want)
						}
						if got := reads.Load(); got != n {
							t.Errorf("after release %d the store was read %d times; want %d, once for each release", n, got, n)
						}
						if got := mints.Load(); got != wantMints {
							t.Errorf("after release %d the minter minted %d times; want %d, once for each release of a minted value", n, got, wantMints)
						}
						if rows := len(grantUsedDetails(t, m, grantID)); int64(rows) != n {
							t.Errorf("after release %d the grant has %d grant.used rows; want %d, one for each release", n, rows, n)
						}
						if t.Failed() {
							t.FailNow()
						}
					}
				})
			}
		})
	}
}

// revocableMinter is a test minter of github-app values that its upstream can take back, as
// GitHub takes back an installation token: each mint answers an installations document holding a
// token of its own, which the minter holds as live from then on, and each give-back takes the
// value it was handed out of live and records the name and the value. during, when set, runs
// inside each mint before it answers, with the mint's number, counted from 1.
type revocableMinter struct {
	during func(ctx context.Context, mint int) error

	mu       sync.Mutex
	minted   []string
	live     map[string]bool
	gaveBack []givenBack
}

// givenBack is one call of a revocableMinter's give-back: the name and the value it was handed.
type givenBack struct{ name, value string }

func (r *revocableMinter) mint(ctx context.Context, _ secrets.MintRequest) (secrets.Minted, error) {
	r.mu.Lock()
	n := len(r.minted) + 1
	r.mu.Unlock()
	if r.during != nil {
		if err := r.during(ctx, n); err != nil {
			return secrets.Minted{}, err
		}
	}
	value := fmt.Sprintf(`{"installations":{"acme":{"installation_id":42,"token":"ghs_minted_token_%d","expires_at":"2100-01-01T00:00:00Z"}}}`, n)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.minted = append(r.minted, value)
	if r.live == nil {
		r.live = map[string]bool{}
	}
	r.live[value] = true
	return secrets.Minted{Value: value}, nil
}

func (r *revocableMinter) giveBack(_ context.Context, name, value, _ string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.live, value)
	r.gaveBack = append(r.gaveBack, givenBack{name, value})
}

// TestARetryWhoseGrantEndedBeforeItsCheckGivesBackWhatItMinted: a grant of APP_KEY and
// SECOND_APP_KEY, two github-app names whose minter (revocableMinter) the upstream can take each
// value back from (Machine.GiveBacks), is released once, and that answer is dropped. The retry,
// through the session's release (Values) or the proxy's (AirlockValues, both names behind the
// airlock), mints both values again, and its last mint ends the grant: the session revokes it, or
// it expires. So the grant is not live at the retry's last live check, the one auditGrantUsed
// makes under the grant's share lock just before it writes the grant.used row. The retry answers
// ErrGrantNotLive and no value, writes no grant.used row, and gives each value it minted back once.
// The give-backs run detached; the test waits for them through Machine.WaitGiveBacks, which
// returns once every give-back the releases started has returned, and then reads what the
// minter's give-back recorded.
//
// Control, in the test: the first release, with nothing ended, answers both values, writes its
// row, and gives back nothing, so every give-back counted is the retry's.
func TestARetryWhoseGrantEndedBeforeItsCheckGivesBackWhatItMinted(t *testing.T) {
	t.Parallel()
	names := []string{"APP_KEY", "SECOND_APP_KEY"}
	for _, end := range []string{"revoke", "expiry"} {
		t.Run(end, func(t *testing.T) {
			t.Parallel()
			for _, caller := range []string{"Values", "AirlockValues"} {
				t.Run(caller, func(t *testing.T) {
					t.Parallel()
					proxy := caller == "AirlockValues"
					rules := bound()
					if proxy {
						rules = bound(rule("APP_KEY", "example"), rule("SECOND_APP_KEY", "example"))
					}
					m, enr, key, _ := newPlaceholderFixture(t, rules, names...)
					retag(t, m,
						requestTypeSecret("APP_KEY", policy.TypeGitHubApp, policy.TierAgent, ""),
						requestTypeSecret("SECOND_APP_KEY", policy.TypeGitHubApp, policy.TierAgent, ""))
					_, grantID := grantOf(t, m, enr, key, "open a pull request", names...)
					minter := &revocableMinter{}
					// The retry's last mint ends the grant, after checkRelease found it live and
					// before auditGrantUsed reads it again.
					minter.during = func(ctx context.Context, mint int) error {
						if mint != 2*len(names) {
							return nil
						}
						if end == "revoke" {
							return m.RevokeGrant(ctx, grantID, enr, nil)
						}
						_, err := m.Store.Pool.Exec(ctx, `update grants set expires_at=now()-interval '1 second' where id=$1`, grantID)
						return err
					}
					m.Minters = map[string]TypeMinter{policy.TypeGitHubApp: {Mint: minter.mint}}
					m.GiveBacks = map[string]GiveBack{policy.TypeGitHubApp: minter.giveBack}
					// release answers how many values the release handed over, and its error.
					release := func() (int, error) {
						if proxy {
							values, _, err := m.AirlockValues(t.Context(), grantID)
							return len(values), err
						}
						released, err := m.Values(t.Context(), grantID, enr, ReleaseCall{})
						values := len(released.Values)
						if released.Airlock != nil {
							values += len(released.Airlock.Names)
						}
						return values, err
					}

					if values, err := release(); err != nil || values != len(names) {
						t.Fatalf("the first release = %d values, %v; want both values", values, err)
					}
					m.WaitGiveBacks()
					minter.mu.Lock()
					first, gaveBack := slices.Clone(minter.minted), len(minter.gaveBack)
					minter.mu.Unlock()
					if len(first) != len(names) || gaveBack != 0 {
						t.Fatalf("the first release minted %d values and gave back %d; want %d minted and none given back", len(first), gaveBack, len(names))
					}
					if rows := len(grantUsedDetails(t, m, grantID)); rows != 1 {
						t.Fatalf("the first release left %d grant.used rows; want its one", rows)
					}

					values, err := release()
					if !errors.Is(err, ErrGrantNotLive) || values != 0 {
						t.Fatalf("the retry after the grant's %s = %d values, %v; want ErrGrantNotLive and no value", end, values, err)
					}
					if rows := len(grantUsedDetails(t, m, grantID)); rows != 1 {
						t.Fatalf("after the retry the grant has %d grant.used rows; want the first release's one and none of the retry's", rows)
					}
					m.WaitGiveBacks()
					minter.mu.Lock()
					defer minter.mu.Unlock()
					retried := minter.minted[len(first):]
					if len(retried) != len(names) {
						t.Fatalf("the retry minted %d values; want %d, one for each name", len(retried), len(names))
					}
					want := map[givenBack]int{}
					for i, value := range retried {
						want[givenBack{names[i], value}] = 1
					}
					got := map[givenBack]int{}
					for _, back := range minter.gaveBack {
						got[back]++
					}
					if !maps.Equal(got, want) {
						t.Fatalf("the give-backs were %d calls, %v; want one for each value the retry minted, %v", len(minter.gaveBack), got, want)
					}
					for _, value := range first {
						if !minter.live[value] {
							t.Errorf("a value the first release handed over was taken back: %s", value)
						}
					}
					for _, value := range retried {
						if minter.live[value] {
							t.Errorf("a value the retry minted is still live after the retry released nothing: %s", value)
						}
					}
				})
			}
		})
	}
}
