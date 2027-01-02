//go:build testhooks

package testserver

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = unreadableRowWritesByModule.Add("unreadableRowWritesByModule", map[string]func(s *UnreadableRowSeeds) []UnreadableRowWrite{
	"posts": func(s *UnreadableRowSeeds) []UnreadableRowWrite {
		return []UnreadableRowWrite{
			{Route: "PATCH /api/v2/comments/{id}", Method: http.MethodPatch, Path: "/api/v2/comments/{id}",
				Body: map[string]any{"body": apitest.UnreadableRowEdited}, RefusedBody: map[string]any{"body": 7},
				Missing: apicode.CommentNotFound, Seed: s.Comment("A remark the v2 edit names.")},
			{Route: "PUT /api/v2/comments/{id}/body", Method: http.MethodPut, Path: "/api/v2/comments/{id}/body",
				Body: map[string]any{"body": apitest.UnreadableRowEdited}, RefusedBody: map[string]any{"body": 7},
				Missing: apicode.CommentNotFound, Seed: s.CommentBody("A remark the body's replacement names.")},
			{Route: "DELETE /api/v2/comments/{id}", Method: http.MethodDelete, Path: "/api/v2/comments/{id}",
				RefusedBody: map[string]any{"actor": 7}, Missing: apicode.CommentNotFound, Seed: s.Comment("A remark the v2 delete names.")},
			{Route: "PUT /api/v2/comments/{id}/state resolved", Method: http.MethodPut, Path: "/api/v2/comments/{id}/state",
				Body: map[string]any{"state": "resolved"}, RefusedBody: map[string]any{"state": "resolved", "actor": 7}, namesSession: true, delegation: true,
				Missing: apicode.CommentNotFound, Seed: s.Comment("A remark the v2 resolve names.")},
			{Route: "PUT /api/v2/comments/{id}/state accepted", Method: http.MethodPut, Path: "/api/v2/comments/{id}/state",
				Body: map[string]any{"state": "accepted"}, RefusedBody: map[string]any{"state": "accepted", "actor": 7}, delegation: true,
				Missing: apicode.CommentNotFound, Seed: s.Suggestion("delta")},
			{Route: "PUT /api/v2/comments/{id}/state rejected", Method: http.MethodPut, Path: "/api/v2/comments/{id}/state",
				Body: map[string]any{"state": "rejected"}, RefusedBody: map[string]any{"state": "rejected", "actor": 7}, delegation: true,
				Missing: apicode.CommentNotFound, Seed: s.Suggestion("hotel")},
			{Route: "PUT /api/v2/comments/{id}/state open", Method: http.MethodPut, Path: "/api/v2/comments/{id}/state",
				Body: map[string]any{"state": "open"}, RefusedBody: map[string]any{"state": "open", "actor": 7}, delegation: true,
				Missing: apicode.CommentNotFound, Seed: s.ResolvedComment("A remark the v2 reopen names.")},
			{Route: "PATCH /api/v2/messages/{id}", Method: http.MethodPatch, Path: "/api/v2/messages/{id}",
				Body: map[string]any{"body": apitest.UnreadableRowEdited}, RefusedBody: map[string]any{"body": 7},
				Missing: apicode.MessageNotFound, Seed: s.Message("A note the v2 edit names.")},
			{Route: "DELETE /api/v2/messages/{id}", Method: http.MethodDelete, Path: "/api/v2/messages/{id}",
				RefusedBody: map[string]any{"actor": 7}, Missing: apicode.MessageNotFound, Seed: s.Message("A note the v2 delete names.")},
		}
	},
})

var _ = apitest.AppendRows(&AsOfEqualityRows, "AsOfEqualityRows", asOfRoute, []AsOfRow{
	{Route: "GET /api/v2/comments/{id}", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		return asOfTargets("/api/v2/comments/"+w.threadRoot, "/api/v2/comments/"+w.longComment, "/api/v2/comments/"+w.deletedComment)
	}},
	{Route: "GET /api/v2/comments/{id}/corrections", Reads: asOfPages(func(w *AsOfWorld) string {
		return "/api/v2/comments/" + w.threadRoot + "/corrections"
	}, "?limit=1&offset=1")},
	{Route: "GET /api/v2/issues/{key}/comments", Reads: asOfPages(func(w *AsOfWorld) string {
		return "/api/v2/issues/" + w.Parent + "/comments"
	}, "?limit=2&offset=1")},
	{Route: "GET /api/v2/artifacts/{id}/comments", Reads: asOfPages(func(w *AsOfWorld) string {
		return "/api/v2/artifacts/" + w.handbook + "/comments"
	}, "?limit=1", "?limit=1&offset=1")},
	{Route: "GET /api/v2/issues/{key}/messages", Reads: asOfPages(func(w *AsOfWorld) string {
		return "/api/v2/issues/" + w.Parent + "/messages"
	}, "?limit=2&offset=1")},
	{Route: "GET /api/v2/messages/{id}", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		return asOfTargets("/api/v2/messages/"+w.delivered, "/api/v2/messages/"+w.editedMessage, "/api/v2/messages/"+w.deletedMessage)
	}},
	{Route: "GET /api/v2/messages/{id}/corrections", Reads: asOfPages(func(w *AsOfWorld) string {
		return "/api/v2/messages/" + w.editedMessage + "/corrections"
	})},
})

func asOfTargets(targets ...string) []apitest.AsOfRead {
	reads := make([]apitest.AsOfRead, len(targets))
	for index, target := range targets {
		reads[index] = apitest.AsOfRead{Target: target}
	}
	return reads
}

func asOfPages(list func(w *AsOfWorld) string, pages ...string) func(w *AsOfWorld) []apitest.AsOfRead {
	return func(w *AsOfWorld) []apitest.AsOfRead {
		targets := []string{list(w)}
		for _, page := range pages {
			targets = append(targets, list(w)+page)
		}
		return asOfTargets(targets...)
	}
}
