// packages/envoy/internal/cipher/proxy/github_token_secret.go
// What the chooser holds a stored token secret to (a routed name whose value is one token, such
// as a person's token of public upstream repositories): its token reaches everything its account
// reaches, where an installation's token reaches its installation alone and GitHub refuses it
// anywhere else. Writes are the boundary, reads are not: a read goes under the token as the
// chooser routed it (by the header or a repository the call names) and may read whatever the
// token can read, while a write is sent as the token's owner, so every write the chooser hands a
// stored token is held to a repository it serves (storedTokenRefusal) before its token is swapped
// in.
package proxy

import (
	"encoding/base64"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/fold"
)

// storedTokenScope and storedGraphQLScope are what a stored token secret's refusal says the
// broker sends it for, before the part of the call it refused.
const (
	storedTokenScope   = "is a stored token, which the broker sends on a write (a method but GET and HEAD) only where its path names a repository it serves, /repos/OWNER/REPO/… or git's /OWNER/REPO on github.com"
	storedGraphQLScope = "is a stored token, which the broker sends on a GraphQL mutation only where the document is that one operation and every repository and node id its input names is one the broker holds to what the token serves"
)

// holdToStoredToken is picked where its secret is an App's, or a stored token's whose rule the
// call keeps (storedTokenRefusal), and the refusal where it does not.
func (s *Server) holdToStoredToken(r *http.Request, graphql githubGraphQL, names []githubName, picked githubAccount, routed []routedSecret) (githubAccount, *accountRefusal) {
	for _, secret := range routed {
		if secret.Name != picked.Secret || secret.App {
			continue
		}
		if refusal := storedTokenRefusal(r, s.gitHubAPIHost, graphql, names, secret.Name); refusal != nil {
			return githubAccount{}, refusal
		}
	}
	return picked, nil
}

// storedTokenRefusal is why a call the chooser handed the stored token secret named secret is
// refused, 403 GITHUB_REPOSITORY_NOT_SERVED, and nil where it is carried. A GET or HEAD is a read
// and is carried. Any other REST call is a write, carried only where its path names a repository
// - /repos/OWNER/REPO/…, or git's /OWNER/REPO on github.com - which the chooser has held to the
// secret's serves: a Cipher-Repository header names the repository a call is for, but not what a
// write to a path of no repository changes, so a write named by the header alone, to an account's
// route (/user/…, /orgs/OWNER/…, /users/OWNER/…), to a repository by id or to Event Streams is
// refused. A GraphQL call is held to graphQLStoredTokenRefusal.
func storedTokenRefusal(r *http.Request, apiHost string, graphql githubGraphQL, names []githubName, secret string) *accountRefusal {
	host := fold.ASCII(hostHeaderOf(r.Host))
	if host == apiHost && r.Method == http.MethodPost && r.URL.Path == "/graphql" {
		if why := graphQLStoredTokenRefusal(graphql, names); why != "" {
			return &accountRefusal{http.StatusForbidden, codeGitHubRepositoryNotServed, secret + " " + storedGraphQLScope + "; " + why}
		}
		return nil
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return nil
	}
	if name, named := pathName(host, r.URL.Path); !named || name.repository == "" {
		return &accountRefusal{http.StatusForbidden, codeGitHubRepositoryNotServed, secret + " " + storedTokenScope + "; this " + r.Method + "'s path names none"}
	}
	return nil
}

// graphQLStoredTokenRefusal is why a GraphQL call is not carried under a stored token, and ""
// where it is. A document of no mutation is a read and is carried. One that holds a mutation is a
// write, carried only where it is that one operation (GitHub runs the one operationName picks, so
// a second could be the write the broker did not read); where it names a repository other than by
// the header, by a name or a node id the chooser has held to the secret's serves; and where every
// node id it holds is one whose repository the broker reads (repositoryIDOfNodeID), since a
// project's, a user's, an organization's or a team's id reaches what it names under the token. A
// body the broker does not read is refused, since it cannot tell a read of it from a write.
func graphQLStoredTokenRefusal(graphql githubGraphQL, names []githubName) string {
	if !graphql.read {
		return "its body is no GraphQL request the broker reads, so the broker cannot tell whether it writes"
	}
	operations := graphQLOperationTypes(graphql.tokens)
	if !slices.Contains(operations, "mutation") {
		return ""
	}
	if len(operations) != 1 {
		return "it holds a mutation among " + strconv.Itoa(len(operations)) + " operations, and the broker sends a write only as the one operation of its document"
	}
	if !slices.ContainsFunc(names, func(name githubName) bool { return name.source != sourceHeader && name.repository != "" }) {
		return "its mutation names no repository but by the Cipher-Repository header"
	}
	if id, unread := unreadNodeID(graphql); unread {
		return "it holds the node id " + strconv.Quote(id) + ", whose repository the broker does not read"
	}
	return ""
}

// graphQLOperationTypes reads a document's tokens for the type of each operation it defines, in
// order: "query" for the shorthand { … } and for query, and "mutation" and "subscription". A
// fragment is no operation. Each definition's selection set is passed over whole, and so are its
// variables and directives' arguments, so a word inside them is never read as an operation.
func graphQLOperationTypes(tokens []graphQLToken) []string {
	punct := func(i int, text string) bool {
		return i < len(tokens) && tokens[i].kind == 'p' && tokens[i].text == text
	}
	// skip is the index just past the list tokens[i] opens and closes, counting nested ones.
	skip := func(i int, open, close string) int {
		for depth := 0; i < len(tokens); i++ {
			switch {
			case punct(i, open):
				depth++
			case punct(i, close):
				if depth--; depth == 0 {
					return i + 1
				}
			}
		}
		return i
	}
	var operations []string
	for i := 0; i < len(tokens); {
		keyword := tokens[i].kind == 'n' && (tokens[i].text == "query" || tokens[i].text == "mutation" || tokens[i].text == "subscription" || tokens[i].text == "fragment")
		switch {
		case !keyword && !punct(i, "{"):
			i++
			continue
		case !keyword:
			operations = append(operations, "query")
		case tokens[i].text != "fragment":
			operations = append(operations, tokens[i].text)
		}
		for i < len(tokens) && !punct(i, "{") {
			if punct(i, "(") {
				i = skip(i, "(", ")")
				continue
			}
			i++
		}
		i = skip(i, "{", "}")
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

// unreadNodeID is the first string of the request, in its variables at any depth or its
// document's string literals, that is a GitHub node id (nodeIDForm) whose repository the broker
// does not read (repositoryIDOfNodeID): a project's, a team's, a user's, an organization's, one of
// the legacy form but a repository's. Such an id reaches whatever it names under a stored token.
func unreadNodeID(graphql githubGraphQL) (string, bool) {
	var texts []string
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			texts = append(texts, v)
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
	walk(graphql.variables)
	for _, token := range graphql.tokens {
		if token.kind == 's' {
			texts = append(texts, token.text)
		}
	}
	for _, text := range texts {
		if _, read := repositoryIDOfNodeID(text); nodeIDForm(text) && !read {
			return text, true
		}
	}
	return "", false
}

// currentNodeID and legacyNodeID are the two forms of a GitHub node id: a type of capital letters,
// "_" and URL-safe base64, and the legacy standard base64 of "<length>:<Type><id>".
var (
	currentNodeID = regexp.MustCompile(`^[A-Z][A-Z0-9]*_[A-Za-z0-9_-]+$`)
	legacyNodeID  = regexp.MustCompile(`^\d{2,3}:[A-Z][A-Za-z]*\d+$`)
)

// nodeIDForm reports whether text is a GitHub node id of either form: one of today's whose packed
// part is a MessagePack array, or a legacy one.
func nodeIDForm(text string) bool {
	if currentNodeID.MatchString(text) {
		_, packed, _ := strings.Cut(text, "_")
		raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(packed, "="))
		return err == nil && len(raw) > 0 && raw[0]&0xf0 == 0x90
	}
	legacy, err := base64.StdEncoding.DecodeString(text)
	return err == nil && legacyNodeID.Match(legacy)
}
