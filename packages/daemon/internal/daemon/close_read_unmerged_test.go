package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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

type closeSnapshotCapture struct {
	*outboxFactHandler
	engine *workflow.Engine
}

func (c closeSnapshotCapture) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if snapshot, ok := fact.(intake.MergeSnapshotRead); ok {
		return c.engine.Apply(ctx, tx, snapshot)
	}
	return c.outboxFactHandler.Apply(ctx, tx, fact)
}

func TestTheCloseReadNamesEachPassedHeadNoMergedHeadHolds(t *testing.T) {
	t.Parallel()
	repo := githubtest.GitRepository(t, "acme", "widgets", "main")
	first := repo.Commit(t, "main", map[string]string{"README": "widgets\n"}, "The first state")
	h0 := repo.Commit(t, "a", map[string]string{"a.txt": "a at h0\n"}, "a's work, merged")
	h1 := repo.Commit(t, "a", map[string]string{"a.txt": "a at h1\n"}, "a's work after its merge")
	hb := repo.Commit(t, "b", map[string]string{"b.txt": "b\n"}, "b's work, merged as #13")
	hc := repo.Commit(t, "c", map[string]string{"c.txt": "c\n"}, "c's work, never merged")
	mergeA := repo.Commit(t, "main", map[string]string{"a.txt": "a at h0\n"}, "Squash a onto main")
	mergeB := repo.Commit(t, "main", map[string]string{"b.txt": "b\n"}, "Squash b onto main")
	api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if !repo.Handler(w, r) {
			githubtest.Unexpected(t, w, r)
		}
	}})
	passed := map[string]string{"a0": first, "b": hb, "t": h1, "c": hc, "u": hc}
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
		for _, id := range []string{"a0", "b", "t", "c", "u", "w"} {
			tasks = append(tasks, record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: id, PlanVersion: 1,
				BlockText: "Task " + id + ".", State: record.TaskWaiting})
		}
		if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := records.PutPlan(ctx, tx, version, tasks, nil); err != nil {
				return err
			}
			for _, id := range []string{"a0", "b", "t", "c", "u"} {
				if err := records.SetPassedHead(ctx, tx, issue.Key, issue.Generation, id, passed[id]); err != nil {
					return err
				}
			}
			if !merged {
				return nil
			}
			if _, err := records.PutMergeSnapshot(ctx, tx, issue.Key, record.Merge{Number: 12, Head: h0, HeadConfirmed: true, SHA: mergeA, Base: "main",
				Repo: "acme/widgets", MergedAt: since}); err != nil {
				return err
			}
			if err := records.ReplacePullRequestLinks(ctx, tx, issue.Key, []record.PullRequestLink{{Repo: "acme/widgets", Number: 13}}); err != nil {
				return err
			}
			return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue.Key, Repo: "acme/widgets", Number: 13, Branch: "b",
				Base: "main", HeadSHA: hb, HeadConfirmed: true, MergeSHA: mergeB, State: record.PullRequestMerged, MergedAt: since, Failing: []string{}})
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
		t.Errorf("the unmerged heads = %+v, want %+v: a0 and b are each held by a merged head, and u's head is c's", got, want)
	}
	t.Run("control: with no merge every passed commit is unmerged", func(t *testing.T) {
		want := []unmergedHeadEvidence{{Task: "a0", Head: first}, {Task: "b", Head: hb}, {Task: "c", Head: hc}, {Task: "t", Head: h1}}
		if got := read(t, false); !slices.Equal(got, want) {
			t.Fatalf("the unmerged heads with no merge = %+v, want %+v", got, want)
		}
	})
}

// TestTheCloseReadCountsTheSquashCommitOfAMergeIntoAnyBase: a squash merge's commit is outside the
// pull request's history, so a task that passed at that commit is delivered work only if the read
// counts the merge commit as well as the final head. A merge counts whatever base it went into, as
// TestAnOwnMergeIntoAnyBranchHoldsItsHeadAndEndsItsReason has it: a merge into release holds both
// its head and its squash commit, and still not a commit it does not hold.
func TestTheCloseReadCountsTheSquashCommitOfAMergeIntoAnyBase(t *testing.T) {
	t.Parallel()
	repo := githubtest.GitRepository(t, "acme", "widgets", "main")
	authored := repo.Commit(t, "work", map[string]string{"work.txt": "work\n"}, "Authored work")
	releaseHead := repo.Commit(t, "release-work", map[string]string{"release.txt": "release work\n"}, "Work for the release branch")
	unmerged := repo.Commit(t, "unmerged", map[string]string{"other.txt": "other work\n"}, "Unmerged work")
	releaseMerge := repo.Commit(t, "release", map[string]string{"release.txt": "release work\n"}, "Squash work onto release")
	primaryMerge := repo.Commit(t, "main", map[string]string{"prior.txt": "prior work\n"}, "Squash earlier work onto main")
	protectedMerge := repo.Commit(t, "main", map[string]string{"work.txt": "work\n"}, "Squash work onto main")
	mergedAt := time.Now().UTC()
	server := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/widgets/pulls/13":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 13, "merged": true, "merged_at": mergedAt, "merge_commit_sha": protectedMerge,
				"head": map[string]string{"sha": authored, "ref": "work"},
				"base": map[string]string{"ref": "main"},
			})
			return
		case "/repos/acme/widgets/pulls/14":
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 14, "merged": true, "merged_at": mergedAt})
			return
		}
		if !repo.Handler(w, r) {
			githubtest.Unexpected(t, w, r)
		}
	}})
	authoredPass := unmergedHeadEvidence{Task: "authored", Head: authored}
	protectedPass := unmergedHeadEvidence{Task: "protected", Head: protectedMerge}
	releasePasses := []unmergedHeadEvidence{
		{Task: "release-authored", Head: releaseHead},
		{Task: "release-squash", Head: releaseMerge},
	}
	unmergedPass := unmergedHeadEvidence{Task: "unmerged", Head: unmerged}
	mainPasses := []unmergedHeadEvidence{authoredPass, protectedPass, unmergedPass}
	for _, tc := range []struct {
		name, branch, base, head, merge string
		snapshot, sharedSnapshot        bool
		linkedNumber                    int
		failure                         string
		passed, want                    []unmergedHeadEvidence
	}{
		{name: "issue merge on main", branch: "work", base: "main", head: authored, merge: protectedMerge,
			snapshot: true, passed: mainPasses, want: []unmergedHeadEvidence{unmergedPass}},
		{name: "linked merge on main", branch: "work", base: "main", head: authored, merge: protectedMerge,
			passed: mainPasses, want: []unmergedHeadEvidence{unmergedPass}},
		{name: "linked merge on release", branch: "release-work", base: "release", head: releaseHead, merge: releaseMerge,
			passed: append(slices.Clone(releasePasses), unmergedPass), want: []unmergedHeadEvidence{unmergedPass}},
		{name: "linked merge on main recorded without a base", branch: "work", head: authored, merge: protectedMerge,
			passed: mainPasses, want: []unmergedHeadEvidence{unmergedPass}},
		{name: "GitHub cannot compare a passed head with the merge commit", branch: "work", base: "main", head: authored,
			merge: strings.Repeat("d", 40), passed: []unmergedHeadEvidence{unmergedPass}, failure: "compare"},
		{name: "GitHub supplies the missing secondary merge commit", branch: "work", base: "main", head: unmerged,
			linkedNumber: 13, passed: mainPasses, want: []unmergedHeadEvidence{unmergedPass}},
		{name: "GitHub confirms the merge shared by two stale records", branch: "work", base: "main", head: unmerged,
			linkedNumber: 13, sharedSnapshot: true, passed: mainPasses, want: []unmergedHeadEvidence{unmergedPass}},
		{name: "GitHub still lacks the secondary merge commit", branch: "work", base: "main", head: authored,
			linkedNumber: 14, passed: mainPasses, failure: "merge commit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			since := time.Now().UTC()
			issue := waitingIssue(t, since, record.StoredWait{Entered: since})
			putOutboxIssue(t, pool, records, issue)
			version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1,
				ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenAt: since}
			var tasks []record.PlanTask
			for _, passed := range tc.passed {
				tasks = append(tasks, record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: passed.Task,
					PlanVersion: 1, BlockText: "Task " + passed.Task + ".", State: record.TaskWaiting})
			}
			number := cmp.Or(tc.linkedNumber, 12)
			if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := records.PutPlan(ctx, tx, version, tasks, nil); err != nil {
					return err
				}
				for _, passed := range tc.passed {
					if err := records.SetPassedHead(ctx, tx, issue.Key, issue.Generation, passed.Task, passed.Head); err != nil {
						return err
					}
				}
				if tc.snapshot {
					_, err := records.PutMergeSnapshot(ctx, tx, issue.Key, record.Merge{Repo: issue.Repo, Number: number,
						Base: tc.base, Head: tc.head, HeadConfirmed: true, SHA: tc.merge, MergedAt: since})
					return err
				}
				if tc.linkedNumber != 0 {
					snapshot := record.Merge{Repo: issue.Repo, Number: 11, Base: "main", Head: primaryMerge,
						HeadConfirmed: !tc.sharedSnapshot, SHA: primaryMerge, MergedAt: since}
					if tc.sharedSnapshot {
						snapshot.Number, snapshot.Head, snapshot.SHA = number, tc.head, ""
					}
					if _, err := records.PutMergeSnapshot(ctx, tx, issue.Key, snapshot); err != nil {
						return err
					}
				}
				if err := records.ReplacePullRequestLinks(ctx, tx, issue.Key, []record.PullRequestLink{{Repo: issue.Repo, Number: number}}); err != nil {
					return err
				}
				return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: number,
					Branch: tc.branch, Base: tc.base, HeadSHA: tc.head, HeadConfirmed: tc.linkedNumber == 0, MergeSHA: tc.merge,
					State: record.PullRequestMerged, MergedAt: since, Failing: []string{}})
			}); err != nil {
				t.Fatal(err)
			}
			handler := &outboxFactHandler{}
			var capture intake.Handler = handler
			if tc.sharedSnapshot {
				engine := workflow.New(records, workflow.Config{Project: issue.Project, Repositories: testRepositories}, quietLogger(), workflowtest.Core)
				capture = closeSnapshotCapture{outboxFactHandler: handler, engine: engine}
			}
			runner := &outbox{log: quietLogger(), pool: pool, records: records, tokens: roleTokens{}, githubAPI: server,
				dispatch: &closeReadBoard{outboxDispatch: &outboxDispatch{}, results: dispatch.IssueResults{Issue: issue.Key}},
				handlers: []intake.Handler{capture}, now: func() time.Time { return since.Add(time.Hour) }}
			row := mustOutboxRow(t, issue.Key, record.CloseRead{Generation: issue.Generation}, since)
			row.ID = 91
			err := runner.execute(t.Context(), row)
			if tc.failure != "" {
				facts := handler.facts()
				if err == nil || len(facts) != 1 {
					t.Fatalf("the read returned %v with %d facts, want a failed read", err, len(facts))
				}
				fact, ok := facts[0].(intake.CloseChecksRead)
				if !ok || fact.Answer != nil || !strings.Contains(fact.Failure, tc.failure) {
					t.Fatalf("the read carried %+v, want an unread close with failure %q", facts[0], tc.failure)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := capturedUnmergedHeads(t, handler); !slices.Equal(got, tc.want) {
				t.Errorf("the unmerged heads = %+v, want %+v", got, tc.want)
			}
			if tc.linkedNumber != 0 {
				var mergeSHA, headSHA string
				if err := pool.QueryRow(t.Context(), `select merge_sha, head_sha from pull_requests where issue = $1 and number = $2`,
					issue.Key, number).Scan(&mergeSHA, &headSHA); err != nil || mergeSHA != protectedMerge || headSHA != authored {
					t.Fatalf("the linked pull request's recorded merge commit/head = %q/%q, %v, want %s/%s",
						mergeSHA, headSHA, err, protectedMerge, authored)
				}
			}
			if tc.sharedSnapshot {
				snapshot := storedIssueOf(t, t.Context(), pool, records, issue.Key).Merge
				if snapshot.Head != authored || snapshot.SHA != protectedMerge {
					t.Errorf("the issue's recorded merge commit/head = %s/%s, want %s/%s", snapshot.SHA, snapshot.Head, protectedMerge, authored)
				}
			}
		})
	}
}

func TestTheCloseReadConfirmsLegacyHeadsAtTheirMerge(t *testing.T) {
	t.Parallel()
	repo := githubtest.GitRepository(t, "acme", "widgets", "main")
	stale := repo.Commit(t, "old-tip", map[string]string{"old.txt": "old work\n"}, "A branch tip never merged")
	authored := repo.Commit(t, "work", map[string]string{"work.txt": "work\n"}, "The final authored head")
	unrelated := repo.Commit(t, "other", map[string]string{"other.txt": "other work\n"}, "Unrelated work")
	squash := repo.Commit(t, "main", map[string]string{"work.txt": "work\n"}, "Squash the final work onto main")
	replacementSquash := repo.Commit(t, "main", map[string]string{"other.txt": "other work\n"}, "Squash the replacement onto main")
	for _, tc := range []struct {
		name                              string
		snapshot, linked, held            bool
		retryMissingHead, replaceSnapshot bool
		passedAtStaleHead                 bool
		checkRepository                   string
	}{
		{name: "issue merge snapshot", snapshot: true},
		{name: "linked pull request", linked: true},
		{name: "both records name the same pull request", snapshot: true, linked: true},
		{name: "a held completion equals the stale recorded head", linked: true, held: true},
		{name: "a missing final head leaves the close unread until retry", linked: true, retryMissingHead: true},
		{name: "a late reply cannot cover work after the issue merge is replaced", snapshot: true, replaceSnapshot: true},
		{name: "a before-merge pass does not confirm a legacy head", snapshot: true, passedAtStaleHead: true},
		{name: "a scoped before-merge pass does not confirm a legacy head", linked: true, passedAtStaleHead: true, checkRepository: "acme/infra"},
		{name: "a scoped check and task coverage share one GitHub read", linked: true, checkRepository: "acme/widgets"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			since := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
			issue := waitingIssue(t, since, record.StoredWait{Entered: since})
			putOutboxIssue(t, pool, records, issue)
			const number = 19
			pullRepo := issue.Repo
			if tc.checkRepository != "" {
				pullRepo = tc.checkRepository
			}
			branch := claim.IssueBranch(issue.Key)
			unrelatedPass := unmergedHeadEvidence{Task: "unrelated", Head: unrelated}
			stalePass := unmergedHeadEvidence{Task: "stale", Head: stale}
			passed := []unmergedHeadEvidence{
				{Task: "authored", Head: authored},
				{Task: "protected", Head: squash},
				unrelatedPass,
			}
			if tc.held {
				stalePass.Task = "authored"
			} else {
				passed = append(passed, stalePass)
			}
			if tc.passedAtStaleHead {
				passed = nil
			}
			version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1,
				ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenAt: since}
			var tasks []record.PlanTask
			for _, head := range passed {
				tasks = append(tasks, record.PlanTask{Issue: issue.Key, Generation: issue.Generation,
					Task: head.Task, PlanVersion: 1, BlockText: "Task " + head.Task + ".", State: record.TaskWaiting})
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if len(tasks) != 0 {
					if err := records.PutPlan(ctx, tx, version, tasks, nil); err != nil {
						return err
					}
				}
				for _, head := range passed {
					if err := records.SetPassedHead(ctx, tx, issue.Key, issue.Generation, head.Task, head.Head); err != nil {
						return err
					}
				}
				if tc.held {
					var err error
					branch, err = records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, issue.Key, issue.Generation, "authored"))
					if err != nil {
						return err
					}
					if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer,
						Claim: "held-implementer", StepTask: "authored", StepPlace: 1, HandoffCommit: stale}); err != nil {
						return err
					}
				}
				if tc.snapshot {
					if _, err := records.PutMergeSnapshot(ctx, tx, issue.Key, record.Merge{Repo: issue.Repo,
						Number: number, Base: "main", Head: stale, SHA: squash, MergedAt: since}); err != nil {
						return err
					}
				}
				if !tc.linked {
					return nil
				}
				if err := records.ReplacePullRequestLinks(ctx, tx, issue.Key, []record.PullRequestLink{{Repo: pullRepo, Number: number}}); err != nil {
					return err
				}
				return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue.Key, Repo: pullRepo, Number: number,
					Branch: branch, Base: "main", HeadSHA: stale, MergeSHA: squash, State: record.PullRequestMerged,
					MergedAt: since, MergedAsOwn: tc.held, Failing: []string{}})
			}); err != nil {
				t.Fatal(err)
			}

			replacement := record.Merge{Repo: issue.Repo, Number: number + 1, Base: "main",
				Head: unrelated, HeadConfirmed: true, SHA: replacementSquash, MergedAt: since.Add(time.Minute)}
			var lookups atomic.Int32
			api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
				if req.Method == http.MethodGet && req.URL.Path == "/repos/"+pullRepo+"/pulls/19" {
					lookup := lookups.Add(1)
					if tc.replaceSnapshot {
						var written bool
						err := store.Transact(req.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
							var err error
							written, err = records.PutMergeSnapshot(ctx, tx, issue.Key, replacement)
							return err
						})
						if err != nil || !written {
							t.Errorf("replace the issue merge during the GitHub read = %t, %v; want the replacement recorded", written, err)
							http.Error(w, "could not record the replacement merge", http.StatusInternalServerError)
							return
						}
					}
					head := map[string]string{"ref": branch}
					if !tc.passedAtStaleHead && (!tc.retryMissingHead || lookup > 1) {
						head["sha"] = authored
					}
					if err := json.NewEncoder(w).Encode(map[string]any{
						"number": number, "state": "closed", "merged": true, "merged_at": since, "merge_commit_sha": squash,
						"head": head, "base": map[string]string{"ref": "main"},
					}); err != nil {
						t.Error(err)
					}
					return
				}
				if !repo.Handler(w, req) {
					githubtest.Unexpected(t, w, req)
				}
			}})
			handler := &outboxFactHandler{}
			engine := workflow.New(records, workflow.Config{Project: issue.Project, Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			capture := closeSnapshotCapture{outboxFactHandler: handler, engine: engine}
			results := dispatch.IssueResults{Issue: issue.Key}
			if tc.passedAtStaleHead || tc.checkRepository != "" {
				pullNumber := number
				basis := dispatch.CheckBasis{Kind: dispatch.CheckBasisPullRequest, Repo: tc.checkRepository,
					Commit: stale, Merged: true, PullRequest: &pullNumber}
				results.Checks = []dispatch.CheckBlock{{
					BlockID: "verified", When: dispatch.CheckBeforeMerge, CIRepo: tc.checkRepository, ComparedWith: []dispatch.CheckBasis{basis},
					PassStands: dispatch.PassStands{Answer: dispatch.PassStandsYes,
						Subjects: []dispatch.PassStandsSubject{{Basis: basis, Answer: dispatch.PassStandsYes}}},
				}}
			}
			runner := &outbox{log: quietLogger(), pool: pool, records: records, tokens: roleTokens{}, githubAPI: api,
				dispatch: &closeReadBoard{outboxDispatch: &outboxDispatch{}, results: results},
				handlers: []intake.Handler{capture},
				now:      func() time.Time { return since.Add(time.Hour) }}
			row := mustOutboxRow(t, issue.Key, record.CloseRead{Generation: issue.Generation}, since)
			row.ID = 97
			err := runner.execute(ctx, row)
			if tc.retryMissingHead || tc.replaceSnapshot || tc.passedAtStaleHead {
				facts := handler.facts()
				if err == nil || len(facts) != 1 {
					t.Fatalf("the first close read returned %v and carried %#v, want one failed read", err, facts)
				}
				fact, ok := facts[0].(intake.CloseChecksRead)
				if !ok || fact.Answer != nil || fact.Failure == "" {
					t.Fatalf("the first close read carried %+v, want an unread close with a failure", facts[0])
				}
				if got := lookups.Load(); got != 1 {
					t.Fatalf("the first close read made %d GitHub lookups, want 1", got)
				}
				if tc.passedAtStaleHead {
					return
				}
				if tc.replaceSnapshot {
					got := storedIssueOf(t, ctx, pool, records, issue.Key)
					if got.Generation != issue.Generation || got.Merge != replacement {
						t.Fatalf("after GitHub returned the old merge, generation %d has %+v, want generation %d with %+v",
							got.Generation, got.Merge, issue.Generation, replacement)
					}
					return
				}
				row.Attempts++
				handler = &outboxFactHandler{}
				capture.outboxFactHandler = handler
				runner.handlers[0] = capture
				err = runner.execute(ctx, row)
			}
			if err != nil {
				t.Fatal(err)
			}
			if got, want := capturedUnmergedHeads(t, handler), []unmergedHeadEvidence{stalePass, unrelatedPass}; !slices.Equal(got, want) {
				t.Errorf("the unmerged heads = %+v, want %+v: the final authored head and squash commit are covered", got, want)
			}
			switch got := lookups.Load(); {
			case tc.retryMissingHead:
				if got != 2 {
					t.Errorf("the close read and retry made %d GitHub lookups, want 2", got)
				}
				var mergeSHA, headSHA string
				var confirmed bool
				err := pool.QueryRow(ctx, `select merge_sha, head_sha, head_confirmed from pull_requests
					where issue = $1 and repo = $2 and number = $3`, issue.Key, issue.Repo, number).Scan(&mergeSHA, &headSHA, &confirmed)
				if err != nil || mergeSHA != squash || headSHA != authored || !confirmed {
					t.Errorf("after retry the pull request stores merge %q, head %q, confirmed=%t, error %v; want %s and confirmed head %s",
						mergeSHA, headSHA, confirmed, err, squash, authored)
				}
			case tc.snapshot && tc.linked, tc.checkRepository != "":
				if got != 1 {
					t.Errorf("the close read made %d GitHub lookups for the same pull request, want 1", got)
				}
			case got == 0:
				t.Error("the close read did not ask GitHub for the final head of acme/widgets#19")
			}
		})
	}
}

func TestTheCloseReadNamesAHeldCommitNoMergedHeadHolds(t *testing.T) {
	t.Parallel()
	repo := githubtest.GitRepository(t, "acme", "widgets", "main")
	repo.Commit(t, "main", map[string]string{"README": "widgets\n"}, "The first state")
	hc := repo.Commit(t, "held", map[string]string{"h.txt": "h at hc\n"}, "h's held completion, never merged")
	hk := repo.Commit(t, "h", map[string]string{"h.txt": "h at hk\n"}, "h's work before its merge")
	hm := repo.Commit(t, "h", map[string]string{"h.txt": "h at hm\n"}, "h's work, merged as #14")
	merge := repo.Commit(t, "main", map[string]string{"h.txt": "h at hm\n"}, "Squash h onto main")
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
			if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Claim: "h-implementer",
				StepTask: "h", StepPlace: 0, HandoffCommit: hm}); err != nil {
				return err
			}
			if err := records.ReplacePullRequestLinks(ctx, tx, issue.Key, []record.PullRequestLink{{Repo: "acme/widgets", Number: 14}}); err != nil {
				return err
			}
			if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue.Key, Repo: "acme/widgets", Number: 13, Branch: branch,
				Base: "release", HeadSHA: hm, State: record.PullRequestOpen, Failing: []string{}}); err != nil {
				return err
			}
			return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue.Key, Repo: "acme/widgets", Number: 14, Branch: branch,
				Base: "main", HeadSHA: hm, HeadConfirmed: true, MergeSHA: merge, State: record.PullRequestMerged, MergedAt: since, MergedAsOwn: true, Failing: []string{}})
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

type reversedTaskPulls struct{ record.Store }

func (s reversedTaskPulls) TaskPullRequestRows(ctx context.Context, tx pgx.Tx, issue string) ([]record.PullRequest, error) {
	rows, err := s.Store.TaskPullRequestRows(ctx, tx, issue)
	slices.Reverse(rows)
	return rows, err
}

func TestTheCloseReadJoinsEachTaskToItsOwnPullRequestByID(t *testing.T) {
	t.Parallel()
	repo := githubtest.GitRepository(t, "acme", "widgets", "main")
	repo.Commit(t, "main", map[string]string{"README": "widgets\n"}, "The first state")
	held := repo.Commit(t, "held", map[string]string{"b.txt": "b at held\n"}, "a-b's held completion, never merged")
	authored := map[string]string{
		"a0":  repo.Commit(t, "a0", map[string]string{"a.txt": "a0\n"}, "a0's work, merged as #21"),
		"a-b": repo.Commit(t, "a-b", map[string]string{"b.txt": "b at merge\n"}, "a-b's work, merged as #22"),
	}
	merged := map[string]string{
		"a0":  repo.Commit(t, "main", map[string]string{"a.txt": "a0\n"}, "Squash a0 onto main"),
		"a-b": repo.Commit(t, "main", map[string]string{"b.txt": "b at merge\n"}, "Squash a-b onto main"),
	}
	numbers := map[string]int{"a0": 21, "a-b": 22}
	api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if !repo.Handler(w, r) {
			githubtest.Unexpected(t, w, r)
		}
	}})
	for _, tc := range []struct {
		name    string
		records func(record.Store) record.Store
	}{
		{name: "the store's order", records: func(s record.Store) record.Store { return s }},
		{name: "the reverse of the store's order", records: func(s record.Store) record.Store { return reversedTaskPulls{s} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			since := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
			issue := waitingIssue(t, since, record.StoredWait{Entered: since})
			putOutboxIssue(t, pool, records, issue)
			version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: "plan-artifact",
				Source: record.PlanSourceOwner, GivenAt: since}
			var tasks []record.PlanTask
			for _, id := range []string{"a0", "a-b"} {
				tasks = append(tasks, record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: id, PlanVersion: 1,
					BlockText: "Task " + id + ".", State: record.TaskWaiting})
			}
			if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := records.PutPlan(ctx, tx, version, tasks, nil); err != nil {
					return err
				}
				if err := records.ReplacePullRequestLinks(ctx, tx, issue.Key, []record.PullRequestLink{
					{Repo: "acme/widgets", Number: 21}, {Repo: "acme/widgets", Number: 22}}); err != nil {
					return err
				}
				for _, id := range []string{"a0", "a-b"} {
					branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, issue.Key, issue.Generation, id))
					if err != nil {
						return err
					}
					if err := records.SetPassedHead(ctx, tx, issue.Key, issue.Generation, id, authored[id]); err != nil {
						return err
					}
					if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue.Key, Repo: "acme/widgets", Number: numbers[id],
						Branch: branch, Base: "main", HeadSHA: authored[id], HeadConfirmed: true, MergeSHA: merged[id], State: record.PullRequestMerged,
						MergedAt: since, MergedAsOwn: true, Failing: []string{}}); err != nil {
						return err
					}
				}
				return records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Claim: "a-b-implementer",
					StepTask: "a-b", StepPlace: 1, HandoffCommit: held})
			}); err != nil {
				t.Fatalf("store the plan, the merges and a-b's held completion of %s: %v", issue.Key, err)
			}
			handler := &outboxFactHandler{}
			runner := &outbox{log: quietLogger(), pool: pool, records: tc.records(records), tokens: roleTokens{}, githubAPI: api,
				dispatch: &closeReadBoard{outboxDispatch: &outboxDispatch{}, results: dispatch.IssueResults{Issue: issue.Key}},
				handlers: []intake.Handler{handler}, now: func() time.Time { return since.Add(time.Hour) }}
			row := mustOutboxRow(t, issue.Key, record.CloseRead{Generation: issue.Generation}, time.Now())
			row.ID = 96
			if err := runner.execute(t.Context(), row); err != nil {
				t.Fatalf("the read: %v", err)
			}
			if got, want := capturedUnmergedHeads(t, handler), []unmergedHeadEvidence{{Task: "a-b", Head: held}}; !slices.Equal(got, want) {
				t.Fatalf("the unmerged heads = %+v, want %+v: a-b's own pull request merged at another head than its held completion", got, want)
			}
		})
	}
}

func TestTheCloseChecksTheCarriedHeadAgainstTheNextChangeMerge(t *testing.T) {
	t.Parallel()
	repo := githubtest.GitRepository(t, "acme", "widgets", "main")
	repo.Commit(t, "main", map[string]string{"README": "widgets\n"}, "Initial state")
	earlier := repo.Commit(t, "task", map[string]string{"task": "work\n"}, "The earlier task passed")
	missing := repo.Commit(t, "repair", map[string]string{"repair": "other work\n"}, "Repair without the earlier task")
	included := repo.Commit(t, "task", map[string]string{"repair": "included\n"}, "Repair after the earlier task")
	missingSquash := repo.Commit(t, "main", map[string]string{"repair": "other work\n"}, "Squash the repair without the earlier task")
	squashed := repo.Commit(t, "main", map[string]string{"task": "work\n", "repair": "included\n"}, "Squash the repair")
	postSquash := repo.Commit(t, "later", map[string]string{"other": "more work\n"}, "Work after the squash")
	laterSquash := repo.Commit(t, "main", map[string]string{"other": "more work\n"}, "Squash the later work")
	github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if !repo.Handler(w, req) {
			githubtest.Unexpected(t, w, req)
		}
	}})
	for _, tc := range []struct {
		name, mergedHead, passedHead              string
		request, prove, stale, personClose, close bool
		agentDone                                 bool
		commitFromGitHub                          bool
	}{
		{name: "missing passed head remains a reason", mergedHead: missing},
		{name: "merge containing the passed head allows close", mergedHead: included, close: true},
		{name: "protected squash commit retires the carried head and allows close", mergedHead: included, passedHead: squashed, close: true},
		{name: "a commit-only GitHub answer keeps the final head from the merge event", mergedHead: included,
			passedHead: included, commitFromGitHub: true, close: true},
		{name: "a request before the read takes the unproved head", mergedHead: missing, request: true},
		{name: "agent and controller done do not retire the head", mergedHead: missing, request: true, agentDone: true},
		{name: "a proved head is not checked again over a squashed base", mergedHead: included, request: true, prove: true, close: true},
		{name: "a read before entry does not prove the head", mergedHead: included, request: true, prove: true, stale: true},
		{name: "a person's close retires the unproved head", mergedHead: missing, request: true, personClose: true, close: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			entered := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
			now := entered.Add(time.Minute)
			passed := cmp.Or(tc.passedHead, earlier)
			issue := waitingIssue(t, entered, record.StoredWait{})
			issue.Generation, issue.NextChange, issue.NextChanges = 3, 3, 1
			issue.Phase, issue.Status, issue.DispatchStatus = phase.Merging, "retro", "retro"
			issue.HandedOver = true
			putOutboxIssue(t, pool, records, issue)
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := records.PutDefect(ctx, tx, record.Defect{Issue: issue.Key, Generation: issue.Generation - 1,
					Kind: record.DefectKindUnmergedHead, Head: passed, UnmergedTask: "t", Text: "Task t passed at " + passed,
					ReportedAt: entered.Add(-time.Hour), CarriedBy: issue.Generation})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			clock := func() time.Time { return now }
			engine := workflow.New(records, workflow.Config{Project: issue.Project, Repositories: testRepositories, Clock: clock}, quietLogger(), workflowtest.Core)
			admission := admit.New(records, engine, 2, issue.Project, quietLogger())
			admission.UseClock(clock)
			handlers := []intake.Handler{engine, admission}
			board := &closeReadBoard{outboxDispatch: &outboxDispatch{}, results: dispatch.IssueResults{Issue: issue.Key}}
			api := github
			if tc.commitFromGitHub {
				api = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
					if req.Method == http.MethodGet && req.URL.Path == "/repos/acme/widgets/pulls/71" {
						pull := githubPullRequest{Number: 71, State: "closed", Merged: true,
							MergeCommitSHA: squashed, MergedAt: entered.Add(time.Minute)}
						pull.Head.Ref, pull.Base.Ref = claim.IssueBranch(issue.Key), "main"
						if err := json.NewEncoder(w).Encode(pull); err != nil {
							t.Error(err)
						}
						return
					}
					if !repo.Handler(w, req) {
						githubtest.Unexpected(t, w, req)
					}
				}})
			}
			runner := &outbox{log: quietLogger(), pool: pool, records: records, tokens: roleTokens{}, githubAPI: api,
				dispatch: board, handlers: handlers, now: clock}
			merge := func(event string, number int, head, commit string) {
				t.Helper()
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen,
						Issue: issue.Key, Repo: issue.Repo, Number: number, Branch: claim.IssueBranch(issue.Key),
						Base: "main", HeadSHA: head, Failing: []string{}})
				}); err != nil {
					t.Fatal(err)
				}
				applyFact(t, pool, "github", event, intake.PullRequestMerged{
					Repo: issue.Repo, Number: number, HeadSHA: head, MergeSHA: commit, MergedAt: now,
				}, handlers...)
				got := storedIssueOf(t, ctx, pool, records, issue.Key)
				if got.Phase != phase.Verifying || got.NextChange != 0 {
					t.Fatalf("after merge #%d the issue is in %s with change %d, want verifying with no open change", number, got.Phase, got.NextChange)
				}
			}
			read := func(id int64, generation uint64) {
				t.Helper()
				now = now.Add(time.Minute)
				row := mustOutboxRow(t, issue.Key, record.CloseRead{Generation: generation}, now)
				row.ID = id
				if err := runner.execute(ctx, row); err != nil {
					t.Fatal(err)
				}
			}
			mergeCommit := missingSquash
			if tc.mergedHead == included {
				mergeCommit = squashed
			}
			if tc.commitFromGitHub {
				mergeCommit = ""
			}
			merge("first-merge", 71, tc.mergedHead, mergeCommit)
			if tc.commitFromGitHub {
				snapshot := storedIssueOf(t, ctx, pool, records, issue.Key).Merge
				if snapshot.Number != 71 || snapshot.Head != included || snapshot.SHA != "" {
					t.Fatalf("after the merge event the snapshot = %+v, want pull request #71 at final head %s with no merge commit", snapshot, included)
				}
			}
			next := issue.Generation
			if tc.request {
				if tc.prove {
					board.children = []dispatch.IssueChild{{Key: "LEGION-209", Status: "in_progress"}}
					if tc.stale {
						runner.closeReadClock = func() time.Time { return entered }
					}
					read(92, next)
					runner.closeReadClock = nil
					board.children = nil
					if got := storedIssueOf(t, ctx, pool, records, issue.Key); got.Phase != phase.Verifying {
						t.Fatalf("the read with an open child left the issue in %s, want verifying", got.Phase)
					}
				}
				seq := int64(1)
				if tc.agentDone {
					for _, done := range []intake.DispatchIssue{
						{Key: issue.Key, Type: "issue.closed", Status: "done", Seq: seq, ActorSession: "worker-session"},
						{Key: issue.Key, Type: "issue.closed", Status: "done", Seq: seq + 1, DaemonActor: true,
							Requester: claim.RoleController, StatusMoveSeq: seq + 1},
					} {
						done.ResolvedRepo, done.HandedOver = issue.Repo, true
						applyFact(t, pool, "dispatch", done.ActorSession+"-closed", done, handlers...)
						if got := storedIssueOf(t, ctx, pool, records, issue.Key); got.Phase != phase.Verifying || got.ClosedOnChecksAt != nil {
							t.Fatalf("an agent or controller's done left phase %s and close-on-checks marker %v", got.Phase, got.ClosedOnChecksAt)
						}
					}
					seq += 2
				}
				if tc.personClose {
					applyFact(t, pool, "dispatch", "person-closed", intake.DispatchIssue{Key: issue.Key,
						Type: "issue.closed", Status: "done", Seq: seq, PersonActor: "person", ResolvedRepo: issue.Repo, HandedOver: true,
					}, handlers...)
					got := storedIssueOf(t, ctx, pool, records, issue.Key)
					if got.Phase != phase.Done || got.ClosedOnChecksAt != nil {
						t.Fatalf("a person's close left phase %s and close-on-checks marker %v", got.Phase, got.ClosedOnChecksAt)
					}
					var retired bool
					if err := pool.QueryRow(ctx, `select withdrawn_at is not null and withdraw_reason = $3
						from defects where issue = $1 and kind = 'unmerged_head' and head = $2`,
						issue.Key, passed, record.DefectClosedByPerson).Scan(&retired); err != nil || !retired {
						t.Errorf("person's close retired %s = %v, error %v; want the reason closed by the person", passed, retired, err)
					}
					seq++
				}
				applyFact(t, pool, "dispatch", "person-requested", intake.DispatchIssue{Key: issue.Key,
					Type: "issue.updated", Status: "todo", Seq: seq, PersonActor: "person", ResolvedRepo: issue.Repo, HandedOver: true,
				}, handlers...)
				next++
				started := storedIssueOf(t, ctx, pool, records, issue.Key)
				if started.Generation != next || started.NextChange != next {
					t.Fatalf("request left the issue at generation %d with change %d, want change %d", started.Generation, started.NextChange, next)
				}
				var carried int
				if err := pool.QueryRow(ctx, `select count(*) from defects where issue = $1 and kind = 'unmerged_head'
					and head = $2 and carried_by = $3 and unmerged_task = 't' and merged_at is null and withdrawn_at is null`,
					issue.Key, passed, next).Scan(&carried); err != nil {
					t.Fatal(err)
				}
				want := 0
				if !tc.close {
					want = 1
				}
				if carried != want {
					t.Errorf("change %d carries %d open reasons for %s; want %d", next, carried, passed, want)
				}
				started.Phase, started.Status, started.DispatchStatus = phase.Merging, "retro", "retro"
				putOutboxIssue(t, pool, records, *started)
				now = now.Add(time.Minute)
				head, commit := missing, missingSquash
				if tc.prove {
					head, commit = postSquash, laterSquash
				}
				merge("second-merge", 72, head, commit)
			}
			read(93, next)
			got := storedIssueOf(t, ctx, pool, records, issue.Key)
			if tc.commitFromGitHub && (got.Merge.Head != included || got.Merge.SHA != squashed) {
				t.Errorf("after GitHub supplied only the merge commit the snapshot = %+v, want final head %s and merge commit %s",
					got.Merge, included, squashed)
			}
			if tc.close {
				if tc.passedHead != "" {
					var proved bool
					err := pool.QueryRow(ctx, `select unmerged_head_proved_at is not null
						from defects where issue = $1 and kind = 'unmerged_head' and head = $2`,
						issue.Key, passed).Scan(&proved)
					if err != nil || !proved {
						t.Errorf("protected merge proved carried head %s = %v, error %v", passed, proved, err)
					}
				}
				if got.Phase != phase.Done || got.ClosedOnChecksAt == nil {
					t.Fatalf("issue = %s at generation %d with close marker %v; want a close on the checks", got.Phase, got.Generation, got.ClosedOnChecksAt)
				}
				return
			}
			var reasonCount, open int
			if err := pool.QueryRow(ctx, `select count(*), count(*) filter (where merged_at is null and withdrawn_at is null)
				from defects where issue = $1 and kind = 'unmerged_head' and head = $2 and unmerged_task = 't'`,
				issue.Key, passed).Scan(&reasonCount, &open); err != nil {
				t.Fatal(err)
			}
			if got.Phase == phase.Done || got.ClosedOnChecksAt != nil || reasonCount != 1 || open != 1 {
				t.Fatalf("issue = %s at generation %d, close marker %v, reasons for %s = %d (%d open); want no automatic close and only the one open reason",
					got.Phase, got.Generation, got.ClosedOnChecksAt, passed, reasonCount, open)
			}
		})
	}
}

// TestAHeadlessMergeNeverCountsItsStaleTip: GitHub's merge event can omit the pull request's final
// head, and the tip Legion last recorded may be one the branch no longer holds. The merge records no
// head then, and the close read counts only the final head GitHub confirms for that merge. A reason
// at the stale tip stays open when GitHub confirms another final head, and the read stays unread
// when GitHub names none.
func TestAHeadlessMergeNeverCountsItsStaleTip(t *testing.T) {
	t.Parallel()
	repo := githubtest.GitRepository(t, "acme", "widgets", "main")
	repo.Commit(t, "main", map[string]string{"README": "widgets\n"}, "Initial state")
	stale := repo.Commit(t, "old-tip", map[string]string{"old.txt": "old work\n"}, "The tip Legion recorded, which the branch no longer holds")
	final := repo.Commit(t, "task", map[string]string{"task": "work\n"}, "The final head")
	squashed := repo.Commit(t, "main", map[string]string{"task": "work\n"}, "Squash the final head")
	for _, tc := range []struct {
		name, finalHead, failure string
	}{
		{name: "GitHub confirms another final head", finalHead: final},
		{name: "GitHub names no final head", failure: "final head"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			entered := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
			mergedAt := entered.Add(time.Minute)
			now := mergedAt
			issue := waitingIssue(t, entered, record.StoredWait{})
			issue.Generation, issue.NextChange, issue.NextChanges = 3, 3, 1
			issue.Phase, issue.Status, issue.DispatchStatus = phase.Merging, "retro", "retro"
			issue.HandedOver = true
			putOutboxIssue(t, pool, records, issue)
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := records.PutDefect(ctx, tx, record.Defect{Issue: issue.Key, Generation: issue.Generation - 1,
					Kind: record.DefectKindUnmergedHead, Head: stale, UnmergedTask: "t", Text: "Task t passed at " + stale,
					ReportedAt: entered.Add(-time.Hour), CarriedBy: issue.Generation}); err != nil {
					return err
				}
				// Legion's last record of the pull request names the stale tip.
				return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen,
					Issue: issue.Key, Repo: issue.Repo, Number: 71, Branch: claim.IssueBranch(issue.Key),
					Base: "main", HeadSHA: stale, Failing: []string{}})
			}); err != nil {
				t.Fatal(err)
			}
			api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
				if req.Method == http.MethodGet && req.URL.Path == "/repos/acme/widgets/pulls/71" {
					pull := githubPullRequest{Number: 71, State: "closed", Merged: true, MergeCommitSHA: squashed, MergedAt: mergedAt}
					pull.Head.Ref, pull.Head.SHA, pull.Base.Ref = claim.IssueBranch(issue.Key), tc.finalHead, "main"
					if err := json.NewEncoder(w).Encode(pull); err != nil {
						t.Error(err)
					}
					return
				}
				if !repo.Handler(w, req) {
					githubtest.Unexpected(t, w, req)
				}
			}})
			clock := func() time.Time { return now }
			engine := workflow.New(records, workflow.Config{Project: issue.Project, Repositories: testRepositories, Clock: clock}, quietLogger(), workflowtest.Core)
			admission := admit.New(records, engine, 2, issue.Project, quietLogger())
			admission.UseClock(clock)
			handlers := []intake.Handler{engine, admission}

			applyFact(t, pool, "github", "headless-merge", intake.PullRequestMerged{
				Repo: issue.Repo, Number: 71, MergeSHA: squashed, MergedAt: mergedAt,
			}, handlers...)
			merged := storedIssueOf(t, ctx, pool, records, issue.Key)
			if merged.Phase != phase.Verifying || merged.Merge.Number != 71 || merged.Merge.SHA != squashed {
				t.Fatalf("after the merge %s is in %s with merge %+v, want verifying on #71 at %s", issue.Key, merged.Phase, merged.Merge, squashed)
			}
			if merged.Merge.Head != "" || merged.Merge.HeadConfirmed {
				t.Errorf("the headless merge recorded final head %q (confirmed %t), want none: %s is a tip Legion recorded before the merge",
					merged.Merge.Head, merged.Merge.HeadConfirmed, stale)
			}

			now = now.Add(time.Minute)
			runner := &outbox{log: quietLogger(), pool: pool, records: records, tokens: roleTokens{}, githubAPI: api,
				dispatch: &closeReadBoard{outboxDispatch: &outboxDispatch{}, results: dispatch.IssueResults{Issue: issue.Key}},
				handlers: handlers, now: clock}
			err := runner.execute(ctx, mustOutboxRow(t, issue.Key, record.CloseRead{Generation: issue.Generation}, now))
			switch {
			case tc.failure == "" && err != nil:
				t.Fatal(err)
			case tc.failure != "" && (err == nil || !strings.Contains(err.Error(), tc.failure)):
				t.Errorf("the read returned %v, want it unread: GitHub named no final head", err)
			}
			got := storedIssueOf(t, ctx, pool, records, issue.Key)
			if got.Phase == phase.Done || got.ClosedOnChecksAt != nil {
				t.Fatalf("the read counted the stale tip %s as merged: %s is %s with close marker %v, want it waiting",
					stale, issue.Key, got.Phase, got.ClosedOnChecksAt)
			}
			var open int
			if err := pool.QueryRow(ctx, `select count(*) from defects where issue = $1 and kind = 'unmerged_head' and head = $2
				and withdrawn_at is null and unmerged_head_proved_at is null`, issue.Key, stale).Scan(&open); err != nil {
				t.Fatal(err)
			}
			if open != 1 {
				t.Errorf("%s has %d open reasons for the stale tip %s, want 1: no merge holds it", issue.Key, open, stale)
			}
			if tc.finalHead != "" && (got.Merge.Head != final || !got.Merge.HeadConfirmed) {
				t.Errorf("after the read the merge = %+v, want final head %s confirmed by GitHub", got.Merge, final)
			}
		})
	}
}

func TestAHeadThatIsNotAGitHubCommitIsNotComparedForClose(t *testing.T) {
	t.Parallel()
	runner := &outbox{}
	_, _, _, err := runner.readUnmergedHeads(t.Context(), record.Issue{Key: "LEGION-208", Repo: "acme/widgets"},
		closeHeads{candidates: []record.UnmergedHead{{Task: "t", Head: "main~1"}},
			merges: []closeMerge{{Merge: record.Merge{Number: 12, SHA: strings.Repeat("c", 40)}}}})
	if err == nil || !strings.Contains(err.Error(), "the recorded head is not a GitHub commit ID") {
		t.Fatalf("read of a non-commit head = %v; want refusal before contacting GitHub", err)
	}
}
