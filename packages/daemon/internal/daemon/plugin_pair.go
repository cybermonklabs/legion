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
// came from: runtime.actors.plugins, settled to the binary's pair when the file names none. A tmux
// daemon installs nothing: its roles read the plugins of the machine's own checkout.
func ResolvedPlugins(cfg config.Config) (*runtime.PluginInstall, string) {
	a := cfg.Runtime.Actors
	if a == nil || a.Plugins == nil {
		return nil, ""
	}
	source := PluginsFromFile
	if a.PluginsFromBinary {
		source = PluginsFromBinary
	}
	return &runtime.PluginInstall{PiLegion: a.Plugins.PiLegion, PiEnvoy: a.Plugins.PiEnvoy, Contract: api.DaemonAPIVersion()}, source
}

func logPlugins(log *slog.Logger, plugins *runtime.PluginInstall, source string) {
	if plugins == nil {
		log.Warn("daemon: this daemon knows no plugin versions to relaunch a stale process onto; set runtime.actors.plugins or run a release build")
		return
	}
	log.Info("daemon: stale-plugin relaunches install", "piLegion", api.PluginSourceOf(plugins.PiLegion), "piEnvoy", api.PluginSourceOf(plugins.PiEnvoy), "source", source)
}
