package workflow

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubrest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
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

func TestEveryPathThatOpensACheckTakesTheMergeGitHubMadeLast(t *testing.T) {
	t.Parallel()
	eight := time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC)
	nine, ten := eight.Add(time.Hour), eight.Add(2*time.Hour)
	tenThirty := ten.Add(30 * time.Minute)
	own := func(number int, at time.Time) intake.PullRequestMerged {
		head := "head"
		if number != 42 {
			head = fmt.Sprintf("head-%d", number)
		}
		return intake.PullRequestMerged{Repo: "sjawhar/legion", Number: number, MergeSHA: fmt.Sprintf("merge-%d", number), HeadSHA: head, MergedAt: at}
	}
	type rig struct {
		pool   *pgxpool.Pool
		engine *Engine
		apply  func(string, intake.Fact) intake.Result
	}
	for _, tc := range []struct {
		name   string
		key    string
		number int
		merges []int
		drive  func(t *testing.T, r rig)
	}{
		{
			name: "the close after the last pull request that held it closes without a merge", key: "LEGION-208", number: 42, merges: []int{42, deployLink.Number},
			drive: func(t *testing.T, r rig) {
				root := stepRoot(t, r.pool, phase.Merging)
				seedAt(t, r.pool, root, phase.Merging)
				other := intake.PullRequestLink{Repo: deployLink.Repo, Number: 7000}
				mustSpend(t, "the links", r.apply("linked", linkEvent(t, r.pool, root.Key, "", 2, deployLink, other)))
				mustSpend(t, "the read of acme/deploy#7000", r.apply("read-7000", linkRead(root.Key, other.Repo, other.Number, record.PullRequestOpen, "fix/other")))
				mustSpend(t, "the read of "+linkedPR+", merged at 09:00", r.apply("read-6990", mergedDeployRead(root.Key, nine, tenThirty)))
				mustSpend(t, "the merge of #42 at 10:00", r.apply("merged-42", own(42, ten)))
				stillOpen(t, r.pool, root.Key, phase.Merging, "the merge of #42 while acme/deploy#7000 holds the close")
				mustSpend(t, "the close of acme/deploy#7000", r.apply("closed-7000", intake.PullRequestClosed{Repo: other.Repo, Number: other.Number,
					HeadSHA: "head-7000", UpdatedAt: linkedAt.Add(time.Minute)}))
				readBranches(t, r.pool, r.apply, root.Key)
				closedDone(t, r.pool, root.Key, "the read of the branch after the close of acme/deploy#7000")
				readTheChecks(t, r.pool, r.apply, root.Key)
			},
		},
		{
			name: "the entry into merging on its own pull request merged already", key: "LEGION-208", number: 42, merges: []int{42, deployLink.Number},
			drive: func(t *testing.T, r rig) {
				root := stepRoot(t, r.pool, phase.Retro)
				seedAt(t, r.pool, root, phase.Retro)
				seedPR(t, r.pool, record.PullRequest{State: record.PullRequestMerged, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
					Branch: claim.IssueBranch(root.Key), HeadSHA: "head", HeadUpdatedAt: eight, MergeSHA: "merge-42", MergedAt: ten, Failing: []string{}})
				implementer := wakeTokenOf(t, root.Key, claim.RoleImplementer)
				seedPhase(t, r.pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: implementer})
				mustSpend(t, "the link of "+linkedPR, r.apply("linked", linkEvent(t, r.pool, root.Key, "", 2, deployLink)))
				mustSpend(t, "the read of "+linkedPR+", merged at 09:00", r.apply("read-6990", mergedDeployRead(root.Key, nine, tenThirty)))
				mustSpend(t, "retro completes", complete(t, r.pool, r.engine, "retro-done", intake.HandoffComplete{Generation: 1, Issue: root.Key,
					Role: claim.RoleImplementer, Claim: implementer, Summary: "retro done", Commit: "head"}))
				closedDone(t, r.pool, root.Key, "the entry into merging on #42, merged")
				readTheChecks(t, r.pool, r.apply, root.Key)
			},
		},
		{
			name: "the boot's sweep", key: "LEGION-208", number: deployLink.Number, merges: []int{42, deployLink.Number},
			drive: func(t *testing.T, r rig) {
				root := stepRoot(t, r.pool, phase.Merging)
				seedAt(t, r.pool, root, phase.Merging)
				linkDeploy(t, r.pool, r.apply, root.Key, "", 2, "fix/deploy")
				mustSpend(t, "the merge of #42 at 09:00", r.apply("merged-42", own(42, nine)))
				stillOpen(t, r.pool, root.Key, phase.Merging, "the merge of #42 while "+linkedPR+" holds the close")
				if _, err := r.pool.Exec(t.Context(), "update pull_requests set state = 'merged', merge_sha = 'merge-6990', merged_at = $3 where repo = $1 and number = $2",
					deployLink.Repo, deployLink.Number, ten); err != nil {
					t.Fatal(err)
				}
				sweepInTx(t, r.pool, r.engine)
				closedDone(t, r.pool, root.Key, "the boot's sweep of the merge of "+linkedPR)
				readTheChecks(t, r.pool, r.apply, root.Key)
			},
		},
		{
			name: "a linked merge into another issue's branch that ends the hold", key: "LEGION-208", number: deployLink.Number, merges: []int{42, deployLink.Number},
			drive: func(t *testing.T, r rig) {
				root := stepRoot(t, r.pool, phase.Merging)
				seedAt(t, r.pool, root, phase.Merging)
				seedIssue(t, r.pool, record.Issue{Key: "LEGION-300", Repo: "acme/deploy", DefaultBranch: "main", GitHubRepo: "acme/deploy", Tree: "LEGION-300",
					Project: "LEGION", Title: "another root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "V", LastDispatchSeq: 1})
				seedPR(t, r.pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-300", Repo: "acme/deploy", Number: 300,
					Branch: "legion/LEGION-300", Base: "main", HeadSHA: "head-300", Failing: []string{}})
				mustSpend(t, "the link of "+linkedPR, r.apply("linked", linkEvent(t, r.pool, root.Key, "", 2, deployLink)))
				read := linkRead(root.Key, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "fix/deploy")
				read.Base = "legion/LEGION-300"
				mustSpend(t, "the read of "+linkedPR, r.apply("read-6990", read))
				mustSpend(t, "the merge of #42 at 09:00", r.apply("merged-42", own(42, nine)))
				stillOpen(t, r.pool, root.Key, phase.Merging, "the merge of #42 while "+linkedPR+" holds the close")
				merged := deployMerged
				merged.Base, merged.MergedAt = "legion/LEGION-300", ten
				mustSpend(t, "the merge of "+linkedPR+" at 10:00 onto LEGION-300's branch", r.apply("merged-6990", merged))
				closedDone(t, r.pool, root.Key, "the merge of "+linkedPR+" onto LEGION-300's branch")
				readTheChecks(t, r.pool, r.apply, root.Key)
			},
		},
		{
			name: "the close at its own merge of a member of a lingering tree", key: "LEGION-209", number: deployLink.Number, merges: []int{43, deployLink.Number},
			drive: func(t *testing.T, r rig) {
				root := stepRoot(t, r.pool, phase.Implementing)
				child := stepChild(t, r.pool, "LEGION-209", phase.Merging, nil)
				seedChildPR(t, r.pool, record.PullRequestOpen)
				mustSpend(t, "the link of "+linkedPR, r.apply("linked", linkEvent(t, r.pool, child.Key, root.Key, 2, deployLink)))
				mustSpend(t, "the read of "+linkedPR+", merged at 10:00", r.apply("read-6990", mergedDeployRead(child.Key, ten, ten.Add(time.Minute))))
				mustSpend(t, "the park of the root", r.apply("root-backlog", intake.DispatchIssue{Key: root.Key, ResolvedRepo: "sjawhar/legion", Seq: 2,
					Type: "issue.updated", Status: "backlog", Title: "root", Rank: "U"}))
				if check := productionCheck(t, r.pool, child.Key); check != nil {
					t.Fatalf("premise: before its merge %s's check = %+v, want none while it is in the workflow", child.Key, check)
				}
				mustSpend(t, "the merge of #43 at 09:00", r.apply("merged-43", own(43, nine)))
				closedDone(t, r.pool, child.Key, "the merge of #43 in the lingering tree")
				readTheChecks(t, r.pool, r.apply, child.Key)
			},
		},
		{
			name: "a person's done after its own merge in reviewing, which opens no check", key: "LEGION-209", number: 43, merges: []int{43, deployLink.Number},
			drive: func(t *testing.T, r rig) {
				root := stepRoot(t, r.pool, phase.Implementing)
				child := stepChild(t, r.pool, "LEGION-209", phase.Reviewing, nil)
				seedPR(t, r.pool, record.PullRequest{State: record.PullRequestOpen, Issue: child.Key, Repo: "sjawhar/legion", Number: 43,
					Branch: "legion/LEGION-209", HeadSHA: "head-43", HeadUpdatedAt: eight, Failing: []string{}})
				mustSpend(t, "the link of "+linkedPR, r.apply("linked", linkEvent(t, r.pool, child.Key, root.Key, 2, deployLink)))
				mustSpend(t, "the read of "+linkedPR+", merged at 09:00", r.apply("read-6990", mergedDeployRead(child.Key, nine, tenThirty)))
				mustSpend(t, "the merge of #43 at 10:00", r.apply("merged-43", own(43, ten)))
				stillOpen(t, r.pool, child.Key, phase.Reviewing, "the merge of #43 in reviewing")
				if check := productionCheck(t, r.pool, child.Key); check != nil {
					t.Fatalf("after the merge of #43 in reviewing %s's check = %+v, want none while it is in the workflow", child.Key, check)
				}
				mustSpend(t, "a person's done", r.apply("child-done", intake.DispatchIssue{Key: child.Key, Parent: root.Key, ResolvedRepo: "sjawhar/legion",
					Seq: 3, Type: "issue.closed", Status: record.DoneStatus, Title: child.Key, Rank: child.Rank}))
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			clock := &checkClock{now: stepClock}
			engine.cfg.Clock, engine.cfg.ProductionCheckRole, engine.cfg.ProductionCheckBound = clock.Now, claim.RoleTester, checkBound
			tc.drive(t, rig{pool: pool, engine: engine, apply: applyFacts(t, pool, engine)})
			merge := func(number int) record.Merge {
				if number == deployLink.Number {
					return record.Merge{Repo: deployLink.Repo, Number: number, SHA: fmt.Sprintf("merge-%d", number)}
				}
				return record.Merge{Repo: "sjawhar/legion", Number: number, SHA: fmt.Sprintf("merge-%d", number)}
			}
			want := merge(tc.number)
			if got := storedIssue(t, pool, tc.key).Merge; got.Repo != want.Repo || got.Number != want.Number || got.SHA != want.SHA {
				t.Fatalf("after the leave of %s its merge snapshot = %+v, want %s#%d at %s, the merge GitHub made last", tc.key, got, want.Repo, want.Number, want.SHA)
			}
			merges := make([]record.Merge, 0, len(tc.merges))
			for _, number := range tc.merges {
				merges = append(merges, merge(number))
			}
			checkOfEachMerge(t, pool, tc.key, "the leave of "+tc.key, merges...)
		})
	}
}
