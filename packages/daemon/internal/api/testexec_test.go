package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const testExecPath = "/legion/v1/test/exec"

type testExecFake struct {
	treeOnlyReleaser
	result shimwire.LauncherTestExecResult
	err    error
	mu     sync.Mutex
	asked  []string
	sent   []shimwire.LauncherTestExec
}

func (f *testExecFake) TestExec(_ context.Context, issue string, request shimwire.LauncherTestExec) (shimwire.LauncherTestExecResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, issue)
	f.sent = append(f.sent, request)
	return f.result, f.err
}

func (f *testExecFake) calls() ([]string, []shimwire.LauncherTestExec) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.asked...), append([]shimwire.LauncherTestExec(nil), f.sent...)
}

func postTestExec(t *testing.T, fake *testExecFake, bearer, body string) *httptest.ResponseRecorder {
	t.Helper()
	server := NewServer("127.0.0.1", 0, Options{
		OperatorToken:   testOperatorToken,
		DispatchProject: testDispatchProject,
		Releaser:        fake,
		Log:             slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	request := httptest.NewRequest(http.MethodPost, testExecPath, strings.NewReader(body))
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	reply := httptest.NewRecorder()
	server.Handler.ServeHTTP(reply, request)
	return reply
}
