//go:build e2e

package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func init() {
	actorRowRegister([]actorRowSpec{
		{
			id:      "r01-post-api-v1-asks-id-resolve-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/asks/{id}/resolve",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildAskResolveV1() },
		},
		{
			id:      "r01-put-api-v2-asks-id-state-actor-id-state-resolved",
			method:  http.MethodPut,
			pattern: "/api/v2/asks/{id}/state",
			field:   "actor.id",
			branch:  "state:resolved",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildAskStateV2("resolved") },
		},
		{
			id:      "r01-put-api-v2-asks-id-state-actor-id-state-retracted",
			method:  http.MethodPut,
			pattern: "/api/v2/asks/{id}/state",
			field:   "actor.id",
			branch:  "state:retracted",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildAskStateV2("retracted") },
		},
		{
			id:      "r01-post-api-v1-issues-key-asks-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/issues/{key}/asks",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueAskCreate("/api/v1") },
		},
		{
			id:      "r01-post-api-v1-artifacts-id-asks-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/artifacts/{id}/asks",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildArtifactAskCreate("/api/v1") },
		},
		{
			id:      "r01-post-api-v2-issues-key-asks-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v2/issues/{key}/asks",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueAskCreate("/api/v2") },
		},
		{
			id:      "r01-post-api-v2-artifacts-id-asks-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v2/artifacts/{id}/asks",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildArtifactAskCreate("/api/v2") },
		},
		{
			id:      "r01-patch-api-v1-asks-id-actor-id-session-writer",
			method:  http.MethodPatch,
			pattern: "/api/v1/asks/{id}",
			field:   "actor.id",
			branch:  "session-writer",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildAskReword("/api/v1") },
		},
		{
			id:      "r01-patch-api-v2-asks-id-actor-id-reword-session-writer",
			method:  http.MethodPatch,
			pattern: "/api/v2/asks/{id}",
			field:   "actor.id",
			branch:  "reword/session-writer",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildAskReword("/api/v2") },
		},
		{
			id:      "r01-patch-api-v1-comments-id-actor-id",
			method:  http.MethodPatch,
			pattern: "/api/v1/comments/{id}",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildCommentEdit("/api/v1") },
		},
		{
			id:      "r01-delete-api-v1-comments-id-actor-id",
			method:  http.MethodDelete,
			pattern: "/api/v1/comments/{id}",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildCommentDelete("/api/v1") },
		},
		{
			id:      "r01-patch-api-v1-messages-id-actor-id",
			method:  http.MethodPatch,
			pattern: "/api/v1/messages/{id}",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildMessageEdit("/api/v1") },
		},
		{
			id:      "r01-delete-api-v1-messages-id-actor-id",
			method:  http.MethodDelete,
			pattern: "/api/v1/messages/{id}",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildMessageDelete("/api/v1") },
		},
		{
			id:      "r01-patch-api-v2-comments-id-actor-id",
			method:  http.MethodPatch,
			pattern: "/api/v2/comments/{id}",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildCommentEdit("/api/v2") },
		},
		{
			id:      "r01-delete-api-v2-comments-id-actor-id",
			method:  http.MethodDelete,
			pattern: "/api/v2/comments/{id}",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildCommentDelete("/api/v2") },
		},
		{
			id:      "r01-patch-api-v2-messages-id-actor-id",
			method:  http.MethodPatch,
			pattern: "/api/v2/messages/{id}",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildMessageEdit("/api/v2") },
		},
		{
			id:      "r01-delete-api-v2-messages-id-actor-id",
			method:  http.MethodDelete,
			pattern: "/api/v2/messages/{id}",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildMessageDelete("/api/v2") },
		},
		{
			id:      "r01-put-api-v2-comments-id-body-actor-id",
			method:  http.MethodPut,
			pattern: "/api/v2/comments/{id}/body",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildCommentBodyPutV2() },
		},
		{
			id:      "r01-post-api-v1-comments-id-resolve-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/comments/{id}/resolve",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildCommentActionV1("resolve") },
		},
		{
			id:      "r01-post-api-v1-comments-id-accept-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/comments/{id}/accept",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildCommentActionV1("accept") },
		},
		{
			id:      "r01-post-api-v1-comments-id-reject-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/comments/{id}/reject",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildCommentActionV1("reject") },
		},
		{
			id:      "r01-post-api-v1-comments-id-reopen-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/comments/{id}/reopen",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildCommentActionV1("reopen") },
		},
		{
			id:      "r01-put-api-v2-comments-id-state-actor-id-state-resolved",
			method:  http.MethodPut,
			pattern: "/api/v2/comments/{id}/state",
			field:   "actor.id",
			branch:  "state:resolved",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildCommentStateV2("resolved") },
		},
		{
			id:      "r01-put-api-v2-comments-id-state-actor-id-state-open",
			method:  http.MethodPut,
			pattern: "/api/v2/comments/{id}/state",
			field:   "actor.id",
			branch:  "state:open",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildCommentStateV2("open") },
		},
		{
			id:      "r01-put-api-v2-comments-id-state-actor-id-state-accepted",
			method:  http.MethodPut,
			pattern: "/api/v2/comments/{id}/state",
			field:   "actor.id",
			branch:  "state:accepted",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildCommentStateV2("accepted") },
		},
		{
			id:      "r01-put-api-v2-comments-id-state-actor-id-state-rejected",
			method:  http.MethodPut,
			pattern: "/api/v2/comments/{id}/state",
			field:   "actor.id",
			branch:  "state:rejected",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildCommentStateV2("rejected") },
		},
		{
			id:      "r01-post-api-v1-issues-key-comments-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/issues/{key}/comments",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueCommentCreate("/api/v1") },
		},
		{
			id:      "r01-post-api-v1-artifacts-id-comments-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/artifacts/{id}/comments",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildArtifactCommentCreate("/api/v1") },
		},
		{
			id:      "r01-post-api-v2-issues-key-comments-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v2/issues/{key}/comments",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueCommentCreate("/api/v2") },
		},
		{
			id:      "r01-post-api-v2-artifacts-id-comments-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v2/artifacts/{id}/comments",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildArtifactCommentCreate("/api/v2") },
		},
		{
			id:      "r01-post-api-v1-comments-id-reply-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/comments/{id}/reply",
			field:   "actor.id",
			branch:  "default",
			build: func(c *actorRowCase) identifierBuiltRequest {
				return c.buildCommentReply("/api/v1/comments/", "/reply")
			},
		},
		{
			id:      "r01-post-api-v2-comments-id-replies-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v2/comments/{id}/replies",
			field:   "actor.id",
			branch:  "default",
			build: func(c *actorRowCase) identifierBuiltRequest {
				return c.buildCommentReply("/api/v2/comments/", "/replies")
			},
		},
		{
			id:      "r01-post-api-v1-comments-id-deliveries-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/comments/{id}/deliveries",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildCommentDelivery("/api/v1") },
		},
		{
			id:      "r01-post-api-v2-comments-id-deliveries-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v2/comments/{id}/deliveries",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildCommentDelivery("/api/v2") },
		},
		{
			id:      "r01-post-api-v1-issues-key-messages-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/issues/{key}/messages",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueMessageCreate("/api/v1") },
		},
		{
			id:      "r01-post-api-v2-issues-key-messages-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v2/issues/{key}/messages",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueMessageCreate("/api/v2") },
		},
		{
			id:      "r01-post-api-v1-messages-id-deliveries-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/messages/{id}/deliveries",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildMessageDelivery("/api/v1") },
		},
		{
			id:      "r01-post-api-v2-messages-id-deliveries-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v2/messages/{id}/deliveries",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildMessageDelivery("/api/v2") },
		},
		{
			id:      "r01-post-api-v1-messages-id-deliveries-attempt-accept-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/messages/{id}/deliveries/{attempt}/accept",
			field:   "actor.id",
			branch:  "default",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildMessageAcceptV1() },
		},
		{
			id:      "r01-put-api-v2-messages-id-deliveries-attempt-state-actor-id-state-accepted",
			method:  http.MethodPut,
			pattern: "/api/v2/messages/{id}/deliveries/{attempt}/state",
			field:   "actor.id",
			branch:  "state:accepted",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildMessageAcceptV2() },
		},
		{
			id:      "r01-post-api-v1-messages-id-reply-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v1/messages/{id}/reply",
			field:   "actor.id",
			branch:  "default",
			build: func(c *actorRowCase) identifierBuiltRequest {
				return c.buildMessageReply("/api/v1/messages/", "/reply")
			},
		},
		{
			id:      "r01-post-api-v2-messages-id-replies-actor-id",
			method:  http.MethodPost,
			pattern: "/api/v2/messages/{id}/replies",
			field:   "actor.id",
			branch:  "default",
			build: func(c *actorRowCase) identifierBuiltRequest {
				return c.buildMessageReply("/api/v2/messages/", "/replies")
			},
		},
		{
			id:      "r01-put-api-v1-asks-id-followers-session-id-actor-id-own-session",
			method:  http.MethodPut,
			pattern: "/api/v1/asks/{id}/followers/{session_id}",
			field:   "actor.id",
			branch:  "own-session",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildAskFollower("/api/v1", true, false) },
		},
		{
			id:      "r01-put-api-v1-asks-id-followers-session-id-actor-id-other-session-no-person",
			method:  http.MethodPut,
			pattern: "/api/v1/asks/{id}/followers/{session_id}",
			field:   "actor.id",
			branch:  "other-session-no-person",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildAskFollower("/api/v1", false, false) },
		},
		{
			id:      "r01-delete-api-v1-asks-id-followers-session-id-actor-id-own-session",
			method:  http.MethodDelete,
			pattern: "/api/v1/asks/{id}/followers/{session_id}",
			field:   "actor.id",
			branch:  "own-session",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildAskFollower("/api/v1", true, true) },
		},
		{
			id:      "r01-delete-api-v1-asks-id-followers-session-id-actor-id-other-session-no-person",
			method:  http.MethodDelete,
			pattern: "/api/v1/asks/{id}/followers/{session_id}",
			field:   "actor.id",
			branch:  "other-session-no-person",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildAskFollower("/api/v1", false, true) },
		},
		{
			id:      "r01-put-api-v2-asks-id-followers-session-id-actor-id-own-session",
			method:  http.MethodPut,
			pattern: "/api/v2/asks/{id}/followers/{session_id}",
			field:   "actor.id",
			branch:  "own-session",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildAskFollower("/api/v2", true, false) },
		},
		{
			id:      "r01-put-api-v2-asks-id-followers-session-id-actor-id-other-session-no-person",
			method:  http.MethodPut,
			pattern: "/api/v2/asks/{id}/followers/{session_id}",
			field:   "actor.id",
			branch:  "other-session-no-person",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildAskFollower("/api/v2", false, false) },
		},
		{
			id:      "r01-delete-api-v2-asks-id-followers-session-id-actor-id-own-session",
			method:  http.MethodDelete,
			pattern: "/api/v2/asks/{id}/followers/{session_id}",
			field:   "actor.id",
			branch:  "own-session",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildAskFollower("/api/v2", true, true) },
		},
		{
			id:      "r01-delete-api-v2-asks-id-followers-session-id-actor-id-other-session-no-person",
			method:  http.MethodDelete,
			pattern: "/api/v2/asks/{id}/followers/{session_id}",
			field:   "actor.id",
			branch:  "other-session-no-person",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildAskFollower("/api/v2", false, true) },
		},
		{
			id:      "r01-put-api-v1-comments-id-followers-session-id-actor-id-own-session",
			method:  http.MethodPut,
			pattern: "/api/v1/comments/{id}/followers/{session_id}",
			field:   "actor.id",
			branch:  "own-session",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildCommentFollower(true, false) },
		},
		{
			id:      "r01-put-api-v1-comments-id-followers-session-id-actor-id-other-session-no-person",
			method:  http.MethodPut,
			pattern: "/api/v1/comments/{id}/followers/{session_id}",
			field:   "actor.id",
			branch:  "other-session-no-person",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildCommentFollower(false, false) },
		},
		{
			id:      "r01-delete-api-v1-comments-id-followers-session-id-actor-id-own-session",
			method:  http.MethodDelete,
			pattern: "/api/v1/comments/{id}/followers/{session_id}",
			field:   "actor.id",
			branch:  "own-session",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildCommentFollower(true, true) },
		},
		{
			id:      "r01-delete-api-v1-comments-id-followers-session-id-actor-id-other-session-no-person",
			method:  http.MethodDelete,
			pattern: "/api/v1/comments/{id}/followers/{session_id}",
			field:   "actor.id",
			branch:  "other-session-no-person",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildCommentFollower(false, true) },
		},
		{
			id:      "r01-delete-api-v1-issues-key-subscribers-session-id-actor-id-own-session",
			method:  http.MethodDelete,
			pattern: "/api/v1/issues/{key}/subscribers/{session_id}",
			field:   "actor.id",
			branch:  "own-session",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueSubscriberDelete("/api/v1", true) },
		},
		{
			id:      "r01-delete-api-v1-issues-key-subscribers-session-id-actor-id-other-session-no-person",
			method:  http.MethodDelete,
			pattern: "/api/v1/issues/{key}/subscribers/{session_id}",
			field:   "actor.id",
			branch:  "other-session-no-person",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueSubscriberDelete("/api/v1", false) },
		},
		{
			id:      "r01-delete-api-v2-issues-key-subscribers-session-id-actor-id-own-session",
			method:  http.MethodDelete,
			pattern: "/api/v2/issues/{key}/subscribers/{session_id}",
			field:   "actor.id",
			branch:  "own-session",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueSubscriberDelete("/api/v2", true) },
		},
		{
			id:      "r01-delete-api-v2-issues-key-subscribers-session-id-actor-id-other-session-no-person",
			method:  http.MethodDelete,
			pattern: "/api/v2/issues/{key}/subscribers/{session_id}",
			field:   "actor.id",
			branch:  "other-session-no-person",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildIssueSubscriberDelete("/api/v2", false) },
		},
		{
			id:      "r01-delete-api-v1-artifacts-id-subscribers-session-id-actor-id-own-session",
			method:  http.MethodDelete,
			pattern: "/api/v1/artifacts/{id}/subscribers/{session_id}",
			field:   "actor.id",
			branch:  "own-session",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildArtifactSubscriberDelete("/api/v1", true) },
		},
		{
			id:      "r01-delete-api-v1-artifacts-id-subscribers-session-id-actor-id-other-session-no-person",
			method:  http.MethodDelete,
			pattern: "/api/v1/artifacts/{id}/subscribers/{session_id}",
			field:   "actor.id",
			branch:  "other-session-no-person",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildArtifactSubscriberDelete("/api/v1", false) },
		},
		{
			id:      "r01-delete-api-v2-artifacts-id-subscribers-session-id-actor-id-own-session",
			method:  http.MethodDelete,
			pattern: "/api/v2/artifacts/{id}/subscribers/{session_id}",
			field:   "actor.id",
			branch:  "own-session",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildArtifactSubscriberDelete("/api/v2", true) },
		},
		{
			id:      "r01-delete-api-v2-artifacts-id-subscribers-session-id-actor-id-other-session-no-person",
			method:  http.MethodDelete,
			pattern: "/api/v2/artifacts/{id}/subscribers/{session_id}",
			field:   "actor.id",
			branch:  "other-session-no-person",
			build:   func(c *actorRowCase) identifierBuiltRequest { return c.buildArtifactSubscriberDelete("/api/v2", false) },
		},
	})
}

func (c *actorRowCase) buildAskResolveV1() identifierBuiltRequest {
	issue := c.seedIssue()
	askID := c.seedAsk(issue.Key, true)
	return c.built(actorRowReq{
		path:    "/api/v1/asks/" + askID + "/resolve",
		body:    map[string]any{"kind": "resolved", "reason": "Settled.", "actor": c.actorMap()},
		sources: actorRowAskSources,
	})
}

func (c *actorRowCase) buildAskStateV2(state string) identifierBuiltRequest {
	issue := c.seedIssue()
	askID := c.seedAsk(issue.Key, true)
	return c.built(actorRowReq{
		path:    "/api/v2/asks/" + askID + "/state",
		body:    map[string]any{"state": state, "reason": "Settled.", "actor": c.actorMap()},
		sources: actorRowAskSources,
	})
}

func (c *actorRowCase) buildIssueAskCreate(prefix string) identifierBuiltRequest {
	issue := c.seedIssue()
	return c.built(actorRowReq{
		path:    prefix + "/issues/" + issue.Key + "/asks",
		body:    map[string]any{"question": "Ready to cut this release?", "actor": c.actorMap()},
		sources: actorRowAskSources,
	})
}

func (c *actorRowCase) buildArtifactAskCreate(prefix string) identifierBuiltRequest {
	doc := c.seedProjectDoc(c.docName("ask"))
	return c.built(actorRowReq{
		path:    prefix + "/artifacts/" + doc.ID + "/asks",
		body:    map[string]any{"question": "Does this section hold?", "actor": c.actorMap()},
		sources: actorRowAskSources,
	})
}

func (c *actorRowCase) buildAskReword(prefix string) identifierBuiltRequest {
	issue := c.seedIssue()
	askID := c.seedAsk(issue.Key, true)
	return c.built(actorRowReq{
		path:    prefix + "/asks/" + askID,
		body:    map[string]any{"question": "Should this batch ship tonight?", "actor": c.actorMap()},
		sources: actorRowAskSources,
	})
}

func (c *actorRowCase) buildCommentEdit(prefix string) identifierBuiltRequest {
	issue := c.seedIssue()
	id := c.seedComment(issue.Key, true)
	return c.built(actorRowReq{
		path:    prefix + "/comments/" + id,
		body:    map[string]any{"body": "Edited comment body.", "actor": c.actorMap()},
		sources: actorRowCommentSources,
	})
}

func (c *actorRowCase) buildCommentDelete(prefix string) identifierBuiltRequest {
	issue := c.seedIssue()
	id := c.seedComment(issue.Key, true)
	return c.built(actorRowReq{
		path:    prefix + "/comments/" + id,
		body:    map[string]any{"actor": c.actorMap()},
		sources: actorRowCommentSources,
	})
}

func (c *actorRowCase) buildMessageEdit(prefix string) identifierBuiltRequest {
	issue := c.seedIssue()
	id := c.seedMessage(issue.Key, true)
	return c.built(actorRowReq{
		path:    prefix + "/messages/" + id,
		body:    map[string]any{"body": "Edited message body.", "actor": c.actorMap()},
		sources: actorRowMessageSources,
	})
}

func (c *actorRowCase) buildMessageDelete(prefix string) identifierBuiltRequest {
	issue := c.seedIssue()
	id := c.seedMessage(issue.Key, true)
	return c.built(actorRowReq{
		path:    prefix + "/messages/" + id,
		body:    map[string]any{"actor": c.actorMap()},
		sources: actorRowMessageSources,
	})
}

func (c *actorRowCase) buildCommentBodyPutV2() identifierBuiltRequest {
	issue := c.seedIssue()
	id := c.seedComment(issue.Key, true)
	read := c.seedCall(http.MethodGet, "/api/v2/comments/"+id+"/body", nil, credSharedAgent, http.StatusOK)
	etag := read.header.Get("ETag")
	if etag == "" {
		c.t.Fatalf("GET /api/v2/comments/%s/body returned no ETag", id)
	}
	return c.built(actorRowReq{
		path:       "/api/v2/comments/" + id + "/body",
		body:       map[string]any{"body": "Replaced comment body.", "actor": c.actorMap()},
		headers:    http.Header{"If-Match": {etag}},
		sources:    actorRowCommentSources,
		deriveETag: actorRowCommentBodyETag,
	})
}

func (c *actorRowCase) buildCommentActionV1(action string) identifierBuiltRequest {
	issue := c.seedIssue()
	var id string
	switch action {
	case "accept", "reject":
		id = c.seedSuggestion(issue.Key)
	case "reopen":
		id = c.seedResolvedComment(issue.Key)
	default:
		id = c.seedComment(issue.Key, false)
	}
	return c.built(actorRowReq{
		path:    "/api/v1/comments/" + id + "/" + action,
		body:    map[string]any{"actor": c.actorMap()},
		sources: actorRowCommentSources,
	})
}

func (c *actorRowCase) buildCommentStateV2(state string) identifierBuiltRequest {
	issue := c.seedIssue()
	var id string
	switch state {
	case "accepted", "rejected":
		id = c.seedSuggestion(issue.Key)
	case "open":
		id = c.seedResolvedComment(issue.Key)
	default:
		id = c.seedComment(issue.Key, false)
	}
	return c.built(actorRowReq{
		path:    "/api/v2/comments/" + id + "/state",
		body:    map[string]any{"state": state, "actor": c.actorMap()},
		sources: actorRowCommentSources,
	})
}

func (c *actorRowCase) buildIssueCommentCreate(prefix string) identifierBuiltRequest {
	issue := c.seedIssue()
	return c.built(actorRowReq{
		path:    prefix + "/issues/" + issue.Key + "/comments",
		body:    map[string]any{"body": "New comment on issue.", "actor": c.actorMap()},
		sources: actorRowCommentSources,
	})
}

func (c *actorRowCase) buildArtifactCommentCreate(prefix string) identifierBuiltRequest {
	doc := c.seedProjectDoc(c.docName("cmt"))
	return c.built(actorRowReq{
		path:    prefix + "/artifacts/" + doc.ID + "/comments",
		body:    map[string]any{"body": "New comment on artifact.", "actor": c.actorMap()},
		sources: actorRowCommentSources,
	})
}

func (c *actorRowCase) buildCommentReply(prefix, suffix string) identifierBuiltRequest {
	issue := c.seedIssue()
	commentID, target := c.seedMentionedComment(issue.Key)
	return c.built(actorRowReq{
		path:    prefix + commentID + suffix,
		body:    map[string]any{"target": target, "attempt": 1, "body": "Answer to the mention.", "actor": c.deliveryOwnerActor()},
		sources: actorRowCommentSources,
		stored:  c.storedAbsent(`SELECT count(*) FROM events WHERE actor->>'id' = $1`, c.actorID),
	})
}

func (c *actorRowCase) buildCommentDelivery(prefix string) identifierBuiltRequest {
	issue := c.seedIssue()
	commentID, target := c.seedMentionedComment(issue.Key)
	return c.built(actorRowReq{
		path:    prefix + "/comments/" + commentID + "/deliveries",
		body:    map[string]any{"target": target, "delivery": "steer", "actor": c.actorMap()},
		sources: actorRowCommentSources,
	})
}

func (c *actorRowCase) buildIssueMessageCreate(prefix string) identifierBuiltRequest {
	issue := c.seedIssue()
	return c.built(actorRowReq{
		path:    prefix + "/issues/" + issue.Key + "/messages",
		body:    map[string]any{"body": "New issue message.", "actor": c.actorMap()},
		sources: actorRowMessageSources,
	})
}

func (c *actorRowCase) buildMessageDelivery(prefix string) identifierBuiltRequest {
	issue := c.seedIssue()
	msgID := c.seedTargetedMessage(issue.Key)
	return c.built(actorRowReq{
		path:    prefix + "/messages/" + msgID + "/deliveries",
		body:    map[string]any{"delivery": "steer", "actor": c.actorMap()},
		sources: actorRowMessageSources,
	})
}

// deliveryOwnerActor is the clean session that owns attempt 1 for the ordinary form; every other
// form names this form's actor, which cannot own a delivery (model.ParseRoute), so W and B refuse
// it 403 (ACCEPT_FORBIDDEN or REPLY_FORBIDDEN) or, for a lone CR alone, 400 ACTOR_KIND.
func (c *actorRowCase) deliveryOwnerActor() map[string]string {
	if c.form == "ordinary" {
		return actorRowSession(actorRowOtherSession)
	}
	return c.actorMap()
}

func (c *actorRowCase) buildMessageAccept(path string, body map[string]any) identifierBuiltRequest {
	body["actor"] = c.deliveryOwnerActor()
	return c.built(actorRowReq{
		path:    path,
		body:    body,
		sources: actorRowMessageSources,
		stored:  c.storedAbsent(`SELECT count(*) FROM events WHERE actor->>'id' = $1`, c.actorID),
	})
}

func (c *actorRowCase) buildMessageAcceptV1() identifierBuiltRequest {
	msgID := c.seedDirectMessage()
	return c.buildMessageAccept("/api/v1/messages/"+msgID+"/deliveries/1/accept", map[string]any{})
}

func (c *actorRowCase) buildMessageAcceptV2() identifierBuiltRequest {
	msgID := c.seedDirectMessage()
	return c.buildMessageAccept("/api/v2/messages/"+msgID+"/deliveries/1/state", map[string]any{"state": "accepted"})
}

func (c *actorRowCase) buildMessageReply(prefix, suffix string) identifierBuiltRequest {
	issue := c.seedIssue()
	msgID := c.seedTargetedMessage(issue.Key)
	return c.built(actorRowReq{
		path:    prefix + msgID + suffix,
		body:    map[string]any{"attempt": 1, "body": "Answer to the message.", "actor": c.deliveryOwnerActor()},
		sources: actorRowMessageSources,
		stored:  c.storedAbsent(`SELECT count(*) FROM events WHERE actor->>'id' = $1`, c.actorID),
	})
}

func (c *actorRowCase) buildAskFollower(prefix string, ownSession, isDelete bool) identifierBuiltRequest {
	issue := c.seedIssue()
	askID := c.seedAsk(issue.Key, false)
	pathSession := actorRowOtherSession
	if ownSession {
		if c.form == "only" {
			pathSession = actorRowOtherSession
		} else {
			pathSession = c.actorID
		}
		if isDelete && c.form != "only" {
			c.seedSQL(`INSERT INTO ask_followers (ask_id, session_id) VALUES ($1::uuid, $2) ON CONFLICT DO NOTHING`, askID, pathSession)
		}
	}
	return c.built(actorRowReq{
		path:    prefix + "/asks/" + askID + "/followers/" + url.PathEscape(pathSession),
		body:    map[string]any{"actor": c.actorMap()},
		sources: actorRowAskSources,
	})
}

func (c *actorRowCase) buildCommentFollower(ownSession, isDelete bool) identifierBuiltRequest {
	issue := c.seedIssue()
	commentID := c.seedComment(issue.Key, false)
	pathSession := actorRowOtherSession
	if ownSession {
		if c.form == "only" {
			pathSession = actorRowOtherSession
		} else {
			pathSession = c.actorID
		}
		if isDelete && c.form != "only" {
			c.seedSQL(`INSERT INTO comment_thread_follows (comment_id, session_id, follows) VALUES ($1::uuid, $2, true) ON CONFLICT DO NOTHING`, commentID, pathSession)
		}
	}
	return c.built(actorRowReq{
		path:    "/api/v1/comments/" + commentID + "/followers/" + url.PathEscape(pathSession),
		body:    map[string]any{"actor": c.actorMap()},
		sources: actorRowCommentSources,
	})
}

func (c *actorRowCase) buildIssueSubscriberDelete(prefix string, ownSession bool) identifierBuiltRequest {
	issue := c.seedIssue()
	pathSession := actorRowOtherSession
	if ownSession && c.form != "only" {
		pathSession = c.actorID
	}
	if ownSession && c.form == "ordinary" {
		c.registerListenerSession(pathSession, []string{"notifications.dispatch.issue." + issue.Key + ".>"})
	}
	r := actorRowReq{
		path:    prefix + "/issues/" + issue.Key + "/subscribers/" + url.PathEscape(pathSession),
		body:    map[string]any{"actor": c.actorMap()},
		sources: actorRowIssueSources,
		stored:  c.verifySubscriberEvent(),
	}
	if ownSession {
		return c.ownSessionRemoval(r, issue.Key, pathSession)
	}
	return c.built(r)
}

func (c *actorRowCase) buildArtifactSubscriberDelete(prefix string, ownSession bool) identifierBuiltRequest {
	doc := c.seedProjectDoc(c.docName("sub"))
	pathSession := actorRowOtherSession
	if ownSession && c.form != "only" {
		pathSession = c.actorID
	}
	if ownSession && c.form == "ordinary" {
		c.registerListenerSession(pathSession, []string{"notifications.dispatch.document." + c.project + "." + doc.Slug + ".>"})
	}
	r := actorRowReq{
		path:    prefix + "/artifacts/" + doc.ID + "/subscribers/" + url.PathEscape(pathSession),
		body:    map[string]any{"actor": c.actorMap()},
		sources: actorRowArtifactSources,
		stored:  c.verifySubscriberEvent(),
	}
	if ownSession {
		return c.ownSessionRemoval(r, doc.ID, pathSession)
	}
	return c.built(r)
}

func (c *actorRowCase) verifySubscriberEvent() func(*testing.T, *identifierRoleStack, httpAnswer) {
	want := c.actorID
	id := c.entry.ID
	return func(t *testing.T, stack *identifierRoleStack, _ httpAnswer) {
		t.Helper()
		var n int
		if err := stack.Pool.QueryRow(context.Background(),
			`SELECT count(*) FROM events WHERE type IN ('subscription.removed', 'subscription.remove_requested') AND actor->>'id' = $1`, want).Scan(&n); err != nil {
			t.Fatalf("read %s subscriber events for %s: %v", stack.Role, id, err)
		}
		if n == 0 {
			t.Fatalf("%s recorded no subscription removal event holding exact actor.id for %s", stack.Role, id)
		}
	}
}

// actorRowRemovalStates are the states an own-session removal of a lone-CR session can meet
// (dispatch://LINUX-3242/comment/c4afae50): none of the session's interest and nothing pending,
// an interest the listener answers from its cache or record, and a removal still pending. Each
// can answer differently, so a case records the one it ran in rather than standing for all three.
var actorRowRemovalStates = []string{"cold", "listener-answered", "pending-removal"}

// ownSessionRemoval builds the removal of the session the body names, a row no W or B form is
// accepted on: W has no admission arm for this credential and Verification v8 grants the row no
// replacement control, so a warning write reaching its stored check is a defect. For a lone-CR
// form it logs once the case has run what the stack did, as flags and counts that carry no
// protected value: the removal's status and refusal code, which for a control form on W and B is
// the baseline the missing accepted control leaves; the removal state the request ran in and the
// states it did not; each listener call's method, whether its path holds a CR, and its status;
// the DELETE, warning and error log lines; each subscription event and whether its actor is the
// one sent; the request-key rows, and the row of the case's own key where the request was keyed.
func (c *actorRowCase) ownSessionRemoval(r actorRowReq, target, pathSession string) identifierBuiltRequest {
	id := c.entry.ID
	r.stored = func(t *testing.T, stack *identifierRoleStack, ans httpAnswer) {
		t.Helper()
		t.Errorf("%s took %s's answer %d as an accepted warning write, but no W or B form of this row is accepted", stack.Role, id, ans.status)
	}
	built := c.built(r)
	if !c.isLoneCRForm() {
		return built
	}
	t, stack, form, wantActor, key, control := c.t, c.stack, c.form, c.actorID, built.IdempotencyKey, c.isControlForm()
	// No harness hook hands a builder W's not-applicable answer or B's control answer, so the
	// removal's answer is read off the stack's client for the length of the case.
	client := stack.DirectHTTP
	prevTransport := client.Transport
	tee := &actorRowAnswerTee{next: prevTransport, method: built.Method, path: built.Path}
	client.Transport = tee
	lp := stack.Probes.ListenerProxy
	lp.mu.Lock()
	callStart := len(lp.calls)
	lp.mu.Unlock()
	outStart := len(stack.Process.Output.String())
	var keysBefore int
	if err := stack.Pool.QueryRow(context.Background(), `SELECT count(*) FROM request_keys`).Scan(&keysBefore); err != nil {
		t.Fatalf("count %s request keys: %v", stack.Role, err)
	}
	pendingBefore := actorRowPendingRemovals(t, stack, target, pathSession)
	var keyRowsBefore int
	if key != "" {
		keyRowsBefore, _, _ = actorRowKeyRow(t, stack, key)
	}
	t.Cleanup(func() {
		client.Transport = prevTransport
		baseline := ""
		if control && (stack.Role == "W" || stack.Role == "B") {
			baseline = " baseline=missing-accepted-control"
		}
		t.Logf("capture %s %s/%s answer: seen=%v status=%d code=%q%s", stack.Role, id, form, tee.seen, tee.status, tee.code, baseline)
		lp.mu.Lock()
		calls := append([]listenerProxyCall(nil), lp.calls[callStart:]...)
		lp.mu.Unlock()
		interest := 0
		for _, call := range calls {
			t.Logf("capture %s %s/%s listener: %s path_has_cr=%v -> %d",
				stack.Role, id, form, call.Method, strings.Contains(strings.ToUpper(call.Path), "%0D") || strings.Contains(call.Path, "\r"), call.Status)
			if interest == 0 && call.Method == http.MethodGet && strings.HasPrefix(call.Path, "/v1/interests/") {
				interest = call.Status
			}
		}
		state := "cold"
		switch {
		case interest == 0:
			state = "branch-not-reached"
		case pendingBefore > 0:
			state = "pending-removal"
		case interest == http.StatusOK:
			state = "listener-answered"
		}
		var notRun []string
		for _, s := range actorRowRemovalStates {
			if s != state {
				notRun = append(notRun, s)
			}
		}
		t.Logf("capture %s %s/%s state=%s (listener_interest=%d pending_removals_before=%d); states not run: %s",
			stack.Role, id, form, state, interest, pendingBefore, strings.Join(notRun, ", "))
		var deleteLines, warnLines, errorLines int
		for _, line := range strings.Split(stack.Process.Output.String()[outStart:], "\n") {
			switch {
			case strings.Contains(line, "method=DELETE"):
				deleteLines++
			case strings.Contains(line, "level=WARN"):
				warnLines++
			case strings.Contains(line, "level=ERROR"):
				errorLines++
			}
		}
		t.Logf("capture %s %s/%s dispatch log: delete_lines=%d warn_lines=%d error_lines=%d", stack.Role, id, form, deleteLines, warnLines, errorLines)
		rows, err := stack.Pool.Query(context.Background(),
			`SELECT type, actor->>'id' = $2 FROM events WHERE (issue_key = $1 OR artifact_id::text = $1) AND type LIKE 'subscription.%' ORDER BY id`, target, wantActor)
		if err != nil {
			t.Fatalf("read %s subscription events: %v", stack.Role, err)
		}
		for rows.Next() {
			var typ string
			var matches bool
			if err := rows.Scan(&typ, &matches); err != nil {
				rows.Close()
				t.Fatalf("scan %s subscription event: %v", stack.Role, err)
			}
			t.Logf("capture %s %s/%s event: %s actor_matches_sent=%v", stack.Role, id, form, typ, matches)
		}
		rows.Close()
		var keysAfter int
		if err := stack.Pool.QueryRow(context.Background(), `SELECT count(*) FROM request_keys`).Scan(&keysAfter); err != nil {
			t.Fatalf("count %s request keys: %v", stack.Role, err)
		}
		t.Logf("capture %s %s/%s request_keys: before=%d after=%d", stack.Role, id, form, keysBefore, keysAfter)
		if key != "" {
			keyRowsAfter, status, code := actorRowKeyRow(t, stack, key)
			t.Logf("capture %s %s/%s request_key of the case: rows_before=%d rows_after=%d status=%d code=%q",
				stack.Role, id, form, keyRowsBefore, keyRowsAfter, status, code)
		}
	})
	return built
}

// actorRowPendingRemovals counts the removals of session from target that are requested and not
// completed, as the removal itself reads them (subscribers.go pendingSubscriptionRemoval).
func actorRowPendingRemovals(t *testing.T, stack *identifierRoleStack, target, session string) int {
	t.Helper()
	var n int
	if err := stack.Pool.QueryRow(context.Background(), `
		SELECT count(*) FROM events e
		WHERE (e.issue_key = $1 OR e.artifact_id::text = $1)
		  AND e.type = 'subscription.remove_requested'
		  AND e.payload->>'session_id' = $2
		  AND coalesce(e.payload->>'pending', 'false') = 'true'
		  AND NOT EXISTS (
			SELECT 1 FROM events completed
			WHERE completed.type = 'subscription.removed'
			  AND (completed.payload->>'request_event_id')::bigint = e.id)`, target, session).Scan(&n); err != nil {
		t.Fatalf("count %s pending subscription removals: %v", stack.Role, err)
	}
	return n
}

// actorRowKeyRow reads the request_keys rows of key: how many there are, and the stored status and
// refusal code of the last one read.
func actorRowKeyRow(t *testing.T, stack *identifierRoleStack, key string) (n, status int, code string) {
	t.Helper()
	rows, err := stack.Pool.Query(context.Background(), `SELECT status, response FROM request_keys WHERE idempotency_key = $1`, key)
	if err != nil {
		t.Fatalf("read %s request key row: %v", stack.Role, err)
	}
	defer rows.Close()
	for rows.Next() {
		var stored *int
		var response []byte
		if err := rows.Scan(&stored, &response); err != nil {
			t.Fatalf("scan %s request key row: %v", stack.Role, err)
		}
		n++
		status, code = 0, ""
		if stored != nil {
			status = *stored
		}
		if rb, err := parseRefusalBody(response); err == nil {
			code = rb.Code
		}
	}
	return n, status, code
}

// actorRowAnswerTee passes every request to next and keeps the status and refusal code of the one
// answer to method and path, handing the caller the same body bytes it read.
type actorRowAnswerTee struct {
	next         http.RoundTripper
	method, path string
	seen         bool
	status       int
	code         string
}

func (a *actorRowAnswerTee) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := a.next.RoundTrip(r)
	if err != nil || r.Method != a.method || !strings.HasSuffix(r.URL.EscapedPath(), a.path) {
		return resp, err
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	a.seen, a.status = true, resp.StatusCode
	if rb, err := parseRefusalBody(body); err == nil {
		a.code = rb.Code
	}
	return resp, nil
}
