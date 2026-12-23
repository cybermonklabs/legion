package intake

import (
	"context"
	"time"
)

const projectWakeRetryInterval = 5 * time.Second

func (c *Consumers) runProjectWake(ctx context.Context, handlers []Handler) error {
	defer c.projectWake.Store(nil)
	if active := c.projectWake.Load(); active != nil {
		return c.consumeConsumer(ctx, active.consumer, active.progress, handlers)
	}
	c.spec.Logger.Info("intake: shared wake intake only; waiting to open the project wake durable")

	ticker := time.NewTicker(projectWakeRetryInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		project, err := c.retryProjectWake(ctx)
		if err != nil {
			c.spec.Logger.Error("intake: project wake intake refused", "error", err)
			continue
		}
		if project != nil {
			return c.consumeConsumer(ctx, project.consumer, project.progress, handlers)
		}
	}
}
