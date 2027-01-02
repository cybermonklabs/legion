package dispatchlauncher

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/launcherwire"
)

func noticeWait(ctx context.Context, opts WriteOptions, key string) error {
	ctx, cancel := saveDeadline(ctx, opts.Clock, 5*time.Second)
	defer cancel()
	req := launcherwire.DeclareWaitRequest{ID: uuid.NewString(), Key: key}
	line, err := (Socket{Path: opts.SocketPath}).Ask(ctx, req)
	if err != nil {
		var failure *Error
		if errors.As(err, &failure) && (failure.Code == "LAUNCHER_CLOSED" || failure.Code == "LAUNCHER_NO_ANSWER") {
			return nil
		}
		return err
	}
	answer, err := launcherwire.DecodeDeclareWaitAnswer(line)
	if err != nil {
		return saveFailure("LAUNCHER_MALFORMED_ANSWER", "launcher returned a malformed declare-wait answer")
	}
	if _, refused := answer.(launcherwire.WaitRefused); refused {
		return saveFailure("LAUNCHER_WAIT_REFUSED", "launcher could not read the saved wait (not-readable)")
	}
	return nil
}
