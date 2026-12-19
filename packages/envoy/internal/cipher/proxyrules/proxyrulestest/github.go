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
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/cgi"
	"net/url"
	"os/exec"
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
	// GitHub gives one. Every route that takes the token refuses it once that has passed.
	Lifetime time.Duration
	// Now is the clock a token's expires_at is set by and read against, and nil is time.Now.
	Now func() time.Time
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
	// GitRoot is the directory of the bare repositories the git route serves, each at
	// <owner>/<repo>.git under it, and "" serves none.
	GitRoot string
	// Git is the git whose http-backend serves them, and "" is the git on PATH.
	Git string
	// LogsURL is where a job's log redirects to, as GitHub redirects a log to storage on another
	// host. A caller names it by IP literal, so no proxy that binds GitHub's names carries the
	// redirected read. "" answers a log 404.
	LogsURL string
}

// GitHubCall is one request the stand answered, as a check reads it back: which host and route,
// which credential by its SHA-256 (the hash the broker's mint line names, requests.MintMessage),
// whether the stand had minted that credential, the validators the caller sent, and the status
// the stand answered.
type GitHubCall struct {
	Host            string `json:"host"`
	Method          string `json:"method"`
	Path            string `json:"path"`
	TokenSHA256     string `json:"token_sha256"`
	Minted          bool   `json:"minted"`
	IfNoneMatch     string `json:"if_none_match,omitempty"`
	IfModifiedSince string `json:"if_modified_since,omitempty"`
	Status          int    `json:"status"`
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

// GitHubAppSlug is the slug GET /app answers for the App, and GitHubAppBotID the id GET
// /users/{GitHubAppSlug}[bot] answers for its bot user: a key-mode mint reads both for the git
// identity it writes beside a lease.
const (
	GitHubAppSlug  = "airlock-stand"
	GitHubAppBotID = 41898282
)

// GitHubStand serves sixteen routes. A github-app profile's installation token is made and spent
// over: GET /app/installations, which answers the installations it was given; POST
// /app/installations/{id}/access_tokens, which answers that installation's token, its expiry and
// what the token holds, read from the body the request sent; GET /repos/{owner}/{repo}, the
// read a caller makes with such a token, which answers only for a token this stand-in minted
// whose scope holds that repository; GET /repos/{owner}/{repo}/commits, the same read; each of
// those two reads answers with an ETag, and 304 to a request whose If-None-Match names an ETag it
// gave that request's own token (conditional); DELETE /installation/token, the revoke the minter
// makes of a token it minted and will not release; and the three routes a check reads what a
// token holds at (answerHeld): GET /repos/{owner}/{repo}/keys, GET /orgs/{org}/installations and
// POST /repos/{owner}/{repo}/statuses/{sha}. GET and HEAD /app take the App's own signed token
// and answer its slug (GitHubAppSlug), and GET /app/installations/{id}, the installation's grant a
// key-mode mint reads before each exchange (answerInstallation), takes it too; GET
// /users/{login} answers a minted token with the App's bot user (GitHubAppBotID), the other read
// of the git identity a key-mode mint writes; GET /installation/repositories lists the
// repositories an installation token reaches. git's smart HTTP under /{owner}/{repo}.git/
// (answerGit) and GET /repos/{owner}/{repo}/actions/jobs/{id}/logs, which redirects (answerLogs),
// serve the two reads of a pod that leave the API, and GET / (answerRoot) and the GraphQL
// repository query (answerGraphQL) the two reads gh makes before it shows a token and before it
// clones.
// Pointing BROKER_AIRLOCK_TEST_GITHUB_API_BASE at a Service answering as one makes a github-app
// secret mint against this process.
//
// It remembers what each token it minted reaches and holds and when it expires, since the
// installation's routes decide on that scope, the token each ETag was given to, and each call it
// answered (Calls). The stand serves several callers at once, so it holds those records and the
// current token-route answer under the same lock.
type GitHubStand struct {
	options GitHubOptions

	mu     sync.Mutex
	answer GitHubAnswer
	scopes map[string]githubScope
	minted int
	etags  map[string]string
	calls  []GitHubCall
}

// githubScope is what one minted token reaches and holds: the account it was minted for, the
// repositories of that account it names, where none is every repository the installation
// reaches, the permissions the token route answered it holds, each at its level, and the
// expires_at that route answered.
type githubScope struct {
	owner        string
	repositories []string
	permissions  map[string]string
	expires      time.Time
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
	if o.Now == nil {
		o.Now = time.Now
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

func (g *GitHubStand) remember(token, owner string, repositories []string, permissions map[string]string, expires time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	names := slices.Clone(repositories)
	slices.Sort(names)
	g.scopes[token] = githubScope{owner: owner, repositories: names, permissions: maps.Clone(permissions), expires: expires}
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

func (g *GitHubStand) forget(token string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	_, minted := g.scopes[token]
	delete(g.scopes, token)
	return minted
}

// Answer is GitHub's answer to each of the sixteen routes, and a 404 naming anything else: a caller
// that called a route this stand-in does not serve reads which one rather than an empty answer.
// Each answer is recorded as a GitHubCall.
func (g *GitHubStand) Answer(w http.ResponseWriter, r *http.Request, seen Request) bool {
	credential := githubCredential(seen)
	if credential == "" {
		credential = gitCredential(seen)
	}
	call := GitHubCall{
		Host: seen.Host, Method: seen.Method, Path: seen.Path,
		IfNoneMatch: seen.Header.Get("If-None-Match"), IfModifiedSince: seen.Header.Get("If-Modified-Since"),
	}
	if credential != "" {
		sum := sha256.Sum256([]byte(credential))
		call.TokenSHA256 = hex.EncodeToString(sum[:])
		_, call.Minted = g.scopeOf(credential)
	}
	status := &statusWriter{ResponseWriter: w, status: http.StatusOK}
	g.answerRoute(status, r, seen)
	call.Status = status.status
	g.mu.Lock()
	g.calls = append(g.calls, call)
	g.mu.Unlock()
	return true
}

// Calls is every call the stand answered, in order, as a copy of its own.
func (g *GitHubStand) Calls() []GitHubCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.calls)
}

func (g *GitHubStand) answerRoute(w http.ResponseWriter, r *http.Request, seen Request) {
	w.Header().Set("Content-Type", "application/json")
	switch route := g.route(seen); route.name {
	case "app":
		if !g.appBearer(seen) {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "Bad credentials"})
			break
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"slug": GitHubAppSlug, "name": GitHubAppSlug})
	case "user":
		if _, live := g.liveScope(githubCredential(seen)); !live {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "Bad credentials"})
			break
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": GitHubAppBotID, "login": route.owner, "type": "Bot"})
	case "installation":
		g.answerInstallation(w, seen, route.owner)
	case "root":
		g.answerRoot(w, githubCredential(seen))
	case "graphql":
		g.answerGraphQL(w, seen)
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
		g.answerRepository(w, seen, route)
	case "commits":
		g.answerCommits(w, seen, route)
	case "installation-repositories":
		g.answerInstallationRepositories(w, githubCredential(seen))
	case "revoke":
		g.answerRevoke(w, githubCredential(seen))
	case "keys", "org-installations", "statuses":
		g.answerHeld(w, seen, route)
	case "git":
		g.answerGit(w, r, seen, route)
	case "logs":
		g.answerLogs(w, seen, route)
	default:
		http.Error(w, "the GitHub stand-in serves GET and HEAD /app, GET /app/installations, GET /app/installations/{id}, POST /app/installations/{id}/access_tokens, GET /users/{login}, GET /repos/{owner}/{repo}, GET /repos/{owner}/{repo}/commits, GET /installation/repositories, DELETE /installation/token, GET /repos/{owner}/{repo}/keys, GET /orgs/{org}/installations, POST /repos/{owner}/{repo}/statuses/{sha}, git under /{owner}/{repo}.git/, GET /repos/{owner}/{repo}/actions/jobs/{id}/logs, GET / and POST /graphql of a repository, not "+seen.Method+" "+seen.Path, http.StatusNotFound)
	}
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (s *statusWriter) WriteHeader(status int) {
	s.status = status
	s.ResponseWriter.WriteHeader(status)
}

// appBearer reports whether a request presented the App's own JSON Web Token as its bearer.
func (g *GitHubStand) appBearer(seen Request) bool {
	scheme, token, ok := strings.Cut(seen.Header.Get("Authorization"), " ")
	return ok && strings.EqualFold(scheme, "Bearer") && validAppJWT(g.options.AppKey, strings.TrimSpace(token))
}

// answerInstallation is GitHub's answer to the App's read of one of its installations, which a
// key-mode mint makes before every exchange to read what the installation is granted (packages/
// daemon's appauth, grantedPermissions): its id, its account, the permissions it holds and
// suspended_at null, to the App's JSON Web Token, and 401 to every other credential.
func (g *GitHubStand) answerInstallation(w http.ResponseWriter, seen Request, owner string) {
	if !g.appBearer(seen) {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Bad credentials"})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id":           g.options.Installations[owner],
		"account":      map[string]string{"login": owner},
		"permissions":  g.held(owner),
		"suspended_at": nil,
	})
}

// answerRoot is GitHub's answer to GET /, the API's root, where `gh auth status` reads a token's
// OAuth scopes (X-OAuth-Scopes) before it shows the token: 200 to a live token this stand-in
// minted, with no scopes header, as GitHub answers an installation token, which has none, and 401
// to every other credential, one past its expires_at among them.
func (g *GitHubStand) answerRoot(w http.ResponseWriter, credential string) {
	if _, live := g.liveScope(credential); !live {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Bad credentials"})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{})
}

// answerGraphQL is GitHub's answer to the one GraphQL query gh makes of a repository before it
// clones it (gh repo clone's RepositoryInfo, repository(owner: $owner, name: $name)): the
// repository's id, names, default branch main and no parent, to a live token this stand-in minted
// whose scope reaches it; data.repository null and a NOT_FOUND error to one whose scope does not,
// as GitHub answers a repository a token cannot see; 401 to a credential it never minted and to
// one past its expires_at; and 400 to any other query, which no route of this stand-in answers.
func (g *GitHubStand) answerGraphQL(w http.ResponseWriter, seen Request) {
	scope, live := g.liveScope(githubCredential(seen))
	if !live {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Bad credentials"})
		return
	}
	var asked struct {
		Query     string            `json:"query"`
		Variables map[string]string `json:"variables"`
	}
	owner, name := "", ""
	if json.Unmarshal([]byte(seen.Body), &asked) == nil && strings.Contains(asked.Query, "repository(owner: $owner, name: $name)") {
		owner, name = asked.Variables["owner"], asked.Variables["name"]
	}
	if owner == "" || name == "" {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "the GitHub stand-in answers no GraphQL query but a repository's, repository(owner: $owner, name: $name)"})
		return
	}
	if !scope.reaches(owner, name) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data":   map[string]any{"repository": nil},
			"errors": []map[string]any{{"type": "NOT_FOUND", "path": []string{"repository"}, "message": "Could not resolve to a Repository with the name '" + owner + "/" + name + "'."}},
		})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{
		"id": "R_" + owner + "_" + name, "name": name, "owner": map[string]string{"login": owner},
		"hasIssuesEnabled": true, "description": "", "hasWikiEnabled": false, "viewerPermission": "WRITE",
		"defaultBranchRef": map[string]string{"name": "main"}, "parent": nil,
		"mergeCommitAllowed": true, "rebaseMergeAllowed": true, "squashMergeAllowed": true,
	}}})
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
	lifetime := g.options.Lifetime
	if lifetime <= 0 {
		lifetime = time.Hour
	}
	// expires_at is written to the second, so the token lasts until the second it names rather
	// than a fraction past it.
	expires := g.options.Now().Add(lifetime).UTC().Truncate(time.Second)
	g.remember(token, owner, repositories, permissions, expires)
	answer := map[string]any{
		"token":                token,
		"expires_at":           expires.Format(time.RFC3339),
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
// for a token whose scope holds it, under an ETag (conditional), and refused's refusals of every
// other credential.
func (g *GitHubStand) answerRepository(w http.ResponseWriter, seen Request, route githubRoute) {
	credential := githubCredential(seen)
	if g.refused(w, credential, route) || g.conditional(w, seen, credential, "repository") {
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"name":      route.repository,
		"full_name": route.owner + "/" + route.repository,
		"owner":     map[string]string{"login": route.owner},
		"private":   true,
	})
}

func (g *GitHubStand) answerCommits(w http.ResponseWriter, seen Request, route githubRoute) {
	credential := githubCredential(seen)
	if g.refused(w, credential, route) || g.conditional(w, seen, credential, "commits") {
		return
	}
	_ = json.NewEncoder(w).Encode([]map[string]string{{"sha": GitHubCommitSHA}})
}

// refused writes GitHub's refusal of credential at route and reports true, or reports false where
// the route serves it: 401 to a credential this stand-in never minted, one given back or ended,
// and one past its expires_at, with the Basic challenge that makes git ask its credential helper
// on the git route; 404 to a token of another account, or of other repositories, since GitHub
// shows a token nothing it cannot reach; and 403 to a token that does not hold the route's
// permission at the level it needs, naming both.
func (g *GitHubStand) refused(w http.ResponseWriter, credential string, route githubRoute) bool {
	scope, live := g.liveScope(credential)
	switch {
	case !live:
		if route.name == "git" {
			w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
		}
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Bad credentials"})
	case !scope.reaches(route.owner, route.repository):
		message := "Not Found"
		if route.name == "git" {
			message = "Repository not found."
		}
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": message})
	case githubname.LevelRank(scope.permissions[route.permission]) < githubname.LevelRank(route.level):
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"message": "Resource not accessible by integration",
			"needs":   route.permission + ":" + route.level,
		})
	default:
		return false
	}
	return true
}

// conditional answers 304 and no body to a request whose If-None-Match names an ETag this
// stand-in gave that request's own credential, and otherwise sets a new ETag on the answer, which
// it remembers giving that credential, and reports that the caller still owes the body. GitHub's
// ETag of a read is the credential's that made it, so a revalidation under another token is
// answered whole.
func (g *GitHubStand) conditional(w http.ResponseWriter, seen Request, credential, route string) bool {
	asked := seen.Header.Get("If-None-Match")
	g.mu.Lock()
	if holder, given := g.etags[asked]; given && holder == credential {
		g.mu.Unlock()
		w.Header().Del("Content-Type")
		w.Header().Set("ETag", asked)
		w.WriteHeader(http.StatusNotModified)
		return true
	}
	etag := `"` + route + `-` + strconv.Itoa(len(g.etags)+1) + `"`
	g.etags[etag] = credential
	g.mu.Unlock()
	w.Header().Set("ETag", etag)
	return false
}

// answerLogs is GitHub's answer to a job's log: a 302 to LogsURL, where GitHub sends a log to
// storage on another host, for a token of actions at read, refused's refusals of every other
// credential, and 404 where no LogsURL is set.
func (g *GitHubStand) answerLogs(w http.ResponseWriter, seen Request, route githubRoute) {
	if g.refused(w, githubCredential(seen), route) {
		return
	}
	if g.options.LogsURL == "" {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Not Found"})
		return
	}
	w.Header().Del("Content-Type")
	w.Header().Set("Location", strings.TrimSuffix(g.options.LogsURL, "/")+"/logs/"+route.owner+"/"+route.repository+"/"+route.job)
	w.WriteHeader(http.StatusFound)
}

// answerGit serves git's smart HTTP for a bare repository under GitRoot through git's own
// http-backend, as GitHub serves a clone, a fetch and a push. It takes only Basic
// x-access-token:<token>, the form an installation token is spent in over git, for a token this
// stand-in minted whose scope reaches the repository and that holds contents at the level the
// route names; every other request has refused's refusal, and a repository under no GitRoot 404.
func (g *GitHubStand) answerGit(w http.ResponseWriter, r *http.Request, seen Request, route githubRoute) {
	if g.refused(w, gitCredential(seen), route) {
		return
	}
	if g.options.GitRoot == "" {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Repository not found."})
		return
	}
	git := g.options.Git
	if git == "" {
		git = "git"
	}
	path, err := exec.LookPath(git)
	if err != nil {
		http.Error(w, "the GitHub stand-in finds no git to serve the repository: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Del("Content-Type")
	// The Service has read the body already, so the backend reads the recorded one.
	request := r.WithContext(r.Context())
	request.Body = io.NopCloser(strings.NewReader(seen.Body))
	request.ContentLength = int64(len(seen.Body))
	backend := &cgi.Handler{Path: path, Args: []string{"http-backend"}, Env: []string{
		"GIT_PROJECT_ROOT=" + g.options.GitRoot, "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=x-access-token",
	}}
	backend.ServeHTTP(w, request)
}

// answerInstallationRepositories lists the named repositories of a cut token or the configured
// repositories of an uncut token. It refuses a credential the stand did not mint, one given back
// and one past its expiry.
func (g *GitHubStand) answerInstallationRepositories(w http.ResponseWriter, credential string) {
	scope, live := g.liveScope(credential)
	if !live {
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

// answerHeld answers one of the three routes that read what a token holds, as GitHub does:
// refused's refusals, then the route's own answer: an empty list of deploy keys, the App's
// installations on the organization, and a commit status written, or 422 for a commit other than
// GitHubCommitSHA, as GitHub refuses a status for a commit the repository does not hold.
func (g *GitHubStand) answerHeld(w http.ResponseWriter, seen Request, route githubRoute) {
	if g.refused(w, githubCredential(seen), route) {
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
	}
}

// answerRevoke is GitHub's answer to the revoke a caller makes with the token itself, which the
// minter makes of a token it minted and will not release
// (secrets.GitHubApp.revokeInstallationToken): 204 and no body for a token this stand-in minted,
// which it then forgets, so a later read with that token is refused as any other credential of
// nobody's is; and 401 for a credential it never minted or one past its expiry, as the repository
// route answers one. GitHub's own 204 carries no body, so the content type Answer set is dropped
// again.
func (g *GitHubStand) answerRevoke(w http.ResponseWriter, credential string) {
	if _, live := g.liveScope(credential); !live || !g.forget(credential) {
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

// gitCredential is the token of git's Basic credential x-access-token:<token>, the form an
// installation token is spent in over git, and "" for any other credential or none.
func gitCredential(seen Request) string {
	scheme, encoded, ok := strings.Cut(seen.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Basic") {
		return ""
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return ""
	}
	user, token, ok := strings.Cut(string(decoded), ":")
	if !ok || user != "x-access-token" {
		return ""
	}
	return token
}

type githubRoute struct {
	name                        string
	owner, repository, sha, job string
	permission, level           string
}

// route identifies one of the stand's sixteen routes, with its account, repository or required
// permission where it has one. A token request, or the App's read of an installation, for an
// installation id no owner holds is unrecognized, so the minter reads a 404 rather than a token or
// a grant belonging to nobody.
func (g *GitHubStand) route(seen Request) githubRoute {
	if (seen.Method == http.MethodGet || seen.Method == http.MethodHead) && seen.Path == "/app" {
		return githubRoute{name: "app"}
	}
	if seen.Method == http.MethodGet && seen.Path == "/" {
		return githubRoute{name: "root"}
	}
	if seen.Method == http.MethodPost && seen.Path == "/graphql" {
		return githubRoute{name: "graphql"}
	}
	if login, isUser := strings.CutPrefix(seen.Path, "/users/"); isUser && seen.Method == http.MethodGet && login != "" && !strings.Contains(login, "/") {
		return githubRoute{name: "user", owner: login}
	}
	if id, isInstallation := strings.CutPrefix(seen.Path, "/app/installations/"); isInstallation && seen.Method == http.MethodGet && !strings.Contains(id, "/") {
		if owner := g.installationOwner(id); owner != "" {
			return githubRoute{name: "installation", owner: owner}
		}
		return githubRoute{}
	}
	if owner, rest, ok := strings.Cut(strings.TrimPrefix(seen.Path, "/"), "/"); ok && owner != "" && (seen.Method == http.MethodGet || seen.Method == http.MethodPost) {
		repository, _, _ := strings.Cut(rest, "/")
		if name, isGit := strings.CutSuffix(repository, ".git"); isGit && name != "" {
			// GitHub's git service asks contents at read of a clone, a fetch or an ls-remote and at
			// write of a push: git-receive-pack, whose refs git asks for at
			// info/refs?service=git-receive-pack and whose pack it posts to /git-receive-pack.
			level := "read"
			if query, _ := url.ParseQuery(seen.Query); strings.HasSuffix(seen.Path, "/git-receive-pack") || query.Get("service") == "git-receive-pack" {
				level = "write"
			}
			return githubRoute{name: "git", owner: owner, repository: name, permission: "contents", level: level}
		}
	}
	if parts := strings.Split(strings.TrimPrefix(seen.Path, "/"), "/"); seen.Method == http.MethodGet && len(parts) == 7 &&
		parts[0] == "repos" && parts[3] == "actions" && parts[4] == "jobs" && parts[6] == "logs" &&
		parts[1] != "" && parts[2] != "" && parts[5] != "" {
		return githubRoute{name: "logs", owner: parts[1], repository: parts[2], job: parts[5], permission: "actions", level: "read"}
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
	if owner := g.installationOwner(rest); owner != "" {
		return githubRoute{name: "token", owner: owner}
	}
	return githubRoute{}
}

// installationOwner is the owner whose installation the stand was given under id, and "" for an id
// no owner's installation is.
func (g *GitHubStand) installationOwner(id string) string {
	number, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return ""
	}
	for _, owner := range g.owners() {
		if g.options.Installations[owner] == number {
			return owner
		}
	}
	return ""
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
