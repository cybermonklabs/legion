package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	"k8s.io/client-go/rest"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

type imageProber interface {
	ProbeImage(ctx context.Context, p sandbox.ImageProbe) (bootprobe.ImageReport, error)
}

func ProbeBoot(ctx context.Context, cfg config.Config, environ []string, log *slog.Logger) (bootprobe.ImageReport, error) {
	return probeBoot(ctx, cfg, environ, log, func(ctx context.Context, rc *rest.Config, opts sandbox.Options) (imageProber, error) {
		return sandbox.NewProber(ctx, rc, opts)
	})
}

func probeBoot(ctx context.Context, cfg config.Config, environ []string, log *slog.Logger,
	newProber func(context.Context, *rest.Config, sandbox.Options) (imageProber, error),
) (bootprobe.ImageReport, error) {
	if cfg.Runtime.Name != "kubernetes" {
		return bootprobe.ImageReport{}, fmt.Errorf("probe-boot runs the Kubernetes runtime's boot probe, and runtime %q has none", cfg.Runtime.Name)
	}
	reads, err := readBoot(cfg, environ, os.Getenv, true, thisHost(), log)
	if err != nil {
		return bootprobe.ImageReport{}, err
	}
	boot, err := sandboxBootOf(cfg, reads.sandbox)
	if err != nil {
		return bootprobe.ImageReport{}, err
	}
	checking, cancel := context.WithTimeout(ctx, bootTimeoutOf(ctx))
	defer cancel()
	if err := boot.clusterCheck(checking); err != nil {
		return bootprobe.ImageReport{}, err
	}
	probing, stop := context.WithCancel(ctx)
	defer stop()
	prober, err := newProber(probing, reads.sandbox.client, reads.sandbox.opts)
	if err != nil {
		return bootprobe.ImageReport{}, err
	}
	return prober.ProbeImage(probing, boot.probe)
}
