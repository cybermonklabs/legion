package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const mcpRelatedPattern = "/api/v2/projects/{key}/related-searches"

var mcpReadPatterns = []string{
	"/api/v1/limits", "/api/v1/whoami", "/api/v1/asks/open", "/api/v1/issues", "/api/v1/issues/{key}",
	"/api/v1/issues/resolve",
	"/api/v1/issues/{key}/events", "/api/v1/issues/{key}/comments", "/api/v1/issues/{key}/messages/{id}",
	"/api/v1/issues/{key}/artifacts/{slug}", "/api/v1/projects/{key}/artifacts/{slug}", "/api/v1/projects/{key}/artifacts",
	"/api/v1/issues/{key}/artifacts/{slug}/text", "/api/v1/projects/{key}/artifacts/{slug}/text", "/api/v1/artifacts/{id}/text",
	"/api/v1/issues/{key}/artifacts/{slug}/blocks", "/api/v1/projects/{key}/artifacts/{slug}/blocks", "/api/v1/artifacts/{id}/blocks",
	"/api/v1/issues/{key}/artifacts/{slug}/versions/{number}", "/api/v1/projects/{key}/artifacts/{slug}/versions/{number}", "/api/v1/artifacts/{id}/versions/{number}",
	"/api/v1/artifacts/{id}", "/api/v1/artifacts/{id}/blocks/{block_id}", "/api/v1/asks/{id}", "/api/v1/comments/{id}", "/api/v1/messages/{id}",
	"/api/v1/comments/{id}/history", "/api/v1/messages/{id}/history", "/api/v1/issues/{key}/handoffs/{phase}/latest",
	"/api/v1/handoffs/{id}", "/api/v1/issues/{key}/handoffs", "/api/v1/issues/{key}/results", "/api/v1/projects/{key}/results",
	"/api/v1/agents/{session_id}/artifacts/{slug}", "/api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}",
	"/api/v1/search/results", "/api/v1/priorities", "/api/v2/agents/{session_id}/answers", "/api/v2/me/inbox", "/api/v2/projects",
	"/api/v2/issues/{key}/steps", "/api/v2/issues/{key}/tree", "/api/v2/projects/{key}/plans",
}

func (s *server) mcpReadCall(ctx context.Context, caller mcpCaller, name string, args map[string]any) (mcpRouteCall, error) {
	issue, project := mcpString(args, "issue"), mcpString(args, "project")
	if issue != "" {
		var err error
		issue, err = s.mcpResolveIssue(ctx, issue, mcpString(args, "as_of"))
		if err != nil {
			return mcpRouteCall{}, err
		}
		args["issue"] = issue
	}
	i := "/api/v1/issues/" + url.PathEscape(issue)
	p := "/api/v1/projects/" + url.PathEscape(project)
	var path string
	q := make(url.Values)
	if asOf := mcpString(args, "as_of"); asOf != "" {
		q.Set("as_of", asOf)
	}
	switch name {
	case "dispatch_read", "dispatch_doc_read":
		return s.mcpRecordRead(ctx, caller, name == "dispatch_doc_read", args, q)
	case "dispatch_search":
		path = "/api/v1/search/results"
		q.Set("q", mcpString(args, "query"))
		mcpQuery(q, args, "project", "kind", "limit", "offset")
	case "dispatch_related":
		delete(args, "project")
		body, err := json.Marshal(args)
		return mcpRouteCall{http.MethodPost, "/api/v2/projects/" + url.PathEscape(project) + "/related-searches", body, false}, err
	case "dispatch_issues":
		path = "/api/v1/issues"
		mcpQuery(q, args, "project", "status", "parent", "label", "updated_since", "route_status", "limit", "offset")
		if args["all"] != true {
			if q.Get("limit") == "" {
				q.Set("limit", "50")
			}
		} else if q.Get("limit") != "" || q.Get("offset") != "" {
			return mcpRouteCall{}, errors.New("all cannot be combined with limit or offset")
		}
		if project == "" {
			q.Set("order", "rank")
		}
		if values, ok := args["priority"].([]any); ok {
			for _, v := range values {
				if v == nil {
					q.Add("priority", unsetPriorityFilter)
				} else {
					q.Add("priority", fmt.Sprint(v))
				}
			}
		}
	case "dispatch_projects":
		path = "/api/v2/projects"
	case "dispatch_priorities":
		path = "/api/v1/priorities"
		mcpQuery(q, args, "project")
	case "dispatch_open_asks":
		path = "/api/v1/asks/open"
		if project != "" {
			q.Set("project", project)
		} else {
			q.Set("author_session", caller.session.String())
		}
	case "dispatch_answers":
		path = "/api/v2/agents/" + caller.session.String() + "/answers"
	case "dispatch_whoami":
		path = "/api/v1/whoami"
		q.Set("session", caller.session.String())
	case "dispatch_limits":
		path = "/api/v1/limits"
	case "dispatch_handoff_read":
		phase := mcpString(args, "phase")
		path = i + "/handoffs/" + url.PathEscape(phase) + "/latest"
		if version, ok := args["version"]; ok {
			return s.mcpHandoffVersion(ctx, i, phase, version)
		}
	case "dispatch_steps":
		path = "/api/v2/issues/" + url.PathEscape(issue) + "/steps"
	case "dispatch_plans":
		path = "/api/v2/projects/" + url.PathEscape(project) + "/plans"
		mcpQuery(q, args, "since", "until")
	case "dispatch_results":
		path = i + "/results"
		if project != "" {
			path = p + "/results"
		}
		mcpQuery(q, args, "check", "limit", "offset")
	case "dispatch_inbox":
		path = "/api/v2/me/inbox"
	default:
		return mcpRouteCall{}, errors.New("unknown Dispatch read tool")
	}
	return mcpGET(path, q), nil
}

func mcpGET(path string, query url.Values) mcpRouteCall {
	if len(query) != 0 {
		path += "?" + query.Encode()
	}
	return mcpRouteCall{method: http.MethodGet, path: path}
}

func mcpQuery(query url.Values, args map[string]any, keys ...string) {
	for _, key := range keys {
		switch value := args[key].(type) {
		case []any:
			for _, part := range value {
				query.Add(key, fmt.Sprint(part))
			}
		case nil:
		default:
			query.Set(key, fmt.Sprint(value))
		}
	}
}

func (s *server) mcpRecordRead(ctx context.Context, caller mcpCaller, document bool, args map[string]any, q url.Values) (mcpRouteCall, error) {
	issue, project, artifact := mcpString(args, "issue"), mcpString(args, "project"), mcpString(args, "artifact")
	var ref text.Ref
	if given := mcpString(args, "ref"); given != "" {
		var ok bool
		ref, ok = text.ParseRef(given, s.deps.Origins)
		if !ok || issue != "" || project != "" || artifact != "" {
			return mcpRouteCall{}, errors.New("name one valid Dispatch record reference")
		}
		if ref.Kind == "block" {
			ref.Kind = ref.Item
			if ref.Kind == "" {
				ref.Kind = "artifact"
			}
		}
		issue, project, artifact = ref.IssueKey, ref.Project, ref.Document
		if ref.Kind == "artifact" {
			artifact = ref.ID
		}
	}
	if id := mcpString(args, "message"); id != "" {
		q.Set("session", caller.session.String())
		return mcpGET("/api/v1/messages/"+url.PathEscape(id), q), nil
	}
	if !document {
		if id := ref.ID; id != "" {
			var path string
			switch ref.Kind {
			case "ask":
				path = "/api/v1/asks/"
			case "comment":
				path = "/api/v1/comments/"
			case "message":
				path = "/api/v1/issues/" + url.PathEscape(issue) + "/messages/"
			}
			if path != "" {
				path += url.PathEscape(id)
				if args["history"] == true && ref.Kind == "comment" {
					path += "/history"
				}
				if args["history"] == true && ref.Kind == "message" {
					path = "/api/v1/messages/" + url.PathEscape(id) + "/history"
				}
				return mcpGET(path, q), nil
			}
		}
	}
	owner := ""
	switch {
	case ref.Session != "":
		owner = "/api/v1/agents/" + url.PathEscape(ref.Session)
	case issue != "":
		owner = "/api/v1/issues/" + url.PathEscape(issue)
	case project != "":
		owner = "/api/v1/projects/" + url.PathEscape(project)
	default:
		return mcpRouteCall{}, errors.New("name an issue or a project record")
	}
	if ref.Kind == "log" || args["events"] != nil || args["all_events"] == true {
		mcpQuery(q, args, "events")
		if count := q.Get("events"); count != "" {
			q.Del("events")
			q.Set("limit", count)
		}
		return mcpGET(owner+"/events", q), nil
	}
	if ref.Kind == "comments" {
		return mcpGET(owner+"/comments", q), nil
	}
	if args["view"] == "plan" {
		q.Set("view", "plan")
		return mcpGET(strings.Replace(owner, "/v1/", "/v2/", 1)+"/tree", q), nil
	}
	if artifact == "" && !document {
		if issue == "" {
			owner += "/artifacts"
		}
		return mcpGET(owner, q), nil
	}
	if artifact == "" {
		if issue == "" {
			return mcpRouteCall{}, errors.New("name the project's document")
		}
		var summary struct {
			PrimaryArtifactID string `json:"primary_artifact_id"`
		}
		if err := s.readMCPJSON(ctx, mcpGET(owner, q), &summary); err != nil {
			return mcpRouteCall{}, err
		}
		if summary.PrimaryArtifactID == "" {
			return mcpRouteCall{}, errors.New("the issue has no primary document")
		}
		return mcpDocumentRead(ref, "/api/v1/artifacts/"+url.PathEscape(summary.PrimaryArtifactID), args, q)
	}
	path := owner + "/artifacts/" + url.PathEscape(artifact)
	if ref.Block != "" && !document && ref.Kind == "artifact" {
		var artifact struct {
			ID string `json:"id"`
		}
		if err := s.readMCPJSON(ctx, mcpGET(path, q), &artifact); err != nil {
			return mcpRouteCall{}, err
		}
		path = "/api/v1/artifacts/" + url.PathEscape(artifact.ID) + "/blocks/" + url.PathEscape(ref.Block)
	}
	if document {
		return mcpDocumentRead(ref, path, args, q)
	}
	return mcpGET(path, q), nil
}

func mcpDocumentRead(ref text.Ref, path string, args map[string]any, q url.Values) (mcpRouteCall, error) {
	version := ref.Pin
	if given, ok := args["version"].(float64); ok {
		if given < 1 || given > 2147483647 || given != float64(int(given)) || version != 0 {
			return mcpRouteCall{}, errors.New("name one valid document version")
		}
		version = int(given)
	}
	switch {
	case args["blocks"] == true && version != 0:
		return mcpRouteCall{}, errors.New("cannot list blocks of a pinned document")
	case args["blocks"] == true:
		path += "/blocks"
	case version != 0:
		path += "/versions/" + strconv.Itoa(version)
	case ref.Session == "":
		path += "/text"
	}
	return mcpGET(path, q), nil
}

func (s *server) readMCPJSON(ctx context.Context, call mcpRouteCall, value any) error {
	out, err := s.performMCPRoute(ctx, call, "")
	if err != nil {
		return err
	}
	if out.status != http.StatusOK {
		return fmt.Errorf("Dispatch returned HTTP %d: %.1024s", out.status, out.body.Bytes())
	}
	if out.size > out.body.Len() || json.Unmarshal(out.body.Bytes(), value) != nil {
		return errors.New("the Dispatch route did not return a complete record")
	}
	return nil
}

func (s *server) mcpResolveIssue(ctx context.Context, issue, asOf string) (string, error) {
	if text.IsIssueKey(issue) {
		return issue, nil
	}
	var resolved issueRefResolved
	q := url.Values{"ref": {issue}}
	if asOf != "" {
		q.Set("as_of", asOf)
	}
	err := s.readMCPJSON(ctx, mcpGET("/api/v1/issues/resolve", q), &resolved)
	return resolved.Key, err
}

func (s *server) mcpHandoffVersion(ctx context.Context, issue, phase string, version any) (mcpRouteCall, error) {
	var handoffs []model.HandoffSummary
	if err := s.readMCPJSON(ctx, mcpGET(issue+"/handoffs", nil), &handoffs); err != nil {
		return mcpRouteCall{}, err
	}
	for _, h := range handoffs {
		if h.Phase == phase && fmt.Sprint(h.Version) == fmt.Sprint(version) {
			return mcpGET("/api/v1/handoffs/"+url.PathEscape(h.ID), nil), nil
		}
	}
	return mcpRouteCall{}, fmt.Errorf("HANDOFF_NOT_FOUND: no %s handoff at version %v", phase, version)
}
