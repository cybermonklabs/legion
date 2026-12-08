//go:build e2e_forkruns_stub

package main

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// This file is in a build tagged e2e_forkruns_stub alone, the `legion` of the live proof's row
// S59, which no release build sets. There `legion fork-runs` sends its requests to the stub
// server LEGION_FORK_RUNS_STUB_URL names, plain http or https, which answers like GitHub's run
// search and keeps it slicing; every other subcommand, `legion gh` and `legion gh-journal`
// among them, is the real one. The stub gets no token: its client sends no Authorization header.
// Its requests do not go through the relay, which sends each request over TLS to the host the
// request names (ghRelay.ServeHTTP) and so cannot reach a stub on a plain-http loopback address;
// they are journaled all the same, with the journal's own start and answered, as the relay
// journals its attempts, so the turn's journal stays whole. With the variable unset, or in any
// other build, the command is the real one.

// forkRunsStubVar names the stub server's base URL.
const forkRunsStubVar = "LEGION_FORK_RUNS_STUB_URL"

func init() {
	forkRunsStub = forkRunsStubClient
}

func forkRunsStubClient(call *ghCallRecord, repo ghrepo.Repository, head string) (forkRunsClient, bool, error) {
	base := call.env[forkRunsStubVar]
	if base == "" {
		return forkRunsClient{}, false, nil
	}
	target, err := url.Parse(base)
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Host == "" || target.User != nil {
		return forkRunsClient{}, false, errors.New(forkRunsStubVar + " is no http or https URL of a stub server")
	}
	call.repository = repo.String()
	transport := ghJournalTransport{journal: call.journal, next: &http.Transport{}}
	return forkRunsClient{http: &http.Client{Transport: transport}, base: strings.TrimSuffix(base, "/"), repo: repo, head: head}, true, nil
}

// ghJournalTransport journals each request it sends as the relay does: a start before it, and a
// response once its headers arrive.
type ghJournalTransport struct {
	journal *ghJournal
	next    http.RoundTripper
}

func (t ghJournalTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	journaled, err := t.journal.start(request.Context(), "gh", request.Method, request.URL)
	if err != nil {
		return nil, err
	}
	response, err := t.next.RoundTrip(request)
	if err == nil {
		journaled.answered(time.Now(), response.StatusCode, response.Header)
	}
	return response, err
}
