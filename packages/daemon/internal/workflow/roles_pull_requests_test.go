package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const ownPR = "sjawhar/legion#42"

func cleanMergeState(t *testing.T, pool *pgxpool.Pool, repo string, number int) {
	t.Helper()
	if tag, err := pool.Exec(t.Context(), "update pull_requests set merge_state = 'clean' where repo = $1 and number = $2", repo, number); err != nil ||
		tag.RowsAffected() != 1 {
		t.Fatalf("record %s#%d clean: %v (%d rows)", repo, number, err, tag.RowsAffected())
	}
}

func reviewerReview(repo string, number int, head, state string, id int64) intake.PullRequestReview {
	return intake.PullRequestReview{Repo: repo, Number: number, ID: id, State: state, CommitID: head, HeadSHA: head,
		Author: testReviewApp, Body: "review " + state, Submitted: reviewerSubmitted(head),
		SubmittedAt: time.Date(2026, 11, 17, 9, int(id), 0, 0, time.UTC)}
}

func resumeOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) string {
	t.Helper()
	var text string
	seedRecord(t, pool, func(tx pgx.Tx) error {
		issue, err := engine.store.Issue(t.Context(), tx, key)
		if err != nil || issue == nil {
			t.Fatalf("read %s: %v", key, err)
		}
		s, err := engine.mergingScope(t.Context(), tx, *issue)
		if err != nil {
			return err
		}
		text, err = engine.ResumeTask(t.Context(), tx, s)
		return err
	})
	return text
}

func namesBoth(t *testing.T, who, text string) {
	t.Helper()
	own, linked := strings.Index(text, ownPR), strings.Index(text, linkedPR)
	if own < 0 || linked < 0 || linked < own {
		t.Fatalf("the %s's text = %q, want it to name %s, its own pull request, and after it %s, which the issue links", who, text, ownPR, linkedPR)
	}
}

func TestEachRolesTaskNamesEachOpenPullRequest(t *testing.T) {
	t.Parallel()
	seed := func(t *testing.T, at phase.Phase) (*pgxpool.Pool, *Engine, record.Issue) {
		t.Helper()
		pool, engine := migratedPool(t), textEngine()
		root := stepRoot(t, pool, at)
		seedAt(t, pool, root, at)
		linkDeploy(t, pool, applyFacts(t, pool, engine), root.Key, "", 2, "fix/deploy")
		return pool, engine, root
	}
	for _, row := range []struct {
		who string
		at  phase.Phase
	}{
		{"planner", phase.Planning},
		{"implementer", phase.Implementing},
		{"tester", phase.Testing},
		{"reviewer", phase.Reviewing},
		{"retro", phase.Retro},
		{"merger", phase.Merging},
	} {
		t.Run("the "+row.who+", resumed", func(t *testing.T) {
			t.Parallel()
			pool, engine, root := seed(t, row.at)
			namesBoth(t, "resumed "+row.who, resumeOf(t, pool, engine, root.Key))
		})
	}

	t.Run("the merger, started at the retro's completion", func(t *testing.T) {
		t.Parallel()
		pool, engine, root := seed(t, phase.Retro)
		implementer := wakeTokenOf(t, root.Key, claim.RoleImplementer)
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: implementer})
		mustSpend(t, "retro completes", complete(t, pool, engine, "retro-done", intake.HandoffComplete{
			Generation: 1, Issue: root.Key, Role: claim.RoleImplementer, Claim: implementer, Summary: "retro done", Commit: "head"}))
		namesBoth(t, "started merger", lastStart(t, pool, root.Key, claim.RoleMerger))
	})

	const linkedHeadSHA = reviewLinkedHead
	checkAcceptance := func(t *testing.T, renamed bool) {
		t.Parallel()
		pool, engine := migratedPool(t), textEngine()
		root := stepRoot(t, pool, phase.Reviewing)
		linkedRepo, links := deployLink.Repo, []intake.PullRequestLink{deployLink}
		if renamed {
			engine.cfg.RepositoryRenames = renamedLegion
			linkedRepo = "cybermonklabs/legion"
			links[0].Repo = root.GitHubRepo
			links = append(links, intake.PullRequestLink{Repo: linkedRepo, Number: 42})
		}
		linked := prName(linkedRepo, deployLink.Number)
		seedAt(t, pool, root, phase.Reviewing)
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
			Branch: claim.IssueBranch(root.Key), HeadSHA: headOne, Failing: []string{}})
		seedRoundOneRows(t, pool)
		entry := entryOf(t, pool, root.Key, claim.RoleReviewer).Entry.Entry
		apply := applyFacts(t, pool, engine)
		mustSpend(t, "the link of "+linked, apply("linked", linkEvent(t, pool, root.Key, "", 2, links...)))
		linkedNumber, recordedRepo := deployLink.Number, links[0].Repo
		read := linkRead(root.Key, recordedRepo, linkedNumber, record.PullRequestOpen, "fix/deploy")
		read.HeadSHA = linkedHeadSHA
		mustSpend(t, "the read of "+linked, apply("read", read))
		cleanMergeState(t, pool, recordedRepo, linkedNumber)
		approveOwn := reviewerReview("sjawhar/legion", 42, headOne, "approved", 1)
		approveOwn.Submitted = submittedAt(reviewClaim, headOne, entry)
		approveLinked := reviewerReview(recordedRepo, linkedNumber, linkedHeadSHA, "approved", 2)
		approveLinked.Submitted = submittedAt(reviewClaim, linkedHeadSHA, entry)
		mustSpend(t, "approve own", apply("approve-own", approveOwn))
		mustSpend(t, "approve linked", apply("approve-linked", approveLinked))
		stillOpen(t, pool, root.Key, phase.Reviewing, "both approvals before the handoff")
		if row := reviewerRow(t, pool); row.ReviewedHead != headOne {
			t.Fatalf("the reviewer entry %d records %q, want the reviewed head %s", entry, row.ReviewedHead, headOne)
		}
		if renamed {
			records := record.NewStore()
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return records.MovePullRequest(t.Context(), tx, recordedRepo, linkedNumber, linkedRepo)
			})
			if set := pullRequestSetOf(t, pool, root.Key); len(set) != 1 || set[0] != ownPR {
				t.Fatalf("the SQL pull request set is %v, want only %s before alias resolution", set, ownPR)
			}
			var resolved *record.PullRequest
			seedRecord(t, pool, func(tx pgx.Tx) error {
				holds, err := setHolds(t.Context(), records, engine.cfg.RepositoryRenames, tx, root.Key)
				if err != nil {
					return err
				}
				for _, held := range holds {
					if held.link.Repo == recordedRepo && held.link.Number == linkedNumber {
						resolved = held.row
						break
					}
				}
				return nil
			})
			if resolved == nil || resolved.Issue != root.Key || resolved.Repo != linkedRepo ||
				resolved.Branch != "fix/deploy" || resolved.State != record.PullRequestOpen || resolved.HeadSHA != linkedHeadSHA ||
				resolved.ReviewDecision == nil || resolved.ReviewDecision.Head != linkedHeadSHA || resolved.ReviewDecision.State != "approved" {
				t.Fatalf("the link under %s resolves to %+v, want %s open on fix/deploy with its approval at %s",
					recordedRepo, resolved, linked, linkedHeadSHA)
			}
		}
		handoff := reviewerCompletesAt(headOne)
		handoff.Entry = entry
		mustSpend(t, "the reviewer's report", apply("reviewer-handoff", handoff))
		stillOpen(t, pool, root.Key, phase.Accepting, "both approvals and the reviewer's handoff")
		acceptance := ownerSteps(t, pool, root.Key)
		if len(acceptance) != 1 || acceptance[0].Phase != phase.Accepting || acceptance[0].OwnerStep == nil {
			t.Fatalf("the move into accepting queued %+v, want one owner-step for the architect's acceptance", acceptance)
		}
		reason := acceptance[0].Reason
		if !renamed {
			namesBoth(t, "architect's acceptance notice", reason)
		}
		if !namesInOrder(reason, ownPR, headOne, linked, linkedHeadSHA) {
			t.Fatalf("the architect's acceptance notice = %q, want it to name %s at %s, then %s at %s: each open pull request of the issue at its head",
				reason, ownPR, headOne, linked, linkedHeadSHA)
		}
		if strings.Count(reason, ownPR+" at "+headOne) != 1 || strings.Count(reason, linked+" at "+linkedHeadSHA) != 1 {
			t.Fatalf("the architect's acceptance notice lists a pull request more than once or without its exact head: %q", reason)
		}
	}
	t.Run("the architect's acceptance", func(t *testing.T) { checkAcceptance(t, false) })
	t.Run("the architect's acceptance with a renamed link", func(t *testing.T) { checkAcceptance(t, true) })

	t.Run("retro after close", func(t *testing.T) {
		t.Parallel()
		pool, engine, root := seed(t, phase.Retro)
		var taskText string
		seedRecord(t, pool, func(tx pgx.Tx) error {
			s, err := engine.mergingScope(t.Context(), tx, root)
			if err != nil {
				return err
			}
			at, err := engine.standingPart(t.Context(), tx, s, nil, taskPull{})
			if err != nil {
				return err
			}
			taskText = retroAfterCloseTask(root, at, "notifications.role.legion-legion-legion-208-architect")
			return nil
		})
		namesBoth(t, "retro after close", taskText)
	})
}

const (
	reviewLinkedHead     = "6990699069906990699069906990699069906990"
	reviewLinkedHeadNext = "6991699169916991699169916991699169916991"
)

func reviewingWithLink(t *testing.T) (*pgxpool.Pool, *Engine, func(string, intake.Fact) intake.Result, record.Issue) {
	t.Helper()
	pool, engine := migratedPool(t), noCheckEngine()
	root := stepRoot(t, pool, phase.Reviewing)
	seedAt(t, pool, root, phase.Reviewing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
		Branch: claim.IssueBranch(root.Key), HeadSHA: headOne, Failing: []string{}})
	seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: "implement-claim"})
	apply := applyFacts(t, pool, engine)
	mustSpend(t, "the link of "+linkedPR, apply("linked", linkEvent(t, pool, root.Key, "", 2, deployLink)))
	read := linkRead(root.Key, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "fix/deploy")
	read.HeadSHA = reviewLinkedHead
	mustSpend(t, "the read of "+linkedPR, apply("read", read))
	cleanMergeState(t, pool, deployLink.Repo, deployLink.Number)
	return pool, engine, apply, root
}

func decisionOf(t *testing.T, pool *pgxpool.Pool, repo string, number int, state, head, after string) {
	t.Helper()
	pr := storedPullRequest(t, pool, repo, number)
	switch {
	case pr == nil:
		t.Fatalf("after %s the record holds no %s#%d", after, repo, number)
	case state == "" && pr.ReviewDecision != nil && pr.ReviewDecision.State != "":
		t.Fatalf("after %s %s#%d holds the decision %+v, want none", after, repo, number, *pr.ReviewDecision)
	case state != "" && (pr.ReviewDecision == nil || pr.ReviewDecision.State != state || pr.ReviewDecision.Head != head):
		t.Fatalf("after %s %s#%d holds the decision %+v, want %s at %s", after, repo, number, pr.ReviewDecision, state, head)
	}
}

func TestLinkedReviewApprovalCarriesIntoTheMergerTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		clean, reopen bool
	}{
		{name: "clean base merge", clean: true},
		{name: "clean base merge after reopening", clean: true, reopen: true},
		{name: "author commit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, apply, root := reviewingWithLink(t)
			repo, number := deployLink.Repo, deployLink.Number
			mustSpend(t, "approve linked", apply("approve-linked", reviewerReview(repo, number, reviewLinkedHead, "approved", 1)))
			mustSpend(t, "push linked", apply("push-linked", intake.Push{
				Repo: repo, Branch: "fix/deploy", Before: reviewLinkedHead, After: reviewLinkedHeadNext,
			}))
			mustSpend(t, "synchronize linked", apply("sync-linked", intake.PullRequestSynchronized{
				Repo: repo, Number: number, Branch: "fix/deploy", Base: "main",
				Before: reviewLinkedHead, HeadSHA: reviewLinkedHeadNext, UpdatedAt: linkedAt.Add(time.Hour),
			}))
			if tc.reopen {
				before := storedPullRequest(t, pool, repo, number).ForwardRead
				if before == nil || !forwardReadOwed(t, pool, before.ForwardMergeRead) {
					t.Fatal("the linked synchronization did not queue a read")
				}
				mustSpend(t, "close linked", apply("close-linked", intake.PullRequestClosed{
					Repo: repo, Number: number, HeadSHA: reviewLinkedHeadNext, UpdatedAt: linkedAt.Add(2 * time.Hour),
				}))
				mustSpend(t, "reopen linked", apply("reopen-linked", intake.PullRequestOpened{
					Repo: repo, Number: number, Branch: "fix/deploy", Base: "main", HeadSHA: reviewLinkedHeadNext,
					Reopened: true, UpdatedAt: linkedAt.Add(3 * time.Hour),
				}))
				decisionOf(t, pool, repo, number, "approved", reviewLinkedHead, "the linked pull request reopened")
				after := storedPullRequest(t, pool, repo, number).ForwardRead
				if after == nil || after.ID == before.ID || !forwardReadOwed(t, pool, after.ForwardMergeRead) ||
					forwardReadOwed(t, pool, before.ForwardMergeRead) {
					t.Fatalf("reopened read = %+v, want a new owed observation replacing %s", after, before.ID)
				}
			}
			mustSpend(t, "approve own", apply("approve-own", reviewerReview("sjawhar/legion", 42, headOne, "approved", 2)))
			mustSpend(t, "the reviewer's report", apply("reviewer-handoff", reviewerCompletesAt(headOne)))
			mustSpend(t, "read linked head", apply("read-linked-head", intake.PullRequestMergeability{
				Repo: repo, Number: number, HeadSHA: reviewLinkedHeadNext, Base: "main",
				Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean,
			}))
			stillOpen(t, pool, root.Key, phase.Reviewing, "the pending forward read of the linked pull request")
			pr := storedPullRequest(t, pool, repo, number)
			if pr.ForwardRead == nil || pr.ForwardRead.From != reviewLinkedHead || !forwardReadOwed(t, pool, pr.ForwardRead.ForwardMergeRead) {
				t.Fatalf("linked forward read = %+v; want an owed observation from the linked approval", pr.ForwardRead)
			}
			mustSpend(t, "record the linked forward read", apply("forward-read", intake.ForwardMergeComputed{
				Issue: root.Key, Read: pr.ForwardRead.ForwardMergeRead,
				Answer: dispatch.ForwardMergeAnswer{Read: true, Base: headEarlier, From: reviewLinkedHead, To: reviewLinkedHeadNext,
					ForwardMergeOnly: tc.clean, ConflictMerges: []string{}, BaseMergesOnly: new(tc.clean)},
			}))
			if !tc.clean {
				stillOpen(t, pool, root.Key, phase.Reviewing, "the linked author commit")
				decisionOf(t, pool, repo, number, "", "", "the linked author commit")
				return
			}
			stillOpen(t, pool, root.Key, phase.Accepting, "the clean linked base merge")
			decisionOf(t, pool, repo, number, "approved", reviewLinkedHead, "the clean linked base merge")
			mustSpend(t, "sign-off", apply("sign-off", rootsSignOff(t, pool, engine, root.Key)))
			mustSpend(t, "retro completes", complete(t, pool, engine, "retro-done", intake.HandoffComplete{Generation: 1, Issue: root.Key,
				Role: claim.RoleImplementer, Claim: claim.Token(treeRoleToken(t, root.Key, claim.RoleImplementer)), Summary: "retro done", Commit: headOne}))
			merger := lastStart(t, pool, root.Key, claim.RoleMerger)
			if !strings.Contains(merger, linkedPR+" (linked on the issue; an approval stands at its head, so merge it too)") {
				t.Fatalf("the merger's task after a clean linked base merge = %q; want the linked pull request included", merger)
			}
		})
	}
}

func TestEachOpenPullRequestIsReviewedAndMerged(t *testing.T) {
	t.Parallel()
	approveOwn := reviewerReview("sjawhar/legion", 42, headOne, "approved", 1)
	approveLinked := reviewerReview(deployLink.Repo, deployLink.Number, reviewLinkedHead, "approved", 2)

	for _, order := range [][]intake.PullRequestReview{{approveOwn, approveLinked}, {approveLinked, approveOwn}} {
		first, second := order[0], order[1]
		t.Run("each head has its own decision, approved first "+prName(first.Repo, first.Number), func(t *testing.T) {
			t.Parallel()
			pool, _, apply, root := reviewingWithLink(t)
			mustSpend(t, "the first approval", apply("first", first))
			stillOpen(t, pool, root.Key, phase.Reviewing, "the first approval")
			if first.Repo == deployLink.Repo {
				decisionOf(t, pool, deployLink.Repo, deployLink.Number, "approved", reviewLinkedHead, "the approval of "+linkedPR)
				if d := phaseRowOf(t, pool, claim.RoleReviewer).Decision; d != nil && d.State != "" {
					t.Fatalf("after the approval of %s the round's decision of %s = %+v, want none", linkedPR, ownPR, *d)
				}
			} else {
				decisionOf(t, pool, deployLink.Repo, deployLink.Number, "", "", "the approval of "+ownPR)
			}
			mustSpend(t, "the second approval", apply("second", second))
			mustSpend(t, "the reviewer's report", apply("reviewer-handoff", reviewerCompletesAt(headOne)))
			stillOpen(t, pool, root.Key, phase.Accepting, "both approvals")
			decisionOf(t, pool, deployLink.Repo, deployLink.Number, "approved", reviewLinkedHead, "both approvals")
			if d := reviewerRow(t, pool).Decision; d == nil || d.State != "approved" || d.Head != headOne {
				t.Fatalf("after both approvals the round's decision of %s = %+v, want approved at %s", ownPR, d, headOne)
			}
		})
	}

	t.Run("a request for changes on one rejects the round", func(t *testing.T) {
		t.Parallel()
		pool, _, apply, root := reviewingWithLink(t)
		mustSpend(t, "the approval of "+ownPR, apply("approve-own", approveOwn))
		mustSpend(t, "the request for changes on "+linkedPR, apply("changes-linked",
			reviewerReview(deployLink.Repo, deployLink.Number, reviewLinkedHead, "changes_requested", 3)))
		stillOpen(t, pool, root.Key, phase.Implementing, "changes requested on "+linkedPR)
	})

	for _, moved := range []struct {
		name string
		fact intake.Fact
	}{
		{"its head's synchronize", intake.PullRequestSynchronized{Repo: deployLink.Repo, Number: deployLink.Number, Branch: "fix/deploy",
			Before: reviewLinkedHead, HeadSHA: reviewLinkedHeadNext, Sender: "a-writer", UpdatedAt: linkedAt.Add(time.Hour)}},
		{"a push to its branch", intake.Push{Repo: deployLink.Repo, Branch: "fix/deploy", Before: reviewLinkedHead, After: reviewLinkedHeadNext,
			Pusher: "a-writer", Sender: "a-writer"}},
	} {
		t.Run("a changed linked head cannot use its old approval before the read, by "+moved.name, func(t *testing.T) {
			t.Parallel()
			pool, _, apply, root := reviewingWithLink(t)
			mustSpend(t, "the approval of "+linkedPR, apply("approve-linked", approveLinked))
			mustSpend(t, moved.name, apply("moved", moved.fact))
			mustSpend(t, "the approval of "+ownPR, apply("approve-own", approveOwn))
			stillOpen(t, pool, root.Key, phase.Reviewing, "approval of own after push to linked")
		})
	}

	t.Run("a head two pull requests share is one review of each", func(t *testing.T) {
		t.Parallel()
		pool, _, apply, root := reviewingWithLink(t)
		shared := intake.PullRequestLink{Repo: "sjawhar/legion", Number: 43}
		mustSpend(t, "the link of #43", apply("link-43", linkEvent(t, pool, root.Key, "", 3, deployLink, shared)))
		read := linkRead(root.Key, shared.Repo, shared.Number, record.PullRequestOpen, "legion/LEGION-208")
		read.HeadSHA, read.Base = headOne, "legion/LEGION-208-ci-base"
		mustSpend(t, "the read of #43", apply("read-43", read))
		cleanMergeState(t, pool, shared.Repo, shared.Number)
		mustSpend(t, "the approval of "+linkedPR, apply("approve-linked", approveLinked))
		mustSpend(t, "the approval of head on "+ownPR, apply("approve-own", approveOwn))
		decisionOf(t, pool, shared.Repo, shared.Number, "approved", headOne, "the approval of head on "+ownPR)
		mustSpend(t, "the reviewer's report", apply("reviewer-handoff", reviewerCompletesAt(headOne)))
		stillOpen(t, pool, root.Key, phase.Accepting, "both approvals with shared head")
	})

	t.Run("the merger is asked to merge each pull request whose approval stands", func(t *testing.T) {
		t.Parallel()
		pool, engine, apply, root := reviewingWithLink(t)
		mustSpend(t, "the approval of "+ownPR, apply("approve-own", approveOwn))
		mustSpend(t, "the approval of "+linkedPR, apply("approve-linked", approveLinked))
		mustSpend(t, "the reviewer's report", apply("reviewer-handoff", reviewerCompletesAt(headOne)))
		mustSpend(t, "sign-off", apply("sign-off", intake.SignOff{Issue: root.Key, Generation: 1,
			By: claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect)), Entry: record.StepEntry{Place: placeOf("step", 5), Starts: 1}}))
		mustSpend(t, "retro completes", complete(t, pool, engine, "retro-done", intake.HandoffComplete{Generation: 1, Issue: root.Key,
			Role: claim.RoleImplementer, Claim: claim.Token(treeRoleToken(t, root.Key, claim.RoleImplementer)), Summary: "retro done", Commit: headOne}))
		merger := lastStart(t, pool, root.Key, claim.RoleMerger)
		namesBoth(t, "started merger", merger)
		if want := linkedPR + " (linked on the issue; an approval stands at its head, so merge it too)"; !strings.Contains(merger, want) {
			t.Fatalf("the merger's task = %q, want it to hold %q", merger, want)
		}

		late := intake.PullRequestLink{Repo: deployLink.Repo, Number: 7001}
		mustSpend(t, "the link of acme/deploy#7001", apply("link-7001", linkEvent(t, pool, root.Key, "", 3, deployLink, late)))
		mustSpend(t, "the read of acme/deploy#7001", apply("read-7001", linkRead(root.Key, late.Repo, late.Number, record.PullRequestOpen, "fix/late")))
		resumed := resumeOf(t, pool, engine, root.Key)
		if want := "acme/deploy#7001 (linked on the issue; no approval stands at its head, so do not merge it)"; !strings.Contains(resumed, want) {
			t.Fatalf("the merger's task after the late link = %q, want it to hold %q", resumed, want)
		}
	})

	t.Run("a refused review is kept on a linked pull request and on no unlinked one", func(t *testing.T) {
		t.Parallel()
		pool, _, apply, root := reviewingWithLink(t)
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 43,
			Branch: "legion/LEGION-208", Base: "legion/LEGION-208-ci-base", HeadSHA: "head-43", Failing: []string{}})
		refused := func(repo string, number int, head string, id int64) intake.PullRequestReview {
			return intake.PullRequestReview{Repo: repo, Number: number, ID: id, State: "approved", CommitID: head, Author: testReviewApp,
				Body: "ship it", Submitted: reviewerSubmitted(headTwo), SubmittedAt: time.Date(2026, 11, 17, 9, int(id), 0, 0, time.UTC)}
		}
		mustSpend(t, "the refused review of sjawhar/legion#43", apply("refused-43", refused("sjawhar/legion", 43, "head-43", 5)))
		if pr := storedPullRequest(t, pool, "sjawhar/legion", 43); pr == nil || pr.ReviewDecision != nil {
			t.Fatalf("after the refused review of sjawhar/legion#43, which the issue does not link, it is %+v, want no decision: no round judges it", pr)
		}
		mustSpend(t, "the refused review of "+linkedPR, apply("refused-linked", refused(deployLink.Repo, deployLink.Number, reviewLinkedHead, 6)))
		if pr := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number); pr == nil || pr.ReviewDecision == nil || pr.ReviewDecision.State != "" ||
			!strings.Contains(pr.ReviewDecision.Refused, "it was submitted at "+headTwo) {
			t.Fatalf("after the refused review of %s it is %+v, want no decision and the refusal kept for the stuck notice", linkedPR, pr)
		}
	})

	t.Run("a settlement of the linked pull request tells the worker", func(t *testing.T) {
		t.Parallel()
		rig := newWakeRig(t)
		linkDeploy(t, rig.pool, rig.apply, "LEGION-208", "", 2, "fix/deploy")
		rig.apply("settled-6990", intake.PullRequestChecks{Repo: deployLink.Repo, Number: deployLink.Number, HeadSHA: "head-6990", Generation: 1,
			Snapshot: "head-6990-snapshot", CheckRuns: []record.AttemptRun{{Name: "build", ID: 1}}, Failing: []string{"build"}})
		implementer := string(wakeToken(t, claim.RoleImplementer))
		var told []string
		for _, message := range roleMessagesOf(t, rig.pool, "LEGION-208") {
			if message.Role == implementer {
				told = append(told, message.Body)
			}
		}
		if len(told) != 1 || !strings.Contains(told[0], "head-6990") || !strings.Contains(told[0], `"build" failed`) {
			t.Fatalf("the implementer is told %q, want one message naming head-6990 and build failed", told)
		}
	})
}

func TestSameHeadReviewUsesOriginRoundMembership(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		own       bool
		draft     bool
		state     string
		wantOwn   string
		wantPhase phase.Phase
	}{
		{"excluded linked draft requests changes", false, true, "changes_requested", "", phase.Reviewing},
		{"excluded linked draft approves", false, true, "approved", "", phase.Reviewing},
		{"included ready link", false, false, "changes_requested", "changes_requested", phase.Implementing},
		{"task own linked draft", true, true, "changes_requested", "changes_requested", phase.Implementing},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, _, apply, root := reviewingWithLink(t)
			seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, Claim: reviewClaim})
			sharedAt := linkedAt.Add(time.Minute)
			mustSpend(t, "the linked pull request reaches the shared head", apply("shared-head", intake.PullRequestSynchronized{
				Repo: deployLink.Repo, Number: deployLink.Number, Branch: "fix/deploy", Before: reviewLinkedHead,
				HeadSHA: headOne, UpdatedAt: sharedAt}))
			review := reviewerReview(deployLink.Repo, deployLink.Number, headOne, row.state, 3)
			if row.own {
				mustSpend(t, "the task's own pull request is also linked", apply("own-also-linked",
					linkEvent(t, pool, root.Key, "", 3, deployLink, intake.PullRequestLink{Repo: root.Repo, Number: 42})))
				review.Repo, review.Number = root.Repo, 42
			}
			review.SubmittedAt = sharedAt.Add(time.Minute)
			if row.draft {
				mustSpend(t, "the origin becomes draft after the review was submitted", apply("origin-draft", intake.PullRequestDraft{
					Repo: review.Repo, Number: review.Number, HeadSHA: headOne, Draft: true,
					UpdatedAt: review.SubmittedAt.Add(time.Minute)}))
			}
			origin := storedPullRequest(t, pool, review.Repo, review.Number)
			if origin == nil || origin.HeadSHA != headOne || origin.Draft != row.draft {
				t.Fatalf("before the delayed review the origin is %+v, want head %s and draft %t", origin, headOne, row.draft)
			}
			if row.own && !origin.Linked {
				t.Fatal("the task's own draft is not linked")
			}
			stillOpen(t, pool, root.Key, phase.Reviewing, "before the delayed review")
			if d := reviewerRow(t, pool).Decision; d != nil {
				t.Fatalf("before the delayed review the own decision is %+v, want none", d)
			}

			mustSpend(t, "the delayed review", apply("delayed-review", review))
			decisionOf(t, pool, deployLink.Repo, deployLink.Number, row.state, headOne, "the delayed review")
			d := reviewerRow(t, pool).Decision
			if row.wantOwn == "" {
				if d != nil {
					t.Errorf("the excluded draft changed the own decision to %+v, want none", d)
				}
			} else if d == nil || d.State != row.wantOwn || d.Head != headOne {
				t.Errorf("after the delayed review the own decision is %+v, want %s at %s", d, row.wantOwn, headOne)
			}
			stillOpen(t, pool, root.Key, row.wantPhase, "the delayed review")
		})
	}
}

func TestEachMergeOpensItsOwnProductionCheck(t *testing.T) {
	t.Parallel()
	ownMerge := intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-a", HeadSHA: "head"}
	for _, linkedFirst := range []bool{true, false} {
		name := "the linked merge after the task's own, so the linked one is the snapshot"
		if linkedFirst {
			name = "the task's own merge after the linked one, so the own is the snapshot"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			clock := &checkClock{now: stepClock}
			engine.cfg.Clock, engine.cfg.ProductionCheckRole, engine.cfg.ProductionCheckBound = clock.Now, claim.RoleTester, checkBound
			root := stepRoot(t, pool, phase.Merging)
			seedAt(t, pool, root, phase.Merging)
			apply := applyFacts(t, pool, engine)
			linkDeploy(t, pool, apply, root.Key, "", 2, "fix/deploy")

			type step struct {
				id    string
				fact  intake.PullRequestMerged
				names string
				other string
			}
			ownStep := step{"merged-42", ownMerge, ownPR + ", merge commit merge-a", linkedPR}
			linkedStep := step{"merged-6990", deployMerged, linkedPR + ", merge commit merge-6990", ownPR}
			steps := []step{ownStep, linkedStep}
			if linkedFirst {
				steps = []step{linkedStep, ownStep}
			}

			for i := range steps {
				if i > 0 {
					clock.now = clock.now.Add(time.Minute)
				}
				steps[i].fact.MergedAt = clock.now
				s := steps[i]
				mustSpend(t, s.id, apply(s.id, s.fact))
				if i == 0 {
					stillOpen(t, pool, root.Key, phase.Merging, s.id+" with "+s.other+" open")
					if check, all := productionCheck(t, pool, root.Key), lookStarts(t, pool, root.Key); check != nil || len(all) > 0 {
						t.Fatalf("after %s, which leaves %s in merging, its check = %+v and %d look start(s) are queued, want none while it runs",
							s.id, root.Key, check, len(all))
					}
				}
			}
			last := steps[len(steps)-1]
			closedDone(t, pool, root.Key, last.id+", the second merge")
			if got := storedIssue(t, pool, root.Key).Merge; got.Repo != last.fact.Repo || got.Number != last.fact.Number || got.SHA != last.fact.MergeSHA {
				t.Fatalf("premise: after %s the merge snapshot of %s = %+v, want %s#%d at %s, made last", last.id, root.Key, got, last.fact.Repo,
					last.fact.Number, last.fact.MergeSHA)
			}
			readTheChecks(t, pool, apply, root.Key)

			merges := make([]record.Merge, 0, len(steps))
			for _, s := range steps {
				merges = append(merges, record.Merge{Repo: s.fact.Repo, Number: s.fact.Number, SHA: s.fact.MergeSHA})
			}
			checks := checkOfEachMerge(t, pool, root.Key, "the read of the checks after both merges", merges...)
			done := storedIssue(t, pool, root.Key)
			all := lookStarts(t, pool, root.Key)
			for at, s := range steps {
				check := checks[at]
				if !check.Open() || check.Generation != done.Generation {
					t.Fatalf("after both merges the check of %s = %+v, want it open at generation %d: no later check replaces it", s.id, check, done.Generation)
				}
				var runs []record.SuperviseRequest
				for _, start := range all {
					if record.LookHolds(&done, &check, start.Role, supervise.CheckLook{Look: start.CheckLook, OpenedAt: start.CheckOpenedAt}, start.LookID) {
						runs = append(runs, start)
					}
				}
				if len(runs) != 1 || runs[0].Role != claim.RoleTester {
					t.Fatalf("after both merges the look starts the outbox runs for the check of %s = %+v of %d queued, want one for tester", s.id, runs, len(all))
				}
				if want := "Repository " + s.fact.Repo + ", pull request " + s.names + "."; !strings.Contains(runs[0].Task, want) || strings.Contains(runs[0].Task, s.other) {
					t.Fatalf("the look task of the check of %s = %q, want %q and not %q", s.id, runs[0].Task, want, s.other)
				}
			}
		})
	}

	t.Run("the first read of a link whose pull request merged before it tells the architect once and opens no check while the issue runs", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		clock := &checkClock{now: stepClock}
		engine.cfg.Clock, engine.cfg.ProductionCheckRole, engine.cfg.ProductionCheckBound = clock.Now, claim.RoleTester, checkBound
		root := stepRoot(t, pool, phase.Merging)
		seedAt(t, pool, root, phase.Merging)
		apply := applyFacts(t, pool, engine)
		mustSpend(t, "the link of "+linkedPR, apply("linked-6990", linkEvent(t, pool, root.Key, "", 2, deployLink)))
		mustSpend(t, "the first read of "+linkedPR+", merged", apply("read-6990",
			linkRead(root.Key, deployLink.Repo, deployLink.Number, record.PullRequestMerged, "fix/deploy")))
		noCheckOneNotice := func(after string) {
			t.Helper()
			if check := productionCheck(t, pool, root.Key); check != nil {
				t.Fatalf("the check of %s after %s = %+v, want none while %s runs", root.Key, after, check, root.Key)
			}
			if told := noticesOf(t, pool, root.Key, "pr-merged"); len(told) != 1 || !strings.Contains(told[0].Reason, linkedPR) {
				t.Fatalf("after %s the architect of %s holds %+v, want one pr-merged that names %s", after, root.Key, told, linkedPR)
			}
		}
		noCheckOneNotice("the first read of the link")
		clock.now = clock.now.Add(time.Minute)
		mustSpend(t, "a repeat merge event after the read", apply("merged-6990", deployMerged))
		noCheckOneNotice("the merge event after the read")
		stillOpen(t, pool, root.Key, phase.Merging, "the merge of "+linkedPR+" with "+ownPR+" open")
	})

	t.Run("a person's done on the root after both merges opens the check of each", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		clock := &checkClock{now: stepClock}
		engine.cfg.Clock, engine.cfg.ProductionCheckRole, engine.cfg.ProductionCheckBound = clock.Now, claim.RoleTester, checkBound
		root := stepRoot(t, pool, phase.Merging)
		seedAt(t, pool, root, phase.Merging)
		apply := applyFacts(t, pool, engine)
		linkDeploy(t, pool, apply, root.Key, "", 2, "fix/deploy")
		own, linked := ownMerge, deployMerged
		own.MergedAt = clock.now
		mustSpend(t, "merged-42", apply("merged-42", own))
		clock.now = clock.now.Add(time.Minute)
		linked.MergedAt = clock.now
		mustSpend(t, "merged-6990", apply("merged-6990", linked))
		closedDone(t, pool, root.Key, "merged-6990, the second merge")
		if check := productionCheck(t, pool, root.Key); check != nil {
			t.Fatalf("premise: before the person's done the check of %s = %+v, want none: nothing read its checks", root.Key, check)
		}

		done := linksOf(root.Key, 3, record.DoneStatus, deployLink)
		done.Type = "issue.closed"
		mustSpend(t, "a person's done on "+root.Key, apply("done-"+root.Key, done))
		if got := storedIssue(t, pool, root.Key); got.Phase != phase.Done {
			t.Fatalf("premise: after a person's done %s stands in %s at %s, want done", root.Key, got.Phase, got.Status)
		}
		after := "a person's done on " + root.Key + " after both merges"
		checks := checkOfEachMerge(t, pool, root.Key, after,
			record.Merge{Repo: own.Repo, Number: own.Number, SHA: own.MergeSHA},
			record.Merge{Repo: linked.Repo, Number: linked.Number, SHA: linked.MergeSHA})
		for _, check := range checks {
			if !check.Open() {
				t.Fatalf("after %s the check of %s#%d = %+v, want it open", after, check.Repo, check.Number, check)
			}
		}
	})
}

func TestEveryGitHubDraftObservationUpdatesTheLinkedRow(t *testing.T) {
	t.Parallel()
	at := linkedAt.Add(time.Minute)
	for _, source := range []string{"opened", "synchronize", "unchanged link read"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			pool, _, apply, root := reviewingWithLink(t)
			number, head := deployLink.Number, reviewLinkedHead
			var fact intake.Fact
			switch source {
			case "opened":
				number, head = 7001, reviewLinkedHeadNext
				mustSpend(t, "a new link", apply("new-link", linkEvent(t, pool, root.Key, "", 3, deployLink,
					intake.PullRequestLink{Repo: deployLink.Repo, Number: number})))
				fact = intake.PullRequestOpened{Repo: deployLink.Repo, Number: number, Branch: "fix/later", HeadSHA: head,
					Base: "main", Draft: new(true), UpdatedAt: at}
			case "synchronize":
				fact = intake.PullRequestSynchronized{Repo: deployLink.Repo, Number: number, Branch: "fix/deploy",
					HeadSHA: head, Draft: new(true), UpdatedAt: at}
			case "unchanged link read":
				read := linkRead(root.Key, deployLink.Repo, number, record.PullRequestOpen, "fix/deploy")
				read.HeadSHA, read.Draft, read.UpdatedAt = head, true, at
				fact = read
			}
			mustSpend(t, source, apply("draft-observed", fact))
			mustSpend(t, "an older ready observation", apply("older-ready", intake.PullRequestDraft{Repo: deployLink.Repo, Number: number,
				HeadSHA: head, UpdatedAt: linkedAt}))
			if source == "synchronize" {
				mustSpend(t, "a listener with no draft field", apply("unknown-draft", intake.PullRequestSynchronized{Repo: deployLink.Repo,
					Number: number, Branch: "fix/deploy", HeadSHA: head, UpdatedAt: at.Add(time.Minute)}))
			}
			pr := storedPullRequest(t, pool, deployLink.Repo, number)
			if pr == nil || !pr.Draft || !pr.DraftAt.Equal(at) {
				t.Fatalf("after %s the linked row is %+v, want draft at %s despite the older ready and absent flag", source, pr, at)
			}
		})
	}
}
