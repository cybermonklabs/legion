// packages/envoy/internal/cipher/proxy/github_keyed_class.go
// What a GitHub write is, for its key (github_keyed.go): its class, its target, the body each
// attempt sends, how GitHub's answer to it reads, and how what an earlier attempt made is read
// (github_keyed_look.go). The classes, read top to bottom, the first row that matches deciding:
//
//   - marker: a comment, a review, a review comment or its reply, an issue, a commit comment, and
//     GraphQL's addComment, addPullRequestReview, addPullRequestReviewComment,
//     addPullRequestReviewThread and createIssue, where the secret that serves the write releases
//     an App installation's token (marksWrites) and its text is not empty. Each attempt's text ends
//     with a hidden marker naming it, so what an attempt whose answer was lost made can be read
//     back, and the write is sent again only where it made nothing;
//   - repeat_safe: every PUT, PATCH and DELETE; labels, assignees and requested reviewers added; a
//     pull request opened (GitHub refuses a second with 422); a run cancelled; a ref made (422 on
//     one that exists); a commit status; and the GraphQL mutations of those kinds. Sending one
//     again is a no-op, GitHub's refusal, or for a commit status one more status of the same state,
//     which is harmless, so an attempt whose answer was lost is sent again;
//   - unmarked: every other write, and a marker-class write served by no installation's token (a
//     stored token outside the App's installations, or the App's own JSON Web Token), whose text is
//     empty, or whose text cannot carry the marker. What a lost rerun made is read from its run, and
//     what a lost workflow dispatch made from the run its request_id input names, where the workflow
//     declares that input; any other lost write is answered that its outcome is unknown, and is not
//     sent again inside the window.
package proxy

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"
)

// The three classes of a keyed write, the column github_write_keys.class holds.
const (
	writeClassMarker     = "marker"
	writeClassRepeatSafe = "repeat_safe"
	writeClassUnmarked   = "unmarked"
)

// githubCommentRunes is GitHub's bound on a comment's, a review's or an issue's text: it refuses a
// longer body ("Body is too long (maximum is 65536 characters)").
const githubCommentRunes = 65536

// writeMarkerPrefix and writeMarkerSuffix enclose the attempt's id in the hidden marker a
// marker-class write's text ends with. An HTML comment shows in the raw markdown and in nothing
// GitHub renders, and it carries nothing of the session, the target or the text.
const (
	writeMarkerPrefix = "\n\n<!-- cipher-key: "
	writeMarkerSuffix = " -->"
)

// writeMarkerRunes is how many characters the marker takes.
var writeMarkerRunes = utf8.RuneCountInString(writeMarkerPrefix) + 16 + utf8.RuneCountInString(writeMarkerSuffix)

// writeMarker is the marker attempt's text ends with.
func writeMarker(attempt string) string { return writeMarkerPrefix + attempt + writeMarkerSuffix }

// carriesMarker says whether text ends with attempt's marker, allowing for the white space GitHub
// may leave or add at the end of a stored text.
func carriesMarker(text, attempt string) bool {
	return strings.HasSuffix(strings.TrimRight(text, " \t\r\n"), strings.TrimSpace(writeMarker(attempt)))
}

// writeLook is how a claimer reads what an earlier attempt of a write made (github_keyed_look.go):
// lookNone answers the outcome unknown.
type writeLook int

const (
	lookNone writeLook = iota
	lookIssueComments
	lookReviewComments
	lookReviews
	lookIssues
	lookCommitComments
	lookRunRestarted
	lookJobRestarted
	lookDispatchRun
	lookGraphQL
)

// githubRESTWrite is one row of the REST part of the class table: the method, the path after its
// first "/" by segment ("*" any one segment, "#" one of digits), the class, the look, and the status
// GitHub answers a made write with, which a write found made answers in its place.
type githubRESTWrite struct {
	method, pattern string
	class           string
	look            writeLook
	made            int
}

// githubRESTWrites is the REST class table. Every PUT, PATCH and DELETE is repeat_safe before any
// row is read; a write no row names is unmarked with no look.
var githubRESTWrites = []githubRESTWrite{
	{http.MethodPost, "repos/*/*/issues/#/comments", writeClassMarker, lookIssueComments, http.StatusCreated},
	{http.MethodPost, "repos/*/*/pulls/#/comments", writeClassMarker, lookReviewComments, http.StatusCreated},
	{http.MethodPost, "repos/*/*/pulls/#/reviews", writeClassMarker, lookReviews, http.StatusOK},
	{http.MethodPost, "repos/*/*/pulls/#/comments/#/replies", writeClassMarker, lookReviewComments, http.StatusCreated},
	{http.MethodPost, "repos/*/*/issues", writeClassMarker, lookIssues, http.StatusCreated},
	{http.MethodPost, "repos/*/*/commits/*/comments", writeClassMarker, lookCommitComments, http.StatusCreated},
	{http.MethodPost, "repos/*/*/issues/#/labels", writeClassRepeatSafe, lookNone, 0},
	{http.MethodPost, "repos/*/*/issues/#/assignees", writeClassRepeatSafe, lookNone, 0},
	{http.MethodPost, "repos/*/*/pulls/#/requested_reviewers", writeClassRepeatSafe, lookNone, 0},
	{http.MethodPost, "repos/*/*/pulls", writeClassRepeatSafe, lookNone, 0},
	{http.MethodPost, "repos/*/*/actions/runs/#/cancel", writeClassRepeatSafe, lookNone, 0},
	{http.MethodPost, "repos/*/*/git/refs", writeClassRepeatSafe, lookNone, 0},
	{http.MethodPost, "repos/*/*/statuses/*", writeClassRepeatSafe, lookNone, 0},
	{http.MethodPost, "repos/*/*/actions/runs/#/rerun", writeClassUnmarked, lookRunRestarted, http.StatusCreated},
	{http.MethodPost, "repos/*/*/actions/runs/#/rerun-failed-jobs", writeClassUnmarked, lookRunRestarted, http.StatusCreated},
	{http.MethodPost, "repos/*/*/actions/jobs/#/rerun", writeClassUnmarked, lookJobRestarted, http.StatusCreated},
	{http.MethodPost, "repos/*/*/actions/workflows/*/dispatches", writeClassUnmarked, lookDispatchRun, http.StatusNoContent},
}

// githubReadPosts are the POST routes of GitHub's API that write nothing, which are sent as a
// read is, unkeyed: Markdown rendered to HTML.
var githubReadPosts = []string{"markdown", "markdown/raw"}

// githubCredentialWrites are the writes GitHub answers with a credential: a runner's registration
// or removal token or its just-in-time configuration, of a repository, an organization or an
// enterprise; an App installation's token; an App made from its manifest, whose answer holds its
// private key; and an OAuth App's token checked, reset or scoped. Each is sent unkeyed
// (credential-unkeyed), so the broker keeps no answer that is a credential, which a kept answer
// would hold in its Postgres, and its backups, for a day.
var githubCredentialWrites = []struct{ method, pattern string }{
	{http.MethodPost, "repos/*/*/actions/runners/registration-token"},
	{http.MethodPost, "repos/*/*/actions/runners/remove-token"},
	{http.MethodPost, "repos/*/*/actions/runners/generate-jitconfig"},
	{http.MethodPost, "orgs/*/actions/runners/registration-token"},
	{http.MethodPost, "orgs/*/actions/runners/remove-token"},
	{http.MethodPost, "orgs/*/actions/runners/generate-jitconfig"},
	{http.MethodPost, "enterprises/*/actions/runners/registration-token"},
	{http.MethodPost, "enterprises/*/actions/runners/remove-token"},
	{http.MethodPost, "enterprises/*/actions/runners/generate-jitconfig"},
	{http.MethodPost, "app/installations/#/access_tokens"},
	{http.MethodPost, "app-manifests/*/conversions"},
	{http.MethodPost, "applications/*/token"},
	{http.MethodPatch, "applications/*/token"},
	{http.MethodPost, "applications/*/token/scoped"},
}

// graphqlMarkerWrites are the GraphQL mutations of the marker class, each with how its subject is
// read for what an attempt made and how its answer is rebuilt from that (github_keyed_look.go).
var graphqlMarkerWrites = map[string]graphqlMarkerSpec{
	"addComment": {
		path: []string{"commentEdge", "node"}, object: "IssueComment",
		searches: []graphqlSearch{{input: "subjectId", conn: "comments", query: graphqlSearchQuery(
			"... on Issue { comments(last: $page, before: $before) { %s } } ... on PullRequest { comments(last: $page, before: $before) { %s } }",
			"nodes { id body }")}},
	},
	"addPullRequestReview": {
		path: []string{"pullRequestReview"}, object: "PullRequestReview",
		searches: []graphqlSearch{{input: "pullRequestId", conn: "reviews", query: graphqlSearchQuery(
			"... on PullRequest { reviews(last: $page, before: $before) { %s } }", "nodes { id body }")}},
	},
	"addPullRequestReviewComment": {
		path: []string{"comment"}, object: "PullRequestReviewComment",
		searches: []graphqlSearch{
			{input: "pullRequestReviewId", conn: "comments", query: graphqlSearchQuery(
				"... on PullRequestReview { comments(last: $page, before: $before) { %s } }", "nodes { id body }")},
			{input: "pullRequestId", conn: "reviewThreads", nested: "comments", query: graphqlSearchQuery(
				"... on PullRequest { reviewThreads(last: $page, before: $before) { %s } }",
				"nodes { comments(last: 20) { pageInfo { hasPreviousPage } nodes { id body createdAt } } }")},
		},
	},
	"addPullRequestReviewThread": {
		path: []string{"thread"}, object: "PullRequestReviewThread",
		searches: []graphqlSearch{
			{input: "pullRequestId", conn: "reviewThreads", firstComment: true, query: graphqlSearchQuery(
				"... on PullRequest { reviewThreads(last: $page, before: $before) { %s } }", "nodes { id comments(first: 1) { nodes { body } } }")},
			{input: "pullRequestReviewId", via: "pullRequest", conn: "reviewThreads", firstComment: true, query: graphqlSearchQuery(
				"... on PullRequestReview { pullRequest { reviewThreads(last: $page, before: $before) { %s } } }", "nodes { id comments(first: 1) { nodes { body } } }")},
		},
	},
	"createIssue": {
		path: []string{"issue"}, object: "Issue",
		searches: []graphqlSearch{{input: "repositoryId", conn: "issues", query: graphqlSearchQuery(
			"... on Repository { issues(last: $page, before: $before, orderBy: {field: CREATED_AT, direction: ASC}) { %s } }", "nodes { id body }")}},
	},
}

// graphqlRepeatSafe are the GraphQL mutations of the repeat_safe class.
var graphqlRepeatSafe = []string{
	"addLabelsToLabelable", "removeLabelsFromLabelable", "updatePullRequest", "updateIssue", "updateIssueComment",
	"closePullRequest", "reopenPullRequest", "closeIssue", "reopenIssue", "markPullRequestReadyForReview",
	"convertPullRequestToDraft", "mergePullRequest", "enablePullRequestAutoMerge", "disablePullRequestAutoMerge",
	"enqueuePullRequest", "dequeuePullRequest", "createPullRequest", "requestReviews", "updatePullRequestBranch",
}

// githubWrite is what the keyed transport knows of one write before it is sent: its class, its
// target (the REST path, or "graphql:" and the mutation's fields), the body the caller sent, the
// look that reads what an attempt of it made, the status a write found made is answered with, the
// marker-class edit that makes an attempt's body, for a GraphQL write the mutation, and whether
// GitHub answers it with a credential.
type githubWrite struct {
	class  string
	target string
	body   []byte
	look   writeLook
	made   int
	// segments is the REST path by segment, after its first "/".
	segments []string
	// mark makes the body attempt sends, its text ended with attempt's marker; nil outside the
	// marker class.
	mark func(attempt string) ([]byte, error)
	// graphql is the mutation a GraphQL write runs, nil for a REST write.
	graphql *graphqlWrite
	// credential says GitHub answers the write with a credential (githubCredentialWrites): it is
	// sent unkeyed, so no answer of it is kept.
	credential bool
}

// classifyGitHubWrite reads a request to GitHub's API that is no GET or HEAD as a write of the class
// table, with graphql the call's one parse of a GraphQL request (readGitHubGraphQL) and app saying
// whether the secret that serves it is an App's. It answers nil for a request that writes nothing -
// a GraphQL query, a Markdown render - which is sent unkeyed as a read is.
func classifyGitHubWrite(method, path string, body []byte, graphql githubGraphQL, app bool) *githubWrite {
	segments := strings.Split(strings.Trim(path, "/"), "/")
	if method == http.MethodPost && len(segments) == 1 && segments[0] == "graphql" {
		return classifyGraphQLWrite(body, graphql, app)
	}
	if method == http.MethodPost && slices.Contains(githubReadPosts, strings.Trim(path, "/")) {
		return nil
	}
	w := &githubWrite{class: writeClassUnmarked, target: path, body: body, segments: segments}
	if slices.ContainsFunc(githubCredentialWrites, func(row struct{ method, pattern string }) bool {
		return row.method == method && segmentsMatch(segments, row.pattern)
	}) {
		w.credential = true
		return w
	}
	if method == http.MethodPut || method == http.MethodPatch || method == http.MethodDelete {
		w.class = writeClassRepeatSafe
		return w
	}
	for _, row := range githubRESTWrites {
		if row.method != method || !segmentsMatch(segments, row.pattern) {
			continue
		}
		w.class, w.look, w.made = row.class, row.look, row.made
		if w.class == writeClassMarker {
			w.mark = restMarker(body)
			if !app || w.mark == nil {
				w.class, w.look, w.mark = writeClassUnmarked, lookNone, nil
			}
		}
		return w
	}
	return w
}

// segmentsMatch says whether segments is pattern's route ("*" any one non-empty segment, "#" one
// of decimal digits).
func segmentsMatch(segments []string, pattern string) bool {
	parts := strings.Split(pattern, "/")
	if len(parts) != len(segments) {
		return false
	}
	for i, part := range parts {
		segment := segments[i]
		switch part {
		case "*":
			if segment == "" {
				return false
			}
		case "#":
			if segment == "" || strings.Trim(segment, "0123456789") != "" {
				return false
			}
		default:
			if segment != part {
				return false
			}
		}
	}
	return true
}

// restMarker is the marker edit of a REST write whose body is a JSON object with a "body" member
// that is a string: each attempt's body sets that member to its text ended with the marker, and
// every other member is sent as it came. It answers nil for any other body; for a text that is
// empty, null or absent, which the marker would turn from a blank comment GitHub refuses into a
// made one, or from a review or an issue with no text into one with a hidden text; and for a text
// the marker would take past GitHub's bound, which GitHub would refuse where it takes the text
// today.
func restMarker(body []byte) func(attempt string) ([]byte, error) {
	var members map[string]json.RawMessage
	if json.Unmarshal(body, &members) != nil || members == nil {
		return nil
	}
	text := ""
	if raw, ok := members["body"]; ok && string(bytes.TrimSpace(raw)) != "null" {
		if json.Unmarshal(raw, &text) != nil {
			return nil
		}
	}
	if text == "" || utf8.RuneCountInString(text)+writeMarkerRunes > githubCommentRunes {
		return nil
	}
	return func(attempt string) ([]byte, error) {
		marked := maps.Clone(members)
		value, err := jsonText(text + writeMarker(attempt))
		if err != nil {
			return nil, err
		}
		marked["body"] = value
		return jsonText(marked)
	}
}

// jsonText is v as JSON, with no HTML escaping, so a marker reads as itself in the body sent.
func jsonText(v any) ([]byte, error) {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(out.Bytes(), "\n"), nil
}

// writeKeyOf is a write's key: the SHA-256 of its enrollment, session, account, method and target,
// each prefixed with its length so no two writes' parts run into one another, and of the SHA-256 of
// the body the caller sent (no marker is in it: the proxy adds that).
func writeKeyOf(enrollment, session, account, method, target string, body []byte) []byte {
	digest := sha256.New()
	for _, part := range []string{enrollment, session, account, method, target} {
		_ = binary.Write(digest, binary.BigEndian, uint32(len(part)))
		digest.Write([]byte(part))
	}
	bodySum := sha256.Sum256(body)
	digest.Write(bodySum[:])
	return digest.Sum(nil)
}

// writeVerdict is what GitHub's answer to an attempt says it did: made the write, refused it, or
// nothing it can be read by (a 5xx, GraphQL's own timeout, an answer that does not parse).
type writeVerdict int

const (
	verdictUnknown writeVerdict = iota
	verdictMade
	verdictRefused
)

// verdictOf reads GitHub's answer to w's attempt: for a REST write, a 2xx is made, a 5xx unknown
// and any other status refused; for a GraphQL write, a 200 whose every mutation field answered a
// value is made, one whose errors each carry a type is refused (GitHub's refusal: FORBIDDEN,
// NOT_FOUND, UNPROCESSABLE), and any other is unknown, as GitHub's own timeout answers errors with
// no type.
func (w *githubWrite) verdictOf(status int, body []byte) writeVerdict {
	switch {
	case status >= 500 || status < 200:
		return verdictUnknown
	case w.graphql == nil && status < 300:
		return verdictMade
	case w.graphql == nil || status != http.StatusOK:
		return verdictRefused
	}
	var answer struct {
		Data   map[string]json.RawMessage `json:"data"`
		Errors []struct {
			Type *string `json:"type"`
		} `json:"errors"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return verdictUnknown
	}
	made := answer.Data != nil
	for _, field := range w.graphql.fields {
		if raw, ok := answer.Data[field.key()]; !ok || string(bytes.TrimSpace(raw)) == "null" {
			made = false
		}
	}
	if made {
		return verdictMade
	}
	if len(answer.Errors) == 0 {
		return verdictUnknown
	}
	for _, e := range answer.Errors {
		if e.Type == nil {
			return verdictUnknown
		}
	}
	return verdictRefused
}

// graphqlWrite is a GraphQL mutation a write runs: the request's members as the caller sent them,
// the document, and the mutation's fields; for a marker-class write, the one field's spec and where
// its input holds its text and its subject.
type graphqlWrite struct {
	members  map[string]json.RawMessage
	document *graphqlDocument
	fields   []graphqlField
	// marker-class only:
	spec    *graphqlMarkerSpec
	input   graphqlInput
	payload graphqlPayload
}

// classifyGraphQLWrite reads a POST to /graphql by the call's one parse of it, graphql. A query (or
// a subscription) is no write; a body that is no GraphQL request, a document that does not parse,
// and one that names no operation it runs are an unmarked write of target "graphql". A mutation is
// classed by its fields: one marker field whose text and subject can be read and whose answer can
// be rebuilt is marker where app is; fields all repeat-safe are repeat_safe; any other is
// unmarked. The parse read the request's members as GitHub reads them, keys byte for byte: its
// operationName, and the members a marked attempt sends on as they came.
func classifyGraphQLWrite(body []byte, graphql githubGraphQL, app bool) *githubWrite {
	w := &githubWrite{class: writeClassUnmarked, target: "graphql", body: body}
	if !graphql.read {
		return w
	}
	document, err := parseGraphQL(graphql)
	if err != nil {
		return w
	}
	op, ok := document.operation(graphql.operationName)
	if !ok {
		return w
	}
	if op.kind != "mutation" {
		return nil
	}
	names := make([]string, 0, len(op.selection.fields))
	for _, field := range op.selection.fields {
		names = append(names, field.name)
	}
	g := &graphqlWrite{members: graphql.members, document: document, fields: op.selection.fields}
	w.graphql, w.target = g, "graphql:"+strings.Join(names, ",")
	if op.selection.spread || len(names) == 0 {
		return w
	}
	repeatSafe := true
	for _, name := range names {
		repeatSafe = repeatSafe && slices.Contains(graphqlRepeatSafe, name)
	}
	if repeatSafe {
		w.class = writeClassRepeatSafe
		return w
	}
	spec, ok := graphqlMarkerWrites[names[0]]
	if !app || !ok || len(names) != 1 {
		return w
	}
	if g.markable(&spec) {
		w.class, w.look, w.made = writeClassMarker, lookGraphQL, http.StatusOK
		w.mark = g.mark
	}
	return w
}
