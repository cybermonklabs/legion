// packages/envoy/internal/cipher/proxy/github_keyed_look.go
// The reads a claimer makes of what an earlier attempt of a write made (github_keyed.go's
// resolve), each with the credential the write was sent with, through the same transport: a
// marker-class write's target list, newest pages first, for an object whose text ends with the
// attempt's marker; a rerun's run, for a start after the attempt's first send; a workflow
// dispatch's runs, for one whose title holds the attempt's id. A read GitHub does not answer with
// what was asked is an error, never a "found nothing", and so is a read that stops at its bound
// (keyedPages pages) with pages left unread (errKeyedBound): a write sent again on such a read
// could be made twice.
package proxy

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// keyedPages bounds the pages of a list a read of an attempt reads, and keyedPage is how many
// items a page holds: GitHub's REST page of 100 comments has measured about 13 KB a comment.
const (
	keyedPages = 10
	keyedPage  = 20
)

// writeFound is what a read found an attempt made: the answer GitHub gives a write it made - its
// status and body - and the object it names.
type writeFound struct {
	status    int
	body      []byte
	objectURL string
}

// look reads what row's attempt made, by its write's look, under keyedReadBound. It answers nil
// where the read found nothing. A REST look reads the write's own repository, the path's second and
// third segments, which every REST row of a look names (/repos/{owner}/{repo}/...); a GraphQL write
// has no path to read and reads its mutation's subject.
func (t *githubKeyedTransport) look(out *http.Request, row store.GitHubWriteRow) (*writeFound, error) {
	ctx, cancel := t.clock.WithTimeout(out.Context(), keyedReadBound)
	defer cancel()
	if t.write.look == lookGraphQL {
		return t.findGraphQL(ctx, out)
	}
	since := row.FirstSent.Add(-keyedSkew).UTC().Format(time.RFC3339)
	s := t.write.segments
	repo := "/repos/" + s[1] + "/" + s[2]
	switch t.write.look {
	case lookIssueComments:
		return t.findInList(ctx, out, repo+"/issues/"+s[4]+"/comments", url.Values{"since": {since}}, false)
	case lookReviewComments:
		return t.findInList(ctx, out, repo+"/pulls/"+s[4]+"/comments", url.Values{"since": {since}, "sort": {"created"}, "direction": {"desc"}}, true)
	case lookReviews:
		return t.findInList(ctx, out, repo+"/pulls/"+s[4]+"/reviews", url.Values{}, false)
	case lookIssues:
		return t.findInList(ctx, out, repo+"/issues", url.Values{"since": {since}, "state": {"all"}, "sort": {"created"}, "direction": {"desc"}}, true)
	case lookCommitComments:
		return t.findInList(ctx, out, repo+"/commits/"+s[4]+"/comments", url.Values{}, false)
	case lookRunRestarted:
		return t.runRestarted(ctx, out, repo, s[5], row.FirstSent)
	case lookJobRestarted:
		var job struct {
			RunID int64 `json:"run_id"`
		}
		if err := t.readJSON(ctx, out, repo+"/actions/jobs/"+s[5], nil, &job); err != nil {
			return nil, err
		}
		if job.RunID == 0 {
			return nil, errKeyedRead
		}
		return t.runRestarted(ctx, out, repo, strconv.FormatInt(job.RunID, 10), row.FirstSent)
	case lookDispatchRun:
		return t.dispatchRun(ctx, out, repo, s[5], since)
	}
	return nil, nil
}

// findInList reads path's list for the object whose text (its body member) ends with the
// attempt's marker, a page of keyedPage at a time, newest first: page after page of a list GitHub
// answers newest first (newestFirst), and otherwise its first page, which says its last, and then
// from its last page back, keyedPages in all. A list longer than that read is errKeyedBound, not
// "found none": a page left unread could hold the object. So is a first page that is full and
// names no last page, since the list may go on past it.
func (t *githubKeyedTransport) findInList(ctx context.Context, out *http.Request, path string, query url.Values, newestFirst bool) (*writeFound, error) {
	query.Set("per_page", strconv.Itoa(keyedPage))
	read := func(page int) ([]json.RawMessage, int, *writeFound, error) {
		query.Set("page", strconv.Itoa(page))
		answer, err := t.read(ctx, out, http.MethodGet, path, query, nil)
		if err != nil {
			return nil, 0, nil, err
		}
		var items []json.RawMessage
		if json.Unmarshal(answer.body, &items) != nil {
			return nil, 0, nil, errKeyedRead
		}
		for _, item := range items {
			var object struct {
				Body *string `json:"body"`
				URL  string  `json:"url"`
			}
			if json.Unmarshal(item, &object) == nil && object.Body != nil && carriesMarker(*object.Body, t.attempt) {
				return items, 0, &writeFound{status: t.write.made, body: item, objectURL: object.URL}, nil
			}
		}
		return items, lastPage(answer.header), nil, nil
	}
	items, last, found, err := read(1)
	if err != nil || found != nil {
		return found, err
	}
	if newestFirst {
		for page := 2; page <= keyedPages && len(items) == keyedPage; page++ {
			if items, _, found, err = read(page); err != nil || found != nil {
				return found, err
			}
		}
		if len(items) == keyedPage {
			return nil, errKeyedBound
		}
		return nil, nil
	}
	if last == 1 && len(items) == keyedPage {
		return nil, errKeyedBound
	}
	for page := last; page >= 2 && page > last-keyedPages; page-- {
		if _, _, found, err = read(page); err != nil || found != nil {
			return found, err
		}
	}
	if last-keyedPages >= 2 {
		return nil, errKeyedBound
	}
	return nil, nil
}

// linkLast reads the last page a Link header names.
var linkLast = regexp.MustCompile(`<[^>]*[?&]page=([0-9]+)[^>]*>;\s*rel="last"`)

// lastPage is the last page a list's Link header names, or 1 where it names none.
func lastPage(header http.Header) int {
	if match := linkLast.FindStringSubmatch(header.Get("Link")); match != nil {
		if n, err := strconv.Atoi(match[1]); err == nil && n > 0 {
			return n
		}
	}
	return 1
}

// runRestarted reads run, a rerun's run, as made by the attempt where its latest attempt started
// after the attempt's first send less keyedSkew, and answers then as GitHub answers a rerun.
func (t *githubKeyedTransport) runRestarted(ctx context.Context, out *http.Request, repo, run string, firstSent time.Time) (*writeFound, error) {
	var read struct {
		RunStartedAt time.Time `json:"run_started_at"`
	}
	if err := t.readJSON(ctx, out, repo+"/actions/runs/"+run, nil, &read); err != nil {
		return nil, err
	}
	if read.RunStartedAt.Before(firstSent.Add(-keyedSkew)) {
		return nil, nil
	}
	return &writeFound{status: t.write.made, body: []byte("{}")}, nil
}

// workflowDispatch is a workflow dispatch's body: the ref and the inputs.
type workflowDispatch struct {
	Ref    string                     `json:"ref"`
	Inputs map[string]json.RawMessage `json:"inputs"`
}

// dispatchBody is the body a workflow dispatch's first attempt sends: the caller's, with the input
// request_id the attempt's id where the workflow at the dispatch's ref declares it
// (declaresRequestID) and the caller's inputs name none. A body it cannot read, a workflow it
// cannot read, and one that declares no request_id leave the body as it came: the attempt is then
// one no read can find, whose lost answer is answered unknown.
func (t *githubKeyedTransport) dispatchBody(out *http.Request, body []byte) []byte {
	var members map[string]json.RawMessage
	var dispatch workflowDispatch
	if json.Unmarshal(body, &members) != nil || json.Unmarshal(body, &dispatch) != nil || dispatch.Ref == "" {
		return body
	}
	if _, named := dispatch.Inputs["request_id"]; named {
		return body
	}
	s := t.write.segments
	ctx, cancel := t.clock.WithTimeout(out.Context(), keyedReadBound)
	defer cancel()
	if declares, err := t.declaresRequestID(ctx, out, "/repos/"+s[1]+"/"+s[2], s[5], dispatch.Ref); err != nil || !declares {
		return body
	}
	inputs := map[string]json.RawMessage{}
	maps.Copy(inputs, dispatch.Inputs)
	inputs["request_id"], _ = jsonText(t.attempt)
	var err error
	if members["inputs"], err = jsonText(inputs); err != nil {
		return body
	}
	keyed, err := jsonText(members)
	if err != nil {
		return body
	}
	return keyed
}

// dispatchRun reads the runs of workflow dispatched since the attempt's first send less
// keyedSkew, a page at a time, for the one whose title holds the attempt's id, where the workflow
// at the caller's ref declares request_id (the first attempt carried it then), and answers it as
// GitHub answers a dispatch, 204 with a body of no bytes, which the row keeps as such and a replay
// gives again (nil would read as an answer too large to keep). Runs past keyedPages full pages are
// errKeyedBound.
func (t *githubKeyedTransport) dispatchRun(ctx context.Context, out *http.Request, repo, workflow, since string) (*writeFound, error) {
	var dispatch workflowDispatch
	if json.Unmarshal(t.write.body, &dispatch) != nil || dispatch.Ref == "" {
		return nil, nil
	}
	if _, named := dispatch.Inputs["request_id"]; named {
		return nil, nil
	}
	declares, err := t.declaresRequestID(ctx, out, repo, workflow, dispatch.Ref)
	if err != nil || !declares {
		return nil, err
	}
	branch := strings.TrimPrefix(strings.TrimPrefix(dispatch.Ref, "refs/heads/"), "refs/tags/")
	for page := 1; page <= keyedPages; page++ {
		var listed struct {
			Runs []struct {
				DisplayTitle string `json:"display_title"`
			} `json:"workflow_runs"`
		}
		query := url.Values{"event": {"workflow_dispatch"}, "branch": {branch}, "created": {">=" + since},
			"per_page": {strconv.Itoa(keyedPage)}, "page": {strconv.Itoa(page)}}
		if err := t.readJSON(ctx, out, repo+"/actions/workflows/"+workflow+"/runs", query, &listed); err != nil {
			return nil, err
		}
		for _, run := range listed.Runs {
			if strings.Contains(run.DisplayTitle, t.attempt) {
				return &writeFound{status: t.write.made, body: []byte{}}, nil
			}
		}
		if len(listed.Runs) < keyedPage {
			return nil, nil
		}
	}
	return nil, errKeyedBound
}

// declaresRequestID reads workflow's file at ref (`GET /repos/{owner}/{repo}/contents/{path}`),
// first reading the path of a workflow named by its id (`GET .../actions/workflows/{id}`), and
// answers whether it takes a keyed dispatch (workflowTakesRequestID).
func (t *githubKeyedTransport) declaresRequestID(ctx context.Context, out *http.Request, repo, workflow, ref string) (bool, error) {
	path := ""
	if strings.HasSuffix(workflow, ".yml") || strings.HasSuffix(workflow, ".yaml") {
		path = ".github/workflows/" + workflow
	} else {
		var read struct {
			Path string `json:"path"`
		}
		if err := t.readJSON(ctx, out, repo+"/actions/workflows/"+workflow, nil, &read); err != nil {
			return false, err
		}
		if read.Path == "" {
			return false, errKeyedRead
		}
		path = read.Path
	}
	var file struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	if err := t.readJSON(ctx, out, repo+"/contents/"+path, url.Values{"ref": {ref}}, &file); err != nil {
		return false, err
	}
	if file.Encoding != "base64" {
		return false, errKeyedRead
	}
	text, err := base64.StdEncoding.DecodeString(file.Content)
	if err != nil {
		return false, errKeyedRead
	}
	return workflowTakesRequestID(text), nil
}

// workflowTakesRequestID says whether workflow, a workflow file, takes a keyed dispatch, as the
// relay's ghDeclaresRequestID reads one: it declares the input request_id under
// `on.workflow_dispatch.inputs` as a string, its type left out or string, and its top-level
// run-name carries `inputs.request_id` into the run's title, where a read of the dispatch looks for
// it. A workflow that declares the input without such a run-name is no keyed one: its run could
// never be found, and the input may mean something of its own. Nor is one that declares it of
// another type: GitHub would refuse the attempt's id with a 422 naming an input the caller never
// wrote. A file that does not parse takes none.
func workflowTakesRequestID(workflow []byte) bool {
	var document yaml.Node
	if yaml.Unmarshal(workflow, &document) != nil || len(document.Content) != 1 {
		return false
	}
	root := document.Content[0]
	if title := yamlMember(root, "run-name"); title == nil || title.Kind != yaml.ScalarNode || !strings.Contains(title.Value, "inputs.request_id") {
		return false
	}
	node := root
	for _, name := range []string{"on", "workflow_dispatch", "inputs", "request_id"} {
		if node = yamlMember(node, name); node == nil {
			return false
		}
	}
	kind := yamlMember(node, "type")
	return kind == nil || kind.Kind == yaml.ScalarNode && kind.Value == "string"
}

// yamlMember is the value of mapping's member name, or nil where mapping is no mapping or holds no
// such member.
func yamlMember(mapping *yaml.Node, name string) *yaml.Node {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == name {
			return mapping.Content[i+1]
		}
	}
	return nil
}

// findGraphQL reads the subject of a marker-class mutation's input, newest objects first, a page
// of keyedPage at a time back to keyedPages, for the object whose text ends with the attempt's
// marker, and answers the mutation's answer rebuilt from that object, read with the mutation's own
// selection of it. Objects left past keyedPages pages are errKeyedBound, and so is a search that
// found none where a node's nested connection has comments before those it read that could be the
// attempt's (carrying).
func (t *githubKeyedTransport) findGraphQL(ctx context.Context, out *http.Request) (*writeFound, error) {
	g := t.write.graphql
	search := g.input.search
	var before *string
	unread := false
	for range keyedPages {
		var data struct {
			Node map[string]json.RawMessage `json:"node"`
		}
		if err := t.readGraphQL(ctx, out, search.query, map[string]any{"id": g.input.subject, "page": keyedPage, "before": before}, &data); err != nil {
			return nil, err
		}
		var conn struct {
			PageInfo struct {
				HasPreviousPage bool   `json:"hasPreviousPage"`
				StartCursor     string `json:"startCursor"`
			} `json:"pageInfo"`
			Nodes []json.RawMessage `json:"nodes"`
		}
		subject := data.Node
		if search.via != "" {
			var held map[string]json.RawMessage
			if json.Unmarshal(data.Node[search.via], &held) != nil {
				return nil, errKeyedRead
			}
			subject = held
		}
		raw, ok := subject[search.conn]
		if !ok || json.Unmarshal(raw, &conn) != nil {
			return nil, errKeyedRead
		}
		for i := len(conn.Nodes) - 1; i >= 0; i-- {
			id, more := search.carrying(conn.Nodes[i], t.attempt, t.firstSent.Add(-keyedSkew))
			unread = unread || more
			if id != "" {
				var node struct {
					Node json.RawMessage `json:"node"`
				}
				if g.payload.selection != "" {
					query := "query($id: ID!) { node(id: $id) { ... on " + g.spec.object + " " + g.payload.selection + " } }"
					if err := t.readGraphQL(ctx, out, query, map[string]any{"id": id}, &node); err != nil {
						return nil, err
					}
					if len(node.Node) == 0 || string(node.Node) == "null" {
						return nil, errKeyedRead
					}
				}
				answer, err := g.answerWith(node.Node)
				if err != nil {
					return nil, err
				}
				return &writeFound{status: http.StatusOK, body: answer}, nil
			}
		}
		if !conn.PageInfo.HasPreviousPage {
			if unread {
				return nil, errKeyedBound
			}
			return nil, nil
		}
		cursor := conn.PageInfo.StartCursor
		before = &cursor
	}
	return nil, errKeyedBound
}

// carrying is the id of the object node holds whose text ends with attempt's marker, or "": the
// node itself, the first comment of a review thread (firstComment), or one of the objects of its
// nested connection (nested). For nested, more says the connection has objects before those read
// that could be the attempt's: it has earlier pages, and the oldest object read was made at or
// after since, the attempt's first send less keyedSkew, so an earlier one may be too.
func (s graphqlSearch) carrying(node json.RawMessage, attempt string, since time.Time) (id string, more bool) {
	type object struct {
		ID        string    `json:"id"`
		Body      *string   `json:"body"`
		CreatedAt time.Time `json:"createdAt"`
	}
	switch {
	case s.firstComment:
		var thread struct {
			ID       string `json:"id"`
			Comments struct {
				Nodes []object `json:"nodes"`
			} `json:"comments"`
		}
		if json.Unmarshal(node, &thread) == nil && len(thread.Comments.Nodes) > 0 && thread.Comments.Nodes[0].Body != nil && carriesMarker(*thread.Comments.Nodes[0].Body, attempt) {
			return thread.ID, false
		}
	case s.nested != "":
		var holder map[string]struct {
			PageInfo struct {
				HasPreviousPage bool `json:"hasPreviousPage"`
			} `json:"pageInfo"`
			Nodes []object `json:"nodes"`
		}
		if json.Unmarshal(node, &holder) != nil {
			return "", false
		}
		read := holder[s.nested]
		for _, o := range read.Nodes {
			if o.Body != nil && carriesMarker(*o.Body, attempt) {
				return o.ID, false
			}
		}
		return "", read.PageInfo.HasPreviousPage && len(read.Nodes) > 0 && !read.Nodes[0].CreatedAt.Before(since)
	default:
		var o object
		if json.Unmarshal(node, &o) == nil && o.Body != nil && carriesMarker(*o.Body, attempt) {
			return o.ID, false
		}
	}
	return "", false
}

// readAnswer is a read's answer: its header and its body.
type readAnswer struct {
	header http.Header
	body   []byte
}

// read sends one read of what an attempt made to GitHub's API with the credential, the user agent
// and the API version out carries, through t.reads, which leaves the write's call line alone, and
// answers it where GitHub answered 200 with a body within keyedBodyBound, and errKeyedRead
// otherwise.
func (t *githubKeyedTransport) read(ctx context.Context, out *http.Request, method, path string, query url.Values, body []byte) (readAnswer, error) {
	target := &url.URL{Scheme: out.URL.Scheme, Host: out.URL.Host, Path: path}
	if query != nil {
		target.RawQuery = query.Encode()
	}
	request, err := http.NewRequestWithContext(ctx, method, target.String(), bytes.NewReader(body))
	if err != nil {
		return readAnswer{}, err
	}
	if body == nil {
		request.Body, request.ContentLength = http.NoBody, 0
	} else {
		request.Header.Set("Content-Type", "application/json")
	}
	request.Host = out.Host
	for _, name := range []string{"Authorization", "User-Agent", "X-Github-Api-Version"} {
		if values := out.Header.Values(name); len(values) > 0 {
			request.Header[name] = append([]string(nil), values...)
		}
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	answer, err := t.reads.RoundTrip(request)
	if err != nil {
		return readAnswer{}, err
	}
	defer answer.Body.Close()
	kept, rest, err := readBounded(answer.Body, keyedBodyBound)
	if err != nil {
		return readAnswer{}, err
	}
	if answer.StatusCode != http.StatusOK || rest != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(answer.Body, keyedBodyBound))
		return readAnswer{}, readRefused(answer.StatusCode)
	}
	return readAnswer{header: answer.Header, body: kept}, nil
}

// readRefused is a read GitHub answered with a status that is no 200.
type readRefused int

func (s readRefused) Error() string { return "GitHub answered the read " + strconv.Itoa(int(s)) }

// keyedReadLines is the transport a keyed write's reads go through (githubKeyedTransport.reads):
// below the status recorder, so the write's own line keeps its upstream status and rate limit,
// and writing for each read, once it has GitHub's answer or none, a call line of its own (line).
type keyedReadLines struct {
	base http.RoundTripper
	line func(read *http.Request, status int, rate githubRate)
}

func (t *keyedReadLines) RoundTrip(read *http.Request) (*http.Response, error) {
	answer, err := t.base.RoundTrip(read)
	status, rate := 0, githubRate{}
	if answer != nil {
		status, rate = answer.StatusCode, githubRateOf(answer.Header)
	}
	t.line(read, status, rate)
	return answer, err
}

// writeLookupFields is the call line of one read a keyed write made of what an earlier attempt of
// it made: the call's own answer id, grant, caller, secret and slot, the read's method, path and
// route (githubRoute's), GitHub's status as both the line's status and its upstream_status (0 and
// none for a read GitHub did not answer), the call's account, the attempt it read for, the
// rate-limit headers GitHub answered it with, and write_lookup, which tells it from the call's own
// line.
func (s *Server) writeLookupFields(id string, c call, read *http.Request, status int, rate githubRate, result *boundResult) []any {
	c.route = githubRoute(read.Method, read.URL.Path, githubGraphQL{})
	fields := append(s.callFields(id, c, read, status, ""), "write_lookup", true)
	if status != 0 {
		fields = append(fields, "upstream_status", status)
	}
	fields = append(fields, result.account.callFields()...)
	if result.writeAttempt != "" {
		fields = append(fields, "write_attempt", result.writeAttempt)
	}
	return answer.ClipFields(append(fields, rate.fields()...))
}

// readJSON is read of GET path as JSON into v.
func (t *githubKeyedTransport) readJSON(ctx context.Context, out *http.Request, path string, query url.Values, v any) error {
	answer, err := t.read(ctx, out, http.MethodGet, path, query, nil)
	if err != nil {
		return err
	}
	if json.Unmarshal(answer.body, v) != nil {
		return errKeyedRead
	}
	return nil
}

// readGraphQL sends query with variables to /graphql as a read, and reads its data into v. An
// answer with errors is an error: what was asked was not answered.
func (t *githubKeyedTransport) readGraphQL(ctx context.Context, out *http.Request, query string, variables map[string]any, v any) error {
	body, err := jsonText(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return err
	}
	answer, err := t.read(ctx, out, http.MethodPost, "/graphql", nil, body)
	if err != nil {
		return err
	}
	var read struct {
		Data   json.RawMessage   `json:"data"`
		Errors []json.RawMessage `json:"errors"`
	}
	if json.Unmarshal(answer.body, &read) != nil || len(read.Errors) > 0 || json.Unmarshal(read.Data, v) != nil {
		return errKeyedRead
	}
	return nil
}
