package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func (s *server) goingCandidateRead(ctx context.Context, doer GoingDoer, caller model.Actor, name string, raw json.RawMessage) (agentwire.CallAnswer, error) {
	visible := func(keys []string) (map[string]bool, error) {
		viewer, err := s.viewerOf(ctx, caller)
		if err != nil {
			return nil, err
		}
		rows, err := s.deps.Store.Pool.Query(ctx, `
			select candidate.key from unnest($1::text[]) as candidate(key)
			where `+access.IssueProjectClause("candidate.key", "$2"), keys, access.VisibilityArgument(viewer))
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		allowed := make(map[string]bool, len(keys))
		for rows.Next() {
			var key string
			if err := rows.Scan(&key); err != nil {
				return nil, err
			}
			allowed[key] = true
		}
		return allowed, rows.Err()
	}
	complete := func(parent string, keys []string) (bool, error) {
		ctx := withRequestViewer(s.requestContext(ctx), caller)
		ctx = store.WithOwnerRules(ctx, "command split coverage", []store.OwnerRule{store.OwnerReadsAccess, store.OwnerWalksIssueTree})
		var same bool
		err := store.AsOwnerIn(ctx, s.deps.Store.Pool, store.OwnerWalksIssueTree, func(q store.Queryer) error {
			return q.QueryRow(ctx, `
				select array(select key from issues where parent_key = $1 order by key) =
				       array(select key from unnest($2::text[]) as shown(key) order by key)
			`, parent, keys).Scan(&same)
		})
		return same, err
	}
	return s.goingReadCandidates(ctx, doer, name, raw, visible, complete)
}

func (s *server) goingReadCandidates(ctx context.Context, doer GoingDoer, name string, raw json.RawMessage, visible func([]string) (map[string]bool, error), complete func(string, []string) (bool, error)) (agentwire.CallAnswer, error) {
	tool, ok := goingtools.Lookup(name)
	if !ok {
		return agentwire.CallAnswer{}, GoingArgumentError{Action: name, Reason: "no candidate read of that name"}
	}
	refuse := func(reason string) (agentwire.CallAnswer, error) {
		return agentwire.CallAnswer{}, GoingArgumentError{Action: name, Reason: reason}
	}
	var args map[string]any
	if err := json.Unmarshal(raw, &args); err != nil || args == nil {
		return refuse("arguments must be an object")
	}
	if reason := checkGoingArguments(tool.Spec.Arguments, args); reason != "" {
		return refuse(reason)
	}
	get := func(pattern string, path map[string]string, query url.Values) (agentwire.CallAnswer, error) {
		for _, route := range tool.Routes {
			if route.Method == http.MethodGet && route.Pattern == pattern {
				return goingGetCandidate(ctx, doer, goingCandidatePath(pattern, path), query)
			}
		}
		return refuse("no installed candidate read for those arguments")
	}
	issue, _ := args["issue"].(string)
	project, _ := args["project"].(string)
	artifact, _ := args["artifact"].(string)
	ref, _ := args["ref"].(string)
	if _, atCut := args["as_of"]; atCut {
		return refuse("candidate reads use the current records, not as_of")
	}
	if ref != "" && (issue != "" || project != "" || artifact != "") {
		return refuse("name a reference or name a record, not both")
	}
	if issue != "" && project != "" {
		return refuse("name an issue or a project, not both")
	}

	switch name {
	case "dispatch_search":
		query := url.Values{"q": {args["query"].(string)}}
		if project != "" {
			query.Set("project", project)
		}
		for _, field := range tool.Spec.Arguments {
			if field.Name != "limit" && field.Name != "offset" {
				continue
			}
			if value, named := args[field.Name].(float64); named {
				number := strconv.FormatFloat(value, 'f', -1, 64)
				if _, err := strconv.Atoi(number); err != nil || field.Min != nil && value < *field.Min || field.Max != nil && value > *field.Max {
					return refuse(field.Name + " must be a whole number within its bounds")
				}
				query.Set(field.Name, number)
			}
		}
		if kinds, ok := args["kind"].([]any); ok {
			if len(kinds) == 0 || len(kinds) > 2 {
				return refuse("name one or both candidate kinds: issue and document")
			}
			for _, item := range kinds {
				kind := item.(string)
				if kind != "issue" && kind != "document" {
					return refuse("candidate search takes only issue and document kinds")
				}
				query.Add("kind", kind)
			}
		} else {
			query["kind"] = []string{"issue", "document"}
		}
		return get(goingtools.Search, nil, query)
	case "dispatch_read", "dispatch_doc_read":
	default:
		return refuse("no candidate read of that name")
	}

	var children bool
	var pinned int
	if ref != "" {
		named, ok := text.ParseRef(ref, s.deps.Origins)
		if !ok || name == "dispatch_read" && named.Kind != "issue" || name == "dispatch_doc_read" && named.Kind != "artifact" || named.Session != "" {
			return refuse("reference does not name a candidate of this tool")
		}
		issue, project = named.IssueKey, named.Project
		children = strings.HasSuffix(ref, "/children")
		if name == "dispatch_doc_read" {
			artifact = named.ID
			var valid bool
			pinned, valid = text.DocumentReferenceVersion(ref)
			if !valid {
				return refuse("document reference has an invalid version")
			}
		}
	}
	if issue != "" && !text.IsIssueKey(issue) {
		if _, _, ok := refs.ParseExternalRef(issue); !ok {
			return refuse("name an issue key or repository issue reference")
		}
		answer, err := get(goingtools.IssueResolve, nil, url.Values{"ref": {issue}})
		if err != nil || answer.Status != http.StatusOK || answer.Cut {
			return answer, err
		}
		var resolved issueRefResolved
		if json.Unmarshal(answer.Body, &resolved) != nil || !text.IsIssueKey(resolved.Key) {
			return agentwire.CallAnswer{}, errors.New("issue reference did not resolve to an issue key")
		}
		issue = resolved.Key
	}
	if issue != "" {
		allowed, err := visible([]string{issue})
		if err != nil {
			return agentwire.CallAnswer{}, err
		}
		if !allowed[issue] {
			return agentwire.CallAnswer{Status: http.StatusNotFound}, nil
		}
	}
	if name == "dispatch_read" {
		if issue == "" || project != "" || artifact != "" || args["message"] != nil || args["events"] != nil || args["all_events"] == true || args["history"] == true || args["view"] != nil {
			return refuse("candidate issue reads name one issue or its children")
		}
		query := url.Values{"exclude": {"artifacts"}}
		if children {
			query.Set("include", "children")
		}
		answer, err := get(goingtools.Issue, map[string]string{"key": issue}, query)
		if err != nil || answer.Status != http.StatusOK || answer.Cut {
			return answer, err
		}
		// Read current visibility again after the facing route returns. Its
		// issue detail read alone cannot attest the parent's project access.
		if children {
			return goingVisibleCandidateChildren(answer, issue, visible, complete)
		}
		allowed, err := visible([]string{issue})
		if err != nil {
			return agentwire.CallAnswer{}, err
		}
		if !allowed[issue] {
			return agentwire.CallAnswer{Status: http.StatusNotFound}, nil
		}
		return answer, nil
	}

	version := ""
	if number, present := args["version"].(float64); present {
		version = strconv.FormatFloat(number, 'f', -1, 64)
		if n, err := strconv.Atoi(version); err != nil || n < 1 || pinned != 0 && n != pinned {
			return refuse("name one positive document version")
		}
	} else if pinned != 0 {
		version = strconv.Itoa(pinned)
	}
	blocks := args["blocks"] == true
	if version != "" && blocks {
		return refuse("blocks lists the live document's blocks")
	}
	id := artifact
	if issue != "" || project != "" {
		if artifact == "" && issue != "" {
			artifact = "spec"
		}
		if artifact == "" || artifact == "." || artifact == ".." || strings.ContainsAny(artifact, `/\`) || project != "" && !projectKeyPattern.MatchString(project) {
			return refuse("name a document slug within its issue or project")
		}
		owner, pattern := issue, goingtools.IssueDocument
		if project != "" {
			owner, pattern = project, goingtools.ProjectDocument
		}
		answer, err := get(pattern, map[string]string{"key": owner, "slug": artifact}, nil)
		if err != nil || answer.Status != http.StatusOK || answer.Cut {
			return answer, err
		}
		var record struct{ ID, Kind string }
		if json.Unmarshal(answer.Body, &record) != nil || record.ID == "" {
			return agentwire.CallAnswer{}, errors.New("document owner read did not return a document ID")
		}
		if record.Kind != "doc" {
			return refuse("the candidate is not a document")
		}
		id = record.ID
	}
	canonical, err := uuid.Parse(id)
	if err != nil {
		return refuse("name a document by its ID or its owner and slug")
	}
	path := map[string]string{"id": canonical.String()}
	var query url.Values
	if version == "" {
		include := "text"
		if blocks {
			include = "blocks"
		}
		query = url.Values{"include": {include}}
	}
	if version == "" || issue == "" && project == "" {
		answer, err := get(goingtools.Document, path, query)
		if err != nil || answer.Status != http.StatusOK || answer.Cut {
			return answer, err
		}
		var candidate struct{ Kind string }
		if json.Unmarshal(answer.Body, &candidate) != nil || candidate.Kind != "doc" {
			return refuse("the candidate is not a document")
		}
		if version == "" {
			return answer, nil
		}
	}
	path["number"] = version
	answer, err := get(goingtools.DocumentVersion, path, nil)
	if err == nil && answer.Status == http.StatusOK && !strings.HasPrefix(answer.ContentType, "application/json") {
		return refuse("the candidate is not a document version")
	}
	return answer, err
}

func goingVisibleCandidateChildren(answer agentwire.CallAnswer, parent string, visible func([]string) (map[string]bool, error), complete func(string, []string) (bool, error)) (agentwire.CallAnswer, error) {
	var detail map[string]json.RawMessage
	if err := json.Unmarshal(answer.Body, &detail); err != nil {
		return agentwire.CallAnswer{}, err
	}
	var children []struct {
		Key    string `json:"key"`
		Title  string `json:"title"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(detail["children"], &children); err != nil {
		return agentwire.CallAnswer{}, err
	}
	if children == nil {
		return agentwire.CallAnswer{}, errors.New("the issue read did not enumerate its children")
	}
	keys := make([]string, 1, len(children)+1)
	keys[0] = parent
	for _, child := range children {
		keys = append(keys, child.Key)
	}
	allowed, err := visible(keys)
	if err != nil {
		return agentwire.CallAnswer{}, err
	}
	if !allowed[parent] {
		return agentwire.CallAnswer{Status: http.StatusNotFound}, nil
	}
	kept := children[:0]
	for _, child := range children {
		if allowed[child.Key] {
			kept = append(kept, child)
		}
	}
	if len(kept) == len(children) {
		answer.CompleteChildren, err = complete(parent, keys[1:])
		if err != nil {
			return agentwire.CallAnswer{}, err
		}
	}
	detail["children"], err = json.Marshal(kept)
	if err != nil {
		return agentwire.CallAnswer{}, err
	}
	answer.Body, err = json.Marshal(detail)
	answer.ETag = ""
	return answer, err
}

func (*server) goingPeopleCandidates(ctx context.Context, doer GoingDoer, query string, limit int) (agentwire.CallAnswer, []string, error) {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" || limit < 1 || limit > 50 {
		return agentwire.CallAnswer{}, nil, errors.New("people candidates need a query and a limit from 1 to 50")
	}
	answer, err := goingGetCandidate(ctx, doer, goingtools.People, nil)
	if err != nil || answer.Status != http.StatusOK || answer.Cut {
		return answer, nil, err
	}
	var people []directoryPerson
	if err := json.Unmarshal(answer.Body, &people); err != nil {
		return agentwire.CallAnswer{}, nil, err
	}
	selector := "?" + url.Values{"q": {query}, "limit": {strconv.Itoa(limit)}}.Encode()
	var paths []string
	matched := make([]directoryPerson, 0, min(limit, len(people)))
	for _, person := range people {
		if !strings.Contains(strings.ToLower(person.Email), query) && (person.Name == nil || !strings.Contains(strings.ToLower(*person.Name), query)) {
			continue
		}
		if len(matched) == limit {
			answer.Cut = true
			break
		}
		matched = append(matched, person)
		paths = append(paths, goingtools.People+"/"+url.PathEscape(person.Email)+selector)
	}
	answer.Body, err = json.Marshal(matched)
	answer.ETag = ""
	return answer, paths, err
}

func goingCandidatePath(pattern string, values map[string]string) string {
	for name, value := range values {
		pattern = strings.ReplaceAll(pattern, "{"+name+"}", url.PathEscape(value))
	}
	return pattern
}

func goingGetCandidate(ctx context.Context, doer GoingDoer, path string, query url.Values) (agentwire.CallAnswer, error) {
	if encoded := query.Encode(); encoded != "" {
		path += "?" + encoded
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	if err != nil {
		return agentwire.CallAnswer{}, err
	}
	response, err := doer.Do(request)
	if err != nil {
		return agentwire.CallAnswer{}, err
	}
	defer response.Body.Close()
	answer := agentwire.CallAnswer{Status: response.StatusCode}
	if answer.Status != http.StatusOK {
		return answer, nil
	}
	answer.ContentType = response.Header.Get("Content-Type")
	answer.ETag = response.Header.Get("ETag")
	body, err := io.ReadAll(io.LimitReader(response.Body, agentwire.CallBodyLimit+1))
	if err != nil {
		return agentwire.CallAnswer{}, err
	}
	if len(body) > agentwire.CallBodyLimit {
		answer.Cut = true
		return answer, nil
	}
	answer.Body = body
	return answer, nil
}
