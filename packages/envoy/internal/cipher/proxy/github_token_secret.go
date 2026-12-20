// packages/envoy/internal/cipher/proxy/github_token_secret.go
// What the chooser holds a stored token secret to (a routed name whose value is one token, such
// as a person's token of public upstream repositories): its token reaches everything its account
// reaches, where an installation's token reaches its installation alone and GitHub refuses it
// anywhere else, so a stored token's serves is the whole of what it may be sent for, and every
// call the chooser hands one is held to it (storedTokenRefusal) before its token is swapped in.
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
	storedTokenScope   = "is a stored token, which the broker sends only on a call whose path names a repository it serves, /repos/OWNER/REPO/… or git's /OWNER/REPO on github.com"
	storedGraphQLScope = "is a stored token, which the broker sends on a GraphQL call only where it can hold the call to what the token serves"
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
// refused, 403 GITHUB_REPOSITORY_NOT_SERVED, and nil where it is carried. A REST call is carried
// only where its path names a repository - /repos/OWNER/REPO/…, or git's /OWNER/REPO on github.com
// - which the chooser has held to the secret's serves: a Cipher-Repository header names the
// repository a call is for, but not what a path of no repository reaches, so an account's routes,
// the authenticated user's, search, notifications, a repository by id and Event Streams are each
// refused. A GraphQL call is held to graphQLStoredTokenRefusal.
func storedTokenRefusal(r *http.Request, apiHost string, graphql githubGraphQL, names []githubName, secret string) *accountRefusal {
	host := fold.ASCII(hostHeaderOf(r.Host))
	if host == apiHost && r.Method == http.MethodPost && r.URL.Path == "/graphql" {
		if why := graphQLStoredTokenRefusal(graphql, names); why != "" {
			return &accountRefusal{http.StatusForbidden, codeGitHubRepositoryNotServed, secret + " " + storedGraphQLScope + "; " + why}
		}
		return nil
	}
	if name, named := pathName(host, r.URL.Path); !named || name.repository == "" {
		return &accountRefusal{http.StatusForbidden, codeGitHubRepositoryNotServed, secret + " " + storedTokenScope + "; this call's path names none"}
	}
	return nil
}

// graphQLStoredTokenRefusal is why a GraphQL call is not carried under a stored token, and ""
// where it is: the document is one operation the broker read; it names at least one repository, by
// name, by node id or by a search's repo: qualifier, and names no account alone (the chooser has
// held each repository to the secret's serves); every node id it holds is one whose repository the
// broker reads (repositoryIDOfNodeID); and its top selects none of resource, viewer and nodes,
// which reach whatever the token reaches, no search but one of repositories, and no fragment,
// whose fields the broker does not read there.
func graphQLStoredTokenRefusal(graphql githubGraphQL, names []githubName) string {
	if !graphql.read {
		return "its body is no GraphQL request the broker reads"
	}
	named := false
	for _, name := range names {
		switch {
		case name.source == sourceHeader:
		case name.repository == "":
			return "it names the account " + name.account + " alone"
		default:
			named = true
		}
	}
	if !named {
		return "its document names no repository, by name or by node id"
	}
	operations, fields, spread := graphQLTopSelections(graphql.tokens)
	if operations != 1 {
		return "it holds " + strconv.Itoa(operations) + " operations, and the broker reads a call of one"
	}
	if spread {
		return "it selects a fragment at its top, which the broker does not read there"
	}
	for _, field := range fields {
		switch field.name {
		case "resource", "viewer", "nodes":
			return "it selects " + field.name + ", which reaches past the repositories it names"
		case "search":
			query := graphQLArgumentText(field.arguments["query"], graphql.variables)
			searched := searchNames(query)
			if len(searched) == 0 || slices.ContainsFunc(searched, func(name githubName) bool { return name.repository == "" }) {
				return "it searches past a repository: a search goes under it only where each of its qualifiers is repo:OWNER/REPO"
			}
		}
	}
	if id, unread := unreadNodeID(graphql); unread {
		return "it holds the node id " + strconv.Quote(id) + ", whose repository the broker does not read"
	}
	return ""
}

// graphQLTopField is one field an operation selects at its top: its name, not its alias, and its
// arguments as graphQLArguments writes them ("\"" and a string literal, "$" and a variable).
type graphQLTopField struct {
	name      string
	arguments map[string]string
}

// graphQLTopSelections reads a document's tokens for how many operations it defines, the fields
// its last operation selects at its top, and whether that top holds a fragment, spread or inline.
// A fragment definition is passed over whole, and so is every selection set below the top.
func graphQLTopSelections(tokens []graphQLToken) (operations int, fields []graphQLTopField, spread bool) {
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
	for i := 0; i < len(tokens); {
		operation := punct(i, "{") || (tokens[i].kind == 'n' && (tokens[i].text == "query" || tokens[i].text == "mutation" || tokens[i].text == "subscription"))
		if !operation && !(tokens[i].kind == 'n' && tokens[i].text == "fragment") {
			i++
			continue
		}
		for i < len(tokens) && !punct(i, "{") {
			if punct(i, "(") {
				i = skip(i, "(", ")")
				continue
			}
			i++
		}
		if !operation {
			i = skip(i, "{", "}")
			continue
		}
		operations++
		fields, spread = nil, false
		for i++; i < len(tokens) && !punct(i, "}"); {
			switch {
			case tokens[i].kind == 'o' && tokens[i].text == "...":
				spread = true
				for i++; i < len(tokens) && !punct(i, "{") && !punct(i, "}") && !(tokens[i].kind == 'o' && tokens[i].text == "..."); i++ {
				}
				if punct(i, "{") {
					i = skip(i, "{", "}")
				}
			case tokens[i].kind == 'n':
				field := graphQLTopField{name: tokens[i].text}
				if i++; punct(i, ":") && i+1 < len(tokens) && tokens[i+1].kind == 'n' {
					field.name, i = tokens[i+1].text, i+2
				}
				if punct(i, "(") {
					end := skip(i, "(", ")")
					if lists := graphQLArguments(tokens[i:end]); len(lists) > 0 {
						field.arguments = lists[0]
					}
					i = end
				}
				for punct(i, "@") {
					if i += 2; punct(i, "(") {
						i = skip(i, "(", ")")
					}
				}
				if punct(i, "{") {
					i = skip(i, "{", "}")
				}
				fields = append(fields, field)
			default:
				i++
			}
		}
		i++
	}
	return operations, fields, spread
}

// graphQLArgumentText is the text an argument graphQLArguments wrote holds: a string literal's, or
// the string a variable of variables holds; "" for any other.
func graphQLArgumentText(argument string, variables map[string]any) string {
	switch {
	case strings.HasPrefix(argument, `"`):
		return argument[1:]
	case strings.HasPrefix(argument, "$"):
		text, _ := variables[argument[1:]].(string)
		return text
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
