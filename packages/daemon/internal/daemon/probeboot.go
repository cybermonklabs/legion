package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"k8s.io/client-go/rest"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

const (
	// These paths belong to the deployment: a trusted probe job writes the verdict and the
	// deployment hands the replacement daemon a read-only copy. The file is not an API input.
	bootProbeVerdictOut  = "LEGION_BOOT_PROBE_VERDICT_OUT"
	bootProbeVerdictFile = "LEGION_BOOT_PROBE_VERDICT_FILE"
	bootProbeVerdictAge  = 30 * time.Minute
	bootProbeVerdictSize = 64 << 10
)

type bootProbeIdentity struct {
	Project, Image, Revision, ConfigSHA256, ProbeSHA256, Cluster, Namespace string
	Contract                                                                int
}

type bootProbeVerdict struct {
	bootProbeIdentity
	Format      int
	CompletedAt time.Time
	Report      bootprobe.ImageReport
}

func probeIdentity(cfg config.Config, reads sandboxReads, probe sandbox.ImageProbe, probeSHA string) bootProbeIdentity {
	var hash string
	// Do not publish a fingerprint of a configuration that contains inline credentials.
	if cfg.SourceDigest != ([32]byte{}) && cfg.ConfigFile == "" {
		hash = fmt.Sprintf("%x", cfg.SourceDigest)
	}
	return bootProbeIdentity{
		Project: cfg.Project, Image: reads.opts.Image, Revision: cfg.Revision, ConfigSHA256: hash,
		ProbeSHA256: probeSHA, Cluster: reads.client.Host, Namespace: reads.opts.Namespace, Contract: probe.Contract,
	}
}

func (key bootProbeIdentity) complete() bool {
	return key.Project != "" && key.Image != "" && key.Revision != "" && key.ConfigSHA256 != "" &&
		key.ProbeSHA256 != "" && key.Cluster != "" && key.Namespace != "" && key.Contract > 0
}

// The deployment observes a successful preflight before it copies this file. An existing file
// is not overwritten, so an unsuccessful attempt can never replace another run's verdict.
func writeProbeVerdict(path string, key bootProbeIdentity, report bootprobe.ImageReport, now time.Time) error {
	if !key.complete() {
		return fmt.Errorf("write boot probe verdict: need an exact configuration without inline credentials and a stamped daemon revision")
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create boot probe verdict: %w", err)
	}
	err = json.NewEncoder(f).Encode(bootProbeVerdict{bootProbeIdentity: key, Format: 1, CompletedAt: now.UTC(), Report: report})
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		_ = os.Remove(path)
		if err != nil {
			return fmt.Errorf("write boot probe verdict: %w", err)
		}
		return fmt.Errorf("close boot probe verdict: %w", closeErr)
	}
	return nil
}

func readProbeVerdict(path string, key bootProbeIdentity, now time.Time) (bootprobe.ImageReport, error) {
	if !key.complete() {
		return bootprobe.ImageReport{}, fmt.Errorf("this boot has no complete probe identity")
	}
	info, err := os.Stat(path)
	if err != nil {
		return bootprobe.ImageReport{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > bootProbeVerdictSize {
		return bootprobe.ImageReport{}, fmt.Errorf("the boot probe verdict is not a bounded regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return bootprobe.ImageReport{}, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, bootProbeVerdictSize+1))
	if err != nil {
		return bootprobe.ImageReport{}, err
	}
	var verdict bootProbeVerdict
	if len(data) > bootProbeVerdictSize || json.Unmarshal(data, &verdict) != nil || verdict.Format != 1 {
		return bootprobe.ImageReport{}, fmt.Errorf("the boot probe verdict has an invalid format")
	}
	if verdict.bootProbeIdentity != key {
		return bootprobe.ImageReport{}, fmt.Errorf("the boot probe verdict belongs to another configuration, image, daemon or cluster")
	}
	age := now.Sub(verdict.CompletedAt)
	if age < 0 || age > bootProbeVerdictAge {
		return bootprobe.ImageReport{}, fmt.Errorf("the boot probe verdict is not recent")
	}
	switch verdict.Report.ModelFallback {
	case bootprobe.ModelFallbackOn, bootprobe.ModelFallbackOff, bootprobe.ModelFallbackUnread:
	default:
		return bootprobe.ImageReport{}, fmt.Errorf("the boot probe verdict does not contain a recognized report")
	}
	if verdict.Report.CapacityWaits < 0 {
		return bootprobe.ImageReport{}, fmt.Errorf("the boot probe verdict contains a negative capacity wait count")
	}
	return verdict.Report, nil
}

func probeOrUseVerdict(path string, key bootProbeIdentity, now time.Time, log *slog.Logger, live func() (bootprobe.ImageReport, error)) (bootprobe.ImageReport, error) {
	if path != "" {
		report, err := readProbeVerdict(path, key, now)
		if err == nil {
			log.Info("daemon: matching worker image preflight passed", "image", key.Image)
			return report, nil
		}
		log.Warn("daemon: running the worker image probe; no usable preflight verdict", "error", err)
	}
	return live()
}

type imageProber interface {
	ProbeImage(ctx context.Context, p sandbox.ImageProbe) (bootprobe.ImageReport, error)
	ProbeInputDigest(p sandbox.ImageProbe) (string, error)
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
	reads, err := readBoot(cfg, environ, os.Getenv, true, thisHost(), "", log)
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
	report, err := prober.ProbeImage(probing, boot.probe)
	if err != nil {
		return bootprobe.ImageReport{}, err
	}
	if path, _ := envValue(environ, bootProbeVerdictOut); path != "" {
		digest, err := prober.ProbeInputDigest(boot.probe)
		if err != nil {
			return bootprobe.ImageReport{}, err
		}
		if err := writeProbeVerdict(path, probeIdentity(cfg, reads.sandbox, boot.probe, digest), report, time.Now()); err != nil {
			return bootprobe.ImageReport{}, err
		}
	}
	return report, nil
}
