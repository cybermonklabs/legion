//go:build testhooks

package going

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// GoingArgumentError is the refusal of a call the action's own schema does not accept, raised
// before any request.
type GoingArgumentError struct {
	Action string
	Reason string
}

func (e GoingArgumentError) Error() string {
	return fmt.Sprintf("%s: %s", e.Action, e.Reason)
}

func (s *Server) GoingCandidateRead(ctx context.Context, doer core.GoingDoer, caller model.Actor, name string, raw json.RawMessage) (agentwire.CallAnswer, error) {
	var visibility []byte
	visible := func(keys []string) (map[string]bool, error) {
		if visibility == nil {
			viewer, err := s.ViewerOf(ctx, caller)
			if err != nil {
				return nil, err
			}
			visibility = access.VisibilityArgument(viewer)
		}
		return (&PlanBackend{Q: s.Deps.Store.Pool, visibility: visibility}).VisibleIssues(ctx, keys)
	}
	return s.GoingReadCandidates(ctx, doer, name, raw, visible)
}

func (s *Server) GoingReadCandidates(ctx context.Context, doer core.GoingDoer, name string, raw json.RawMessage, visible func([]string) (map[string]bool, error)) (agentwire.CallAnswer, error) {
	tool, ok := goingtools.Lookup(name)
	if !ok {
		return agentwire.CallAnswer{}, GoingArgumentError{Action: name, Reason: "no candidate read of that name"}
	}
	refuse := func(reason string) (agentwire.CallAnswer, error) {
		return agentwire.CallAnswer{}, GoingArgumentError{Action: name, Reason: reason}
	}
	args, err := goingtools.DecodeArguments(raw)
	if err != nil || json.Unmarshal(raw, new(any)) != nil {
		return refuse("arguments must be an object")
	}
	if reason := core.CheckGoingArguments(tool.Spec.Arguments, args); reason != "" {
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
	issue, project, artifact, ref := args.Text("issue"), args.Text("project"), args.Text("artifact"), args.Text("ref")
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
		query := url.Values{"q": {args.Text("query")}}
		if project != "" {
			query.Set("project", project)
		}
		for _, field := range tool.Spec.Arguments {
			if field.Name != "limit" && field.Name != "offset" {
				continue
			}
			if value, named := args.Number(field.Name); named {
				number := strconv.FormatFloat(value, 'f', -1, 64)
				if _, err := strconv.Atoi(number); err != nil || field.Min != nil && value < *field.Min || field.Max != nil && value > *field.Max {
					return refuse(field.Name + " must be a whole number within its bounds")
				}
				query.Set(field.Name, number)
			}
		}
		if kinds, ok := goingtools.ArgumentList[string](args["kind"]); ok {
			if len(kinds) == 0 || len(kinds) > 2 {
				return refuse("name one or both candidate kinds: issue and document")
			}
			for _, kind := range kinds {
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
		named, ok := text.ParseRef(ref, s.Deps.Origins)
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
		answer, err := get(goingtools.Issues, nil, url.Values{"ref": {issue}, "limit": {"2"}})
		if err != nil || answer.Status != http.StatusOK || answer.Cut {
			return answer, err
		}
		var linked struct{ Items []struct{ Key string } }
		if err := json.Unmarshal(answer.Body, &linked); err != nil {
			return agentwire.CallAnswer{}, err
		}
		if status := goingMatchStatus(len(linked.Items)); status != http.StatusOK {
			return agentwire.CallAnswer{Status: status}, nil
		}
		if issue = linked.Items[0].Key; !text.IsIssueKey(issue) {
			return agentwire.CallAnswer{}, errors.New("issue reference did not resolve to an issue key")
		}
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
		if issue == "" || project != "" || artifact != "" || args.Given("message") || args.Given("events") || args.Picks("all_events", goingtools.GuardTrue{}) || args.Picks("history", goingtools.GuardTrue{}) || args.Given("view") || args.Given("references") || args.Given("offset") {
			return refuse("candidate issue reads name one issue or its children")
		}
		query := url.Values{"exclude": {"artifacts"}}
		if children {
			query.Set("include", "children")
		}
		answer, err := get(goingtools.Issue, map[string]string{"key": issue}, query)
		if err != nil || answer.Status != http.StatusOK || answer.Cut || !children {
			return answer, err
		}
		return goingVisibleCandidateChildren(answer, visible)
	}

	version := ""
	if number, present := args.Number("version"); present {
		version = strconv.FormatFloat(number, 'f', -1, 64)
		if n, err := strconv.Atoi(version); err != nil || n < 1 || pinned != 0 && n != pinned {
			return refuse("name one positive document version")
		}
	} else if pinned != 0 {
		version = strconv.Itoa(pinned)
	}
	blocks := args.Picks("blocks", goingtools.GuardTrue{})
	if version != "" && blocks {
		return refuse("blocks lists the live document's blocks")
	}
	id := artifact
	if issue != "" || project != "" {
		if artifact == "" && issue != "" {
			artifact = "spec"
		}
		if artifact == "" || artifact == "." || artifact == ".." || strings.ContainsAny(artifact, `/\`) || project != "" && !core.ProjectKeyPattern.MatchString(project) {
			return refuse("name a document slug within its issue or project")
		}
		owner, pattern, owned := issue, goingtools.IssueDocuments, url.Values{"include_deleted": {"true"}}
		if project != "" {
			owner, pattern = project, goingtools.ProjectDocuments
			owned.Set("issue", "none")
		}
		record, answer, err := goingDocumentNamed(ctx, doer, goingCandidatePath(pattern, map[string]string{"key": owner}), artifact, owned)
		if err != nil || answer.Status != http.StatusOK || answer.Cut {
			return answer, err
		}
		if record.ID == "" {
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
	query := url.Values{"include": {"text"}}
	switch {
	case blocks:
		query.Set("include", "blocks")
	case version != "":
		query.Set("version", version)
	}
	answer, err := get(goingtools.Document, map[string]string{"id": canonical.String()}, query)
	if err != nil || answer.Status != http.StatusOK || answer.Cut {
		return answer, err
	}
	var candidate struct {
		Kind            string
		Markdown        *string
		SelectedVersion map[string]json.RawMessage `json:"selected_version"`
	}
	switch {
	case json.Unmarshal(answer.Body, &candidate) != nil || candidate.Kind != "doc":
		return refuse("the candidate is not a document")
	case version == "":
		return answer, nil
	case candidate.Markdown == nil || candidate.SelectedVersion == nil:
		return refuse("the candidate is not a document version")
	}
	if candidate.SelectedVersion["markdown"], err = json.Marshal(candidate.Markdown); err != nil {
		return agentwire.CallAnswer{}, err
	}
	answer.Body, err = json.Marshal(candidate.SelectedVersion)
	answer.ETag = ""
	return answer, err
}

type goingNamedDocument struct {
	ID, Slug, Name, Kind string
	DeletedAt            *time.Time `json:"deleted_at"`
}

// goingDocuments reads each page of the documents at address. The next of a page is the address of the page after it.
func goingDocuments(ctx context.Context, doer core.GoingDoer, address string, query url.Values) ([]goingNamedDocument, agentwire.CallAnswer, error) {
	query = maps.Clone(query)
	query.Set("limit", strconv.Itoa(routing.MaxListLimit))
	var rows []goingNamedDocument
	for {
		answer, err := goingGetCandidate(ctx, doer, address, query)
		if err != nil || answer.Status != http.StatusOK || answer.Cut {
			return nil, answer, err
		}
		var page dispatchwire.List[goingNamedDocument]
		if err := json.Unmarshal(answer.Body, &page); err != nil {
			return nil, agentwire.CallAnswer{}, fmt.Errorf("decode the documents of %s: %w", address, err)
		}
		rows = append(rows, page.Items...)
		if page.Next == nil {
			return rows, agentwire.CallAnswer{Status: answer.Status, ContentType: answer.ContentType}, nil
		}
		address, query = *page.Next, nil
	}
}

func goingDocumentNamed(ctx context.Context, doer core.GoingDoer, address, reference string, owned url.Values) (goingNamedDocument, agentwire.CallAnswer, error) {
	named := maps.Clone(owned)
	named.Set("slug", reference)
	matches, answer, err := goingDocuments(ctx, doer, address, named)
	if at := slices.IndexFunc(matches, func(row goingNamedDocument) bool { return row.Slug == reference }); at >= 0 {
		matches = matches[at : at+1]
	} else if len(matches) != 0 {
		var standing []goingNamedDocument
		standing, answer, err = goingDocuments(ctx, doer, address, owned)
		matches = slices.DeleteFunc(standing, func(row goingNamedDocument) bool { return row.Kind != "doc" || row.Name != reference })
	}
	if err != nil || answer.Status != http.StatusOK || answer.Cut {
		return goingNamedDocument{}, answer, err
	}
	status := goingMatchStatus(len(matches))
	if status == http.StatusOK && matches[0].DeletedAt != nil {
		status = http.StatusGone
	}
	if status != http.StatusOK {
		return goingNamedDocument{}, agentwire.CallAnswer{Status: status}, nil
	}
	return matches[0], answer, nil
}

func goingMatchStatus(matches int) int {
	switch matches {
	case 0:
		return http.StatusNotFound
	case 1:
		return http.StatusOK
	}
	return http.StatusBadRequest
}

func goingVisibleCandidateChildren(answer agentwire.CallAnswer, visible func([]string) (map[string]bool, error)) (agentwire.CallAnswer, error) {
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
	keys := make([]string, len(children))
	for i, child := range children {
		keys[i] = child.Key
	}
	allowed, err := visible(keys)
	if err != nil {
		return agentwire.CallAnswer{}, err
	}
	kept := children[:0]
	for _, child := range children {
		if allowed[child.Key] {
			kept = append(kept, child)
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

func (*Server) GoingPeopleCandidates(ctx context.Context, doer core.GoingDoer, query string, limit int) (agentwire.CallAnswer, error) {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" || limit < 1 || limit > 50 {
		return agentwire.CallAnswer{}, errors.New("people candidates need a query and a limit from 1 to 50")
	}
	people, answer, err := core.GoingPeople(func(page url.Values) (agentwire.CallAnswer, error) {
		return goingGetCandidate(ctx, doer, goingtools.People, page)
	})
	if err != nil || answer.Status != http.StatusOK || answer.Cut {
		return answer, err
	}
	matched := make([]core.DirectoryPerson, 0, min(limit, len(people)))
	for _, person := range people {
		if !strings.Contains(strings.ToLower(person.Email), query) && (person.Name == nil || !strings.Contains(strings.ToLower(*person.Name), query)) {
			continue
		}
		if len(matched) == limit {
			answer.Cut = true
			break
		}
		matched = append(matched, person)
	}
	answer.Body, err = json.Marshal(matched)
	return answer, err
}

func goingCandidatePath(pattern string, values map[string]string) string {
	for name, value := range values {
		pattern = fillPlaceholder(pattern, name, value)
	}
	return pattern
}

func goingGetCandidate(ctx context.Context, doer core.GoingDoer, path string, query url.Values) (agentwire.CallAnswer, error) {
	if encoded := query.Encode(); encoded != "" {
		join := "?"
		if strings.Contains(path, "?") {
			join = "&"
		}
		path += join + encoded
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
