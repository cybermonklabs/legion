package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

func TestTheRetainedWaitsViewNamesTheClaimOfEachNativeLaunchFromTheDaemonAlone(t *testing.T) {
	t.Parallel()
	w := newNativeWaitWorker(t)
	const launchlessIssue = "LEGION-219"
	reader := &waitCandidateAuthority{taskWaitAuthority: w.authority}
	opts := w.h.pauseOptions(w.h.svc)
	opts.Dispatch = reader
	opts.State = fakeSource{state: State{Issues: map[string]Issue{
		nativeWaitIssue: {Key: nativeWaitIssue, Status: "in_progress"},
		launchlessIssue: {Key: launchlessIssue, Status: "in_progress"},
	}}}
	opts.StateTransactions = w.h.store.Pool()
	w.h.harness.serveWith(opts)
	current, known := ContractNumber(nativeTaskWaitReadContract)
	if !known {
		t.Fatalf("the registry holds no number for entry %d", nativeTaskWaitReadContract)
	}
	read := func(key, query string, contract int) map[string]json.RawMessage {
		t.Helper()
		response := w.h.request(http.MethodGet, "/legion/v1/issues/"+key+"/record"+query, nil, http.Header{
			"Authorization":      {"Bearer " + testOperatorToken},
			pluginContractHeader: {strconv.Itoa(contract)},
		})
		if response.Code != http.StatusOK {
			t.Fatalf("read the record of %s%s at contract %d: %d %s", key, query, contract, response.Code, response.Body)
		}
		if query != "" && response.Header().Get(report.StateViewHeader) != report.RetainedWaitsView {
			t.Fatalf("the record of %s%s names the view %q, want %q", key, query, response.Header().Get(report.StateViewHeader), report.RetainedWaitsView)
		}
		var members map[string]json.RawMessage
		decodeInto(t, response, &members)
		return members
	}
	claimsOf := func(what string, members map[string]json.RawMessage) []TaskLaunchClaimView {
		t.Helper()
		raw, carried := members["taskLaunchClaims"]
		if !carried {
			t.Fatalf("%s carries no taskLaunchClaims: %v", what, members)
		}
		var claims []TaskLaunchClaimView
		if err := json.Unmarshal(raw, &claims); err != nil || claims == nil {
			t.Fatalf("%s's taskLaunchClaims is %s, want a list (%v)", what, raw, err)
		}
		return claims
	}

	const view = "?view=" + report.RetainedWaitsView
	want := []TaskLaunchClaimView{{Task: nativeWaitTask, Attempt: nativeWaitAttempt, Launch: 1, Session: w.worker.session, Claim: w.worker.token}}
	if got := claimsOf("the retained-waits view of "+nativeWaitIssue, read(nativeWaitIssue, view, DaemonAPIVersion())); !slices.Equal(got, want) {
		t.Errorf("the retained-waits view of %s lists the launch claims %+v, want %+v", nativeWaitIssue, got, want)
	}
	if got := claimsOf("the retained-waits view of "+launchlessIssue, read(launchlessIssue, view, DaemonAPIVersion())); len(got) != 0 {
		t.Errorf("the retained-waits view of %s, which has no launch, lists %+v, want an empty list", launchlessIssue, got)
	}
	if len(reader.reads) != 0 || len(reader.projects) != 0 {
		t.Errorf("the retained-waits view asked Dispatch for issues %v and projects %v, want no Dispatch read", reader.reads, reader.projects)
	}
	if _, carried := read(nativeWaitIssue, view, current-1)["taskLaunchClaims"]; carried {
		t.Errorf("a caller at contract %d, below native-task-wait-read, got taskLaunchClaims", current-1)
	}
	if _, carried := read(nativeWaitIssue, view, current)["taskLaunchClaims"]; !carried {
		t.Errorf("a caller at contract %d, native-task-wait-read itself, got no taskLaunchClaims", current)
	}
	if _, carried := read(nativeWaitIssue, "", DaemonAPIVersion())["taskLaunchClaims"]; carried {
		t.Errorf("the plain record of %s carries taskLaunchClaims, which only the retained-waits view lists", nativeWaitIssue)
	}
}
