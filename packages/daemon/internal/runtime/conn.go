package runtime

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// ErrWorkerEventUnavailable is the daemon's store failing to record a task on the worker lane
// before the task is published to Envoy (supervise's Machine.startSend wraps it around the error
// the Deps.WorkerEvent hook gave, and around nothing else). No task is published that the lane does
// not hold. Like a publish lost before the listener stored the task, it is charged nothing
// before the task leaves, so the failure is no answer about this workspace or this agent — and the
// delivery waits to be sent again. It is a sentinel of its own because, reported as a transport
// loss, it sends the operator to the cluster's wiring while the daemon's store is what failed.
var ErrWorkerEventUnavailable = errors.New("runtime: the task could not be recorded on the worker lane")

var ErrNoAnswer = errors.New("no answer on the worker stream within the request's reply deadline")

func RefusalReason(err error) string {
	var refusal interface{ RefusalReason() string }
	if errors.As(err, &refusal) {
		return refusal.RefusalReason()
	}
	return ""
}

var ErrTokenRefused = errors.New("runtime: the shim did not read its projected token")

const UnpushedReadTimeout = 5 * time.Minute

const CompactTimeout = 10 * time.Minute

// the agent's side to do something, and nothing more. A task reaches the agent over Envoy, never
// over this connection (supervise's Deps.Tasks), so nothing here hands the agent work. The facts
// that come back — the agent taking a task's card, a run starting and ending, the connection
// closing — are events on the stream, never return values here.
type Conn interface {
	// GetState distinguishes an idle agent from one in a turn or still holding deliveries
	// for startup, so the supervisor can decide whether to keep waiting.
	GetState(ctx context.Context) (ConnState, error)
	Shutdown(ctx context.Context) error
	Compact(ctx context.Context, customInstructions string, bound time.Duration) error
	WorkspaceWork(ctx context.Context, issue string, timeout time.Duration, mergedHeads []string) (WorkspaceWork, error)
	ReadUnpushed(ctx context.Context, read UnpushedRead, timeout time.Duration) (UnpushedWork, error)
	AgentSecretsEnrollment(ctx context.Context, enrollmentID string) error
	AgentSecretsToken(ctx context.Context) (string, error)
	ModelTotals(ctx context.Context) (LaunchTotals, error)
	Sequence() uint64
}

type Conns interface {
	Conn(claim claim.Token) (Conn, bool)
}

// ConnState is the part of the get_state answer the supervisor acts on.
type ConnState struct {
	IsStreaming bool
	StartupHold bool
}

type UnpushedRead struct {
	Issue       string
	Merged      bool
	Sessions    []string
	MergedHeads []string
}

type UnpushedWork struct {
	Commits            int
	WorkingCopyChanged bool
}

type LaunchTotals struct {
	Generation uint64
	Totals     shimwire.Totals
}
