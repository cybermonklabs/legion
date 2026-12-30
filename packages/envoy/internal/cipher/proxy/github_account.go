// packages/envoy/internal/cipher/proxy/github_account.go
// Resolve the installation of an already bound GitHub App from the request, not from the
// account in its placeholder. A request cannot select another App.
package proxy

import (
	"bytes"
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

	"github.com/sjawhar/envoy/internal/cipher/answer"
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

const (
	// The request supplies no usable account context.
	codeGitHubAccountUnnamed = "GITHUB_ACCOUNT_UNNAMED"
	// codeGitHubAccountsMixed: the request names two accounts, which no one installation serves.
	codeGitHubAccountsMixed = "GITHUB_ACCOUNTS_MIXED"
	// No installation of the bound App could read the ID, or no slot for the named account.
	codeGitHubRepositoryUnknown   = "GITHUB_REPOSITORY_UNKNOWN"
	codeGitHubRepositoryNotServed = "GITHUB_REPOSITORY_NOT_SERVED"
)

// nameRepository tells callers how to name the repository when the request does not.
const nameRepository = "name it with gh -R OWNER/REPO, or with the header Cipher-Repository: OWNER/REPO for gh api"

// accountUnnamed is GITHUB_ACCOUNT_UNNAMED's words for a request that names no repository.
const accountUnnamed = "this request names no repository; " + nameRepository

// Where the account was read, as recorded in the call log.
const (
	sourceHeader  = "header"
	sourcePath    = "path"
	sourceGraphQL = "graphql"
	sourceNodeID  = "node-id"
	sourceSearch  = "search"
)

// maxGraphQLBody bounds the body read for GraphQL request context. A larger body names
// nothing to the parser and remains intact for the forwarding decision.
const maxGraphQLBody = 1 << 20

// Each distinct repository ID can cost one lookup per installation of the bound App.
// The limit applies even when the request also names a repository by path or header.
const maxNodeRepositories = 8

// githubAccount is the installation account and optional repository named by the request,
// with the metadata the proxy logs for that installation.
type githubAccount struct {
	Account      string // lowercased owner login
	Repository   string // OWNER/REPO, lowercased; "" for an owner-only route (/orgs/{o}/…)
	Installation int64
	Source       string
}

// callFields records the account binding on forwarded calls that used it. The call line writes
// the installation itself (serveBound's logCarried).
func (a githubAccount) callFields() []any {
	if a.Account == "" {
		return nil
	}
	return []any{"account", a.Account, "account_source", a.Source}
}

// boundGitHubApp holds only the selected name's granted slots and their current values, and
// withdrawn, the installation slots the call started with that those values no longer release
// (withdrawnSlots).
type boundGitHubApp struct {
	name      string
	slots     map[string]string
	value     requests.AirlockSecret
	withdrawn []string
}

// withdrawnSlots is the installation slots of slots, those a bound App's grant holds placeholders
// for, that before releases a token for and after does not, in byte order: the installations a
// read of the values after a call's body withdrew from the values the call started with.
func withdrawnSlots(slots map[string]string, before, after requests.AirlockSecret) []string {
	var withdrawn []string
	for _, slot := range slices.Sorted(maps.Keys(slots)) {
		if strings.HasPrefix(slot, requests.SlotGitHubPrefix) && before.Slots[slot] != "" && after.Slots[slot] == "" {
			withdrawn = append(withdrawn, slot)
		}
	}
	return withdrawn
}

// githubInstallation is one released value of a granted installation slot.
type githubInstallation struct {
	token             string
	slot              string
	account           string
	installation      int64
	valueInstallation int64
}

// ErrRepositoryUnknown means no installation of the bound App could read the repository.
var ErrRepositoryUnknown = errors.New("no installation of the bound App can read the repository")

// accountRefusal is the proxy's response to a request it cannot bind.
// A lookup may already have reached GitHub under the bound App.
type accountRefusal struct {
	status int
	code   string
	why    string
}

// githubName is a named account and optional repository, or a numeric repository ID whose
// full name must be read from GitHub.
type githubName struct {
	account, repository string
	repositoryID        int64
	source              string
}

// spelled is the name's account and repository as a refusal writes them: OWNER/REPO, the account
// alone where the name holds no repository, or the repository's id while its owner is unknown. The
// caller's own text can be as long as its GraphQL body, so each part is cut (answer.Clip).
func (n githubName) spelled() string {
	switch {
	case n.account == "":
		return "repository id " + strconv.FormatInt(n.repositoryID, 10)
	case n.repository == "":
		return "the account " + answer.Clip(n.account)
	}
	return githubname.Entry(answer.Clip(n.account), answer.Clip(n.repository))
}

// githubGraphQL is a body as GitHub reads a GraphQL request (parseGitHubGraphQL). A graphQLCall is
// the request GitHub runs as one: the body of a POST to /graphql on the API host, attempted once
// the proxy has read that body for it, whole within the bound or not. readGitHubGraphQL and
// graphQLCapture.call alone make one, so account binding, the route and the call log, which read
// a graphQLCall and nothing else, read no GraphQL a REST call's body holds. An operation row's
// check reads the call of a request that is one, and its own parse of any other request's body.
type githubGraphQL struct {
	body          []byte
	document      string
	variables     map[string]any
	tokens        []graphQLToken
	operationName string
	// read says the body is a JSON object with a string query, and so that document, variables
	// and tokens are its.
	read bool
}

type graphQLCall struct {
	githubGraphQL
	attempted bool
}

// readGitHubGraphQL is r's graphQLCall: for a POST to /graphql on the API host, its body parsed
// without consuming what r forwards, attempted whether or not the body was read whole within the
// bound; for every other request, the zero call, whatever its body holds.
func readGitHubGraphQL(r *http.Request, apiHost, host string) graphQLCall {
	if r.Method != http.MethodPost || host != apiHost || r.URL.Path != githubGraphQLPath {
		return graphQLCall{}
	}
	if r.Body == nil || r.Body == http.NoBody {
		return graphQLCall{attempted: true}
	}
	body, whole := readBoundedBody(r)
	if !whole {
		return graphQLCall{attempted: true}
	}
	return graphQLCall{githubGraphQL: parseGitHubGraphQL(body), attempted: true}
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
// "query", "variables" and "operationName", keys matched byte for byte, which a decode into a
// struct would match without regard to case, and the document's tokens. A body that is no JSON
// object with a string query keeps its bytes and is not read. Only the variables the document
// names ($name, where it declares or uses one) are kept: GitHub runs a document with the
// variables it declares, refuses one that declares a variable and never uses it, and ignores the
// rest of the request's variables, so a name in any other variable names nothing GitHub acts on,
// and no reader of the request sees it.
func parseGitHubGraphQL(body []byte) githubGraphQL {
	graphql := githubGraphQL{body: body}
	var fields map[string]json.RawMessage
	if len(body) == 0 || json.Unmarshal(body, &fields) != nil || json.Unmarshal(fields["query"], &graphql.document) != nil {
		return githubGraphQL{body: body}
	}
	_ = json.Unmarshal(fields["variables"], &graphql.variables)
	_ = json.Unmarshal(fields["operationName"], &graphql.operationName)
	graphql.tokens, graphql.read = graphQLTokens(graphql.document), true
	named := map[string]bool{}
	for i := 0; i+1 < len(graphql.tokens); i++ {
		if graphql.tokens[i].kind == 'p' && graphql.tokens[i].text == "$" && graphql.tokens[i+1].kind == 'n' {
			named[graphql.tokens[i+1].text] = true
		}
	}
	maps.DeleteFunc(graphql.variables, func(name string, _ any) bool { return !named[name] })
	return graphql
}

// bindGitHubAccount resolves names and IDs within app. All must name the same account,
// and its installation slot must already be part of the grant.
func (s *Server) bindGitHubAccount(r *http.Request, host string, graphql graphQLCall, app boundGitHubApp, owners githubOwnerLookup) (githubAccount, *accountRefusal) {
	var subscriptionID string
	if host == s.gitHubAPIHost {
		if id, byID := eventSubscriptionIDOf(r); byID {
			subscriptionID = id
			account, refusal := s.recordedSubscriptionAccount(r, id, app)
			if refusal != nil || account.Account != "" {
				return account, refusal
			}
		}
	}
	names, refusal := namedAccounts(r, host, s.gitHubAPIHost, graphql)
	if refusal != nil {
		return githubAccount{}, refusal
	}
	if len(names) == 0 && host == s.gitHubAPIHost {
		if subscriptionID != "" {
			return app.unrecordedSubscriptionAccount(subscriptionID)
		}
		if eventSubscriptionList(r) {
			if only, one := app.onlyInstallation(); one {
				return only, nil
			}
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
	var installations []githubInstallation
	for i, name := range names {
		if name.repositoryID == 0 {
			continue
		}
		if installations == nil {
			if len(app.withdrawn) != 0 {
				return githubAccount{}, app.withdrawnFor(name)
			}
			installations = app.installations()
		}
		full, err := owners.OwnerOf(r.Context(), name.repositoryID, app.name, installations)
		switch {
		case errors.Is(err, ErrRepositoryUnknown):
			return githubAccount{}, &accountRefusal{http.StatusBadRequest, codeGitHubRepositoryUnknown, "no installation of " + app.name + " can read " + name.spelled()}
		case err != nil:
			return githubAccount{}, &accountRefusal{http.StatusBadGateway, codeUpstream, "GitHub did not say whose " + name.spelled() + " is: " + err.Error()}
		}
		owner, repository, _ := githubname.SplitEntry(full)
		names[i].account, names[i].repository = fold.ASCII(owner), fold.ASCII(repository)
	}
	first := names[0]
	for _, name := range names[1:] {
		if name.account != first.account {
			return githubAccount{}, &accountRefusal{http.StatusBadRequest, codeGitHubAccountsMixed, "this request names two accounts, " + answer.Clip(first.account) + " and " + answer.Clip(name.account) + "; one call goes under one account's installation"}
		}
	}
	if _, held := app.slots[requests.GitHubSlot(first.account)]; !held {
		return githubAccount{}, app.notServed(first)
	}
	picked := githubAccount{Account: first.account, Source: first.source}
	if first.repository != "" {
		picked.Repository = githubname.Entry(first.account, first.repository)
	}
	return picked, nil
}

func (app boundGitHubApp) notServed(name githubName) *accountRefusal {
	return &accountRefusal{http.StatusForbidden, codeGitHubRepositoryNotServed, app.name + " holds no installation for " + name.spelled()}
}

// withdrawnFor refuses a call that names name, a repository by id, whose installations include
// one the call started with that the values it is sent with no longer release (withdrawn): that
// installation could be the one that reads it, and the others could answer only that none of
// them does, so none is asked, and the call is refused for the slot the values no longer fill, as
// a call that names that installation's account is.
func (app boundGitHubApp) withdrawnFor(name githubName) *accountRefusal {
	return &accountRefusal{http.StatusForbidden, codeNoValue, noSlotValue(pair{name: app.name, slot: app.withdrawn[0]}) + ", whose installation could be the one that reads " + name.spelled() + ", so no other installation is asked whose it is"}
}

// unreleasedAccount is the refusal of a call, 403 NO_VALUE_RELEASED, for a slot of app that the
// call's names decide with no lookup and that app's values no longer release: for a repository it
// names by id, an installation app withdrew (withdrawnFor), and for names that spell one account
// alone, that account's slot. It is nil where the names decide no such slot: where they need a
// lookup, mix accounts or are refused, or where the call names an event subscription by id. A
// refusal decided on a held body before the binding asks it, so the slot is decided before the
// rules, as for a call whose slot is known from the start.
func (s *Server) unreleasedAccount(r *http.Request, host string, graphql graphQLCall, app boundGitHubApp) *accountRefusal {
	if host == s.gitHubAPIHost {
		if _, byID := eventSubscriptionIDOf(r); byID {
			return nil
		}
	}
	names, refusal := namedAccounts(r, host, s.gitHubAPIHost, graphql)
	nodes := nodeIDNames(graphql)
	if refusal != nil || len(nodes) > maxNodeRepositories {
		return nil
	}
	names = append(names, nodes...)
	for _, name := range names {
		if name.repositoryID == 0 {
			continue
		}
		if len(app.withdrawn) == 0 {
			return nil
		}
		return app.withdrawnFor(name)
	}
	if len(names) == 0 {
		return nil
	}
	for _, name := range names[1:] {
		if name.account != names[0].account {
			return nil
		}
	}
	slot := requests.GitHubSlot(names[0].account)
	if _, held := app.slots[slot]; !held || slotReleased(app.value, slot) {
		return nil
	}
	return &accountRefusal{http.StatusForbidden, codeNoValue, noSlotValue(pair{name: app.name, slot: slot})}
}

// splitRepository reads text as OWNER/REPO: an owner and a repository, neither empty, and no
// other "/"; false for any other text.
func splitRepository(text string) (owner, repository string, ok bool) {
	owner, repository, ok = githubname.SplitEntry(text)
	return owner, repository, ok && owner != "" && repository != "" && !strings.Contains(repository, "/")
}

var githubRepositoryHeader = http.CanonicalHeaderKey(proxyrules.CipherRepositoryHeader)

// namedAccounts reads a request's repository header, path, GraphQL names and search
// qualifiers in that order. A malformed repository header is refused.
func namedAccounts(r *http.Request, host, apiHost string, graphql graphQLCall) ([]githubName, *accountRefusal) {
	var names githubNames
	// On create the parsed resource is the repository we will record, not a routing hint.
	if eventSubscriptionCreate(r, host, apiHost) {
		name, refusal := resourceURLName(r)
		if refusal != nil {
			return nil, refusal
		}
		names.add(name)
	}
	for _, value := range r.Header[githubRepositoryHeader] {
		owner, repository, ok := splitRepository(strings.TrimSpace(value))
		if !ok {
			return nil, &accountRefusal{http.StatusBadRequest, codeGitHubAccountUnnamed, "the " + githubRepositoryHeader + " header " + strconv.Quote(answer.Clip(value)) + " is no OWNER/REPO; " + accountUnnamed}
		}
		names.add(githubName{account: fold.ASCII(owner), repository: fold.ASCII(repository), source: sourceHeader})
	}
	if name, named := pathName(host, r.URL.Path); named {
		names.add(name)
	}
	for _, name := range graphQLNames(graphql) {
		names.add(name)
	}
	if host == apiHost && strings.HasPrefix(r.URL.Path, "/search/") {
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
func graphQLNames(graphql graphQLCall) []githubName {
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
func nodeIDNames(graphql graphQLCall) []githubName {
	var names githubNames
	visitGraphQLStrings(graphql.githubGraphQL, func(text string) bool {
		if id, holds := repositoryIDOfNodeID(text); holds {
			names.add(githubName{repositoryID: id, source: sourceNodeID})
		}
		return len(names.list) <= maxNodeRepositories
	})
	return names.list
}

// visitGraphQLStrings hands visit each string a GraphQL request holds, in the order every reader
// of them reads: each string of its variables, at any depth, maps in key order, and then each
// string literal of its document. It stops at the first visit that answers false, and visits
// nothing of a request it did not read.
func visitGraphQLStrings(graphql githubGraphQL, visit func(string) bool) {
	if !graphql.read {
		return
	}
	var walk func(any) bool
	walk = func(v any) bool {
		switch v := v.(type) {
		case string:
			return visit(v)
		case []any:
			for _, item := range v {
				if !walk(item) {
					return false
				}
			}
		case map[string]any:
			for _, key := range slices.Sorted(maps.Keys(v)) {
				if !walk(v[key]) {
					return false
				}
			}
		}
		return true
	}
	if !walk(graphql.variables) {
		return
	}
	for _, token := range graphql.tokens {
		if token.kind == 's' && !visit(token.text) {
			return
		}
	}
}

// repositoryIDOfNodeID reads the repository ID encoded in a GitHub node ID.
// A repository-scoped object has a MessagePack array [0, repository ID, object ID] after
// its type prefix. A repository itself has prefix R_ and array [0, repository ID].
// Other types carry no repository context. Only legacy IDs of type Repository supply a
// repository ID, even when the base64 and decimal numbers use their looser spellings.
func repositoryIDOfNodeID(id string) (int64, bool) {
	if repository, read := currentRepositoryIDOfNodeID(id); read {
		return repository, true
	}
	repository, _ := legacyNodeID(id)
	return repository, repository > 0
}

// currentRepositoryIDOfNodeID is the repository id a node id of today's form holds
// (repositoryIDOfNodeID), and false for any other text.
func currentRepositoryIDOfNodeID(id string) (int64, bool) {
	kind, packed, current := strings.Cut(id, "_")
	if !current || kind != "R" && !repositoryScopedNodeTypes[kind] {
		return 0, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(packed, "="))
	if err != nil || len(raw) == 0 {
		return 0, false
	}
	return repositoryIDInCurrentNode(kind, raw)
}

// repositoryIDInCurrentNode reads the repository from a non-empty decoded current node id
// whose type is repository-scoped.
func repositoryIDInCurrentNode(kind string, raw []byte) (int64, bool) {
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

// graphQLPunct reports whether tokens[i] is the punctuator text.
func graphQLPunct(tokens []graphQLToken, i int, text string) bool {
	return i < len(tokens) && tokens[i].kind == 'p' && tokens[i].text == text
}

// graphQLSkip is the index just past the list tokens[i] opens with open and closes with close,
// counting nested ones, or the end of tokens where it does not close.
func graphQLSkip(tokens []graphQLToken, i int, open, close string) int {
	for depth := 0; i < len(tokens); i++ {
		switch {
		case graphQLPunct(tokens, i, open):
			depth++
		case graphQLPunct(tokens, i, close):
			if depth--; depth == 0 {
				return i + 1
			}
		}
	}
	return i
}

// graphQLOperationTypes reads a document's tokens for the type of each operation it defines, in
// order: "query" for the shorthand { … } and for query, and "mutation" and "subscription". A
// fragment is no operation. Each definition's selection set is passed over whole, and so are its
// variables and directives' arguments, so a word inside them is never read as an operation.
func graphQLOperationTypes(tokens []graphQLToken) []string {
	var operations []string
	for i := 0; i < len(tokens); {
		keyword := tokens[i].kind == 'n' && (tokens[i].text == "query" || tokens[i].text == "mutation" || tokens[i].text == "subscription" || tokens[i].text == "fragment")
		switch {
		case !keyword && !graphQLPunct(tokens, i, "{"):
			i++
			continue
		case !keyword:
			operations = append(operations, "query")
		case tokens[i].text != "fragment":
			operations = append(operations, tokens[i].text)
		}
		for i < len(tokens) && !graphQLPunct(tokens, i, "{") {
			if graphQLPunct(tokens, i, "(") {
				i = graphQLSkip(tokens, i, "(", ")")
				continue
			}
			i++
		}
		i = graphQLSkip(tokens, i, "{", "}")
	}
	return operations
}

// graphQLOperationRefusal is why a request allow rows of an operation alone admitted
// (proxyrules.Operation) is refused, and "" where it is carried: its body must be a GraphQL
// request the broker reads (parseGitHubGraphQL) whose document is one operation, of that type. A
// row of the operation query admits a read alone, so a mutation, a second operation (GitHub runs
// the one operationName picks) and a subscription are each refused.
func graphQLOperationRefusal(graphql githubGraphQL, operation string) string {
	if !graphql.read {
		return "the broker reads no GraphQL request in its body, so it cannot tell its operation"
	}
	switch operations := graphQLOperationTypes(graphql.tokens); {
	case len(operations) != 1:
		return "its document holds " + strconv.Itoa(len(operations)) + " operations"
	case operations[0] != operation:
		return "its document holds a " + operations[0]
	}
	return ""
}

// legacyNodeID recognizes base64 of "<length>:<type><id>", not arbitrary text with a
// number before a colon. A type starts with an uppercase letter and may contain digits
// (ProjectV2). The byte length selects the whole type; only Repository names a repository.
func legacyNodeID(text string) (repository int64, node bool) {
	length, rest, found := bytes.Cut(legacyNodeIDText(text), []byte(":"))
	if !found {
		return 0, false
	}
	size, sized := rubyToI(string(length))
	if !sized || size <= 0 || size >= int64(len(rest)) {
		return 0, false
	}
	kind := rest[:size]
	if kind[0] < 'A' || kind[0] > 'Z' {
		return 0, false
	}
	for _, c := range kind[1:] {
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
			return 0, false
		}
	}
	id, read := rubyToI(string(rest[size:]))
	if !read || id <= 0 {
		return 0, false
	}
	if bytes.Equal(kind, []byte("Repository")) {
		return id, true
	}
	return 0, true
}

// legacyNodeIDText is text decoded as GitHub decodes a legacy node id, as Ruby's unpack("m")
// decodes (2026-12-21 probes of node(id:)): every byte outside standard base64's alphabet is
// dropped; a "=" where a group of four would hold its first or second character is dropped too,
// and one where it would hold its third or fourth ends the text; a last group of two or three is
// decoded to the whole bytes it holds. So an id written with dots or spaces, with a "=" before
// it or after its fourth or fifth character, with junk after its padding or with no padding is
// read as GitHub reads it.
func legacyNodeIDText(text string) []byte {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	var decoded []byte
	var group [4]byte
	held := 0
	for i := range len(text) {
		value := strings.IndexByte(alphabet, text[i])
		if value < 0 {
			if text[i] == '=' && held >= 2 {
				break
			}
			continue
		}
		group[held] = byte(value)
		if held++; held == 4 {
			if decoded == nil {
				first := group[0]<<2 | group[1]>>4
				if !(first >= '0' && first <= '9' || strings.IndexByte(" \t\n\v\f\r+-", first) >= 0) {
					return nil
				}
				decoded = make([]byte, 0, len(text)*3/4)
			}
			decoded = append(decoded, group[0]<<2|group[1]>>4, group[1]<<4|group[2]>>2, group[2]<<6|group[3])
			held = 0
		}
	}
	switch held {
	case 2:
		decoded = append(decoded, group[0]<<2|group[1]>>4)
	case 3:
		decoded = append(decoded, group[0]<<2|group[1]>>4, group[1]<<4|group[2]>>2)
	}
	return decoded
}

// rubyToI reads the base-ten prefix of a legacy node id's length or id as Ruby's String#to_i
// does, including 0d or 0D after an optional sign. It rejects values outside int64.
func rubyToI(s string) (n int64, read bool) {
	i := 0
	for i < len(s) && strings.IndexByte(" \t\n\v\f\r", s[i]) >= 0 {
		i++
	}
	negative := i < len(s) && s[i] == '-'
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		i++
	}
	if len(s)-i >= 2 && s[i] == '0' && (s[i+1] == 'd' || s[i+1] == 'D') {
		i += 2
	}
	for ; i < len(s); i++ {
		if s[i] == '_' && read && i+1 < len(s) && '0' <= s[i+1] && s[i+1] <= '9' {
			continue
		}
		if s[i] < '0' || s[i] > '9' {
			break
		}
		if n > (math.MaxInt64-int64(s[i]-'0'))/10 {
			return 0, false
		}
		n, read = n*10+int64(s[i]-'0'), true
	}
	if negative {
		n = -n
	}
	return n, read
}
