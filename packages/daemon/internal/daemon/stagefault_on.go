//go:build legion_stagefault

package daemon

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/stagefault"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

var stageSeam atomic.Pointer[stagefault.Seam]

func stagedSupervision(conns runtime.Conns, specs supervise.Specs, sup *supervisor, log *slog.Logger) (runtime.Conns, supervise.Specs) {
	path := os.Getenv(stagefault.FileVariable)
	if path == "" {
		return conns, specs
	}
	seam := stagefault.New(path, log)
	stageSeam.Store(seam)
	log.Warn("stagefault: this daemon is a staging candidate build, and its fault seam applies the faults file", "file", path)
	published := func(token claim.Token) (supervise.Claim, bool) {
		held, ok := sup.supervisedMember(token)
		if !ok {
			return supervise.Claim{}, false
		}
		return held.machine.Published(), true
	}
	return seam.Conns(conns, published), seam.Specs(specs)
}

func stagedNoInstall(c supervise.Claim) bool {
	seam := stageSeam.Load()
	return seam != nil && seam.Pinned(c)
}

func stagedOwnerFaults(r *outbox, environ []string) {
	r.ownerFaults, _ = envValue(environ, "OWNER_FAULTS_FILE")
}

func (r *outbox) stagedSweepBlock(ctx context.Context) error {
	return r.waitForOwnerFault(ctx, "block-outbox", "")
}

func (r *outbox) stagedAgeReadFault(ctx context.Context, tx pgx.Tx) error {
	if !r.hasOwnerFault("fail-outbox-age", "") {
		return nil
	}
	_, err := tx.Exec(ctx, `select 1/0`)
	return err
}

func (r *outbox) stagedExecute(ctx context.Context, row record.OutboxRow) error {
	if record.LaneOf(row.Kind) != record.LaneLifecycle {
		return r.execute(ctx, row)
	}
	if err := r.waitForOwnerFault(ctx, "block-outbox-effect", row.Issue); err != nil {
		return err
	}
	if r.hasOwnerFault("fail-outbox-row", row.Issue) {
		return errors.New("staging fixture failed a lifecycle effect")
	}
	if r.hasOwnerFault("slow-outbox-row", row.Issue) {
		if err := backoff.Sleep(ctx, 240*time.Second); err != nil {
			return err
		}
	}
	return r.execute(ctx, row)
}

// The staging driver writes one fault per line: its name, and the issue it holds when the fault
// names one.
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
