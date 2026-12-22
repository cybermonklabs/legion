package daemon

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	planmodel "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// pullRequestWrites records each request that would change a pull request or its conversation on
// GitHub: any method other than GET on a pull request, an issue or a comment, once recording is on.
type pullRequestWrites struct {
	mu        sync.Mutex
	recording bool
	writes    []string
}

func (w *pullRequestWrites) record(r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.recording && r.Method != http.MethodGet &&
		(strings.Contains(r.URL.Path, "/pulls") || strings.Contains(r.URL.Path, "/issues")) {
		w.writes = append(w.writes, r.Method+" "+r.URL.Path)
	}
}

func (w *pullRequestWrites) start() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.recording = true
}

func (w *pullRequestWrites) seen() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.writes...)
}

// reset returns the writes seen so far and forgets them, still recording.
func (w *pullRequestWrites) reset() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	seen := w.writes
	w.writes = nil
	return seen
}

// The daemon reads pull request state and writes none (spec R12 of dispatch://INFRA-3570/spec). The
// plan is a, b needing a, c, which stopped, and z, which needs b and c and merges; each started on
// its own branch. a's #1, b's #2, c's #3 and z's #4 are open. Version 2 removes c, and keeps every
// started task's base, and then #4 merges. Each of the two once queued a close of pull requests the daemon
// then wrote: #3 for the removal, #1 and #2 at the merge. The test runs every row of that kind the
// two queued, as the outbox would, and GitHub receives no write to any pull request.
//
// The fault it catches is the daemon's close of a removed or a merged-over task's pull request. Its
// control is the recorder itself: the agent's opening of #4 while it records is a write it sees.
func TestTheDaemonWritesNoPullRequestWhenATaskIsRemovedOrTheIssueMerges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "b", needs: []string{"a"}}, plannedTask{id: "c"},
		plannedTask{id: "z", needs: []string{"b", "c"}})
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return rig.records.StopTask(ctx, tx, storedTaskID(t, tx, rig.records, taskBranchIssue.Key, taskBranchIssue.Generation, "c"),
			"the owner stopped it")
	}); err != nil {
		t.Fatalf("stop c: %v", err)
	}
	writes := &pullRequestWrites{}
	api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		writes.record(r)
		if !rig.github.Handler(w, r) {
			githubtest.Unexpected(t, w, r)
		}
	}})
	rig.runner.githubAPI = api
	client := githubrest.Client{Token: "test", API: githubrest.RepositoryAPI(api, ghrepo.MustParse("acme/widgets"))}
	for i, id := range []string{"a", "b", "c", "z"} {
		number, branch := i+1, rig.branch(t, id)
		if id == "z" {
			writes.start()
		}
		head := rig.github.Commit(t, branch, map[string]string{fmt.Sprintf("pull-%d.txt", number): "work\n"}, fmt.Sprintf("work for #%d", number))
		if err := client.Post(ctx, "/pulls", map[string]string{"title": fmt.Sprintf("LEGION-208: #%d", number), "head": branch, "base": "main"}, nil); err != nil {
			t.Fatalf("open the pull request of %s: %v", branch, err)
		}
		pr := record.PullRequest{Issue: taskBranchIssue.Key, Repo: "acme/widgets", Number: number, Branch: branch, Base: "main",
			HeadSHA: head, Failing: []string{}, State: record.PullRequestOpen, MergeState: record.MergeStateClean}
		if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error { return rig.records.PutPullRequest(ctx, tx, pr) }); err != nil {
			t.Fatalf("record pull request #%d: %v", number, err)
		}
	}
	if got := writes.reset(); len(got) != 1 || got[0] != "POST /repos/acme/widgets/pulls" {
		t.Fatalf("control: the recorder saw %q while the agent opened #4, want that one write", got)
	}

	owner := mustClaimToken(t, taskBranchIssue.Key, claim.RoleArchitect)
	implementer := []planmodel.Step{{Role: "implementer"}}
	applyFact(t, rig.pool, "api", "plan-v2", intake.PlanGiven{Issue: taskBranchIssue.Key, Generation: taskBranchIssue.Generation, GivenBy: owner,
		Plan: planmodel.Plan{ArtifactID: "plan-artifact", Version: 2, Tasks: []planmodel.Task{
			{ID: "a", Text: "Do a.", Steps: implementer},
			{ID: "b", Text: "Do b.", Needs: []string{"a"}, Steps: implementer},
			{ID: "z", Text: "Do z.", Needs: []string{"b"}, Steps: implementer},
		}},
		Held: intake.HeldPlan{ArtifactID: "plan-artifact", Version: 1},
	}, rig.runner.handlers...)
	if version := rig.taskAt(t, taskBranchIssue.Generation, "z").PlanVersion; version != 2 {
		t.Fatalf("premise: z's row stands at plan version %d after version 2, want 2", version)
	}
	applyFact(t, rig.pool, "test", "merged-4", intake.PullRequestMerged{Repo: "acme/widgets", Number: 4, MergeSHA: "merge-4"}, rig.runner.handlers...)

	rows, err := rig.pool.Query(ctx, `select id, payload from outbox where kind = 'task_pull_requests_close' order by id`)
	if err != nil {
		t.Fatal(err)
	}
	queued, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
		queued := record.OutboxRow{Issue: taskBranchIssue.Key, Kind: "task_pull_requests_close"}
		return queued, row.Scan(&queued.ID, &queued.Payload)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range queued {
		row.LeaseToken = leaseOutboxRow(t, rig.pool, row.ID)
		if err := rig.runner.execute(ctx, row); err != nil {
			t.Fatalf("execute the queued row %d: %v", row.ID, err)
		}
	}
	if got := writes.seen(); len(got) != 0 {
		t.Fatalf("after the removal of c and the merge of #4, the daemon sent GitHub the pull request writes %q, want none: the owner closes an obsolete pull request", got)
	}
}
