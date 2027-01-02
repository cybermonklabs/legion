package runtime

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

type Send struct {
	Delivery string
	ID       string
}

var ErrPromptRefused = errors.New("runtime: the agent refused the prompt")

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

var ErrTokenRefused = errors.New("runtime: the launcher did not read its projected token")

const CompactTimeout = 10 * time.Minute

type Conn interface {
	GetState(ctx context.Context) (ConnState, error)
	Compact(ctx context.Context, customInstructions string, bound time.Duration) error
	AgentSecretsEnrollment(ctx context.Context, enrollmentID string) error
	AgentSecretsToken(ctx context.Context) (string, error)
}

type Conns interface {
	Conn(claim claim.Token) (Conn, bool)
}

type ConnState struct {
	IsStreaming bool
}

type UnpushedRead struct {
	MergedHeads []string
}

type UnpushedWork struct {
}
