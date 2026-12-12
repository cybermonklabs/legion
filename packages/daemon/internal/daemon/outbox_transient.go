package daemon

import (
	"context"
	"errors"
	"net"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// outboxTransient names failures whose end the daemon cannot see.
func outboxTransient(err error) bool {
	if err == nil {
		return false
	}
	var denied notify.ErrPublishDenied
	var refused notify.ErrMessageRefused
	if errors.As(err, &denied) || errors.As(err, &refused) {
		return false
	}
	var auth *appauth.TransientError
	var network net.Error
	var notDelivered notify.ErrNotDelivered
	var holderRefusal notify.ErrRefusedByHolder
	after, _ := githubrest.RetryAfter(err)
	return dispatch.Unreachable(err) || errors.As(err, &auth) || after > 0 ||
		errors.Is(err, notify.ErrNoHolder) || errors.Is(err, notify.ErrHolderUnresponsive) ||
		errors.As(err, &notDelivered) || errors.As(err, &holderRefusal) ||
		errors.As(err, &network) || errors.Is(err, context.DeadlineExceeded) ||
		store.Retryable(err) || sandbox.ServerBusy(err)
}
