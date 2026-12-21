package leakguard

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

type ghPrivateGraphQL struct {
	query, operation string
	variables        map[string]any
	extraRecords     []Record
	// gh can expand a typed value from the working directory after we read it.
	unreadableVariables bool
	// Some gh field shapes can be scanned without being able to prove which variable they set.
	unprovenVariables bool
}

func unreadablePrivateGraphQL() error {
	return &SetupFailure{What: WhatGhCall, Why: "cannot read the GraphQL request for the Legion private-name scan (redacted). Supply one query and its variables as fields or a JSON request body"}
}

// privateGraphQLRequest takes the operation and variables only from the POST body.
// The URL and query parameters still carry text the rules need to check.
func privateGraphQLRequest(sent *GhSent, stdin *string, files map[string]string) (ghPrivateGraphQL, bool) {
	api := sent.API
	if api == nil {
		return ghPrivateGraphQL{}, false
	}
	kind, _, rawQuery := ghAPIEndpoint(api.Endpoint)
	if kind != ghEndpointGraphQL {
		return ghPrivateGraphQL{}, false
	}
	var fields map[string]any
	var extra []Record
	var unreadableVariables, unprovenVariables, usedStdin bool
	const operationName = "operationName"
	const label = "the gh call's GraphQL request"
	if api.Input != "" {
		text, ok := privateGraphQLInput(api.Input, stdin, files)
		if !ok {
			return ghPrivateGraphQL{}, false
		}
		fields, ok = DecodeGhGraphQLJSONBody(text)
		if !ok {
			return ghPrivateGraphQL{}, false
		}
		usedStdin = api.Input == "-"
	} else {
		fields = make(map[string]any, api.fieldCount())
	}
	if rawQuery != "" {
		pairs, err := url.ParseQuery(rawQuery)
		if err != nil {
			return ghPrivateGraphQL{}, false
		}
		unreadableVariables = ghAPIPlaceholder.MatchString(rawQuery)
		for key, values := range pairs {
			for _, text := range values {
				record := Record{Label: label, Text: text}
				extra = append(extra, record)
				if key == graphQLQuery {
					extra = append(extra, queryRecords(record)...)
				}
			}
		}
	}
	for field, typed := range api.fields {
		key, text, valued := strings.Cut(field, "=")
		if !valued && !strings.HasSuffix(key, "[]") {
			return ghPrivateGraphQL{}, false
		}
		path, fromFile := strings.CutPrefix(text, "@")
		fromFile = typed && fromFile
		expanded := typed && !fromFile && ghAPIPlaceholder.MatchString(text)
		if fromFile {
			if path == "-" {
				if usedStdin {
					return ghPrivateGraphQL{}, false
				}
				usedStdin = true
			}
			var ok bool
			if text, ok = privateGraphQLInput(path, stdin, files); !ok {
				return ghPrivateGraphQL{}, false
			}
		} else if expanded {
			if api.Input == "" && (key == graphQLQuery || key == operationName) {
				return ghPrivateGraphQL{}, false
			}
			unreadableVariables = true
		}
		record := Record{Label: label, Text: text}
		if key == graphQLQuery && (!fromFile || !privateGraphQLScansQuery(path, sent)) {
			extra = append(extra, queryRecords(record)...)
		}
		if api.Input != "" {
			// gh api moves these fields to the URL when --input supplies the body.
			extra = append(extra, record)
			continue
		}
		var value any = text
		if expanded {
			value = ghPrivateUnexpandedText(text)
		}
		if !putPrivateGraphQLField(fields, key, value, valued) {
			// An odd bracket form can still set the query or the operation name in gh.
			root := strings.TrimLeft(key, "[]")
			if at := strings.IndexAny(root, "[]"); at >= 0 {
				root = root[:at]
			}
			if root == graphQLQuery || root == operationName {
				return ghPrivateGraphQL{}, false
			}
			unprovenVariables = true
		}
	}
	query, ok := fields[graphQLQuery].(string)
	if !ok || query == "" || !utf8.ValidString(query) {
		return ghPrivateGraphQL{}, false
	}
	var operation string
	if name, found := fields[operationName]; found && name != nil {
		if operation, ok = name.(string); !ok {
			return ghPrivateGraphQL{}, false
		}
	}
	var variables map[string]any
	if api.Endpoint == "graphql" && api.Input == "" {
		// Only the exact endpoint name makes gh put all fields except these two under variables.
		delete(fields, graphQLQuery)
		delete(fields, operationName)
		variables = fields
	} else if value := fields["variables"]; value != nil {
		switch value := value.(type) {
		case map[string]any:
			variables = value
		case string:
			// A server can decode JSON carried in a variables string. Scan the decoded strings, too.
			variables, ok = DecodeGhGraphQLJSONBody(value)
			if !ok {
				return ghPrivateGraphQL{}, false
			}
			extra = append(extra, jsonBody(Record{Label: label, Text: value}, ghEndpointREST)...)
		default:
			return ghPrivateGraphQL{}, false
		}
	}
	return ghPrivateGraphQL{query: query, operation: operation, variables: variables,
		extraRecords: extra, unreadableVariables: unreadableVariables, unprovenVariables: unprovenVariables}, true
}

func privateGraphQLInput(path string, stdin *string, files map[string]string) (string, bool) {
	if path == "-" {
		if stdin == nil {
			return "", false
		}
		return *stdin, true
	}
	text, ok := files[path]
	return text, ok
}

func privateGraphQLScansQuery(path string, sent *GhSent) bool {
	if path == "-" {
		return sent.stdinUse == StdinField && len(sent.stdinFields) == 1 && sent.stdinFields[0] == graphQLQuery
	}
	for _, file := range sent.Files {
		if file.Path == path {
			return file.Field == graphQLQuery
		}
	}
	return false
}

// The pinned gh API only expands these three names. An unbraced form must end
// at a word boundary, so :repository is not an expansion of :repo.
var ghAPIPlaceholder = regexp.MustCompile(`:(owner|repo|branch)\b|\{(owner|repo|branch)\}`)

type ghPrivateUnexpandedText string

// putPrivateGraphQLField builds nested objects and both forms of gh arrays.
// Reject duplicate scalars and unrecognized bracket forms instead of guessing.
func putPrivateGraphQLField(fields map[string]any, key string, value any, valued bool) bool {
	name, tail, nested := strings.Cut(key, "[")
	if !privateGraphQLName(name) {
		return false
	}
	for depth := 0; nested; depth++ {
		if depth == privateGraphQLDepth {
			return false
		}
		part, rest, closed := strings.Cut(tail, "]")
		if !closed {
			return false
		}
		if part == "" && rest == "" {
			values, ok := fields[name].([]any)
			if _, found := fields[name]; found && (!ok || !valued) {
				return false
			}
			if valued {
				values = append(values, value)
			}
			fields[name] = values
			return true
		}
		if part == "" {
			next, ok := strings.CutPrefix(rest, "[")
			if !ok {
				return false
			}
			part, rest, closed = strings.Cut(next, "]")
			if !closed || !privateGraphQLName(part) {
				return false
			}
			fields, ok = privateGraphQLArrayObject(fields, name, part)
			if !ok {
				return false
			}
		} else {
			if !privateGraphQLName(part) {
				return false
			}
			child, exists := fields[name]
			if !exists {
				child = make(map[string]any)
				fields[name] = child
			}
			var ok bool
			if fields, ok = child.(map[string]any); !ok {
				return false
			}
		}
		name = part
		tail, nested = strings.CutPrefix(rest, "[")
		if !nested && rest != "" {
			return false
		}
	}
	if _, duplicate := fields[name]; duplicate || !valued {
		return false
	}
	fields[name] = value
	return true
}

// gh's addParamsSlice fills the last object until a scalar property repeats.
// It then starts the next object. A repeated array property stays in the same object.
func privateGraphQLArrayObject(fields map[string]any, name, property string) (map[string]any, bool) {
	items, array := fields[name].([]any)
	if _, found := fields[name]; found && !array {
		return nil, false
	}
	if len(items) != 0 {
		if last, object := items[len(items)-1].(map[string]any); object {
			previous, exists := last[property]
			_, array := previous.([]any)
			if !exists || array {
				return last, true
			}
		}
	}
	item := make(map[string]any)
	fields[name] = append(items, item)
	return item, true
}

const privateGraphQLDepth = 128

// DecodeGhGraphQLJSONBody keeps the last value of repeated keys as GitHub's GraphQL endpoint does.
// The separate text scan still checks every value sent to GitHub.
func DecodeGhGraphQLJSONBody(text string) (map[string]any, bool) {
	return decodeGhJSONBody(text, true)
}

func decodeGhJSONBody(text string, allowDuplicateKeys bool) (map[string]any, bool) {
	if !utf8.ValidString(text) {
		return nil, false
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	value, ok := ghJSONValue(dec, 0, allowDuplicateKeys)
	fields, object := value.(map[string]any)
	_, end := dec.Token()
	return fields, ok && object && end == io.EOF
}

func ghJSONValue(dec *json.Decoder, depth int, allowDuplicateKeys bool) (any, bool) {
	if depth > privateGraphQLDepth {
		return nil, false
	}
	token, err := dec.Token()
	if err != nil {
		return nil, false
	}
	switch token {
	case json.Delim('{'):
		object := make(map[string]any)
		for dec.More() {
			key, err := dec.Token()
			name, ok := key.(string)
			if err != nil || !ok {
				return nil, false
			}
			if !allowDuplicateKeys {
				if _, duplicate := object[name]; duplicate {
					return nil, false
				}
			}
			value, ok := ghJSONValue(dec, depth+1, allowDuplicateKeys)
			if !ok {
				return nil, false
			}
			object[name] = value
		}
		end, err := dec.Token()
		return object, err == nil && end == json.Delim('}')
	case json.Delim('['):
		var array []any
		for dec.More() {
			value, ok := ghJSONValue(dec, depth+1, allowDuplicateKeys)
			if !ok {
				return nil, false
			}
			array = append(array, value)
		}
		end, err := dec.Token()
		return array, err == nil && end == json.Delim(']')
	case json.Delim('}'), json.Delim(']'):
		return nil, false
	default:
		return token, true
	}
}

const privateGraphQLNodeSelection = `  nodes(ids: $ids) {
    __typename
    ... on Repository { nameWithOwner }
    ... on Issue { repository { nameWithOwner } }
    ... on Ref { repository { nameWithOwner } }
    ... on IssueComment { repository { nameWithOwner } }
    ... on PullRequest { repository { nameWithOwner } }
    ... on PullRequestReview { pullRequest { repository { nameWithOwner } } }
    ... on PullRequestReviewComment { pullRequest { repository { nameWithOwner } } }
    ... on PullRequestReviewThread { pullRequest { repository { nameWithOwner } } }
    ... on Discussion { repository { nameWithOwner } }
    ... on DiscussionComment { discussion { repository { nameWithOwner } } }
  }
`

// privateGraphQLDestinationQuery builds one read without copying any query text
// from the caller. Destination IDs and names go only in GraphQL variables.
func privateGraphQLDestinationQuery(targets ghPrivateDestinations) ([]byte, error) {
	var document strings.Builder
	document.WriteString("query PrivateNamesRepositories(")
	vars := make(map[string]any)
	if len(targets.ids) != 0 {
		document.WriteString("$ids: [ID!]!")
		vars["ids"] = targets.ids
	}
	for i, repo := range targets.repos {
		if i != 0 || len(targets.ids) != 0 {
			document.WriteString(", ")
		}
		fmt.Fprintf(&document, "$owner%d: String!, $name%d: String!", i, i)
		owner, name, _ := strings.Cut(repo, "/")
		vars[fmt.Sprintf("owner%d", i)] = owner
		vars[fmt.Sprintf("name%d", i)] = name
	}
	document.WriteString(") {\n")
	if len(targets.ids) != 0 {
		document.WriteString(privateGraphQLNodeSelection)
	}
	for i := range targets.repos {
		fmt.Fprintf(&document, "  repo%d: repository(owner: $owner%d, name: $name%d) { nameWithOwner }\n", i, i, i)
	}
	document.WriteByte('}')
	return json.Marshal(struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}{document.String(), vars})
}

func privateGraphQLRepoOutsideLegion(repo string) bool {
	parsed, err := ghrepo.Parse("", repo)
	return err == nil && !ghrepo.IsLegion(parsed.Owner(), parsed.Name())
}

func privateGraphQLResolvesOutsideLegion(ctx context.Context, query func(context.Context, []byte) ([]byte, error), targets ghPrivateDestinations) bool {
	if query == nil || ctx.Err() != nil {
		return false
	}
	body, err := privateGraphQLDestinationQuery(targets)
	if err != nil {
		return false
	}
	raw, err := query(ctx, body)
	if err != nil || ctx.Err() != nil {
		return false
	}
	type repository struct {
		Name string `json:"nameWithOwner"`
	}
	type nested struct {
		Repository repository `json:"repository"`
	}
	type node struct {
		Type        string     `json:"__typename"`
		Name        string     `json:"nameWithOwner"`
		Repository  repository `json:"repository"`
		PullRequest nested     `json:"pullRequest"`
		Discussion  nested     `json:"discussion"`
	}
	var response struct {
		Data   map[string]json.RawMessage `json:"data"`
		Errors []json.RawMessage          `json:"errors"`
	}
	if json.Unmarshal(raw, &response) != nil || len(response.Errors) != 0 {
		return false
	}
	for i := range targets.repos {
		var result repository
		if json.Unmarshal(response.Data[fmt.Sprintf("repo%d", i)], &result) != nil || !privateGraphQLRepoOutsideLegion(result.Name) {
			return false
		}
	}
	if len(targets.ids) == 0 {
		return true
	}
	var nodes []node
	if json.Unmarshal(response.Data["nodes"], &nodes) != nil || len(nodes) != len(targets.ids) {
		return false
	}
	for _, node := range nodes {
		var repo string
		switch node.Type {
		case "Repository":
			repo = node.Name
		case "Issue", "IssueComment", "PullRequest", "Discussion", "Ref":
			repo = node.Repository.Name
		case "PullRequestReview", "PullRequestReviewComment", "PullRequestReviewThread":
			repo = node.PullRequest.Repository.Name
		case "DiscussionComment":
			repo = node.Discussion.Repository.Name
		}
		if !privateGraphQLRepoOutsideLegion(repo) {
			return false
		}
	}
	return true
}
