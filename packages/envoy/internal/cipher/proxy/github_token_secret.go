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
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/fold"
)

// The scope explains what the broker sends under the token, after the specific reason for refusal.
const (
	storedTokenScope   = "is a stored token, which the broker sends on a write (a method but GET and HEAD) only where its path names a repository it serves, /repos/OWNER/REPO/… or git's /OWNER/REPO on github.com, its body names no account (organization, owner or new_owner) whose every repository it does not serve, and a fork or generated repository whose body names none lands in an account it serves whole"
	storedGraphQLScope = "is a stored token, which the broker sends on a GraphQL mutation only where the document is that one operation, each of its root fields is a mutation of one repository's object (the repository, an issue, a pull request, or a comment or review of one) named by a node id, and GitHub, asked under the token, reads each such id, every other node id its input holds and a branch update's head repository inside what it serves"
)

// storedTokenMutations is the one list of GraphQL mutations a stored token is sent on, each with
// the inputs that name its target, the one object it writes, by node id: gh's writes of an issue,
// a pull request, a comment or review of one, and a label on one (the write classes of the keyed
// writes), each of one repository's object. A mutation not on it - one of the token's owner
// (changeUserStatus), of an account (createRepository), of a project, or of a branch named by
// OWNER/REPO (createCommitOnBranch) - is refused, since GitHub would run it as the token's owner
// wherever it reaches.
var storedTokenMutations = map[string][]string{
	"addComment":                    {"subjectId"},
	"addPullRequestReview":          {"pullRequestId"},
	"addPullRequestReviewComment":   {"pullRequestId", "pullRequestReviewId"},
	"addPullRequestReviewThread":    {"pullRequestId", "pullRequestReviewId"},
	"createIssue":                   {"repositoryId"},
	"createPullRequest":             {"repositoryId"},
	"updateIssue":                   {"id"},
	"updatePullRequest":             {"pullRequestId"},
	"closeIssue":                    {"issueId"},
	"reopenIssue":                   {"issueId"},
	"closePullRequest":              {"pullRequestId"},
	"reopenPullRequest":             {"pullRequestId"},
	"mergePullRequest":              {"pullRequestId"},
	"markPullRequestReadyForReview": {"pullRequestId"},
	"convertPullRequestToDraft":     {"pullRequestId"},
	"addLabelsToLabelable":          {"labelableId"},
	"removeLabelsFromLabelable":     {"labelableId"},
	"enablePullRequestAutoMerge":    {"pullRequestId"},
	"disablePullRequestAutoMerge":   {"pullRequestId"},
	"enqueuePullRequest":            {"pullRequestId"},
	"dequeuePullRequest":            {"id"},
	"updatePullRequestBranch":       {"pullRequestId"},
	"updateIssueComment":            {"id"},
	"requestReviews":                {"pullRequestId"},
}

// storedTargetTypes are the types GitHub may read a stored token mutation's target as
// (nodes(ids:)'s __typename): each is one repository's object, or the repository itself.
var storedTargetTypes = map[string]bool{"Repository": true, "Issue": true, "PullRequest": true, "IssueComment": true, "PullRequestReview": true}

// bodyAccountFields are the fields of a REST write's JSON body that name an account the write makes
// something in: a fork's organization, a generated repository's owner, a transfer's new_owner.
var bodyAccountFields = []string{"organization", "owner", "new_owner"}

// storedWrite is what a stored token's write is held to beyond its own text, which only GitHub can
// say (storedLandingRefusal): the node ids of a mutation's targets, the other node ids its input
// holds (or a REST body's sub_issue_id, as the issue's legacy node id), the targets whose write
// lands in the pull request's head repository (updatePullRequestBranch), the pull request a REST
// branch update names (whose head repository it writes), and whether the write lands in the token
// owner's own account (a fork or a generated repository whose body names no account).
type storedWrite struct {
	targets, others, heads []string
	pull                   *githubPull
	ownAccount             bool
}

// githubPull is one pull request by its repository and number, as a REST path names it.
type githubPull struct {
	owner, name string
	number      int64
}

// asks reports whether the write needs GitHub's reading before it goes out.
func (w storedWrite) asks() bool {
	return len(w.targets) > 0 || len(w.others) > 0 || w.pull != nil || w.ownAccount
}

// holdToStoredToken is picked where its secret is an App's, or a stored token's whose rule the
// call keeps (storedTokenRefusal, and for a write GitHub must place storedLandingRefusal, which
// asks GitHub under the token through owners), and the refusal where it does not.
func (s *Server) holdToStoredToken(ctx context.Context, r *http.Request, graphql githubGraphQL, picked githubAccount, routed []routedSecret, owners repositoryOwners) (githubAccount, *accountRefusal) {
	for _, secret := range routed {
		if secret.Name != picked.Secret || secret.App {
			continue
		}
		write, refusal := storedTokenRefusal(r, s.gitHubAPIHost, graphql, secret)
		if refusal == nil && write.asks() {
			refusal = storedLandingRefusal(ctx, owners, secret, write)
		}
		if refusal != nil {
			return githubAccount{}, refusal
		}
	}
	return picked, nil
}

// storedTokenRefusal is why a call the chooser handed the stored token secret is refused, 403
// GITHUB_REPOSITORY_NOT_SERVED, and nil where it is carried, with what of the write GitHub is to be
// asked about (storedWrite). A GET or HEAD is a read and is carried. Any other REST call is a
// write, carried only where its path names a repository - /repos/OWNER/REPO/…, or git's
// /OWNER/REPO on github.com - which the chooser has held to the secret's serves: a
// Cipher-Repository header names the repository a call is for, but not what a write to a path of
// no repository changes, so a write named by the header alone, to an account's route (/user/…,
// /orgs/OWNER/…, /users/OWNER/…), to a repository by id or to Event Streams is refused. A write on
// GitHub's API host is held to its path's form and its JSON body too (restWriteLanding). A GraphQL
// call is held to graphQLStoredTokenRefusal.
func storedTokenRefusal(r *http.Request, apiHost string, graphql githubGraphQL, secret routedSecret) (storedWrite, *accountRefusal) {
	host := fold.ASCII(hostHeaderOf(r.Host))
	if host == apiHost && r.Method == http.MethodPost && r.URL.Path == "/graphql" {
		why, write := graphQLStoredTokenRefusal(graphql)
		if why != "" {
			return storedWrite{}, storedRefusal(secret, storedGraphQLScope, why)
		}
		return write, nil
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return storedWrite{}, nil
	}
	if name, named := pathName(host, r.URL.Path); !named || name.repository == "" {
		return storedWrite{}, storedRefusal(secret, storedTokenScope, "this "+r.Method+"'s path names none")
	}
	if host != apiHost {
		return storedWrite{}, nil
	}
	why, write := restWriteLanding(r, secret)
	if why != "" {
		return storedWrite{}, storedRefusal(secret, storedTokenScope, why)
	}
	return write, nil
}

// storedRefusal is the 403 GITHUB_REPOSITORY_NOT_SERVED of a call the stored token secret's rule
// refuses: the secret, what the broker sends it for (scope), and why.
func storedRefusal(secret routedSecret, scope, why string) *accountRefusal {
	return &accountRefusal{http.StatusForbidden, codeGitHubRepositoryNotServed, why + "; " + secret.Name + " " + scope}
}

// restWriteLanding is why a REST write on GitHub's API host is refused for its path and body, and
// "" where it is not, with where else it lands, which GitHub is to say (storedLandingRefusal). The
// path is read as GitHub routes it, segment by segment, each unescaped on its own, so an encoded
// slash stays inside its segment (pulls/2%2Fx/update-branch is a branch update of "2/x", which
// GitHub reads as pull request 2); a segment that does not unescape is refused. Each is then
// folded, so a fork or a generated repository in another letter case is checked too; GitHub
// answers such a path (/Forks) 404, so the fold only adds refusals. The body is read once and put
// back for the call (readBoundedBody):
//   - a body the broker cannot read whole (past maxGraphQLBody) could name anything, and is refused;
//   - so is a body that is no JSON object the broker reads: GitHub's parser takes what Go's does
//     not (a /* */ comment), so such a body could name an account the broker never reads;
//   - a JSON body that names an account in one of bodyAccountFields makes something in that
//     account, so the account must be one the secret serves whole (an "OWNER/*" entry);
//   - a fork (POST /repos/OWNER/REPO/forks) or a generated repository (…/generate) whose body names
//     no such account, or that has no body, lands in the token owner's own account;
//   - a branch update (PUT /repos/OWNER/REPO/pulls/N/update-branch) writes the pull request's head
//     repository, as updatePullRequestBranch does. GitHub reads N by its leading digits (pulls/2abc
//     is pull request 2), so an N that is not digits alone, or is past GraphQL's Int, which the
//     broker's read cannot ask about, is refused;
//   - the sub-issue routes (/repos/OWNER/REPO/issues/N/sub_issues, …/sub_issue and
//     …/sub_issues/priority) write the issue the body's sub_issue_id names, which may be in another
//     repository: GitHub is asked about it by its legacy node id (the base64 of "05:Issue<id>",
//     which GitHub resolves), and a sub_issue_id that is no positive number is refused, as is a
//     replace_parent, which moves the sub-issue from a parent the broker does not read.
func restWriteLanding(r *http.Request, secret routedSecret) (string, storedWrite) {
	var write storedWrite
	escaped := strings.Split(strings.Trim(r.URL.EscapedPath(), "/"), "/")
	parts := make([]string, len(escaped))
	for i, segment := range escaped {
		unescaped, err := url.PathUnescape(segment)
		if err != nil {
			return "its path's segment " + strconv.Quote(segment) + " is no path the broker reads, so the broker cannot tell where it writes", storedWrite{}
		}
		parts[i] = fold.ASCII(unescaped)
	}
	repos := len(parts) >= 4 && parts[0] == "repos"
	write.ownAccount = repos && len(parts) == 4 && (parts[3] == "forks" || parts[3] == "generate")
	if repos && len(parts) == 6 && parts[3] == "pulls" && parts[5] == "update-branch" {
		number, err := strconv.ParseUint(parts[4], 10, 31)
		if err != nil || number == 0 {
			return "its path's pull request number " + strconv.Quote(parts[4]) + " is no number the broker reads, so the broker cannot tell which pull request's head it writes", storedWrite{}
		}
		write.pull = &githubPull{owner: parts[1], name: parts[2], number: int64(number)}
	}
	subIssue := repos && parts[3] == "issues" && (len(parts) == 6 && (parts[5] == "sub_issues" || parts[5] == "sub_issue") ||
		len(parts) == 7 && parts[5] == "sub_issues" && parts[6] == "priority")
	var fields map[string]json.RawMessage
	if r.Body != nil && r.Body != http.NoBody {
		body, whole := readBoundedBody(r)
		if !whole {
			return "its body is larger than the broker reads (1 MiB), so the broker cannot tell what it names", storedWrite{}
		}
		if len(body) > 0 && json.Unmarshal(body, &fields) != nil {
			return "its body is no JSON object the broker reads, so the broker cannot tell what it names", storedWrite{}
		}
	}
	for _, key := range bodyAccountFields {
		var account string
		if json.Unmarshal(fields[key], &account) != nil || account == "" {
			continue
		}
		if !covers(secret.Serves, githubName{account: fold.ASCII(account)}) {
			return "its body's " + key + " names " + account + ", an account it does not serve whole", storedWrite{}
		}
		write.ownAccount = false
	}
	if subIssue {
		var issue int64
		if json.Unmarshal(fields["sub_issue_id"], &issue) != nil || issue <= 0 {
			return "its body's sub_issue_id is no issue id the broker reads, so the broker cannot tell which issue it writes", storedWrite{}
		}
		var replace bool
		if raw, named := fields["replace_parent"]; named && (json.Unmarshal(raw, &replace) != nil || replace) {
			return "its body's replace_parent moves the sub-issue from its current parent, which the broker does not read", storedWrite{}
		}
		write.others = append(write.others, base64.StdEncoding.EncodeToString([]byte("05:Issue"+strconv.FormatInt(issue, 10))))
	}
	return "", write
}

// graphQLStoredTokenRefusal is why a GraphQL call is not carried under a stored token, and ""
// where it is, with what of its mutation GitHub is to be asked about. A document of no mutation is
// a read and is carried. One that holds a mutation is a write, carried only where it is that one
// operation (GitHub runs the one operationName picks, so a second could be the write the broker
// did not read); where each of its root fields is on storedTokenMutations, its targets named by
// node id (graphQLMutationTargets); and where every node id it holds is one whose repository the
// broker reads (repositoryIDOfNodeID), since a project's, a user's, an organization's or a team's
// id reaches what it names under the token. A body the broker does not read is refused, since it
// cannot tell a read of it from a write. Its targets and every other node id it holds, at most
// maxNodeRepositories, are then asked of GitHub (storedLandingRefusal), since GitHub reads a node
// id by the object it names, not the repository id written in it, and a write's input may place
// what it makes by an id beside its target (a parent issue, a label, a milestone); so what the
// header or any other name says of the repository does not decide a write.
func graphQLStoredTokenRefusal(graphql githubGraphQL) (string, storedWrite) {
	if !graphql.read {
		return "its body is no GraphQL request the broker reads, so the broker cannot tell whether it writes", storedWrite{}
	}
	operations := graphQLOperationTypes(graphql.tokens)
	if !slices.Contains(operations, "mutation") {
		return "", storedWrite{}
	}
	if len(operations) != 1 {
		return "it holds a mutation among " + strconv.Itoa(len(operations)) + " operations, and the broker sends a write only as the one operation of its document", storedWrite{}
	}
	targets, heads, why := graphQLMutationTargets(graphql)
	if why != "" {
		return why, storedWrite{}
	}
	write := storedWrite{targets: targets, heads: heads}
	unread := false
	visitGraphQLStrings(graphql, func(text string) bool {
		node, repository := storedNodeID(text)
		if node && repository == 0 {
			unread = true
			return false
		}
		if node && len(write.targets)+len(write.others) <= maxNodeRepositories &&
			!slices.Contains(write.targets, text) && !slices.Contains(write.others, text) {
			write.others = append(write.others, text)
		}
		return true
	})
	if unread {
		return "its GraphQL input contains a node id whose repository the broker does not read", storedWrite{}
	}
	if len(write.targets)+len(write.others) > maxNodeRepositories {
		return "its mutation holds more than " + strconv.Itoa(maxNodeRepositories) + " node ids, more than the broker asks GitHub about for one call", storedWrite{}
	}
	return "", write
}

// graphQLMutationTargets is the node ids of the targets of a document's mutation, each root field's
// in order, those of them whose write lands in the pull request's head repository
// (updatePullRequestBranch's), and "" where each root field is one of storedTokenMutations and
// names its target by node id (mutationTargets); else why it is not: a root field not on the
// list, under its alias or none, is named; a fragment at the root, spread or inline, is refused,
// since its fields are root fields the broker would not read; and so is a mutation of no root
// field. A root field's directives and selection set are passed over.
func graphQLMutationTargets(graphql githubGraphQL) (targets, heads []string, why string) {
	tokens := graphql.tokens
	open := -1
	for i := 0; i < len(tokens) && open < 0; {
		keyword := tokens[i].kind == 'n' && (tokens[i].text == "query" || tokens[i].text == "mutation" || tokens[i].text == "subscription" || tokens[i].text == "fragment")
		if !keyword && !graphQLPunct(tokens, i, "{") {
			i++
			continue
		}
		mutation := keyword && tokens[i].text == "mutation"
		for i < len(tokens) && !graphQLPunct(tokens, i, "{") {
			if graphQLPunct(tokens, i, "(") {
				i = graphQLSkip(tokens, i, "(", ")")
				continue
			}
			i++
		}
		if mutation {
			open = i
			break
		}
		i = graphQLSkip(tokens, i, "{", "}")
	}
	fields := 0
	for i := open + 1; open >= 0 && i < len(tokens) && !graphQLPunct(tokens, i, "}"); {
		switch token := tokens[i]; {
		case token.kind == 'o' && strings.HasPrefix(token.text, "..."):
			return nil, nil, "its mutation's root holds a fragment, whose fields the broker does not read as root fields"
		case token.kind != 'n':
			return nil, nil, "its mutation's root holds a value the broker does not read as a field"
		}
		field := tokens[i].text
		i++
		if graphQLPunct(tokens, i, ":") && i+1 < len(tokens) && tokens[i+1].kind == 'n' {
			field = tokens[i+1].text
			i += 2
		}
		inputs, listed := storedTokenMutations[field]
		if !listed {
			return nil, nil, "its root field " + field + " is no mutation of one repository's object the broker sends a stored token on"
		}
		var arguments []graphQLToken
		if graphQLPunct(tokens, i, "(") {
			end := graphQLSkip(tokens, i, "(", ")")
			arguments = tokens[i+1 : max(end-1, i+1)]
			i = end
		}
		named := mutationTargets(arguments, inputs, graphql.variables)
		if len(named) == 0 {
			return nil, nil, "its root field " + field + " names its target by no node id the broker reads (" + strings.Join(inputs, " or ") + ")"
		}
		targets = append(targets, named...)
		if field == "updatePullRequestBranch" {
			heads = append(heads, named...)
		}
		fields++
		for graphQLPunct(tokens, i, "@") {
			if i += 2; graphQLPunct(tokens, i, "(") {
				i = graphQLSkip(tokens, i, "(", ")")
			}
		}
		if graphQLPunct(tokens, i, "{") {
			i = graphQLSkip(tokens, i, "{", "}")
		}
	}
	if fields == 0 {
		return nil, nil, "its mutation holds no root field the broker reads"
	}
	return targets, heads, ""
}

// mutationTargets is the node ids a root field's arguments name its target by: the string each of
// inputs holds in its input argument, written as an object literal ({subjectId: …}) whose field is
// a string literal or a variable, or as a variable whose value is that object ($input, as gh writes
// it).
func mutationTargets(arguments []graphQLToken, inputs []string, variables map[string]any) []string {
	variable := func(j int) (any, bool) {
		if graphQLPunct(arguments, j, "$") && j+1 < len(arguments) && arguments[j+1].kind == 'n' {
			value, held := variables[arguments[j+1].text]
			return value, held
		}
		return nil, false
	}
	var targets []string
	for j, depth := 0, 0; j < len(arguments); j++ {
		token := arguments[j]
		switch {
		case token.kind == 'p' && strings.Contains("{[(", token.text):
			depth++
			continue
		case token.kind == 'p' && strings.Contains("}])", token.text):
			depth--
			continue
		case depth != 0 || token.kind != 'n' || token.text != "input" || !graphQLPunct(arguments, j+1, ":"):
			continue
		}
		if value, held := variable(j + 2); held {
			object, _ := value.(map[string]any)
			for _, key := range inputs {
				if id, named := object[key].(string); named && id != "" {
					targets = append(targets, id)
				}
			}
			return targets
		}
		if !graphQLPunct(arguments, j+2, "{") {
			return nil
		}
		for k, inner := j+3, 1; k < len(arguments) && inner > 0; k++ {
			switch key := arguments[k]; {
			case key.kind == 'p' && strings.Contains("{[(", key.text):
				inner++
			case key.kind == 'p' && strings.Contains("}])", key.text):
				inner--
			case inner == 1 && key.kind == 'n' && slices.Contains(inputs, key.text) && graphQLPunct(arguments, k+1, ":"):
				if k+2 < len(arguments) && arguments[k+2].kind == 's' {
					targets = append(targets, arguments[k+2].text)
				} else if value, held := variable(k + 2); held {
					if id, named := value.(string); named && id != "" {
						targets = append(targets, id)
					}
				}
			}
		}
		return targets
	}
	return nil
}

// storedLandingRefusal is why a stored token's write is refused for where GitHub would land it,
// and nil where each place is inside the secret's serves, as GitHub reads it under the token in one
// read (owners.RepositoriesOfNodes): GitHub reads a node id by the object it names and ignores the
// repository id written in it, which the chooser read. A target GitHub shows the token no node
// for, or reads as a type no mutation of storedTokenMutations targets, or as an object of a
// repository the secret does not serve, is refused; so is a branch update (updatePullRequestBranch,
// or REST's update-branch of a pull request named by number) whose pull request's head repository
// it does not serve, or that GitHub shows none of; any other node id the input holds (a parent
// issue, a label, a milestone, a REST sub_issue_id) that GitHub shows the token none of, or reads
// in a repository the secret does not serve; and a write that lands in the token owner's own
// account where the secret does not serve that account whole. Each is 403
// GITHUB_REPOSITORY_NOT_SERVED naming it; a read GitHub did not answer is 502
// UPSTREAM_UNREACHABLE.
func storedLandingRefusal(ctx context.Context, owners repositoryOwners, secret routedSecret, write storedWrite) *accountRefusal {
	if owners == nil {
		return &accountRefusal{http.StatusBadGateway, codeUpstream, "the broker cannot ask GitHub where this write lands"}
	}
	read, err := owners.RepositoriesOfNodes(ctx, secret, append(slices.Clone(write.targets), write.others...), write.pull)
	if err != nil {
		return &accountRefusal{http.StatusBadGateway, codeUpstream, "GitHub did not say where this write lands: " + err.Error()}
	}
	scope := storedTokenScope
	if len(write.targets) > 0 {
		scope = storedGraphQLScope
	}
	served := func(full string) bool {
		owner, repository, named := splitRepository(full)
		return named && covers(secret.Serves, githubName{account: fold.ASCII(owner), repository: fold.ASCII(repository)})
	}
	if write.ownAccount && (read.viewer == "" || !covers(secret.Serves, githubName{account: fold.ASCII(read.viewer)})) {
		return storedRefusal(secret, scope, "it lands in its token's own account, "+cmp.Or(read.viewer, "which GitHub did not name")+", which it does not serve whole")
	}
	if pull := write.pull; pull != nil {
		named := pull.owner + "/" + pull.name + "#" + strconv.FormatInt(pull.number, 10)
		switch {
		case !read.pullShown:
			return storedRefusal(secret, scope, "GitHub shows its token no pull request "+named)
		case !served(read.pullHead):
			return storedRefusal(secret, scope, "the branch update of the pull request "+named+" lands in its head repository, "+cmp.Or(read.pullHead, "which GitHub shows its token none of")+", which it does not serve")
		}
	}
	for _, id := range write.targets {
		node, shown := read.nodes[id]
		switch {
		case !shown:
			return storedRefusal(secret, scope, "GitHub shows its token no node for a mutation target")
		case !storedTargetTypes[node.typename]:
			return storedRefusal(secret, scope, "GitHub reads a mutation target as a "+node.typename+", which no mutation the broker sends it on targets")
		case !served(node.repository):
			return storedRefusal(secret, scope, "GitHub reads a mutation target as an object of "+node.repository+", which it does not serve")
		case slices.Contains(write.heads, id) && !served(node.head):
			return storedRefusal(secret, scope, "the branch update target lands in its head repository, "+cmp.Or(node.head, "which GitHub shows its token none of")+", which it does not serve")
		}
	}
	for _, id := range write.others {
		node, shown := read.nodes[id]
		switch {
		case !shown:
			return storedRefusal(secret, scope, "GitHub shows its token no node for an id in the write's input")
		case !served(node.repository):
			return storedRefusal(secret, scope, "GitHub reads an id in the write's input as an object of "+cmp.Or(node.repository, "no repository")+", which it does not serve")
		}
	}
	return nil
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

// currentNodeID is today's spelling of a GitHub node id: an uppercase type prefix and
// unpadded URL-safe base64. A packed array is needed too.
var currentNodeID = regexp.MustCompile(`^[A-Z][A-Z0-9]*_[A-Za-z0-9_-]+$`)

// storedNodeID classifies text once for the stored-token check. A node whose repository
// cannot be read is refused; non-node text is left alone.
func storedNodeID(text string) (node bool, repository int64) {
	if kind, packed, current := strings.Cut(text, "_"); current {
		node = currentNodeID.MatchString(text)
		repoType := kind == "R" || repositoryScopedNodeTypes[kind]
		if node || repoType {
			raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(packed, "="))
			node = node && err == nil && len(raw) > 0 && raw[0]&0xf0 == 0x90
			if repoType && err == nil && len(raw) > 0 {
				repository, _ = repositoryIDInCurrentNode(kind, raw)
			}
			if node && repository > 0 {
				return node, repository
			}
		}
	}
	// The loose legacy decoder can also read a string that resembles a current id.
	legacyRepo, legacy := legacyNodeID(text)
	return node || legacy, cmp.Or(repository, legacyRepo)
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

// rubyToI is s read as Ruby's String#to_i reads a number, as GitHub reads a legacy node id's
// length and id: leading whitespace skipped, a sign, then digits, one "_" allowed between two of
// them, up to the first byte that is none of these. read is false where no digit is read, or the
// number is past int64.
func rubyToI(s string) (n int64, read bool) {
	i := 0
	for i < len(s) && strings.IndexByte(" \t\n\v\f\r", s[i]) >= 0 {
		i++
	}
	negative := i < len(s) && s[i] == '-'
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		i++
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
