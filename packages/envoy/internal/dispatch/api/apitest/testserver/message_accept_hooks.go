//go:build testhooks

package testserver

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

type AcceptReceiptSeam struct {
	core.AgentPublisher
	Read func(context.Context, string, string, int, string, string) (time.Time, string, error)
}

func (s AcceptReceiptSeam) DirectSendReceivedAt(ctx context.Context, sessionID, messageID string, attempt int, key, token string) (time.Time, string, error) {
	return s.Read(ctx, sessionID, messageID, attempt, key, token)
}
