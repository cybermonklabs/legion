//go:build e2e

package main

import (
	"fmt"
	"net/http"
	"strings"
)

func init() {
	// These routes, or the source PUT the deletes seed with, read the repository through the
	// GitHub App, so each runs on fresh stacks that serve one.
	registerIdentifierGitHubEntries(
		"r01-put-api-v1-projects-key-architecture-sources-owner-repo-actor-id",
		"r01-put-api-v2-projects-key-architecture-sources-owner-repo-actor-id",
		"r01-delete-api-v1-projects-key-architecture-sources-owner-repo-actor-id",
		"r01-delete-api-v2-projects-key-architecture-sources-owner-repo-actor-id",
		"r01-put-api-v1-projects-key-spec-sources-owner-repo-actor-id",
		"r01-put-api-v1-settings-delivery-actor-id",
		"r01-put-api-v2-settings-delivery-actor-id",
	)
	// Each project a form of this entry configures stays configured, and every later write of a
	// Legion setting on the same stack reads each configured project's daemon (legion/intake.go
	// SettingsChanged): W and B store the lone-CR forms' settings, which H refuses, so those reads
	// would differ in a later entry's window unless the projects end with this entry's own stacks.
	registerIdentifierOwnStackEntries("r01-put-api-v1-projects-key-legion-daemon-actor-id")
	actorRowRegister([]actorRowSpec{
		{
			id:      "r01-post-api-v1-issues-key-artifacts-actor-id-json",
			method:  http.MethodPost,
			pattern: "/api/v1/issues/{key}/artifacts",
			field:   "actor.id",
			branch:  "json",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueUploadJSON("/api/v1") },
		},
		{
			id:      "r01-post-api-v1-issues-key-artifacts-form-actor-multipart-form",
			method:  http.MethodPost,
			pattern: "/api/v1/issues/{key}/artifacts",
			field:   "form:actor",
			branch:  "multipart-form",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueUploadMultipart("/api/v1", false) },
		},
		{
			id:      "r01-post-api-v1-issues-key-artifacts-q-actor-multipart-query",
			method:  http.MethodPost,
			pattern: "/api/v1/issues/{key}/artifacts",
			field:   "?actor",
			branch:  "multipart-query",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueUploadMultipart("/api/v1", true) },
		},
		{
			id:      "r01-post-api-v2-issues-key-artifacts-actor-id-json",
			method:  http.MethodPost,
			pattern: "/api/v2/issues/{key}/artifacts",
			field:   "actor.id",
			branch:  "json",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueUploadJSON("/api/v2") },
		},
		{
			id:      "r01-post-api-v2-issues-key-artifacts-form-actor-multipart-form",
			method:  http.MethodPost,
			pattern: "/api/v2/issues/{key}/artifacts",
			field:   "form:actor",
			branch:  "multipart-form",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueUploadMultipart("/api/v2", false) },
		},
		{
			id:      "r01-post-api-v1-projects-key-artifacts-actor-id-json",
			method:  http.MethodPost,
			pattern: "/api/v1/projects/{key}/artifacts",
			field:   "actor.id",
			branch:  "json",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildProjectUploadJSON("/api/v1") },
		},
		{
			id:      "r01-post-api-v1-projects-key-artifacts-form-actor-multipart-form",
			method:  http.MethodPost,
			pattern: "/api/v1/projects/{key}/artifacts",
			field:   "form:actor",
			branch:  "multipart-form",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildProjectUploadMultipart("/api/v1", false) },
		},
		{
			id:      "r01-post-api-v1-projects-key-artifacts-q-actor-multipart-query",
			method:  http.MethodPost,
			pattern: "/api/v1/projects/{key}/artifacts",
			field:   "?actor",
			branch:  "multipart-query",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildProjectUploadMultipart("/api/v1", true) },
		},
		{
			id:      "r01-post-api-v2-projects-key-artifacts-actor-id-json",
			method:  http.MethodPost,
			pattern: "/api/v2/projects/{key}/artifacts",
			field:   "actor.id",
			branch:  "json",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildProjectUploadJSON("/api/v2") },
		},
		{
			id:      "r01-post-api-v2-projects-key-artifacts-form-actor-multipart-form",
			method:  http.MethodPost,
			pattern: "/api/v2/projects/{key}/artifacts",
			field:   "form:actor",
			branch:  "multipart-form",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildProjectUploadMultipart("/api/v2", false) },
		},
		{
			id:      "r01-post-api-v1-agents-session-id-artifacts-actor-id-json",
			method:  http.MethodPost,
			pattern: "/api/v1/agents/{session_id}/artifacts",
			field:   "actor.id",
			branch:  "json",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildAgentUploadJSON("/api/v1") },
		},
		{
			id:      "r01-post-api-v1-agents-session-id-artifacts-form-actor-multipart-form",
			method:  http.MethodPost,
			pattern: "/api/v1/agents/{session_id}/artifacts",
			field:   "form:actor",
			branch:  "multipart-form",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildAgentUploadMultipart("/api/v1", false) },
		},
		{
			id:      "r01-post-api-v1-agents-session-id-artifacts-q-actor-multipart-query",
			method:  http.MethodPost,
			pattern: "/api/v1/agents/{session_id}/artifacts",
			field:   "?actor",
			branch:  "multipart-query",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildAgentUploadMultipart("/api/v1", true) },
		},
		{
			id:      "r01-post-api-v2-agents-session-id-artifacts-actor-id-json",
			method:  http.MethodPost,
			pattern: "/api/v2/agents/{session_id}/artifacts",
			field:   "actor.id",
			branch:  "json",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildAgentUploadJSON("/api/v2") },
		},
		{
			id:      "r01-post-api-v2-agents-session-id-artifacts-form-actor-multipart-form",
			method:  http.MethodPost,
			pattern: "/api/v2/agents/{session_id}/artifacts",
			field:   "form:actor",
			branch:  "multipart-form",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildAgentUploadMultipart("/api/v2", false) },
		},
		{
			id:      "r01-post-api-v1-artifacts-id-versions-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/artifacts/{id}/versions",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildArtifactVersionByID("/api/v1") },
		},
		{
			id:      "r01-post-api-v1-issues-key-artifacts-slug-versions-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/issues/{key}/artifacts/{slug}/versions",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueArtifactVersionBySlug() },
		},
		{
			id:      "r01-post-api-v1-projects-key-artifacts-slug-versions-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/projects/{key}/artifacts/{slug}/versions",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildProjectArtifactVersionBySlug() },
		},
		{
			id:      "r01-post-api-v2-artifacts-id-versions-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v2/artifacts/{id}/versions",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildArtifactVersionByID("/api/v2") },
		},
		{
			id:      "r01-post-api-v1-artifacts-id-edits-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/artifacts/{id}/edits",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildArtifactEditByID("/api/v1") },
		},
		{
			id:      "r01-post-api-v1-issues-key-artifacts-slug-edits-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/issues/{key}/artifacts/{slug}/edits",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueArtifactEditBySlug() },
		},
		{
			id:      "r01-post-api-v1-projects-key-artifacts-slug-edits-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/projects/{key}/artifacts/{slug}/edits",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildProjectArtifactEditBySlug() },
		},
		{
			id:      "r01-post-api-v2-artifacts-id-edits-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v2/artifacts/{id}/edits",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildArtifactEditByID("/api/v2") },
		},
		{
			id:      "r01-patch-api-v1-artifacts-id-actor-id",
			method:  http.MethodPatch,
			pattern: "/api/v1/artifacts/{id}",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildArtifactRename("/api/v1") },
		},
		{
			id:      "r01-patch-api-v2-artifacts-id-actor-id",
			method:  http.MethodPatch,
			pattern: "/api/v2/artifacts/{id}",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildArtifactRename("/api/v2") },
		},
		{
			id:      "r01-delete-api-v1-artifacts-id-actor-id",
			method:  http.MethodDelete,
			pattern: "/api/v1/artifacts/{id}",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildArtifactDelete("/api/v1") },
		},
		{
			id:      "r01-delete-api-v2-artifacts-id-actor-id",
			method:  http.MethodDelete,
			pattern: "/api/v2/artifacts/{id}",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildArtifactDelete("/api/v2") },
		},
		{
			id:      "r01-post-api-v1-artifacts-id-restores-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/artifacts/{id}/restores",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildArtifactRestore("/api/v1") },
		},
		{
			id:      "r01-post-api-v2-artifacts-id-restores-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v2/artifacts/{id}/restores",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildArtifactRestore("/api/v2") },
		},
		{
			id:      "r01-post-api-v1-artifacts-id-approval-requests-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/artifacts/{id}/approval-requests",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildApprovalRequest("/api/v1") },
		},
		{
			id:      "r01-post-api-v2-artifacts-id-approval-requests-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v2/artifacts/{id}/approval-requests",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildApprovalRequest("/api/v2") },
		},
		{
			id:      "r01-post-api-v1-artifacts-id-plan-reviews-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/artifacts/{id}/plan-reviews",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildPlanReview("/api/v1") },
		},
		{
			id:      "r01-post-api-v2-artifacts-id-plan-reviews-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v2/artifacts/{id}/plan-reviews",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildPlanReview("/api/v2") },
		},
		{
			id:      "r01-put-api-v1-projects-key-architecture-sources-owner-repo-actor-id",
			method:  http.MethodPut,
			pattern: "/api/v1/projects/{key}/architecture-sources/{owner}/{repo}",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildArchitectureSourcePut("/api/v1") },
		},
		{
			id:      "r01-put-api-v2-projects-key-architecture-sources-owner-repo-actor-id",
			method:  http.MethodPut,
			pattern: "/api/v2/projects/{key}/architecture-sources/{owner}/{repo}",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildArchitectureSourcePut("/api/v2") },
		},
		{
			id:      "r01-delete-api-v1-projects-key-architecture-sources-owner-repo-actor-id",
			method:  http.MethodDelete,
			pattern: "/api/v1/projects/{key}/architecture-sources/{owner}/{repo}",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildArchitectureSourceDelete("/api/v1") },
		},
		{
			id:      "r01-delete-api-v2-projects-key-architecture-sources-owner-repo-actor-id",
			method:  http.MethodDelete,
			pattern: "/api/v2/projects/{key}/architecture-sources/{owner}/{repo}",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildArchitectureSourceDelete("/api/v2") },
		},
		{
			id:      "r01-put-api-v1-projects-key-spec-sources-owner-repo-actor-id",
			method:  http.MethodPut,
			pattern: "/api/v1/projects/{key}/spec-sources/{owner}/{repo}",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildSpecSourcePut() },
		},
		{
			id:      "r01-post-api-v1-delivery-session-groups-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/delivery/session-groups",
			field:   "actor.id",
			branch:  "default",
			build: func(c *actorRowCase) identifierBuiltRequest {
				return c.buildSessionGroupCreate("/api/v1/delivery/session-groups")
			},
		},
		{
			id:      "r01-post-api-v2-session-groups-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v2/session-groups",
			field:   "actor.id",
			branch:  "default",
			build: func(c *actorRowCase) identifierBuiltRequest {
				return c.buildSessionGroupCreate("/api/v2/session-groups")
			},
		},
		{
			id:      "r01-patch-api-v1-delivery-session-groups-id-actor-id",
			method:  http.MethodPatch,
			pattern: "/api/v1/delivery/session-groups/{id}",
			field:   "actor.id",
			branch:  "default",
			build: func(c *actorRowCase) identifierBuiltRequest {
				return c.buildSessionGroupPatch("/api/v1/delivery/session-groups")
			},
		},
		{
			id:      "r01-patch-api-v2-session-groups-id-actor-id",
			method:  http.MethodPatch,
			pattern: "/api/v2/session-groups/{id}",
			field:   "actor.id",
			branch:  "default",
			build: func(c *actorRowCase) identifierBuiltRequest {
				return c.buildSessionGroupPatch("/api/v2/session-groups")
			},
		},
		{
			id:      "r01-delete-api-v1-delivery-session-groups-id-actor-id",
			method:  http.MethodDelete,
			pattern: "/api/v1/delivery/session-groups/{id}",
			field:   "actor.id",
			branch:  "default",
			build: func(c *actorRowCase) identifierBuiltRequest {
				return c.buildSessionGroupDelete("/api/v1/delivery/session-groups")
			},
		},
		{
			id:      "r01-delete-api-v2-session-groups-id-actor-id",
			method:  http.MethodDelete,
			pattern: "/api/v2/session-groups/{id}",
			field:   "actor.id",
			branch:  "default",
			build: func(c *actorRowCase) identifierBuiltRequest {
				return c.buildSessionGroupDelete("/api/v2/session-groups")
			},
		},
		{
			id:      "r01-post-api-v1-priorities-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/priorities",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildPriorityCreate("/api/v1/priorities") },
		},
		{
			id:      "r01-post-api-v2-priorities-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v2/priorities",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildPriorityCreate("/api/v2/priorities") },
		},
		{
			id:      "r01-patch-api-v1-priorities-id-actor-id",
			method:  http.MethodPatch,
			pattern: "/api/v1/priorities/{id}",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildPriorityPatch("/api/v1/priorities") },
		},
		{
			id:      "r01-patch-api-v2-priorities-id-actor-id",
			method:  http.MethodPatch,
			pattern: "/api/v2/priorities/{id}",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildPriorityPatch("/api/v2/priorities") },
		},
		{
			id:      "r01-delete-api-v1-priorities-id-actor-id",
			method:  http.MethodDelete,
			pattern: "/api/v1/priorities/{id}",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildPriorityDelete("/api/v1/priorities") },
		},
		{
			id:      "r01-delete-api-v2-priorities-id-actor-id",
			method:  http.MethodDelete,
			pattern: "/api/v2/priorities/{id}",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildPriorityDelete("/api/v2/priorities") },
		},
		{
			id:      "r01-post-api-v1-projects-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/projects",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildProjectCreate("/api/v1/projects") },
		},
		{
			id:      "r01-post-api-v2-projects-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v2/projects",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildProjectCreate("/api/v2/projects") },
		},
		{
			id:      "r01-put-api-v1-projects-key-controller-actor-id",
			method:  http.MethodPut,
			pattern: "/api/v1/projects/{key}/controller",
			field:   "actor.id",
			branch:  "default",
			build: func(c *actorRowCase) identifierBuiltRequest {
				return c.buildProjectControllerPut("/api/v1", credPersonalPerson)
			},
		},
		{
			id:      "r01-put-api-v2-projects-key-controller-actor-id",
			method:  http.MethodPut,
			pattern: "/api/v2/projects/{key}/controller",
			field:   "actor.id",
			branch:  "default",
			build: func(c *actorRowCase) identifierBuiltRequest {
				return c.buildProjectControllerPut("/api/v2", credPersonalPerson)
			},
		},
		{
			id:      "r01-put-api-v1-projects-key-default-repository-actor-id",
			method:  http.MethodPut,
			pattern: "/api/v1/projects/{key}/default-repository",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildProjectDefaultRepositoryPut() },
		},
		{
			id:      "r01-put-api-v1-projects-key-gated-steps-actor-id",
			method:  http.MethodPut,
			pattern: "/api/v1/projects/{key}/gated-steps",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildProjectGatedStepsPut() },
		},
		{
			id:      "r01-put-api-v1-projects-key-proven-sessions-actor-id",
			method:  http.MethodPut,
			pattern: "/api/v1/projects/{key}/proven-sessions",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildProjectProvenSessionsPut() },
		},
		{
			id:      "r01-patch-api-v2-projects-key-actor-id",
			method:  http.MethodPatch,
			pattern: "/api/v2/projects/{key}",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildProjectPatchV2() },
		},
		{
			id:      "r01-put-api-v1-settings-delivery-actor-id",
			method:  http.MethodPut,
			pattern: "/api/v1/settings/delivery",
			field:   "actor.id",
			branch:  "default",
			build: func(c *actorRowCase) identifierBuiltRequest {
				return c.buildDeliverySettingsPut("/api/v1/settings/delivery")
			},
		},
		{
			id:      "r01-put-api-v2-settings-delivery-actor-id",
			method:  http.MethodPut,
			pattern: "/api/v2/settings/delivery",
			field:   "actor.id",
			branch:  "default",
			build: func(c *actorRowCase) identifierBuiltRequest {
				return c.buildDeliverySettingsPut("/api/v2/settings/delivery")
			},
		},
		{
			id:      "r01-put-api-v1-projects-key-legion-daemon-actor-id",
			method:  http.MethodPut,
			pattern: "/api/v1/projects/{key}/legion/daemon",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildLegionDaemonPut("/api/v1") },
		},
		{
			id:      "r01-put-api-v2-projects-key-legion-daemon-actor-id",
			method:  http.MethodPut,
			pattern: "/api/v2/projects/{key}/legion/daemon",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildLegionDaemonPut("/api/v2") },
		},
	})
}

func (c *actorRowCase) buildIssueUploadJSON(prefix string) identifierBuiltRequest {
	issue := c.seedIssue()
	return c.built(actorRowReq{
		path:    prefix + "/issues/" + issue.Key + "/artifacts",
		body:    map[string]any{"name": c.docName("note"), "content": "# Upload\n\nBody.\n", "actor": c.actorMap()},
		sources: actorRowArtifactSources,
		stored:  c.storedCount(`SELECT count(*) FROM artifact_versions WHERE EXISTS (SELECT 1 FROM jsonb_array_elements(authors) a WHERE a->>'id' = $1)`, c.actorID),
	})
}

func (c *actorRowCase) buildIssueUploadMultipart(prefix string, actorInQuery bool) identifierBuiltRequest {
	issue := c.seedIssue()
	path, raw, hdr := c.multipartUpload(prefix+"/issues/"+issue.Key, c.docName("mp"), "text/markdown; charset=utf-8", "# Multipart\n\nBody.\n", actorInQuery)
	return c.built(actorRowReq{
		path:    path,
		raw:     raw,
		headers: hdr,
		sources: actorRowArtifactSources,
		stored:  c.storedCount(`SELECT count(*) FROM artifact_versions WHERE EXISTS (SELECT 1 FROM jsonb_array_elements(authors) a WHERE a->>'id' = $1)`, c.actorID),
	})
}

func (c *actorRowCase) buildProjectUploadJSON(prefix string) identifierBuiltRequest {
	proj := c.ensureProject()
	return c.built(actorRowReq{
		path:    prefix + "/projects/" + proj + "/artifacts",
		body:    map[string]any{"name": c.docName("proj"), "content": "# Project upload\n\nBody.\n", "actor": c.actorMap()},
		sources: actorRowArtifactSources,
		stored:  c.storedCount(`SELECT count(*) FROM artifact_versions WHERE EXISTS (SELECT 1 FROM jsonb_array_elements(authors) a WHERE a->>'id' = $1)`, c.actorID),
	})
}

func (c *actorRowCase) buildProjectUploadMultipart(prefix string, actorInQuery bool) identifierBuiltRequest {
	proj := c.ensureProject()
	path, raw, hdr := c.multipartUpload(prefix+"/projects/"+proj, c.docName("projmp"), "text/markdown; charset=utf-8", "# Project multipart\n\nBody.\n", actorInQuery)
	return c.built(actorRowReq{
		path:    path,
		raw:     raw,
		headers: hdr,
		sources: actorRowArtifactSources,
		stored:  c.storedCount(`SELECT count(*) FROM artifact_versions WHERE EXISTS (SELECT 1 FROM jsonb_array_elements(authors) a WHERE a->>'id' = $1)`, c.actorID),
	})
}

func (c *actorRowCase) buildAgentUploadJSON(prefix string) identifierBuiltRequest {
	return c.built(actorRowReq{
		path:    prefix + "/agents/" + actorRowSeedSession + "/artifacts",
		body:    map[string]any{"name": c.docName("agent"), "content": "# Rejected doc\n", "actor": c.actorMap()},
		sources: actorRowArtifactSources,
	})
}

func (c *actorRowCase) buildAgentUploadMultipart(prefix string, actorInQuery bool) identifierBuiltRequest {
	// Agent conversations accept non-markdown files or images; markdown answers ARTIFACT_INPUT.
	name := fmt.Sprintf("log-%s.txt", strings.ToLower(actorRowShortTag(c.entry.ID, c.form)))
	path, raw, hdr := c.multipartUpload(prefix+"/agents/"+actorRowSeedSession, name, "text/plain; charset=utf-8", "agent attachment bytes\n", actorInQuery)
	return c.built(actorRowReq{
		path:    path,
		raw:     raw,
		headers: hdr,
		sources: actorRowArtifactSources,
		stored:  c.storedCount(`SELECT count(*) FROM artifact_versions WHERE EXISTS (SELECT 1 FROM jsonb_array_elements(authors) a WHERE a->>'id' = $1)`, c.actorID),
	})
}

func (c *actorRowCase) buildArtifactVersionByID(prefix string) identifierBuiltRequest {
	issue := c.seedIssue()
	doc := c.seedIssueDoc(issue.Key, c.docName("ver"))
	return c.built(actorRowReq{
		path:    prefix + "/artifacts/" + doc.ID + "/versions",
		body:    map[string]any{"summary": "Named checkpoint", "actor": c.actorMap()},
		sources: actorRowArtifactSources,
	})
}

func (c *actorRowCase) buildIssueArtifactVersionBySlug() identifierBuiltRequest {
	issue := c.seedIssue()
	doc := c.seedIssueDoc(issue.Key, c.docName("iver"))
	return c.built(actorRowReq{
		path:    "/api/v1/issues/" + issue.Key + "/artifacts/" + doc.Slug + "/versions",
		body:    map[string]any{"summary": "Named checkpoint", "actor": c.actorMap()},
		sources: actorRowArtifactSources,
	})
}

func (c *actorRowCase) buildProjectArtifactVersionBySlug() identifierBuiltRequest {
	doc := c.seedProjectDoc(c.docName("pver"))
	return c.built(actorRowReq{
		path:    "/api/v1/projects/" + c.project + "/artifacts/" + doc.Slug + "/versions",
		body:    map[string]any{"summary": "Named checkpoint", "actor": c.actorMap()},
		sources: actorRowArtifactSources,
	})
}

func (c *actorRowCase) editBody() map[string]any {
	return map[string]any{
		"ops":     []map[string]any{{"op": "replace", "find": "alpha beta", "with": "alpha edited"}},
		"summary": "Edit summary",
		"actor":   c.actorMap(),
	}
}

func (c *actorRowCase) buildArtifactEditByID(prefix string) identifierBuiltRequest {
	issue := c.seedIssue()
	doc := c.seedIssueDoc(issue.Key, c.docName("edit"))
	return c.built(actorRowReq{
		path:    prefix + "/artifacts/" + doc.ID + "/edits",
		body:    c.editBody(),
		sources: actorRowArtifactSources,
		stored:  c.storedCount(`SELECT count(*) FROM artifact_versions WHERE EXISTS (SELECT 1 FROM jsonb_array_elements(authors) a WHERE a->>'id' = $1)`, c.actorID),
	})
}

func (c *actorRowCase) buildIssueArtifactEditBySlug() identifierBuiltRequest {
	issue := c.seedIssue()
	doc := c.seedIssueDoc(issue.Key, c.docName("iedit"))
	return c.built(actorRowReq{
		path:    "/api/v1/issues/" + issue.Key + "/artifacts/" + doc.Slug + "/edits",
		body:    c.editBody(),
		sources: actorRowArtifactSources,
		stored:  c.storedCount(`SELECT count(*) FROM artifact_versions WHERE EXISTS (SELECT 1 FROM jsonb_array_elements(authors) a WHERE a->>'id' = $1)`, c.actorID),
	})
}

func (c *actorRowCase) buildProjectArtifactEditBySlug() identifierBuiltRequest {
	doc := c.seedProjectDoc(c.docName("pedit"))
	return c.built(actorRowReq{
		path:    "/api/v1/projects/" + c.project + "/artifacts/" + doc.Slug + "/edits",
		body:    c.editBody(),
		sources: actorRowArtifactSources,
		stored:  c.storedCount(`SELECT count(*) FROM artifact_versions WHERE EXISTS (SELECT 1 FROM jsonb_array_elements(authors) a WHERE a->>'id' = $1)`, c.actorID),
	})
}

func (c *actorRowCase) buildArtifactRename(prefix string) identifierBuiltRequest {
	issue := c.seedIssue()
	doc := c.seedIssueDoc(issue.Key, c.docName("ren"))
	return c.built(actorRowReq{
		path:    prefix + "/artifacts/" + doc.ID,
		body:    map[string]any{"name": c.docName("renamed"), "actor": c.actorMap()},
		sources: actorRowArtifactSources,
	})
}

func (c *actorRowCase) buildArtifactDelete(prefix string) identifierBuiltRequest {
	issue := c.seedIssue()
	// The removal deletes the document's own search_term_queue row, the one its document_search
	// insert queued (document_search_term_queue, 20261101182522_search_term_queue_triggers.up.sql:144-162
	// at B d00d0711 and H), in its own transaction (artifact_removal.go:366 at B and H, :505 at W), so
	// that row must stand before the window on every build.
	c.awaitProjectTermStats()
	// B and H remove only an untouched document, one made with no content (artifact_removal.go
	// artifactIsUntouched), and refuse any other 409 ARTIFACT_NOT_UNTOUCHED.
	doc := c.seedDoc("/api/v1/issues/"+issue.Key, c.docName("del"), "")
	// artifact.removed and its notifications carry the document as the seed wrote it.
	c.recordSeedTime("artifacts.created_at", c.seedRowTime(`SELECT created_at FROM artifacts WHERE id = $1::uuid`, doc.ID))
	// B and H answer any credential without the person scope 403 OAUTH_SCOPE_REQUIRED, before any
	// form could reach the body's actor, which no branch of theirs reads.
	return c.built(actorRowReq{
		path:    prefix + "/artifacts/" + doc.ID,
		body:    map[string]any{"actor": c.actorMap()},
		cred:    credPersonCookie,
		sources: actorRowArtifactSources,
	})
}

func (c *actorRowCase) buildArtifactRestore(prefix string) identifierBuiltRequest {
	issue := c.seedIssue()
	// B and H refuse the restore of every document, a live one too, 409 RESTORE_NOT_AVAILABLE, and W
	// serves no restore, so each build answers the restore of a live document by its own rule.
	doc := c.seedIssueDoc(issue.Key, c.docName("rst"))
	return c.built(actorRowReq{
		path:    prefix + "/artifacts/" + doc.ID + "/restores",
		body:    map[string]any{"actor": c.actorMap()},
		sources: actorRowArtifactSources,
	})
}

func (c *actorRowCase) buildApprovalRequest(prefix string) identifierBuiltRequest {
	issue := c.seedIssue()
	// The request opens an ask on the issue's primary document, which an issue owns
	// (ownerForArtifact, api/owner.go:46-51 at d00d0711), naming no asked_of.
	return c.built(actorRowReq{
		path:    prefix + "/artifacts/" + issue.PrimaryArtifactID + "/approval-requests",
		body:    map[string]any{"summary": "Ready for review", "actor": c.actorMap()},
		sources: actorRowReviewSources,
		seeds:   c.askSeeds("ask.opened", c.actorID, true),
	})
}

func (c *actorRowCase) buildPlanReview(prefix string) identifierBuiltRequest {
	issue := c.seedIssue()
	plan := c.seedDoc("/api/v1/issues/"+issue.Key, "plan.md", "# Plan\n\nStep one.\n")
	return c.built(actorRowReq{
		path:    prefix + "/artifacts/" + plan.ID + "/plan-reviews",
		body:    map[string]any{"version": 1, "actor": c.actorMap()},
		sources: actorRowReviewSources,
	})
}

func (c *actorRowCase) buildArchitectureSourcePut(prefix string) identifierBuiltRequest {
	proj := c.ensureProject()
	return c.built(actorRowReq{
		path:    prefix + "/projects/" + proj + "/architecture-sources/" + idRefGitHubOwner + "/" + idRefGitHubRepo,
		body:    map[string]any{"branch": idRefGitHubBranch, "actor": c.actorMap()},
		sources: actorRowProjectSources,
		stored:  c.storedCount(`SELECT count(*) FROM architecture_sources WHERE created_by->>'id' = $1`, c.actorID),
	})
}

func (c *actorRowCase) buildArchitectureSourceDelete(prefix string) identifierBuiltRequest {
	proj := c.ensureProject()
	c.seedCall(http.MethodPut, "/api/v1/projects/"+proj+"/architecture-sources/"+idRefGitHubOwner+"/"+idRefGitHubRepo, map[string]any{
		"branch": idRefGitHubBranch,
		"actor":  actorRowSession(actorRowSeedSession),
	}, credPersonCookie, http.StatusOK)
	c.recordSeedTime("architecture_sources.created_at", c.seedRowTime(
		`SELECT created_at FROM architecture_sources WHERE project_key = $1 AND repo = $2`, proj, idRefGitHubFullRepo))
	return c.built(actorRowReq{
		path:    prefix + "/projects/" + proj + "/architecture-sources/" + idRefGitHubOwner + "/" + idRefGitHubRepo,
		body:    map[string]any{"actor": c.actorMap()},
		sources: actorRowProjectSources,
	})
}

func (c *actorRowCase) buildSpecSourcePut() identifierBuiltRequest {
	proj := c.ensureProject()
	return c.built(actorRowReq{
		path:    "/api/v1/projects/" + proj + "/spec-sources/" + idRefGitHubOwner + "/" + idRefGitHubRepo,
		body:    map[string]any{"branch": idRefGitHubBranch, "actor": c.actorMap()},
		sources: actorRowProjectSources,
		stored:  c.storedCount(`SELECT count(*) FROM spec_sources WHERE created_by->>'id' = $1`, c.actorID),
	})
}

func (c *actorRowCase) buildSessionGroupCreate(path string) identifierBuiltRequest {
	tag := strings.ToLower(actorRowShortTag(c.entry.ID, c.form))
	return c.built(actorRowReq{
		path: path,
		body: map[string]any{
			"name":     fmt.Sprintf("grp-%s-%d", tag, c.env.Seq),
			"sessions": []string{fmt.Sprintf("mem-%s-%d", tag, c.env.Seq)},
			"actor":    c.actorMap(),
		},
		sources: actorRowSessionGroupSources,
		stored:  c.storedCount(`SELECT count(*) FROM delivery_session_groups WHERE created_by->>'id' = $1`, c.actorID),
	})
}

func (c *actorRowCase) buildSessionGroupPatch(base string) identifierBuiltRequest {
	id := c.seedSessionGroup()
	tag := strings.ToLower(actorRowShortTag(c.entry.ID, c.form))
	return c.built(actorRowReq{
		path:    base + "/" + id,
		body:    map[string]any{"name": fmt.Sprintf("grp-ed-%s-%d", tag, c.env.Seq), "actor": c.actorMap()},
		sources: actorRowSessionGroupSources,
		stored:  c.storedCount(`SELECT count(*) FROM delivery_session_groups WHERE updated_by->>'id' = $1`, c.actorID),
	})
}

func (c *actorRowCase) buildSessionGroupDelete(base string) identifierBuiltRequest {
	id := c.seedSessionGroup()
	return c.built(actorRowReq{
		path:    base + "/" + id,
		body:    map[string]any{"actor": c.actorMap()},
		sources: actorRowSessionGroupSources,
		stored:  c.storedAbsent(`SELECT count(*) FROM delivery_session_groups WHERE id = $1::uuid`, id),
	})
}

func (c *actorRowCase) buildPriorityCreate(path string) identifierBuiltRequest {
	return c.built(actorRowReq{
		path: path,
		body: map[string]any{
			"id":    c.priorityID("new"),
			"title": "New priority",
			"actor": c.actorMap(),
		},
		sources: actorRowPrioritySources,
	})
}

func (c *actorRowCase) buildPriorityPatch(base string) identifierBuiltRequest {
	id := c.seedPriority()
	return c.built(actorRowReq{
		path:    base + "/" + id,
		body:    map[string]any{"title": "Updated priority", "actor": c.actorMap()},
		sources: actorRowPrioritySources,
	})
}

func (c *actorRowCase) buildPriorityDelete(base string) identifierBuiltRequest {
	id := c.seedPriority()
	return c.built(actorRowReq{
		path:    base + "/" + id,
		body:    map[string]any{"actor": c.actorMap()},
		sources: actorRowPrioritySources,
	})
}

func (c *actorRowCase) buildProjectCreate(path string) identifierBuiltRequest {
	// Allocate a key distinct from the case's own seed project so POST /projects creates fresh.
	key := "AP" + strings.TrimPrefix(c.project, "AR")
	return c.built(actorRowReq{
		path: path,
		body: map[string]any{
			"key":              key,
			"name":             "Created project " + key,
			"default_assignee": idRefPersonEmail,
			"actor":            c.actorMap(),
		},
		sources: actorRowProjectSources,
	})
}

// buildProjectControllerPut clears the project's controller on cred. A build with the clear guard
// takes a clear only from the project's daemon or a credential holding the person scope, and
// answers any other with ROLE_HOLDER_FORBIDDEN after the writer is read; a personal token still
// names its session in body actor.id (bearerSessionActor), so a person-scope token reaches the
// field on every build.
func (c *actorRowCase) buildProjectControllerPut(prefix string, cred identifierCredentialKind) identifierBuiltRequest {
	proj := c.ensureProject()
	// An unbound bearer cannot publish a non-null controller (ROLE_HOLDER_FORBIDDEN), and clearing
	// an already-null controller writes nothing (project_controller.go:170-173 at W, :243-246 at
	// B, :252-255 at H). Seed a clean standing controller so session: null runs the real clear and
	// records the actor.
	c.seedSQL(`
		INSERT INTO project_controllers (project_key, session, written_at)
		VALUES ($1, $2, now())
		ON CONFLICT (project_key) DO UPDATE SET session = EXCLUDED.session, written_at = EXCLUDED.written_at
	`, proj, actorRowSeedSession)
	return c.built(actorRowReq{
		path:    prefix + "/projects/" + proj + "/controller",
		body:    map[string]any{"session": nil, "actor": c.actorMap()},
		cred:    cred,
		sources: actorRowProjectSources,
		stored: c.storedCount(`
			SELECT count(*) FROM project_controllers pc
			JOIN events e ON e.project_key = pc.project_key
			WHERE pc.project_key = $1 AND pc.session IS NULL
			  AND e.type = 'project.controller_changed' AND e.actor->>'id' = $2
		`, proj, c.actorID),
	})
}

func (c *actorRowCase) buildProjectDefaultRepositoryPut() identifierBuiltRequest {
	proj := c.ensureProject()
	c.recordSeedTime("projects.created_at", c.seedRowTime(`SELECT created_at FROM projects WHERE key = $1`, proj))
	return c.built(actorRowReq{
		path:    "/api/v1/projects/" + proj + "/default-repository",
		body:    map[string]any{"repo": idRefGitHubFullRepo, "actor": c.actorMap()},
		sources: actorRowProjectSources,
	})
}

func (c *actorRowCase) buildProjectGatedStepsPut() identifierBuiltRequest {
	proj := c.ensureProject()
	c.recordSeedTime("projects.created_at", c.seedRowTime(`SELECT created_at FROM projects WHERE key = $1`, proj))
	return c.built(actorRowReq{
		path:    "/api/v1/projects/" + proj + "/gated-steps",
		body:    map[string]any{"steps": []string{"spec"}, "actor": c.actorMap()},
		sources: actorRowProjectSources,
	})
}

func (c *actorRowCase) buildProjectProvenSessionsPut() identifierBuiltRequest {
	proj := c.ensureProject()
	return c.built(actorRowReq{
		path:    "/api/v1/projects/" + proj + "/proven-sessions",
		body:    map[string]any{"actor": c.actorMap()},
		sources: actorRowProjectSources,
	})
}

func (c *actorRowCase) buildProjectPatchV2() identifierBuiltRequest {
	proj := c.ensureProject()
	// Naming no default_assignee and not turning proven_sessions off routes through requireActor.
	return c.built(actorRowReq{
		path:    "/api/v2/projects/" + proj,
		body:    map[string]any{"gated_steps": []string{"spec"}, "actor": c.actorMap()},
		sources: actorRowProjectSources,
	})
}

func (c *actorRowCase) buildDeliverySettingsPut(path string) identifierBuiltRequest {
	return c.built(actorRowReq{
		path: path,
		body: map[string]any{
			"deploy_repo":             idRefGitHubFullRepo,
			"deploy_workflow_path":    ".github/workflows/deploy.yml",
			"production_job_names":    []string{"deploy-prod"},
			"pr_checks_workflow_path": ".github/workflows/ci.yml",
			"population_authors":      []string{"alice"},
			"actor":                   c.actorMap(),
		},
		sources: actorRowProjectSources,
		stored:  c.storedCount(`SELECT count(*) FROM delivery_settings WHERE updated_by->>'id' = $1`, c.actorID),
	})
}

func (c *actorRowCase) buildLegionDaemonPut(prefix string) identifierBuiltRequest {
	proj := c.ensureProject()
	return c.built(actorRowReq{
		path:    prefix + "/projects/" + proj + "/legion/daemon",
		body:    map[string]any{"state_url": "https://daemon.example.test", "actor": c.actorMap()},
		sources: actorRowProjectSources,
		stored:  c.storedCount(`SELECT count(*) FROM legion_settings WHERE created_by->>'id' = $1`, c.actorID),
	})
}
