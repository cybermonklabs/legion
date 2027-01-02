package runtime

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type Send struct {
	Delivery string
	ID       string
}

const SendSeparator = "."

func NewSend(delivery string) Send {
	return Send{Delivery: delivery, ID: delivery + SendSeparator + rand.Text()}
}

func SendDelivery(id string) string {
	at := strings.LastIndex(id, SendSeparator)
	if at < 0 {
		return ""
	}
	return id[:at]
}

var ErrPromptWritten = errors.New("runtime: prompt written before connection closed")

var ErrPromptRefused = errors.New("runtime: the agent refused the prompt")

var ErrWorkerEventUnavailable = errors.New("runtime: the prompt could not be recorded on the worker lane")

var ErrNoAnswer = errors.New("no answer on the worker stream within the request's reply deadline")

var ErrPromptUnanswered = errors.New("the prompt was written and no answer came within its wait")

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
	Prompt(ctx context.Context, send Send, message string) error
	GetState(ctx context.Context) (ConnState, error)
	Shutdown(ctx context.Context) error
	Compact(ctx context.Context, customInstructions string, bound time.Duration) error
	WorkspaceWork(ctx context.Context, issue string, timeout time.Duration, mergedHeads []string) (WorkspaceWork, error)
	ReadUnpushed(ctx context.Context, read UnpushedRead, timeout time.Duration) (UnpushedWork, error)
	AgentSecretsEnrollment(ctx context.Context, enrollmentID string) error
	AgentSecretsToken(ctx context.Context) (string, error)
	// ModelTotals asks the shim for its model totals. ctx bounds the write of the request and the wait for its answer.
	// Once the request is written, ModelTotals calls replyWait for a context that bounds the wait for the answer alone,
	// so a read that stops waiting for its answer never cuts its own write.
	ModelTotals(ctx context.Context, replyWait func() context.Context) (LaunchTotals, error)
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
