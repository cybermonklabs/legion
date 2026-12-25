package api

import (
	"slices"
	"strings"
)

type contentSurface struct {
	name    string
	roots   []string
	project []string
	issue   []string
}

var contentSurfaceManifest = []contentSurface{
	{name: "conversations", roots: []string{"asks", "comments", "messages", "broadcasts", "inbox"}, project: []string{"asks"}, issue: []string{"asks", "comments", "messages"}},
	{name: "documents", roots: []string{"artifacts"}, project: []string{"artifacts"}, issue: []string{"artifacts"}},
	{name: "sessions", roots: []string{"agents", "known-sessions"}},
	{name: "events", roots: []string{"events"}, issue: []string{"events"}},
	{name: "search", roots: []string{"search", "search-results", "search-coverage", "search-records", "related-checks", "related-check-stats", "near-copy-checks", "definitions", "words"}, project: []string{"related", "related-searches", "near-copy-checks"}},
	{name: "going", roots: []string{"going", "going-actions", "going-requests", "going-runs"}},
	{name: "checks", roots: []string{"handoffs", "results"}, project: []string{"results", "spec-sources"}, issue: []string{"results", "checks", "handoffs", "decisions"}},
	{name: "architecture", project: []string{"architecture", "architecture-source", "architecture-sources", "architecture-sync", "architecture-syncs"}},
	{name: "project-metadata", project: []string{"access", "membership", "controller", "privacy-state", "delivery-rank", "default-assignee", "gated-steps", "default-repository", "proven-sessions", "role-holders", "role-holder-set", "role-holder-session-set", "exclusion-roster"}, issue: []string{"role-holders", "role-holder-set", "role-holder-session-set"}},
	{name: "legion", roots: []string{"legion", "delivery-rank"}, project: []string{"legion", "legion-outages"}, issue: []string{"legion"}},
	{name: "design-gates", roots: []string{"design-gate-changes"}, issue: []string{"design-gates"}},
}

var contentOwnState = []string{"state", "issues", "agents", "documents", "threads", "replies", "answers", "agreements", "reviews", "asks", "inbox", "marks", "definitions"}

func contentRouteOwners(route apiRoute) []string {
	path := strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/v1"), "/api/v2")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if strings.Contains(path, "~test") || strings.Contains(path, "/_test") {
		return []string{"test-hooks"}
	}
	if len(parts) >= 3 && parts[0] == "agents" && (parts[2] == "stream" || parts[2] == "interrupts") {
		return []string{"live-transport"}
	}
	if path == "/projects" || path == "/projects/{key}" {
		return []string{"project-metadata"}
	}
	if len(parts) >= 2 && parts[0] == "me" && slices.Contains(contentOwnState, parts[1]) {
		return []string{"user-issue-thread-state"}
	}
	if path == "/settings/architecture-sources" {
		return []string{"architecture"}
	}
	if path == "/settings/project-default-assignees" {
		return []string{"project-metadata"}
	}
	var owners []string
	for _, surface := range contentSurfaceManifest {
		if slices.Contains(surface.roots, parts[0]) ||
			(len(parts) >= 3 && parts[0] == "projects" && slices.Contains(surface.project, parts[2])) ||
			(len(parts) >= 3 && parts[0] == "issues" && slices.Contains(surface.issue, parts[2])) {
			owners = append(owners, surface.name)
		}
	}
	if len(owners) != 0 {
		return owners
	}
	if path == "/issues" || path == "/issues/{key}" || path == "/issues/{key}/tree" || path == "/issues/{key}/map" || path == "/issues/{key}/collaborators" {
		return []string{"issue-access-with-content-enrichment"}
	}
	switch path {
	case "/access/person", "/projects/{key}/membership":
		return []string{"project-metadata"}
	case "/access/projects/{key}/repositories":
		return []string{"sibling-repositories-graph-workflow"}
	}
	if len(parts) >= 3 && parts[0] == "issues" {
		switch parts[2] {
		case "summary", "claim", "status-change", "status-writes", "parent-approvals":
			return []string{"sibling-issue-access"}
		case "attestations", "pull-request-attestations", "constraints", "coverage", "lenses", "nodes", "plans", "proposed", "pull-requests", "references", "risks", "step-tasks", "steps":
			return []string{"sibling-repositories-graph-workflow"}
		case "subscribers":
			return []string{"live-transport"}
		}
	}
	if len(parts) >= 3 && parts[0] == "projects" {
		switch parts[2] {
		case "issues", "labels":
			return []string{"sibling-issue-access"}
		case "delivery", "pipeline", "plans":
			return []string{"sibling-repositories-graph-workflow"}
		}
	}
	switch parts[0] {
	case "access", "members", "people", "users", "credential-requests", "credential-grants", "machine-logins", "machine-login-lookups", "signins", "credentials", "whoami", "me":
		return []string{"sibling-issue-access"}
	case "repositories", "covered-repositories", "github", "delivery", "deploys", "deploy-runs", "priorities", "references", "reference-reads", "reference-targets", "block-links", "lenses", "lens-kinds", "nodes", "merge-window", "merge-bot", "workflow-changes", "ci-reconcile", "ci-reconcile-passes", "ci-verification", "session-groups", "session-moves":
		return []string{"sibling-repositories-graph-workflow"}
	case "", "openapi", "schema", "block-schema", "limits", "limit-set", "settings", "request-keys", "dashboard", "dashboard-builds", "server-processes", "source-maps", "health", "live", "ws", "markdown-file-round-trips", "markdown-round-trips", "markdown":
		return []string{"deployment-or-live-transport"}
	case "issues":
		if path == "/issues/resolve" {
			return []string{"sibling-issue-access"}
		}
	}
	return nil
}

func contentSecurityRoute(route apiRoute) bool {
	owners := contentRouteOwners(route)
	return len(owners) == 1 && !strings.HasPrefix(owners[0], "sibling-") && owners[0] != "test-hooks" && owners[0] != "live-transport" && owners[0] != "deployment-or-live-transport"
}
