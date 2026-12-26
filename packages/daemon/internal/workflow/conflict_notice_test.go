package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestConfirmedConflictTellsTheCurrentRoleOncePerHead(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		phase phase.Phase
		role  claim.Role
	}{
		{phase.Admitted, claim.RoleArchitect},
		{phase.Implementing, claim.RoleImplementer},
		{phase.Planning, claim.RolePlanner},
		{phase.Testing, claim.RoleTester},
		{phase.Reviewing, claim.RoleReviewer},
		{phase.Accepting, claim.RoleArchitect},
		{phase.Retro, claim.RoleImplementer},
	} {
		t.Run(string(tc.phase), func(t *testing.T) {
			status := PhaseStatus(tc.phase)
			if tc.phase == phase.Admitted {
				status = "in_progress"
			}
			pool := seedConflictIssue(t, tc.phase, status, settledGreen("ci"))
			var reads []string
			applyRefusingNothing(t, pool, readingEngine(&reads), basePushOntoMain)
			if !reflect.DeepEqual(reads, []string{"sjawhar/legion#42"}) {
				t.Errorf("base push in %s queued reads for %v, want [sjawhar/legion#42]", tc.phase, reads)
			}
			applyRefusingNothing(t, pool, readsAfter(0), conflictingRead())
			assertRoleMessages(t, pool, key, nil)
			applyRefusingNothing(t, pool, readsAfter(conflictConfirmWait), conflictingRead())
			pr := recordedPR(t, pool, key)
			if pr.MergeState != record.MergeStateDirty || pr.ConflictingHead != conflictHead {
				t.Fatalf("after confirmation, merge state = %s, conflict = %q; want dirty and a conflict at %s", pr.MergeState, pr.ConflictingHead, conflictHead)
			}
			notice := func(head string) record.RoleMessage {
				return record.RoleMessage{Role: treeRoleToken(t, key, tc.role),
					Body: record.ConflictNotice(&record.PullRequest{Repo: pr.Repo, Number: pr.Number, HeadSHA: head, Base: pr.Base})}
			}
			assertRoleMessages(t, pool, key, []record.RoleMessage{notice(conflictHead)})

			applyRefusingNothing(t, pool, readsAfter(2*time.Minute), conflictingRead())
			applyRefusingNothing(t, pool, readsAfter(3*time.Minute), intake.PullRequestMergeability{
				Repo: pr.Repo, Number: pr.Number, Base: pr.Base, HeadSHA: conflictHead,
				Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
			if cleared := recordedPR(t, pool, key); cleared.ConflictingHead != "" || cleared.ConflictRead != nil {
				t.Fatalf("after the mergeable read, conflict = %q, first read = %+v; want neither", cleared.ConflictingHead, cleared.ConflictRead)
			}
			push := basePushOntoMain
			push.After = "base-3"
			applyRefusingNothing(t, pool, readsAfter(4*time.Minute), push, conflictingRead())
			applyRefusingNothing(t, pool, readsAfter(4*time.Minute+conflictConfirmWait), conflictingRead())
			assertRoleMessages(t, pool, key, []record.RoleMessage{notice(conflictHead)})

			applyRefusingNothing(t, pool, readsAfter(6*time.Minute), intake.PullRequestSynchronized{
				Repo: pr.Repo, Number: pr.Number, Branch: pr.Branch, Base: pr.Base, HeadSHA: forwardHead})
			next := conflictingRead()
			next.HeadSHA = forwardHead
			applyRefusingNothing(t, pool, readsAfter(6*time.Minute), next)
			applyRefusingNothing(t, pool, readsAfter(6*time.Minute+conflictConfirmWait), next)
			assertRoleMessages(t, pool, key, []record.RoleMessage{notice(conflictHead), notice(forwardHead)})
			if got := issuePhase(t, pool); got != tc.phase {
				t.Fatalf("after both conflicting heads, phase = %s, want %s", got, tc.phase)
			}
		})
	}
	t.Run("a held tester is told on the tester topic", func(t *testing.T) {
		pool := seedConflictIssue(t, phase.Testing, "testing", record.PullRequest{})
		holdFrom(t, pool, key, phase.Testing)
		confirmsConflict(t, pool)
		pr := recordedPR(t, pool, key)
		assertRoleMessages(t, pool, key, []record.RoleMessage{{
			Role: treeRoleToken(t, key, claim.RoleTester), Body: record.ConflictNotice(&pr),
		}})
	})
}

func TestConflictNoticeStillTellsTheOwnPullOnANonstandardBranch(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool := seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
	pr := recordedPR(t, pool, key)
	pr.Branch = "topic/own"
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(t.Context(), tx, pr)
	})
	confirmsConflict(t, pool)
	assertRoleMessages(t, pool, key, []record.RoleMessage{{
		Role: treeRoleToken(t, key, claim.RoleImplementer), Body: record.ConflictNotice(&pr),
	}})
	engine := readsAfter(2 * time.Minute)
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		notice := record.ConflictDelivery{Generation: 1, Phase: phase.Implementing, Repo: pr.Repo, Number: pr.Number, Head: pr.HeadSHA}
		owner := claim.Token(treeRoleToken(t, key, claim.RoleImplementer))
		_, target, err := ConflictNoticeAt(ctx, engine.store, tx, key, notice, owner)
		if err == nil && (target == nil || target.Branch != "topic/own") {
			t.Errorf("the issue's own pull request lost its notice before delivery: %+v", target)
		}
		return err
	})
}

func TestMovingBackFromReviewTellsTheImplementerOfTheConflict(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool := seedConflictIssue(t, phase.Reviewing, "needs_review", record.PullRequest{})
	confirmsConflict(t, pool)
	pr := recordedPR(t, pool, key)
	reviewerNotice := record.RoleMessage{Role: treeRoleToken(t, key, claim.RoleReviewer), Body: record.ConflictNotice(&pr)}
	assertRoleMessages(t, pool, key, []record.RoleMessage{reviewerNotice})

	seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
	observeAndContinueReview(t, pool, readsAfter(2*time.Minute), "rejection", intake.PullRequestReview{
		Repo: pr.Repo, Number: pr.Number, ID: 1, State: "changes_requested", CommitID: conflictHead,
		Author: testReviewApp, Body: "fix the defect in the change", Submitted: reviewerSubmitted(conflictHead),
		SubmittedAt: firstConflictRead.Add(2 * time.Minute),
	})
	if got := issuePhase(t, pool); got != phase.Implementing {
		t.Fatalf("phase after requesting changes = %s, want implementing", got)
	}
	pr = recordedPR(t, pool, key)
	if pr.ConflictingHead != conflictHead {
		t.Fatalf("after the move back, conflict = %q; want %s", pr.ConflictingHead, conflictHead)
	}
	want := []record.RoleMessage{reviewerNotice, {Role: treeRoleToken(t, key, claim.RoleImplementer), Body: record.ConflictNotice(&pr)}}
	assertRoleMessages(t, pool, key, want)
	applyRefusingNothing(t, pool, readsAfter(3*time.Minute), conflictingRead())
	assertRoleMessages(t, pool, key, want)
}

func TestAHeadThatReturnsIsToldOfItsConflictAgain(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool := seedConflictIssue(t, phase.Testing, "testing", record.PullRequest{})
	confirmsConflict(t, pool)
	pr := recordedPR(t, pool, key)
	notice := []record.RoleMessage{{Role: treeRoleToken(t, key, claim.RoleTester), Body: record.ConflictNotice(&pr)}}
	assertRoleMessages(t, pool, key, notice)
	conflictNoticeRowDelivered(t, pool, readsAfter(2*time.Minute))
	if got := recordedPR(t, pool, key).ConflictNotice; got == nil || !got.Delivered || got.Head != conflictHead {
		t.Fatalf("after its delivery the record's notice is %+v, want it delivered at %s", got, conflictHead)
	}

	for i, move := range []struct{ from, to string }{{conflictHead, forwardHead}, {forwardHead, conflictHead}} {
		applyRefusingNothing(t, pool, readsAfter(time.Duration(3+i)*time.Minute), intake.PullRequestSynchronized{
			Repo: pr.Repo, Number: pr.Number, Branch: pr.Branch, Base: pr.Base, HeadSHA: move.to, Before: move.from})
		if got := recordedPR(t, pool, key); got.HeadSHA != move.to || got.ConflictNotice != nil {
			t.Fatalf("after the move from %s to %s the record stands at %s with notice %+v, want no notice",
				move.from, move.to, got.HeadSHA, got.ConflictNotice)
		}
	}
	applyRefusingNothing(t, pool, readsAfter(5*time.Minute), conflictingRead())
	applyRefusingNothing(t, pool, readsAfter(5*time.Minute+conflictConfirmWait), conflictingRead())
	assertRoleMessages(t, pool, key, notice)
}

func TestAMergeOutsideMergingKeepsNoConflictNotice(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool := seedConflictIssue(t, phase.Testing, "testing", settledGreen("ci"))
	confirmsConflict(t, pool)
	told := recordedPR(t, pool, key)
	if told.ConflictingHead != conflictHead || told.ConflictNotice == nil || told.ConflictNotice.Head != conflictHead {
		t.Fatalf("UNKNOWN: before the merge the record holds conflicting head %q and notice %+v, want the conflict of %s confirmed and told: the test's premise",
			told.ConflictingHead, told.ConflictNotice, conflictHead)
	}
	engine := readsAfter(2 * time.Minute)
	applyRefusingNothing(t, pool, engine, intake.PullRequestMerged{Repo: told.Repo, Number: told.Number,
		HeadSHA: conflictHead, MergeSHA: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", MergedAt: engine.now()})
	pr := recordedPR(t, pool, key)
	if pr.State != record.PullRequestMerged || pr.HeadSHA != conflictHead {
		t.Fatalf("UNKNOWN: the record after the merge is %s at %s, want merged at %s: the test's premise", pr.State, pr.HeadSHA, conflictHead)
	}
	if got := issuePhase(t, pool); got != phase.Testing {
		t.Fatalf("UNKNOWN: after the merge the issue is in %s, want testing, a merge outside merging: the test's premise", got)
	}
	if pr.ConflictNotice != nil {
		t.Errorf("the merged record keeps the conflict notice %+v, want none", pr.ConflictNotice)
	}
}

func twoRepositoryTasks(t *testing.T, pool *pgxpool.Pool) *Engine {
	t.Helper()
	engine := twoAgentTasks(t, pool, phase.Testing, []claim.Agent{"impl-b", "test-b", "rev-b"})
	link := record.PullRequestLink{Repo: "acme/other", Number: 45}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return engine.store.ReplacePullRequestLinks(t.Context(), tx, "LEGION-208", []record.PullRequestLink{link})
	})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: link.Repo, Number: link.Number,
		Branch: claim.IssueBranch("LEGION-208"), Base: "main", HeadSHA: ownTaskHeadB, ConflictingHead: ownTaskHeadB, Failing: []string{}})
	linked, own := storedPullRequest(t, pool, link.Repo, link.Number), ownTaskPullRequest(t, pool, "a")
	if linked == nil || !linked.Linked || linked.Task != "" || own.Repo != "sjawhar/legion" || own.Number != 42 {
		t.Fatalf("premise: acme/other#45 is %+v and a's own pull request is %s#%d, want the link, no task's, and a's own #42 in sjawhar/legion",
			linked, own.Repo, own.Number)
	}
	return engine
}

func noticeOnItsOwnRowAlone(t *testing.T, pool *pgxpool.Pool, repo, peer string, want record.ConflictNoticeState, after string) {
	t.Helper()
	for _, of := range []string{repo, peer} {
		pr := storedPullRequest(t, pool, of, 45)
		if pr == nil || pr.Issue != "LEGION-208" || pr.HeadSHA != ownTaskHeadB {
			t.Fatalf("after %s, LEGION-208's row of %s#45 is %+v, want it at %s", after, of, pr, ownTaskHeadB)
		}
		switch {
		case of == repo && (pr.ConflictNotice == nil || *pr.ConflictNotice != want):
			t.Errorf("after %s, %s#45 holds the notice %+v, want %+v", after, repo, pr.ConflictNotice, want)
		case of == peer && pr.ConflictNotice != nil:
			t.Errorf("after %s, %s#45 holds the notice %+v, want none: the notice is of %s#45 alone, at the same number and head",
				after, peer, *pr.ConflictNotice, repo)
		}
	}
	for _, task := range []string{"a", "b"} {
		pr := ownTaskPullRequest(t, pool, task)
		told := pr.Repo == repo && pr.Number == 45
		switch {
		case told && (pr.ConflictNotice == nil || *pr.ConflictNotice != want):
			t.Errorf("after %s, %s's own #45 in %s holds the notice %+v, want %+v", after, task, repo, pr.ConflictNotice, want)
		case !told && pr.ConflictNotice != nil:
			t.Errorf("after %s, %s's own #%d in %s holds the notice %+v, want none: the notice is of %s#45 alone",
				after, task, pr.Number, pr.Repo, *pr.ConflictNotice, repo)
		}
	}
}

func TestAConflictNoticeOfOneRepositoryStaysOnItsOwnPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, repo, peer, scope string
		at                      phase.Phase
		owner                   claim.Token
	}{
		{name: "the link in acme/other, on the scope of c, the task that merges", repo: "acme/other", peer: "sjawhar/legion", scope: "c",
			at: phase.Admitted, owner: claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleArchitect))},
		{name: "b's own in sjawhar/legion, on b's scope", repo: "sjawhar/legion", peer: "acme/other", scope: "b",
			at: phase.Testing, owner: agentClaim(t, "LEGION-208", "test-b")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := twoRepositoryTasks(t, pool)

			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				pr, err := engine.pullRequest(ctx, tx, tc.repo, 45)
				if err != nil {
					return err
				}
				if pr == nil {
					return fmt.Errorf("the record holds no row of %s#45", tc.repo)
				}
				s, ok, err := engine.issueOfPullRequest(ctx, tx, *pr)
				if err != nil {
					return err
				}
				if !ok || s.Task() != tc.scope {
					return fmt.Errorf("%s#45 is read on the scope of task %q (its issue recorded: %t), want task %s", tc.repo, s.Task(), ok, tc.scope)
				}
				return engine.tellConfirmedConflict(ctx, tx, s, pr)
			})
			told := record.ConflictDelivery{Generation: 1, Phase: tc.at, Repo: tc.repo, Number: 45, Head: ownTaskHeadB}
			if got := conflictDeliveries(t, pool); !reflect.DeepEqual(got, []record.ConflictDelivery{told}) {
				t.Fatalf("the conflict notices queued after %s#45's conflict was told are %+v, want %+v alone", tc.repo, got, told)
			}
			assigned := record.ConflictNoticeState{Head: ownTaskHeadB, Generation: 1, Phase: tc.at, Owner: tc.owner}
			noticeOnItsOwnRowAlone(t, pool, tc.repo, tc.peer, assigned, "the assignment")

			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				_, pr, err := ConflictNoticeAt(ctx, engine.store, tx, "LEGION-208", told, tc.owner)
				if err == nil && (pr == nil || pr.Repo != tc.repo || pr.Number != 45 || pr.HeadSHA != ownTaskHeadB) {
					t.Errorf("the fence of %s#45's queued notice answers the pull request %+v, want %s#45 at %s",
						tc.repo, pr, tc.repo, ownTaskHeadB)
				}
				return err
			})

			conflictNoticeRowDelivered(t, pool, engine)
			delivered := assigned
			delivered.Delivered, delivered.SentLaunch = true, 1
			noticeOnItsOwnRowAlone(t, pool, tc.repo, tc.peer, delivered, "the delivered end at launch 1")
		})
	}
}

func TestLinkedConflictNoticeKeepsTheTargetAndDropsAStaleLink(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ repo, change string }{
		{"sjawhar/legion", "refused"},
		{"acme/other", "refused"},
		{"sjawhar/legion", "removed"},
		{"acme/other", "removed"},
		{"sjawhar/legion", "retargeted"},
		{"acme/other", "retargeted"},
		{"sjawhar/legion", "retarget read before webhook"},
		{"acme/other", "retarget read before webhook"},
	} {
		t.Run(tc.repo+"/"+tc.change, func(t *testing.T) {
			repo := tc.repo
			const key = "LEGION-208"
			const number = 87
			const branch = "topic/prerequisite"
			pool := migratedPool(t)
			engine := twoRepositoryTasks(t, pool)
			own := ownTaskPullRequest(t, pool, "b")
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				link := record.PullRequestLink{Issue: key, Repo: repo, Number: number}
				if err := engine.store.ReplacePullRequestLinks(ctx, tx, key, []record.PullRequestLink{link}); err != nil {
					return err
				}
				pr := record.PullRequest{Issue: key, Repo: repo, Number: number, HeadSHA: ownTaskHeadB, Branch: branch,
					Base: "main", State: record.PullRequestOpen, ConflictingHead: ownTaskHeadB, Mergeability: record.MergeabilityConflicting}
				if err := engine.store.PutPullRequest(ctx, tx, pr); err != nil {
					return err
				}
				current, err := engine.pullRequest(ctx, tx, repo, number)
				if err != nil {
					return err
				}
				if current == nil || !current.Linked || current.Task != "" {
					return fmt.Errorf("want a current link without a task, got %+v", current)
				}
				scope, ok, err := engine.issueOfPullRequest(ctx, tx, *current)
				if err != nil || !ok {
					return fmt.Errorf("resolve the linked pull request scope: %t, %v", ok, err)
				}
				return engine.tellConfirmedConflict(ctx, tx, scope, current)
			})
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				var payload []byte
				if err := tx.QueryRow(ctx, `select payload from outbox where kind = $1 and issue = $2 and payload->'conflict' is not null`,
					string(record.OutboxKindRoleMessage), key).Scan(&payload); err != nil {
					return err
				}
				var row record.RoleMessage
				if err := json.Unmarshal(payload, &row); err != nil {
					return err
				}
				notice, owner := *row.Conflict, claim.Token(row.Role)
				issue, pr, err := ConflictNoticeAt(ctx, engine.store, tx, key, notice, owner)
				if err != nil || issue == nil || pr == nil || pr.Branch != branch || pr.Repo != repo || pr.Number != number {
					return fmt.Errorf("the current notice lost its linked target: %+v, %v", pr, err)
				}
				if !strings.Contains(row.Body, repo+"/pull/87") || !strings.Contains(row.Body, branch) ||
					strings.Contains(row.Body, "LEGION_WORKSPACE") || strings.Contains(row.Body, "push the issue branch") {
					t.Errorf("the linked notice should identify the source branch without a workspace instruction: %s", row.Body)
				}
				switch tc.change {
				case "refused":
					if err := engine.store.SetPullRequestLinkRefused(ctx, tx, repo, number, record.LinkRefusedUnreadable); err != nil {
						return err
					}
				case "removed":
					fact := intake.DispatchIssue{Key: key, Seq: issue.LastDispatchSeq + 1, Type: "issue.updated",
						Status: issue.Status, LinksKnown: true}
					if result, err := engine.Apply(ctx, tx, fact); err != nil || result.Refusal != nil {
						return fmt.Errorf("apply the unlink: %+v, %v", result.Refusal, err)
					}
					removed, err := engine.store.PullRequestRowByNumber(ctx, tx, repo, number)
					if err != nil || removed != nil {
						return fmt.Errorf("unlink kept the linked pull request: %+v, %v", removed, err)
					}
				case "retargeted", "retarget read before webhook":
					var fact intake.Fact = intake.PullRequestSynchronized{Repo: repo, Number: number, Branch: branch,
						Base: "release", HeadSHA: ownTaskHeadB, BaseOnly: true}
					if tc.change == "retarget read before webhook" {
						fact = intake.PullRequestMergeability{Repo: repo, Number: number, Base: "release", HeadSHA: ownTaskHeadB,
							Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty}
					}
					if result, err := engine.Apply(ctx, tx, fact); err != nil || result.Refusal != nil {
						return fmt.Errorf("observe the retarget: %+v, %v", result.Refusal, err)
					}
					retargeted, err := engine.store.PullRequestRowByNumber(ctx, tx, repo, number)
					if err != nil || retargeted == nil || retargeted.Base != "release" || !retargeted.Linked {
						return fmt.Errorf("retarget did not update the linked pull request: %+v, %v", retargeted, err)
					}
				}
				issue, pr, err = ConflictNoticeAt(ctx, engine.store, tx, key, notice, owner)
				if err == nil && (issue != nil || pr != nil) {
					t.Errorf("the %s case still delivers the old conflict notice: %+v", tc.change, pr)
				}
				return err
			})
			if after := ownTaskPullRequest(t, pool, "b"); !reflect.DeepEqual(own, after) {
				t.Errorf("the task's own pull request changed: before %+v, after %+v", own, after)
			}
		})
	}
}

func conflictNoticeRowDelivered(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		var payload []byte
		if err := tx.QueryRow(ctx, `delete from outbox where kind = $1 and issue = 'LEGION-208' and payload->'conflict' is not null returning payload`,
			string(record.OutboxKindRoleMessage)).Scan(&payload); err != nil {
			return err
		}
		var row record.RoleMessage
		if err := json.Unmarshal(payload, &row); err != nil {
			return err
		}
		return ConflictNoticeEnded(ctx, engine.store, tx, "LEGION-208", *row.Conflict, claim.Token(row.Role), true, 1, 0, engine.now())
	})
}

func TestAConflictNoticeAtStepFollowsTheRunningStepsRole(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool, pr, toChecker := conflictAtTheCheckersStep(t)
	if pr.ConflictingHead != conflictHead {
		t.Fatalf("confirmed conflict at %q, want %s", pr.ConflictingHead, conflictHead)
	}

	engine := readsAfter(conflictConfirmWait + time.Minute)
	checkersPass(t, pool, engine)
	toLinter := record.RoleMessage{Role: treeRoleToken(t, key, conflictLinter), Body: record.ConflictNotice(&pr)}
	assertRoleMessages(t, pool, key, []record.RoleMessage{toChecker, toLinter})
	if state := recordedPR(t, pool, key).ConflictNotice; state == nil || string(state.Owner) != toLinter.Role || state.Delivered {
		t.Fatalf("after the move to the linter's step the record's notice is %+v, want it addressed to %s and not delivered", state, toLinter.Role)
	}
	if delivers, want := conflictNoticeRowsDeliver(t, pool, engine), map[string]bool{toChecker.Role: false, toLinter.Role: true}; !reflect.DeepEqual(delivers, want) {
		t.Fatalf("the executor delivers the rows %v, want %v: the checker's step has ended, and the linter's runs", delivers, want)
	}
}

func TestAConflictNoticeAtStepWhoseAddresseeStaysDeliversNothingOnceItsStepEnds(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool, _, toChecker := conflictAtTheCheckersStep(t)
	conflictNoticeRowDelivered(t, pool, readsAfter(conflictConfirmWait+time.Minute))

	engine := readsAfter(conflictConfirmWait + 2*time.Minute)
	checkersPass(t, pool, engine)
	if state := recordedPR(t, pool, key).ConflictNotice; state == nil || string(state.Owner) != toChecker.Role || !state.Delivered {
		t.Fatalf("after the move to the linter's step the record's notice is %+v, want it the checker's, delivered", state)
	}

	applyRefusingNothing(t, pool, readsAfter(conflictConfirmWait+3*time.Minute), intake.ClaimReady{Issue: key, Role: conflictChecker, Launch: 2})
	assertRoleMessages(t, pool, key, []record.RoleMessage{toChecker})
	if delivers := conflictNoticeRowsDeliver(t, pool, engine); delivers[toChecker.Role] {
		t.Fatalf("the executor delivers the checker's row queued at its launch 2, want nothing: the checker's step has ended, and the linter's runs")
	}
}

const conflictChecker, conflictLinter claim.Role = "checker", "linter"

func conflictAtTheCheckersStep(t *testing.T) (*pgxpool.Pool, record.PullRequest, record.RoleMessage) {
	t.Helper()
	const key = "LEGION-208"
	pool := seedConflictIssueOn(t, phase.Step, "in_progress", settledGreen("ci"), func(pool *pgxpool.Pool) {
		seedStepsPlan(t, pool, key, 1, "implementer", string(conflictChecker), string(conflictLinter))
		seedRecord(t, pool, func(tx pgx.Tx) error {
			records := record.NewStore()
			return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, key, 1, "a"), stepPlace(2), record.TaskRunning)
		})
	})
	seedPhase(t, pool, record.PhaseRow{Issue: key, Role: conflictChecker, Claim: wakeTokenOf(t, key, conflictChecker), StepTask: "a", StepPlace: 2})
	confirmsConflict(t, pool)
	pr := recordedPR(t, pool, key)
	toChecker := record.RoleMessage{Role: treeRoleToken(t, key, conflictChecker), Body: record.ConflictNotice(&pr)}
	assertRoleMessages(t, pool, key, []record.RoleMessage{toChecker})
	return pool, pr, toChecker
}

func checkersPass(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	const key = "LEGION-208"
	result := complete(t, pool, engine, "the checker's pass", intake.HandoffComplete{Generation: 1, Issue: key, Role: conflictChecker,
		Claim: wakeTokenOf(t, key, conflictChecker), Summary: "checked", Verdict: "pass", Commit: conflictHead})
	if result.Refusal != nil {
		t.Fatalf("the checker's pass was refused: %+v", result.Refusal)
	}
	assertWalksAt(t, pool, engine, key, phase.Step, stepPlace(3))
}

func conflictNoticeRowsDeliver(t *testing.T, pool *pgxpool.Pool, engine *Engine) map[string]bool {
	t.Helper()
	const key = "LEGION-208"
	rows, err := pool.Query(t.Context(), `select payload from outbox where kind = $1 and issue = $2 and payload->'conflict' is not null order by id`,
		string(record.OutboxKindRoleMessage), key)
	if err != nil {
		t.Fatalf("read the conflict notice rows: %v", err)
	}
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatalf("read the conflict notice rows: %v", err)
	}
	delivers := map[string]bool{}
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		for _, payload := range payloads {
			var row record.RoleMessage
			if err := json.Unmarshal(payload, &row); err != nil {
				return err
			}
			issue, _, err := ConflictNoticeAt(ctx, engine.store, tx, key, *row.Conflict, claim.Token(row.Role))
			if err != nil {
				return err
			}
			delivers[row.Role] = issue != nil
		}
		return nil
	})
	return delivers
}
