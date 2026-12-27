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
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
<<<<<<< HEAD
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
||||||| merged common ancestors
=======
	"github.com/sjawhar/legion/daemon/internal/treelock"
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
)

// pullRequestsProject is the Dispatch project the issues below are recorded under,
// pullRequestsNow the instant their state is projected at, pullRequestsCaller the address its
// callers ask from, in no pod, so each is served the contract it states, and pullRequestsOperator
// the operator bearer of the daemon, which every state read of these tests presents.
const (
	pullRequestsProject  = "LEGION"
	pullRequestsCaller   = "192.0.2.1:41000"
	pullRequestsOperator = "pull-requests-operator-bearer"
)

var pullRequestsNow = time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)

// pullRequestsState is the daemon's own state source over a real store: the state the projection
// builds in the route's own snapshot, with no claim, and with the waits of the review rounds the
// workflow core judges waiting on GitHub (projection.Inputs.Rounds), as the daemon's source answers
// it.
type pullRequestsState struct{}

func (pullRequestsState) State(ctx context.Context, tx pgx.Tx) (api.State, []supervise.Claim, error) {
	records := record.NewStore()
	state, err := projection.Project(ctx, projection.Inputs{Tx: tx, Store: records, Project: pullRequestsProject, Now: pullRequestsNow,
		Rounds: workflow.New(records, workflow.Config{Project: pullRequestsProject}, nil, workflowtest.Core)})
	return state, nil, err
}

// Record is the state's record of one issue, answered as State answers the whole state.
func (p pullRequestsState) Record(ctx context.Context, tx pgx.Tx, _ string, _ *runtime.CallerPod) (api.State, []supervise.Claim, error) {
	return p.State(ctx, tx)
}

func (pullRequestsState) ObservedState(ctx context.Context, tx pgx.Tx) (api.State, []supervise.Claim, error) {
	observed, err := projection.Observe(ctx, projection.ObservedInputs{Tx: tx, Store: record.NewStore(), Project: pullRequestsProject, Now: pullRequestsNow})
	return observed, nil, err
}

// Claim answers no claim: the state this source answers holds none.
func (pullRequestsState) Claim(context.Context, pgx.Tx, claim.Token) (supervise.Claim, bool, error) {
	return supervise.Claim{}, false, nil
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
// owner/name#number with its state and review decision, each of `pullRequests` the same way with
// its task and whether the issue links it, nil where the issue carries no `pullRequests` key, and
// the head its `mergeWait` waits on, "" where it carries no `mergeWait`.
type servedPullRequests struct {
	pullRequest string
	set         []string
	waitsOn     string
}

// equal says whether s and other serve the same pull requests, an empty set apart from no
// `pullRequests` key.
func (s servedPullRequests) equal(other servedPullRequests) bool {
	return s.pullRequest == other.pullRequest && slices.Equal(s.set, other.set) && (s.set == nil) == (other.set == nil) &&
		s.waitsOn == other.waitsOn
}

// pullRequestsOf reads servedPullRequests off one served issue.
func pullRequestsOf(t *testing.T, issue map[string]json.RawMessage) servedPullRequests {
	t.Helper()
	type pull struct {
		Repo           string `json:"repo"`
		Number         int    `json:"number"`
		State          string `json:"state"`
		ReviewDecision string `json:"reviewDecision"`
		Task           string `json:"task"`
		Linked         *bool  `json:"linked"`
	}
	var served servedPullRequests
	var one pull
	if raw, ok := issue["pullRequest"]; ok {
		if err := json.Unmarshal(raw, &one); err != nil {
			t.Fatalf("decode the pull request %s: %v", raw, err)
		}
		served.pullRequest = fmt.Sprintf("%s#%d %s decision=%q", one.Repo, one.Number, one.State, one.ReviewDecision)
	}
	if raw, ok := issue["mergeWait"]; ok {
		var wait struct {
			WaitsOn string `json:"waitsOn"`
		}
		if err := json.Unmarshal(raw, &wait); err != nil {
			t.Fatalf("decode the merge wait %s: %v", raw, err)
		}
		served.waitsOn = wait.WaitsOn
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
		served.set = append(served.set, fmt.Sprintf("%s#%d %s task=%q linked=%t decision=%q", pr.Repo, pr.Number, pr.State, pr.Task, *pr.Linked,
			pr.ReviewDecision))
	}
	return served
}

// stateServedAt is the answer of GET target, the state or an issue's record, asked from
// pullRequestsCaller stating contract in the plugin's contract header, with the operator's bearer
// (pullRequestsOperator), since every state read presents a credential of the daemon.
func stateServedAt(t *testing.T, handler http.Handler, target string, contract int) []byte {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("Authorization", "Bearer "+pullRequestsOperator)
	request.RemoteAddr = pullRequestsCaller
	request.Header.Set("Legion-Plugin-Contract", strconv.Itoa(contract))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("%s stating %d = %d, want 200; body %s", target, contract, recorder.Code, recorder.Body)
	}
	return recorder.Body.Bytes()
}

// `pullRequest` is the task's own pull request, open or merged, for every caller, a caller below
// the contract entry that added `pullRequests` among them, which reads it as the issue's one pull
// request and is served no `pullRequests`, a key its strict reader does not name. Only an issue
// with no pull request of its own serves as `pullRequest` the newest open one of its set. The
// plugin's completion reads it as the task's own: its exception for a branch GitHub deleted once
// the task's pull request merged holds only where `pullRequest` is merged
// (packages/pi-shared/src/handoff-record.ts). The state is the daemon's own projection over a real
// store, served through the route each plugin reads, and the record route serves each issue as the
// state does.
//
// Three of the four issues have no plan rows, so the pull request on an issue's own
// branch is its task's own, its merge. The fourth stands in reviewing on its run, which the seed of
// that phase writes (recordtest.SeedAt): its plan is the default plan, whose one task, default,
// holds the issue's own branch, so the pull request there is that task's own. Each pull request of
// another repository is one its issue links:
//   - LEGION-401's own acme/widgets#40 is open beside acme/gadgets#7, which GitHub changed after #40
//     and whose number is the lower. Its `pullRequest` is #40.
//   - LEGION-403's own acme/widgets#43 merged and GitHub deleted its branch, which the record holds
//     nothing of, while acme/gadgets#9 is open. Its `pullRequest` is #43, merged.
//   - LEGION-404 has no pull request of its own, and acme/gadgets#12 and acme/gizmos#3 are open:
//     the set's order of repositories and numbers puts #12 first, and #12 has the higher number,
//     but GitHub changed #3 last. Its `pullRequest` is acme/gizmos#3, the newest by GitHub's clock
//     (record.PullRequest.ChangedAfter).
//   - LEGION-405 is in reviewing. Its own acme/widgets#45 merged, and its reviewer has decided
//     nothing; acme/gadgets#14 is open, approved at its head, and blocked by GitHub there. Its
//     `pullRequest` is #45, merged, with no decision, and it carries no `mergeWait`: a planned
//     issue serves its merging task's wait (api/contract_20261204155717_tasks.go), the task's own
//     #45 is merged and approved by no round, so that wait is nil, and a caller below the entry is
//     served the same nil rather than a wait on #14's head. Its set serves each pull request with
//     the decision of its own round: #14 approved, #45 none.
//
// A caller at the entry reads each issue's set under `pullRequests`, in the order of repositories
// and numbers, each marked linked or not, with the task whose branch it is on: default for
// the reviewing issue's own #45, and no task for every other pull request, since a linked pull request of
// another repository is no task's and the other issues have no plan rows.
//
// The faults it catches are a `pullRequest` that is a newer open pull request of the set in place of
// the task's own, open (LEGION-401) or merged (LEGION-403); one that is the first open pull request
// of the set rather than the newest, where the issue has none of its own (LEGION-404); a
// `pullRequest` built from another pull request than the task's own, a `mergeWait` on a linked
// pull request's head served for a planned issue whose merging task waits on nothing, or the task's
// own served with the decision of a linked pull request's round (the issue in reviewing); and a body below the
// entry that carries `pullRequests`, which that reader refuses whole.
func TestACallerBelowTheContractSeesTheTasksOwnPullRequest(t *testing.T) {
	entry := pullRequestsEntry(t)
	ctx := context.Background()
	st := testpg.CloneStore(t, "legion_api_test")
	records := record.NewStore()
	token, err := claim.ProjectToken(pullRequestsProject)
	if err != nil {
		t.Fatalf("project token of %s: %v", pullRequestsProject, err)
	}
	merged := pullRequestsNow.Add(-30 * time.Minute)
	issues := []struct {
		key    string
		phase  phase.Phase
		status string
		// seeded is whether the issue stands on the plan and the run of its phase, as the seed of
		// that phase writes them (recordtest.SeedAt); every other issue is written with no plan
		// rows (recordtest.WriteIssue).
		seeded bool
		pulls  []record.PullRequest
		want   servedPullRequests
	}{
		{key: "LEGION-401", phase: phase.Implementing, status: "in_progress",
			pulls: []record.PullRequest{
				{Issue: "LEGION-401", Repo: "acme/widgets", Number: 40, Branch: claim.IssueBranch("LEGION-401"), Base: "main",
					HeadSHA: "4040404040404040404040404040404040404040", State: record.PullRequestOpen, HeadUpdatedAt: pullRequestsNow.Add(-2 * time.Hour),
					Generation: 1, Failing: []string{}},
				{Issue: "LEGION-401", Repo: "acme/gadgets", Number: 7, Branch: claim.IssueBranch("LEGION-401"), Base: "main", Linked: true,
					HeadSHA: "0707070707070707070707070707070707070707", State: record.PullRequestOpen, HeadUpdatedAt: pullRequestsNow.Add(-time.Hour),
					Generation: 1, Failing: []string{}},
			},
			want: servedPullRequests{pullRequest: `acme/widgets#40 open decision=""`, set: []string{
				`acme/gadgets#7 open task="" linked=true decision=""`, `acme/widgets#40 open task="" linked=false decision=""`}}},
		{key: "LEGION-403", phase: phase.Implementing, status: "in_progress",
			pulls: []record.PullRequest{
				{Issue: "LEGION-403", Repo: "acme/widgets", Number: 43, Branch: claim.IssueBranch("LEGION-403"), Base: "main",
					HeadSHA: "4343434343434343434343434343434343434343", State: record.PullRequestMerged, HeadUpdatedAt: merged,
					MergedAt: merged, MergeSHA: "a343434343434343434343434343434343434343", MergedAsOwn: true, Generation: 1, Failing: []string{}},
				{Issue: "LEGION-403", Repo: "acme/gadgets", Number: 9, Branch: claim.IssueBranch("LEGION-403"), Base: "main", Linked: true,
					HeadSHA: "0909090909090909090909090909090909090909", State: record.PullRequestOpen, HeadUpdatedAt: pullRequestsNow.Add(-time.Hour),
					Generation: 1, Failing: []string{}},
			},
			want: servedPullRequests{pullRequest: `acme/widgets#43 merged decision=""`, set: []string{
				`acme/gadgets#9 open task="" linked=true decision=""`, `acme/widgets#43 merged task="" linked=false decision=""`}}},
		{key: "LEGION-404", phase: phase.Implementing, status: "in_progress",
			pulls: []record.PullRequest{
				{Issue: "LEGION-404", Repo: "acme/gadgets", Number: 12, Branch: claim.IssueBranch("LEGION-404"), Base: "main", Linked: true,
					HeadSHA: "1212121212121212121212121212121212121212", State: record.PullRequestOpen, HeadUpdatedAt: pullRequestsNow.Add(-2 * time.Hour),
					Generation: 1, Failing: []string{}},
				{Issue: "LEGION-404", Repo: "acme/gizmos", Number: 3, Branch: claim.IssueBranch("LEGION-404"), Base: "main", Linked: true,
					HeadSHA: "0303030303030303030303030303030303030303", State: record.PullRequestOpen, HeadUpdatedAt: pullRequestsNow.Add(-time.Hour),
					Generation: 1, Failing: []string{}},
				{Issue: "LEGION-404", Repo: "acme/gizmos", Number: 10, Branch: "fix/person", Base: "main", Linked: true,
					HeadSHA: "1010101010101010101010101010101010101010", State: record.PullRequestOpen, HeadUpdatedAt: pullRequestsNow,
					Generation: 1, Failing: []string{}},
			},
			want: servedPullRequests{pullRequest: `acme/gizmos#3 open decision=""`, set: []string{
				`acme/gadgets#12 open task="" linked=true decision=""`, `acme/gizmos#3 open task="" linked=true decision=""`}}},
		{key: "LEGION-405", phase: phase.Reviewing, status: "needs_review", seeded: true,
			pulls: []record.PullRequest{
				{Issue: "LEGION-405", Repo: "acme/widgets", Number: 45, Branch: claim.IssueBranch("LEGION-405"), Base: "main",
					HeadSHA: "4545454545454545454545454545454545454545", State: record.PullRequestMerged, HeadUpdatedAt: merged,
					MergedAt: merged, MergeSHA: "a545454545454545454545454545454545454545", MergedAsOwn: true, Generation: 1, Failing: []string{}},
				{Issue: "LEGION-405", Repo: "acme/gadgets", Number: 14, Branch: claim.IssueBranch("LEGION-405"), Base: "main", Linked: true,
					HeadSHA: "1414141414141414141414141414141414141414", State: record.PullRequestOpen, MergeState: record.MergeStateBlocked,
					HeadUpdatedAt: pullRequestsNow.Add(-time.Hour), Generation: 1, Failing: []string{},
					ReviewDecision: &record.ReviewDecision{State: "approved", Head: "1414141414141414141414141414141414141414"}},
			},
			want: servedPullRequests{pullRequest: `acme/widgets#45 merged decision=""`, set: []string{
				`acme/gadgets#14 open task="" linked=true decision="approved"`, `acme/widgets#45 merged task="default" linked=false decision=""`}}},
	}
	if err := store.TransactScoped(ctx, st.Pool(), "record the issues", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		for _, issue := range issues {
			written := record.Issue{Key: issue.key, Tree: issue.key, Project: pullRequestsProject, Title: issue.key,
				Phase: issue.phase, Generation: 1, Status: issue.status, Rank: "A", HandedOver: true, LastDispatchSeq: 1, Repo: "acme/widgets",
				DefaultBranch: "main", GitHubRepo: "acme/widgets"}
			var err error
			if issue.seeded {
				_, err = recordtest.SeedAt(ctx, tx, records, written, issue.phase)
			} else {
				err = recordtest.WriteIssue(ctx, tx, records, written)
			}
			if err != nil {
				return err
			}
			if _, err := records.OpenTreeLifecycle(ctx, tx, token, issue.key, treelifecycle.AuthorityWorkflow); err != nil {
				return err
			}
			// The person's approval of the root's spec, so its tree is not held by its gate.
			if err := records.PutGate(ctx, tx, record.DesignGate{Issue: issue.key, Step: record.DesignStepSpec, ArtifactID: "artifact-" + issue.key,
				LatestVersion: 1, ApprovedVersion: new(1), EverOpened: true}); err != nil {
				return err
			}
			// A link is the issue's record, which PutPullRequest writes nothing of, so the pull
			// requests marked Linked are linked here.
			var links []record.PullRequestLink
			for _, pr := range issue.pulls {
				if err := records.PutPullRequest(ctx, tx, pr); err != nil {
					return err
				}
				if pr.Linked {
					links = append(links, record.PullRequestLink{Issue: issue.key, Repo: pr.Repo, Number: pr.Number})
				}
			}
			if err := records.ReplacePullRequestLinks(ctx, tx, issue.key, links); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("record the issues: %v", err)
	}

	handler := api.NewServer("127.0.0.1", 8437, api.Options{State: pullRequestsState{}, StateTransactions: st.Pool(), OperatorToken: pullRequestsOperator}).Handler
	for _, tc := range []struct {
		name     string
		contract int
		set      bool
	}{
		{name: "a caller stating the entry", contract: entry, set: true},
		{name: "a caller stating the contract before it", contract: entry - 1},
	} {
		var body struct {
			Issues map[string]map[string]json.RawMessage `json:"issues"`
		}
		if err := json.Unmarshal(stateServedAt(t, handler, "/legion/v1/state", tc.contract), &body); err != nil {
			t.Fatalf("%s: decode the state: %v", tc.name, err)
		}
		for _, issue := range issues {
			want := issue.want
			if !tc.set {
				want.set = nil
			}
			if got := pullRequestsOf(t, body.Issues[issue.key]); !got.equal(want) {
				t.Errorf("%s: the state serves %s the pull request %s, the set %q (key carried %t) and a merge wait on %q, want %s, %q (key carried %t) and %q",
					tc.name, issue.key, got.pullRequest, got.set, got.set != nil, got.waitsOn, want.pullRequest, want.set, want.set != nil, want.waitsOn)
			}
			var issueRecord map[string]json.RawMessage
			if err := json.Unmarshal(stateServedAt(t, handler, "/legion/v1/issues/"+issue.key+"/record", tc.contract), &issueRecord); err != nil {
				t.Fatalf("%s: decode the record of %s: %v", tc.name, issue.key, err)
			}
			if got := pullRequestsOf(t, issueRecord); !got.equal(want) {
				t.Errorf("%s: the record of %s serves the pull request %s, the set %q (key carried %t) and a merge wait on %q, want what the state should serve, %s, %q and %q",
					tc.name, issue.key, got.pullRequest, got.set, got.set != nil, got.waitsOn, want.pullRequest, want.set, want.waitsOn)
			}
		}
	}
}
