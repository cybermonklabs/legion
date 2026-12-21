package workflowcore

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestWriteMoveRefusesANonRunningMoveThatIsNotARelease(t *testing.T) {
	t.Parallel()
	flow := &writeMoveRecorder{}
	core := New(writeMoveStore{}, flow)
	err := core.writeMove(t.Context(), nil, deferred{
		subject: "LEGION-208",
		line: line{
			task:   record.PlanTask{Task: "build"},
			steps:  []record.PlanStep{{Role: "implementer"}},
			phases: []phase.Phase{phase.Implementing},
		},
		at: 1, state: workflow.TaskDone,
	})
	if err == nil || !strings.Contains(err.Error(), "build") || !strings.Contains(err.Error(), "done") || flow.entered {
		t.Fatalf("a deferred done move of build returned %v, EnterStep called: %t; want an error naming the task and state, and no EnterStep", err, flow.entered)
	}
}

type writeMoveStore struct{ record.Store }

func (writeMoveStore) Issue(_ context.Context, _ pgx.Tx, key string) (*record.Issue, error) {
	return &record.Issue{Key: key}, nil
}

func (writeMoveStore) Phases(context.Context, pgx.Tx, string) ([]record.PhaseRow, error) {
	return nil, nil
}

type writeMoveRecorder struct {
	Engine
	entered bool
}

func (f *writeMoveRecorder) EnterStep(context.Context, pgx.Tx, record.Issue, string, record.TaskPlace, phase.Phase, record.PhaseRow,
	bool, string, record.ObligationRef, uint64, time.Time,
) (bool, error) {
	f.entered = true
	return true, nil
}
