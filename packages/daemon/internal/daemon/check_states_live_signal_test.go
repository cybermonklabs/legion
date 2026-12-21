//go:build e2e

package daemon

import (
	"net/http"
	"testing"
	"time"
)

// The stand-in of GitHub learns the CI reconcile pass's token from the pass's App check alone: the
// API client's own listings of the installation's repositories (the rate reading's, one to a page,
// and a scoped token's check, two to a page) and its other reads teach it no token, so with no
// pass the rig's wait for the pass's token (awaitReconcileToken) never ends. The App check's
// listing, a hundred to a page as githubapp's walkPages asks, teaches it that token, and a read of
// a head made with it is the pass's while the same read made with another minted token is state
// settlement's.
func TestTheStatesStandInLearnsTheReconcileTokenFromTheAppCheckAlone(t *testing.T) {
	t.Parallel()
	g := startStatesGitHub(t)
	since := time.Now()
	const api, pass = statesMintPrefix + "1", statesMintPrefix + "2"
	read := func(token, target string) {
		t.Helper()
		request, err := http.NewRequest(http.MethodGet, g.url+target, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "token "+token)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatalf("GET %s: %v", target, err)
		}
		_ = response.Body.Close()
	}

	read(api, "/installation/repositories?per_page=1")
	read(api, "/installation/repositories?per_page=2")
	read(api, "/repos/"+liveRepo+"/pulls/1")
	if g.learnedReconcileToken(since) {
		t.Fatalf("the stand-in learned a reconcile token from the API client's reads alone: %s", g.summary(since))
	}

	read(pass, "/installation/repositories?page=1&per_page=100")
	if !g.learnedReconcileToken(since) {
		t.Fatalf("the stand-in did not learn the token of the App check's listing: %s", g.summary(since))
	}
	head := "/repos/" + liveRepo + "/commits/0123456789abcdef0123456789abcdef01234567/check-runs"
	read(pass, head)
	read(api, head)
	makers := map[string][]string{}
	for _, request := range g.since(since) {
		if request.path == head {
			makers[request.token] = append(makers[request.token], request.maker)
		}
	}
	if got := makers[pass]; len(got) != 1 || got[0] != statesMakerReconcile {
		t.Errorf("the head read under the App check's token was attributed to %v, want [%s]", got, statesMakerReconcile)
	}
	if got := makers[api]; len(got) != 1 || got[0] != statesMakerSettlement {
		t.Errorf("the head read under the API client's token was attributed to %v, want [%s]", got, statesMakerSettlement)
	}
}
