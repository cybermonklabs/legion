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
	Delivery   string
	ID         string
	TaskLaunch *claim.TaskLaunch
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

// ResultRefusal is the reason of a refusal that the named result frame carried. A refusal that
// another frame carried, or that names no frame, gives "".
func ResultRefusal(err error, frame string) string {
	var refusal interface {
		RefusalReason() string
		RefusalFrame() string
	}
	if errors.As(err, &refusal) && refusal.RefusalFrame() == frame {
		return refusal.RefusalReason()
	}
	return ""
}

var ErrTokenRefused = errors.New("runtime: the shim did not read its projected token")

var ErrGitHubCipherUnreachable = errors.New("the worker's Cipher GitHub endpoint cannot be reached before sending a request")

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
	SupportsGitHubRoleStep() bool
	GitHubSessionStep(ctx context.Context, enrollmentID, stepID, session string, active bool) error
	ModelTotals(ctx context.Context) (LaunchTotals, error)
	Sequence() uint64
}

type TaskScopeConn interface {
	TaskScopePeer() (pid int, generation uint64, err error)
	TaskScopeEnded(context.Context) bool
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
	Generation  uint64
	Totals      shimwire.Totals
	StableSince time.Time
	ObservedAt  time.Time
}

// Covers reports whether the stream proved the totals unchanged from at to the reply.
func (t LaunchTotals) Covers(at time.Time) bool {
	return !t.StableSince.IsZero() && !at.Before(t.StableSince) && !at.After(t.ObservedAt)
}
