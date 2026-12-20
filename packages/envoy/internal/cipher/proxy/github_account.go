// packages/envoy/internal/cipher/proxy/github_account.go
// Which secret, and which installation of it, a GitHub call is sent with: the one chooser
// (chooseGitHubAccount), the names it reads from the request in the no-guess order, the node ids
// it decodes (repositoryIDOfNodeID), the owner it asks GitHub for under each routed secret of the
// grant (githubOwnerLookup) and the pod's cache of those answers (githubOwnerCache), and its five
// refusals by name. serveBound runs it once a request carrying a routed name's placeholder, or a
// github-app name's of no serves, has read its grant's values (githubRoutedFor), and hands the
// request to the secret and slot it chose. Nothing here falls back to the account of the
// placeholder the request carries: a request whose account cannot be read from it is refused.
package proxy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/fold"
)

// gitHubGitHost is the host GitHub serves a repository's git transport on, at /{owner}/{repo}.
const gitHubGitHost = "github.com"

// gitHubUploadsHost is the host GitHub takes release assets on.
const gitHubUploadsHost = "uploads.github.com"

// isGitHubHost reports whether host is one of GitHub's own: its API host (apiHost, the configured
// one), the git host, and the uploads host.
func isGitHubHost(host, apiHost string) bool {
	return host == apiHost || host == gitHubGitHost || host == gitHubUploadsHost
}

// The codes of the chooser's refusals, each answered before anything of the request reaches
// GitHub and before any secret is sent. Every one is 400 but GITHUB_REPOSITORY_NOT_SERVED's 403,
// a request the grant may not make where the others are requests it did not say enough about.
const (
	// codeGitHubAccountUnnamed: the request names no repository the chooser can read (accountUnnamed).
	codeGitHubAccountUnnamed = "GITHUB_ACCOUNT_UNNAMED"
	// codeGitHubAccountsMixed: the request names two accounts, which no one installation serves.
	codeGitHubAccountsMixed = "GITHUB_ACCOUNTS_MIXED"
	// codeGitHubRepositoryUnknown: a repository the request names by id, which no routed secret of
	// the grant can read, so no one knows whose it is.
	codeGitHubRepositoryUnknown = "GITHUB_REPOSITORY_UNKNOWN"
	// codeGitHubRepositoryNotServed: no routed secret of the grant serves the repository - the
	// grant's target narrowed it out among others - named with the grant's routed secrets.
	codeGitHubRepositoryNotServed = "GITHUB_REPOSITORY_NOT_SERVED"
	// codeGitHubRepositoryServedTwice: two routed secrets of one grant serve the repository, which
	// the profiles check refuses for principals that overlap but cannot see through a group; the
	// chooser names both and picks neither.
	codeGitHubRepositoryServedTwice = "GITHUB_REPOSITORY_SERVED_TWICE"
)

// nameRepository is how a request names its repository: gh's own -R, and for gh api, whose path
// may name none, the header the chooser reads first.
const nameRepository = "name it with gh -R OWNER/REPO, or with the header Cipher-Repository: OWNER/REPO for gh api"

// accountUnnamed is GITHUB_ACCOUNT_UNNAMED's words for a request that names no repository.
const accountUnnamed = "this request names no repository; " + nameRepository

// The account sources a call line names (githubAccount.Source): where the chooser read the account.
const (
	sourceHeader  = "header"
	sourcePath    = "path"
	sourceGraphQL = "graphql"
	sourceNodeID  = "node-id"
	sourceSearch  = "search"
)

// maxGraphQLBody is the most of a GraphQL request's body the chooser reads for the names it
// holds, 1 MiB, the bound slackPostAllowed reads a post's body to: a gh document and its
// variables are a few kilobytes, and the read is held in memory before it goes on. A larger body
// is sent on whole, and names nothing to the chooser (readBoundedBody).
const maxGraphQLBody = 1 << 20

// maxNodeRepositories is the most repositories a request may name by node id alone. Each is one
// owner lookup at GitHub under each routed secret of the grant, spent from the same
// installation's budget every other call of it spends, so a body naming hundreds of them would
// spend hundreds of calls before the request itself; gh names one or two. A request naming more is
// refused GITHUB_ACCOUNT_UNNAMED, and naming its repository by header lets it through.
const maxNodeRepositories = 8

// maxOwnerAnswer is the most of GitHub's answer to one owner lookup the chooser reads: a
// repository's object is a few kilobytes.
const maxOwnerAnswer = 1 << 20

// githubAccount is the chooser's answer for one request: the account and repository it read, the
// one routed secret of the grant that serves them, the installation of that secret's slot, and
// where the account was read. serveBound hands the request to Secret and its slot, and the call
// line names Account, Source and Installation (callFields); the zero value is a request no
// chooser ran for.
type githubAccount struct {
	Account      string // lowercased owner login
	Repository   string // OWNER/REPO, lowercased; "" for an owner-only route (/orgs/{o}/…)
	Secret       string // the one routed secret of the grant whose serves covers it
	Installation int64  // secret.GitHubScopes[chosen.slot].InstallationID, read after the chooser sets chosen.slot; 0 for a token secret
	Source       string
}

// callFields is what a call line names of the account its call was sent under: the account and
// where the chooser read it, and the installation where the secret is an App's, and nothing for
// a call no chooser ran for.
func (a githubAccount) callFields() []any {
	if a.Account == "" {
		return nil
	}
	fields := []any{"account", a.Account, "account_source", a.Source}
	if a.Installation != 0 {
		fields = append(fields, "installation", a.Installation)
	}
	return fields
}

// routedSecret is one name of the grant the chooser may hand a request to: its name, the
// repositories it serves ("owner/*" or "owner/repo", lowercased), whether it is an App (its value
// one installation token per account, in the slot requests.GitHubSlot(account)) or a token (its
// value slot), the accounts an App holds a slot of, in slot order, and the tokens an owner lookup
// is asked under: each slot token of an App, in slot order, or the token's value, with each
// token's slot and the installation it is of (0 for a stored token), which the lookup's own call
// line names. Tokens are real values, never written to a line.
type routedSecret struct {
	Name          string
	Serves        []string
	App           bool
	Accounts      []string
	Tokens        []string
	Slots         []string
	Installations []int64
}

// repositoryOwners is who owns a repository GitHub knows by id: the full name GitHub answers GET
// /repositories/{id} with under the first routed secret of the grant, in order, that it answers
// 200 to, and ErrRepositoryUnknown when every one of them is answered 404. githubOwnerLookup is
// the proxy's; a row reads its own behind the same rule.
type repositoryOwners interface {
	OwnerOf(ctx context.Context, repositoryID int64, routed []routedSecret) (fullName string, err error)
}

// ErrRepositoryUnknown is a repository id no routed secret of the grant can read: GitHub answered
// every one of them 404, so whose repository it is, is known to nobody the grant reaches.
var ErrRepositoryUnknown = errors.New("no routed secret of this grant can read the repository")

// accountRefusal is the chooser's refusal of one request: the status, the code and the words it is
// answered with (Server.refuse).
type accountRefusal struct {
	status int
	code   string
	why    string
}

// githubName is one account a request names, as the chooser reads it: the account, and the
// repository where the name holds one, both lowercased; or the id of a repository whose owner
// GitHub is asked for (repositoryID); and where in the request it was read.
type githubName struct {
	account, repository string
	repositoryID        int64
	source              string
}

// spelled is the name's account and repository as a refusal writes them: OWNER/REPO, the account
// alone where the name holds no repository, or the repository's id while its owner is unknown.
func (n githubName) spelled() string {
	switch {
	case n.account == "":
		return "repository id " + strconv.FormatInt(n.repositoryID, 10)
	case n.repository == "":
		return "the account " + n.account
	}
	return githubname.Entry(n.account, n.repository)
}

// githubRoutedFor is the routed secrets the chooser hands a request carrying chosen's placeholder
// to, and nil where it does not run. It runs for GitHub's own hosts alone (isGitHubHost): a name of
// GitHub installation slots bound to any other host - a test stand, a service that takes a GitHub
// token - keeps the slot whose placeholder a request carries, as before the chooser, since no
// GitHub repository is named there. Where chosen's name is routed (its values hold serves), they
// are every routed name of the grant - one its connection still holds and whose kind binds the
// request's host - in name order. Where chosen's name holds GitHub installation slots and serves
// nothing, it is that name alone, serving "<account>/*" for each slot the grant holds of it, as an
// installations name always reached each account it was installed on. Any other name - a token of
// no serves, every name that is no GitHub secret - is no request of the chooser's.
func githubRoutedFor(rules proxyrules.Rules, info connInfo, chosen pair, values map[string]requests.AirlockSecret, apiHost string) []routedSecret {
	if !isGitHubHost(info.host, apiHost) {
		return nil
	}
	if len(values[chosen.name].Serves) == 0 {
		var serves []string
		for slot := range info.grant.Names[chosen.name].Slots {
			if account, installation := strings.CutPrefix(slot, requests.SlotGitHubPrefix); installation {
				serves = append(serves, account+"/*")
			}
		}
		if serves == nil {
			return nil
		}
		slices.Sort(serves)
		return []routedSecret{routedOf(chosen.name, serves, true, values[chosen.name])}
	}
	var routed []routedSecret
	for _, name := range slices.Sorted(maps.Keys(values)) {
		held, granted := info.grant.Names[name]
		if len(values[name].Serves) == 0 || !granted || !kindBinds(rules.KindOf(rules.Lookup(name)), info.host, info.port) {
			continue
		}
		routed = append(routed, routedOf(name, values[name].Serves, holdsInstallationSlot(held.Slots), values[name]))
	}
	return routed
}

// holdsInstallationSlot reports whether slots holds one GitHub installation's slot, which is what
// makes a name an App's: one token per account.
func holdsInstallationSlot(slots map[string]string) bool {
	for slot := range slots {
		if strings.HasPrefix(slot, requests.SlotGitHubPrefix) {
			return true
		}
	}
	return false
}

// routedOf is the routed secret of name: its serves, whether it is an App, and the tokens an owner
// lookup is asked under, with their slots and installations, read from its released values.
func routedOf(name string, serves []string, app bool, secret requests.AirlockSecret) routedSecret {
	routed := routedSecret{Name: name, Serves: serves, App: app}
	for _, slot := range slices.Sorted(maps.Keys(secret.Slots)) {
		account, installation := strings.CutPrefix(slot, requests.SlotGitHubPrefix)
		switch {
		case app && installation:
			routed.Accounts = append(routed.Accounts, account)
		case !app && slot == requests.SlotValue:
		default:
			continue
		}
		routed.Tokens = append(routed.Tokens, secret.Slots[slot])
		routed.Slots = append(routed.Slots, slot)
		routed.Installations = append(routed.Installations, secret.GitHubScopes[slot].InstallationID)
	}
	return routed
}

// githubSlotOf is the slot of the routed secret the chooser picked that the request is handled
// for: the App's slot of the account it read, or a token's value slot.
func githubSlotOf(routed []routedSecret, picked githubAccount) string {
	for _, secret := range routed {
		if secret.Name == picked.Secret && secret.App {
			return requests.GitHubSlot(picked.Account)
		}
	}
	return requests.SlotValue
}

// githubGraphQL is one GraphQL request to GitHub's API host as the proxy reads it, once for every
// reader of the call: the chooser (chooseGitHubAccount) reads the names it holds, and a write's
// key and the call line read the mutation it makes. Its body is the request's bytes as read, which
// readGitHubGraphQL put back on the request for the call to send, byte for byte; its document and
// variables are the body read as GitHub reads it (parseGitHubGraphQL), and its tokens the
// document's (graphQLTokens). The zero value is a request that is no GraphQL POST, or whose body
// was not read whole, and holds nothing.
type githubGraphQL struct {
	body      []byte
	document  string
	variables map[string]any
	tokens    []graphQLToken
	// read says the body is a JSON object with a string query, and so that document, variables
	// and tokens are its.
	read bool
}

// readGitHubGraphQL is the GraphQL request r is, where it is a POST of /graphql on GitHub's API
// host: its body read once, bounded by maxGraphQLBody, put back on r for the call to send on, byte
// for byte, and parsed (parseGitHubGraphQL). For every other request, and for a body that could
// not be read whole or is larger than the bound, which is sent on whole, it is the zero value.
func readGitHubGraphQL(r *http.Request, apiHost, host string) githubGraphQL {
	if r.Method != http.MethodPost || host != apiHost || r.URL.Path != "/graphql" || r.Body == nil || r.Body == http.NoBody {
		return githubGraphQL{}
	}
	body, whole := readBoundedBody(r)
	if !whole {
		return githubGraphQL{}
	}
	return parseGitHubGraphQL(body)
}

// readBoundedBody reads r's body once, bounded by maxGraphQLBody, and puts it back on r for the
// call to send on, byte for byte: the body and true where it was read whole within the bound, and
// false where the read failed or the body is longer, which r still sends on whole.
func readBoundedBody(r *http.Request) ([]byte, bool) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxGraphQLBody+1))
	if err == nil && len(body) <= maxGraphQLBody {
		r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
		return body, true
	}
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(body), r.Body), r.Body}
	return nil, false
}

// parseGitHubGraphQL reads a GraphQL request's body as GitHub reads it: the document under
// "query" and the variables under "variables", keys matched byte for byte, which a decode into a
// struct would match without regard to case, and the document's tokens. A body that is no JSON
// object with a string query keeps its bytes and is not read.
func parseGitHubGraphQL(body []byte) githubGraphQL {
	graphql := githubGraphQL{body: body}
	var fields map[string]json.RawMessage
	if len(body) == 0 || json.Unmarshal(body, &fields) != nil || json.Unmarshal(fields["query"], &graphql.document) != nil {
		return githubGraphQL{body: body}
	}
	_ = json.Unmarshal(fields["variables"], &graphql.variables)
	graphql.tokens, graphql.read = graphQLTokens(graphql.document), true
	return graphql
}

// chooseGitHubAccount is the one chooser of the secret, and the installation of it, a GitHub
// call is sent with, from the request alone. It reads the names the request spells, in this
// order: the Cipher-Repository header (OWNER/REPO); the REST path (/repos/{o}/{r}/…, /orgs/{o},
// /users/{o}, /repositories/{id}/…, and git's /{o}/{r} on github.com); the GraphQL names
// (graphQLNames); and the qualifiers of a REST search's q; then the repository ids of the node ids
// the GraphQL body holds, beside the names or in their place. A repository named by id is asked of
// GitHub (owners), and the full_name of the answer decides it, not which secret could read it.
//
// Every name, a node id's repository among them, must be one account (GITHUB_ACCOUNTS_MIXED
// else): a call that names acme and carries the node id of beta's object is two accounts, as one
// that names both is (plan D4). The first name decides the secret: the one routed secret whose
// serves covers it (GITHUB_REPOSITORY_NOT_SERVED for none, GITHUB_REPOSITORY_SERVED_TWICE for
// two), which must cover every other name too. An owner-only name is covered by an "owner/*"
// entry alone. A request naming nothing is GITHUB_ACCOUNT_UNNAMED. No name the request does not
// spell is read, the placeholder it carries least of all.
func (s *Server) chooseGitHubAccount(ctx context.Context, r *http.Request, graphql githubGraphQL, routed []routedSecret, owners repositoryOwners) (githubAccount, *accountRefusal) {
	names, refusal := namedAccounts(r, graphql)
	if refusal != nil {
		return githubAccount{}, refusal
	}
	if len(names) == 0 {
		// A call by an Event Streams subscription's id names no repository: it goes where the
		// broker's record of the subscription says (chooseBySubscription). The list names none
		// either, and goes to the grant's one installation where it holds one.
		if id, byID := eventSubscriptionIDOf(r); byID {
			picked, refusal := s.chooseBySubscription(ctx, id, routed)
			if refusal != nil {
				return githubAccount{}, refusal
			}
			return s.holdToStoredToken(r, graphql, nil, picked, routed)
		}
		if only, one := onlyInstallation(routed); one && eventSubscriptionList(r) {
			return s.holdToStoredToken(r, graphql, nil, only, routed)
		}
	}
	// The node ids the GraphQL body holds are names too, read beside the names it spells, so a
	// call that names one account and carries another's object is refused as two accounts.
	nodes := nodeIDNames(graphql)
	if len(nodes) > maxNodeRepositories {
		return githubAccount{}, &accountRefusal{http.StatusBadRequest, codeGitHubAccountUnnamed, fmt.Sprintf("this request names more than %d repositories by node id, more than the broker asks GitHub about for one call; send them in calls of at most %d", maxNodeRepositories, maxNodeRepositories)}
	}
	names = append(names, nodes...)
	if len(names) == 0 {
		return githubAccount{}, &accountRefusal{http.StatusBadRequest, codeGitHubAccountUnnamed, accountUnnamed}
	}
	for i, name := range names {
		if name.repositoryID == 0 {
			continue
		}
		full, err := owners.OwnerOf(ctx, name.repositoryID, routed)
		switch {
		case errors.Is(err, ErrRepositoryUnknown):
			return githubAccount{}, &accountRefusal{http.StatusBadRequest, codeGitHubRepositoryUnknown, "no routed secret of this grant can read " + name.spelled() + " (GitHub answered 404 under each), so whose repository it is cannot be told"}
		case err != nil:
			return githubAccount{}, &accountRefusal{http.StatusBadGateway, codeUpstream, "GitHub did not say whose " + name.spelled() + " is: " + err.Error()}
		}
		owner, repository, _ := githubname.SplitEntry(full)
		names[i].account, names[i].repository = fold.ASCII(owner), fold.ASCII(repository)
	}
	first := names[0]
	for _, name := range names[1:] {
		if name.account != first.account {
			return githubAccount{}, &accountRefusal{http.StatusBadRequest, codeGitHubAccountsMixed, "this request names two accounts, " + first.account + " and " + name.account + "; one call goes under one account's installation"}
		}
	}
	var serving []routedSecret
	for _, secret := range routed {
		if covers(secret.Serves, first) {
			serving = append(serving, secret)
		}
	}
	switch len(serving) {
	case 0:
		return githubAccount{}, notServed(first, routed)
	case 1:
	default:
		var both []string
		for _, secret := range serving {
			both = append(both, secret.Name)
		}
		return githubAccount{}, &accountRefusal{http.StatusBadRequest, codeGitHubRepositoryServedTwice, first.spelled() + " is served by more than one secret of this grant, " + strings.Join(both, " and ") + ", and the broker chooses neither"}
	}
	for _, name := range names[1:] {
		if !covers(serving[0].Serves, name) {
			return githubAccount{}, notServed(name, routed)
		}
	}
	picked := githubAccount{Account: first.account, Secret: serving[0].Name, Source: first.source}
	if first.repository != "" {
		picked.Repository = githubname.Entry(first.account, first.repository)
	}
	return s.holdToStoredToken(r, graphql, names, picked, routed)
}

// notServed is GITHUB_REPOSITORY_NOT_SERVED for name, naming the grant's routed secrets.
func notServed(name githubName, routed []routedSecret) *accountRefusal {
	secrets := make([]string, len(routed))
	for i, secret := range routed {
		secrets[i] = secret.Name
	}
	return &accountRefusal{http.StatusForbidden, codeGitHubRepositoryNotServed, "no secret of this grant serves " + name.spelled() + "; its routed secrets are " + strings.Join(secrets, ", ")}
}

// covers reports whether serves covers name: an "owner/*" entry of its account covers each
// repository of it and the account itself, and an "owner/repo" entry that repository alone.
func covers(serves []string, name githubName) bool {
	for _, entry := range serves {
		owner, repository, _ := githubname.SplitEntry(entry)
		if fold.ASCII(owner) == name.account && (repository == "*" || (name.repository != "" && fold.ASCII(repository) == name.repository)) {
			return true
		}
	}
	return false
}

// splitRepository reads text as OWNER/REPO: an owner and a repository, neither empty, and no
// other "/"; false for any other text.
func splitRepository(text string) (owner, repository string, ok bool) {
	owner, repository, ok = githubname.SplitEntry(text)
	return owner, repository, ok && owner != "" && repository != "" && !strings.Contains(repository, "/")
}

// namedAccounts is every account the request spells, in the chooser's order and each once: the
// Cipher-Repository header's, the path's, the GraphQL body's (graphQLNames), and a REST search's
// qualifiers. A header that is no OWNER/REPO is refused GITHUB_ACCOUNT_UNNAMED, since the request
// named its repository and the name cannot be read.
func namedAccounts(r *http.Request, graphql githubGraphQL) ([]githubName, *accountRefusal) {
	var names githubNames
	for _, value := range r.Header.Values(proxyrules.CipherRepositoryHeader) {
		owner, repository, ok := splitRepository(strings.TrimSpace(value))
		if !ok {
			return nil, &accountRefusal{http.StatusBadRequest, codeGitHubAccountUnnamed, "the " + http.CanonicalHeaderKey(proxyrules.CipherRepositoryHeader) + " header " + strconv.Quote(value) + " is no OWNER/REPO; " + accountUnnamed}
		}
		names.add(githubName{account: fold.ASCII(owner), repository: fold.ASCII(repository), source: sourceHeader})
	}
	// The Host as the decision reads it (proxyrules.Request.HostHeader), which it refuses unless it
	// is the CONNECT host.
	host := fold.ASCII(hostHeaderOf(r.Host))
	if name, named := pathName(host, r.URL.Path); named {
		names.add(name)
	}
	for _, name := range graphQLNames(graphql) {
		names.add(name)
	}
	// An Event Streams create names the pull request it subscribes to in its body's resource_url.
	if host != gitHubGitHost && r.Method == http.MethodPost && r.URL.Path == githubEventSubscriptionsPath {
		name, refusal := resourceURLName(r)
		if refusal != nil {
			return nil, refusal
		}
		names.add(name)
	}
	if host != gitHubGitHost && strings.HasPrefix(r.URL.Path, "/search/") {
		query, _ := url.ParseQuery(r.URL.RawQuery)
		for _, q := range query["q"] {
			for _, name := range searchNames(q) {
				names.add(name)
			}
		}
	}
	return names.list, nil
}

// githubNames is names each held once, in the order they were first read, with the set of those
// held, so a name already held is found in one look, however many came before it.
type githubNames struct {
	list []githubName
	held map[githubNameKey]bool
}

// githubNameKey is what makes two names one: the account, the repository and the repository id.
// Where in the request a name was read is not part of it, so the first place it was read is kept.
type githubNameKey struct {
	account, repository string
	repositoryID        int64
}

// add holds name, unless a name of the same key is held already.
func (n *githubNames) add(name githubName) {
	key := githubNameKey{name.account, name.repository, name.repositoryID}
	if n.held[key] {
		return
	}
	if n.held == nil {
		n.held = map[githubNameKey]bool{}
	}
	n.held[key] = true
	n.list = append(n.list, name)
}

// pathName is the account a request's path names: on github.com git's /{owner}/{repo}, a ".git"
// after the repository left out; on every other host GitHub's REST routes /repos/{o}/{r}/…, an
// organization's /orgs/{o}/… and a user's /users/{o}/…, which name the account alone, and
// /repositories/{id}/…, which names a repository by its id. Path segments are compared as GitHub
// routes them, and the names folded as requests.GitHubSlot folds an account, ASCII alone.
func pathName(host, path string) (githubName, bool) {
	segments := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(segments) < 2 || segments[0] == "" || segments[1] == "" {
		return githubName{}, false
	}
	if host == gitHubGitHost {
		repository := strings.TrimSuffix(segments[1], ".git")
		return githubName{account: fold.ASCII(segments[0]), repository: fold.ASCII(repository), source: sourcePath}, repository != ""
	}
	switch segments[0] {
	case "repos":
		if len(segments) < 3 || segments[2] == "" {
			return githubName{}, false
		}
		return githubName{account: fold.ASCII(segments[1]), repository: fold.ASCII(segments[2]), source: sourcePath}, true
	case "orgs", "users":
		return githubName{account: fold.ASCII(segments[1]), source: sourcePath}, true
	case "repositories":
		id, err := strconv.ParseInt(segments[1], 10, 64)
		return githubName{repositoryID: id, source: sourcePath}, err == nil && id > 0
	}
	return githubName{}, false
}

// searchNames is the accounts a search's query names by its qualifiers: repo:OWNER/REPO, and
// org:OWNER and user:OWNER, which name the account alone. A qualifier the query excludes
// (-repo:…) names no account the search is for.
func searchNames(query string) []githubName {
	var names githubNames
	for _, word := range strings.Fields(query) {
		key, value, qualified := strings.Cut(word, ":")
		value = strings.Trim(value, `"`)
		if !qualified || value == "" || strings.HasPrefix(word, "-") {
			continue
		}
		switch fold.ASCII(key) {
		case "repo":
			if owner, repository, ok := splitRepository(value); ok {
				names.add(githubName{account: fold.ASCII(owner), repository: fold.ASCII(repository), source: sourceSearch})
			}
		case "org", "user":
			if !strings.Contains(value, "/") {
				names.add(githubName{account: fold.ASCII(value), source: sourceSearch})
			}
		}
	}
	return names.list
}

// graphQLNames is the accounts a GraphQL request names, in this order and each once: each argument
// list and input object of its document that holds owner: (with name: in the same list, the
// repository), or login:, which names the account alone, each a string literal or a variable the
// request's variables give a string; the qualifiers of each search's query: argument
// (searchNames); and its variables' own owner with repo, name or repository (the first of them
// held), repo or repository written OWNER/REPO, and login. A name: of no owner: names a label, a
// branch or a file as often as a repository, and is read as none.
func graphQLNames(graphql githubGraphQL) []githubName {
	if !graphql.read {
		return nil
	}
	variables := graphql.variables
	text := func(v any) string {
		s, _ := v.(string)
		return s
	}
	var names githubNames
	for _, arguments := range graphQLArguments(graphql.tokens) {
		value := func(key string) string {
			if variable, isVariable := strings.CutPrefix(arguments[key], "$"); isVariable {
				return text(variables[variable])
			}
			return strings.TrimPrefix(arguments[key], "\"")
		}
		if owner := value("owner"); owner != "" {
			names.add(githubName{account: fold.ASCII(owner), repository: fold.ASCII(value("name")), source: sourceGraphQL})
		}
		if login := value("login"); login != "" {
			names.add(githubName{account: fold.ASCII(login), source: sourceGraphQL})
		}
		for _, name := range searchNames(value("query")) {
			names.add(name)
		}
	}
	for _, key := range []string{"repo", "repository"} {
		if owner, repository, ok := splitRepository(text(variables[key])); ok {
			names.add(githubName{account: fold.ASCII(owner), repository: fold.ASCII(repository), source: sourceGraphQL})
		}
	}
	if owner := text(variables["owner"]); owner != "" {
		repository := ""
		for _, key := range []string{"repo", "name", "repository"} {
			if held := text(variables[key]); held != "" && !strings.Contains(held, "/") {
				repository = held
				break
			}
		}
		names.add(githubName{account: fold.ASCII(owner), repository: fold.ASCII(repository), source: sourceGraphQL})
	}
	if login := text(variables["login"]); login != "" {
		names.add(githubName{account: fold.ASCII(login), source: sourceGraphQL})
	}
	return names.list
}

// graphQLToken is one lexical token of a GraphQL document: a name ('n'), a string value whose
// text is the string itself ('s'), a punctuator ('p'), or anything else, a number among them ('o').
type graphQLToken struct {
	kind byte
	text string
}

// graphQLTokens is document's tokens as GraphQL's grammar reads them: white space, commas and
// comments are ignored, a string is read with its escapes and a block string ("""…""") with its
// one, and a document cut off inside a string ends with what that string held.
func graphQLTokens(document string) []graphQLToken {
	var tokens []graphQLToken
	for i := 0; i < len(document); {
		c := document[i]
		switch {
		case c == '#':
			for i < len(document) && document[i] != '\n' && document[i] != '\r' {
				i++
			}
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == ',':
			i++
		case strings.HasPrefix(document[i:], `"""`):
			// The block string's own bytes are read, and no more: its end is the first """ that
			// no escaped \""" holds, found by one walk from its start. A search of the whole rest
			// of the document for each block string would cost a body of many short block strings
			// seconds of the pod's time.
			end := i + 3
			for end < len(document) && !strings.HasPrefix(document[end:], `"""`) {
				if strings.HasPrefix(document[end:], `\"""`) {
					end += 4
				} else {
					end++
				}
			}
			tokens = append(tokens, graphQLToken{'s', strings.ReplaceAll(document[i+3:end], `\"""`, `"""`)})
			i = end + 3
		case c == '"':
			end := i + 1
			for end < len(document) && document[end] != '"' && document[end] != '\n' {
				if document[end] == '\\' {
					end++
				}
				end++
			}
			raw := document[i+1 : min(end, len(document))]
			var decoded string
			if json.Unmarshal([]byte(`"`+raw+`"`), &decoded) != nil {
				decoded = raw
			}
			tokens = append(tokens, graphQLToken{'s', decoded})
			i = end + 1
		case c == '_' || (c|0x20 >= 'a' && c|0x20 <= 'z'):
			end := i + 1
			for end < len(document) && (document[end] == '_' || (document[end]|0x20 >= 'a' && document[end]|0x20 <= 'z') || (document[end] >= '0' && document[end] <= '9')) {
				end++
			}
			tokens = append(tokens, graphQLToken{'n', document[i:end]})
			i = end
		case strings.IndexByte("!$&()[]{}:=@|", c) >= 0:
			tokens = append(tokens, graphQLToken{'p', string(c)})
			i++
		default:
			end := i + 1
			for end < len(document) && strings.IndexByte("!$&()[]{}:=@|\"#, \t\r\n", document[end]) < 0 {
				end++
			}
			tokens = append(tokens, graphQLToken{'o', document[i:end]})
			i = end
		}
	}
	return tokens
}

// graphQLArguments is each argument list of tokens, and each input object an argument's value
// holds, as the scalar fields it holds: each argument's name with its value written as "\"" and
// the string for a string literal, or as "$" and the variable's name for a variable, the first
// of each name alone. A variable's definition ($owner: String!) is no argument. A list is one
// that a "(" outside every list opens, or a "(", "{" or "[" inside one opens, and ends at its own
// closing punctuator or at the document's end; the lists are answered in the order they open.
//
// It is one walk of the tokens, with the lists open held on a stack of its own: a list nested in
// a list costs one entry, where a call per list that answered its nested lists to the one around
// it, which copied them on, took 6 s on a dev box for a body of 40,000 nested lists (80 KB,
// 2026-12-20), and grows as the square of the depth up to the mebibyte the proxy reads.
func graphQLArguments(tokens []graphQLToken) []map[string]string {
	type list struct {
		closing string
		fields  map[string]string
	}
	var lists []map[string]string
	var open []list
	for i := 0; i < len(tokens); i++ {
		token := tokens[i]
		closing := ""
		if token.kind == 'p' {
			switch token.text {
			case "(":
				closing = ")"
			case "{":
				closing = "}"
			case "[":
				closing = "]"
			}
		}
		if len(open) == 0 {
			if token.kind == 'p' && token.text == "(" {
				lists = append(lists, map[string]string{})
				open = append(open, list{closing, lists[len(lists)-1]})
			}
			continue
		}
		top := open[len(open)-1]
		if token.kind == 'p' && token.text == top.closing {
			open = open[:len(open)-1]
			continue
		}
		isArgument := token.kind == 'n' && i+2 < len(tokens) && tokens[i+1].kind == 'p' && tokens[i+1].text == ":" &&
			!(tokens[i-1].kind == 'p' && tokens[i-1].text == "$")
		if !isArgument {
			if closing != "" {
				lists = append(lists, map[string]string{})
				open = append(open, list{closing, lists[len(lists)-1]})
			}
			continue
		}
		value := tokens[i+2]
		switch {
		case value.kind == 's':
			if _, set := top.fields[token.text]; !set {
				top.fields[token.text] = "\"" + value.text
			}
		case value.kind == 'p' && value.text == "$" && i+3 < len(tokens) && tokens[i+3].kind == 'n':
			if _, set := top.fields[token.text]; !set {
				top.fields[token.text] = "$" + tokens[i+3].text
			}
		}
		// The value is read next, as a list it may open.
		i++
	}
	return lists
}

// nodeIDNames is the repositories the node ids of a GraphQL request hold, by id and each once: in
// every string of its variables, at any depth, and in every string literal of its document, in
// that order. It stops one past maxNodeRepositories, which is all the refusal of too many needs.
func nodeIDNames(graphql githubGraphQL) []githubName {
	if !graphql.read {
		return nil
	}
	variables := graphql.variables
	var names githubNames
	add := func(text string) {
		if id, holds := repositoryIDOfNodeID(text); holds && len(names.list) <= maxNodeRepositories {
			names.add(githubName{repositoryID: id, source: sourceNodeID})
		}
	}
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			add(v)
		case []any:
			for _, item := range v {
				walk(item)
			}
		case map[string]any:
			for _, key := range slices.Sorted(maps.Keys(v)) {
				walk(v[key])
			}
		}
	}
	walk(variables)
	for _, token := range graphql.tokens {
		if token.kind == 's' {
			add(token.text)
		}
	}
	return names.list
}

// repositoryIDOfNodeID is the repository id a GitHub node id holds. An id of today's form is a
// type of capital letters, "_", and the URL-safe base64 of a MessagePack array. Of a type GitHub
// keeps inside one repository (repositoryScopedNodeTypes), one of 3 whose first element is 0 holds
// the repository id as its second (PR_kwDOUCdo884AAAAB, a pull request of repository 1344760051),
// and, after R_ alone, one of 2, [0, id], is a repository's own id (R_kgDOVFq3KA, 1415231272, the
// repositoryId gh's create documents send). Every other type holds none whatever its array holds:
// a ProjectV2's (PVT_), a project item's, a team's, an organization's or a user's holds an owner's
// or a project's number where a repository's id would be, and read as one it would name whatever
// repository has that id, a guess. The older form is the standard base64 of "<length>:<Type><id>",
// and only "010:Repository<id>" holds a repository's. Each number may be any of MessagePack's
// integer forms.
func repositoryIDOfNodeID(id string) (int64, bool) {
	kind, packed, current := strings.Cut(id, "_")
	if !current {
		legacy, err := base64.StdEncoding.DecodeString(id)
		number, isRepository := strings.CutPrefix(string(legacy), "010:Repository")
		repository, parsed := strconv.ParseInt(number, 10, 64)
		return repository, err == nil && isRepository && parsed == nil && repository > 0
	}
	if kind != "R" && !repositoryScopedNodeTypes[kind] {
		return 0, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(packed, "="))
	if err != nil || len(raw) == 0 {
		return 0, false
	}
	var count int
	switch {
	case raw[0] == 0x93:
		count = 3
	case raw[0] == 0x92 && kind == "R":
		count = 2
	default:
		return 0, false
	}
	numbers := make([]int64, 0, count)
	for rest := raw[1:]; len(rest) > 0; {
		n, size, read := msgpackInt(rest)
		if !read {
			return 0, false
		}
		numbers, rest = append(numbers, n), rest[size:]
	}
	if len(numbers) != count || numbers[0] != 0 || numbers[1] <= 0 {
		return 0, false
	}
	return numbers[1], true
}

// repositoryScopedNodeTypes is the node id types of the objects GitHub keeps inside one
// repository, whose array [0, repository, object] holds that repository's id: a pull request and
// its reviews, review comments and review threads; an issue and its comments; a label and a
// milestone; a check run and a check suite; a release and its assets; a workflow run; a
// discussion and its comments; and a commit comment. Read from GitHub's own ids where this
// repository holds them (each one's second number is its repository's) and from GitHub's object
// model for the rest. A type outside it names no repository.
var repositoryScopedNodeTypes = map[string]bool{
	"PR": true, "PRR": true, "PRRC": true, "PRRT": true,
	"I": true, "IC": true, "LA": true, "MI": true,
	"CR": true, "CS": true, "RE": true, "RA": true, "WFR": true,
	"D": true, "DC": true, "CC": true,
}

// msgpackInt reads one MessagePack integer at the start of b, in any of its forms - a positive or
// negative fixint, uint8 to uint64, int8 to int64 - and answers its value, how many bytes it took,
// and false where b starts with none, or with a uint64 past int64's range.
func msgpackInt(b []byte) (int64, int, bool) {
	switch c := b[0]; {
	case c <= 0x7f:
		return int64(c), 1, true
	case c >= 0xe0:
		return int64(int8(c)), 1, true
	}
	width := map[byte]int{0xcc: 1, 0xcd: 2, 0xce: 4, 0xcf: 8, 0xd0: 1, 0xd1: 2, 0xd2: 4, 0xd3: 8}[b[0]]
	if width == 0 || len(b) < 1+width {
		return 0, 0, false
	}
	var n uint64
	for _, c := range b[1 : 1+width] {
		n = n<<8 | uint64(c)
	}
	if b[0] >= 0xd0 {
		// The signed forms: the top bit of the width read is the sign.
		shift := 64 - uint(width)*8
		return int64(n<<shift) >> shift, 1 + width, true
	}
	if n > math.MaxInt64 {
		return 0, 0, false
	}
	return int64(n), 1 + width, true
}

// githubOwnerCache is the pod's answers to the owner lookups GitHub answered 200: each repository
// id's full name, and a digest of each token it was answered under. An answer is used again only
// for a grant holding one of those tokens, so a repository's name reaches only a grant whose own
// token GitHub showed it, rather than any grant of the pod that names its id, or one whose secret
// has the same name but a token that reaches less. A secret's next token, as an installation's
// is each hour, asks once again. It holds no 404: a repository nobody could read is asked again
// at each call naming it, since a grant's next token may reach it. The pod holds it until it is
// rolled; a repository GitHub moves to another owner meanwhile is sent under its old owner's
// secret, whose token GitHub then refuses. Its zero value is ready, so Server holds one with no
// setup.
type githubOwnerCache struct {
	mu     sync.Mutex
	owners map[int64]githubOwner
}

// githubOwner is one answer githubOwnerCache holds: the full name, and the SHA-256 of each token
// GitHub answered it under, so the cache holds no token.
type githubOwner struct {
	fullName string
	readers  [][sha256.Size]byte
}

// known is the full name held for id where one of routed's tokens read it.
func (c *githubOwnerCache) known(id int64, routed []routedSecret) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	owner, held := c.owners[id]
	if !held {
		return "", false
	}
	for _, secret := range routed {
		for _, token := range secret.Tokens {
			if slices.Contains(owner.readers, sha256.Sum256([]byte(token))) {
				return owner.fullName, true
			}
		}
	}
	return "", false
}

// keep holds GitHub's answer for id, read under token. A full name that differs from the one held
// is a repository renamed or moved since, and replaces it and its readers.
func (c *githubOwnerCache) keep(id int64, fullName, token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.owners == nil {
		c.owners = map[int64]githubOwner{}
	}
	owner := c.owners[id]
	if owner.fullName != fullName {
		owner = githubOwner{fullName: fullName}
	}
	if reader := sha256.Sum256([]byte(token)); !slices.Contains(owner.readers, reader) {
		owner.readers = append(owner.readers, reader)
	}
	c.owners[id] = owner
}

// githubOwnerLookup is the proxy's repositoryOwners: GET /repositories/{id} on GitHub's API host,
// on the transport every bound call goes out on (Server.upstream), under each token of each
// routed secret in order until one answers 200, held in the pod's githubOwnerCache. line writes
// each lookup's own call line (ownerLookupFields), nil for none.
type githubOwnerLookup struct {
	s    *Server
	line func(ownerAsk)
}

// ownerAsk is one owner lookup, as its call line names it: the routed secret, the slot and the
// installation of the token it was sent under, the account of that slot ("" for a stored token),
// the repository id asked about, GitHub's status (0 where the call did not happen), and why it did
// not, if it did not.
type ownerAsk struct {
	secret, slot, account string
	installation          int64
	repositoryID          int64
	status                int
	reason                string
}

// OwnerOf answers the full name the first 200 names, ErrRepositoryUnknown when every token was
// answered 404, and an error naming what went wrong when no token was answered 200 and one was not
// answered 404 either - a call that failed, a 401 of an ended token, a 403 of a spent budget - since
// that one could have been the reader.
func (l githubOwnerLookup) OwnerOf(ctx context.Context, repositoryID int64, routed []routedSecret) (string, error) {
	if fullName, held := l.s.githubOwners.known(repositoryID, routed); held {
		return fullName, nil
	}
	var unanswered error
	for _, secret := range routed {
		for i, token := range secret.Tokens {
			status, fullName, err := l.s.askRepositoryOwner(ctx, repositoryID, token)
			if l.line != nil {
				asked := ownerAsk{secret: secret.Name, slot: secret.Slots[i], installation: secret.Installations[i], repositoryID: repositoryID, status: status}
				if secret.App {
					asked.account = secret.Accounts[i]
				}
				if err != nil {
					asked.reason = err.Error()
				}
				l.line(asked)
			}
			switch {
			case err == nil && status == http.StatusOK:
				l.s.githubOwners.keep(repositoryID, fullName, token)
				return fullName, nil
			case err == nil && status == http.StatusNotFound:
			case unanswered == nil && err != nil:
				unanswered = err
			case unanswered == nil:
				unanswered = fmt.Errorf("GitHub answered %d under %s", status, secret.Name)
			}
		}
	}
	if unanswered != nil {
		return "", unanswered
	}
	return "", ErrRepositoryUnknown
}

// askRepositoryOwner is one GET /repositories/{id} under token: GitHub's status, and for a 200 the
// full_name its answer names. An error is a call that did not happen, in upstreamReason's words, or
// a 200 whose answer names no OWNER/REPO.
func (s *Server) askRepositoryOwner(ctx context.Context, repositoryID int64, token string) (int, string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+s.gitHubAPIHost+"/repositories/"+strconv.FormatInt(repositoryID, 10), nil)
	if err != nil {
		return 0, "", err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Accept", "application/vnd.github+json")
	answer, err := s.upstream.RoundTrip(request)
	if err != nil {
		return 0, "", errors.New(upstreamReason(err))
	}
	defer answer.Body.Close()
	read := io.LimitReader(answer.Body, maxOwnerAnswer)
	if answer.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, read)
		return answer.StatusCode, "", nil
	}
	var repository struct {
		FullName string `json:"full_name"`
	}
	if err := json.NewDecoder(read).Decode(&repository); err != nil {
		return answer.StatusCode, "", errors.New("GitHub's answer for the repository could not be read")
	}
	if _, _, ok := splitRepository(repository.FullName); !ok {
		return answer.StatusCode, "", errors.New("GitHub's answer for the repository names no OWNER/REPO")
	}
	return answer.StatusCode, repository.FullName, nil
}
