//go:build e2e

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
		// The clear re-indexes the emptied body and tombstones its blocks and windows
		// (api.clearDeletedPostBody, refs.TombstoneItem); the comments update's triggers raise the
		// list watermark and mark and queue the term statistics and the search index, whose worker
		// rewrites search_items; the keyword fill records comment.deleted.
		tables: []string{
			"comment_block_state", "comment_block_texts", "comment_blocks", "comment_list_marks",
			"comment_watermarks", "embedding_window_states", "issue_sessions", "search_items",
			"search_term_queue", "search_text_versions",
		},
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
		// As a comment's delete (buildCommentDelete), for a message's tables.
		tables: []string{
			"embedding_window_states", "issue_sessions", "message_block_state", "message_blocks",
			"search_items", "search_term_queue", "search_text_versions",
		},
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
	r := actorRowReq{
		path:    prefix + "/asks/" + askID + "/followers/" + url.PathEscape(pathSession),
		body:    map[string]any{"actor": c.actorMap()},
		sources: actorRowAskSources,
	}
	if ownSession {
		r.tables = []string{"issue_sessions"}
	}
	return c.built(r)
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
	r := actorRowReq{
		path:    "/api/v1/comments/" + commentID + "/followers/" + url.PathEscape(pathSession),
		body:    map[string]any{"actor": c.actorMap()},
		sources: actorRowCommentSources,
	}
	if ownSession {
		r.tables = []string{"issue_sessions"}
	}
	return c.built(r)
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
		r.tables = []string{"issue_sessions"}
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
		// The removal's events are the project document's own, whose append moves its row's
		// last_seq (events.Broker.QueueAppendWithLogins).
		r.tables = []string{"artifacts"}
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

// actorRowRemovalStates are the states an own-session removal of a lone-CR session can meet: none
// of the session's interest and nothing pending, an interest the listener answers from its cache or
// record, and a removal still pending. Each
// can answer differently, so a case records the one it ran in rather than standing for all three.
var actorRowRemovalStates = []string{"cold", "listener-answered", "pending-removal"}

// ownSessionRemoval builds the removal of the session the body names, a row no W or B form is
// accepted on: W has no admission arm for this credential and the row has no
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

// The qualified own-session subscriber controls cover the own-session arm of the
// four subscriber DELETEs, for a non-browser bearer that proves no session with and without the
// person scope, on W, B and H stacks of their own. No build accepts and stores a lone-CR form of this
// arm, so B's later native listener refusal is the failure control: H's field-refusal and no-effect
// assertions run against B, and each boundary the section names must fail there on its own. The
// guard-removal mutant this family kills is H without the actor.id lone-CR refusal in
// bearerSessionActor's unbound branch (server.go:1882, where main only warns), which subscriptionRemover
// reaches at subscribers.go:392: its fresh H case then reads the listener and answers 404.

const (
	actorOwnSessRoleW = "W-own-session"
	actorOwnSessRoleB = "B-own-session"
	actorOwnSessRoleH = "H-own-session"
)

func init() {
	registerIdentifierFamily(identifierFamilyHook{
		Name:        "own-session-subscriber-controls",
		Modes:       []string{idRefModeComplete},
		Implemented: true,
		Run:         runIdentifierOwnSessionSubscriberControls,
	})
}

type actorOwnSessRoute struct {
	entryID  string
	name     string
	v2       bool
	artifact bool
}

var actorOwnSessRoutes = []actorOwnSessRoute{
	{entryID: "r01-delete-api-v1-issues-key-subscribers-session-id-actor-id-own-session", name: "v1-issues"},
	{entryID: "r01-delete-api-v2-issues-key-subscribers-session-id-actor-id-own-session", name: "v2-issues", v2: true},
	{entryID: "r01-delete-api-v1-artifacts-id-subscribers-session-id-actor-id-own-session", name: "v1-artifacts", artifact: true},
	{entryID: "r01-delete-api-v2-artifacts-id-subscribers-session-id-actor-id-own-session", name: "v2-artifacts", v2: true, artifact: true},
}

// actorOwnSessCreds are the two non-browser bearers that prove no session and reach B's own-session
// arm when the raw body and path sessions match: the shared agent token holds no person scope, the
// personal token holds it, and on B neither takes the person fallback because the own-session case
// is answered first (subscribers.go:394).
var actorOwnSessCreds = []struct {
	name string
	cred identifierCredentialKind
}{
	{name: "no-person-scope", cred: credSharedAgent},
	{name: "person-scope", cred: credPersonalPerson},
}

func runIdentifierOwnSessionSubscriberControls(t *testing.T, h *identifierRefusalsHarness) {
	inv := actorRowLoadInventory()
	start := func(role string, input identifierRoleInput) *identifierRoleStack {
		stack := startIdentifierRoleStackWith(t, role, input, h.Rig, identifierStackOptions{DatabaseURL: storetest.Empty(t)})
		t.Cleanup(func() { stack.stop(t) })
		return stack
	}
	w := start(actorOwnSessRoleW, h.Inputs.Warning)
	b := start(actorOwnSessRoleB, h.Inputs.Base)
	hs := start(actorOwnSessRoleH, h.Inputs.Head)

	for ri, rt := range actorOwnSessRoutes {
		entry, ok := inv[rt.entryID]
		if !ok {
			t.Fatalf("inventory has no own-session subscriber entry %s", rt.entryID)
		}
		for _, cr := range actorOwnSessCreds {
			t.Run(rt.name+"/"+cr.name, func(t *testing.T) {
				runActorOwnSessCase(t, h, ri+1, rt, entry, cr.name, cr.cred, w, b, hs)
			})
		}
	}
	t.Run("state-provenance", func(t *testing.T) {
		entry := inv[actorOwnSessRoutes[0].entryID]
		for _, stack := range []*identifierRoleStack{w, b, hs} {
			for _, form := range []string{"leading", "interior", "trailing"} {
				t.Run(stack.Role+"/"+form, func(t *testing.T) {
					actorOwnSessStateProvenance(t, h, entry, stack, form)
				})
			}
		}
	})
}

func runActorOwnSessCase(
	t *testing.T,
	h *identifierRefusalsHarness,
	routeIdx int,
	rt actorOwnSessRoute,
	entry identifierInventoryEntry,
	credName string,
	cred identifierCredentialKind,
	w, b, hs *identifierRoleStack,
) {
	baseSeq := h.caseCounter.Add(100) - 99
	sources := actorRowIssueSources
	if rt.artifact {
		sources = actorRowArtifactSources
	}
	sum := sha256.Sum256([]byte(rt.entryID + "|" + credName))
	loneBase := "os" + hex.EncodeToString(sum[:8])
	ordinarySteps := []string{"ordinary"}
	if rt.v2 {
		ordinarySteps = append(ordinarySteps, "ordinary-keyed", "replay")
	}

	var bObs, hObs map[string]actorReplyObs
	for _, run := range []struct {
		kind  string
		stack *identifierRoleStack
	}{{"W", w}, {"B", b}, {"H", hs}} {
		t.Run(run.kind, func(t *testing.T) {
			obs := actorOwnSessDrive(t, h, run.kind, run.stack, routeIdx, rt, entry, credName, cred, baseSeq, loneBase, sources, ordinarySteps)
			switch run.kind {
			case "B":
				bObs = obs
			case "H":
				hObs = obs
			}
		})
	}

	for _, step := range append(append([]string(nil), ordinarySteps...), "lf", "crlf") {
		t.Run("compare-b-to-h/"+step, func(t *testing.T) {
			bo, bok := bObs[step]
			ho, hok := hObs[step]
			if !bok || !hok {
				t.Fatalf("missing B or H observation for %s/%s/%s", rt.name, credName, step)
			}
			b.quiesce(t, "B before own-session compare "+rt.name+"/"+credName+"/"+step)
			hs.quiesce(t, "H before own-session compare "+rt.name+"/"+credName+"/"+step)
			binder := newIdentifierIDBinder()
			if ho.req.AfterComparison != nil {
				ho.req.AfterComparison(t, &ho.req, b, hs, bo.ans, ho.ans, binder)
			}
			res := compareIdentifierAnswers(
				identifierObservedAnswer{Method: bo.req.Method, Status: bo.ans.status, Header: bo.ans.header, Body: bo.ans.body, Window: bo.win, BuildCommit: b.Health.Commit},
				identifierObservedAnswer{Method: ho.req.Method, Status: ho.ans.status, Header: ho.ans.header, Body: ho.ans.body, Window: ho.win, BuildCommit: hs.Health.Commit},
				identifierComparisonConfig{
					Mode:           compareBToH,
					IDBinder:       binder,
					IDPaths:        ho.req.IDPaths,
					TimestampPaths: ho.req.TimestampPaths,
				},
			)
			if !res.Equal {
				t.Errorf("%s/%s (%s) B-to-H comparison failed:\n  %s", rt.name, credName, step, strings.Join(res.Differences, "\n  "))
			}
		})
	}
}

// actorOwnSessDrive runs one route and credential on one stack: the ordinary own-session removals
// (on v2 also a keyed first removal and its same-key replay), the LF and CRLF spellings, then each
// lone-CR form, unkeyed and, on v2, under a fresh key. The ordinary keyed removal runs first, so the
// lone-CR cases meet request-key records they must leave unchanged.
func actorOwnSessDrive(
	t *testing.T,
	h *identifierRefusalsHarness,
	kind string,
	stack *identifierRoleStack,
	routeIdx int,
	rt actorOwnSessRoute,
	entry identifierInventoryEntry,
	credName string,
	cred identifierCredentialKind,
	baseSeq int64,
	loneBase string,
	sources []actorRowSource,
	ordinarySteps []string,
) map[string]actorReplyObs {
	t.Helper()
	c := actorRowNewCase(t, &identifierCaseEnv{Stack: stack, Project: idRefProjectKey, Form: "ordinary", Seq: baseSeq}, entry, "ordinary")
	version := "v1"
	if rt.v2 {
		version = "v2"
	}
	var target, prefix, topic string
	var tables []string
	if rt.artifact {
		doc := c.seedProjectDoc(c.docName("own"))
		target, prefix = doc.ID, "/api/"+version+"/artifacts/"+doc.ID
		topic = "notifications.dispatch.document." + c.project + "." + doc.Slug + ".>"
		// As buildArtifactSubscriberDelete: the project document's events move its row's last_seq
		// (events.Broker.QueueAppendWithLogins).
		tables = []string{"artifacts"}
	} else {
		issue := c.seedIssue()
		target, prefix = issue.Key, "/api/"+version+"/issues/"+issue.Key
		topic = "notifications.dispatch.issue." + issue.Key + ".>"
		// As buildIssueSubscriberDelete: the session's first event on the issue writes its
		// issue_sessions row (events_issue_sessions_inserted).
		tables = []string{"issue_sessions"}
	}
	extra := append(c.extraTables(tables...), "request_keys", "request_key_steps")
	label := fmt.Sprintf("%s %s/%s", kind, rt.name, credName)
	userAgent := func(step string) string {
		return h.nextUserAgent(strings.ToLower(kind) + "-own-" + rt.name + "-" + credName + "-" + step)
	}
	obs := map[string]actorReplyObs{}

	keyedSession := fmt.Sprintf("ar1os-%d-%s-keyed", routeIdx, credName)
	keyedKey := fmt.Sprintf("ar1os-%d-%s-%d-keyed", routeIdx, credName, baseSeq)
	for i, step := range ordinarySteps {
		session, key := fmt.Sprintf("ar1os-%d-%s-%s", routeIdx, credName, step), ""
		if step != "ordinary" {
			session, key = keyedSession, keyedKey
		}
		if step != "replay" {
			c.registerListenerSession(session, []string{topic})
		}
		req := actorOwnSessBuild(t, c, baseSeq+int64(i+1), prefix+"/subscribers/"+url.PathEscape(session), session, cred, key, nil, sources, extra)
		req.UserAgent = userAgent(step)
		ans, win, logLines := stack.sendBuilt(t, req)
		removedSelf, events := actorOwnSessEvents(t, stack, target, session)
		t.Logf("own-session %s %s: status=%d code=%q key_echo=%v replayed=%q events=[%s]",
			label, step, ans.status, actorOwnSessCode(ans.body), ans.header.Get("Idempotency-Key") != "", ans.header.Get("Idempotency-Replayed"), events)
		if kind == "W" {
			continue
		}
		if ans.status != http.StatusNoContent {
			t.Fatalf("%s %s: status=%d, want the own-session removal's 204 (body=%s)", label, step, ans.status, string(ans.body))
		}
		if removedSelf != 1 {
			t.Errorf("%s %s: %d subscription.removed events record the body session as the remover, want 1", label, step, removedSelf)
		}
		if logs, err := parseDispatchLogOutput([]byte(strings.Join(logLines, "\n"))); err != nil {
			t.Errorf("%s %s: parse logs: %v", label, step, err)
		} else if len(logs.Warnings) != 0 {
			t.Errorf("%s %s: emitted %d identifier warnings, want 0", label, step, len(logs.Warnings))
		}
		obs[step] = actorReplyObs{req: req, ans: ans, win: win}
	}

	for li, form := range []string{"lf", "crlf"} {
		val, _ := actorReplyFormValue(loneBase, form)
		req := actorOwnSessBuild(t, c, baseSeq+int64(4+li), prefix+"/subscribers/"+url.PathEscape(val), val, cred, "", nil, sources, extra)
		req.UserAgent = userAgent(form)
		callStart := actorOwnSessCallStart(stack)
		ans, win, logLines := stack.sendBuilt(t, req)
		interest, _ := actorOwnSessInterest(actorOwnSessCallsSince(stack, callStart))
		t.Logf("own-session %s %s: status=%d code=%q interest_reads=%d", label, form, ans.status, actorOwnSessCode(ans.body), interest)
		if kind == "W" {
			continue
		}
		if logs, err := parseDispatchLogOutput([]byte(strings.Join(logLines, "\n"))); err != nil {
			t.Errorf("%s %s: parse logs: %v", label, form, err)
		} else if len(logs.Warnings) != 0 {
			t.Errorf("%s %s: emitted %d identifier warnings, want 0", label, form, len(logs.Warnings))
		}
		obs[form] = actorReplyObs{req: req, ans: ans, win: win}
	}

	keyings := []bool{false}
	if rt.v2 {
		keyings = append(keyings, true)
	}
	n := 0
	for _, form := range []string{"leading", "interior", "trailing"} {
		for _, keyed := range keyings {
			n++
			seq := baseSeq + 10 + int64(n)
			mode := "unkeyed"
			if keyed {
				mode = "keyed"
			}
			t.Run("lone-cr-"+form+"-"+mode, func(t *testing.T) {
				val, tokens := actorReplyFormValue(loneBase, form)
				key := ""
				if keyed {
					key = fmt.Sprintf("ar1os-%d-%s-%d-%s", routeIdx, credName, seq, form)
				}
				req := actorOwnSessBuild(t, c, seq, prefix+"/subscribers/"+url.PathEscape(val), val, cred, key, tokens, sources, extra)
				req.UserAgent = userAgent(form + "-" + mode)
				actorOwnSessLoneCR(t, kind, stack, label+"/"+form+"/"+mode, req, target, val, key, extra)
			})
		}
	}
	return obs
}

// actorOwnSessLoneCR sends one lone-CR removal and judges it by its stack. On H every field-refusal
// and no-effect assertion must hold. On B the same assertions run, and the ones the section names
// must each fail on their own against B's native listener refusal; W's answer is recorded as its
// historical path.
func actorOwnSessLoneCR(t *testing.T, kind string, stack *identifierRoleStack, label string, req identifierBuiltRequest, target, val, key string, extra []string) {
	t.Helper()
	preKeys := actorReplyReadKeyRows(t, stack)
	stack.quiesce(t, stack.Role+" before own-session "+label)
	before := captureEffectSnapshot(t, context.Background(), stack.Pool, stack.Probes, extra)
	eventsBefore := actorReplyEventCount(t, stack)
	pendingBefore := actorRowPendingRemovals(t, stack, target, val)
	var keyRowsBefore int
	if key != "" {
		keyRowsBefore, _, _ = actorRowKeyRow(t, stack, key)
	}
	callStart := actorOwnSessCallStart(stack)
	ans, _, logLines := stack.sendBuilt(t, req)
	stack.quiesce(t, stack.Role+" after own-session "+label)
	after := captureEffectSnapshot(t, context.Background(), stack.Pool, stack.Probes, extra)
	eventsAfter := actorReplyEventCount(t, stack)
	calls := actorOwnSessCallsSince(stack, callStart)
	var keyRowsAfter, keyStatus int
	var keyCode string
	if key != "" {
		keyRowsAfter, keyStatus, keyCode = actorRowKeyRow(t, stack, key)
	}
	actorReplyAssertPreexistingKeysUnchanged(t, stack, preKeys)

	interest, interestStatus := actorOwnSessInterest(calls)
	state := "cold"
	switch {
	case interestStatus == 0:
		state = "branch-not-reached"
	case pendingBefore > 0:
		state = "pending-removal"
	case interestStatus == http.StatusOK:
		state = "listener-answered"
	}
	var notRun []string
	for _, s := range actorRowRemovalStates {
		if s != state {
			notRun = append(notRun, s)
		}
	}
	checks := actorOwnSessHChecks(label, req, ans, logLines, calls, before, after, eventsBefore, eventsAfter, keyRowsBefore, keyRowsAfter)
	var summary []string
	for _, ch := range checks {
		verdict := "pass"
		if !ch.ok {
			verdict = "fail"
		}
		summary = append(summary, ch.name+"="+verdict)
	}
	t.Logf("own-session %s: status=%d code=%q keyed=%v key_echo=%v interest_reads=%d (status %d) other_listener_calls=%d events %d->%d request_keys %d->%d own_key_rows %d->%d (status=%d code=%q) state=%s pending_before=%d; states not run: %s",
		label, ans.status, actorOwnSessCode(ans.body), key != "", ans.header.Get("Idempotency-Key") != "", interest, interestStatus, len(calls)-interest,
		eventsBefore, eventsAfter, before.Counts["request_keys"], after.Counts["request_keys"], keyRowsBefore, keyRowsAfter, keyStatus, keyCode,
		state, pendingBefore, strings.Join(notRun, ", "))
	t.Logf("own-session %s: H assertions: %s", label, strings.Join(summary, " "))

	switch kind {
	case "W":
		t.Logf("observed W %s: historical path only, neither accepted W success nor the failure control", label)
	case "B":
		if ans.status != http.StatusNotFound || actorOwnSessCode(ans.body) != "SUBSCRIBER_NOT_FOUND" {
			t.Errorf("B %s: status=%d code=%q, want the native listener refusal 404 SUBSCRIBER_NOT_FOUND", label, ans.status, actorOwnSessCode(ans.body))
		}
		if interest == 0 {
			t.Errorf("B %s: made no listener Interest read, so the own-session arm was not reached", label)
		}
		mustFail := []string{"status-code-message", "zero-interest-requests"}
		if key != "" {
			mustFail = append(mustFail, "no-key-echo", "no-new-request-key-row")
			if keyRowsAfter != keyRowsBefore+1 || keyStatus != http.StatusNotFound || keyCode != "SUBSCRIBER_NOT_FOUND" {
				t.Errorf("B %s: own key rows %d->%d status=%d code=%q, want one new row storing 404 SUBSCRIBER_NOT_FOUND",
					label, keyRowsBefore, keyRowsAfter, keyStatus, keyCode)
			}
		} else {
			for _, name := range []string{"no-key-echo", "no-new-request-key-row"} {
				if !actorOwnSessCheckOK(checks, name) {
					t.Errorf("B %s: unkeyed request failed %s; an unkeyed removal stores and echoes no key", label, name)
				}
			}
		}
		for _, name := range mustFail {
			if actorOwnSessCheckOK(checks, name) {
				t.Errorf("B %s: H assertion %s passed against B's native refusal; it must fail there on its own", label, name)
			}
		}
		t.Logf("observed B %s: no accepted W/B form; native listener refusal %d %s after %d Interest read(s) in state %s, qualifies=%v",
			label, ans.status, actorOwnSessCode(ans.body), interest, state, state == "cold" && interest > 0)
	case "H":
		for _, ch := range checks {
			if !ch.ok {
				t.Errorf("H fresh %s: %s: %s", label, ch.name, ch.detail)
			}
		}
	}
}

type actorOwnSessCheck struct {
	name   string
	ok     bool
	detail string
}

// actorOwnSessHChecks is H's complete field-refusal and no-effect assertion of a fresh lone-CR
// removal, each boundary its own check so that one failing cannot stand for another: the listener
// Interest read and the key layer are judged apart from the status, and the request-key tables
// apart from every other table.
func actorOwnSessHChecks(
	label string,
	req identifierBuiltRequest,
	ans httpAnswer,
	logLines []string,
	calls []listenerProxyCall,
	before, after identifierEffectSnapshot,
	eventsBefore, eventsAfter, keyRowsBefore, keyRowsAfter int,
) []actorOwnSessCheck {
	var out []actorOwnSessCheck
	add := func(name string, problems []string) {
		out = append(out, actorOwnSessCheck{name: name, ok: len(problems) == 0, detail: strings.Join(problems, "; ")})
	}

	var refusal []string
	if ans.status != http.StatusBadRequest {
		refusal = append(refusal, fmt.Sprintf("status=%d, want 400", ans.status))
	}
	if rb, err := parseRefusalBody(ans.body); err != nil {
		refusal = append(refusal, fmt.Sprintf("not a refusal body: %v", err))
	} else {
		if rb.Code != "ACTOR_KIND" {
			refusal = append(refusal, fmt.Sprintf("code=%q, want ACTOR_KIND", rb.Code))
		}
		low := strings.ToLower(rb.Error)
		if !strings.Contains(low, "actor.id") || !strings.Contains(low, "lone carriage return") || !strings.Contains(low, "remove") {
			refusal = append(refusal, "message must name actor.id, say it holds a lone carriage return and tell the caller to remove it")
		}
	}
	add("status-code-message", refusal)

	interest, _ := actorOwnSessInterest(calls)
	var problems []string
	if interest != 0 {
		problems = append(problems, fmt.Sprintf("%d listener Interest read(s)", interest))
	}
	add("zero-interest-requests", problems)

	problems = nil
	if other := len(calls) - interest; other != 0 {
		problems = append(problems, fmt.Sprintf("%d other listener call(s)", other))
	}
	add("no-other-listener-calls", problems)

	problems = nil
	if ans.header.Get("Idempotency-Key") != "" {
		problems = append(problems, "the refusal echoed Idempotency-Key")
	}
	add("no-key-echo", problems)

	problems = nil
	if keyRowsAfter != keyRowsBefore {
		problems = append(problems, fmt.Sprintf("own key rows %d->%d", keyRowsBefore, keyRowsAfter))
	}
	if before.Counts["request_keys"] != after.Counts["request_keys"] {
		problems = append(problems, fmt.Sprintf("request_keys %d->%d", before.Counts["request_keys"], after.Counts["request_keys"]))
	}
	add("no-new-request-key-row", problems)

	add("no-row-effects", identifierSnapshotTableDiffs(before, after, map[string]bool{
		"request_keys": true, "request_key_steps": true, "message_send_request_keys": true,
	}))

	problems = nil
	if eventsBefore != eventsAfter {
		problems = append(problems, fmt.Sprintf("events %d->%d", eventsBefore, eventsAfter))
	}
	add("no-events", problems)

	add("no-probe-effects", identifierSnapshotProbeDiffs(before, after, map[string]bool{"listener_requests": true}))

	problems = nil
	if findings := scanIdentifierLeaks(ans.body, ans.header, logLines, identifierLeakScanConfig{CaseID: label, Tokens: req.SideTokens}); len(findings) != 0 {
		problems = append(problems, "layered R4 scanner detected leak: "+formatLeakFindingsSummary(findings))
	}
	add("protected-output", problems)
	return out
}

func actorOwnSessCheckOK(checks []actorOwnSessCheck, name string) bool {
	for _, ch := range checks {
		if ch.name == name {
			return ch.ok
		}
	}
	return false
}

// actorOwnSessStateProvenance tries to reach, through the native listener alone, the two removal
// states besides the cold one: an interest the listener answers for the lone-CR session, and a
// removal of it left pending. A state no native path reaches is never built with SQL or a cache
// row; its record carries the source bound that actorOwnSessCachedBound and actorOwnSessPendingBound
// state, and a state the run does
// produce contradicts that bound and fails. Only the v1 issue route is driven: all four routes read
// the session's interest through the same call (unsubscribeSession, subscribers.go:600), so one
// listener's answer bounds them all.
func actorOwnSessStateProvenance(t *testing.T, h *identifierRefusalsHarness, entry identifierInventoryEntry, stack *identifierRoleStack, form string) {
	t.Helper()
	seq := h.caseCounter.Add(1)
	c := actorRowNewCase(t, &identifierCaseEnv{Stack: stack, Project: idRefProjectKey, Form: "ordinary", Seq: seq}, entry, "ordinary")
	issue := c.seedIssue()
	sum := sha256.Sum256([]byte(fmt.Sprintf("state|%s|%s|%d", stack.Role, form, seq)))
	val, _ := actorReplyFormValue("st"+hex.EncodeToString(sum[:8]), form)
	trimmed := strings.TrimSpace(val)
	auth := http.Header{"Authorization": {"Bearer " + idRefListenerAPIToken}}
	jsonAuth := auth.Clone()
	jsonAuth.Set("Content-Type", "application/json")
	epoch := sha256.Sum256([]byte(val))
	sub := doHTTPRequest(t, stack.DirectHTTP, http.MethodPost, stack.Listener.url("/v1/interests/subscribe"), "", jsonAuth, actorRowMarshal(t, map[string]any{
		"session_id":   val,
		"dir":          "/work/idref-actor-row",
		"title":        "own-session state provenance",
		"host":         "idref-actor-row",
		"topics":       []string{"notifications.dispatch.issue." + issue.Key + ".>"},
		"capabilities": []string{"aside", "btw", "steer"},
		"delivery":     map[string]any{"consumer": true, "epoch": "ep-" + hex.EncodeToString(epoch[:6])},
	}))
	read := doHTTPRequest(t, stack.DirectHTTP, http.MethodGet, stack.Listener.url("/v1/interests/"+url.PathEscape(val)), "", auth, "")
	var listedRaw, listedTrimmed bool
	if list := doHTTPRequest(t, stack.DirectHTTP, http.MethodGet, stack.Listener.url("/v1/sessions"), "", auth, ""); list.status == http.StatusOK {
		if sessions, err := parseNativeListenerSessions(list.body); err == nil {
			for _, s := range sessions {
				listedRaw = listedRaw || s.SessionID == val
				listedTrimmed = listedTrimmed || s.SessionID == trimmed
			}
		}
	}
	cached := read.status == http.StatusOK
	t.Logf("state %s %s cached-interest: established=%v (subscribe=%d interest_read=%d listed_raw=%v listed_trimmed=%v); source: unsubscribeSession reads the interest (subscribers.go:600), which the listener answers from its cache or its bucket (cmd/listener/api.go:2578, internal/store/interest_reads.go:186-195)",
		stack.Role, form, cached, sub.status, read.status, listedRaw, listedTrimmed)

	path := "/api/v1/issues/" + issue.Key + "/subscribers/" + url.PathEscape(val)
	remove := func(step string) {
		hdr := stack.credentialHeaders(t, credSharedAgent, http.MethodDelete, path)
		hdr.Set("Content-Type", "application/json")
		hdr.Set("User-Agent", h.nextUserAgent("own-state-"+form+"-"+step))
		ans := doHTTPRequest(t, stack.DirectHTTP, http.MethodDelete, stack.Process.url(path), idRefCanonicalHost, hdr, actorRowMarshal(t, map[string]any{"actor": actorRowSession(val)}))
		t.Logf("state %s %s %s removal: status=%d code=%q", stack.Role, form, step, ans.status, actorOwnSessCode(ans.body))
	}
	if cached {
		remove("listener-answered")
	}
	pending := actorRowPendingRemovals(t, stack, issue.Key, val)
	if pending > 0 {
		remove("pending-removal")
	}
	cold := fmt.Sprintf("subscribe=%d interest_read=%d listed_raw=%v listed_trimmed=%v pending=%d",
		sub.status, read.status, listedRaw, listedTrimmed, pending)
	scope := fmt.Sprintf("this classification covers W 6cece6d2 and B 9e78cb99 (this stack: %s at %s). %s", stack.Role, stack.Health.Commit, actorOwnSessHDiffCheck)
	if stack.Role == actorOwnSessRoleH {
		scope = fmt.Sprintf("the source classification covers W 6cece6d2 and B 9e78cb99; this stack runs H at %s. This record alone does not classify H: its writer and exact-key diff check must be recorded separately. %s", stack.Health.Commit, actorOwnSessHDiffCheck)
	}
	for _, st := range []struct {
		name    string
		reached bool
		bound   string
	}{
		{name: "cached-interest", reached: cached, bound: actorOwnSessCachedBound},
		{name: "pending-removal", reached: pending > 0, bound: actorOwnSessPendingBound},
	} {
		if st.reached {
			t.Errorf("state %s %s %s: produced natively (%s), which the source bound says no native writer can do: %s",
				stack.Role, form, st.name, cold, st.bound)
			continue
		}
		t.Logf("state %s %s %s record:\n  (1) source bound: %s\n  (2) observed outcome: none; the state was not produced. The cold results here (%s) and in every lone-CR case (listener Interest read answered 400, zero pending rows) are consistent with the bound; they are not an observation of this state.\n  (3) v9 limit: %s\n  (4) %s\n  (5) scope: %s",
			stack.Role, form, st.name, st.bound, cold, actorOwnSessV9Limit, actorOwnSessPending204, scope)
	}
}

// The source bound on the two unreached own-session states, at B 9e78cb99 with the matching W
// 6cece6d2 lines.
const (
	actorOwnSessCachedBound = "unsubscribeSession reads the interest of the untrimmed path session (internal/dispatch/api/subscribers.go:599-600 at B, :381 at W) " +
		"through the listener's adminInterestsHandler, which reads the path id untrimmed (cmd/listener/api.go:2536,2578 at B; :2428,2470 at W), " +
		"from its cache first, and the cache does not check the key (internal/store/interest_reads.go:186-195 at B, :188 at W); a watcher delivery is also stored without a key check " +
		"(internal/store/interest_cache.go:76). So the bound rests on writers: every native Envoy bucket write and read runs KeyValue.check, whose validSubject refuses \" \\t\\r\\n\" " +
		"(internal/bus/kv.go:394-401 at B, :365-372 at W; internal/bus/nats.go:3574-3576 at B, :3538-3540 at W); every cache write other than a watcher delivery follows such a successful " +
		"bucket call, and a watcher delivery carries only keys a write stored, so no native writer stores a key holding a CR, and on a miss the bucket read is refused and the listener " +
		"answers 400. Subscribe trims a leading or trailing CR (cmd/listener/api.go:4138 at B, :3968 at W), so the interest is stored under the trimmed id, and a lookup of the CR-bearing id " +
		"never reads it because the cache matches the exact key (internal/kvwatch/copy.go:76 at B, :73 at W); an interior CR is refused at registration admission (503, " +
		"cmd/listener/api.go:4202-4208 at B) or at the interest plan read (400), so nothing reaches the bucket or the cache. Excluded: a key a direct bucket write stored, the case " +
		"internal/dispatch/envoy/client.go:810-815 names, which v9 forbids manufacturing (\"Do not manufacture native acceptance with synthetic SQL, cache or pending-removal rows.\")."
	actorOwnSessPendingBound = "the only writer of subscription.remove_requested is unsubscribeSession (internal/dispatch/api/subscribers.go:644 at B, :426 at W), which writes it only after " +
		"Envoy.Interest returned topics matching this owner (subscribers.go:600-637 at B, :381-419 at W), which needs the cached-interest state. The client maps the listener's 400 to " +
		"ErrNotFound (internal/dispatch/envoy/client.go:825 at B, :778 at W), so the removal goes to finishPendingRemoval, whose query matches the exact payload session_id " +
		"(subscribers.go:479 at B, :261 at W), finds no row and answers 404 (subscribers.go:567-575 at B, :349-357 at W); a pending row stored under a trimmed id is never read for the " +
		"CR-bearing id, and no route accepts an event type from the caller. Excluded: a pending row written outside that writer, by SQL or otherwise, which v9 forbids manufacturing " +
		"(\"Do not manufacture native acceptance with synthetic SQL, cache or pending-removal rows.\")."
	actorOwnSessV9Limit    = "A state with unestablished native provenance is not a native control row, an automatic accepted-W fallback, a fabricated fixture or a passed case."
	actorOwnSessPending204 = "the pending-removal 204 branch of finishPendingRemoval (internal/dispatch/api/subscribers.go:576-585 at B, :358-367 at W) was never observed natively; it is " +
		"not observed native acceptance."
	actorOwnSessHDiffCheck = "When a real H exists, check its diff for any change to a writer of interests or of subscription.remove_requested, and for any change to a line this bound " +
		"cites: the untrimmed path id in adminInterestsHandler and in unsubscribeSession, the exact-key cache lookup, the exact-match pending query, validSubject, the subscribe trim " +
		"and the client's 400-to-ErrNotFound mapping. With none, the bound carries to H; with one, H's classification is open again."
)

func actorOwnSessBuild(
	t *testing.T,
	c *actorRowCase,
	seq int64,
	path, actorID string,
	cred identifierCredentialKind,
	key string,
	tokens []identifierSideTokenPair,
	sources []actorRowSource,
	extra []string,
) identifierBuiltRequest {
	t.Helper()
	stepCase := *c
	stepCase.t = t
	stepCase.env = &identifierCaseEnv{Stack: c.stack, Project: c.env.Project, Form: "ordinary", Seq: seq}
	stepCase.form = "ordinary"
	stepCase.actorID = actorID
	stepCase.sideTokens = tokens
	req := stepCase.built(actorRowReq{
		path:    path,
		body:    map[string]any{"actor": actorRowSession(actorID)},
		cred:    cred,
		sources: sources,
	})
	req.IdempotencyKey = key
	req.ExtraTables = extra
	return req
}

// actorOwnSessEvents reads the subscription events of session on target, as kinds and flags that
// carry no protected value, and counts the removals recorded as made by the body session itself.
func actorOwnSessEvents(t *testing.T, stack *identifierRoleStack, target, session string) (removedSelf int, summary string) {
	t.Helper()
	rows, err := stack.Pool.Query(context.Background(), `
		SELECT type, coalesce(actor->>'kind', ''), coalesce(actor->>'id', '') = $2 FROM events
		WHERE (issue_key = $1 OR artifact_id::text = $1) AND type LIKE 'subscription.%' AND payload->>'session_id' = $2
		ORDER BY id`, target, session)
	if err != nil {
		t.Fatalf("read %s subscription events: %v", stack.Role, err)
	}
	defer rows.Close()
	var parts []string
	for rows.Next() {
		var typ, actorKind string
		var self bool
		if err := rows.Scan(&typ, &actorKind, &self); err != nil {
			t.Fatalf("scan %s subscription event: %v", stack.Role, err)
		}
		parts = append(parts, fmt.Sprintf("%s(actor=%s self=%v)", typ, actorKind, self))
		if typ == "subscription.removed" && actorKind == "session" && self {
			removedSelf++
		}
	}
	return removedSelf, strings.Join(parts, " ")
}

func actorOwnSessCode(body []byte) string {
	if rb, err := parseRefusalBody(body); err == nil {
		return rb.Code
	}
	return ""
}

func actorOwnSessCallStart(stack *identifierRoleStack) int {
	lp := stack.Probes.ListenerProxy
	lp.mu.Lock()
	defer lp.mu.Unlock()
	return len(lp.calls)
}

func actorOwnSessCallsSince(stack *identifierRoleStack, start int) []listenerProxyCall {
	lp := stack.Probes.ListenerProxy
	lp.mu.Lock()
	defer lp.mu.Unlock()
	return append([]listenerProxyCall(nil), lp.calls[start:]...)
}

// actorOwnSessInterest counts the listener Interest reads among calls and gives the first one's
// status, 0 where none was made.
func actorOwnSessInterest(calls []listenerProxyCall) (reads, firstStatus int) {
	for _, call := range calls {
		if call.Method == http.MethodGet && strings.HasPrefix(call.Path, "/v1/interests/") {
			if reads == 0 {
				firstStatus = call.Status
			}
			reads++
		}
	}
	return reads, firstStatus
}
