//go:build testhooks

package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func init() {
	routesWithNoPluginBody["POST "+TestExecRoute] = "only a build with the testhooks tag serves it, to the operator's tests"
}

// A daemon built with the testhooks tag serves the test exec route to the operator: it sends the
// command to the runtime for the issue's actor, or the controller's for no issue, with the
// request's timeout or DefaultTestExecTimeout, and answers the launcher's result; it refuses a
// request with no operator token, no command or a key that is not an issue's, and answers 404 for
// an issue with no actor.
func TestATesthooksBuildServesTheTestExecRouteToTheOperator(t *testing.T) {
	t.Parallel()
	fake := &testExecFake{result: shimwire.LauncherTestExecResult{ID: "x1", ExitCode: 3, Ended: "exit status 3", Stdout: []byte("out\n"), Stderr: []byte("err\n"), StderrCut: true}}
	reply := postTestExec(t, fake, testOperatorToken, `{"issue":"LEGION-7","argv":["cat","/proc/1/status"],"dir":"/workspace","timeoutMs":5000}`)
	if reply.Code != http.StatusOK {
		t.Fatalf("POST %s = %d %s, want 200", TestExecRoute, reply.Code, reply.Body.String())
	}
	var answer TestExecResponse
	if err := json.Unmarshal(reply.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if want := (TestExecResponse{ExitCode: 3, Ended: "exit status 3", Stdout: "out\n", Stderr: "err\n", StderrCut: true}); answer != want {
		t.Fatalf("the answer is %+v, want %+v", answer, want)
	}
	asked, sent := fake.calls()
	if want := (shimwire.LauncherTestExec{Argv: []string{"cat", "/proc/1/status"}, Dir: "/workspace", TimeoutMs: 5000}); len(asked) != 1 || asked[0] != "LEGION-7" || !reflect.DeepEqual(sent[0], want) {
		t.Fatalf("the runtime was asked %q with %+v, want LEGION-7 with %+v", asked, sent, want)
	}

	controller := &testExecFake{}
	if reply := postTestExec(t, controller, testOperatorToken, `{"argv":["true"]}`); reply.Code != http.StatusOK {
		t.Fatalf("a request for the controller's actor = %d %s, want 200", reply.Code, reply.Body.String())
	}
	if asked, sent := controller.calls(); len(asked) != 1 || asked[0] != "" || sent[0].TimeoutMs != DefaultTestExecTimeout.Milliseconds() {
		t.Fatalf("the runtime was asked %q with %+v, want the controller's actor with the default timeout", asked, sent)
	}

	for _, tc := range []struct {
		name   string
		err    error
		bearer string
		body   string
		status int
		code   string
	}{
		{name: "no operator token", body: `{"argv":["true"]}`, status: http.StatusForbidden},
		{name: "no command", bearer: testOperatorToken, body: `{"issue":"LEGION-7","argv":[]}`, status: http.StatusBadRequest, code: TestExecInvalid},
		{name: "a key that is not an issue's", bearer: testOperatorToken, body: `{"issue":"legion","argv":["true"]}`, status: http.StatusBadRequest, code: TestExecInvalid},
		{name: "an issue with no actor", err: fmt.Errorf("issue LEGION-7: %w", runtime.ErrNoActor), bearer: testOperatorToken, body: `{"issue":"LEGION-7","argv":["true"]}`,
			status: http.StatusNotFound, code: TestExecNoActor},
		{name: "a launcher that runs no test exec", err: errors.New("the actor's launcher did not say in its hello that it runs launcher_test_exec"), bearer: testOperatorToken,
			body: `{"issue":"LEGION-7","argv":["true"]}`, status: http.StatusBadGateway, code: TestExecFailed},
	} {
		refused := &testExecFake{err: tc.err}
		reply := postTestExec(t, refused, tc.bearer, tc.body)
		if reply.Code != tc.status || (tc.code != "" && !strings.Contains(reply.Body.String(), tc.code)) {
			t.Errorf("%s: POST %s = %d %s, want %d %s", tc.name, TestExecRoute, reply.Code, reply.Body.String(), tc.status, tc.code)
		}
		if asked, _ := refused.calls(); tc.err == nil && len(asked) != 0 {
			t.Errorf("%s: the runtime was asked %q", tc.name, asked)
		}
	}
}
