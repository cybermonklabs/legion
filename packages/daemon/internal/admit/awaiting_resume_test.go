package admit

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func childStarts(t *testing.T, pool *pgxpool.Pool) (starts, notices int) {
	t.Helper()
	for _, e := range effects(t, pool) {
		if e.issue != "LEGION-209" {
			continue
		}
		switch payload := e.payload.(type) {
		case record.SuperviseRequest:
			if payload.Op == "start" && payload.Role == claim.RolePlanner {
				starts++
			}
		case record.Notice:
			if payload.Kind == "child-status" {
				notices++
			}
		}
	}
	return starts, notices
}

func seedReleasedChild(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	putIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: "child", Tree: "LEGION-208", Parent: new("LEGION-208"), Phase: phase.Admitted,
		Generation: 1, Status: "todo", Rank: "W", HandedOver: true})
}

func freeTheSlot(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	done := issue(t, pool, "LEGION-300")
	done.Phase = phase.Done
	putIssue(t, pool, done)
}

func TestAResumeStartsEachReleasedChildOnce(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := awaitingRig(t, pool, 2)
	seedReleasedChild(t, pool)
	tick(t, pool, admission, "tick-1")
	if got := issue(t, pool, "LEGION-208").Phase; got != phase.AwaitingPerson {
		t.Fatalf("phase = %s, want the root waiting", got)
	}
	freeTheSlot(t, pool)
	answerWait(t, pool, "LEGION-208", record.AnsweredByAsk, "ask-q")
	tick(t, pool, admission, "tick-2")
	if got := issue(t, pool, "LEGION-209").Phase; got != phase.Planning {
		t.Fatalf("child phase = %s, want planning after its root's resume", got)
	}
	if starts, notices := childStarts(t, pool); starts != 1 || notices != 1 {
		t.Fatalf("planner starts = %d, child-status notices = %d; want 1 and the one notice its start sends", starts, notices)
	}
}

func startText(t *testing.T, pool *pgxpool.Pool, key string, request record.SuperviseRequest) string {
	t.Helper()
	if request.Awaiting == nil {
		return request.Task
	}
	var task string
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		task, err = workflow.ResumeAwaitedRootTask(ctx, tx, record.NewStore(), key, *request.Awaiting)
		return err
	}); err != nil {
		t.Fatalf("write the resume of %s from the record: %v", key, err)
	}
	return task
}

func TestAnAnsweredRootIsNotReportedAsBlocked(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := awaitingRig(t, pool, 1)
	tick(t, pool, admission, "tick-1")
	answerWait(t, pool, "LEGION-208", record.AnsweredByAsk, "ask-q")
	seedMirror(t, pool, "LEGION-208", "in_progress", "LEGION-777")
	seedMirror(t, pool, "LEGION-777", "in_progress")
	inTx(t, pool, func(tx pgx.Tx) {
		read, err := admission.tickRead(context.Background(), tx, func() (*passJudgement, error) {
			return (&operation{Admission: admission}).finalJudgement(context.Background(), tx)
		})
		if err != nil {
			t.Fatalf("read what is blocked: %v", err)
		}
		if len(read.blocked) != 0 {
			t.Fatalf("blocked = %+v, want the answered root left out", read.blocked)
		}
	})
}
