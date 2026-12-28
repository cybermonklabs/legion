package daemon

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubtest"
)

func fromTheDaemon(t *testing.T, w http.ResponseWriter, r *http.Request, bearer string) bool {
	t.Helper()
	if r.Header.Get("Authorization") == "Bearer "+bearer {
		return true
	}
	t.Logf("a stand-in answered 404 to %.16q %.200q, which carries no credential of the daemon's", r.Method, r.URL.Path)
	w.WriteHeader(http.StatusNotFound)
	return false
}

func dispatchBoard(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	broker := sharedScratchBroker()
	server := httptest.NewServer(broker.answersWhoami(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if answer, minted := broker.presented(r); minted && strings.HasPrefix(answer.Session, dispatch.DaemonSession("")) {
			handler(w, r)
			return
		}
		t.Logf("a stand-in answered 404 to %.16q %.200q, which carries no credential of the daemon's", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	})))
	t.Cleanup(server.Close)
	return server.URL
}

func workflowBranchGitHub(t *testing.T, answer func() (int, string)) *branchGitHub {
	t.Helper()
	g := &branchGitHub{answer: answer, defaultBranch: "main"}
	handle := g.handle(t, nil)
	g.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if fromTheDaemon(t, w, r, workflowAppToken) {
			handle(w, r)
		}
	}})
	return g
}
