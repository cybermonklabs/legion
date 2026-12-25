package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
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

func holdToldOnce(t *testing.T, pool *pgxpool.Pool, key, name, after string) {
	t.Helper()
	holds := noticesOf(t, pool, key, "pr-holds-close")
	if len(holds) != 1 || !strings.Contains(holds[0].Reason, name) || !strings.Contains(holds[0].Reason, "Remove its link") {
		t.Fatalf("after %s the pr-holds-close notices of %s are %+v, want one that names %s and says to remove its link", after, key, holds, name)
	}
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
