//go:build !legion_stagefault

package daemon

import (
	"log/slog"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func stagedSupervision(tasks notify.TaskPublisher, specs supervise.Specs, _ *supervisor, _ *slog.Logger) (notify.TaskPublisher, supervise.Specs) {
	return tasks, specs
}

func stagedNoInstall(supervise.Claim) bool { return false }
