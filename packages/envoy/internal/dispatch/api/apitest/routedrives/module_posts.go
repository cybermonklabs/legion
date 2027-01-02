//go:build testhooks

package routedrives

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(ReadRowDrives, "ReadRowDrives", map[string]apitest.RowDrive{
	"GET /api/v1/comments/{id}/followers": {Target: "/api/v1/comments/$comment/followers",
		Statement: apitest.StatementOf(`'followed_by'[^)]*\)\s+f\s+where\s+f\.follows\b`)},
	"GET /api/v1/messages/_test/queued":        {Target: "/api/v1/messages/_test/queued", FromMemory: apitest.TestHookRead},
	"GET /api/v2/broadcasts":                   {Target: "/api/v2/broadcasts", Statement: apitest.StatementOf(`\bb\.id::text,\s*b\.author,\s*b\.body\b`)},
	"GET /api/v2/broadcasts/{id}":              {Target: "/api/v2/broadcasts/$broadcast", Statement: apitest.StatementOf(`\bfrom\s+broadcasts\s+where\s+id\s*=\s*\$1\b`)},
	"GET /api/v2/comments":                     {Target: "/api/v2/comments?issue=$issue", Statement: apitest.StatementOf(`\bfrom\s+comments\s+listed\b`)},
	"GET /api/v2/issues/{key}/comments":        {Target: "/api/v2/issues/$issue/comments", Statement: apitest.StatementOf(`\bfrom\s+comment_watermarks\b`)},
	"GET /api/v2/agents/{session_id}/comments": {Target: "/api/v2/agents/$session/comments", Statement: apitest.StatementOf(`\bwith\s+direct_roots\s+as\s*\(\s*select\s+c\.id\s+as\s+root_id\b`)},
	"GET /api/v2/issues/{key}/comment-threads": {Target: "/api/v2/issues/$issue/comment-threads", Statement: apitest.StatementOf(`\bfrom\s+comment_watermarks\b`)},
	"GET /api/v2/issues/{key}/message-threads": {Target: "/api/v2/issues/$issue/message-threads", Statement: apitest.StatementOf(`\bfrom\s+unnest\(\$1::uuid\[\]\)\s+with\s+ordinality\s+picked\(thread_id,\s+pos\)\s+join\s+comments\b`)},
})

var _ = readDriveCopies.Add("readDriveCopies", map[string]driveCopy{
	"GET /api/v2/agents/{session_id}/messages": {From: "GET /api/v1/agents/{session_id}/messages"},
	"GET /api/v2/issues/{key}/messages":        {From: "GET /api/v1/issues/{key}/messages"},
	"GET /api/v2/artifacts/{id}/comments":      {From: "GET /api/v1/artifacts/{id}/comments"},
	"GET /api/v2/comments/{id}":                {From: "GET /api/v1/comments/{id}", Target: "/api/v2/comments/$comment?include=blocks"},
	"GET /api/v2/comments/{id}/followers":      {From: "GET /api/v1/comments/{id}/followers"},
	"GET /api/v2/comments/{id}/body":           {From: "GET /api/v1/comments/{id}/blocks", Target: "/api/v2/comments/$comment/body"},
	"GET /api/v2/comments/{id}/corrections":    {From: "GET /api/v1/comments/{id}/history", Target: "/api/v2/comments/$correctedComment/corrections"},
	"GET /api/v2/messages/{id}":                {From: "GET /api/v1/messages/{id}", Target: "/api/v2/messages/$message?include=blocks"},
	"GET /api/v2/messages/{id}/corrections":    {From: "GET /api/v1/messages/{id}/history", Target: "/api/v2/messages/$correctedMessage/corrections"},
	"GET /api/v2/_test/messages/queued":        {From: "GET /api/v1/messages/_test/queued", Target: "/api/v2/_test/messages/queued"},
})
