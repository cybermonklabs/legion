package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type unmergedHeadEvidence struct {
	Task string `json:"task"`
	Head string `json:"head"`
}

func capturedUnmergedHeads(t *testing.T, handler *outboxFactHandler) []unmergedHeadEvidence {
	t.Helper()
	facts := handler.facts()
	if len(facts) != 1 {
		t.Fatalf("the read carried %#v, want one fact", facts)
	}
	fact, ok := facts[0].(intake.CloseChecksRead)
	if !ok || fact.Answer == nil {
		t.Fatalf("the read carried %#v, want an answered read of the checks", facts[0])
	}
	wire, err := json.Marshal(fact.Answer)
	if err != nil {
		t.Fatal(err)
	}
	var answer struct {
		Unmerged []unmergedHeadEvidence `json:"unmerged"`
	}
	if err := json.Unmarshal(wire, &answer); err != nil {
		t.Fatal(err)
	}
	return answer.Unmerged
}

// The close read compares passed heads with all merges of the issue, including linked pull requests.
func TestTheCloseReadNamesEachPassedHeadNoMergedHeadHolds(t *testing.T) {
	t.Parallel()
	repo := githubtest.GitRepository(t, "acme", "widgets", "main")
	first := repo.Commit(t, "main", map[string]string{"README": "widgets\n"}, "The first state")
	h0 := repo.Commit(t, "a", map[string]string{"a.txt": "a at h0\n"}, "a's work, merged")
	h1 := repo.Commit(t, "a", map[string]string{"a.txt": "a at h1\n"}, "a's work after its merge")
	hb := repo.Commit(t, "b", map[string]string{"b.txt": "b\n"}, "b's work, merged as #13")
	hc := repo.Commit(t, "c", map[string]string{"c.txt": "c\n"}, "c's work, never merged")
	api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if !repo.Handler(w, r) {
			githubtest.Unexpected(t, w, r)
		}
	}})
	passed := map[string]string{"a0": first, "b": hb, "t": h1, "c": hc}
	read := func(t *testing.T, merged bool) []unmergedHeadEvidence {
		t.Helper()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		since := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
		issue := waitingIssue(t, since, record.StoredWait{Entered: since})
		putOutboxIssue(t, pool, records, issue)
		version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: "plan-artifact",
			Source: record.PlanSourceOwner, GivenAt: since}
		var tasks []record.PlanTask
		for _, id := range []string{"a0", "b", "t", "c", "w"} {
			tasks = append(tasks, record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: id, PlanVersion: 1,
				BlockText: "Task " + id + ".", State: record.TaskWaiting})
		}
		if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := records.PutPlan(ctx, tx, version, tasks, nil); err != nil {
				return err
			}
			for _, id := range []string{"a0", "b", "t", "c"} {
				if err := records.SetPassedHead(ctx, tx, issue.Key, issue.Generation, id, passed[id]); err != nil {
					return err
				}
			}
			if !merged {
				return nil
			}
			if _, err := records.PutMergeSnapshot(ctx, tx, issue.Key, record.Merge{Number: 12, Head: h0, SHA: h0, Base: "main",
				Repo: "acme/widgets", MergedAt: since}); err != nil {
				return err
			}
			if err := records.ReplacePullRequestLinks(ctx, tx, issue.Key, []record.PullRequestLink{{Repo: "acme/widgets", Number: 13}}); err != nil {
				return err
			}
			return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue.Key, Repo: "acme/widgets", Number: 13, Branch: "b",
				Base: "main", HeadSHA: hb, MergeSHA: hb, State: record.PullRequestMerged, MergedAt: since, Failing: []string{}})
		}); err != nil {
			t.Fatalf("store the plan and merges of %s: %v", issue.Key, err)
		}
		handler := &outboxFactHandler{}
		runner := &outbox{log: quietLogger(), pool: pool, records: records, tokens: roleTokens{}, githubAPI: api,
			dispatch: &closeReadBoard{outboxDispatch: &outboxDispatch{}, results: dispatch.IssueResults{Issue: issue.Key}},
			handlers: []intake.Handler{handler}, now: func() time.Time { return since.Add(time.Hour) }}
		row := mustOutboxRow(t, issue.Key, record.CloseRead{Generation: issue.Generation}, time.Now())
		row.ID = 91
		if err := runner.execute(context.Background(), row); err != nil {
			t.Fatalf("the read: %v", err)
		}
		return capturedUnmergedHeads(t, handler)
	}
	if got, want := read(t, true), []unmergedHeadEvidence{{Task: "c", Head: hc}, {Task: "t", Head: h1}}; !slices.Equal(got, want) {
		t.Errorf("the unmerged heads = %+v, want %+v: a0 and b are each held by a merged head", got, want)
	}
	t.Run("control: with no merge every passed head is unmerged", func(t *testing.T) {
		want := []unmergedHeadEvidence{{Task: "a0", Head: first}, {Task: "b", Head: hb}, {Task: "c", Head: hc}, {Task: "t", Head: h1}}
		if got := read(t, false); !slices.Equal(got, want) {
			t.Fatalf("the unmerged heads with no merge = %+v, want %+v", got, want)
		}
	})
}

// Finishing a held completion against the merged head must not hide its original commit.
func TestTheCloseReadNamesAHeldCommitNoMergedHeadHolds(t *testing.T) {
	t.Parallel()
	repo := githubtest.GitRepository(t, "acme", "widgets", "main")
	repo.Commit(t, "main", map[string]string{"README": "widgets\n"}, "The first state")
	hc := repo.Commit(t, "held", map[string]string{"h.txt": "h at hc\n"}, "h's held completion, never merged")
	hk := repo.Commit(t, "h", map[string]string{"h.txt": "h at hk\n"}, "h's work before its merge")
	hm := repo.Commit(t, "h", map[string]string{"h.txt": "h at hm\n"}, "h's work, merged as #14")
	api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if !repo.Handler(w, r) {
			githubtest.Unexpected(t, w, r)
		}
	}})
	read := func(t *testing.T, completed string) []unmergedHeadEvidence {
		t.Helper()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		since := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
		issue := waitingIssue(t, since, record.StoredWait{Entered: since})
		putOutboxIssue(t, pool, records, issue)
		version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: "plan-artifact",
			Source: record.PlanSourceOwner, GivenAt: since}
		tasks := []record.PlanTask{{Issue: issue.Key, Generation: issue.Generation, Task: "h", PlanVersion: 1, BlockText: "Task h.",
			State: record.TaskWaiting}}
		if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := records.PutPlan(ctx, tx, version, tasks, nil); err != nil {
				return err
			}
			branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, issue.Key, issue.Generation, "h"))
			if err != nil {
				return err
			}
			if err := records.SetPassedHead(ctx, tx, issue.Key, issue.Generation, "h", hm); err != nil {
				return err
			}
			if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Claim: "h-implementer",
				StepTask: "h", StepPlace: 1, HandoffCommit: completed}); err != nil {
				return err
			}
			if err := records.ReplacePullRequestLinks(ctx, tx, issue.Key, []record.PullRequestLink{{Repo: "acme/widgets", Number: 14}}); err != nil {
				return err
			}
			return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue.Key, Repo: "acme/widgets", Number: 14, Branch: branch,
				Base: "main", HeadSHA: hm, MergeSHA: hm, State: record.PullRequestMerged, MergedAt: since, Failing: []string{}})
		}); err != nil {
			t.Fatalf("store the plan, the implementer's completion and the merge of %s: %v", issue.Key, err)
		}
		handler := &outboxFactHandler{}
		runner := &outbox{log: quietLogger(), pool: pool, records: records, tokens: roleTokens{}, githubAPI: api,
			dispatch: &closeReadBoard{outboxDispatch: &outboxDispatch{}, results: dispatch.IssueResults{Issue: issue.Key}},
			handlers: []intake.Handler{handler}, now: func() time.Time { return since.Add(time.Hour) }}
		row := mustOutboxRow(t, issue.Key, record.CloseRead{Generation: issue.Generation}, time.Now())
		row.ID = 92
		if err := runner.execute(context.Background(), row); err != nil {
			t.Fatalf("the read: %v", err)
		}
		return capturedUnmergedHeads(t, handler)
	}
	if got, want := read(t, hc), []unmergedHeadEvidence{{Task: "h", Head: hc}}; !slices.Equal(got, want) {
		t.Errorf("the unmerged heads = %+v, want %+v: h's held completion at hc is on no merged head", got, want)
	}
	t.Run("control: completed at the merged head", func(t *testing.T) {
		if got := read(t, hm); len(got) != 0 {
			t.Fatalf("the unmerged heads = %+v, want none: h's completion is the head #14 merged at", got)
		}
	})
	t.Run("control: completed at a commit the merge holds", func(t *testing.T) {
		if got := read(t, hk); len(got) != 0 {
			t.Fatalf("the unmerged heads = %+v, want none: #14's merged head descends from h's completion at hk", got)
		}
	})
}
