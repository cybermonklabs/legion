//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func (rig *RoleRouteReplies) ReplyMessageV2(t *testing.T, message model.Message, session string, reply map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	reply["actor"] = map[string]any{"kind": "session", "id": session}
	reply["attempt"] = 1
	return apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v2/messages/"+message.ID+"/replies", reply)
}

func (rig *RoleRouteReplies) ReplyCommentV2(t *testing.T, comment apitest.MentionedCommentRead, session string, reply map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	reply["actor"] = map[string]any{"kind": "session", "id": session}
	reply["attempt"] = 1
	return apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v2/comments/"+comment.ID+"/replies", reply)
}
