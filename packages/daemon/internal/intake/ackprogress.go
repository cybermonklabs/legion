package intake

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fault"
)

func keepInProgress(ctx context.Context, message jetstream.Msg, every time.Duration, logger *slog.Logger) (stop func()) {
	if every <= 0 {
		return func() {}
	}
	stopped, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		logged := false
		for {
			select {
			case <-ctx.Done():
				return
			case <-stopped:
				return
			case <-ticker.C:
				err := message.InProgress()
				switch {
				case err == nil:
				case fault.NATS(fault.NATSAckProgress, err).Class == fault.Gone:
					return
				case !logged:
					logged = true
					logMessage(logger, slog.LevelDebug, "report an intake message in progress", message, "error", err)
				}
			}
		}
	}()
	stopTicking := sync.OnceFunc(func() { close(stopped) })
	return func() {
		stopTicking()
		<-ended
	}
}
