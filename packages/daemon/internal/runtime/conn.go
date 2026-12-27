package runtime

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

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

type Conn interface {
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

type ConnState struct {
	IsStreaming bool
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
