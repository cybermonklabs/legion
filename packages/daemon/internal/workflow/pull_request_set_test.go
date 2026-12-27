package workflow

import (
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
)

var linkedAt = time.Date(2026, 11, 25, 3, 46, 0, 0, time.UTC)

func linksOf(key string, seq int64, status string, links ...intake.PullRequestLink) intake.DispatchIssue {
	return intake.DispatchIssue{Key: key, ResolvedRepo: "sjawhar/legion", Seq: seq, Type: "issue.updated", Status: status, Title: "root", Rank: "U",
		Links: append([]intake.PullRequestLink{}, links...), LinksKnown: true}
}

func linkRead(key, repo string, number int, state record.PullRequestState, branch string) intake.PullRequestLinkReadDone {
	return intake.PullRequestLinkReadDone{Issue: key, PullRequestObservation: pullRequestObservation(repo, number, state, branch)}
}

func pullRequestObservation(repo string, number int, state record.PullRequestState, branch string) intake.PullRequestObservation {
	read := intake.PullRequestObservation{Repo: repo, Number: number, State: state, HeadSHA: fmt.Sprintf("head-%d", number), HeadRepo: repo,
		BaseRepo: repo, Branch: branch, Base: "main", URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), UpdatedAt: linkedAt}
	if state == record.PullRequestMerged {
		read.MergeSHA = fmt.Sprintf("merge-%d", number)
	}
	return read
}

func storedLinks(t *testing.T, pool *pgxpool.Pool, key string) []record.PullRequestLink {
	t.Helper()
	var links []record.PullRequestLink
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		links, err = record.NewStore().PullRequestLinksOf(t.Context(), tx, key)
		return err
	})
	return links
}

// planRoot seeds a root in testing on a single-task plan whose task a holds a branch of its own.
// The plan and a's branch are written first, so the seed at testing (seedTestingRoot) places a at
// its tester's step, with the runs of its walk, and writes no default plan beside it.
func planRoot(t *testing.T, pool *pgxpool.Pool) record.Issue {
	t.Helper()
	seedStepsPlan(t, pool, "LEGION-208", 1, "tester")
	seedRecord(t, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `update plan_tasks set branch = 'legion/LEGION-208.a' where issue = $1 and generation = $2`, "LEGION-208", 1)
		return err
	})
	return seedTestingRoot(t, pool)
}

func TestThePullRequestsOfAnIssueAreItsTasksAndItsLinks(t *testing.T) {
	t.Parallel()
	const status = "in_progress"
	deploy := func(number int) intake.PullRequestLink {
		return intake.PullRequestLink{Repo: "acme/deploy", Number: number}
	}
	assertSet := func(t *testing.T, pool *pgxpool.Pool, key, after string, want ...string) {
		t.Helper()
		if got := pullRequestSetOf(t, pool, key); !slices.Equal(got, want) {
			t.Errorf("after %s the set of %s is %v, want %v", after, key, got, want)
		}
	}

	t.Run("a task's pull request is in the set", func(t *testing.T) {
		pool := migratedPool(t)
		root := planRoot(t, pool)
		mustSpend(t, "the open of a's #44", applyFacts(t, pool, stepEngine(nil))("opened-44", intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 44,
			Branch: "legion/LEGION-208.a", Base: "main", HeadSHA: "head-a", UpdatedAt: linkedAt}))
		assertSet(t, pool, root.Key, "the open of a's pull request", "sjawhar/legion#44")
	})

	for _, linked := range []bool{false, true} {
		t.Run(fmt.Sprintf("a pull request on a branch no task holds, linked %t", linked), func(t *testing.T) {
			pool := migratedPool(t)
			root := planRoot(t, pool)
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 44,
				Branch: "legion/LEGION-208.a", Base: "main", HeadSHA: "head-a", Failing: []string{}})
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 45,
				Branch: "legion/LEGION-208.removed", Base: "main", HeadSHA: "head-b", Failing: []string{}})
			apply := applyFacts(t, pool, stepEngine(nil))
			if linked {
				mustSpend(t, "the link of #45", apply("linked-45", linksOf(root.Key, 2, status, intake.PullRequestLink{Repo: "sjawhar/legion", Number: 45})))
				assertSet(t, pool, root.Key, "linking a pull request on a branch no task holds", "sjawhar/legion#44")
				return
			}
			assertSet(t, pool, root.Key, "unlinked PR on removed branch", "sjawhar/legion#44")
		})
	}

	t.Run("only the link on a task's branch is in the set", func(t *testing.T) {
		pool := migratedPool(t)
		root := planRoot(t, pool)
		apply := applyFacts(t, pool, stepEngine(nil))
		mustSpend(t, "the links", apply("linked", linksOf(root.Key, 2, status, deploy(6990), deploy(6991))))
		mustSpend(t, "the read of #6990", apply("read-6990", linkRead(root.Key, "acme/deploy", 6990, record.PullRequestOpen, "fix/kept")))
		mustSpend(t, "the read of #6991", apply("read-6991", linkRead(root.Key, "acme/deploy", 6991, record.PullRequestOpen, "legion/LEGION-208.a")))
		assertSet(t, pool, root.Key, "the reads of the linked pull requests", "acme/deploy#6991")
		if pr := storedPullRequest(t, pool, "acme/deploy", 6990); pr == nil || !pr.Linked || pr.Named {
			t.Errorf("#6990 of acme/deploy is %+v, want it linked but not named by the plan", pr)
		}
		if pr := storedPullRequest(t, pool, "acme/deploy", 6991); pr == nil || !pr.Linked || !pr.Named || pr.Task != "" {
			t.Errorf("#6991 of acme/deploy is %+v, want it linked and named by the plan, but no task's own pull request", pr)
		}
	})

	t.Run("an unlinked pull request of another repository that names the issue is in no set", func(t *testing.T) {
		pool := migratedPool(t)
		root := seedTestingRoot(t, pool)
		mustSpend(t, "the open of acme/deploy#6992", applyFacts(t, pool, stepEngine(nil))("opened-6992", intake.PullRequestOpened{Repo: "acme/deploy",
			Number: 6992, Branch: "legion/LEGION-208", Base: "main", HeadSHA: "head-6992", Body: "Fixes LEGION-208.", UpdatedAt: linkedAt}))
		if pr := storedPullRequest(t, pool, "acme/deploy", 6992); pr != nil {
			t.Errorf("acme/deploy#6992 is recorded as %+v, want no row: naming the issue makes no pull request the issue's", pr)
		}
		assertSet(t, pool, root.Key, "the open of acme/deploy#6992")
	})

	t.Run("a fork's linked pull request is refused, told once", func(t *testing.T) {
		pool := migratedPool(t)
		root := seedTestingRoot(t, pool)
		apply := applyFacts(t, pool, stepEngine(nil))
		mustSpend(t, "the link of #7000", apply("linked-7000", linksOf(root.Key, 2, status, deploy(7000))))
		read := linkRead(root.Key, "acme/deploy", 7000, record.PullRequestOpen, "legion/LEGION-208")
		read.HeadRepo = "stranger/deploy"
		mustSpend(t, "the read of #7000", apply("read-7000", read))
		read.UpdatedAt = read.UpdatedAt.Add(time.Minute)
		mustSpend(t, "the read of #7000 again", apply("read-7000-again", read))
		if links := storedLinks(t, pool, root.Key); len(links) != 1 || links[0].Refused != record.LinkRefusedFork {
			t.Errorf("the links of %s are %+v, want #7000 refused as a fork's", root.Key, links)
		}
		if told := noticesOf(t, pool, root.Key, "pr-link-refused"); len(told) != 1 || !strings.Contains(told[0].Reason, "acme/deploy#7000") {
			t.Errorf("the refusal sent pr-link-refused %+v, want one that names acme/deploy#7000", told)
		}
		if pr := storedPullRequest(t, pool, "acme/deploy", 7000); pr != nil {
			t.Errorf("a fork's pull request is recorded as %+v, want no row", pr)
		}
		assertSet(t, pool, root.Key, "the reads of a fork's linked pull request")
	})

	t.Run("a link under a name GitHub renamed, with no configured rename, is in the set: its head is in the base's repository", func(t *testing.T) {
		pool := migratedPool(t)
		root := seedTestingRoot(t, pool)
		apply := applyFacts(t, pool, stepEngine(nil))
		legacy := intake.PullRequestLink{Repo: "acme/deploy-legacy", Number: 7001}
		mustSpend(t, "the link of acme/deploy-legacy#7001", apply("linked-7001", linksOf(root.Key, 2, status, legacy)))
		read := linkRead(root.Key, legacy.Repo, legacy.Number, record.PullRequestOpen, claim.IssueBranch(root.Key))
		read.HeadRepo, read.BaseRepo = "acme/deploy", "acme/deploy"
		mustSpend(t, "the read of #7001", apply("read-7001", read))
		if links := storedLinks(t, pool, root.Key); len(links) != 1 || links[0].Refused != "" {
			t.Errorf("the links of %s are %+v, want acme/deploy-legacy#7001 refused as nothing: its head is in the repository GitHub answers as its base", root.Key, links)
		}
		if told := noticesOf(t, pool, root.Key, "pr-link-refused"); len(told) != 0 {
			t.Errorf("the read of #7001 sent pr-link-refused %+v, want none", told)
		}
		assertSet(t, pool, root.Key, "the read of a link under the name GitHub renamed", "acme/deploy-legacy#7001")
	})

	t.Run("a link under a name GitHub renamed, with no configured rename, read reopened, is open again", func(t *testing.T) {
		pool := migratedPool(t)
		root := seedTestingRoot(t, pool)
		apply := applyFacts(t, pool, stepEngine(nil))
		legacy := intake.PullRequestLink{Repo: "acme/deploy-legacy", Number: 7001}
		mustSpend(t, "the link of acme/deploy-legacy#7001", apply("linked-7001", linksOf(root.Key, 2, status, legacy)))
		read := func(state record.PullRequestState, minutes int) intake.PullRequestLinkReadDone {
			read := linkRead(root.Key, legacy.Repo, legacy.Number, state, claim.IssueBranch(root.Key))
			read.HeadRepo, read.BaseRepo, read.UpdatedAt = "acme/deploy", "acme/deploy", linkedAt.Add(time.Duration(minutes)*time.Minute)
			return read
		}
		mustSpend(t, "the read of #7001 open", apply("read-7001-open", read(record.PullRequestOpen, 0)))
		mustSpend(t, "the read of #7001 closed", apply("read-7001-closed", read(record.PullRequestClosed, 1)))
		if pr := storedPullRequest(t, pool, legacy.Repo, legacy.Number); pr == nil || pr.State != record.PullRequestClosed {
			t.Fatalf("after the read that found it closed acme/deploy-legacy#7001 is %+v, want it closed", pr)
		}
		mustSpend(t, "the read of #7001 reopened", apply("read-7001-reopened", read(record.PullRequestOpen, 2)))
		if pr := storedPullRequest(t, pool, legacy.Repo, legacy.Number); pr == nil || pr.State != record.PullRequestOpen {
			t.Errorf("after the read that found it reopened acme/deploy-legacy#7001 is %+v, want it open again: its head is in the repository GitHub answers as its base", pr)
		}
		assertSet(t, pool, root.Key, "the reopen of a link under the name GitHub renamed", "acme/deploy-legacy#7001")
	})

	t.Run("a link of the issue's own repository under the other name of a configured rename is in the set and holds the close", func(t *testing.T) {
		pool := migratedPool(t)
		root := seedTestingRoot(t, pool)
		engine := renamedEngine(renamedLegion)
		apply := applyFacts(t, pool, engine)
		own := intake.PullRequestLink{Repo: "cybermonklabs/legion", Number: 61}
		mustSpend(t, "the link of cybermonklabs/legion#61", apply("linked-61", linksOf(root.Key, 2, status, own)))
		mustSpend(t, "the read of #61", apply("read-61", linkRead(root.Key, own.Repo, own.Number, record.PullRequestOpen, claim.IssueBranch(root.Key))))
		assertSet(t, pool, root.Key, "the read of a link of the issue's own repository under the pair's other name", "sjawhar/legion#61")
		var holds []heldLink
		seedRecord(t, pool, func(tx pgx.Tx) (err error) {
			holds, err = setHolds(t.Context(), engine.store, engine.RepositoryRenames(), tx, root.Key)
			return err
		})
		if len(holds) != 1 || holds[0].row == nil || holds[0].row.Number != 61 || holds[0].row.State != record.PullRequestOpen {
			t.Errorf("the links that hold the close of %s are %+v, want the link of #61, open", root.Key, holds)
		}
	})

	t.Run("a link to another issue's pull request is refused, told once, and the row stays with its issue", func(t *testing.T) {
		pool := migratedPool(t)
		root := seedTestingRoot(t, pool)
		seedIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-209",
			Project: "LEGION", Title: "another root", Phase: phase.Testing, Generation: 1, Status: status, Rank: "V", LastDispatchSeq: 1})
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-209", Repo: "sjawhar/legion", Number: 50,
			Branch: "legion/LEGION-209", Base: "main", HeadSHA: "head-50", Failing: []string{}})
		apply := applyFacts(t, pool, stepEngine(nil))
		theirs := intake.PullRequestLink{Repo: "sjawhar/legion", Number: 50}
		mustSpend(t, "the link of LEGION-209's #50", apply("linked-50", linksOf(root.Key, 2, status, theirs)))
		mustSpend(t, "the link named again", apply("linked-50-again", linksOf(root.Key, 3, status, theirs)))
		if links := storedLinks(t, pool, root.Key); len(links) != 1 || links[0].Refused != record.LinkRefusedOtherIssue {
			t.Errorf("the links of %s are %+v, want #50 refused as another issue's", root.Key, links)
		}
		if told := noticesOf(t, pool, root.Key, "pr-link-refused"); len(told) != 1 ||
			!strings.Contains(told[0].Reason, "sjawhar/legion#50") || !strings.Contains(told[0].Reason, "LEGION-209") {
			t.Errorf("the refusal sent pr-link-refused %+v, want one that names sjawhar/legion#50 and LEGION-209", told)
		}
		if pr := storedPullRequest(t, pool, "sjawhar/legion", 50); pr == nil || pr.Issue != "LEGION-209" {
			t.Errorf("#50 is %+v, want it LEGION-209's still", pr)
		}
		assertSet(t, pool, root.Key, "the link to LEGION-209's #50")
		assertSet(t, pool, "LEGION-209", "the link to its #50 by LEGION-208", "sjawhar/legion#50")
	})

	t.Run("a pull request linked after the retro began joins the set", func(t *testing.T) {
		pool := migratedPool(t)
		seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
			Project: "LEGION", Title: "root", Phase: phase.Retro, Generation: 1, Status: PhaseStatus(phase.Retro), Rank: "U", LastDispatchSeq: 1}, phase.Retro)
		seedTreeLifecycle(t, pool, "LEGION-208")
		apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
		mustSpend(t, "the link of #6990", apply("linked-6990", linksOf("LEGION-208", 2, PhaseStatus(phase.Retro), deploy(6990))))
		mustSpend(t, "the read of #6990", apply("read-6990", linkRead("LEGION-208", "acme/deploy", 6990, record.PullRequestOpen, claim.IssueBranch("LEGION-208"))))
		assertSet(t, pool, "LEGION-208", "a link in the retro", "acme/deploy#6990")
		if got := storedIssue(t, pool, "LEGION-208"); got.Phase != phase.Retro {
			t.Errorf("after the link %s stands in %s, want retro: a link moves no phase", got.Key, got.Phase)
		}
	})

	for _, state := range []record.PullRequestState{record.PullRequestOpen, record.PullRequestMerged} {
		t.Run(fmt.Sprintf("a removed link takes its %s pull request out of the set", state), func(t *testing.T) {
			pool := migratedPool(t)
			root := seedTestingRoot(t, pool)
			apply := applyFacts(t, pool, stepEngine(nil))
			mustSpend(t, "the link of #6990", apply("linked-6990", linksOf(root.Key, 2, status, deploy(6990))))
			mustSpend(t, "the read of #6990", apply("read-6990", linkRead(root.Key, "acme/deploy", 6990, state, claim.IssueBranch(root.Key))))
			assertSet(t, pool, root.Key, "the read of #6990", "acme/deploy#6990")
			mustSpend(t, "the removal of the link", apply("unlinked", linksOf(root.Key, 3, status)))
			assertSet(t, pool, root.Key, "the removal of its link")
			if pr := storedPullRequest(t, pool, "acme/deploy", 6990); pr != nil {
				t.Errorf("after its link went acme/deploy#6990 is %+v, want no row", pr)
			}
		})
	}

	t.Run("a removed link keeps the row of a task's pull request", func(t *testing.T) {
		pool := migratedPool(t)
		root := planRoot(t, pool)
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 44,
			Branch: "legion/LEGION-208.a", Base: "main", HeadSHA: "head-a", Failing: []string{}})
		apply := applyFacts(t, pool, stepEngine(nil))
		mustSpend(t, "the link of a's #44", apply("linked-44", linksOf(root.Key, 2, status, intake.PullRequestLink{Repo: "sjawhar/legion", Number: 44})))
		if pr := storedPullRequest(t, pool, "sjawhar/legion", 44); pr == nil || !pr.Linked {
			t.Fatalf("after its link a's #44 is %+v, want it linked", pr)
		}
		mustSpend(t, "the removal of the link", apply("unlinked-44", linksOf(root.Key, 3, status)))
		if pr := storedPullRequest(t, pool, "sjawhar/legion", 44); pr == nil || pr.Linked || pr.Task != "a" {
			t.Errorf("after its link went #44 is %+v, want a's, unlinked", pr)
		}
		assertSet(t, pool, root.Key, "the removal of a's pull request's link", "sjawhar/legion#44")
	})

	moving := func(t *testing.T) (*pgxpool.Pool, func(string, intake.Fact) intake.Result, record.Issue, record.Issue) {
		t.Helper()
		pool := migratedPool(t)
		holder := stepRoot(t, pool, phase.Merging)
		seedAt(t, pool, holder, phase.Merging)
		apply := applyFacts(t, pool, noCheckEngine())
		linkDeploy(t, pool, apply, holder.Key, "", 2, claim.IssueBranch(holder.Key))
		mustSpend(t, "the merge of #42", apply("merged-42", ownMergedFact()))
		stillOpen(t, pool, holder.Key, phase.Merging, "the merge of #42")
		taker := record.Issue{Key: "LEGION-207", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-207",
			Project: "LEGION", Title: "another root", Phase: phase.Testing, Generation: 1, Status: status, Rank: "T", LastDispatchSeq: 1}
		seedAt(t, pool, taker, phase.Testing)
		seedTreeLifecycle(t, pool, taker.Key)
		return pool, apply, holder, taker
	}
	takes := func(taker record.Issue, seq int64, links ...intake.PullRequestLink) intake.DispatchIssue {
		event := linksOf(taker.Key, seq, status, links...)
		event.Title, event.Rank = taker.Title, taker.Rank
		return event
	}
	moved := func(t *testing.T, pool *pgxpool.Pool, holder, taker record.Issue, after string) {
		t.Helper()
		closedDone(t, pool, holder.Key, after)
		if links := storedLinks(t, pool, holder.Key); len(links) != 0 {
			t.Errorf("after %s the links of %s are %+v, want none", after, holder.Key, links)
		}
		if links := storedLinks(t, pool, taker.Key); len(links) != 1 || links[0].Number != 6990 || links[0].Refused != "" {
			t.Errorf("after %s the links of %s are %+v, want acme/deploy#6990 taken", after, taker.Key, links)
		}
		if pr := storedPullRequest(t, pool, "acme/deploy", 6990); pr == nil || pr.Issue != taker.Key || !pr.Linked || pr.State != record.PullRequestOpen {
			t.Errorf("after %s acme/deploy#6990 is %+v, want it open and linked by %s", after, pr, taker.Key)
		}
		assertSet(t, pool, taker.Key, after, "acme/deploy#6990")
		if told := noticesOf(t, pool, taker.Key, "pr-link-refused"); len(told) != 0 {
			t.Errorf("after %s %s was told the refusals %+v, want none: the link moved to it", after, taker.Key, told)
		}
	}
	takerRead := func(taker record.Issue) intake.PullRequestLinkReadDone {
		return linkRead(taker.Key, "acme/deploy", 6990, record.PullRequestOpen, claim.IssueBranch(taker.Key))
	}

	for _, takerFirst := range []bool{false, true} {
		first := "LEGION-208's removal"
		if takerFirst {
			first = "LEGION-207's link"
		}
		t.Run("a link moved to another issue, "+first+" first", func(t *testing.T) {
			pool, apply, holder, taker := moving(t)
			let := func() {
				mustSpend(t, "the removal of LEGION-208's link", apply("unlinked-208", linkEvent(t, pool, holder.Key, "", 3)))
			}
			take := func() {
				mustSpend(t, "the link of LEGION-207", apply("linked-207", takes(taker, 2, deploy(6990))))
			}
			if takerFirst {
				take()
				closedDone(t, pool, holder.Key, "LEGION-207's link")
				let()
			} else {
				let()
				take()
			}
			mustSpend(t, "the read of #6990 for LEGION-207", apply("read-207", takerRead(taker)))
			moved(t, pool, holder, taker, "the move")
		})
	}

	t.Run("a link moved to another issue while the daemon was down", func(t *testing.T) {
		pool, apply, holder, taker := moving(t)
		mustSpend(t, "the boot", apply("boot", intake.DaemonBooted{Boot: 1, Links: &intake.BootLinks{
			Issues: map[string]intake.IssueLinks{holder.Key: {Seq: 3}, taker.Key: {Seq: 2, Links: []intake.PullRequestLink{deploy(6990)}}},
			Reads:  []intake.PullRequestLinkReadDone{takerRead(taker)}}}))
		moved(t, pool, holder, taker, "the boot")
	})

	t.Run("an event that names no links changes none", func(t *testing.T) {
		pool := migratedPool(t)
		root := seedTestingRoot(t, pool)
		apply := applyFacts(t, pool, stepEngine(nil))
		mustSpend(t, "the link of #6990", apply("linked-6990", linksOf(root.Key, 2, status, deploy(6990))))
		mustSpend(t, "the read of #6990", apply("read-6990", linkRead(root.Key, "acme/deploy", 6990, record.PullRequestOpen, claim.IssueBranch(root.Key))))
		unknown := linksOf(root.Key, 3, status)
		unknown.Links, unknown.LinksKnown = nil, false
		mustSpend(t, "an event that names no links", apply("links-unknown", unknown))
		if links := storedLinks(t, pool, root.Key); len(links) != 1 || links[0].Number != 6990 {
			t.Errorf("after an event that names no links the links of %s are %+v, want #6990 still", root.Key, links)
		}
		assertSet(t, pool, root.Key, "an event that names no links", "acme/deploy#6990")
	})
}
