// packages/envoy/internal/cipher/requests/scope_tokens.go
// The scope tokens: the one GitHub installation token this broker process holds for each scope a
// release of an airlock name of a value-token profile mints for, which it serves to every such
// release of the scope while the token lives. Every release still runs its grant's own checks
// (checkRelease), reads the stored value and writes its own grant.used row; only the mint is
// served from here, so many grants of one scope, and many releases of one grant, cost GitHub one
// token request rather than one each, and the proxy's calls of those grants carry one token, whose
// conditional reads GitHub answers 304 whichever grant made them.
package requests

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/metrics"
)

// MintAgainBefore is how close to its expiry a minted token may come before it is minted again: a
// scope's token is served only while more than this is left of it, and the airlock proxy reads a
// grant again once less is left of a value it holds (internal/cipher/proxy), so that read is the
// release that mints the scope its next token. The two are one value because a token served with
// less left than the proxy's margin would have the proxy read the grant again at every call. Five
// minutes, so that no call starts on a token about to end: a call the proxy carries may run for
// minutes.
const MintAgainBefore = 5 * time.Minute

// NewScopeTokenReleases is the counter of the releases a scope's token served
// (Machine.ScopeTokenReleases), registered on r as broker_scope_token_releases_total.
func NewScopeTokenReleases(r *metrics.Registry) *metrics.Counter {
	return r.NewCounter("broker_scope_token_releases_total",
		"Releases of an airlock name of a GitHub value-token profile, by the profile and the outcome: hit, served the token this broker holds for the release's scope; miss, minted the scope a token, which this broker then holds.")
}

// scopeUse is how one release of a name came by its value, as far as the scope tokens go.
type scopeUse int

const (
	// scopeUnused: the release read a stored value or minted a value of its own, which is every
	// release a scope's token does not serve.
	scopeUnused scopeUse = iota
	// scopeMinted: the release minted the scope's token, which other releases of the scope are
	// served.
	scopeMinted
	// scopeServed: the release was served the scope's token another release minted.
	scopeServed
)

// scopeKey is the scope a token is minted for, every part of which a release knows before it
// mints: the App its stored value names (app_id), the version of that value the policy lists
// (policy.Set.ValueVersion), the one account, lowercased, the scope's repository entries,
// case-folded and sorted ("all" for every repository the installation reaches), and the
// permissions it asks for. Two releases of one key ask GitHub for one token: the one App's
// installation on the one account, cut to the same repositories and permissions. It holds no
// installation id, which only a call to GitHub could tell: a scope whose installation is suspended
// or removed is served its token until the token ends, and GitHub refuses that token's calls.
type scopeKey struct {
	app, version, account, repositories, permissions string
}

// scopeKeyOf is the key of a release of secretType that mints scope from the stored value naming
// the App app, at the value version the policy lists, and false for a release no scope token
// serves: one of a type other than github-app (a github-installations release mints nothing), of
// no GitHub scope, of a value form other than a value token (the installations form holds a token
// for each account, and an App's JSON Web Token is the App's own), of other than one account, or
// of a value that names no App.
func scopeKeyOf(secretType, app, version string, scope *secrets.GitHubScope) (scopeKey, bool) {
	if secretType != policy.TypeGitHubApp || scope == nil || scope.Value != githubname.ValueToken || len(scope.Accounts) != 1 || app == "" {
		return scopeKey{}, false
	}
	repositories := "all"
	if scope.Repositories != nil {
		folded := make([]string, len(scope.Repositories))
		for i, entry := range scope.Repositories {
			folded[i] = strings.ToLower(entry)
		}
		slices.Sort(folded)
		repositories = strings.Join(slices.Compact(folded), " ")
	}
	permissions := make([]string, 0, len(scope.Permissions))
	for permission, level := range scope.Permissions {
		permissions = append(permissions, permission+":"+level)
	}
	slices.Sort(permissions)
	return scopeKey{app: app, version: version, account: strings.ToLower(scope.Accounts[0]), repositories: repositories, permissions: strings.Join(permissions, " ")}, true
}

// scopeTokens is the tokens this broker holds, by scope, and the mint in flight for each scope no
// live token serves. Its zero value holds none. Each broker process holds its own: a broker that
// starts mints each scope its first token.
type scopeTokens struct {
	mu    sync.Mutex
	held  map[scopeKey]*scopeToken
	fills map[scopeKey]*scopeFill
}

// scopeToken is one scope's token, the minter's whole answer (the slots it fills, by its value,
// and what the permissions' cut left out), and the names whose releases it was minted for or
// served, a reread of any of which drops it (drop).
type scopeToken struct {
	minted secrets.Minted
	names  []string
}

// scopeFill is one mint of a scope's token, which every release of the scope that finds no live
// token while it runs waits for (serve).
type scopeFill struct {
	done   chan struct{}
	minted secrets.Minted
	err    error
	names  []string
	// dropped is set by a reread of one of names while the mint runs (drop): its token may be of
	// the value as it stood before, so it serves the releases that waited for it and is not held.
	dropped bool
}

// live reports whether minted may be served at now: more than MintAgainBefore of it left.
func live(minted secrets.Minted, now time.Time) bool {
	return !minted.Expires.IsZero() && minted.Expires.Sub(now) >= MintAgainBefore
}

// serve answers the token of the scope key for a release of names at now: the token held for key
// while it is live; else the token of the mint another release of the scope has in flight; else
// the token mint mints, which is then held for key while it is live, beside every token whose end
// now has passed being forgotten. It answers whether the release was served a token another
// release minted. A release whose context ends while it waits for another's mint answers that
// context's error inside secrets.ErrMintUpstream, the class of a mint of its own that its bound
// cut short, and one whose awaited mint failed answers that mint's error, which is the scope's own
// and what its own mint would have answered. A mint runs to the deadline of the release that
// started it whatever that release's caller does (withoutCaller), since other releases may be
// waiting for it, and a token it mints after every caller has gone is held for the next release.
func (c *scopeTokens) serve(ctx context.Context, key scopeKey, names []string, now time.Time, mint func(context.Context) (secrets.Minted, error)) (secrets.Minted, bool, error) {
	c.mu.Lock()
	if held := c.held[key]; held != nil && live(held.minted, now) {
		held.names = withNames(held.names, names)
		minted := held.minted
		c.mu.Unlock()
		return minted, true, nil
	}
	if fill := c.fills[key]; fill != nil {
		fill.names = withNames(fill.names, names)
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return secrets.Minted{}, true, fmt.Errorf("%w: the release ended while it waited for its scope's token: %w", secrets.ErrMintUpstream, ctx.Err())
		case <-fill.done:
			return fill.minted, true, fill.err
		}
	}
	fill := &scopeFill{done: make(chan struct{}), names: withNames(nil, names)}
	if c.fills == nil {
		c.fills = map[scopeKey]*scopeFill{}
	}
	c.fills[key] = fill
	c.mu.Unlock()

	minting, stop := withoutCaller(ctx)
	minted, err := mint(minting)
	stop()

	c.mu.Lock()
	delete(c.fills, key)
	fill.minted, fill.err = minted, err
	if err == nil && !fill.dropped && live(minted, now) {
		for other, held := range c.held {
			if !now.Before(held.minted.Expires) {
				delete(c.held, other)
			}
		}
		if c.held == nil {
			c.held = map[scopeKey]*scopeToken{}
		}
		c.held[key] = &scopeToken{minted: minted, names: fill.names}
	}
	c.mu.Unlock()
	close(fill.done)
	return minted, false, err
}

// drop forgets every token held for a scope a release of name was minted for or served, and keeps
// any mint in flight for such a scope from being held: a reread of name may have given the value
// those tokens are minted from a new version.
func (c *scopeTokens) drop(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, held := range c.held {
		if slices.Contains(held.names, name) {
			delete(c.held, key)
		}
	}
	for _, fill := range c.fills {
		if slices.Contains(fill.names, name) {
			fill.dropped = true
		}
	}
}

// withNames is held with each of names it does not hold yet.
func withNames(held, names []string) []string {
	for _, name := range names {
		if !slices.Contains(held, name) {
			held = append(held, name)
		}
	}
	return held
}

// DropScopeTokens drops the tokens this broker holds for scopes a release of name was minted for
// or served (scopeTokens.drop). The broker calls it, beside the airlock proxy's DropName, for each
// name a reread moved (policy.Lookup.Moved), so the next release of such a scope mints from the
// value as it now stands. A reread that moved a value's version moves the version every scope of
// it is held under as well; this is what reaches a store that lists no version, where the reread
// is the one sign of a new value.
func (m *Machine) DropScopeTokens(name string) { m.scopeTokens.drop(name) }
