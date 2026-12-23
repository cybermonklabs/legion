package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// servedCloseWait is what one served issue carries of its `closeWait`: whether it carries the key,
// its `since`, and each of its `pullRequests` as owner/name#number with its hold and since, nil
// where the wait carries no `pullRequests` key.
type servedCloseWait struct {
	carried bool
	since   string
	held    []string
}

// closeWaitOf reads servedCloseWait off one served issue.
func closeWaitOf(t *testing.T, issue map[string]json.RawMessage) servedCloseWait {
	t.Helper()
	raw, carried := issue["closeWait"]
	if !carried {
		return servedCloseWait{}
	}
	var wait map[string]json.RawMessage
	if err := json.Unmarshal(raw, &wait); err != nil {
		t.Fatalf("decode the close wait %s: %v", raw, err)
	}
	served := servedCloseWait{carried: true}
	if since, ok := wait["since"]; ok {
		if err := json.Unmarshal(since, &served.since); err != nil {
			t.Fatalf("decode the close wait's since %s: %v", since, err)
		}
	}
	held, ok := wait["pullRequests"]
	if !ok {
		return served
	}
	var each []struct {
		Repo   string    `json:"repo"`
		Number int       `json:"number"`
		Hold   string    `json:"hold"`
		Since  time.Time `json:"since"`
	}
	if err := json.Unmarshal(held, &each); err != nil {
		t.Fatalf("decode the close wait's pull requests %s: %v", held, err)
	}
	served.held = []string{}
	for _, pr := range each {
		served.held = append(served.held, fmt.Sprintf("%s#%d %s since %s", pr.Repo, pr.Number, pr.Hold, pr.Since.UTC().Format(time.RFC3339)))
	}
	return served
}

// The pull requests of an issue's set that hold its close while it waits in verifying are what the
// close waits for (dispatch://INFRA-5910 D4), so the state's and the record's `closeWait` name each
// of them under `pullRequests`, as close-wait.md does, from the pull-requests entry on. A caller
// below that entry is served the rest of the wait and no `pullRequests` in it, a key its strict
// reader does not name. The state is the daemon's own projection over a real store, served through
// the route each plugin reads.
//
// LEGION-402 waits in verifying, its stored wait holding acme/gadgets#7, whose read is owed, and
// acme/gadgets#8, which is open.
//
// The faults it catches are a wait whose close a pull request holds served with no item that says
// so, which reads as a close that waits for nothing, and a body below the entry that carries
// `closeWait.pullRequests`, which that reader refuses whole.
func TestTheCloseWaitNamesEachPullRequestThatHoldsItFromTheEntryOn(t *testing.T) {
	t.Parallel()
	entry := pullRequestsEntry(t)
	ctx := context.Background()
	st := testpg.CloneStore(t, "legion_api_test")
	records := record.NewStore()
	token, err := claim.ProjectToken(pullRequestsProject)
	if err != nil {
		t.Fatalf("project token of %s: %v", pullRequestsProject, err)
	}
	const waiting = "LEGION-402"
	merged := pullRequestsNow.Add(-2 * time.Hour)
	held := pullRequestsNow.Add(-time.Hour)
	wait, err := json.Marshal(record.StoredWait{Entered: merged, PullRequests: []record.WaitPullRequest{
		{Repo: "acme/gadgets", Number: 7, Hold: record.PullRequestHoldUnread, Since: held},
		{Repo: "acme/gadgets", Number: 8, Hold: record.PullRequestHoldOpen, Since: held},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.TransactScoped(ctx, st.Pool(), "record the issue", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := recordtest.SeedAt(ctx, tx, records, record.Issue{Key: waiting, Tree: waiting, Project: pullRequestsProject, Title: waiting, Phase: phase.Verifying,
			Generation: 1, Status: "testing", Rank: "A", HandedOver: true, LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets", CloseWait: wait, CloseWaitSince: &merged}, phase.Verifying); err != nil {
			return err
		}
		_, err := records.OpenTreeLifecycle(ctx, tx, token, waiting, treelifecycle.AuthorityWorkflow)
		return err
	}); err != nil {
		t.Fatalf("record the issue: %v", err)
	}

	handler := api.NewServer("127.0.0.1", 8437, api.Options{State: pullRequestsState{}, StateTransactions: st.Pool(), OperatorToken: pullRequestsOperator}).Handler
	since := merged.Format(time.RFC3339)
	heldSince := held.Format(time.RFC3339)
	for _, tc := range []struct {
		name     string
		contract int
		want     servedCloseWait
	}{
		{name: "a caller stating the entry", contract: entry, want: servedCloseWait{carried: true, since: since,
			held: []string{"acme/gadgets#7 unread since " + heldSince, "acme/gadgets#8 open since " + heldSince}}},
		{name: "a caller stating the contract before it", contract: entry - 1, want: servedCloseWait{carried: true, since: since}},
	} {
		same := func(got servedCloseWait) bool {
			return got.carried == tc.want.carried && got.since == tc.want.since && slices.Equal(got.held, tc.want.held) && (got.held == nil) == (tc.want.held == nil)
		}
		var body struct {
			Issues map[string]map[string]json.RawMessage `json:"issues"`
		}
		if err := json.Unmarshal(stateServedAt(t, handler, "/legion/v1/state", tc.contract), &body); err != nil {
			t.Fatalf("%s: decode the state: %v", tc.name, err)
		}
		if got := closeWaitOf(t, body.Issues[waiting]); !same(got) {
			t.Errorf("%s: the state serves %s the close wait %+v, want %+v", tc.name, waiting, got, tc.want)
		}
		var issueRecord map[string]json.RawMessage
		if err := json.Unmarshal(stateServedAt(t, handler, "/legion/v1/issues/"+waiting+"/record", tc.contract), &issueRecord); err != nil {
			t.Fatalf("%s: decode the record of %s: %v", tc.name, waiting, err)
		}
		if got := closeWaitOf(t, issueRecord); !same(got) {
			t.Errorf("%s: the record of %s serves the close wait %+v, want what the state serves, %+v", tc.name, waiting, got, tc.want)
		}
	}
}
