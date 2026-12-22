package workflow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const s5Issue = "LEGION-208"

// s5AtLastTest is LEGION-208 on `implementer tester`, its task a at work at the tester's step on
// the issue's own branch (s5OnIssueBranch).
func s5AtLastTest(t *testing.T) *retroRig {
	t.Helper()
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	seedStepsPlan(t, r.pool, s5Issue, 1, "implementer", "tester")
	s5OnIssueBranch(t, r)
	r.runTo(t, s5Issue, phase.Testing)
	return r
}

// s5OnIssueBranch gives task a the issue's own branch, where the rig records #42: only an assigned
// branch makes a pull request a task's, and a task of a stored plan is otherwise given the branch of
// its id (claim.TaskBranch), on which #42 would be no task's.
func s5OnIssueBranch(t *testing.T, r *retroRig) {
	t.Helper()
	seedTaskBranch(t, r.pool, s5Issue, "a", claim.IssueBranch(s5Issue))
}

func s5TesterReport(t *testing.T, r *retroRig, head, report string) intake.HandoffComplete {
	t.Helper()
	run := taskRoleRun(t, r.pool, r.engine, s5Issue, "a", claim.RoleTester)
	return intake.HandoffComplete{Issue: s5Issue, Generation: 1, Task: "a", Role: claim.RoleTester, Claim: run.Claim,
		Entry: run.Entry.Entry, Summary: "The tests pass.", Commit: head, Verdict: "pass", HandoffRecord: report, HandoffVersion: 1}
}

func s5PassLastTest(t *testing.T, r *retroRig, head string) {
	t.Helper()
	mustTake(t, "the last test report", complete(t, r.pool, r.engine, "s5-final-test", s5TesterReport(t, r, head, "s5-test-report")))
	finishRetroWalkAncestry(t, r.pool, r.engine, s5Issue, "a")
}

func s5MergeRun(t *testing.T, pool *pgxpool.Pool, task string) (record.Run, bool) {
	t.Helper()
	var run record.Run
	var found bool
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		run, found, err = record.NewStore().LatestRun(t.Context(), tx, s5Issue, record.StepPlace{Task: task, Kind: record.PlaceMerge})
		return err
	})
	return run, found
}

func s5MergeEnds(t *testing.T, pool *pgxpool.Pool) []record.StepRecord {
	t.Helper()
	var ends []record.StepRecord
	for _, w := range stepWrites(t, pool, s5Issue) {
		if w.Kind == string(record.PlaceMerge) && isEnd(w) {
			ends = append(ends, w)
		}
	}
	return ends
}

func s5AtMerge(t *testing.T) *retroRig {
	t.Helper()
	r := newRetroRig(t)
	r.root(t, phase.Merging)
	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		return r.engine.store.MarkRunStarted(t.Context(), tx, s5Issue, 1, s5Issue, r.engine.Now(), false)
	})
	return r
}

func TestAMergeEntryUsesTheDepartingRunsPullRequestSelection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		selection     int
		engineWritten bool
	}{
		{"closed-selection", 7, false},
		{"known-absence", 0, false},
		{"same-merged-selection", 8, false},
		{"no-open-run", 8, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := s5AtLastTest(t)
			closed := recordedPR(t, r.pool, s5Issue)
			closed.Number, closed.State, closed.Base = 7, record.PullRequestClosed, "main"
			merged := closed
			merged.Number, merged.State, merged.MergeSHA, merged.MergedAt = 8, record.PullRequestMerged, "merge-8", r.engine.Now()
			seedPR(t, r.pool, closed)
			seedPR(t, r.pool, merged)
			// Recording a pull request updates open runs. Write the departing run's selection after
			// the two branch rows, and check that the scope and branch readers disagree.
			if !tc.engineWritten {
				var repo, number any
				if tc.selection != 0 {
					repo, number = closed.Repo, tc.selection
				}
				tag, err := r.pool.Exec(t.Context(), `update step_starts set pr_repo = $2, pr_number = $3
					where issue = $1 and generation = 1 and task = 'a' and kind = 'step' and place = 2 and run = 'open'`, s5Issue, repo, number)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("seed departing selection: %d rows, %v; want the open tester run", tag.RowsAffected(), err)
				}
			}
			mark := lastOutboxID(t, r.pool)
			onTask(t, r.pool, r.engine, s5Issue, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				ranked, err := r.engine.store.PullRequestRowOfTask(ctx, tx, s.taskID)
				if err != nil {
					return err
				}
				if ranked == nil || ranked.Number != 8 || ranked.State != record.PullRequestMerged {
					return fmt.Errorf("branch premise: ranked row %+v, want merged #8", ranked)
				}
				if tc.engineWritten {
					run, ok, err := r.engine.store.LatestRun(ctx, tx, s5Issue, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2})
					if err != nil || !ok {
						return fmt.Errorf("find tester run to end: %t, %v", ok, err)
					}
					if _, _, err := r.engine.store.EndRun(ctx, tx, run.Ref, ""); err != nil {
						return err
					}
					s, err = r.engine.scopeOf(ctx, tx, s.issue, "a")
					if err != nil {
						return err
					}
					if s.run != (record.StepRef{}) {
						return fmt.Errorf("no-open-run premise: still found an open tester run after its end")
					}
					return r.engine.transition(ctx, tx, s, TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{Role: claim.RoleTester, HandoffCommit: merged.HeadSHA, Verdict: "pass"}, ranked, "")
				}
				selected, err := r.engine.scopePullRequestRow(ctx, tx, s)
				if err != nil {
					return err
				}
				if tc.selection == 0 && selected != nil || tc.selection != 0 && (selected == nil || selected.Number != tc.selection) {
					return fmt.Errorf("run premise: selected row %+v, want #%d (0 means no pull request)", selected, tc.selection)
				}
				return nil
			})
			if !tc.engineWritten {
				s5PassLastTest(t, r, merged.HeadSHA)
			}
			starts := supervisesSince(t, r.pool, s5Issue, mark)
			retros := retroStartsOf(starts)
			if len(retros) != 1 {
				t.Fatalf("merge entry queued %d retros, want one", len(retros))
			}
			mergers := phaseStartsOf(starts, phase.Merging)
			if tc.selection == 8 {
				if merge := storedIssue(t, r.pool, s5Issue).Merge; len(mergers) != 0 || merge.Number != 8 || merge.SHA != "merge-8" {
					t.Fatalf("entry queued %+v and took %+v, want no merger and #8 at merge-8", mergers, merge)
				}
				issueStandsIn(t, r.pool, s5Issue, phase.Verifying)
				return
			}
			run, found := s5MergeRun(t, r.pool, "a")
			if len(mergers) != 1 || !found || (tc.selection == 0 && run.PullRequest != nil) ||
				(tc.selection != 0 && (run.PullRequest == nil || run.PullRequest.Repo != closed.Repo || run.PullRequest.Number != 7)) {
				t.Fatalf("new merger tasks = %+v; merge run selection = %+v (found %t); want one task on #%d (0 means no pull request)", mergers, run.PullRequest, found, tc.selection)
			}
			if text := retros[0].Task; strings.Contains(text, "sjawhar/legion#8") ||
				tc.selection == 7 && !strings.Contains(text, "sjawhar/legion#7") ||
				tc.selection == 0 && strings.Contains(text, "sjawhar/legion#7") {
				t.Fatalf("the retro did not keep departing selection #%d: %s", tc.selection, text)
			}
			issueStandsIn(t, r.pool, s5Issue, phase.Merging)
		})
	}

	t.Run("child-hold-release-ranks-again", func(t *testing.T) {
		t.Parallel()
		r := s5AtLastTest(t)
		stepChild(t, r.pool, heldParentChild, phase.Implementing, nil)
		s5PassLastTest(t, r, headOne)
		issueStandsIn(t, r.pool, s5Issue, phase.Held)
		closed := *storedPullRequest(t, r.pool, "sjawhar/legion", 42)
		closed.State, closed.Base = record.PullRequestClosed, "main"
		seedPR(t, r.pool, closed)
		opened := closed
		opened.Number, opened.State = 8, record.PullRequestOpen
		seedPR(t, r.pool, opened)
		merged := intake.PullRequestMerged{Repo: opened.Repo, Number: 8, Base: "main", HeadSHA: opened.HeadSHA, MergeSHA: "merge-8", MergedAt: r.engine.Now()}
		mark := lastOutboxID(t, r.pool)
		mustSpend(t, "the new ranked pull request merges while the child still runs", r.apply("s5-held-merge", merged))
		if starts := supervisesSince(t, r.pool, s5Issue, mark); len(phaseStartsOf(starts, phase.Merging))+len(retroStartsOf(starts)) != 0 {
			t.Fatalf("the held parent started merge or retro work before its child left: %+v", starts)
		}
		if ends := s5MergeEnds(t, r.pool); len(ends) != 0 {
			t.Fatalf("the held parent wrote a merge end before its child left: %+v", ends)
		}
		issueStandsIn(t, r.pool, s5Issue, phase.Held)
		childLeavesDone(t, r.pool, r.engine)
		starts := supervisesSince(t, r.pool, s5Issue, mark)
		if merge := storedIssue(t, r.pool, s5Issue).Merge; merge.Number != 8 || merge.SHA != "merge-8" ||
			len(phaseStartsOf(starts, phase.Merging)) != 0 || len(retroStartsOf(starts)) != 1 || len(s5MergeEnds(t, r.pool)) != 1 {
			t.Fatalf("child release took %+v with starts %+v; want #8, one completed merge record and one retro but no merger task", merge, starts)
		}
		issueStandsIn(t, r.pool, s5Issue, phase.Verifying)
	})
}

func TestAnEngineWrittenMergeEntryWithTheSamePullRequestCanStartAgain(t *testing.T) {
	t.Parallel()
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	seedStepsPlan(t, r.pool, s5Issue, 1, "implementer", "tester", "acceptance:owner")
	s5OnIssueBranch(t, r)
	r.runTo(t, s5Issue, phase.Accepting)
	firstFact := rootsSignOff(t, r.pool, r.engine, s5Issue)
	mustTake(t, "the first sign-off", r.apply("s5-first-sign-off", firstFact))
	finishRetroWalkAncestry(t, r.pool, r.engine, s5Issue, "a")
	first := deliverStart(t, r.pool, s5Issue, "a", claim.RoleMerger)
	if before := retroStartsOf(supervisesSince(t, r.pool, s5Issue, 0)); len(before) != 1 {
		t.Fatalf("first entry's retros = %+v, want one", before)
	}
	mark := lastOutboxID(t, r.pool)
	if replay := r.apply("s5-first-sign-off", firstFact); !replay.Duplicate {
		t.Fatalf("the same sign-off fact was not deduplicated: %+v", replay)
	}
	if starts := phaseStartsOf(supervisesSince(t, r.pool, s5Issue, mark), phase.Merging); len(starts) != 0 {
		t.Fatalf("repeating the transition without leaving merging started again: %+v", starts)
	}
	mustTake(t, "the first retro's completion", r.report(t, s5Issue, 1))
	mustTake(t, "the merger returns the task", r.apply("s5-back", intake.BackwardMove{Issue: s5Issue, Requester: claim.RoleMerger,
		To: phase.Implementing, Reason: "GitHub did not accept the head"}))
	issueStandsIn(t, r.pool, s5Issue, phase.Implementing)
	r.walkTo(t, s5Issue, phase.Accepting)
	mark = lastOutboxID(t, r.pool)
	mustTake(t, "the second sign-off", r.apply("s5-second-sign-off", rootsSignOff(t, r.pool, r.engine, s5Issue)))
	finishRetroWalkAncestry(t, r.pool, r.engine, s5Issue, "a")
	starts := supervisesSince(t, r.pool, s5Issue, mark)
	second := phaseStartsOf(starts, phase.Merging)
	run, found := s5MergeRun(t, r.pool, "a")
	if len(second) != 1 || second[0].Generation != first.Generation || !found || run.Ref.Starts() != 2 || run.PullRequest == nil || run.PullRequest.Number != 42 {
		t.Fatalf("second entry's merger tasks = %+v, merge run = %+v; want a second entry in generation %d on the same #42", second, run, first.Generation)
	}
	if retros := retroStartsOf(starts); len(retros) != 0 {
		t.Fatalf("second entry started another retro: %+v", retros)
	}
}

func TestMergeTakeIsRecheckedAfterTheLastHoldAndKeepsTheAppliedMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		linkOffset time.Duration
		wantNumber int
	}{
		{"equal-time-uses-the-trigger", 0, 6990},
		{"older-trigger-keeps-the-own-merge", -time.Minute, 42},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := s5AtMerge(t)
			linkDeploy(t, r.pool, r.apply, s5Issue, "", 2, "fix/deploy")
			at := r.engine.Now().Add(time.Hour)
			own := ownMergedFact()
			own.HeadSHA, own.MergedAt = headOne, at
			mustSpend(t, "own merge", r.apply("s5-own", own))
			stillOpen(t, r.pool, s5Issue, phase.Merging, "the own merge while the link remains open")
			if ends := s5MergeEnds(t, r.pool); len(ends) != 0 {
				t.Fatalf("the first merge ended the held merge step: %+v", ends)
			}
			linked := mergedDeployRead(s5Issue, at.Add(tc.linkOffset), at.Add(time.Minute))
			mustSpend(t, "the merge of the last holding link", r.apply("s5-linked", linked))
			issueStandsIn(t, r.pool, s5Issue, phase.Verifying)
			if snapshot := storedIssue(t, r.pool, s5Issue).Merge; snapshot.Number != tc.wantNumber {
				t.Fatalf("close snapshot = %+v, want pull request #%d", snapshot, tc.wantNumber)
			}
			if ends := s5MergeEnds(t, r.pool); len(ends) != 1 || ends[0].EndCommit == nil || *ends[0].EndCommit != own.HeadSHA || *ends[0].Result != "passed" {
				t.Fatalf("merge records = %+v, want one passed end at the own head %s", ends, own.HeadSHA)
			}
		})
	}
}

func TestBootRecheckKeepsTheLinkThatClearedTheLastHold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		firstOffset time.Duration
		wantNumber  int
	}{
		{"equal-time-uses-last-hold", 0, 6990},
		{"newer-first-link-wins-by-time", time.Minute, 7000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := s5AtMerge(t)
			other := intake.PullRequestLink{Repo: deployLink.Repo, Number: 7000}
			// The final trigger has the lower number: the fallback for an equal-time merge
			// cannot accidentally choose it when the daemon loses the applied row.
			links := []intake.PullRequestLink{other, deployLink}
			mustSpend(t, "the two links", r.apply("s5-link-both", linkEvent(t, r.pool, s5Issue, "", 2, links...)))
			for _, link := range links {
				read := linkRead(s5Issue, link.Repo, link.Number, record.PullRequestOpen, fmt.Sprintf("fix/%d", link.Number))
				mustSpend(t, "the open link read", r.apply(fmt.Sprintf("s5-open-%d", link.Number), read))
			}
			at := r.engine.Now().Add(time.Hour)
			own := ownMergedFact()
			own.HeadSHA, own.MergedAt = headOne, at.Add(-time.Minute)
			mustSpend(t, "own merge while both links hold", r.apply("s5-own", own))
			stillOpen(t, r.pool, s5Issue, phase.Merging, "the own merge")
			r.engine.AwaitBoot("api", "s5-boot")
			first := linkRead(s5Issue, other.Repo, other.Number, record.PullRequestMerged, "fix/7000")
			second := linkRead(s5Issue, deployLink.Repo, deployLink.Number, record.PullRequestMerged, "fix/6990")
			first.MergedAt, second.MergedAt = at.Add(tc.firstOffset), at
			first.UpdatedAt, second.UpdatedAt = at.Add(2*time.Minute), at.Add(2*time.Minute)
			mustSpend(t, "boot's batch of linked merges", r.apply("s5-boot", intake.DaemonBooted{Boot: 1, Links: &intake.BootLinks{
				Issues: map[string]intake.IssueLinks{s5Issue: {Seq: 2, Links: links}}, Reads: []intake.PullRequestLinkReadDone{first, second},
			}}))
			issueStandsIn(t, r.pool, s5Issue, phase.Verifying)
			if snapshot := storedIssue(t, r.pool, s5Issue).Merge; snapshot.Number != tc.wantNumber || snapshot.SHA != fmt.Sprintf("merge-%d", tc.wantNumber) {
				t.Fatalf("boot's close snapshot = %+v, want merge-%d on the snapshot's pull request", snapshot, tc.wantNumber)
			}
			if ends := s5MergeEnds(t, r.pool); len(ends) != 1 {
				t.Fatalf("boot's two link reads ended the merge %d times, want once", len(ends))
			}
			if waits := noticesOf(t, r.pool, s5Issue, "close-waits"); len(waits) != 1 ||
				!strings.Contains(waits[0].Reason, fmt.Sprintf("acme/deploy#%d", tc.wantNumber)) {
				t.Fatalf("boot's close-waits notices = %+v, want the first and only notice to name snapshot acme/deploy#%d", waits, tc.wantNumber)
			}
		})
	}
}

func TestBootLinkRechecksDoNotReplaceObservations(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, mergedHead string
		want             phase.Phase
		end              record.NoticeKind
	}{
		{"approved-head", headOne, phase.Accepting, "phase-finished"},
		{"other-head", headTwo, phase.Reviewing, "review-stuck"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			root := stepRoot(t, pool, phase.Reviewing)
			root.Status = "needs_review"
			seedAt(t, pool, root, phase.Reviewing)
			pr := recordedPR(t, pool, s5Issue)
			pr.Base, pr.HeadSHA, pr.MergeState = "main", headOne, record.MergeStateBlocked
			seedPR(t, pool, pr)
			seedPhase(t, pool, record.PhaseRow{Issue: s5Issue, Role: claim.RoleReviewer, Claim: reviewClaim,
				HandoffRecord: "review-1", HandoffVersion: 1, Summary: "reviewed", Decision: &record.ReviewDecision{State: "approved", Head: headOne}})
			seedPhase(t, pool, record.PhaseRow{Issue: s5Issue, Role: claim.RoleImplementer, Claim: "implement-claim"})
			seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
			engine := testEngine(config.DesignGateRootIssues, nil)
			apply := applyFacts(t, pool, engine)
			own := intake.PullRequestLink{Repo: pr.Repo, Number: pr.Number}
			links := []intake.PullRequestLink{deployLink, own}
			mustSpend(t, "the link to each pull request", apply("s5-link-both", linkEvent(t, pool, s5Issue, "", 2, links...)))
			mustSpend(t, "the open external link read", apply("s5-open-link", linkRead(s5Issue, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "fix/deploy")))
			stillOpen(t, pool, s5Issue, phase.Reviewing, "the two open links")
			mark := lastOutboxID(t, pool)
			at := engine.Now().Add(time.Hour)
			engine.AwaitBoot("api", "s5-boot")
			observed := linkRead(s5Issue, own.Repo, own.Number, record.PullRequestMerged, pr.Branch)
			observed.HeadSHA, observed.MergedAt, observed.UpdatedAt = tc.mergedHead, at, at
			mustSpend(t, "boot rechecks the linked merge before the first own merge observation", apply("s5-boot", intake.DaemonBooted{Boot: 1, Links: &intake.BootLinks{
				Issues: map[string]intake.IssueLinks{s5Issue: {Seq: 2, Links: links}}, Reads: []intake.PullRequestLinkReadDone{mergedDeployRead(s5Issue, at, at), observed},
			}}))
			var mergeNotices []record.Notice
			for _, n := range noticesOf(t, pool, s5Issue, "pr-merged") {
				if strings.Contains(n.Reason, "sjawhar/legion#42") {
					mergeNotices = append(mergeNotices, n)
				}
			}
			if len(mergeNotices) != 1 || mergeNotices[0].Role != claim.RoleArchitect || !strings.Contains(mergeNotices[0].Reason, "was in reviewing") {
				t.Fatalf("own merge notices = %+v, want one to the architect naming the phase before the round", mergeNotices)
			}
			// The external link and the own merge each send a notice before the review round writes.
			kinds := textRows(t, pool, `select payload->>'kind' from outbox where issue = $1 and kind = 'notice' and id > $2 order by id`, s5Issue, mark)
			round, second := slices.Index(kinds, string(tc.end)), -1
			for i, kind := range slices.Backward(kinds) {
				if kind == "pr-merged" {
					second = i
					break
				}
			}
			if round < 0 || second <= slices.Index(kinds, "pr-merged") || second >= round {
				t.Fatalf("boot notice order %v, want linked merge, then own merge, then %s", kinds, tc.end)
			}
			issueStandsIn(t, pool, s5Issue, tc.want)
		})
	}
}

func TestAMergeRecheckUsesTheCurrentBootHold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		openAtBoot bool
		want       phase.Phase
	}{
		{"boot-alone-held-the-close", false, phase.Verifying},
		{"boot-finds-another-open-link", true, phase.Merging},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := s5AtMerge(t)
			linkDeploy(t, r.pool, r.apply, s5Issue, "", 2, "fix/deploy")
			r.engine.AwaitBoot("api", "s5-boot")
			own := ownMergedFact()
			own.HeadSHA = headOne
			mustSpend(t, "own merge", r.apply("s5-own", own))
			closed := deployClosed
			closed.UpdatedAt = r.engine.Now().Add(time.Minute)
			mustSpend(t, "the final linked pull request closes unmerged", r.apply("s5-close", closed))
			readBranches(t, r.pool, r.apply, s5Issue)
			if len(s5MergeEnds(t, r.pool)) != 0 || len(noticesOf(t, r.pool, s5Issue, "pr-closed-unmerged")) != 0 {
				t.Fatal("the final linked close moved or warned while boot still held the recorded own merge")
			}
			issueStandsIn(t, r.pool, s5Issue, phase.Merging)
			before := len(noticesOf(t, r.pool, s5Issue, "pr-holds-close"))
			boot := &intake.BootLinks{Issues: map[string]intake.IssueLinks{s5Issue: {Seq: 2, Links: []intake.PullRequestLink{deployLink}}}}
			wantEnds := 1
			if tc.openAtBoot {
				other := intake.PullRequestLink{Repo: deployLink.Repo, Number: 7000}
				boot.Issues[s5Issue] = intake.IssueLinks{Seq: 2, Links: []intake.PullRequestLink{deployLink, other}}
				boot.Reads = append(boot.Reads, linkRead(s5Issue, other.Repo, other.Number, record.PullRequestOpen, "fix/other"))
				wantEnds = 0
			}
			read := linkRead(s5Issue, deployLink.Repo, deployLink.Number, record.PullRequestClosed, "fix/deploy")
			read.UpdatedAt = closed.UpdatedAt
			boot.Reads = append(boot.Reads, read)
			mustSpend(t, "the boot records its links", r.apply("s5-boot", intake.DaemonBooted{Boot: 1, Links: boot}))
			if ends := s5MergeEnds(t, r.pool); len(ends) != wantEnds {
				t.Fatalf("after boot the merge ends = %+v, want %d", ends, wantEnds)
			}
			if len(branchReadsOf(t, r.pool, s5Issue)) != 0 || len(noticesOf(t, r.pool, s5Issue, "pr-closed-unmerged")) != 0 {
				t.Fatal("boot queued a second branch read or warned of a close without a merge")
			}
			if !tc.openAtBoot && len(noticesOf(t, r.pool, s5Issue, "pr-holds-close")) != before {
				t.Fatal("boot alone added a linked pull request hold notice")
			}
			issueStandsIn(t, r.pool, s5Issue, tc.want)
		})
	}
}

// s5TakeWriteFailure returns a Go error after the real write it wraps: after the move into
// verifying (PutStanding), or after the taken merge's evidence (the workflow-taken-merge mark). A SQL
// error would force an abort even if the caller swallowed it, so it could not show that the take's
// error reaches the fact.
type s5TakeWriteFailure struct {
	record.Store
	err           error
	afterEvidence bool
}

func (s *s5TakeWriteFailure) PutStanding(ctx context.Context, tx pgx.Tx, issue record.Issue, stands record.PhaseCopy) error {
	if err := s.Store.PutStanding(ctx, tx, issue, stands); err != nil {
		return err
	}
	if !s.afterEvidence && issue.Key == s5Issue && stands.Phase == phase.Verifying {
		return s.err
	}
	return nil
}

func (s *s5TakeWriteFailure) MarkProcessed(ctx context.Context, tx pgx.Tx, source, eventID string) (bool, error) {
	fresh, err := s.Store.MarkProcessed(ctx, tx, source, eventID)
	if err != nil || !s.afterEvidence || s.err == nil || source != s5TakenMergeSource || !strings.HasPrefix(eventID, s5Issue+":1:") {
		return fresh, err
	}
	pr, err := s.Store.PullRequestRowByNumber(ctx, tx, "sjawhar/legion", 42)
	if err != nil {
		return false, err
	}
	if !fresh || pr == nil || pr.State != record.PullRequestMerged || pr.MergeSHA != "merge-42" {
		return false, fmt.Errorf("rollback premise: marked %s (new %t), merge row = %+v; want both writes before the failure", eventID, fresh, pr)
	}
	return false, s.err
}

// s5TakenMergeSource is the source of the mark that keeps a task's taken merge in processed_events,
// <issue>:<generation>:<task>:<repo>#<number>, where the several-merge base keeps no evidence of its
// own that names the take.
const s5TakenMergeSource = "workflow-taken-merge"

// s5PlannedAtMerge is s5AtLastTest's task a after its last test passed with #42 still open: at its
// merge, its merger started, nothing holding the close.
func s5PlannedAtMerge(t *testing.T) *retroRig {
	t.Helper()
	r := s5AtLastTest(t)
	s5PassLastTest(t, r, headOne)
	issueStandsIn(t, r.pool, s5Issue, phase.Merging)
	if pr := storedPullRequest(t, r.pool, "sjawhar/legion", 42); pr == nil || pr.State != record.PullRequestOpen {
		t.Fatalf("premise: #42 at the merge entry is %+v, want it open", pr)
	}
	return r
}

// The take's writes and the merge fact commit together or not at all: a Go error after the move into
// verifying, or after the taken merge's evidence, leaves no merge row, move, evidence, fact key or
// outbox work, and the same fact applies afresh once the writer works. Final takes only: an early
// take of one task among several needs several merges' per-task take.
func TestAFailedTakeRollsBackTheMergeFact(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		planned       bool
		afterEvidence bool
	}{
		{name: "no-plan-run/verifying-write"},
		{name: "planned-task/verifying-write", planned: true},
		{name: "planned-task/taken-evidence-write", planned: true, afterEvidence: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s5CheckTakeRollback(t, tc.planned, tc.afterEvidence)
		})
	}
}

func s5CheckTakeRollback(t *testing.T, planned, afterEvidence bool) {
	t.Helper()
	var r *retroRig
	if planned {
		r = s5PlannedAtMerge(t)
	} else {
		r = s5AtMerge(t)
	}
	failure := errors.New("refuse the take after its writes")
	fault := &s5TakeWriteFailure{Store: r.engine.store, afterEvidence: afterEvidence, err: failure}
	engine := New(fault, r.engine.cfg, r.engine.log, testCore)
	bootBefore(t, r.pool, engine)
	own := ownMergedFact()
	own.HeadSHA = headOne
	const event = "s5-merge-retry"
	apply := func() (intake.Result, error) {
		return intake.ApplyFact(t.Context(), testpg.ForProject(r.pool), "github", event, own, engine, admissionStub{})
	}
	const taskRow = `select state || '/' || coalesce(running_kind, '') from plan_tasks where issue = $1 and generation = 1 and task = 'a'`
	taskBefore := textRows(t, r.pool, taskRow, s5Issue)
	before := lastOutboxID(t, r.pool)
	_, err := apply()
	if !errors.Is(err, failure) {
		t.Fatalf("apply with failed take: %v, want %v", err, failure)
	}
	if pr := storedPullRequest(t, r.pool, own.Repo, own.Number); pr == nil || pr.State != record.PullRequestOpen || pr.MergeSHA != "" {
		t.Fatalf("rolled-back pull request = %+v, want its original open row", pr)
	}
	if snapshot := storedIssue(t, r.pool, s5Issue).Merge; snapshot.Number != 0 || lastOutboxID(t, r.pool) != before {
		t.Fatalf("failed take left a merge snapshot %+v or new outbox work", snapshot)
	}
	if keys := textRows(t, r.pool, `select event_id from processed_events where (source = 'github' and event_id = $1)
		or (source = $2 and starts_with(event_id, $3))`, event, s5TakenMergeSource, s5Issue+":1:"); len(keys) != 0 {
		t.Fatalf("failed take kept event keys %v, want neither the fact nor the take", keys)
	}
	if after := textRows(t, r.pool, taskRow, s5Issue); !slices.Equal(after, taskBefore) {
		t.Fatalf("failed take moved task a from %v to %v, want it unmoved", taskBefore, after)
	}
	issueStandsIn(t, r.pool, s5Issue, phase.Merging)

	fault.err = nil
	result, err := apply()
	if err != nil || result.Duplicate || result.Unspent || result.Refusal != nil {
		t.Fatalf("reapplying the same merge after rollback = %+v, %v; want a new successful apply", result, err)
	}
	if ends := s5MergeEnds(t, r.pool); len(ends) != 1 || *ends[0].Result != "passed" {
		t.Fatalf("retry wrote merge ends %+v, want one passed end", ends)
	}
	if afterEvidence {
		marks := textRows(t, r.pool, `select event_id from processed_events
			where source = $1 and starts_with(event_id, $2)`, s5TakenMergeSource, s5Issue+":1:")
		if want := s5Issue + ":1:a:sjawhar/legion#42"; !slices.Equal(marks, []string{want}) {
			t.Fatalf("retry's taken-merge marks = %v, want %s alone", marks, want)
		}
	}
	issueStandsIn(t, r.pool, s5Issue, phase.Verifying)
}

func TestAFirstMergeAtDoneTellsOnceWithoutMoving(t *testing.T) {
	t.Parallel()
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.person(t, s5Issue, "done")
	// A workflow-only rig does not include the daemon's recording of a person's status write.
	tag, err := r.pool.Exec(t.Context(), "update issues set status = 'done', dispatch_status = 'done' where key = $1", s5Issue)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record the person's done status: %d rows, %v; want one done issue", tag.RowsAffected(), err)
	}
	issueStandsIn(t, r.pool, s5Issue, phase.Done)
	before := storedIssue(t, r.pool, s5Issue)
	if before.Status != "done" {
		t.Fatalf("done issue's starting status = %q, want done", before.Status)
	}
	statusCount := len(statusWrites(t, r.pool, s5Issue))
	own := ownMergedFact()
	own.HeadSHA = headOne
	if pr := storedPullRequest(t, r.pool, own.Repo, own.Number); pr == nil || pr.State != record.PullRequestOpen {
		t.Fatalf("done issue's pull request before its first merge = %+v, want open", pr)
	}
	for _, id := range []string{"s5-first-at-done", "s5-redelivered-at-done"} {
		result := r.apply(id, own)
		if result.Duplicate || result.Unspent || result.Refusal != nil {
			t.Fatalf("%s = %+v; use different intake keys to reach the persisted pull request fence", id, result)
		}
		notices := noticesOf(t, r.pool, s5Issue, "pr-merged")
		if len(notices) != 1 || notices[0].Role != claim.RoleArchitect || !strings.Contains(notices[0].Reason, "sjawhar/legion#42") || !strings.Contains(notices[0].Reason, "was in done") {
			t.Fatalf("after %s the notices = %+v; want one own-merge notice at done to the architect", id, notices)
		}
		after := storedIssue(t, r.pool, s5Issue)
		if after.Generation != before.Generation || after.Phase != phase.Done || after.Status != "done" || len(statusWrites(t, r.pool, s5Issue)) != statusCount {
			t.Fatalf("after %s issue stands %s/%s in generation %d or rewrote its status; want the same done of generation %d", id, after.Phase, after.Status, after.Generation, before.Generation)
		}
	}
}

// A selected own merge that the boot's final hold delays is a merge in hand. The close of the last
// open linked pull request, by webhook or by read, reaches lastClosed through the branch read, tells
// nobody that the pull request closed unmerged, and moves, starts and checks nothing. Control: where
// the own pull request closed unmerged and nothing is in hand, the same close tells the architect
// once. An issue with no merge candidate that only the boot holds needs an early take of one task
// among several and the cancel of the other, which this test does not build.
func TestLastClosedDoesNotCallAnOwnMergeUnmergedWhileItWaits(t *testing.T) {
	t.Parallel()
	for _, door := range []struct {
		name  string
		close func(t *testing.T, r *retroRig, at time.Time)
	}{
		{"webhook-close", func(t *testing.T, r *retroRig, at time.Time) {
			closed := deployClosed
			closed.UpdatedAt = at
			mustSpend(t, "the close of the last open linked pull request", r.apply("s5-link-closed", closed))
		}},
		{"link-read", func(t *testing.T, r *retroRig, at time.Time) {
			read := linkRead(s5Issue, deployLink.Repo, deployLink.Number, record.PullRequestClosed, "fix/deploy")
			read.UpdatedAt, read.ClosedAt = at, at
			mustSpend(t, "the read of the last open linked pull request, closed", r.apply("s5-link-read-closed", read))
		}},
	} {
		for _, tc := range []struct {
			name         string
			ownMerged    bool
			wantUnmerged int
		}{
			{name: "own-merge-held-by-the-boot", ownMerged: true},
			{name: "own-pull-request-closed-unmerged", wantUnmerged: 1},
		} {
			t.Run(door.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				r := s5AtLastTest(t)
				r.seq++
				linkDeploy(t, r.pool, r.apply, s5Issue, "", r.seq, "fix/deploy")
				s5PassLastTest(t, r, headOne)
				issueStandsIn(t, r.pool, s5Issue, phase.Merging)
				at := r.engine.Now().Add(time.Minute)
				if tc.ownMerged {
					r.engine.AwaitBoot("api", "s5-boot-not-here-yet")
					own := ownMergedFact()
					own.HeadSHA, own.MergedAt = headOne, at
					mustSpend(t, "the own merge while the link and the boot hold the close", r.apply("s5-own-merged", own))
					if pr := storedPullRequest(t, r.pool, own.Repo, own.Number); pr == nil || pr.State != record.PullRequestMerged {
						t.Fatalf("premise: #42 after its merge is %+v, want it recorded merged", pr)
					}
				} else {
					closed := ownClosed
					closed.HeadSHA, closed.UpdatedAt = headOne, at
					mustSpend(t, "the close of #42 while the link is open", r.apply("s5-own-closed", closed))
					if pr := storedPullRequest(t, r.pool, closed.Repo, closed.Number); pr == nil || pr.State != record.PullRequestClosed {
						t.Fatalf("premise: #42 after its close is %+v, want it recorded closed", pr)
					}
				}
				stillOpen(t, r.pool, s5Issue, phase.Merging, "the own pull request's merge or close while the link is open")
				if told := noticesOf(t, r.pool, s5Issue, "pr-closed-unmerged"); len(told) != 0 {
					t.Fatalf("premise: pr-closed-unmerged %+v before the last linked close, want none", told)
				}
				mark := lastOutboxID(t, r.pool)
				door.close(t, r, at.Add(time.Minute))
				readBranches(t, r.pool, r.apply, s5Issue)
				if told := noticesOf(t, r.pool, s5Issue, "pr-closed-unmerged"); len(told) != tc.wantUnmerged ||
					tc.wantUnmerged == 1 && !strings.Contains(told[0].Reason, linkedPR) {
					t.Fatalf("the last linked close sent pr-closed-unmerged %+v, want %d naming %s", told, tc.wantUnmerged, linkedPR)
				}
				stillOpen(t, r.pool, s5Issue, phase.Merging, "the last linked close")
				for _, start := range supervisesSince(t, r.pool, s5Issue, mark) {
					if start.Op == "start" && start.Role == claim.RoleMerger {
						t.Fatalf("the last linked close started a merger: %+v", start)
					}
				}
				if reads := rowsSince(t, r.pool, s5Issue, string(record.OutboxKindCloseRead), mark); len(reads) != 0 {
					t.Fatalf("the last linked close queued %d reads of the close checks, want none", len(reads))
				}
				if ends := s5MergeEnds(t, r.pool); len(ends) != 0 {
					t.Fatalf("the last linked close ended the merge step: %+v", ends)
				}
			})
		}
	}
}
