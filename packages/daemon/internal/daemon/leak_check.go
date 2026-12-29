package daemon

import (
	"log/slog"

	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard"
)

const leakCheckNotConfigured = "daemon: the deployment leak check is not configured (" +
	leakguard.RepositoryVar + " and " + leakguard.ManifestVar + ", or leak_check.repository and " +
	"leak_check.manifest_sha256 in legion.yaml): role pods start without it, and no write is refused for its absence"

const leakCheckConfigured = "daemon: the deployment leak check is configured: role pods install it from the repository at the worker image's pin, and every role is held to its manifest digest"

func logLeakCheck(log *slog.Logger, setting leakguard.Setting) {
	if setting.Configured() {
		log.Info(leakCheckConfigured, "repository", setting.Repository.String(), "manifest_sha256", setting.ManifestSHA256)
		return
	}
	log.Info(leakCheckNotConfigured)
}
