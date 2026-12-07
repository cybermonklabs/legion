// packages/envoy/internal/cipher/proxyrules/proxyrulestest/github.go
// The GitHub stand-in a Service answers as: the App endpoints, routes that mint and revoke
// installation tokens, routes that answer by the repositories and permissions a token holds, and
// GitHub's rate limits, which it counts for each installation as GitHub does and reads back by
// window. It records what it was asked and installs its Answer on a Service (Service.AnswerWith),
// so it can be a host of its own in the command or the bound host of a test's existing service.
package proxyrulestest

import (
	"bufio"
	"bytes"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
)

// GitHubOptions describes the App and installations the stand-in serves.
type GitHubOptions struct {
	// Installations is the App's installation id on each owner it is installed on.
	Installations map[string]int64
	// AppInstallations is the installations of each further App the stand serves, by App id,
	// for a stand that serves several Apps, as one GitHub does: GET /app/installations answers,
	// and POST /app/installations/{id}/access_tokens mints for, the installations of the App
	// whose JWT names it as its issuer (iss), and Installations to a call whose JWT names no App
	// here and to a call with no JWT, so a stand given Installations alone answers as it always
	// has. A token of one of these installations carries its installation id, since two Apps may
	// be installed on one owner.
	AppInstallations map[string]map[string]int64
	// Clock is the clock the stand keeps its rate-limit windows by, and nil is the wall clock. A
	// test that moves a fake clock past a reset gives the stand that same clock.
	Clock func() time.Time
	// ETags has each 200 answer to a GET carry an ETag of its body, and a GET whose
	// If-None-Match names it answered 304 Not Modified, as GitHub answers it, so a conditional
	// client (the airlock's) reads GitHub's own 304 from the stand. Without it no answer carries
	// a validator, so a client that stores answers by one stores none.
	ETags bool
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
}

// GitHubAnswer is what a GitHubStand answers each token request with, or each call an
// installation token makes: the mode, and the one value a mode reads. It is a value rather than a
// word alone because two of the modes refuse one part of a request and mint every other, and the
// part they refuse has to be named. Its zero value is the ordinary mint.
type GitHubAnswer struct {
	Mode GitHubTokenAnswer
	// Repository is the repository GitHubTokensRefusedRepository refuses, read without regard to
	// case, as GitHub reads a repository name. Every other mode reads none.
	Repository string
}

// GitHubTokenAnswer is one of the answers a GitHubStand gives, which GitHubStand.Answers sets
// while the stand runs: six to a token request, and GitHubSecondaryLimit, which holds every call
// an installation token makes. The six values are the words the answer route of
// cmd/dev-proxy-stands takes in its body, so a check script names the same six answers a Go test
// does; GitHubSecondaryLimit is a Go test's alone. An account the App has no installation on is
// no answer of its own: leaving that account out of GitHubOptions.Installations is already that
// case.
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
	// GitHubSecondaryLimit holds every installation under GitHub's secondary limit: each call an
	// installation token makes is answered 429 with Retry-After: 60, its limit headers, whose
	// remaining count is not 0, and a body of no words, which githubrate reads as a secondary
	// limit, and is counted as any other answered call. A token request is minted ordinarily, since
	// it carries the App's JWT and no installation token. The body says nothing because this file
	// may not spell GitHub's wording of its limits (secrets' scan of internal/cipher).
	GitHubSecondaryLimit GitHubTokenAnswer = "secondary-limit"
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

// GitHubStand serves eleven routes. A github-app profile's installation token is made and spent
// over: GET /app/installations, which answers the installations of the App whose JWT signs the
// call; POST /app/installations/{id}/access_tokens, which answers that installation's token, its
// expiry and what the token holds, read from the body the request sent; GET
// /repos/{owner}/{repo}, the read a caller makes with such a token, which answers only for a
// token this stand-in minted whose scope holds that repository; DELETE /installation/token, the
// revoke the minter makes of a token it minted and will not release; and the three routes a check
// reads what a token holds at (answerHeld): GET /repos/{owner}/{repo}/keys, GET
// /orgs/{org}/installations and POST /repos/{owner}/{repo}/statuses/{sha}. GET and HEAD /app
// take the App's own signed token, GET /installation/repositories lists the repositories an
// installation token reaches, GET /rate_limit answers an installation's two counters in the shape
// GitHub answers them (testdata/rate-limit.txt), and POST /graphql answers {"data":{}}.
// Pointing BROKER_AIRLOCK_TEST_GITHUB_API_BASE at a Service answering as one makes a github-app
// secret mint against this process.
//
// It counts what GitHub counts, by installation: each answer to a call made with a token it
// minted carries GitHub's five limit headers, of the core counter, or of the GraphQL one for POST
// /graphql, whose used count rises by one for each answered call but a 304 and GET /rate_limit,
// which GitHub charges nothing for. An installation's two counters share one window, which begins
// at the first call, GET /rate_limit or mint of the installation the stand answers after the last
// window ended, and resets an hour later on the stand's clock (GitHubOptions.Clock), as GitHub's
// does, or at once at CloseWindows. Each window keeps its reset, its calls, its writes
// (POST, PATCH, PUT and DELETE, and a POST /graphql whose operation is a mutation: the meter's
// rule, graphqlWrite), and its access_tokens requests, which carry the App's JWT and are no call
// of the installation's, as its mints; and of the calls and writes, those that reached the stand
// through AnswerCipherd rather than Answer. Windows and CloseWindows read them back, and
// WindowsHandler serves both.
//
// It remembers what each token it minted reaches and holds, since the installation's routes
// decide on that scope. The stand serves several callers at once, so it holds the record, the
// counts and the current token-route answer under the same lock.
type GitHubStand struct {
	options GitHubOptions

	mu     sync.Mutex
	answer GitHubAnswer
	scopes map[string]githubScope
	minted int
	// counted is what the stand counted of each installation, by its id.
	counted map[string]*githubCounts
}

// githubScope is what one minted token reaches and holds: the installation it was minted on and
// that installation's account, the repositories of that account it names, where none is every
// repository the installation reaches, and the permissions the token route answered it holds,
// each at its level.
type githubScope struct {
	installation int64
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
	return &GitHubStand{options: o, answer: answer, scopes: map[string]githubScope{}, counted: map[string]*githubCounts{}}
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
// asked and the one outage a retry rides out, one after another. GitHubSecondaryLimit holds every
// installation's calls until another answer replaces it. It mints nothing itself, so a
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

// holding reports whether the stand holds every installation under the secondary limit.
func (g *GitHubStand) holding() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.answer.Mode == GitHubSecondaryLimit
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

// owners names every owner the App of installations is installed on, in order, so two runs answer
// one list.
func owners(installations map[string]int64) []string {
	return slices.Sorted(maps.Keys(installations))
}

// installationsOf is the installations of the App whose JWT names issuer as its issuer:
// GitHubOptions.AppInstallations' entry for that App, and Installations for an issuer it has no
// entry for and for "", a call with no JWT.
func (g *GitHubStand) installationsOf(issuer string) map[string]int64 {
	if installations, set := g.options.AppInstallations[issuer]; set && issuer != "" {
		return installations
	}
	return g.options.Installations
}

// installed reports whether installation, an id in decimal as a window names it, is one of an App
// the stand serves.
func (g *GitHubStand) installed(installation string) bool {
	id, err := strconv.ParseInt(installation, 10, 64)
	if err != nil || strconv.FormatInt(id, 10) != installation {
		return false
	}
	installedOn := func(installations map[string]int64) bool {
		for _, installed := range installations {
			if installed == id {
				return true
			}
		}
		return false
	}
	if installedOn(g.options.Installations) {
		return true
	}
	for _, installations := range g.options.AppInstallations {
		if installedOn(installations) {
			return true
		}
	}
	return false
}

// appIssuer is the issuer (iss) the App JWT a call carries names, read without its signature, and
// "" for a call that carries no such token: the stand tells its Apps apart by it, as GitHub tells
// them apart by the key that signed the token.
func appIssuer(seen Request) string {
	parts := strings.Split(githubCredential(seen), ".")
	if len(parts) != 3 {
		return ""
	}
	var claims struct {
		Issuer string `json:"iss"`
	}
	if decodeJWTPart(parts[1], &claims) != nil {
		return ""
	}
	return claims.Issuer
}

// token is the installation token this stand-in answers for owner, and a token of its own for a
// request that named repositories: GitHub mints a token for each request, and a stand-in that
// answered one string for every scope could not tell a caller of named repositories from a wide
// one at its repository route. Two requests naming the same repositories are answered the same
// token, so two runs of a check read one value, and what that token reaches is what the last mint
// of that scope recorded (remember) - unless DistinctTokens is set, which numbers each request's
// token. A token of an installation other than Installations' own for owner, one of
// AppInstallations', carries the installation's id, so two Apps' tokens on one owner differ.
func (g *GitHubStand) token(owner string, installation int64, repositories []string) string {
	token := g.options.Token
	if token == "" {
		token = "ghs_standin_" + owner
	}
	if g.options.Installations[owner] != installation {
		token += "_" + strconv.FormatInt(installation, 10)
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

func (g *GitHubStand) remember(token, owner string, installation int64, repositories []string, permissions map[string]string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	names := slices.Clone(repositories)
	slices.Sort(names)
	g.scopes[token] = githubScope{installation: installation, owner: owner, repositories: names, permissions: maps.Clone(permissions)}
}

func (g *GitHubStand) scopeOf(token string) (githubScope, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	scope, minted := g.scopes[token]
	return scope, minted
}

func (g *GitHubStand) forget(token string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	_, minted := g.scopes[token]
	delete(g.scopes, token)
	return minted
}

// Answer is GitHub's answer to each of the eleven routes, and a 404 naming anything else: a
// caller that called a route this stand-in does not serve reads which one rather than an empty
// answer. It is the stand as a command behind the airlock reaches it (cmd/dev-proxy-stands'
// github-tls stand), so no call it answers counts as cipherd's own.
func (g *GitHubStand) Answer(w http.ResponseWriter, _ *http.Request, seen Request) bool {
	g.serve(w, seen, false)
	return true
}

// AnswerCipherd is Answer as the broker's minter reaches the stand (cmd/dev-proxy-stands' plain
// github stand, BROKER_AIRLOCK_TEST_GITHUB_API_BASE): it answers each route as Answer does, and
// counts each call and write it answers in its window's cipherd_calls and cipherd_writes too,
// whatever the route, since every call that reaches the minter's base is one cipherd makes for
// itself, such as the give-back DELETE /installation/token.
func (g *GitHubStand) AnswerCipherd(w http.ResponseWriter, _ *http.Request, seen Request) bool {
	g.serve(w, seen, true)
	return true
}

// serve answers one call, held whole (bufferedAnswer) until the stand has read what GitHub would
// count of it: a token request counts as a mint of its installation, and a call made with a token
// the stand minted, read before the route answers since a revoke forgets that token, is counted
// on its installation's window with the limit headers of that window, unless it is a 304 or GET
// /rate_limit. cipherd is whether it reached the stand through AnswerCipherd.
func (g *GitHubStand) serve(w http.ResponseWriter, seen Request, cipherd bool) {
	route := g.route(seen)
	if route.name == "token" {
		g.countMint(strconv.FormatInt(route.installation, 10))
	}
	installation := ""
	if scope, minted := g.scopeOf(githubCredential(seen)); minted {
		installation = strconv.FormatInt(scope.installation, 10)
	}
	resource := githubrate.Core
	if route.name == "graphql" {
		resource = githubrate.GraphQL
	}
	call := GitHubCall{Method: seen.Method, Path: seen.Path, Resource: resource, Write: githubWrite(seen, route), Cipherd: cipherd}
	answer := &bufferedAnswer{header: http.Header{}}
	answer.header.Set("Content-Type", "application/json")
	switch {
	case installation != "" && g.holding():
		window := g.countCall(installation, call, route.name != "rate-limit")
		writeLimitHeaders(answer.header, window, resource)
		answer.header.Set("Retry-After", "60")
		answer.WriteHeader(http.StatusTooManyRequests)
		_, _ = answer.Write([]byte("{}\n"))
	case route.name == "rate-limit" && installation == "":
		answer.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(answer).Encode(map[string]string{"message": "Bad credentials"})
	case route.name == "rate-limit":
		window := g.countCall(installation, call, false)
		writeLimitHeaders(answer.header, window, githubrate.Core)
		_ = json.NewEncoder(answer).Encode(rateLimitsOf(window))
	default:
		g.answerRoute(answer, seen, route)
		if g.options.ETags && seen.Method == http.MethodGet && answer.status() == http.StatusOK {
			etag := etagOf(answer.body.Bytes())
			answer.header.Set("ETag", etag)
			if etagNamed(seen.Header.Get("If-None-Match"), etag) {
				answer.code = http.StatusNotModified
				answer.body.Reset()
			}
		}
		if installation != "" {
			window := g.countCall(installation, call, answer.status() != http.StatusNotModified)
			writeLimitHeaders(answer.header, window, resource)
		}
	}
	answer.send(w)
}

// answerRoute is the answer of one of the routes whose answer does not depend on the counts.
func (g *GitHubStand) answerRoute(w http.ResponseWriter, seen Request, route githubRoute) {
	switch route.name {
	case "app":
		scheme, token, ok := strings.Cut(seen.Header.Get("Authorization"), " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || !validAppJWT(g.options.AppKey, strings.TrimSpace(token)) {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "Bad credentials"})
			break
		}
		w.WriteHeader(http.StatusOK)
	case "installations":
		of := g.installationsOf(appIssuer(seen))
		installations := []map[string]any{}
		for _, owner := range owners(of) {
			installations = append(installations, map[string]any{
				"id":          of[owner],
				"account":     map[string]string{"login": owner},
				"permissions": g.held(owner),
			})
		}
		_ = json.NewEncoder(w).Encode(installations)
	case "token":
		g.answerToken(w, seen, route.owner, route.installation)
	case "repository":
		g.answerRepository(w, githubCredential(seen), route.owner, route.repository)
	case "installation-repositories":
		g.answerInstallationRepositories(w, githubCredential(seen))
	case "revoke":
		g.answerRevoke(w, githubCredential(seen))
	case "keys", "org-installations", "statuses":
		g.answerHeld(w, seen, route)
	case "graphql":
		if _, minted := g.scopeOf(githubCredential(seen)); !minted {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "Bad credentials"})
			break
		}
		_, _ = io.WriteString(w, `{"data":{}}`+"\n")
	default:
		http.Error(w, "the GitHub stand-in serves GET and HEAD /app, GET /app/installations, POST /app/installations/{id}/access_tokens, GET /repos/{owner}/{repo}, GET /installation/repositories, DELETE /installation/token, GET /repos/{owner}/{repo}/keys, GET /orgs/{org}/installations, POST /repos/{owner}/{repo}/statuses/{sha}, GET /rate_limit and POST /graphql, not "+seen.Method+" "+seen.Path, http.StatusNotFound)
	}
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
func (g *GitHubStand) answerToken(w http.ResponseWriter, seen Request, owner string, installation int64) {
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
	token := g.token(owner, installation, asked.Repositories)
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
	g.remember(token, owner, installation, repositories, permissions)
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

// answerRepository is the read a caller makes with a token this stand-in minted: the repository
// for a token whose scope holds it; 404 for a repository of that same account outside the scope
// and for a repository of any other account, which is how GitHub answers a repository a token
// cannot see; and 401 for a credential this stand-in never minted.
func (g *GitHubStand) answerRepository(w http.ResponseWriter, credential, owner, repository string) {
	scope, minted := g.scopeOf(credential)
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

// answerHeld answers one of the three routes that read what a token holds, as GitHub does: 401
// to a credential this stand-in never minted or one given back; 404 to a token of another
// account, or of other repositories, since GitHub shows a token nothing it cannot reach; 403 to
// a token that does not hold the route's permission at the level it needs, naming both; and then
// the route's own answer: an empty list of deploy keys, the App's installations on the
// organization, and a commit status written, or 422 for a commit other than GitHubCommitSHA, as
// GitHub refuses a status for a commit the repository does not hold.
func (g *GitHubStand) answerHeld(w http.ResponseWriter, seen Request, route githubRoute) {
	scope, minted := g.scopeOf(githubCredential(seen))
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
		for _, owner := range owners(g.options.Installations) {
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
	}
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
	permission, level      string
	// installation is the installation a token request mints for.
	installation int64
}

// route identifies one of the stand's eleven routes, with its account, repository, installation
// or required permission where it has one. A token request for an installation id no owner holds
// among the installations of the App whose JWT signs it is unrecognized, so the minter reads a
// 404 rather than a token belonging to nobody.
func (g *GitHubStand) route(seen Request) githubRoute {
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
	if seen.Method == http.MethodGet && seen.Path == "/rate_limit" {
		return githubRoute{name: "rate-limit"}
	}
	if seen.Method == http.MethodPost && seen.Path == "/graphql" {
		return githubRoute{name: "graphql"}
	}
	if held, ok := heldRoute(seen); ok {
		return held
	}
	if rest, isRepository := strings.CutPrefix(seen.Path, "/repos/"); isRepository && seen.Method == http.MethodGet {
		account, name, named := strings.Cut(rest, "/")
		if named && account != "" && name != "" && !strings.Contains(name, "/") {
			return githubRoute{name: "repository", owner: account, repository: name}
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
	installations := g.installationsOf(appIssuer(seen))
	for _, owner := range owners(installations) {
		if installations[owner] == id {
			return githubRoute{name: "token", owner: owner, installation: id}
		}
	}
	return githubRoute{}
}

// heldRoute reads which of the three routes that read what a token holds a request is, and false
// for every other request: GET /repos/{owner}/{repo}/keys, a repository's deploy keys, which
// needs administration; GET /orgs/{org}/installations, an organization's installations, which
// needs organization_administration; and POST /repos/{owner}/{repo}/statuses/{sha}, a commit
// status, which needs statuses at write. These are the permissions of GitHub's own REST
// description for each route.
func heldRoute(seen Request) (githubRoute, bool) {
	parts := strings.Split(strings.TrimPrefix(seen.Path, "/"), "/")
	switch {
	case seen.Method == http.MethodGet && len(parts) == 4 && parts[0] == "repos" && parts[3] == "keys" && parts[1] != "" && parts[2] != "":
		return githubRoute{name: "keys", owner: parts[1], repository: parts[2], permission: "administration", level: "read"}, true
	case seen.Method == http.MethodGet && len(parts) == 3 && parts[0] == "orgs" && parts[2] == "installations" && parts[1] != "":
		return githubRoute{name: "org-installations", owner: parts[1], permission: "organization_administration", level: "read"}, true
	case seen.Method == http.MethodPost && len(parts) == 5 && parts[0] == "repos" && parts[3] == "statuses" && parts[1] != "" && parts[2] != "" && parts[4] != "":
		return githubRoute{name: "statuses", owner: parts[1], repository: parts[2], sha: parts[4], permission: "statuses", level: "write"}, true
	}
	return githubRoute{}, false
}

// GitHubWindowsPath is where WindowsHandler serves the stand's windows: GET answers every window
// so far, and POST, whose JSON body is {"installations": [...]}, closes the named installations'
// windows, every open one for an empty list. cmd/dev-proxy-stands serves it on its recording
// server.
const GitHubWindowsPath = "/windows/github"

// githubWindowSpan is how long one rate-limit window lasts, GitHub's hour.
const githubWindowSpan = time.Hour

// maxWindowsBody is what a POST to GitHubWindowsPath is read of: a list of installation ids.
const maxWindowsBody = 1 << 20

// GitHubWindow is one rate-limit window of one installation as the stand counted it, in the JSON
// GitHubWindowsPath answers: the installation's id; the reset the stand sent for the window in
// its headers, in UTC; the calls answered in it (every one made with one of the installation's
// tokens but GET /rate_limit and a 304), the writes among them (graphqlWrite's rule beside POST,
// PATCH, PUT and DELETE), and of each, those that reached the stand through AnswerCipherd; the
// access_tokens requests for the installation, which carry the App's JWT and are no call; and,
// for a window that has not ended, open, which an ended window leaves out.
type GitHubWindow struct {
	Installation  string    `json:"installation"`
	Reset         time.Time `json:"reset"`
	Calls         int       `json:"calls"`
	Writes        int       `json:"writes"`
	CipherdCalls  int       `json:"cipherd_calls"`
	CipherdWrites int       `json:"cipherd_writes"`
	Mints         int       `json:"mints"`
	Open          bool      `json:"open,omitempty"`
}

// GitHubCall is one call the stand answered and counted for an installation: its method and
// path, the counter it was counted on (githubrate.Core or githubrate.GraphQL), whether it is a
// write, whether it reached the stand through AnswerCipherd, and the reset of the window it was
// counted in.
type GitHubCall struct {
	Method, Path string
	Resource     string
	Write        bool
	Cipherd      bool
	Reset        time.Time
}

// GitHubRecord is what the stand counted of one installation: every call it answered and counted,
// in order, and how many access_tokens requests it answered for it (mints).
type GitHubRecord struct {
	Calls []GitHubCall
	Mints int
}

// githubWindow is one rate-limit window of one installation: its reset, the used count of each
// of its two counters, and what the stand counted in it (GitHubWindow).
type githubWindow struct {
	reset                       time.Time
	core, graphql               int
	calls, writes               int
	cipherdCalls, cipherdWrites int
	mints                       int
}

func (w githubWindow) of(installation string, open bool) GitHubWindow {
	return GitHubWindow{
		Installation: installation, Reset: w.reset, Calls: w.calls, Writes: w.writes,
		CipherdCalls: w.cipherdCalls, CipherdWrites: w.cipherdWrites, Mints: w.mints, Open: open,
	}
}

// githubCounts is what the stand counted of one installation: its open window, nil from the
// reset of one until the next count starts another, every window that ended, oldest first, each
// call it counted and its mints.
type githubCounts struct {
	open  *githubWindow
	ended []githubWindow
	calls []GitHubCall
	mints int
}

// roll ends the open window once now has reached its reset, as GitHub's window ends there.
func (c *githubCounts) roll(now time.Time) {
	if c.open != nil && !now.Before(c.open.reset) {
		c.ended = append(c.ended, *c.open)
		c.open = nil
	}
}

// current is the window a count at now goes in: the open one, or a new one that resets an hour
// from now, as GitHub begins a window at the first call after a reset.
func (c *githubCounts) current(now time.Time) *githubWindow {
	c.roll(now)
	if c.open == nil {
		c.open = &githubWindow{reset: windowReset(now)}
	}
	return c.open
}

// windowReset is the reset of a window that begins at now: an hour on, in whole seconds, since
// GitHub's reset header (githubrate.HeaderReset) is an epoch second and the window answers the
// reset it sent.
func windowReset(now time.Time) time.Time {
	return time.Unix(now.Add(githubWindowSpan).Unix(), 0).UTC()
}

func (g *GitHubStand) now() time.Time {
	if g.options.Clock != nil {
		return g.options.Clock()
	}
	return time.Now()
}

// countsOf is installation's counts, made at its first count. The caller holds g.mu.
func (g *GitHubStand) countsOf(installation string) *githubCounts {
	counts, ok := g.counted[installation]
	if !ok {
		counts = &githubCounts{}
		g.counted[installation] = counts
	}
	return counts
}

// countedInstallations is every installation the stand counted anything of, in the order of their
// ids. The caller holds g.mu.
func (g *GitHubStand) countedInstallations() []string {
	return slices.SortedFunc(maps.Keys(g.counted), func(a, b string) int {
		if len(a) != len(b) {
			return len(a) - len(b)
		}
		return strings.Compare(a, b)
	})
}

// countCall counts one answer to call, made with a token of installation, in that installation's
// window, and answers the window as the answer's headers name it. counted is false for GET
// /rate_limit and a 304, which raise no count and are no call of the window's.
func (g *GitHubStand) countCall(installation string, call GitHubCall, counted bool) githubWindow {
	g.mu.Lock()
	defer g.mu.Unlock()
	counts := g.countsOf(installation)
	window := counts.current(g.now())
	if counted {
		if call.Resource == githubrate.GraphQL {
			window.graphql++
		} else {
			window.core++
		}
		window.calls++
		if call.Write {
			window.writes++
		}
		if call.Cipherd {
			window.cipherdCalls++
			if call.Write {
				window.cipherdWrites++
			}
		}
		call.Reset = window.reset
		counts.calls = append(counts.calls, call)
	}
	return *window
}

// countMint counts one access_tokens request for installation, whatever it is answered: each one
// may have reached GitHub, which counts it against the App.
func (g *GitHubStand) countMint(installation string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	counts := g.countsOf(installation)
	counts.current(g.now()).mints++
	counts.mints++
}

// Recorded is what the stand counted of each installation so far, by its id, each as a copy of
// its own.
func (g *GitHubStand) Recorded() map[string]GitHubRecord {
	g.mu.Lock()
	defer g.mu.Unlock()
	recorded := make(map[string]GitHubRecord, len(g.counted))
	for installation, counts := range g.counted {
		recorded[installation] = GitHubRecord{Calls: slices.Clone(counts.calls), Mints: counts.mints}
	}
	return recorded
}

// Windows is every window the stand counted so far, by installation in the order of their ids,
// each installation's oldest first, its open window, if it has one, last and marked open. A window
// whose reset the clock has reached is ended.
func (g *GitHubStand) Windows() []GitHubWindow {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	windows := []GitHubWindow{}
	for _, installation := range g.countedInstallations() {
		counts := g.counted[installation]
		counts.roll(now)
		for _, ended := range counts.ended {
			windows = append(windows, ended.of(installation, false))
		}
		if counts.open != nil {
			windows = append(windows, counts.open.of(installation, true))
		}
	}
	return windows
}

// CloseWindows ends the open window of each installation named, or of every installation with an
// open window when none is named, starts each named installation's next window, whose reset is an
// hour after the close, and answers each window it ended, with the reset the stand sent for it. An
// installation named twice is closed once, and one the stand serves no App's installation for is
// skipped (WindowsHandler refuses it).
func (g *GitHubStand) CloseWindows(installations []string) []GitHubWindow {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	named := installations
	if len(named) == 0 {
		for _, installation := range g.countedInstallations() {
			counts := g.counted[installation]
			counts.roll(now)
			if counts.open != nil {
				named = append(named, installation)
			}
		}
	}
	closed := []GitHubWindow{}
	done := map[string]bool{}
	for _, installation := range named {
		if done[installation] || !g.installed(installation) {
			continue
		}
		done[installation] = true
		counts := g.countsOf(installation)
		counts.roll(now)
		if counts.open != nil {
			closed = append(closed, counts.open.of(installation, false))
			counts.ended = append(counts.ended, *counts.open)
		}
		counts.open = &githubWindow{reset: windowReset(now)}
	}
	return closed
}

// WindowsHandler serves the stand's windows at GitHubWindowsPath: GET answers Windows, and POST
// with the JSON body {"installations": [...]}, installation ids as strings, answers CloseWindows
// of them. A body that is no such object, a field it does not know among it, and an id that is no
// installation of an App the stand serves are refused 400 and close nothing, so a misspelt close
// does not close every window.
func (g *GitHubStand) WindowsHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+GitHubWindowsPath, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(g.Windows())
	})
	mux.HandleFunc("POST "+GitHubWindowsPath, func(w http.ResponseWriter, r *http.Request) {
		var asked struct {
			Installations []string `json:"installations"`
		}
		decoder := json.NewDecoder(io.LimitReader(r.Body, maxWindowsBody))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&asked); err != nil {
			http.Error(w, `the body is no {"installations": [...]} object: `+err.Error(), http.StatusBadRequest)
			return
		}
		for _, installation := range asked.Installations {
			if !g.installed(installation) {
				http.Error(w, fmt.Sprintf("%q is no installation of an App the stand serves: name installation ids as strings, or none to close every open window", installation), http.StatusBadRequest)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(g.CloseWindows(asked.Installations))
	})
	return mux
}

// writeLimitHeaders writes GitHub's five limit headers of window's counter resource onto header,
// by the names githubrate reads them by.
func writeLimitHeaders(header http.Header, window githubWindow, resource string) {
	limit, used := capturedRateLimits.Resources[githubrate.Core].Limit, window.core
	if resource == githubrate.GraphQL {
		limit, used = capturedRateLimits.Resources[githubrate.GraphQL].Limit, window.graphql
	}
	header.Set(githubrate.HeaderLimit, strconv.Itoa(limit))
	header.Set(githubrate.HeaderRemaining, strconv.Itoa(max(limit-used, 0)))
	header.Set(githubrate.HeaderReset, strconv.FormatInt(window.reset.Unix(), 10))
	header.Set(githubrate.HeaderUsed, strconv.Itoa(used))
	header.Set(githubrate.HeaderResource, resource)
}

//go:embed testdata/rate-limit.txt
var rateLimitCapture string

// githubLimit is one counter of GitHub's GET /rate_limit answer.
type githubLimit struct {
	Limit     int   `json:"limit"`
	Used      int   `json:"used"`
	Remaining int   `json:"remaining"`
	Reset     int64 `json:"reset"`
}

// githubRateLimits is the body of GitHub's GET /rate_limit answer: each counter by its resource's
// name, and rate, which repeats the core counter.
type githubRateLimits struct {
	Resources map[string]githubLimit `json:"resources"`
	Rate      githubLimit            `json:"rate"`
}

// capturedRateLimits is GitHub's own answer to GET /rate_limit (testdata/rate-limit.txt, whose
// first line says how it was captured): the shape the stand answers that route in, and the limits
// of the two counters it keeps. The file is compiled into the package, so one it cannot read is a
// fault of the build, which the package's tests read first.
var capturedRateLimits = func() githubRateLimits {
	limits, err := readRateLimits(rateLimitCapture)
	if err != nil {
		panic(err)
	}
	return limits
}()

// readRateLimits reads capture, a first line of # and then an HTTP answer as `gh api -i` prints
// one, as GitHub's GET /rate_limit answer, which must hold a core and a GraphQL counter with a
// limit.
func readRateLimits(capture string) (githubRateLimits, error) {
	if strings.HasPrefix(capture, "#") {
		_, capture, _ = strings.Cut(capture, "\n")
	}
	answer, err := http.ReadResponse(bufio.NewReader(strings.NewReader(capture)), nil)
	if err != nil {
		return githubRateLimits{}, fmt.Errorf("the captured answer to GET /rate_limit: %w", err)
	}
	defer answer.Body.Close()
	var limits githubRateLimits
	if err := json.NewDecoder(answer.Body).Decode(&limits); err != nil {
		return githubRateLimits{}, fmt.Errorf("the captured answer to GET /rate_limit holds no JSON body: %w", err)
	}
	for _, resource := range []string{githubrate.Core, githubrate.GraphQL} {
		if limits.Resources[resource].Limit <= 0 {
			return githubRateLimits{}, fmt.Errorf("the captured answer to GET /rate_limit holds no %s counter with a limit", resource)
		}
	}
	return limits, nil
}

// rateLimitsOf is the stand's answer to GET /rate_limit in window: the captured answer's every
// counter at its captured limit, core and graphql at the window's used counts and every other at
// none, each resetting at the window's reset, and rate repeating core, as GitHub's does.
func rateLimitsOf(window githubWindow) githubRateLimits {
	answer := githubRateLimits{Resources: make(map[string]githubLimit, len(capturedRateLimits.Resources))}
	for name, captured := range capturedRateLimits.Resources {
		used := 0
		switch name {
		case githubrate.Core:
			used = window.core
		case githubrate.GraphQL:
			used = window.graphql
		}
		answer.Resources[name] = githubLimit{Limit: captured.Limit, Used: used, Remaining: max(captured.Limit-used, 0), Reset: window.reset.Unix()}
	}
	answer.Rate = answer.Resources[githubrate.Core]
	return answer
}

// etagOf is the ETag of an answer whose body is body: a strong validator of its SHA-256, so two
// answers of one body share one and a changed body has another.
func etagOf(body []byte) string {
	sum := sha256.Sum256(body)
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

// etagNamed reports whether an If-None-Match value names etag: *, or a list one of whose entries
// is etag, weak (W/) or not, since If-None-Match compares weakly.
func etagNamed(ifNoneMatch, etag string) bool {
	for _, entry := range strings.Split(ifNoneMatch, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "*" || strings.TrimPrefix(entry, "W/") == etag {
			return true
		}
	}
	return false
}

// githubWrite reports whether a call is a content write by the meter's rule: REST POST, PATCH,
// PUT or DELETE, and for POST /graphql, whether its operation is a mutation (graphqlWrite).
func githubWrite(seen Request, route githubRoute) bool {
	switch seen.Method {
	case http.MethodPost:
		return route.name != "graphql" || graphqlWrite(seen.Body)
	case http.MethodPatch, http.MethodPut, http.MethodDelete:
		return true
	}
	return false
}

// graphqlReadLimit is how much of a GraphQL body the meter's rule reads for its operation.
const graphqlReadLimit = 64 << 10

// graphqlWrite reports whether a POST /graphql body is a write by the meter's rule: the operation
// the JSON body's operationName names, else the document's only operation, is a mutation. A body
// whose operation the rule cannot name - longer than graphqlReadLimit, no JSON object, a document
// it cannot read, an operationName no operation has, or several operations and no operationName -
// counts as a write, so a count of writes is never short.
func graphqlWrite(body string) bool {
	if len(body) > graphqlReadLimit {
		return true
	}
	var request struct {
		Query         string `json:"query"`
		OperationName string `json:"operationName"`
	}
	if json.Unmarshal([]byte(body), &request) != nil {
		return true
	}
	operations, read := graphqlOperations(request.Query)
	if !read {
		return true
	}
	if request.OperationName != "" {
		for _, operation := range operations {
			if operation.name == request.OperationName {
				return operation.kind == "mutation"
			}
		}
		return true
	}
	return len(operations) != 1 || operations[0].kind == "mutation"
}

// graphqlOperation is one operation a GraphQL document defines: query, mutation or subscription,
// and its name, "" for an anonymous one.
type graphqlOperation struct {
	kind, name string
}

// graphqlOperations reads the operations a GraphQL document defines, in order, skipping its
// fragments, strings, comments, variables, directives and every selection set, and false for a
// document it cannot read: a string left open, a bracket left open or closed twice, or a word at
// the top of the document that begins no definition.
func graphqlOperations(document string) ([]graphqlOperation, bool) {
	var operations []graphqlOperation
	depth := 0
	// defining is whether a definition has begun at the top whose selection set has not closed;
	// naming, whether the next word at the top is its operation's name.
	defining, naming := false, false
	for i := 0; i < len(document); {
		c := document[i]
		switch {
		case c == '#':
			end := strings.IndexByte(document[i:], '\n')
			if end < 0 {
				return operations, depth == 0 && !defining
			}
			i += end + 1
		case strings.HasPrefix(document[i:], `"""`):
			end := i + 3
			for !strings.HasPrefix(document[end:], `"""`) {
				if end >= len(document) {
					return nil, false
				}
				if strings.HasPrefix(document[end:], `\"""`) {
					end += 4
					continue
				}
				end++
			}
			i = end + 3
		case c == '"':
			end := i + 1
			for end < len(document) && document[end] != '"' {
				if document[end] == '\n' {
					return nil, false
				}
				if document[end] == '\\' {
					end++
				}
				end++
			}
			if end >= len(document) {
				return nil, false
			}
			i = end + 1
		case c == '{' || c == '(' || c == '[':
			if depth == 0 && c == '{' && !defining {
				// The shorthand: a selection set alone is an anonymous query.
				operations = append(operations, graphqlOperation{kind: "query"})
			}
			if depth == 0 {
				defining = true
			}
			naming = false
			depth++
			i++
		case c == '}' || c == ')' || c == ']':
			depth--
			if depth < 0 {
				return nil, false
			}
			if depth == 0 && c == '}' {
				defining = false
			}
			i++
		case c == '@':
			// A directive's name is no operation's.
			naming = false
			i++
			for i < len(document) && graphqlNameByte(document[i]) {
				i++
			}
		case graphqlNameByte(c):
			end := i
			for end < len(document) && graphqlNameByte(document[end]) {
				end++
			}
			word := document[i:end]
			i = end
			if depth > 0 {
				continue
			}
			switch {
			case naming:
				operations[len(operations)-1].name = word
				naming = false
			case defining:
			case word == "query" || word == "mutation" || word == "subscription":
				operations = append(operations, graphqlOperation{kind: word})
				defining, naming = true, true
			case word == "fragment":
				defining = true
			default:
				return nil, false
			}
		default:
			i++
		}
	}
	return operations, depth == 0 && !defining
}

// graphqlNameByte reports whether c may be part of a GraphQL name (or of a number, which the
// reader skips with the names inside a selection set).
func graphqlNameByte(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// bufferedAnswer is an answer held whole before any of it is sent, so the stand reads its status
// and body - for the ETag of a GET and whether a 304 is counted - and adds the limit headers of
// the window the call was counted in after the route has answered.
type bufferedAnswer struct {
	header http.Header
	code   int
	body   bytes.Buffer
}

func (a *bufferedAnswer) Header() http.Header { return a.header }

func (a *bufferedAnswer) WriteHeader(code int) {
	if a.code == 0 {
		a.code = code
	}
}

func (a *bufferedAnswer) Write(p []byte) (int, error) {
	a.WriteHeader(http.StatusOK)
	return a.body.Write(p)
}

func (a *bufferedAnswer) status() int {
	if a.code == 0 {
		return http.StatusOK
	}
	return a.code
}

// send writes the answer to w: its headers, its status and its body, which a 204 and a 304 do not
// carry.
func (a *bufferedAnswer) send(w http.ResponseWriter) {
	maps.Copy(w.Header(), a.header)
	w.WriteHeader(a.status())
	if a.body.Len() > 0 {
		_, _ = w.Write(a.body.Bytes())
	}
}
