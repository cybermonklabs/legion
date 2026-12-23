package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

var deployLink = intake.PullRequestLink{Repo: "acme/deploy", Number: 6990}

const linkedPR = "acme/deploy#6990"

func noCheckEngine() *Engine {
	engine := returnEngine()
	engine.cfg.ProductionCheckRole = ""
	return engine
}

func ownMergedFact() intake.PullRequestMerged {
	return intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42", HeadSHA: "head"}
}

func linkEvent(t *testing.T, pool *pgxpool.Pool, key, parent string, seq int64, links ...intake.PullRequestLink) intake.DispatchIssue {
	t.Helper()
	status := storedIssue(t, pool, key).Status
	if parent == "" {
		return linksOf(key, seq, status, links...)
	}
	return intake.DispatchIssue{Key: key, Parent: parent, ResolvedRepo: "sjawhar/legion", Seq: seq, Type: "issue.updated",
		Status: status, Title: key, Rank: "V", Links: append([]intake.PullRequestLink{}, links...), LinksKnown: true}
}

func linkDeploy(t *testing.T, pool *pgxpool.Pool, apply func(string, intake.Fact) intake.Result, key, parent string, seq int64, branch string) {
	t.Helper()
	mustSpend(t, "the link of "+linkedPR, apply(fmt.Sprintf("linked-%s-%d", key, seq), linkEvent(t, pool, key, parent, seq, deployLink)))
	mustSpend(t, "the read of "+linkedPR, apply(fmt.Sprintf("read-%s-%d", key, seq), linkRead(key, deployLink.Repo, deployLink.Number,
		record.PullRequestOpen, branch)))
	if pr := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number); pr == nil || !pr.Linked || pr.State != record.PullRequestOpen || pr.Issue != key {
		t.Fatalf("premise: %s is %+v, want it open and linked by %s", linkedPR, pr, key)
	}
}

var (
	deployMerged = intake.PullRequestMerged{Repo: deployLink.Repo, Number: deployLink.Number, MergeSHA: "merge-6990", HeadSHA: "head-6990"}
	deployClosed = intake.PullRequestClosed{Repo: deployLink.Repo, Number: deployLink.Number, HeadSHA: "head-6990", UpdatedAt: linkedAt.Add(time.Minute)}
)

func stillOpen(t *testing.T, pool *pgxpool.Pool, key string, want phase.Phase, after string) {
	t.Helper()
	got := storedIssue(t, pool, key)
	if got.Phase != want || got.Status == "done" {
		t.Fatalf("after %s %s stands in %s at %s, want %s and not done", after, key, got.Phase, got.Status, want)
	}
	for _, write := range statusWrites(t, pool, key) {
		if write.Status == "done" {
			t.Fatalf("after %s %s's status writes hold done (%+v), want none", after, key, write)
		}
	}
}

// closedDone fails the test unless the merge of key's set moved key to its close after after: since
// dispatch://INFRA-5580 a merge that nothing of the issue's set holds stands the issue in verifying,
// with the status testing, where its close waits for the read of its checks (closeMerged), and
// writes no done; closedAtRead makes that read.
func closedDone(t *testing.T, pool *pgxpool.Pool, key, after string) {
	t.Helper()
	if got := storedIssue(t, pool, key); got.Phase != phase.Verifying || got.Status != "testing" {
		t.Fatalf("after %s %s stands in %s at %s, want verifying at testing: nothing of its set holds its close", after, key, got.Phase, got.Status)
	}
	for _, write := range statusWrites(t, pool, key) {
		if write.Status == "done" {
			t.Fatalf("after %s %s's status writes hold done (%+v), want none before the read of its checks", after, key, write)
		}
	}
}

// readTheChecks applies the outbox's read of key's checks after its newest entry into verifying:
// its Verification document holds no check and Dispatch lists no child, so the read decides
// nothing but what else the close waits for, and opens the production check where the project
// runs one (openCheckAtRead).
func readTheChecks(t *testing.T, pool *pgxpool.Pool, apply func(string, intake.Fact) intake.Result, key string) {
	t.Helper()
	issue := storedIssue(t, pool, key)
	wait, err := storedWaitOf(issue)
	if err != nil || wait.Entered.IsZero() {
		t.Fatalf("the stored wait of %s = %+v, %v; want an entry into verifying", key, wait, err)
	}
	mustSpend(t, "the read of "+key+"'s checks", apply("close-read-"+key, intake.CloseChecksRead{Issue: key, Generation: issue.Generation,
		ReadAt: wait.Entered.Add(time.Second), Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: key}}}))
}

// closedAtRead fails the test unless key, in verifying, closes done at the read of its checks
// (readTheChecks): nothing else holds its close after after.
func closedAtRead(t *testing.T, pool *pgxpool.Pool, apply func(string, intake.Fact) intake.Result, key, after string) {
	t.Helper()
	closedDone(t, pool, key, after)
	readTheChecks(t, pool, apply, key)
	if got := storedIssue(t, pool, key); got.Phase != phase.Done || got.Status != "done" {
		t.Fatalf("after %s and the read of its checks %s stands in %s at %s, want done", after, key, got.Phase, got.Status)
	}
}

func holdToldOnce(t *testing.T, pool *pgxpool.Pool, key, name, after string) {
	t.Helper()
	holds := noticesOf(t, pool, key, "pr-holds-close")
	if len(holds) != 1 || !strings.Contains(holds[0].Reason, name) || !strings.Contains(holds[0].Reason, "Remove its link") {
		t.Fatalf("after %s the pr-holds-close notices of %s are %+v, want one that names %s and says to remove its link", after, key, holds, name)
	}
}

func mergerKeepsWorking(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		issue, err := engine.store.Issue(t.Context(), tx, key)
		if err != nil || issue == nil {
			t.Fatalf("read %s: %v", key, err)
		}
		finished, err := PhaseFinished(t.Context(), engine.store, engine.RepositoryRenames(), tx, *issue)
		if err != nil {
			return err
		}
		if finished {
			t.Errorf("%s's merging is finished, want not finished while a pull request of its set holds its close", key)
		}
		s, err := engine.mergingScope(t.Context(), tx, *issue)
		if err != nil {
			return err
		}
		agent, err := engine.startAgent(t.Context(), tx, s, phase.Merging)
		if err != nil {
			return err
		}
		if agent == "" {
			t.Errorf("the start of %s's merge names no agent, want its merger while a pull request of its set holds its close", key)
		}
		return nil
	})
}

func sweepInTx(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	if err := store.TransactScoped(t.Context(), testpg.ForProject(pool), "the test's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		ctx = engine.OpenFact(ctx)
		if err := engine.sweepMerged(ctx, tx); err != nil {
			return err
		}
		return engine.SettleFact(ctx, tx)
	}); err != nil {
		t.Fatalf("sweepMerged: %v", err)
	}
}

// An issue with two pull requests closes at the last merge (dispatch://INFRA-5910 D4,
// Verification v16 c-merge rows 1-6).
func TestAnIssueWithTwoPullRequestsClosesAtTheLastMerge(t *testing.T) {
	t.Parallel()
	merging := func(t *testing.T) (*pgxpool.Pool, *Engine, func(string, intake.Fact) intake.Result, record.Issue) {
		t.Helper()
		pool := migratedPool(t)
		engine := noCheckEngine()
		root := stepRoot(t, pool, phase.Merging)
		seedAt(t, pool, root, phase.Merging)
		apply := applyFacts(t, pool, engine)
		linkDeploy(t, pool, apply, root.Key, "", 2, "fix/deploy")
		return pool, engine, apply, root
	}

	t.Run("row 1: the merge handler, the task's merge first", func(t *testing.T) {
		pool, engine, apply, root := merging(t)
		mustSpend(t, "the merge of #42", apply("merged-42", ownMergedFact()))
		stillOpen(t, pool, root.Key, phase.Merging, "the merge of #42")
		holdToldOnce(t, pool, root.Key, linkedPR, "the merge of #42")
		mergerKeepsWorking(t, pool, engine, root.Key)
		mustSpend(t, "the merge of "+linkedPR, apply("merged-6990", deployMerged))
		closedDone(t, pool, root.Key, "the merge of "+linkedPR)
	})

	t.Run("row 1: the merge handler, the linked merge first", func(t *testing.T) {
		pool, _, apply, root := merging(t)
		mustSpend(t, "the merge of "+linkedPR, apply("merged-6990", deployMerged))
		stillOpen(t, pool, root.Key, phase.Merging, "the merge of "+linkedPR)
		if told := noticesOf(t, pool, root.Key, "pr-merged"); len(told) != 1 || !strings.Contains(told[0].Reason, linkedPR) {
			t.Fatalf("after the merge of %s the pr-merged notices are %+v, want one that names it", linkedPR, told)
		}
		mustSpend(t, "the merge of #42", apply("merged-42", ownMergedFact()))
		closedDone(t, pool, root.Key, "the merge of #42")
	})

	t.Run("row 2: the close waits for the issue beneath, as today", func(t *testing.T) {
		pool, _, apply, root := merging(t)
		child := stepChild(t, pool, "LEGION-209", phase.Implementing, nil)
		mustSpend(t, "the merge of "+linkedPR, apply("merged-6990", deployMerged))
		mustSpend(t, "the merge of #42", apply("merged-42", ownMergedFact()))
		stillOpen(t, pool, root.Key, phase.Verifying, "the merge of #42")
		wait, err := storedWaitOf(storedIssue(t, pool, root.Key))
		if err != nil || !slices.ContainsFunc(wait.Beneath, func(held record.WaitIssue) bool { return held.Key == child.Key }) {
			t.Fatalf("after the merge of #42 the stored wait is %+v, %v; want it to hold on %s", wait, err, child.Key)
		}
		mustSpend(t, child.Key+" leaves", apply("child-done", intake.DispatchIssue{Key: child.Key, Parent: root.Key, ResolvedRepo: "sjawhar/legion",
			Seq: 2, Type: "issue.closed", Status: "done", Title: child.Title, Rank: "V"}))
		closedAtRead(t, pool, apply, root.Key, child.Key+"'s leave")
	})

	t.Run("row 3: a linked merge in reviewing ends the review of that pull request alone", func(t *testing.T) {
		pool := migratedPool(t)
		engine := noCheckEngine()
		root := stepRoot(t, pool, phase.Reviewing)
		seedAt(t, pool, root, phase.Reviewing)
		apply := applyFacts(t, pool, engine)
		linkDeploy(t, pool, apply, root.Key, "", 2, "fix/deploy")
		mustSpend(t, "the merge of "+linkedPR, apply("merged-6990", deployMerged))
		stillOpen(t, pool, root.Key, phase.Reviewing, "the merge of "+linkedPR)
		if pr := storedPullRequest(t, pool, "sjawhar/legion", 42); pr == nil || pr.State != record.PullRequestOpen {
			t.Fatalf("after the merge of %s #42 is %+v, want it open", linkedPR, pr)
		}
		if told := noticesOf(t, pool, root.Key, "pr-merged"); len(told) != 1 || !strings.Contains(told[0].Reason, linkedPR) {
			t.Fatalf("after the merge of %s the pr-merged notices are %+v, want one that names it", linkedPR, told)
		}
	})

	t.Run("row 4: the entry into merging on a merged pull request", func(t *testing.T) {
		pool := migratedPool(t)
		engine := noCheckEngine()
		root := stepRoot(t, pool, phase.Retro)
		seedAt(t, pool, root, phase.Retro)
		seedPR(t, pool, record.PullRequest{State: record.PullRequestMerged, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
			Branch: claim.IssueBranch(root.Key), HeadSHA: "head", MergeSHA: "merge-42", Failing: []string{}})
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: wakeTokenOf(t, root.Key, claim.RoleImplementer)})
		apply := applyFacts(t, pool, engine)
		linkDeploy(t, pool, apply, root.Key, "", 2, "fix/deploy")
		mustSpend(t, "retro completes", complete(t, pool, engine, "retro-done", intake.HandoffComplete{Generation: 1, Issue: root.Key,
			Role: claim.RoleImplementer, Claim: wakeTokenOf(t, root.Key, claim.RoleImplementer), Summary: "retro done", Commit: "head"}))
		stillOpen(t, pool, root.Key, phase.Merging, "retro completion")
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleMerger); len(starts) == 0 {
			t.Fatalf("entry into merging started no merger, want one: %s holds the close, and the merger keeps working", linkedPR)
		}
		holdToldOnce(t, pool, root.Key, linkedPR, "entry into merging")
		mustSpend(t, "the merge of "+linkedPR, apply("merged-6990", deployMerged))
		closedDone(t, pool, root.Key, "the merge of "+linkedPR)
	})

	t.Run("row 5: a child's leave", func(t *testing.T) {
		pool, _, apply, root := merging(t)
		child := stepChild(t, pool, "LEGION-209", phase.Implementing, nil)
		mustSpend(t, "the merge of #42", apply("merged-42", ownMergedFact()))
		stillOpen(t, pool, root.Key, phase.Merging, "the merge of #42")
		mustSpend(t, child.Key+" leaves", apply("child-done", intake.DispatchIssue{Key: child.Key, Parent: root.Key, ResolvedRepo: "sjawhar/legion",
			Seq: 2, Type: "issue.closed", Status: "done", Title: child.Title, Rank: "V"}))
		stillOpen(t, pool, root.Key, phase.Merging, child.Key+"'s leave")
		holdToldOnce(t, pool, root.Key, linkedPR, child.Key+"'s leave")
		mustSpend(t, "the merge of "+linkedPR, apply("merged-6990", deployMerged))
		closedDone(t, pool, root.Key, "the merge of "+linkedPR)
	})

	for _, second := range []string{"the handler", "the store as the daemon boots"} {
		t.Run("row 6: the boot's sweep, the linked merge applied by "+second, func(t *testing.T) {
			pool, engine, apply, root := merging(t)
			mustSpend(t, "the merge of #42", apply("merged-42", ownMergedFact()))
			sweepInTx(t, pool, engine)
			stillOpen(t, pool, root.Key, phase.Merging, "the boot's sweep after the merge of #42")
			holdToldOnce(t, pool, root.Key, linkedPR, "the boot's sweep after the merge of #42")
			if second == "the handler" {
				mustSpend(t, "the merge of "+linkedPR, apply("merged-6990", deployMerged))
				closedDone(t, pool, root.Key, "the merge of "+linkedPR)
				return
			}
			if _, err := pool.Exec(t.Context(), "update pull_requests set state = 'merged', merge_sha = 'merge-6990' where repo = $1 and number = $2",
				deployLink.Repo, deployLink.Number); err != nil {
				t.Fatal(err)
			}
			sweepInTx(t, pool, engine)
			closedDone(t, pool, root.Key, "the boot's sweep of the merge of "+linkedPR)
		})
	}

	t.Run("a member of a lingering tree, and the linger's expiry", func(t *testing.T) {
		pool := migratedPool(t)
		engine := noCheckEngine()
		root := stepRoot(t, pool, phase.Implementing)
		child := stepChild(t, pool, "LEGION-209", phase.Merging, nil)
		seedChildPR(t, pool, record.PullRequestOpen)
		apply := applyFacts(t, pool, engine)
		linkDeploy(t, pool, apply, child.Key, root.Key, 2, "fix/deploy")
		mustSpend(t, "the park of the root", apply("root-backlog", intake.DispatchIssue{Key: root.Key, ResolvedRepo: "sjawhar/legion", Seq: 2,
			Type: "issue.updated", Status: "backlog", Title: "root", Rank: "U"}))
		mustSpend(t, "the merge of #43", apply("merged-43", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43", HeadSHA: "head-43"}))
		stillOpen(t, pool, child.Key, phase.Merging, "the merge of #43 in the lingering tree")
		holdToldOnce(t, pool, child.Key, linkedPR, "the merge of #43 in the lingering tree")
		mustSpend(t, "the linger's expiry", apply("linger", intake.LingerExpired{Issue: root.Key, Generation: root.Generation}))
		if got := handoverFences(t, pool); !slices.Contains(got, child.Key) {
			t.Fatalf("the linger's expiry fenced %v for hand-over, want %s: its close is held by %s, so no merge of its tree's ends it", got, child.Key, linkedPR)
		}
	})

	// In a project that checks production, the held merge opens no check while the member is in
	// the workflow (dispatch://INFRA-5910 D6), so the linger's close has no check of it to wait on
	// (checksTheLingerWaitsOn) and hands the member over.
	t.Run("a member of a lingering tree whose held merge opens no check, and the linger's expiry", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		clock := &checkClock{now: stepClock}
		engine.cfg.Clock, engine.cfg.ProductionCheckRole, engine.cfg.ProductionCheckBound = clock.Now, claim.RoleTester, checkBound
		root := stepRoot(t, pool, phase.Implementing)
		child := stepChild(t, pool, "LEGION-209", phase.Merging, nil)
		seedChildPR(t, pool, record.PullRequestOpen)
		apply := applyFacts(t, pool, engine)
		linkDeploy(t, pool, apply, child.Key, root.Key, 2, "fix/deploy")
		mustSpend(t, "the park of the root", apply("root-backlog", intake.DispatchIssue{Key: root.Key, ResolvedRepo: "sjawhar/legion", Seq: 2,
			Type: "issue.updated", Status: "backlog", Title: "root", Rank: "U"}))
		mustSpend(t, "the merge of #43", apply("merged-43", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43", HeadSHA: "head-43"}))
		stillOpen(t, pool, child.Key, phase.Merging, "the merge of #43 in the lingering tree")
		if check := productionCheck(t, pool, child.Key); check != nil {
			t.Fatalf("premise: after the held merge of #43 the check of %s = %+v, want none while %s is in the workflow", child.Key, check, child.Key)
		}
		mustSpend(t, "the linger's expiry", apply("linger", intake.LingerExpired{Issue: root.Key, Generation: root.Generation}))
		if got := handoverFences(t, pool); !slices.Contains(got, child.Key) {
			t.Fatalf("the linger's expiry fenced %v for hand-over, want %s: its close is held by %s, and it has no check to wait on", got, child.Key, linkedPR)
		}
	})

	t.Run("a merge of the task's own pull request the issue links", func(t *testing.T) {
		pool := migratedPool(t)
		engine := noCheckEngine()
		root := stepRoot(t, pool, phase.Merging)
		seedAt(t, pool, root, phase.Merging)
		apply := applyFacts(t, pool, engine)
		mustSpend(t, "the link of #42", apply("linked-42", linkEvent(t, pool, root.Key, "", 2, intake.PullRequestLink{Repo: "sjawhar/legion", Number: 42})))
		if pr := storedPullRequest(t, pool, "sjawhar/legion", 42); pr == nil || !pr.Linked {
			t.Fatalf("premise: #42 is %+v, want linked", pr)
		}
		mustSpend(t, "the merge of #42", apply("merged-42", ownMergedFact()))
		closedDone(t, pool, root.Key, "the merge of #42")
	})
}

// An open linked pull request that holds an issue's close is told to the architect once, with the
// way out (dispatch://INFRA-5910 D4, c-hold).
func TestAnOpenLinkedPullRequestThatHoldsTheCloseIsToldOnce(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := noCheckEngine()
	root := stepRoot(t, pool, phase.Merging)
	seedAt(t, pool, root, phase.Merging)
	apply := applyFacts(t, pool, engine)
	linkDeploy(t, pool, apply, root.Key, "", 2, "fix/deploy")
	mustSpend(t, "the merge of #42", apply("merged-42", ownMergedFact()))
	stillOpen(t, pool, root.Key, phase.Merging, "the merge of #42")
	holdToldOnce(t, pool, root.Key, linkedPR, "the merge of #42")

	apply("merged-42-again", ownMergedFact())
	mustSpend(t, "the same link named again", apply("linked-again", linkEvent(t, pool, root.Key, "", 3, deployLink)))
	sweepInTx(t, pool, engine)
	stillOpen(t, pool, root.Key, phase.Merging, "a second pass and the boot's sweep")
	holdToldOnce(t, pool, root.Key, linkedPR, "a second pass and the boot's sweep")

	mustSpend(t, "the removal of the link", apply("unlinked", linkEvent(t, pool, root.Key, "", 4)))
	closedDone(t, pool, root.Key, "the removal of the link")

	for _, refused := range []struct {
		name, wayOut string
		read         intake.PullRequestLinkReadDone
	}{
		{"unserved", "Remove its link, or install on acme/deploy the App that is missing there.",
			intake.PullRequestLinkReadDone{Repo: deployLink.Repo, Number: deployLink.Number, Unserved: "the implement App is not installed on acme"}},
		{"unreadable", "Remove its link, or make the pull request readable to Legion's Apps.",
			intake.PullRequestLinkReadDone{Repo: deployLink.Repo, Number: deployLink.Number, NotFound: true}},
	} {
		t.Run("a link held "+refused.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			root := stepRoot(t, pool, phase.Merging)
			seedAt(t, pool, root, phase.Merging)
			apply := applyFacts(t, pool, noCheckEngine())
			read := refused.read
			read.Issue = root.Key
			mustSpend(t, "the link of "+linkedPR, apply("linked", linkEvent(t, pool, root.Key, "", 2, deployLink)))
			mustSpend(t, "the read of "+linkedPR, apply("read", read))
			mustSpend(t, "the merge of #42", apply("merged-42", ownMergedFact()))
			stillOpen(t, pool, root.Key, phase.Merging, "the merge of #42")
			holdToldOnce(t, pool, root.Key, linkedPR, "the merge of #42")
			if holds := noticesOf(t, pool, root.Key, "pr-holds-close"); !strings.Contains(holds[0].Reason, refused.wayOut) {
				t.Fatalf("the pr-holds-close of the %s link = %q, want it to say %q", refused.name, holds[0].Reason, refused.wayOut)
			}
			mustSpend(t, "the read again", apply("read-again", read))
			holdToldOnce(t, pool, root.Key, linkedPR, "the read again")
			mustSpend(t, "the removal of the link", apply("unlinked", linkEvent(t, pool, root.Key, "", 3)))
			closedDone(t, pool, root.Key, "the removal of the link")
		})
	}

	t.Run("a link held unreadable whose pull request merged closes the issue at the read that takes the refusal back", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		root := stepRoot(t, pool, phase.Merging)
		seedAt(t, pool, root, phase.Merging)
		apply := applyFacts(t, pool, noCheckEngine())
		merged := linkRead(root.Key, deployLink.Repo, deployLink.Number, record.PullRequestMerged, "fix/deploy")
		mustSpend(t, "the link of "+linkedPR, apply("linked", linkEvent(t, pool, root.Key, "", 2, deployLink)))
		mustSpend(t, "the read of "+linkedPR+", merged", apply("read-merged", merged))
		mustSpend(t, "the read GitHub answers 404", apply("read-404",
			intake.PullRequestLinkReadDone{Issue: root.Key, Repo: deployLink.Repo, Number: deployLink.Number, NotFound: true}))
		mustSpend(t, "the merge of #42", apply("merged-42", ownMergedFact()))
		stillOpen(t, pool, root.Key, phase.Merging, "the merge of #42")
		holdToldOnce(t, pool, root.Key, linkedPR, "the merge of #42")
		mustSpend(t, "the read again, merged", apply("read-merged-again", merged))
		closedDone(t, pool, root.Key, "the read that takes the refusal back")
	})
}

func projectedIssue(t *testing.T, pool *pgxpool.Pool, key string) api.Issue {
	t.Helper()
	var state api.State
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		var err error
		state, err = projection.Project(t.Context(), projection.Inputs{Tx: tx, Store: record.NewStore(), Project: "LEGION", Now: linkedAt})
		return err
	}); err != nil {
		t.Fatalf("project the state: %v", err)
	}
	return state.Issues[key]
}

// A pull request that a correction of the issue's repository left open on the repository the issue
// left is in no view of the state and holds no close.
func TestAPullRequestACorrectionLeftIsInNoViewAndHoldsNoClose(t *testing.T) {
	t.Parallel()
	const leftRepo = "acme/widgets"
	left := fmt.Sprintf("%s#%d", leftRepo, 4251)
	pool := migratedPool(t)
	root := record.Issue{Key: "LEGION-208", Repo: leftRepo, DefaultBranch: "main", GitHubRepo: leftRepo, Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Merging, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	seedAt(t, pool, root, phase.Merging)
	seedTreeLifecycle(t, pool, root.Key)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: leftRepo, Number: 4251,
		Branch: "legion/LEGION-208", HeadSHA: "head-left", Failing: []string{}})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		corrected, err := record.NewStore().CorrectIssueRepository(t.Context(), tx, root.Key, "sjawhar/legion", "main", "sjawhar/legion", linkedAt)
		if err == nil && !corrected {
			err = fmt.Errorf("the record of %s was already on sjawhar/legion", root.Key)
		}
		return err
	})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", HeadSHA: "head", Failing: []string{}})
	if pr := storedPullRequest(t, pool, leftRepo, 4251); pr == nil || pr.State != record.PullRequestOpen || pr.Issue != root.Key {
		t.Fatalf("premise: %s is %+v, want it open and %s's", left, pr, root.Key)
	}

	issue := projectedIssue(t, pool, root.Key)
	if issue.RepoBefore != leftRepo {
		t.Fatalf("premise: the state shows %s corrected from %q, want %s", root.Key, issue.RepoBefore, leftRepo)
	}
	if set := pullRequestSetOf(t, pool, root.Key); !slices.Equal(set, []string{"sjawhar/legion#42"}) {
		t.Errorf("the set of %s is %v, want sjawhar/legion#42 alone: %s is in no set", root.Key, set, left)
	}
	var served []string
	for _, pr := range issue.PullRequests {
		served = append(served, fmt.Sprintf("%s#%d", pr.Repo, pr.Number))
	}
	if !slices.Equal(served, []string{"sjawhar/legion#42"}) {
		t.Errorf("the state serves the pull requests %v of %s, want sjawhar/legion#42 alone: %s is in no view", served, root.Key, left)
	}
	if pr := issue.PullRequest; pr == nil || pr.Repo != "sjawhar/legion" || pr.Number != 42 {
		t.Errorf("the state serves %+v as the pull request of %s, want sjawhar/legion#42: %s is in no view", pr, root.Key, left)
	}
	var leftRows []record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		leftRows, err = record.NewStore().LeftPullRequests(context.Background(), tx, root.Key)
		return err
	})
	if len(leftRows) != 1 || leftRows[0].Repo != leftRepo || leftRows[0].Number != 4251 {
		t.Errorf("LeftPullRequests(%s) = %+v, want %s alone", root.Key, leftRows, left)
	}

	mustSpend(t, "the merge of #42", applyFacts(t, pool, noCheckEngine())("merged-42", ownMergedFact()))
	closedDone(t, pool, root.Key, "the merge of #42, with "+left+" still open")
}

func TestEnteringMergingTakesAnAlreadyRecordedLinkedMergeWithoutAnOwnPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		withOwn bool
	}{
		{name: "no own pull request"},
		{name: "own pull request still open", withOwn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const task = "review"
			pool := migratedPool(t)
			root := stepRoot(t, pool, phase.Retro)
			seedTasks(t, pool, root.Key, root.Generation, planTask{id: task, steps: []string{"reviewer"},
				agents: []claim.Agent{"reviewer"}, state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceRetro}})
			seedGate(t, pool, record.DesignGate{Issue: root.Key, ArtifactID: "artifact-208", LatestVersion: 4, ApprovedVersion: new(4)})
			seedRecord(t, pool, func(tx pgx.Tx) error {
				ctx, records := t.Context(), record.NewStore()
				id := storedTaskID(t, tx, records, root.Key, root.Generation, task)
				if _, err := records.AssignTaskBranch(ctx, tx, id); err != nil {
					return err
				}
				if !tc.withOwn {
					return records.DeletePullRequest(ctx, tx, root.Repo, 42)
				}
				return nil
			})
			engine := noCheckEngine()
			var run int64
			if err := pool.QueryRow(t.Context(), `insert into flow_runs (project, issue, began_at, began_by)
				values ($1, $2, $3, 'admission') returning id`, root.Project, root.Key, engine.now().Add(-time.Hour)).Scan(&run); err != nil {
				t.Fatal(err)
			}
			wantDelivery := func(wantTime *time.Time) {
				t.Helper()
				var at *time.Time
				var repo *string
				var number *int
				if err := pool.QueryRow(t.Context(), `select delivered_at, delivery_pr_repo, delivery_pr_number from flow_runs where id=$1`,
					run).Scan(&at, &repo, &number); err != nil {
					t.Fatal(err)
				}
				if wantTime == nil {
					if at != nil || repo != nil || number != nil {
						t.Fatalf("incidental linked merge delivered run %d: got (%v, %v, %v), want no delivery", run, at, repo, number)
					}
				} else if at == nil || !at.Equal(*wantTime) || repo == nil || *repo != deployLink.Repo || number == nil || *number != deployLink.Number {
					t.Fatalf("taken linked merge delivered run %d: got (%v, %v, %v), want (%v, %s, %d)",
						run, at, repo, number, wantTime, deployLink.Repo, deployLink.Number)
				}
			}
			apply := applyFacts(t, pool, engine)
			linkDeploy(t, pool, apply, root.Key, "", 2, "fix/deploy")
			mustSpend(t, "the linked merge in retro", apply("linked-merge", deployMerged))
			stillOpen(t, pool, root.Key, phase.Retro, "the linked merge")
			wantDelivery(nil)
			if pr := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number); pr == nil || pr.State != record.PullRequestMerged {
				t.Fatalf("after delivery, linked pull request = %+v, want a recorded merge", pr)
			}

			onTask(t, pool, engine, root.Key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				pr, err := engine.scopePullRequestRow(ctx, tx, s)
				if err != nil {
					return err
				}
				if (pr != nil) != tc.withOwn {
					t.Fatalf("retro scope's own pull request = %+v, want present: %t", pr, tc.withOwn)
				}
				return engine.transition(ctx, tx, s, TriggerRetroCompleted, record.TaskPlace{}, record.PhaseRow{}, pr, "")
			})

			if tc.withOwn {
				stillOpen(t, pool, root.Key, phase.Merging, "entering merging with an open own pull request")
				wantDelivery(nil)
				return
			}
			closedDone(t, pool, root.Key, "entering merging after the linked merge")
			takenAt := engine.now()
			wantDelivery(&takenAt)
			if got := storedIssue(t, pool, root.Key).Merge; got.Number != deployLink.Number || got.Repo != deployLink.Repo {
				t.Fatalf("merge snapshot = %+v, want %s", got, linkedPR)
			}
			for _, start := range superviseRowsOf(t, pool, root.Key, "start") {
				if start.Role == claim.RoleMerger {
					t.Fatalf("the move started a merger after %s had already merged: %+v", linkedPR, start)
				}
			}
		})
	}
}
