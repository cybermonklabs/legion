package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

const reviewLeakCheckDir = "review-leak-check"

type servesLeakCheck interface{ LeakCheck() sandbox.LeakCheckReader }

func reviewTextCheck(ctx context.Context, cfg config.Config, rt runtime.Runtime, log *slog.Logger) api.TextCheck {
	served, ok := rt.(servesLeakCheck)
	if !ok {
		return func(ctx context.Context, text string) error {
			return leakguard.New(leakguard.Options{}).Text(ctx, leakguard.TextRequest{Text: text})
		}
	}
	source := served.LeakCheck()
	if source == nil || !cfg.LeakCheck.Configured() {
		return nil
	}
	check := &leakguard.DaemonText{
		Source: source, Tag: os.Getenv(leakguard.TagVariable), Manifest: cfg.LeakCheck.ManifestSHA256,
		Dir: filepath.Join(cfg.StateDir, reviewLeakCheckDir), Environ: os.Environ(),
		Logf: func(format string, args ...any) { log.Info("review leak check: " + fmt.Sprintf(format, args...)) },
	}
	go check.Prepare(ctx)
	return check.Text
}
