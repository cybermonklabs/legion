package daemon

import (
	"log/slog"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// The sources of the plugin pair a stale-plugin relaunch installs: the configuration file, or the
// pair the release workflow linked into the binary.
const (
	PluginsFromFile   = "legion.yaml"
	PluginsFromBinary = "binary"
)

// ResolvedPlugins is the pi-legion and pi-envoy pair a stale-plugin relaunch installs, and where it
// came from: runtime.actors.plugins under runtime actors, runtime.kubernetes.plugins under runtime
// kubernetes, each settled to the binary's pair when the file names none. A tmux daemon installs
// nothing: its roles read the plugins of the machine's own checkout.
func ResolvedPlugins(cfg config.Config) (*runtime.PluginInstall, string) {
	var pair *config.PluginsConfig
	var fromBinary bool
	switch {
	case cfg.Runtime.Actors != nil:
		pair, fromBinary = cfg.Runtime.Actors.Plugins, cfg.Runtime.Actors.PluginsFromBinary
	case cfg.Runtime.Kubernetes != nil:
		pair, fromBinary = cfg.Runtime.Kubernetes.Plugins, cfg.Runtime.Kubernetes.PluginsFromBinary
	}
	if pair == nil {
		return nil, ""
	}
	source := PluginsFromFile
	if fromBinary {
		source = PluginsFromBinary
	}
	return &runtime.PluginInstall{PiLegion: pair.PiLegion, PiEnvoy: pair.PiEnvoy, Contract: api.DaemonAPIVersion()}, source
}

func logPlugins(log *slog.Logger, cfg config.Config, plugins *runtime.PluginInstall, source string) {
	if plugins == nil {
		key := "runtime.kubernetes.plugins"
		if cfg.Runtime.Actors != nil {
			key = "runtime.actors.plugins"
		}
		log.Warn("daemon: this daemon knows no plugin versions to relaunch a stale process onto; set " + key + " or run a release build")
		return
	}
	log.Info("daemon: stale-plugin relaunches install", "piLegion", api.PluginSourceOf(plugins.PiLegion), "piEnvoy", api.PluginSourceOf(plugins.PiEnvoy), "source", source)
}
