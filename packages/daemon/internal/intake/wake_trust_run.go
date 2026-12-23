package intake

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/listenerwire"
)

const projectWakeRetryInterval = 5 * time.Second

func (c *Consumers) runProjectWake(ctx context.Context, handlers []Handler) error {
	active := c.projectWake.Load()
	var stop context.CancelFunc
	var stopped <-chan error
	start := func(p *projectWake) {
		work, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- c.consumeConsumer(work, p.consumer, p.progress, handlers) }()
		active, stop, stopped = p, cancel, done
	}
	drain := func() {
		if stop != nil {
			stop()
			<-stopped
			active, stop, stopped = nil, nil, nil
		}
		c.projectWake.Store(nil)
	}
	defer drain()
	if active != nil {
		start(active)
	} else {
		c.spec.Logger.Info("intake: shared wake intake only; waiting to open the project wake durable")
	}

	ticker := time.NewTicker(projectWakeRetryInterval)
	defer ticker.Stop()
	var refused *listenerwire.WakeTrustRecord
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-stopped:
			stop, stopped = nil, nil
			return err
		case <-ticker.C:
		}
		if active != nil {
			input, err := readWakeTrustFile(c.spec.WakeTrustFile)
			if err != nil || input == nil || sameWakeTrustRecord(active.trust, *input) {
				refused = nil
				continue
			}
			if refused != nil && sameWakeTrustRecord(*refused, *input) {
				continue
			}
			if c.spec.Names == consumernames.ModeFresh && input.RecordGeneration > 1 {
				c.spec.Logger.Error("intake: mounted project wake trust record refused", "error", errWakeTrustFreshSupersession)
				refused = input
				continue
			}
			if err := checkWakeTrustSupersession(active.trust, *input); err != nil {
				c.spec.Logger.Error("intake: mounted project wake trust record refused", "error", err)
				refused = input
				continue
			}
			// No project delivery may be in flight when the replacement boundary commits.
			drain()
		}
		project, err := c.retryProjectWake(ctx)
		if err != nil {
			c.spec.Logger.Error("intake: project wake intake refused", "error", err)
			continue
		}
		if project != nil {
			start(project)
		}
	}
}
