package proxy

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

type githubMarkerRead func(ctx context.Context, method, path string, query url.Values, body []byte) (*http.Response, error)

type githubWriteMarker struct {
	mark   func(string) ([]byte, error)
	lookup func(context.Context, string) (*http.Response, error)
}

const (
	githubMarkerPageSize   = 30
	githubMarkerPages      = 4
	githubMarkerReplyLimit = 4 << 20
	githubMarkerBodyLimit  = 65536
	githubStatusDescLimit  = 140
	// The write intent store supplies a 16-byte value as hex. Check the actual
	// resulting size again when applying the opaque value from the caller.
	githubMarkerReserve = "00000000000000000000000000000000"
)

var (
	errGitHubMarkerMalformed = errors.New("malformed GitHub marker lookup response")
	errGitHubMarkerBound     = errors.New("GitHub marker lookup exceeded its bound")
	githubMarkerSegment      = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	githubMarkerNext         = regexp.MustCompile(`>;\s*rel="?next"?(?:[;,\s]|$)`)
)

func (m *githubWriteMarker) body(marker string) ([]byte, error) {
	if !githubMarkerIsHex(marker) {
		return nil, errors.New("invalid GitHub write marker")
	}
	return m.mark(marker)
}

func (m *githubWriteMarker) recover(ctx context.Context, marker string) (*http.Response, error) {
	if !githubMarkerIsHex(marker) {
		return nil, errors.New("invalid GitHub write marker")
	}
	return m.lookup(ctx, marker)
}

func githubMarkerIsHex(marker string) bool {
	if marker == "" {
		return false
	}
	for i := range len(marker) {
		c := marker[i]
		if !(c >= '0' && c <= '9') && !(c|0x20 >= 'a' && c|0x20 <= 'f') {
			return false
		}
	}
	return true
}

func githubBodyMarker(marker string) string { return "\n\n<!-- legion-key: " + marker + " -->" }

func githubStatusMarker(marker string) string { return " [legion-key:" + marker + "]" }

// Decline request shapes whose target or changed field cannot be read exactly.
func prepareGitHubWriteMarker(r *http.Request, body []byte, gql githubGraphQL, read githubMarkerRead) (*githubWriteMarker, error) {
	if r.Method != http.MethodPost || read == nil || r.URL.RawQuery != "" || r.URL.ForceQuery ||
		r.URL.EscapedPath() != r.URL.Path || len(body) > maxGraphQLBody || !utf8.Valid(body) || !visitWriteJSON(body, nil) {
		return nil, nil
	}
	fields := githubMarkerDecodeObject(body)
	if fields == nil {
		return nil, nil
	}
	if r.URL.Path == githubGraphQLPath {
		return prepareGitHubGraphQLMarker(fields, gql, read), nil
	}
	parts := strings.Split(r.URL.Path, "/")
	if len(parts) < 4 || parts[0] != "" || parts[1] != "repos" ||
		!githubMarkerSafeSegment(parts[2]) || !githubMarkerSafeSegment(parts[3]) {
		return nil, nil
	}
	return prepareGitHubRESTMarker(r.Context(), strings.Join(parts[:4], "/"), parts[4:], fields, read)
}

func githubMarkerSafeSegment(segment string) bool {
	return segment != "." && segment != ".." && githubMarkerSegment.MatchString(segment)
}

type githubMarkerObject map[string]json.RawMessage

func githubMarkerDecodeObject(raw []byte) githubMarkerObject {
	var fields githubMarkerObject
	if json.Unmarshal(raw, &fields) != nil {
		return nil
	}
	return fields
}

func (obj githubMarkerObject) text(key string) (string, bool) {
	raw := obj[key]
	var value string
	if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &value) != nil {
		return "", false
	}
	return value, true
}

func (obj githubMarkerObject) mutableText(key string, optional bool) (string, bool) {
	for k := range obj {
		if k != key && strings.EqualFold(k, key) {
			return "", false
		}
	}
	if obj[key] == nil && optional {
		return "", true
	}
	return obj.text(key)
}

func (obj githubMarkerObject) id(key string) (int64, bool) {
	n, err := strconv.ParseInt(string(obj[key]), 10, 64)
	return n, err == nil && n > 0
}

func githubMarkerPositiveID(s string) (int64, bool) {
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil && n > 0 && strconv.FormatInt(n, 10) == s
}

func (obj githubMarkerObject) withText(key, value string) githubMarkerObject {
	result := maps.Clone(obj)
	result[key], _ = json.Marshal(value)
	return result
}

type githubMarkerList struct {
	path, envelope, field string
	query                 url.Values
	optional              bool
	suffix                func(string) string
	scope                 func(githubMarkerObject) (bool, error)
}

func prepareGitHubRESTMarker(ctx context.Context, repo string, route []string, fields githubMarkerObject, read githubMarkerRead) (*githubWriteMarker, error) {
	list := githubMarkerList{field: "body", suffix: githubBodyMarker}
	limit := githubMarkerBodyLimit
	switch {
	case len(route) == 1 && route[0] == "issues":
		list.path, list.optional = repo+"/issues", true
		list.query = url.Values{"state": {"all"}, "sort": {"created"}, "direction": {"desc"}}
		list.scope = func(obj githubMarkerObject) (bool, error) { return obj["pull_request"] == nil, nil }
	case len(route) == 1 && route[0] == "pulls":
		if fields["issue"] != nil {
			return nil, nil
		}
		list.scope, list.query = githubMarkerPullScope(repo, fields)
		if list.scope == nil {
			return nil, nil
		}
		list.path, list.optional = repo+"/pulls", true
	case len(route) >= 3 && (route[0] == "issues" || route[0] == "pulls") && route[2] == "comments":
		if _, ok := githubMarkerPositiveID(route[1]); !ok {
			return nil, nil
		}
		list.path = repo + "/" + strings.Join(route[:3], "/")
		if route[0] == "pulls" {
			var reply int64
			var ok bool
			switch {
			case len(route) == 3 && fields["in_reply_to"] == nil:
				ok = true
			case len(route) == 3:
				reply, ok = fields.id("in_reply_to")
			case len(route) == 5 && route[4] == "replies" && fields["in_reply_to"] == nil:
				reply, ok = githubMarkerPositiveID(route[3])
			}
			if !ok {
				return nil, nil
			}
			list.scope = func(obj githubMarkerObject) (bool, error) {
				if raw := obj["in_reply_to_id"]; raw == nil || string(raw) == "null" {
					return reply == 0, nil
				}
				id, ok := obj.id("in_reply_to_id")
				if !ok {
					return false, errGitHubMarkerMalformed
				}
				return id == reply, nil
			}
		} else if len(route) != 3 {
			return nil, nil
		}
	case len(route) == 2 && route[0] == "statuses" && isCommitSHA(route[1]):
		statusContext, ok := fields.mutableText("context", true)
		if !ok || (statusContext == "" && fields["context"] != nil) {
			return nil, nil
		}
		if statusContext == "" {
			statusContext = "default"
		}
		list.path = repo + "/commits/" + route[1] + "/statuses"
		list.field, list.suffix, list.optional = "description", githubStatusMarker, true
		list.scope = githubMarkerTextScope("context", statusContext)
		limit = githubStatusDescLimit
	case len(route) == 1 && route[0] == "check-runs":
		for key := range fields {
			if strings.EqualFold(key, "external_id") {
				return nil, nil
			}
		}
		sha, ok := fields.mutableText("head_sha", false)
		if !ok || !isCommitSHA(sha) {
			return nil, nil
		}
		list.path = repo + "/commits/" + sha + "/check-runs"
		list.envelope, list.field, list.suffix, list.optional = "check_runs", "external_id", nil, true
		list.query = url.Values{"filter": {"all"}}
		list.scope = func(obj githubMarkerObject) (bool, error) {
			head, ok := obj.text("head_sha")
			if !ok || !isCommitSHA(head) {
				return false, errGitHubMarkerMalformed
			}
			return strings.EqualFold(head, sha), nil
		}
	case len(route) == 4 && route[0] == "actions" && route[1] == "workflows" && route[3] == "dispatches":
		return prepareGitHubWorkflowMarker(ctx, repo, route[2], fields, read)
	default:
		return nil, nil
	}
	text, ok := fields.mutableText(list.field, list.optional)
	if !ok || (!list.optional && strings.TrimSpace(text) == "") {
		return nil, nil
	}
	size := utf8.RuneCountInString(text)
	if size+len(list.value(githubMarkerReserve)) > limit {
		return nil, nil
	}
	return &githubWriteMarker{
		mark: func(marker string) ([]byte, error) {
			added := list.value(marker)
			if size+len(added) > limit {
				return nil, errors.New("GitHub write text has no room for its marker")
			}
			return json.Marshal(fields.withText(list.field, text+added))
		},
		lookup: func(ctx context.Context, marker string) (*http.Response, error) {
			return list.find(ctx, read, list.value(marker))
		},
	}, nil
}

func githubMarkerTextScope(key, want string) func(githubMarkerObject) (bool, error) {
	return func(obj githubMarkerObject) (bool, error) {
		got, ok := obj.text(key)
		if !ok {
			return false, errGitHubMarkerMalformed
		}
		return got == want, nil
	}
}

func githubMarkerPullScope(repo string, fields githubMarkerObject) (func(githubMarkerObject) (bool, error), url.Values) {
	head, headOK := fields.mutableText("head", false)
	base, baseOK := fields.mutableText("base", false)
	headRepo, repoOK := fields.mutableText("head_repo", true)
	if !headOK || !baseOK || !repoOK || head == "" || base == "" {
		return nil, nil
	}
	owner, repoName, _ := splitRepository(strings.TrimPrefix(repo, "/repos/"))
	if prefix, branch, qualified := strings.Cut(head, ":"); qualified {
		if !githubMarkerSafeSegment(prefix) || branch == "" || strings.Contains(branch, ":") {
			return nil, nil
		}
		owner, head = prefix, branch
	}
	if headRepo == "" {
		headRepo = repoName
	}
	return func(obj githubMarkerObject) (bool, error) {
		headRef := githubMarkerDecodeObject(obj["head"])
		baseRef := githubMarkerDecodeObject(obj["base"])
		h, headOK := headRef.text("ref")
		b, baseOK := baseRef.text("ref")
		if !headOK || !baseOK {
			return false, errGitHubMarkerMalformed
		}
		if h != head || b != base {
			return false, nil
		}
		repo := githubMarkerDecodeObject(headRef["repo"])
		name, ok := repo.text("full_name")
		if !ok {
			return false, errGitHubMarkerMalformed
		}
		return strings.EqualFold(name, owner+"/"+headRepo), nil
	}, url.Values{"state": {"all"}, "sort": {"created"}, "direction": {"desc"}, "head": {owner + ":" + head}, "base": {base}}
}

func (l githubMarkerList) value(marker string) string {
	if l.suffix == nil {
		return marker
	}
	return l.suffix(marker)
}

func (l githubMarkerList) find(ctx context.Context, read githubMarkerRead, want string) (*http.Response, error) {
	query := make(url.Values, len(l.query)+2)
	maps.Copy(query, l.query)
	query.Set("per_page", strconv.Itoa(githubMarkerPageSize))
	seen := 0
	for page := 1; page <= githubMarkerPages; page++ {
		query.Set("page", strconv.Itoa(page))
		resp, body, err := githubMarkerReadJSON(ctx, read, http.MethodGet, l.path, query, nil)
		if err != nil {
			return nil, err
		}
		var total int64
		if l.envelope != "" {
			obj := githubMarkerDecodeObject(body)
			total, err = strconv.ParseInt(string(obj["total_count"]), 10, 64)
			if err != nil || total < 0 {
				return nil, errGitHubMarkerMalformed
			}
			body = obj[l.envelope]
		}
		var objects []json.RawMessage
		if json.Unmarshal(body, &objects) != nil || objects == nil || len(objects) > githubMarkerPageSize {
			return nil, errGitHubMarkerMalformed
		}
		seen += len(objects)
		if l.envelope != "" && int64(len(objects)) > total {
			return nil, errGitHubMarkerMalformed
		}
		var found json.RawMessage
		for _, raw := range objects {
			obj := githubMarkerDecodeObject(raw)
			if _, ok := obj.id("id"); !ok {
				return nil, errGitHubMarkerMalformed
			}
			if rawValue := obj[l.field]; l.optional && string(rawValue) == "null" {
				continue
			}
			value, ok := obj.text(l.field)
			if !ok {
				return nil, errGitHubMarkerMalformed
			}
			if (l.suffix == nil && value != want) || (l.suffix != nil && !strings.HasSuffix(value, want)) {
				continue
			}
			if l.scope != nil {
				same, err := l.scope(obj)
				if err != nil {
					return nil, err
				}
				if !same {
					continue
				}
			}
			if found != nil {
				return nil, errors.New("more than one GitHub object has the write marker")
			}
			found = raw
		}
		if found != nil {
			return githubMarkerObjectResponse(resp, found), nil
		}
		// Use only the presence of a next relation. Its URL is not trusted.
		next := false
		for _, link := range resp.Header.Values("Link") {
			next = next || githubMarkerNext.MatchString(link)
		}
		if !next && len(objects) < githubMarkerPageSize && int64(seen) >= total {
			return nil, nil
		}
	}
	return nil, errGitHubMarkerBound
}

func githubMarkerReadJSON(ctx context.Context, read githubMarkerRead, method, path string, query url.Values, request []byte) (*http.Response, []byte, error) {
	resp, err := read(ctx, method, path, query, request)
	if resp != nil && resp.Body != nil {
		defer resp.Body.Close()
	}
	if err != nil {
		return nil, nil, err
	}
	if resp == nil || resp.Body == nil {
		return nil, nil, errGitHubMarkerMalformed
	}
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("GitHub marker lookup returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, githubMarkerReplyLimit+1))
	if err != nil {
		return nil, nil, err
	}
	if len(body) > githubMarkerReplyLimit {
		return nil, nil, errGitHubMarkerBound
	}
	if !utf8.Valid(body) || !visitWriteJSON(body, nil) {
		return nil, nil, errGitHubMarkerMalformed
	}
	return resp, body, nil
}

func githubMarkerObjectResponse(source *http.Response, body []byte) *http.Response {
	// A list's validators, pagination and entity headers describe the list, not
	// the object lifted from it. Keep only metadata about the fresh API call.
	header := make(http.Header)
	for name, value := range source.Header {
		lower := strings.ToLower(name)
		if lower == "date" || lower == "x-github-request-id" || lower == "x-github-api-version-selected" || strings.HasPrefix(lower, "x-ratelimit-") {
			header[name] = value
		}
	}
	header.Set("Content-Type", "application/json")
	header.Set("Content-Length", strconv.Itoa(len(body)))
	return &http.Response{
		StatusCode: http.StatusOK, Status: "200 OK", Header: header,
		Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)),
	}
}

type githubGraphQLMarkerShape struct {
	mutation, inputType, target, collection string
	wrappers                                []string
}

var githubGraphQLMarkerShapes = [...]githubGraphQLMarkerShape{
	{"addComment", "AddCommentInput", "subjectId", "comments", []string{"commentEdge", "node"}},
	{"createIssue", "CreateIssueInput", "repositoryId", "issues", []string{"issue"}},
	{"createPullRequest", "CreatePullRequestInput", "repositoryId", "pullRequests", []string{"pullRequest"}},
}

// Only a single stock mutation with a variable input and a simple object
// selection can be answered from a read. Never rewrite the GraphQL document.
func prepareGitHubGraphQLMarker(fields githubMarkerObject, gql githubGraphQL, read githubMarkerRead) *githubWriteMarker {
	document, ok := fields.text("query")
	if !ok || !gql.read || gql.document != document || len(gql.tokens) > 64 {
		return nil
	}
	operation, ok := fields.mutableText("operationName", true)
	if !ok && string(fields["operationName"]) != "null" {
		return nil
	}
	p := githubMarkerTokens(gql.tokens)
	if !p.take("mutation") {
		return nil
	}
	name := p.name()
	if operation != "" && operation != name {
		return nil
	}
	if !p.take("(", "$") {
		return nil
	}
	variable := p.name()
	if variable == "" || !p.take(":") {
		return nil
	}
	inputType := p.name()
	if !p.take("!", ")", "{") {
		return nil
	}
	mutation := p.name()
	for _, shape := range githubGraphQLMarkerShapes {
		if shape.mutation != mutation || shape.inputType != inputType {
			continue
		}
		if !p.take("(", "input", ":", "$", variable, ")", "{") {
			return nil
		}
		for _, wrapper := range shape.wrappers {
			if !p.take(wrapper, "{") {
				return nil
			}
		}
		var leaves []string
		for field := p.name(); field != ""; field = p.name() {
			switch field {
			case "id", "url", "body":
			case "number":
				if shape.collection == "comments" {
					return nil
				}
			default:
				return nil
			}
			for _, previous := range leaves {
				if previous == field {
					return nil
				}
			}
			leaves = append(leaves, field)
		}
		for range len(shape.wrappers) + 2 {
			if !p.take("}") {
				return nil
			}
		}
		if len(leaves) == 0 || len(p) != 0 {
			return nil
		}
		vars := githubMarkerDecodeObject(fields["variables"])
		input := githubMarkerDecodeObject(vars[variable])
		target, targetOK := input.text(shape.target)
		text, textOK := input.mutableText("body", shape.collection != "comments")
		size := utf8.RuneCountInString(text)
		if !targetOK || target == "" || !textOK || (shape.collection == "comments" && strings.TrimSpace(text) == "") ||
			size+len(githubBodyMarker(githubMarkerReserve)) > githubMarkerBodyLimit {
			return nil
		}
		return &githubWriteMarker{
			mark: func(marker string) ([]byte, error) {
				suffix := githubBodyMarker(marker)
				if size+len(suffix) > githubMarkerBodyLimit {
					return nil, errors.New("GitHub write text has no room for its marker")
				}
				markedInput, err := json.Marshal(input.withText("body", text+suffix))
				if err != nil {
					return nil, err
				}
				markedVars := maps.Clone(vars)
				markedVars[variable] = markedInput
				newFields := maps.Clone(fields)
				newFields["variables"], err = json.Marshal(markedVars)
				if err != nil {
					return nil, err
				}
				return json.Marshal(newFields)
			},
			lookup: func(ctx context.Context, marker string) (*http.Response, error) {
				return shape.find(ctx, read, target, githubBodyMarker(marker), leaves)
			},
		}
	}
	return nil
}

type githubMarkerTokens []graphQLToken

func (p *githubMarkerTokens) take(values ...string) bool {
	if len(*p) < len(values) {
		return false
	}
	for i, value := range values {
		if (*p)[i].text != value || ((*p)[i].kind != 'n' && (*p)[i].kind != 'p') {
			return false
		}
	}
	*p = (*p)[len(values):]
	return true
}

func (p *githubMarkerTokens) name() string {
	if len(*p) == 0 || (*p)[0].kind != 'n' {
		return ""
	}
	name := (*p)[0].text
	*p = (*p)[1:]
	return name
}

func (s githubGraphQLMarkerShape) find(ctx context.Context, read githubMarkerRead, target, suffix string, leaves []string) (*http.Response, error) {
	selected := "id body"
	for _, key := range leaves {
		if key != "id" && key != "body" {
			selected += " " + key
		}
	}
	var collection string
	if s.collection == "comments" {
		// New comments are at the end of the connection.
		args := fmt.Sprintf("(last:%d,before:$cursor){nodes{%s} pageInfo{hasNextPage:hasPreviousPage endCursor:startCursor}}", githubMarkerPageSize, selected)
		collection = "... on Issue { comments" + args + "} ... on PullRequest { comments" + args + "}"
	} else {
		collection = fmt.Sprintf("... on Repository {%s(first:%d,after:$cursor,orderBy:{field:CREATED_AT,direction:DESC}){nodes{%s} pageInfo{hasNextPage endCursor}}}", s.collection, githubMarkerPageSize, selected)
	}
	query := "query LegionFindWrite($id:ID!,$cursor:String){node(id:$id){id " + collection + "}}"
	variables := map[string]any{"id": target, "cursor": nil}
	for range githubMarkerPages {
		request, err := json.Marshal(map[string]any{"query": query, "variables": variables})
		if err != nil {
			return nil, err
		}
		resp, body, err := githubMarkerReadJSON(ctx, read, http.MethodPost, githubGraphQLPath, nil, request)
		if err != nil {
			return nil, err
		}
		envelope := githubMarkerDecodeObject(body)
		data := githubMarkerDecodeObject(envelope["data"])
		node := githubMarkerDecodeObject(data["node"])
		id, _ := node.text("id")
		conn := githubMarkerDecodeObject(node[s.collection])
		page := githubMarkerDecodeObject(conn["pageInfo"])
		more := string(page["hasNextPage"])
		var objects []json.RawMessage
		if envelope["errors"] != nil || id != target || (more != "true" && more != "false") ||
			json.Unmarshal(conn["nodes"], &objects) != nil || objects == nil || len(objects) > githubMarkerPageSize {
			return nil, errGitHubMarkerMalformed
		}
		var found githubMarkerObject
		for _, raw := range objects {
			obj := githubMarkerDecodeObject(raw)
			text, ok := obj.text("body")
			if id, present := obj.text("id"); !present || id == "" || !ok {
				return nil, errGitHubMarkerMalformed
			}
			if !strings.HasSuffix(text, suffix) {
				continue
			}
			if found != nil {
				return nil, errors.New("more than one GitHub node has the write marker")
			}
			found = obj
		}
		if found != nil {
			data := make(githubMarkerObject, len(leaves))
			for _, leaf := range leaves {
				if leaf == "number" {
					if _, ok := found.id(leaf); !ok {
						return nil, errGitHubMarkerMalformed
					}
				} else if _, ok := found.text(leaf); !ok {
					return nil, errGitHubMarkerMalformed
				}
				data[leaf] = found[leaf]
			}
			var value any = data
			for i := len(s.wrappers) - 1; i >= 0; i-- {
				value = map[string]any{s.wrappers[i]: value}
			}
			body, err := json.Marshal(map[string]any{"data": map[string]any{s.mutation: value}})
			if err != nil {
				return nil, err
			}
			return githubMarkerObjectResponse(resp, body), nil
		}
		if more == "false" {
			return nil, nil
		}
		cursor, ok := page.text("endCursor")
		if !ok || cursor == "" || variables["cursor"] == cursor {
			return nil, errGitHubMarkerMalformed
		}
		variables["cursor"] = cursor
	}
	return nil, errGitHubMarkerBound
}

func prepareGitHubWorkflowMarker(ctx context.Context, repo, workflow string, fields githubMarkerObject, read githubMarkerRead) (*githubWriteMarker, error) {
	ref, ok := fields.mutableText("ref", false)
	if !ok || ref == "" || !githubMarkerSafeSegment(workflow) {
		return nil, nil
	}
	var inputs githubMarkerObject
	for key, raw := range fields {
		if !strings.EqualFold(key, "inputs") {
			continue
		}
		inputs = githubMarkerDecodeObject(raw)
		if key != "inputs" || inputs == nil {
			return nil, nil
		}
	}
	for key := range inputs {
		if strings.EqualFold(key, "request_id") {
			return nil, nil
		}
	}
	if inputs == nil {
		inputs = make(githubMarkerObject)
	}
	root := repo + "/actions/workflows/" + workflow
	const workflowDir = ".github/workflows/"
	filename := workflow
	if workflowID, numeric := githubMarkerPositiveID(workflow); numeric {
		_, body, err := githubMarkerReadJSON(ctx, read, http.MethodGet, root, nil, nil)
		if err != nil {
			return nil, err
		}
		obj := githubMarkerDecodeObject(body)
		id, idOK := obj.id("id")
		path, pathOK := obj.text("path")
		var inDir bool
		filename, inDir = strings.CutPrefix(path, workflowDir)
		if !idOK || id != workflowID || !pathOK || !inDir || !githubMarkerSafeSegment(filename) {
			return nil, errGitHubMarkerMalformed
		}
	}
	if !githubMarkerSafeSegment(filename) || (!strings.HasSuffix(filename, ".yml") && !strings.HasSuffix(filename, ".yaml")) {
		return nil, nil
	}
	_, body, err := githubMarkerReadJSON(ctx, read, http.MethodGet, repo+"/contents/"+workflowDir+filename, url.Values{"ref": {ref}}, nil)
	if err != nil {
		return nil, err
	}
	content := githubMarkerDecodeObject(body)
	encoding, encodingOK := content.text("encoding")
	encoded, contentOK := content.text("content")
	if !encodingOK || encoding != "base64" || !contentOK {
		return nil, errGitHubMarkerMalformed
	}
	if len(encoded) > base64.StdEncoding.EncodedLen(githubMarkerBodyLimit)+2048 {
		return nil, errGitHubMarkerBound
	}
	config, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || !utf8.Valid(config) {
		return nil, errGitHubMarkerMalformed
	}
	if len(config) > githubMarkerBodyLimit {
		return nil, errGitHubMarkerBound
	}
	title, err := githubMarkerWorkflowTitle(config)
	if err != nil || title == nil {
		return nil, err
	}
	branch, isHead := strings.CutPrefix(ref, "refs/heads/")
	if !isHead {
		branch = strings.TrimPrefix(ref, "refs/tags/")
	}
	list := githubMarkerList{
		path: root + "/runs", envelope: "workflow_runs", field: "display_title",
		query: url.Values{"event": {"workflow_dispatch"}, "branch": {branch}},
		scope: func(obj githubMarkerObject) (bool, error) {
			event, eventOK := obj.text("event")
			head, headOK := obj.text("head_branch")
			if !eventOK || !headOK {
				return false, errGitHubMarkerMalformed
			}
			return event == "workflow_dispatch" && head == branch, nil
		},
	}
	return &githubWriteMarker{
		mark: func(marker string) ([]byte, error) {
			markedInputs, err := json.Marshal(inputs.withText("request_id", marker))
			if err != nil {
				return nil, err
			}
			result := maps.Clone(fields)
			result["inputs"] = markedInputs
			return json.Marshal(result)
		},
		lookup: func(ctx context.Context, marker string) (*http.Response, error) {
			return list.find(ctx, read, title(marker))
		},
	}, nil
}

var (
	githubMarkerRunDirect = regexp.MustCompile(`\$\{\{\s*(?:inputs\.request_id|github\.event\.inputs\.request_id)\s*\}\}`)
	githubMarkerRunFormat = regexp.MustCompile(`^\$\{\{\s*(?:inputs\.request_id\s*&&\s*)?format\(\s*'([^'{}]*\{0\}[^'{}]*)'\s*,\s*inputs\.request_id\s*\)\s*(?:\|\|\s*''\s*)?\}\}$`)
	githubMarkerRunNamed  = regexp.MustCompile(`^\$\{\{\s*(?:inputs\.request_id\s*&&\s*)?format\(\s*'([^'{}]*\{0\}[^'{}]*\{1\}[^'{}]*)'\s*,\s*github\.workflow\s*,\s*inputs\.request_id\s*\)\s*(?:\|\|\s*''\s*)?\}\}$`)
)

// Only render run names whose full display_title can be computed exactly.
// A reference inside an arbitrary Actions expression does not prove exposure.
func githubMarkerWorkflowTitle(config []byte) (func(string) string, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(config))
	var doc, extra yaml.Node
	if decoder.Decode(&doc) != nil || len(doc.Content) != 1 || decoder.Decode(&extra) != io.EOF {
		return nil, errGitHubMarkerMalformed
	}
	workflow := doc.Content[0]
	input, err := githubMarkerYAMLPath(workflow, "on", "workflow_dispatch", "inputs", "request_id", "type")
	if err != nil || input == nil || input.Kind != yaml.ScalarNode || input.Value != "string" {
		return nil, err
	}
	runName, err := githubMarkerYAMLPath(workflow, "run-name")
	if err != nil || runName == nil || runName.Kind != yaml.ScalarNode || runName.Tag != "!!str" {
		return nil, err
	}
	template := strings.TrimSpace(runName.Value)
	parts := githubMarkerRunDirect.Split(template, -1)
	if len(parts) > 1 {
		for _, literal := range parts {
			if strings.Contains(literal, "${{") {
				return nil, nil
			}
		}
		return func(marker string) string { return strings.Join(parts, marker) }, nil
	}
	if match := githubMarkerRunFormat.FindStringSubmatch(template); match != nil {
		return func(marker string) string { return strings.TrimSpace(strings.Replace(match[1], "{0}", marker, 1)) }, nil
	}
	if match := githubMarkerRunNamed.FindStringSubmatch(template); match != nil {
		name, err := githubMarkerYAMLPath(workflow, "name")
		if err != nil || name == nil || name.Kind != yaml.ScalarNode || name.Tag != "!!str" || name.Value == "" {
			return nil, err
		}
		return func(marker string) string {
			return strings.TrimSpace(strings.NewReplacer("{0}", name.Value, "{1}", marker).Replace(match[1]))
		}, nil
	}
	return nil, nil
}

func githubMarkerYAMLPath(node *yaml.Node, path ...string) (*yaml.Node, error) {
	for _, part := range path {
		if node == nil || node.Kind != yaml.MappingNode {
			return nil, nil
		}
		var next *yaml.Node
		for i := 0; i < len(node.Content); i += 2 {
			key := node.Content[i]
			if key.Tag == "!!merge" {
				return nil, nil
			}
			if key.Kind != yaml.ScalarNode || key.Value != part {
				continue
			}
			if next != nil {
				return nil, errGitHubMarkerMalformed
			}
			next = node.Content[i+1]
		}
		node = next
	}
	return node, nil
}
