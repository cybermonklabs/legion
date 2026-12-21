package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// childStarts counts what LEGION-209's first phase queued: its planner's starts, its branch rows
// and the child-status notices its architect was told, one of which is the notice a child's own
// start sends (workflow.ChildStartedNotice).
func childStarts(t *testing.T, pool *pgxpool.Pool) (starts, branches, notices int) {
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
		case record.IssueBranch:
			branches++
		case record.Notice:
			if payload.Kind == "child-status" {
				notices++
			}
		}
	}
	return starts, branches, notices
}

// seedReleasedChild records LEGION-209 under its waiting root.
func seedReleasedChild(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	putIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: "child", Tree: "LEGION-208", Parent: new("LEGION-208"), Phase: phase.Admitted,
		Generation: 1, Status: "todo", Rank: "W", HandedOver: true})
}

// freeTheSlot finishes LEGION-300, the root that waits behind LEGION-208 for a row of its own.
func freeTheSlot(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	done := issue(t, pool, "LEGION-300")
	done.Phase = phase.Done
	putIssue(t, pool, done)
}

func seedWorkStart(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, at time.Time) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().RecordWorkStart(t.Context(), tx, key, generation, record.WorkStart{At: at, Generation: generation}); err != nil {
			t.Fatalf("record work start for %s: %v", key, err)
		}
	})
}

// A person answering the root's question releases work its child can already start.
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
	seedWorkStart(t, pool, "LEGION-209", 1, fixedNow)
	answerWait(t, pool, "LEGION-208", record.AnsweredByAsk, "ask-q")
	tick(t, pool, admission, "tick-2")
	if got := issue(t, pool, "LEGION-209").Phase; got != phase.Planning {
		t.Fatalf("child phase = %s, want planning after its root's resume", got)
	}
	if starts, branches, notices := childStarts(t, pool); starts != 1 || branches != 1 || notices != 1 {
		t.Fatalf("planner starts = %d, branch rows = %d, child-status notices = %d; want 1, 1, and the one notice its start sends", starts, branches, notices)
	}
}

// startText is the text an architect start of key delivers: a resume carries the wait it answers
// and no text (record.SuperviseRequest.Awaiting), and is written from the record at its send, as
// the daemon's rootTask writes it (workflow.ResumeAwaitedRootTask), so it is written here from the
// record as it stands when the test reads it, under policy's steps; any other start carries its
// own text.
func startText(t *testing.T, pool *pgxpool.Pool, key string, policy config.DesignGate, request record.SuperviseRequest) string {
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

// A person's answer resumes an already-admitted root even if it acquired a blocker while waiting.
func TestAnAnsweredRootIsNotReportedAsBlocked(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := awaitingRig(t, pool, 1)
	tick(t, pool, admission, "tick-1")
	answerWait(t, pool, "LEGION-208", record.AnsweredByAsk, "ask-q")
	// A link added while it waited, on an issue Dispatch shows unfinished; LEGION-300 holds the one
	// slot, so the answered root waits in line.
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
