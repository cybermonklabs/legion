//go:build testhooks

package testserver

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func (rig *RewriteRig) RewriteWith(id string, body any) *httptest.ResponseRecorder {
	rig.T.Helper()
	return apitest.DispatchRequest(rig.T, rig.Handler, http.MethodPut, "/api/v2/asks/"+id+"/rewrite", body, "alice")
}

func (rig *RewriteRig) RewriteWithout(id string) *httptest.ResponseRecorder {
	rig.T.Helper()
	return rig.RewriteWith(id, nil)
}

func (rig *RewriteRig) RewriteUnsized(id string) *httptest.ResponseRecorder {
	rig.T.Helper()
	request := apitest.RawDispatchRequest(http.MethodPut, "/api/v2/asks/"+id+"/rewrite", "", "alice")
	request.Body = io.NopCloser(strings.NewReader(""))
	request.ContentLength = -1
	request.TransferEncoding = []string{"chunked"}
	response := httptest.NewRecorder()
	rig.Handler.ServeHTTP(response, request)
	return response
}

func (rig *RewriteRig) InstructionsOf(id string) *string {
	rig.T.Helper()
	var instructions *string
	if err := rig.Database.Pool.QueryRow(context.Background(), `select instructions from ask_rewrites where ask_id = $1::uuid`, id).Scan(&instructions); err != nil {
		rig.T.Fatalf("read ask %s's run's instructions: %v", id, err)
	}
	return instructions
}
