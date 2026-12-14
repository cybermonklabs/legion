package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	"k8s.io/client-go/rest"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

// imageProber is the image probe ProbeBoot runs: sandbox.Prober's.
type imageProber interface {
	ProbeImage(ctx context.Context, p sandbox.ImageProbe) (bootprobe.ImageReport, error)
}

// ProbeBoot is `legion probe-boot`: the part of a Kubernetes daemon's boot its worker pod can refuse,
// run from the daemon's own configuration with nothing the workflow needs. It makes boot's reads of
// the configuration, the caller's environment and the files they name (readBoot), then runs the
// cluster check (sandboxBootOf). With dispatch_url set, it next reads project privacy with the
// daemon's own Dispatch credential and refuses closing, private, unread or unconfirmed-return
// states before constructing the image prober. It then runs the image probe a booting daemon runs
// (sandboxBootOf: one value for both), on a runtime built from the Options boot reads
// (sandbox.NewProber) under the Kubernetes credentials runtime.kubernetes names. The probe Sandbox
// it creates is the one a booting daemon creates, under a name of its own run: built from the
// operator pod's ServiceAccount, volumes, mounts and environment, so a pod the cluster would not
// admit, mount or start fails here. It skips the store, its claims fence and migration, the GitHub
// App mint, the NATS connection and the Dispatch listing, starts no workflow, and writes nothing
// but its probe Sandbox, which it deletes.
func ProbeBoot(ctx context.Context, cfg config.Config, environ []string, log *slog.Logger) (bootprobe.ImageReport, error) {
	return probeBoot(ctx, cfg, environ, log, func(ctx context.Context, rc *rest.Config, opts sandbox.Options) (imageProber, error) {
		return sandbox.NewProber(ctx, rc, opts)
	})
}

// probeBoot is ProbeBoot over newProber, which builds the probe's runtime.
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
	checking, cancel := context.WithTimeout(ctx, programbound.Of(&bootTimeout))
	defer cancel()
	if err := boot.clusterCheck(checking); err != nil {
		return bootprobe.ImageReport{}, err
	}
	if cfg.DispatchURL != "" {
		getenv := os.Getenv
		if environ != nil {
			getenv = func(name string) string {
				value, _ := envValue(environ, name)
				return value
			}
		}
		privacyTransport, err := privacyCredential(cfg, reads.dispatchToken, getenv)
		if err != nil {
			return bootprobe.ImageReport{}, err
		}
		gate := privacy.New(cfg.Project, daemonDispatchClient(cfg, privacyTransport, "", nil), privacy.Options{Log: log})
		read := gate.Fresh(checking)
		if decision := gate.Login(read); decision.Login != privacy.LoginPublic {
			switch {
			case read.Err != nil:
				return bootprobe.ImageReport{}, fmt.Errorf("cannot read %s project privacy (%s): %w", cfg.Project, privacy.ReadCode(read.Err), read.Err)
			case read.Privacy.State == dispatch.PrivacyPublic:
				return bootprobe.ImageReport{}, fmt.Errorf("project %s return to public is held (%s); probe-boot runs only when public work is ready", cfg.Project, decision.Reason)
			default:
				return bootprobe.ImageReport{}, fmt.Errorf("project %s is %s; probe-boot runs only for a public project", cfg.Project, read.Privacy.State)
			}
		}
	}
	// The prober's informers run until this context ends, so they stop when the probe returns.
	probing, stop := context.WithCancel(ctx)
	defer stop()
	prober, err := newProber(probing, reads.sandbox.client, reads.sandbox.opts)
	if err != nil {
		return bootprobe.ImageReport{}, err
	}
	return prober.ProbeImage(probing, boot.probe)
}
