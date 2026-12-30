//go:build testhooks

package apitest

import (
	"net/http"
	"testing"
)

func CommentBodyPutRequest(t *testing.T, id, login string, ifMatch []string, input map[string]any) *http.Request {
	t.Helper()
	request := NewDispatchRequest(t, http.MethodPut, "/api/v2/comments/"+id+"/body", input, login)
	for _, tag := range ifMatch {
		request.Header.Add("If-Match", tag)
	}
	return request
}
