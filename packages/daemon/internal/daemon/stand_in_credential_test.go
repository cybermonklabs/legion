package daemon

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

// fromTheDaemon reports whether r carries bearer, the credential the daemon under test presents to
// a stand-in. Any other request is another process's: the loopback port the kernel gives a
// stand-in may be one a process of the machine still sends to. It is answered 404 and logged, with
// its method and path quoted and cut short, and fails nothing, so a stand-in's power to fail the
// test stays with the daemon's own requests.
func fromTheDaemon(t *testing.T, w http.ResponseWriter, r *http.Request, bearer string) bool {
	t.Helper()
	if r.Header.Get("Authorization") == "Bearer "+bearer {
		return true
	}
	t.Logf("a stand-in answered 404 to %.16q %.200q, which carries no credential of the daemon's", r.Method, r.URL.Path)
	w.WriteHeader(http.StatusNotFound)
	return false
}

// dispatchBoard starts a Dispatch board, closed when the test ends, and answers its URL. The board
// answers the daemon's whoami for a token the package's broker minted (scratchBroker.answersWhoami),
// serves handler to each request that presents the token the broker minted for a daemon's own
// session (legion-daemon:<P>) under DPoP, as a daemon on dispatch_token_broker presents it, and
// answers any other request 404, as fromTheDaemon answers a stranger. Every Dispatch board of
// daemon_test.go starts here.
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

// workflowBranchGitHub is newBranchGitHub for a daemon whose GitHub App leases a
// workflowTokenRecorder mints: it serves each request that carries their token (workflowAppToken)
// and answers any other request 404 (fromTheDaemon), so it records no read or create of another
// process's.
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
