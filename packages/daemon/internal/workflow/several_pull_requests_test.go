package workflow

import (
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

<<<<<<< HEAD
||||||| merged common ancestors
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

func closedAtRead(t *testing.T, pool *pgxpool.Pool, apply func(string, intake.Fact) intake.Result, key, after string) {
	t.Helper()
	closedDone(t, pool, key, after)
	readTheChecks(t, pool, apply, key)
	if got := storedIssue(t, pool, key); got.Phase != phase.Done || got.Status != "done" {
		t.Fatalf("after %s and the read of its checks %s stands in %s at %s, want done", after, key, got.Phase, got.Status)
	}
}

=======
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

func closedAtRead(t *testing.T, pool *pgxpool.Pool, apply func(string, intake.Fact) intake.Result, key, after string) {
	t.Helper()
	closedDone(t, pool, key, after)
	readTheChecks(t, pool, apply, key)
	if got := storedIssue(t, pool, key); got.Status != "done" {
		closeAskedThenClosed(t, pool, apply, key)
	}
	if got := storedIssue(t, pool, key); got.Phase != phase.Done || got.Status != "done" {
		t.Fatalf("after %s and the read of its checks %s stands in %s at %s, want done", after, key, got.Phase, got.Status)
	}
}

>>>>>>> d4c493a1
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
