//go:build !testhooks

package api

import (
	"net/http"
	"testing"
)

// A daemon built without the testhooks tag serves no test exec route: the operator's request is
// answered "no route", and no command reaches a runtime that could run it.
func TestANormalBuildServesNoTestExecRoute(t *testing.T) {
	t.Parallel()
	fake := &testExecFake{}
	reply := postTestExec(t, fake, testOperatorToken, `{"issue":"LEGION-7","argv":["cat","/proc/1/status"]}`)
	if reply.Code != http.StatusNotFound {
		t.Fatalf("POST %s = %d %s, want 404: a normal build serves no test route", testExecPath, reply.Code, reply.Body.String())
	}
	if asked, _ := fake.calls(); len(asked) != 0 {
		t.Fatalf("the runtime was asked to run a command for %q", asked)
	}
}
