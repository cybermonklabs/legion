package workflow

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// mergedDeployRead is the daemon's read of acme/deploy#6990, which key links, as GitHub answers it
// once it merged the pull request at mergedAt and last changed it at updatedAt: the fact the read
// comes to (intake.LinkRead, as the daemon's link read builds it from GitHub's answer).
func mergedDeployRead(key string, mergedAt, updatedAt time.Time) intake.PullRequestLinkReadDone {
	var pull githubrest.PullRequest
	pull.Number, pull.State, pull.HTMLURL = deployLink.Number, "closed", "https://github.com/acme/deploy/pull/6990"
	pull.Base.Ref, pull.Base.Repo = "main", &githubrest.Repo{FullName: deployLink.Repo}
	pull.Head.Ref, pull.Head.SHA, pull.Head.Repo = "fix/deploy", "head-6990", &githubrest.Repo{FullName: deployLink.Repo}
	pull.UpdatedAt, pull.Merged, pull.MergedAt, pull.MergeCommitSHA = updatedAt, true, &mergedAt, "merge-6990"
	read, _ := intake.LinkRead("LEGION", key, deployLink.Repo, pull)
	return read
}

// The merge snapshot an issue's move into verifying takes is the merge of its set that GitHub made
// last, by GitHub's merge time (merged_at), whatever order the daemon heard the merges in: the
// order in which webhooks and reads arrive is chance. Each merge of the run then opens a check of
// its own. LEGION-208, in merging, links acme/deploy#6990, which GitHub merged at 09:00, and its
// own #42 merges at 10:00. #42's merge event comes first, and #6990 holds the close; #6990's merge
// reaches the daemon after it, once as its merge event and once as the read of its link, owed
// until then, whose answer GitHub last changed at 10:30. The close happens at #6990's merge, its
// snapshot is #42's, made last, and a check of each merge stands.
//
// The fault it catches: a move that takes the merge the close happens at, the one the daemon
// applied last, ahead of GitHub's merge times (newestMergeOfRun's tie-break taken first), under
// which the snapshot is #6990, which GitHub merged an hour before #42; and a link read that drops
// GitHub's merge time (intake.LinkRead), under which #6990 is weighed by its updated_at of 10:30.
func TestTheCheckIsOfTheMergeGitHubMadeLastWhateverOrderItsEventsArrive(t *testing.T) {
	t.Parallel()
	nine := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	ten := nine.Add(time.Hour)
	for _, tc := range []struct {
		name string
		// link brings #6990 into the set of key before #42 merges.
		link func(t *testing.T, pool *pgxpool.Pool, apply func(string, intake.Fact) intake.Result, key string)
		// merged is the fact that brings #6990's merge at 09:00 to the daemon, after #42's.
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

// A merge that GitHub made before the run began counts for no leave of that run
// (dispatch://INFRA-5910 D6, v16), as on main, where a rerun closes the old run's check as not run
// and opens nothing. LEGION-209, a child of the running LEGION-208, starts its run and links
// acme/deploy#6990, which GitHub merges during that run; the first read of the link records the
// merge. A person moves LEGION-209 to the backlog, which opens no check, and back to todo: its next
// run clears the merged row. This test applies an ordinary read before the clear's queued read
// marks the link, and that read records nothing of the old merge either: GitHub made it before the
// next run began, and a run not yet at its first phase counts no merge of a linked pull request
// (decision dispatch://INFRA-5910/comment/4247e846-a1ee-4a26-98d5-7ea34578bc64). A later read of
// a marked link leaves that merge unrecorded too; TestABootReadBringsBackNoClearedMerge covers that
// case. A person then sets LEGION-209 done with no merge in the new run, once after the new run
// started its first phase and once before it did: no check opens.
//
// The faults it catches: a read of the link after the re-entry that is not the clear's and records
// the merge of the run before, and a leave that counts each merge of the set the record holds,
// under which that merge is handed to the leave, and its check opens.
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

// A run with no plan rows takes the pull request on its issue's own branch in the issue's
// repository as its own, linked or not (dispatch://INFRA-5910 D2, which holds in every run): its
// merge is the run's own merge, and the issue, in merging with nothing else holding its close,
// closes at it. The root is written as the release before the step runs leaves it, in that
// release's columns (storeBeforeTheStepRuns, legacyRoot): in merging, with no plan rows, and its own
// #42 open on its own branch. The deploy's migrate then upgrades the store, and its fill gives a
// run with no plan rows its plan of one task, default, on the issue's own branch
// (step_runs_unplanned). The root then links its own #42. In the second row an open pull request
// of an earlier run, #41 on legion/<KEY>.a, a branch no task holds now and the issue does not
// link, stands beside it, at a lower number and onto main.
//
// The faults it catches: an upgrade whose fill passes over a run that stands in a working phase
// with no plan rows (its control: step_runs_unplanned's
// `or i.phase not in ('admitted', 'awaiting_person', 'verifying', 'done'))` read as `or false)`),
// under which the root holds no plan rows after the upgrade and stands at admitted, so #42's
// merge does not close it; a run whose own pull request is chosen among each unlinked pull request
// of its repository, whatever its branch, beside those on its own branch (record's
// ownPullRequest), under which #41 is the run's own, #42's merge is handled as the merge of a
// linked pull request that is not the run's own, and the root waits in merging for #41; and a run
// that takes only unlinked pull requests as its own, under which #42 is the run's own in neither
// row.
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
			// Each pull request is written in the release before's columns, as
			// TestTheStepRunMigrationDrivesEachRunningStepOn writes them: this release's write of one
			// names the run's columns of step_starts (record.Store.PutPullRequest), which that
			// release has not.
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

// Each path that opens an issue's production checks at its leave, beside the ones the tests above
// and TestTheCheckAtALeaveWithNoMergeAppliedIsOfTheMergeThatLandedLast drive, opens the check of
// each merge of the issue's run, and takes as the merge snapshot the merge of its set that GitHub
// made last, by its merged_at, and no merge opens a check while the issue runs. In each row two
// merges are in hand at the leave, and the one GitHub made last is not the one the daemon heard
// last, or is the issue's own beside a linked merge whose read GitHub last changed after it. Each
// of the first five paths moves the issue into verifying and writes that merge as its snapshot
// (keepMergeOfRun), and the read of its checks then opens the check of each merge of the run
// (readTheChecks, openCheckAtRead):
//
//   - the close at the branch read that follows the close without a merge of the last pull
//     request that held it (lastClosed);
//   - the entry into merging on the issue's own pull request, merged already (transition,
//     closeMerged at no merge);
//   - the boot's sweep (sweepMerged);
//   - the merge of a linked pull request into another issue's branch that ends the hold: that merge
//     opens no check of its own, though GitHub made it last;
//   - the close at its own merge of a member of a lingering tree (closeMerged's lingering branch);
//   - a person's done, after the issue's own merge in reviewing, which opens no check.
//
// The faults it catches: a snapshot that ranks the merge the daemon applied last first, a link read
// that drops GitHub's merge time (under which a linked merge is weighed by the read's updated_at,
// later than the own merge), a merge into another issue's branch counted as a merge of the run,
// and a merge that opens a check while the issue runs.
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
		name string
		// key is the issue whose checks the row reads, number the pull request of the merge GitHub
		// made last, its merge snapshot, and merges the pull request of each merge of its run, each
		// of which has its check: sjawhar/legion's own, or acme/deploy#6990.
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
			name: "a linked merge into another issue's branch that ends the hold", key: "LEGION-208", number: 42, merges: []int{42},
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

type mergeDoorObservation struct {
	issue, key, pull, cause string
	at                      time.Time
	snapshot                record.Merge
	notices                 int
}

type reviewingMergeDoor struct {
	CoreEvents
	store        record.Store
	observations []mergeDoorObservation
}

func (d *reviewingMergeDoor) PullRequest(ctx context.Context, tx pgx.Tx, issue, key, task string, pr record.PullRequest,
	tells bool, before coreworkflow.PullRequestSnapshot, newWork bool, cause, settledHead string, at time.Time,
) error {
	recorded, err := d.store.Issue(ctx, tx, issue)
	if err != nil {
		return err
	}
	if recorded == nil {
		return fmt.Errorf("read %s at the core door: issue missing", issue)
	}
	var notices int
	if err := tx.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'notice'
		and payload->>'kind' = 'pr-merged' and payload->>'role' = 'architect'`, issue).Scan(&notices); err != nil {
		return err
	}
	d.observations = append(d.observations, mergeDoorObservation{issue: issue, key: key, pull: prName(pr.Repo, pr.Number),
		cause: cause, at: at, snapshot: recorded.Merge, notices: notices})
	return d.CoreEvents.PullRequest(ctx, tx, issue, key, task, pr, tells, before, newWork, cause, settledHead, at)
}

// Unlike a link read, a direct merge delivery reaches the handler without a batch to combine its
// raises. The core must see the issue's merge and the architect's notice in the fact's transaction,
// not merely as committed state after it. A linked pull request's merge writes no own snapshot.
func TestADirectMergeWhileReviewingAppliesOnceAfterItsWrites(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		linked bool
	}{
		{name: "own pull request"},
		{name: "non-owned linked pull request", linked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := stepEngine(nil)
			root := stepRoot(t, pool, phase.Reviewing)
			seedAt(t, pool, root, phase.Reviewing)
			bootBefore(t, pool, engine)

			merge := ownMergedFact()
			if tc.linked {
				linkDeploy(t, pool, applyFacts(t, pool, engine), root.Key, "", 2, "fix/deploy")
				merge = deployMerged
			}
			merge.Base, merge.MergedAt = "main", stepClock.Add(-time.Minute)
			var wantSnapshot record.Merge
			if !tc.linked {
				wantSnapshot = record.Merge{Number: merge.Number, Head: merge.HeadSHA, SHA: merge.MergeSHA,
					Base: merge.Base, Repo: merge.Repo, MergedAt: merge.MergedAt}
			}

			door := &reviewingMergeDoor{CoreEvents: engine.coreEvents, store: engine.store}
			engine.coreEvents = door
			deliver := func(id string) {
				t.Helper()
				result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "github", id, merge, engine, admissionStub{})
				if err != nil {
					t.Fatalf("apply merge delivery %s: %v", id, err)
				}
				mustSpend(t, id, result)
			}

			deliver("merged")
			if len(door.observations) != 1 {
				t.Errorf("direct merge reached the core door %d times, want one: %+v", len(door.observations), door.observations)
			}
			for _, got := range door.observations {
				if want := prName(merge.Repo, merge.Number); got.issue != root.Key || got.pull != want {
					t.Errorf("core observation %s is of %s on %s, want %s on %s", got.key, got.pull, got.issue, want, root.Key)
				}
				if got.cause != byMerge || !got.at.Equal(merge.MergedAt) {
					t.Errorf("core observation %s has cause %q at %s, want %q at GitHub's merge time %s", got.key, got.cause, got.at, byMerge, merge.MergedAt)
				}
				got.snapshot.MergedAt = got.snapshot.MergedAt.UTC()
				if got.snapshot != wantSnapshot || got.notices != 1 {
					t.Errorf("core observation %s reads snapshot %+v and %d merge notices, want %+v and one notice",
						got.key, got.snapshot, got.notices, wantSnapshot)
				}
			}

			// A new delivery ID bypasses the intake's duplicate-delivery check.
			before := len(door.observations)
			deliver("merged-again")
			if again := door.observations[before:]; len(again) != 0 {
				t.Errorf("redelivery raised more core observations: %+v", again)
			}
			var sourceTimes []int64
			if err := pool.QueryRow(t.Context(), `select coalesce(array_agg(source_at order by source_at), array[]::bigint[])
				from core_events where core = $1 and subject = $2 and key like 'pull_request:merged:%'`,
				workflowcore.Name, root.Key).Scan(&sourceTimes); err != nil {
				t.Fatal(err)
			}
			if want := []int64{merge.MergedAt.UnixMilli()}; !slices.Equal(sourceTimes, want) {
				t.Errorf("applied merge observations' source times (Unix milliseconds) = %v, want %v", sourceTimes, want)
			}
		})
	}
}
