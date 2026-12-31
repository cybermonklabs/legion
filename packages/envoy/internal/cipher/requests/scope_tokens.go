// packages/envoy/internal/cipher/requests/scope_tokens.go
// The scope tokens: the one GitHub installation token this broker process holds for each scope the
// proxy's read (AirlockValues) of an airlock name of a value-token profile mints for, which it
// serves to every such read of the scope while the token lives. Every read still runs its grant's
// own checks (checkRelease), reads the stored value and writes its own grant.used row; only the
// mint is served from here, so many grants of one scope, and many reads of one grant, cost GitHub
// one token request rather than one each, and the proxy's calls of those grants carry one token.
package requests

import (
	"context"
	"crypto/sha256"
	"errors"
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
// scope's token is served only while at least this much of it is left, and the airlock proxy reads
// a grant again once less is left of a value it holds (internal/cipher/proxy), so that read is the
// release that mints the scope its next token. The two are one value because a token served with
// less left than the proxy's margin would have the proxy read the grant again at every call. Five
// minutes, so that no call starts on a token about to end: a call the proxy carries may run for
// minutes.
const MintAgainBefore = 5 * time.Minute

// NewScopeTokenReleases is the counter of the releases a scope's token served
// (Machine.ScopeTokenReleases), registered on r as broker_scope_token_releases_total.
func NewScopeTokenReleases(r *metrics.Registry) *metrics.Counter {
	return r.NewCounter("broker_scope_token_releases_total",
		"Releases of an airlock name of a GitHub value-token profile, by the profile and the outcome: hit, served the token this broker holds for the release's scope; miss, minted the scope a token.")
}

// scopeUse is how one release of a name came by its value, as far as the scope tokens go.
type scopeUse int

const (
	// scopeUnused: the release read a stored value or minted a value of its own, which is every
	// release a scope's token does not serve, and one whose mint for its scope nobody else holds.
	scopeUnused scopeUse = iota
	// scopeMinted: the release minted the scope's token, which other releases of the scope are
	// served.
	scopeMinted
	// scopeServed: the release was served the scope's token another release minted.
	scopeServed
)

// scopeKey is the scope a token is minted for, every part of which a release knows before it
// mints: the SHA-256 of the exact stored value it read and would mint from (the App's id and its
// private key), the one account, lowercased, the scope's repository entries, case-folded and
// sorted ("all" for every repository the installation reaches), and the permissions it asks for.
// Two releases of one key would ask GitHub, with one credential, for one App's installation on one
// account, cut to the same repositories and permissions: one token. The value is keyed by its own
// bytes rather than by the App id it names and the version the policy lists, since a version is a
// number each secret counts on its own, and a value of another secret that names the same App id
// and version, whatever key it holds, would otherwise be served a token its own key could not
// mint. A new value is a new scope. A github-app-kms value is keyed by its secret too (source): its
// App id and key version are no secret, and BROKER_KMS_APP_SECRETS binds a key version to one
// secret by name, so another secret holding the same bytes, which that binding refuses, must not
// be served the token the bound secret minted. It holds no installation id, which only a call to
// GitHub could tell: a scope whose installation is suspended or removed is served its token until
// the token ends, and GitHub refuses that token's calls.
type scopeKey struct {
	value                                      [sha256.Size]byte
	source, account, repositories, permissions string
}

// scopeKeyOf is the key of a release of secretType that mints scope from the stored value value of
// the stored secret source, and false for a release no scope token serves: one of a type other
// than github-app or github-app-kms (a github-installations release mints nothing), of no GitHub
// scope, of a value form other than a value token (the installations form holds a token for each
// account, and an App's JSON Web Token is the App's own), or of other than one account.
func scopeKeyOf(secretType, source, value string, scope *secrets.GitHubScope) (scopeKey, bool) {
	if !policy.ActsAsGitHubApp(secretType) || scope == nil || scope.Value != githubname.ValueToken || len(scope.Accounts) != 1 {
		return scopeKey{}, false
	}
	if secretType != policy.TypeGitHubAppKMS {
		source = ""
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
	return scopeKey{value: sha256.Sum256([]byte(value)), source: source, account: strings.ToLower(scope.Accounts[0]), repositories: repositories, permissions: strings.Join(permissions, " ")}, true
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
// served, a reread of any of which drops it (drop). checking says a confirm of it is in flight
// after GitHub refused it (refused), and quietUntil is the time before which a refusal of it asks
// GitHub nothing.
type scopeToken struct {
	minted     secrets.Minted
	names      []string
	checking   bool
	quietUntil time.Time
}

func (t *scopeToken) installation() int64 {
	if len(t.minted.Installations) != 1 {
		return 0
	}
	return t.minted.Installations[0].ID
}

// ConfirmAgainAfter is how long a confirm that did not drop a scope's token stands: GitHub
// honoured the token, or answered nothing that says it ended (a 403 or 429 of a spent budget, a
// 5xx, no answer). A refusal of the token within it asks GitHub nothing. GitHub answers 401 to a
// call for reasons of the call's own, such as a header a command appended to, and a confirm for
// each such call would spend the installation's budget on one command's errors.
const ConfirmAgainAfter = time.Minute

// MintedGrace is how long after its mint a scope's token is never confirmed: GitHub may answer a
// token it minted moments ago 401 until it has spread through GitHub's own systems
// (https://github.com/octokit/auth-app.js retries such 401s for five seconds), and a confirm then
// would drop a token that works seconds later and mint again.
const MintedGrace = 10 * time.Second

// scopeFill is one mint of a scope's token, which every release of the scope that finds no live
// token while it runs waits for (serve).
type scopeFill struct {
	done   chan struct{}
	minted secrets.Minted
	err    error
	names  []string
	// waiters counts the releases that waited for this mint, each of which holds its token.
	waiters int
	// dropped is set by a reread of one of names while the mint runs (drop): its token may be of
	// the value as it stood before, so it serves the releases that waited for it and is not held.
	dropped bool
}

// live reports whether minted may be served at now: at least MintAgainBefore of it left.
func live(minted secrets.Minted, now time.Time) bool {
	return !minted.Expires.IsZero() && minted.Expires.Sub(now) >= MintAgainBefore
}

// serve answers the token of the scope key for a release of names at now: the token held for key
// while it is live; else the token of the mint another release of the scope has in flight; else
// the token mint mints, which is then held for key while it is live, beside every token whose end
// now has passed being forgotten. It answers whether the release was served a token another
// release minted, and whether the token is one other releases hold: one served, or one this
// release minted that is held for key or that a release waited for. A token neither held nor
// waited for (a reread dropped its mint, or less than MintAgainBefore of it was left) is this
// release's alone, to give back as any value it minted. A release whose context ends while it
// waits for another's mint still in flight answers that context's error inside
// secrets.ErrMintUpstream, the class of a mint of its own that its bound cut short, and takes the
// token of a mint that settled first; one whose awaited mint failed answers that
// mint's error: the mint of the same stored value for the same scope, so what its own mint would
// have answered. A mint runs to the deadline of the release that started it whatever that
// release's caller does (withoutCaller), since other releases may be waiting for it, and a token
// it mints after every caller has gone is held for the next release. A mint that panics settles
// its waiters with errScopeMintPanicked and holds nothing, so the next release of the scope mints,
// and its panic goes on to the release's caller. clock is read when the release arrives, for
// whether a held token is live, and again once the mint returns, for when its MintedGrace ends: a
// slow mint's token is as new as its answer.
func (c *scopeTokens) serve(ctx context.Context, key scopeKey, names []string, clock func() time.Time, mint func(context.Context) (secrets.Minted, error)) (_ secrets.Minted, served, shared bool, _ error) {
	now := clock()
	c.mu.Lock()
	if held := c.held[key]; held != nil && live(held.minted, now) {
		held.names = withNames(held.names, names)
		minted := held.minted
		c.mu.Unlock()
		return minted, true, true, nil
	}
	if fill := c.fills[key]; fill != nil {
		fill.names = withNames(fill.names, names)
		fill.waiters++
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			c.mu.Lock()
			if c.fills[key] == fill {
				// Still minting: this release takes no token, so it stops counting as one that
				// holds it, and a mint nobody else holds is given back by the release that made it.
				fill.waiters--
				c.mu.Unlock()
				return secrets.Minted{}, true, true, fmt.Errorf("%w: the release ended while it waited for its scope's token: %w", secrets.ErrMintUpstream, ctx.Err())
			}
			// The mint has settled and counted this release as holding its token, which it takes.
			c.mu.Unlock()
			<-fill.done
			return fill.minted, true, true, fill.err
		case <-fill.done:
			return fill.minted, true, true, fill.err
		}
	}
	fill := &scopeFill{done: make(chan struct{}), names: withNames(nil, names)}
	if c.fills == nil {
		c.fills = map[scopeKey]*scopeFill{}
	}
	c.fills[key] = fill
	c.mu.Unlock()

	settled := false
	defer func() {
		if settled {
			return
		}
		c.mu.Lock()
		delete(c.fills, key)
		fill.err = errScopeMintPanicked
		c.mu.Unlock()
		close(fill.done)
	}()
	minting, stop := withoutCaller(ctx)
	defer stop()
	minted, err := mint(minting)
	mintedAt := clock()

	settled = true
	c.mu.Lock()
	delete(c.fills, key)
	fill.minted, fill.err = minted, err
	shared = fill.waiters > 0
	if err == nil && !fill.dropped && live(minted, now) {
		shared = true
		for other, held := range c.held {
			if !now.Before(held.minted.Expires) {
				delete(c.held, other)
			}
		}
		if c.held == nil {
			c.held = map[scopeKey]*scopeToken{}
		}
		c.held[key] = &scopeToken{minted: minted, names: fill.names, quietUntil: mintedAt.Add(MintedGrace)}
	}
	c.mu.Unlock()
	close(fill.done)
	return minted, false, shared, err
}

// errScopeMintPanicked is what the releases waiting for a scope's mint answer when that mint
// panicked: the release that ran it carries the panic itself.
var errScopeMintPanicked = errors.New("the mint of the scope's token panicked")

// drop forgets every token held for a scope a release of name was minted for or served, and keeps
// any mint in flight for such a scope from being held: a release of such a scope after that mint
// settles mints from the value as the reread of name found it. A release that joins the mint while
// it runs is served its token, which is of the same stored value the release read (the scope's key
// holds the value's digest).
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

type scopeTokenHandoffKey struct{}

// WithScopeTokenHandoff installs a recipient check that runs before a scope token confirmation.
func WithScopeTokenHandoff(ctx context.Context, check func(context.Context) error) context.Context {
	return context.WithValue(ctx, scopeTokenHandoffKey{}, check)
}

type scopeTokenFenceKey struct{}

// WithScopeTokenFence installs the airlock proxy's record of its handoff check on the connections
// of a scope token's confirmation. The transport makes one attempt of the confirmation on each
// connection it takes for it, and runs the check once it holds that connection: it retries a
// replayable request on a new connection after the answer to an attempt on a reused one failed.
// holding answers true from the moment the check of the latest attempt starts until that check
// passes, and false from the moment the check of any attempt has passed, since that attempt may
// have sent GitHub the token. A confirmation that ends in an error while holding answers true ended
// in the check of its latest attempt, refused or out of time, and no attempt of it sent GitHub
// anything, whatever the cause of its context. It says nothing of the token, so it starts no quiet
// period and ScopeTokenChecks does not count it.
func WithScopeTokenFence(ctx context.Context, holding func() bool) context.Context {
	return context.WithValue(ctx, scopeTokenFenceKey{}, holding)
}

// scopeTokenFenced is whether a confirmation made under ctx that answered err ended in the proxy's
// handoff check of its latest attempt, the check of no attempt of it having passed
// (WithScopeTokenFence).
func scopeTokenFenced(ctx context.Context, err error) bool {
	holding, _ := ctx.Value(scopeTokenFenceKey{}).(func() bool)
	return err != nil && holding != nil && holding()
}

// refused handles GitHub's 401 to a call that carried token: when token is a scope's token this
// broker holds, it asks confirm whether GitHub still honours it, once for the scope however many
// refusals arrive together, and drops the scope's token only when GitHub confirms it ended, so the
// next release of the scope mints. It answers the names the dropped token was minted for or
// served, whose values the proxy then drops too, to the one refusal that ran the confirm. Every
// other refusal answers none at once: one that arrives while that confirm is in flight, one for a
// token it does not hold, one within the token's quiet period (MintedGrace after its mint,
// ConfirmAgainAfter after a confirm that did not drop it), and one whose confirm answered 200 or
// nothing that says the token ended. A refusal whose recipient check refused it before the
// confirm, or whose confirm ended in the proxy's handoff check once its transport held its
// connection, no attempt of it having passed that check (WithScopeTokenFence), answers none too
// and leaves the token's quiet period as it was, so the next refusal of another grant of the scope
// confirms at once.
func (c *scopeTokens) refused(ctx context.Context, token string, now time.Time, confirm func(context.Context, string, int64) (bool, error)) []string {
	c.mu.Lock()
	var key scopeKey
	var held *scopeToken
	for k, h := range c.held {
		if h.minted.Value == token {
			key, held = k, h
			break
		}
	}
	if held == nil || held.checking || now.Before(held.quietUntil) {
		c.mu.Unlock()
		return nil
	}
	held.checking = true
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		held.checking = false
		c.mu.Unlock()
	}()

	if check, _ := ctx.Value(scopeTokenHandoffKey{}).(func(context.Context) error); check != nil && check(ctx) != nil {
		return nil
	}

	alive, err := confirm(ctx, token, held.installation())
	if scopeTokenFenced(ctx, err) {
		return nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil || alive {
		held.quietUntil = now.Add(ConfirmAgainAfter)
		return nil
	}
	if c.held[key] != held {
		return nil
	}
	delete(c.held, key)
	return slices.Clone(held.names)
}

// ScopeTokenRefused is the airlock proxy's report that GitHub answered 401 to a call that carried
// token (scopeTokens.refused, with ScopeTokenCheck as its confirm). It answers the names whose
// held values the proxy drops, so the next call of each grant of the scope reads its grant again
// and is served a token minted anew: what recovers a scope whose App was uninstalled and installed
// again, which ends every token of the old installation while a fresh mint succeeds. A machine
// with no ScopeTokenCheck drops nothing. Each confirm is a call to GitHub that no proxy call line
// records, so ScopeTokenChecks counts it by its result, but for one that ended in the proxy's
// handoff check before it sent GitHub anything (WithScopeTokenFence).
func (m *Machine) ScopeTokenRefused(ctx context.Context, token string) []string {
	if m.ScopeTokenCheck == nil {
		return nil
	}
	return m.scopeTokens.refused(ctx, token, m.clock().Now(), func(ctx context.Context, token string, installationID int64) (bool, error) {
		alive, err := m.ScopeTokenCheck(ctx, token, installationID)
		if scopeTokenFenced(ctx, err) {
			return alive, err
		}
		result := "ended"
		switch {
		case err != nil:
			result = "error"
		case alive:
			result = "live"
		}
		m.ScopeTokenChecks.Inc([2]string{"result", result})
		return alive, err
	})
}

// NewScopeTokenChecks is the counter of the broker's checks of a scope's token GitHub refused
// (Machine.ScopeTokenChecks), registered on r as broker_scope_token_checks_total.
func NewScopeTokenChecks(r *metrics.Registry) *metrics.Counter {
	return r.NewCounter("broker_scope_token_checks_total",
		"Checks of a scope's GitHub token after GitHub answered 401 to a call the proxy carried with it, one GET /installation/repositories?per_page=1 each, by the result: live, GitHub honours the token; ended, GitHub refused it too and the broker dropped it; error, any other answer or none.")
}

// DropScopeTokens drops the tokens this broker holds for scopes a release of name was minted for
// or served (scopeTokens.drop). The broker calls it, beside the airlock proxy's DropName, for each
// name a reread moved (policy.Lookup.Moved). A new value is a new scope already, since a scope is
// keyed by the value's own bytes; this forgets the tokens of the value the reread replaced, and
// has the next release of a value a failed reread left as it was mint again.
func (m *Machine) DropScopeTokens(name string) { m.scopeTokens.drop(name) }
