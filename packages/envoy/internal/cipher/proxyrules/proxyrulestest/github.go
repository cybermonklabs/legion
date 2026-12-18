// packages/envoy/internal/cipher/proxyrules/proxyrulestest/github.go
// The GitHub stand-in a Service answers as: the App endpoints, routes that mint and revoke
// installation tokens, and routes that answer by the repositories and permissions a token holds.
// It records what it was asked and installs its Answer on a Service (Service.AnswerWith), so
// it can be a host of its own in the command or the bound host of a test's existing service.
package proxyrulestest

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
)

// GitHubOptions describes the App and installations the stand-in serves.
type GitHubOptions struct {
	Installations map[string]int64
	// AppKey verifies a bearer for GET or HEAD /app. A stand-in with no key refuses them.
	AppKey *rsa.PublicKey
	// Repositories lists the repositories an uncut token reaches, by installation account.
	Repositories map[string][]string
	// Token is the installation token every answer carries, and "" is a token of each owner's
	// own, ghs_standin_<owner>, so a row that mints for two owners can tell the two apart. A
	// request that named repositories is answered that token and the names it asked for, since
	// the repository route below tells one scope from another by the token string alone.
	Token string
	// Lifetime is how long from now each token's expires_at is, and zero is an hour, the life
	// GitHub gives one.
	Lifetime time.Duration
	// Answer is the answer the stand starts on, for a Go test that sets it at construction, and
	// the zero value is the ordinary mint. GitHubStand.Answers replaces it while the stand runs,
	// which is how one stack drives the answers one after another.
	Answer GitHubAnswer
	// DistinctTokens has every token request minted a token of its own, as GitHub mints one, by
	// adding the request's number to the string token would answer. The default answers one
	// string for each scope, so that two runs of a check read one value; a test that counts the
	// tokens left live, one for each request GitHub served, sets it.
	DistinctTokens bool
	// Permissions is what the App's installation on each owner holds, by owner: each permission
	// and its level. The installations listing names it, and the token route refuses a request
	// naming a permission the owner's map does not hold at that level or above, as GitHub does.
	// An owner it has no entry for, and every owner while it is nil, holds
	// standInGitHubPermissions. Every installation GitHub lists holds metadata at read, so an
	// installation of the shape GitHub lists names it: one that holds nothing else is how a test
	// drives the empty cut (secrets' emptyCut).
	Permissions map[string]map[string]string
	// Logins is a person's login token of an account, by token: a credential of no installation,
	// which reaches every repository of that account and holds loginPermissions there, as a
	// person's token reaches each repository they write to. It is what a stored GitHub login
	// behind the airlock is spent as, so a check tells the airlock's refusal of another
	// repository of the account (R12) from GitHub's: this stand takes the login on each of them.
	Logins map[string]string
}

// loginPermissions is what a login token of GitHubOptions.Logins holds on each repository of its
// account: every permission the stand's routes need, at the level each needs.
var loginPermissions = map[string]string{
	"administration": "write", "contents": "write", "issues": "write", "metadata": "read", "pull_requests": "write", "statuses": "write",
}

// GitHubAnswer is what a GitHubStand answers each token request with: the mode, and the one
// value a mode reads. It is a value rather than a word alone because two of the modes refuse one
// part of a request and mint every other, and the part they refuse has to be named. Its zero
// value is the ordinary mint.
type GitHubAnswer struct {
	Mode GitHubTokenAnswer
	// Repository is the repository GitHubTokensRefusedRepository refuses, read without regard to
	// case, as GitHub reads a repository name. Every other mode reads none.
	Repository string
}

// GitHubTokenAnswer is one of the six answers a GitHubStand gives a token request, which
// GitHubStand.Answers sets while the stand runs. The values are the words the answer route of
// cmd/dev-proxy-stands takes in its body, so a check script names the same six answers a Go
// test does. An account the App has no installation on is no answer of its own: leaving that
// account out of GitHubOptions.Installations is already that case.
type GitHubTokenAnswer string

const (
	// GitHubTokensOrdinary answers each token request what its own body asked for, with metadata
	// at read beside it, as GitHub does.
	GitHubTokensOrdinary GitHubTokenAnswer = "ordinary"
	// GitHubTokensRefused answers every token request HTTP 422 and mints nothing, which is what
	// GitHub answers a body naming a permission the installation does not hold. The answer says
	// nothing of a rate limit, so the minter reads it as the caller's scope and refuses the
	// release (secrets' refusal) rather than as the upstream's trouble, and no token is ever
	// released.
	GitHubTokensRefused GitHubTokenAnswer = "refuse"
	// GitHubTokensRefusedRepository answers that same 422 to a token request whose repositories
	// name the answer's Repository, and answers every other token request ordinarily. So a scope
	// naming that repository is refused while one naming another is minted, and a request that
	// leaves the repositories out is minted too: that is the reading a caller asking GitHub again
	// with fewer repositories makes to find which one was refused.
	GitHubTokensRefusedRepository GitHubTokenAnswer = "refuse-repository"
	// GitHubTokensRefusedPermissions answers that 422 to a token request whose body names any
	// permissions, which every profile's token request does (secrets' cut), and answers a request
	// that names none ordinarily. A per-owner refusal of the permissions alone is
	// GitHubOptions.Permissions instead, which refuses what that owner does not hold.
	GitHubTokensRefusedPermissions GitHubTokenAnswer = "refuse-permissions"
	// GitHubTokensWider answers each token request a token wider than its body asked for: every
	// repository of the account rather than the ones the body named, and a grant the body did not
	// name. GitHub applies the body it is sent, so a token like this is one something between the
	// broker and GitHub widened: the minter revokes it and releases nothing (secrets' heldBy). It
	// is how a check drives that path, which nothing else reaches.
	GitHubTokensWider GitHubTokenAnswer = "widen"
	// GitHubTokensFailOnce answers the next token request HTTP 503, as a GitHub outage does, and
	// mints nothing for it, and then answers as GitHubTokensOrdinary from the request after it on.
	// The minter retries a 503 (secrets.Retry), so a release against it mints at its second
	// attempt: it is how a check drives the retry, which nothing else reaches on a stack.
	GitHubTokensFailOnce GitHubTokenAnswer = "fail-once"
)

func (a GitHubAnswer) refuses(asked githubAccessTokens) bool {
	switch a.Mode {
	case GitHubTokensRefused:
		return true
	case GitHubTokensRefusedRepository:
		return slices.ContainsFunc(asked.Repositories, func(name string) bool {
			return strings.EqualFold(name, a.Repository)
		})
	case GitHubTokensRefusedPermissions:
		return len(asked.Permissions) > 0
	default:
		return false
	}
}

// standInGitHubPermissions is what this stand-in says an installation of the App holds where
// GitHubOptions.Permissions names none for its owner: what the installations listing names, and
// what a token holds when its request named none. A profile's permissions are cut to it (secrets'
// cut), so a profile asking for a permission it does not name, or for one at a level past it,
// has that entry left out, and the release says so.
var standInGitHubPermissions = map[string]string{
	"actions": "read", "checks": "read", "contents": "write", "metadata": "read", "pull_requests": "write", "statuses": "read",
}

// widerPermission is the grant a widened answer holds past what its body asked for. No stand-in
// profile asks for it, and the minter refuses a token holding a permission its request did not
// name, so it is the permission half of a token wider than asked.
const widerPermission, widerPermissionLevel = "administration", "write"

// GitHubCommitSHA is the one commit every repository of the GitHub stand holds: a commit status
// for it is written, and one for any other commit is refused 422, as GitHub refuses a status for
// a commit the repository does not hold. cmd/dev-proxy-stands' report names it
// (github_commit_sha), so a check script writes a status a caller can be granted.
const GitHubCommitSHA = "5fd1c0a5a4e3b2c1d0e9f8a7b6c5d4e3f2a1b0c9"

// GitHubStand serves fourteen routes. A github-app profile's installation token is made and spent
// over: GET /app/installations, which answers the installations it was given; POST
// /app/installations/{id}/access_tokens, which answers that installation's token, its expiry and
// what the token holds, read from the body the request sent; GET /repos/{owner}/{repo}, the
// read a caller makes with such a token, which answers only for a token this stand-in minted
// whose scope holds that repository; GET /repos/{owner}/{repo}/commits, the same read answered
// with an ETag, which answers 304 to a request whose If-None-Match names an ETag it gave that
// request's own token (answerCommits); DELETE /installation/token, the revoke the minter makes
// of a token it minted and will not release; and the six routes a check reads what a token
// holds at (answerHeld): GET /repos/{owner}/{repo}/keys, GET /orgs/{org}/installations, and the
// writes POST /repos/{owner}/{repo}/statuses/{sha}, POST /repos/{owner}/{repo}/pulls/{n}/reviews,
// PUT /repos/{owner}/{repo}/collaborators/{user} and POST
// /repos/{owner}/{repo}/issues/{n}/comments. POST /graphql takes any credential of the stand's,
// whatever its body names, as GitHub's GraphQL reads its resources from the body. GET and HEAD
// /app take the App's own signed token, and GET /installation/repositories lists the
// repositories an installation token reaches. A login token (GitHubOptions.Logins) is taken
// wherever an installation token of its account is, but at the installation's own routes.
// Pointing BROKER_AIRLOCK_TEST_GITHUB_API_BASE at a Service answering as one makes a github-app
// secret mint against this process.
//
// Each write it answers as done, the GraphQL call among them, leaves a receipt (Receipts): the
// route and the repository it wrote to, which is how a check tells which repository a call
// reached.
//
// It remembers what each token it minted reaches and holds, since the installation's routes
// decide on that scope, and the token each ETag of the commits route was given to. The stand
// serves several callers at once, so it holds those records and the current token-route answer
// under the same lock.
type GitHubStand struct {
	receipts
	options GitHubOptions

	mu     sync.Mutex
	answer GitHubAnswer
	scopes map[string]githubScope
	minted int
	etags  map[string]string
}

// githubScope is what one minted token reaches and holds: the account it was minted for, the
// repositories of that account it names, where none is every repository the installation
// reaches, and the permissions the token route answered it holds, each at its level.
type githubScope struct {
	owner        string
	repositories []string
	permissions  map[string]string
}

// reaches reports whether the token reaches repository of owner, or owner's account itself where
// repository is "", without regard to case, as GitHub compares logins and names. A scope that
// names no repository reaches every repository of its account, which is the token a scope that
// named none is minted as.
func (s githubScope) reaches(owner, repository string) bool {
	if !strings.EqualFold(s.owner, owner) {
		return false
	}
	return repository == "" || len(s.repositories) == 0 ||
		slices.ContainsFunc(s.repositories, func(name string) bool { return strings.EqualFold(name, repository) })
}

// NewGitHubStand makes a stand-in for the given App and installations.
func NewGitHubStand(o GitHubOptions) *GitHubStand {
	answer := o.Answer
	if answer.Mode == "" {
		answer.Mode = GitHubTokensOrdinary
	}
	if o.Repositories != nil {
		o.Repositories = maps.Clone(o.Repositories)
		for owner, names := range o.Repositories {
			names = slices.Clone(names)
			slices.Sort(names)
			o.Repositories[owner] = names
		}
	}
	return &GitHubStand{options: o, answer: answer, scopes: map[string]githubScope{}, etags: map[string]string{}}
}

func (g *GitHubStand) held(owner string) map[string]string {
	if held, set := g.options.Permissions[owner]; set {
		return held
	}
	return standInGitHubPermissions
}

// holdsAll reports whether the App's installation on owner holds every permission asked names,
// each at the level asked or above, and whether each is asked at a level GitHub gives it: GitHub
// answers 422 to a request past what the installation holds, and to workflows or profile at read.
func (g *GitHubStand) holdsAll(owner string, asked map[string]string) bool {
	held := g.held(owner)
	for permission, level := range asked {
		if githubname.LevelRank(level) == 0 || githubname.LevelRank(held[permission]) < githubname.LevelRank(level) {
			return false
		}
		if level == "read" && githubname.WriteOnlyPermission(permission) {
			return false
		}
	}
	return true
}

// Answers replaces what the token requests from here on are answered with - every one of them,
// but for GitHubTokensFailOnce, which answers the next one alone and then the ordinary mint -
// which is how one run of a stack drives the ordinary mint, each refusal, the token wider than
// asked and the one outage a retry rides out, one after another. It mints nothing itself, so a
// token already minted keeps its string, but it does not keep what that string reaches: one
// string stands for one owner and one repository list (token), and every mint of that scope
// records anew what it reaches (remember), under the answer in force at the time. So a widened
// mint of a scope an ordinary mint already minted widens what that one string reaches, and the
// minter's revoke of the widened token leaves the string a credential of nobody's (forget). A
// check that wants an ordinary token after another answer minted its scope mints it again.
func (g *GitHubStand) Answers(answer GitHubAnswer) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.answer = answer
}

func (g *GitHubStand) answering() GitHubAnswer {
	g.mu.Lock()
	defer g.mu.Unlock()
	answer := g.answer
	if answer.Mode == GitHubTokensFailOnce {
		g.answer = GitHubAnswer{Mode: GitHubTokensOrdinary}
	}
	return answer
}

// owners names every owner the App is installed on, in order, so two runs answer one list.
func (g *GitHubStand) owners() []string {
	owners := make([]string, 0, len(g.options.Installations))
	for owner := range g.options.Installations {
		owners = append(owners, owner)
	}
	slices.Sort(owners)
	return owners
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

func (g *GitHubStand) remember(token, owner string, repositories []string, permissions map[string]string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	names := slices.Clone(repositories)
	slices.Sort(names)
	g.scopes[token] = githubScope{owner: owner, repositories: names, permissions: maps.Clone(permissions)}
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

// credentialScope is what a credential reaches and holds at the routes a token is spent at: an
// installation token's scope (scopeOf), or a login token's (GitHubOptions.Logins), which reaches
// every repository of its account with loginPermissions.
func (g *GitHubStand) credentialScope(credential string) (githubScope, bool) {
	if scope, minted := g.scopeOf(credential); minted {
		return scope, true
	}
	if account, login := g.options.Logins[credential]; login && credential != "" {
		return githubScope{owner: account, permissions: loginPermissions}, true
	}
	return githubScope{}, false
}

func (g *GitHubStand) forget(token string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	_, minted := g.scopes[token]
	delete(g.scopes, token)
	return minted
}

// Answer is GitHub's answer to each of the fourteen routes, and a 404 naming anything else: a
// caller that called a route this stand-in does not serve reads which one rather than an empty
// answer.
func (g *GitHubStand) Answer(w http.ResponseWriter, _ *http.Request, seen Request) bool {
	w.Header().Set("Content-Type", "application/json")
	switch route := g.route(seen); route.name {
	case "app":
		scheme, token, ok := strings.Cut(seen.Header.Get("Authorization"), " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || !validAppJWT(g.options.AppKey, strings.TrimSpace(token)) {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "Bad credentials"})
			break
		}
		w.WriteHeader(http.StatusOK)
	case "installations":
		installations := []map[string]any{}
		for _, owner := range g.owners() {
			installations = append(installations, map[string]any{
				"id":          g.options.Installations[owner],
				"account":     map[string]string{"login": owner},
				"permissions": g.held(owner),
			})
		}
		_ = json.NewEncoder(w).Encode(installations)
	case "token":
		g.answerToken(w, seen, route.owner)
	case "repository":
		g.answerRepository(w, githubCredential(seen), route.owner, route.repository)
	case "commits":
		g.answerCommits(w, seen, route)
	case "installation-repositories":
		g.answerInstallationRepositories(w, githubCredential(seen))
	case "revoke":
		g.answerRevoke(w, githubCredential(seen))
	case "keys", "org-installations", "statuses", "reviews", "collaborators", "comments":
		g.answerHeld(w, seen, route)
	case "graphql":
		g.answerGraphQL(w, githubCredential(seen))
	default:
		http.Error(w, "the GitHub stand-in serves GET and HEAD /app, GET /app/installations, POST /app/installations/{id}/access_tokens, GET /repos/{owner}/{repo}, GET /repos/{owner}/{repo}/commits, GET /installation/repositories, DELETE /installation/token, GET /repos/{owner}/{repo}/keys, GET /orgs/{org}/installations, POST /repos/{owner}/{repo}/statuses/{sha}, POST /repos/{owner}/{repo}/pulls/{n}/reviews, PUT /repos/{owner}/{repo}/collaborators/{user}, POST /repos/{owner}/{repo}/issues/{n}/comments and POST /graphql, not "+seen.Method+" "+seen.Path, http.StatusNotFound)
	}
	return true
}

// validAppJWT reports whether key verifies an RS256 token signed for at most ten minutes.
func validAppJWT(key *rsa.PublicKey, token string) bool {
	_, signedFor, err := AppJWTClaims(key, token)
	return err == nil && signedFor > 0 && signedFor <= 10*time.Minute
}

// AppJWTClaims reads token as the App's JSON Web Token: three parts, a header that names RS256,
// claims that name an iat and an exp, and a signature that key verifies. It answers the issuer,
// iss, and how long the token is signed for, its exp less its iat, and an error, which never
// holds the token, where it is no such token. It holds the token to no window: a caller holds
// signedFor to its own.
func AppJWTClaims(key *rsa.PublicKey, token string) (issuer string, signedFor time.Duration, err error) {
	if key == nil {
		return "", 0, errors.New("there is no App key to verify the token with")
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", 0, fmt.Errorf("the token has %d parts; want 3", len(parts))
	}
	var header struct {
		Algorithm string `json:"alg"`
	}
	if err := decodeJWTPart(parts[0], &header); err != nil {
		return "", 0, fmt.Errorf("the token's header: %w", err)
	}
	if header.Algorithm != "RS256" {
		return "", 0, fmt.Errorf("the token's alg is %q; want RS256", header.Algorithm)
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return "", 0, fmt.Errorf("the token's signature: %w", err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], signature); err != nil {
		return "", 0, fmt.Errorf("the App's key does not verify the token: %w", err)
	}
	var claims struct {
		Issuer    string `json:"iss"`
		IssuedAt  int64  `json:"iat"`
		ExpiresAt int64  `json:"exp"`
	}
	if err := decodeJWTPart(parts[1], &claims); err != nil {
		return "", 0, fmt.Errorf("the token's claims: %w", err)
	}
	if claims.IssuedAt <= 0 {
		return "", 0, errors.New("the token's claims name no iat")
	}
	return claims.Issuer, time.Duration(claims.ExpiresAt-claims.IssuedAt) * time.Second, nil
}

// decodeJWTPart reads part, one dot-separated part of a JSON Web Token, base64url without padding,
// as the JSON it holds into into.
func decodeJWTPart(part string, into any) error {
	raw, err := base64.RawURLEncoding.DecodeString(part)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, into)
}

// answerToken is GitHub's answer to one access_tokens request: the token, its expiry and what
// GitHub says the token holds, which is what the minter checks its request against (secrets'
// heldBy). A request naming a permission the owner's installation does not hold at that level,
// or workflows or profile at read, is answered 422 and minted nothing, as GitHub answers it
// (holdsAll). The answer echoes the body: a selection of the repositories it named, or all of the
// account's when it named none, and the permissions it asked for, or all the installation holds
// when it named none, with metadata at read beside them wherever they do not name it
// (githubname.MetadataPermission). The other answers (Answers) answer in its place: three that
// refuse this request or every one, one that mints wider than asked, and one outage before it.
func (g *GitHubStand) answerToken(w http.ResponseWriter, seen Request, owner string) {
	answering := g.answering()
	asked := githubTokenRequest(seen)
	if answering.Mode == GitHubTokensFailOnce {
		// GitHub's own 503, which mints nothing. The minter retries it (secrets.Retry), and
		// answering has already put the stand back to the ordinary mint, so the retry is minted.
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Service Unavailable", "status": "503"})
		return
	}
	if answering.refuses(asked) || !g.holdsAll(owner, asked.Permissions) {
		// GitHub's own 422, which mints nothing. One body serves whichever part the answer
		// refuses: the minter reads the status alone and quotes none of GitHub's text (secrets'
		// refusal), which it writes from the request it sent.
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"message":           "The permissions requested are not granted to this installation.",
			"documentation_url": "https://docs.github.com/rest/apps/apps#create-an-installation-access-token-for-an-app",
			"status":            "422",
		})
		return
	}
	token := g.token(owner, asked.Repositories)
	selection, repositories := "selected", asked.Repositories
	if len(repositories) == 0 {
		selection = "all"
	}
	permissions := maps.Clone(asked.Permissions)
	if len(permissions) == 0 {
		permissions = maps.Clone(g.held(owner))
	}
	if permissions == nil {
		permissions = map[string]string{}
	}
	if _, named := permissions[githubname.MetadataPermission]; !named {
		permissions[githubname.MetadataPermission] = "read"
	}
	if answering.Mode == GitHubTokensWider {
		selection, repositories = "all", nil
		wider := maps.Clone(permissions)
		wider[widerPermission] = widerPermissionLevel
		permissions = wider
	}
	g.remember(token, owner, repositories, permissions)
	lifetime := g.options.Lifetime
	if lifetime <= 0 {
		lifetime = time.Hour
	}
	answer := map[string]any{
		"token":                token,
		"expires_at":           time.Now().Add(lifetime).UTC().Format(time.RFC3339),
		"permissions":          permissions,
		"repository_selection": selection,
	}
	if len(repositories) > 0 {
		named := make([]map[string]string, 0, len(repositories))
		for _, repository := range repositories {
			named = append(named, map[string]string{"name": repository, "full_name": owner + "/" + repository})
		}
		answer["repositories"] = named
	}
	// 201 and an expires_at: the minter refuses any other status and refuses a token with no
	// expiry, so an answer short of both is no answer at all.
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(answer)
}

// answerRepository is the read a caller makes with a token this stand-in minted, or with a login
// token: the repository for a credential whose scope holds it; 404 for a repository of that same
// account outside the scope and for a repository of any other account, which is how GitHub
// answers a repository a token cannot see; and 401 for a credential this stand-in never minted.
func (g *GitHubStand) answerRepository(w http.ResponseWriter, credential, owner, repository string) {
	scope, minted := g.credentialScope(credential)
	if !minted {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Bad credentials"})
		return
	}
	if !scope.reaches(owner, repository) {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Not Found"})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"name":      repository,
		"full_name": owner + "/" + repository,
		"owner":     map[string]string{"login": owner},
		"private":   true,
	})
}

// answerCommits is answerRepository's read of a repository's commits, answered with an ETag, as
// GitHub answers it: 304 and no body to a request whose If-None-Match names an ETag this
// stand-in gave that request's own token, and otherwise the one commit every repository holds
// (GitHubCommitSHA) under a new ETag, which it remembers giving that token. GitHub's ETag of
// such a read is the credential's that made it, so a revalidation under another token is
// answered whole. A credential this stand-in never minted is answered 401, and a repository its
// token does not reach 404, as answerRepository answers them.
func (g *GitHubStand) answerCommits(w http.ResponseWriter, seen Request, route githubRoute) {
	credential := githubCredential(seen)
	scope, minted := g.scopeOf(credential)
	if !minted {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Bad credentials"})
		return
	}
	if !scope.reaches(route.owner, route.repository) {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Not Found"})
		return
	}
	asked := seen.Header.Get("If-None-Match")
	g.mu.Lock()
	if holder, given := g.etags[asked]; given && holder == credential {
		g.mu.Unlock()
		w.Header().Del("Content-Type")
		w.Header().Set("ETag", asked)
		w.WriteHeader(http.StatusNotModified)
		return
	}
	etag := `"commits-` + strconv.Itoa(len(g.etags)+1) + `"`
	g.etags[etag] = credential
	g.mu.Unlock()
	w.Header().Set("ETag", etag)
	_ = json.NewEncoder(w).Encode([]map[string]string{{"sha": GitHubCommitSHA}})
}

// answerInstallationRepositories lists the named repositories of a cut token or the configured
// repositories of an uncut token. It refuses a credential the stand did not mint or revoked.
func (g *GitHubStand) answerInstallationRepositories(w http.ResponseWriter, credential string) {
	scope, minted := g.scopeOf(credential)
	if !minted {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Bad credentials"})
		return
	}
	names := scope.repositories
	if len(names) == 0 {
		names = g.options.Repositories[scope.owner]
	}
	type repository struct {
		FullName string            `json:"full_name"`
		Name     string            `json:"name"`
		Owner    map[string]string `json:"owner"`
	}
	repositories := make([]repository, len(names))
	if len(names) > 0 {
		owner := map[string]string{"login": scope.owner}
		for i, name := range names {
			repositories[i] = repository{FullName: scope.owner + "/" + name, Name: name, Owner: owner}
		}
	}
	_ = json.NewEncoder(w).Encode(struct {
		TotalCount   int          `json:"total_count"`
		Repositories []repository `json:"repositories"`
	}{TotalCount: len(repositories), Repositories: repositories})
}

// answerHeld answers one of the six routes that read what a token holds, as GitHub does: 401
// to a credential this stand-in never minted, one given back, or no login of its own; 404 to a
// token of another account, or of other repositories, since GitHub shows a token nothing it
// cannot reach; 403 to a token that does not hold the route's permission at the level it needs,
// naming both; and then the route's own answer: an empty list of deploy keys, the App's
// installations on the organization, a commit status written, or 422 for a commit other than
// GitHubCommitSHA, as GitHub refuses a status for a commit the repository does not hold, a
// review submitted, a collaborator invited and a comment written. Each write it answers as done
// leaves its receipt.
func (g *GitHubStand) answerHeld(w http.ResponseWriter, seen Request, route githubRoute) {
	scope, minted := g.credentialScope(githubCredential(seen))
	switch {
	case !minted:
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Bad credentials"})
		return
	case !scope.reaches(route.owner, route.repository):
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Not Found"})
		return
	case githubname.LevelRank(scope.permissions[route.permission]) < githubname.LevelRank(route.level):
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"message": "Resource not accessible by integration",
			"needs":   route.permission + ":" + route.level,
		})
		return
	}
	switch route.name {
	case "keys":
		_ = json.NewEncoder(w).Encode([]any{})
	case "org-installations":
		installations := []map[string]any{}
		for _, owner := range g.owners() {
			if strings.EqualFold(owner, route.owner) {
				installations = append(installations, map[string]any{"id": g.options.Installations[owner], "account": map[string]string{"login": owner}})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(installations), "installations": installations})
	case "statuses":
		if route.sha != GitHubCommitSHA {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "No commit found for SHA: " + route.sha})
			return
		}
		var asked struct {
			State   string `json:"state"`
			Context string `json:"context"`
		}
		_ = json.Unmarshal([]byte(seen.Body), &asked)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{"state": asked.State, "context": asked.Context, "sha": route.sha})
		g.add(route.name, http.StatusCreated, route.owner+"/"+route.repository)
	case "reviews":
		var asked struct {
			Event string `json:"event"`
			Body  string `json:"body"`
		}
		_ = json.Unmarshal([]byte(seen.Body), &asked)
		state := map[string]string{"APPROVE": "APPROVED", "REQUEST_CHANGES": "CHANGES_REQUESTED"}[asked.Event]
		if state == "" {
			state = "COMMENTED"
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "state": state, "body": asked.Body,
			"pull_request_url": "https://api.github.com/repos/" + route.owner + "/" + route.repository + "/pulls/" + route.number})
		g.add(route.name, http.StatusOK, route.owner+"/"+route.repository)
	case "collaborators":
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"invitee": map[string]string{"login": route.user},
			"repository": map[string]string{"full_name": route.owner + "/" + route.repository}})
		g.add(route.name, http.StatusCreated, route.owner+"/"+route.repository)
	case "comments":
		var asked struct {
			Body string `json:"body"`
		}
		_ = json.Unmarshal([]byte(seen.Body), &asked)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "body": asked.Body,
			"issue_url": "https://api.github.com/repos/" + route.owner + "/" + route.repository + "/issues/" + route.number})
		g.add(route.name, http.StatusCreated, route.owner+"/"+route.repository)
	}
}

// answerGraphQL is GitHub's answer to POST /graphql: 401 to a credential that is no token of this
// stand-in's or login of its own, and otherwise an empty data object, whatever the query, since
// GraphQL names what it reads and writes in its body, which this stand-in does not run. Its
// receipt names the credential's account, the one thing of a resource it knows.
func (g *GitHubStand) answerGraphQL(w http.ResponseWriter, credential string) {
	scope, known := g.credentialScope(credential)
	if !known {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Bad credentials"})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{}})
	g.add("graphql", http.StatusOK, scope.owner)
}

// answerRevoke is GitHub's answer to the revoke a caller makes with the token itself, which the
// minter makes of a token it minted and will not release
// (secrets.GitHubApp.revokeInstallationToken): 204 and no body for a token this stand-in minted,
// which it then forgets, so a later read with that token is refused as any other credential of
// nobody's is; and 401 for a credential it never minted, as the repository route answers one.
// GitHub's own 204 carries no body, so the content type Answer set is dropped again.
func (g *GitHubStand) answerRevoke(w http.ResponseWriter, credential string) {
	if !g.forget(credential) {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Bad credentials"})
		return
	}
	w.Header().Del("Content-Type")
	w.WriteHeader(http.StatusNoContent)
}

type githubAccessTokens struct {
	Repositories []string          `json:"repositories"`
	Permissions  map[string]string `json:"permissions"`
}

func githubTokenRequest(seen Request) githubAccessTokens {
	var asked githubAccessTokens
	if strings.TrimSpace(seen.Body) == "" {
		return asked
	}
	_ = json.Unmarshal([]byte(seen.Body), &asked)
	return asked
}

// githubCredential is the credential a request presented, read from the Authorization header
// GitHub takes one in: "Bearer <token>", which the minter and a curl of the API both send, and
// "token <token>", which GitHub takes as well. The scheme is read without regard to case, as
// GitHub reads it. It is "" for a request that presented none, which is no token of this
// stand-in's, so such a request is refused with every other unminted one.
func githubCredential(seen Request) string {
	header := seen.Header.Get("Authorization")
	for _, scheme := range []string{"Bearer ", "token "} {
		if len(header) >= len(scheme) && strings.EqualFold(header[:len(scheme)], scheme) {
			return strings.TrimSpace(header[len(scheme):])
		}
	}
	return ""
}

type githubRoute struct {
	name                   string
	owner, repository, sha string
	// number is a pull request's or an issue's number, and user the login a collaborator route
	// names.
	number, user      string
	permission, level string
}

// route identifies one of the stand's fourteen routes, with its account, repository or required
// permission where it has one. A token request for an installation id no owner holds is
// unrecognized, so the minter reads a 404 rather than a token belonging to nobody.
func (g *GitHubStand) route(seen Request) githubRoute {
	if seen.Method == http.MethodPost && seen.Path == "/graphql" {
		return githubRoute{name: "graphql"}
	}
	if (seen.Method == http.MethodGet || seen.Method == http.MethodHead) && seen.Path == "/app" {
		return githubRoute{name: "app"}
	}
	if seen.Method == http.MethodGet && seen.Path == "/app/installations" {
		return githubRoute{name: "installations"}
	}
	if seen.Method == http.MethodGet && seen.Path == "/installation/repositories" {
		return githubRoute{name: "installation-repositories"}
	}
	if seen.Method == http.MethodDelete && seen.Path == "/installation/token" {
		return githubRoute{name: "revoke"}
	}
	if held, ok := heldRoute(seen); ok {
		return held
	}
	if rest, isRepository := strings.CutPrefix(seen.Path, "/repos/"); isRepository && seen.Method == http.MethodGet {
		account, name, named := strings.Cut(rest, "/")
		if named && account != "" && name != "" && !strings.Contains(name, "/") {
			return githubRoute{name: "repository", owner: account, repository: name}
		}
		if repository, commits := strings.CutSuffix(name, "/commits"); named && account != "" && repository != "" && commits && !strings.Contains(repository, "/") {
			return githubRoute{name: "commits", owner: account, repository: repository}
		}
	}
	rest, isToken := strings.CutSuffix(strings.TrimPrefix(seen.Path, "/app/installations/"), "/access_tokens")
	if seen.Method != http.MethodPost || !isToken {
		return githubRoute{}
	}
	id, err := strconv.ParseInt(rest, 10, 64)
	if err != nil {
		return githubRoute{}
	}
	for _, owner := range g.owners() {
		if g.options.Installations[owner] == id {
			return githubRoute{name: "token", owner: owner}
		}
	}
	return githubRoute{}
}

// heldRoute reads which of the six routes that read what a token holds a request is, and false
// for every other request: GET /repos/{owner}/{repo}/keys, a repository's deploy keys, which
// needs administration; GET /orgs/{org}/installations, an organization's installations, which
// needs organization_administration; POST /repos/{owner}/{repo}/statuses/{sha}, a commit status,
// which needs statuses at write; POST /repos/{owner}/{repo}/pulls/{n}/reviews, a review, which
// needs pull_requests at write; PUT /repos/{owner}/{repo}/collaborators/{user}, an invitation,
// which needs administration at write; and POST /repos/{owner}/{repo}/issues/{n}/comments, a
// comment, which needs issues at write. These are the permissions of GitHub's own REST
// description for each route.
func heldRoute(seen Request) (githubRoute, bool) {
	parts := strings.Split(strings.TrimPrefix(seen.Path, "/"), "/")
	onRepository := len(parts) >= 4 && parts[0] == "repos" && parts[1] != "" && parts[2] != ""
	switch {
	case seen.Method == http.MethodGet && len(parts) == 4 && onRepository && parts[3] == "keys":
		return githubRoute{name: "keys", owner: parts[1], repository: parts[2], permission: "administration", level: "read"}, true
	case seen.Method == http.MethodGet && len(parts) == 3 && parts[0] == "orgs" && parts[2] == "installations" && parts[1] != "":
		return githubRoute{name: "org-installations", owner: parts[1], permission: "organization_administration", level: "read"}, true
	case seen.Method == http.MethodPost && len(parts) == 5 && onRepository && parts[3] == "statuses" && parts[4] != "":
		return githubRoute{name: "statuses", owner: parts[1], repository: parts[2], sha: parts[4], permission: "statuses", level: "write"}, true
	case seen.Method == http.MethodPost && len(parts) == 6 && onRepository && parts[3] == "pulls" && parts[4] != "" && parts[5] == "reviews":
		return githubRoute{name: "reviews", owner: parts[1], repository: parts[2], number: parts[4], permission: "pull_requests", level: "write"}, true
	case seen.Method == http.MethodPut && len(parts) == 5 && onRepository && parts[3] == "collaborators" && parts[4] != "":
		return githubRoute{name: "collaborators", owner: parts[1], repository: parts[2], user: parts[4], permission: "administration", level: "write"}, true
	case seen.Method == http.MethodPost && len(parts) == 6 && onRepository && parts[3] == "issues" && parts[4] != "" && parts[5] == "comments":
		return githubRoute{name: "comments", owner: parts[1], repository: parts[2], number: parts[4], permission: "issues", level: "write"}, true
	}
	return githubRoute{}, false
}
