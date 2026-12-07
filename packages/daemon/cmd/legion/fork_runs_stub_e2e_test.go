//go:build e2e_forkruns_stub

package main

import (
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testnats"
)

// In a build tagged e2e_forkruns_stub, `legion fork-runs` sends its requests to the stub server
// LEGION_FORK_RUNS_STUB_URL names, with no token, and journals each of them in the unit
// LEGION_GH_JOURNAL_UNIT names. Run with `go test -tags e2e_forkruns_stub -run
// TestForkRunsSendsItsRequestsToTheStubUnderTheTag ./cmd/legion/`.
func TestForkRunsSendsItsRequestsToTheStubUnderTheTag(t *testing.T) {
	t.Parallel()
	var times []time.Time
	for i := range 150 {
		times = append(times, forkRunsNewest.Add(-time.Duration(i)*time.Minute))
	}
	stub := &forkRunsGitHub{t: t, runs: forkRunsAt(times...)}
	listener, err := testnats.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(stub)
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	env := map[string]string{"XDG_STATE_HOME": t.TempDir(), forkRunsStubVar: server.URL}
	ghJournalOpenUnit(t, env, "fork-runs-stub")
	env[ghJournalUnitVar] = "fork-runs-stub"
	code, stdout, stderr := legionIn(t, t.TempDir(), env, "", "fork-runs", "--repo", "acme/widgets", "--head", forkRunsTestHead)
	if result := forkRunsOutput(t, code, stdout, stderr); result.Result != forkRunsComplete || result.Requests != 2 || len(result.Runs) != 150 {
		t.Errorf("the read = %s, %d requests, %d runs; want the stub's 150 runs in 2, complete", result.Result, result.Requests, len(result.Runs))
	}
	searches := stub.taken()
	if len(searches) != 2 || slices.ContainsFunc(searches, func(search forkRunsSearch) bool { return search.authorization != "" }) {
		t.Errorf("the stub got %+v; want the 2 pages, with no Authorization header", searches)
	}
	address, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	records := ghJournalRead(t, env, "fork-runs-stub")
	if shape := ghJournalShape(records); !slices.Equal(shape, []string{"unit_open", "request_start 1", "response 1", "request_start 2", "response 2"}) {
		t.Fatalf("the journal holds %q, want a start and a response for each page", shape)
	}
	for _, record := range records[1:] {
		if record["api_host"] != address.Host || record["route"] != "/repos/acme/widgets/actions/runs?head_sha&page&per_page" {
			t.Errorf("the journal records %v %v, want the stub's host and the run search", record["api_host"], record["route"])
		}
	}
}
