package daemon

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func (r *outbox) hasOwnerFault(name, issue string) bool {
	data, err := os.ReadFile(r.ownerFaults)
	if err != nil {
		return false
	}
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if issue == "" && len(fields) == 1 && fields[0] == name ||
			issue != "" && len(fields) == 2 && fields[0] == name && fields[1] == issue {
			return true
		}
	}
	return false
}

func (r *outbox) waitForOwnerFault(ctx context.Context, name, issue string) error {
	if !r.hasOwnerFault(name, issue) {
		return nil
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if !r.hasOwnerFault(name, issue) {
				return nil
			}
		}
	}
}

func (r *outbox) executeOwnerFixture(ctx context.Context, row record.OutboxRow) error {
	if err := r.waitForOwnerFault(ctx, "block-outbox-effect", row.Issue); err != nil {
		return err
	}
	if r.hasOwnerFault("fail-outbox-row", row.Issue) {
		return errors.New("staging fixture failed a lifecycle effect")
	}
	if r.hasOwnerFault("slow-outbox-row", row.Issue) {
		timer := time.NewTimer(240 * time.Second)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return r.execute(ctx, row)
}
