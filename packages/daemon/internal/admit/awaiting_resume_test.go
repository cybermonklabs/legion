package admit

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// startText is the text an architect start of key delivers: a resume carries the wait it answers
// and no text (record.SuperviseRequest.Awaiting), and is written from the record at its send, as
// the daemon's rootTask writes it (workflow.ResumeAwaitedRootTask), so it is written here from the
// record as it stands when the test reads it; any other start carries its own text.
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

// An answered root is no root blocked on Dispatch links: its tree already runs (a root in
// awaiting_person carries its run, record.Issue.CarriesRun), so promotion resumes it whatever its
// links say, and the state's blocked list and the free-slot count agree with promotion. Round 1's
// standard P3-2 read this as missing; the run it carries already exempts it, and this pins that.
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
