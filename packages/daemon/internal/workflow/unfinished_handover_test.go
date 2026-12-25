package workflow

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func seedMirrorChild(t *testing.T, pool *pgxpool.Pool, key, status, parent string) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutDispatchIssue(t.Context(), tx, record.DispatchReading{Key: key, Project: "LEGION", Seq: 1,
			Status: record.Carry(status), Parent: record.Carry(parent), Blockers: record.Carry[[]string](nil)})
	})
}

func recordTheStatusAMoveShows(t *testing.T, pool *pgxpool.Pool, key, status string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), "update issues set status = $2, dispatch_status = $2 where key = $1", key, status); err != nil {
		t.Fatalf("record the status %s's move shows: %v", key, err)
	}
}

const (
	closingRoot             = "LEGION-208"
	closingMergeReady       = "LEGION-209"
	closingParkedAtTheMerge = "LEGION-210"
	closingWorking          = "LEGION-211"
	closingGeneration       = 7
	closingMergeReadyRef    = "dispatch://LEGION-209/ask/ask-1"
	closingWorkingRef       = "dispatch://LEGION-211/ask/ask-2"
)

func TestAStoppedTreeStaysStoppedWhenItsCloseComesDue(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			pool, _, apply := closingTreeFixture(t)
			apply("a-person-stops-the-root", intake.DispatchIssue{Key: closingRoot, ResolvedRepo: "sjawhar/legion", Seq: 2,
				Type: "issue.updated", Status: status, Title: "root", Rank: "U"})
			recordTheStatusAMoveShows(t, pool, closingRoot, status)
			if root := issueRecord(t, pool, closingRoot); root == nil || !root.TreeStopped() {
				t.Fatalf("the root moved to %s = %+v, want its tree stopped", status, root)
			}
			for _, member := range []string{closingMergeReady, closingWorking} {
				if got := issueRecord(t, pool, member); got.StoppedBy != closingRoot {
					t.Fatalf("%s after the root's move to %s is stopped by %q, want the root's stop", member, status, got.StoppedBy)
				}
			}
			assertOutboxCount(t, pool, "tree_close_due", 0)
			mark := lastOutboxID(t, pool)

			apply(TreeCloseEventID(closingRoot, closingGeneration), intake.TreeCloseDue{Issue: closingRoot, Generation: closingGeneration})

			if root := issueRecord(t, pool, closingRoot); root == nil || !root.TreeStopped() {
				t.Fatalf("the root once a close came due = %+v, want its tree still stopped", root)
			}
			if got := lastOutboxID(t, pool); got != mark {
				t.Fatalf("the last outbox row after the close came due = %d, want %d: a stopped tree closes no claim, removes no workspace and hands no member over", got, mark)
			}
			if got := handoverFences(t, pool); len(got) != 0 {
				t.Fatalf("hand-over fences = %v, want none: a stopped tree hands no member over", got)
			}
		})
	}
}

func TestADoneTreesCloseWarnsOfEachDecisionItStillOwedAndHandsNoMemberOver(t *testing.T) {
	t.Parallel()
	pool, logged, apply := closingTreeFixture(t)
	apply("a-person-closes-the-root", intake.DispatchIssue{Key: closingRoot, ResolvedRepo: "sjawhar/legion", Seq: 2,
		Type: "issue.closed", Status: "done", Title: "root", Rank: "U"})
	recordTheStatusAMoveShows(t, pool, closingRoot, "done")
	if root := issueRecord(t, pool, closingRoot); root == nil || !root.TreeLeft() || root.TreeStopped() {
		t.Fatalf("the root a person closed = %+v, want its tree left the workflow as done", root)
	}

	apply(TreeCloseEventID(closingRoot, closingGeneration), intake.TreeCloseDue{Issue: closingRoot, Generation: closingGeneration})

	if got := handoverFences(t, pool); len(got) != 0 {
		t.Fatalf("hand-over fences = %v, want none: a tree's close hands no member over", got)
	}
	for _, member := range []string{closingMergeReady, closingParkedAtTheMerge, closingWorking} {
		if writes := statusWrites(t, pool, member); slices.ContainsFunc(writes, func(write record.StatusWrite) bool { return write.Kind == record.HandOverStatusRow }) {
			t.Fatalf("%s's status writes = %+v, want no hand-over: a tree's close hands no member over", member, writes)
		}
	}
	want := []string{
		`level=WARN msg="workflow: the tree closed while it still owed a person's decision to an architect; the controller already has its parked-decision notice" ` +
			`ref=` + closingMergeReadyRef + ` root=` + closingRoot + ` issue=` + closingMergeReady + ` where="kept for its issue's tree"`,
		`level=WARN msg="workflow: the tree closed while it still owed a person's decision to an architect; the controller already has its parked-decision notice" ` +
			`ref=` + closingWorkingRef + ` root=` + closingRoot + ` issue=` + closingWorking + ` where="kept for its issue's tree"`,
	}
	if got := closeDecisionLines(t, logged); !slices.Equal(got, want) {
		t.Fatalf("the close wrote\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func closingTreeFixture(t *testing.T) (*pgxpool.Pool, *bytes.Buffer, func(id string, fact intake.Fact) intake.Result) {
	t.Helper()
	pool := migratedPool(t)
	now := time.Date(2026, 11, 4, 4, 0, 0, 0, time.UTC)
	logged := &bytes.Buffer{}
	engine := New(record.NewStore(), Config{Project: "LEGION", ProductionCheckBound: 48 * time.Hour,
		Clock: func() time.Time { return now }}, slog.New(slog.NewTextHandler(logged, nil)), testCore)
	rootKey := closingRoot
	seedAt(t, pool, record.Issue{Key: closingRoot, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: closingRoot, Project: "LEGION", Title: "root", Phase: phase.Planning, Generation: closingGeneration,
		Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1}, phase.Planning)
	for _, member := range []struct {
		key    string
		at     phase.Phase
		status string
		rank   string
		number int
	}{
		{key: closingMergeReady, at: phase.Merging, status: "retro", rank: "V", number: 44},
		{key: closingParkedAtTheMerge, at: phase.Merging, status: "backlog", rank: "W", number: 45},
		{key: closingWorking, at: phase.Implementing, status: "in_progress", rank: "X"},
	} {
		seedAt(t, pool, record.Issue{Key: member.key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: closingRoot, Parent: &rootKey, Project: "LEGION", Title: member.key, Phase: member.at,
			Generation: closingGeneration, Status: member.status, DispatchStatus: member.status, Rank: member.rank,
			LastDispatchSeq: 1}, member.at)
		if member.number == 0 {
			continue
		}
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: member.key, Repo: "sjawhar/legion",
			Number: member.number, Branch: "legion/" + member.key, HeadSHA: "head-" + member.key, Failing: []string{}})
	}
	seedClosingDecision(t, pool, closingMergeReady, closingMergeReadyRef, now)
	seedClosingDecision(t, pool, closingWorking, closingWorkingRef, now.Add(-time.Minute))
	return pool, logged, applyFacts(t, pool, engine)
}

func seedClosingDecision(t *testing.T, pool *pgxpool.Pool, issue, ref string, at time.Time) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().AddParkedDecision(context.Background(), tx, record.ParkedDecision{Issue: issue, Ref: ref,
			Decision: record.DecisionAskAnswered, Actor: "user:alice", At: at})
	})
}

func closeDecisionLines(t *testing.T, logged *bytes.Buffer) []string {
	t.Helper()
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
		if !strings.Contains(line, "a person's decision") {
			continue
		}
		lines = append(lines, line[strings.Index(line, "level="):])
	}
	return lines
}

func TestALateLabelledTodoAgainstACancelledHandoverKeepsTheNewerRecord(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-208", "LEGION-209"
	pool := migratedPool(t)
	parent := root
	seedIssue(t, pool, record.Issue{Key: root, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: root,
		Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 2, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "U", HandedOver: true, LastDispatchSeq: 1})
	seedTreeLifecycle(t, pool, root)
	seedAt(t, pool, record.Issue{Key: child, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: root,
		Project: "LEGION", Title: "child", Parent: &parent, Phase: phase.Planning, Generation: 2, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "B", LastDispatchSeq: 1}, phase.Planning)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.PutHandover(t.Context(), tx, record.Handover{Issue: child, Tree: root, Generation: 1}); err != nil {
			return err
		}
		return records.CancelTreeHandovers(t.Context(), tx, root, 1)
	})
	engine := testEngine(config.DesignGateRootIssues, nil)

	applyMirrored(t, pool, engine, "renamed", intake.DispatchIssue{Key: child, ResolvedRepo: "sjawhar/legion", Seq: 4, Type: "issue.updated",
		Status: "in_progress", Title: "the child, renamed", Parent: root, Rank: "B", HandedOver: true})
	recordTheObservation(t, pool, child, "the child, renamed", "in_progress", 4)
	newer := storedIssue(t, pool, child)

	applyMirrored(t, pool, engine, "late-hand-over", intake.DispatchIssue{Key: child, ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated",
		Status: "todo", Title: "child", Parent: root, Rank: "B", HandedOver: true, DaemonActor: true})

	if got := storedIssue(t, pool, child); got.LastDispatchSeq != newer.LastDispatchSeq || got.Title != newer.Title ||
		got.DispatchStatus != newer.DispatchStatus || got.HandedOver != newer.HandedOver || got.Tree != root || got.Phase != phase.Planning {
		t.Fatalf("the child after the late hand-over todo = sequence %d, title %q, Dispatch status %q, in %s at %s; want the newer record's sequence %d, title %q and Dispatch status %q, in %s at planning",
			got.LastDispatchSeq, got.Title, got.DispatchStatus, got.Tree, got.Phase, newer.LastDispatchSeq, newer.Title, newer.DispatchStatus, root)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		handover, err := record.NewStore().Handover(t.Context(), tx, child)
		if err == nil && handover != nil {
			t.Errorf("the hand-over fence after its late todo = %+v, want it consumed", *handover)
		}
		return err
	})
}

func recordTheObservation(t *testing.T, pool *pgxpool.Pool, key, title, shown string, seq int64) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), "update issues set title = $2, dispatch_status = $3, last_dispatch_seq = $4 where key = $1",
		key, title, shown, seq); err != nil {
		t.Fatalf("record the observation of %s at sequence %d: %v", key, seq, err)
	}
}
