package admit

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const fencedRoot, fencedChild = "LEGION-208", "LEGION-209"

func seedHandOverFence(t *testing.T, pool *pgxpool.Pool, repo, branch string) {
	t.Helper()
	until := fixedNow.Add(-time.Hour)
	parent := fencedRoot
	inTx(t, pool, func(tx pgx.Tx) {
		records, ctx := record.NewStore(), context.Background()
		for _, put := range []error{
			seedPut(ctx, tx, records, record.Issue{Key: fencedRoot, Repo: repo, DefaultBranch: branch, GitHubRepo: repo, Tree: fencedRoot,
				Project: testProject, Title: fencedRoot, Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done", Rank: "A",
				HandedOver: handed, LingerUntil: &until, LastDispatchSeq: 3}),
			seedPut(ctx, tx, records, record.Issue{Key: fencedChild, Repo: repo, DefaultBranch: branch, GitHubRepo: repo, Tree: fencedRoot,
				Project: testProject, Title: fencedChild, Parent: &parent, Phase: phase.Planning, Generation: 1, Status: "in_progress",
				DispatchStatus: "todo", TodoMoveSeq: 4, Rank: "B", HandedOver: handed, LastDispatchSeq: 4}),
			records.PutHandover(ctx, tx, record.Handover{Issue: fencedChild, Tree: fencedRoot, Generation: 1}),
		} {
			if put != nil {
				t.Fatalf("seed the hand-over: %v", put)
			}
		}
	})
}

func consumeHandOver(t *testing.T, pool *pgxpool.Pool, admission *Admission, resolved string) {
	t.Helper()
	consumeHandOverRead(t, pool, admission, resolved, 0)
}

func consumeHandOverRead(t *testing.T, pool *pgxpool.Pool, admission *Admission, resolved string, seq int64) {
	t.Helper()
	read := testRepositories.prepared(intake.DispatchIssue{ResolvedRepo: resolved})
	if _, err := applyRankedFact(t, context.Background(), pool, "outbox", "handover:"+fencedChild+":1",
		intake.Handover{Issue: fencedChild, Tree: fencedRoot, Generation: 1, ResolvedRepo: resolved, Seq: seq,
			RepositoryRead: read.RepositoryRead, RepositoryRefusal: read.RepositoryRefusal, RepositoryRefusalKind: read.RepositoryRefusalKind},
		admission.engine, admission); err != nil {
		t.Fatalf("consume the hand-over: %v", err)
	}
}

func handOverMessages(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	var bodies []string
	for _, effect := range effects(t, pool) {
		if post, ok := effect.payload.(record.MessagePost); ok {
			bodies = append(bodies, post.Body)
		}
	}
	return bodies
}

func assertReadmitted(t *testing.T, got record.Issue) {
	t.Helper()
	if got.Tree != fencedChild || got.Generation != 2 || got.LingerUntil != nil {
		t.Fatalf("the handed-over child = %#v, want it re-admitted as a tree of its own at generation 2", got)
	}
}

func TestRepositoryCorrectionFollowsAHandOver(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	seedHandOverFence(t, pool, "acme/widgets", "main")

	consumeHandOver(t, pool, admission, "acme/tools")

	got := issue(t, pool, fencedChild)
	assertReadmitted(t, got)
	if got.Repo != "acme/tools" || got.DefaultBranch != "release/v7.1" || got.GitHubRepo != "acme/tools" {
		t.Fatalf("the re-admitted child is on %s at %s, spelled %s; want acme/tools at release/v7.1, spelled acme/tools",
			got.Repo, got.DefaultBranch, got.GitHubRepo)
	}
	if c := got.RepoCorrection; c == nil || c.Before != "acme/widgets" || !c.At.Equal(fixedNow) {
		t.Fatalf("the correction = %+v, want acme/widgets at %v", c, fixedNow)
	}
	if got.RepoChange != nil {
		t.Fatalf("the waiting change after the correction = %+v, want none: the correction applied it", got.RepoChange)
	}
	if messages := handOverMessages(t, pool); len(messages) != 0 {
		t.Fatalf("the issue was told %q, want nothing: its record followed Dispatch onto a repository Legion serves", messages)
	}
}

func TestRepositoryCorrectionIsNotMadeByAHandOverWhoseDispatchReadAnsweredNoRepository(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	seedHandOverFence(t, pool, "acme/widgets", "main")

	consumeHandOver(t, pool, admission, "")

	got := issue(t, pool, fencedChild)
	assertReadmitted(t, got)
	if got.Repo != "acme/widgets" || got.DefaultBranch != "main" || got.GitHubRepo != "acme/widgets" {
		t.Fatalf("the re-admitted child is on %s at %s, spelled %s; want the record's own acme/widgets at main",
			got.Repo, got.DefaultBranch, got.GitHubRepo)
	}
	if got.RepoCorrection != nil {
		t.Fatalf("the correction = %+v, want none written: nothing read a repository to follow", got.RepoCorrection)
	}
	if got.RepoChange != nil {
		t.Fatalf("the waiting change = %+v, want none: an absent resolution says nothing about the repository", got.RepoChange)
	}
	if messages := handOverMessages(t, pool); len(messages) != 0 {
		t.Fatalf("the issue was told %q, want nothing", messages)
	}
}

func TestRepositoryCorrectionOfAHandOverOntoAnUnservedRepositoryWaitsOnTheRecord(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	seedHandOverFence(t, pool, "acme/widgets", "main")

	consumeHandOver(t, pool, admission, "acme/gadgets")

	got := issue(t, pool, fencedChild)
	assertReadmitted(t, got)
	if got.Repo != "acme/widgets" || got.DefaultBranch != "main" || got.RepoCorrection != nil {
		t.Fatalf("the re-admitted child is on %s at %s, corrected %+v; want it still on acme/widgets at main, corrected in nothing",
			got.Repo, got.DefaultBranch, got.RepoCorrection)
	}
	if c := got.RepoChange; c == nil || c.Pending != "acme/gadgets" || c.Reason != "the review App is not installed on acme/gadgets" {
		t.Fatalf("the waiting change = %+v, want acme/gadgets and why it waits", c)
	}
	want := "Legion did not move this issue off acme/widgets: the review App is not installed on acme/gadgets. Install it on acme/gadgets, or set another repository (the issue header's Repository picker, or dispatch issue-update --repo owner/name). Legion moves the issue at its next event or at Legion's next boot, once both Legion Apps are installed on acme/gadgets."
	if messages := handOverMessages(t, pool); len(messages) != 1 || messages[0] != want {
		t.Fatalf("the issue was told %q, want it told once, saying %q", messages, want)
	}
}

func TestAHandOverWhoseReadIsOlderThanTheRecordCorrectsNothing(t *testing.T) {
	t.Parallel()
	for _, resolved := range []string{"acme/tools", "acme/gadgets"} {
		t.Run(resolved, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			seedHandOverFence(t, pool, "acme/widgets", "main")
			child := issue(t, pool, fencedChild)
			child.Status = "todo"
			putIssue(t, pool, child)

			apply(t, pool, admission, "repository-6", testRepositories.prepared(intake.DispatchIssue{Key: fencedChild, Seq: 6,
				Type: "issue.updated", Status: "todo", Title: fencedChild, Parent: fencedRoot, Rank: "B", HandedOver: true,
				ResolvedRepo: "sjawhar/legion"}), admission.engine)
			if got := issue(t, pool, fencedChild); got.Repo != "sjawhar/legion" || got.LastDispatchSeq != 6 || handoverOf(t, pool, fencedChild) == nil {
				t.Fatalf("after the event %s = %+v, fence %+v; want it on sjawhar/legion at sequence 6, its fence standing",
					fencedChild, got, handoverOf(t, pool, fencedChild))
			}

			consumeHandOverRead(t, pool, admission, resolved, 5)

			got := issue(t, pool, fencedChild)
			assertReadmitted(t, got)
			if got.Repo != "sjawhar/legion" || got.DefaultBranch != "main" || got.GitHubRepo != "sjawhar/legion" {
				t.Fatalf("the re-admitted child is on %s at %s, spelled %s; want sjawhar/legion at main, where the newer event moved it",
					got.Repo, got.DefaultBranch, got.GitHubRepo)
			}
			if got.RepoChange != nil {
				t.Fatalf("the waiting change = %+v, want none: the hand-over's read is older than the record", got.RepoChange)
			}
			if messages := handOverMessages(t, pool); len(messages) != 0 {
				t.Fatalf("the issue was told %q, want nothing", messages)
			}
		})
	}
}

func TestAHandOverWhoseReadIsAtTheRecordsSequenceCorrectsTheRecord(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	seedHandOverFence(t, pool, "acme/widgets", "main")
	seq := issue(t, pool, fencedChild).LastDispatchSeq

	consumeHandOverRead(t, pool, admission, "acme/tools", seq)

	got := issue(t, pool, fencedChild)
	assertReadmitted(t, got)
	if got.Repo != "acme/tools" || got.DefaultBranch != "release/v7.1" || got.GitHubRepo != "acme/tools" {
		t.Fatalf("the re-admitted child is on %s at %s, spelled %s; want acme/tools at release/v7.1, where Dispatch resolves it at the record's own sequence %d",
			got.Repo, got.DefaultBranch, got.GitHubRepo, seq)
	}
	if c := got.RepoCorrection; c == nil || c.Before != "acme/widgets" {
		t.Fatalf("the correction = %+v, want acme/widgets left", c)
	}
	if got.RepoChange != nil {
		t.Fatalf("the waiting change after the correction = %+v, want none: the correction applied it", got.RepoChange)
	}
	if messages := handOverMessages(t, pool); len(messages) != 0 {
		t.Fatalf("the issue was told %q, want nothing: its record followed Dispatch onto a repository Legion serves", messages)
	}
}
