// packages/envoy/internal/cipher/proxyrules/proxyrulestest/github_tokens.go
// The GitHub stand-in's tokens: the string it answers for a scope, the scope each minted token
// reaches and holds, a personal token's reads, and the end of a token by its revoke, its expiry
// or EndTokens. Every route reads a credential through these.
package proxyrulestest

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
)

// githubScope is what one minted token reaches and holds: the account it was minted for, the
// repositories of that account it names, where none is every repository the installation
// reaches, the permissions the token route answered it holds, each at its level, and the
// expires_at that route answered. A personal token's scope (readerScope) names the repositories
// it reads in personal instead, and no account of its own.
type githubScope struct {
	owner        string
	repositories []string
	permissions  map[string]string
	expires      time.Time
	// personal is the full names, OWNER/REPO, a personal token reads (GitHubOptions.PersonalTokens),
	// and nil for a token the stand minted, whose owner and repositories say what it reaches.
	personal []string
}

// reaches reports whether the token reaches repository of owner, or owner's account itself where
// repository is "", without regard to case, as GitHub compares logins and names. A scope that
// names no repository reaches every repository of its account, which is the token a scope that
// named none is minted as. A personal token's scope reaches each repository it names, and the
// account of each.
func (s githubScope) reaches(owner, repository string) bool {
	if s.personal != nil {
		return slices.ContainsFunc(s.personal, func(full string) bool {
			named, name, _ := strings.Cut(full, "/")
			return strings.EqualFold(named, owner) && (repository == "" || strings.EqualFold(name, repository))
		})
	}
	if !strings.EqualFold(s.owner, owner) {
		return false
	}
	return repository == "" || len(s.repositories) == 0 ||
		slices.ContainsFunc(s.repositories, func(name string) bool { return strings.EqualFold(name, repository) })
}

// token is the installation token this stand-in answers for owner, and a token of its own for a
// request that named repositories: GitHub mints a token for each request, and a stand-in that
// answered one string for every scope could not tell a caller of named repositories from a wide
// one at its repository route. Two requests naming the same repositories are answered the same
// token, so two runs of a check read one value, and what that token reaches is what the last mint
// of that scope recorded (remember) - unless DistinctTokens is set, which numbers each request's
// token.
func (g *GitHubStand) token(owner string, repositories []string) string {
	token := g.options.Token
	if token == "" {
		token = "ghs_standin_" + owner
	}
	if len(repositories) > 0 {
		token += "_" + strings.Join(repositories, "_")
	}
	if g.options.DistinctTokens {
		g.mu.Lock()
		g.minted++
		token += "_" + strconv.Itoa(g.minted)
		g.mu.Unlock()
	}
	return token
}

func (g *GitHubStand) remember(token, owner string, repositories []string, permissions map[string]string, expires time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	names := slices.Clone(repositories)
	slices.Sort(names)
	g.scopes[token] = githubScope{owner: owner, repositories: names, permissions: maps.Clone(permissions), expires: expires}
}

// expiry is the expires_at of a token minted now: Lifetime from the stand's clock, an hour where
// it is zero, the life GitHub gives one. It is written to the second, so the token lasts until
// the second it names rather than a fraction past it.
func (g *GitHubStand) expiry() time.Time {
	lifetime := g.options.Lifetime
	if lifetime <= 0 {
		lifetime = time.Hour
	}
	return g.options.Now().Add(lifetime).UTC().Truncate(time.Second)
}

// InstallationToken mints owner's installation token as a token request naming no repository and
// no permission is minted - every repository of the installation, every permission it holds, and
// metadata at read - and answers it. It is how a Go test that puts the stand behind a bound host
// hands a grant's values real tokens of this stand without driving the minter: each route
// answers such a token by its scope, as it answers one the token route minted. An owner the stand
// has no installation on is a test's own mistake, and panics.
func (g *GitHubStand) InstallationToken(owner string) string {
	if _, installed := g.options.Installations[owner]; !installed {
		panic("the GitHub stand has no installation on " + owner)
	}
	permissions := maps.Clone(g.held(owner))
	if permissions == nil {
		permissions = map[string]string{}
	}
	permissions[githubname.MetadataPermission] = "read"
	token := g.token(owner, nil)
	g.remember(token, owner, nil, permissions, g.expiry())
	return token
}

// EndTokens ends every installation token the stand-in has minted, as GitHub does when an App is
// uninstalled and installed again: each route answers such a token 401 from here on, and the
// token route goes on minting tokens that work.
func (g *GitHubStand) EndTokens() {
	g.mu.Lock()
	defer g.mu.Unlock()
	clear(g.scopes)
}

func (g *GitHubStand) scopeOf(token string) (githubScope, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	scope, minted := g.scopes[token]
	return scope, minted
}

// liveScope is what token reaches and holds where the stand minted it, nothing gave it back or
// ended it, and its expires_at has not passed, since GitHub refuses a token past its expiry as bad
// credentials; it is false for every other credential.
func (g *GitHubStand) liveScope(token string) (githubScope, bool) {
	scope, minted := g.scopeOf(token)
	return scope, minted && !g.options.Now().After(scope.expires)
}

// personalPermissions is what a personal token holds on each repository it reads: a token of
// contents and metadata at read, the read a stored GitHub token of public repositories is for. A
// route that needs more refuses it 403, naming what it needs (refused).
var personalPermissions = map[string]string{"contents": "read", githubname.MetadataPermission: "read"}

// readerScope is what credential reads where GitHub knows it: a personal token's repositories
// (GitHubOptions.PersonalTokens), with personalPermissions and no expiry, or a minted token's
// scope while it is live (liveScope); false for every other credential. The routes that read a
// repository by name or id, POST /graphql and GET /rate_limit take a credential by it; the routes
// only an installation token reaches take one by liveScope alone.
func (g *GitHubStand) readerScope(credential string) (githubScope, bool) {
	if names, personal := g.options.PersonalTokens[credential]; personal {
		// A copy that is never nil: a token named with no repository is known and reads nothing.
		return githubScope{permissions: personalPermissions, personal: append([]string{}, names...)}, true
	}
	return g.liveScope(credential)
}

func (g *GitHubStand) forget(token string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	_, minted := g.scopes[token]
	delete(g.scopes, token)
	return minted
}
