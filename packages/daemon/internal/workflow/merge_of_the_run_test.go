package workflow

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func mergedDeployRead(key string, mergedAt, updatedAt time.Time) intake.PullRequestLinkReadDone {
	var pull githubrest.PullRequest
	pull.Number, pull.State, pull.HTMLURL = deployLink.Number, "closed", "https://github.com/acme/deploy/pull/6990"
	pull.Base.Ref, pull.Base.Repo = "main", &githubrest.Repo{FullName: deployLink.Repo}
	pull.Head.Ref, pull.Head.SHA, pull.Head.Repo = "fix/deploy", "head-6990", &githubrest.Repo{FullName: deployLink.Repo}
	pull.UpdatedAt, pull.Merged, pull.MergedAt, pull.MergeCommitSHA = updatedAt, true, &mergedAt, "merge-6990"
	read, _ := intake.LinkRead("LEGION", key, deployLink.Repo, pull)
	return read
}

func TestTheCheckIsOfTheMergeGitHubMadeLastWhateverOrderItsEventsArrive(t *testing.T) {
	t.Parallel()
	nine := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	ten := nine.Add(time.Hour)
	for _, tc := range []struct {
		name   string
		link   func(t *testing.T, pool *pgxpool.Pool, apply func(string, intake.Fact) intake.Result, key string)
		merged func(key string) intake.Fact
	}{
		{
			name: "two merge events",
			link: func(t *testing.T, pool *pgxpool.Pool, apply func(string, intake.Fact) intake.Result, key string) {
				linkDeploy(t, pool, apply, key, "", 2, "fix/deploy")
			},
			merged: func(string) intake.Fact {
				merged := deployMerged
				merged.MergedAt = nine
				return merged
			},
		},
		{
			name: "a link read after the own merge",
			link: func(t *testing.T, pool *pgxpool.Pool, apply func(string, intake.Fact) intake.Result, key string) {
				mustSpend(t, "the link of "+linkedPR, apply("linked-6990", linkEvent(t, pool, key, "", 2, deployLink)))
			},
			merged: func(key string) intake.Fact { return mergedDeployRead(key, nine, ten.Add(30*time.Minute)) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			clock := &checkClock{now: stepClock}
			engine.cfg.Clock, engine.cfg.ProductionCheckRole, engine.cfg.ProductionCheckBound = clock.Now, claim.RoleTester, checkBound
			root := stepRoot(t, pool, phase.Merging)
			seedAt(t, pool, root, phase.Merging)
			apply := applyFacts(t, pool, engine)
			tc.link(t, pool, apply, root.Key)

			mustSpend(t, "the merge of #42 at 10:00", apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42,
				MergeSHA: "merge-42", HeadSHA: "head", MergedAt: ten}))
			stillOpen(t, pool, root.Key, phase.Merging, "the merge of #42 while "+linkedPR+" holds the close")
			clock.now = clock.now.Add(time.Minute)
			mustSpend(t, "the merge of "+linkedPR+" at 09:00, heard after #42's", apply("merged-6990", tc.merged(root.Key)))
			closedDone(t, pool, root.Key, "the merge of "+linkedPR)
			readTheChecks(t, pool, apply, root.Key)
			if got := storedIssue(t, pool, root.Key).Merge; got.Repo != "sjawhar/legion" || got.Number != 42 || got.SHA != "merge-42" {
				t.Fatalf("after the close of %s at the merge of %s, which GitHub made at 09:00, its merge snapshot = %+v, want #42's merge, made at 10:00",
					root.Key, linkedPR, got)
			}
			checkOfEachMerge(t, pool, root.Key, "the close of "+root.Key+" at the merge of "+linkedPR,
				record.Merge{Repo: "sjawhar/legion", Number: 42, SHA: "merge-42"}, record.Merge{Repo: deployLink.Repo, Number: deployLink.Number, SHA: "merge-6990"})
		})
	}
}

func TestALinkedMergeOfAnEarlierRunOpensNoCheckInTheNextRun(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	for _, tc := range []struct {
		name    string
		started bool
	}{
		{"the next run started its first phase", true},
		{"the next run has not started its first phase", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, child, "LEGION-208", phase.Admitted, 0)
			firstStep(t, r.pool, r.engine, child)
			r.seq++
			mustSpend(t, "the link of "+linkedPR, r.apply("linked-6990", linkEvent(t, r.pool, child, "LEGION-208", r.seq, deployLink)))
			merge := retroOpened.Add(time.Hour)
			r.at(time.Hour + time.Minute)
			read := mergedDeployRead(child, merge, merge.Add(time.Minute))
			mustSpend(t, "the first read of "+linkedPR+", merged", r.apply("read-6990", read))
			if pr := storedPullRequest(t, r.pool, deployLink.Repo, deployLink.Number); pr == nil || pr.State != record.PullRequestMerged || !pr.Linked {
				t.Fatalf("premise: after its first read %s is %+v, want it merged and linked", linkedPR, pr)
			}

			r.at(2 * time.Hour)
			r.person(t, child, "backlog")
			if check := productionCheck(t, r.pool, child); check != nil {
				t.Fatalf("premise: after %s's move to the backlog its check = %+v, want none", child, check)
			}
			r.at(3 * time.Hour)
			r.person(t, child, "todo")
			if issue := issueRecord(t, r.pool, child); issue.Phase != phase.Admitted || issue.Generation != 4 {
				t.Fatalf("premise: %s set back to todo = %+v, want its next run (generation 4) at admitted", child, issue)
			}
			if pr := storedPullRequest(t, r.pool, deployLink.Repo, deployLink.Number); pr != nil {
				t.Fatalf("premise: after the re-entry %s is %+v, want its row cleared with the run before", linkedPR, pr)
			}
			r.at(4 * time.Hour)
			if tc.started {
				firstStep(t, r.pool, r.engine, child)
			}
			mustSpend(t, "the read of "+linkedPR+" again", r.apply("read-6990-again", read))
			if pr := storedPullRequest(t, r.pool, deployLink.Repo, deployLink.Number); pr != nil {
				t.Fatalf("premise: after its read again %s is %+v, want nothing recorded: GitHub merged it in the run before", linkedPR, pr)
			}

			r.at(5 * time.Hour)
			r.person(t, child, "done")
			if issue := issueRecord(t, r.pool, child); issue.Phase != phase.Done {
				t.Fatalf("premise: after a person's done %s stands in %s, want done", child, issue.Phase)
			}
			if check := productionCheck(t, r.pool, child); check != nil {
				t.Fatalf("after a person's done on %s's next run, which merged nothing, its check = %+v, want none: GitHub merged %s at %s, in the run before",
					child, check, linkedPR, merge.Format(time.RFC3339))
			}
		})
	}
}

func TestARunWithNoPlanRowsTakesItsLinkedOwnPullRequestAsItsOwn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		earlier bool
	}{
		{"its own pull request alone", false},
		{"beside an open pull request of an earlier run on a branch no task holds", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st, pool, pending := storeBeforeTheStepRuns(t)
			const key = "LEGION-208"
			legacyRoot(t, pool, key, phase.Merging, nil, "in_progress")
			legacyPullRequest := func(number int, branch, head, base string) {
				execSQL(t, pool, `insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing, cancelled,
					fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, planned_red, review_seen, state, checked_head,
					required_workflows, required_workflows_head, mergeability, merge_state, base)
					values ($1, 'sjawhar/legion', $2, $3, $4, now(), '[]', '[]', 0, 0, '[]', 1, '', '', false, 0, 'open', '', '[]', '', 'MERGEABLE',
					'clean', $5)`, key, number, branch, head, base)
			}
			legacyPullRequest(42, claim.IssueBranch(key), "head", "")
			if tc.earlier {
				legacyPullRequest(41, "legion/LEGION-208.a", "head-41", "main")
			}
			if got := textRows(t, pool, `select concat_ws(' ', (select count(*) from issue_plans where issue = $1),
				(select count(*) from plan_tasks where issue = $1))`, key); !slices.Equal(got, []string{"0 0"}) {
				t.Fatalf("premise: before the upgrade %s holds plans and plan tasks %q, want none: the release before left it with no plan rows", key, got)
			}
			if applied, err := st.Migrate(t.Context()); err != nil || applied != pending {
				t.Fatalf("the deploy's migrate over the release before = %d migrations, %v; want the %d from the step runs on", applied, err, pending)
			}
			root := storedIssue(t, pool, key)
			apply := applyFacts(t, pool, noCheckEngine())
			mustSpend(t, "the link of #42", apply("linked-42", linkEvent(t, pool, root.Key, "", 2, intake.PullRequestLink{Repo: "sjawhar/legion", Number: 42})))
			if pr := storedPullRequest(t, pool, "sjawhar/legion", 42); pr == nil || !pr.Linked || pr.Branch != claim.IssueBranch(root.Key) {
				t.Fatalf("premise: #42 is %+v, want it linked, on %s", pr, claim.IssueBranch(root.Key))
			}
			mustSpend(t, "the merge of #42", apply("merged-42", ownMergedFact()))
			closedDone(t, pool, root.Key, "the merge of #42, the run's own pull request, linked")
		})
	}
}
