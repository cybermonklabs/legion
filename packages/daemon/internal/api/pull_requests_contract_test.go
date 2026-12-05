package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// pullRequestsProject is the Dispatch project the issues below are recorded under,
// pullRequestsNow the instant their state is projected at, and pullRequestsCaller the address its
// callers ask from, in no pod, so each is served the contract it states.
const (
	pullRequestsProject = "LEGION"
	pullRequestsCaller  = "192.0.2.1:41000"
)

var pullRequestsNow = time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)

// pullRequestsState is the daemon's own state source over a real store: the state the projection
// builds in the route's own snapshot, with no claim, as the daemon's source answers it.
type pullRequestsState struct{}

func (pullRequestsState) State(ctx context.Context, tx pgx.Tx) (api.State, []supervise.Claim, error) {
	state, err := projection.Project(ctx, projection.Inputs{Tx: tx, Store: record.NewStore(), Project: pullRequestsProject, Now: pullRequestsNow})
	return state, nil, err
}

func (pullRequestsState) ObservedState(ctx context.Context, tx pgx.Tx) (api.State, []supervise.Claim, error) {
	observed, err := projection.Observe(ctx, projection.ObservedInputs{Tx: tx, Store: record.NewStore(), Project: pullRequestsProject, Now: pullRequestsNow})
	return observed, nil, err
}

// pullRequestsEntry is the number this build gives the contract entry that added each issue's
// `pullRequests`.
func pullRequestsEntry(t *testing.T) int {
	t.Helper()
	for _, entry := range api.NumberedEntries() {
		if entry.Slug == "pull-requests" {
			return entry.Number
		}
	}
	t.Fatal("this build registers no contract entry pull-requests")
	return 0
}

// servedPullRequests is what one served issue carries of its pull requests: `pullRequest` as
// owner/name#number, and each of `pullRequests` the same way with its task and whether the issue
// links it, nil where the issue carries no `pullRequests` key.
type servedPullRequests struct {
	pullRequest string
	set         []string
}

// pullRequestsOf reads servedPullRequests off one served issue.
func pullRequestsOf(t *testing.T, issue map[string]json.RawMessage) servedPullRequests {
	t.Helper()
	type pull struct {
		Repo   string `json:"repo"`
		Number int    `json:"number"`
		Task   string `json:"task"`
		Linked *bool  `json:"linked"`
	}
	var served servedPullRequests
	var one pull
	if raw, ok := issue["pullRequest"]; ok {
		if err := json.Unmarshal(raw, &one); err != nil {
			t.Fatalf("decode the pull request %s: %v", raw, err)
		}
		served.pullRequest = fmt.Sprintf("%s#%d", one.Repo, one.Number)
	}
	raw, carried := issue["pullRequests"]
	if !carried {
		return served
	}
	var each []pull
	if err := json.Unmarshal(raw, &each); err != nil {
		t.Fatalf("decode the pull requests %s: %v", raw, err)
	}
	served.set = []string{}
	for _, pr := range each {
		if pr.Linked == nil {
			t.Fatalf("the pull request %s#%d of the set carries no `linked`, which every pull request of it carries", pr.Repo, pr.Number)
		}
		served.set = append(served.set, fmt.Sprintf("%s#%d task=%q linked=%t", pr.Repo, pr.Number, pr.Task, *pr.Linked))
	}
	return served
}

// stateServedAt is the answer of GET target, the state or an issue's record, asked from
// pullRequestsCaller stating contract in the plugin's contract header.
func stateServedAt(t *testing.T, handler http.Handler, target string, contract int) []byte {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.RemoteAddr = pullRequestsCaller
	request.Header.Set("Legion-Plugin-Contract", strconv.Itoa(contract))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("%s stating %d = %d, want 200; body %s", target, contract, recorder.Code, recorder.Body)
	}
	return recorder.Body.Bytes()
}

// A caller below the contract entry that added `pullRequests` (dispatch://INFRA-5910 D8) reads the
// newest open pull request of an issue's set as `pullRequest`, as every caller does, and is served
// no `pullRequests`, a key its strict reader does not name. The state is the daemon's own
// projection over a real store, served through the route each plugin reads.
//
// LEGION-401 has no plan rows and two open pull requests: acme/widgets#40 on its own branch, the
// issue's merge, and acme/gadgets#7, which the issue links, which GitHub changed after #40 and whose
// number is the lower. Each caller reads acme/gadgets#7 as `pullRequest`: the newest by GitHub's
// clock (record.PullRequest.ChangedAfter), neither the issue's merge nor the higher number. A
// caller at the entry reads both under `pullRequests`, in the set's order of repositories and
// numbers, each marked linked or not, with no task, since the issue has no plan rows. The record
// route serves the issue as the state does.
//
// The faults it catches are a body below the entry that carries `pullRequests`, which that reader
// refuses whole, and a `pullRequest` that is the issue's merge while a newer one of its set is open.
func TestACallerBelowTheContractSeesTheNewestOpenPullRequest(t *testing.T) {
	entry := pullRequestsEntry(t)
	ctx := context.Background()
	st := testpg.CloneStore(t, "legion_api_test")
	records := record.NewStore()
	token, err := claim.ProjectToken(pullRequestsProject)
	if err != nil {
		t.Fatalf("project token of %s: %v", pullRequestsProject, err)
	}
	const open = "LEGION-401"
	if err := store.Transact(ctx, st.Pool(), func(_ context.Context, tx pgx.Tx) error {
		if err := records.PutIssue(ctx, tx, record.Issue{Key: open, Tree: open, Project: pullRequestsProject, Title: open, Phase: phase.Implementing,
			Generation: 1, Status: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets"}); err != nil {
			return err
		}
		if _, err := records.OpenTreeLifecycle(ctx, tx, token, open, treelifecycle.AuthorityWorkflow); err != nil {
			return err
		}
		// The person's approval of the root's spec, so its tree is not held by its gate.
		if err := records.PutGate(ctx, tx, record.DesignGate{Issue: open, Step: record.DesignStepSpec, ArtifactID: "artifact-" + open,
			LatestVersion: 1, ApprovedVersion: new(1), EverOpened: true}); err != nil {
			return err
		}
		for _, pr := range []record.PullRequest{
			{Issue: open, Repo: "acme/widgets", Number: 40, Branch: claim.IssueBranch(open), Base: "main", HeadSHA: "4040404040404040404040404040404040404040",
				State: record.PullRequestOpen, HeadUpdatedAt: pullRequestsNow.Add(-2 * time.Hour), Generation: 1, Failing: []string{}},
			{Issue: open, Repo: "acme/gadgets", Number: 7, Branch: "fix/widgets-401", Base: "main", HeadSHA: "0707070707070707070707070707070707070707",
				State: record.PullRequestOpen, HeadUpdatedAt: pullRequestsNow.Add(-time.Hour), Generation: 1, Failing: []string{}},
		} {
			if err := records.PutPullRequest(ctx, tx, pr); err != nil {
				return err
			}
		}
		return records.ReplacePullRequestLinks(ctx, tx, open, []record.PullRequestLink{{Issue: open, Repo: "acme/gadgets", Number: 7}})
	}); err != nil {
		t.Fatalf("record the issues: %v", err)
	}

	handler := api.NewServer("127.0.0.1", 8437, api.Options{State: pullRequestsState{}, StateTransactions: st.Pool()}).Handler
	for _, tc := range []struct {
		name     string
		contract int
		set      []string
	}{
		{name: "a caller stating the entry", contract: entry,
			set: []string{`acme/gadgets#7 task="" linked=true`, `acme/widgets#40 task="" linked=false`}},
		{name: "a caller stating the contract before it", contract: entry - 1},
	} {
		var body struct {
			Issues map[string]map[string]json.RawMessage `json:"issues"`
		}
		if err := json.Unmarshal(stateServedAt(t, handler, "/legion/v1/state", tc.contract), &body); err != nil {
			t.Fatalf("%s: decode the state: %v", tc.name, err)
		}
		want := servedPullRequests{pullRequest: "acme/gadgets#7", set: tc.set}
		if got := pullRequestsOf(t, body.Issues[open]); got.pullRequest != want.pullRequest || !slices.Equal(got.set, want.set) || (got.set == nil) != (want.set == nil) {
			t.Errorf("%s: the state serves %s the pull request %s and the set %q (key carried %t), want %s and %q (key carried %t)",
				tc.name, open, got.pullRequest, got.set, got.set != nil, want.pullRequest, want.set, want.set != nil)
		}
		var issueRecord map[string]json.RawMessage
		if err := json.Unmarshal(stateServedAt(t, handler, "/legion/v1/issues/"+open+"/record", tc.contract), &issueRecord); err != nil {
			t.Fatalf("%s: decode the record of %s: %v", tc.name, open, err)
		}
		if got := pullRequestsOf(t, issueRecord); got.pullRequest != want.pullRequest || !slices.Equal(got.set, want.set) || (got.set == nil) != (want.set == nil) {
			t.Errorf("%s: the record of %s serves the pull request %s and the set %q (key carried %t), want what the state serves, %s and %q",
				tc.name, open, got.pullRequest, got.set, got.set != nil, want.pullRequest, want.set)
		}
	}
}
