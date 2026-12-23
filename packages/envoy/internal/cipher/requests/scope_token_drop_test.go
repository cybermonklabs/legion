// packages/envoy/internal/cipher/requests/scope_token_drop_test.go
// What ends a scope's token before its time, a reread of a name its value is minted from, and what
// a release says of where its token came from: its mint line and the scope token counter.
package requests_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// TestARereadThatMovesOrFailsMakesTheNextScopeReleaseMint: the next release of a scope after a
// reread of the secret its token is minted from mints, after a reread that merged a new value and
// after one whose merge failed, of a store that lists no value version, where the reread is the
// one sign that the value may be new. The reread drops each name it moved (policy.Lookup.Moved)
// from the tokens the broker holds, as cmd/cipherd's reread paths drop them from the proxy. The
// first row holds through the scope's key alone, since a new value is a new scope; the second,
// whose value is as it was, holds through the drop.
//
// The named reverts: key the scope by no part of the value, and the release after the merged value
// is served the token minted before it; drop nothing from the held tokens at a reread, and the
// release after the failed reread is.
func TestARereadThatMovesOrFailsMakesTheNextScopeReleaseMint(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		unversioned bool
		// before is what happens to the store before the reread.
		before func(t *testing.T, f *scopeFixture)
	}{
		{"a reread that merges a new value", false, func(t *testing.T, f *scopeFixture) {
			source, held := f.store.Get(policytest.ID(scopeSource))
			if !held {
				t.Fatalf("the store holds no %s", scopeSource)
			}
			source.Value = scopeAppValue(t, "123456", "  ")
			f.store.Put(source)
		}},
		{"a reread whose merge fails, of a store that lists no version", true, func(t *testing.T, f *scopeFixture) {
			f.store.FailNext("describe", errors.New("the store did not answer"))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := newScopeFixture(t, row.unversioned)
			grantID, _ := f.grant(t, "GITHUB_READ", scopeTarget)
			first := f.token(t, grantID, "GITHUB_READ")
			row.before(t, f)
			lookup, err := f.Policy.RefreshOne(t.Context(), scopeSource)
			if failed := err != nil; failed != row.unversioned {
				t.Fatalf("the reread answered %v; want a failure %t", err, row.unversioned)
			}
			if !slices.Contains(lookup.Moved, "GITHUB_READ") {
				t.Fatalf("the reread moved %v; want GITHUB_READ among them", lookup.Moved)
			}
			for _, name := range lookup.Moved {
				f.DropScopeTokens(name)
			}
			if token := f.token(t, grantID, "GITHUB_READ"); token == first || f.mints() != 2 {
				t.Errorf("the release after the reread was served the token minted before it, or minted %d tokens over the row; want a new token", f.mints())
			}
		})
	}
}

// TestAScopeReleaseSaysWhetherItMintedOrWasServedItsToken: each release's mint line of a scope's
// token names its reason, release-minted for the release that minted it and release-cache for one
// it was served from the token the broker holds, beside the token's one SHA-256; and the scope
// token counter counts each of the two by the profile. A release outside the airlock mints its own
// token, names release-minted and is counted in neither.
//
// The named revert: write no reason, or count no release, and the lines or the samples are missing.
// If this test fails because it is brittle, delete it.
func TestAScopeReleaseSaysWhetherItMintedOrWasServedItsToken(t *testing.T) {
	t.Parallel()
	f := newScopeFixture(t, false)
	registry := metrics.New()
	f.ScopeTokenReleases = requests.NewScopeTokenReleases(registry)
	capture := &logtest.Recorder{}
	f.Log = slog.New(capture)
	minting, _ := f.grant(t, "GITHUB_READ", scopeTarget)
	token := f.token(t, minting, "GITHUB_READ")
	served, _ := f.grant(t, "GITHUB_READ", scopeTarget)
	f.token(t, served, "GITHUB_READ")
	outside, enrollmentID := f.grant(t, "GITHUB_VALUE", scopeTarget)
	if _, err := f.Values(t.Context(), outside, enrollmentID, requests.ReleaseCall{}); err != nil {
		t.Fatalf("the release outside the airlock: %v", err)
	}

	reasons := map[string][]string{}
	sums := map[string]string{}
	for _, record := range capture.Records() {
		if record.Message != requests.MintMessage {
			continue
		}
		fields := map[string]string{}
		record.Attrs(func(a slog.Attr) bool { fields[a.Key] = a.Value.String(); return true })
		reasons[fields["grant"]] = append(reasons[fields["grant"]], fields["reason"])
		sums[fields["grant"]] = fields["sha256"]
	}
	for _, row := range []struct{ grantID, reason, described string }{
		{minting, "release-minted", "the release that minted the scope's token"},
		{served, "release-cache", "the release served the scope's token"},
		{outside, "release-minted", "the release outside the airlock"},
	} {
		if got := reasons[row.grantID]; !slices.Equal(got, []string{row.reason}) {
			t.Errorf("%s wrote mint lines of the reasons %q; want one, %s", row.described, got, row.reason)
		}
	}
	sum := sha256.Sum256([]byte(token))
	if want := hex.EncodeToString(sum[:]); sums[minting] != want || sums[served] != want {
		t.Errorf("the scope's two mint lines name the SHA-256s %q and %q; want the scope's token's, %s, in both", sums[minting], sums[served], want)
	}

	recorder := httptest.NewRecorder()
	registry.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	var samples []string
	for line := range strings.Lines(recorder.Body.String()) {
		if strings.HasPrefix(line, "broker_scope_token_releases_total{") {
			samples = append(samples, strings.TrimSuffix(line, "\n"))
		}
	}
	slices.Sort(samples)
	want := []string{
		`broker_scope_token_releases_total{profile="GITHUB_READ",outcome="hit"} 1`,
		`broker_scope_token_releases_total{profile="GITHUB_READ",outcome="miss"} 1`,
	}
	if !slices.Equal(samples, want) {
		t.Errorf("the scope token counter serves %q; want %q", samples, want)
	}
}
